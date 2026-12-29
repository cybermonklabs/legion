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
| `ENVOY_ROLE_TRUSTED_SCOPES` | `[]` | The scope of each daemon and operator that sends as itself, as a JSON array ("A service that sends as itself"). |
| `ENVOY_MARK_OWNERS` | None | The owners that set suspend marks on this stack, comma-separated ("A suspended agent"). |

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
  The same entry lets a daemon ask who holds a role of its project.
  For a role that a listener serves the answer is `unavailable`.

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
| The role service | `role-service/-/*=<account>` | It takes sends and calls, hands sends over, answers them, and tells a holder that mail waits. |
| The role service's stores | `role-storage/-/*=<account>`, for the same token | It keeps holders and messages, and wakes an agent. |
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
   Make its stores first, and with them the record of each group, which names the listener ("Which side serves a role").
   The service is not ready before it has opened each store.
   It is ready without a group's record, but then each send to a role of that group hears `unavailable`.
   Wait until `/readyz` answers 200.

4. The programs that send to it.

A release of the role service can need a right that only the auth service of the same release gives.
So bring the auth service to a new release before the role service, also where the role service runs already, and take the role service back before the auth service.
The other way round, NATS refuses the message that tells a holder that mail waits, and the holder finds its mail only when it reads next.
From the release before the suspend marks to this one, that step takes from the old role service the right to its stream of role mail, so the old one answers `unavailable` until the new one runs, and nobody calls it before the first group moves.

Go back in the other order:

1. The programs that send to it.

2. The role service: stop it.

3. The listeners.

4. The auth service, first its entries and then its release.
   Take `role-service/-/*=…` and `role-storage/-/*=…` out of `BROKER_NATS_SERVICES` **before** the auth service goes back.
   A release from before the role service refuses to start on either entry, and while the auth service is down, no program that signs in through it can connect to NATS.

## Connections and stores

The service connects to NATS with its token as the password: as the CONNECT user `role-service` where the requests come, and as `role-storage` to its stores.
The hub ends each connection 10 minutes after its sign-in at the latest (`natsgrant.MailLoginLife`), whatever the token's expiry, and no connection is made again in place.
The auth service gives that end by the time that the hub put on its request, so the clocks of the two need not agree.
Once half of the time that the hub leaves is over, the service opens two new connections with an engine of their own, reads the waiting mail once, and takes the requests there.
That first pass gets 3 minutes, and at most half of the time that the old connections have left.
What it has not read by then, the passes after the change read.
The old ones take nothing new, answer what they have begun, and close.
After a loss, the service opens new ones at once, and tries again every 2 seconds.
A write that NATS does not take for 5 seconds ends the connection, so that the service can open a new one.
A caller that gets no answer asks again under the same id: on a hub of several servers, one of them can drop a call that is on its way while a connection changes.
It needs no listener to start, and the two can start in either order.

The service creates no store.
A new process takes no request before it has opened every store, so each request goes to a replica that stands beside it.
While a bucket or a stream is missing or has a form that could lose a message, `/readyz` answers 503 and names it, and so does an error in the log.
One of the two stores of the groups' records may be missing or give no answer ("Which side serves a role").
While the metadata of `KV_envoy_role_groups` holds `envoy_group_keys` with the value `unwritten`, the stores are still being made, and no process starts.
A connection that the hub never ends, or ends later than that, counts as a missing store.
The process looks again every 2 seconds, and starts once the store is right.

A process that has started and then cannot reach a store answers each call and each send `unavailable`.
It hands no send to a listener then: only the stores say which side serves a role, and a message that a listener stores for a role of this service reaches nobody.

Role mail lies in four streams, `ENVOY_ROLE_MAILBOXES_0` to `ENVOY_ROLE_MAILBOXES_3`, and all mail of one role in one of them (`topology.RoleMailStreamOf`).
Stream `<n>` takes `notifications.envoy.mailbox.role.<n>.>` and no other subject, and its metadata says which one it is and that they are four (`topology.RoleMailStream`).
The service does not start on a stream with other subjects, without that metadata, with another count or without an `envoy_stream_id`, nor on one with `allow_msg_ttl` or a `subject_transform`: it could lose a message.
While one of them has no leader, a send, a page and a receipt hear `unavailable` for the roles whose mail lies there.
A claim and the question who holds the role need no mail, and every other role is served.
A minute pass does its work for the others and is not whole.
Until all waiting mail can be listed again, the ages of the unread messages rise and never fall, so an alert can go on for a message that has ended.
After a loss or a restore of one stream, run `envoy-role-service groups note-restore`: every holder then hears of a gap, also one whose mail lies in another stream.

## Which side serves a role

The roles are in two groups, the small one, whose record lists its roles, and the rest.
Each group's record (`roles.Group`) names a side:

- `listener`: this service passes a send on to a listener, and each call about a role hears `unavailable`, so that its caller asks the listener.

- `moving`, or no record: neither side takes anything, and each send and each call about a role hears `unavailable`.

- `service`: this service serves the group.

A replica may use the answer for 10 seconds, and an act ends 30 seconds after that read.

A message that nobody confirmed for 72 hours ends, and its sender is told, also where a listener serves the role.
While its group moves, has no record or still has `started_at`, no message ends: its copy can lie on both sides then.
The end comes with the first pass after that.

Two calls are about no single role.
`successors` gets its answer whatever the records say, but for a silent session after a loss of the suspend marks ("A suspended agent"): without both records nobody knows whether the links were restored.
`holders` lists the roles of the groups that this service serves, and hears `unavailable` while one of the two records is missing.

Each record lies in two buckets, `envoy_role_groups` and `envoy_role_groups_copy`, so that the loss of one stops no role.
It has a number that rises with each write, and the higher one counts.
Its `leases_lost_at` and `restored_at` count from whichever bucket names the later time.
If one bucket is missing, gives no answer or has lost its record, the other alone counts.
Each minute pass writes the record that counts into the bucket that lacks it, also into one that was made again empty.
`envoy_role_service_group_records_whole` is 0 while the two do not hold the same records, and after 5 minutes the alert `envoy_role_group_records_apart` fires (`alerts/README.md`).

Nobody follows a record of a later release, or two records that name different sides under one number.
The group counts as one without a record then, and the log says why.

Outside a hold, the grants of this repository let only the service's own login `role-storage` write a group's record or delete a key of the role stores.
So the step that makes the stores, and whoever moves a group or deletes a key, needs a login that has these rights.

**Write no group's record by hand.**
One without the next number is followed by nobody.
Start the service's program once with its own settings and its own account instead:

| Command | What it does |
| --- | --- |
| `envoy-role-service groups` | Prints both records of each bucket. |
| `envoy-role-service groups note-loss` | Notes in both groups that the leases were lost, as of now. |
| `envoy-role-service groups note-restore` | Notes in both groups that role mail or links were lost or restored, as of now. |
| `envoy-role-service groups list <role>…` | Gives the small group these roles, each as `<PROJECT>.<role>`, and no other. It works only while both groups are with the listener and no move is begun, and it takes no name that begins with `legion-`. |
| `envoy-role-service groups write <small> <rest>` | Writes both records whole. It works only where no bucket holds a good record, or an earlier one than the given text ("An older record of a group"). |

Each command writes both buckets, `envoy_role_groups` first, and prints what they hold afterwards.
It exits with 1 if a record is not as asked, for example because a bucket gives no answer.
Run it again then: a note that is made twice does no harm.

The service deletes a key of the leases and of the links value by value, by the number of each, and makes room so before it writes a fourth value.
A purge of one key can make the hub read the whole stream, and nothing else is answered meanwhile.
So these two streams must allow `STREAM.MSG.DELETE`, with the right that this release of the auth service gives.
Make them without `deny_delete`: a bucket that a NATS client library makes has it, and no update takes it out of a stream.

Delete a key of the role stores with `nats stream purge KV_<bucket> --subject '$KV.<bucket>.<key>'`.
`nats kv del` writes a marker, which the service takes for one that the hub was made to store, and `nats kv purge` writes one that these stores refuse.
After you delete a lease, run `envoy-role-service groups note-loss`.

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

Where this service serves the role, it stores the message and answers `delivered`, with the holder, if an agent that runs holds the role and may see it, and else `stored`.
Three sends are kept only for a holder that runs: a `connected_only` one, a daemon's, and an operator's that names no session to tell of its end.
To anyone else they are `refused`, as a listener refuses them, but a daemon's is `stored` for an agent that is suspended.

Where a listener serves the role, its answer becomes the send's answer:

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
A listener that dies while it hands kept messages over can delay Dispatch's messages to that role by up to two minutes: its claim stands for 60 seconds, and a listener that meets the claim waits 60 seconds before it looks again.
A kept message that NATS can read and no listener can hand over holds the later ones up until a listener first looks at it after its hour is over.
That listener ends it, with a notice to its sender.
A message that Dispatch sends again does not wait for its own kept copy.
A message also does not wait where NATS lists a kept message of the role, or the record of how far they are handed over, and cannot read it, because the listener could then hand none of them over.
The same holds for another role's kept message that lies before this role's next one, because the listener finds that one by reading the kept messages of all roles in turn.
It is forwarded, or kept and answered `stored` where the role has no live holder.
A kept message that had not reached the holder yet can arrive after newer ones once NATS reads the lane again.
The listener logs `listener role send does not wait for its role's kept messages: NATS lists a kept message, of this role or another, and cannot read it`: check the storage of the stream's leader.
A damaged message with a keep time of its own does hold others up: the listener tries it again for up to 10 minutes while it hands the role's messages over.
In that time a message can wait behind an older one that NATS can read, and one for a role whose holder is silent can be answered `maybe_stored`.

## Calls of a role's holder

Beside the sends, the service answers `claim`, `read`, `catchup`, `receipt`, `refuse` and `release` on `envoy.roles.v1.<call>.session.<session>.<context>`, `read` from a daemon and from Dispatch too, `holders` from Dispatch alone, and `successors` from a listener and from `catchup`.
Behind the auth service neither a listener nor `catchup` hears the answer of `successors` yet, since the service's grant holds no publish into their inboxes.
The requests and the answers are in `packages/envoy/listenerwire/native` (`role_calls.go`, `leaseread.go` and `role_chain.go`).
Each call but `successors` states the caller's scope in the header `Envoy-Role-Authority`.
Without it a `read` of a daemon or of Dispatch hears `not_allowed`, and every other call hears `unavailable`, though nothing is down.

| What the service meets | What the caller hears |
| --- | --- |
| A request or a header that it cannot read, or a scope that is not the session's | `unavailable` with a wait of 60 seconds, and an error in the log. The caller keeps its role |
| A daemon whose scope is not its row in `ENVOY_ROLE_TRUSTED_SCOPES`, or a Dispatch that states another scope than its one | `not_allowed` to a `read`, and an error in the log |
| No connection to its stores, or 256 calls under way | `unavailable` with a wait of 5 seconds |
| A role that a listener serves, or one that moves | `unavailable` with a wait of 5 seconds |
| A claim of a role without a lease, less than 30 seconds after the noted loss of the leases | `unavailable` with a wait of 5 seconds |

## A suspended agent

A runtime that suspends agents, an owner, sets a mark on the session of each one in the bucket `envoy_session_marks`.
`ENVOY_MARK_OWNERS` names the owners of this stack.
The owner of a session is the one that its token names, and a session without one has no mark.

While its mark stands, an agent keeps its roles without a heartbeat, and only a hard claim takes one from it.
This holds after a loss of the leases too, and for 5 minutes after the mark has ended, so that the agent has time to come back.
A new process of the same session gets the role at once, with a higher epoch, while the mark stands, and after it if nobody has seen the last process since the mark ended.
So an owner starts a process only once the last one has ended.
While nobody can read the mark, a new process hears `unavailable` as long as the last one counts as live.
While nobody can read it and its owner has the answer `none`, a claim of one more role hears `unavailable` too, since the role could get lost while the agent sleeps.
A role that the agent has handed back is free again once the mark has ended and 5 minutes have passed since the hand-back.
In the answer of `successors` a session whose mark stands is `unresponsive` once it is silent, and never `gone`.
The whole answer is `unavailable` while nobody can read such a mark, and after a loss of the marks until the owner of the silent session has completed its marks again.
Nobody knows then whose marks are missing, so the service goes by its own answers: a session with no answer below counts as never suspended, and for one with an answer the chain hears `unavailable` until its mark ends.
That holds only if a pass has given each mark its answer since the bucket `envoy_role_succession` was made, and since the last `restored_at`; the pass notes it in the key `answered` of that bucket.
Until then every chain with a silent session hears `unavailable` as long as one owner in `ENVOY_MARK_OWNERS` has not completed its marks.

The service answers each mark that stands under `roles.<owner>.<session>` in the bucket `envoy_role_succession`:

| Answer | When | What the owner does |
| --- | --- | --- |
| `none` | No message waits that the session may see, and no role of it can get lost while it sleeps | It freezes the agent, if fan-out answers `none` too |
| `waits`, with a time | A message waits, the value of a mark that had `none` cannot be read or decoded any more, a group of roles leaves this service's side, the mail was restored after the mark was set, or the session claims a role under another owner or none after the answer was `none` | It starts the agent |
| No answer to this mark | The service cannot tell: a store does not answer, the leases were lost less than 5 minutes ago, a role of the session names another owner or none, or an operator has said that the owner is gone | It leaves the agent awake, and looks again |

An owner hears of no mail that waits at a role under another owner: such a role only keeps it from the answer `none`, or ends it.
`waits` stays until the mark ends, also once the message has ended.

An answer goes with the end of the mark whose id it names.
Only an operator's word and the clean-up, both below, take it away without that.
Where that mark is missing, or the key holds another mark or the end of another one, the answer stays and its agent counts as asleep.
What turns `none` into `waits` in the table does so here too, under the id of the answer.
Where the mark is missing, any `restored_at` counts as later than it, so such an agent can be started once for nothing.
Another mark gets no answer meanwhile.
So an owner that finds an answer to a mark that it no longer has writes the end of that mark, with the id of the answer, before it suspends the agent again.
Where the owner never comes back, an operator says so in `complete.<owner>` (`owner_gone`), and each answer of that owner goes whose mark neither stands nor is unreadable.
While that word stands in the present store, no session of that owner gets `none`: the owner can be back, and its agent would freeze on an answer that goes once its mark is lost.
An owner that is back writes `complete.<owner>` without it.
Without that word the hourly clean-up deletes such an answer once no role, no key of a suspended role and no link names its session.
`envoy_role_service_answers_without_mark` counts them.
An answer whose id is 32 zeros answers no mark, and an owner ignores it.

A value under `roles.<owner>.<session>` that this release cannot decode is judged by its `id`:

- With the id of a mark it is an answer like the others: a later release can have written it.
  What takes the others away takes it away, and what turns `none` into `waits` turns it too.
  Until then `envoy_role_service_unreadable_records_total` counts it.

- Without one the last good value of the key comes back.
  Where none of the three kept values is good, the key is deleted once its mark has ended or is missing, and holds `waits` under the id of a mark that stands.
  `envoy_role_service_foreign_messages_total` counts both.

The bucket keeps older values of a key: the newest one counts.

Before the first owner sets a mark on a stack:

1. Make the bucket `envoy_session_marks` with the settings of `topology.SessionMarks`, on every stack and before the release.
   No command makes it: `envoy-infra topology apply` leaves it out, and `envoy-infra fanout marks` only writes into one that exists.
   Without it a new process takes no request, also where no owner is named, and `/readyz` names the bucket ("Connections and stores").

2. Bring every process of this service to a release that reads the marks.
   One that does not gives the roles of a suspended agent away.

3. Let the owner write that its marks are complete (`complete.<owner>`).
   Do it before the next step.
   The word of an operator that an owner is gone does not replace it, since no agent of that owner can sleep then.
   An owner that is named and has not done so holds things up: no soft claim takes a role from a silent session of its own, and `successors` can be `unavailable` for the sessions of every owner.

4. Name the owner in `ENVOY_MARK_OWNERS` of each process.
   From then on a session of this owner without a mark counts as possibly suspended whenever its marks are not complete, for example after a loss of the bucket.

Take an owner out of `ENVOY_MARK_OWNERS` only once it sets no marks any more and no answer to one of its marks is left: neither `roles.<owner>.<session>` here nor fan-out's `mail.<owner>.<session>`.
An answer can outlive its mark: the owner's end of that mark takes it away, an operator's word that the owner is gone, or the hourly clean-up.

Go back to a release that does not read the marks only once this holds for every owner, and 65 minutes after the last mark has ended.
By then this service has deleted the last key of a suspended role.
Check first that `envoy_role_succession` holds nothing under `roles.` and `suspended.`.

## HTTP routes

- `GET /healthz`: 200 while the process runs.

- `GET /readyz`: 200 while the service is connected to NATS and NATS has taken its subscriptions, else 503 with the reason in `error`, and 503 once it stops.
  A new process subscribes once it has opened its stores, and until then names the store that it waits for.
  A process that has started stays ready when it loses its stores.
  It looks for no listener.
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
| `unavailable`, `no_listener` | No listener takes hand-overs. | Look for a listener whose `envoy_listener_role_pass_subscribed` is 1. Where it is 0, that listener's log says why (`role pass not subscribed` or `role pass refused`). |
| `unavailable`, `no_answer` | No answer came in `native.RolePassWait`, or the connection was lost meanwhile. | Find the `publication_id` in the listeners' logs. Check the listener that took it, and NATS. |
| `unavailable`, `no_connection` | This service lost NATS before it handed the send over. | Check the NATS server and this service's log. |
| `unavailable`, `too_many_sends` | 32 sends ran in this process already. | With `no_answer` beside it, repair the slow listener. Alone, run more processes of this service. |
| `unavailable`, `unreadable_answer` | A listener's answer, a refusal among them, is one that this release cannot read or pass on. | Compare the releases of the two. |
| `unavailable`, `stores_unavailable` | The service could not read or write what the send needs, the role moves, or its clock and the stores' are more than 10 seconds apart. | Read the warning or the error of the same time in this service's log, and check NATS. The callers repeat the send under the same id. |
| `unavailable`, `sender_rate_limited` | One sender spent its limit, here or at the listener. | Find the `caller` in the log. The service itself needs nothing. |
| `unavailable`, `listener_unavailable` | The listener answered `503`: it is at its own bound, it stops, NATS did not answer it, or the stream is full and refused to keep a message of Dispatch. | Read which in the listener's log line. A few at a listener's restart are normal. |
| `unavailable`, `listener_maybe_stored` | NATS did not confirm the listener's write, the listener kept the message and could not tell whether the role's new holder has it, or the stream knows the message and no copy of it can be read. | Check JetStream, and read the listener's `kept role drain` lines for the role. The callers repeat the send under the same id. |
| `unavailable`, `listener_failed` | The listener answered another `5xx`, such as `500` for a role record that it cannot read and `504` for a message that was not stored in time. | Read the listener's log line. `listener role send ended behind an older message that is kept for its role` names the event that is in the way (`older_event_id`, `older_sequence`) and its age: read the listeners' `kept role drain` lines for that role. `listener role send ended because it could not read its role's kept messages` has NATS's error: check JetStream. |
| `unavailable`, `listener_publish_denied` | NATS denied the listener's own publish. | Check the listener's entry in `BROKER_NATS_SERVICES` and the release of the auth service. |
| `ended`, `expired` or `recipient_refused` | A repeat of a send whose message has ended since: nobody confirmed it for 72 hours, or its holder refused it. | Nothing here. |
| `error`, `invalid_request` | The request, its envelope or its id is wrong, or its source is not the caller's own. | Correct the caller's program. The log's `error` says what is wrong. |
| `error`, `foreign_reply` | The reply subject is not the caller's own, so nothing was answered. | Find the subject in the log, and look at that caller: a wrong program, or an attempt to make this service publish elsewhere. |
| `error`, `listener_refused` | The listener refused with a status that the send answer has no reason for. | Read `listener_status` and `error` in the log. |
| `refused`, `unclaimed`, `holder_lapsed` or `session_stopped` | The role has no live holder, and nothing was kept. | Nothing here. Start the agent if the role should have one. |
| `refused`, `no_source_session` | The role has no live holder, and the listener kept nothing, because the message names no session that could hear that it expired. | Nothing here. The caller may name its session. |
| `refused`, `forbidden_caller` | The caller's `authority` is at fault, or the caller has no right to send at all, as with a read-only or an approve-only scope. The log's `error`, where there is one, names the member at fault or says that the authority is not this caller's. | Without an `error`: give the caller the right to send, if it should have it. With one: correct the row of a daemon in `ENVOY_ROLE_TRUSTED_SCOPES`, or bring the caller's program and this service to releases that know the same members. |
| `refused`, `topic_not_in_project` | The caller may send, but not to this project. | Name this project in the caller's token or entry, if it should send there. |
| `refused`, `sender_mismatch` | A session named another session as the source. | Look at that session's program. |
| `refused`, `forbidden_mode` | The listener that serves the role answered that its holder does not take the message's delivery mode. Where this service serves the role, it stores such a message. | Nothing here. |
| `refused`, `too_large` | The message does not fit. | Nothing here. The caller sends less. |
| `refused`, `key_taken` | Another sender's message has this id. | Nothing here. The caller uses a new id. |

The engine has these series, and each replica reports its own:

| Series | Meaning |
| --- | --- |
| `envoy_role_service_pass_completed_timestamp_seconds` | When the last whole minute pass ended. It stands still while a pass fails, and the log says why. Watch it for each replica: one that is ready (`envoy_role_service_ready` is 1) and whose last whole pass is older than 5 minutes still takes calls, and the others hide it. |
| `envoy_role_service_oldest_unread_seconds` | The age of the oldest unread role message. |
| `envoy_role_service_live_oldest_unread_seconds` | The age of the oldest one that a holder that runs may see. Above an hour, that agent's library is stuck, or the session does not know that it holds the role. |
| `envoy_role_service_suspended_oldest_unread_seconds` | The age of the oldest one that a suspended holder may see, or one whose answer stands without its mark or cannot be read. A message counts also while Dispatch does not say whether its project is private. The owner of the agent reads `waits` and starts the agent, so above a few minutes, look at the owner. Above an hour the alert `envoy_suspended_role_mail_waits` fires (`alerts/README.md`). |
| `envoy_role_service_answers_without_mark` | Answers whose mark is missing and is not known to have ended ("A suspended agent"). Each agent counts as asleep until its owner writes the end of that mark. It keeps its last value while a pass cannot read them all. |
| `envoy_role_service_marks_read` | 1 while the last pass could read every suspend mark, else 0. The log names each mark that cannot be read. |
| `envoy_role_service_roles_held_back` | How many held roles no soft claim can take, since the marks of the holder's `owner` are not complete. A role whose lease is lost counts by the key that keeps it for its suspended holder. Above 0 for 10 minutes: let that owner complete its marks, or do it for an owner that is gone (`envoy-infra fanout marks complete`). |
| `envoy_role_service_unreadable_copies` | Role messages that cannot be read, but for those of a group that is moving, which count again once the move has ended. Each keeps its place until an operator deletes it, and the log names its role. |
| `envoy_role_service_unreadable_records_total` | Reads of a lease, a link, a suspended role's key, an answer to a suspend mark, an outcome or a group's record that the store cannot return, that has no good value left, or that this release cannot decode, and reads of [an older lease](#an-older-lease) or [an older record of a group](#an-older-record-of-a-group). Every act on that role hears `unavailable` until an operator deletes the key, which the log names. An older lease can also come right by itself. Never delete an answer (`roles.<owner>.<session>`) by hand: once its mark is lost, nothing else starts its agent for its mail ("A suspended agent"). |
| `envoy_role_service_foreign_messages_total` | Messages that this service did not store: replaced by the last good value of a record or by `waits`, or deleted. Look in NATS for the client that has answers of the server sent to these subjects. |
| `envoy_role_service_unplaced_messages_total` | Messages that were stored though their projects cannot be read, so that nobody gets them. The alert `envoy_role_message_unplaced` fires at once (`alerts/README.md`). |
| `envoy_role_service_copies_passed_over_total` | How often a page left such a message out. |
| `envoy_role_service_messages_ended_total` | Messages that ended, by `how`: `receipt`, `refusal` or `age`. |
| `envoy_role_service_clock_difference_seconds` | How far this replica's clock and the stores' are apart. Above 10 seconds it answers no claim, release or send, and ends nothing by its age. |
| `envoy_role_service_group_side` | 1 for the side that each group's record names. |
| `envoy_role_service_group_records_whole` | 1 while both buckets hold the same records of the groups, else 0. The log names the record and says why. |

### An older lease

A damaged NATS server can name an older lease of a role than the newest, or none.
Each process remembers the newest lease of each role that it has read or written, also when it changes its connections.
Where the leader names none, a process believes it only if the lease that it remembers may have been deleted: released 72 hours ago, its holder gone for 30 days, or older than the noted loss.
Where the leader names an older one, every act on that role hears `unavailable`, the log says `the leader names an older lease than this process has seen`, and no owner of a suspended agent hears that nothing waits.

1. Let each of the other servers lead the stream `KV_envoy_role_leases` in turn.
   The errors end once a server leads that holds the newest lease.

2. If they go on under each server, none holds the newest lease any more.
   Delete the leases that the log names, and at once run `envoy-role-service groups note-loss`.
   Do this only while the leader names no older lease but those that you delete, since each process then forgets what it has seen.
   The agents then claim their roles again, and get them from 30 seconds after that time on.

When the bucket of the leases is lost as a whole:

1. Delete the bucket if it still stands, so that nobody claims a role in between.

2. Run `envoy-role-service groups note-loss`.

3. Wait 30 seconds.
   A process can go by the old record for that long.
   In a new bucket it could then give a role an epoch below the last one, and what the new holder does would count as an old holder's.

4. Make the bucket again.

5. If a role stays `unavailable`, run `envoy-role-service groups note-loss` once more.

Without the note each role that a process has seen in the old bucket is `unavailable`.
A process that has just started has seen nothing, and believes what the leader names.
So does one that could not follow the leases for 50 minutes, since a role can have been released and its lease deleted by then.

### An older record of a group

Each process also remembers the latest record of each group that it has read, by its number and over all its connections.
Where both buckets hold an earlier one, or none, nobody follows it, since a group would else be served by two sides.
Such a record counts as a missing one: every act on a role of the group hears `unavailable`, and the owner of a suspended agent hears `waits`, since a listener may keep mail for it.
The log says `the stores hold an earlier record of a group than this process has read, or none`, with the record that the process has read.

1. Let each of the other servers lead the streams `KV_envoy_role_groups` and `KV_envoy_role_groups_copy` in turn.
   The errors end once a server leads that holds the latest record of one of them.

2. If they go on under each server, run `envoy-role-service groups write` with the two records from the log.
   Take those with the highest number that any process names.

### Two records that name different sides

The log says `the two stores name different sides or moves of a group, and no number says which is later`, and every role of the group hears `unavailable`.
Nobody but you can say which record is right: the group is with the side that took its messages last.

1. Print both with `envoy-role-service groups`.

2. Delete the wrong one from its bucket, for example with `nats stream purge KV_envoy_role_groups_copy --subject '$KV.envoy_role_groups_copy.group.rest'`.
   The other one counts at once, and the next minute pass writes it into the bucket that you emptied.

If the log says `a store holds a record of a group that this release cannot decode`, a later release wrote it: run that release again.

### No good record in either bucket

If every value of a record is spoiled in both buckets, no process that starts can say which side serves the group.
Run the same command with the records from the log of a process that still runs, or with the side that you know to serve each group.
It notes a loss of the leases then, so that each process follows it.

## Logs

Logs are JSON on standard error.
Each send that the service finds no fault in writes one line `role send`, with `publication_id`, `caller_kind`, `caller`, `outcome` and `reason`.
The line of a hand-over has `elapsed` too, and its `handover` is `answered` (with `listener_status`), `no_listener`, `no_answer`, `unreadable_answer`, or `none` where nothing was handed over.
A send that the service turned away before that writes one line `role send refused`, with the same fields but the last two, and with an `error` where the reason alone does not say what is wrong.
No line holds an envelope, a token or a value of an `authority` other than the caller's name.

## Stop

SIGTERM or SIGINT turns `/readyz` to 503 and ends the subscription, so another process of the service takes the next send.
Each send and call that runs gets its answer, for which the service waits at most `native.RolePassWait` and two seconds.
The process then exits 0, so give it a stop limit of 15 seconds or more.
A second signal ends it at once.
