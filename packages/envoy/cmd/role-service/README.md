# Role service

`envoy-role-service` answers role sends and the calls of a role's holder over NATS.
It serves the roles of each group whose record names it ("Which side serves a role"), and keeps their holders and their messages in stores of their own on NATS.
A send for any other role it passes on to one Envoy listener.
`packages/envoy/ARCHITECTURE.md` says what it is for and what crosses its boundary.
`--help` prints its settings.

## Settings

The service reads only these settings.
A bad value ends the start with exit code 2 and names the setting.

| Setting | Default | Rule |
| --- | --- | --- |
| `NATS_URLS` | Required | The NATS servers, comma-separated. A server URL that holds a user name or a password is refused. |
| `NATS_SERVICE_TOKEN_FILE` | Unset | The file of the service's own identity token. It is read again at each connect, so its writer may replace it, and it may appear after the start. |
| `NATS_SERVICE_GOOGLE_AUDIENCE` | Unset | The audience of the service's Google identity token. Set this or the file, not both. |
| `ENVOY_ALLOW_REMOTE_NATS` | Unset | `1` allows a NATS server on another machine. |
| `ENVOY_ROLE_LISTEN_ADDR` | `:9040` | The `host:port` of the HTTP routes. |
| `ENVOY_SENDER_MESSAGES_PER_MINUTE` | `0` | How many messages one session may send in a minute to the roles that this service serves; `0` is no limit. |
| `ENVOY_SENDER_MESSAGE_BURST` | The rate | How many of them it may send at once. Set it only beside a rate. |
| `ENVOY_ROLE_TRUSTED_SCOPES` | `[]` | The scope of each service that sends as itself, as a JSON array ("A service that sends as itself"). |

### A service that sends as itself

A Dispatch or a Legion daemon sends as itself, and `ENVOY_ROLE_TRUSTED_SCOPES` says what it may send.
A row has the `kind`, the `identity` and the `scope`, and nothing else.
The scope has each member of the examples below, in any order, and an `owner` only where there is one.
The service adds `on_behalf_of` as `<kind>:<identity>`, such as `dispatch:example-dispatch` or `daemon:infra`.
A row that states this member is refused.
Each send must state the same scope, with that `on_behalf_of` as its last member.

- **A Dispatch** is named by the machine id of its entry `dispatch/<machine id>/*` in `BROKER_NATS_SERVICES` of the auth service.
  Its scope is `all` with no projects.
  A deployment takes this row from `native.RoleServiceDispatchRow`.
  Dispatch takes the scope that it states from `native.RoleServiceDispatchScope`.
  The entry lets it publish on `envoy.roles.v1.send.dispatch.<machine id>`, where the machine id is one subject token, so it holds no dot.

- **A Legion daemon** is named by its project's token (`listenerwire.LegionProjectToken`), such as `infra` for the project `INFRA`, and a row with another name is refused.
  Its scope names that one project, because the listener refuses any other from a daemon.
  The auth service gives no daemon the right to send yet, so NATS refuses its publish: the daemon's NATS client reports `Permissions Violation for Publish`, the send gets no answer, and this service logs nothing.

```sh
ENVOY_ROLE_TRUSTED_SCOPES='[{"kind":"dispatch","identity":"example-dispatch","scope":{"scope":"all","read_only":false,"approve_only":false,"projects":[],"binding_generation":0}},{"kind":"daemon","identity":"infra","scope":{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}}]'
```

Without the row, or with another scope in it, this service answers `refused` with `forbidden_caller`, and logs `role send refused` with the error `the authority of dispatch example-dispatch does not match its verified context or configured scope`.

A row of kind `operator` is valid, but no entry of the auth service lets an operator publish a send.
A session and a listener have no row: each proves its scope by the context id in its subject.
A listener's ceiling states `listener:<identity>` as its `on_behalf_of`, and a session copies the `authority` of its token's answer unchanged.

## Move to the role service, and back

The service runs only on a NATS server whose auth callout the auth service (`envoy-broker`) answers.
A hub with no auth callout gets no role service: there each client could speak for another, so no listener takes a hand-over.

`BROKER_NATS_SERVICES` of the auth service needs these entries, each `<kind>/<machine id or ->/<scope>=<account>`:

| Program | Entry | What it adds |
| --- | --- | --- |
| The role service | `role-service/-/*=<account>` | It takes sends, hands them over and answers them. |
| A Dispatch | `dispatch/<machine id>/*=<account>`, the entry that it has already | It may send as `dispatch`, `<machine id>`. A machine id that holds a dot gives no right to send. |
| A Legion daemon | `daemon/-/*=<account>`, the entry that it has already | Nothing: the auth service gives no daemon the right to send yet. |
| A listener | `listener/<machine id>/*=<account>` or `webhook-listener/<machine id>/*=<account>`, the entry that it has already | It takes hand-overs. |

A Dispatch also needs its row in `ENVOY_ROLE_TRUSTED_SCOPES` (above).
A session needs neither: its own token gives it the right.

Move in this order, so that each program finds what it uses:

1. The auth service, first with the new release and then with the new entries.

2. The listeners.
   Wait until one has `envoy_listener_role_pass_subscribed` at 1.
   The Envoy image's label `org.cybermonklabs.envoy.role-rules` tells a deployment beforehand what the image's listener does with role sends, so that it can refuse one that takes no hand-overs: `0` takes them, and an image with no label does not.
   The release whose listener promises more raises the value (`native.RoleRules`, which lists what each value promises), with the label in `docker/Dockerfile` and in `image_targets.bzl`.

3. The role service.
   Wait until `/readyz` answers 200.

4. The programs that send to it.

Go back in the other order:

1. The programs that send to it.

2. The role service: stop it.

3. The listeners.

4. The auth service, first its entries and then its release.
   Take `role-service/-/*=…` out of `BROKER_NATS_SERVICES` **before** the auth service goes back.
   A release from before the role service refuses to start on that entry, and while the auth service is down, no program that signs in through it can connect to NATS.

## Connections and stores

The service connects to NATS with its token as the password: as the CONNECT user `role-service` where the requests come, and as `role-storage` to its stores.
The hub ends each connection 10 minutes after its sign-in at the latest (`natsgrant.MailLoginLife`), whatever the token's expiry, and no connection is made again in place.
Once half of the time that the hub leaves is over, the service opens two new connections with an engine of their own, reads the waiting mail once, and takes the requests there.
The old ones take nothing new, answer what they have begun, and close.
After a loss, the service opens new ones at once, and tries again every 2 seconds.
A caller that gets no answer asks again under the same id: on a hub of several servers, one of them can drop a call that is on its way while a connection changes.
It needs no listener to start, and the two can start in either order.

A connection that the hub never ends, or ends later than that, serves no role: each call hears `unavailable`, each send goes to a listener, and an error in the log says why.

The service creates no store.
While a bucket or a stream is missing or has a form that could lose a message, each call hears `unavailable`, each send goes to a listener, and an error in the log names what is wrong.

## Which side serves a role

The roles are in two groups, the small one, whose record lists its roles, and the rest.
Each group's record (`roles.Group`) names a side:

- `listener`: this service passes a send on to a listener, and each call hears `unavailable`, so that its caller asks the listener.

- `moving`, or no record: neither side takes anything, and each call and send hears `unavailable`.

- `service`: this service serves the group.

A replica may use the answer for 10 seconds, and an act ends 30 seconds after that read.

## Sends

The request and the answer are `RoleSendRequest` and `RoleSendAnswer` of `packages/envoy/listenerwire/native`.
The service refuses, before it hands anything over:

- a request that it cannot read, an envelope whose topic is not the request's role, and a source that belongs to another publisher (error `400`);

- a `publication_id` that is not the envelope's `dedupe_key` (error `400`).
  From a `dispatch` caller it takes `bus.KeptAttemptMsgID` of that key, the role and an attempt of 2 or more too, which is Dispatch's repeat of a message whose kept copy expired;

- the source `dispatch` from another caller (error `403`);

- an `authority` that is missing, cannot be read, lacks a member, has a member that this release does not know, or does not fit the subject or the service's row (`refused`, `forbidden_caller`).
  The caller may repeat such a send once the setup or a program is corrected, while the errors above say that the message itself is wrong.
  Where both are at fault, the answer is the error, since the same message fails again under any setup;

- a session that names another session as the source (`refused`, `sender_mismatch`);

- a caller that has no right to send at all, and a listener that delegates nobody (`refused`, `forbidden_caller`);

- a send whose hand-over is larger than the NATS server's maximum payload (`refused`, `too_large`).

An error is a NATS message with the headers `Nats-Service-Error-Code` and `Nats-Service-Error`.
The answer goes only to a subject under the caller's own reply prefix, which ends in `roles`: `_INBOX_envoy.<kind>.<identity>[.<context>].roles.`.
A request with any other reply subject gets no answer, and no listener is asked.
The caller's inbox beside that prefix is refused too, because what reads it may take any message for the confirmation of a write.
`projects` in a request decides nothing.

Where a listener serves the role, its answer becomes the send's answer:

| Listener | Send answer |
| --- | --- |
| `200` | `delivered`, with the stored message's `event_id`, and the session that the listener names: the role's holder, or the stopped agent whose Legion daemon took the message. The listener names none that the caller may not see |
| `202` | `stored`, with the stored message's `event_id`: the message is kept for the role's next holder |
| `200` or `202` for another sender's message under the same id | `refused`, `key_taken` |
| `404` | `refused`: `no_source_session` where a kept copy could tell nobody that it expired, else `unclaimed` or `holder_lapsed` with the holder. Nothing is kept for a daemon, so it never hears `no_source_session` |
| `409` to a `connected_only` send | `refused`, `session_stopped` |
| `413` | `refused`, `too_large` |
| `403` for the message's delivery mode | `refused`, `forbidden_mode` |
| `403` for a project that the caller may not send to | `refused`, `topic_not_in_project` |
| `429` | `unavailable`, `sender_rate_limited`, with the listener's wait |
| `503` with the code `maybe_stored` | `unavailable`, `maybe_stored` |
| Any other `5xx`, and a publish that NATS denied the listener | `unavailable` |
| An acceptance that names no message, or that a send answer cannot carry | `unavailable`, `maybe_stored` |
| Any other refusal | an error with the listener's status and text |

The service waits `native.RolePassWait` for that answer, so a caller waits longer.
No answer in that time is `unavailable`, `maybe_stored`: the caller repeats the send under the same id.
With no listener, or with 32 sends already running, the answer is `unavailable` at once and nothing was handed over.

## Calls of a role's holder

Beside the sends, the service answers `claim`, `read`, `catchup`, `receipt`, `refuse` and `release` on `envoy.roles.v1.<call>.session.<session>.<context>`, `read` from a daemon and from Dispatch too, `holders` from Dispatch alone, and `successors` from Dispatch and the listeners.
The requests and the answers are in `packages/envoy/listenerwire/native` (`role_calls.go`, `leaseread.go` and `role_chain.go`).
Each call states the caller's scope in the header `Envoy-Role-Authority`.

| What the service meets | What the caller hears |
| --- | --- |
| A request or a header that it cannot read, or a scope that is not the session's | `unavailable` with a wait of 60 seconds, and an error in the log. The caller keeps its role |
| A daemon or a Dispatch whose scope is not its row in `ENVOY_ROLE_TRUSTED_SCOPES` | `not_allowed` to a `read`, and the log names the setting |
| No connection to its stores, or 256 calls under way | `unavailable` with a wait of 5 seconds |
| A role that a listener serves, or one that moves | `unavailable` with a wait of 5 seconds |

## HTTP routes

- `GET /healthz`: 200 while the process runs.

- `GET /readyz`: 200 while the service is connected to NATS and NATS has its subscriptions, else 503, and 503 once it stops.
  It looks neither for a listener nor for its stores.

- `GET /metrics`: the metrics below, in the Prometheus text format.

## Metrics

`envoy_role_service_ready` is 1 while `/readyz` answers 200, else 0.

`envoy_role_service_sends_total` counts each send once, by `outcome` and `reason`.
Every pair below reads 0 from the start, and there is no other pair: no text from a caller or a listener becomes a label.
`delivered` and `stored` have an empty reason.
The service sets the reason where it decides the send, so it says more than the `reason` in the caller's answer.
The log line of a send has the same `outcome` and `reason`, and the listener's log line has the same `publication_id`.

| `outcome`, `reason` | Meaning | What an operator does |
| --- | --- | --- |
| `unavailable`, `no_listener` | No listener takes hand-overs. | Look for a listener whose `envoy_listener_role_pass_subscribed` is 1. Where it is 0, that listener's log says why (`role pass not subscribed` or `role pass refused`). |
| `unavailable`, `no_answer` | No answer came in `native.RolePassWait`, or the connection was lost meanwhile. | Find the `publication_id` in the listeners' logs. Check the listener that took it, and NATS. |
| `unavailable`, `no_connection` | This service lost NATS before it handed the send over. | Check the NATS server and this service's log. |
| `unavailable`, `too_many_sends` | 32 sends ran in this process already. | With `no_answer` beside it, repair the slow listener. Alone, run more processes of this service. |
| `unavailable`, `unreadable_answer` | A listener answered what this release cannot read or pass on. | Compare the releases of the two. |
| `unavailable`, `stores_unavailable` | The service could not read or write what the send needs, the role moves, or its clock and the stores' are more than 10 seconds apart. | Read the warning or the error of the same time in this service's log, and check NATS. The callers repeat the send under the same id. |
| `unavailable`, `sender_rate_limited` | One sender spent its limit. | Find the `caller` in the log. The service itself needs nothing. |
| `unavailable`, `listener_unavailable` | The listener answered `503`: it is at its own bound, it stops, or NATS did not answer it. | Read which in the listener's log line. A few at a listener's restart are normal. |
| `unavailable`, `listener_maybe_stored` | NATS did not confirm the listener's write. | Check JetStream. The callers repeat the send under the same id. |
| `unavailable`, `listener_failed` | The listener answered another `5xx`, such as `500` for a role record that it cannot read and `504` for a message that was not stored in time. | Read the listener's log line. |
| `unavailable`, `listener_publish_denied` | NATS denied the listener's own publish. | Check the listener's entry in `BROKER_NATS_SERVICES` and the release of the auth service. |
| `ended`, `expired` or `recipient_refused` | A repeat of a send whose message has ended since: nobody confirmed it for 72 hours, or its holder refused it. | Nothing here. |
| `error`, `invalid_request` | The request, its envelope, its id or its source is wrong. | Correct the caller's program. The log's `error` says what is wrong. |
| `error`, `foreign_reply` | The reply subject is not the caller's own, so nothing was answered. | Find the subject in the log, and look at that caller: a wrong program, or an attempt to make this service publish elsewhere. |
| `error`, `listener_refused` | The listener refused with a status that the send answer has no reason for. | Read `listener_status` and `error` in the log. |
| `refused`, `unclaimed`, `holder_lapsed` or `session_stopped` | The role has no live holder, and nothing was kept. | Nothing here. Start the agent if the role should have one. |
| `refused`, `no_source_session` | The role has no holder, and the message names no session that could hear that it expired. | Nothing here. The caller may name its session. |
| `refused`, `forbidden_caller` | The caller's `authority` is at fault, or the caller has no right to send at all, as with a read-only or an approve-only scope. The log's `error`, where there is one, names the member at fault or says that the authority is not this caller's. | Without an `error`: give the caller the right to send, if it should have it. With one: correct the row of a Dispatch or a daemon in `ENVOY_ROLE_TRUSTED_SCOPES`, or bring the caller's program and this service to releases that know the same members. |
| `refused`, `topic_not_in_project` | The caller may send, but not to this project. | Name this project in the caller's token or entry, if it should send there. |
| `refused`, `sender_mismatch` | A session named another session as the source. | Look at that session's program. |
| `refused`, `forbidden_mode` | The holder does not take the message's delivery mode. | Nothing here. |
| `refused`, `too_large` | The message does not fit. | Nothing here. The caller sends less. |
| `refused`, `key_taken` | Another sender's message has this id. | Nothing here. The caller uses a new id. |

The engine has these series, and each replica reports its own:

| Series | Meaning |
| --- | --- |
| `envoy_role_service_pass_completed_timestamp_seconds` | When the last whole minute pass ended. It stands still while a pass fails, and the log says why. |
| `envoy_role_service_oldest_unread_seconds` | The age of the oldest unread role message. |
| `envoy_role_service_live_oldest_unread_seconds` | The age of the oldest one that a holder that runs may see. Above an hour, that agent's library is stuck, or the session does not know that it holds the role. |
| `envoy_role_service_suspended_oldest_unread_seconds` | The age of the oldest one whose holder is suspended. |
| `envoy_role_service_unreadable_copies` | Role messages that cannot be read. Each keeps its place until an operator deletes it, and the log names its role. |
| `envoy_role_service_unreadable_records_total` | Reads of a lease, a link, a suspended role's key or a group's record that the store lists and cannot return, or that has no good value left. Every act on that role hears `unavailable` until an operator deletes the key, which the log names. |
| `envoy_role_service_foreign_messages_total` | Messages that this service did not store: replaced by the last good value of a record, or deleted from a mailbox. Look in NATS for the client that has answers of the server sent to these subjects. |
| `envoy_role_service_copies_passed_over_total` | How often a page left such a message out. |
| `envoy_role_service_messages_ended_total` | Messages that ended, by `how`: `receipt`, `refusal` or `age`. |
| `envoy_role_service_clock_difference_seconds` | How far this replica's clock and the stores' are apart. Above 10 seconds it answers no claim, release or send, and ends nothing by its age. |
| `envoy_role_service_group_side` | 1 for the side that each group's record names. |

## Logs

Logs are JSON on standard error.
Each send that reaches the hand-over's checks, or that this service serves itself, writes one line `role send`, with `publication_id`, `caller_kind`, `caller`, `outcome` and `reason`.
The line of a hand-over has `elapsed` too, and its `handover` is `answered` (with `listener_status`), `no_listener`, `no_answer`, `unreadable_answer`, or `none` where nothing was handed over.
A send that the service turned away before that writes one line `role send refused`, with the same fields but the last two, and with `error`.
No line holds an envelope, a token or a value of an `authority` other than the caller's name.

## Stop

SIGTERM or SIGINT turns `/readyz` to 503 and ends the subscription, so another process of the service takes the next send.
Each send and call that runs gets its answer, for which the service waits at most `native.RolePassWait` and two seconds.
The process then exits 0, so give it a stop limit of 15 seconds or more.
A second signal ends it at once.
