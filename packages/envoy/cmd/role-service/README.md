# Role service

`envoy-role-service` answers role sends and the calls of a role's holder over NATS, also those that a listener passes on for its own callers.
It serves the roles of each group whose record names it ("Which side serves a role"), and keeps their holders and their messages in stores of their own on NATS.
A send for any other role, and a question who holds one, it passes on to one Envoy listener.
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
  The same entry lets a daemon ask who holds a role of its project, and the service answers it ([Calls of a role's holder](#calls-of-a-roles-holder)).
  Where a listener serves the role, a daemon's hand-over stores no new copy of its message.
  If nobody holds that role live, the answer is `refused` unless the listener already keeps that message from a try by its own route.
  That repeat is answered `stored` with the kept copy's event id.
  The listener knows it by its key and its words, where the copy names the daemon's own session or none.
  While the listener cannot read the role's kept messages, the answer is `unavailable`, and the daemon tries again.
  A hand-over also asks for no receipt when the holder has taken the message, unlike a message that the daemon sends by the listener's own route.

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
A listener's ceiling states `listener:<identity>` as its `on_behalf_of`, and a session states what the `authority` of its token's answer holds, with the word `member` where the answer has it.
A listener's ceiling that states `member` is refused.
It reads the values and writes them as `native.EncodeTokenAnswer` or `encodeTokenAnswer` does, which the clients' request encoders do by themselves.
The bytes of the answer are no text to copy: its JSON writer can escape a character, such as the `&` of `a&b@example.com`, and a send with that text is refused.

## Move to the role service, and back

The service runs only on a NATS server whose auth callout the auth service (`envoy-broker`) answers.
A hub with no auth callout gets no role service: there each client could speak for another, so no listener takes a hand-over.
A static user whose rules somebody writes by hand could do the same on any hub: keep `envoy.roles.v1.>` and `_INBOX_envoy.role-service.>` out of such rules.

`BROKER_NATS_SERVICES` of the auth service needs these entries, each `<kind>/<machine id or ->/<scope>=<account>`:

| Program | Entry | What it adds |
| --- | --- | --- |
| The role service | `role-service/-/*=<account>` | It takes sends and calls, hands sends and questions who holds a role over, and answers them. |
| The role service's stores | `role-storage/-/*=<account>`, for the same token | It keeps holders and messages, marks each change of a holder, pushes to a holder, and wakes an agent. |
| A Dispatch | `dispatch/<machine id>/*=<account>`, the entry that it has already | It may send as `dispatch`, `<machine id>`. A machine id that holds a dot gives no right to send. |
| A Legion daemon | `daemon/-/-=<account>`. With `daemon/-/*` it cannot send. `daemon/-/-` also lets the daemon read the events of private projects only where they are its own. | It may send as `daemon`, `<project token>`, for each project of its account, once it has its row in `ENVOY_ROLE_TRUSTED_SCOPES` too. |
| A listener | `listener/<machine id>/*=<account>` or `webhook-listener/<machine id>/*=<account>`, the entry that it has already | It takes hand-overs, and passes calls of its own callers on. |
| The listener beside Dispatch | `dispatch-listener/<machine id>/*=<account>`, in place of the `dispatch` entry that it had (`packages/envoy/infra/docs/gcp-dispatch-inputs.md`, "NATS workload identity") | It passes calls of its own callers on. It takes no hand-overs. |
| An edge listener | `edge-listener/<machine id>/<projects>=<account>`, the entry that it has already | It passes calls of its own callers on, about the roles of its projects alone. |

A Dispatch and a session need no setting of the role service: the entry gives the one its right, and its own token the other.

Move in this order, so that each program finds what it uses:

1. The auth service, first with the new release and then with the new entries.

   It comes before the listeners because it gives them the right to read who serves a role.
   Behind an auth service that does not give that right, a listener of this release ends at its start and names what is missing.
   So bring the new listener up before the old one ends, and before a replacement under hold look first which release the auth service runs.

   Only from login level 2 on is every other login denied the role service's stores (`packages/envoy/natslevel/records/2.json`): below it, an auth service of an older release can still answer a sign-in, without those denies.
   The bucket `envoy_role_groups_copy` is denied to every other login only from the login level of the writer families on, the first whose record in `packages/envoy/natslevel/records` names it.
   A deployment that relies on these denies needs its hub's `loginLevel` at that level or above.
   `packages/envoy/infra/docs/nats-hub.md`, "The login level", says how to raise it and what to check first.

2. Where the hub is at the layout step `containment` (`accountLayout`, [The account layout](../../infra/docs/nats-hub.md#the-account-layout)): the hub's accounts, on every server.

   There the auth service gives a listener the right to read who serves a role, and the hub's own file gives it the way to those stores, one import for each read.
   With the new auth service and the old file, a listener of this release starts, stays ready and answers "try again" for every role, also before any group has moved.
   So deploy the hub with the render of this release, which restarts the servers one after another, and wait until each of them reports the new file ([The file that each server runs](../../infra/docs/nats-hub.md#the-file-that-each-server-runs)).
   At the step `first-hold`, and on a hub without a layout step, the listeners reach those stores already.

3. The listeners.
   Wait until one has `envoy_listener_role_pass_subscribed` and `envoy_listener_role_question_subscribed` at 1: it then takes this service's sends and answers its questions who holds a role.
   A listener that ran before the auth service's upgrade gets there when it signs in to NATS again, within 15 minutes, or at once after a restart.
   An edge listener never gets there, and neither does the listener beside Dispatch (`ENVOY_NO_SESSION_CONSUMER_GRANT`): the auth service gives them no such right.
   Without that setting, the listener beside Dispatch asks its hub for the role service's sends all the same, and the hub and the listener each log the refusal at ERROR.
   So the setting stays on that listener: Dispatch's NATS user is not to take hand-overs, and no grant is widened for it.
   The listeners write the presence records by which this service judges whether a role's holder is alive.
   A listener gets that right from the auth service at its next sign-in, and one with a static user once its hub has reloaded the new rules.
   Until then each registration and each stop waits up to 400 ms for its write, and the NATS server logs each write that it refuses.
   `envoy_listener_presence_writes_total` counts them under the `outcome` `failed`, and a holder with no record counts as gone here.
   The Envoy image's label `org.cybermonklabs.envoy.role-rules` tells a deployment beforehand what the image's listener does with role sends, so that it can refuse one that promises too little: `0` takes hand-overs, `1` also reads who serves a role and passes the calls about a role of this service on, and an image with no label does neither.
   The release whose listener promises more raises the value (`rolerules.RoleRules`, which lists what each value promises), with the label in `docker/Dockerfile`.
   A listener that runs says the same in the name of its connection to NATS, `envoy-listener <instance> role-rules=<value> role-keys=<yes or no>`: `no` is one that signs in with no service credential, and it serves every role whatever the records say.
   Move no group while a listener of the stack says less than the program that moves the group asks for.

4. The role service.
   Make its stores first, and with them the record of each group, which names the listener ("Which side serves a role").
   The service is not ready before it has opened each store.
   From that moment the listeners need the two buckets of the groups' records too, also while both groups are still theirs ("What a listener does with a role").
   Write the records into the bucket `envoy_role_groups` alone, each with the present time in seconds since 1970 (`date +%s`) as its `number`.
   The service is ready without a group's record, but then each send to a role of that group hears `unavailable`.
   `envoy_role_service_group_stores_differ` stays 1 with this release, because no program writes into `envoy_role_groups_copy` yet, and an empty bucket counts like a lost one.
   Wait until `/readyz` answers 200.

5. The programs that send to it.

Go back in the other order:

1. The programs that send to it.

2. The role service: stop it.
   A release that does not know unnamed senders cannot read a message that one of them left for a role, and counts it in `envoy_role_service_unreadable_copies`.
   Leave its stores where they are.

3. The listeners.
   Delete the stores only once every listener of the stack runs a release that reads no record of the groups: one that has read a record answers "try again" for every role once both buckets are gone.

4. Where the hub is at `containment`: its accounts, once no listener of the stack runs a release that reads the records of the groups.
   One that does answers "try again" for every role, at the latest 10 seconds after it has lost those imports.

5. The auth service, first its entries and then its release.
   It does not go below the first release that lets a listener read the records of the groups while a listener of the stack reads them, or that listener ends at its next start.
   Take `role-service/-/*=…` and `role-storage/-/*=…` out of `BROKER_NATS_SERVICES` **before** the auth service goes back.
   A release from before the role service refuses to start on either entry, and while the auth service is down, no program that signs in through it can connect to NATS.
   A hub at login level 2 takes no answer from a release that offers only lower levels, and "The login level" says when a level may go down again.
   Where `BROKER_NATS_LOGIN_DATABASE_URL` is set, never take the auth service below the release that knows this setting ([The login's own database](../../infra/docs/nats-hub.md#the-logins-own-database)): an older one reads its own database, and so knows neither the newest hold nor a session's stored path.
   Once a stack has offered `native`, never go below the release that stores the sessions' paths ([A session's mail path](../../infra/docs/nats-hub.md#a-sessions-mail-path)): an older one ignores a stored `native` path and gives the session rights on the wrong side.

## Connections and stores

The service connects to NATS with its token as the password: as the CONNECT user `role-service` where the requests come, and as `role-storage` to its stores.
The hub ends each connection 10 minutes after its sign-in at the latest (`natsgrant.MailLoginLife`), whatever the token's expiry, and no connection is made again in place.
The auth service sets that end by its own clock, so the service also takes a connection that has up to 10 seconds more.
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
A connection that the hub never ends, or ends later than that, counts as a missing store.
The process looks again every 2 seconds, and starts once the store is right.
Only the groups' records lie in two buckets, and the service starts with one of them ("The two buckets of the groups' records").

A process that has started and then cannot reach a store answers each call and each send `unavailable`.
It hands no send to a listener then: only the stores say which side serves a role, and a message that a listener stores for a role of this service reaches nobody.

## Which side serves a role

The roles are in two groups, the small one, whose record lists its roles, and the rest.
Each group's record (`roles.Group`) names a side:

- `listener`: this service passes a send and a `read` on to a listener, and every other call about a role hears `unavailable`.
  What a listener passed on goes to no second listener: a send, a claim, a release or a `read` of one hears `unavailable`, and nothing is stored or changed.

- `moving`, or no record that counts: neither side takes anything, and each send and each call about a role hears `unavailable`.

- `service`: this service serves the group.

A replica may use the answer for 10 seconds, and an act ends 30 seconds after that read.

Two calls are about no single role.
`successors` gets its answer whatever the records say.
`holders` lists the roles of the groups that this service serves and of a group that moves away from it, and hears `unavailable` while one of the two records is missing.

Outside a hold, the grants of this repository let only the service's own login `role-storage` write a group's record or delete a key of the role stores, and the service writes no group's record.
So the step that makes the stores, and whoever moves a group or deletes a key, needs a login that has these rights.

Write a group's record into the bucket `envoy_role_groups` alone, and never into `envoy_role_groups_copy`.
Move no group before a release of the service fills that bucket: until then the loss of `envoy_role_groups` loses the side of every group.

Each record has a `number`: the present time in seconds since 1970 (`date +%s`), or one more than the last number if that is higher.
The higher number is the newer record, and nothing else orders two of them.
A record of this version without a number, or with any other fault, counts as a spoiled one: the last good record under it counts.

Write it with `nats kv create` or `nats kv update`, which name the revision that they replace.
The service takes a record that `nats kv put` wrote for one that the hub was made to store.
It goes on with the last good one and leaves yours over it, and three spoiled values in a row lose the record in that bucket.
If the key had no good record before, every send to a role of the group hears `unavailable`.

Delete a key of the role stores with `nats stream purge KV_<bucket> --subject '$KV.<bucket>.<key>'`.
`nats kv del` writes a marker, which the service takes for one that the hub was made to store, and `nats kv purge` writes one that these stores refuse.
Note the time of a deleted lease as `leases_lost_at` in the record of the role's group, with a new `number` and with `nats kv update`.

### What a listener does with a role

A listener that signs in to NATS as a service reads the same two records, each every 2 seconds, and every 200 milliseconds while a group moves.
A record serves for 10 seconds from the moment its read was sent.

| The record of the role's group | What the listener does with a claim, a release, a send and a lookup |
| --- | --- |
| names the listener, or the hub has no stores of the role service, also while it is silent afterwards | It serves them itself. |
| names the service | It passes each on once, with the rights of its caller. It writes nothing for the role on its own side, and its answer has the form of its own answers. |
| is `moving`, or nothing that counts was read for 10 seconds | It writes nothing and answers `503` with `Retry-After`: the caller tries again. |

- That the hub has no such stores is the one answer that silence does not end, as long as the listener has read neither record and still looks.
  Only NATS's meta leader can say it, so without that leader each role of a stack that runs no role service goes on.
  Silence is a question to which no word of the hub came, whatever ended the wait, or the hub's word that JetStream has no leader.
  Everything else is a sign and ends it for both records, also where silence follows it: no responder, a refused right, a store that is there without a leader, the other stores of the service, and a listener without any connection.
  A sign stands for its own record until that record is read again as having no such stores.
  The 10 seconds count from the last good answer, so a sign that comes after a longer silence stops every role at once.
  Each of the two buckets is judged by itself, so silence from one hides no sign from the other.
  An installation that is not finished keeps the 10 seconds too.
  A listener that goes by that answer has no sample of `envoy_listener_role_group_number`, so move no group while a listener of the stack has none.

- A listener that starts while NATS's meta leader is silent has never heard that there are no such stores, so it answers "try again" for every role until that leader is back.
  Restart no listener then.

- A listener that was away when a group's move was checked, such as one on a machine that slept, can act by its old answer until its next look, some seconds.

- Once the stores are there, a listener needs one of the two buckets to answer.
  More than 10 seconds without a leader for both stop every role of the stack, also before any group has moved.

- While both buckets are gone and a group is on the service, start no listener again and roll none out: a listener that starts then finds a hub without a role service, and serves every role itself.

- A Dispatch has to ask this service itself before a group moves.
  `DISPATCH_ROLE_DELIVERY=service` makes it send its comments, messages and events for a role here.
  Its question who holds a role still goes to a listener.
  At a listener it hears "try again" for a role that the listener does not serve, which counts under the cause `dispatch_through_listener`.
  The listener's list of all sessions answers Dispatch as before, with the roles that the listener serves.

- `keep: false`, `keep_for` and a claim's `if_claim_revision` have no meaning here: for a role of this service the listener refuses them with `400` and names the field.
  It takes `keep: false` from a Legion daemon that signs in as itself and from a caller that names no session, since this service keeps no message of either for a role without a live holder.

- The list of a session's roles at a listener holds the roles of both sides.
  It hears "try again" while this service does not answer or states no `number` for a group, so run no replica of an earlier release beside a group on `service`.
  It can hear it for 10 seconds after each change of a group's record too, since a replica of this service goes by the old record for that long.

- The stamp of a message that the listener delivers itself names its sender's roles of both sides.
  Those of this service come from the last list that the listener has read, however old, and from each claim and release that it has passed on since.
  No send waits for a list.
  A message to a role of this service goes out from here, and its stamp is the sender's session id alone.

The listener's `/metrics` say how it reads:

| Metric | What it says |
| --- | --- |
| `envoy_listener_role_group_number` | The `number` of the record that it goes by, by `group` and `side`. The alert `envoy_role_group_listeners_differ` fires where listeners of a stack go by different ones. |
| `envoy_listener_role_group_read_age_seconds` | How long ago that read was sent. From 10 on, the roles of the group hear "try again". |
| `envoy_listener_role_group_stopped` | 1 while no record of a `group` counts for the listener, so that the group's roles hear "try again", and 0 while one does, also in a move, and where the hub has said that it has no role service and has only been silent since. With a fixed key of the hub the listener has no sample. The alert `envoy_role_group_stopped` fires after a minute of 1. |
| `envoy_listener_role_group_store` | What each of the two buckets last said, by `group`, `store` and `said`. `spoiled` says that its newest value is no record. Where an earlier good one counts, the roles go on. |
| `envoy_listener_role_try_again_total` | The answers "try again", by `cause`. A few of `moving` in a move are normal. Every other cause says what is missing. |
| `envoy_listener_role_lane_messages_elsewhere_total` | The messages that a program wrote straight into the stream for a role that the listener does not serve, by `side`. The listener keeps each for its hour and hands it to nobody. For one on `service` it also logs a line at ERROR. |
| `envoy_listener_role_sends_too_large_for_service_total` | The sends that this service refuses for their size, by `caller_kind` and `side`. With `side` `listener` they are still delivered, and would not be once the group moves: look at it before a move. |

One line in the listener's log names each change of a side, and one at ERROR says that no record counts.
That line is at WARN while the listener goes on by the answer that the hub has no such stores.

A listener can wait although both buckets hold a good record: it has read a higher `number` before, or another record under that one.
Its `envoy_listener_role_group_number` stays at the highest number that it has read, and `said` is `older` for a bucket with a lower one.
A listener that started later follows the record that is there.
A record under a higher `number` ends that for both.

### The two buckets of the groups' records

Each group's record lies under one key in two buckets, `envoy_role_groups` (the first) and `envoy_role_groups_copy` (the copy).
The service reads both and writes neither, and `roles.JoinGroup` says what counts:

- The record with the higher `number` counts, with its own `leases_lost_at` and `restored_at`.

- Where one bucket is missing, does not answer, or has no good record or a lower number than was read before, the other bucket counts.
  If that one holds the record, no role stops.

- A process that has read both of two different records under one number, at once or one after the other, serves nobody in the group until it reads a higher number, also while one of the buckets is silent or gone.
  A process that starts while one of the buckets is silent cannot know of another record there, and follows the one that it reads.
  Write the right record into the first bucket with a higher number.
  In one bucket the upper of two such records has replaced the lower one: a process that starts then follows it.

- Nobody serves the group while one bucket has a record of a later version than this release knows, whatever its number.
  A process does not remember such a record: once that bucket is silent, it follows a good older record in the other one.
  Run the release that wrote it.

- Nobody serves the group at a process that has read a higher `number` than is left, as after the loss of a bucket that alone had the last record.
  The log names that number as `remembered`, and a wrong clock can have left one above the present time.
  Write the right record into the first bucket with a higher one.

A call about a role of such a group hears `unavailable`, and the caller tries again.

While the two buckets do not hold the same good record of each group, or nobody serves a group, `envoy_role_service_group_stores_differ` is 1, and the log names the bucket, the key and why.
A lost bucket stays empty after somebody has made it again, with the settings of the other one, and the roles go on with the other one.

The service does not start while both buckets are missing, or while one that is there has settings that could lose a record.
While the first bucket does not answer, a new process does not start, because it cannot know whether the records are written yet.

When both buckets are gone, or a key in both of them, no program writes the record again by itself:

1. Find out which side served each group last.
   With the wrong side, the roles get two holders.

2. Make the buckets that are missing.

3. Write each missing record into `envoy_role_groups`, with the present time in seconds since 1970 (`date +%s`) as its `number`, or one more than `remembered` in the log if that is higher.
   Every process follows it then.

Whoever installs the stores can say in the metadata of the stream `KV_envoy_role_groups` that the records are not written yet, with `envoy_group_keys` set to `unwritten`.
While it says so, the service does not start and names the entry, since it cannot tell such a bucket from one that has lost its records.
Take the entry out once both records are written.

## Sends

The request and the answer are `RoleSendRequest` and `RoleSendAnswer` of `packages/envoy/listenerwire/native`.
The service refuses, before it hands anything over and also while every place for a running send is taken:

- a request that it cannot read, and an envelope whose topic, or whose `role` where it states one, is not the request's role (error `400`);

- a `publication_id` that is not the envelope's `dedupe_key` (error `400`).
  From a `dispatch` caller it takes `bus.KeptAttemptMsgID` of that key, the role and an attempt of 2 or more too, which is Dispatch's repeat of a message whose kept copy expired;

- a source that the caller may not state (error `403`): a Dispatch states `dispatch`, and every other caller `agent`.
  So no agent writes to a role as a person or as another publisher.
  An envelope's member counts under its exact name alone.
  One that states it under a second name too, as `Source` beside `source`, is refused with error `400`, or with `403` where its exact `source` is one that the caller may not state;

- an `authority` that is missing, cannot be read, is longer than 16 KiB, is not the one text of what it holds, lacks a member, has a member that this release does not know, or does not fit the subject, a daemon's row or a Dispatch's one scope (`refused`, `forbidden_caller`).
  The caller may repeat such a send once the setup or a program is corrected, while the errors above say that the message itself is wrong.
  Where both are at fault, the answer is the error, since the same message fails again under any setup;

- a session that names another session as the source (`refused`, `sender_mismatch`);

- a caller that has no right to send at all (`refused`, `forbidden_caller`);

- a listener that delegates nobody, that names a caller other than a session, a Legion daemon or an `unnamed` one, such as Dispatch or an operator, or that names a daemon by anything but the token of the one project that it states (`refused`, `forbidden_caller`).
  The service refuses this one before it judges the message, so the answer is no error even where the message is at fault too.

A send that has a place and whose hand-over is larger than the NATS server's maximum payload is refused too (`refused`, `too_large`).

An error is a NATS message with the headers `Nats-Service-Error-Code` and `Nats-Service-Error`.
The answer goes only to a subject under the caller's own reply prefix: `_INBOX_envoy.<kind>.<identity>[.<context>].roles.`, and for a listener `_INBOX_envoy.listener.<identity>.roles.<context>.`.
A request with any other reply subject gets no answer, and no listener is asked.
The caller's inbox beside that prefix is refused too, because what reads it may take any message for the confirmation of a write.
`projects` in a request decides nothing.

Where this service serves the role, it stores the message and answers `delivered`, with the holder, if an agent that runs holds the role and may see it, and else `stored`.
Four sends are kept only for a holder that runs: a `connected_only` one, a daemon's, an operator's that names no session to tell of its end, and an unnamed sender's.
To anyone else they are `refused`, as a listener refuses them, but a daemon's is `stored` for an agent that is suspended.

A message can ask in its payload to be given to the agent in one mode (`delivery.mode`: `aside`, `btw` or `steer`).
Where the role's holder does not take that mode, or the mode cannot be read, the send is `refused` with `forbidden_mode` and nothing is stored.
What the holder takes stands in its presence record (`capabilities`), so this holds for a silent holder too, as long as its record is there.
Where nobody holds the role, or no record says what its holder takes, the mode decides nothing here, and the agent that reads the message decides.

Where a listener serves the role, its answer becomes the send's answer:

| Listener | Send answer |
| --- | --- |
| `200` | `delivered`, with the stored message's `event_id`, and the session that the listener names: the role's holder, or the stopped agent whose Legion daemon took the message. The listener names none that the caller may not see |
| `202` | `stored`, with the stored message's `event_id`: the message is kept for the role's next holder |
| `200` or `202` for another message under the same id: another sender's, or one of the same session or daemon with other words | `refused`, `key_taken` |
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
A session that names itself as the source is known by its name and by the same fields, so other words under an id that it used before get `key_taken`, and nothing of them is stored.
On the listener's own route it hears `duplicate: true` with its first message instead.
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
A message that Dispatch sends again does not wait for its own kept copy, not even while the claim of a listener that died stands on it.
Where that copy lies far behind the last one that was handed over, the listener first reads the kept messages of all roles up to it.
If the 4 seconds of the send end before that, the answer is `unavailable`, and a repeat goes on from what the listener has read.
A message also does not wait where NATS lists a kept message of the role, or the record of how far they are handed over, and cannot read it, because the listener could then hand none of them over.
The same holds for another role's kept message that lies before this role's next one, because the listener finds that one by reading the kept messages of all roles in turn.
It is forwarded, or kept and answered `stored` where the role has no live holder.
That answer is also given where NATS cannot read that record and another hand-over lost the answer to its forward of the message, because only the record says so.
A kept message that had not reached the holder yet can arrive after newer ones once NATS reads the lane again.
For a message that it forwards, the listener logs `listener role send does not wait for its role's kept messages: NATS lists a kept message, of this role or another, and cannot read it`: check the storage of the stream's leader.

## Calls of a role's holder

Beside the sends, the service answers `claim`, `read`, `catchup`, `receipt`, `refuse` and `release` on `envoy.roles.v1.<call>.session.<session>.<context>`, `read` from a daemon and from Dispatch too, `holders` from Dispatch, and `successors` from a listener and from `catchup`.
On a hub neither of the last two hears an answer to `successors` yet:

- A listener: the service may publish into its inbox only under `_INBOX_envoy.listener.<machine id>.roles.`, and it gives no answer to a `successors` whose reply subject lies there.

- `catchup`: no grant lets the service publish into its inbox.

The requests and the answers are in `packages/envoy/listenerwire/native` (`role_calls.go`, `leaseread.go` and `role_chain.go`).
Each call states the caller's scope in the header `Envoy-Role-Authority`.

| What the service meets | What the caller hears |
| --- | --- |
| A request or a header that it cannot read, or a scope that is not the session's or the listener's | `unavailable` with a wait of 60 seconds, and an error in the log. The caller keeps its role |
| A daemon whose scope is not its row in `ENVOY_ROLE_TRUSTED_SCOPES`, or a Dispatch that states another scope than its one | `not_allowed` to a `read`, and an error in the log |
| No connection to its stores, or 256 calls under way | `unavailable` with a wait of 5 seconds |
| A role that a listener serves | The listener's own answer to a `read`, for which the service waits `native.RolePassWait`. `unavailable` with a wait of 5 seconds to every other call, and to a `read` that no listener answers, which writes a warning to the log |
| A role that moves | `unavailable` with a wait of 5 seconds |

### The mark of each change of a holder

Before a `claim`, a `release` or the clean-up changes which session holds a role, the service stores a mark on `notifications.envoy.holder.<role>` in `ENVOY_NOTIFICATIONS` (`bus.HolderMove`).
`<role>` is the role's key (`rolelease.Role.Key`): the role itself where its name says its project, as each role of a Legion project does, and else `<project>.<name>`.
A listener's review of a role of this service names the same key.
Each mark expects the role's last mark, or none for the first, so two writers cannot both mark one change.
A listener that sends a review to the role's holder reads the last mark before it asks who holds the role, and its copy is stored only while that mark is still the last one.
A write that keeps the holder's session, such as a renewal, a gap or the time at which the holder went, writes no mark.

- The service writes the lease only while the mark is the last one and it has read the same lease before and after it read that mark: else it reads both again.
- A failed mark leaves the lease as it is, and the call hears `unavailable`.
- The service sends no write of the lease later than 5 seconds after the time of its mark.
  The mark's `give_up_at` is 15 seconds after that time: the 5 seconds and the 10 that two clocks may differ.
- Where the write of the lease loses to another write, or comes too late, the service marks the session that holds the role then.
- Each minute pass marks the holder again where the last mark of a role with a lease names another session and its `give_up_at` has passed.

The login `role-storage` publishes on `notifications.envoy.holder.>` and reads a role's last mark with `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` (`natsgrant.RoleStorage`).

### Calls that a listener passes on

A listener passes on a send, a `claim`, a `release` and a `read` for a caller of its own, and asks for `holders` in its own name, each on `envoy.roles.v1.<call>.listener.<machine id>.<context>`.
Its authority holds its own scope, the `ceiling`, and the caller for whom it calls, `delegated`.
Such a caller is served as when it calls itself, but for these points:

- A listener of some projects reaches the roles of those projects alone, whatever its caller may see, and no role without a project.
  Outside of them a claim and a `read` hear `not_allowed`, a send `topic_not_in_project`, and a release `unavailable`, and nothing is written.
  `holders` names it only the roles of its own projects.

- A `claim` and a `release` need a session in `delegated`: without one the claim is refused with `not_allowed`, the release hears `unavailable`, and an error stands in the log.
  A `read` is for a session, for a Legion daemon or for nobody, and hears `not_allowed` for any other caller, and for a daemon whose name is not its one project's token.
  A daemon reads the roles of its own project alone, and needs no row in `ENVOY_ROLE_TRUSTED_SCOPES` for it.
  Through a listener of some projects, a daemon also hears of a holder whose session names none of those projects, since it takes `no_lease` for a role that nobody has claimed.
  Another session that asks through the same listener hears `no_lease` of such a holder.
  With no `delegated` the `read` sees the public projects alone.

- Behind a listener of some projects, the next session of a process keeps the role as elsewhere, but the service writes no record that it took its predecessor's place, since it cannot know whether the two belong to those projects.
  A claim of the same person on another way counts as another person's.
  So such an agent gets its predecessor's direct mail from the listener alone.

- A session that claims through a listener gets no push for its mail.

- A caller whom nobody verified (`on_behalf_of` is `unverified`) never counts as the same person as another one, so its session follows no other session in a role.

- A send for a caller that names no session has the kind `unnamed`.
  Nobody hears that such a message ended unread.
  Without a holder that runs it is refused with `no_source_session`, also where the listener has `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION`: that setting has an effect only on a role that a listener serves.
  This refusal names no holder, so the listener then asks who holds the role, and answers `404` with that holder and its state, as for a role of its own.
  It asks as itself, and hears of public projects alone: a holder whose projects are all private reads as no holder, as it does for a role of the listener.
  A holder that lives by then is named as unresponsive: a repeat under the same id hears the same refusal, and one under a new id reaches the holder.
  The service knows a repeat by the sender and the id, and every `unnamed` caller whom nobody verified is the same sender, behind whichever listener.
  So a second text under the same id hears the first one's answer, `delivered` for example, and is not stored.
  Whoever passes such a send on puts a digest of the text into the id.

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
`caller_kind` is `session`, `listener`, `dispatch`, `daemon`, `operator` or `unnamed`, and never says which one: the log line's `caller` does.
A send that a listener passes on for another caller counts under that caller's kind once its rights are proven, and under `listener` before.
A send for nobody, or for a caller for which a listener may not send, stays under `listener`.
Read each kind for itself: the sends of one agent that succeed can hide that every send of Dispatch is refused.
Each kind reads 0 for every pair below from the start, and there is no other pair: no text from a caller or a listener becomes a label.
A send whose subject names no caller counts as `caller_kind="unknown"`, `error`, `foreign_reply`.
`delivered` and `stored` have an empty reason.
The service sets the reason where it decides the send, so it says more than the `reason` in the caller's answer.
The log line of a send has the same `caller_kind`, `outcome` and `reason`, and the listener's log line has the same `publication_id`.
One line has none: a listener that answers `role_pass_unavailable` has not proven who sent the hand-over, so it repeats nothing from it.

| `outcome`, `reason` | Meaning | What an operator does |
| --- | --- | --- |
| `unavailable`, `no_listener` | No listener takes hand-overs. | Look for a listener whose `envoy_listener_role_pass_subscribed` is 1. Where it is 0, read `role pass not subscribed`, `role pass refused`, `role pass stopped` for an unguarded server, `role pass not confirmed` for an unanswered subscription, or `role pass interrupted` for an ended connection. A reconnect hook or an independent confirmation retry can confirm a new subscription on a guarded hub. A stopping listener also shows 0. |
| `unavailable`, `no_answer` | No answer came in `native.RolePassWait`, or the connection was lost meanwhile. | Find the `publication_id` in the listeners' logs. Check the listener that took it, and NATS. |
| `unavailable`, `no_connection` | This service lost NATS before it handed the send over. | Check the NATS server and this service's log. |
| `unavailable`, `too_many_sends` | 32 sends ran in this process already. | With `no_answer` beside it, repair the slow listener. Alone, run more processes of this service. |
| `unavailable`, `unreadable_answer` | A listener's answer, a refusal among them, is one that this release cannot read or pass on. | Compare the releases of the two. |
| `unavailable`, `stores_unavailable` | The service could not read or write what the send needs, the role moves, or its clock and the stores' are more than 10 seconds apart. | Read the warning or the error of the same time in this service's log, and check NATS. The callers repeat the send under the same id. |
| `unavailable`, `listener_serves` | A listener passed the send on, and the record of the role's group names the listener. | A few in the seconds after a group has moved are normal. Else that listener reads another record than this service: find `through_listener` in the log, and compare `envoy_role_service_group_side`. |
| `unavailable`, `sender_rate_limited` | One sender spent its limit, here or at the listener. | Find the `caller` in the log. The service itself needs nothing. |
| `unavailable`, `listener_unavailable` | The listener answered `503`: it is at its own bound, it stops, it takes no role send now because its NATS connection was replaced or asks for no credential, NATS did not answer it, the stream does not store the role's kept lane, or it is full and refused to keep a message of Dispatch. | Read which in the listener's log line: its `outcome` is `role_pass_busy`, `listener_stopping`, `role_pass_unavailable`, `bus_unavailable`, `subject_not_deployed` or `stream_full`. A `role_pass_unavailable` line has no `publication_id`: find it by its time. A few at a listener's restart are normal. |
| `unavailable`, `listener_maybe_stored` | NATS did not confirm the listener's write, the listener kept the message and could not tell whether the role's new holder has it, or the stream knows the message and no copy of it can be read. | Check JetStream, and read the listener's `kept role drain` lines for the role. The callers repeat the send under the same id. |
| `unavailable`, `listener_failed` | The listener answered another `5xx`, such as `500` for a role record that it cannot read and `504` for a message that was not stored in time. | Read the listener's log line. `listener role send ended behind an older message that is kept for its role` names the event that is in the way (`older_event_id`, `older_sequence`) and its age: read the listeners' `kept role drain` lines for that role. `listener role send ended because it could not read its role's kept messages` says why in its `error`. With an error of NATS's, check JetStream. With `the listener's walk has yet to find it`, the listener was still looking for the role's next kept message, and the caller's repeat goes on from there. |
| `unavailable`, `listener_publish_denied` | NATS denied the listener's own publish. | Check the listener's entry in `BROKER_NATS_SERVICES` and the release of the auth service. |
| `ended`, `expired` or `recipient_refused` | A repeat of a send whose message has ended since: nobody confirmed it for 72 hours, or its holder refused it. | Nothing here. |
| `error`, `invalid_request` | The request, its envelope or its id is wrong, or its source is not the caller's own. | Correct the caller's program. The log's `error` says what is wrong. |
| `error`, `foreign_reply` | The reply subject is not the caller's own, so nothing was answered. | Find the subject in the log, and look at that caller: a wrong program, or an attempt to make this service publish elsewhere. |
| `error`, `listener_refused` | The listener refused with a status that the send answer has no reason for. | Read `listener_status` and `error` in the log. |
| `refused`, `unclaimed`, `holder_lapsed` or `session_stopped` | The role has no live holder, and nothing was kept. | Nothing here. Start the agent if the role should have one. |
| `refused`, `no_source_session` | The role has no live holder, and the listener kept nothing, because the message names no session that could hear that it expired. | Nothing here. The caller may name its session. |
| `refused`, `forbidden_caller` | The caller's `authority` is at fault, the caller has no right to send at all, as with a read-only or an approve-only scope, or a listener sent for nobody or for a caller for which it may not send, such as Dispatch. The log's `error`, where there is one, names the member at fault, says that the authority is not this caller's, or says `a listener does not make this call for such a caller`. | Without an `error`: give the caller the right to send, if it should have it. With `a listener does not make this call for such a caller`: look at the program of the listener that `caller` names. No right is missing. With another `error`: correct the row of a daemon in `ENVOY_ROLE_TRUSTED_SCOPES`, or bring the caller's program and this service to releases that know the same members. |
| `refused`, `topic_not_in_project` | The caller may send, but not to this project. | Name this project in the caller's token or entry, if it should send there. |
| `refused`, `sender_mismatch` | A session named another session as the source. | Look at that session's program. |
| `refused`, `forbidden_mode` | The holder does not take the delivery mode that the message asks for, or that mode cannot be read. | Nothing here. |
| `refused`, `too_large` | The message does not fit. | Nothing here. The caller sends less. |
| `refused`, `key_taken` | Another message has this id: another sender's, or one of the same session or daemon with other words. | Nothing here. The caller uses a new id. |

The engine has these series, and each replica reports its own:

| Series | Meaning |
| --- | --- |
| `envoy_role_service_pass_completed_timestamp_seconds` | When the last whole minute pass ended. It stands still while a pass fails, and the log says why. |
| `envoy_role_service_oldest_unread_seconds` | The age of the oldest unread role message. |
| `envoy_role_service_live_oldest_unread_seconds` | The age of the oldest one that a holder that runs may see. Above an hour, that agent's library is stuck, or the session does not know that it holds the role. |
| `envoy_role_service_suspended_oldest_unread_seconds` | The age of the oldest one whose holder is suspended. |
| `envoy_role_service_unreadable_copies` | Role messages that cannot be read. Each keeps its place until an operator deletes it, and the log names its role. |
| `envoy_role_service_unreadable_records_total` | Reads of a lease, a link, a suspended role's key, an outcome or a group's record that the store cannot return, that has no good value left, or that this release cannot decode, and reads of [a record of a group with a lower number](#an-older-record-of-a-group) than one that was read. A bucket without a record of a group adds nothing here: `envoy_role_service_group_stores_differ` shows it. Every act on that role hears `unavailable` until an operator deletes the key, which the log names. For an older one, follow its section: it can also come right by itself. |
| `envoy_role_service_foreign_messages_total` | Messages that this service did not store: replaced by the last good value of a record, or deleted from a mailbox. Look in NATS for the client that has answers of the server sent to these subjects. |
| `envoy_role_service_copies_passed_over_total` | How often a page left such a message out. |
| `envoy_role_service_messages_ended_total` | Messages that ended, by `how`: `receipt`, `refusal` or `age`. |
| `envoy_role_service_clock_difference_seconds` | How far this replica's clock and the stores' are apart. Above 10 seconds it answers no claim, release or send, and ends nothing by its age. |
| `envoy_role_service_group_side` | 1 for the side that each group's record names. |
| `envoy_role_service_group_stores_differ` | 1 while the two buckets do not hold the same good record of each group, or nobody serves a group. Where one bucket is enough, the roles go on with it. The log says which bucket, which record and why ("The two buckets of the groups' records"). It stays 1 while `envoy_role_groups_copy` is empty. |

### An older record of a group

A damaged NATS server can name an older record of a group than the newest, or none.
Each process remembers the record with the highest `number` that it has read of each group, from either bucket and over all its connections, also where it could not follow that one and where the bucket failed before the read ended.
Where the leader of one of the two streams names a lower number, or none, nobody follows it, since two sides would then serve the group, and the other bucket counts.
The log names the number that the process has read as `remembered`.
For a lower number it says `the leader names an older record of a group than this process has read, or none`, with the record's `number`, and for none `it has no record`.
For a value that is no record, it also says what is wrong with it, such as `it has no number`.
A process that has just started has read nothing, and believes what the leader names.

Where both name an older one, it counts as a missing one, so every act on a role of the group hears `unavailable`:

1. Let each of the other servers lead the streams `KV_envoy_role_groups` and `KV_envoy_role_groups_copy` in turn.
   The errors end once a server leads that holds the newest record.

2. If they go on under each server, write both records again as they were last into `envoy_role_groups`, each with the present time in seconds since 1970 (`date +%s`) as its `number`, or one more than `remembered` if that is higher.

## Logs

Logs are JSON on standard error.
Each send that the service finds no fault in writes one line `role send`, with `publication_id`, `caller_kind`, `caller`, `outcome` and `reason`.
The line of a hand-over has `elapsed` too, and its `handover` is `answered` (with `listener_status`), `no_listener`, `no_answer`, `unreadable_answer`, or `none` where nothing was handed over.
A send that the service turned away before that writes one line `role send refused`, with the same fields but the last two, and with an `error` where the reason alone does not say what is wrong.
Where a listener sends for nobody or for a caller for which it may not send, `caller_kind` is `listener`, `caller` is that listener, and the `error` says `a listener does not make this call for such a caller` with the kind that it named, or with what is wrong about the daemon that it named.
A `read` to which no listener gave an answer that can be read writes one line `no listener said who holds a role`, with `role`, `project`, `caller_kind`, `caller` and a `reason`: `no_listener`, `no_answer`, `no_connection` or `unreadable_answer`.
No line holds an envelope, a token or a value of an `authority` other than the caller's kind and name, and, for a daemon that a listener named wrongly, its scope and its project.

The lines with an `event` are those of Envoy's event log (`docs/architecture.md`, "Event lines"), which each server of Envoy writes in one form.
This service writes `envoy.mark` at its start and then every 60 seconds, and `envoy.jetstream_api_error` for each request that JetStream refuses.
A request can be refused with nothing wrong, such as the read of a message that ended just before.

## Stop

SIGTERM or SIGINT turns `/readyz` to 503 and ends the subscription, so another process of the service takes the next send.
Each send and call that runs gets its answer, for which the service waits at most `native.RolePassWait` and two seconds.
The process then exits 0, so give it a stop limit of 15 seconds or more.
A second signal ends it at once.
