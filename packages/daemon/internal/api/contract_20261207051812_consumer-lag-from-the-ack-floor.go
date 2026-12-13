package api

// 20261207051812 consumer-lag-from-the-ack-floor: dispatch://INFRA-6180 -- `GET /legion/v1/state`'s
// `consumers` lists seven durables in table order (natsgrant.DaemonConsumers): public Dispatch
// issues, public project updates, GitHub events, public wakes, private Dispatch issues, private
// updates of the daemon's own project, and private wakes.
// Each consumer's `oldestAt` is when JetStream last processed an acknowledgement for any of its
// messages (`ack_floor.last_active` in CONSUMER.INFO). Its `oldestAgeSeconds` is the number of
// whole seconds since then. A recent acknowledgement does not mean the oldest waiting message was
// handled. Both fields are null when nothing waits or JetStream reports no acknowledgement
// since the server started or the consumer's leader last reset it. The daemon reads no stored
// message, so it does not report `read the oldest waiting message: <error>` in `unavailable`.
// It reports `the consumer is not open: <error>` with the last create error for a private
// consumer that could not open. In that case `waiting` is 0 and `stalled` is false.
// A failed info read reports `read the consumer's info: <error>`.
// The GitHub consumer's filter hears every repository's events, so `waiting` counts them all.
// The daemon acknowledges events from repositories outside its set without applying them.
// No key, no shape and no request moves, and no plugin reads the
// list (`legion state` prints it, `<n> waiting, last acknowledgement <age> ago`), so the entry adds no
// row to any table: it is an entry because it changes what fields both sides read mean.
// `packages/contracts/src/legion-api.ts`'s `legionConsumerLag` says the same.
const consumerLagFromTheAckFloorContract = 20261207051812

func init() {
	registerEntry(contractEntry{id: consumerLagFromTheAckFloorContract, slug: "consumer-lag-from-the-ack-floor"})
}
