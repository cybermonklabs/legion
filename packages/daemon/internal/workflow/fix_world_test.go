package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A fix world's tasks, as FixTask and BesideFixTask compose them, are the tasks a walk of the same
// world through the engine writes. The walk: LEGION-208 on the project's default steps, a fix
// world's own `implementer tester reviewer` (fixWorldSteps), its working copy under a directory
// whose path holds a space and a quote, so the fix's commands quote each word that names it; the
// implementer completes at the head with implement version 2, and the task moves to testing; k-ci
// fails at the head while the tester runs, and the read of its job starts fix 1, whose start row
// holds the fix's task. The tester's start beside the running fix is composed as the engine
// composes a step's start (Engine.start's stepStanding, told by transition's task with the report
// of the implementer's completion), from the records the walk wrote. The control: each task names
// what makes it that world's, the fix's own working copy, its job and its quoted commands, and the
// step beside the fix its push to its own branch and the implementer's report, so two texts that
// both miss them fail.
func TestAFixWorldsTasksAreTheTasksTheEngineWrites(t *testing.T) {
	t.Parallel()
	const workspace = "/work/a rig's run/LEGION-208"
	engine := returnEngine()
	engine.cfg.DefaultSteps = fixWorldSteps
	engine.cfg.WorkspaceDir = func(string, ghrepo.Repository, claim.Role) string { return workspace }
	r := newFixRig(t, engine, nil)
	completed := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleImplementer)),
		Summary: "done", Commit: fixHead, HandoffRecord: "implement-2", HandoffVersion: 2}
	if result := r.apply("implement-2", completed); result.Refusal != nil {
		t.Fatalf("the implementer's completion at %s was refused: %+v", fixHead, result.Refusal)
	}
	assertPhase(t, r.pool, phase.Testing)
	r.fails(fixHead, "k-ci")
	applyRefusingNothing(t, r.pool, engine, intake.FixJobRead{Key: "LEGION-208", Generation: 1, Task: defaultTask, Fix: 1,
		Name: "unit-tests", URL: fixPage})
	starts := r.fixStarts()
	if len(starts) != 1 {
		t.Fatalf("the starts of a fix = %+v, want one", starts)
	}
	var beside string
	onStored(t, r.pool, engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := firstScope(ctx, tx, engine, issue)
		if err != nil {
			return err
		}
		at, err := engine.stepStanding(ctx, tx, s, nil)
		if err != nil {
			return err
		}
		report, err := engine.phaseRow(ctx, tx, issue, claim.RoleImplementer)
		if err != nil {
			return err
		}
		pr, err := engine.store.PullRequest(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		beside, err = task(issue, at, report, pr, "")
		return err
	})

	world := FixWorld{Issue: "LEGION-208", Title: "root", Repository: statesRepo, Generation: 1, Workspace: workspace,
		PullRequest: 42, Check: "k-ci", Head: fixHead, Case: "failure", Job: "unit-tests", Page: fixPage, Implemented: 2}
	for _, tc := range []struct {
		name    string
		written string
		compose func(FixWorld) (string, error)
		names   []string
	}{
		{name: "the fix's start", written: starts[0].Task, compose: FixTask, names: []string{
			"Working copy: branch legion/LEGION-208, directory " + workspace + "-fix.\n",
			`Phase: implementing. This is a fix: check "k-ci" failed at ` + fixHead + ` (CI job "unit-tests" ended "failure", page "` + fixPage + `").`,
			`jj -R '/work/a rig'\''s run/LEGION-208-fix' bookmark set legion-beside/LEGION-208/1/default/fix-1/implementer -r '@-'`,
			" Task: default. Step 1 of 3: implementer.",
		}},
		{name: "the tester's start beside the fix", written: beside, compose: BesideFixTask, names: []string{
			"Working copy: branch legion/LEGION-208, directory " + workspace + ".\n",
			"Phase: testing. Task: default. Step 2 of 3: tester.",
			` Step 1 (implementer) reported: implement version 2. A fix of this task runs: check "k-ci" failed at ` + fixHead + ".",
			"push your commits to your own branch legion-beside/LEGION-208/1/default/fix-1/tester with ",
			" Handoff commit: " + fixHead + ".",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			composed, err := tc.compose(world)
			if err != nil {
				t.Fatalf("compose %s of the world: %v", tc.name, err)
			}
			if composed != tc.written {
				t.Fatalf("%s as the world composes it =\n%q\nas the engine writes it =\n%q", tc.name, composed, tc.written)
			}
			assertHolds(t, tc.name, composed, tc.names...)
		})
	}
}

// A fix world the engine would open no such fix in is refused, by FixTask and BesideFixTask alike,
// with the error of the check that refuses it (FixWorld.records): a repository that does not parse,
// an implement version below 1, and an issue key that no branch beside the fix can name. The
// control: the world each row changes one field of, which both compose, so each refusal is the
// changed field's.
func TestAFixWorldTheEngineWouldOpenNoFixInIsRefused(t *testing.T) {
	t.Parallel()
	world := FixWorld{Issue: "LEGION-208", Title: "root", Repository: statesRepo, Generation: 1, Workspace: "/work/LEGION-208",
		PullRequest: 42, Check: "k-ci", Head: fixHead, Case: "failure", Job: "unit-tests", Page: fixPage, Implemented: 2}
	composers := []struct {
		name    string
		compose func(FixWorld) (string, error)
	}{{name: "FixTask", compose: FixTask}, {name: "BesideFixTask", compose: BesideFixTask}}
	for _, c := range composers {
		if _, err := c.compose(world); err != nil {
			t.Fatalf("%s of the world = %v, want its task", c.name, err)
		}
	}
	for _, tc := range []struct {
		name    string
		change  func(*FixWorld)
		refusal string
	}{
		{name: "a repository that does not parse", change: func(w *FixWorld) { w.Repository = "legion" },
			refusal: `the repository of the world of LEGION-208 must be "owner/name"`},
		{name: "no implement record", change: func(w *FixWorld) { w.Implemented = 0 },
			refusal: "the world of LEGION-208 names implement version 0"},
		{name: "a fix whose own branch cannot be named", change: func(w *FixWorld) { w.Issue = "LEGION_208" },
			refusal: "the world of LEGION_208 opens no fix: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused := world
			tc.change(&refused)
			for _, c := range composers {
				if task, err := c.compose(refused); err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("%s of a world with %s = %q, %v, want it refused: %s", c.name, tc.name, task, err, tc.refusal)
				}
			}
		})
	}
}
