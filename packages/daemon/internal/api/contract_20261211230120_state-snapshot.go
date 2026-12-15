package api

// 20261211230120 state-snapshot: Dispatch reads a project's whole observed state over the bus: it
// publishes a snapshot request on its own lane, and the project's daemon answers with the body of
// `GET /legion/v1/state?view=observed`, in parts, on its state lane beside its state events.
//
// The request is published on `notifications.dispatch.project.<KEY>.legion_state.requested`, <KEY>
// the Dispatch project key (`legionStateRequestedSubject` in packages/contracts/src/subject.ts), in
// an Envoy envelope whose source is `dispatch` and whose event id, like the stream's message id of
// its publish, is the request's id. Its payload is `{project, requestId, requestedAt}`
// (`legionStateRequest` in packages/contracts/src/legion-api.ts): the project's key, a UUID that
// names the request, and when Dispatch published it. The daemon reads it from a durable of its own,
// filtered on its project's request subject alone, so a request never waits behind the issue events
// of the Dispatch durable, whose filters do not cover the subject.
//
// The answer is published on the project's state lane, `notifications.legion.<token>.state`
// (notify.StateTopic), where `legionStateMessage` already runs. Each message of it is
// `{project, run, stateId, at, snapshot}` (`legionStateSnapshot`): the project's key, the daemon
// run that answers, the store its sequences are counted in, when the part was written, and one of
// three shapes of `snapshot`, each naming the request by its `requestId`. Part 0,
// `{requestId, part: 0}`, accepts the request before the daemon reads its state, and carries no
// body. Parts 1 to `parts`, `{requestId, part, parts, bytes, seq, gzip}`, carry the body: `gzip` is
// the standard base64 of one of `parts` consecutive pieces of the gzip of the observed body, so
// the pieces decoded and joined in part order are that gzip; `bytes` is the length of the body
// before compression, and `seq` the body's `daemon.stateSeq`, so every state event at or below it
// is in the body and every event above it follows on the lane. The daemon publishes the body parts
// only once its state lane has published, or dropped as refused, every state event at or below
// `seq`: an event the listener refused for good never reaches the stream, and Dispatch's next whole
// read covers the gap it leaves. An error, `{requestId, error}`, ends the answer: alone where the
// daemon answers `busy` while another snapshot of the daemon is in flight; after part 0 where the
// body parts would pass the stream budget below (`budget`) or the snapshot failed before its first
// body part; and after the body parts already published where a publish fails part-way. Every
// error but `busy` and `budget` is the reason the snapshot failed: a sentence of the daemon's own
// that names the step that failed, with no text of the error behind it, which the daemon logs. No
// message of the answer carries the state message's `firstSeq`, `seq` or `events` at its top.
//
// The observed view, `GET /legion/v1/state?view=observed`, which Dispatch reads at the project's
// address where no daemon accepted its request, waits for the state lane the same way: it answers
// its body only once the lane has published, or dropped as refused, every state event at or below
// the body's `daemon.stateSeq`. Where the lane has not done so by the later of 30 s after the
// request, half of Dispatch's 60 s window for that read, and 1 s after the body's own read ended,
// it answers 503 with a `Retry-After` of 30 and the sentence-only refusal `{error}` the route's 500
// already takes, which names the event the lane holds; Dispatch fails the read and owes it again.
//
// The bounds: Dispatch waits 10 s from the request's publish for part 0, the accept bound
// (LEGION_STATE_SNAPSHOT_ACCEPT_MS), and then takes the daemon for one that does not answer
// requests; it waits 60 s from part 0 for the last part, its transfer bound, and the daemon starts
// no body part's publish later than 60 s after the listener answered its publish of part 0, nor
// after the request is 70 s old; the daemon ignores a request older than 70 s when it reads it
// (LEGION_STATE_REQUEST_MAX_AGE_MS), since no Dispatch read waits longer for its answer; a daemon
// serves one snapshot at a time; each part is one message under the daemon's message bound
// (stateMessageBound, below the hub's 1 MiB); the daemon publishes no more than 128 MiB of body
// parts for its project in any 72 hours, the notification stream's message age, counted in its own
// store across its restarts; and Dispatch refuses an answer whose `bytes` passes its response limit
// (64 MiB) before it collects a part.
//
// Why: Dispatch records a project's state from its daemon's first message without a daemon address
// a person typed. It reads the whole state from the daemon over the bus it already shares with it,
// so a daemon that moves is read where it is, and no NATS grant changes: Dispatch's user already
// publishes Dispatch's lane, the daemon's user already creates and reads durables of the
// notification stream, and the daemon already publishes its state lane through the Envoy listener.
//
// No HTTP route, request, key path or enumerated value moves, and the observed view's 503 is a
// refusal of the route's own shape, so the entry adds no row to any table, its fixture holds no
// change, and nothing is served down. A daemon below this entry opens no request durable and its
// Dispatch durable's filters do not cover the request subject, so it is handed no request;
// Dispatch gets no part 0 within the accept bound and reads the project's address over HTTP, as
// before. A Dispatch below this entry publishes no request, so a daemon of this entry publishes no
// snapshot for it; a snapshot part that such a Dispatch reads anyway, in a rolling release or after
// a rollback, is refused by its state message decode, which finds no sequences, logged and
// acknowledged, and the state events after it follow its cursor as before.
// Both bounds and the two error words are written once in packages/contracts, which generates
// them into Dispatch's Go, and the daemon reads them there through the Envoy module's public
// `subjectforms` package, which also derives the transfer bound from the two bounds. The floor
// does not move: DaemonAPIFloor stays the reviewer-own-clone entry (reviewerOwnCloneContract).
const stateSnapshotContract = 20261211230120

func init() {
	registerEntry(contractEntry{id: stateSnapshotContract, slug: "state-snapshot"})
}
