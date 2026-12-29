# Role service

`envoy-role-service` takes role sends over NATS and passes each on to one Envoy listener.
It stores nothing: it has no JetStream call, no database and no file of its own.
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
| `ENVOY_ROLE_TRUSTED_SCOPES` | `[]` | The scope of each daemon and operator that sends as itself, as a JSON array ("A service that sends as itself"). |

### A service that sends as itself

A Dispatch, a Legion daemon and an operator send as themselves.
Each states its scope in `authority`, with `on_behalf_of` as the last member: `<kind>:<identity>`, such as `dispatch:example-dispatch` or `daemon:infra`.

- **A Dispatch** needs no setting here.
  It is named by the machine id of its entry `dispatch/<machine id>/*` in `BROKER_NATS_SERVICES` of the auth service.
  The entry lets it publish on `envoy.roles.v1.send.dispatch.<machine id>`, where the machine id is one subject token, so it holds no dot.
  The auth service proves which Dispatch sends, and each may send to the roles of every project, so it states the one scope that `native.RoleServiceDispatchScope` gives.
  A row for a Dispatch ends the start with exit code 2, because it could only repeat that scope or stop every send.

- **A Legion daemon** needs a row in `ENVOY_ROLE_TRUSTED_SCOPES`.
  It is named by its project's token (`listenerwire.LegionProjectToken`), such as `infra` for the project `INFRA`, and a row with another name is refused.
  Its scope is `named` and names that one project, because the listener refuses any other from a daemon, and a row with another scope is refused.
  The auth service gives the right to send only to a daemon whose entry is `daemon/-/-`, for each project of its account.
  NATS refuses the publish of any other daemon: its NATS client reports `Permissions Violation for Publish`, the send gets no answer, and this service logs nothing.
  The same entry lets a daemon ask who holds a role, but this release of the service answers no such question.
  This route stores no new copy of a daemon's message.
  Where nobody holds the role live, it answers `refused` unless the listener already keeps that message from a try by its own route.
  That repeat is answered `stored` with the kept copy's event id.
  The listener knows it by its key and its words, where the copy names the daemon's own session or none.
  While the listener cannot read the role's kept messages, the answer is `unavailable`, and the daemon tries again.
  It also gets no receipt when the holder has taken the message, unlike a message that the daemon sends by the listener's own route.

- **An operator** needs a row too, but no entry of the auth service lets an operator publish a send.

A row has the `kind`, the `identity` and the `scope`, and nothing else.
The scope has each member of the example below, in any order, and an `owner` only where there is one.
A row that states `on_behalf_of` is refused, because the service adds it.
Each send must state the same scope.

```sh
ENVOY_ROLE_TRUSTED_SCOPES='[{"kind":"daemon","identity":"infra","scope":{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}}]'
```

Without the row, or with another scope in it, this service answers `refused` with `forbidden_caller`, and logs `role send refused` with the error `the authority of daemon infra does not match its verified context or configured scope`.

A session and a listener have no row: each proves its scope by the context id in its subject.
A listener's ceiling states `listener:<identity>` as its `on_behalf_of`, and a session states what the `authority` of its token's answer holds.
It reads the values and writes them as `native.EncodeTokenAnswer` or `encodeTokenAnswer` does, which the clients' request encoders do by themselves.
The bytes of the answer are no text to copy: its JSON writer can escape a character, such as the `&` of `a&b@example.com`, and a send with that text is refused.

## Move to the role service, and back

The service runs only on a NATS server whose auth callout the auth service (`envoy-broker`) answers.
A hub with no auth callout gets no role service: there each client could speak for another, so no listener takes a hand-over.

`BROKER_NATS_SERVICES` of the auth service needs these entries, each `<kind>/<machine id or ->/<scope>=<account>`:

| Program | Entry | What it adds |
| --- | --- | --- |
| The role service | `role-service/-/*=<account>` | It takes sends, hands them over and answers them. |
| A Dispatch | `dispatch/<machine id>/*=<account>`, the entry that it has already | It may send as `dispatch`, `<machine id>`. A machine id that holds a dot gives no right to send. |
| A Legion daemon | `daemon/-/-=<account>`. With `daemon/-/*` it cannot send. `daemon/-/-` also lets the daemon read the events of private projects only where they are its own. | It may send as `daemon`, `<project token>`, for each project of its account, once it has its row in `ENVOY_ROLE_TRUSTED_SCOPES` too. |
| A listener | `listener/<machine id>/*=<account>` or `webhook-listener/<machine id>/*=<account>`, the entry that it has already | It takes hand-overs. |

A Dispatch and a session need no setting of the role service: the entry gives the one its right, and its own token the other.

Move in this order, so that each program finds what it uses:

1. The auth service, first with the new release and then with the new entries.

2. The listeners.
   Wait until one has `envoy_listener_role_pass_subscribed` at 1.
   The Envoy image's label `org.cybermonklabs.envoy.role-rules` tells a deployment beforehand what the image's listener does with role sends, so that it can refuse one that takes no hand-overs: `0` takes them, and an image with no label does not.
   The release whose listener promises more raises the value (`rolerules.RoleRules`, which lists what each value promises), with the label in `docker/Dockerfile`.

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
   Where `BROKER_NATS_LOGIN_DATABASE_URL` is set, never take the auth service below the release that knows this setting ([The login's own database](../../infra/docs/nats-hub.md#the-logins-own-database)): an older one reads its own database, and so knows neither the newest hold nor a session's stored path.
   Once a stack has offered `native`, never go below the release that stores the sessions' paths ([A session's mail path](../../infra/docs/nats-hub.md#a-sessions-mail-path)): an older one ignores a stored `native` path and gives the session rights on the wrong side.

## Connection

The service connects to NATS as the CONNECT user `role-service`, with its token as the password.
It connects in the background and again after each loss, and renews the connection before its token expires.
The auth service ends each connection of this service 10 minutes after its sign-in at the latest (`natsgrant.MailLoginLife`), whatever the token's expiry, so the service signs in again at least that often.
While it does, about a second, it takes no send, and a caller finds no role service unless a second process runs.
A send that is running then still gets its answer once the connection is back: the listener's, or `unavailable`, `maybe_stored` where that answer was lost.
Only where the connection stays away for longer than `native.RolePassWait` and one second after the send arrived does the caller get no answer, and the log says `role send's answer was not sent`.
A write that NATS does not take for 5 seconds, half of the time that an answer has, ends the connection, so that the service can connect again and still send the answer.
It needs no listener to start, and the two can start in either order.

## Sends

The request and the answer are `RoleSendRequest` and `RoleSendAnswer` of `packages/envoy/listenerwire/native`.
The service refuses, before it hands anything over and also while every place for a running send is taken:

- a request that it cannot read, and an envelope whose topic is not the request's role (error `400`);

- a `publication_id` that is not the envelope's `dedupe_key` (error `400`).
  From a `dispatch` caller it takes `bus.KeptAttemptMsgID` of that key, the role and an attempt of 2 or more too, which is Dispatch's repeat of a message whose kept copy expired;

- a source that the caller may not state (error `403`): a Dispatch states `dispatch`, and every other caller `agent`.
  So no agent writes to a role as a person or as another publisher.
  An envelope's member counts under its exact name alone: `Source` beside `source` states nothing;

- an `authority` that is missing, cannot be read, is longer than 16 KiB, is not the one text of what it holds, lacks a member, has a member that this release does not know, or does not fit the subject, a daemon's row or a Dispatch's one scope (`refused`, `forbidden_caller`).
  The caller may repeat such a send once the setup or a program is corrected, while the errors above say that the message itself is wrong.
  Where both are at fault, the answer is the error, since the same message fails again under any setup;

- a session that names another session as the source (`refused`, `sender_mismatch`);

- a caller that has no right to send at all, and a listener that delegates nobody (`refused`, `forbidden_caller`).

A send that has a place and whose hand-over is larger than the NATS server's maximum payload is refused too (`refused`, `too_large`).

An error is a NATS message with the headers `Nats-Service-Error-Code` and `Nats-Service-Error`.
The answer goes only to a subject under the caller's own reply prefix, which ends in `roles`: `_INBOX_envoy.<kind>.<identity>[.<context>].roles.`.
A request with any other reply subject gets no answer, and no listener is asked.
The caller's inbox beside that prefix is refused too, because what reads it may take any message for the confirmation of a write.
`projects` in a request decides nothing.

The listener's answer becomes the send's answer:

| Listener | Send answer |
| --- | --- |
| `200` | `delivered`, with the stored message's `event_id`, and the session that the listener names: the role's holder, or the stopped agent whose Legion daemon took the message. The listener names none that the caller may not see |
| `202` | `stored`, with the stored message's `event_id`: the message is kept for the role's next holder |
| `200` or `202` for another sender's message under the same id | `refused`, `key_taken` |
| `404` with the code `role_not_kept` | `refused`, `no_source_session`: the listener kept nothing, because the message names no session that could hear that it expired |
| Any other `404` | `refused`: `unclaimed`, or `holder_lapsed` with the holder. The holder has no `process` where the listener's `client_instance_id` is longer than 64 bytes |
| `409` to a `connected_only` send | `refused`, `session_stopped` |
| `413` | `refused`, `too_large` |
| `403` for the message's delivery mode | `refused`, `forbidden_mode` |
| `403` for a project that the caller may not send to | `refused`, `topic_not_in_project` |
| `429` | `unavailable`, `sender_rate_limited`, with the listener's wait |
| `503` with the code `maybe_stored` | `unavailable`, `maybe_stored` |
| Any other `5xx`, and a publish that NATS denied the listener | `unavailable` |
| An acceptance that names no message, or that a send answer cannot carry, and a refusal whose body cannot be read | `unavailable`, `maybe_stored` |
| Any other refusal | an error with the listener's status and text |

Two messages of sessions under one id that name no source session count as one, whoever sent them, where their text, payload, `in_reply_to`, `supersedes`, `urgency` and `expects_reply` are the same, because nothing in the stored message tells the senders apart.
So the second is answered as a repeat of the first, and not with `key_taken`.
`expires_at` does not count, because a sender may compute it anew for each try.
The role does not count either: the same message under one id to two roles that one session holds reaches that session once.
A Legion daemon's key is an exception: a session that sends the daemon's words under it gets `key_taken`.
The daemon itself is known by its words under that key, on this way and on the listener's own route, where the stored copy names the daemon's own session or none.
A message of Dispatch is known by its source event, and not by these fields.
A kept copy can later meet another message under a caller-chosen key whose minted-looking form the host deduplicates by key.
The listener ends that copy with a `key_conflict` letter, identifying it and telling its sender to use a new key, rather than letting the host discard it without a word.

The service waits `native.RolePassWait` for that answer, so a caller waits longer.
No answer in that time is `unavailable`, `maybe_stored`: the caller repeats the send under the same id.
With no listener, or with 32 sends already running, the answer is `unavailable` at once and nothing was handed over.

A message of Dispatch does not overtake an older one that is kept for the role without a keep time of its own.
A session's message to a project's controller has such a time: the listener keeps it for 3 hours where that session is proven and named as its source.
So a later message of Dispatch can reach a controller that comes back before it.
A stack whose Legion daemon says that it answers for its stopped agents is an exception, and no daemon says so today.
There the daemon takes a comment or a message for a stopped agent at once, so the agent can have it before an older event.
Everywhere else it is kept behind the older one, and the listener reports a wake for the role.
Where an older message still waits when the role's holder is back, the listener hands that one over first.
If that takes longer than the 4 seconds that a send has, the answer is `unavailable` and nothing of the new message is stored.
If the holder goes silent again meanwhile, the new message is kept behind the older one, and the answer is `stored`.
The answer is `maybe_stored` instead where the listener cannot settle within 2 seconds whether a new holder has the message, or where an earlier forward of it may be stored already.
A listener that dies while it hands kept messages over can delay Dispatch's messages to that role by up to 90 seconds: its claim stands for 60 seconds, and a listener that meets the claim looks again after pauses that grow from 1 second to 30.
A kept message that NATS can read and no listener can hand over holds the later ones up until a listener first looks at it after its hour is over.
That listener ends it, with a notice to its sender.
A message that Dispatch sends again does not wait for its own kept copy.
A message also does not wait where NATS lists a kept message of the role, or the record of how far they are handed over, and cannot read it, because the listener could then hand none of them over.
The same holds for another role's kept message that lies before this role's next one, because the listener finds that one by reading the kept messages of all roles in turn.
It is forwarded, or kept and answered `stored` where the role has no live holder.
That answer is also given where NATS cannot read that record and another hand-over lost the answer to its forward of the message, because only the record says so.
A kept message that had not reached the holder yet can arrive after newer ones once NATS reads the lane again.
For a message that it forwards, the listener logs `listener role send does not wait for its role's kept messages: NATS lists a kept message, of this role or another, and cannot read it`: check the storage of the stream's leader.

## HTTP routes

- `GET /healthz`: 200 while the process runs.

- `GET /readyz`: 200 while the service is connected to NATS and NATS has taken its subscriptions, else 503 with the reason in `error`, and 503 once it stops.
  It does not look for a listener.
  `NATS refused a subscription of the service` stays until the service signs in with the right: check its entry `role-service/-/*` in `BROKER_NATS_SERVICES` and the release of the auth service.
  The service asks again with each new connection, so 10 minutes later at the latest.

- `GET /metrics`: the metrics below, in the Prometheus text format.

## Metrics

`envoy_role_service_ready` is 1 while `/readyz` answers 200, else 0.

`envoy_role_service_sends_total` counts each send once, by `caller_kind`, `outcome` and `reason`.
`caller_kind` is `session`, `listener`, `dispatch`, `daemon` or `operator`, and never says which one: the log line's `caller` does.
A send that a listener passes on for another caller counts under that caller's kind once its rights are proven, and under `listener` before.
Read each kind for itself: the sends of one agent that succeed can hide that every send of Dispatch is refused.
Each kind reads 0 for every pair below from the start, and there is no other pair: no text from a caller or a listener becomes a label.
A send whose subject names no caller counts as `caller_kind="unknown"`, `error`, `foreign_reply`.
`delivered` and `stored` have an empty reason.
The service sets the reason where it decides the send, so it says more than the `reason` in the caller's answer.
The log line of a send has the same `caller_kind`, `outcome` and `reason`, and the listener's log line has the same `publication_id`.

| `outcome`, `reason` | Meaning | What an operator does |
| --- | --- | --- |
| `unavailable`, `no_listener` | No listener takes hand-overs. | Look for a listener whose `envoy_listener_role_pass_subscribed` is 1. Where it is 0, read `role pass not subscribed`, `role pass refused`, `role pass stopped` for an unguarded server, `role pass not confirmed` for an unanswered subscription, or `role pass interrupted` for an ended connection. A reconnect hook or an independent confirmation retry can confirm a new subscription on a guarded hub. A stopping listener also shows 0. |
| `unavailable`, `no_answer` | No answer came in `native.RolePassWait`, or the connection was lost meanwhile. | Find the `publication_id` in the listeners' logs. Check the listener that took it, and NATS. |
| `unavailable`, `no_connection` | This service lost NATS before it handed the send over. | Check the NATS server and this service's log. |
| `unavailable`, `too_many_sends` | 32 sends ran in this process already. | With `no_answer` beside it, repair the slow listener. Alone, run more processes of this service. |
| `unavailable`, `unreadable_answer` | A listener's answer, a refusal among them, is one that this release cannot read or pass on. | Compare the releases of the two. |
| `unavailable`, `sender_rate_limited` | One sender spent its limit at the listener. | Find the `caller` in the log. The service itself needs nothing. |
| `unavailable`, `listener_unavailable` | The listener answered `503`: it is at its own bound, it stops, NATS did not answer it, or the stream is full and refused to keep a message of Dispatch. | Read which in the listener's log line. A few at a listener's restart are normal. |
| `unavailable`, `listener_maybe_stored` | NATS did not confirm the listener's write, the listener kept the message and could not tell whether the role's new holder has it, or the stream knows the message and no copy of it can be read. | Check JetStream, and read the listener's `kept role drain` lines for the role. The callers repeat the send under the same id. |
| `unavailable`, `listener_failed` | The listener answered another `5xx`, such as `500` for a role record that it cannot read and `504` for a message that was not stored in time. | Read the listener's log line. `listener role send ended behind an older message that is kept for its role` names the event that is in the way (`older_event_id`, `older_sequence`) and its age: read the listeners' `kept role drain` lines for that role. `listener role send ended because it could not read its role's kept messages` has NATS's error: check JetStream. |
| `unavailable`, `listener_publish_denied` | NATS denied the listener's own publish. | Check the listener's entry in `BROKER_NATS_SERVICES` and the release of the auth service. |
| `error`, `invalid_request` | The request, its envelope or its id is wrong, or its source is not the caller's own. | Correct the caller's program. The log's `error` says what is wrong. |
| `error`, `foreign_reply` | The reply subject is not the caller's own, so nothing was answered. | Find the subject in the log, and look at that caller: a wrong program, or an attempt to make this service publish elsewhere. |
| `error`, `listener_refused` | The listener refused with a status that the send answer has no reason for. | Read `listener_status` and `error` in the log. |
| `refused`, `unclaimed`, `holder_lapsed` or `session_stopped` | The role has no live holder, and nothing was kept. | Nothing here. Start the agent if the role should have one. |
| `refused`, `no_source_session` | The role has no live holder, and the listener kept nothing, because the message names no session that could hear that it expired. | Nothing here. The caller may name its session. |
| `refused`, `forbidden_caller` | The caller's `authority` is at fault, or the caller has no right to send at all, as with a read-only or an approve-only scope. The log's `error`, where there is one, names the member at fault or says that the authority is not this caller's. | Without an `error`: give the caller the right to send, if it should have it. With one: correct the row of a daemon in `ENVOY_ROLE_TRUSTED_SCOPES`, or bring the caller's program and this service to releases that know the same members. |
| `refused`, `topic_not_in_project` | The caller may send, but not to this project. | Name this project in the caller's token or entry, if it should send there. |
| `refused`, `sender_mismatch` | A session named another session as the source. | Look at that session's program. |
| `refused`, `forbidden_mode` | The holder does not take the message's delivery mode. | Nothing here. |
| `refused`, `too_large` | The message does not fit. | Nothing here. The caller sends less. |
| `refused`, `key_taken` | Another sender's message has this id. | Nothing here. The caller uses a new id. |

## Logs

Logs are JSON on standard error.
Each send that the service finds no fault in writes one line `role send`, with `publication_id`, `caller_kind`, `caller`, `outcome`, `reason` and `elapsed`.
Its `handover` is `answered` (with `listener_status`), `no_listener`, `no_answer`, `unreadable_answer`, or `none` where nothing was handed over.
A send that the service turned away before that writes one line `role send refused`, with the same fields but the last two, and with an `error` where the reason alone does not say what is wrong.
No line holds an envelope, a token or a value of an `authority` other than the caller's name.

## Stop

SIGTERM or SIGINT turns `/readyz` to 503 and ends the subscription, so another process of the service takes the next send.
Each send that runs gets its answer, which takes at most `native.RolePassWait`.
The process then exits 0, at most two seconds later than that, so give it a stop limit of 15 seconds or more.
A second signal ends it at once.
