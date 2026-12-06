package contracts

// StoredAck is the stream's acknowledgement of a stored publish (internal/bus: Client's
// PublishStoredAck and PublishAckWithin): the stream sequence of the copy the stream holds under
// the publish's message id, whether an earlier publish stored that copy, and whether the
// acknowledgement answers a resend. A duplicate's Sequence is that earlier copy's, which
// nats-server names in its answer, so a caller can read the copy the stream already holds (the bus
// client's NextStoredMessage at that sequence).
//
// Resent is a publish sent a second time after the connection closed under the first (the bus's
// sendStored). The first may have reached the stream before the close, so a Duplicate that comes
// with Resent may name the copy this very call stored: a caller that charges nothing for a repeat
// of an earlier message (cmd/listener's sender limit, and its keep of a role message) reads such a
// verdict as the call's own copy rather than as a repeat. cmd/listener's publishPastInProcess sets
// it for the same reason on the answer to a publish it made again after the stream refused, as
// still in process, a send of the same call that nothing had answered (bus.ErrUnacknowledged).
//
// It is a value of the bus's answer and holds no handle, so Dispatch's publisher interface
// (internal/dispatch/api's AgentPublisher) names it from here.
type StoredAck struct {
	Sequence  uint64
	Duplicate bool
	Resent    bool
}
