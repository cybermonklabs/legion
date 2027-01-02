# envoy-probe

Its target listener and hub are settings, so it runs against any cluster.

The envoy image carries it as `/usr/local/bin/envoy-probe`.
`go build ./cmd/envoy-probe` from `packages/envoy` builds it; package `probe` is its logic.

## Settings

Every setting is a variable of its environment.
The probe starts with no command-line argument, and refuses any but its one command, [`role-send`](#role-send).

| Variable | Meaning |
| --- | --- |
| `ENVOY_PROBE_LISTENER_URL` | Required. The target listener's base URL, `http` or `https`, which serves `/v1`. |
| `NATS_URLS` | Required. The target hub's NATS URLs, comma separated. |
| `ENVOY_PROBE_SESSION_ID` | Required. The probe's own session: it registers, holds `ENVOY_PROBE_ROLE`, receives the messages of the paths `direct` and `role`, and sends those of `native_session`. |
| `ENVOY_PROBE_SENDER_ID` | Required, and not `ENVOY_PROBE_SESSION_ID`. The second session, as which the probe sends each message of the paths `direct` and `role`. |
| `ENVOY_PROBE_ROLE` | Required. The role the session claims, a role a claim can take (`^[a-z0-9][a-z0-9_-]*$`, after its project and a dot when it names one). |
| `ENVOY_PROBE_INTERVAL` | How often each path is sent, a Go duration. Default `15s`. |
| `ENVOY_PROBE_RECEIPT_BOUND` | How long after its send a message with no receipt is overdue, a Go duration. Default `60s`. |
| `ENVOY_PROBE_METRICS_ADDR` | Required. The address `/metrics` is served on, such as `:9090`; port 0 binds a port of the system's choosing, which the probe writes. |
| `ENVOY_PROBE_TOKEN_FILE` | The file holding a bearer the listener admits (its `ENVOY_API_TOKEN`), presented by both sessions and read again for each request. Unset, each session presents a broker session credential instead. |
| `ENVOY_PROBE_NATIVE_SESSION_ID` | The third session, which takes its mail on the path that the broker names: over the listener, or on the native path. Unset, the probe holds none, and serves, writes and logs nothing of it. It needs broker credentials, so it is refused beside `ENVOY_PROBE_TOKEN_FILE`. |
| `NATIVE_NATS_URLS` | The NATS servers that the session of `ENVOY_PROBE_NATIVE_SESSION_ID` dials on the native path, in the form of `NATS_URLS`. Empty, that session dials `NATS_URLS` there too. Over the listener it dials `NATS_URLS`, as the other two sessions and `role-send` always do. Refused without `ENVOY_PROBE_NATIVE_SESSION_ID`, and where it is not empty and names no server. |
| `ENVOY_PROBE_LOGIN_NATS_URLS` | The NATS servers at each of which the probe tries a new login every 30 seconds, comma separated, each by its own address, without a user or a token in it. Unset, it tries none and serves no series of them. Refused beside `ENVOY_PROBE_TOKEN_FILE`. |
| `ENVOY_PROBE_NATIVE_LOGIN_NATS_URLS` | More such servers, where the session of `ENVOY_PROBE_NATIVE_SESSION_ID` signs in on the native path instead of the session of `ENVOY_PROBE_SESSION_ID`. Refused without `ENVOY_PROBE_NATIVE_SESSION_ID`, and where it names a server that the setting above names. |
| `ENVOY_PROBE_SERVICE_TOKEN_FILE` | The file with the platform's identity token for the hub's audience, read again at each login. With it the probe also tries a login as a service at each of these servers. Refused where neither list names a server. |
| `ENVOY_MACHINE_ID`, `AGENTBOX_HOST`, `ENVOY_MACHINE_LABEL` | The machine and its label in that session's presence, as an agent's plugin reads them. The machine is `ENVOY_MACHINE_ID`, else `AGENTBOX_HOST`, else the host's name. The label is left out by default. |
| `ENVOY_PROBE_CONTROL_ADDR` | The observation build's control server, a loopback address; every other build refuses it at the start. |

A session id must be one a session consumer can be named for: no `.`, `*`, `>`, `/`, `\` or white space.
The third session has an id of letters, digits, `-`, `_` and `=`, which is neither of the other two.
The broker admits an id of at most 200 characters.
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

The rules on other machines, the proxy and the form of a URL hold for `NATIVE_NATS_URLS` and for the servers of the test logins too, and the probe checks them before it dials any server.

A hub it cannot connect to within the bus's ten first tries ends the probe, exit 1.

### The third session and its path

That session trades at the same broker as the other two, for the same machine identity and projects and under a key of its own, and each trade says that its program can run the paths `legacy` and `native`.
The broker's answer names the session's path, and what the session may do.
The probe makes the first of these trades once it has connected its first session and subscribed for it, and no refusal of it ends the probe.

Where the answer names `legacy`, or neither a path nor a problem, the session takes its mail over the listener.
It registers there every 90 seconds and has its connection to `NATS_URLS`, as the session of `ENVOY_PROBE_SESSION_ID` has.
Where the answer names `native`, the session leaves the listener and runs on the library of the native path (`nativeclient`), which brings its mail from the live subject and from the mailbox.
An answer that changes the path changes the side, and the probe ends its work on the one side before it begins on the other.
Where the listener refuses a registration with `path_elsewhere`, the probe asks the broker at once which path counts.
A problem without a path leaves the session where it is.

On the native path it connects as the session, on a connection of its own to one server at a time of `NATIVE_NATS_URLS`, or of `NATS_URLS` where that is empty, through the same proxy and with the same rule on other machines as above.
Where one server of that list is written with `tls` or `wss`, it asks each of them for TLS, as `bus.Dial` does.
It dials no address that only a server names, so a server on another machine is dialled only where the list names it.
A new token brings the session's new rights, and other rights bring a new connection.
A connection that runs goes on when a token request fails, and the probe writes no line of that.
The same is true when the broker names the path `native` with the problem `another_list`: the token brings another list of projects than the login that runs, and the hub admits it once the last login with the older list is over (`infra/docs/nats-hub.md`, "One list of projects").
Without a connection, the probe says `refused` with that code and goes on dialling with the new token.
The hub ends each login after at most ten minutes, and the session dials again at once.

The session follows one topic of its own on either side, `notifications.team.envoy-probe.` and its id.
On each side the probe first reads and writes which topics the session has there, and only then asks for a topic that is missing.
So the first line `topics` after a move shows whether the move has brought the topic along.
On the native path that is the session's first list there, into which the read service takes the topics of the move.
Neither the end of the probe nor a change of the path ends the session's list of topics.

The probe keeps nothing of this session on disk: after a restart the mailbox brings each message that the session has not confirmed, and a message of an earlier run is `foreign`.

Before a deployment sets `ENVOY_PROBE_NATIVE_SESSION_ID`:

- the broker admits that id for the machine identity of the probe, as it admits the other two;

- the read service answers heartbeats at the servers that this session dials on the native path, unless the session is to stay on `legacy`.

A stack that offers the path `native` to every session may start this one there, and then no further step is needed.
Fan-out must run there by then, since it is what brings a message to a session of the native path.
A stack that offers it to named sessions alone may not.
There the session begins with the path `legacy` and gets `native` in this order (`infra/docs/nats-hub.md`, "A session's mail path"):

1. The deployment sets `ENVOY_PROBE_NATIVE_SESSION_ID` and names the id in the offer.
   The probe says `not_offered`, and the session takes its mail over the listener.
   Its first sign-in at the hub for that stores the path `legacy`, without which the move ends with `no_path`.

2. The probe's next token request, at most half a token's life later, records that its program can run `native`.

3. The operator moves the session with `envoy-admin session move` ([`deploy/session-move.md`](../../deploy/session-move.md)), which takes its topics and its place in the log along.
   A change of the stored path alone takes neither, so do not move the session by hand.

4. The probe's next token request brings the path, and the session goes over.

Until the last step the session is `not_offered`, which raises no alert.
While a move is open nobody serves the session, so a move that takes longer than the receipt bound raises `envoy_probe_delivery_overdue` for `native_session`.

### The test logins

A client that is signed in does not notice that its server admits nobody any more: its own login lasts for up to ten minutes.
So the probe signs in anew every 30 seconds at each server of `ENVOY_PROBE_LOGIN_NATS_URLS` and `ENVOY_PROBE_NATIVE_LOGIN_NATS_URLS`, and closes the connection at once.
It sends nothing and subscribes to nothing on it.

- **As a session,** with the broker's token for the session of `ENVOY_PROBE_SESSION_ID`, or at the servers of the second list for the one of `ENVOY_PROBE_NATIVE_SESSION_ID`.

- **As a service,** where `ENVOY_PROBE_SERVICE_TOKEN_FILE` is set, with the identity token in that file.

Each login goes to the one server that the setting names, never to another one that this server names, and ends after 10 seconds without an answer.
The logins of a round run beside each other, so a server that does not answer delays none at another server.
They begin before the probe dials the hub for its own work.
A hub that refuses everybody at once at that moment ends the probe after about 10 seconds, before its second round of test logins, and each restart of the probe ends the same way.
So nothing there counts as a repeated failure, and the case shows as `envoy_probe_stopped`.
Where each refusal takes its time, as while the auth service does not answer, the second round can come before that end, and it counts.
The test logins trade for broker tokens of their own.
A refusal can mean only that the token is older than a move of the session or a change of its projects, so a test login drops its token at the first one, and only the refusal of a new token is a repeated failure.
The probe's own sends must not lose their token to a test.

A server that takes no connection is away, as each server is during its own restart, and the sessions are at the other servers meanwhile.
So that alone is no failure of the login: it counts as one only when no server of the same setting takes a connection, since then nobody gets in.
The first login after that is no failure either: a server that has just started can refuse each login for a moment, until it has found the auth service through another server.

Two more states are no failure, and the probe tries no session's login in them: the session at the second list is not on the native path, or the broker says `another_list`, which the hub refuses on purpose until the last login with the older list is over.

Before a deployment sets these:

- the probe reaches each server at the address that the list gives it, so a name that leads to any one of several servers does not do;

- for the service, the auth service knows the account of the token as the kind `probe`: an entry `probe/-/*=<account>` of `BROKER_NATS_SERVICES`.
  This kind may send and hear nothing;

- for the service at servers of the layout `native`, the auth service gives that kind a place there (`natslayout`).
  One that gives it none refuses the login with `no_account`.

## Series

Every series of the sends is by `path`: `direct`, a message to the probe's session, `role`, a message to its role, `native_session`, a message to the third session, or `other`, which the probe never writes.
Every series of these lists is served from the start, at 0 unless the table says otherwise, and those of `native_session` only by a probe with a third session.

| Series | Type | Meaning |
| --- | --- | --- |
| `envoy_probe_last_send_timestamp_seconds` | gauge | The probe-clock time of the path's last accepted send, Unix seconds. Before the first it is 0, and for `native_session` the time at which the probe started. |
| `envoy_probe_oldest_unreceived_send_timestamp_seconds` | gauge | The send time of the path's oldest accepted message with no receipt; 0 when none. |
| `envoy_probe_overdue_messages_total` | counter | The path's accepted messages with no receipt the receipt bound after their send, each counted once. |
| `envoy_probe_overdue_messages` | gauge | The path's accepted messages overdue now; a late receipt lowers it. |
| `envoy_probe_send_to_receipt_seconds` | histogram | Each accepted message's time from send to receipt, on the probe's clock. One bucket ends at exactly 2 seconds. Those of `native_session` are the receipts over the native path alone: a receipt over the listener ends the message's wait and shows only on standard output. |
| `envoy_probe_send_to_receipt_seconds_max` | gauge | The histogram's largest observation of the last 2 minutes, 0 when none. |
| `envoy_probe_sends_total` | counter | Each send, by `path` and `result`: `accepted`, `refused`, `failed`, or `other`. |
| `envoy_probe_duplicate_receipts_total` | counter | Copies of a message the probe had already received. |

A probe with a third session serves three more, with no `path`:

| Series | Type | Meaning |
| --- | --- | --- |
| `envoy_probe_native_heartbeat_missing_since_timestamp_seconds` | gauge | Since when the session has no standing heartbeat, on the probe's clock, in whole Unix seconds: the send time of its first heartbeat with no answer that it stands, or the moment from which it could send none, whichever came first. 0 while the last heartbeat stands. No sample until the broker's first answer or failure, and none while the session is not offered the path: from an answer that names another path, or neither a path nor a problem, until one that names `native`. |
| `envoy_probe_native_heartbeats_total` | counter | Each heartbeat, by `result`: `stands`, `refused`, `unanswered`, or `other` for an answer that cannot be read and for a heartbeat whose connection ended, or that the session gave up, while it waited. |
| `envoy_probe_native_changes_total` | counter | Each change of what the probe says of the session, by `state`: `stands`, `lost`, `refused`, `not_offered`, or `other`, which the probe never writes. |

A fleet reading adds each of the two counters.

A probe with test logins serves two more, each at 0 from the start for each `server`, its host and port in the setting, and each `kind`, `session` or `service`:

| Series | Type | Meaning |
| --- | --- | --- |
| `envoy_probe_logins_total` | counter | Each test login, by `result`: `admitted`; `refused`, the server refused the credential; `timed_out`, the server took the connection and gave no answer within 10 seconds; `failed`, it took the connection and the login failed in another way, such as by the end of the connection; `not_connected`, it took no connection; `no_token`, the probe had no credential to present; or `other`, which the probe never writes. |
| `envoy_probe_login_repeated_failures_total` | counter | Each test login that failed right after another failure of the same kind at the same server, by `reason`, one of the results above except `admitted`. Its first count is the second failure in a row. A login with `not_connected` is a failure here only in a round in which no server of the same setting took a connection, and the next login at that server is none. |

`testdata/served-series.txt` lists each series' `# TYPE` line and the name and labels of each sample that carries labels, which `TestTheProbeServesEverySeriesOfItsList` holds equal to what a probe with that session serves from its start and writes with `-update`; it also holds a probe without the session, with a bearer file and with broker credentials, to the same list less the series of these three, of `native_session` and of the test logins.
The alert rules' check (`packages/envoy/alerts/check`) reads each label matcher of `packages/envoy/alerts/delivery.rules.yaml` against the file.

## Standard output

The probe writes one JSON object on a line of standard output for each event, and its log on standard error.
Each object has `event`; times are RFC 3339 on the probe's clock.

| `event` | Fields | When |
| --- | --- | --- |
| `listening` | `server` (`metrics` or `control`), `addr` | a server is bound; `addr` is the bound address, so port 0 can be named |
| `ready` | `session`, `sender`, `role` | both sessions registered and the role claim landed, once |
| `send` | `path`, `id`, `result`, `status`, `sent_at`, `detail` | each send was answered; `detail` is the listener's answer or the failure, for a send not accepted |
| `receipt` | `path`, `mail_path`, `id`, `sent_at`, `at`, `seconds`, `overdue`, `source_session` | an accepted message's receipt was recorded |
| `overdue` | `path`, `id`, `sent_at`, `at` | an accepted message was counted overdue |
| `duplicate` | `path`, `mail_path`, `id`, `source_session` | a copy of a received message arrived |
| `held` | `path`, `id`, `sent_at`, `at`, `copies` | the observation build's control holds a message's first frame; `at` is the age's moment for a hold to an age |
| `foreign` | `topic`, `mail_path`, `source_session` | a frame of no message of this run was answered, or one that came to another session than the one it was sent to |
| `gap` | `session`, `mail_path`, `code`, `project`, `since`, `until`, `at` | mail of the third session can be missing since `since`. `code` is the kind of the gap in the read service's word, or `project` for a time in which the session had no right to a project. Then `project` is that project, if anyone can name it, and `until` the end of that time, if it has ended. A `project` line with no `since` means the last 72 hours, since the read service lost its record of the session's projects |
| `unreadable` | `session`, `mail_path`, `id`, `at` | the third session's library could not read a message |
| `topics` | `session`, `topic`, `topics`, `mail_path`, `result` (`followed`, `missing`, `refused`), `code`, `at` | the third session's topics on the side that it is on, after each change of its path and each change of the list; `topic` is its own, and `result` says whether the list has it. `refused` says that the read service does not let the session follow it, with its reason as `code` |
| `login` | `server`, `kind`, `result`, `at`, `detail` | the result of a test login is another one than that of the login before it at the same server and of the same kind, and for the first one; `detail` is the error |
| `native` | `session`, `result` (`stands`, `lost`, `refused`, `not_offered`), `code`, `since`, `at`, `detail` | the session on the native path changed, once for each change of `result` or `code`; `since` is the gauge's time, for `lost` and `refused` while the gauge has a sample |

`mail_path` is the way that a message came: `legacy` over the listener, `native` on the native path.
A `gap`, an `unreadable`, a heartbeat and a `foreign` message are never a receipt.

`stands` says that the read service answered that the session's presence stands, and `lost` that no answer came or none that can be read, or that there is no connection or no sign-in.
`refused` says that the broker, the hub or the read service refused, and `not_offered` that the broker's answer names another path, or neither a path nor a problem.
An answer that names the path `native` offers it, whatever problem it names beside it.
The `code` of `lost` is `connection`, `sign_in`, `unanswered` or `unreadable`.
The `code` of `refused` is the broker's or the read service's own word, or `authorization_violation` for the hub.
Where the hub refuses a token that the broker gave with a problem, the `code` is that problem, such as `another_list`.
The `code` of `not_offered` is what the broker named instead, such as `legacy`, and is left out where it named nothing.
A word of the broker's that is not 1 to 64 letters and underscores could hold a credential, so the `code` is `not_printed` in its place.
The log on standard error has one line for each of these changes, and for each `login` line.
A login that the hub ends shows as `lost` with the code `connection` and `stands` right after it, every ten minutes or so.

The probe exits 0 at SIGTERM or an interrupt.
With the third session on the native path it first tells the read service that the session ends and waits for the answer, for up to 10 s more.

## `role-send`

`envoy-probe role-send` sends one message to a role through the role service and prints the service's answer.
It proves the whole path after a deployment: the auth service's grant, the role service, the hand-over to a listener and the listener's answer.
It starts no probe, serves nothing and reads no `ENVOY_PROBE_` setting.

Run it in the environment of a session.
It sends as that session, with the sign-in that the session's own clients use: the broker that `AGENT_SECRETS_URL` names, the identity that `AGENT_SECRETS_MACHINE_IDENTITY` and its own variables name, the session `AGENT_SECRETS_SESSION`, and in a pod the key in `AGENT_SECRETS_KEY_DIR`.
A session whose tokens its runtime renews in a file (`token-file`) cannot run it.
`NATS_URLS` names the hub, and a hub on another machine needs `ENVOY_ALLOW_REMOTE_NATS=1`, as for the probe.
No flag takes a secret, and the command prints none.

| Flag | Meaning |
| --- | --- |
| `--project` | Required. The project of the role, or `_` for a role of no project. |
| `--role` | Required. The role, as its topic names it after the project. |
| `--text` | The message. Without it, the text says that this is a test send. |
| `--id` | The `publication_id` of an earlier send, to make the same send again. Without it, the command makes a new one. An empty one is refused, since a script with an empty variable would send a second message. |

**The message is real.** A holder of the role gets it in its conversation, and a role with no holder keeps it for the next one.
So name a role whose holder expects it, or one that nobody uses.

Standard output holds one JSON object: `publication_id`, `outcome`, `reason` and `event_id`, each empty where the answer has none, and `holder`, the session that got the message, where the answer names it.
Everything else goes to standard error, the id among it before the message is sent.

```console
$ envoy-probe role-send --project EXAMPLE --role reviewer
envoy-probe role-send: sending publish.6a5e0007d684146c0b8148abbd12f177 as session example-worker-session
{"publication_id":"publish.6a5e0007d684146c0b8148abbd12f177","outcome":"stored","reason":"","event_id":"b5c624654ef311a5642f4b0c54bb3cb9"}
```

| Exit code | Meaning |
| --- | --- |
| 0 | `delivered` or `stored`, and nothing else. |
| 2 | Nothing was sent: a wrong argument or setting, `--help`, a sign-in that failed, or a session that may not send. An auth service of an earlier release gives no session the right, and the command says to upgrade it. |
| 3 | The role service answered something else. `outcome` is `refused` with its `reason`; `unavailable`, with the reason `maybe_stored` where nobody can tell whether the message is stored; `ended`, where the first message under this id has ended unread, so do not send it again; or `error`, where the service refused the request itself and `reason` is its status and text. |
| 4 | No answer came: the hub cannot be reached, it has no role service, or the wait of 12 seconds ended, which is 3 seconds longer than the role service waits for a listener. `outcome` is empty. |

`refused` with `forbidden_caller` means that the role service did not take the rights that the session stated, which is a fault of the setup and not of the message: bring this program, the auth service and the role service to releases that know the same members of `authority`.

**A repeat with the same `--id` and the same text is the same message.** The stream drops the second copy, and the answer names the event id of the first.
So after exit 4, or after `unavailable`, send it again with the printed id: the role gets the message once.
That holds for 72 hours after the first send, after which the stream no longer knows the id.
A message that was kept for the role's next holder is an exception: once it has been handed over or has expired, a repeat to a role with no live holder is kept as a new message with an event id of its own.
If another session took the role in between, that session gets the message too, with an event id of its own, unless it is the sender itself.
An id that another session's message holds, or this session's with another text, is refused with `key_taken`.

## The observation build

The build tag `envoy_observation_test`, which only tests build (`clock_observation.go`), replaces the probe's clock with a `clocktest.Fake` that moves only through a control server, on the loopback address `ENVOY_PROBE_CONTROL_ADDR` names, port 0 allowed; it refuses any other address, and starts no probe without one.
The probe's sends, overdue scans, receipt ages, maximum gauge and the retries of a registration or claim that did not land run on that clock, and so do the heartbeats, the gauge, the dials and the wait after a failed sign-in of the session on the native path; its heartbeat registrations, the broker's proofs, NATS and every network deadline run on the real clock, so a clock held still never lets the sessions lapse.
Settings, credentials, registrations, the dial and `/metrics` run the same code as the normal build.
The normal build refuses `ENVOY_PROBE_CONTROL_ADDR` at its start, exit 2, and serves no `/test/` route.

The control routes, each taking and answering JSON:

| Route | Body | Answer |
| --- | --- | --- |
| `GET /test/clock` | | `{"now", "armed"}`: the clock's present and every deadline armed on it, earliest first: always the next overdue scan, a second on, and the next send, besides each held receipt's release, what the session on the native path waits for and the next round of test logins |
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
