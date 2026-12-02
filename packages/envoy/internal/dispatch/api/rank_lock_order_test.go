package api

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rankTestProject = "ACME"

// rankRequest describes the actual request; the table also names the mounted route
// independently, so a fixture using one API version cannot cover the other's declaration.
type rankRequest struct {
	path    string
	body    map[string]any
	project string
	owners  []string
	locks   []string
	rowLock bool
}

type rankOrderRow struct {
	name, route string
	writers     []string
	options     testServerOptions
	ready       func(*testing.T, http.Handler, *store.Store) rankRequest
}

func rankOrderRows() []rankOrderRow {
	createWriters := []string{"api.createIssueFrom", "api.newIssueRank"}
	patchWriters := []string{"api.writeIssue", "api.rankForInput"}
	priorityCreateWriters := []string{"prioritystore.RankAt"}
	priorityPatchWriters := []string{"api.patchPriorityFrom"}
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
		patch("close_with_open_ask", testServerOptions{}, func(t *testing.T, h http.Handler, database *store.Store) (string, rankRequest) {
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
	for _, row := range rankOrderRows() {
		t.Run(row.name, func(t *testing.T) {
			trace := &storetest.StatementTrace{}
			options := row.options
			options.tracer = trace
			if row.name != "issue_patch_close_with_open_ask" {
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
	wantRank := "hashtext:priority-rank"
	if request.project != "" {
		wantRank = "hashtext:issue-rank:" + request.project
	}
	if found := storetest.ClassifyStatement(rankTx[rankIndex]).Keys; !slices.Equal(found, []string{wantRank}) {
		t.Errorf("statement %d: rank lock keys = %v, want %s", rankIndex, found, wantRank)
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
	}
	for _, key := range request.owners {
		owner := store.IssueOwner(key).LockKey()
		if i, ok := owners[owner]; !ok || i >= rankIndex {
			t.Errorf("(c) %s lock at %d (seen=%t), want before rank lock at %d", owner, i, ok, rankIndex)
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

const rankModule = "github.com/sjawhar/envoy/"
const rankAllocatorPackage = rankModule + "internal/dispatch/store/rankorder"

// TestEveryRankWriterHasALockOrderRow compares the routes and functions in the table with
// executable source. It does not import rankorder, so it can report missing callers on the base.
func TestEveryRankWriterHasALockOrderRow(t *testing.T) {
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
			t.Errorf("%s: no such caller of rankorder.Lock or rankorder.Allocate", writer)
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
				if requestNamesRank(reflect.TypeOf(body), map[reflect.Type]bool{}) {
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

func requestNamesRank(typ reflect.Type, seen map[reflect.Type]bool) bool {
	if typ == nil {
		return false
	}
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array || typ.Kind() == reflect.Map {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || seen[typ] {
		return false
	}
	seen[typ] = true
	found := false
	collectDeclaredMembers(typ, func(name string, member reflect.Type) {
		found = found || name == "rank" || requestNamesRank(member, seen)
	})
	return found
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
	root := filepath.Join("..", "..", "..") // Test binaries run in the package directory.
	writers, calls := map[rankCallable]bool{}, map[rankCallable][]rankCallable{}
	files := token.NewFileSet()
	err := filepath.WalkDir(root, func(filename string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if filename != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "testdata" || entry.Name() == "vendor" || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			return nil
		}
		// Resolve identifiers within each file so a local call is not mistaken for a
		// declaration with the same name elsewhere in the package.
		parsed, err := parser.ParseFile(files, filename, nil, 0)
		if err != nil {
			return err
		}
		pkg, err := filepath.Rel(root, filepath.Dir(filename))
		if err != nil {
			return err
		}
		pkg = rankModule + filepath.ToSlash(pkg)
		imports := map[string]string{}
		for _, imp := range parsed.Imports {
			target, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			alias := path.Base(target)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			imports[alias] = target
		}
		for _, decl := range parsed.Decls {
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
					if f.Obj == nil && imports["."] == rankAllocatorPackage && (f.Name == "Lock" || f.Name == "Allocate") {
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
					(callee.name == "Lock" || callee.name == "Allocate") {
					writers[caller] = true
				}
				if strings.HasPrefix(callee.pkg, rankModule) {
					calls[caller] = append(calls[caller], callee)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return writers, calls
}

func TestAChildCreateAndARankMoveOfItsParentBothCommit(t *testing.T) {
	testChildCreateAndRankPatch(t, false)
}

func TestAChildCreateAndARankAndStatusPatchOfItsSiblingBothCommit(t *testing.T) {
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
	rows, err := database.Pool.Query(ctx, `
		select key, rank, status, coalesce(parent_key, '') from issues
		where project_key = $1 order by rank, key
	`, rankTestProject)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var state boardRankRaceState
	for rows.Next() {
		var issue boardRankRaceEntry
		if err := rows.Scan(&issue.Key, &issue.Rank, &issue.Status, &issue.Parent); err != nil {
			t.Fatal(err)
		}
		if n := len(state.Issues); n > 0 && state.Issues[n-1].Rank >= issue.Rank {
			t.Errorf("issue ranks are not strictly increasing: %s then %s", state.Issues[n-1].Rank, issue.Rank)
		}
		state.Issues = append(state.Issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// Compare the event order and the write's fields, not timestamps or generated artifact IDs.
	rows, err = database.Pool.Query(ctx, `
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
