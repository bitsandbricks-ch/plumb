# 0001 An admin panel behind OIDC sign-in, on its own mesh-only listener

**Context:** Discord is good at alerts and buttons but bad at overviews: there is no place to see
every firing alert, the silences Plumb made, all notices or the audit trail at once. Mike asked
for an admin panel that also offers the two writes Plumb already makes from Discord (Ack and
notices), so either place works. Plumb is read-only by design and keeps no state of its own, and
the handbook asks for SSO, MFA for admins, server-side checks on every request, and each write
ability opted into on its own.

**Decision:**

- **Its own listener**, `PLUMB_ADMIN_ADDR` (default `:8082`), routed only through the internal
  (mesh) ingress. Never on the public status listener (`:8081`), never mixed into the internal
  webhook listener (`:8080`). Off unless the OIDC settings are given; partial settings stop Plumb
  at start.
- **Sign-in inside Plumb** with OpenID Connect against authentik: authorization code flow with
  PKCE (S256), `state` bound to the browser by a short-lived cookie, a `nonce` in the ID token,
  and the ID token's signature, issuer, audience and expiry checked (go-oidc). Not forward-auth
  alone, so Plumb itself checks every request and knows who did what. MFA is enforced in
  authentik's flow, not in Plumb.
- **Roles from authentik groups**, using the handbook names. `PLUMB_ADMIN_VIEWER_GROUP` (one or
  more groups, comma separated) may see the panel; `PLUMB_ADMIN_OPERATOR_GROUP` may also use its
  buttons. Operator includes viewer. On Oak the groups follow the authentik naming
  `<tenant>-user-<role>-<app>`: `k3soak-user-viewer-plumb`, and `k3soak-user-operator-plumb` plus
  the tenant-wide `k3soak-user-admin` for operators. A user in neither group is refused and the
  refusal is audited.
- **Sessions in memory**: a random 256-bit ID in a `__Host-` cookie (Secure, HttpOnly,
  SameSite=Strict), 8 hours, no refresh. A restart signs everyone out. No database, no volume,
  no signing key to manage. One replica, like the bot itself.
- **Writes, one at a time, each behind its own setting, off by default.** Ack creates an
  Alertmanager silence with the same durations as Discord (1h, 4h, 24h), but for exactly one
  alert: the panel lists alerts, not Discord's alert groups, and Plumb takes the labels from
  Alertmanager by fingerprint, never from the form; notices are Plumb's own Discord messages, as with `/notice`, so
  Discord stays the only store. Each write needs the operator role, a CSRF token and a
  same-origin `Origin`, and is audited like the Discord one, with `"via": "admin"`. The first PR
  is read-only; Ack and notices follow as separate PRs.
- **Discord's role and authentik's groups are two doors to the same writes.** Whoever holds the
  Platform role in Discord should be in the operator group in authentik, and the other way round.
  Plumb can't check that; the threat model lists it.

**Consequences:** one new secret (the OIDC client secret, owner Mike, rotated in authentik). The
threat model gains the sign-in flow and the admin listener. The cluster needs an authentik
OAuth2 provider and application for Plumb, an internal route to `:8082`, and a NetworkPolicy so
only the internal ingress reaches that port; that is a separate infra change. Audit lines shown in
the panel are only those since the last start; the container log stays the record.
