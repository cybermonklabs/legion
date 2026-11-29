package api

// 20261129032744 consumer-lag-from-the-ack-floor: dispatch://INFRA-6180 -- `GET /legion/v1/state`'s
// `consumers` (api.ConsumerLagView, contract 43) lists each consumer of the daemon's consumer table
// in table order (natsgrant.DaemonConsumers): seven, the Dispatch, merge holds, GitHub and wake
// consumers and the private Dispatch, merge holds and wake consumers, in place of the fixed
// consumers an earlier daemon listed. Each consumer's `oldestAt` is when its ack floor last moved
// (its CONSUMER.INFO's `ack_floor.last_active`), the moment since which its oldest waiting message
// has waited at most, and `oldestAgeSeconds` how many whole seconds before the read that was: no
// longer the stored time of the oldest waiting message, which the daemon read with a stream call
// (STREAM.INFO and STREAM.MSG.GET) that a grant holding the daemon to its projects does not allow.
// Both are still null when nothing waits, and now also when the server names no such moment (no
// acknowledgement of the consumer since the server started). The `unavailable` text `read the
// oldest waiting message: <error>` no longer occurs, since the daemon reads no stored message;
// `the consumer is not open: <error>` does, for a private consumer none of whose creates went
// through yet, with the error of its last, and then `waiting` is 0 and `stalled` false; `read the
// consumer's info: <error>` stands. The GitHub consumer's `waiting` counts every repository's
// events, since its one filter hears them all and the daemon acknowledges with no fact an event of
// a repository it does not hear. No key, no shape and no request moves, and no plugin reads the
// list (`legion state` prints it, `<n> waiting, ack floor moved <age> ago`), so the entry adds no
// row to any table: it is an entry because it changes what fields both sides read mean.
// `packages/contracts/src/legion-api.ts`'s `legionConsumerLag` says the same.
const consumerLagFromTheAckFloorContract = 20261129032744

func init() {
	registerEntry(contractEntry{id: consumerLagFromTheAckFloorContract, slug: "consumer-lag-from-the-ack-floor"})
}
