package catchup

import (
	"strings"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// laneSession is the session whose own mail subject is, and whether subject is one session's mail
// at all. A subject under Dispatch's per-session prefix that is not well formed is the mail of no
// session, the empty one: a project alone would open it to every session that sees the project.
func laneSession(subject string) (string, bool) {
	if _, sid, ok := native.ParseNoticeSubject(subject); ok {
		return sid, true
	}
	if sid, ok := native.ParseBrokerWakeSubject(subject); ok {
		return sid, true
	}
	if strings.HasPrefix(subject, native.DispatchAgentPrefix) {
		_, sid, _ := native.ParseDispatchAgentSubject(subject)
		return sid, true
	}
	_, _, _, sid, ok := native.ParseMergeStateSubject(subject)
	return sid, ok
}
