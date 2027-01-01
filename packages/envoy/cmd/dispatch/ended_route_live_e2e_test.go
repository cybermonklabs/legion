//go:build e2e && testhooks

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEndedRouteLive(t *testing.T) {
	head := openAPILiveBinary(t, liveHeadBinEnv)
	dispatchSlots.reserve(t, 1)
	rig := newE2ERig(t)
	settings := rig.settings(rig.atCanonical)
	settings["DISPATCH_SIGNING_KEY"] = e2eRandom(t)
	client := openAPILiveClient(t, "127.0.0.1")
	server := unreadableStart(t, rig, dispatchOptions{Binary: head}, storetest.Open(t).Pool.Config().ConnString(), settings, false)
	signIn := server.signIn(t, e2eCanonicalHost)
	const route = "/api/v2/me/capability-checks"
	for _, credential := range openAPILiveCredentials(t, rig, server, client, signIn.cookie) {
		reply := liveSend(t, client, server.process, credential, http.MethodPost, route, "", `{"action":"dispatch_comment","arguments":{}}`)
		t.Logf("== ended %s: %d %s", credential.name, reply.status, reply.body)
		if reply.status != http.StatusGone || !strings.Contains(string(reply.body), "API_ROUTE_ENDED") {
			t.Errorf("%s: %d %s, want 410 API_ROUTE_ENDED", credential.name, reply.status, reply.body)
		}
	}
}
