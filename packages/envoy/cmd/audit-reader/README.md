# The audit reader

`envoy-audit-reader` records each write of a stream on the Envoy hub, and each request for a stream that the hub lacks.
nats-server publishes an audit event on `$JS.EVENT.ADVISORY.API` for an answer of its JetStream API, a success or an error, in the account that serves the request.
It publishes none for some answers, among them a pull, a direct get, a consumer reset and a stored message that a get hands out.
The reader subscribes to that subject and writes one JSON object for each line of its standard output.
A deployment's alert policies read those lines.
The reader's own log goes to standard error, and none of its lines holds the `schema` key.

It runs as two replicas or more, each of which reads every event.
A reader that is away misses what the hub publishes then, because the hub keeps no audit event.

The reader reads one account, so it covers a hub whose clients and streams share one.
It covers no step of [the account layout](../../infra/docs/nats-hub.md#the-account-layout): there every stream is outside the reader's account, so the reader hears no stream write and is not ready.
To cover a step, a reader needs the events of every account that holds a stream, with the requester's identity shared.

## Run it

```sh
envoy-audit-reader \
  --servers nats://hub.example:4222 \
  --service-token-file /var/run/secrets/envoy-nats/token \
  --replica "$POD_NAME" \
  --listen :8080 \
  --maker dispatch/dispatch \
  --maker UAEXAMPLEPUBLICKEYOFASTATICUSER
```

- `--servers`: the hub's URLs, separated by commas.
  At least one server URL with a hostname is required, and no URL may carry userinfo (credentials): the reader always connects with its own service token.
  The reader tries them in the order given at each connect.
  Each step of a connect to one server ends within 5 seconds, also the TLS handshake of a `wss://` server that accepts the connection and never answers; the attempt then goes on to the next server, and after the last one the next attempt starts.
  The look-up of the host name is inside that limit for a `wss://` server and outside it for a `nats://` server.

- `--service-token-file`: the platform token that the hub's auth callout admits the reader by, as the service `audit-read` (`packages/envoy/infra/docs/nats-permissions.md`, "Audit reader and drills").
  The reader reads the file again at each connect, and waits for a file that is missing or empty.

- `--replica`: the name that each line gives this reader.
  It must fit within 512 bytes of JSON, including quotes, or the reader does not start.

- `--maker`: an identity that may write a stream, exactly as the hub names it in `client.user`: `<kind>/<machine id>` or `<kind>/<account>` for a service of the callout, or the public key of a static user.
  Repeat it for each one.
  A reader with no maker does not start.

- `--listen`: the address of `GET /readyz`, `:8080` by default.

- `--digest`: print the digest of the makers given and exit, without a connection.
  The digest is `sha256:` and the SHA-256 of the makers, each once, sorted by their bytes, each followed by a line feed.

`/readyz` answers 200 while the reader reads, has read an event in the last minute, and its latest heartbeat counts a whole minute since its start or its latest gap, and 503 with the reason otherwise.
A minute whose proof failed does not count, as [the rule of the heartbeat](#heartbeat) says, so the reader answers 503 until it has read a later whole minute.
A reader whose output takes no line answers 503 too.
The readiness reply checks for a connection close again after writing any heartbeat, since output can block while the connection ends.

## The lines

This is the one description of the lines' form.
Every line holds `"schema":"envoy.audit-reader.v1"`, its `kind`, and `replica`, the `--replica` of the reader that wrote it.
A change of a kind's keys changes the schema name, so a policy that matches the old name sees no heartbeat and its alert opens.
A new kind keeps the name: whoever reads the lines selects by `kind` and passes over a kind that it does not know.
`TestAChangeOfALinesKeysChangesTheSchemaName` in `internal/auditreader` holds each schema name to its kinds and their keys.
Times are RFC 3339 in UTC.
No line reaches 16 KiB, at which containerd splits one.

### `write`

One for each audit event that answers a stream's create, update, delete or restore, from any client.
One request can give several events: a cluster answers a restore at its start and at its end, and more than one server can answer a create that is sent twice.
The hub also answers for itself, when it moves a stream to another server or when a user of its system account purges the account.
Such an answer names the stream's last writer, with that client's `client.start`, or nobody, with an empty `client.user` and no `client.start`.
It names nobody once the hub's meta layer has restarted from a snapshot.

| Key | Value |
| --- | --- |
| `event_id` | the event's id; two replicas that read one event write the same id |
| `event_time` | when the server published the event |
| `subject` | the request's subject; empty where the event has none, as in the first answer to a restore and in the hub's own answer that names nobody |
| `server` | the name of the server that answered |
| `verb` | `create`, `update`, `delete` or `restore` |
| `stream_name` | the stream; empty where neither the subject nor the answer names it |
| `answer` | `success` or `error` |
| `error_code`, `error_description` | JetStream's error code and its words; absent on a success |
| `client.user` | who asked, as the hub admitted it: the callout's name for a service, or a static user's public key |
| `client.host`, `client.name` | the client's address, and the name that the client chose for its connection |
| `client.name_cut` | `true` where `client.name` is over 8 KiB of JSON and is cut there; absent otherwise |
| `client.start` | when the client's connection started; absent only where `client.user` is empty |
| `maker` | whether `client.user` is one of the makers, by an exact match; always `false` for an answer on `$JS.API.ACCOUNT.`, such as each delete of an account's purge, whose event names the stream's last writer instead of the client that asked |

The line holds no request and no answer.
`client.user` is always whole: only the hub sets it.
Each of the other texts is cut at 1 KiB of JSON.

### `missing_stream`

One for each audit event that answers a request with JetStream's error 10059, "stream not found", from any client.
An answer to a stream's create, update, delete or restore gives a `write` line instead, which holds the refusal.
No line is merged, sampled or limited, so two equal requests give two, and one request can give several where more than one server answers it, as each does a `CONSUMER.UNPIN`.

| Key | Value |
| --- | --- |
| `event_id`, `event_time`, `server`, `client` | as in a `write` line |
| `subject` | the request's subject as the event holds it, after the hub's mapping of a domain's prefix |
| `stream_name` | the stream that was asked for, also where the request is for a consumer; empty for a request that the reader does not list |

It has no `verb`, `answer` or `maker`, so no filter on writes takes it for one.
Its texts are cut as those of a `write` line.

The reader takes the stream from its place in the subject, which it lists for each request of nats-server 2.15.4 that names a stream and can be answered so (`internal/jsaudit`).
It never guesses a name.

These show in no such line:

- `STREAM.MSG.GET`, because Envoy's listeners read a store in that way that nothing makes.

- An answer with no subject that is no stream write.
  nats-server gives it to its own assignment or move of a consumer, for which no client asked.
  It gives the same answer with a subject too, and then the line's client is the one that last created or updated the consumer, and the hub can hold the stream.

- A request that the client's grant refuses, which the hub logs and does not pass on.

- A direct get, a consumer's pull and a publish on a subject that no stream holds, which leave no audit event.

- A search for a stream by its subject (`STREAM.NAMES`) and a cluster's `CONSUMER.LIST`, which are answered with an empty list.

- A cluster's `STREAM.SNAPSHOT` and any `CONSUMER.RESET`, which get no answer where the stream is missing.

- An event that no line shows for the reasons below.

The reader writes on the goroutine that takes events, so a client that asks for a missing stream in a tight loop can slow it into drops, which its lines show.

### `heartbeat`

One for each clock minute, from the first that the reader reads whole, also for a minute without a connection.
A minute that would count as read is omitted if the reader cannot establish its connection's progress as described below.

| Key | Value |
| --- | --- |
| `start`, `end` | the minute |
| `events_read` | how many audit events of every kind the reader read in it |
| `events_dropped` | how many events reached the reader and were lost there: those that a full buffer dropped and those that it could not decode; it can be above the true count, as below |
| `makers_digest` | the digest of the reader's makers |

A minute counts as read when `events_read` is above 0 and `events_dropped` is 0.
An event is counted in the oldest minute not yet decided when the reader takes it from the channel, not by its `event_time`, also during catch-up or on a replacement connection.
The first settled event with a readable answer uses the connection's liveness at consumption, before clock sampling or decoding, to establish its reading epoch.
An event whose answer cannot be read never starts reading, but the event ID still counts for delivery comparison and duplicate protection.
An overlapping replacement must have read such a readable answer before a handover, and starts its epoch no earlier than its promotion to the current connection.
Delivery comparison uses the time the reader consumed each old-link event, including events read while the confirmed replacement still waits for adoption.
An independent close or a terminal drain after live consumption preserves the reading interval already earned; an event first consumed from a closed connection earns none.

The reader reads its buffer's count of drops several times a second.
This includes a subscription whose confirmation or adoption is pending: its available events and drops are accounted before a minute is decided or the subscription is closed, even when confirmation fails.
Its first drop interval starts before local subscription delivery can begin, not at confirmation.
Waiting for a replacement's confirmation does not block the healthy current connection's readiness.
Where it cannot read that count, as while its output takes no line, it cannot tell which of the minutes since its last look lost the events.
Then it shares them out over those minutes, at least one to each, so none of them counts as read.
When several subscriptions contribute to one minute's loss, its gap spans the earliest lower bound and latest upper bound, regardless of sampling order.

The reader uses the pinned, unmodified NATS client.
It registers the subscription's slow-consumer and active status changes before its initial drop sample.
If the client refuses a count after close, a successful sample with no open overflow episode and no later slow-consumer status proves that the saved count still applies.
Otherwise the reader subtracts taken and queued messages from that connection's received total, reporting only a previously unreported increase as a conservative bound.
An empty status drain preserves the episode state; a drain of at least ten events is incomplete until a later nonempty, shorter drain ends active.
Every undecided minute since the last successful sample receives a positive drop count when that bound rises.
A failed sample never advances the interval's start, and its end includes the actual observation time.
A successful sample taken after a minute's end does not advance it either while that minute is undecided: events of the minute can still be on their way to the buffer, so an overflow that follows counts in that minute too.
Final accounting reads drops both before and after a reader-initiated close.
Neither a status nor connection-total subtraction establishes a missing terminal PONG.

Before closing a minute, the reader accounts for each connection that was current during it, also one that delivered no event.
For the connection that is still current, it sends a new PING after the minute's end and waits at most 2 seconds for the matching PONG, then reads the finite snapshot of queued events and the cumulative drop count.
A PONG that came later, but that is there when the reader looks, may still count: the subscription stands, so the client has delivered or counted each message before it.
Until the reader starts to retire the current connection, a replacement owes no coverage proof, but its available events and drops still contribute to accounting.
A connection that the reader retires stops its subscription and has 2 seconds, from just before that stop, in which the reader has to see a matching PONG; it then accounts its queued events and drops.
A later PONG proves nothing: after 10 seconds, the client removes a stopped subscription even if its events still wait unread, and it counts no drop for them.
If the terminal proof fails, it closes local delivery and accounts the residual queue and final drops before disposing of the connection.
A terminal flush that times out or loses its connection before that matching PONG fails, whoever closed the connection; the failure stands for each minute until the reader has accounted the connection's events and closed it, and retirement writes no disconnect gap.
When the hub or the client closes the current connection before retirement starts, the reader writes its disconnect gap and still writes the heartbeat, with any gap part that starts before the minute's end written before the heartbeat.
A live flush that finds such an independent close follows the same rule, and an earlier gap does not excuse a failed flush of the connection that is current at the minute's end.
A replacement owes this proof from just before the reader stops the retired connection's subscription, also for a minute that ends before the replacement becomes the current connection.
One that becomes current because the other connection closed on its own owes none for a minute that had ended by then: the gap line shows that loss, and accounting still discovers any backdated losses it delivered.

The fence accounts for the connection's messages ordered before its matching PONG.
It does not fence events still awaiting server publication or route delivery.
No server-to-reader clock synchronization is assumed.

Overlapping connections share event-ID protection until each surviving connection proves and accounts for its duplicate-bearing prefix, or closes and has its remaining prefix accounted.
Failed fences and later overlaps do not release that protection, and later unique IDs do not join the completed overlap's frozen set.

If the fence fails, a zero-read or dropped-event heartbeat still reports its actual counts.
Only a heartbeat that would claim positive, zero-drop coverage is withheld.
The reader logs the affected minute, connection and failed fence on stderr and clears readiness.
A terminal diagnostic names no minute that ended before its connection became current.
Quiet traffic alone creates neither a disconnect nor a dropped event.
Readiness returns after a subsequent whole reading minute has successful fence evidence, actual events and no drops.

Both replicas can withhold the same minute, even when the hub is healthy.
The stop alert can therefore mean that coverage is not established, rather than that a reader stopped.
Both replicas can remain not ready and prevent the reader rollout and its dependent deployments from completing.
A disruption policy with `AlwaysAllow` can evict such an unready replica while it is still receiving events.
An omitted minute is not coverage, and a later healthy minute does not repair an earlier observation window.

### `gap`

One or more for each disconnect, and one for each minute and cause in which events were lost.

| Key | Value |
| --- | --- |
| `cause` | `disconnect`: no connection counted as reading; `drop`: the reader was slower than the events came; `undecoded`: an event had a form that the reader does not know |
| `start`, `end` | the span |
| `events_dropped` | how many events were lost; absent on a disconnect, whose count nobody knows |

Every audit answer must carry a nonempty string `type`, even for a request that does not write a stream.
A missing or unreadable type counts as an undecoded event; an unfamiliar readable type alone does not.
Once the type is readable, the request subject decides whether it is a stream write.
Of any other answer the reader reads the type and the error's code alone.
An error whose code it cannot read counts as an undecoded event too, but not in an answer to `STREAM.MSG.GET` or in one with no subject.
An error with no code is no such event and gives no line.

A disconnect's gap starts when the connection closed.
Where the connection had gone silent, or the last event read was sent more than 5 seconds before the close, the gap starts at that event's time.
It ends at the first event with a readable answer read 2 seconds or more after the hub confirmed the new subscription, which gives the hub's other servers time to learn of it.
Where a replacement already counts as reading when the old connection closes independently, the gap ends no earlier than that close.
Where a new connection already counts as reading when it becomes current, and the reader's first check of it then finds that it has closed again, it ends no gap: the gap goes on, and it also covers the time in which that connection read.

A gap that lasts over a minute's end has a line for each part.
The reader writes the part up to a minute's end before that minute's heartbeat, and the next part starts at the time at which that one ends.
Where a gap starts in an earlier minute than the one in which the reader notices it, the part up to this minute's start is written at once.
An already-known backdated loss still precedes its affected heartbeat when the connection's promotion epoch is waiting for a later minute.
So lines of the cause `disconnect` in which one's `end` is the next one's `start` are one gap, and a reader that is killed in a gap has already shown the minutes that it closed.
Lines of cause `disconnect` whose spans overlap are one gap too: a new connection's own gap can start before the time from which it counted as reading.

A connection that the reader replaces before its user ends, or because its server shuts down for an update, gives no gap.
The reader bounds admission between its pre-dial sample and successful CONNECT completion; neither endpoint is the callout's exact admission time.
It schedules renewal five minutes before the earliest feasible user end, rounded down to JWT whole-second expiry precision.
The auth service draws each login's length evenly between 70 and 100 percent of the smaller of 900 seconds and the rest of its token, so the reader counts from that 70 percent end, not from the maximum.
With less than two minutes left the login gets all that is left, without a draw.
A token that can end before the latest feasible user end requires a later token in the file, even past the nominal user-renewal boundary.
The credential selected by that check is the one presented to CONNECT.
The file has to hold the later token at least 9.5 minutes before the old one ends, or the reader can lose part of its five-minute margin.
With less than 4.5 minutes, a login can end before the later token is there: the hub then closes the connection, and the reader has a gap until it is connected again.
The kubelet renews a projected token when 80 percent of its life has passed: about 12 minutes before the end of a one-hour token, and about 4 minutes before the end of a 20-minute one.
Lame-duck renewal does not wait for a later file token.
While a connection lives, the reader starts its attempts to replace it at least 5 seconds apart.
The first attempt after that connection's server announces its shutdown (a lame-duck notice) does not wait for those 5 seconds.
An attempt that is already open, from its token read to the handover, answers the notice; if it fails, the 5 seconds count from its start.
If a replacement's own server has announced its shutdown, the reader starts to replace it as soon as it is the current connection.

The reader reads the token file apart from its events, and makes one read at a time.
While a read does not answer, the current connection still reads events, closes minutes and answers `/readyz`.
That wait is not an overlap of connections: the overlap starts when the reader accepts the token and dials.
If the current connection closes during the read, the reader waits for that read and starts no second one, so the gap lasts at least until the read ends.
After such a close, or once the server shuts down for an update, the token of that read need not be a later one.
A reader that stops does not wait for the read, and a token that comes after the stop leaves no connection open.

The reader takes the time of a stop once, between two steps of its work: a stop asked for while a write waits is at least as late as the end of that write, and the reader can first handle events that already wait.
Shutdown takes that cutoff before accounting for closed connections.
It applies no reading epoch after the cutoff and ends an open disconnect there, while retaining terminal writes and all pending drop records.
It writes the drops and undecoded events that are left in the order of their starts.
Each of them starts no earlier than the start of the minute that it is charged to, and no later than that minute's end.
A disconnect's gap can stand out of that order, since a part of it may have to be written at once.

### Losses that no line shows

A deployment runs two readers or more, so that one covers losses within these limits: apart from the losses inside the hub, below, a running reader loses only seconds at a gap's start, after a new subscription or at a handover, and a killed or stopped reader loses at most the 10 seconds at the end of its last counted minute.

1. A connection is silent for less than 5 seconds and then closes, whatever closed it.
   Those seconds come before the gap's start.

2. The hub cuts a reader that is too slow, whose last event is at most 5 seconds old.
   Up to 5 seconds come before the gap's start.

3. A server of the hub learns of the new subscription more than 2 seconds after the hub confirmed it.
   Its answers from then until it does are lost after the gap's end, or after the first heartbeat's start.

4. The same happens at a renewal, and that server answers nothing in the compared 2 seconds in which both connections stand, so the reader does not see that the new one lacks its events.

The minute in which a reader dies has no heartbeat, and neither has a minute in which no process runs.

Three losses inside the hub have no such limit, and a second reader does not cover all of them:

- A route that breaks between two servers of the hub hides each one's events from the readers on the other.

- An event that a route between two servers, or a server's own publication queue, still holds when a reader's subscription ends is in no line of that reader, unless another of its subscriptions receives it.
  The minute of the event may count all the same.
  A reader that still waits for the event writes it when it arrives.

- Where that route breaks or that server crashes first, the event is in no line of any reader that still waits for it, also where that reader stays connected.

A frame discarded after subscription closure is not a channel overflow when the saved-count rule above excludes new overflow.
Each such loss is inside a written gap, within the accepted seconds at a gap's start, in a minute without counting coverage, independently read by the current connection, or independently missed by that connection under an accepted loss.
The fifth case requires the current connection to miss the same event with or without the replacement: a loss inside the hub, or a case within the limits above.
It covers neither a miss caused by the replacement nor a longer span that no line shows.
The permitted non-counting minutes are those before the first whole reading minute, withheld for an existing failed proof, with zero reads or at least one drop, or ending after the fixed stop.
The drop may be an overflow, an undecoded event or a conservative count.
Such a discard is no reason by itself to withhold a heartbeat, extend a gap or widen either loss limit.
An independent close of the current connection still writes its genuine gap and heartbeat.

## Test it against a hub

[The harness](../../internal/auditreader/cmd/harness/README.md) runs two readers on a hub of three servers with the broker's own auth callout, does writes, requests for streams that the hub lacks and server stops, and keeps each reader's lines beside its own steps.
