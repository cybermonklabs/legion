package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/serverwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestEachWorkloadRefusalAtTheListener(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		err        error
		status     int
		code       string
		retryAfter string
	}{
		{"a token that does not verify", ciphertoken.ErrWorkloadToken, http.StatusUnauthorized, listenerwire.CodeBrokerTokenNotActive, ""},
		{"an account no entry lists", ciphertoken.ErrWorkloadAccount, http.StatusUnauthorized, "", ""},
		{"no session named", ciphertoken.ErrWorkloadSession, http.StatusUnauthorized, "", ""},
		{"no assignment", ciphertoken.ErrAssignmentMissing, http.StatusUnauthorized, "", ""},
		{"another assignment", ciphertoken.ErrAssignmentMismatch, http.StatusUnauthorized, "", ""},
		{"a move not yet in force", &serverwait.Waited{Err: fmt.Errorf("moved: %w", ciphertoken.ErrAssignmentFencing), Wait: 12 * time.Second},
			http.StatusServiceUnavailable, listenerwire.CodeAssignmentFencing, "12"},
		{"a record that cannot be read", ciphertoken.ErrAssignmentsUnread, http.StatusServiceUnavailable, listenerwire.CodeAssignmentsUnavailable, "1"},
		{"an issuer whose keys cannot be read", ciphertoken.ErrWorkloadIssuerDown, http.StatusServiceUnavailable, listenerwire.CodeIdentityUnchecked, "1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			recorder := httptest.NewRecorder()
			refuseBrokerToken(recorder, logging.New("test"), httptest.NewRequest(http.MethodGet, "/v1/agents", nil), nil, nil, row.err)
			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(recorder.Body.Bytes(), &body)
			if recorder.Code != row.status || body.Code != row.code || recorder.Header().Get("Retry-After") != row.retryAfter {
				t.Fatalf("refused %d %s with Retry-After %q, want %d %q with Retry-After %q", recorder.Code, recorder.Body.String(),
					recorder.Header().Get("Retry-After"), row.status, row.code, row.retryAfter)
			}
		})
	}
}
