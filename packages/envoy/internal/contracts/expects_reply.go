package contracts

import "github.com/sjawhar/envoy/envelope"

// ExpectsReply is the envelope's expects_reply field, whose vocabulary the envelope package
// decides (envelope/expects_reply.go), named here with its values as the envelope is (generated.go).
type ExpectsReply = envelope.ExpectsReply

// The values of ExpectsReply.
const (
	ExpectsReplyUnset    = envelope.ExpectsReplyUnset
	ExpectsReplyNone     = envelope.ExpectsReplyNone
	ExpectsReplyOptional = envelope.ExpectsReplyOptional
	ExpectsReplyRequired = envelope.ExpectsReplyRequired
)
