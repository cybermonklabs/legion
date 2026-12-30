package api

// 20261228014539 lag-age-exact-or-unknown: in `GET /legion/v1/state`, a consumer of `consumers`
// with messages waiting (`waiting` above 0) can hold `oldestAt` and `oldestAgeSeconds` null after
// every NATS read was answered. `unavailable` then says that the age is not known, where before it
// named only a read that NATS did not answer or refused. The two fields keep their meaning, the
// stored time and the age of the oldest waiting message, and are never an estimate. Why: the daemon
// takes them from the messages it holds, or from one read by number, and no longer searches the
// stream by subject for them, which held the stream's lock on the server. The age can be unknown
// after a restart, until the messages the daemon before had put back are delivered again, between
// two messages of a backlog, and while the daemon takes no messages. No key, type or value table
// changes.
const lagAgeExactOrUnknownContract = 20261228014539

func init() {
	registerEntry(contractEntry{id: lagAgeExactOrUnknownContract, slug: "lag-age-exact-or-unknown"})
}
