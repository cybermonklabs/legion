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

The mail needs six more stores, and each has to carry its `envoy_stream_id`:

| Store | What the service does there |
| --- | --- |
| The log, `ENVOY_NOTIFICATIONS` | Reads and writes the lists of the sessions. Writes the record of each refusal and the notice to the sender, and reads the refused message for these, and looks for the stored messages of a topic |
| The mailboxes, `ENVOY_MAILBOXES` | Reads where they begin and end, and the copies of the sessions' mail |
| `envoy_session_records` | Reads and writes the record of each session, the copy of its list, and who does the [duties](#what-one-replica-does-for-all-sessions) |
| `envoy_fanout` | Reads how far fan-out is, and each session's newest copy |
| `envoy_session_marks` | Reads whether a replaced session runs again |
| `envoy_private_projects` | Reads which projects are private |

`read` also takes one CI event by its number from `ENVOY_CI_COPIES`.

While a store that a call needs is missing or cannot be read, the call is `unavailable`, and a heartbeat with mail hears `unknown`. The presences are written all the same, and the replica is ready.

## Settings

The program reads only the settings of this table.
A wrong value ends the start and names the setting.

| Setting | Default | Rule |
| --- | --- | --- |
| `ENVOY_CATCHUP_NATS_URLS` | Required | Comma-separated NATS server URLs. One that holds a credential is refused, since the NATS client would sign both logins in with it. |
| `ENVOY_CATCHUP_NATS_TOKEN_FILE` | Required | Readable file that holds the service token. It is read again at each sign-in. A token of any life will do that is replaced at least a minute before it ends. |
| `ENVOY_MARK_OWNERS` | None | Comma-separated owners whose hosts mark each running session, the same as fan-out has. Until such an owner has marked all its sessions in a new store of marks, a session of it without a mark counts as unknown, and not as ended. |
| `ENVOY_GITHUB_REPOSITORY_RENAMES` | None | Comma-separated `<former owner>/<name>=<current owner>/<name>`, the same as the listeners have. A reference to a CI event can stand under the former name of its repository. |
| `ENVOY_CATCHUP_SOURCE_CHECK` | `false` | `true` or `false`. With `true`, a page of `read` leaves out each message whose stated source may not stand on the subject under which it was first stored, and counts it as `forged`. |
| `ENVOY_CATCHUP_HEALTH_PORT` | `8080` | Decimal port, from 1 to 65535, of `/healthz`, `/readyz` and `/metrics`. |
| `ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS` | `off` | `on` or `off`. With `on`, a replica that has stored no presence in the last 55 seconds does not write [the service's own record](#the-services-own-record). It may be `on` only where `envoy-probe` runs and at least one agent does. |

## The two logins

The program holds two connections.
Both present the same token, and the user name says which grant each asks for (`natsgrant/catchup.go`).

| User | What it does | What it may do |
| --- | --- | --- |
| `catchup-answer` | Takes the heartbeats and the calls, and answers, also with the texts of the mail and of stored messages. Asks the server when its own connection ends | Nothing on any store |
| `catchup-store` | Writes and removes presences, keeps the service's own record, reads and writes the stores of the mail, and makes, pulls from and deletes the twelve readers `catchup-topic-1` to `catchup-topic-12` of the log | Answer nobody |

So an answer can never become a write: the server refuses it.

`BROKER_NATS_SERVICES` of the auth service (`envoy-broker`) needs an entry for each, for the one account whose token both present: `catchup-store/-/*=<account>` and `catchup-answer/-/*=<account>`.
An auth service of a release from before the read service refuses to start on either entry.
So bring the auth service to the new release first, and then add the entries.
To go back, stop the read service and take both entries out before the auth service goes back.

The hub ends each login after at most 10 minutes, and earlier where the token ends.
So the replica renews both together, at a random moment 4 to 6 minutes before that end:

1. Two new connections sign in with the token that the file holds then, and the server confirms the new subscription.
2. From then on the new pair counts. The old one takes heartbeats for 1 more second, since the other servers of a cluster hear of the new subscription a moment later.
3. The old one ends its subscription, answers everything that the server had sent it, within 23 seconds, since a `read` can last 18, or 28 where a server hangs, and closes. A heartbeat that is still unanswered then gets no answer, and its session asks again after its own wait.

So no heartbeat is lost.
While the token in the file would not outlast the login that stands, the replica looks again every 5 seconds.
A renewal that does not get in within 10 seconds is tried again after 5, and the log says so once, with the reason.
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
The answer then has a part `mail` too: whether the list of the session stands and fan-out has read it, the number of its newest copy, and whether a loss waits to be told.

The presence is written first. Whatever is wrong with the mail, the answer says `stands` once the presence does:

- The mail part begins once the presence stands, and gives back the presence's place among the 1,024 writes before that. At most 4,096 mail parts are under way at one time.
- It has 4 seconds. After that, or where a store cannot be read, or where no place is free, the state is `unknown`, with a wait between 5 and 30 seconds, drawn at random. So a heartbeat with mail is answered within about 8 seconds, and the session waits 10.
- A `mail` of the wrong form is `unknown` with a wait of 60 seconds, since the same library would send it again. The presence is then stored without it.

A heartbeat without `mail` reads nothing: its presence is written, and the answer has no part `mail`.

## What a session follows

By the call `list`, on `envoy.catchup.v1.list.session.<session>.<context>`, a session signs in, follows a topic, leaves one, or ends its list.
`packages/contracts/src/envoy-native-session-list.ts` holds the form.
The replicas share this call and those [of the mail](#the-mail-of-a-session) through the queue `envoy-catchup` from their start. A call that a dead connection takes gets no answer, and the session asks again.

1. A request that cannot be read is refused with `bad_request`. Without a valid `request_id` it gets no answer. It is counted and logged all the same.
2. The header `Envoy-Role-Authority` states the caller's rights. It counts only if the context of the subject is the hash of these rights. Without exactly one that fits, the answer is `unavailable` with a wait of 60 seconds, and the log names a session but never the header.
3. Every other answer comes within 9 seconds of the call. Where nothing could be decided by then the call is `unavailable`, with a wait between 5 and 30 seconds, or between 2 and 10 for a sign-in that waited behind others.

At most 2,048 calls of `list` are under way at one time.

Before each call and each mail part the replica asks whether the NATS server of both its connections has a build that is known to be right (`natsversion`).
On any other build the call is `unavailable`, the mail is `unknown`, nothing is written but the presence, and `/readyz` answers 503.

Where the auth service does not grant one of the calls yet, the replica writes the error `the NATS server refuses catch-up the calls of` with its name for each connection, and goes on with the heartbeats and the other calls.

## The mail of a session

Three calls stand beside `list`, on `envoy.catchup.v1.<call>.session.<session>.<context>`, and the three points above hold for them too.
`packages/contracts/src/envoy-native-session-mail.ts` holds their forms.

| Call | What it does | At one time |
| --- | --- | --- |
| `mail` | Gives a page of the copies that the session lacks, those of the sessions that it replaced first, with what was lost | 2,048 |
| `receipt` | Says up to where the session has handled its mail and which losses it knows of. The place in its record moves forward only | 2,048 |
| `refuse` | Says that the session's host can never take one copy. The sender hears of it, and no page has the copy again | 256 |

Each call has its own bound, so reads of mail that hang hold up no receipt.

A page of `mail` says `more` where the session can read on at once, or names a wait: 1 to 2 seconds where only fan-out's note of the newest copy is behind, else 5 to 30.
Its texts are judged on two connections, the one that reads the stores and the one that answers.
If either of them is lost or made anew before the page is sent, the page does not go out: the session hears `unavailable` in its place, and asks again after the wait. The call is counted as `not_sent`.
Nothing is lost by that, since only a receipt moves a place.

Where the hub has no `envoy_session_records` yet, the replica starts all the same and serves the presences alone: the mail is `unknown`, each `list`, `mail`, `receipt`, `refuse` and `read` is `unavailable`, nothing goes into the log, and `/readyz` stays at 200.
It writes `catch-up cannot tell who holds a duty` once, and goes on with the mail as soon as the store is made, without a restart.

## Stored messages of a topic

By the call `read`, on `envoy.catchup.v1.read.session.<session>.<context>`, a session gets messages that the log still holds, page by page, without following their topic.
`packages/contracts/src/envoy-native-session-read.ts` holds the form, and [the three points](#what-a-session-follows) above hold for it too, but that it is answered within 18 seconds of the call, not 9.
A session should wait 20 seconds for a page.

The log has no index by topic that the service could page through, so each page is a search:

1. The service makes a reader of the log for this one page, in the memory of one server, and deletes it once the answer has gone out. One that is left over goes by itself after a minute.
2. The first page has the topic as the reader's filter, and ends the search where as many messages came as the leader of the log counts for the topic. Every later page reads the names of all messages from its place on, and the service compares them.
3. The search ends when the page is full, at the end of the log, or after 10 seconds. The page then names in `reached` the number up to which it has looked, and says `more` where the log goes on. A page can have no message and still say `more`: the session asks again with `after` at `reached`.
4. A page takes 15 seconds at most. `reached` stands before each message that did not come in time, so no message is left out unsaid. Numbers that no server can read stand in `unreadable`, and so does a message that the session may see and of which nobody can get a copy. Those that the log has let go stand in `expired`.

A topic with more messages than one page can take many pages. A whole search of a log of 13.6 GB took 70 to 140 seconds.

A page brings a message only where the rights of the session reach it now, by the name under which it is stored and the one under which it first was. It never says that it has left one out; [the metrics](#observations) count that.
In `leaves_out` it says which kinds of message its topic matches and `read` does not bring, whatever the log holds: the mail of others, CI events and events of GitHub or private projects outside the rights.
A page goes out only on the connections on which it was judged, as [one of `mail`](#the-mail-of-a-session) does.

By its number a session gets one CI event, where one of its copies names it or its list follows CI events of that repository. Where neither can be, the answer is `not_for_you` without a look into the log.

| Limit | At one time |
| --- | --- |
| Searches over all replicas | 12, one for each name of a reader |
| Searches of one session in a replica | 1 |
| CI events by number of one session in a replica | 1, beside its search |
| Texts that a replica reads by their numbers for its pages | 1 |
| Texts that a replica reads for single CI events | 1, beside that of the pages |
| Calls of `read` in a replica | 256 |

Where no reader is free, or the session has a search or such a CI event under way already, the call is `unavailable`, is counted as `busy`, and the session asks again.
A call beyond the 256 waits until one of them has ended, and every later `read` of that replica waits behind it. The wait counts toward its 18 seconds.

A read of a text from the disk can hold one of the threads with which a NATS server answers all calls of its stores, and a server has as many as it has processors. So keep the number of replicas below the number of processors of each NATS server. With 5 processors, two replicas and 12 searches, no heartbeat, `list` or `mail` became a second slower. With 2 processors they took up to 5 seconds.

## What one replica does for all sessions

Two duties have one holder at a time among the replicas. Its word stands in the key `duty.<name>` of `envoy_session_records`, and another replica takes over 10 seconds after the last writing.

- **`renewal`** writes the list of each session again every 6 hours, since the stores keep it for 72, and once more after the session has left. A session counts as present as long as the [service's own record](#the-services-own-record) does not say that its absence is known. This duty goes on where the build of a NATS server is refused, since the lists would end without it.
- **`lists`** compares all lists with the log, 16 at a time, after the log or `envoy_session_records` was made anew, and at most once an hour when a replica finds that the log has lost a list.
  The sessions whose list has no copy in `envoy_session_records` come first.
  Until they are through, a session without a copy can be one that a backup lacks: each of its calls is `unavailable`, and so are `mail`, `receipt` and `refuse` of a session that replaced it, whose own mail is `unknown`.
  From then on a session without a copy counts as a new one.
  One with a copy waits for no other, since its own heartbeat, `list` or `mail` compares it. A `receipt` or a `refuse` that comes before one of these is `unavailable`, but the losses that such a receipt names are ended all the same.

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
| `envoy_catchup_calls_total` | Calls other than heartbeats, by `call` and `outcome` ([below](#outcomes-of-the-calls)) |
| `envoy_catchup_calls_dropped_total` | Calls other than heartbeats that the NATS client dropped, since the replica did not take them fast enough |
| `envoy_catchup_copies_total` | Copies of mail, by `what`: `confirmed` (a receipt has moved a place past the copy), `refused` (its session's host can never take it), `repeated` (a page has given it again), `expired` (it had ended before the session read it), `read_later` (`mail` has read its text more than a minute after the log stored the message, each time, also where the text did not go out). `confirmed` and `refused` count in the replica whose write the store confirmed, so a copy counts once where two replicas take the same call, and not at all where that confirmation is lost |
| `envoy_catchup_stored_left_out_total` | Stored messages that a page of `read` passed over, by `why`: `withheld` (the session may not see it), `forged` (its text or its stated source may not stand on its subject), `no_envelope` (nobody gets a copy of it, so the page names its number in `unreadable`) |
| `envoy_catchup_text_seconds` | Time of one read of a message by its number, by `call`: `mail`, which also has the copies that `receipt` and `refuse` look at and the one that a `read` names, or `read`. The wait for a turn is not in it. A text that the server has in memory comes within milliseconds |
| `envoy_catchup_cases_total` | What an operator has to know, by `case`. The log has at most one line a minute for each case, with the session of the finding that wrote it. `build_refused` names no session, and has one line until the build is served again or the reason changes |
| `envoy_catchup_duty_held` | 1 in the replica that holds the `duty` `renewal` or `lists` |
| `envoy_catchup_duty_last_run_timestamp_seconds` | When this replica last ended a run of the `duty`; 0 where it never did |
| `envoy_catchup_lists_uncompared` | Sessions whose list the replica could not compare with the log yet, although it has tried all lists; 0 while it does not hold the duty `lists` |
| `envoy_catchup_lists_total` | Lists that the replica wrote or compared by itself, by `what`: `renewed`, `repaired`, `taken_over`, `compared`. `repaired` and `taken_over` count only where the store confirmed the replica's own write |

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
| `value_too_large` | A record, or the names of the sessions that one replaced, would no longer fit into one value. It is not written |
| `copy_beside_chain` | A copy of a session's mail stands beside the chain in which each copy names the one before it. The session is told of a loss |
| `copy_damaged` | No server has given a readable copy, or one could not be asked for 10 minutes. The session is told of a loss |
| `copy_too_young` | A copy is gone although nothing shows that its 72 hours have passed |
| `server_not_asked` | The leader has no readable copy, and a server that can have one gives no answer. The mail waits for at most 10 minutes |
| `newest_not_there` | Fan-out names a newest copy that the mailboxes do not have |
| `place_wrong` | The place in a record lies above each copy of its mailbox |

### Outcomes of the calls

| Outcome | Calls | What it means |
| --- | --- | --- |
| `stored` | `list`, `receipt` | What the call says is stored |
| `changed`, `ended` | `list` | Another list stands, or the list has ended |
| `list_too_large` | `list` | The list would be above its limit |
| `no_list` | `list`, `mail` | No list counts, and the session has to sign in first |
| `page` | `mail`, `read` | A page that is whole, or that says `more` |
| `page_waits_for_row` | `mail` | A page with a wait of 1 to 2 seconds, since only fan-out's note is behind |
| `page_waits_for_old` | `mail` | A page with a wait of 5 to 30 seconds, for the reader of old copies, which does not exist yet, or for anything else that cannot be read or judged now |
| `gaps_full` | `mail` | The record holds 32 losses or more that no receipt has named, and the page gives the first 32 of them alone |
| `other_mailbox` | `mail`, `receipt`, `refuse`, `read` | The mailboxes have another identity than the call names |
| `no_known_end` | `mail`, `read` | `unavailable`, since the replica does not know [when its connection ends](#the-two-logins) |
| `too_high` | `receipt`, `refuse` | `unavailable`, since the call names a number above the newest one that fan-out has noted |
| `refused`, `not_here` | `refuse` | The copy is refused, or no such copy is there to refuse |
| `refused` | `read` | The session cannot ask for this topic, and hears why |
| `other_log` | `read` | The place to go on from belongs to another log |
| `message`, `too_large`, `ended`, `not_for_you` | `read` | The answer for one CI event: its text, a word that it is too large, that its text has ended, or that the session may not have this number |
| `busy` | `read` | `unavailable`, since no reader was free or the session has a search, or a CI event by its number, under way |
| `unavailable` | All | Nothing could be decided, or it is not known whether it is stored. The session asks again |
| `bad_request`, `no_request_id` | All | The form is wrong. Without a valid id there is no answer |
| `not_sent` | All | No connection to answer on. Or an answer of no valid form, or a page whose connection was lost or made anew: in place of these the session hears `unavailable` |

`envoy_catchup_own_record_timestamp_seconds` and `envoy_catchup_own_record_since_timestamp_seconds` describe one record that all replicas share, so they look well as long as one replica writes it.
Whether a replica itself reaches the store shows in the newest of its `written` and `other_faster`.

The [alert rules](../../alerts/README.md) with the owner `catchup` read these series.
`envoy_catchup_away` fires when no replica has seen an own record of the last 90 seconds, or none serves its series while the Deployment is meant to run.
`envoy_catchup_lists_uncompared` fires when `envoy_catchup_lists_uncompared` stands above 0 for ten minutes: the lists of that many sessions could not be compared with the log, and these sessions can hear `unavailable` for each call until they are.
`envoy_catchup_replaced_unread` fires when heartbeats have called the mail unknown for ten minutes since a replaced session cannot be read.
`envoy_catchup_reads_failed` fires when more than 5 percent of at least 20 calls of `read` in 5 minutes were `unavailable`, or no answer reached the session.
`envoy_catchup_heartbeats_refused` fires when more than 5 percent of at least 20 heartbeats in 5 minutes were refused or not written, or the server refused their answer.

All logs are JSON on standard error.
The program writes `catch-up started` and `catch-up stopped`.
It writes `catch-up refuses a heartbeat` for a wrong request, `catch-up does not write its own record` with the reason, once for each reason, `catch-up cannot renew its logins` with the reason, once until a renewal succeeds, one line where the server refuses its answers, and one for each connection that tries a subscription of its own and is refused it.
It writes `catch-up refuses a call` for a wrong request, `catch-up cannot go by the rights that a call states`, `catch-up has made an answer of no valid form`, `catch-up does not know when its answering connection ends`, `catch-up has found what an operator has to know` with the `case`, and one line each time that it takes or loses a duty. No line names a topic, a text or a header.
One lasting state can bring a line with every call and every heartbeat.
So each replica writes these at most once a minute, with the number that had no line since in `left_out`: the line with the `case`, once for each case, the ones on a wrong call, on the stated rights, on a wrong answer and on the end of the connection, `catch-up cannot tell who holds a duty`, which comes only when that begins, and `could not take calls as fast as they came` and `could not take heartbeats as fast as they came`.
The metrics count every finding and every message that was dropped.

## Start and stop

A start waits for both connections, for as long as it takes.
A login that the server refuses is tried again.
Where the server refuses the answering login the queue, or confirms no subscription within 5 seconds, the program ends with an error, since that replica can take no heartbeat.

`/readyz` answers 200 before the 41 seconds after which a replica may write the service's own record.
So a rollout has to keep an old replica until the new one is 45 seconds old (`minReadySeconds: 45`), or the record can grow older than the alert `envoy_catchup_away` allows.

A stop, at SIGINT or SIGTERM, lasts at most 10 seconds from the signal, whatever the servers do, and `/readyz` answers 503 at once.
The replica first writes its own record no more, leaves behind a sign-in that is under way, and ends its subscriptions, so that the server gives every later heartbeat to another replica.
Then it answers what it has taken and closes both connections. A search ends at once, and its session hears `unavailable` and asks another replica.
It exits 0 when it has sent an answer to each heartbeat and each call that it took, and 1 otherwise. An answer that the server refused counts as sent.
Where the answering connection is lost at that moment, it waits the 10 seconds and exits 1, since nobody can say what the server had still sent it.
A stop that comes while a new pair of logins has just subscribed, at the start or in a renewal, closes that pair at once. A heartbeat that it had taken by then stays without an answer although the program exits 0, and the session asks again.

## Order of the rollout

`mail` and `read` ask for the build of the NATS server, [as every call does](#what-a-session-follows). While `natsversion` has no rule for this service, that check passes every build ([the hub's nats-server build](../../README.md#the-hubs-nats-server-build)).
On a build without the hub's patches a long search can stop the writes to the log for many seconds.
So the order is:

1. Every NATS server of the hub runs the patched build.
2. The hub stands at the login level that lets `catchup-store` make the readers `catchup-topic-1` to `catchup-topic-12` ([how to raise it](../../infra/docs/nats-hub.md#the-login-level)). Below that level the replica can be signed in without this right. No search can begin then, and each page of `read` is `unavailable`.
3. A release of this service lists that build in the rule, with a hold that names `catch-up` and `fan-out` together. From then on each call on any other build is `unavailable` and `/readyz` answers 503, so this release must not come before the first step.
4. Only then is a library released that sends `mail` or `read`.
