# envoy-probe

The probe of Envoy's delivery.
It holds a test session of its own on a listener, as a session plugin does, and sends that session a direct message and a role message every interval, as a second session of its own.
For each path it serves on `/metrics` the time of its last accepted send, the send time of its oldest message with no receipt, the count of messages with no receipt the receipt bound after their send, judged by its own clock, and a send-to-receipt histogram.
Where its settings name one more session, it also holds that one on the native path, as an agent's program does with the library `nativeclient`, and serves since when the read service has not said that the session's presence stands.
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
| `ENVOY_PROBE_NATIVE_SESSION_ID` | The session the probe holds on the native path, a third id. Unset, the probe holds none, and serves, writes and logs nothing of it. It needs broker credentials, so it is refused beside `ENVOY_PROBE_TOKEN_FILE`. |
| `ENVOY_MACHINE_ID`, `ENVOY_MACHINE_LABEL` | The machine and its label in that session's presence, as an agent's plugin reads them. The machine is the host's name by default, and the label is left out. |
| `ENVOY_PROBE_CONTROL_ADDR` | The observation build's control server, a loopback address; every other build refuses it at the start. |

A session id must be one a session consumer can be named for: no `.`, `*`, `>`, `/`, `\` or white space.
The session on the native path has an id of at most 1,905 letters, digits, `-`, `_`, `=` and `/`, which is neither of the other two.
Settings parsing and refused observation settings end the probe at once, exit 2, with a line on standard error naming the setting.
Runtime setup failures, including an unreadable token file, a socket that cannot bind or NATS setup that fails, exit 1.

### The listener's credential

With `ENVOY_PROBE_TOKEN_FILE`, both sessions present that bearer, as `Authorization: Bearer`.

Without it, each session presents a broker access token of its own, traded at the secrets broker as every Go client of the broker trades (`internal/cipherclient`): the broker `AGENT_SECRETS_URL` names, the machine identity `AGENT_SECRETS_MACHINE_IDENTITY` and its own variables name, and the projects of `AGENT_SECRETS_PROJECTS`.
Each session trades under a key the probe makes for it at its start, for the session id its setting names, which wins over `AGENT_SECRETS_SESSION`, and presents its token with a DPoP proof of that key.
The probe makes each session's first trade at its start and exits 1 when either fails.

A broker token names one session, and the listener refuses a request that acts as another (`cmd/listener/brokerauth.go`, `sessionNotBound`), so the two sessions need two tokens.
Before a deployment runs the probe this way, its broker must admit both session ids for the machine identity the probe proves, each under a key the probe made at its own start: a pod whose broker binds a pod session to the one key its registration names (`AGENT_SECRETS_KEY_DIR`) admits neither, so such a pod registers both sessions with the broker as sessions whose keys their trade names, or gives the probe a token file instead.
The listener must take broker tokens itself: `ENVOY_AGENT_SECRETS_URL`, its own account and `ENVOY_PUBLIC_URL`, the origin the probe's URL names, since each proof is signed for the URL the probe calls.

### The hub's credential and reach

The probe dials the hub with `bus.Dial` (`internal/bus`), so the hub's rules are the bus's own:

- With `ENVOY_PROBE_TOKEN_FILE`, the probe connects as the NATS user its environment names, through the variables every bus client reads: `NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED`, or a service token, `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`, one identity alone; none set connects with no credential.
- Without it, the probe connects as its session, presenting the session's broker token and its proof (`natscred.Session`) to a hub whose auth service admits sessions, and renews it beside the connection; it reads none of those four variables then, set or not.
- A hub that is not this machine's is refused unless `ENVOY_ALLOW_REMOTE_NATS=1`, which a probe in a cluster sets for its hub, and `ENVOY_NATS_SOCKS5_PROXY` sends the connection through a proxy, which also needs `ENVOY_ALLOW_REMOTE_NATS=1`.
- A NATS URL the bus would read other than as written is refused before any dial; the connection reconnects for ever once it has connected.

A hub it cannot connect to within the bus's ten first tries ends the probe, exit 1.

### The credential of the session on the native path

That session trades at the same broker as the other two, for the same machine identity and projects and under a key of its own, and each trade says that its program can run the path `native` and no other.
The broker's answer names the session's path, and what the session may do.
The probe makes the first of these trades once it has connected its first session and subscribed for it, and no refusal of it ends the probe.

The probe dials the hub for this session only while the broker names the path `native`, since the hub stores the path of a session at its first login for good.
It then connects as the session, on a connection of its own to one server of `NATS_URLS` at a time, through the same proxy and with the same rule on other machines as above.
A new token brings the session's new rights, and other rights bring a new connection.
The hub ends each login after at most ten minutes, and the session dials again at once.

Before a deployment sets `ENVOY_PROBE_NATIVE_SESSION_ID`:

- the broker admits that id for the machine identity of the probe, as it admits the other two;
- the read service answers heartbeats at the hub;
- the auth service offers the path `native` to that id and stores it for the session: a stack that starts each new session on it does so by itself, and otherwise the operator moves this one session there (`infra/docs/nats-hub.md`, "A session's mail path").

Until the last of these is true the session is `not_offered`, which raises no alert.
The library carries no session mail yet, so nothing that is sent to this session reaches anyone.

## What it does

At its start the probe serves `/metrics`, dials the hub, subscribes its session's relay subject (`bus.DeliverSubject`), registers both sessions in consumer delivery (`POST /v1/interests/subscribe`) under one client instance id it makes for this run, and claims its role for its session as that instance (`POST /v1/roles/set`).
It registers both again every 90 s, a session plugin's heartbeat (`contracts.SessionHeartbeat`), on the real clock.
At each heartbeat whose registration of its session succeeds, it reads its role's claim back (`GET /v1/roles/<role>`) where a claim landed, as a session plugin does, since a registration renews a claim the listener holds but makes none: a 404, or a holder that is not its session as its instance or as no instance, or that the listener marked handed back, is a claim the listener lost, which it logs and claims again at once, and a read that fails otherwise changes nothing until the next heartbeat.
At those passes it also claims its role where its claim has not landed.
A session whose registration the listener refuses or does not answer, or whose answer the probe cannot read, registers again 20 to 40 s later, a fresh draw for each retry and a session plugin's own window (`heartbeatRetryDelayMs` in `packages/envoy-client`), on the real clock and on top of the heartbeat, and again after each retry that fails, until a registration of it succeeds.
A role claim the listener refuses or does not answer arms that same retry of its session, unless one is pending, and the retry registers the session and then claims the role where its claim has still not landed, again after each retry whose claim fails, until a claim succeeds; a retry reads no claim back.
While the observation build's control holds the role released (`POST /test/role`), the probe neither reads the claim back nor claims it.
The session's registration carries its resume point once the listener or a frame named the stream: the highest sequence it answered done, raised to the one below its consumer's start.

One interval after its start, and every interval from then on, the probe sends, as its sender session, a direct message to its session (`POST /v1/messages/send`) and a role message to its role (`POST /v1/messages/publish`, topic `notifications.role.<role>`).
A role message the holder itself sends would be an echo the listener delivers to no one, which is why the sender is a session of its own.
Each message's text is `envoy-probe <id> <send time>`: the id is `<run>-<path>-<n>`, the run an id the probe makes at its start and `n` counting the path's sends from 1.
A send counts as accepted when the listener answers it 2xx, as refused on a 4xx, and as failed on a 5xx, a redirect it does not follow, or no answer within 10 s; each path's last send is the send time of its newest accepted send, whatever order the listener answered in.
The probe sends nothing again for a send the listener did not accept.

The probe answers each frame on its relay subject `received`, then `done`.
A frame of an accepted message of this run records that message's receipt, once, at the moment it arrives on the probe's clock, also when it arrives before the listener answered the send.
A later copy of a received message counts as a duplicate and nothing else.
A frame with no id of this run, of a message the listener did not accept, or of no probe at all, is answered `done` and counted in no path; so is the listener's connection probe.
An overdue scan every second of the probe's clock, from its start, counts each accepted message with no receipt the receipt bound after its send, once; a receipt that comes at the bound or later before a scan reached it is counted overdue at the receipt instead.
A receipt that comes after the message was counted still records its send-to-receipt time, lowers the overdue gauge and leaves the count.
The probe keeps each awaited message until its receipt, and of the received ones only their numbers, as ranges.

The session on the native path runs beside all this, and what becomes of it changes no send, no receipt and no exit code.
It holds no role and takes no mail.
It sends the read service a heartbeat at each new connection and every 90 s, waits 10 s for the answer, and sends one with no answer again after 1 to 30 s, which are the library's own times.
The probe says of it what the last heartbeat, connection or sign-in showed:

- `stands`: the read service answered that the session's presence stands.
- `lost`: no answer came, or none that can be read, or there is no connection or no sign-in.
- `refused`: the broker, the hub or the read service refused, with its code.
- `not_offered`: the broker does not name the path `native` for the session.

A sign-in that fails is tried again every 30 s until the first one lands, and after it at the broker client's own times; a hub that refuses the login twice makes the session trade for a new token.
A renewal that fails changes nothing while the session stands on the connection it has.
At SIGTERM the session tells the read service that its process ends and waits for the answer, for up to 5 s, so the probe can take that much longer to exit than one without the session.

## Series

Every series of the two sends is by `path`, `direct` or `role`, with `other` for neither, which the probe never writes; every series of these lists is served from the start, at 0.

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

A probe with a session on the native path serves three more, with no `path`:

| Series | Type | Meaning |
| --- | --- | --- |
| `envoy_probe_native_heartbeat_missing_since_timestamp_seconds` | gauge | Since when the session has no standing heartbeat, on the probe's clock, in whole Unix seconds: the send time of its first heartbeat with no answer that it stands, or the moment from which it could send none, whichever came first. 0 while the last heartbeat stands. No sample until the broker's first answer or failure, and none while the session is not offered the path. |
| `envoy_probe_native_heartbeats_total` | counter | Each heartbeat, by `result`: `stands`, `refused`, `unanswered`, or `other` for an answer that cannot be read and for a heartbeat whose connection ended, or that the session gave up, while it waited. |
| `envoy_probe_native_changes_total` | counter | Each change of what the probe says of the session, by `state`: `stands`, `lost`, `refused`, `not_offered`, or `other`, which the probe never writes. |

`testdata/served-series.txt` lists each series' `# TYPE` line, which `TestTheProbeServesEverySeriesOfItsList` holds equal to what a probe with that session serves and writes with `-update`; it also holds a probe without the session, with a bearer file and with broker credentials, to the same list less these three.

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
| `native` | `session`, `result` (`stands`, `lost`, `refused`, `not_offered`), `code`, `since`, `at`, `detail` | the session on the native path changed, once for each change of `result` or `code`; `since` is the gauge's time, for `lost` and `refused` |

The `code` of `lost` is `connection`, `sign_in`, `unanswered` or `unreadable`.
The `code` of `refused` is the broker's or the read service's own word, or `authorization_violation` for the hub.
The `code` of `not_offered` is what the broker named instead, such as `legacy`, and is left out where it named nothing.
The log on standard error has one line for each of these changes.
A login that the hub ends shows as `lost` with the code `connection` and `stands` right after it, every ten minutes or so.

The probe exits 0 at SIGTERM or an interrupt.

## The observation build

The build tag `envoy_observation_test`, which only tests build (`clock_observation.go`), replaces the probe's clock with a `clocktest.Fake` that moves only through a control server, on the loopback address `ENVOY_PROBE_CONTROL_ADDR` names, port 0 allowed; it refuses any other address, and starts no probe without one.
The probe's sends, overdue scans, receipt ages, maximum gauge and the retries of a registration or claim that did not land run on that clock, and so do the heartbeats, the gauge, the dials and the wait after a failed sign-in of the session on the native path; its heartbeat registrations, the broker's proofs, NATS and every network deadline run on the real clock, so a clock held still never lets the sessions lapse.
Settings, credentials, registrations, the dial and `/metrics` run the same code as the normal build.
The normal build refuses `ENVOY_PROBE_CONTROL_ADDR` at its start, exit 2, and serves no `/test/` route.

The control routes, each taking and answering JSON:

| Route | Body | Answer |
| --- | --- | --- |
| `GET /test/clock` | | `{"now", "armed"}`: the clock's present and every deadline armed on it, earliest first: always the next overdue scan, a second on, and the next send, besides each held receipt's release and what the session on the native path waits for |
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
