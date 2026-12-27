package catchup

import "github.com/sjawhar/envoy/listenerwire/native"

func laneSession(subject string) (string, bool) {
	if _, sid, ok := native.ParseNoticeSubject(subject); ok {
		return sid, true
	}
	if sid, ok := native.ParseBrokerWakeSubject(subject); ok {
		return sid, true
	}
	if _, sid, ok := native.ParseDispatchAgentSubject(subject); ok {
		return sid, true
	}
	_, _, _, sid, ok := native.ParseMergeStateSubject(subject)
	return sid, ok
}
