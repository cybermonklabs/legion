package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestOfferedCommentKeyMoveCanBeRetried(t *testing.T) {
	t.Parallel()
	server := new(Server)
	r := httptest.NewRequest(http.MethodPost, "/api/v2/issues/CORE-1/notice-comments", nil)
	for _, code := range []string{pgerrcode.SerializationFailure, pgerrcode.CheckViolation} {
		w := httptest.NewRecorder()
		cause := &pgconn.PgError{Code: code, ConstraintName: "dispatch_offered_project_key"}
		server.WriteHandlerError(w, r, fmt.Errorf("record the comment's blocks: %w", cause))
		if code == pgerrcode.SerializationFailure {
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "WRITE_CONFLICT") {
				t.Errorf("project move did not return a retryable conflict: %d %v %q", w.Code, w.Header(), w.Body.String())
			}
		} else if w.Header().Get("Retry-After") != "" || strings.Contains(w.Body.String(), "WRITE_CONFLICT") {
			t.Errorf("wrong offered key asked the caller to retry: %d %v %q", w.Code, w.Header(), w.Body.String())
		}
	}
}
