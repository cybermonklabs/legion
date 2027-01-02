package envoybus

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// SessionSendMsgID is the publication id of item, a send of Dispatch's to session, under whichever subject and
// topic it goes. The listener's send route gives the same send the same id, so a send that one of the two ways
// may have stored is stored once when the other repeats it.
func SessionSendMsgID(item listenerwire.Envelope, session string) string {
	return bus.KeyedMsgID(item, contracts.LegacyAgentSubject(session))
}
