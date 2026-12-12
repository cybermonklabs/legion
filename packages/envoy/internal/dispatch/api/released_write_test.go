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

// A write the document service releases - one whose fork no longer stands for the room it was
// taken from - reaches the route as docs.ErrServiceUnavailable, and the route answers it 503
// DOC_SERVICE_UNAVAILABLE (handler_errors.go:44-46, :176-182) with nothing committed: no version,
// and the room left holding the text it held.
//
// Which route can meet that release is the question the route inventory answers, and at this base
// the answer is none. The routes that open two live operations on one document in one transaction
// are:
//
//   - comment creation, whose anchor marks the quote (anchors.go:53, MarkQuote) and whose
//     projection follows it (comment_create.go:1055, and :1108 for the root of a reply);
//   - a suggestion's accept and reject (comment_actions.go:550-552), whose projection follows
//     them too (comment_actions.go:635).
//
// In each the later operation is ProjectMark, a margin operation: it writes the marks map and no
// document text (docs/marks.go:527 through docs/mutation.go:537's applyMargin), so no guard over
// the blocks a write touched can release it. The edits route runs one ApplyOps for a whole
// request (artifacts.go:1985-1987), so no request of it makes two live operations either, which
// this test holds by counting the calls its own wrapper saw.
//
// So the race itself stays in the document service's read-point tests, and this test drives the
// edits route with its write released by a wrapper of docs.API - the shape live_write_test.go's
// postApplyFailureDocs has, answering after the real ApplyOps ran - and holds the answer and the
// rollback. It passes in both trees: the answer it holds is the one the base gives.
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
