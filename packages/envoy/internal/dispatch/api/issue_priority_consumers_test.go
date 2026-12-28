package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAPublicPriorityWriteKeepsCanonicalHiddenAncestry(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	root := rig.issue(t, privateTestProject, "Hidden priority source", map[string]any{"priority": 1})
	middle := rig.issue(t, privateTestProject, "Hidden intermediary", map[string]any{"parent": root})
	child := rig.issue(t, brokerTestProject, "Visible inherited work", map[string]any{"parent": middle, "priority": 2})
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + child
		written := rig.send(t, scopedToken, http.MethodPatch, path, map[string]any{"priority": nil})
		requireTaken(t, "clear the visible child's priority", written, http.StatusOK)
		got := decodeBody[model.Issue](t, written)
		if got.ResolvedPriority == nil || *got.ResolvedPriority != 1 || got.PriorityFrom != nil || got.Parent != nil {
			t.Fatalf("write lost the inherited value or exposed hidden ancestry: %s", written.Body)
		}
		changed := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3})
		requireTaken(t, "change the hidden source after the visible write", changed, http.StatusOK)
		read := rig.send(t, scopedToken, http.MethodGet, path, nil)
		requireTaken(t, "read the visible child's changed inheritance", read, http.StatusOK)
		got = decodeBody[model.Issue](t, read)
		if got.ResolvedPriority == nil || *got.ResolvedPriority != 3 || got.PriorityFrom != nil || strings.Contains(read.Body.String(), root) || strings.Contains(read.Body.String(), middle) {
			t.Fatalf("hidden mutation lost the numeric priority or exposed its source: %s", read.Body)
		}
		var raw []byte
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select payload from events where issue_key = $1 and type = 'issue.updated'
			order by seq desc limit 1`, child).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var payload model.IssueEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Parent == nil || *payload.Parent != middle || payload.PriorityFrom == nil || *payload.PriorityFrom != root || payload.ResolvedPriority == nil || *payload.ResolvedPriority != 3 {
			t.Errorf("canonical event lost owner-derived ancestry or priority: %s", raw)
		}
		requireTaken(t, "restore the own priority", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"priority": 2}), http.StatusOK)
		requireTaken(t, "restore the hidden source", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 1}), http.StatusOK)
	}
}

func TestInheritedValuesSurviveHiddenAncestorsAndMaintainStoredRows(t *testing.T) {
	t.Parallel()
	fake := &fakeGitHubApp{
		installations: map[string]string{"legion/arch": "read"},
		repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: componentTreeFiles()}},
	}
	rig := newPrivateProjectRig(t, architectureAppOptions(t, fake))
	token := personScopedTokenAnswer(rig.caller.jkt)
	rig.broker.Says("priority-reader", token)
	root := rig.issue(t, privateTestProject, "Hidden priority source", map[string]any{"priority": 1})
	middle := rig.issue(t, privateTestProject, "Hidden intermediary", map[string]any{"parent": root})
	child := rig.issue(t, brokerTestProject, "Visible inherited work", map[string]any{"parent": middle})
	leaf := rig.issue(t, brokerTestProject, "Visible map card", map[string]any{"parent": child})
	hiddenLeaf := rig.issue(t, privateTestProject, "Hidden inheriting descendant", map[string]any{"parent": child})
	ask := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+child+"/asks", map[string]any{
		"question": "Is the inherited work ready?", "actor": map[string]any{"kind": "session", "id": "priority-author"},
	})
	requireTaken(t, "open an ask", ask, http.StatusCreated)
	thread := seedUnreadThread(t, rig.handler, "/api/v1/issues/"+child+"/comments", "Priority thread")
	nameLegionDaemon(t, rig.handler, brokerTestProject, "http://daemon.example:13370")
	now := time.Now().UTC()
	seedLegionObservation(t, rig.database, brokerTestProject, child, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	seedLegionRead(t, rig.database, brokerTestProject, now, "")
	putSource(t, rig.handler, brokerTestProject, "legion/arch", "main")
	if synced := syncSource(t, rig.handler, brokerTestProject, "legion/arch"); synced.LastError != nil {
		t.Fatalf("sync the public architecture: %s", *synced.LastError)
	}
	requireTaken(t, "attach the public work", patchComponents(t, rig.handler, child, map[string]any{"mode": "explicit", "ids": []string{"daemon"}}), http.StatusOK)
	requireTaken(t, "keep the public repository source", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"repo": "legion/arch"}), http.StatusOK)
	rig.makePrivate(t)
	for _, key := range []string{root, middle} {
		requireTaken(t, "keep the priority reader outside hidden ancestry",
			rig.send(t, "priority-reader", http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
	}
	written := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "Visible renamed inherited work"})
	requireTaken(t, "write the visible issue before the hidden mutation", written, http.StatusOK)
	cut := asof.CutAt(databaseNow(t, rig.database.Pool))
	requireTaken(t, "mutate the hidden priority", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}), http.StatusOK)
	for _, expected := range []struct {
		key         string
		repo, owner *string
	}{
		{child, new("legion/arch"), &child},
		{leaf, new("legion/arch"), &child},
		{hiddenLeaf, nil, nil},
	} {
		var priority *int
		var source, repo, owner *string
		var tooDeep bool
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select priority, priority_source, repo, repo_too_deep, component_owner
			from issue_resolved where issue_key = $1`, expected.key).Scan(&priority, &source, &repo, &tooDeep, &owner); err != nil {
			t.Fatal(err)
		}
		if priority == nil || *priority != 3 || source == nil || *source != root ||
			!stringPointersEqual(repo, expected.repo) || !stringPointersEqual(owner, expected.owner) || tooDeep {
			t.Errorf("stored row %s lost numeric/repository/component truth: priority=%v source=%v repo=%v owner=%v deep=%t",
				expected.key, priority, source, repo, owner, tooDeep)
		}
	}
	type priorityRow struct {
		Key              string  `json:"key"`
		Priority         *int    `json:"priority"`
		ResolvedPriority *int    `json:"resolved_priority"`
		PriorityFrom     *string `json:"priority_from"`
	}
	check := func(t *testing.T, own, resolved *int, source *string) {
		t.Helper()
		if own != nil || resolved == nil || *resolved != 3 || source != nil {
			t.Errorf("priority = %v resolved = %v source = %v; want no own, resolved 3, no source", own, resolved, source)
		}
	}
	read := func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.send(t, "priority-reader", http.MethodGet, target, nil)
		requireTaken(t, "read "+target, response, http.StatusOK)
		if strings.Contains(response.Body.String(), root) || strings.Contains(response.Body.String(), middle) {
			t.Errorf("answer contains a hidden ancestor: %s", response.Body)
		}
		return response
	}
	for _, target := range []string{
		"/api/v1/issues?project=" + brokerTestProject + "&priority=3",
		"/api/v1/issues?project=" + brokerTestProject + "&priority=3&limit=20",
		"/api/v2/issues?project=" + brokerTestProject + "&priority=3",
		"/api/v2/projects/" + brokerTestProject + "/issues?priority=3",
	} {
		t.Run(target, func(t *testing.T) {
			response := read(t, target)
			var rows []priorityRow
			switch {
			case strings.HasPrefix(target, "/api/v2/"):
				rows = decodeBody[struct{ Items []priorityRow }](t, response).Items
			case strings.Contains(target, "limit="):
				rows = decodeBody[struct{ Issues []priorityRow }](t, response).Issues
			default:
				rows = decodeBody[[]priorityRow](t, response)
			}
			for _, key := range []string{child, leaf} {
				at := slices.IndexFunc(rows, func(row priorityRow) bool { return row.Key == key })
				if at < 0 {
					t.Fatalf("priority-filtered list omitted %s: %s", key, response.Body)
				}
				check(t, rows[at].Priority, rows[at].ResolvedPriority, rows[at].PriorityFrom)
			}
		})
	}
	t.Run("open asks", func(t *testing.T) {
		rows := decodeBody[openAsksResponse](t, read(t, "/api/v1/asks/open?author_session=priority-author")).Asks
		if len(rows) != 1 {
			t.Fatalf("got %d asks, want 1", len(rows))
		}
		check(t, rows[0].Priority, rows[0].ResolvedPriority, rows[0].PriorityFrom)
	})
	t.Run("Inbox", func(t *testing.T) {
		rows := decodeBody[[]inboxAsk](t, read(t, "/api/v1/inbox"))
		at := slices.IndexFunc(rows, func(row inboxAsk) bool { return row.Issue != nil && row.Issue.Key == child })
		if at < 0 {
			t.Fatal("Inbox omitted the visible issue's ask")
		}
		check(t, rows[at].Priority, rows[at].ResolvedPriority, rows[at].PriorityFrom)
	})
	t.Run("replies", func(t *testing.T) {
		page := decodeBody[displaymodel.MyRepliesResponse](t, read(t, "/api/v1/me/replies"))
		at := slices.IndexFunc(page.Rows, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == thread })
		if at < 0 {
			t.Fatal("replies omitted the visible thread")
		}
		check(t, page.Rows[at].Priority, page.Rows[at].ResolvedPriority, page.Rows[at].PriorityFrom)
	})
	t.Run("unified Inbox", func(t *testing.T) {
		page := decodeBody[meInbox](t, read(t, "/api/v2/me/inbox"))
		var foundAsk, foundThread bool
		for _, item := range page.Items {
			if item.Ask != nil && item.Ask.Issue != nil && item.Ask.Issue.Key == child {
				check(t, item.Ask.Priority, item.Ask.ResolvedPriority, item.Ask.PriorityFrom)
				foundAsk = true
			}
			if item.Thread != nil && item.Thread.ThreadID == thread {
				check(t, item.Thread.Priority, item.Thread.ResolvedPriority, item.Thread.PriorityFrom)
				foundThread = true
			}
		}
		if !foundAsk || !foundThread {
			t.Fatalf("unified Inbox found ask=%t thread=%t", foundAsk, foundThread)
		}
	})
	t.Run("map", func(t *testing.T) {
		response := decodeBody[issueMapResponse](t, read(t, "/api/v2/issues/"+child+"/map"))
		var found bool
		for _, lane := range response.Lanes {
			for _, card := range lane.Cards {
				if card.Key == leaf {
					check(t, card.Priority, card.ResolvedPriority, card.PriorityFrom)
					found = true
				}
			}
		}
		if !found {
			t.Fatal("map omitted the visible leaf")
		}
	})
	t.Run("architecture", func(t *testing.T) {
		tree := decodeBody[model.ArchitectureTree](t, read(t, "/api/v1/projects/"+brokerTestProject+"/architecture"))
		component := treeComponent(t, tree, "daemon")
		at := slices.IndexFunc(component.Issues, func(row model.ArchitectureTreeIssue) bool { return row.Key == child })
		if at < 0 {
			t.Fatal("architecture omitted the visible issue")
		}
		check(t, component.Issues[at].Priority, component.Issues[at].ResolvedPriority, component.Issues[at].PriorityFrom)
	})
	t.Run("Legion board", func(t *testing.T) {
		board := decodeBody[legionBoardResponse](t, read(t, "/api/v1/projects/"+brokerTestProject+"/legion/board"))
		card := legionCard(t, board, child)
		check(t, card.Priority, card.ResolvedPriority, card.PriorityFrom)
	})
	t.Run("historical issue and list", func(t *testing.T) {
		response := read(t, withAsOf(t, "/api/v1/issues/"+child, cut))
		issue := decodeBody[model.Issue](t, response)
		if issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.PriorityFrom != nil {
			t.Errorf("historical issue lost priority 1 or disclosed its source: %s", response.Body)
		}
		target := withAsOf(t, "/api/v1/issues?project="+brokerTestProject+"&priority=1", cut)
		response = read(t, target)
		rows := decodeBody[[]priorityRow](t, response)
		at := slices.IndexFunc(rows, func(row priorityRow) bool { return row.Key == child })
		if at < 0 || rows[at].ResolvedPriority == nil || *rows[at].ResolvedPriority != 1 || rows[at].PriorityFrom != nil {
			t.Errorf("historical filtered list lost priority 1 or disclosed its source: %s", response.Body)
		}
	})
	t.Run("v2 rejects historical issue and list queries", func(t *testing.T) {
		for _, target := range []string{
			"/api/v2/issues/" + child,
			"/api/v2/issues?project=" + brokerTestProject + "&priority=1",
		} {
			response := rig.send(t, "priority-reader", http.MethodGet, withAsOf(t, target, cut), nil)
			requireTaken(t, "reject unsupported historical "+target, response, http.StatusBadRequest)
			refusal := decodeBody[queryKeyUnknownBody](t, response)
			if refusal.Code != "QUERY_KEY_UNKNOWN" || refusal.Key != "as_of" ||
				strings.Contains(response.Body.String(), root) || strings.Contains(response.Body.String(), middle) {
				t.Errorf("historical v2 query was not refused without hidden ancestry: %s", response.Body)
			}
		}
	})
}

func TestPriorityFilteredInboxMutationsRetainHiddenAncestry(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	token := personScopedTokenAnswer(rig.caller.jkt)
	rig.broker.Says("priority-marks", token)
	root := rig.issue(t, privateTestProject, "Hidden source of the mark's priority", map[string]any{"priority": 1})
	middle := rig.issue(t, privateTestProject, "Hidden intermediary", map[string]any{"parent": root})
	child := rig.issue(t, brokerTestProject, "Inherited thread", map[string]any{"parent": middle})
	control := rig.issue(t, brokerTestProject, "Own-priority thread", map[string]any{"priority": 2})
	thread := seedUnreadThread(t, rig.handler, "/api/v1/issues/"+child+"/comments", "Inherited priority thread")
	other := seedUnreadThread(t, rig.handler, "/api/v1/issues/"+control+"/comments", "Own priority thread")
	rig.makePrivate(t)
	for _, key := range []string{root, middle} {
		requireTaken(t, "keep the priority marker outside hidden ancestry",
			rig.send(t, "priority-marks", http.MethodGet, "/api/v1/issues/"+key, nil), http.StatusNotFound)
	}
	requireTaken(t, "write the public issue", rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "Written inherited thread"}), http.StatusOK)
	requireTaken(t, "change the hidden source", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}), http.StatusOK)
	request := func(target string, fields map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		response := rig.send(t, "priority-marks", http.MethodPost, target, fields)
		requireTaken(t, target, response, http.StatusOK)
		return response
	}
	marked := request("/api/v1/me/inbox/read", map[string]any{
		"read_through": databaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano), "priority": []string{"P3"},
	})
	if got := decodeBody[inboxReadResponse](t, marked).Marked; got != 1 {
		t.Errorf("priority mark reached %d threads, want only the inherited thread", got)
	}
	if _, unread := threadMark(t, rig.database, brokerTestPerson, thread); unread {
		t.Error("priority mark left the inherited thread unread")
	}
	if _, unread := threadMark(t, rig.database, brokerTestPerson, other); !unread {
		t.Error("priority mark reached the P2 control thread")
	}
	dismissed := request("/api/v1/me/inbox/dismiss", map[string]any{
		"dismiss_through": databaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano), "priority": []string{"P3"},
	})
	if got := decodeBody[inboxDismissResponse](t, dismissed).Dismissed; got != 1 {
		t.Errorf("priority dismiss reached %d threads, want only the inherited thread", got)
	}
	if at := threadDismissal(t, rig.database, brokerTestPerson, thread); at == nil {
		t.Error("priority dismiss left the inherited thread in the Inbox")
	}
	if at := threadDismissal(t, rig.database, brokerTestPerson, other); at != nil {
		t.Error("priority dismiss reached the P2 control thread")
	}
	restored := request("/api/v1/me/inbox/dismiss", map[string]any{
		"dismiss_through": databaseNow(t, rig.database.Pool).UTC().Format(time.RFC3339Nano), "priority": []string{"P3"}, "restore": true,
	})
	if got := decodeBody[inboxDismissResponse](t, restored).Dismissed; got != 1 {
		t.Errorf("priority restore reached %d threads, want the inherited thread", got)
	}
	if at := threadDismissal(t, rig.database, brokerTestPerson, thread); at != nil {
		t.Error("priority restore left the inherited thread dismissed")
	}
}

func TestAClearToHiddenInheritedP0RefusesWithoutDisclosingItsSource(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	root := rig.issue(t, privateTestProject, "Hidden P0 source", map[string]any{"priority": 0})
	middle := rig.issue(t, privateTestProject, "Hidden P0 intermediary", map[string]any{"parent": root})
	child := rig.issue(t, brokerTestProject, "Visible P2 work", map[string]any{"priority": 2, "parent": middle})
	rig.makePrivate(t)
	before := rig.written(t, child)
	for _, version := range []string{"v1", "v2"} {
		response := rig.send(t, scopedToken, http.MethodPatch, "/api/"+version+"/issues/"+child, map[string]any{"priority": nil})
		requireTaken(t, "clear to inherited P0 without scope", response, http.StatusForbidden)
		if strings.Contains(response.Body.String(), root) || strings.Contains(response.Body.String(), middle) {
			t.Errorf("P0 refusal disclosed its source: %s", response.Body)
		}
		if after := rig.written(t, child); after != before {
			t.Errorf("refused P0 clear changed %s to %s", before, after)
		}
	}
}

func TestStoredPriorityListingsKeepTheValueAndRedactOnlyTheSource(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	priority := createTestPriority(t, rig.handler, map[string]any{
		"id": "inherited-consumer-priority", "title": "Inherited consumer priority", "owner": brokerTestPerson,
	}, brokerTestPerson)
	root := rig.issue(t, privateTestProject, "Hidden numeric source", map[string]any{"priority": 1})
	child := rig.issue(t, brokerTestProject, "Stored numeric consumer", map[string]any{
		"parent": root, "advances": []string{priority.ID},
	})
	for _, state := range []struct {
		resolved bool
		source   issueListingSource
	}{
		{false, listingStored},
		{true, listingResolved},
	} {
		rig.served.priorityMembers.filled.Store(true)
		rig.served.issueResolved.filled.Store(state.resolved)
		rig.served.issueResolved.rereadAt.Store(0)
		if _, err := rig.database.Pool.Exec(t.Context(), `update issue_resolved_fill set done = $1`, state.resolved); err != nil {
			t.Fatal(err)
		}
		if got := rig.served.listingSource(t.Context(), true); got != state.source {
			t.Fatalf("listing source = %v, want %v", got, state.source)
		}
		target := "/api/v1/issues?project=" + brokerTestProject + "&advances=" + priority.ID + "&priority=1"
		response := rig.asPerson(t, http.MethodGet, target, nil)
		requireTaken(t, "read the public stored listing", response, http.StatusOK)
		rows := decodeBody[[]displaymodel.IssueSummary](t, response)
		at := slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == child })
		if at < 0 || rows[at].ResolvedPriority == nil || *rows[at].ResolvedPriority != 1 || rows[at].PriorityFrom == nil || *rows[at].PriorityFrom != root {
			t.Errorf("stored source %v changed public inheritance: %s", state.source, response.Body)
		}
	}
	rig.makePrivate(t)
	requireTaken(t, "write the public consumer", rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"title": "Written stored consumer"}), http.StatusOK)
	requireTaken(t, "mutate its hidden numeric source", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}), http.StatusOK)
	response := rig.send(t, scopedToken, http.MethodGet, "/api/v1/issues?project="+brokerTestProject+"&advances="+priority.ID+"&priority=3", nil)
	requireTaken(t, "read retained numeric inheritance with filled projections", response, http.StatusOK)
	rows := decodeBody[[]displaymodel.IssueSummary](t, response)
	at := slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == child })
	if at < 0 || rows[at].ResolvedPriority == nil || *rows[at].ResolvedPriority != 3 || rows[at].PriorityFrom != nil || strings.Contains(response.Body.String(), root) {
		t.Errorf("filled listing lost the numeric value or exposed the source: %s", response.Body)
	}
}

func TestGoingIssueLookupRetainsPriorityAtTheHistoricalCut(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	root := rig.issue(t, privateTestProject, "Hidden Going priority source", map[string]any{"priority": 1})
	middle := rig.issue(t, privateTestProject, "Hidden Going intermediary", map[string]any{"parent": root})
	child := rig.issue(t, brokerTestProject, "Visible Going issue", map[string]any{"parent": middle})
	rig.makePrivate(t)
	cut := asof.CutAt(databaseNow(t, rig.database.Pool))
	requireTaken(t, "change the hidden Going source", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"priority": 3}), http.StatusOK)
	requests := storetest.Request(t, rig.database)
	for _, read := range []struct {
		name     string
		ctx      context.Context
		priority int
		key      string
	}{
		{"current", t.Context(), 3, child},
		{"historical", asof.WithCut(t.Context(), cut), 1, child},
		{"hidden historical target", asof.WithCut(t.Context(), cut), 0, root},
	} {
		for _, inTransaction := range []bool{false, true} {
			mode := "pool"
			if inTransaction {
				mode = "caller transaction"
			}
			t.Run(read.name+"/"+mode, func(t *testing.T) {
				ctx := store.WithViewer(read.ctx, store.Viewer{
					Open: true, Person: brokerTestPerson, Sees: []string{brokerTestProject},
				})
				var q queryer = requests.Pool
				if inTransaction {
					tx, err := requests.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					q = tx
				}
				viewer := model.Viewer{Open: true, AnyPrivate: true, Person: brokerTestPerson, Sees: []string{brokerTestProject}}
				backend := &planBackend{
					server: rig.served, q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer),
					issues: make(map[string]model.Issue), inherits: !viewerSeesEveryRow(viewer),
				}
				raw, err := backend.read(ctx, "issue", read.key)
				if read.key == root {
					if err == nil {
						t.Fatalf("Going read returned a hidden historical target: %s", raw)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var issue model.Issue
				if err := json.Unmarshal(raw, &issue); err != nil {
					t.Fatal(err)
				}
				if issue.Key != child || issue.ResolvedPriority == nil || *issue.ResolvedPriority != read.priority || issue.PriorityFrom != nil {
					t.Errorf("Going lookup lost priority %d or disclosed its source: %s", read.priority, raw)
				}
			})
		}
	}
	t.Run("caller transaction retains its uncommitted changes", func(t *testing.T) {
		ctx := store.WithViewer(t.Context(), store.Viewer{
			Open: true, Person: brokerTestPerson, Sees: []string{brokerTestProject},
		})
		tx, err := requests.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		const title = "Uncommitted Going issue title"
		if _, err := tx.Exec(ctx, `update issues set title = $2 where key = $1`, child, title); err != nil {
			t.Fatal(err)
		}
		viewer := model.Viewer{Open: true, AnyPrivate: true, Person: brokerTestPerson, Sees: []string{brokerTestProject}}
		backend := &planBackend{
			server: rig.served, q: tx, viewer: viewer, visibility: access.VisibilityArgument(viewer),
			issues: make(map[string]model.Issue), inherits: !viewerSeesEveryRow(viewer),
		}
		issue, err := backend.issue(ctx, child)
		if err != nil || issue.Title != title {
			t.Fatalf("Going lookup lost its caller's uncommitted title: %+v, %v", issue, err)
		}
	})
}

func TestPriorityNodeReadCarriesItsStoredProtection(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	priority := createTestPriority(t, rig.handler, map[string]any{
		"id": "stored-protection", "title": "Protection travels with these words", "owner": brokerTestPerson,
	}, brokerTestPerson)
	seedProtection := func(project, owner *string, parties []string) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `alter table priority_nodes disable trigger zz_row_security_stamp`); err != nil {
				return err
			}
			if _, err := tx.Exec(t.Context(), `
				update priority_nodes set project_key = $2, owner = $3, parties = $4
				where kind = 'priority' and id = $1`, priority.ID, project, owner, parties); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `alter table priority_nodes enable trigger zz_row_security_stamp`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedProtection(new(brokerTestProject), nil, nil)
	nodes, err := prioritystore.List(t.Context(), rig.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(nodes, func(node prioritystore.Node) bool { return node.ID == priority.ID })
	if at < 0 || nodes[at].Project == nil || *nodes[at].Project != brokerTestProject || nodes[at].Owner != nil {
		t.Fatalf("priority words lost their stored project protection: %+v", nodes)
	}
	seedProtection(nil, new("deployment"), []string{"person:alice"})
	node, found, err := prioritystore.Read(t.Context(), rig.database.Pool, priority.ID)
	if err != nil || !found {
		t.Fatalf("read owner priority: found=%t err=%v", found, err)
	}
	if node.Project != nil || node.Owner == nil || *node.Owner != "deployment" || !slices.Equal(node.Parties, []string{"person:alice"}) {
		t.Errorf("priority words lost stored owner protection: %+v", node)
	}
}

func TestPriorityReadsCountOnlyVisibleMembers(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, limitedPriorityMember, "restricted", brokerTestProject)
	priority := createTestPriority(t, rig.handler, map[string]any{
		"id": "visible-members", "title": "Visible members", "owner": brokerTestPerson,
	}, brokerTestPerson)
	file := func(project, title, status string, fields map[string]any) string {
		t.Helper()
		key := rig.issue(t, project, title, fields)
		requireTaken(t, "set "+title+" status", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		return key
	}
	public := file(brokerTestProject, "Public member", "todo", map[string]any{"advances": []string{priority.ID}})
	// The hidden member and the one that belongs to the priority through it alone each have a status of their own, a
	// claim and an open question, so each count shows whether it holds them.
	hidden := file(privateTestProject, "Hidden member", "testing", map[string]any{"advances": []string{priority.ID}})
	inherited := file(brokerTestProject, "Visible inherited member", "needs_review", map[string]any{"parent": hidden})
	parked := file(brokerTestProject, "Visible parked member", "backlog", map[string]any{"advances": []string{priority.ID}})
	hiddenParked := file(privateTestProject, "Hidden parked member", "backlog", map[string]any{"advances": []string{priority.ID}})
	hiddenClosed := file(privateTestProject, "Hidden closed member", "done", map[string]any{"advances": []string{priority.ID}})
	unplaced := file(brokerTestProject, "Visible unplaced work", "in_progress", nil)
	hiddenUnplaced := file(privateTestProject, "Hidden unplaced work", "in_progress", nil)
	for _, key := range []string{public, hidden, inherited} {
		requireTaken(t, "claim the member", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{}), http.StatusOK)
		response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
			"question": "Is this member ready?", "actor": map[string]any{"kind": "session", "id": "visible-members-author"},
		})
		requireTaken(t, "ask about the member", response, http.StatusCreated)
	}
	rig.makePrivate(t)
	unprotected := newRLSServer(t, rig.database, false, testServerOptions{})
	serve := func(served *server, members, fields bool) {
		later := time.Now().Add(time.Hour).UnixNano()
		served.priorityMembers.filled.Store(members)
		served.priorityMembers.rereadAt.Store(later)
		served.priorityMembersFields.filled.Store(fields)
		served.priorityMembersFields.rereadAt.Store(later)
	}
	workOf := func(statuses map[string]int, claimed, asks, closed int) model.PriorityWork {
		work := model.PriorityWork{ByStatus: zeroPriorityStatusCounts(), Claimed: claimed, OpenAsks: asks, ClosedLast7Days: closed}
		maps.Copy(work.ByStatus, statuses)
		return work
	}
	// counted is what a page says of the priority, without the time of its newest event, and of each fault.
	type counted struct {
		work             []model.PriorityWork
		unplaced, parked int
	}
	// members is what the list of the one priority answers, counted as its row of a page counts it.
	type members struct {
		work  model.PriorityWork
		total int
	}
	everyStatus := map[string]int{"todo": 1, "testing": 1, "needs_review": 1, "backlog": 2}
	every := workOf(everyStatus, 3, 3, 1)
	everything := counted{[]model.PriorityWork{every}, 2, 2}
	visible, none := workOf(map[string]int{"todo": 1, "needs_review": 1, "backlog": 1}, 2, 2, 0), workOf(nil, 0, 0, 0)
	readers := []struct {
		login  string
		page   counted
		v1, v2 members
	}{
		// The v2 list alone leaves out a member that belongs to the priority only through an issue its reader may not see.
		{unlistedPerson, counted{[]model.PriorityWork{visible}, 1, 1}, members{visible, 3},
			members{workOf(map[string]int{"todo": 1, "backlog": 1}, 1, 1, 0), 2}},
		// A limited member reads no strategic priority, so no work is under one.
		{limitedPriorityMember, counted{nil, 2, 0}, members{none, 0}, members{none, 0}},
		{brokerTestPerson, everything, members{every, 6}, members{every, 6}},
	}
	get := func(t *testing.T, handler http.Handler, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
		requireTaken(t, login+" reads "+path, response, http.StatusOK)
		return response
	}
	protected := func(t *testing.T, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := get(t, rig.handler, path, login)
		if login != brokerTestPerson && strings.Contains(response.Body.String(), privateTestProject) {
			t.Errorf("%s names the hidden project or an issue of it to %s: %s", path, login, response.Body)
		}
		return response
	}
	read := func(t *testing.T, response *httptest.ResponseRecorder) counted {
		t.Helper()
		type fault struct {
			Count int `json:"count"`
		}
		body := decodeBody[struct {
			Priorities []displaymodel.PriorityRow `json:"priorities"`
			Items      []displaymodel.PriorityRow `json:"items"`
			Unplaced   fault                      `json:"work_under_no_priority"`
			Parked     fault                      `json:"priority_work_parked"`
		}](t, response)
		got := counted{unplaced: body.Unplaced.Count, parked: body.Parked.Count}
		for _, row := range append(body.Priorities, body.Items...) {
			row.Work.NewestEventAt = nil
			got.work = append(got.work, row.Work)
		}
		return got
	}
	listed := func(t *testing.T, response *httptest.ResponseRecorder) members {
		t.Helper()
		body := decodeBody[struct {
			Issues []displaymodel.IssueSummary `json:"issues"`
			Items  []displaymodel.IssueSummary `json:"items"`
			Total  int                         `json:"total"`
		}](t, response)
		work := workOf(nil, 0, 0, 0)
		for _, issue := range append(body.Issues, body.Items...) {
			if issue.ClosedAt != nil {
				work.ClosedLast7Days++
				continue
			}
			work.ByStatus[issue.Status]++
			work.OpenAsks += issue.OpenAsks
			if issue.Claim != nil {
				work.Claimed++
			}
		}
		return members{work, body.Total}
	}
	pages := []string{"/api/v1/priorities", "/api/v2/priorities?include=fault_issues"}
	for _, state := range []struct {
		name            string
		members, fields bool
	}{
		{"unfilled", false, false},
		{"stored membership", true, false},
		{"stored fields", true, true},
	} {
		t.Run(state.name, func(t *testing.T) {
			serve(rig.served, state.members, state.fields)
			serve(unprotected.served, state.members, state.fields)
			for _, reader := range readers {
				for _, path := range pages {
					if got := read(t, protected(t, path, reader.login)); !reflect.DeepEqual(got, reader.page) {
						t.Errorf("%s reads %s as\n%+v\nwant\n%+v", reader.login, path, got, reader.page)
					}
					if got := read(t, get(t, unprotected.handler, path, reader.login)); !reflect.DeepEqual(got, everything) {
						t.Errorf("past the policies %s reads %s as\n%+v\nwant the hidden issues in each count:\n%+v", reader.login, path, got, everything)
					}
				}
				for version, want := range map[string]members{"v1": reader.v1, "v2": reader.v2} {
					path := "/api/" + version + "/issues?limit=50&advances=" + priority.ID
					if got := listed(t, protected(t, path, reader.login)); !reflect.DeepEqual(got, want) {
						t.Errorf("%s reads %s as\n%+v\nwant\n%+v", reader.login, path, got, want)
					}
				}
			}
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/priorities", nil, unlistedPerson)
			requireTaken(t, "read visible priority members", response, http.StatusOK)
			body := decodeBody[displaymodel.Priorities](t, response)
			if body.PriorityWorkParked.Count != 1 || body.PriorityWorkParked.ByPriority[priority.ID] != 1 ||
				len(body.PriorityWorkParked.Issues) != 1 || body.PriorityWorkParked.Issues[0].Key != parked {
				t.Errorf("visible parked work = %+v, want only %s", body.PriorityWorkParked, parked)
			}
			if body.WorkUnderNoPriority.Count != 1 || len(body.WorkUnderNoPriority.Issues) != 1 ||
				body.WorkUnderNoPriority.Issues[0].Key != unplaced {
				t.Errorf("visible unplaced work = %+v, want only %s", body.WorkUnderNoPriority, unplaced)
			}
			for _, key := range []string{hidden, hiddenParked, hiddenClosed, hiddenUnplaced} {
				if strings.Contains(response.Body.String(), key) {
					t.Errorf("priority response disclosed hidden member %s: %s", key, response.Body)
				}
			}
			list := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues?project="+brokerTestProject+"&advances="+priority.ID, nil, unlistedPerson)
			requireTaken(t, "list visible members", list, http.StatusOK)
			rows := decodeBody[[]displaymodel.IssueSummary](t, list)
			for _, key := range []string{public, parked} {
				if !slices.ContainsFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == key }) {
					t.Errorf("member listing omitted %s: %s", key, list.Body)
				}
			}
			if !slices.ContainsFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == inherited }) {
				t.Errorf("member listing lost inheritance through hidden ancestor: %s", list.Body)
			}
			for _, row := range rows {
				if row.Key == inherited && !slices.Equal(advanceEntries(row.Advances), []string{priority.ID + " inherited"}) {
					t.Errorf("member listing lost retained advances: %+v", row)
				}
			}
			detail := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+inherited, nil, unlistedPerson)
			requireTaken(t, "read retained member advances", detail, http.StatusOK)
			if got := advanceEntries(decodeBody[model.Issue](t, detail).Advances); !slices.Equal(got, []string{priority.ID + " inherited"}) {
				t.Errorf("issue advances = %v, want retained inherited %s", got, priority.ID)
			}
			for _, filter := range []struct {
				query  string
				v1, v2 bool
			}{
				{"advances=" + priority.ID, true, false},
				{"advances=any", true, false},
				{"advances=none", false, true},
			} {
				for version, want := range map[string]bool{"v1": filter.v1, "v2": filter.v2} {
					target := "/api/" + version + "/issues?project=" + brokerTestProject + "&" + filter.query
					filtered := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, unlistedPerson)
					requireTaken(t, "filter retained visible members", filtered, http.StatusOK)
					filteredRows := rows
					if version == "v1" {
						filteredRows = decodeBody[[]displaymodel.IssueSummary](t, filtered)
					} else {
						filteredRows = decodeBody[struct{ Items []displaymodel.IssueSummary }](t, filtered).Items
					}
					if got := slices.ContainsFunc(filteredRows, func(row displaymodel.IssueSummary) bool { return row.Key == inherited }); got != want {
						t.Errorf("%s includes inherited child = %t, want %t: %s", target, got, want, filtered.Body)
					}
					for _, key := range []string{hidden, hiddenParked, hiddenClosed, hiddenUnplaced} {
						if strings.Contains(filtered.Body.String(), key) {
							t.Errorf("%s disclosed hidden member %s: %s", target, key, filtered.Body)
						}
					}
				}
			}
			summary := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/priorities?summary=true", nil, unlistedPerson)
			requireTaken(t, "summarize visible members", summary, http.StatusOK)
			counts := decodeBody[displaymodel.Priorities](t, summary)
			if counts.WorkUnderNoPriority.Count != 1 || counts.PriorityWorkParked.Count != 1 {
				t.Errorf("summary counts changed visible faults: %+v", counts)
			}
		})
	}
	t.Run("the policies that close the stored counts", func(t *testing.T) {
		serve(rig.served, true, true)
		// The policy on asks alone still holds the hidden question once the one on priority_members is off.
		for _, step := range []struct {
			table string
			asks  int
		}{{"priority_members", 2}, {"asks", 3}} {
			seedExec(t, rig.database, "take the policy off "+step.table, `alter table `+step.table+` disable row level security`)
			want := []model.PriorityWork{workOf(everyStatus, 3, step.asks, 1)}
			for _, path := range pages {
				if got := read(t, get(t, rig.handler, path, unlistedPerson)).work; !reflect.DeepEqual(got, want) {
					t.Errorf("without the policy on %s an outsider reads %s as\n%+v\nwant the hidden member counted:\n%+v", step.table, path, got, want)
				}
			}
		}
	})
}

// Each fault of the page answers its newest 50 rows beside the count of all of them, so a cut made before the hidden
// issues are out would answer 49 rows, and a count made then would say that one more is there.
func TestThePrioritiesFaultsAreCutOnceHiddenIssuesAreOut(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	priority := createTestPriority(t, rig.handler, map[string]any{
		"id": "cut-faults", "title": "Cut faults", "owner": brokerTestPerson,
	}, brokerTestPerson).ID
	unplaced, parked := seedBulkFaults(t, rig.database, priority)
	file := func(title string, fields map[string]any, statuses ...string) string {
		t.Helper()
		key := rig.issue(t, privateTestProject, title, fields)
		for _, status := range statuses {
			requireTaken(t, "move "+title+" to "+status,
				rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}), http.StatusOK)
		}
		return key
	}
	hiddenParked := file("Hidden parked work", map[string]any{"advances": []string{priority}}, "todo", "backlog")
	hiddenUnplaced := file("Hidden work in flight", nil, "in_progress")
	seedExec(t, rig.database, "the first rank of the hidden parked issue",
		`update issues set rank = $2 where key = $1`, hiddenParked, seededRank(0))
	fillPriorityMembers(t, rig.database)
	allParked := append([]string{hiddenParked}, parked...)
	allUnplaced := append([]string{hiddenUnplaced}, unplaced...)

	type fault struct {
		count  int
		groups map[string]int
		rows   []string
	}
	type faults struct{ parked, unplaced fault }
	want := func(parked, unplaced []string) faults {
		projects := map[string]int{}
		for _, key := range unplaced {
			project, _, _ := strings.Cut(key, "-")
			projects[project]++
		}
		return faults{
			parked:   fault{len(parked), map[string]int{priority: len(parked)}, parked[:priorityFaultRows]},
			unplaced: fault{len(unplaced), projects, unplaced[:priorityFaultRows]},
		}
	}
	get := func(t *testing.T, handler http.Handler, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, login)
		requireTaken(t, login+" reads "+path, response, http.StatusOK)
		return response
	}
	read := func(t *testing.T, handler http.Handler, path, login string) faults {
		t.Helper()
		body := decodeBody[struct {
			Unplaced model.WorkUnderNoPriority `json:"work_under_no_priority"`
			Parked   model.PriorityWorkParked  `json:"priority_work_parked"`
		}](t, get(t, handler, path, login))
		return faults{
			parked:   fault{body.Parked.Count, body.Parked.ByPriority, faultKeys(body.Parked.Issues)},
			unplaced: fault{body.Unplaced.Count, body.Unplaced.ByProject, faultKeys(body.Unplaced.Issues)},
		}
	}
	pages := []string{"/api/v1/priorities", "/api/v2/priorities?include=fault_issues"}
	counts := []string{"/api/v1/priorities?summary=true", "/api/v2/priorities?limit=0"}

	states := []struct {
		name            string
		members, fields bool
	}{
		{"unfilled", false, false},
		{"stored membership", true, false},
		{"stored fields", true, true},
	}
	serve := func(members, fields bool) {
		later := time.Now().Add(time.Hour).UnixNano()
		rig.served.priorityMembers.filled.Store(members)
		rig.served.priorityMembers.rereadAt.Store(later)
		rig.served.priorityMembersFields.filled.Store(fields)
		rig.served.priorityMembersFields.rereadAt.Store(later)
	}
	public := map[string]string{}
	for _, state := range states {
		serve(state.members, state.fields)
		for _, path := range pages {
			public[state.name+path] = get(t, rig.handler, path, brokerTestPerson).Body.String()
		}
	}
	rig.makePrivate(t)
	unprotected := newRLSServer(t, rig.database, false, testServerOptions{})

	for _, state := range states {
		t.Run(state.name, func(t *testing.T) {
			serve(state.members, state.fields)
			for _, path := range pages {
				if got, want := read(t, rig.handler, path, unlistedPerson), want(parked, unplaced); !reflect.DeepEqual(got, want) {
					t.Errorf("an outsider reads %s as\n%+v\nwant\n%+v", path, got, want)
				}
				if got, want := read(t, rig.handler, path, brokerTestPerson), want(allParked, allUnplaced); !reflect.DeepEqual(got, want) {
					t.Errorf("a member of the project reads %s as\n%+v\nwant\n%+v", path, got, want)
				}
				if got := get(t, rig.handler, path, brokerTestPerson).Body.String(); got != public[state.name+path] {
					t.Errorf("a member of the project reads %s as\n%s\nand read while every project was public\n%s", path, got, public[state.name+path])
				}
			}
			for _, path := range counts {
				if got := read(t, rig.handler, path, unlistedPerson); got.parked.count != len(parked) || got.unplaced.count != len(unplaced) {
					t.Errorf("an outsider reads %s as %d parked and %d under no priority, want %d and %d",
						path, got.parked.count, got.unplaced.count, len(parked), len(unplaced))
				}
			}
		})
	}
	t.Run("the outsider on the owner's pool", func(t *testing.T) {
		for _, path := range pages {
			if got, want := read(t, unprotected.handler, path, unlistedPerson), want(allParked, allUnplaced); !reflect.DeepEqual(got, want) {
				t.Errorf("without the policies an outsider reads %s as\n%+v\nwant the hidden issues in it:\n%+v", path, got, want)
			}
		}
	})
	t.Run("the issues of one priority", func(t *testing.T) {
		listed := func(path, login string) ([]string, int) {
			t.Helper()
			answer := decodeBody[struct {
				Issues []displaymodel.IssueSummary `json:"issues"`
				Items  []displaymodel.IssueSummary `json:"items"`
				Total  int                         `json:"total"`
			}](t, get(t, rig.handler, path, login))
			return summaryKeys(append(answer.Issues, answer.Items...)), answer.Total
		}
		for _, path := range []string{"/api/v1/issues?limit=50&advances=" + priority, "/api/v2/issues?limit=50&sort=rank&advances=" + priority} {
			for login, keys := range map[string][]string{unlistedPerson: parked, brokerTestPerson: allParked} {
				if got, total := listed(path, login); total != len(keys) || !slices.Equal(got, keys[:50]) {
					t.Errorf("%s reads %s as %v of %d, want %v of %d", login, path, got, total, keys[:50], len(keys))
				}
			}
		}
	})
}
