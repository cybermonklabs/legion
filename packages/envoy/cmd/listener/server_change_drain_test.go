//go:build serverchange

package main

import natsgo "github.com/nats-io/nats.go"

// consumerDrained reports whether info, one reading of the stand-in's session consumer after the
// senders stopped (serverChangeSoak.awaitConsumerDrained), shows the consumer drained: nothing
// pending and nothing awaiting an ack, in a state the server holds for it.
//
// Two answers show the delivered and ack-floor sequences as 0. A member of the consumer's group
// that holds its assignment but has no replication node for it yet answers with the consumer's
// configuration and default state, every sequence and every count 0 (nats-server v2.15.1,
// server/jetstream_api.go, jsConsumerInfoRequest, lines 5686-5702). A preferred member of a new
// group that has had no leader answers from its own store (lines 5719-5721), and the store of a
// consumer of more than one copy holds no state until a leader proposes one (server/consumer.go,
// selectStartingSeqNo). Both come just after a consumer is created, by a registration or by the
// repair of a consumer past the stream's end (RestartAtFloor), and while a restarted server
// rejoins, so such a reading can show nothing waiting while messages still wait.
//
// A real reading at the drain shows a delivered stream sequence above 0. Every session consumer
// is created at a start sequence (OptStartSeq), and its leader reports the sequence before that
// start, or a later one, as delivered (server/consumer.go, selectStartingSeqNo and
// infoWithSnapAndReply). A consumer created at sequence 1 can report 0 only until it delivers its
// first message, and the senders stored messages on its filter before the drain, so it reports
// them as delivered or as pending. A reading whose delivered and ack-floor stream sequences are
// both 0 is the default state, then, and the wait reads again.
func consumerDrained(info *natsgo.ConsumerInfo) bool {
	defaultState := info.Delivered.Stream == 0 && info.AckFloor.Stream == 0
	return !defaultState && info.NumPending == 0 && info.NumAckPending == 0
}
