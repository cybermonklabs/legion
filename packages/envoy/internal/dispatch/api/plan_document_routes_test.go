package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPlanDocumentPublishAndSuggestionUsePlanCustody(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const original = "An ordinary plan paragraph."
	plan := uploadIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", original)
	notes := uploadIssueDocument(t, rig.handler, rig.issue.Key, "notes.md", original)
	suggest := func(slug string) string {
		response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue.Key+"/comments", map[string]any{
			"body": "Use the revised phrase.", "anchor": map[string]any{"artifact": slug, "quote": original},
			"suggestion": map[string]any{"replace_with": "The suggested paragraph."},
		}, "alice")
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, wantStatus(t, "propose a suggestion", response, http.StatusCreated)).ID
	}
	planSuggestion, notesSuggestion := suggest(plan.Slug), suggest(notes.Slug)
	activateTaskTeam(t, rig)
	architect := rig.worker(t, "session-architect")
	write := func(method, path string, actor tourCaller, body any) *http.Request {
		return rig.request(t, apiRoute{routeRow: routeRow{Method: method, Pattern: path}}, tourRequest{As: actor, Body: body}, "")
	}
	versions := "/api/v2/artifacts/" + plan.ID + "/versions"
	wantStatus(t, "a person cannot publish the held plan",
		rig.serve(write(http.MethodPost, versions, tourPerson("alice"), map[string]string{"summary": "Publish the plan"})), http.StatusForbidden)
	wantStatus(t, "the plan holder publishes a named version",
		rig.serve(write(http.MethodPost, versions, architect, map[string]string{"summary": "Publish the plan"})), http.StatusCreated)
	accept := "/api/v2/comments/" + planSuggestion + "/state"
	state := map[string]string{"state": "accepted"}
	wantStatus(t, "a person cannot apply an anchored replacement to the held plan",
		rig.serve(write(http.MethodPut, accept, tourPerson("alice"), state)), http.StatusForbidden)
	wantStatus(t, "the same person can apply an anchored replacement to unrelated notes",
		rig.serve(write(http.MethodPost, "/api/v1/comments/"+notesSuggestion+"/accept", tourPerson("alice"), nil)), http.StatusOK)
	wantStatus(t, "the plan holder can apply the same pending suggestion",
		rig.serve(write(http.MethodPut, accept, architect, state)), http.StatusOK)
	const changed = "The plan holder uploaded revised text."
	upload := "/api/v1/issues/" + rig.issue.Key + "/artifacts"
	wantStatus(t, "a person cannot replace the official plan by uploading it",
		issueDocumentUpload(t, rig.handler, rig.issue.Key, "plan.md", changed), http.StatusForbidden)
	wantStatus(t, "the plan holder can replace the official plan by uploading it",
		rig.serve(write(http.MethodPost, upload, architect, tourUpload{
			Fields:   map[string]string{"name": "plan.md", "precondition": encodeUploadBase(t, uploadBaseNamed(t, rig.handler, upload, "plan.md"))},
			Filename: "plan.md", ContentType: "text/markdown", Content: []byte(changed),
		})), http.StatusCreated)
	if stored := storedDocumentText(t, rig.database, plan.ID); !strings.Contains(stored, changed) {
		t.Fatalf("the holder's uploaded plan is absent from storage: %q", stored)
	}
	wantStatus(t, "a person cannot rebuild the held plan with supplied text",
		rig.serve(write(http.MethodPost, "/api/v2/artifacts/"+plan.ID+"/rebuilds", tourPerson("alice"), map[string]string{"markdown": "Replacement plan."})), http.StatusForbidden)
	rebuild := rig.serve(write(http.MethodPost, "/api/v2/artifacts/"+plan.ID+"/rebuilds", architect, map[string]string{"markdown": "Replacement plan."}))
	wantStatus(t, "the named architect credential lacks the rebuild route's person scope", rebuild, http.StatusForbidden)
	if code := decodeBody[errorBody](t, rebuild).Code; code != "OAUTH_SCOPE_REQUIRED" {
		t.Fatalf("the architect's rebuild returned %q, want OAUTH_SCOPE_REQUIRED", code)
	}
}

func TestPlanDocumentSocketRechecksCustodyBeforeStoring(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	plan := uploadIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", "The standing plan.")
	notes := uploadIssueDocument(t, rig.handler, rig.issue.Key, "notes.md", "Separate notes.")
	sockets := &servedSockets{finished: make(map[string]chan struct{})}
	mux := http.NewServeMux()
	documentSocketPath.Handle(mux, sockets.serve(rig.served.documentSocketHandler(routedDocuments(t, rig.served)).ServeHTTP))
	server := httptest.NewServer(mux)
	testcleanup.Add(t, server.Close)
	open := func(t *testing.T, room string) *syncedPeer {
		t.Helper()
		peer := &syncedPeer{
			wsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + room, sockets: sockets,
			headers: http.Header{"X-Dispatch-User": {"alice"}}, artifactID: room, doc: crdt.New(),
		}
		peer.connect(t)
		testcleanup.Add(t, peer.close)
		return peer
	}
	before := open(t, plan.ID)
	requireEditStored(t, rig.database, before, plan.ID, "Allowed before plan custody.")
	activateTaskTeam(t, rig)

	t.Run("new connections are read-only", func(t *testing.T) {
		after := open(t, plan.ID)
		if scope := tokenMessageScope(t, after); scope != "readonly" {
			t.Fatalf("the newly admitted browser was told %q, want readonly", scope)
		}
		requireEditDropped(t, rig.database, after, plan.ID, "Refused from a newly admitted socket.")
	})

	const refused = "Refused from a socket that predated custody."
	before.appendParagraph(t, refused)
	testwait.UntilPolling(t, 20*time.Millisecond, "the post-take append to be refused or persisted", func() (string, bool) {
		select {
		case <-before.connection().Ended:
			return "the old socket closed", true
		default:
			stored := storedDocumentText(t, rig.database, plan.ID)
			return stored, strings.Contains(stored, refused)
		}
	})
	if stored := storedDocumentText(t, rig.database, plan.ID); strings.Contains(stored, refused) {
		t.Fatalf("the pre-custody browser connection persisted %q: %q", refused, stored)
	}
	if code := before.connection().CloseFrame(); code != 4412 {
		t.Fatalf("the old browser socket closed with code %d, want the append access refusal 4412", code)
	}
	requireEditStored(t, rig.database, open(t, notes.ID), notes.ID, "The browser can still edit separate notes.")
}

func TestPlanDocumentInsertionSuggestionRequiresPlanCustody(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const text = "Text to reject directly.\n\nText to remove by deleting its suggestion."
	plan := uploadIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", text)
	notes := uploadIssueDocument(t, rig.handler, rig.issue.Key, "notes.md", text)
	documents := routedDocuments(t, rig.served)
	comment := func(artifactID, slug, mark, inserted string) string {
		t.Helper()
		writeBrowserMark(t, rig.database, documents, artifactID, docs.MarkSpec{
			Kind: docs.MarkSuggestion, ID: mark, Attrs: browserSuggestionAttrs(mark, "user:alice", "insert"),
		}, inserted)
		return createThreadComment(t, rig.handler, rig.issue.Key, map[string]any{
			"body": "Add these words.", "anchor": map[string]string{"artifact": slug, "mark_id": mark},
			"suggestion": map[string]string{"replace_with": inserted},
		}, "alice").ID
	}
	type suggestionRoute struct {
		method, suffix, mark, inserted string
		plan, notes                    string
	}
	routes := []suggestionRoute{
		{method: http.MethodPost, suffix: "/reject", mark: "reject-insertion", inserted: "Text to reject directly."},
		{method: http.MethodDelete, mark: "delete-insertion", inserted: "Text to remove by deleting its suggestion."},
	}
	for i := range routes {
		route := &routes[i]
		route.plan = comment(plan.ID, plan.Slug, route.mark, route.inserted)
		route.notes = comment(notes.ID, notes.Slug, route.mark, route.inserted)
	}
	activateTaskTeam(t, rig)
	for _, route := range routes {
		t.Run(route.method, func(t *testing.T) {
			result := dispatchRequest(t, rig.handler, route.method, "/api/v1/comments/"+route.plan+route.suffix, nil, "alice")
			if result.Code != http.StatusForbidden {
				t.Errorf("the plan insertion route returned %d, want 403: %s", result.Code, result.Body.String())
			}
			control := dispatchRequest(t, rig.handler, route.method, "/api/v1/comments/"+route.notes+route.suffix, nil, "alice")
			wantStatus(t, "the same route can remove a pending insertion from separate notes", control, http.StatusOK)
			if stored := storedDocumentText(t, rig.database, plan.ID); !strings.Contains(stored, route.inserted) {
				t.Errorf("the route removed the plan's inserted words: %q", stored)
			}
			if stored := storedDocumentText(t, rig.database, notes.ID); strings.Contains(stored, route.inserted) {
				t.Errorf("the positive control did not remove the notes' inserted words: %q", stored)
			}
		})
	}
}
