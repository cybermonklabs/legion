package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func TestStatusChangeCommentsKeepForeignIssueDetailsPrivate(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"include_children", "unlink_children"} {
		t.Run(option, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{})
			parent := rig.issue(t, brokerTestProject, "Public parent", nil)
			local := rig.issue(t, brokerTestProject, "Child in the same project", map[string]any{"parent": parent})
			foreign := rig.issue(t, privateTestProject, "Child in another project", map[string]any{"parent": parent})
			requireTaken(t, "start the local child",
				rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+local, map[string]any{"status": "in_progress"}), http.StatusOK)
			requireTaken(t, "close the parent",
				rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
					map[string]any{"status": "done", option: true}), http.StatusOK)
			rig.makePrivate(t)
			requireTaken(t, "read the private child without access",
				rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+foreign, nil), http.StatusNotFound)
			localLine := local + " moved from `in_progress` to `done`"
			kind, wantTo := "child.status", any("done")
			if option == "unlink_children" {
				localLine = local + " removed from " + parent
				kind, wantTo = "child.removed", nil
			}
			authorized := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+parent+"/events", nil)
			requireTaken(t, "read activity with access to the child", authorized, http.StatusOK)
			sawForeignMove := false
			for _, event := range decodeBody[[]model.Event](t, authorized) {
				fields, _ := event.Payload.(map[string]any)
				if event.Type == kind && fields["child_key"] == foreign && fields["to"] == wantTo {
					sawForeignMove = true
				}
			}
			if !sawForeignMove {
				t.Fatalf("authorized reader did not receive %s for the private child: %s", kind, authorized.Body)
			}
			for _, path := range []string{
				"/api/v1/issues/" + parent + "/comments",
				"/api/v1/issues/" + parent + "/events",
				"/api/v2/issues/" + parent + "/events",
			} {
				response := rig.send(t, scopedToken, http.MethodGet, path, nil)
				requireTaken(t, "read the parent's activity", response, http.StatusOK)
				body := response.Body.String()
				if !strings.Contains(body, "Dispatch changed the issues below") || !strings.Contains(body, localLine) {
					t.Errorf("%s did not show the summary and the local child's change: %s", path, body)
				}
				if strings.Contains(body, foreign) || strings.Contains(body, "moved from `triage` to `done`") {
					t.Errorf("%s disclosed the foreign child's key or status: %s", path, body)
				}
			}
		})
	}
}

func TestStatusChangeChildCommentDoesNotNameItsPrivateParent(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "Parent in a separate project", nil)
	child := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	requireTaken(t, "close the parent with its child",
		rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change",
			map[string]any{"status": "done", "include_children": true}), http.StatusOK)
	rig.makePrivate(t)
	requireTaken(t, "read the private parent without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+parent, nil), http.StatusNotFound)
	response := rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child+"/comments", nil)
	requireTaken(t, "read the public child's comments", response, http.StatusOK)
	body := response.Body.String()
	if !strings.Contains(body, "Dispatch moved this issue from `triage` to `done`") || strings.Contains(body, parent) {
		t.Errorf("the child's comment must show its own change but not name the private parent: %s", body)
	}
}

func TestStoredStatusChangeCommentsConcealPrivateChildDetails(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Parent of an earlier status change", nil)
	child := rig.issue(t, privateTestProject, "Private child", map[string]any{"parent": parent})
	local := rig.issue(t, brokerTestProject, "Public child", map[string]any{"parent": parent})
	const foreignStatus = "moved from `triage` to `done`"
	const localStatus = "moved from `in_progress` to `done`"
	body := fmt.Sprintf("Dispatch changed the issues below, because alice's status change of %s passed `include_children`. %s\n\n- %s %s (`include_children`)\n- %s %s (`include_children`)",
		parent, statusChangeRuleSentence, child, foreignStatus, local, localStatus)
	id := storeLegacyStatusComment(t, rig, parent, body)
	list := "/api/v1/issues/" + parent + "/comments"
	validators := make(map[string]string, 2)
	for _, path := range []string{list, "/api/v2/issues/" + parent + "/comments"} {
		previous := rig.send(t, scopedToken, http.MethodGet, path, nil)
		requireTaken(t, "read public comment list", previous, http.StatusOK)
		if !strings.Contains(previous.Body.String(), child) || previous.Header().Get("ETag") == "" {
			t.Fatalf("%s: the comment was not readable with a validator before the project closed: %s", path, previous.Body)
		}
		validators[path] = previous.Header().Get("ETag")
	}
	rig.makePrivate(t)
	requireTaken(t, "read the child without access",
		rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues/"+child, nil), http.StatusNotFound)
	bodyPath := "/api/v2/comments/" + id + "/body"
	blockResponse := rig.asPerson(t, http.MethodGet, bodyPath, nil)
	requireTaken(t, "read the indexed comment", blockResponse, http.StatusOK)
	indexed := decodeBody[commentBodyV2](t, blockResponse)
	if len(indexed.Blocks) != 2 {
		t.Fatalf("expected the summary and its list as separate blocks: %s", blockResponse.Body)
	}
	block := "dispatch://" + parent + "/comment/" + id + "#b-" + indexed.Blocks[1].ID
	for _, read := range []struct{ name, path string }{
		{"the issue's comments on v1", list},
		{"the issue's comments on v2", "/api/v2/issues/" + parent + "/comments"},
		{"the comment itself on v1", "/api/v1/comments/" + id},
		{"the comment's blocks on v1", "/api/v1/comments/" + id + "/blocks"},
		{"the comment with its blocks on v2", "/api/v2/comments/" + id + "?include=blocks"},
		{"the comment's body on v2", bodyPath},
		{"references to the comment's block", "/api/v1/references?to=" + url.QueryEscape(block)},
		{"references to the comment's block at v1", "/api/v1/references?to=" + url.QueryEscape(block+"@v1")},
		{"the issue's events on v1", "/api/v1/issues/" + parent + "/events"},
		{"the issue's events on v2", "/api/v2/issues/" + parent + "/events"},
	} {
		t.Run(read.name, func(t *testing.T) {
			inside := rig.asPerson(t, http.MethodGet, read.path, nil)
			requireTaken(t, "authorized read of "+read.path, inside, http.StatusOK)
			for _, value := range []string{child, foreignStatus, local + " " + localStatus} {
				if !strings.Contains(inside.Body.String(), value) {
					t.Fatalf("authorized read of %s lacks %q: %s", read.path, value, inside.Body)
				}
			}
			outside := rig.send(t, scopedToken, http.MethodGet, read.path, nil)
			requireTaken(t, "parent-only read of "+read.path, outside, http.StatusOK)
			if strings.Contains(outside.Body.String(), child) || strings.Contains(outside.Body.String(), foreignStatus) ||
				!strings.Contains(outside.Body.String(), local+" "+localStatus) {
				t.Errorf("parent-only read of %s: want the local move but not private details: %s", read.path, outside.Body)
			}
		})
	}
	t.Run("search matches only the visible text of the generated comment", func(t *testing.T) {
		search := func(query string) string {
			return "/api/v1/search?kind=comment&keywords_only=true&q=" + url.QueryEscape(query)
		}
		authorized := rig.asPerson(t, http.MethodGet, search("triage"), nil)
		requireTaken(t, "search with access to the child", authorized, http.StatusOK)
		full := decodeBody[displaymodel.SearchResponse](t, authorized)
		if full.Total != 1 || len(full.Results) != 1 || full.Results[0].ID != id ||
			!strings.Contains(full.Results[0].Snippet, "triage") {
			t.Fatalf("authorized search did not return the one generated comment matching the private term: %s", authorized.Body)
		}
		restricted := rig.send(t, scopedToken, http.MethodGet, search("triage"), nil)
		requireTaken(t, "search for the private term without access to the child", restricted, http.StatusOK)
		matches := decodeBody[displaymodel.SearchResponse](t, restricted)
		if matches.Total != 0 || matches.Reachable != 0 || len(matches.Results) != 0 {
			t.Errorf("the private term found or counted the generated comment: %s", restricted.Body)
		}
		withoutHighlight := strings.NewReplacer("<mark>", "", "</mark>", "")
		for _, query := range []string{"in_progress", "in_progress -triage"} {
			visibleSearch := rig.send(t, scopedToken, http.MethodGet, search(query), nil)
			requireTaken(t, "search the visible move without access to the child", visibleSearch, http.StatusOK)
			visible := decodeBody[displaymodel.SearchResponse](t, visibleSearch)
			if visible.Total != 1 || visible.Reachable != 1 || len(visible.Results) != 1 || visible.Results[0].ID != id {
				t.Errorf("search %q must find and count the one generated comment: %s", query, visibleSearch.Body)
				continue
			}
			snippet := withoutHighlight.Replace(visible.Results[0].Snippet)
			if !strings.Contains(snippet, "in_progress") || strings.Contains(snippet, "triage") || strings.Contains(snippet, child) {
				t.Errorf("search %q must find and count the visible move only: %s", query, visibleSearch.Body)
			}
		}
	})
	t.Run("cache validators change when access changes", func(t *testing.T) {
		for path, tag := range validators {
			request := rig.caller.presenting(t, http.MethodGet, path, scopedToken, nil)
			request.Header.Set("If-None-Match", tag)
			fresh := rig.serve(request)
			if fresh.Code != http.StatusOK || strings.Contains(fresh.Body.String(), child) {
				t.Errorf("%s: the old validator must not let the reader reuse private details: %d %s", path, fresh.Code, fresh.Body)
			}
		}
	})
	t.Run("a person's identical text stays unchanged", func(t *testing.T) {
		person := rig.asPerson(t, http.MethodPost, list, map[string]any{"body": body})
		requireTaken(t, "post the same text as a person", person, http.StatusCreated)
		personID := decodeBody[model.Comment](t, person).ID
		if personID == "" {
			t.Fatalf("human comment has no ID: %s", person.Body)
		}
		outside := rig.send(t, scopedToken, http.MethodGet, "/api/v1/comments/"+personID, nil)
		requireTaken(t, "read the person's text", outside, http.StatusOK)
		if got := decodeBody[commentRead](t, outside).Comment.Body; got != body {
			t.Errorf("the person's own text changed: %q", got)
		}
	})
}

func TestGeneratedStatusReferenceExcerptUsesVisibleSource(t *testing.T) {
	t.Parallel()
	trace := &backendStatements{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: trace})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	visible := rig.issue(t, brokerTestProject, "Visible issue named in the comment", nil)
	hidden := rig.issue(t, privateTestProject, "Private issue named in the comment", nil)
	prefix := "Dispatch reopened " + visible + " because "
	suffix := " with " + hidden
	var cuts []string
	for _, filler := range []string{"r", "s"} {
		cut := prefix + strings.Repeat(filler, 480-len(prefix)-len(suffix)) + suffix
		cuts = append(cuts, cut)
		storeLegacyStatusComment(t, rig, parent, cut+" still open.")
	}
	rig.makePrivate(t)
	path := "/api/v1/references?to=" + url.QueryEscape("dispatch://"+visible)
	authorized := rig.asPerson(t, http.MethodGet, path, nil)
	requireTaken(t, "read generated status excerpts with both projects", authorized, http.StatusOK)
	find := func(response *httptest.ResponseRecorder) []string {
		t.Helper()
		var excerpts []string
		for _, edge := range decodeBody[graphReferencesRead](t, response).Edges {
			if edge.Excerpt != nil && strings.HasPrefix(edge.Excerpt.Text, prefix) {
				excerpts = append(excerpts, edge.Excerpt.Text)
			}
		}
		return excerpts
	}
	slices.Sort(cuts)
	if got := find(authorized); !slices.Equal(slices.Sorted(slices.Values(got)), cuts) {
		t.Fatalf("authorized excerpts must end at the private issue key, got %q: %s", got, authorized.Body)
	}
	from := len(trace.statements())
	restricted := rig.send(t, scopedToken, http.MethodGet, path, nil)
	requireTaken(t, "read generated status excerpts without the named project", restricted, http.StatusOK)
	if got := find(restricted); len(got) != len(cuts) {
		t.Errorf("the restricted reader lost the visible excerpts: %s", restricted.Body)
	}
	var reads int
	readEdgesInTx := make(map[uint32]bool)
	for _, event := range trace.statements()[from:] {
		switch {
		case searchTransactionBegins(event.sql):
			readEdgesInTx[event.pid] = false
		case searchTransactionEnds(event.sql):
			delete(readEdgesInTx, event.pid)
		case strings.Contains(event.sql, refs.EdgesTag):
			if _, inTx := readEdgesInTx[event.pid]; !inTx {
				t.Errorf("the edge read on backend %d had no open transaction", event.pid)
				continue
			}
			readEdgesInTx[event.pid] = true
		case strings.Contains(event.sql, "from comment_block_texts"):
			reads++
			if !readEdgesInTx[event.pid] {
				t.Errorf("comment block text was read outside the reference list's transaction")
			}
		}
	}
	if reads != 1 {
		t.Errorf("the %d generated excerpts read full comment block text in %d statements, want one", len(cuts), reads)
	}
	if strings.Contains(restricted.Body.String(), hidden) {
		t.Errorf("restricted response contains the private issue: %s", restricted.Body)
	}
}

func storeLegacyStatusComment(t *testing.T, rig *privateProjectRig, parent, body string) string {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	_, ledger := rig.deps.Docs.Join(t.Context(), tx)
	defer ledger.Discard()
	if err := lockPatchOwners(t.Context(), tx, parent); err != nil {
		t.Fatal(err)
	}
	event, _, err := rig.served.queueIssueComment(t.Context(), tx, ledger, issueOwner(parent), parentStatusRuleActor, body)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	payload, ok := event.Payload.(model.CommentEventPayload)
	if !ok || payload.ID == "" {
		t.Fatalf("earlier comment has no stored ID: %+v", event)
	}
	return payload.ID
}

func TestCommentEventsProjectTheGeneratedSourceNotTheEventActor(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	child := rig.issue(t, privateTestProject, "Private child", map[string]any{"parent": parent})
	const privateStatus = "triage"
	const replyBody = "This reply stays visible."
	body := "Dispatch changed these issues.\n\n- " + child + " moved from `" + privateStatus + "` to `done` (`include_children`)"
	comment := storeLegacyStatusComment(t, rig, parent, body)
	rig.makePrivate(t)
	bodyResponse := rig.asPerson(t, http.MethodGet, "/api/v2/comments/"+comment+"/body", nil)
	requireTaken(t, "read the generated comment's blocks", bodyResponse, http.StatusOK)
	blocks := decodeBody[commentBodyV2](t, bodyResponse).Blocks
	if len(blocks) != 2 {
		t.Fatalf("want the generated move in its own block: %s", bodyResponse.Body)
	}
	reply := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments", map[string]any{
		"body": replyBody, "reply_to": comment, "reply_to_block": blocks[1].ID, "quote": privateStatus,
	})
	requireTaken(t, "a person quotes just the private status", reply, http.StatusCreated)
	replyID := decodeBody[model.Comment](t, reply).ID
	requireTaken(t, "a person resolves the generated comment",
		rig.asPerson(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil), http.StatusOK)
	path := "/api/v1/issues/" + parent + "/events"
	for _, authorized := range []bool{true, false} {
		var response *httptest.ResponseRecorder
		if authorized {
			response = rig.asPerson(t, http.MethodGet, path, nil)
		} else {
			response = rig.send(t, scopedToken, http.MethodGet, path, nil)
		}
		requireTaken(t, "read comment events", response, http.StatusOK)
		var resolved, quoted bool
		for _, event := range decodeBody[[]feedEvent](t, response) {
			if !strings.HasPrefix(event.Type, "comment.") {
				continue
			}
			var payload model.CommentEventPayload
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			switch {
			case payload.ID == comment && event.Type == "comment.resolved":
				resolved = true
				if strings.Contains(payload.Body, child) != authorized || strings.Contains(payload.Body, privateStatus) != authorized {
					t.Errorf("person's resolve, both-projects reader %t: %s", authorized, event.Payload)
				}
			case payload.ID == replyID && event.Type == "comment.created":
				quoted = true
				if payload.Body != replyBody || payload.ReplyBlock == nil ||
					strings.Contains(payload.ReplyBlock.Text, child) != authorized ||
					(payload.ReplyBlock.Quote != nil && *payload.ReplyBlock.Quote == privateStatus) != authorized {
					t.Errorf("person's reply, both-projects reader %t: %s", authorized, event.Payload)
				}
			}
		}
		if !resolved || !quoted {
			t.Errorf("did not exercise both the resolve and reply event, authorized %t: %s", authorized, response.Body)
		}
	}
}

func TestStoredStatusRepairCommentsConcealPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible repaired issue", nil)
	child := rig.issue(t, privateTestProject, "Private issue named in repair", nil)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	rig.makePrivate(t)
	for _, body := range []string{
		fmt.Sprintf("Dispatch's parent status rule (R24): %s, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.", child),
		fmt.Sprintf("Dispatch's parent status rule (R24): %s is done and this issue is not, so Dispatch removed the link. This issue keeps its status, its labels and the issues under it.", child),
	} {
		id := storeLegacyStatusComment(t, rig, parent, body)
		path := "/api/v1/comments/" + id
		full := rig.asPerson(t, http.MethodGet, path, nil)
		requireTaken(t, "read a repair comment with both projects", full, http.StatusOK)
		if got := decodeBody[commentRead](t, full).Comment.Body; got != body {
			t.Fatalf("authorized repair text changed: %q", got)
		}
		limited := rig.send(t, scopedToken, http.MethodGet, path, nil)
		requireTaken(t, "read a repair comment without the named project", limited, http.StatusOK)
		if got := decodeBody[commentRead](t, limited).Comment.Body; got != "Dispatch changed this issue because of an issue." {
			t.Errorf("restricted repair text: %q", got)
		}
		requireTaken(t, "a person answers the repair comment", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+parent+"/comments",
			map[string]any{"body": "Which issue is it?", "reply_to": id}), http.StatusCreated)
		requireTaken(t, "a person who may not see the issue answers it too", dispatchRequest(t, rig.handler, http.MethodPost,
			"/api/v1/issues/"+parent+"/comments", map[string]any{"body": "Which one?", "reply_to": id}, unlistedPerson), http.StatusCreated)
		sessionComment(t, rig.handler, "/api/v1/issues/"+parent+"/comments", map[string]any{"body": "The one above.", "reply_to": id})
		if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
			const session = "the-unlisted-persons-session"
			at, by := time.Now().UTC(), model.Actor{Kind: "session", ID: session}
			return graphstore.Write(t.Context(), tx, nil, []graphstore.Tuple{
				{FromKind: graphstore.KindSession, FromID: session, Kind: graphstore.TupleAliasOf, ToKind: graphstore.KindPerson,
					ToID: unlistedPerson, At: at, Who: by, SourceEvent: graphstore.NoEvent, Asserted: true},
				{FromKind: graphstore.KindComment, FromID: id, Kind: graphstore.TupleDeliveredTo, ToKind: graphstore.KindSession,
					ToID: session, At: at, Who: by, SourceEvent: graphstore.NoEvent, Asserted: true},
			})
		}); err != nil {
			t.Fatalf("deliver the repair comment to a session of %s: %v", unlistedPerson, err)
		}
		twin := id[:8] + "-0000-4000-8000-000000000001"
		seedExec(t, rig.database, "a comment whose id starts as the repair comment's does", `
			insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'A twin.')`, twin, parent)
		for _, read := range []struct {
			path string
			code int
		}{
			{"/api/v1/me/replies", http.StatusOK},
			{"/api/v2/me/threads", http.StatusOK},
			{"/api/v2/me/inbox", http.StatusOK},
			{"/api/v1/comments/" + id[:8], http.StatusConflict},
			{"/api/v1/people/" + unlistedPerson + "/nodes", http.StatusOK},
			{"/api/v2/nodes?person=" + unlistedPerson, http.StatusOK},
		} {
			inside := rig.asPerson(t, http.MethodGet, read.path, nil)
			requireTaken(t, "read "+read.path+" with both projects", inside, read.code)
			if !strings.Contains(inside.Body.String(), child) {
				t.Fatalf("%s does not name the private issue to its reader, so this case reads nothing: %s", read.path, inside.Body)
			}
			outside := dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, unlistedPerson)
			requireTaken(t, "read "+read.path+" without the named project", outside, read.code)
			if strings.Contains(outside.Body.String(), child) || !strings.Contains(outside.Body.String(), "because of an issue") {
				t.Errorf("%s: want the repair comment without the private issue: %s", read.path, outside.Body)
			}
		}
	}
}

func TestAReferenceToAStatusCommentConcealsAPrivateIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	child := rig.issue(t, privateTestProject, "Private child", map[string]any{"parent": parent})
	local := rig.issue(t, brokerTestProject, "Visible child", map[string]any{"parent": parent})
	const privateMove, visibleMove = "moved from `triage` to `done`", "moved from `in_progress` to `done`"
	comment := storeLegacyStatusComment(t, rig, parent, fmt.Sprintf(
		"Dispatch changed these issues.\n\n- %s %s\n- %s %s", child, privateMove, local, visibleMove))
	rig.makePrivate(t)
	bodyResponse := rig.asPerson(t, http.MethodGet, "/api/v2/comments/"+comment+"/body", nil)
	requireTaken(t, "read the comment's blocks", bodyResponse, http.StatusOK)
	blocks := decodeBody[commentBodyV2](t, bodyResponse).Blocks
	if len(blocks) != 2 {
		t.Fatalf("want the moves in a block of their own: %s", bodyResponse.Body)
	}
	address := "dispatch://" + parent + "/comment/" + comment
	block := address + "#b-" + blocks[1].ID
	for _, route := range []string{"/api/v1/reference-targets", "/api/v2/reference-targets"} {
		t.Run(route, func(t *testing.T) {
			path := route + "?" + url.Values{"ref": {address, block}}.Encode()
			read := func(request *http.Request) []displaymodel.ReferenceTarget {
				request.Header.Set(displayTreesHeader, "1")
				response := rig.serve(request)
				requireTaken(t, "read "+path, response, http.StatusOK)
				targets := referenceTargetMembers(t, response)
				if len(targets) != 2 || targets[0].Gone || targets[1].Gone || targets[0].NameTree == nil || targets[1].TextTree == nil {
					t.Fatalf("%s names the comment and its block without their trees: %s", path, response.Body)
				}
				return targets
			}
			for _, target := range read(newDispatchRequest(t, http.MethodGet, path, nil, brokerTestPerson)) {
				for _, words := range []string{target.Name, string(target.NameTree) + string(target.TextTree)} {
					if !strings.Contains(words, child) || !strings.Contains(words, "triage") || !strings.Contains(words, local) {
						t.Errorf("a reader who may see the child reads %s as %q, want both moves", target.Ref, words)
					}
				}
			}
			for _, target := range read(rig.caller.presenting(t, http.MethodGet, path, scopedToken, nil)) {
				for _, words := range []string{target.Name, string(target.NameTree) + string(target.TextTree)} {
					if strings.Contains(words, child) || strings.Contains(words, "triage") || !strings.Contains(words, local) {
						t.Errorf("a reader who may not see the child reads %s as %q, want the visible move alone", target.Ref, words)
					}
				}
			}
		})
	}
	seedSearchRecords(t, rig.database, seededSearchRecord{
		callerID: brokerTestPerson, kinds: []string{"comment"}, ids: []string{comment},
		filters: fmt.Sprintf(`{"projects": [%q], "project_count": 1}`, brokerTestProject),
	})
	now := time.Now().UTC()
	for _, path := range []string{
		"/api/v1/issues/" + local + "/references",
		"/api/v2/issues/" + local + "/references?relation=linked_from",
		"/api/v2/search-records?" + url.Values{
			"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)},
		}.Encode(),
	} {
		t.Run(path, func(t *testing.T) {
			inside := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "read "+path+" with the child", inside, http.StatusOK)
			if !strings.Contains(inside.Body.String(), child) {
				t.Fatalf("%s does not list the comment that names the child, so this case reads nothing: %s", path, inside.Body)
			}
			outside := rig.send(t, scopedToken, http.MethodGet, path, nil)
			requireTaken(t, "read "+path+" without the child", outside, http.StatusOK)
			if strings.Contains(outside.Body.String(), child) || strings.Contains(outside.Body.String(), "triage") ||
				!strings.Contains(outside.Body.String(), local+" moved from") {
				t.Errorf("%s: want the visible move alone for a reader who may not see the child: %s", path, outside.Body)
			}
		})
	}
}
