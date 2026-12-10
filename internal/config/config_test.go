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

func TestAdminSettings(t *testing.T) {
	for k, v := range map[string]string{"PLUMB_DISCORD_TOKEN": "t", "PLUMB_GUILD_ID": "1", "PLUMB_ALERT_CHANNEL_ID": "2", "PLUMB_PLATFORM_ROLE_ID": "3"} {
		t.Setenv(k, v)
	}
	c, err := FromEnv()
	if err != nil || c.Admin.Enabled() {
		t.Fatalf("admin panel must be off by default: %+v %v", c.Admin, err)
	}

	t.Setenv("PLUMB_OIDC_ISSUER", "https://auth.example.com/application/o/plumb/")
	if _, err := FromEnv(); err == nil {
		t.Fatal("partial admin settings must fail")
	}
	t.Setenv("PLUMB_OIDC_CLIENT_ID", "plumb")
	t.Setenv("PLUMB_OIDC_CLIENT_SECRET", "s")
	t.Setenv("PLUMB_ADMIN_VIEWER_GROUP", "platform-viewers")
	t.Setenv("PLUMB_ADMIN_URL", "http://plumb.example.com")
	if _, err := FromEnv(); err == nil {
		t.Fatal("a plain http admin URL must fail")
	}
	t.Setenv("PLUMB_ADMIN_URL", "https://plumb.example.com/")
	t.Setenv("PLUMB_ADMIN_OPERATOR_GROUP", "platform-viewers")
	if _, err := FromEnv(); err == nil {
		t.Fatal("same viewer and operator group must fail")
	}
	t.Setenv("PLUMB_ADMIN_OPERATOR_GROUP", "platform-operators, platform-admins")
	c, err = FromEnv()
	if err != nil || !c.Admin.Enabled() || c.Admin.Addr != ":8082" || c.Admin.URL != "https://plumb.example.com" || len(c.Admin.OperatorGroups) != 2 {
		t.Fatalf("got %+v %v", c.Admin, err)
	}
	if c.Admin.Ack {
		t.Fatal("Ack in the panel must be off by default")
	}
	t.Setenv("PLUMB_ADMIN_ACK", "true")
	if c, err = FromEnv(); err != nil || !c.Admin.Ack {
		t.Fatalf("PLUMB_ADMIN_ACK=true: %+v %v", c.Admin, err)
	}
	if c.Admin.Notices {
		t.Fatal("notices in the panel must be off by default")
	}
	t.Setenv("PLUMB_ADMIN_NOTICES", "true")
	if c, err = FromEnv(); err != nil || !c.Admin.Notices {
		t.Fatalf("PLUMB_ADMIN_NOTICES=true: %+v %v", c.Admin, err)
	}
	t.Setenv("PLUMB_ADMIN_OPERATOR_GROUP", "")
	if _, err := FromEnv(); err == nil {
		t.Fatal("writes without an operator group must fail")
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
