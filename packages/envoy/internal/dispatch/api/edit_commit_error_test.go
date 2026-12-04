package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An error out of a write's COMMIT is nobody's refusal: it reaches none of writeHandlerError's
// refusal arms, as a driver error out of a COMMIT reaches none, so the route answers it a server
// error - 500 or above, never a 4xx - and commits nothing.
//
// The commit is failed through the seam the pool has for it: the request's context carries a
// store.WithBeforeCommit step (store/pool.go:1164-1171), which trackedTx.Commit runs inside the
// transaction just before the COMMIT and whose error rolls that transaction back and comes back
// out of Commit (store/pool.go:1192-1201). The step fails the one transaction that holds the
// edit's own version, so every other transaction of the request - the people the identity layer
// records, a read of its own - commits as it would.
//
// It is a parity test, run in both trees: the premise it holds is the base's.
func TestACommitErrorAnswersAServerError(t *testing.T) {
	t.Parallel()
	// An hour's settlement delay keeps the document closer away from the version count below: a
	// settlement firing after the refusal would write a version of its own.
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "TEST", "Commit error", "before")
	versions := storedVersionCount(t, database, issue.PrimaryArtifactID)

	failed := errors.New("the edit's commit failed")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	}, "alice")
	request = request.WithContext(store.WithBeforeCommit(request.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// The step runs inside the transaction, after its queued writes, so the version the edit
		// wrote is already there to be seen: the edit's own transaction is the one holding more
		// versions of the document than the request found.
		var held int
		if err := tx.QueryRow(ctx, `
			select count(*) from artifact_versions where artifact_id = $1
		`, issue.PrimaryArtifactID).Scan(&held); err != nil {
			return err
		}
		if held <= versions {
			return nil
		}
		return failed
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code < http.StatusInternalServerError {
		t.Fatalf("an edit whose commit failed = %d, want a status of 500 or above: %s", response.Code, response.Body.String())
	}
	if after := storedVersionCount(t, database, issue.PrimaryArtifactID); after != versions {
		t.Fatalf("the document holds %d versions after the failed commit, want the %d it held", after, versions)
	}
}
