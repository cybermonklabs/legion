package main

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/listener/callerstest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
)

func TestATrustedProxysForwardedAddressIsTheRecordedCaller(t *testing.T) {
	t.Parallel()
	const line = "203.0.113.200, 203.0.113.9, " + callerstest.BalancerAddress
	rig := newBrokerRig(t)
	const token = "access-token-of-a-session-behind-the-proxy"
	rig.broker.Says(token, callerstest.SessionAnswer("ses_behind_the_proxy", "person@example.com", rig.caller.JKT()))
	handler := callers.Admit(callers.Auth{Brokers: listenerBrokerTokens(t, rig.broker), TrustedProxies: []netip.Prefix{callerstest.ProxyRange},
		Logger: logging.NewWithWriter("test-machine", rig.logs)}, rig.routes)
	const body = `{"topic":"notifications.team.forwarded","source_session":"ses_another","message":"a publish as another session"}`
	for _, row := range []struct {
		what, peer, token, want, line, field string
		status                               int
	}{
		{"a broker token behind a trusted proxy", "10.129.0.7:40001", token, "203.0.113.9", "listener publish", "peer", http.StatusForbidden},
		{"no credential behind a trusted proxy", "10.129.0.7:40002", "", "203.0.113.9", "listener: request through a trusted proxy without a broker token", "caller", http.StatusUnauthorized},
		{"a broker token from a peer outside the ranges", "192.0.2.10:40003", token, "192.0.2.10:40003", "listener publish", "peer", http.StatusForbidden},
	} {
		t.Run(row.what, func(t *testing.T) {
			request := v1Request(http.MethodPost, "/v1/messages/publish", body)
			request.Host = "127.0.0.1:9020"
			if row.token != "" {
				request = callerstest.BrokerRequest(t, rig.caller, http.MethodPost, "/v1/messages/publish", row.token, body)
			}
			request.RemoteAddr = row.peer
			request.Header.Set("X-Forwarded-For", line)
			before := rig.logs.Len()
			answer := answeredByTheGiveUp(t, handler, request)
			if answer.Code != row.status {
				t.Fatalf("status %d, want %d: %s", answer.Code, row.status, answer.Body.String())
			}
			if lines := parttest.Lines(rig.logs.String()[before:], row.line, map[string]any{row.field: row.want}); len(lines) != 1 {
				t.Fatalf("the request logged %s, want one %q line whose %s is %s", rig.logs.String()[before:], row.line, row.field, row.want)
			}
		})
	}
}
