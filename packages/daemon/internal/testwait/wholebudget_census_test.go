package testwait

//ci:reads packages/daemon/**/*.go TestOnlyANamedWaitTakesAllOfWhatIsLeftOfTheDeadline walks every .go file under packages/daemon (../..) for the calls of testwait.Bounded and testwait.WholeRemaining

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testwaitImport is this package's import path, which a file of the module names to call it.
const testwaitImport = "github.com/sjawhar/legion/daemon/internal/testwait"

// noCeiling is the least bound of a Bounded call that names no ceiling of its own: a day. go
// test's own -timeout is 10 minutes and CI's daemon legs pass 15 and 30, so a bound of a day or
// more is always cut to what is left of the deadline less the caller's spare: the whole budget
// written out by hand (1<<60, or three years), not a ceiling of the wait's own.
const noCeiling = 24 * time.Hour

// wholeBudgetWait is one function of the module that calls WholeRemaining: its file under
// packages/daemon, the function (Type.Method for a method), how many calls it makes, and why its
// bound must be the whole of what is left rather than a wait's share.
type wholeBudgetWait struct {
	file, function string
	calls          int
	why            string
}

// wholeBudgetWaits is every call of WholeRemaining in the module. Each takes all of what is left of
// the test binary's deadline, which a wait whose fact never comes would hold to Go's alarm, so each
// is a bound handed to code that runs under the row's own waits and must outlast them - a
// consumer's acknowledgement window, a child process's whole -test.timeout, a server's timeout, a
// budget or a grace - and never the row's own wait, which takes its share (Remaining). A new call
// is added here with its reason, or written as Remaining.
var wholeBudgetWaits = []wholeBudgetWait{
	{"cmd/legion/gh_proxy_fixture_test.go", "startCaptureProxy", 1, "the capture proxy's ReadHeaderTimeout, a server's timeout under the rows' waits on the gh and git it serves"},
	{"cmd/legion/git_test.go", "fifoWriter", 1, "the background FIFO writer's timeout, which must outlast the run's own limit, a share read after it"},
	{"cmd/legion/main_test.go", "healthzOn", 1, "the /healthz server's ReadHeaderTimeout, a server's timeout under the row's waits on the status it answers"},
	{"cmd/legion/worker_shim_test.go", "TestWorkerShimDoesNotRepairAfterAShimKilledMidBuild", 1, "exec's WaitDelay, the grace for the copy of a killed shim's pipes"},
	{"cmd/legion/worker_shim_test.go", "TestWorkerShimStopsOnSIGHUP", 1, "exec's WaitDelay, the grace for the copy of the shim's last lines, which the agent's own minute bounds"},
	{"cmd/legion/workspace_init_test.go", "TestWorkspaceInitGivesTheCheckoutABoundOfItsOwn", 1, "the runner's command budget, under the row's own wait for the provisioning (testwait.Receive)"},
	{"internal/claudebridge/bridge_test.go", "startRig", 1, "the fake Claude Code's gate deadline, which must come after every wait of the rig has given up"},
	{"internal/daemon/design_news_carried_test.go", "TestANewsTaskWhoseTurnEndsBeforeItsSendIsAcknowledgedIsToldOnce", 1, "the daemon's RPC timeout, a hang guard under the case's own waits"},
	{"internal/daemon/recovery_repository_edit_test.go", "heldUntilLetGo", 1, "the daemon's per-attempt call bound, which must outlast the row's waits on the held listing"},
	{"internal/daemon/retained_event_test.go", "hangGuardAckWait", 1, "the intake consumers' acknowledgement window under -timeout 0"},
	{"internal/intake/backlog_test.go", "TestABacklogIsDeliveredOnceWhileEachFactTakesItsAcknowledgementWindow", 1, "the consumer's acknowledgement window"},
	{"internal/intake/dedupe_test.go", "TestARedeliveredGitHubDeliveryIsAppliedOnceByItsDedupeKey", 1, "the consumer's acknowledgement window"},
	{"internal/intake/drain_test.go", "TestABacklogOfOtherPullRequestsDrainsAndAppliesEveryLegionEvent", 1, "the consumer's acknowledgement window"},
	{"internal/intake/dropped_settlement_test.go", "dropConsumer", 1, "the consumer's acknowledgement window, the handlings' own context being the row's share"},
	{"internal/intake/duplicate_log_test.go", "TestTheIntakeSaysSoWhenItDropsAFactDeliveredAgain", 1, "the consumer's acknowledgement window"},
	{"internal/intake/intake_test.go", "TestARateLimitedPermissionReadWaitsTheTimeGitHubNames", 1, "the consumer's acknowledgement window"},
	{"internal/intake/no_transaction_test.go", "TestAnEventTheDaemonCannotActOnIsAcknowledgedWithNoTransaction", 1, "the consumer's acknowledgement window"},
	{"internal/intake/nul_consume_test.go", "runNULConsumers", 1, "the consumers' acknowledgement window"},
	{"internal/intake/replay_test.go", "TestAReplayAppliesTheStoredMessageOnceThroughTheLiveHandling", 1, "the live consumer's acknowledgement window"},
	{"internal/launcher/daemonend_test.go", "TestTheCasesEndClosesWhatTheDaemonEndHoldsAndLogsASilentConnectionOnce", 1, "the child's whole -test.timeout"},
	{"internal/launcher/namespace_test.go", "runAsPIDOne", 1, "the wait for the PID 1 helper, whose own -test.timeout and alarm come before it"},
	{"internal/runtime/sandbox/probe_test.go", "probeOptionsToDeadline", 1, "the image probe's per-attempt budget"},
	{"internal/runtime/sandbox/rig_test.go", "withWaitsToTheDeadline", 1, "the runtime's boot timeout, which the rig's waits watch"},
	{"internal/shim/stop_test.go", "commandBudget", 1, "the shim requests' command budget, which must outlast every wait of the test"},
	{"internal/testwait/remaining_test.go", "TestWholeRemainingIsTheTimeToTheDeadlineLessTheMarginAndRemainingAShareOfIt", 1, "the row of WholeRemaining itself"},
	{"internal/testwait/remaining_test.go", "TestRemainingNoDeadlineChild", 1, "the row of WholeRemaining under -timeout 0"},
	{"internal/testwait/remaining_test.go", "TestRemainingWithinTheMarginFailsTheTestByName", 1, "the child's whole -test.timeout"},
	{"internal/testwait/sibling_test.go", "runSiblingChild", 1, "the guard that the child's whole deadline fits in what is left"},
	{"internal/testwait/testwait_test.go", "TestReceiveFailsNamingWhenItGaveUp", 1, "the child's whole -test.timeout"},
	{"internal/testwait/until_test.go", "TestAWaitGivesUpWithItsLineOnStderrAndTheSameFailure", 1, "the child's whole -test.timeout"},
	{"internal/workflow/pullrequest_head_repository_test.go", "headRepositoryPublisher", 1, "the consumer's acknowledgement window"},
	{"internal/workspace/codegraph_test.go", "TestWarmCodegraphIndexReadsACodegraphASignalEndedAsOneThatAnsweredNothing", 1, "codegraph's stop grace, exec's WaitDelay under the row's own waits"},
}

// A deadline-bound wait takes a share of what is left, and the whole of it only by name (share.go):
// this row reads every Go file of the module, tests included, and lists each call of
// testwait.Bounded whose bound names no ceiling of its own and each call of WholeRemaining. It
// fails for each Bounded call whose bound is noCeiling or more, which is the whole budget written
// out by hand and which the share rule does not cover, for each WholeRemaining call in a function
// wholeBudgetWaits does not name, and for each function it names whose calls the module no longer
// makes. A bound written as an identifier is read through the constants of its own file; one it
// cannot read (a variable, a constant of another file) counts as a ceiling of the caller's own.
func TestOnlyANamedWaitTakesAllOfWhatIsLeftOfTheDeadline(t *testing.T) {
	found := wholeBudgetCalls(t, "../..")
	listed := map[[2]string]wholeBudgetWait{}
	for _, w := range wholeBudgetWaits {
		listed[[2]string{w.file, w.function}] = w
	}
	made := map[[2]string]int{}
	for _, call := range found {
		where := call.file + ":" + strconv.Itoa(call.line)
		key := [2]string{call.file, call.function}
		if call.bounded {
			t.Errorf("%s: testwait.Bounded(…, %s, …) in %s names no ceiling of its own: it is the whole of what is left of the test binary's deadline written out by hand, which the share rule does not cover; write testwait.Remaining(t), the wait's share, or, for a bound that must outlast the row's own waits, testwait.WholeRemaining(t) with a line of wholeBudgetWaits saying why",
				where, call.bound, call.function)
			continue
		}
		made[key]++
		if w, ok := listed[key]; ok {
			t.Logf("%s: WholeRemaining in %s: %s", where, call.function, w.why)
			continue
		}
		t.Errorf("%s: testwait.WholeRemaining in %s takes all of what is left of the test binary's deadline, and wholeBudgetWaits names no such call there: write testwait.Remaining(t) for the row's own wait, or add the call to wholeBudgetWaits with why it must outlast the row's waits",
			where, call.function)
	}
	for _, w := range wholeBudgetWaits {
		if got := made[[2]string{w.file, w.function}]; got != w.calls {
			t.Errorf("wholeBudgetWaits names %d call(s) of WholeRemaining in %s of %s (%s), and the module makes %d there: correct the line or the call",
				w.calls, w.function, w.file, w.why, got)
		}
	}
}

// wholeBudgetCall is one call the census reads: where it is, the function it is in, and either a
// Bounded call with no ceiling of its own (bounded, with its bound's source) or a WholeRemaining
// call.
type wholeBudgetCall struct {
	file, function, bound string
	line                  int
	bounded               bool
}

// wholeBudgetCalls reads every .go file under root but node_modules, vendor, testdata and dot
// directories, and answers its calls of this package's Bounded with a bound of noCeiling or more
// and of WholeRemaining, by file relative to root. Only a file that holds one of the two names is
// parsed, so the walk reads the module's bytes once and parses a few hundred of its files.
func wholeBudgetCalls(t *testing.T, root string) []wholeBudgetCall {
	t.Helper()
	var calls []wholeBudgetCall
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name := entry.Name(); path != root && (name == "node_modules" || name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Contains(source, []byte("Bounded(")) && !bytes.Contains(source, []byte("WholeRemaining(")) {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files := token.NewFileSet()
		file, err := parser.ParseFile(files, path, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		calls = append(calls, callsIn(files, file, filepath.ToSlash(rel))...)
		return nil
	})
	if err != nil {
		t.Fatalf("read the module's Go files: %v", err)
	}
	return calls
}

// callsIn answers the census's calls in one parsed file, named rel. In this package's own files
// the calls are bare names; elsewhere they go through the name the file imports this package by.
func callsIn(files *token.FileSet, file *ast.File, rel string) []wholeBudgetCall {
	local := ""
	if file.Name.Name != "testwait" || !strings.HasPrefix(rel, "internal/testwait/") {
		for _, spec := range file.Imports {
			if path, _ := strconv.Unquote(spec.Path.Value); path == testwaitImport {
				local = "testwait"
				if spec.Name != nil {
					local = spec.Name.Name
				}
			}
		}
		if local == "" {
			return nil
		}
	}
	named := func(fun ast.Expr) string {
		switch f := fun.(type) {
		case *ast.Ident:
			if local == "" {
				return f.Name
			}
		case *ast.SelectorExpr:
			if x, ok := f.X.(*ast.Ident); ok && local != "" && x.Name == local {
				return f.Sel.Name
			}
		}
		return ""
	}
	consts := fileConstants(file)
	var calls []wholeBudgetCall
	for _, decl := range file.Decls {
		function := "file scope"
		if fn, ok := decl.(*ast.FuncDecl); ok {
			function = funcName(fn)
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			line := files.Position(call.Pos()).Line
			switch named(call.Fun) {
			case "WholeRemaining":
				calls = append(calls, wholeBudgetCall{file: rel, function: function, line: line})
			case "Bounded":
				if len(call.Args) != 3 {
					return true
				}
				if bound, ok := spanOf(call.Args[1], consts, 0); ok && bound >= noCeiling {
					calls = append(calls, wholeBudgetCall{file: rel, function: function, line: line, bounded: true, bound: sourceOf(files, call.Args[1])})
				}
			}
			return true
		})
	}
	return calls
}

// funcName is fn's name, Type.Name for a method.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	receiver := fn.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	if generic, ok := receiver.(*ast.IndexExpr); ok {
		receiver = generic.X
	}
	if ident, ok := receiver.(*ast.Ident); ok {
		return ident.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// fileConstants is each constant file declares with a value of its own, by name.
func fileConstants(file *ast.File) map[string]ast.Expr {
	consts := map[string]ast.Expr{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Values) != len(value.Names) {
				continue
			}
			for i, name := range value.Names {
				consts[name.Name] = value.Values[i]
			}
		}
	}
	return consts
}

// timeUnits are time's units by name, which a bound multiplies.
var timeUnits = map[string]time.Duration{
	"Nanosecond": time.Nanosecond, "Microsecond": time.Microsecond, "Millisecond": time.Millisecond,
	"Second": time.Second, "Minute": time.Minute, "Hour": time.Hour,
}

// spanOf reads expr as a constant span: integer literals, time's units, time.Duration of one,
// parentheses, the constants of its own file, and +, -, *, / and << of those. It answers false
// for anything else, such as a variable or a call.
func spanOf(expr ast.Expr, consts map[string]ast.Expr, depth int) (time.Duration, bool) {
	if depth > 16 {
		return 0, false
	}
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return 0, false
		}
		value, err := strconv.ParseInt(strings.ReplaceAll(e.Value, "_", ""), 0, 64)
		return time.Duration(value), err == nil
	case *ast.ParenExpr:
		return spanOf(e.X, consts, depth+1)
	case *ast.Ident:
		if value, ok := consts[e.Name]; ok {
			return spanOf(value, consts, depth+1)
		}
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok && x.Name == "time" {
			unit, ok := timeUnits[e.Sel.Name]
			return unit, ok
		}
	case *ast.CallExpr:
		if f, ok := e.Fun.(*ast.SelectorExpr); ok && len(e.Args) == 1 {
			if x, ok := f.X.(*ast.Ident); ok && x.Name == "time" && f.Sel.Name == "Duration" {
				return spanOf(e.Args[0], consts, depth+1)
			}
		}
	case *ast.BinaryExpr:
		x, ok := spanOf(e.X, consts, depth+1)
		if !ok {
			return 0, false
		}
		y, ok := spanOf(e.Y, consts, depth+1)
		if !ok {
			return 0, false
		}
		switch e.Op {
		case token.ADD:
			return x + y, true
		case token.SUB:
			return x - y, true
		case token.MUL:
			return x * y, true
		case token.QUO:
			if y != 0 {
				return x / y, true
			}
		case token.SHL:
			if y >= 0 && y < 63 {
				return x << uint(y), true
			}
		}
	}
	return 0, false
}

// sourceOf is expr as its file wrote it, for a failure line.
func sourceOf(files *token.FileSet, expr ast.Expr) string {
	file := files.File(expr.Pos())
	source, err := os.ReadFile(file.Name())
	if err != nil {
		return "?"
	}
	return string(source[file.Offset(expr.Pos()):file.Offset(expr.End())])
}
