package api

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rankTestProject = "ACME"

// rankRequest describes the actual request; the table also names the mounted route
// independently, so a fixture using one API version cannot cover the other's declaration.
type rankRequest struct {
	path           string
	body           map[string]any
	project        string
	rankProjects   []string
	owners         []string
	locks          []string
	rowLock        bool
	parentChecks   bool
	controllerRead bool
}

type rankOrderRow struct {
	name, route string
	writers     []string
	options     testServerOptions
	ready       func(*testing.T, http.Handler, *store.Store) rankRequest
}

func rankOrderRows() []rankOrderRow {
	createWriters := []string{"api.createIssueFrom", "api.newIssueRank"}
	patchWriters := []string{"api.writeIssue", "api.readBoardPlacement"}
	priorityCreateWriters := []string{"prioritystore.RankAt", "prioritystore.allocateRank"}
	priorityPatchWriters := []string{"api.patchPriorityFrom", "prioritystore.allocateRank"}
	create := func(name, version string, options testServerOptions, branch func(*testing.T, http.Handler, map[string]any) []string) rankOrderRow {
		alias := "/api/" + version + "/issues"
		return rankOrderRow{name, "POST " + alias, createWriters, options, func(t *testing.T, h http.Handler, _ *store.Store) rankRequest {
			createTestProject(t, h, rankTestProject)
			body := map[string]any{"project": rankTestProject, "title": "New work", "force": true}
			var locks []string
			if branch != nil {
				locks = branch(t, h, body)
			}
			return rankRequest{path: alias, body: body, project: rankTestProject, locks: locks, rowLock: options.parentStatusRule}
		}}
	}
	rows := []rankOrderRow{
		create("issue_create_v1_root", "v1", testServerOptions{}, nil),
		create("issue_create_v2_root", "v2", testServerOptions{}, nil),
		create("issue_create_same_project_parent", "v1", testServerOptions{parentStatusRule: true}, func(t *testing.T, h http.Handler, body map[string]any) []string {
			body["parent"] = seedPriorityIssue(t, h, rankTestProject, "Parent", "", "", nil)
			return dependencyKeys(rankTestProject)
		}),
		create("issue_create_foreign_project_parent", "v1", testServerOptions{}, func(t *testing.T, h http.Handler, body map[string]any) []string {
			createTestProject(t, h, "OTHER")
			body["parent"] = seedPriorityIssue(t, h, "OTHER", "Foreign parent", "", "", nil)
			return dependencyKeys(rankTestProject, "OTHER")
		}),
		create("issue_create_blocked", "v1", testServerOptions{}, func(t *testing.T, h http.Handler, body map[string]any) []string {
			body["blocked_by"] = []string{seedPriorityIssue(t, h, rankTestProject, "Blocker", "", "", nil)}
			return dependencyKeys(rankTestProject)
		}),
		create("issue_create_import", "v1", testServerOptions{}, func(_ *testing.T, _ http.Handler, body map[string]any) []string {
			body["external"] = "owner/repo#777"
			return nil
		}),
		// A spec whose decision and ask the create writes in its own transaction: the ask's
		// ask.opened is appended after the rank lock, and takes no lock of the new issue.
		create("issue_create_typed_spec", "v1", testServerOptions{}, func(_ *testing.T, _ http.Handler, body map[string]any) []string {
			body["spec"] = ":::decision{#d1}\nOne owner holds it.\n:::\n\n" +
				":::ask{#a1}\nWho owns it?\n\n- One: The first owner\n- Two: The second owner\n:::\n"
			return nil
		}),
	}
	for _, version := range []string{"v1", "v2"} {
		alias := "/api/" + version + "/issues/"
		for _, placement := range []string{"after", "before", "both"} {
			rows = append(rows, rankOrderRow{"issue_patch_" + version + "_" + placement, "PATCH " + alias + "{key}", patchWriters, testServerOptions{}, func(t *testing.T, h http.Handler, _ *store.Store) rankRequest {
				createTestProject(t, h, rankTestProject)
				a := seedPriorityIssue(t, h, rankTestProject, "Alpha", "", "", nil)
				b := seedPriorityIssue(t, h, rankTestProject, "Beta", "", "", nil)
				moved := seedPriorityIssue(t, h, rankTestProject, "Moved", "", "", nil)
				rank, owners := map[string]string{}, []string{moved}
				if placement != "before" {
					rank["after"] = a
					owners = append(owners, a)
				}
				if placement != "after" {
					rank["before"] = b
					owners = append(owners, b)
				}
				return rankRequest{path: alias + moved, body: map[string]any{"rank": rank}, project: rankTestProject, owners: owners}
			}})
		}
		rows = append(rows, rankOrderRow{"issue_patch_" + version + "_equal", "PATCH " + alias + "{key}", patchWriters, testServerOptions{}, func(t *testing.T, h http.Handler, database *store.Store) rankRequest {
			createTestProject(t, h, rankTestProject, "OTHER", "CC")
			a := seedPriorityIssue(t, h, rankTestProject, "Before run", "", "", nil)
			b := seedPriorityIssue(t, h, "OTHER", "Run first", "", "", nil)
			// c is in the run and no neighbour: its owner lock comes from the run alone.
			c := seedPriorityIssue(t, h, "CC", "Run after the neighbour", "", "", nil)
			moved := seedPriorityIssue(t, h, rankTestProject, "Moved", "", "", nil)
			seedExec(t, database, "equal neighbours", `update issues set rank = 'M', created_at = '2026-01-01'::timestamptz + number * interval '1 second' where key = any($1)`, []string{a, b, c})
			seedExec(t, database, "order the equal neighbours", `update issues set created_at = '2026-01-01T00:00:02Z' where key = $1`, b)
			seedExec(t, database, "order the run after the neighbour", `update issues set created_at = '2026-01-01T00:00:03Z' where key = $1`, c)
			return rankRequest{path: alias + moved, body: map[string]any{"rank": map[string]string{"after": a, "before": b}},
				project: rankTestProject, rankProjects: []string{rankTestProject, "CC", "OTHER"}, owners: []string{a, b, c, moved}}
		}})
	}
	patch := func(name string, options testServerOptions, ready func(*testing.T, http.Handler, *store.Store) (string, rankRequest)) rankOrderRow {
		return rankOrderRow{"issue_patch_" + name, "PATCH /api/v1/issues/{key}", patchWriters, options, func(t *testing.T, h http.Handler, database *store.Store) rankRequest {
			createTestProject(t, h, rankTestProject)
			moved, request := ready(t, h, database)
			neighbor := seedPriorityIssue(t, h, rankTestProject, "Rank neighbor", "", "", nil)
			request.path, request.project = "/api/v1/issues/"+moved, rankTestProject
			request.body["rank"] = map[string]string{"after": neighbor}
			request.owners = append(request.owners, moved, neighbor)
			return request
		}}
	}
	rows = append(rows,
		patch("status_of_child", testServerOptions{}, func(t *testing.T, h http.Handler, _ *store.Store) (string, rankRequest) {
			parent := seedPriorityIssue(t, h, rankTestProject, "Parent", "", "", nil)
			child := seedPriorityIssue(t, h, rankTestProject, "Existing child", "", parent, nil)
			return child, rankRequest{body: map[string]any{"status": "todo"}, owners: []string{parent}}
		}),
		patch("close_with_open_ask", testServerOptions{settle: 20 * time.Millisecond}, func(t *testing.T, h http.Handler, database *store.Store) (string, rankRequest) {
			made := dispatchRequest(t, h, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": rankTestProject, "title": "Work with an open decision", "spec": closedSettlementSpec,
			}, "alice")
			if made.Code != http.StatusCreated {
				t.Fatalf("create issue with an ask: status=%d body=%s", made.Code, made.Body)
			}
			issue := decodeBody[struct {
				Key               string `json:"key"`
				PrimaryArtifactID string `json:"primary_artifact_id"`
			}](t, made)
			awaitIndexedAskBlock(t, h, issue.PrimaryArtifactID, "withdrawn-decision", "Ship it?")
			awaitSettled(t, database, issue.PrimaryArtifactID)
			return issue.Key, rankRequest{body: map[string]any{"status": "done"}, locks: []string{"hashtext:" + issue.PrimaryArtifactID}}
		}),
		patch("reparent_under_spec_root", testServerOptions{specRoots: "ACME-1"}, func(t *testing.T, h http.Handler, _ *store.Store) (string, rankRequest) {
			root := seedPriorityIssue(t, h, rankTestProject, "The Spec", "", "", nil)
			parent := seedPriorityIssue(t, h, rankTestProject, "Inside The Spec", "", root, nil)
			oldParent := seedPriorityIssue(t, h, rankTestProject, "Old parent outside The Spec", "", "", nil)
			moved := seedPriorityIssue(t, h, rankTestProject, "Outside The Spec", "", oldParent, nil)
			return moved, rankRequest{body: map[string]any{"parent": parent}, owners: []string{oldParent, parent}, locks: append(dependencyKeys(rankTestProject), "hashtext:spec-terms:"+root)}
		}),
		patch("external_links", testServerOptions{}, func(t *testing.T, h http.Handler, _ *store.Store) (string, rankRequest) {
			moved := seedPriorityIssue(t, h, rankTestProject, "Work with a link", "", "", nil)
			return moved, rankRequest{body: map[string]any{"external_links": []map[string]string{{"url": "https://github.com/owner/repo/pull/7"}}}}
		}),
		patch("priority_inherited_by_child", testServerOptions{}, func(t *testing.T, h http.Handler, _ *store.Store) (string, rankRequest) {
			parent := seedPriorityIssue(t, h, rankTestProject, "Source of priority", "", "", nil)
			child := seedPriorityIssue(t, h, rankTestProject, "Inherits priority", "", parent, nil)
			return parent, rankRequest{body: map[string]any{"priority": 1}, owners: []string{child}, locks: dependencyKeys(rankTestProject)}
		}),
	)
	for _, version := range []string{"v1", "v2"} {
		alias := "/api/" + version + "/priorities"
		rows = append(rows, rankOrderRow{"priority_create_" + version, "POST " + alias, priorityCreateWriters, testServerOptions{}, func(*testing.T, http.Handler, *store.Store) rankRequest {
			return rankRequest{path: alias, body: map[string]any{"title": "First priority"}}
		}})
		for _, field := range []string{"rank_only", "title", "description", "owner"} {
			if version == "v2" && field != "rank_only" {
				continue // Both versions use patchPriorityFrom; v1 exercises its other branches.
			}
			rows = append(rows, rankOrderRow{"priority_patch_" + version + "_" + field, "PATCH " + alias + "/{id}", priorityPatchWriters, testServerOptions{}, func(t *testing.T, h http.Handler, _ *store.Store) rankRequest {
				first := createTestPriority(t, h, map[string]any{"title": "First priority"}, "alice")
				moved := createTestPriority(t, h, map[string]any{"title": "Moved priority"}, "alice")
				body := map[string]any{"rank": map[string]string{"before": first.ID}}
				switch field {
				case "title":
					body["title"], body["expected"] = "Renamed priority", map[string]string{"title": moved.Title}
				case "description":
					body["description"] = "Changed description"
				case "owner":
					body["owner"] = "bob"
				}
				return rankRequest{path: alias + "/" + moved.ID, body: body, rowLock: field == "title"}
			}})
		}
	}
	return rows
}

func dependencyKeys(projects ...string) []string {
	keys := []string{"dependency:deployment"}
	for _, p := range projects {
		keys = append(keys, "dependency:"+p)
	}
	return keys
}

func TestEachRankWriteTakesTheRankLockInTheOneOrder(t *testing.T) {
	t.Parallel()
	for _, row := range rankOrderRows() {
		t.Run(row.name, func(t *testing.T) {
			trace := &storetest.StatementTrace{}
			options := row.options
			options.tracer = trace
			if options.settle == 0 {
				options.settle = time.Hour // Leave other requests' settlements out of the fixture.
			}
			h, database, _ := newTestServer(t, options)
			request := row.ready(t, h, database)
			method, _, _ := strings.Cut(row.route, " ")
			ctx := storetest.MarkStatements(testwait.Context(t), row.name)
			r := newDispatchRequest(t, method, request.path, request.body, "alice").WithContext(ctx)
			answer := httptest.NewRecorder()
			h.ServeHTTP(answer, r)
			want := http.StatusOK
			if method == http.MethodPost {
				want = http.StatusCreated
			}
			if answer.Code != want {
				t.Fatalf("%s %s: status=%d want %d: %s", method, request.path, answer.Code, want, answer.Body)
			}
			var newIssue string
			if method == http.MethodPost && request.project != "" {
				newIssue = decodeBody[struct{ Key string }](t, answer).Key
				if newIssue == "" {
					t.Fatal("create did not answer the new issue key")
				}
			}
			assertRankStatementOrder(t, trace, row.name, request, newIssue)
		})
	}
	t.Run("issue_create_parent_checks", testCreateParentCheckOrder)
}

func testCreateParentCheckOrder(t *testing.T) {
	trace := &storetest.StatementTrace{}
	rig := newControllerAPIRig(t, testServerOptions{tracer: trace, settle: time.Hour})
	const token = "controller"
	rig.saySession(token, brokerTestProject, brokerTestSession)
	rig.publishRevision(t, brokerTestProject, new(brokerTestSession), 1)
	p0 := rig.issue(t, brokerTestProject, "P0 ancestor", map[string]any{"priority": 0})
	p0Parent := rig.issue(t, brokerTestProject, "Parent that inherits P0", map[string]any{"parent": p0.Key})
	p1Parent := rig.issue(t, brokerTestProject, "P1 parent", map[string]any{"priority": 1})
	for _, row := range []struct {
		name, parent   string
		priority       *int
		controllerRead bool
	}{
		{name: "non_p0", parent: p1Parent.Key},
		{name: "inherited_p0", parent: p0Parent.Key, controllerRead: true},
		{name: "explicit_p0", parent: p1Parent.Key, priority: new(0), controllerRead: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := controllerIssueBody(brokerTestProject, "Child "+row.name, map[string]any{"parent": row.parent})
			if row.priority != nil {
				body["priority"] = *row.priority
			}
			request := rankRequest{
				path: "/api/v1/issues", body: body, project: brokerTestProject,
				locks: dependencyKeys(brokerTestProject), parentChecks: true, controllerRead: row.controllerRead,
			}
			ctx := storetest.MarkStatements(testwait.Context(t), t.Name())
			r := rig.caller.presenting(t, http.MethodPost, request.path, token, body).WithContext(ctx)
			made := createdIssue(t, "create under a parent", rig.serve(r))
			assertRankStatementOrder(t, trace, t.Name(), request, made.Key)
		})
	}
}

func TestCreateRechecksProvenSessionsUnderTheProjectOwnerLock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		priority int
		labels   []string
		code     apicode.Code
	}{
		{name: "inherited_p0", priority: 0, code: apicode.OAuthScopeRequired},
		{name: "spec_writer", priority: 1, labels: []string{"legion"}, code: apicode.DocumentWriterNotArchitect},
	} {
		t.Run(row.name, func(t *testing.T) {
			pause := storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
				return s.SQL == specWriterOfRowSQL
			})
			defer pause.Release()
			h, database, _ := newTestServer(t, testServerOptions{tracer: pause, settle: time.Hour})
			createTestProject(t, h, rankTestProject)
			parent := createdIssue(t, "create parent", dispatchRequest(t, h, http.MethodPost, "/api/v1/issues",
				controllerIssueBody(rankTestProject, "Parent", map[string]any{"priority": row.priority, "labels": row.labels}), "alice"))
			actor := sessionActor()
			holdRole(t, h, parent.Key, "architect", actor["id"].(string))
			body := controllerIssueBody(rankTestProject, "Control create", map[string]any{"parent": parent.Key, "actor": actor})
			requireTaken(t, "create with proven sessions left off",
				sessionRequest(t, h, http.MethodPost, "/api/v1/issues", body), http.StatusCreated)

			const title = "Create during the setting change"
			body["title"] = title
			ctx := testwait.Context(t)
			r := brokerRequest(t, http.MethodPost, "/api/v1/issues", body, "Bearer agent-token", "")
			r = r.WithContext(storetest.MarkStatements(ctx, t.Name()))
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				h.ServeHTTP(response, r)
				answer <- response
			}()
			testwait.Receive(t, "create's final parent check", pause.Arrived())
			// If the check moved after the lock, do not wait for a PUT that cannot finish.
			owners, err := store.TryLockOwners(ctx, database.Pool, store.ProjectOwner(rankTestProject))
			if err != nil || len(owners) != 1 {
				t.Fatalf("project owner lock before enabling proven sessions: got owners %v, error %v", owners, err)
			}
			setting := newDispatchRequest(t, http.MethodPut, "/api/v1/projects/"+rankTestProject+"/proven-sessions", nil, "alice")
			enabled := httptest.NewRecorder()
			h.ServeHTTP(enabled, setting.WithContext(ctx))
			requireTaken(t, "enable proven sessions before the create takes the owner lock", enabled, http.StatusOK)
			pause.Release()
			refused := testwait.Receive(t, "create after enabling proven sessions", answer)
			requireRefused(t, refused, http.StatusForbidden, row.code.V1Name())

			alreadyOn := sessionRequest(t, h, http.MethodPost, "/api/v1/issues", body)
			_, gotText := refusalOf(t, refused)
			_, wantText := refusalOf(t, alreadyOn)
			if alreadyOn.Code != refused.Code || gotText != wantText ||
				refused.Header().Get("WWW-Authenticate") != alreadyOn.Header().Get("WWW-Authenticate") {
				t.Errorf("racing create returned %d %s; with proven sessions already on: %d %s",
					refused.Code, refused.Body, alreadyOn.Code, alreadyOn.Body)
			}
			if wrote := countRows(t, database, `select count(*) from issues where project_key = $1 and title = $2`, rankTestProject, title); wrote != 0 {
				t.Errorf("refused create wrote %d issues, want none", wrote)
			}
		})
	}
}

func assertRankStatementOrder(t *testing.T, trace *storetest.StatementTrace, name string, request rankRequest, newIssue string) {
	t.Helper()
	var rankTx []storetest.TracedStatement
	var listing strings.Builder
	rankIndex, rankCount := -1, 0
	for n, tx := range trace.Transactions(name) {
		fmt.Fprintf(&listing, "\ntransaction %d (backend %d):", n+1, tx[0].PID)
		for i, s := range tx {
			e := storetest.ClassifyStatement(s)
			fmt.Fprintf(&listing, "\n  %02d %-18s %s %v %v", i, e.Class, s, e.Keys, e.Tables)
			if e.Class == storetest.RankLock {
				rankTx, rankIndex = tx, i
				rankCount++
			}
		}
	}
	if rankCount != 1 {
		t.Fatalf("rank lock statements = %d, want exactly one:%s", rankCount, listing.String())
	}
	wantRanks := []string{"hashtext:priority-rank"}
	if request.project != "" {
		projects := request.rankProjects
		if len(projects) == 0 {
			projects = []string{request.project}
		}
		wantRanks = nil
		for _, project := range projects {
			wantRanks = append(wantRanks, "hashtext:issue-rank:"+project)
		}
	}
	if found := storetest.ClassifyStatement(rankTx[rankIndex]).Keys; !slices.Equal(found, wantRanks) {
		t.Errorf("statement %d: rank lock keys = %v, want %v", rankIndex, found, wantRanks)
	}

	// Keep each key's first index, not its last: an event can repeat an owner lock
	// already held before allocation. The number's UPDATE is the only write allowed above it.
	owners, acquired := map[string]int{}, map[string]int{}
	projectNumber, rowLock := -1, -1
	for i, s := range rankTx {
		e := storetest.ClassifyStatement(s)
		for _, owner := range e.Owners {
			if _, held := owners[owner]; !held {
				owners[owner] = i
			}
			if newIssue != "" && owner == store.IssueOwner(newIssue).LockKey() {
				t.Errorf("(b) statement %d takes the new issue's owner lock %s", i, owner)
			}
		}
		if e.Class == storetest.DependencyLock && i > rankIndex {
			t.Errorf("(a) dependency lock at %d follows rank lock at %d", i, rankIndex)
		}
		if e.Class == storetest.RowLock {
			rowLock = i
		}
		numberWrite := newIssue != "" && e.Class == storetest.RowWrite && slices.Equal(e.Tables, []string{"projects"}) &&
			strings.HasPrefix(s.String(), "update projects set next_number = next_number + 1 where key = $1 ") &&
			len(s.Args) != 0 && s.Args[0] == request.project
		if numberWrite {
			if projectNumber != -1 {
				t.Errorf("(b) project number written more than once at statements %d and %d", projectNumber, i)
			}
			projectNumber = i
		}
		if i < rankIndex {
			switch e.Class {
			case storetest.PlainRead, storetest.DependencyLock, storetest.ProjectLock, storetest.IssueLock, storetest.AdvisoryLock:
			case storetest.TransactionSQL:
				if i != 0 {
					t.Errorf("(d) transaction control at %d precedes rank lock at %d", i, rankIndex)
				}
			case storetest.RowLock, storetest.RowWrite:
				if !numberWrite {
					t.Errorf("(d/e) %s %v at %d precedes rank lock at %d", e.Class, e.Tables, i, rankIndex)
				}
			}
		}
		for _, key := range e.Keys {
			if _, held := acquired[key]; !held {
				acquired[key] = i
			}
			if i > rankIndex && acquired[key] >= rankIndex {
				t.Errorf("(f) %s at %d takes %s not held before rank lock at %d", e.Class, i, key, rankIndex)
			}
		}
	}
	if newIssue != "" {
		owner, ok := owners[store.ProjectOwner(request.project).LockKey()]
		if !ok || projectNumber <= owner || projectNumber >= rankIndex {
			t.Errorf("(b) want project owner lock, number update, rank lock in order; got owner=%d (seen=%t) number=%d rank=%d", owner, ok, projectNumber, rankIndex)
		}
		if request.parentChecks {
			lastDependency := -1
			for _, key := range request.locks {
				lastDependency = max(lastDependency, acquired[key])
			}
			assertCreateParentChecks(t, rankTx, request, lastDependency, owner, rankIndex)
		}
	}
	for _, key := range request.owners {
		owner := store.IssueOwner(key).LockKey()
		if i, ok := owners[owner]; !ok || i >= rankIndex {
			t.Errorf("(c) %s lock at %d (seen=%t), want before rank lock at %d", owner, i, ok, rankIndex)
		}
	}
	if len(request.rankProjects) > 1 {
		first := -1
		for _, key := range request.owners {
			at, ok := owners[store.IssueOwner(key).LockKey()]
			if !ok {
				continue
			}
			if first < 0 {
				first = at
			}
			if first != at {
				t.Errorf("equal run owner %s first locked at %d, want the one canonical call at %d", key, at, first)
			}
		}
	}
	for _, key := range request.locks {
		if i, ok := acquired[key]; !ok || i >= rankIndex {
			t.Errorf("(a/c) %s at %d (seen=%t), want before rank lock at %d", key, i, ok, rankIndex)
		}
	}
	if request.rowLock && rowLock < 0 {
		t.Error("fixture did not reach the expected row-lock statement")
	}
	if t.Failed() {
		t.Logf("statement order:%s", listing.String())
	}
}

// Match the reads in the create's transaction, not the preflight on the pool.
func assertCreateParentChecks(t *testing.T, tx []storetest.TracedStatement, request rankRequest, dependency, owner, rank int) {
	t.Helper()
	index := func(prefix string) int {
		return slices.IndexFunc(tx, func(s storetest.TracedStatement) bool {
			return strings.HasPrefix(s.String(), prefix)
		})
	}
	readAfter := dependency
	parentCheck := func(name, prefix string) {
		at := index(prefix)
		if at <= readAfter || at >= owner {
			t.Errorf("%s at %d, want after statement %d and before project owner lock %d", name, at, readAfter, owner)
		}
		readAfter = max(readAfter, at)
	}
	parentCheck("read parent", "select i.project_key, i.assignee, p.visibility")
	if _, explicit := request.body["priority"]; !explicit {
		parentCheck("read parent priority chain", "with recursive subjects as (select $1::text as key),")
		if request.controllerRead {
			parentCheck("read parent's architect role", "select role from issue_role_session_holders where issue_key = $1 and session = $2")
		}
	}
	parentCheck("read parent depth", "with recursive up as (")
	parentCheck("read spec writer standing", strings.Join(strings.Fields(strings.ToLower(specWriterOfRowSQL)), " "))

	number := index("select next_number, proven_sessions, visibility = 'private'")
	var reads []int
	for i, s := range tx {
		if strings.Contains(s.String(), "project_controllers") {
			reads = append(reads, i)
		}
	}
	if request.controllerRead {
		if number <= owner || len(reads) != 1 || reads[0] <= number || reads[0] >= rank {
			t.Errorf("controller reads at %v, want one after project owner lock %d and number read %d, before rank lock %d", reads, owner, number, rank)
		}
	} else if len(reads) != 0 {
		t.Errorf("controller reads at %v, want none for a non-P0 create", reads)
	}
}

const rankModule = "github.com/sjawhar/envoy/"
const rankAllocatorPackage = rankModule + "internal/dispatch/store/rankorder"

// TestEveryRankWriterHasALockOrderRow compares the routes and functions in the table with
// executable source.
func TestEveryRankWriterHasALockOrderRow(t *testing.T) {
	t.Parallel()
	writers, calls := rankWriterGraph(t)
	foundWriters := make(map[string]bool, len(writers))
	for writer := range writers {
		foundWriters[path.Base(writer.pkg)+"."+writer.name] = true
	}
	coveredWriters, coveredRoutes := map[string]bool{}, map[string]bool{}
	for _, row := range rankOrderRows() {
		coveredRoutes[row.route] = true
		for _, writer := range row.writers {
			coveredWriters[writer] = true
		}
	}
	for _, writer := range slices.Sorted(maps.Keys(coveredWriters)) {
		if !foundWriters[writer] {
			t.Errorf("%s: no such caller of a rank allocator entry (rankAllocatorEntry)", writer)
		}
	}
	for _, writer := range slices.Sorted(maps.Keys(foundWriters)) {
		if !coveredWriters[writer] {
			t.Errorf("%s calls the rank allocator but has no lock-order row", writer)
		}
	}

	type mountedRankRoute struct {
		handler  rankCallable
		requests []any
	}
	routes := map[string]mountedRankRoute{}
	for _, declared := range routeRegistry {
		routes[declared.Method+" "+declared.Pattern] = mountedRankRoute{rankRouteHandler(declared.Handler), []any{declared.Shape.Request}}
	}
	for _, mounted := range (&server{}).routes() {
		if !mounted.columns { // routeDecl is covered above using its original handler.
			continue
		}
		requests := []any{mounted.shape().Request}
		for _, arm := range mounted.Body.Arms {
			requests = append(requests, arm)
		}
		routes[mounted.Method+" "+mounted.Pattern] = mountedRankRoute{rankRouteHandler(mounted.Handler), requests}
	}
	rankless := map[string]string{
		"POST /api/v1/issues/{key}/status-change": "The status-change plan sets status and parent, never rank.",
	}
	for _, route := range slices.Sorted(maps.Keys(routes)) {
		mounted := routes[route]
		if reason, excepted := rankless[route]; excepted {
			for _, body := range mounted.requests {
				if declaresRankPlacement(body) {
					t.Errorf("%s is rankless (%s) but its declared request takes rank", route, reason)
				}
			}
			continue
		}
		if !coveredRoutes[route] && reachesRankWriter(mounted.handler, calls, writers, map[rankCallable]bool{}) {
			t.Errorf("%s reaches a rank writer but has neither a lock-order row nor a rankless entry", route)
		}
	}
}

type rankCallable struct {
	pkg, name string
	method    bool
}

func rankRouteHandler(handler any) rankCallable {
	full := runtime.FuncForPC(reflect.ValueOf(handler).Pointer()).Name()
	i := strings.LastIndex(full, "/") + 1
	base, symbol, _ := strings.Cut(full[i:], ".")
	_, method, isMethod := strings.Cut(symbol, ".")
	if isMethod {
		symbol = method
	}
	return rankCallable{full[:i] + base, strings.TrimSuffix(symbol, "-fm"), isMethod}
}

func reachesRankWriter(fn rankCallable, calls map[rankCallable][]rankCallable, writers, seen map[rankCallable]bool) bool {
	if seen[fn] {
		return false
	}
	seen[fn] = true
	return writers[fn] || slices.ContainsFunc(calls[fn], func(callee rankCallable) bool {
		return reachesRankWriter(callee, calls, writers, seen)
	})
}

func rankWriterGraph(t *testing.T) (map[rankCallable]bool, map[rankCallable][]rankCallable) {
	t.Helper()
	writers, calls := map[rankCallable]bool{}, map[rankCallable][]rankCallable{}
	for _, source := range moduleSources(t) {
		dir, err := filepath.Rel(moduleRoot, filepath.Dir(source.path))
		if err != nil {
			t.Fatal(err)
		}
		dir = filepath.ToSlash(dir)
		if dir != "." && slices.ContainsFunc(strings.Split(dir, "/"), func(part string) bool {
			return strings.HasPrefix(part, ".") || part == "testdata" || part == "vendor" || part == "node_modules"
		}) {
			continue
		}
		pkg := rankModule + dir
		imports := map[string]string{}
		for _, imp := range source.file.Imports {
			target, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			alias := path.Base(target)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			imports[alias] = target
		}
		for _, decl := range source.file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			caller := rankCallable{pkg, fn.Name.Name, fn.Recv != nil}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := rankCallable{pkg: pkg}
				switch f := call.Fun.(type) {
				case *ast.Ident:
					if f.Obj != nil && f.Obj.Kind != ast.Fun {
						return true
					}
					callee.name = f.Name
					if f.Obj == nil && imports["."] == rankAllocatorPackage && rankAllocatorEntry(f.Name) {
						callee.pkg = rankAllocatorPackage
					}
				case *ast.SelectorExpr:
					callee.name = f.Sel.Name
					if x, ok := f.X.(*ast.Ident); ok && x.Obj == nil && imports[x.Name] != "" {
						callee.pkg = imports[x.Name]
					} else {
						callee.method = true
					}
				default:
					return true
				}
				if pkg != rankAllocatorPackage && callee.pkg == rankAllocatorPackage && !callee.method &&
					rankAllocatorEntry(callee.name) {
					writers[caller] = true
				}
				if strings.HasPrefix(callee.pkg, rankModule) {
					calls[caller] = append(calls[caller], callee)
				}
				return true
			})
		}
	}
	return writers, calls
}

func rankAllocatorEntry(name string) bool {
	return slices.Contains([]string{"Lock", "Allocate", "AllocateNewIssue", "PlaceOnBoard", "LockPlacement", "WaitRankLock", "AllocateMove", "WriteRun"}, name)
}

func TestAChildCreateAndARankMoveOfItsParentBothCommit(t *testing.T) {
	// Not parallel: testChildCreateAndRankPatch swaps the process's default logger.
	testChildCreateAndRankPatch(t, false)
}

func TestAChildCreateAndARankAndStatusPatchOfItsSiblingBothCommit(t *testing.T) {
	// Not parallel: testChildCreateAndRankPatch swaps the process's default logger.
	testChildCreateAndRankPatch(t, true)
}

func testChildCreateAndRankPatch(t *testing.T, moveSibling bool) {
	t.Helper()
	trace := &storetest.StatementTrace{}
	pause := storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
		return s.Request == "create child" && storetest.ClassifyStatement(s).Class == storetest.RankLock
	})
	options := testServerOptions{parentStatusRule: true, settle: time.Hour}
	traced := options
	traced.tracer = storetest.CombineTracers(trace, pause)
	h, database, _ := newTestServer(t, traced)
	create, move, before := seedChildRankRace(t, h, database, moveSibling)
	logged := captureLog(t) // The default logger swap requires a non-parallel test.
	first, second := runRankRace(t, h, database, trace, pause, create, move)
	assertRankRaceResults(t, trace, create, move, first, second, logged.Lines("40P01"))
	got := boardRankRaceStateOf(t, database, before)

	var serial []boardRankRaceState
	for _, createFirst := range []bool{true, false} {
		h, database, _ := newTestServer(t, options)
		create, move, before := seedChildRankRace(t, h, database, moveSibling)
		if !createFirst {
			create, move = move, create
		}
		commitSerialRankCalls(t, h, create, move)
		serial = append(serial, boardRankRaceStateOf(t, database, before))
	}
	if !reflect.DeepEqual(got, serial[0]) && !reflect.DeepEqual(got, serial[1]) {
		t.Errorf("final board and events = %+v, want one of the serial states %+v", got, serial)
	}
}

func seedChildRankRace(t *testing.T, h http.Handler, database *store.Store, moveSibling bool) (rankRaceCall, rankRaceCall, int64) {
	t.Helper()
	createTestProject(t, h, rankTestProject)
	parent := seedPriorityIssue(t, h, rankTestProject, "Parent", "in_progress", "", nil)
	child := seedPriorityIssue(t, h, rankTestProject, "Existing child", "", parent, nil)
	anchor := seedPriorityIssue(t, h, rankTestProject, "End of board", "", "", nil)
	create := rankRaceCall{"create child", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rankTestProject, "title": "New child", "parent": parent, "force": true,
	}, http.StatusCreated}
	name, moved := "move parent", parent
	body := map[string]any{"rank": map[string]string{"after": anchor}}
	if moveSibling {
		name, moved = "move sibling and change status", child
		body["status"] = "todo"
	}
	move := rankRaceCall{name, http.MethodPatch, "/api/v1/issues/" + moved, body, http.StatusOK}
	var before int64
	if err := database.Pool.QueryRow(testwait.Context(t), `select max(id) from events`).Scan(&before); err != nil {
		t.Fatalf("read event cursor after seeding the board: %v", err)
	}
	return create, move, before
}

type boardRankRaceEntry struct{ Key, Rank, Status, Parent string }

type boardRankRaceEvent struct{ Type, Issue, Payload string }

type boardRankRaceState struct {
	Issues []boardRankRaceEntry
	Events []boardRankRaceEvent
}

func boardRankRaceStateOf(t *testing.T, database *store.Store, after int64) boardRankRaceState {
	t.Helper()
	ctx := testwait.Context(t)
	issues := readRankRaceBoard(t, ctx, database, rankTestProject)
	checkStrictRanks(issues, func(issue boardRankRaceEntry) string { return issue.Rank }, func(previous, next boardRankRaceEntry) {
		t.Errorf("issue ranks are not strictly increasing: %s then %s", previous.Rank, next.Rank)
	})
	state := boardRankRaceState{Issues: issues}
	// Compare the event order and the write's fields, not timestamps or generated artifact IDs.
	rows, err := database.Pool.Query(ctx, `
		select type, coalesce(issue_key, ''),
			jsonb_strip_nulls(jsonb_build_object(
				'child_key', payload->'child_key', 'from', payload->'from', 'to', payload->'to',
				'parent', payload->'parent', 'status', payload->'status', 'rank', payload->'rank',
				'changed', payload->'changed', 'ancestors', payload->'ancestors'))::text
		from events where id > $1 order by id
	`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var event boardRankRaceEvent
		if err := rows.Scan(&event.Type, &event.Issue, &event.Payload); err != nil {
			t.Fatal(err)
		}
		state.Events = append(state.Events, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return state
}

// rankCyclePause also accepts a lock at the head of a LockOwnersAndRead batch.
// Pause at batch end: the read immediately after the lock was already sent to Postgres.
type rankCyclePause struct{ *storetest.StatementPause }

func (p rankCyclePause) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if len(data.Batch.QueuedQueries) == 0 {
		return ctx
	}
	first := data.Batch.QueuedQueries[0]
	return p.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: first.SQL, Args: first.Arguments})
}

func (rankCyclePause) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (p rankCyclePause) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: data.Err})
}

func pauseRankCycle(call string, classes ...storetest.StatementClass) rankCyclePause {
	return rankCyclePause{storetest.NewStatementPause(func(s storetest.TracedStatement) bool {
		return s.Request == call && slices.Contains(classes, storetest.ClassifyStatement(s).Class)
	})}
}

const (
	rankCycleProject = "CORE"
	rankCycleIssue   = "CORE-2"
	rankCycleNewKey  = "CORE-5"
)

type rankCycleFixture struct {
	create, mark rankRaceCall
	thread       string
	cutoff       time.Time
}

func seedRankCycle(t *testing.T, h http.Handler, database *store.Store) rankCycleFixture {
	t.Helper()
	createTestProject(t, h, rankCycleProject)
	for n := 1; n <= 4; n++ {
		key := seedPriorityIssue(t, h, rankCycleProject, fmt.Sprintf("Board card %d", n), "", "", nil)
		if want := fmt.Sprintf("CORE-%d", n); key != want {
			t.Fatalf("seeded issue %s, want %s", key, want)
		}
	}
	root := createThreadComment(t, h, rankCycleIssue, map[string]any{"body": "Ready?"}, "alice")
	sessionComment(t, h, "/api/v1/issues/"+rankCycleIssue+"/comments", map[string]any{"body": "Yes.", "reply_to": root.ID})
	cutoff := databaseNow(t, database.Pool)
	if before, _ := readThrough(t, database, root.ID); !before.Before(cutoff) {
		t.Fatalf("seed thread read through %s, want before the mark %s", before, cutoff)
	}
	return rankCycleFixture{
		create: rankRaceCall{"create", http.MethodPost, "/api/v1/issues", map[string]any{
			"project": rankCycleProject, "title": "New board card", "force": true,
		}, http.StatusCreated},
		mark: rankRaceCall{"read mark", http.MethodPut, "/api/v1/me/threads/" + root.ID + "/read", map[string]any{
			"read_through": cutoff.UTC().Format(time.RFC3339Nano),
		}, http.StatusNoContent},
		thread: root.ID,
		cutoff: cutoff,
	}
}

func (f rankCycleFixture) requireReadMark(t *testing.T, database *store.Store) {
	t.Helper()
	if through, _ := readThrough(t, database, f.thread); !through.Equal(f.cutoff) {
		t.Errorf("read through %s, want %s", through, f.cutoff)
	}
	if got := countEvents(t, database, "user_thread_state.updated"); got != 1 {
		t.Errorf("read mark events = %d, want 1", got)
	}
}

type rankCycleBoard struct {
	issues     []boardRankRaceEntry
	nextNumber int
}

func readRankCycleBoard(t *testing.T, database *store.Store) rankCycleBoard {
	t.Helper()
	ctx := testwait.Context(t)
	issues := readRankRaceBoard(t, ctx, database, rankCycleProject)
	checkStrictRanks(issues, func(issue boardRankRaceEntry) string { return issue.Rank }, func(previous, next boardRankRaceEntry) {
		t.Errorf("board ranks are not strictly increasing: %+v then %+v", previous, next)
	})
	state := rankCycleBoard{issues: issues}
	if err := database.Pool.QueryRow(ctx, `select next_number from projects where key = $1`, rankCycleProject).Scan(&state.nextNumber); err != nil {
		t.Fatal(err)
	}
	return state
}

func readRankRaceBoard(t *testing.T, ctx context.Context, database *store.Store, project string) []boardRankRaceEntry {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select key, rank, status, coalesce(parent_key, '') from issues
		where project_key = $1 order by rank, key
	`, project)
	if err != nil {
		t.Fatal(err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[boardRankRaceEntry])
	if err != nil {
		t.Fatal(err)
	}
	return issues
}

func checkStrictRanks[T any](items []T, rankOf func(T) string, outOfOrder func(previous, next T)) {
	for i := 1; i < len(items); i++ {
		if rankOf(items[i-1]) >= rankOf(items[i]) {
			outOfOrder(items[i-1], items[i])
		}
	}
}

func holdsRankCycleIssue(t *testing.T, ctx context.Context, database *store.Store, pid uint32, issue string) bool {
	t.Helper()
	var held bool
	if err := database.Pool.QueryRow(ctx, `select exists(select 1 from pg_locks l where `+issueOwnerLockKey+
		` and l.pid = $3 and l.granted and l.mode = 'ExclusiveLock')`,
		store.IssueOwner(issue).LockKey(), store.OwnerLockNamespace, pid).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func rankCycleAnswer(t *testing.T, trace *storetest.StatementTrace, call rankRaceCall, answer <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	response := testwait.Receive(t, call.name+" to answer", answer)
	if response.Code != call.status {
		t.Errorf("%s: status=%d want %d: %s", call.name, response.Code, call.status, response.Body)
	}
	for _, statement := range trace.Statements(call.name) {
		var pgErr *pgconn.PgError
		if errors.As(statement.Err, &pgErr) && pgErr.Code == "40P01" {
			t.Errorf("%s: %v at %s", call.name, pgErr, statement)
		}
	}
	return response
}

func TestACreateARankMoveAndAReadMarkOfOneProjectAllCommit(t *testing.T) {
	// Not parallel: captureLog swaps the process's default logger.
	trace := &storetest.StatementTrace{}
	createPause := pauseRankCycle("create", storetest.ProjectLock)
	movePause := pauseRankCycle("rank move", storetest.IssueLock, storetest.RankLock)
	h, database, _ := newTestServer(t, testServerOptions{
		settle: time.Hour, tracer: storetest.CombineTracers(trace, createPause, movePause),
	})
	fixture := seedRankCycle(t, h, database)
	ctx, cancel := context.WithTimeout(testwait.Context(t), testwait.Bounded(t, 30*time.Second, time.Second))
	defer cancel()
	defer createPause.Release()
	defer movePause.Release()
	move := rankRaceCall{"rank move", http.MethodPatch, "/api/v1/issues/" + rankCycleIssue,
		map[string]any{"rank": map[string]string{"after": "CORE-4"}}, http.StatusOK}
	logged := captureLog(t)
	created := fixture.create.start(t, ctx, h)
	project := awaitRankRacePause(t, ctx, fixture.create, created, createPause.Arrived())
	moved := move.start(t, ctx, h)
	patch := awaitRankRacePause(t, ctx, move, moved, movePause.Arrived())
	marked := fixture.mark.start(t, ctx, h)
	// The PATCH's first lock decides whom the mark waits on: the PATCH, while that lock is the
	// issue's owner lock. The negative control is a PATCH that takes the rank lock first: the mark
	// then takes the issue lock and waits on the create, and the three close a cycle. The test
	// runs both schedules to their answers, so that order fails on its 40P01.
	holder, issueOwner := patch.PID, patch.PID
	if storetest.ClassifyStatement(patch).Class == storetest.RankLock {
		holder, issueOwner = project.PID, 0
	}
	markPID := awaitRankRaceWait(t, ctx, database, trace, fixture.mark, marked, holder)
	if issueOwner == 0 {
		issueOwner = markPID
	}
	if !holdsRankCycleIssue(t, ctx, database, issueOwner, rankCycleIssue) {
		t.Fatalf("backend %d does not hold %s's owner lock", issueOwner, rankCycleIssue)
	}
	createPause.Release()
	movePause.Release()
	rankCycleAnswer(t, trace, fixture.create, created)
	rankCycleAnswer(t, trace, move, moved)
	rankCycleAnswer(t, trace, fixture.mark, marked)
	if lines := logged.Lines("40P01"); lines != "" {
		t.Errorf("handler logged a deadlock: %s", lines)
	}
	if t.Failed() {
		return
	}
	fixture.requireReadMark(t, database)
	got := readRankCycleBoard(t, database)
	if got.nextNumber != 6 {
		t.Errorf("next issue number = %d, want 6", got.nextNumber)
	}
	var serial []rankCycleBoard
	for _, createFirst := range []bool{true, false} {
		h, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		fixture := seedRankCycle(t, h, database)
		first, second := fixture.create, move
		if !createFirst {
			first, second = second, first
		}
		commitSerialRankCalls(t, h, first, second, fixture.mark)
		fixture.requireReadMark(t, database)
		serial = append(serial, readRankCycleBoard(t, database))
	}
	if !slices.ContainsFunc(serial, func(want rankCycleBoard) bool {
		return got.nextNumber == want.nextNumber && slices.Equal(got.issues, want.issues)
	}) {
		t.Errorf("board and issue number = %+v, want one of the serial states %+v", got, serial)
	}
}

func TestACreateARankMoveNamingItsKeyAndAReadMarkAllFinish(t *testing.T) {
	// Not parallel: captureLog swaps the process's default logger.
	for _, row := range []struct {
		name, code, message string
		body                map[string]any
	}{
		{"neighbour", "RANK_INPUT", "rank neighbor does not exist", map[string]any{
			"rank": map[string]string{"after": rankCycleNewKey},
		}},
		{"parent", "PARENT_INPUT", "parent issue CORE-5 not found", map[string]any{
			"parent": rankCycleNewKey, "rank": map[string]string{"after": "CORE-4"},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			trace := &storetest.StatementTrace{}
			pause := pauseRankCycle("create", storetest.ProjectLock)
			h, database, _ := newTestServer(t, testServerOptions{
				settle: time.Hour, tracer: storetest.CombineTracers(trace, pause),
			})
			fixture := seedRankCycle(t, h, database)
			before := readRankCycleBoard(t, database)
			move := rankRaceCall{"rank move naming the next issue", http.MethodPatch, "/api/v1/issues/" + rankCycleIssue, row.body, http.StatusBadRequest}
			ctx, cancel := context.WithTimeout(testwait.Context(t), testwait.Bounded(t, 30*time.Second, time.Second))
			defer cancel()
			defer pause.Release()
			logged := captureLog(t)
			created := fixture.create.start(t, ctx, h)
			project := awaitRankRacePause(t, ctx, fixture.create, created, pause.Arrived())
			marked := fixture.mark.start(t, ctx, h)
			markPID := awaitRankRaceWait(t, ctx, database, trace, fixture.mark, marked, project.PID)
			if !holdsRankCycleIssue(t, ctx, database, markPID, rankCycleIssue) {
				t.Fatalf("read mark waiting on the project does not hold %s", rankCycleIssue)
			}
			moved := move.start(t, ctx, h)
			patchPID := awaitRankRaceWait(t, ctx, database, trace, move, moved, markPID)
			if holdsRankCycleIssue(t, ctx, database, patchPID, rankCycleNewKey) {
				// Still release the create so a regression can show the resulting deadlock.
				t.Errorf("PATCH holds %s before its row exists", rankCycleNewKey)
			}
			pause.Release()
			create := rankCycleAnswer(t, trace, fixture.create, created)
			patch := rankCycleAnswer(t, trace, move, moved)
			rankCycleAnswer(t, trace, fixture.mark, marked)
			if lines := logged.Lines("40P01"); lines != "" {
				t.Errorf("handler logged a deadlock: %s", lines)
			}
			if t.Failed() {
				return
			}
			if key := decodeBody[struct{ Key string }](t, create).Key; key != rankCycleNewKey {
				t.Errorf("create answered %s, want %s", key, rankCycleNewKey)
			}
			refusal := decodeBody[errorBody](t, patch)
			if refusal.Code != row.code || refusal.Error != row.message {
				t.Errorf("PATCH refusal = %+v, want %s: %s", refusal, row.code, row.message)
			}
			fixture.requireReadMark(t, database)
			after := readRankCycleBoard(t, database)
			if after.nextNumber != 6 || len(after.issues) != 5 || after.issues[4].Key != rankCycleNewKey || !slices.Equal(after.issues[:4], before.issues) {
				t.Errorf("board before = %+v; after = %+v, want only %s appended", before, after, rankCycleNewKey)
			}
		})
	}
}
