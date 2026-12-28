package main

import (
	"net/http"
	"strings"
	"testing"
)

func TestTheListenerTimesEachLookForTheRecordsOfACommit(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	listener := startListenerProcess(t, promptListenerBinary(t), client.Conn.ConnectedUrl(), "ci-held-lookup", ciLaneListenerEnv()...)
	listener.waitHealthy(t)
	requireDelivered(t, listener, "check_run", "delivery-ci-held-lookup", []byte(`{"action":"completed","check_run":{"id":424243,"name":"build","status":"completed","conclusion":"success",`+
		`"started_at":"2026-12-20T02:58:00Z","completed_at":"2026-12-20T03:00:00Z","head_sha":"`+strings.Repeat("d", 40)+`",`+
		`"check_suite":{"id":4243},"app":{"id":15368},"pull_requests":[]},"repository":{"name":"widgets","owner":{"login":"acme"}}}`))
	status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
	if status != http.StatusOK || !strings.Contains(body, `envoy_ci_held_lookup_seconds_count{result="`) {
		t.Fatalf("/metrics answered %d without the look the delivery made:\n%s", status, body)
	}
}
