package record

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// projectReadAllowed is each function of the daemon's source that may send a statement the walk
// classes as a project read of tree state without treelock.ProjectRead, or that may call
// treelock.AllowProjectRead, by the walk's package and name, with the reason. The repository-cache
// refresh publishes what it reads under a generation fence (the repository caches' generation): a
// record committed meanwhile is either in its read or added after it. It reads only through the
// fenced Store.LiveIssues until its writes take tree keys, and then reads under AllowProjectRead.
// The rest read no row of tree state: the walk lists them because their text names a table.
var projectReadAllowed = map[string]string{
	"internal/daemon workflowRuntime.refreshCacheRepositories": "generation-fenced publication, under AllowProjectRead (M7)",
	"internal/platform/pg Lock":                                "an advisory lock statement, which names the outbox only in its lock's key and reads no row",
	"internal/platform/pg TakeLock":                            "an advisory lock statement, which names the outbox only in its lock's key and reads no row",
	"internal/record readMergeSchema":                          "a read of the catalog, which names issues and pull_requests to to_regclass and reads no row",
	"internal/record Postgres.SessionClaim": "one session's claim, by the key (project, kind, name) of claim_sessions, " +
		"which the classifier does not read as a key predicate",
	"internal/store PodRecords.ClaimBySession": "one session's claim, by the claims' session index (md5(session) = md5($2) " +
		"and session = $2), which the classifier does not read as a key predicate",
	"internal/store PodRecords.ClaimInReleaseBySession": "one session's claim in a release, by the claims' session index, " +
		"which the classifier does not read as a key predicate",
	"internal/treelock withSessionClaims": "the claims of the sessions a scope names, by the key of claim_sessions, " +
		"which the classifier does not read as a key predicate",
	"internal/treelock withNewsTrees": "the claims of the standing deliveries that carry news of the scope's trees, read before the take",
	"internal/treelock withMergedTrees": "the pull requests a merge reads, by its branch and base, read before the take: the scope then " +
		"holds their trees, and a pull request that joins them after this read trips the write fence",
	"internal/treelock withRestingTrees": "the steps a cue writes onto, by the issue, document or request they rest on, read before the " +
		"take: the scope then holds their trees, and a step that starts resting after this read trips the write fence",
	"internal/treelock withIssueClaims": "the trees of the claims of the issues a claim fact names, by issue, read before the take: " +
		"the scope then holds them, and a claim that moves tree after this read trips the write fence",
	"internal/treelock recordedHeads": "whether a pull request is recorded on one head, by repository and branch, read before the take " +
		"as recordedPullRequests reads by number: the handler reads the head again in its transaction",
	"internal/treelock ProjectReadOfNews": "the news guard's own read: the claims of the standing deliveries that carry news of one tree",
	"internal/treelock projectReadOfIssueTrees": "the guard of ProjectReadOfAncestors and ProjectReadOfIssues, its own read: the issue " +
		"rows of the issues it is given, by key from an array (key = an element of unnest($1)), which the classifier does not read " +
		"as a key predicate",
}

// keyColumns are the columns whose comparison to a parameter binds a read of tree state to the rows
// of the key it names (isProjectRead). A read bound by another column is a project read to the
// classifier: give it the guard, or add its column here where the column names one key's rows.
var keyColumns = []string{"key", "issue", "tree", "token", "claim", "claim_token", "id", "issue_key", "artifact_id", "write_id", "outbox_row"}

// treeStateTables are the tables of the tree, issue, claim and pull_request fence classes.
func treeStateTables() []string {
	var tables []string
	for table, class := range FenceClasses {
		switch class.Kind {
		case "tree", "issue", "claim", "pull_request":
			tables = append(tables, table)
		}
	}
	slices.Sort(tables)
	return tables
}

// unreadReason is why the uses of one table's text in one function, under one label, are no
// project read the walk misses, and how many there are.
type unreadReason struct {
	uses   int
	reason string
}

// unreadTreeStateUses is each use of a tree-state table's text that the walk reads into no
// statement (claimwalk.UnreadUses), by its table, package, function and label, with how many such
// uses each holds and why none is a project read the walk misses. The walk lists every other
// statement of the table, so a use added to a function here, or a new function, fails the test
// until it is read or given its reason, and a use removed fails it too (unreadMismatches).
var unreadTreeStateUses = map[string]unreadReason{
	"claim_sessions internal/daemon supervision.suspendSessionConflicts: constant table text": {1, "an update an error log line tells the operator to run by hand; the daemon sends none"},
	"issues cmd/legion newStateCommand: constant table text":                                  {1, "the state command's help text; no statement"},
	"issues internal/record Postgres.ClearChangeGeneration: phases":                           {1, "a predicate of the clear's updates and deletes (runStatements), writes the write fence holds"},
	"issues internal/record Postgres.ClearChangeGeneration: where":                            {1, "a predicate of the clear's updates and deletes (runStatements), writes the write fence holds"},
	"issues internal/record Postgres.clearGeneration: where":                                  {1, "a predicate of the clear's updates and deletes (runStatements), writes the write fence holds"},
	"outbox internal/daemon nextChangeWrite.first: constant table text":                       {1, "an error message"},
	"outbox internal/platform/pg LockEach: sql":                                               {1, "pg's per-row outbox lock statements, each of the one row its id names"},
	"outbox internal/platform/pg TakeLockEach: sql":                                           {1, "pg's per-row outbox lock statements, each of the one row its id names"},
	"outbox internal/record Postgres.NameUndeliveredHookPrompt: constant table text":          {2, "error messages"},
	"outbox internal/record Postgres.PutStatusWriteAttempt: constant table text":              {2, "error messages"},
	"pod_releases internal/store podResumesWithoutAFirstTurnQuery: constant table text":       {1, "a subquery of podResumesWithoutAFirstTurn's read, which the walk lists under pod_resumes"},
}

// unreadMismatches is each difference between the unread uses the walk reports, counted by
// unreadTreeStateUses' key, and that table.
func unreadMismatches(unread map[string]int) []string {
	var mismatches []string
	for _, use := range slices.Sorted(maps.Keys(unread)) {
		if listed, ok := unreadTreeStateUses[use]; !ok {
			mismatches = append(mismatches, fmt.Sprintf("the walk reads %d uses of %s into no statement, so it cannot say whether one is a project read; read them into one, or give unreadTreeStateUses their reason", unread[use], use))
		} else if listed.uses != unread[use] {
			mismatches = append(mismatches, fmt.Sprintf("the walk reads %d uses of %s into no statement, and unreadTreeStateUses gives the reason of %d", unread[use], use, listed.uses))
		}
	}
	for _, use := range slices.Sorted(maps.Keys(unreadTreeStateUses)) {
		if unread[use] == 0 {
			mismatches = append(mismatches, fmt.Sprintf("unreadTreeStateUses names %s, which the walk no longer reports", use))
		}
	}
	return mismatches
}

// unreadUse is a claimwalk.UnreadUses line: package, function, the use's file and line, and label.
var unreadUse = regexp.MustCompile(`^(\S+) (.+?) (\S+:[0-9]+): (.*)$`)

// projectReads is every project read of tree state in the daemon's source (isProjectRead), by the
// walk's package and function, each with its statements and their places, and the count of each
// unread use of a tree-state table's text (unreadTreeStateUses' keys), by its distinct places.
func projectReads(t *testing.T, root string) (map[string][]claimwalk.Statement, map[string]int) {
	t.Helper()
	walked, err := claimwalk.WalkTables(root, treeStateTables())
	unread := map[string]int{}
	var tables *claimwalk.UnreadTables
	if errors.As(err, &tables) {
		places := map[string]bool{}
		for table, uses := range tables.Tables {
			for _, use := range uses.Uses {
				parts := unreadUse.FindStringSubmatch(use)
				if parts == nil {
					t.Fatalf("an unread use of %s the test cannot read: %q", table, use)
				}
				key := table + " " + parts[1] + " " + parts[2] + ": " + parts[4]
				if place := key + " " + parts[3]; !places[place] {
					places[place] = true
					unread[key]++
				}
			}
		}
	} else if err != nil {
		t.Fatalf("walk the statements of the tree-state tables: %v", err)
	}
	reads := map[string][]claimwalk.Statement{}
	for _, table := range slices.Sorted(maps.Keys(walked)) {
		for _, statement := range walked[table].Statements {
			read, err := isProjectRead(statement.Text)
			if err != nil {
				t.Errorf("%s %s sends a text the parser does not read, so the test cannot class it: %q: %v", statement.Package, statement.Function, statement.Text, err)
				continue
			}
			if read {
				key := statement.Package + " " + statement.Function
				statement.Order = 0
				if !slices.Contains(reads[key], statement) {
					reads[key] = append(reads[key], statement)
				}
			}
		}
	}
	return reads, unread
}

// sourceFunctions is every function declaration of the non-test Go files of root's module, by the
// walk's package (the directory under root) and name (Name, or Type.Method), and the file set that
// places them.
func sourceFunctions(t *testing.T, root string) (map[string]*ast.FuncDecl, *token.FileSet) {
	t.Helper()
	functions := map[string]*ast.FuncDecl{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path != root && (name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pkg, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			functions[filepath.ToSlash(pkg)+" "+walkName(function)] = function
		}
		return nil
	})
	if err != nil {
		t.Fatalf("parse the daemon's source: %v", err)
	}
	return functions, fset
}

// walkName is a declaration's name as the walk writes it: Name, or Type.Method.
func walkName(function *ast.FuncDecl) string {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	for {
		switch typed := receiver.(type) {
		case *ast.StarExpr:
			receiver = typed.X
			continue
		case *ast.IndexExpr:
			receiver = typed.X
			continue
		case *ast.IndexListExpr:
			receiver = typed.X
			continue
		case *ast.Ident:
			return typed.Name + "." + function.Name.Name
		}
		return function.Name.Name
	}
}

// guardedAt is whether the read at line, inside function, runs under guard, a function guard of
// treelock: the innermost function literal around line that takes a context, as a transaction the
// function opens runs its body (`func(ctx context.Context, tx pgx.Tx) error`), or else the function
// itself, has the guard on that context as its first statement. A guarded literal elsewhere in the
// function guards no read outside it.
func guardedAt(function *ast.FuncDecl, fset *token.FileSet, line int, guard string) bool {
	context, body := contextParam(function.Type), function.Body
	ast.Inspect(function.Body, func(node ast.Node) bool {
		literal, ok := node.(*ast.FuncLit)
		if !ok {
			return true
		}
		if line < fset.Position(literal.Pos()).Line || line > fset.Position(literal.End()).Line {
			return false
		}
		if inner := contextParam(literal.Type); inner != "" {
			context, body = inner, literal.Body
		}
		return true
	})
	return context != "" && guardedBy(body, context, guard)
}

// within is whether line is one of function's lines.
func within(function *ast.FuncDecl, fset *token.FileSet, line int) bool {
	return line >= fset.Position(function.Pos()).Line && line <= fset.Position(function.End()).Line
}

// contextParam is the name of function's context.Context parameter, or "".
func contextParam(function *ast.FuncType) string {
	for _, field := range function.Params.List {
		selector, ok := field.Type.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Context" || !isIdent(selector.X, "context") || len(field.Names) != 1 {
			continue
		}
		return field.Names[0].Name
	}
	return ""
}

// guardedBy is whether body's first statement is the read fence's guard on context through
// treelock's function guard, which returns the fence's refusal before anything is read: `if err :=
// treelock.ProjectRead(context); err != nil { return …, err }`, or `treelock.<guardName>(context,
// …)` for a guard that also takes what the read names.
func guardedBy(body *ast.BlockStmt, context, guardName string) bool {
	if body == nil || len(body.List) == 0 {
		return false
	}
	guard, ok := body.List[0].(*ast.IfStmt)
	if !ok || guard.Init == nil || guard.Else != nil || len(guard.Body.List) != 1 {
		return false
	}
	assign, ok := guard.Init.(*ast.AssignStmt)
	if !ok || assign.Tok != token.DEFINE || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 {
		return false
	}
	name, ok := assign.Lhs[0].(*ast.Ident)
	call, isCall := assign.Rhs[0].(*ast.CallExpr)
	if !ok || !isCall || !isTreelockCall(call, guardName) || len(call.Args) == 0 || !isIdent(call.Args[0], context) ||
		(guardName == "ProjectRead" && len(call.Args) != 1) {
		return false
	}
	condition, ok := guard.Cond.(*ast.BinaryExpr)
	if !ok || condition.Op != token.NEQ || !isIdent(condition.X, name.Name) || !isIdent(condition.Y, "nil") {
		return false
	}
	returned, ok := guard.Body.List[0].(*ast.ReturnStmt)
	return ok && len(returned.Results) > 0 && isIdent(returned.Results[len(returned.Results)-1], name.Name)
}

// isTreelockCall is whether call calls treelock's function name.
func isTreelockCall(call *ast.CallExpr, name string) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != name {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "treelock"
}

func isIdent(expression ast.Expr, name string) bool {
	ident, ok := expression.(*ast.Ident)
	return ok && ident.Name == name
}

// callsTreelock is whether node calls treelock's function name.
func callsTreelock(node ast.Node, name string) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && isTreelockCall(call, name) {
			found = true
		}
		return !found
	})
	return found
}

// fencedByName are the project reads of tree state the walk cannot class, fenced by name with the
// reason the walk cannot see them.
var fencedByName = map[string]string{
	"internal/record ReadLineFacts":      "reads through Store calls, which the walk names instead",
	"internal/record ReadLineFactsUnder": "reads through Store calls, which the walk names instead",
	"internal/record Postgres.TreeTold": "reads design_news_told_in, a SQL function the walk does not see into, whose body reads " +
		"every confirmed delivery's carried news in the database (design_news_standing) to answer for one tree",
}

// guardedByBase are the project reads whose guard is treelock.ProjectReadOfBase rather than
// ProjectRead: the read of the open pull requests on a base, which a linked head's push makes for
// the base its scope names (treelock.ForPullRequestHead) and refuses under any other tree scope.
var guardedByBase = map[string]bool{
	"internal/record Postgres.OpenPullRequestsOnBase": true,
	// The pull requests whose stacked check waits on a merged branch (workflow's openStackedChecks),
	// which a merge's scope (treelock.ForMergedPullRequest) names as its base.
	"internal/record Postgres.StackedCheckWaits": true,
}

// guardOf is the function guard of treelock that the project read key must start with:
// ProjectRead, or the guard of a read that a shared scope may make where it holds what the read
// names (the base of a linked head's pull requests, the ancestors of resting steps, the trees
// whose deliveries carry a tree's news).
func guardOf(key string) string {
	switch {
	case guardedByBase[key]:
		return "ProjectReadOfBase"
	case guardedByAncestors[key]:
		return "ProjectReadOfAncestors"
	case key == "internal/record Postgres.TreeTold":
		return "ProjectReadOfNews"
	}
	return "ProjectRead"
}

// guardedByAncestors are the project reads whose guard is treelock.ProjectReadOfAncestors: the
// reads of the steps resting on or waiting on an ancestor, which a shared scope holding each
// ancestor's key may make, since every writer of such a step holds that key (the design_gates
// fence).
var guardedByAncestors = map[string]bool{
	"internal/record Postgres.GatesRestingOn": true, "internal/record Postgres.GatesByPendingAsk": true,
	"internal/record Postgres.GatesForBasisArtifact": true,
}

// listedFencedReads are the other functions the plan names as project reads of tree state, which
// the walk must class as such or the list has lost one, less those fenced by name.
var listedFencedReads = []string{
	"internal/record Postgres.ControllerNoticePending",
	"internal/record Postgres.Issues", "internal/record Postgres.LiveIssues", "internal/record Postgres.QueuedRootsUnder",
	"internal/record Postgres.SlottedIssues", "internal/record Postgres.OpenPullRequestsOnBase", "internal/record Postgres.Slots",
	"internal/record HeldTodoWake", "internal/record Postgres.OpenPullRequests", "internal/record Postgres.HolderClaims",
	"internal/record Postgres.AllPhases", "internal/record Postgres.GatedIssues", "internal/record Postgres.UnfinishedLanes",
	"internal/record Postgres.PendingStatusWrites", "internal/record Postgres.Assignments",
}

// fencedFunctions calls each fenced read of this package that is no exported method of Postgres,
// or that refuses a zero argument before it reads, by the walk's name. Every other exported method
// is called by name (fencedCall).
func fencedFunctions(records *Postgres) map[string]func(ctx context.Context, tx pgx.Tx) error {
	return map[string]func(ctx context.Context, tx pgx.Tx) error{
		"HeldTodoWake": func(ctx context.Context, tx pgx.Tx) error { _, _, err := HeldTodoWake(ctx, tx, "TEST"); return err },
		"ReadLineFacts": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ReadLineFacts(ctx, tx, records, "TEST", nil, nil)
			return err
		},
		"ReadLineFactsUnder": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ReadLineFactsUnder(ctx, tx, records, "TEST", nil, nil, SlotRule{})
			return err
		},
		"RenameCandidates": func(ctx context.Context, tx pgx.Tx) error {
			_, err := RenameCandidates(ctx, tx, "TEST", "acme/widgets", nil)
			return err
		},
		"ResetGatesAfterEarlierRelease": func(ctx context.Context, tx pgx.Tx) error {
			_, err := ResetGatesAfterEarlierRelease(ctx, tx, records, "TEST", nil, time.Now())
			return err
		},
		"RunsAStep": func(ctx context.Context, tx pgx.Tx) error { _, err := RunsAStep(ctx, tx, "agent"); return err },
		"Postgres.countIntakeGiveUp": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.countIntakeGiveUp(ctx, tx, "TEST", NoticeGiveUp{ID: 1, Consumer: "legion-go-TEST-dispatch"}, time.Now())
			return err
		},
		"Postgres.PauseHeldRows": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.PauseHeldRows(ctx, tx, "TEST", time.Now())
			return err
		},
		"Postgres.MarkPauseHeldRows": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.MarkPauseHeldRows(ctx, tx, "TEST", 0, time.Now())
			return err
		},
		"Postgres.StartsWaitingForPodSince": func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.StartsWaitingForPodSince(ctx, tx, "TEST")
			return err
		},
	}
}

// fencedCall calls the fenced read of this package the walk names name (Name or Postgres.Method):
// a function of fencedFunctions, or else Postgres's exported method of that name with ctx, tx and
// the zero value of each further parameter. The fence answers before any of them is read. Its
// error is the method's last result.
func fencedCall(records *Postgres, name string) (func(ctx context.Context, tx pgx.Tx) error, bool) {
	if call, ok := fencedFunctions(records)[name]; ok {
		return call, true
	}
	method, ok := strings.CutPrefix(name, "Postgres.")
	if !ok {
		return nil, false
	}
	value := reflect.ValueOf(records).MethodByName(method)
	if !value.IsValid() || value.Type().NumIn() < 2 || value.Type().NumOut() == 0 {
		return nil, false
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		args := []reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(tx)}
		for i := 2; i < value.Type().NumIn(); i++ {
			args = append(args, reflect.Zero(value.Type().In(i)))
		}
		call := value.Call
		if value.Type().IsVariadic() {
			call = value.CallSlice
		}
		results := call(args)
		err, _ := results[len(results)-1].Interface().(error)
		return err
	}, true
}

// Every function of the daemon's source that reads tree state project-wide refuses to under a tree
// scope: a fact that holds some trees' keys must not decide on state of trees it does not hold, so
// such a read answers treelock.ErrNeedsExclusive, and the runner runs the fact again exclusive. The
// walk lists each runtime statement of every tree, issue, claim and pull_request table, in every
// package; one whose top-level command is a SELECT and that binds no key predicate (isProjectRead)
// is a project read, and the innermost function around the line that sends it, that takes a
// context, must start with the guard on that context (guardedAt), unless the allow table names the
// function with its reason. The functions fenced by name are held to it at their declaration.
// Every production call of treelock.AllowProjectRead is in a function the allow table names. Each
// fenced function of this package answers ErrNeedsExclusive under ForTrees("A") and reads under
// Exclusive() and with nothing taken. The control is that the walk lists record's
// Postgres.LiveIssues as a project read; unreadTreeStateUses' comparison has its own
// (TestTheUnreadUsesCheckFailsOnAUseAddedOrRemoved).
func TestEveryProjectReadOfTreeStateRefusesUnderATreeScope(t *testing.T) {
	t.Parallel()
	root, err := testcheckout.Path("../..")
	if err != nil {
		t.Fatal(err)
	}
	reads, unread := projectReads(t, root)
	if _, ok := reads["internal/record Postgres.LiveIssues"]; !ok {
		t.Fatalf("the walk saw no project read: it lists no project read of record's Postgres.LiveIssues among %d", len(reads))
	}
	for _, mismatch := range unreadMismatches(unread) {
		t.Error(mismatch)
	}
	fenced := map[string][]claimwalk.Statement{}
	for key, statements := range reads {
		if _, ok := projectReadAllowed[key]; !ok {
			fenced[key] = statements
		}
	}
	functions, fset := sourceFunctions(t, root)
	for _, key := range slices.Sorted(maps.Keys(fencedByName)) {
		if _, ok := fenced[key]; ok {
			continue
		}
		function, ok := functions[key]
		if guard := guardOf(key); !ok || !guardedBy(function.Body, contextParam(function.Type), guard) {
			t.Errorf("%s is fenced by name (%s), and its first statement is not `if err := treelock.%s(ctx…); err != nil { return …, err }`", key, fencedByName[key], guard)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(fenced)) {
		function, ok := functions[key]
		if !ok {
			t.Errorf("%s reads tree state project-wide, and the test finds no declaration of it to read", key)
			continue
		}
		guard := guardOf(key)
		for _, statement := range fenced[key] {
			if !within(function, fset, statement.Line) {
				t.Errorf("%s reads tree state project-wide at %s:%d, outside the lines of the declaration the test finds", key, statement.File, statement.Line)
				continue
			}
			if !guardedAt(function, fset, statement.Line, guard) {
				t.Errorf("%s reads tree state project-wide at %s:%d (%q), and the first statement of the innermost function around it that takes a context is not `if err := treelock.%s(ctx…); err != nil { return …, err }` on that context. Give it the guard, or, where the statement binds one key's rows by a column keyColumns lacks (%v), add the column there", key, filepath.Base(statement.File), statement.Line, statement.Text, guard, keyColumns)
			}
		}
	}
	for _, key := range listedFencedReads {
		if _, ok := reads[key]; !ok {
			t.Errorf("the walk lists no project read of %s, which the plan names as one", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(functions)) {
		if callsTreelock(functions[key].Body, "AllowProjectRead") {
			if _, ok := projectReadAllowed[key]; !ok {
				t.Errorf("%s calls treelock.AllowProjectRead, and the allow table does not name it", key)
			}
		}
	}

	st := migratedStore(t)
	records := NewStore()
	trees, exclusive := treelock.ForTrees("A"), treelock.Exclusive()
	called := slices.Sorted(maps.Keys(fenced))
	for key := range fencedByName {
		if _, ok := fenced[key]; !ok {
			called = append(called, key)
		}
	}
	slices.Sort(called)
	for _, key := range called {
		name, ok := strings.CutPrefix(key, "internal/record ")
		if !ok {
			continue
		}
		call, ok := fencedCall(records, name)
		if !ok {
			t.Errorf("%s reads tree state project-wide, and the test has no call of it", key)
			continue
		}
		for _, under := range []struct {
			name  string
			scope *treelock.Scope
			want  error
		}{
			{"ForTrees(A)", &trees, treelock.ErrNeedsExclusive},
			{"Exclusive()", &exclusive, nil},
			{"nothing taken", nil, nil},
		} {
			err := readUnder(st, under.scope, call)
			if !errors.Is(err, under.want) && !(under.want == nil && err == nil) {
				t.Errorf("%s under %s: %v, want %v", key, under.name, err, under.want)
			}
		}
	}
}

// The guard check reads the guard's whole shape: a first statement that calls treelock.ProjectRead
// and drops its answer, returns something else than its error, or comes after another statement
// reads as no guard. The guard must be on the context the read runs under: where the function reads
// in a transaction it opens, as `s.transact(ctx, func(ctx context.Context, tx pgx.Tx) error { … })`,
// the read runs under the literal's context, which carries the transaction's held record, so the
// guard is the literal's first statement, on its context; a guard on the caller's context reads a
// record no take of this read's transaction writes, so its read runs under ForTrees("A")
// unrefused. A guarded literal guards no read outside it: a read in the function's own body beside
// a guarded transaction is unguarded. Each plant marks its reads `// read`, and is guarded where
// every one of them is (guardedAt). The control is that the guard every fenced function holds
// reads as one, in either place.
func TestTheGuardIsOnTheContextTheReadRunsUnder(t *testing.T) {
	t.Parallel()
	const guard = "if err := treelock.ProjectRead(ctx); err != nil {\n\treturn nil, err\n}\n"
	const read = "read(ctx) // read\n"
	for _, planted := range []struct {
		name, source string
		guarded      bool
	}{
		{"the guard", "func f(ctx context.Context) (any, error) {\n" + guard + read + "return nil, nil\n}", true},
		{"an answer dropped", "func f(ctx context.Context) (any, error) {\n_ = treelock.ProjectRead(ctx)\n" + read + "return nil, nil\n}", false},
		{"another error returned", "func f(ctx context.Context) (any, error) {\nif err := treelock.ProjectRead(ctx); err != nil {\n\treturn nil, nil\n}\n" + read + "return nil, nil\n}", false},
		{"another call", "func f(ctx context.Context) (any, error) {\nif err := treelock.Ensure(ctx, tx); err != nil {\n\treturn nil, err\n}\n" + read + "return nil, nil\n}", false},
		{"the guard second", "func f(ctx context.Context) (any, error) {\n" + read + guard + "return nil, nil\n}", false},
		{"another context", "func f(ctx context.Context, other context.Context) (any, error) {\nif err := treelock.ProjectRead(other); err != nil {\n\treturn nil, err\n}\n" + read + "return nil, nil\n}", false},
		{"the guard on the caller's context, the read in a transaction", "func f(ctx context.Context) (any, error) {\n" + guard +
			"return nil, s.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {\n_, err := tx.Exec(ctx, q) // read\nreturn err\n})\n}", false},
		{"the guard first in the transaction", "func f(ctx context.Context) (any, error) {\n" +
			"return nil, s.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {\nif err := treelock.ProjectRead(ctx); err != nil {\n\treturn err\n}\n_, err := tx.Exec(ctx, q) // read\nreturn err\n})\n}", true},
		{"the transaction's guard on the caller's context", "func f(ctx context.Context) (any, error) {\n" +
			"return nil, s.transact(ctx, func(read context.Context, tx pgx.Tx) error {\nif err := treelock.ProjectRead(ctx); err != nil {\n\treturn err\n}\n_, err := tx.Exec(read, q) // read\nreturn err\n})\n}", false},
		{"a read in the body beside a guarded transaction", "func f(ctx context.Context, tx pgx.Tx) (any, error) {\n" +
			"if _, err := tx.Exec(ctx, q); err != nil { // read\n\treturn nil, err\n}\n" +
			"return nil, s.transact(ctx, func(ctx context.Context, tx pgx.Tx) error {\nif err := treelock.ProjectRead(ctx); err != nil {\n\treturn err\n}\n_, err := tx.Exec(ctx, q) // read\nreturn err\n})\n}", false},
		{"a read in a closure with no context, inside the guarded function", "func f(ctx context.Context) (any, error) {\n" + guard +
			"return nil, each(func() error {\n_, err := tx.Exec(ctx, q) // read\nreturn err\n})\n}", true},
	} {
		source := "package planted\n" + planted.source + "\n"
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "planted.go", source, 0)
		if err != nil {
			t.Fatalf("%s: %v", planted.name, err)
		}
		got, reads := true, 0
		for i, line := range strings.Split(source, "\n") {
			if strings.HasSuffix(line, "// read") {
				reads++
				got = got && guardedAt(file.Decls[0].(*ast.FuncDecl), fset, i+1, "ProjectRead")
			}
		}
		if reads == 0 {
			t.Fatalf("%s marks no read", planted.name)
		}
		if got != planted.guarded {
			t.Errorf("%s reads as guarded %v, want %v", planted.name, got, planted.guarded)
		}
	}
}

// The comparison of unread uses with unreadTreeStateUses fails for a use the table does not give a
// reason, for one more use of a function it lists, for one fewer, and for a function the walk no
// longer reports: so each entry holds exactly the uses it reasons about, and a project read added
// as an unread use in a listed function fails as surely as one in a new function. The control is
// that the table's own counts compare clean.
func TestTheUnreadUsesCheckFailsOnAUseAddedOrRemoved(t *testing.T) {
	t.Parallel()
	listed := map[string]int{}
	for use, reason := range unreadTreeStateUses {
		listed[use] = reason.uses
	}
	if mismatches := unreadMismatches(listed); len(mismatches) != 0 {
		t.Fatalf("the table's own counts compare with mismatches: %q", mismatches)
	}
	for _, use := range slices.Sorted(maps.Keys(unreadTreeStateUses)) {
		added, removed := maps.Clone(listed), maps.Clone(listed)
		added[use]++
		removed[use]--
		if removed[use] == 0 {
			delete(removed, use)
		}
		if len(unreadMismatches(added)) != 1 {
			t.Errorf("one more use of %s compares as %q, want one mismatch", use, unreadMismatches(added))
		}
		if len(unreadMismatches(removed)) != 1 {
			t.Errorf("one fewer use of %s compares as %q, want one mismatch", use, unreadMismatches(removed))
		}
	}
	planted := maps.Clone(listed)
	planted["outbox internal/record Postgres.Issues: constant table text"] = 1
	if len(unreadMismatches(planted)) != 1 {
		t.Errorf("a use in a function the table does not list compares as %q, want one mismatch", unreadMismatches(planted))
	}
}

// readUnder calls read in a transaction of st after taking scope where it is set. The transaction
// stands for the runner's, as writeUnder's does: the runner would answer ErrNeedsExclusive by running
// the read again exclusive, and the test reads the refusal itself.
func readUnder(st *store.Store, scope *treelock.Scope, read func(ctx context.Context, tx pgx.Tx) error) error {
	ctx := context.Background()
	tx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	scoped := treelock.WithHeld(ctx, testpg.Project, pgx.ReadCommitted)
	defer treelock.HeldOf(scoped).End()
	treelock.HeldOf(scoped).MarkRunner()
	if scope != nil {
		if err := treelock.Take(scoped, tx, *scope); err != nil {
			return fmt.Errorf("take: %w", err)
		}
	}
	return read(scoped, tx)
}
