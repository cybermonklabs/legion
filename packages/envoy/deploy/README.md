# Deploy

## Image

`ENVOY_IMAGE_TAG` has no Compose default. `scripts/up-listener.sh` and
`scripts/up-dispatch.sh` set it to `local` for a checkout build. A host synced
without the Dockerfile must set a published image tag and pull it:

```bash
export ENVOY_IMAGE_TAG=<sha-or-release-tag>
docker compose -f compose/dispatch.compose.yml pull
docker compose -f compose/dispatch.compose.yml up -d
```

## Auto-deployer

The deployer accepts `DATABASE_URL` in exactly one form, and refuses every other
before anything runs, with a log line that points here and never prints the URL:

```text
postgres[ql]://<user>[:<password>]@<host>[:<port>]/<database>[?<key>=<value>[&<key>=<value>]…]
```

- `<user>`, `<database>` and each `<value>` are ASCII letters, digits, `.`, `_` and `-`.
- `<password>` is ASCII letters, digits, `.`, `_`, `~` and `-`, and percent-escapes.
  So a password's `@ : / ? # [ ]`, `%`, a space and any other character, non-ASCII
  included, must be percent-encoded (`%40 %3A %2F %3F %23 %5B %5D %25 %20`).
  `%00` is refused, and the decoded password must be valid UTF-8: Docker rewrites
  other bytes on their way to the clients.
- `<host>` is dot-separated labels of ASCII letters, digits and hyphens, none empty
  and none starting or ending with a hyphen: a host name or an IPv4 address. No
  brackets or IPv6 literal, no second host, no socket path.
- `<port>` is 1 to 65535.
- `<key>` is `sslmode`, `connect_timeout` or `application_name`. A password in the
  query is refused, under any spelling.

The deployer checks the form with the ASCII ranges whatever the machine's locale.
In that form the deployer, libpq and Dispatch's driver (pgx) all read the same
password from the same place, so the deployer can be sure it hands that password
to its clients as `PGPASSWORD` alone. `compose/dispatch.env.example`'s URL is in it.

## Listener settings

| Var | Required | Notes |
| --- | --- | --- |
| `ENVOY_NO_SESSION_CONSUMER_GRANT` | no | `true` for a listener whose NATS user holds none of the session consumers' calls and no read of their selection bucket, as Dispatch's user (`natsgrant.Dispatch`) holds none; `false`, empty or unset otherwise, and any other value refuses startup naming the variable. Such a listener sends none of those calls, each of which its hub would refuse and both sides would log at ERROR: it answers every registration `503 no_grant` with no call, runs no takeover pass, holds no copy for a session's consumer, sends no request for ClickHouse's durable, deletes no consumer of a session its reaper takes (it still deletes the session's record), relays no session and lists no consumers when it gains its durable binding, writes no session's consumer filter after an unsubscribe or a role takeover (answering as a refused write answers), and reads no cutover marker at its start or at a reconnect, running fixed names as a refused read would have it. A role claim through it keeps the machine the session's record names and writes that machine on its interest row too, so the session's own listener goes on relaying it and holding its messages. It reads no list of private projects either, so it may take no broker token. `ENVOY_CONSUMER_NAMES=fresh`, `ENVOY_EDGE_PROJECTS` and `ENVOY_AGENT_SECRETS_URL` beside it each refuse startup naming both variables. Set it only while the user's grant holds none of those calls: a grant that gains the bucket's read, as Dispatch's fresh-names change gives Dispatch's user, needs the marker read, so that change unsets it. `gcp:Dispatch` renders it on the dispatch-listener. A listener build older than the variable ignores it. |
| `ENVOY_TRUSTED_PROXY_RANGES` | no | Comma-separated CIDRs of the proxies whose `X-Forwarded-For` the listener reads its caller from, such as an internal Application Load Balancer's proxy-only subnet; each is written as the network it names, none is `/0` and none is an IPv4-mapped IPv6 prefix, or the listener refuses to start, naming the entry's position. From a peer in them, the caller is the second-to-last entry of the one `X-Forwarded-For` line, the client the proxy appended, an IPv6 client by its /64; entries left of it choose nothing. That address is the caller record's `peer` and the broker-token check's per-address bucket. A `/v1` request from such a peer without that line gets `400`, logged as `listener: request from a forwarding proxy without the address it forwards`. A `/v1` request from such a peer without a broker token that verifies (no credential, the `ENVOY_API_TOKEN` bearer, an identity token, or a broker token the broker refuses) gets `401`, counted in `envoy_listener_proxy_refusals_total{path}` and logged as `listener: request through a trusted proxy without a broker token` with its forwarded `caller`, the class it `presented` and the `reason`, since every machine that reaches the proxy reaches the listener through it; a peer outside the ranges is served as before. A body-less request from such a peer that a route answers `503` gets its DPoP proof back, so the balancer's one retry of it is served. Unset, a listener that is no edge trusts no proxy, and every caller is its connection's address or, on `ENVOY_PROXY_PORT`, the one that the PROXY header names; an edge listener (`ENVOY_EDGE_PROJECTS`) trusts Google's front ends whether this is set or not. The boot line `listener API forwarding proxies:` names the ranges read. Every listener keeps an idle client connection open for 650 seconds, above the 600 seconds such a balancer keeps one to a backend. |

## Recreating a listener's durable

This procedure holds in the fixed naming mode alone: `ENVOY_CONSUMER_NAMES` unset or `fixed`. In
the fresh mode the durable is `listener-<machine id>~<random>`, and its record in the KV bucket
`envoy_session_consumers` names it ([the consumer names' record](../consumernames/README.md#the-record)).
No consumer named `listener-<machine id>` exists there, and a consumer added under that name is
one the listener never reads. In the fresh mode the durable changes only through its record, by
the operator's recovery inside a writer hold
([`consumernames/README.md`](../consumernames/README.md#recovery)).

Each listener reads the `ENVOY_NOTIFICATIONS` stream through one durable consumer of its machine,
`listener-<machine id>` (`bus.ListenerDurable`). A space in the machine id becomes `-`. Each other
character that NATS refuses in a consumer name is escaped as `%` and its byte in two upper-case hex
digits: `host.example.internal` names `listener-host%2Eexample%2Einternal`. Use the name that the
listener's error gives.

To keep the durable's cursor, recreate it from its own config at one past its ack floor. Do it
while no listener runs for that machine. A listener that reads the durable between the delete and
the add, at its start or in its self-health rebuild, creates it again at deliver policy `new`
before the add can recreate it at its cursor.

For a `listener`, `webhook-listener` or `edge-listener` machine, use that machine's own listener credential.
It keeps the create and delete of its own durable; another machine's credential and the operator's credential are denied both.
For an edge machine, pass `--inbox-prefix` to every `nats` command with the value returned by `natsgrant.EdgeInboxPrefix(<machine id>)`: `_INBOX_envoy_edge_` followed by the machine id in the listener's spelling, including `%2E` for each dot.
The listener beside Dispatch cannot use this procedure yet: its Dispatch credential holds no delete of its durable, and no other grant authorizes that delete.
That delete is refused until a later release gives Dispatch's grant the delete of its own listener's durable.

```bash
d='listener-<machine id>'
nats consumer info ENVOY_NOTIFICATIONS "$d" --json > "$d.json"
jq '(.ack_floor.stream_seq + 1) as $next | .config | del(.idle_heartbeat, .flow_control) | .ack_policy = "explicit" | .deliver_policy = "by_start_sequence" | .opt_start_seq = $next' "$d.json" > "$d.recreate.json"
nats consumer rm ENVOY_NOTIFICATIONS "$d" -f
nats consumer add ENVOY_NOTIFICATIONS --config "$d.recreate.json"
```

The listener's next start applies the rest of its consumer policy to the recreated durable (its
filter subjects, ack wait, max ack pending, max deliver and inactive threshold) and binds it. It
keeps the durable's start. The durable then delivers again each message past the ack floor that
the old durable had acknowledged out of order.

## Dispatch's identity at the Envoy listener

- **On Google Cloud:** set Dispatch's `ENVOY_ACCOUNT_GOOGLE_AUDIENCE` to the listener's
  `ENVOY_OIDC_GOOGLE_AUDIENCE`, put the address of Dispatch's VM service account in the listener's
  `ENVOY_OIDC_GOOGLE_ACCOUNTS`, and set the listener's `ENVOY_DISPATCH_PRINCIPAL` to that address.
- **Elsewhere:** give Dispatch a service-account token from an issuer the listener verifies
  (`ENVOY_OIDC_ISSUER` and `ENVOY_OIDC_AUDIENCE`), in the file `ENVOY_ACCOUNT_TOKEN_FILE` names,
  rewritten in place before it expires (the compose file binds that one file, which keeps the file
  it found at start, so a writer that replaces it by rename needs the container restarted), and set
  the listener's `ENVOY_DISPATCH_PRINCIPAL` to its subject (`system:serviceaccount:<namespace>:<name>`
  for a Kubernetes token).

## Dispatch's NATS credential

Set `DISPATCH_NATS_TOKEN_DIR` in `compose/.env` when Dispatch's hub admits its clients through the auth service.
Where `NATS_URLS` names no user, Dispatch then connects as the user `service` and presents a platform identity token, which the auth service verifies as it verifies every service's token.
An issuer that the hub's auth service trusts writes the token, and the broker's `BROKER_NATS_SERVICES` names Dispatch's principal.

- `DISPATCH_NATS_TOKEN_DIR` is the host directory that holds the token, as the file `token`.
  Compose binds the directory read-only at `/run/dispatch-nats` and sets Dispatch's `NATS_SERVICE_TOKEN_FILE` to `/run/dispatch-nats/token`.
  The directory is Dispatch's alone: it holds only `token` and the writer's temporary files.
  A relative value is resolved from the compose file's directory, `compose/`, as Compose resolves it, in whichever directory the command runs.

- The image's user `envoy` has no fixed uid, and its uid can change with the image's base, so the token's directory and the file are readable by every user: the file at mode 0644, as Kubernetes projects a token, and the directory, with every directory under it, at mode 0755, since the bind's target takes its permissions.
  A directory above the token's directory is closed to other users of the host, since that directory is what keeps them from the token; the container sees only the directory it binds.
  `scripts/up-dispatch.sh` and the auto-deployer check that some directory above the token's directory, on its real path, has no search (`x`) bit for other users.
  They read mode bits only, so a group or ACL grant is not seen: when the writer and the user who starts Dispatch differ, open that directory to them through a group that holds only those two users.
  They judge this host's mode bits only: not the file system of a Docker daemon elsewhere (a remote `DOCKER_HOST`, a context in a VM, a deployer in a mount namespace of its own), not SELinux labels or ACL entries that deny what the mode bits allow, and not an `envoy` uid or gid that is also the token's owner or group on the host; in those cases Dispatch refuses at start only a token it cannot read or finds empty.
  Every link under the token's directory has a relative target with no `..` component, as kubelet's `token -> ..data/token` and `..data -> ..<timestamp>` do.
  In the container the directory sits at another path, so a link with an absolute target, even one into the directory on the host, or with a `..` component can resolve there to nothing or to something else; with no such link, the host resolves `token` as the container does.

- `scripts/up-dispatch.sh` and the auto-deployer refuse, before they start or back up anything, a `DISPATCH_NATS_TOKEN_DIR` that names no existing directory, that has no directory above it closed to other users, that holds a link whose target is absolute or has a `..` component or a directory another user cannot list or enter, whose `token`, as the host resolves it, is missing, empty or not readable by every user, or that the user who runs the script cannot list, stat or read in full.
  They read no file but `token`, so a writer's temporary file at mode 0600 does not stop a start.
  An error the check does not expect, or a check that takes more than 30 seconds, as on a hung network mount, refuses too.
  They name the setting and print no value of it: a pasted token would otherwise appear in Docker's bind error, and a Dispatch that cannot read its token refuses to start, as does the image a deploy would roll back to.
  A direct `docker compose -f compose/dispatch.compose.yml up -d` runs no such check: a value pasted in place of the directory then appears in Docker's "bind source path does not exist" error and in `docker compose config`.
  `ENVOY_ACCOUNT_TOKEN_FILE` has the same exposure.
