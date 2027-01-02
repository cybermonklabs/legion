package workflow

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// INFRA-3570 plan path check: each caller of the positional plan writer, driven on a
// task-synchronized engine for an issue with no task-form plan. A positional plan is an
// outbox row of kind plan_record (outbox.go publishPlanRecord sends it with PutPlan).

func TestPlanPathCheckCaller1TransitionGateOpened(t *testing.T) {
	t.Parallel()
	for _, synchronized := range []bool{true} {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		engine := stepEngine(nil)
		var transitioned error
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			// engine_phase_start.go:236 is the only call of transition with TriggerGateOpened, taken
			// when the issue holds no plan rows. The error is kept, so anything queued before it commits.
			transitioned = engine.transition(ctx, tx, noPlanScope(issue), TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{}, nil, "")
			return nil
		})
		plans := planWrites(t, pool, root.Key)
		t.Logf("caller 1 synchronized=%v: transition error %v; positional plan records %d: %+v", synchronized, transitioned, len(plans), plans)
		if transitioned == nil || !strings.Contains(transitioned.Error(), "has no plan rows") {
			t.Errorf("caller 1 synchronized=%v: the gate-opened transition with no plan rows ended with %v, want the arrive refusal before engine_transition.go:164", synchronized, transitioned)
		}
		if len(plans) != 0 {
			t.Errorf("caller 1 (engine_transition.go:164) synchronized=%v queued %d positional plan records, want none", synchronized, len(plans))
		}
	}
}

func TestPlanPathCheckCaller2GateOpenedStartsTasks(t *testing.T) {
	t.Parallel()
	for _, synchronized := range []bool{true} {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		engine := stepEngine(nil)
		firstStep(t, pool, engine, root.Key)
		var stored *record.StoredPlan
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			var err error
			stored, err = engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			return err
		})
		if stored == nil {
			t.Fatalf("synchronized=%v: no plan rows after the gate opened: the gate took engine_phase_start.go:236, not the startReady path this case drives", synchronized)
		}
		plans := planWrites(t, pool, root.Key)
		t.Logf("caller 2 synchronized=%v: plan source %s; positional plan records %d: %+v", synchronized, stored.Version.Source, len(plans), plans)
		if synchronized && len(plans) != 0 {
			t.Errorf("caller 2 (tasks.go:159) on a task-synchronized engine queued %d positional plan records, want none", len(plans))
		}
	}
}

func TestPlanPathCheckCaller3AddImplementer(t *testing.T) {
	t.Parallel()
	for _, synchronized := range []bool{true} {
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-2"}, needs: []string{"a"}, state: record.TaskWaiting})
		before := len(planWrites(t, pool, root.Key))
		var added bool
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			added, err = engine.addImplementer(ctx, tx, issue, stored, "c")
			return err
		})
		plans := planWrites(t, pool, root.Key)
		t.Logf("caller 3 synchronized=%v: implementer added %v; positional plan records before %d, after %d: %+v", synchronized, added, before, len(plans), plans)
		if !added {
			t.Fatalf("synchronized=%v: addImplementer added no step: plan.go:233 not reached", synchronized)
		}
		if synchronized && len(plans) != before {
			t.Errorf("caller 3 (plan.go:233) on a task-synchronized engine queued %d positional plan records, want none", len(plans)-before)
		}
	}
}

// TestPlanPathCheckProductionCallers scans the daemon's non-test sources for calls. The control
// names calls that do exist; the scan fails as UNKNOWN when it finds none of them.
func TestPlanPathCheckProductionCallers(t *testing.T) {
	t.Parallel()
	calls := map[string][]string{}
	files := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files++
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch fun := call.Fun.(type) {
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			case *ast.Ident:
				name = fun.Name
			}
			for _, arg := range call.Args {
				if id, ok := arg.(*ast.Ident); ok && id.Name == "TriggerGateOpened" {
					calls["arg TriggerGateOpened"] = append(calls["arg TriggerGateOpened"], fset.Position(call.Pos()).String()+" "+name)
				}
			}
			switch name {
			case "StartFirstPhase", "gateOpened", "planFirstStep", "WritePlan", "writePlanOn", "writePlanOnWalks", "addImplementer":
				calls[name] = append(calls[name], fset.Position(call.Pos()).String())
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, at := range calls {
		t.Logf("non-test calls of %s: %q", name, at)
	}
	if files == 0 || len(calls["planFirstStep"]) == 0 || len(calls["WritePlan"]) == 0 {
		t.Fatalf("UNKNOWN: the scan read %d files and found planFirstStep %q, WritePlan %q: it cannot see calls", files, calls["planFirstStep"], calls["WritePlan"])
	}
	// Under Bazel the walk reads only the declared files, so a dropped declaration hides a package.
	// admit.go holds a real WritePlan call: a scan that misses it cannot see admit's calls.
	admit := filepath.Join("..", "admit", "admit.go") + ":"
	if !slices.ContainsFunc(calls["WritePlan"], func(at string) bool { return strings.HasPrefix(at, admit) }) {
		t.Fatalf("UNKNOWN: the scan found WritePlan at %q and none in %s: it does not read admit.go", calls["WritePlan"], admit)
	}
	if got := calls["StartFirstPhase"]; len(got) != 0 {
		t.Errorf("production calls StartFirstPhase at %q", got)
	}
	if got := calls["gateOpened"]; len(got) != 1 || !strings.Contains(got[0], "engine_phase_start.go") {
		t.Errorf("gateOpened is called at %q, want only from StartFirstPhase in engine_phase_start.go", got)
	}
}
