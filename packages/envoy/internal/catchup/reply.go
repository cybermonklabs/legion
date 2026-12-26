package catchup

import (
	"strings"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// sessionKind is the caller kind of every request a session sends, through the session account's
// import: envoy.catchup.v1.<verb>.session.<sid>.<ctx>.
const sessionKind = "session"

// callerKind is the caller kind of subject, a request subject envoy.catchup.v1.<verb>.<kind>.<caller>:
// the token after the verb, and the caller after it.
func callerKind(subject string) (kind, caller string) {
	_, rest, _ := strings.Cut(strings.TrimPrefix(subject, native.CatchupPrefix), ".")
	kind, caller, _ = strings.Cut(rest, ".")
	return kind, caller
}

// replyFamily is the reply family of the caller kind of subject, which every reply of a request on
// subject starts with, and whether the service serves that kind. The family follows the subject's
// kind, not the endpoint that took the request: the session account's import (_R_.) for the session
// kind, Dispatch's reply prefix of the subject's identity for the dispatch kind, the daemon's reply
// prefix of the subject's token for the daemon kind, and the operator's inbox for the operator kind,
// each followed by a dot. A served kind whose caller its family cannot spell has the family "", which
// no reply is in. Any other kind is not served.
func replyFamily(subject string) (family string, served bool) {
	kind, caller := callerKind(subject)
	var prefix string
	var err error
	switch kind {
	case sessionKind:
		return listenerwire.CatchupImportReplyPrefix, true
	case listenerwire.CatchupDispatchKind:
		prefix, err = listenerwire.CatchupDispatchReplyPrefix(caller)
	case listenerwire.CatchupDaemonReadKind:
		prefix, err = native.DaemonReplyPrefix(caller)
	case listenerwire.CatchupOperatorKind:
		prefix = natsgrant.OperatorInbox
	default:
		return "", false
	}
	if err != nil {
		return "", true
	}
	return prefix + ".", true
}

// outsideReplyFamily reports whether the service drops a request on subject with reply: its caller
// kind is served, and reply, an empty one included, is not in that kind's reply family.
func outsideReplyFamily(subject, reply string) bool {
	family, served := replyFamily(subject)
	return served && (family == "" || !strings.HasPrefix(reply, family))
}
