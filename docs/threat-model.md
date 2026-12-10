# Threat model

Plumb is read-only by design. This page lists every way into it, who may use it, what it can
change, and what guards it. Update it in the same PR that adds a new way in (a command, a
button, a listener, a route, a new API Plumb calls).

## What Plumb can change

| Target | Change | Who triggers it | Guard |
| --- | --- | --- | --- |
| Alertmanager | Creates a silence (1h, 4h or 24h) for exactly one alert group | Platform role member clicks Ack | Guild and role checked on the server; matchers come from Plumb's own message; a silence without matchers is refused; audited |
| Discord | Posts and edits its own messages in the alert and notice channels | Alertmanager webhook, `/notice`, Resolve | Webhook token; guild and role check for commands and buttons; mentions limited to the Platform role; audited |
| Public status page | Shows notices | `/notice`, Resolve, the git-managed `notices.yaml` | Only Plumb's own messages are read back, and only after it knows its own ID |

| Alertmanager (admin panel) | Creates a silence (1h, 4h or 24h) for exactly one firing alert: an equality matcher on each of its labels | Operator clicks Ack in the admin panel, only when `PLUMB_ADMIN_ACK=true` | Session with the operator role, CSRF token and same-origin `Origin`; the form names the alert only by fingerprint and Plumb reads its labels from Alertmanager, so a forged form can't widen the silence; refused if the alert is gone, silenced or inhibited, or has no labels; audited with `"via": "admin"` |
| Discord (admin panel) | Posts a notice as Plumb's own message in the notice channel; resolves one of Plumb's own notices (edits that message) | Operator in the admin panel, only when `PLUMB_ADMIN_NOTICES=true` | Session with the operator role, CSRF token and same-origin `Origin`; the same checks as `/notice` (kind, title 100 and details 1000 characters, duration at most 14 days); Resolve finds the message only among Plumb's own recent notices; no mentions; audited with `"via": "admin"` |

Nothing else is written: no Kubernetes object, no database, no file.

## Ways in

| Way in | Reachable from | Authentication | Input limits |
| --- | --- | --- | --- |
| Discord gateway (slash commands, buttons) | Discord, outbound connection only | Discord signs and delivers interactions; Plumb checks guild ID and Platform role on every one (`Bot.allowed`) | Discord limits option sizes; `/notice` title 100 and details 1000 characters, duration at most 14 days |
| `POST /webhook/alertmanager` on `:8080` | Cluster-internal only | Bearer token (`PLUMB_WEBHOOK_TOKEN`), compared in constant time | 1 MiB body, 15 s handling timeout |
| `/healthz`, `/readyz`, `/metrics` on `:8080` | Cluster-internal only | None | No input |
| Status page `/`, `/api/status.json`, `/feed.xml`, `/assets/*` on `:8081` | Public | None (read-only) | No input; strict CSP (scripts only from `/assets`, no inline script); read and write timeouts |
| Admin sign-in `GET /login`, `GET /auth/callback` on `:8082` (only when `PLUMB_OIDC_*` is set) | Mesh only, through the internal ingress | OIDC code flow with PKCE (S256); `state` checked against a short-lived `__Host-` cookie (login CSRF), single use, 10 minutes; ID token signature, issuer, audience, expiry and `nonce` checked; MFA enforced in authentik | 30 sign-in requests a minute in total; at most 500 sign-ins in progress and 500 sessions; 15 s exchange timeout |
| Admin pages `GET /`, `/alerts`, `/silences`, `/notices`, `/services`, `/audit` on `:8082` | Mesh only | Session cookie (`__Host-`, Secure, HttpOnly, SameSite=Strict, 8 h, in memory); the role (viewer or operator, from authentik groups) is checked on every request | No input; CSP `default-src 'none'`, no scripts at all; `no-store`; read and write timeouts |
| Admin `POST /logout` on `:8082` | Mesh only | Session, plus a per-session CSRF token and a same-origin `Origin` or `Referer` | Form body only |
| Admin `POST /notices`, `POST /notices/resolve` on `:8082` (only when `PLUMB_ADMIN_NOTICES=true`) | Mesh only | Session with the operator role, CSRF token, same-origin `Origin` or `Referer` | Form body at most 16 KiB; the `/notice` checks; a notice named by Discord message ID only |
| Admin `POST /alerts/ack` on `:8082` (only when `PLUMB_ADMIN_ACK=true`) | Mesh only | Session with the operator role, CSRF token, same-origin `Origin` or `Referer`; a viewer's try is refused and audited | Form body at most 16 KiB; duration one of 1h, 4h, 24h; alert named by fingerprint only |
| Admin `GET /assets/*` on `:8082` | Mesh only | None (a stylesheet and the icon) | No input |

## What Plumb reads, with which rights

| System | Right | Credential |
| --- | --- | --- |
| VictoriaMetrics | PromQL queries | None (cluster-internal) |
| Alertmanager | Read alerts and silences, create silences | None (cluster-internal) |
| Kubernetes API (optional discovery) | get and list on Traefik IngressRoutes | Pod service account |
| Discord | Bot scope in one server | `PLUMB_DISCORD_TOKEN` or `_FILE` |
| authentik (admin panel) | OIDC discovery, keys, token endpoint; scopes `openid profile` | `PLUMB_OIDC_CLIENT_SECRET` or `_FILE` |

## Secrets

| Secret | Lives in | Owner | Rotation |
| --- | --- | --- | --- |
| Discord bot token | Cluster secret, mounted as a file | Mike | Reset in the Discord developer portal, update the secret, restart |
| Webhook token | Cluster secret, shared with Alertmanager | Mike | New random value in both places, restart both |
| OIDC client secret (admin panel) | Cluster secret, mounted as a file; authentik | Mike | Regenerate in the authentik provider, update the secret, restart |

None is logged or shown in any response. Session IDs and sign-in values (`state`, `nonce`, the
PKCE verifier) live only in memory and are never logged.

## Known gaps

- Until #9 merges, an empty webhook token lets anyone who can reach `:8080` post alerts. After
  it, Plumb makes a random token when none is set, so the webhook stays closed.
- One Discord role covers both reading (`/status`) and writing (Ack, `/notice`). The admin panel
  models the handbook's `viewer` and `operator` split; Discord does not yet.
- Two doors to the same writes once the panel gains buttons: the Discord Platform role and the
  authentik operator group. Plumb can't check that the same people hold both; keep them in step.
- Admin sessions are not revoked when someone leaves the authentik group; they end on sign-out,
  after 8 hours, or when Plumb restarts. Restart Plumb to end every session at once.
- The admin panel trusts the network to keep `:8082` mesh-only. The cluster needs a
  NetworkPolicy that lets only the internal ingress reach it.
- Which algorithm signs the ID token is authentik's choice (its signing key); Plumb accepts what
  the issuer advertises. Prefer an ES384 (P-384) key there.
- The public page shows only service names, up or down per day, outage times and notice titles. Cluster health shows as percentages only (nodes ready, pods running, CPU, memory), never counts, and `PLUMB_STATUS_CLUSTER_STATS=false` turns it off; alert counts are never public.
- Anyone who can reach `:8080` can read `/metrics`; it holds only per-service up or down values.
- Audit lines go to the container log; how long they are kept depends on the cluster's log
  retention.
