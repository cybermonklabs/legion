package api_test

import (
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestASessionHeldRefusalNamesTheHoldersKindAndLogsTheHolder(t *testing.T) {
	ts := newTestServer(t)
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	session := "role-" + t.Name()
	hers, herKey := ts.mintLauncherCredential(t, testApprover, "example-host-devbox")
	status, body := ts.launcher(t, herKey, hers, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": "box-" + t.Name(), "thumbprint": thumbprintOf(t, newSigningKey(t)),
		"session_id": session,
	})
	if status != http.StatusCreated {
		t.Fatalf("the first principal's POST /v1/enrollments = %d, want 201: %s", status, body)
	}

	theirs, theirKey := ts.mintLauncherCredential(t, "mallory@example.com", "example-host-devbox-m")
	status, body = ts.launcher(t, theirKey, theirs, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": "box-m-" + t.Name(), "thumbprint": thumbprintOf(t, newSigningKey(t)),
		"session_id": session,
	})
	if status != http.StatusForbidden {
		t.Fatalf("the second principal's POST /v1/enrollments = %d, want 403: %s", status, body)
	}
	refusal := decode[wireError](t, body)
	if refusal.Code != "SESSION_HELD" || !strings.Contains(refusal.Error, "held by another person") {
		t.Fatalf("the refusal = %s %q, want SESSION_HELD saying the name is held by another person", refusal.Code, refusal.Error)
	}

	var lines []map[string]string
	for _, r := range capture.Records() {
		if r.Message != answer.RefusalMessage {
			continue
		}
		attrs := map[string]string{}
		r.Attrs(func(a slog.Attr) bool { attrs[a.Key] = a.Value.String(); return true })
		if attrs["code"] == "SESSION_HELD" && attrs["session"] == session {
			lines = append(lines, attrs)
		}
	}
	if len(lines) != 1 || lines[0]["holder"] != "person:"+testApprover {
		t.Fatalf("the SESSION_HELD refusal lines naming %s = %v, want one naming holder %q for the operator", session, lines, "person:"+testApprover)
	}
}
