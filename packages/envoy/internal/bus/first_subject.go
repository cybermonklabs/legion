package bus

import (
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// HandedOverMark follows that name in the message id of each message that a listener stores again on the name
// of the session that replaced its reader. The listener leaves the origin header out where the message is too large
// with it, so the mark alone tells such a message from a new one.
const HandedOverMark = ":handover:"

// RoleCopyHeader marks a role's message on a name of an agent's own that also lies in the role's mailbox.
const RoleCopyHeader = "Envoy-Role-Copy"

// RoleCopyPlaceHeader is the number at which the message stood in the role's mailbox when it was stored here.
const RoleCopyPlaceHeader = "Envoy-Role-Copy-Place"

// FirstSubject returns the subject that a stored message first came on, and whether it is known. It is the
// origin header's where KeepOf takes that header, and otherwise the message's own subject. It is unknown for a
// message that a listener handed over without a usable origin header, and first is then empty.
func FirstSubject(subject string, header nats.Header) (first string, known bool) {
	if !OriginHeaderTrusted(subject) {
		return subject, true
	}
	if !ConcreteSubject(header.Get(native.HeaderOriginSubject)) && strings.HasPrefix(header.Get(nats.MsgIdHdr), subject+HandedOverMark) {
		return "", false
	}
	return KeepOf(subject, header).Origin, true
}
