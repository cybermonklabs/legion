# NATS authorization

[Envoy infrastructure](../README.md) · [Permission sets](nats-permissions.md#permission-sets)

`core.Authorization` is a NATS server's nkey authorization: the users it knows by public key, what
each may publish and subscribe to, the user a client presenting no credential becomes, and, with
a callout, the auth service that admits every
other client. A NATS server's configuration is rendered from it, so it holds public keys only.
`aws:NatsService` takes it as its `authorization` input, an `aws:Authorization` of `aws:User`s,
with the properties below; `envoy-infra render nats-start-script` reads the same from its file,
keyed the same way. A user's `publish` and `subscribe` are each a `nats:Rules`, the one rules type
every NATS component takes, whatever its cloud: `nats.RulesArgs` in the Python and Go SDKs; the
callout is a `nats:AuthCallout` alike. `gcp:NatsHub` and `gcp:ClusteredNatsHub` render their
server's from their `users`, `listener` and `sessionUser`, with `authCallout` and
`privateProjects` as `callout` and `privateProjects` (see
[The hub's users](nats-hub.md#the-hubs-users) and
[The auth service](nats-hub.md#the-auth-service)). A hub's own listener stays beside
`authCallout`. With a seed it connects as a user whose seed the hub stores, so its key is in
`auth_users` and it never reaches the auth service, and `privateProjects` refuses it, as every
user but the service's. `gcp:ClusteredNatsHub`'s listener with `natsAudience` connects through the
auth service instead, by a projected token of its own ServiceAccount, so the hub renders no user
for it, `auth_users` holds no key of it, and `privateProjects` has no user of it to refuse
([The session listener](clustered-nats-hub.md#the-session-listener)). With `privateProjects`, a hub also refuses an
`authCallout.serviceUser` that names an entry of `users` other than a `permissions` entry
(`privateProjects: authCallout.serviceUser "<name>" names users[<i>], a
<machineId|listenerMachineId|dispatchMachineId|daemon|clickHouse> user, whose seed its client stores; the auth
service connects as a permissions user of its own`). `host:Listener` runs no NATS server and takes
none.

| Input | What it is |
| --- | --- |
| `users[].name` | The user's name: lowercase letters, digits and hyphens, 1 to 48 characters, starting and ending with a letter or digit. |
| `users[].nkey` | The user's public key, `U` and 55 more characters, as `envoy-infra seed generate` prints it. Empty for a pending user. |
| `users[].publish`, `users[].subscribe` | Each an `allow` list and an optional `deny` list of subject patterns. A subscribe `allow` entry may instead be `<subject> <queue>`, which scopes it to that queue group. |
| `users[].hasSeed` | The consumer stores a seed for this user. |
| `users[].clickHouse` | Optional: the user is the event store's reader, Redpanda Connect, which `envoy-infra:aws:EventStore` runs with its seed from `natsSeedSecretArn`. Its rules are `core.ClickHousePermissions()` (`natsgrant.ClickHouse`): the info, pull and acknowledgement of the durables `clickhouse-notifications` and `clickhouse-ci`, and `_INBOX.>`. It needs `nkey` and takes neither `publish` nor `subscribe`. |
| `noAuthUser` | Optional: the name of a keyed user without a seed, whom a client presenting no credential becomes. |
| `callout.issuer` | With a callout: the public key of the account, `A` and 55 more characters, whose seed signs the auth service's answers. The server admits only a user whose JWT that key issued. |
| `callout.xkey` | With a callout: a curve public key, `X` and 55 more characters. The server seals each request to the auth service with it, so only the service reads a client's token. Required: without it nats-server sends each connecting client's token to the auth service unsealed, on `$SYS.REQ.USER.AUTH`. |
| `callout.serviceUser` | With a callout: the name of the keyed user the auth service connects as. |
| `privateProjects` | Optional: the deployment may make a Dispatch project private, as its own requirement for private projects asks. It needs `callout`, no user but the auth service's, and that user granted no more than the auth service's grant. |

A user with no `nkey` is pending: it stands for a seed whose key the server is not told yet, such
as one whose secret is declared but not yet written. It needs `hasSeed`, takes no rules and is not
rendered.

An authorization is refused, with an error naming the field and, for a user's field, the user as
`users[<index>] "<name>"`, when it has:

- a name, an `allow` or `deny` entry (a queue group included) or a `noAuthUser` that holds an nkey
  seed, in any spelling listed under [What `check` and `verify` print](nats-seeds.md#what-check-and-verify-print). This is checked first, and
  the error names the field by its path and never the value, as `users[0] "example-listener":
  publish.allow[1] holds an nkey seed (not echoed)`, or `users[0]: name holds …` for a name: every
  other refusal quotes a name or an entry, and the block writes them;
- no users, or only pending ones: nats-server reads an authorization block with no users as no
  authentication at all;
- a name that is not of the form above, or a name or a key two users share;
- a pending user without `hasSeed`, or with `publish` or `subscribe`;
- a keyed user without `publish` or without `subscribe`, but a `clickHouse` user, whose grant they
  are; a `clickHouse` user with either, or without `nkey` (`users[<index>].publish`,
  `.subscribe` or `.nkey`);
- an `nkey` that is not a user public key: `U` and 55 base32 characters, whose bytes are the user
  prefix, the key and a valid CRC-16 checksum. A seed given there is refused too;
- an empty `allow`: nats-server reads an empty subscribe allow list as no restriction. Write
  `[">"]` to mean everything;
- an entry that is neither a subject pattern nor `<subject> <queue>`. A pattern is dot-separated
  tokens, none empty, with `*` and `>` only as whole tokens and `>` only last, and no whitespace
  or control character anywhere;
- a `<subject> <queue>` entry under `publish`, since a queue group scopes only subscriptions;
- a `<subject> <queue>` entry in `subscribe.deny`, which nats-server before 2.15 enforces more
  loosely than it reads: beside a plain deny of the same subject it re-allows every other queue
  group, and alone it misses a wildcard subscription that covers its subject. Deny the plain
  subject, or narrow `subscribe.allow`;
- a `noAuthUser` that names no user, a pending user or a user with `hasSeed`;
- a `callout.issuer`, `callout.xkey` or `callout.serviceUser` that holds an nkey seed, checked with
  the names and entries above and refused the same way, as `callout.issuer holds an nkey seed (not
  echoed)`;
- a `callout.issuer` that is not an account public key, or a `callout.xkey` that is not a curve
  public key: each is checked as a user's `nkey` is, and neither is quoted;
- a callout without `callout.xkey` (`callout.xkey is required: without it nats-server sends each
  connecting client's token to the auth service unsealed, on $SYS.REQ.USER.AUTH`);
- a `callout.serviceUser` that names no keyed user, or that names the `noAuthUser`, as whom a client
  presenting no credential would answer every other client's authorization;
- `privateProjects` without `callout`; beside a `noAuthUser` (`privateProjects: users[<i>] "<name>"
  is noAuthUser: a client presenting no credential would become it while a project is private`);
  beside any user but `callout.serviceUser`, a pending one included (`privateProjects: users[<i>]
  "<name>": a stored client seed while a project is private`, or `a static client user` for one
  without `hasSeed`); or with a `callout.serviceUser` granted more than the auth service's own
  grant, which subscribes `$SYS.REQ.USER.AUTH`, alone or with a queue group, and publishes only its
  replies, under `$SYS._INBOX.`: a subscribe `allow` entry other than those, or a publish `allow`
  entry not under `$SYS._INBOX.`, is refused (`privateProjects: callout.serviceUser "<name>":
  <publish|subscribe>.allow[<i>] "<entry>" is wider than the auth service's grant, which subscribes
  $SYS.REQ.USER.AUTH and publishes only its replies under $SYS._INBOX.; with a wider grant the
  service user is a client that connects past the auth service`). While a project is private,
  every client connects through the auth service, which gives each connection only what its
  token's projects allow, so the server keeps no user a client could become or authenticate as
  past it.

Each refusal of the callout is a `core.InputError` naming `callout`, except the refusal of a seed in
one of its fields, and each of `privateProjects` one naming `privateProjects`, so a component that
carries them under its own names, as the hubs' `authCallout`, names its own input.

`Render` writes the header lines it is given, each as a `# ` comment, which may not hold a line
break or an nkey seed. Then comes the block: a comment naming each keyed user, in order, and
the user as one JSON object, with keys sorted, non-ASCII characters as they are, and `deny` only
when it names an entry. With a callout, one block follows the users inside the authorization
block:

```text
  auth_callout {
    issuer: "A…"
    auth_users: ["U…", "U…"]
    xkey: "X…"
  }
```

`issuer` and `xkey` are the callout's. `auth_users` is the key of every keyed user, in order, and
is never given: the server sends a keyed user it does not list to the auth service, even one whose
nkey signature is valid, and the auth service knows no static client.
The authorization block sets `timeout: 2`, so the server waits at most 2 s for the auth service's answer to a client.
The explicit value keeps that bound when the client port uses TLS, whose implicit authorization timeout is the TLS timeout plus one second.
Within that bound the auth service must answer within 1.5 s.
A longer timeout would not give older Go clients longer: the server sends a client its
first PING after 2 s plus up to 20% (nats-server's server/client.go `setFirstPingTimer`), even
while the client's CONNECT still waits for the callout, and a Go client (nats.go) reads anything
but PONG there as an error, `nats: expected 'PONG', got 'PING'`, so it fails at about 2 s whatever
the timeout. No nats-server 2.15.1 setting delays that first PING past 2 s (a `ping_interval`
below 2 s moves it earlier). Measured on the hub's image of that time (nats-server 2.15.1, nats.go v1.53.1):
under an authorization timeout of 5 s, an answer after 3.5 s failed the client at 2.1 s. The
TypeScript client the plugins use (nats.js 3.5.0) waits that PING out: a stand-in server that sent a
PING at 2.1 s and its answer at 3.5 s admitted it then, and it was admitted on answers at 1.0 s and
1.8 s too, while on nats-server 2.15.1 nats.go was admitted at 1.0 s and 1.8 s and failed at 3.5 s. nats.go v1.55.0 and v1.56.0 still
reject an unexpected first protocol response during connection initialization (v1.55.0
`nats.go:2942-3306`). The nats.go this repository pins, v1.56.1-0.20261214110948-3817e088bf1f,
answers a PING that comes before the CONNECT's answer and keeps waiting (nats-io/nats.go#2301),
but a Go client built on an earlier nats.go still fails at about 2 s. So the
1.5 s budget is the Go client's. Without a callout the text is byte for byte what it was before callouts existed. With a
`noAuthUser`, `no_auth_user` follows the authorization block, naming that user's key.

With a callout and `StreamsOperatorMade` (the field `gcp:ClusteredNatsHub` sets from its `streamsOperatorMade` input), every keyed user but the auth service's is rendered as the auth service answers a client (`natsgrant.ForCallout`): an allow entry a stream create, update, delete or restore contains is not written, and a wider entry that reaches one, such as `$JS.API.>`, stays beside a `deny` of each call it reaches.
A user that would then publish nothing is refused by name, since nats-server reads an empty allow list as every subject.
So no static user beside such a callout makes, changes or removes a stream, and every stream is the operator's to make ([`envoy-infra streams`](writer-hold.md#envoy-infra-streams)).
Without a callout, or with `StreamsOperatorMade` false, every user is written exactly as it is given, byte for byte as before the narrowing existed.
`envoy-infra render nats-start-script` never reads the field from its JSON input, and neither it, `aws:NatsService` nor `gcp:NatsHub` has such an input, so none of them narrows a user.

With a callout, the text then ends with three top-level lines, after the authorization block and
after `no_auth_user`, and beside `privateProjects` with two more after them (below). Without a
callout, none of them is rendered.

```text
# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s
ping_interval: "20s"
ping_max: 2
```

A replica of the auth service that hangs keeps its place in the callout's queue group until the
server closes its connection, and each client the server sends to it meanwhile is refused.
nats-server v2.15.1 closes it from the connection's ping timer (server/client.go
`processPingTimer`, `:5943-6001`), which fires every `ping_interval`. For a client, the server
skips the PING if it read messages, subscriptions or a client PING within the interval
(`:5970-5978`, `:1684-1688`, `:2814-2818`); a PONG does not count. It also sends a PING until it has
measured the client's round trip, and once an hour after that (`:5966`, `const.go:224`). The tick
closes the connection as "Stale Connection" when one more PING would exceed `ping_max`
(`:5983-5993`), and the replica's queue subscription goes with it. So a hung replica leaves the
queue group 40 to 80 s after it hangs: after 2 to 3 intervals if it sent nothing in the interval
before, after 3 to 4 if it sent data up to the hang. Under nats-server's defaults (`ping_interval`
2 minutes, `ping_max` 2: `const.go:120-123`) it is 4 to 8 minutes. `core/nats_ping_live_test.go`
measures it on the nats-server 2.15.4 that `packages/envoy/infra/go.mod` links, with the control that under the
defaults the hung replica keeps its place and clients are refused. The ping is the hub's
backstop for a replica that stops reading its connection, because its process froze or
its node lost its network. The auth service must give the auth service a liveness probe
that restarts a replica whose process stops answering, which acts in seconds. A liveness
probe does nothing when a replica's node loses its network: then only these lines act, in
40 to 80 s. The lines do not catch a replica whose request handler deadlocks while its
process runs, since nats.go answers a PING from its read loop (nats.go v1.55.0 `processPing`,
called at `nats.go:4278`, from `parser.go:324`). Neither the ping nor the pod's readiness takes such a replica out of the queue
group: a queue subscriber leaves the group only when the service itself unsubscribes or closes its
connection, so the auth service must do that when its handler stops answering.

The two options apply to every client connection on the server. A client whose event loop blocks,
or whose link stalls, keeps its connection through any stall shorter than 40 s, and is closed as
stale after one longer than 40 to 80 s; under the defaults, 4 to 8 minutes (the same test file
keeps a client through a 15 s stall). envoy-client's settings read no longer blocks: a `!` token
command runs while the client's event loop goes on serving (`runCommand` in
`packages/envoy-client/src/envoy-config.ts`). A client that sends nothing for
a whole 20 s interval while the server's queue to it takes more than about 40 to 60 s to drain is
closed as stale 40 to 60 s in, where under the defaults the server kept it 4 to 6 minutes; no hub
client is known to read that slowly. All in-cluster sessions reach
the hub through one bridge pod, so a stall of that pod longer than 40 s closes every idle session
at once. Each reconnects. Core messages published in the gap are lost. The relay redelivers from
its acknowledgement floor. While a session is away, a `connected_only` send is refused with 409.

Three clients ping the server every 1 s: the Legion daemon, on every connection its `Connect` opens
(`packages/daemon/internal/natsauth/natsauth.go`, `detectSilentCuts`), and Dispatch's server and the
session listener's stream connection, through `bus.WithSilentCutDetection`
(`packages/envoy/internal/bus/nats.go`), which Dispatch sets in `serverBus`
(`packages/envoy/cmd/dispatch/startup_message_bus.go`) and the listener in `listenerStreamOptions`
(`packages/envoy/cmd/listener/main.go`). The TypeScript plugins ping every 10 s
(`packages/envoy-client/src/nats-connection.ts`, `NATS_PING_INTERVAL_MS`). Each client PING sets
the server's `lastIn`, so while these connections are up the server skips the 20 s PING. The 1 s
ping is opt-in: the listener's role-lane connection (`bus.ConnectRoleLane`, opened in the
listener's `main.go`) and session-consumer connection (`bus.ConnectSessionConsumers`, opened in
`connectSessionDelivery`, `packages/envoy/cmd/listener/session_delivery.go`) and other Go clients
keep nats.go's 2-minute default, so the server pings each of them when it is idle for a whole
interval: `envoy-mcp` (`main` in `packages/envoy/cmd/mcp/main.go`), `natstail` (`tail` in
`packages/envoy/cmd/natstail/main.go`) and Dispatch's `redeliver-webhooks` (`redeliverWebhooks` in
`packages/envoy/cmd/dispatch/redeliver.go`). Apart from that, the server pings every client
once an hour to measure the round trip (`client.go:5966`, `const.go:224`). An idle client
exchanges a PING and a PONG every 20 s instead of every 2 minutes: about 600 B/s of payload for
1,000 idle clients.
Each PING and each PONG travels in its own TCP segment with 40 to 52 B of headers, plus the PONG's
ACK, and over the tailnet WireGuard adds about 60 B per packet. On the wire that is about 14 to 29
times the payload: about 8 to 17 KB/s. The first PING to a new client stays at 2 s
(`client.go:7128-7142`, `server.go:60` `firstClientPingInterval`), so the answer budget above is
unchanged.

Beside `privateProjects`, with no `accountLayout`, the server tag's two lines follow the ping lines
and end the text:

```text
# this hub is rendered with privateProjects: nats-server names this tag in each authorization request it sends the auth service
server_tags: ["envoy-private-projects"]
```

nats-server v2.15.4 copies its tags into every authorization request it sends the auth service
(`server/auth_callout.go:535-536`). The request's server claim also carries the server's name, host,
id, version, cluster and xkey, and none of those says how the hub was rendered, so the tag,
`natsgrant.PrivateProjectsServerTag`, is how a request can show that its hub was rendered with
`privateProjects`. The auth service does not read it yet: its private-hub admission, which is to
admit Dispatch's hub-admission proof, and a listener only in required privacy mode, only on a
request that carries the tag, is later work. The comment line says only what the tag is, so it
stays true then. With `accountLayout` the layout step's lines end the text in their place: the
step's tag `envoy-layout-<step>` in one `server_tags` line, beside `envoy-private-projects` with
`privateProjects` ([The account layout](nats-hub.md#the-account-layout)). With neither, no
line holds `server_tags`.
`core/nats_server_tags_test.go` reads the tag off a request an in-process server sends.

`core.Authorization.CalloutLines()` holds the callout's pod-roll lines: the `auth_callout` block,
the ping lines and the server tags' lines, `privateProjects`' and the layout step's, or `""` without a callout.
It excludes the reloadable `authorization.timeout` line.
`gcp:ClusteredNatsHub` reloads that line without rolling its pods or closing established connections.
Its write deadline remains 10 seconds, with no `write_deadline` or `write_timeout` in the render.
`gcp:NatsHub` embeds the configuration in its VM's user data, so a text change still replaces its instance template.
`gcp:ClusteredNatsHub` rolls its pods when the pod-roll lines change, so that each server takes a
change at one known moment, its restart, after the chart's ConfigMap is applied.
nats-server also
reloads `server_tags`, so a change of the tags alone reaches a pod by its reloader before the roll
restarts it, when the kubelet updates the mounted file, which nothing orders. A callout connection
keeps the grant the auth service gave it across a reload: nats-server 2.15.4 closes it only when
its account is gone from the new configuration, or when the reload changes a callout input, one
that decides which clients go to the callout, such as the server tags, and each connection it
closes reconnects through the callout
([A reload, not a replacement](nats-hub.md#a-reload-not-a-replacement) lists the inputs).
Beside a callout the hub keeps its routes' own ping at 30 s, since the top-level `ping_interval`
also governs routes ([routes](nats-hub.md#two-ports-guarded-by-the-networkpolicy-alone-unless-routeauthorization-has-reached-authorization)).

For three keyed users, a pending `example-pending` and `noAuthUser` `example-fallback`, `core`'s
tests pin this text:

```text
# Rendered by envoy-infra from placeholder inputs.
# Public keys only.
authorization {
  users: [
    # example-listener
    {"nkey": "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", "permissions": {"publish": {"allow": ["envoy.example.>"], "deny": ["envoy.example.private"]}, "subscribe": {"allow": ["_INBOX.>", "notifications.café.>"]}}}
    # example-daemon
    {"nkey": "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", "permissions": {"publish": {"allow": ["$JS.API.>"]}, "subscribe": {"allow": ["_INBOX.>", "legion.work workers"]}}}
    # example-fallback
    {"nkey": "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", "permissions": {"publish": {"allow": [">"]}, "subscribe": {"allow": [">"]}}}
  ]
}
# example-fallback: a client presenting no credential becomes this user
no_auth_user: "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD"
```

`StartScript` wraps that text in the `sh -c` script a NATS container runs: it writes the text to a
path and execs `nats-server --config <path>` with the server's own arguments. It refuses a path or
an argument that holds an nkey seed, which the script would carry, naming it and never the
value, and an argument that sets `-c`, `-config`, `-user`, `-pass`, `-auth`, `-cluster`,
`-cluster_listen` or `-routes` (with one dash or two, and with or without `=`), naming its index:
nats-server takes the last value of a flag, so a later `-c` would load another file in place of
the rendered one; `-user`, `-pass` and `-auth` would add a credential beside its nkey users; and
the rendered block has no cluster authorization, so a route the last three open or solicit would
be unauthenticated, and a server routed to it would see every message its users publish. With
`privateProjects`, the written text ends with a comment and `http: "127.0.0.1:0"`, which binds
nats-server's monitoring to loopback: the `http` key sets the monitoring host, which no flag sets,
so a server argument's `-m` or `--http_port` opens monitoring on its port, on `127.0.0.1` alone,
and port 0 opens no listener where no argument opens one (nats-server v2.15.1 `server/opts.go`
1278-1286, 5987-5989 and 6068-6070; `server/server.go` 3060 and 3150). The hubs write no such line,
since their monitoring answers health checks from outside the server, which their own rules bound.
Each of its refusals of an input is a `core.InputError` naming the input it refuses: `authorization`,
`configPath`, `serverArgs` or `configHeader`.
A generated text that the closed-limit check below refuses is a `core.RenderedHubConfigError` instead.

Every generated hub configuration must keep `max_closed_clients` at 10000, the pinned server's default.
The final authorization render, start script and clustered chart ConfigMap data are checked before use.
An explicit different value or an unreadable setting is a generated-configuration fault, not a refused user input: a `core.RenderedHubConfigError`.
The check reads the text through `natslayout.PrepareConf`, which accepts only the forms the renders and the bundled chart write and refuses any other construct, naming it and its line.
The check resolves only the chart's fixed `auth.conf` include in memory and uses local validation bindings for its generated server-name and route references.
It reads no included file or process environment and never changes the configuration sent to the server.
