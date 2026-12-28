package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requireTreeSnapshotViewerReads(t *testing.T, census *routeViewerCensus, attempts int) {
	t.Helper()
	ordinary, snapshots := census.resolutions()
	if ordinary != attempts || len(snapshots) == 0 {
		t.Fatalf("tree resolved %d ordinary viewers across %d content snapshots, want %d, one for each attempt, and a content snapshot", ordinary, len(snapshots), attempts)
	}
	for index, reads := range snapshots {
		if reads != 1 {
			t.Errorf("tree snapshot %d of %d resolved its viewer %d times, want once at its boundary", index+1, len(snapshots), reads)
		}
	}
}

func requireTreeRootMissing(t *testing.T, got, missing *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := refusalOf(t, got); got.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("unreadable tree root: %d %s, want 404 ISSUE_NOT_FOUND", got.Code, got.Body.String())
	}
	if got.Code != missing.Code || got.Body.String() != missing.Body.String() {
		t.Errorf("unreadable tree root answered %d %s; missing root answered %d %s", got.Code, got.Body.String(), missing.Code, missing.Body.String())
	}
	for _, name := range []string{"Content-Type", "Cache-Control", "ETag", "Last-Modified", "Location", "Retry-After", "WWW-Authenticate", "Vary"} {
		if !slices.Equal(got.Header().Values(name), missing.Header().Values(name)) {
			t.Errorf("unreadable tree root header %s = %q, missing root = %q", name, got.Header().Values(name), missing.Header().Values(name))
		}
	}
}

func TestIssueTreeContentSnapshotsRequireReadableRoots(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: multitracer.New(hook, routeViewerTracer{})})
	seedSnapshotReader(t, rig.database)
	root := rig.issue(t, privateTestProject, "Root requiring current access", nil)
	child := rig.issue(t, privateTestProject, "Child of the protected root", map[string]any{"parent": root})
	grandchild := rig.issue(t, privateTestProject, "Grandchild of the protected root", map[string]any{"parent": child})
	comment := createThreadComment(t, rig.handler, root, map[string]any{"body": "Root comment"}, brokerTestPerson)
	reply := createThreadComment(t, rig.handler, root, map[string]any{"body": "Comment reply", "reply_to": comment.ID}, brokerTestPerson)
	marker := createThreadComment(t, rig.handler, root, map[string]any{"body": "Comment window boundary"}, brokerTestPerson)
	message := decodeBody[model.Message](t, asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/issues/"+root+"/messages", map[string]any{"body": "Conversation parent"}, brokerTestPerson))
	messageReply := decodeBody[model.Message](t, asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/issues/"+root+"/messages", map[string]any{"body": "Conversation reply", "in_reply_to": message.ID}, brokerTestPerson))
	ask := decodeBody[model.Ask](t, asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/issues/"+root+"/asks", map[string]any{"question": "Which branch is readable?"}, brokerTestPerson))
	askComment := createThreadComment(t, rig.handler, root, map[string]any{"body": "Ask discussion", "ask_id": ask.ID}, brokerTestPerson)
	plan := createIssueDocument(t, rig.handler, root, "plan.md", ":::plan_task{#root-task}\nRead only a currently authorized root.\n:::\n")
	planTask := qmArtifactRefKey(t, rig.database, plan.ID) + "#root-task"
	padding := make([]string, 51)
	for index := range padding {
		padding[index] = fmt.Sprintf("00000000-0000-4000-8000-%012d", index)
	}
	seedExec(t, rig.database, "root comments spanning two tree pages", `
		insert into comments (id, issue_key, author, body, created_at)
		select id, $1, '{"kind":"user","id":"alice"}', 'Paged root comment ' || n, $3::timestamptz + n * interval '1 second'
		from unnest($2::uuid[]) with ordinality as seq(id, n)`, root, padding, marker.CreatedAt)
	awaitBackgroundWrites(t, rig.served)

	read := func(login, key string, query url.Values) (*httptest.ResponseRecorder, *routeViewerCensus) {
		t.Helper()
		census := &routeViewerCensus{}
		request := newDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+key+"/tree?"+query.Encode(), nil, login)
		request = request.WithContext(context.WithValue(request.Context(), routeViewerCensusKey{}, census))
		return rig.serve(request), census
	}
	first, _ := read(snapshotReader, root, nil)
	requireTaken(t, "reader's first tree page", first, http.StatusOK)
	readerCursor := decodeBody[branchPageTestAnswer](t, first).Cursor
	if readerCursor == nil {
		t.Fatal("the root comments did not produce a reader continuation")
	}

	for _, test := range []struct {
		name  string
		query url.Values
		want  string
	}{
		{name: "first page", want: root},
		{name: "explicit root", query: url.Values{"branch": {root}}, want: comment.ID},
		{name: "comment branch", query: url.Values{"branch": {comment.ID}}, want: reply.ID},
		{name: "ask branch", query: url.Values{"branch": {ask.ID}}, want: askComment.ID},
		{name: "conversation branch", query: url.Values{"branch": {message.ID}}, want: messageReply.ID},
		{name: "older comments", query: url.Values{"comments_before": {marker.CreatedAt.UTC().Format(threadActivityTime) + "," + marker.ID}}, want: comment.ID},
		{name: "plan", query: url.Values{"view": {"plan"}}, want: planTask},
		{name: "child issues", query: url.Values{"kind": {"issue"}}, want: child},
		{name: "child branch", query: url.Values{"kind": {"issue"}, "branch": {child}}, want: grandchild},
		{name: "cursor", query: url.Values{"branch": {root}, "cursor": {*readerCursor}}, want: padding[50]},
	} {
		t.Run(test.name, func(t *testing.T) {
			seedExec(t, rig.database, "restore the reader's public root before the gate", `update projects set visibility='public' where key=$1`, privateTestProject)
			visible, census := read(snapshotReader, root, test.query)
			requireTaken(t, "authorized reader's tree", visible, http.StatusOK)
			requireTreeSnapshotViewerReads(t, census, 1)
			if nodes := decodeBody[branchPageTestAnswer](t, visible).Nodes; !slices.ContainsFunc(nodes, func(node branchPageTestNode) bool { return node.ID == test.want }) {
				t.Fatalf("authorized tree omitted %s: %s", test.want, visible.Body.String())
			}
			hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
			hook.ran.Store(false)
			hook.armed.Store(true)
			revoked, census := read(snapshotReader, root, test.query)
			if !hook.ran.Load() {
				t.Fatal("the reader did not lose its root between the ordinary viewer read and the content snapshot")
			}
			requireTreeSnapshotViewerReads(t, census, 2)
			missing, _ := read(snapshotReader, missingIssue, test.query)
			requireTreeRootMissing(t, revoked, missing)
			hidden, _ := read(snapshotReader, root, test.query)
			requireTreeRootMissing(t, hidden, missing)
			ownerQuery := test.query
			if test.query.Get("cursor") != "" {
				first, _ := read(brokerTestPerson, root, nil)
				requireTaken(t, "owner's current first tree page", first, http.StatusOK)
				cursor := decodeBody[branchPageTestAnswer](t, first).Cursor
				if cursor == nil {
					t.Fatal("the owner lost the root's continuation")
				}
				ownerQuery = url.Values{"branch": {root}, "cursor": {*cursor}}
			}
			control, census := read(brokerTestPerson, root, ownerQuery)
			requireTaken(t, "owner's tree after revocation", control, http.StatusOK)
			requireTreeSnapshotViewerReads(t, census, 1)
			if nodes := decodeBody[branchPageTestAnswer](t, control).Nodes; !slices.ContainsFunc(nodes, func(node branchPageTestNode) bool { return node.ID == test.want }) {
				t.Fatalf("owner's tree omitted %s: %s", test.want, control.Body.String())
			}
		})
	}
}

func TestTheTreeOfAMissingIssueAnswersEachFormInItsOwnWords(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	hidden := rig.issue(t, privateTestProject, "An issue with work below it", nil)
	child := rig.issue(t, privateTestProject, "Its child", map[string]any{"parent": hidden})
	rig.issue(t, privateTestProject, "Its grandchild", map[string]any{"parent": child})
	visible := rig.issue(t, brokerTestProject, "An issue that stays public", nil)
	comment := createThreadComment(t, rig.handler, hidden, map[string]any{"body": "A comment"}, brokerTestPerson)
	awaitBackgroundWrites(t, rig.served)
	read := func(key string, query url.Values) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(newDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+key+"/tree?"+query.Encode(), nil, snapshotReader))
	}
	children := read(hidden, url.Values{"kind": {"issue"}})
	requireTaken(t, "the children of the hidden issue while it is public", children, http.StatusOK)
	nodes := decodeBody[branchPageTestAnswer](t, children).Nodes
	if len(nodes) != 1 || nodes[0].ChildrenCursor == nil {
		t.Fatalf("the child has no cursor of its own children: %s", children.Body)
	}
	cursor := *nodes[0].ChildrenCursor
	forms := []struct {
		name   string
		query  url.Values
		status int
		code   string
		view   string
	}{
		{name: "the plain form", status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "a branch", query: url.Values{"branch": {comment.ID}}, status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "its child issues", query: url.Values{"kind": {"issue"}}, status: http.StatusNotFound, code: "NOT_FOUND"},
		{name: "the root as its branch", query: url.Values{"branch": {missingIssue}}, status: http.StatusOK},
		{name: "older comments", query: url.Values{"comments_before": {comment.CreatedAt.UTC().Format(threadActivityTime) + "," + comment.ID}}, status: http.StatusOK},
		{name: "the plan", query: url.Values{"view": {"plan"}}, status: http.StatusOK, view: "plan"},
		{name: "child issues by the cursor of another issue", query: url.Values{"kind": {"issue"}, "branch": {child}, "cursor": {cursor}}, status: http.StatusBadRequest, code: "INVALID_QUERY"},
	}
	for _, form := range forms {
		answer := read(missingIssue, form.query)
		if form.status == http.StatusOK {
			want, err := json.Marshal(displaymodel.IssueTreeRead{Issue: missingIssue, View: form.view, Nodes: []displaymodel.IssueTreeNode{},
				DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}})
			if err != nil {
				t.Fatal(err)
			}
			if answer.Code != form.status || strings.TrimSpace(answer.Body.String()) != string(want) {
				t.Errorf("%s of a missing issue: %d %s, want 200 %s", form.name, answer.Code, answer.Body, want)
			}
			continue
		}
		if code, _ := refusalOf(t, answer); answer.Code != form.status || code != form.code {
			t.Errorf("%s of a missing issue: %d %s, want %d %s", form.name, answer.Code, answer.Body, form.status, form.code)
		}
	}
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	for _, form := range forms {
		if form.query.Get("cursor") == "" {
			requireTreeRootMissing(t, read(hidden, form.query), read(missingIssue, form.query))
			continue
		}
		answer := read(visible, form.query)
		if code, _ := refusalOf(t, answer); answer.Code != form.status || code != form.code || strings.Contains(answer.Body.String(), privateTestProject) {
			t.Errorf("a visible issue by the cursor of a hidden one: %d %s, want %d %s without its key", answer.Code, answer.Body, form.status, form.code)
		}
	}
}

func TestIssueTreeChildHelperRequiresReadableRootWithoutSightGate(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{tracer: routeViewerTracer{}})
	seedSnapshotReader(t, rig.database)
	root := rig.issue(t, privateTestProject, "Root hidden before a direct helper read", nil)
	child := rig.issue(t, brokerTestProject, "Readable child of a hidden root", map[string]any{"parent": root})
	grandchild := rig.issue(t, brokerTestProject, "Readable grandchild of a hidden root", map[string]any{"parent": child})
	awaitBackgroundWrites(t, rig.served)
	who := model.BrowserActor(snapshotReader)
	census := &routeViewerCensus{}
	ctx := context.WithValue(t.Context(), routeViewerCensusKey{}, census)
	ctx = withRequestViewer(rig.served.requestContext(ctx), who)
	if viewer, err := rig.served.requestViewer(ctx); err != nil || !slices.Contains(viewer.Sees, privateTestProject) {
		t.Fatalf("ordinary viewer did not read the root: %+v, %v", viewer, err)
	}
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	query := issueTreeQuery{Kind: "issue", Branch: child}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v2/issues/"+root+"/tree?kind=issue&branch="+child, nil)
	answer, err := rig.served.issueChildBranch(request, who, root, query)
	if refusalCodeOf(err) != "ISSUE_NOT_FOUND" || len(answer.Nodes) != 0 {
		t.Fatalf("direct child helper answered %+v, %v; want ISSUE_NOT_FOUND before walking the readable branch %s and grandchild %s", answer, err, child, grandchild)
	}
	requireTreeSnapshotViewerReads(t, census, 1)
}

func TestIssueTreeCursorStillRefusesChangedSnapshotViewer(t *testing.T) {
	t.Parallel()
	hook := &afterTheViewerRead{}
	rig := newPrivateProjectRig(t, testServerOptions{tracer: multitracer.New(hook, routeViewerTracer{})})
	seedSnapshotReader(t, rig.database)
	root := rig.issue(t, brokerTestProject, "Root remains readable after another project's revoke", nil)
	child := rig.issue(t, brokerTestProject, "Child with its own continuation", map[string]any{"parent": root})
	rig.issue(t, brokerTestProject, "Grandchild on the child's branch", map[string]any{"parent": child})
	seedExec(t, rig.database, "comments requiring a continuation", `
		insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}', 'Cursor comment ' || n, statement_timestamp() + n * interval '1 second'
		from generate_series(1, 51) n`, root)
	awaitBackgroundWrites(t, rig.served)
	path := "/api/v2/issues/" + root + "/tree"
	first := rig.serve(newDispatchRequest(t, http.MethodGet, path, nil, snapshotReader))
	requireTaken(t, "first tree page", first, http.StatusOK)
	cursor := decodeBody[branchPageTestAnswer](t, first).Cursor
	firstChildren := rig.serve(newDispatchRequest(t, http.MethodGet, path+"?kind=issue", nil, snapshotReader))
	requireTaken(t, "first child-issue page", firstChildren, http.StatusOK)
	var childCursor *string
	for _, node := range decodeBody[branchPageTestAnswer](t, firstChildren).Nodes {
		if node.ID == child {
			childCursor = node.ChildrenCursor
		}
	}
	if cursor == nil || childCursor == nil {
		t.Fatal("the fixture did not produce tree and child-issue continuations")
	}
	for _, test := range []struct {
		name  string
		query url.Values
	}{
		{name: "tree", query: url.Values{"branch": {root}, "cursor": {*cursor}}},
		{name: "child issues", query: url.Values{"kind": {"issue"}, "branch": {child}, "cursor": {*childCursor}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			seedExec(t, rig.database, "restore the unrelated project before the gate", `update projects set visibility='public' where key=$1`, privateTestProject)
			hook.act = func() { takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject) }
			hook.ran.Store(false)
			hook.armed.Store(true)
			census := &routeViewerCensus{}
			request := newDispatchRequest(t, http.MethodGet, path+"?"+test.query.Encode(), nil, snapshotReader)
			request = request.WithContext(context.WithValue(request.Context(), routeViewerCensusKey{}, census))
			answer := rig.serve(request)
			if code, _ := refusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "INVALID_QUERY" || !hook.ran.Load() {
				t.Fatalf("cursor after the snapshot viewer changed: %d %s; revocation ran=%t, want INVALID_QUERY", answer.Code, answer.Body.String(), hook.ran.Load())
			}
			requireTreeSnapshotViewerReads(t, census, 2)
			control := rig.serve(newDispatchRequest(t, http.MethodGet, path, nil, snapshotReader))
			requireTaken(t, "readable root's fresh first page", control, http.StatusOK)
			if len(decodeBody[branchPageTestAnswer](t, control).Nodes) == 0 {
				t.Fatal("the root became unreadable instead of refusing only the stale-viewer cursor")
			}
		})
	}
}
