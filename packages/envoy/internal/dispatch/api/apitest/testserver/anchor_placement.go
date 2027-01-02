//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type AnchorRig struct {
	Handler   http.Handler
	Database  *store.Store
	Documents *docs.Service
	Key       string
	Spec      string
	Markers   int
	Served    *api.ServerForTest
}

func NewAnchorRig(t *testing.T, options TestServerOptions, markdown string) *AnchorRig {
	t.Helper()
	return NewAnchorServer(t, options).Rig(t, markdown)
}

func NewPeerAnchorRig(t *testing.T, markdown string) *AnchorRig {
	t.Helper()
	return NewPeerAnchorServer(t).Rig(t, markdown)
}

const anchorProject = "ANCH"

type AnchorServer struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	served    *api.ServerForTest
}

func NewAnchorServer(t *testing.T, options TestServerOptions) *AnchorServer {
	t.Helper()
	handler, database, deps, served := NewRegisteredTestServer(t, options)
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is %T, want *docs.Service", deps.Docs)
	}
	apitest.CreateTestProject(t, handler, anchorProject)
	return &AnchorServer{handler: handler, database: database, documents: documents, served: served}
}

func NewPeerAnchorServer(t *testing.T) *AnchorServer {
	t.Helper()
	return NewAnchorServer(t, TestServerOptions{Settle: time.Hour, DocumentSocket: true})
}

func (s *AnchorServer) Rig(t *testing.T, markdown string) *AnchorRig {
	t.Helper()
	issue := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, s.handler,
		map[string]any{"project": anchorProject, "title": "Block index", "spec": markdown, "force": true}))
	return &AnchorRig{
		Handler: s.handler, Database: s.database, Documents: s.documents, Served: s.served,
		Key: issue.Key, Spec: issue.PrimaryArtifactID,
	}
}

func (r *AnchorRig) World() *AsOfThreadWorld {
	return &AsOfThreadWorld{Handler: r.Handler, Served: r.Served}
}

func (r *AnchorRig) Comment(t *testing.T, body, quote string, occurrence *int) model.Comment {
	t.Helper()
	anchor := map[string]any{"artifact": "spec", "quote": quote}
	if occurrence != nil {
		anchor["occurrence"] = *occurrence
	}
	created := apitest.CreateThreadComment(t, r.Handler, r.Key, map[string]any{"body": body, "anchor": anchor}, "alice")
	if created.Anchor == nil || created.Anchor.BlockID == nil || *created.Anchor.BlockID == "" {
		t.Fatalf("the create of the comment on %q pinned no block: %+v", quote, created.Anchor)
	}
	return created
}

func (r *AnchorRig) Suggestion(t *testing.T, quote, replaceWith string, occurrence *int) model.Comment {
	t.Helper()
	anchor := map[string]any{"artifact": "spec", "quote": quote}
	if occurrence != nil {
		anchor["occurrence"] = *occurrence
	}
	created := apitest.SessionRequest(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Key+"/comments", map[string]any{
		"body": "Suggested.", "anchor": anchor, "actor": apitest.SessionActor(),
		"suggestion": map[string]string{"replace_with": replaceWith},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the suggestion on %q: status=%d body=%s", quote, created.Code, created.Body.String())
	}
	return apitest.DecodeBody[model.Comment](t, created)
}

func (r *AnchorRig) Ask(t *testing.T, question, quote string) model.Ask {
	t.Helper()
	created := apitest.DispatchRequest(t, r.Handler, http.MethodPost, "/api/v1/issues/"+r.Key+"/asks", map[string]any{
		"question": question, "anchor": map[string]any{"artifact": "spec", "quote": quote},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask on %q: status=%d body=%s", quote, created.Code, created.Body.String())
	}
	created2 := apitest.DecodeBody[model.Ask](t, created)
	if created2.Anchor == nil || created2.Anchor.BlockID == nil || *created2.Anchor.BlockID == "" {
		t.Fatalf("the create of the ask on %q pinned no block: %+v", quote, created2.Anchor)
	}
	return created2
}

func (r *AnchorRig) Post(t *testing.T, what, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodPost, target, body, "alice")
	if response.Code != http.StatusOK && response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
	return response
}

func (r *AnchorRig) Edit(t *testing.T, what string, ops ...map[string]any) {
	t.Helper()
	r.EditFrom(t, what, nil, ops...)
}

// EditFrom is Edit with the precondition that the caller read.
func (r *AnchorRig) EditFrom(t *testing.T, what string, precondition map[string]string, ops ...map[string]any) {
	t.Helper()
	body := map[string]any{"ops": ops}
	if precondition != nil {
		body["precondition"] = precondition
	}
	response := apitest.EditDocument(t, r.Handler, r.Spec, body)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

func (r *AnchorRig) Upload(t *testing.T, markdown string) {
	t.Helper()
	apitest.UploadDocument(t, r.Handler, apitest.IssueOwner(r.Key), "spec.md", markdown)
}

func (r *AnchorRig) ReadComment(t *testing.T, id string) model.Comment {
	t.Helper()
	return ReadThreadComment(t, r.Handler, id)
}

func (r *AnchorRig) ReadAsk(t *testing.T, id string) model.Ask {
	t.Helper()
	response := apitest.DispatchRequest(t, r.Handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, response).Ask
}

func (r *AnchorRig) RequireComment(t *testing.T, when, id string, want apitest.Placement) {
	t.Helper()
	read := r.ReadComment(t, id)
	apitest.RequirePlacement(t, when, read.Anchor, read.AnchorPosition, want)
}

func (r *AnchorRig) RequireAsk(t *testing.T, when, id string, want apitest.Placement) {
	t.Helper()
	read := r.ReadAsk(t, id)
	apitest.RequirePlacement(t, when, read.Anchor, read.AnchorPosition, want)
}

func (r *AnchorRig) Blocks(t *testing.T) apitest.VersionBlocksAnswer {
	t.Helper()
	return apitest.ReadVersionBlocks(t, r.Handler, "/api/v2/artifacts/"+r.Spec+"?include=text,blocks")
}

func (r *AnchorRig) BlockID(t *testing.T, text string) string {
	t.Helper()
	return r.FirstBlockID(t, text, 1)
}

func (r *AnchorRig) FirstBlockID(t *testing.T, text string, count int) string {
	t.Helper()
	answer := r.Blocks(t)
	var found []model.ArtifactBlock
	for _, block := range *answer.Blocks {
		if strings.HasPrefix(answer.Markdown[block.From:block.To], text) {
			found = append(found, block)
		}
	}
	if len(found) != count {
		t.Fatalf("%d blocks of %+v open with %q (markdown %q), want %d", len(found), *answer.Blocks, text, answer.Markdown, count)
	}
	return found[0].ID
}

func (r *AnchorRig) Markdown(t *testing.T) string {
	t.Helper()
	return r.Blocks(t).Markdown
}

func (r *AnchorRig) Versions(t *testing.T) int {
	t.Helper()
	var count int
	if err := r.Database.Pool.QueryRow(context.Background(),
		`select count(*) from artifact_versions where artifact_id = $1`, r.Spec).Scan(&count); err != nil {
		t.Fatalf("count the document's versions: %v", err)
	}
	return count
}

func (r *AnchorRig) ClearedBlockID(t *testing.T, table, id string) string {
	t.Helper()
	var cleared *string
	if err := r.Database.Pool.QueryRow(context.Background(),
		`select anchor->>'cleared_block_id' from `+table+` where id = $1`, id).Scan(&cleared); err != nil {
		t.Fatalf("read the cleared block id of %s %s: %v", table, id, err)
	}
	if cleared == nil {
		return ""
	}
	return *cleared
}

func (r *AnchorRig) RequireCleared(t *testing.T, when, table, id, want string) {
	t.Helper()
	if cleared := r.ClearedBlockID(t, table, id); cleared != want {
		t.Errorf("%s: the %s row records cleared_block_id %q, want %q", when, table, cleared, want)
	}
}

func (r *AnchorRig) EventAnchorBlock(t *testing.T, kind, id string) (string, bool) {
	t.Helper()
	var block *string
	if err := r.Database.Pool.QueryRow(context.Background(), `
		select payload->'anchor'->>'block_id' from events
		where type = $1 and payload->>'id' = $2 order by id desc limit 1
	`, kind, id).Scan(&block); err != nil {
		t.Fatalf("read the anchor of the newest %s event of %s: %v", kind, id, err)
	}
	if block == nil {
		return "", false
	}
	return *block, true
}

func (r *AnchorRig) ClearEvents(t *testing.T, id string) []string {
	t.Helper()
	rows, err := r.Database.Pool.Query(context.Background(), `
		select payload->>'cleared_block_id' from events
		where payload->>'id' = $1 and payload ? 'cleared_block_id' order by id
	`, id)
	if err != nil {
		t.Fatalf("read the clear events of %s: %v", id, err)
	}
	defer rows.Close()
	var cleared []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan a clear event of %s: %v", id, err)
		}
		cleared = append(cleared, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the clear events of %s: %v", id, err)
	}
	return cleared
}

func (r *AnchorRig) Settle(t *testing.T) {
	t.Helper()
	r.Markers++
	apitest.SettleDocument(t, r.Handler, r.Spec, r.Key, fmt.Sprintf("marker-%d", r.Markers))
}

func (r *AnchorRig) Peer(t *testing.T) *apitest.SyncedPeer {
	t.Helper()
	peer := apitest.ConnectBrowserPeer(t, r.Documents, r.Spec)
	testcleanup.Add(t, peer.Close)
	return peer
}

func (r *AnchorRig) SettlePeerUpdates(t *testing.T) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond,
		"the document to owe a settlement for the peer's updates (its pending settlement rows)", func() (int, bool) {
			var pending int
			if err := r.Database.Pool.QueryRow(context.Background(),
				`select count(*) from doc_settlements_pending where artifact_id = $1`, r.Spec).Scan(&pending); err != nil {
				t.Fatalf("count the document's pending settlements: %v", err)
			}
			return pending, pending > 0
		})
	r.SettleNow(t)
}

func (r *AnchorRig) SettleNow(t *testing.T) {
	t.Helper()
	r.Documents.SettleNow(r.Spec)
	AwaitSettled(t, r.Database, r.Spec)
}

func (r *AnchorRig) RequireOrphanStaysPut(t *testing.T, id string, stood apitest.Placement) {
	t.Helper()
	if !stood.Orphaned {
		t.Fatalf("requireOrphanStaysPut takes an orphaned row, not %s", apitest.DescribePlacement(stood))
	}
	r.Markers++
	elsewhere := fmt.Sprintf("Elsewhere %d.", r.Markers)
	r.Edit(t, "write an unmarked copy of the orphan's quote into another block's place",
		map[string]any{"op": "insert", "markdown": stood.Quote, "after": "end"},
		map[string]any{"op": "insert", "markdown": elsewhere, "after": "end"})
	r.RequireComment(t, "after an unmarked copy of its quote was written elsewhere", id, stood)
	r.Edit(t, "replace text elsewhere in the document",
		map[string]any{"op": "replace", "find": elsewhere, "with": "Rewritten " + elsewhere})
	r.RequireComment(t, "after a replace elsewhere in the document", id, stood)
}

func (r *AnchorRig) MarkAcrossTwoParagraphs(t *testing.T) (model.Comment, string, *apitest.SyncedPeer) {
	t.Helper()
	comment := r.Comment(t, "On beta gamma.", "beta gamma", nil)
	held := *comment.Anchor.BlockID
	peer := r.Peer(t)
	peer.Edit(t, func(tree *pmdoc.Node) error { return apitest.SplitPeerBlock(tree, "gamma", "later-half") })
	peer.Barrier(t)
	r.SettlePeerUpdates(t)
	r.RequireComment(t, "after a peer's split left the mark across two paragraphs", comment.ID,
		apitest.Placement{Quote: "beta gamma", Block: new(held), AnchorBlock: held})
	return comment, held, peer
}

func (r *AnchorRig) RequireClearedWithItsBlock(t *testing.T, id, held, quote string) {
	t.Helper()
	r.EditFrom(t, "delete the block the orphan names", apitest.UploadBase(t, r.Handler, r.Spec), map[string]any{"op": "delete", "block": held})
	r.RequireComment(t, "after the block the orphan names was deleted", id, apitest.Placement{Quote: quote, Orphaned: true})
	r.RequireCleared(t, "after the block the orphan names was deleted", "comments", id, held)
	if cleared := r.ClearEvents(t, id); len(cleared) == 0 || cleared[len(cleared)-1] != held {
		t.Errorf("after the block the orphan names was deleted: the row's events record the clears %v, want the last of them to name %q", cleared, held)
	}
}
