package main

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func readingKeyTaken(request *http.Request) *http.Request {
	request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
	return request
}

func (rig *senderLimitRig) publishFromReading(t *testing.T, sender, topic string, fields map[string]any) limitedAnswer {
	t.Helper()
	body := map[string]any{"topic": topic, "source_session": sender, "message": countedMessage}
	return serveLimited(t, rig.mux, rig.harness.logs.String, readingKeyTaken(postJSON("/v1/messages/publish", messageJSON(t, body, fields))))
}
