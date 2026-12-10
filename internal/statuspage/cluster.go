package statuspage

import (
	"context"
	"fmt"
	"math"

	"github.com/bitsandbricks-ch/plumb/internal/alertmanager"
)

// ClusterQuerier is the part of prom.Client the cluster summary needs.
type ClusterQuerier interface {
	Scalar(ctx context.Context, q string) (float64, error)
}

// AlertLister is the part of alertmanager.Client the cluster summary needs.
type AlertLister interface {
	ActiveAlerts(ctx context.Context) ([]alertmanager.ActiveAlert, error)
}

// Cluster builds the public cluster summary: counts and percentages only.
type Cluster struct {
	Q  ClusterQuerier
	AM AlertLister
}

const (
	cqNodesTotal = `count(kube_node_info)`
	cqNodesReady = `sum(kube_node_status_condition{condition="Ready",status="true"})`
	cqPods       = `sum(kube_pod_status_phase{phase="Running"})`
	cqPodsAll    = `sum(kube_pod_status_phase{phase=~"Running|Pending|Failed|Unknown"})` // finished jobs don't count
	cqCPU        = `1 - avg(rate(node_cpu_seconds_total{mode="idle"}[5m]))`
	cqMemory     = `1 - sum(node_memory_MemAvailable_bytes) / sum(node_memory_MemTotal_bytes)`
)

func (c Cluster) alertCounts(ctx context.Context) (crit, warn int, err error) {
	alerts, err := c.AM.ActiveAlerts(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, a := range alerts {
		switch a.Labels["severity"] {
		case "critical":
			crit++
		case "warning":
			warn++
		}
	}
	return crit, warn, nil
}

// Check is the "Kubernetes cluster" row: down when no node is ready,
// degraded when a node is not ready or a critical alert is firing.
func (c Cluster) Check(ctx context.Context) State {
	total, err1 := c.Q.Scalar(ctx, cqNodesTotal)
	ready, err2 := c.Q.Scalar(ctx, cqNodesReady)
	if err1 != nil || err2 != nil || total == 0 {
		return Unknown
	}
	if ready == 0 {
		return Down
	}
	n, _, err := c.alertCounts(ctx)
	if ready < total || (err == nil && n > 0) {
		return Degraded
	}
	return Up
}

// Stats is the row under "Platform right now": percentages only, so the
// page doesn't tell outsiders how many nodes or pods there are.
func (c Cluster) Stats(ctx context.Context) []Stat {
	// ratio is num/den as a percentage; lower than ok is degraded.
	ratio := func(label, num, den string, ok float64) Stat {
		n, err1 := c.Q.Scalar(ctx, num)
		d, err2 := c.Q.Scalar(ctx, den)
		if err1 != nil || err2 != nil || d == 0 {
			return Stat{Label: label, Value: "–", State: Unknown}
		}
		v, st := n/d, Up
		if v < ok {
			st = Degraded
		}
		return Stat{Label: label, Value: fmt.Sprintf("%.0f%%", math.Floor(v*100)), State: st}
	}
	// usage is a 0..1 query; warn and bad are where it turns amber and red.
	usage := func(label, q string, warn, bad float64) Stat {
		v, err := c.Q.Scalar(ctx, q)
		if err != nil {
			return Stat{Label: label, Value: "–", State: Unknown}
		}
		st := Up
		if v >= bad {
			st = Down
		} else if v >= warn {
			st = Degraded
		}
		return Stat{Label: label, Value: fmt.Sprintf("%.0f%%", v*100), State: st}
	}
	// Alert counts stay in Discord: they say too much about what is being watched.
	return []Stat{
		ratio("Nodes ready", cqNodesReady, cqNodesTotal, 1),
		ratio("Pods running", cqPods, cqPodsAll, 0.95),
		usage("CPU in use", cqCPU, 0.8, 0.95),
		usage("Memory in use", cqMemory, 0.85, 0.95),
	}
}

const (
	cqControlReady = `sum(kube_node_status_condition{condition="Ready",status="true"} * on(node) group_left() kube_node_role{role="control-plane"})`
	cqControlTotal = `count(kube_node_role{role="control-plane"})`
)

// ControlPlane is the "Kubernetes control plane" row: the share of
// control-plane nodes that are ready. Down when none is.
func (c Cluster) ControlPlane(ctx context.Context) State {
	total, err1 := c.Q.Scalar(ctx, cqControlTotal)
	ready, err2 := c.Q.Scalar(ctx, cqControlReady)
	if err1 != nil || err2 != nil || total == 0 {
		return Unknown
	}
	return readiness(ready, total)
}

// Workload checks the pods of one platform component through
// kube-state-metrics: deployments, statefulsets and daemonsets in a
// namespace whose name fully matches a pattern (validated in config).
func (c Cluster) Workload(namespace, pattern string) func(ctx context.Context) State {
	sel := func(kind string) string { return fmt.Sprintf(`{namespace=%q,%s=~%q}`, namespace, kind, pattern) }
	sum := func(parts ...string) string {
		var q string
		for i, p := range parts {
			if i > 0 {
				q += " + "
			}
			q += "(sum(" + p + ") or vector(0))"
		}
		return q
	}
	ready := sum("kube_deployment_status_replicas_available"+sel("deployment"),
		"kube_statefulset_status_replicas_ready"+sel("statefulset"),
		"kube_daemonset_status_number_ready"+sel("daemonset"))
	want := sum("kube_deployment_spec_replicas"+sel("deployment"),
		"kube_statefulset_replicas"+sel("statefulset"),
		"kube_daemonset_status_desired_number_scheduled"+sel("daemonset"))
	return func(ctx context.Context) State {
		w, err1 := c.Q.Scalar(ctx, want)
		r, err2 := c.Q.Scalar(ctx, ready)
		if err1 != nil || err2 != nil || w == 0 {
			return Unknown // nothing matched: a typo in the setting, or scaled to zero
		}
		return readiness(r, w)
	}
}

// readiness: all ready is up, some is degraded, none is down.
func readiness(ready, want float64) State {
	switch {
	case ready >= want:
		return Up
	case ready > 0:
		return Degraded
	}
	return Down
}
