package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A registration the listener answers during a NATS reconnect fails by name. The leader read
// for principal admission fails at once, before any consumer call, and the server never comes
// back, so the row runs on the listener build the package's other process tests share
// (cmdtest.Build) with the production route budget.
// TestReconnectRouteBudgetsFitTheClientAttempt checks that budget against the client's attempt.
func TestARegistrationThroughANATSReconnectFailsByName(t *testing.T) {
	t.Parallel()
	const (
		machineID = "reconnect-registration"
		sessionID = "ses_reconnect_registration"
	)
	binary := cmdtest.Build(t, "envoy-listener")
	server, uri := testnats.Start(t)
	listener := startListenerProcess(t, binary, uri, machineID)
	listener.waitHealthy(t)
	postReconnectRoute(t, listener, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))
	stopReconnectServer(t, server, listener)

	from := listener.Output.Len()
	answer := callReconnectRoute(t, listener, "/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-2"))
	t.Logf("the registration during the outage answered %s", answer)
	if answer.err != nil || answer.status != http.StatusServiceUnavailable ||
		!strings.Contains(answer.body, "read the known-session record of "+sessionID) ||
		!strings.Contains(answer.body, reconnectingReason) {
		t.Fatalf("the registration during the outage answered %s, want 503 naming the principal admission read and %q", answer, reconnectingReason)
	}
	line := waitChildRecord(t, listener, from, "listener refused a registration whose principal it could not record first", "session_id", sessionID)
	if !strings.Contains(line, reconnectingReason) {
		t.Fatalf("the child's registration log = %s, want it to name %q", line, reconnectingReason)
	}
	t.Log(line)
	if strings.Contains(listener.Output.String(), reconnectBufferRefusal) {
		t.Errorf("the listener logged %q during the outage, want the reconnect named instead", reconnectBufferRefusal)
	}
}

func TestRegistrationCompletionObservationFromTheListenerProcess(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	_, uri := testnats.Start(t)
	listener := startListenerProcess(t, binary, uri, "registration-completion")
	listener.waitHealthy(t)
	start := listener.Output.Len()
	for i := range 2 {
		from := listener.Output.Len()
		postReconnectRoute(t, listener, "/v1/interests/subscribe", consumerRegistration("ses_process_completion", "epoch-1"))
		line := waitChildRecord(t, listener, from, "listener registration accepted", "outcome", "accepted")
		t.Log(line)
		requireRegistrationCompletions(t, listener.Output.String()[start:], i+1)
	}
	answer := callReconnectRoute(t, listener, "/v1/interests/subscribe", `{"session_id":"ses_process_refused","port":1234}`)
	if answer.err != nil || answer.status != http.StatusBadRequest {
		t.Fatalf("registration naming a port answered %s; want 400", answer)
	}
	listener.Terminate(t)
	listener.WaitExit(t, "stopping the listener after registration observations")
	requireRegistrationCompletions(t, listener.Output.String()[start:], 2)
}
