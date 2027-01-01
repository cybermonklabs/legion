//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var earlierBuildRemovalStatements = []string{
	`delete from artifact_versions where artifact_id = $1`,
	`delete from doc_updates where artifact_id = $1`,
	`delete from doc_snapshots where artifact_id = $1`,
	`delete from doc_checkpoints where artifact_id = $1`,
	`delete from document_search where artifact_id = $1`,
	`delete from doc_compaction_owed where artifact_id = $1`,
	`delete from search_term_queue where artifact_id = $1`,
	`delete from user_threads where artifact_id = $1`,
	`delete from refs where from_kind = 'artifact' and from_id = $1::text`,
	`with grammar as (delete from refs_grammar_owed where id = $1::uuid)
	 delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`,
	`delete from reference_excerpt_backoff where artifact_id = $1`,
	`delete from artifacts where id = $1`,
}

func DeleteArtifactRows(ctx context.Context, tx pgx.Tx, artifact model.Artifact) error {
	for _, statement := range earlierBuildRemovalStatements {
		if _, err := tx.Exec(ctx, statement, artifact.ID); err != nil {
			return fmt.Errorf("remove document %s as an earlier build does: %s: %w", artifact.ID, statement, err)
		}
	}
	return nil
}

func WaitForLockWait(t *testing.T, database *store.Store, like string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a session to wait on a lock at %q (the sessions waiting there)", like), func() (int, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the call answered %d before any session waited on a lock at %q, so this test proves nothing: %s", response.Code, like, response.Body.String())
		default:
		}
		waiting, err := storetest.CountLockWaits(context.Background(), database, like)
		if err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, waiting > 0
	})
}
