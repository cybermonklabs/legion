# Read service

`envoy-catchup` takes the heartbeats of the sessions of Envoy's native path and writes their presences.
Such a session stores nothing itself: each of its processes sends its presence at its start and every 90 seconds, and says when it ends.
The service writes or removes the one key of that process in the bucket `envoy_presence`, and answers.
`packages/contracts/src/envoy-native-heartbeat.ts` holds the form of the call.
`--help` prints the settings and does not connect to NATS.

It takes no session mail yet.

The program creates no bucket.
`envoy_presence` has to exist, with `allow_direct`: the storage login reads the service's own record by a direct get, and has no other read.
While one of the two is missing, `/readyz` answers 503, and its body and one line of the log say which.
Without the bucket every heartbeat is `unavailable`; without `allow_direct` heartbeats are written, but not the service's own record.

## Settings

The program reads only these four rows.
A wrong value ends the start and names the setting.

| Setting | Default | Rule |
| --- | --- | --- |
| `ENVOY_CATCHUP_NATS_URLS` | Required | Comma-separated NATS server URLs. One that holds a credential is refused, since the NATS client would sign both logins in with it. |
| `ENVOY_CATCHUP_NATS_TOKEN_FILE` | Required | Readable file that holds the service token. It is read again at each sign-in. A token of any life will do that is replaced at least four minutes before it ends. |
| `ENVOY_CATCHUP_HEALTH_PORT` | `8080` | Decimal port, from 1 to 65535, of `/healthz`, `/readyz` and `/metrics`. |
| `ENVOY_CATCHUP_RECORD_NEEDS_HEARTBEATS` | `off` | `on` or `off`. With `on`, a replica that has stored no presence in the last 55 seconds does not write [the service's own record](#the-services-own-record). It may be `on` only where `envoy-probe` runs and at least one agent does. |

## The two logins

The program holds two connections.
Both present the same token, and the user name says which grant each asks for (`natsgrant/catchup.go`).

| User | What it does | What it may do |
| --- | --- | --- |
| `catchup-answer` | Takes the heartbeats, and answers | Nothing on any store |
| `catchup-store` | Writes and removes presences, and keeps the service's own record | Answer nobody |

So an answer can never become a write: the server refuses it.
The grant of `catchup-store` also covers the stores of session mail (`internal/catchup/stores`), which no call of the service uses yet.

`BROKER_NATS_SERVICES` of the auth service (`envoy-broker`) needs an entry for each, for the one account whose token both present: `catchup-store/-/*=<account>` and `catchup-answer/-/*=<account>`.
An auth service of a release from before the read service refuses to start on either entry.
So bring the auth service to the new release first, and then add the entries.
To go back, stop the read service and take both entries out before the auth service goes back.

The hub ends each login after at most 10 minutes, and earlier where the token ends.
The auth service draws the length anew for each login, down to 70 percent of that, and does not tell the replica: the hub can end a login after 7 minutes.
So the replica renews both together, at a random moment 6 to 8 minutes before the latest end, which is before the earliest one too:

1. Two new connections sign in with the token that the file holds then, and the server confirms the new subscription.
2. From then on the new pair counts. The old one takes heartbeats for 1 more second, since the other servers of a cluster hear of the new subscription a moment later.
3. The old one ends its subscription, answers everything that the server had sent it, within 10 seconds, or 15 where a server hangs, and closes. A heartbeat that is still unanswered then gets no answer, and its session asks again after its own wait.

So no heartbeat is lost.
While the token in the file would not outlast the login that stands, the replica looks again every 5 seconds.
A renewal that does not get in within 10 seconds is tried again after 5, and the log says so once, with the reason.
Where the token had 10 minutes or more left at the sign-in, at least 3 minutes are left for further tries, however short the login was drawn.
With less left, the renewal waits for the next token. If that one comes at least four minutes before the old one ends, at least 1 minute is left.
The end that the log names is the latest one.
If none gets in before the end, the hub cuts the old login and it signs in again by itself, with a gap of usually less than a second.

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
- `GET /readyz`: 200 once the heartbeats are subscribed and the replica has read the service's own record, or that there is none yet. 503 before that, so also while the store does not answer that first read or refuses it. 503 too while a login has no connection, while the bucket is missing or allows no direct get and until it has been read again, and during a stop. Its body says why, and names the bucket, or the login and the kind of its connection's last error.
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

The two series before the last describe one record that all replicas share, so they look well as long as one replica writes it.
Whether a replica itself reaches the store shows in the newest of its `written` and `other_faster`.

Two [alert rules](../../alerts/README.md) read these series.
`envoy_catchup_away` fires when no replica has seen an own record of the last 90 seconds, or none serves its series while the Deployment is meant to run.
`envoy_catchup_heartbeats_refused` fires when more than 5 percent of at least 20 heartbeats in 5 minutes were refused or not written, or the server refused their answer.

All logs are JSON on standard error.
The program writes `catch-up started` and `catch-up stopped`.
It writes `catch-up refuses a heartbeat` for a wrong request, `catch-up does not write its own record` with the reason, once for each reason, `catch-up cannot renew its logins` with the reason, once until a renewal succeeds, one line where the server refuses its answers, and one for each connection that tries a subscription of its own and is refused it.

## Start and stop

A start waits for both connections, for as long as it takes.
A login that the server refuses is tried again.
Where the server refuses the answering login the queue, or confirms no subscription within 5 seconds, the program ends with an error, since that replica can take no heartbeat.

`/readyz` answers 200 before the 41 seconds after which a replica may write the service's own record.
So a rollout has to keep an old replica until the new one is 45 seconds old (`minReadySeconds: 45`), or the record can grow older than the alert `envoy_catchup_away` allows.

A stop, at SIGINT or SIGTERM, lasts at most 10 seconds from the signal, whatever the servers do, and `/readyz` answers 503 at once.
The replica first writes its own record no more, leaves behind a sign-in that is under way, and ends its subscriptions, so that the server gives every later heartbeat to another replica.
Then it answers what it has taken and closes both connections.
It exits 0 when it has sent an answer to each heartbeat that it took, and 1 otherwise. An answer that the server refused counts as sent.
Where the answering connection is lost at that moment, it waits the 10 seconds and exits 1, since nobody can say what the server had still sent it.
A stop that comes while a new pair of logins has just subscribed, at the start or in a renewal, closes that pair at once. A heartbeat that it had taken by then stays without an answer although the program exits 0, and the session asks again.
