# Read service

`envoy-catchup` takes the heartbeats of the sessions of Envoy's native path and writes their presences.
Such a session stores nothing itself: each of its processes sends its presence at its start and every 90 seconds, and says when it ends.
The service writes or removes the one key of that process in the bucket `envoy_presence`, and answers.
`packages/contracts/src/envoy-native-heartbeat.ts` holds the form of the call.
`--help` prints the settings and does not connect to NATS.

A session that takes its mail this way also tells the service what it follows, by [the call `list`](#what-a-session-follows), and its heartbeats hear [what mail is new](#the-mail-of-a-heartbeat).
It then fetches [its mail](#the-mail-of-a-session) by the calls `mail`, `receipt` and `refuse`.
By the call `read` it looks at [messages that the log holds](#stored-messages-of-a-topic), which it need not follow.

The program creates no store.
`envoy_presence` has to exist, with `allow_direct`: the storage login reads the service's own record by a direct get.
While one of the two is missing, `/readyz` answers 503, and its body and one line of the log say which.
Without the bucket every heartbeat is `unavailable`; without `allow_direct` heartbeats are written, but not the service's own record.

The mail needs five more stores, and each has to carry its `envoy_stream_id`.
With [two sets of NATS servers](#two-sets-of-nats-servers), each store stands on one of them.

| Store | What the service does there |
| --- | --- |
| The log, `ENVOY_NOTIFICATIONS` | Reads and writes the lists of the sessions. Writes the record of each refusal and the notice to the sender, and reads the refused message for these. Looks for the stored messages of a topic |
| The mailboxes, `ENVOY_MAILBOXES` | Reads where they begin and end, and the copies of the sessions' mail, [old ones](#old-mail) through the consumer `catchup-old-mail` |
| `envoy_session_records` | Reads and writes the record of each session, the copy of its list, and who does the [duties](#what-one-replica-does-for-all-sessions) |
| `envoy_fanout` | Reads how far fan-out is, and each session's newest copy |
| `envoy_private_projects` | Reads which projects are private |
| `envoy_transfers` | Reads at each call the record of the session's move, which `envoy-admin` keeps |

The listener gives the log its identity.
`envoy-infra topology apply` gives `ENVOY_MAILBOXES`, `envoy_session_records`, `envoy_fanout` and `envoy_private_projects` theirs, so run it from this release or a later one before the mail is switched on.
On a deployment with one set of NATS servers, run it with `--set one`: without that flag it leaves `ENVOY_MAILBOXES`, `envoy_session_records` and `envoy_fanout` out.
With two sets, `--set native` on the native servers makes these three, and a run without the flag on the others makes `envoy_private_projects`.
Run no older one on that hub afterwards: it removes the identity, and with it what a recovery wrote beside it, and the mail stays shut until a newer one has run again.
Nothing in this release makes `envoy_transfers` or gives it an identity.
A session that never moved is served while `envoy_transfers` is missing.
One that a move has led here hears `unavailable` until the record of its move can be read: at its first list after the move, and at each later sign-in without the `path_change_saved` of that move.

`read` also takes one CI event by its number from `ENVOY_CI_COPIES`.

While a store that a call needs is missing or cannot be read, the call is `unavailable`, and a heartbeat with mail hears `unknown`. The presences are written all the same, and the replica is ready.

## The first start on a stack

`envoy-infra topology apply` makes `envoy_session_records` with `--set native` or `--set one`, and it does not look whether the accounts have their login level.
Until they have it, the keys of the store are not closed to other logins, and the service trusts what it finds there.
It also goes by the sessions' lists of topics, which stand in the log below `notifications.envoy.list.`.
So keep this order on each stack:

1. Give the servers that hold `envoy_session_records` [the login level](../../infra/docs/nats-hub.md#the-login-level) that closes its keys to other logins.
   With [two sets of NATS servers](#two-sets-of-nats-servers), these are the mail's servers, and the level stands there from the start.
   The log's servers then need no level as long as only test sessions call the service.

2. Look that the store is empty: `state.last_seq` in the stream info of `KV_envoy_session_records` is 0.
   If it is not, delete the stream and make it again with `envoy-infra topology apply`, with the same `--set` as the Job.

3. Start the service for the first time.
   It writes keys of its own as soon as it runs, so a later look does not show whether the store was empty.

4. Before the first real agent uses the service, give the log's servers the level that closes `notifications.envoy.list.>` to every login but `catchup-store`.
   With one set of servers, the level of step 1 closes these subjects too.
   Only then have the topology Job add the lanes of the lists, the refusals and the notices to the log, with [`ENVOY_TOPOLOGY_ADD_LANES`](../../infra/docs/nats-hub.md#the-auth-service).

5. Then look once, before that agent starts, that the log holds lists of test sessions alone.
   The stream info of `ENVOY_NOTIFICATIONS` with the subjects filter `notifications.envoy.list.>` names each list, and its subject ends with the session.
   The list of any other session comes from a login that had no business there, and the service would go by it.
   Find out who wrote it before the agent starts.

## Settings

The program reads only the settings of this table.
A wrong value ends the start and names the setting.

| Setting | Default | Rule |
| --- | --- | --- |
| `ENVOY_CATCHUP_NATS_URLS` | Required | Comma-separated NATS server URLs. One that holds a credential is refused, since the NATS client would sign every login in with it. |
| `ENVOY_CATCHUP_NATIVE_NATS_URLS` | Empty | Comma-separated URLs of the second of [two sets of NATS servers](#two-sets-of-nats-servers), by the same rule. Empty means that one set holds every store. |
| `ENVOY_CATCHUP_NATS_TOKEN_FILE` | Required | Readable file that holds the service token. It is read again at each sign-in. A token of any life will do that is replaced at least four minutes before it ends. |
| `ENVOY_GITHUB_REPOSITORY_RENAMES` | None | Comma-separated `<former owner>/<name>=<current owner>/<name>`, the same as the listeners have. A reference to a CI event can stand under the former name of its repository. |
| `ENVOY_CATCHUP_SOURCE_CHECK` | `false` | `true` or `false`. With `true`, a page of `read` leaves out each message whose stated source may not stand on the subject under which it was first stored, and counts it as `forged`. |
| `ENVOY_CATCHUP_HEALTH_PORT` | `8080` | Decimal port, from 1 to 65535, of `/healthz`, `/readyz` and `/metrics`. |
| `ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS` | `off` | `on` or `off`. With `on`, a replica that has stored no presence in the last 55 seconds does not write [the service's own record](#the-services-own-record). It may be `on` only where `envoy-probe` runs and at least one agent does. |
| `ENVOY_CATCHUP_OLD_MAIL_GIB` | None | Whole number of GiB, 2 or more: what the replica that reads [old mail](#old-mail) may keep of it in its memory. Without it the replica reads none. The pod needs [far more memory than this](#memory-for-old-mail). |

## Memory of the pod

Give the pod a memory limit of 1 GiB and set `GOMEMLIMIT=768MiB`, from the first image that keeps waiting [calls of `list`](#what-a-session-follows) in its memory.
A replica that reads old mail needs [more](#memory-for-old-mail).

A replica holds up to 32,768 sign-ins that wait for a place or for their group.
With 32,000 of them, each a request of 626 bytes, about 455 MiB were measured.
For all that a replica can hold the sum is calculated: about 460 MiB for the sign-ins, and up to about 135 MiB more for 8,192 changes and ends.

The [bounds of 64 MiB and 16 MiB](#what-a-session-follows) count only the messages as they came, not what each waiting call needs beside its message.

## The two logins

The program holds two connections, and [a third one](#two-sets-of-nats-servers) where two sets of NATS servers hold the stores.
All present the same token, and the user name says which grant each asks for (`natsgrant/catchup.go`).

| User | What it does | What it may do |
| --- | --- | --- |
| `catchup-answer` | Takes the heartbeats, the calls and the requests of the move tool, and answers, also with the texts of the mail and of stored messages. Asks the server when its own connection ends, and another replica for [old mail](#old-mail) | Nothing on any store |
| `catchup-store` | Writes and removes presences, keeps the service's own record, reads and writes the stores of the mail, and makes, pulls from and deletes the twelve readers `catchup-topic-1` to `catchup-topic-12` of the log | Answer nobody |

So an answer can never become a write: the server refuses it.

`BROKER_NATS_SERVICES` of the auth service (`envoy-broker`) needs an entry for each of the two users, for the one account whose token both present: `catchup-store/-/*=<account>` and `catchup-answer/-/*=<account>`.
An auth service of a release from before the read service refuses to start on either entry.
So bring the auth service to the new release first, and then add the entries.
To go back, stop the read service and take both entries out before the auth service goes back.

The hub ends each login after at most 10 minutes, and earlier where the token ends.
The auth service draws the length anew for each login, down to 70 percent of that, and does not tell the replica: the hub can end a login after 7 minutes.
So the replica renews all of them together, at a random moment 6 to 8 minutes before the latest end, which is before the earliest one too:

1. New connections sign in with the token that the file holds then, and the server confirms the new subscription.
2. From then on the new ones count. The old answering one takes heartbeats for 1 more second, since the other servers of a cluster hear of the new subscription a moment later.
3. The old answering one ends its subscription and answers everything that the server had sent it, within 23 seconds, since a `read` can last 18, or 28 where a server hangs. Then all the old ones close. A heartbeat that is still unanswered then gets no answer, and its session asks again after its own wait.

So no heartbeat is lost.
While the token in the file would not outlast the login that stands, the replica looks again every 5 seconds.
A renewal that does not get in within 10 seconds is tried again after 5, and the log says so once, with the reason.
Where the token had 10 minutes or more left at the sign-in, at least 3 minutes are left for further tries, however short the login was drawn.
With less left, the renewal waits for the next token. If that one comes at least four minutes before the old one ends, at least 1 minute is left.
The end that the log names is the latest one.
If none gets in before the end, the hub cuts the old login and it signs in again by itself, with a gap of usually less than a second.

A text goes out only while the replica knows that the hub will end the connection that carries it.
So the answering login asks the server, by `$SYS.REQ.USER.INFO`, how long its connection has to live, and compares that with the end of its sign-in.
It asks when it is made, and with the first `mail` or `read` after each reconnect.
The two may lie 10 seconds apart, for the clocks and the rounding.
Where the server refuses the question, gives no answer within 2 seconds, or names no end or a later one, each `mail` and each `read` is `unavailable` and is counted as `no_known_end`.
The log then says `catch-up does not know when its answering connection ends`.
The next of these calls makes the replica ask again, but for a refusal: that one holds until the next connect.
Heartbeats and the other calls go on.

Deploy the auth service with the right to ask before this program, since neither mail nor a stored message goes out without it.

## Two sets of NATS servers

The stores can stand on two sets of NATS servers, each a cluster of its own.
`ENVOY_CATCHUP_NATS_URLS` then names the log's servers, and `ENVOY_CATCHUP_NATIVE_NATS_URLS` the mail's servers.
`topology.ServersOf` says for each store where it stands:

| The log's servers | The mail's servers |
| --- | --- |
| The log, `ENVOY_NOTIFICATIONS` | The mailboxes, `ENVOY_MAILBOXES` |
| `envoy_presence`, with the service's own record | `envoy_session_records` |
| `envoy_private_projects` | `envoy_fanout` |
| `envoy_transfers` | Every heartbeat and every call, with its answer |
| The CI events, `ENVOY_CI_COPIES`, and the readers that `read` makes | |

`catchup-answer` signs in on the mail's servers alone, so a session needs no other address.
`catchup-store` signs in once on each set, with the same rights.
`/readyz` and the program's own lines call its sign-in on the mail's servers `catchup-store-native`.
Both sets have to let `catchup-store` in, and the mail's servers `catchup-answer` too.

A presence needs both sets, since the heartbeat comes in on the mail's servers and is stored on the log's.
So does mail: a page goes by the state of the log and by the list of private projects, also where the copies themselves can be read.

| What is away | What happens |
| --- | --- |
| The log's servers | Each heartbeat and each call is `unavailable`, and nothing is written for the session |
| The mail's servers | No heartbeat and no call arrives, so nobody gets an answer, and nothing is written |
| Only the sign-in of `catchup-store` on the mail's servers | Each presence is stored, the mail of a heartbeat is `unknown`, and each call is `unavailable` |

In the first two cases the service's own record does not go on either, so no reader takes an old presence for a session that is gone.
In the third it goes on.
Once all is back, each session gets what it is owed.

Change the setting in this order:

1. Decide before a stack's first agent uses the service.
   The setting moves no store: mailboxes, records and copies of lists that stand on the log's servers stay there, and the service no longer reads them.
2. Give the setting to every replica, and only then let a session sign in on the mail's servers.
   A replica hears only the servers on which it answers, and a session that no replica hears looks gone after 300 seconds, although it works.
3. Set `ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS` to `on` with the first agent there.
   If its heartbeats then reach no replica, its absence is unknown, and it does not look gone.
4. Take the sessions off the mail's servers before you empty the setting.

## Who takes a heartbeat

The replicas share the heartbeats through the queue `envoy-catchup`: the server gives each one to a single member.
Where a connection dies and the server does not hear of it, the server goes on giving that connection its share, and those heartbeats get no answer.
The hub drops such a connection after 80 seconds at most.
A replica whose connection dies again and again would leave several of them in the queue at a time, and sessions at work would look gone.

So a replica joins the queue only when none of its dead connections can be there any more:

1. After its start, and after each loss of its answering connection, it takes every heartbeat by a subscription with no queue. A dead connection takes no share from such a subscription.
2. 91 seconds after the start or the last loss it joins the queue, and the server confirms that.
3. One second later it ends the subscription of its own, and answers what that one had taken. It takes heartbeats all the time, so the change is no break.

A renewal of the logins begins no new 91 seconds: the new connection goes on with what is left of them, or straight in the queue.
It does begin them where a connection that may be in the queue is lost in the renewal: the old one, a new one that never took over, or an old one whose end the server does not confirm within 5 seconds.
Then the connection that answers leaves the queue again and takes every heartbeat itself.

In the 91 seconds two things differ:

- **A heartbeat is written and answered by each replica that takes it.** Both writes store the same presence, and the session takes the first answer. Where a session says that it ends right after a heartbeat, the other replica can store the presence after its end, and the session looks live for up to 300 seconds from that copy. A replica that stood still stores its copy when it goes on, so the time for which it stood still comes on top.
- **A heartbeat that came by the subscription with no queue gets no `unavailable`,** also where its write fails after that subscription has ended. Another replica may have written the same heartbeat, and its `stands` counts. A session that hears nothing asks again after 10 seconds. The heartbeat is counted as `unavailable` or `no_place` all the same, and holds the service's own record back.

The subscription with no queue needs its own line in the grant of `catchup-answer`.
Where the auth service does not grant it yet, the server refuses the subscription. The replica then joins the queue at once and works on without this protection. It writes the error `the NATS server refuses catch-up a subscription of its own`: one error for each connection, sometimes two, when the server's refusal is handled before the client's own report that it is connected.
A start and each return after a loss try it again.
A renewal of the logins after the first 91 seconds does not: it goes on in the queue and writes no error.
So the service may be deployed before the auth service.
Once the auth service has the line, restart each replica that wrote this error.

## A heartbeat

1. The session and the context come from the subject, `envoy.catchup.v1.heartbeat.session.<session>.<context>`, to which the caller's own right to publish binds it.
2. The answer goes to `_INBOX_envoy.session.<session>.<context>.catchup.<request_id>`. A request names no reply address. The service never uses one that it is given, since between two accounts nobody can see where that leads.
3. A request of the wrong form is refused with `bad_request`. Without a valid `request_id`, or with a context that is none, it gets no answer. It is counted and logged all the same.
4. The write has 3 seconds. Only a confirmed one is answered `stands` or `ended`. Every other one is `unavailable`, since it may be stored all the same. The replica sends that only where the heartbeat came by the queue ([above](#who-takes-a-heartbeat)).

The writes that come within 50 milliseconds go out together.
A replicated store syncs its disk for every entry of its log, and its leader puts writes that come together into few entries.
At 870 heartbeats a second, each disk had 360 to 660 syncs a second for writes that went out one by one, about as many as a slower disk can do, and has 93 this way.

At most 1,024 writes are under way at one time, with those that wait for their 50 milliseconds.
A request above that waits up to 1 second for a place and is then `unavailable`.
Each `unavailable` names a wait between 1 and 5 seconds, drawn at random, so that a burst does not come back as one.

A session that gets no answer asks again, so a lost heartbeat costs a few seconds and no presence.

## The mail of a heartbeat

A session that takes its mail this way sends `mail` with its heartbeat: for each mailbox that it reads, the newest copy that its host has.
That part stands in the process's presence, so every replica can read it.
The answer then has a part `mail` too: whether the list of the session stands and fan-out has read it, the number of its newest copy, whether a loss waits to be told, and the flag `given_again`.
That flag says that a copy given again, or one that came late, is not confirmed yet.
In one heartbeat of the session about every 10 minutes it also says that a copy which the session was told is missing can still come, or that nobody has judged yet what a move lost.
The session then asks for its mail.

The presence is written first. Whatever is wrong with the mail, the answer says `stands` once the presence does:

- The mail part begins once the presence stands, and gives back the presence's place among the 1,024 writes before that. At most 4,096 mail parts are under way at one time.
- It has 4 seconds. After that, or where a store cannot be read, or where no place is free, the state is `unknown`, with a wait between 5 and 30 seconds, or between 1 and 2 while the session's list is being written, drawn at random. So a heartbeat with mail is answered within about 8 seconds, and the session waits 10.
- A `mail` of the wrong form is `unknown` with a wait of 60 seconds, since the same library would send it again. The presence is then stored without it.

A heartbeat without `mail` reads nothing: its presence is written, and the answer has no part `mail`.

## What a session follows

By the call `list`, on `envoy.catchup.v1.list.session.<session>.<context>`, a session signs in, follows a topic, leaves one, or ends its list.
`packages/contracts/src/envoy-native-session-list.ts` holds the form.
The replicas share this call and those [of the mail](#the-mail-of-a-session) through the queue `envoy-catchup` from their start. A call that a dead connection takes gets no answer, and the session asks again.

1. A request that cannot be read is refused with `bad_request`. Without a valid `request_id` it gets no answer. It is counted and logged all the same.
2. The header `Envoy-Role-Authority` states the caller's rights. It counts only if the context of the subject is the hash of these rights. Without exactly one that fits, the answer is `unavailable` with a wait of 60 seconds, and the log names a session but never the header.
3. Every other answer comes within 9 seconds of the call. Where nothing could be decided by then the call is `unavailable`, with a wait between 5 and 30 seconds, between 2 and 10 for a sign-in that waited behind others, or between 1 and 2 while the session's list is being written.

A replica reads each call of `list` as it comes, and only then lets it wait for a place, so calls of one kind hold up none of the other:

| Calls of `list` | Carried out at one time | Held, those that wait among them | How long one waits |
| --- | --- | --- | --- |
| Sign-ins | 256, the newest first | 32,768 calls and 64 MiB | 7 seconds from its arrival, for its place and for the group below together |
| Changes and ends | 256 | 8,192 calls and 16 MiB | 1 second |

- A call that finds no place in that time is `unavailable`, and one that comes while as many are held as may be is `unavailable` at once.

- Of the sign-ins that wait for a place, the one that came last gets the next one.
  In the order of arrival, each would get its place shortly before its 7 seconds are over and then lack the time for its work, so while more come than a replica can carry out, nobody would get in.
  One that waited for its group goes to the front of the line. One that is refused asks again after 2 to 10 seconds and is then among the newest.

- A sign-in of a session with a list first waits until the server has the numbers of the log around that list in memory.
  These come in groups of 1,000, one reading serves all who wait for the same group, and a sign-in gives its place back meanwhile.
  A replica reads at most four groups at one time: three for sign-ins, and one for all other calls, which need it only after a loss in the log.
  Groups that wait are read in the order of the log, and behind the highest again from the lowest, so that the server loads each block of the log once for all its groups.
  A group stays in the line when its sign-in is refused, so that a later try finds it read.

- Sign-ins read and write the stores on shares of their own too, and no other call waits for their question after the state of a store,
  so many sessions that come back at one time keep no change and no end from the stores.

- A program that stops sends the end of its list several times.
  A try that comes while an earlier one of the same session and `list_id` is at work in the same replica takes no place:
  it gets the answer of that one under its own `request_id`, also where it comes under another context.
  A try whose own rights cannot be read gets no such answer.

A session gets the CI events of a repository only by a topic that names them, such as `notifications.github.<owner>.<repo>.ci.>`.
Its mailbox then gets a reference to each event, and the call `read` gives [the event by its number](#stored-messages-of-a-topic).
A wider topic brings none of them, and the answer says so with `ci_events` in `leaves_out`.
A session that is moved here with such a topic needs [an order of the rollout](#order-of-the-rollout) of its own.

Before each call and each mail part the replica asks whether the NATS server of each of its connections has a build that is known to be right (`natsversion`).
If one of them has any other build, the call is `unavailable`, the mail is `unknown`, nothing is written but the presence, and `/readyz` answers 503.

Where the auth service does not grant one of the calls yet, the replica writes the error `the NATS server refuses catch-up the calls of` with its name for each connection, and goes on with the heartbeats and the other calls.

Which projects are private stands in `envoy_private_projects`. Each replica asks its leader once a second whether that list has changed, and reads it again if it has.
While the leader answers at once, a session that may not see a project gets none of its messages that were stored three seconds or more after the project's key.
A question waits up to ten seconds for its answer, and where the leader answers late, the project is hidden that much later.
Without an answer, the last list counts for 60 seconds from the sending of the last question that was answered. After that, topics and mail that name a project wait until the list has been read, and the rest goes on.
After a lost connection to the log's servers they wait too, until the replica has read the whole list on the new one.

## The mail of a session

Three calls stand beside `list`, on `envoy.catchup.v1.<call>.session.<session>.<context>`, and the three points above hold for them too.
`packages/contracts/src/envoy-native-session-mail.ts` holds their forms.

| Call | What it does | At one time |
| --- | --- | --- |
| `mail` | Gives a page of the copies that the session lacks, those of the sessions that it replaced first, with what was lost | 2,048 |
| `receipt` | Says up to where the session has handled its mail and which losses it knows of. The place in its record moves forward only | 2,048 |
| `refuse` | Says that the session's host can never take one copy. The sender hears of it, and no page has the copy again | 256 |

Each call has its own bound, so reads of mail that hang hold up no receipt.

A page of `mail` says `more` where the session can read on at once, or names a wait: 1 to 2 seconds where only fan-out's note of the newest copy is behind, where the session's own mail waits only for fan-out to pass a handover that is less than 3 seconds old, or where the replica that reads [old mail](#old-mail) met the session's list while it was being written, else 5 to 30.
Its texts are judged on the connections that read the stores and on the one that answers.
If any of them is lost or made anew before the page is sent, the page does not go out: the session hears `unavailable` in its place, and asks again after the wait. The call is counted as `not_sent`.
Nothing is lost by that, since only a receipt moves a place.

A session that has moved here can have had mail that ended unread on the old path. The record of its move names that mail in `lost`.
The first page after the move tells the session of it as one gap, with the earliest time of what the session may know of. If it may know of none, or the record names a later move by then, it hears nothing.
If the record is gone by then, nobody can tell what was lost, and the gap begins 72 hours before the page, or earlier.
Where the record or the list of private projects cannot be read then, or the record holds a fact that this release does not know, a later page tells it. Until one has, one heartbeat of the session about every 10 minutes is answered with `given_again`, so that it asks for its mail also where it gets no other.
So each replica needs this release before any program writes `lost` into such a record: a replica of an earlier release signs a moved session in without a note of it, and the session never hears of that mail.

Where the hub has no `envoy_session_records` yet, the replica starts all the same and serves the presences alone: the mail is `unknown`, each `list`, `mail`, `receipt`, `refuse` and `read` is `unavailable`, nothing goes into the log, and `/readyz` stays at 200.
It writes `catch-up cannot tell who holds a duty` once, and goes on with the mail as soon as the store is made, without a restart.

## Stored messages of a topic

By the call `read`, on `envoy.catchup.v1.read.session.<session>.<context>`, a session gets messages that the log still holds, page by page, without following their topic.
`packages/contracts/src/envoy-native-session-read-page.ts` holds the form of a page and `envoy-native-session-read.ts` that of one message, and [the three points](#what-a-session-follows) above hold for it too, but that it is answered within 18 seconds of the call, not 9.
A session should wait 20 seconds for a page.

The log has no index by topic that the service could page through, so each page is a search:

1. The service makes a reader of the log for this one page, in the memory of one server, and deletes it once the answer has gone out. One that is left over goes by itself after a minute.
2. The first page has the topic as the reader's filter, and ends the search where as many messages came as the leader of the log counts for the topic. A topic that takes the records of an issue has a second filter, for the private names under which the records of a private project are to lie, and each of the two is counted by itself. The leader counts at most 100,000 subjects in one answer, so above that its count proves no end, and the page searches without a filter instead. Every later page reads the names of all messages from its place on, and the text of each one whose name the session may see.
3. The search ends when the page is full, at the end of the log, or after 10 seconds. For one more second it still asks for the text of a name that has come by then. A text that it has asked for is read even where its turn in the replica comes later. The page then names in `reached` the number up to which it has looked, and says `more` where the log goes on. A first page that is full always says `more`, also where the topic has nothing else: so it does not tell whether a message stands behind it that the session may not see. A page can have no message and still say `more`: the session asks again with `after` at `reached`.
4. A page takes 15 seconds at most. `reached` stands before each message that did not come in time, so no message is left out unsaid. Numbers that no server can read stand in `unreadable`, and so does a message that the session may see and of which nobody can get a copy. Those that the log has let go stand in `expired`.

`limit` counts only messages that the page gives or names. A hidden or forged message takes no place, and its text is not kept. To compare the first page with the topic's count, the service keeps only each passed message's number and subject.

A topic with more messages than one page can take many pages. A whole search of a log of 13.6 GB took 70 to 140 seconds.

A page brings a message only where the rights of the session reach it now, by the name under which it is stored and the one under which it first was. It never says that it has left one out; [the metrics](#observations) count that.
A message that a listener handed over without the name under which it first was comes only to a session that may see every project.
In `leaves_out` it says which kinds of message its topic matches and `read` does not bring, whatever the log holds: the mail of others, CI events and events of GitHub or private projects outside the rights.
Where the log stores nothing under any name that the topic matches, it says `not_stored` alone.
A page goes out only on the connections on which it was judged, as [one of `mail`](#the-mail-of-a-session) does.

Only a topic that names the CI events of a repository brings them. Each comes with the text that the webhook keeps of it, although the log holds only a reference.
The log has that reference only where somebody followed the event's topic when GitHub sent it, or where the listener could not rule that out. So a page brings no other events, and does not say so.
Where its text cannot be had, `body` is that reference, and `ci_event` says why: `ended`, `too_large` or `unavailable`.
The store of these events has 5 seconds for each answer, and the wait behind other pages of the same replica counts toward them. So `unavailable` can also mean that another page was reading. After the first question without an answer a page asks the store no more, and each further event comes with `unavailable`, so an outage holds a page up once.
For the texts that the store lacks, a page asks once more a second later, and only then says `ended`. Where its 15 seconds end before that, such an event comes with `unavailable`. So does an event on a former name that `ENVOY_GITHUB_REPOSITORY_RENAMES` lacks.
`reached` has passed an event that came with `unavailable`. To get its text, the session asks again with `after` right before the number of that event.
The page ends before an event whose text its 15 seconds cut off while it asked, unless that is its first message. It also ends before the next event once a text brings all that it has read of them to 1 MiB, the texts of the second question among them. It says `more` then.

By its number a session gets one CI event, where one of its copies names it or its list follows CI events of that repository. Where neither can be, the answer is `not_for_you` without a look into the log.
Where that copy is [old mail](#old-mail), only the replica that holds the duty `backlog` reads it. Another replica does not hand such a `read` on, as it does a `mail`: the call is `unavailable` with a wait of 5 to 30 seconds, and the session asks again until its call comes to the one that reads. While no replica reads old mail, it stays `unavailable`.

| Limit | At one time |
| --- | --- |
| Searches over all replicas | 12, one for each name of a reader |
| Searches of one session in a replica | 1 |
| CI events by number of one session in a replica | 1, beside its search |
| Texts that a replica reads by their numbers for its pages | 1 |
| Texts that a replica reads for single CI events | 1, beside that of the pages |
| Texts of CI events that a replica reads for its pages | 1, beside the two above |
| Calls of `read` in a replica | 256 |

Where no reader is free, or the session has a search or such a CI event under way already, the call is `unavailable`, is counted as `busy`, and the session asks again.
A call beyond the 256 waits until one of them has ended, and every later `read` of that replica waits behind it. The 257th call's wait counts toward its 18 seconds. Later calls wait in the subscription before their time begins.

A read of a text from the disk can hold one of the threads with which a NATS server answers all calls of its stores, and a server has as many as it has processors. So keep the number of replicas below the number of processors of each NATS server. With 5 processors, two replicas and 12 searches, no heartbeat, `list` or `mail` became a second slower. With 2 processors they took up to 5 seconds.

## The calls of the operator

Three more calls answer `envoy-admin session`, on `envoy.catchup.v1.<call>.operator`. They share 20 places, and no session may send one.
[The operator's page](../../deploy/session-mail.md) says what each answer means.

| Call | What it does |
| --- | --- |
| `report` | Says how the mail of a session stands and what holds it back. It writes nothing |
| `give_again` | Marks the handled mail of a session since a time, and the next pages give it once more. No place moves |
| `set_place` | Sets a place that lies above each copy of its mailbox back below the first one that is stored, and notes a loss |

- An answer goes only to an address below `natsgrant.CatchupOperatorInbox`. A call that names another one is dropped, counted as `no_reply_address` and logged.
- An answer comes within 10 seconds, also to a call that waits for its place. At most 1,024 calls and 2 MiB of them are held, and one more is `unavailable` at once. On a build that is not known to be right, a `report` comes all the same and has the reason `build_refused`; the two others are `unavailable`.
- Each list in a report that can grow long has at most 256 entries, with the number of the others beside it. So the longest report has less than three quarters of the 1 MiB that the server takes as one message.

## The end by a move

The tool that moves a session back to the old path ends its list by `envoy.catchup.v1.move_end.tool.<session>`. At most 20 of these calls run at one time.
`listenerwire/native/move_end.go` holds the forms. The tool names the last entry that it has read and the number of the change.

| Answer | When |
| --- | --- |
| `ended` | The end is written, an end by this change stands already, or the log has no entry of the session |
| `counted` | The same for a request with `count_only`, which writes no end |
| `changed` | Another entry stands there, and the answer names it |
| `later_stay` | The session has come to the new path by this change or a later one |

- `ended` and `counted` say how many messages wait unread and do not go back with the session, and whose they are. `known` is `false` as long as fan-out has not passed the end, or where something cannot be read now. The same request again brings the count and writes nothing.
- An answer goes only to an address below `natsgrant.CatchupSessionMoveInbox`. For a request that names another one, or none, the service reads and stores nothing; it counts it as `no_reply_address` and logs it.
- An answer comes within 10 seconds, also to a call that waits for its place, so the tool waits for 15. At most 1,024 calls and 2 MiB of them are held, and one more is `unavailable` at once. No answer counts as `unavailable`.
- Update the auth service (`envoy-broker`) before this program and the tool: until then the hub refuses the service its subscription and the tool its request.

## What one replica does for all sessions

Four duties have one holder at a time among the replicas. Its word stands in the key `duty.<name>` of `envoy_session_records`, and another replica takes over 10 seconds after the last writing.

- **`renewal`** writes the list of each session again every 6 hours, since the stores keep it for 72, and once more after the session has left. A session counts as present as long as the [service's own record](#the-services-own-record) does not say that its absence is known. This duty goes on where the build of a NATS server is refused, since the lists would end without it.
  Once the log has refused or not answered 64 tries since the last entry that it took, the pass ends, the next one begins on time, and none of it counts as a run.
- **`looks`** goes once a minute through the open requests for the mail of replaced sessions, 16 at a time.
  A session that starts for another one gets that one's mail at once only where the other is known to be gone; else its request stands in the key `look.<session>` of `envoy_session_records`.
  The duty gives the mail to the first session that has asked and is there, once the replaced one has sent no heartbeat for 5 minutes or has stopped.
  A session whose presence cannot be read counts as there.
  The duty does nothing while the build of a NATS server is refused, since a request decides who gets the mail.
- **`lists`** compares all lists with the log, 16 at a time, after the log or `envoy_session_records` was made anew, and at most once an hour when a replica finds that the log has lost a list.
  The sessions whose list has no copy in `envoy_session_records` come first.
  Until they are through, a session without a copy can be one that a backup lacks: each of its calls is `unavailable`, and so are `mail`, `receipt` and `refuse` of a session that replaced it, whose own mail is `unknown`.
  From then on a session without a copy counts as a new one.
  One with a copy waits for no other, since its own heartbeat, `list` or `mail` compares it.
  A `receipt` or a `refuse` that comes before one of these is `unavailable`, but the losses that such a receipt names are ended all the same.
  Session records from a backup also lack the name of each session that was replaced since.
  So for new records the duty then goes over all sessions once more, and gives each replaced name back to the session at the end of its handovers.
  Only after that does the key say for which stores the comparison is done.
- **`backlog`** reads the [old mail](#old-mail) of all sessions.

## Old mail

A replica reads a copy by its number at the leader of `ENVOY_MAILBOXES`, but not one with more than 100,000 newer ones behind it, nor one that this leader lacks or cannot read.
Nor does it give out by itself the mail of a session that lacks more than 256 copies, however recent they are, since fan-out's row names only the newest copy and at most 255 before it.
All of these come through the consumer `catchup-old-mail` of that stream, which any of its three servers can lead.
The topology step makes it (`topology.CatchupOldMail`), and the service never does.

The consumer has one place in the stream, so one replica reads for all: the one that holds the duty `backlog`.
Only a replica with `ENVOY_CATCHUP_OLD_MAIL_GIB` takes that duty. Without it, one line of the log says at the start that this replica reads no old mail.
While no replica reads it, a session that lacks more than 256 copies gets none of them, not even the newest.
The one that reads goes through the mailboxes once for all sessions that wait then, and keeps what they lack in its memory, within that setting.
A `mail` that needs old mail waits for up to 3 seconds for it. Where the copies come later, the page says when to ask again.

A replica that does not read hands such a `mail` on to the one that does, on `envoy.catchup.v1.old_mail.service.<session>.<context>`, where only `catchup-answer` may publish and subscribe.
That one judges the call by the rights in its subject, as if the session had asked it, and sends the page to the session itself.
One word comes back: `answered`, or the milliseconds after which to ask again. No text goes from one replica to another.
Without a word within 5 seconds the page says when to ask again, and so it does at once where no replica reads, and the case is `reader_silent`.
The one that reads ends its reading 1 second before that, so that a `mail` whose mailboxes all wait for old mail still gets its page.
A `mail` that has a copy to give is not handed on. A loss or a copy given again stands on each page until the session confirms it, so neither keeps old mail back.
Nor is one whose session's record is full, since nothing can be added to it until the session confirms its losses.
A `refuse` of an old copy is not handed on either. A replica that does not read old mail answers it with `unavailable`, and the session asks again until its call reaches the one that reads.

A copy counts as lost at once where each of the three servers has led the consumer and shown that it lacks the copy.
Where one of them cannot be asked the mail waits, for at most 10 minutes, and the case is `server_not_asked`.
The session then hears of the loss, and the service goes on asking for the copy when that session asks for mail, at most once a minute, until its 72 hours are over.
Meanwhile one heartbeat of the session about every 10 minutes is answered with `given_again`. The session then asks for its mail, also where it gets no other. Not all sessions hear this in the same minute.
If a server brings it back, the session gets it after all, marked as given again.
Mail that an operator gives again waits for such a copy too, and longer than 10 minutes: the service passes it only once all three servers have shown that none has it to read, or once its 72 hours are over.

While the consumer is missing or gives no answer, all other mail goes on, old mail waits, and the case is `reader_silent`.

### Memory for old mail

For `ENVOY_CATCHUP_OLD_MAIL_GIB=2` give the pod a limit of 4 GiB and set `GOMEMLIMIT=3GiB`, in place of the [values without old mail](#memory-of-the-pod). For each GiB more in the setting, add one to both; only a setting of 2 was measured.
Set `GOMEMLIMIT` always. Without it Go lets the process grow to twice what is held, which is more than that limit.

| `GOMEMLIMIT` | Most copies held | Most that Go had in use | Highest resident size | Share of the processors for Go's collector |
| --- | --- | --- | --- | --- |
| Not set | 283,795 | 2,128 MiB | 4,420 MiB | 0.2% |
| `3GiB` | 283,775 | 2,114 MiB | 2,957 MiB | 0.5% |
| `2560MiB` | 283,795 | 2,129 MiB | 2,499 MiB | 1.8% |

One process with 8 processors held only the reader and its connection, with a setting of 2 GiB.
Three servers on the same machine had 900,000 copies of 900 sessions, with a text of 6,779 bytes each. All sessions asked at once, and each got its 1,000 copies.

- **The calls and duties of the service come on top.** They were not measured together with old mail. The [calls of `list` that wait](#memory-of-the-pod) can take about 595 MiB, by the sum. The GiB between the setting and `GOMEMLIMIT` is for them and for what Go has not yet given back.
- **The setting counts the bytes of the copies.** Each counts with its stored body and 512 bytes for what the reader keeps beside it, which is 7,567 bytes for the measured text, those 512 among them.
  The reader asks for up to 1,000 copies at a time, as many as fit at that size.
  So it can go over the setting by what larger copies of that one request take more.
  It can also go over it by the copies that it looks up one by one at the leader, since those ask for no room.
  Go rounds a text up to one of its own sizes, which the count leaves out: by an eighth at most, and by up to a quarter just above 32 KiB.
- **Copies that wait give their room back.** The reader keeps the newest copy that it has of a session until it has the next one too, unless that copy is the session's last.
  Where such copies fill the setting, it can read nothing more.
  So after 15 seconds without room it drops the copies of sessions that can get no page, and tells these sessions when to ask again.
  It begins with the session that came last and ends once half of the setting is free.
  It reads the dropped copies anew later.
- **A `GOMEMLIMIT` near the setting costs processor time**, since Go then collects more often. It does not hold back the copies themselves.

### Order of the rollout

All four steps come before the first real agent moves to this service, and in this order:

1. Each auth service of the hub, at a release that lets the topology step make the consumer `catchup-old-mail` and `catchup-store` read with it, and that gives `catchup-answer` the subject of the questions that are handed on. These rights come from the release and not from the hub's [`loginLevel`](../../infra/docs/nats-hub.md#the-login-level). One of an earlier release that still answers refuses the topology step the consumer. Level 8 makes sure that none can answer, and a hub at a lower level needs no raise for this.
2. The topology step, with the row of `ENVOY_MAILBOXES` that declares `catchup-old-mail`.
3. The memory limit of the pod, and `GOMEMLIMIT`, as the [measurement](#memory-for-old-mail) says.
4. `ENVOY_CATCHUP_OLD_MAIL_GIB`, in each replica.

With [two sets of NATS servers](#two-sets-of-nats-servers), the auth services of step 1 and the consumer of step 2 are those of the mail's servers.

Until the last step no replica asks for the consumer, so its absence raises no alert.
Only a session that needs old mail counts as `reader_silent` then, and it hears when to ask again.

## The service's own record

While no replica runs, every presence grows old, and that says nothing about the sessions.
So each replica writes the key `_read_service` in the same bucket every 15 seconds.
Its record says since when presences are written without a break, and `presence.ServiceRecord.AbsenceKnown` is how a reader asks whether a missing presence means anything.

A replica writes it only while it can take heartbeats:

- the server has its subscription, and the replica has attended for 41 seconds without a break;
- in the last 30 seconds each heartbeat that came to it was written.

It writes as soon as both are true.
In that time each session that was due has asked again: it waits 10 seconds for an answer and pauses at most 30 (`HEARTBEAT_ANSWER_WAIT_MS` and `HEARTBEAT_PAUSE_MAX_MS` in `packages/contracts`), and 1 second is for the wire and a late timer. The 41 seconds begin when the server has confirmed the subscription.
So a replica that crashes again and again, or whose connection does, does not write the record.

With `ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS=on` a replica needs a third thing: it has itself stored a presence in the last 55 seconds.
The presence of a sign-in does not count, since it comes with a call and not as a heartbeat.
The 55 seconds count from before the write, and by the longer of the monotonic and the wall clock, so a presence from before a sleep of the machine is an old one.
With 55 seconds the alert [`envoy_catchup_away`](../../alerts/README.md#envoy_catchup_away) can stay at 90 seconds.
With 35 it would have to move to 120.
The end of a session and a write that failed are no stored presence, and a replica that has just started has stored none yet.
A replica that is held back for this alone looks again every 5 seconds.
Another replica that stores presences keeps the record going in that time.
With one or two agents each replica writes the log line `catch-up does not write its own record` again and again while nothing is wrong, since the two replicas share the heartbeats.

The setting is for heartbeats that do not reach the service at all, for example after a wrong right or route on the hub.
With `off` the record then stays fresh, and sessions at work look gone after 300 seconds.
With `on` it grows old.
Once it is more than 90 seconds old, every absence is unknown until 300 seconds after a replica has written it again.
It does not help where only some sessions are cut off: one session whose heartbeats still get through keeps the record fresh, and the sessions that are cut off look gone.

The setting may be `on` only where `envoy-probe` runs and at least one agent does.
Where no session sends a heartbeat, the record stops and the alert `envoy_catchup_away` fires.
With the probe alone, one late heartbeat can be enough for that.

Two things are a break, and after each of them the 41 seconds begin anew:

- **The answering connection was lost,** for however short a time. A dead connection takes no heartbeat for up to 15 seconds before the replica finds it, so the time until it is back does not say how long the replica was away. The same holds where a connection that may be in the queue is [lost in a renewal of the logins](#who-takes-a-heartbeat): it can have taken heartbeats that nobody answers.
- **The process stood still for more than 10 seconds.** It notes its own clock every 5 seconds, apart from every wait for a server, and compares two notes by the longer of the monotonic and the wall clock. Each write of the record compares too, so a process that wakes writes nothing first.

A renewal of the logins is otherwise no break, since the new subscription stands before the old one ends. Joining the queue is none for the same reason.
A NATS server that restarts is a break, so with every replica on it the record grows about 55 seconds old, and 30 seconds older where a presence cannot be written in that time.

A connection that hangs is lost after 10 to 15 seconds: the replica sends a ping every 5 seconds and gives up at the third without an answer.
A write that the connection does not take ends after 5 seconds, so that it holds back no ping for longer.
Where the connection takes no more bytes at all, two pings can each wait those 5 seconds, and it is lost after about 25.
A server that stands still for up to 10 seconds keeps the connection, and the heartbeats that it held are answered afterwards. That is no break, unless it stands still for more than 5 seconds while the old connection of a renewal leaves the queue: it has then not confirmed in time that this connection has left.

The hub has to drop a client that has died within less than the 91 seconds after which a replica [joins the queue](#who-takes-a-heartbeat).
It drops one that answers no ping 40 to 80 seconds after its death (`ping_interval: "20s"` and `ping_max: 2`, which it renders with the auth service), and a test of `infra/core` holds that setting below `catchup.ApartFor`. NATS's default takes up to 8 minutes.

So the record also stops under load: a heartbeat that finds no place, or that the NATS client drops, reaches the store as little as one whose write fails.
The log line `catch-up does not write its own record` names which of them it was, and the metrics count them apart.
A store that stays too slow for 90 seconds therefore counts as a break: every absence is unknown until 300 seconds after it has recovered.

It writes on the version that it read, and where another replica was faster it reads again after 5 seconds.
It finds no break itself. It writes when the last record was stored, and the reader compares that with the time at which the server stored the new one, so a late write cannot hide a break.

## Observations

- `GET /healthz`: 200 while the process runs; its body is `listenerwire.Health`.
- `GET /readyz`: 200 once the heartbeats are subscribed and the replica has read the service's own record, or that there is none yet. 503 before that, so also while the store does not answer that first read or refuses it. 503 too while a login has no connection, while the bucket is missing or allows no direct get and until it has been read again, while the build of a NATS server is refused or cannot be read, while `envoy_session_records` has other settings than `topology.SessionRecords`, and during a stop. Its body says why, and names the bucket, or the login and the kind of its connection's last error.
  Both answer within a second whatever the servers do. While a login tries a server that hangs, the NATS client gives no answer about its connection for seconds, so after half a second the page says "waits for a NATS server that does not answer": `/healthz` with 200, `/readyz` with 503.
- `GET /metrics`: Prometheus text.

| Metric | What it counts |
| --- | --- |
| `envoy_catchup_heartbeats_total` | Heartbeats by `outcome`: `stands`, `ended`, `unavailable` (the write was not confirmed), `no_place` (`unavailable`, since 1,024 other writes were under way), both also where the heartbeat came by the subscription with no queue and so gets no answer, `bad_request`, `no_request_id` (no answer, since the request has no valid id or its subject no valid context), `not_sent` (no connection to answer on) |
| `envoy_catchup_answers_refused_total` | Answers that the server refused after they were sent, since the answering login lacks the right. The presence is stored, and the session hears nothing |
| `envoy_catchup_heartbeats_dropped_total` | Heartbeats that the NATS client dropped, since the replica did not take them fast enough |
| `envoy_catchup_write_seconds` | Time of a write until the store confirmed or refused it, or 3 seconds passed |
| `envoy_catchup_writes_under_way` | Writes that the store has not confirmed yet |
| `envoy_catchup_own_record_timestamp_seconds` | When the service's own record was last stored, as this replica read or wrote it; 0 until it has done either |
| `envoy_catchup_own_record_since_timestamp_seconds` | From when presences are written without a break, as the own record said when this replica last read it; 0 where it read none. It says something only while the timestamp above is at most 90 seconds old |
| `envoy_catchup_own_record_try_timestamp_seconds` | When this replica itself last tried to write the own record, by `outcome`: `written`, `other_faster` (the store refused this replica's write, since another was stored in between), `held_back` (on purpose, since a heartbeat was not written, the replica was not subscribed for long enough, or it has stored no presence in the last 55 seconds and `ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS` is `on`), `failed` (the store did not answer, or refused). 0 where it never did |
| `envoy_catchup_heartbeat_mail_total` | Heartbeats with `mail` whose presence is written, by `outcome`: `known`, `unknown`, `bad_mail` (`unknown`, since the form was wrong), `no_place` (`unknown`, since 4,096 other mail parts were under way) |
| `envoy_catchup_calls_total` | Calls other than heartbeats, by `call` and `outcome`, and where nothing could be decided by `cause` too ([both below](#outcomes-of-the-calls)) |
| `envoy_catchup_calls_dropped_total` | Calls other than heartbeats that the NATS client dropped, since the replica did not take them fast enough |
| `envoy_catchup_copies_total` | Copies of mail, by `what`: `confirmed` (a receipt has moved a place past the copy), `refused` (its session's host can never take it), `repeated` (a page has given it again), `expired` (it had ended before the session read it), `read_later` (`mail` has read its text more than a minute after the log stored the message, each time, also where the text did not go out). `confirmed` and `refused` count in the replica whose write the store confirmed, so a copy counts once where two replicas take the same call, and not at all where that confirmation is lost |
| `envoy_catchup_stored_left_out_total` | Stored messages that a page of `read` passed over, by `why`: `withheld` (the session may not see it), `forged` (its text or its stated source may not stand on its subject, or it stands on a topic of CI events and is no reference of that topic), `no_envelope` (nobody gets a copy of it, so the page names its number in `unreadable`) |
| `envoy_catchup_text_seconds` | Time of one read of a message by its number, by `call`: `mail`, which also has the copies that every other call and each look at waiting mail reads, or `read`. The wait for a turn is not in it. A text that the server has in memory comes within milliseconds |
| `envoy_catchup_cases_total` | What an operator has to know, by `case`. The log has at most one line a minute for each case, with the session of the finding that wrote it. `build_refused` names no session, and has one line until the build is served again or the reason changes |
| `envoy_catchup_duty_held` | 1 in the replica that holds the `duty` `renewal`, `lists`, `looks` or `backlog` |
| `envoy_catchup_duty_last_run_timestamp_seconds` | When this replica last ended a run of the `duty`; 0 where it never did, and always for `backlog`, which has no end. A pass of `renewal` that ended early, since the log took nothing, is no run |
| `envoy_catchup_lists_uncompared` | Sessions whose list the replica could not compare with the log yet, or whose name it could not give back to the session that replaced them, although it has tried all; 0 while it does not hold the duty `lists` |
| `envoy_catchup_lists_total` | Lists and handovers that the replica wrote or compared by itself, by `what`: `renewed`, `handed_over`, `repaired`, `taken_over`, `compared`. `repaired` and `taken_over` count only where the store confirmed the replica's own write |
| `envoy_catchup_oldest_owed_seconds` | [How long the oldest copy has waited](#mail-that-waits) that a session is owed whose host could take it; the highest value of the sessions whose heartbeats this replica hears, and 0 where none waits |

The cases are:

| Case | What it means |
| --- | --- |
| `list_foreign` | A newer entry stands on a session's list subject that the copy of the list does not know |
| `list_passed_over` | Fan-out has passed over a list that stands in the log |
| `list_number_too_high` | A program named a list number more than a million above every number that Envoy knows |
| `number_went_back` | A store shows a lower number than one that was seen before |
| `build_refused` | The build of a NATS server is refused or cannot be read |
| `store_settings` | `envoy_session_records` has other settings than `topology.SessionRecords` |
| `move_unknown` | The record of a session's move says "unknown", or is missing although the list or the sign-in names a move |
| `replaced_unread` | A session that another one replaced cannot be read, so a heartbeat of the newer one calls the mail unknown |
| `left_out_stays` | A session has replaced more than 1,000 others, and the handover of one beyond the newest 1,000 could not be ended. The mail of that one still comes to it |
| `handover_old` | The handover of a session was last written more than 48 hours ago, although the session that it leads to is there, or has a last entry that still stands. It ends after 72 |
| `value_too_large` | A record, or the names of the sessions that one replaced, would no longer fit into one value. It is not written |
| `list_old` | A pass could not renew a list that has to be renewed, and the log last took that list more than 48 hours ago |
| `copy_beside_chain` | A copy of a session's mail stands beside the chain in which each copy names the one before it. The session is told of a loss |
| `copy_damaged` | No server has given a readable copy, or one could not be asked for 10 minutes. The session is told of a loss |
| `copy_too_young` | A copy is gone although nothing shows that its 72 hours have passed |
| `server_not_asked` | The leader has no readable copy, and a server that can have one gives no answer. The mail waits for at most 10 minutes |
| `newest_not_there` | Fan-out names a newest copy that the mailboxes do not have |
| `place_wrong` | The place in a record lies above each copy of its mailbox |
| `reader_silent` | A question for [old mail](#old-mail) has had no answer, from the consumer `catchup-old-mail` or from the replica that reads, or that consumer is not there |

### Mail that waits

After it has answered a heartbeat with `mail`, a replica looks at what the session is owed, and no heartbeat waits for that.
The first heartbeat that shows mail which its program does not have reads nothing: the replica only notes from where on it waits.
Each later look comes at least 60 seconds after the one before. It reads the presences of the session, what the session has handled, and the oldest copy that no program of it has.
That copy counts only if the look before found the same one: an agent that comes back to old mail gets it within seconds, and one that works through a long list has another oldest copy at each look.

- A copy that one program of the session has is not owed. A program counts for 300 seconds after its last heartbeat.
- A session does not count while each of its programs has 16 copies that it has not confirmed, since a library gives its host no more at one time. A program that has some and is more than 256 copies behind counts as one with 16.
- The mail of a session that this one replaced counts as its own.
- While the programs have no more of that mailbox than at the look before, the older of the two copies counts. The list of numbers that fan-out keeps can have moved on behind the first one.
- The value is the copy's age at the last look, and it does not grow between two looks: another replica may have heard since that the copy is handled.
- A look that fails leaves the value as it is. A session whose heartbeats this replica has not heard for 5 minutes no longer counts.
- At most 16 looks run at one time. A session that finds no place has its look at the next heartbeat.

### Outcomes of the calls

| Outcome | Calls | What it means |
| --- | --- | --- |
| `stored` | `list`, `receipt` | What the call says is stored |
| `changed`, `ended` | `list` | Another list stands, or the list has ended |
| `list_too_large` | `list` | The list would be above its limit |
| `no_list` | `list`, `mail` | No list counts, and the session has to sign in first |
| `page` | `mail`, `read` | A page that is whole, or that says `more` |
| `page_waits_for_row` | `mail` | A page with a wait of 1 to 2 seconds, since only fan-out's note of a copy or of a handover less than 3 seconds old is behind, or since the replica that reads [old mail](#old-mail) met the session's list while it was being written |
| `page_waits_for_old` | `mail` | A page with a wait of 5 to 30 seconds, for [old mail](#old-mail), or for anything else that cannot be read or judged now |
| `handed_on` | `mail` | The replica that reads [old mail](#old-mail) has answered the session instead of this one. It counts nothing here for that |
| `gaps_full` | `mail` | The record holds 32 gaps or more that no receipt has named, and the page gives the first 32 of them alone |
| `no_place` | `list` | `unavailable` for a sign-in that got no place in time or none of the reads that sign-ins have at the stores, or came while as many were held as may be |
| `no_group` | `list` | `unavailable` for a sign-in that waited too long for the group of its list |
| `end_unavailable` | `list` | `unavailable` for the end of a list, for whatever reason. It is apart since one program sends its end several times |
| `other_mailbox` | `mail`, `receipt`, `refuse`, `read` | The mailboxes have another identity than the call names |
| `no_known_end` | `mail`, `read` | `unavailable`, since the replica does not know [when its connection ends](#the-two-logins) |
| `too_high` | `receipt`, `refuse` | `unavailable`, since the call names a number above the newest one that fan-out has noted |
| `refused`, `not_here` | `refuse` | The copy is refused, or no such copy is there to refuse |
| `refused` | `read` | The session cannot ask for this topic, and hears why |
| `other_log` | `read` | The place to go on from belongs to another log |
| `message`, `too_large`, `ended`, `not_for_you` | `read` | The answer for one CI event: its text, a word that it is too large, that its text has ended, or that the session may not have this number |
| `busy` | `read` | `unavailable`, since no reader was free or the session has a search, or a CI event by its number, under way |
| `report` | `report` | The report is made |
| `marked`, `nothing` | `give_again` | The handled mail comes again, or there is none since that time |
| `replaced`, `not_replaced`, `old_path` | `give_again` | Nothing is marked: another session has the mail, the named mailbox does not lead to this session, or the session is on the old path |
| `set`, `right`, `not_there` | `set_place` | The place is set back, it was not wrong, or the newest copy is missing and nothing is written |
| `not_known_here` | `report`, `give_again`, `set_place` | No store of the new path knows the session |
| `ended`, `counted`, `changed`, `later_stay` | `move_end` | [The answers to the move tool](#the-end-by-a-move) |
| `no_reply_address` | `report`, `give_again`, `set_place`, `move_end` | The call names no address of the operator's or of the move tool's, so there is no answer |
| `unavailable` | All | Nothing could be decided, or it is not known whether it is stored. The session asks again, and `cause` says why |
| `bad_request`, `no_request_id` | All | The form is wrong. Without a valid id there is no answer |
| `not_sent` | All | No connection to answer on. Or an answer of no valid form, or a page whose connection was lost or made anew: in place of these the session hears `unavailable` |

Only `unavailable`, `end_unavailable` and `no_place` have a `cause`, and no cause names a session:

| Cause | What kept the call from a decision |
| --- | --- |
| `rights` | Its header with the session's rights is missing, cannot be read, or does not give the context of its subject |
| `build` | The build of a NATS server is refused or cannot be read, as the case `build_refused` says |
| `no_turn` | It waited too long behind others of its kind: 7 seconds for a sign-in, with its first reading in them, 1 second for another call of `list`, and the whole time of the call for the operator and the move tool |
| `too_many` | The replica held as many calls of its kind as it takes |
| `no_store_place` | None of the requests that a replica has at the stores for calls of its kind became free within a second |
| `move` | The session's move is open, has no known state or has led it to the old path, or the record of the move cannot be read |
| `other_writer` | Another writer was first each time, or the session's list was just being written |
| `other_identity` | The log or a store is not the one of a moment before, or has lost its newest numbers, or the session's list or handover counts in another log |
| `not_compared` | The log or a store is new, and the comparison of the lists, or fan-out, has not come to this session in it |
| `private_projects` | The list of the private projects is not read, and the answer depends on it |
| `no_answer` | A read or a write of a store got no answer, as one of a copy for which no server answers within 3 seconds, or which only another replica can read. Or the store had no leader, or the connection to it was lost |
| `out_of_time` | The time of the whole call was over, which is 9 seconds, and 18 for `read`. Also a search that did not get past its first number |
| `store_refused` | A store refused the read or the write, as a full log does, or is missing, or has other settings than it has to have |
| `other` | None of these, such as a value that cannot be read, a record with no room for more, or a `read` that the stop of the replica cut off |

Except in `read`, a store that never answers a read counts as `out_of_time` and not as `no_answer`, since one read may wait for 10 seconds, longer than the whole call.
Where the first reading of a sign-in hangs, its 7 seconds end first, and it counts as `no_turn`.

`envoy_catchup_own_record_timestamp_seconds` and `envoy_catchup_own_record_since_timestamp_seconds` describe one record that all replicas share, so they look well as long as one replica writes it.
Whether a replica itself reaches the store shows in the newest of its `written` and `other_faster`.

The [alert rules](../../alerts/README.md) with the owner `catchup` read these series.
`envoy_catchup_away` fires when no replica has seen an own record of the last 90 seconds, or none serves its series while the Deployment is meant to run.
`envoy_catchup_lists_uncompared` fires when `envoy_catchup_lists_uncompared` stands above 0 for ten minutes: the lists of that many sessions could not be compared with the log, or their names not be given back to the sessions that replaced them, and these sessions can hear `unavailable` for each call until they are.
`envoy_catchup_renewal_late` fires when for ten minutes the newest `envoy_catchup_duty_last_run_timestamp_seconds{duty="renewal"}` of all replicas has been more than an hour old, or none serves it while the Deployment is meant to run: the lists of all sessions end 72 hours after their last write.
It fires so where the passes stop, and where each one ends early since the log takes nothing.
It fires too for as long as the hub has no `envoy_session_records`, so it may watch a stack only once that store stands there.
`envoy_catchup_replaced_unread` fires when heartbeats have called the mail unknown for ten minutes since a replaced session cannot be read.
`envoy_catchup_mail_waits` fires when `envoy_catchup_oldest_owed_seconds` is above 900: a message has waited for more than 15 minutes for a session whose host could take it.
`envoy_catchup_reads_failed` fires when more than 5 percent of at least 20 calls of `read` in 5 minutes were `unavailable`, or no answer reached the session.
`envoy_catchup_heartbeats_refused` fires when more than 5 percent of at least 20 heartbeats in 5 minutes were refused or not written, or the server refused their answer.
`envoy_catchup_list_old` fires when two passes one after the other have counted a `list_old`: a list ends 72 hours after the log last took it.

All logs are JSON on standard error.
The program writes `catch-up started` and `catch-up stopped`.
It writes `catch-up refuses a heartbeat` for a wrong request, `catch-up does not write its own record` with the reason, once for each reason, `catch-up cannot renew its logins` with the reason, once until a renewal succeeds, one line where the server refuses its answers, and one for each connection that tries a subscription of its own and is refused it.
It writes `catch-up refuses a call` for a wrong request, `catch-up cannot go by the rights that a call states`, `catch-up has made an answer of no valid form`, `catch-up does not know when its answering connection ends`, `catch-up has found what an operator has to know` with the `case`, `a session's mail waits although its host could take it` once in 10 minutes for each session whose copy is older than 15 minutes, `catch-up could not see for how long a session's mail has waited` with the reason, and one line each time that it takes or loses a duty.
It writes `catch-up takes the list of private projects as unfinished` where the key `synced` of `envoy_private_projects`, or the deletion of a project's key, does not carry the header that Dispatch's writes have, or where `synced` holds no time.
The `error` names each of these keys with what is wrong, and never the value; until Dispatch has written them again, topics and mail that name a project wait.
There is one line for as long as these faults stay the same, and the next one comes with another fault, or after the list was whole in between.
Dispatch not having written the list at all brings no line.
No line names a topic, or a text or a header of a message.
One lasting state can bring a line with every call and every heartbeat.
So each replica writes these at most once a minute, with the number that had no line since in `left_out`: the line with the `case`, once for each case, the ones on a wrong call, on the stated rights, on a wrong answer, on the end of the connection and on a look that failed, `catch-up cannot tell who holds a duty`, which comes only when that begins, and `could not take calls as fast as they came` and `could not take heartbeats as fast as they came`.
The metrics count every finding and every message that was dropped.

## Start and stop

A start waits for all its connections, for as long as it takes.
A login that the server refuses is tried again.
Where the server refuses the answering login the queue, or confirms no subscription within 5 seconds, the program ends with an error, since that replica can take no heartbeat.

`/readyz` answers 200 before the 41 seconds after which a replica may write the service's own record.
So a rollout has to keep an old replica until the new one is 45 seconds old (`minReadySeconds: 45`), or the record can grow older than the alert `envoy_catchup_away` allows.

A stop, at SIGINT or SIGTERM, lasts at most 10 seconds from the signal, whatever the servers do, and `/readyz` answers 503 at once.
The replica first writes its own record no more, leaves behind a sign-in that is under way, and ends its subscriptions, so that the server gives every later heartbeat to another replica.
Then it answers what it has taken and closes its connections. A search ends at once, and its session hears `unavailable` and asks another replica.
It exits 0 when it has sent an answer to each heartbeat and each call that it took, and 1 otherwise. An answer that the server refused counts as sent.
Where the answering connection is lost at that moment, it waits the 10 seconds and exits 1, since nobody can say what the server had still sent it.
A stop that comes while new logins have just subscribed, at the start or in a renewal, closes their connections at once. A heartbeat that they had taken by then stays without an answer although the program exits 0, and the session asks again.

## Order of the rollout

`mail` and `read` ask for the build of the NATS server, [as every call does](#what-a-session-follows). `natsversion` lists the hub's patched builds and holds no service to them yet, so that check passes every build ([the hub's nats-server build](../../README.md#the-hubs-nats-server-build)).
On a build without the hub's patches a long search can stop the writes to the log for many seconds.
So the order is:

1. Every NATS server of the hub runs one of those builds. With two sets of NATS servers, these are the servers of both sets.
2. Each auth service of the hub runs a release that has the rights of this call, and the hub stands at [login level](../../infra/docs/nats-hub.md#the-login-level) 4 or higher. With [two sets of NATS servers](#two-sets-of-nats-servers), these are the log's servers. The release gives `catchup-store` the right to make the readers `catchup-topic-1` to `catchup-topic-12`, and from level 4 on no other login may touch them. Where an auth service of an earlier release still answers, a login of `catchup-store` can lack that right. Then no search can begin with it, and each page of `read` is `unavailable`.
3. A release of this service holds `catch-up` and `fan-out` together to those builds. From then on each call on any other build is `unavailable` and `/readyz` answers 503, so this release must not come before the first step.
4. Only then is a library released that sends `mail` or `read`.

A session that follows the CI events of a repository comes to this service only after these steps:

1. Each listener that takes GitHub's webhooks runs the release that counts the followers on the new path too, and its login may read their lists. With `ENVOY_NO_SESSION_CONSUMER_GRANT=true` a listener counts nobody on the new path, whatever its release.
2. Each replica of this service runs the release that takes such a topic. Until the last replica is new, no session follows CI events here: an older one takes the topic off again at the session's next heartbeat, and says so.
3. The [command that moves sessions](../../deploy/session-move.md#before-a-move) is of that release too.

A listener stores the reference to a CI event only where it knows of a follower, or cannot rule one out.
Without the first step a session here gets only the events that the listener stores for the old path, and nothing says so. So CI events that arrive do not show that this step is done.
