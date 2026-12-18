package claudebridge

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestRetiredTurnOutcomeDoesNotLogARefusal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		warn   bool
	}{
		{"retired", 409, `{"code":"CLAIM_RETIRED","error":"the claim is retired"}`, false},
		{"live wrong credential", 403, `{"error":"Invalid boot token"}`, true},
		{"wrong status", 403, `{"code":"CLAIM_RETIRED","error":"the claim is retired"}`, true},
		{"wrong code", 409, `{"code":"OTHER","error":"the claim is retired"}`, true},
		{"missing sentence", 409, `{"code":"CLAIM_RETIRED"}`, true},
		{"empty sentence", 409, `{"code":"CLAIM_RETIRED","error":""}`, true},
		{"malformed", 409, `{`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			var lines bytes.Buffer
			r := &turnReports{ctx: t.Context(), url: server.URL, client: server.Client(), clock: wallClock{}, log: log.New(&lines, "", 0)}
			r.post(claim.TurnOutcomeRequest{BootToken: "boot-token", Generation: 1, Sequence: 1, Outcome: claim.TurnClean}, "")
			warned := strings.Contains(lines.String(), "the daemon refused the outcome of turn")
			if warned != tc.warn {
				t.Fatalf("warning = %t, want %t; log %q", warned, tc.warn, lines.String())
			}
		})
	}
}
