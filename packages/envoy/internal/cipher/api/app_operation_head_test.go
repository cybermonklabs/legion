package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

// TestAnAppOperationSaysWhyItsHeadWasNotUsed: the three ends of a policy head an App operation could
// not be decided at are told apart. A caller that left is answered as one that left, whatever the
// read it left says; the same read, ended by something else while the caller waits, is the
// database's; and a head this process is behind is neither.
func TestAnAppOperationSaysWhyItsHeadWasNotUsed(t *testing.T) {
	t.Parallel()
	left, leave := context.WithCancel(t.Context())
	leave()
	ended := fmt.Errorf("%w: %w", policy.ErrHeadUnread, context.Canceled)
	for _, row := range []struct {
		name string
		ctx  context.Context
		err  error
		code string
	}{
		{"the caller left during the read", left, ended, "REQUEST_ENDED"},
		{"the read was ended and the caller waits", t.Context(), ended, "DATABASE_UNAVAILABLE"},
		{"the database did not answer", t.Context(), fmt.Errorf("%w: %w", policy.ErrHeadUnread, errors.New("connection refused")), "DATABASE_UNAVAILABLE"},
		{"this process is behind the head", t.Context(), fmt.Errorf("%w: another generation", policy.ErrPolicyStale), "POLICY_STALE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequestWithContext(row.ctx, http.MethodPost, "/v1/github/app-operations", nil)
			recorder := httptest.NewRecorder()
			writeAppOperationRefusal(recorder, request, "dispatch", "getApp", "", row.err)
			var body struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("the answer %q is not a JSON error: %v", recorder.Body.String(), err)
			}
			if recorder.Code != http.StatusServiceUnavailable || body.Code != row.code {
				t.Errorf("writeAppOperationRefusal(%v) = %d %s; want 503 %s", row.err, recorder.Code, body.Code, row.code)
			}
		})
	}
}
