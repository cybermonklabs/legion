package textcheck

//ci:reads packages/daemon/internal/daemon/*.go TestEverySweepConsumerTakesTheSweepsList walks the non-test .go files of packages/daemon/internal/daemon (../daemon)

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sweepConsumers is every function of internal/daemon the orphan sweep's claims list reaches, by
// its depth: the calls of the sweep's loop that take the list sweepClaims answers (1), and each
// call a consumer makes that hands the list on (2 and deeper). A consumer added to the sweep is
// added here by hand, where its reading of the list (live claims and machine-only entries,
// sweepClaims) is a decision: knownClaims takes the list with its unread tokens and tells the
// runtime of the live claims alone, so an over claim's machine keeps none of its resources.
var sweepConsumers = []string{
	"1 backstopStalledTurns",
	"1 knownClaims",
	"1 reconcilePodReplacementHolds",
	"1 refreshStalePlugins",
}

// podUpdateConsumers is every function of internal/daemon the pod-update scheduler's claims list
// reaches (schedulePodUpdates), by its depth, as sweepConsumers is the orphan sweep's: its full
// walk and its ask-only pass (1), and each call they make that hands the list on (2 and deeper).
// A consumer added to the scheduler is added here by hand, for the same reason.
var podUpdateConsumers = []string{
	"1 settlePodUpdateAsks",
	"1 walkPodUpdates",
	"2 finishReplacements",
	"2 noteBootRounds",
	"2 podUpdateGroups",
	"3 claimsOf",
}

// claimsReadNames are the reads of claims a consumer could take a list of its own from instead of
// the sweep's: each read of the store and of the supervisor that answers claims.
var claimsReadNames = []string{"LiveClaims", "LiveClaimsTx", "EveryClaimOfProject", "EveryClaimOfProjectTx", "IssueClaims",
	"IssueClaimsTx", "IssuesClaims", "IssuesClaimsTx", "TreeLiveClaims", "ClaimsPage", "RecordClaimsTx", "Claims", "ClaimsTx"}

// sweepWalk is what the walk of the sweep found: each consumer by its depth, and each call that
// hands a consumer a list of claims read anew.
type sweepWalk struct {
	consumers []string
	anew      []string
}

// walkSweep parses the non-test Go files of dir, finds the loop of a sweep (the function sweep,
// whose statement `<list>, <unread>, err := s.sweepClaims(ctx)` names the list) and follows the list
// into each function of dir it is handed to, through every function that hands it on.
func walkSweep(t *testing.T, dir, sweep string) sweepWalk {
	t.Helper()
	files := token.NewFileSet()
	functions := map[string]*ast.FuncDecl{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, filepath.Join(dir, entry.Name()), nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				functions[fn.Name.Name] = fn
			}
		}
	}
	loop, ok := functions[sweep]
	if !ok {
		t.Fatalf("no function %s in %s", sweep, dir)
	}
	list := ""
	ast.Inspect(loop.Body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) == 0 {
			return true
		}
		if call, ok := assign.Rhs[0].(*ast.CallExpr); ok && calleeName(call) == "sweepClaims" {
			if ident, ok := assign.Lhs[0].(*ast.Ident); ok {
				list = ident.Name
			}
		}
		return true
	})
	if list == "" {
		t.Fatalf("%s holds no `<list>, <unread>, err := s.sweepClaims(ctx)`: the sweep reads no one list", sweep)
	}
	var walk sweepWalk
	seen := map[string]bool{}
	var follow func(fn *ast.FuncDecl, value string, depth int)
	follow = func(fn *ast.FuncDecl, value string, depth int) {
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := calleeName(call)
			if slices.Contains([]string{"len", "cap", "append", "copy", "clear"}, name) {
				return true
			}
			for i, arg := range call.Args {
				if inner, ok := arg.(*ast.CallExpr); ok && slices.Contains(claimsReadNames, calleeName(inner)) {
					walk.anew = append(walk.anew, fmt.Sprintf("%s hands %s the list %s reads anew", fn.Name.Name, name, calleeName(inner)))
				}
				ident, ok := arg.(*ast.Ident)
				if !ok || ident.Name != value {
					continue
				}
				key := fmt.Sprintf("%d %s", depth, name)
				if seen[key] {
					continue
				}
				seen[key] = true
				walk.consumers = append(walk.consumers, key)
				callee, ok := functions[name]
				if !ok {
					continue
				}
				if param := paramAt(callee, i); param != "" {
					follow(callee, param, depth+1)
				}
			}
			return true
		})
	}
	follow(loop, list, 1)
	slices.Sort(walk.consumers)
	return walk
}

// calleeName is the name a call calls: a function's, or a method's.
func calleeName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// paramAt is the name of fn's parameter at position i, "" where it has none.
func paramAt(fn *ast.FuncDecl, i int) string {
	at := 0
	for _, field := range fn.Type.Params.List {
		for _, name := range field.Names {
			if at == i {
				return name.Name
			}
			at++
		}
		if len(field.Names) == 0 {
			at++
		}
	}
	return ""
}

// Every consumer of a sweep's claims list takes the one list sweepClaims answers (the live claims
// and an entry for each machine the read does not hold), at every depth, in the orphan sweep and in
// the pod-update scheduler alike: the loop and each function it hands the list to hand it on as it
// was given, and none takes a list of its own from a read of claims. The consumers found, with
// their depths, are the lists this test names, so a new consumer is a decision written here.
func TestEverySweepConsumerTakesTheSweepsList(t *testing.T) {
	for _, loop := range []struct {
		sweep, named string
		consumers    []string
	}{
		{"reconcileOrphans", "sweepConsumers", sweepConsumers},
		{"schedulePodUpdates", "podUpdateConsumers", podUpdateConsumers},
	} {
		walk := walkSweep(t, "../daemon", loop.sweep)
		for _, anew := range walk.anew {
			t.Error(anew)
		}
		if !slices.Equal(walk.consumers, loop.consumers) {
			t.Errorf("%s's list reaches %q, want %q: a consumer added to it is named in %s", loop.sweep, walk.consumers, loop.consumers, loop.named)
		}
	}
}

// The walk of the sweep fails a sweep that hands a consumer the live read alone, a consumer that
// hands another a list read anew, and a consumer the list does not name.
func TestTheSweepWalkFailsAConsumerThatReadsItsOwnList(t *testing.T) {
	dir := t.TempDir()
	planted := `package daemon

func (s *supervision) reconcileOrphans(ctx any) {
	claims, _, err := s.sweepClaims(ctx)
	_ = err
	s.refreshStalePlugins(claims, "sweep")
	s.backstopStalledTurns(ctx, s.supervisor.LiveClaims(ctx))
	s.reconcilePodUpdates(ctx, claims)
	s.newConsumer(claims)
}

func (s *supervision) reconcilePodUpdates(ctx any, claims []any) { s.walkPodUpdates(ctx, claims) }

func (s *supervision) walkPodUpdates(ctx any, claims []any) {
	s.finishReplacements(ctx, s.supervisor.LiveClaims(ctx))
}
`
	if err := os.WriteFile(filepath.Join(dir, "planted.go"), []byte(planted), 0o644); err != nil {
		t.Fatal(err)
	}
	walk := walkSweep(t, dir, "reconcileOrphans")
	anew := strings.Join(walk.anew, "\n")
	for _, want := range []string{"reconcileOrphans hands backstopStalledTurns the list LiveClaims reads anew", "walkPodUpdates hands finishReplacements the list LiveClaims reads anew"} {
		if !strings.Contains(anew, want) {
			t.Errorf("the walk does not report %q:\n%s", want, anew)
		}
	}
	if !slices.Contains(walk.consumers, "1 newConsumer") || slices.Equal(walk.consumers, sweepConsumers) {
		t.Errorf("the walk found %q, want the new consumer among them and a list other than sweepConsumers", walk.consumers)
	}
}
