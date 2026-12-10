# Rules for coding agents

These rules are for AI coding agents (Claude Code, Codex, Copilot, opencode, ...) working on Plumb.
`CLAUDE.md` imports this file.

This repo follows the [BitsAndBricks handbook](https://github.com/bitsandbricks-ch/handbook),
profile **service** (see `.mason.toml`). Read its core chapters and the blocks this profile
lists. The rules below are only what is specific to this repo.

## What this is

Plumb is the BitsAndBricks platform bot: a single Go binary that posts cluster alerts from
Alertmanager to Discord with an Ack button, answers read-only slash commands (`/status`,
`/notice`), and serves a public status page. It connects out to the Discord gateway and opens
no public endpoint for Discord.

## Before you push

```sh
test -z "$(gofmt -l .)"
go vet ./...
go test -race ./...
```

## Repo-specific rules

- **Read-only by design.** The only writes Plumb makes are Alertmanager silences (the Ack
  button) and its own Discord messages. A new write ability is off by default, behind its own
  setting, and says so in the PR.
- **Every interaction is checked on the server.** `Bot.allowed` (guild and Platform role) runs
  before any command or button does anything. A new command or button goes through it too. In the
  admin panel, every page goes through `Server.viewer` (session and role); a write also needs the
  operator role, the CSRF token and its own setting, off by default.
- **Every write is audited.** Log it as JSON with `"audit", true`, the Discord user name and
  user ID, and what changed.
- **Three listeners, kept apart.** `:8080` (webhook, `/healthz`, `/readyz`, `/metrics`) stays
  cluster-internal. `:8081` is the public status page and serves only the page, its assets,
  `/api/status.json` and `/feed.xml` (notices only). Nothing on it names pods, nodes, alerts or error text. `:8082` is the admin
  panel, mesh-only behind OIDC sign-in ([0001](docs/decisions/0001-admin-panel.md)); nothing
  from it moves to `:8081`.
- **No state of its own.** Discord holds the notices; VictoriaMetrics holds the history. Don't
  add a database or volume without a decision record in `docs/decisions/`.
- **Config** comes only through `internal/config`, from `PLUMB_*` environment variables, and
  `*_FILE` for secrets. Document every new variable in the README table.
- **Examples** in code, tests and docs use `example.com`. The status page discovery label keys (`LabelShow` and friends in `internal/statuspage/discovery.go`)
  and the status page footer link are a known exception, waiting on a decision.
- **Image tags** differ from the handbook: `main` builds also get
  `main-<UTC timestamp>-<sha>`, which the cluster's Flux image automation follows, and
  `latest` follows `main`. Keep this until [handbook PR #10](https://github.com/bitsandbricks-ch/handbook/pull/10) (one image tag rule) merges and
  the cluster's Plumb deployment has moved to pinned versions.
