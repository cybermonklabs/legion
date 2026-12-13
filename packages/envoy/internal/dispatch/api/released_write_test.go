package api

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A write released by the document service reaches writeHandlerError as
// docs.ErrServiceUnavailable and returns 503 DOC_SERVICE_UNAVAILABLE. Its transaction rolls
// back, leaving no version or room change.
//
// The route test injects that release through a docs.API wrapper after the real ApplyOps call,
// checking the HTTP answer and rollback. It also counts ApplyOps calls: the edit route sends
// its entire batch as one live operation. Multi-operation races are exercised by the document
// service's read-point tests and listed in twoOperationRoutes.
func TestAReleasedWriteAnswersServiceUnavailable(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	var released *releasedWriteDocs
	handler, database := newInteractionHandler(t, func(db *store.Store) docs.API {
		// An hour's settlement delay leaves the room as the released write left it: a settlement
		// firing between the refusal and the reads below would version the room's text itself.
		documentService = docs.New(docs.Deps{Store: db, Identity: headerIdentity(db), Settle: time.Hour})
		shutDownAtEnd(t, documentService)
		released = &releasedWriteDocs{API: documentService}
		return released
	})
	issue := createInteractionIssue(t, handler, "TEST", "Released write", "before")
	before := liveDocumentText(t, documentService, issue.PrimaryArtifactID)
	versions := storedVersionCount(t, database, issue.PrimaryArtifactID)
	applied := released.applied.Load()

	released.release.Store(true)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}},
	}, "alice")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("the released write = %d, want 503: %s", response.Code, response.Body.String())
	}
	refusal := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	if refusal.Code != "DOC_SERVICE_UNAVAILABLE" {
		t.Fatalf("the released write's refusal = %#v, want DOC_SERVICE_UNAVAILABLE", refusal)
	}
	if ran := released.applied.Load() - applied; ran != 1 {
		t.Fatalf("the edits route made %d live edit operations, want the one ApplyOps of artifacts.go:1985-1987", ran)
	}
	if after := liveDocumentText(t, documentService, issue.PrimaryArtifactID); after != before {
		t.Fatalf("the room after the released write = %q, want the text it held, %q", after, before)
	}
	if after := storedVersionCount(t, database, issue.PrimaryArtifactID); after != versions {
		t.Fatalf("the document holds %d versions after the released write, want the %d it held", after, versions)
	}
}

// releasedWriteDocs is the document service with one edit released: ApplyOps runs the real write
// and then answers docs.ErrServiceUnavailable, as a write whose fork the room released answers
// it, so the route meets the refusal with the transaction open and its live write to roll back.
// It counts the calls that reached the real service, which is how many live edit operations the
// request made.
type releasedWriteDocs struct {
	docs.API
	release atomic.Bool
	applied atomic.Int64
}

func (d *releasedWriteDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	outcome, err := d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
	if err != nil {
		return docs.EditOutcome{}, err
	}
	d.applied.Add(1)
	if !d.release.Load() {
		return outcome, nil
	}
	return docs.EditOutcome{}, fmt.Errorf("the write's fork no longer stands for the room: %w", docs.ErrServiceUnavailable)
}

// liveDocumentText is the text the room holds now, read through the service the route wrote
// through, so a rollback that never reached the room reads as the text the room had.
func liveDocumentText(t *testing.T, documentService *docs.Service, artifactID string) string {
	t.Helper()
	text, err := documentService.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the live document: %v", err)
	}
	return text
}

// storedVersionCount is how many versions of the document the database holds: a write rolled back
// committed none, so the count stands where it stood.
func storedVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the document's versions: %v", err)
	}
	return count
}
