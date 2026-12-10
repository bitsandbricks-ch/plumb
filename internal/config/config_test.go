package config

import "testing"

func TestParseServices(t *testing.T) {
	got, err := ParseServices(" Seatbit=https://example.com , Floorbit=https://status.example.com/health,")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "Seatbit" || got[1].URL != "https://status.example.com/health" {
		t.Fatalf("unexpected %+v", got)
	}
	for _, bad := range []string{"Seatbit", "=https://x", "X=ftp://y"} {
		if _, err := ParseServices(bad); err == nil {
			t.Errorf("%q: expected error", bad)
		}
	}
}

func TestFromEnvRequired(t *testing.T) {
	t.Setenv("PLUMB_DISCORD_TOKEN", "")
	t.Setenv("PLUMB_GUILD_ID", "1")
	if _, err := FromEnv(); err == nil {
		t.Fatal("expected missing-settings error")
	}
	t.Setenv("PLUMB_DISCORD_TOKEN", "t")
	t.Setenv("PLUMB_ALERT_CHANNEL_ID", "2")
	t.Setenv("PLUMB_PLATFORM_ROLE_ID", "3")
	c, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.StatusAddr != ":8081" || !c.PingOnCritical {
		t.Fatalf("defaults wrong: %+v", c)
	}
}

func TestWebhookTokenGeneratedWhenUnset(t *testing.T) {
	for k, v := range map[string]string{"PLUMB_DISCORD_TOKEN": "t", "PLUMB_GUILD_ID": "1", "PLUMB_ALERT_CHANNEL_ID": "2", "PLUMB_PLATFORM_ROLE_ID": "3", "PLUMB_WEBHOOK_TOKEN": "", "PLUMB_WEBHOOK_TOKEN_FILE": ""} {
		t.Setenv(k, v)
	}
	a, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := FromEnv()
	if !a.WebhookTokenGenerated || len(a.WebhookToken) != 64 || a.WebhookToken == b.WebhookToken {
		t.Fatalf("want a fresh random token, got %q generated=%v", a.WebhookToken, a.WebhookTokenGenerated)
	}
	t.Setenv("PLUMB_WEBHOOK_TOKEN", "set")
	if c, _ := FromEnv(); c.WebhookToken != "set" || c.WebhookTokenGenerated {
		t.Fatalf("a set token must be used as is: %+v", c)
	}
}

func TestParsePlatform(t *testing.T) {
	got, err := ParsePlatform(" Grafana=operations/grafana.* , Alerting=operations/(vmalert|alertmanager).*,")
	if err != nil || len(got) != 2 || got[1] != (Workload{Name: "Alerting", Namespace: "operations", Pattern: "(vmalert|alertmanager).*"}) {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range []string{"Grafana", "Grafana=grafana", "X=Ops/a", "X=ops/a\"b", "X=ops/a}", "X=ops/(a", "=ops/a"} {
		if _, err := ParsePlatform(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}
