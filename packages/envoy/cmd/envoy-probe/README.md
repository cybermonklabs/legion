# envoy-probe

Its target listener and hub are settings, so it runs against any cluster.

The envoy image carries it as `/usr/local/bin/envoy-probe`.
`go build ./cmd/envoy-probe` from `packages/envoy` builds it; package `probe` is its logic.

## Settings

Every setting is a variable of its environment; the probe takes no command-line argument.

| Variable | Meaning |
| --- | --- |
| `ENVOY_PROBE_LISTENER_URL` | Required. The target listener's base URL, `http` or `https`, which serves `/v1`. |
| `NATS_URLS` | Required. The target hub's NATS URLs, comma separated. |
| `ENVOY_PROBE_SESSION_ID` | Required. The probe's own session: it registers, holds `ENVOY_PROBE_ROLE` and receives every probe message. |
| `ENVOY_PROBE_SENDER_ID` | Required, and not `ENVOY_PROBE_SESSION_ID`. The second session the probe sends each message as. |
| `ENVOY_PROBE_ROLE` | Required. The role the session claims, a role a claim can take (`^[a-z0-9][a-z0-9_-]*$`, after its project and a dot when it names one). |
| `ENVOY_PROBE_INTERVAL` | How often each path is sent, a Go duration. Default `15s`. |
| `ENVOY_PROBE_RECEIPT_BOUND` | How long after its send a message with no receipt is overdue, a Go duration. Default `60s`. |
| `ENVOY_PROBE_METRICS_ADDR` | Required. The address `/metrics` is served on, such as `:9090`; port 0 binds a port of the system's choosing, which the probe writes. |
| `ENVOY_PROBE_TOKEN_FILE` | The file holding a bearer the listener admits (its `ENVOY_API_TOKEN`), presented by both sessions and read again for each request. Unset, each session presents a broker session credential instead. |
| `ENVOY_PROBE_CONTROL_ADDR` | The observation build's control server, a loopback address; every other build refuses it at the start. |

A session id must be one a session consumer can be named for: no `.`, `*`, `>`, `/`, `\` or white space.
Settings parsing and refused observation settings end the probe at once, exit 2, with a line on standard error naming the setting.
Runtime setup failures, including an unreadable token file, a socket that cannot bind or NATS setup that fails, exit 1.

### The listener's credential

With `ENVOY_PROBE_TOKEN_FILE`, both sessions present that bearer, as `Authorization: Bearer`.

Without it, each session presents a broker access token of its own, traded at the secrets broker as every Go client of the broker trades (`internal/cipherclient`): the broker `AGENT_SECRETS_URL` names, the machine identity `AGENT_SECRETS_MACHINE_IDENTITY` and its own variables name, and the projects of `AGENT_SECRETS_PROJECTS`.
Each session trades under a key the probe makes for it at its start, for the session id its setting names, which wins over `AGENT_SECRETS_SESSION`, and presents its token with a DPoP proof of that key.
The probe makes each session's first trade at its start and exits 1 when either fails.

A broker token names one session, and the listener refuses a request that acts as another (`cmd/listener/brokerauth.go`, `sessionNotBound`), so the two sessions need two tokens.
Before a deployment runs the probe this way, its broker must admit both session ids for the machine identity the probe proves, each under a key the probe made at its own start: a pod whose broker binds a pod session to the one key its registration names (`AGENT_SECRETS_KEY_DIR`) admits neither, so such a pod registers both sessions with the broker as sessions whose keys their trade names, or gives the probe a token file instead.
A pod of an account whose `BROKER_EXCHANGE_JOB_ACCOUNTS` entry fixes both ids, joined by `>`, registers neither and trades for each of them.
The listener must take broker tokens itself: `ENVOY_AGENT_SECRETS_URL`, its own account and `ENVOY_PUBLIC_URL`, the origin the probe's URL names, since each proof is signed for the URL the probe calls.

### The hub's credential and reach

The probe dials the hub with `bus.Dial` (`internal/bus`), so the hub's rules are the bus's own:

- With `ENVOY_PROBE_TOKEN_FILE`, the probe connects as the NATS user its environment names, through the variables every bus client reads: `NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED`, or a service token, `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`, one identity alone; none set connects with no credential.
- Without it, the probe connects as its session, presenting the session's broker token and its proof (`natscred.Session`) to a hub whose auth service admits sessions, and renews it beside the connection; it reads none of those four variables then, set or not.
- A hub that is not this machine's is refused unless `ENVOY_ALLOW_REMOTE_NATS=1`, which a probe in a cluster sets for its hub, and `ENVOY_NATS_SOCKS5_PROXY` sends the connection through a proxy, which also needs `ENVOY_ALLOW_REMOTE_NATS=1`.
- A NATS URL the bus would read other than as written is refused before any dial; the connection reconnects for ever once it has connected.

A hub it cannot connect to within the bus's ten first tries ends the probe, exit 1.

## Series

Every series is by `path`, `direct` or `role`, with `other` for neither, which the probe never writes; every series of these lists is served from the start, at 0.

| Series | Type | Meaning |
| --- | --- | --- |
| `envoy_probe_last_send_timestamp_seconds` | gauge | The probe-clock time of the path's last accepted send, Unix seconds; 0 before the first. |
| `envoy_probe_oldest_unreceived_send_timestamp_seconds` | gauge | The send time of the path's oldest accepted message with no receipt; 0 when none. |
| `envoy_probe_overdue_messages_total` | counter | The path's accepted messages with no receipt the receipt bound after their send, each counted once. |
| `envoy_probe_overdue_messages` | gauge | The path's accepted messages overdue now; a late receipt lowers it. |
| `envoy_probe_send_to_receipt_seconds` | histogram | Each accepted message's time from send to receipt, on the probe's clock. |
| `envoy_probe_send_to_receipt_seconds_max` | gauge | The histogram's largest observation of the last 2 minutes, 0 when none. |
| `envoy_probe_sends_total` | counter | Each send, by `path` and `result`: `accepted`, `refused`, `failed`, or `other`. |
| `envoy_probe_duplicate_receipts_total` | counter | Copies of a message the probe had already received. |

`testdata/served-series.txt` lists each series' `# TYPE` line and the name and labels of each sample that carries labels, which `TestTheProbeServesEverySeriesOfItsList` holds equal to what the probe serves from its start and writes with `-update`; the alert rules' check (`packages/envoy/alerts/check`) reads each label matcher of `packages/envoy/alerts/delivery.rules.yaml` against it.

## Standard output

The probe writes one JSON object on a line of standard output for each event, and its log on standard error.
Each object has `event`; times are RFC 3339 on the probe's clock.

| `event` | Fields | When |
| --- | --- | --- |
| `listening` | `server` (`metrics` or `control`), `addr` | a server is bound; `addr` is the bound address, so port 0 can be named |
| `ready` | `session`, `sender`, `role` | both sessions registered and the role claim landed, once |
| `send` | `path`, `id`, `result`, `status`, `sent_at`, `detail` | each send was answered; `detail` is the listener's answer or the failure, for a send not accepted |
| `receipt` | `path`, `id`, `sent_at`, `at`, `seconds`, `overdue`, `source_session` | an accepted message's receipt was recorded |
| `overdue` | `path`, `id`, `sent_at`, `at` | an accepted message was counted overdue |
| `duplicate` | `path`, `id`, `source_session` | a copy of a received message arrived |
| `held` | `path`, `id`, `sent_at`, `at`, `copies` | the observation build's control holds a message's first frame; `at` is the age's moment for a hold to an age |
| `foreign` | `topic`, `source_session` | a frame of no message of this run was answered |

The probe exits 0 at SIGTERM or an interrupt.

## The observation build

The build tag `envoy_observation_test`, which only tests build (`clock_observation.go`), replaces the probe's clock with a `clocktest.Fake` that moves only through a control server, on the loopback address `ENVOY_PROBE_CONTROL_ADDR` names, port 0 allowed; it refuses any other address, and starts no probe without one.
The probe's sends, overdue scans, receipt ages, maximum gauge and the retries of a registration or claim that did not land run on that clock; its heartbeat registrations, the broker's proofs, NATS and every network deadline run on the real clock, so a clock held still never lets the sessions lapse.
Settings, credentials, registrations, the dial and `/metrics` run the same code as the normal build.
The normal build refuses `ENVOY_PROBE_CONTROL_ADDR` at its start, exit 2, and serves no `/test/` route.

The control routes, each taking and answering JSON:

| Route | Body | Answer |
| --- | --- | --- |
| `GET /test/clock` | | `{"now", "armed"}`: the clock's present and every deadline armed on it, earliest first: always the next overdue scan, a second on, and the next send, besides each held receipt's release |
| `POST /test/clock` | `{"advance": "15s"}` or `{"set": "<time>"}` | moves the clock, firing each timer due by then in deadline order, each second's overdue scan among them, and waiting for what each does, a send and its answer, an overdue count or a held receipt's release; then answers as `GET` does |
| `POST /test/sends` | `{"paused": true}` | pauses the sends, or resumes them with `false`: each interval passes with no send while paused; 204 |
| `POST /test/holds` | `{"paths": ["direct", "role"]}` | holds each path's frames of awaited messages unanswered and unrecorded, the newest copy of each kept; 204 |
| `POST /test/holds/release` | `{"paths": [...]}` | answers the newest held copy of each message held so, and records its receipt now; 204 |
| `POST /test/holds/next` | `{"path": "direct", "age": "58s"}` | holds the path's next receipt, with each later copy of its message, until the message is that old, then answers the newest copy and records the receipt at that moment; 204 |
| `POST /test/role` | `{"claim": false}` | releases the role claim through the listener (`POST /v1/interests/unsubscribe` of the role's topic as the claim's client instance), claiming it at no heartbeat after, or claims it again with `true`; 204, or 502 with the listener's answer |

A driver reads `armed` and moves the clock to a moment only once the timer it expects there is armed, and moves it on only once it has read the send, receipt or `held` line the last move made.
Clock readings across maximum-gauge observations and reads must be nondecreasing for the gauge's lifetime; reads discard expired samples too.
Set a unit test's initial epoch before its first observation or read, then use `Advance` or forward `Set` moves.
A running observation process uses its existing epoch or a later one: move `/test/clock` only forward.
A rewind neither resets the maximum nor recovers discarded history; use a fresh gauge or process for another scenario.

A test build can set two linker variables: `github.com/sjawhar/envoy/internal/metrics.maxWindowBuild`, the maximum gauge's window, and `github.com/sjawhar/envoy/cmd/envoy-probe/probe.heartbeatBuild`, the registrations' interval.
