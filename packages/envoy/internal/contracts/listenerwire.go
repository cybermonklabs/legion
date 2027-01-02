package contracts

import "github.com/sjawhar/envoy/listenerwire"

type ExpectsReply = listenerwire.ExpectsReply

const (
	ExpectsReplyUnset    = listenerwire.ExpectsReplyUnset
	ExpectsReplyNone     = listenerwire.ExpectsReplyNone
	ExpectsReplyOptional = listenerwire.ExpectsReplyOptional
	ExpectsReplyRequired = listenerwire.ExpectsReplyRequired
)

const (
	ControllerDeliveryDeliberate = "deliberate"
	ControllerDeliveryRoutine    = "routine"
	ControllerDeliverySearch     = "search"
	ControllerDeliveryArchitect  = "architect"
)

// IsDispatchDeliveryClass reports whether a Dispatch intent or direct send can select this class.
func IsDispatchDeliveryClass(value string) bool {
	switch value {
	case ControllerDeliveryDeliberate, ControllerDeliveryRoutine, ControllerDeliverySearch:
		return true
	default:
		return false
	}
}
