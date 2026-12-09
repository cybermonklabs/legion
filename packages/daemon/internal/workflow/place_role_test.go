package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// coderEngine is deploymentEngine under a deployment that also defines coder, a role of the type
// implementation.
func coderEngine() *Engine {
	engine := deploymentEngine()
	engine.cfg.Deployment.Roles["coder"] = plan.RoleDef{Name: "coder", Type: plan.TypeImplementation}
	return engine
}

// placeRoleCase is a plan of one task a and the types its rows record, as the table of the one
// rule of who works each place holds it (record/place_worker_test.go).
type placeRoleCase struct {
	steps string
	types []plan.Type
}

// placeRoleCases are the plans of that table: a retro that is the implementer's, a keyed
// implementer's, the owner's for a task with no step of the type implementation, for a task whose
// only such step is the owner's and for one whose last such step is, and a coder's, a role of the
// deployment of the type implementation.
var placeRoleCases = []placeRoleCase{
	{"implementer tester", []plan.Type{plan.TypeImplementation, plan.TypeTesting}},
	{"implementer:x reviewer implementer:y", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}},
	{"tester", []plan.Type{plan.TypeTesting}},
	{"implementer:owner reviewer", []plan.Type{plan.TypeImplementation, plan.TypeReview}},
	{"implementer reviewer implementer:owner", []plan.Type{plan.TypeImplementation, plan.TypeReview, plan.TypeImplementation}},
	{"coder checker", []plan.Type{plan.TypeImplementation, plan.TypeTesting}},
	{"checker", []plan.Type{plan.TypeTesting}},
}

// seedPlaceRolePlan writes key's plan of c at generation, each step's type as c records it, its task
// at no act.
func seedPlaceRolePlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, c placeRoleCase) {
	t.Helper()
	seedStepsPlan(t, pool, key, generation, strings.Fields(c.steps)...)
	for i, typ := range c.types {
		execSQL(t, pool, `update plan_steps set type=$3 where issue=$1 and task='a' and position=$2`, key, i+1, string(typ))
	}
}

// moveTaskTo moves key's task to place, running, standing in to, through the one writer of where a
// task stands (moveTask), and answers the issue as writeIssue records its derived standing. Like
// the reads below (issueAndWalkAt), it runs in a fact's transaction with no boot pass before it:
// the move counts no start, as no test of the running role needs one.
func moveTaskTo(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, to phase.Phase, place record.TaskPlace) record.Issue {
	t.Helper()
	var moved record.Issue
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, *issue)
		if err != nil {
			return err
		}
		if err := engine.moveTask(ctx, tx, &s, to, place, record.TaskRunning); err != nil {
			return err
		}
		moved, err = engine.writeIssue(ctx, tx, s.issue)
		return err
	})
	return moved
}

// issueAndWalkAt is key as the store reads it now and the walk of its first task (firstScope),
// read in one transaction with no boot pass before it.
func issueAndWalkAt(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) (record.Issue, Walk) {
	t.Helper()
	var issue record.Issue
	var walk Walk
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		read, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if read == nil {
			t.Fatalf("no issue %s", key)
		}
		issue = *read
		s, err := firstScope(ctx, tx, engine, issue)
		walk = s.walk
		return err
	})
	return issue, walk
}

// The running role of an issue names the claim that works the place its task stands at: the
// architect at a step or a retro the owner does, the agent acceptance at a step acceptance with no
// key, the role of the retro's agent at the retro, and the step's role otherwise. The move of the
// task and the store's read of the issue give the same Running entry, which RunsAt answers at each
// phase the place runs as; OpenStepsOf, which names no architect, answers none at the owner's
// place. A hold keeps the role for the phase it left. A converted default plan has its real default
// task; a genuinely unstarted generation with no plan rows runs no work, while TodaysRole keeps
// the default phase mapping. The control is the running role read from the step's role alone:
// the owner's step reads the implementer, whose worker a boot, a wake, a silence repair or a
// catch-up would start for it.
func TestTheRunningRoleNamesTheClaimThatWorksThePlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		words        string
		types        map[string]string
		to           phase.Phase
		place        record.TaskPlace
		worker, open claim.Role
	}{
		{"implementer:owner reviewer", nil, phase.Implementing, stepPlace(1), claim.RoleArchitect, ""},
		{"implementer reviewer acceptance", nil, phase.Accepting, stepPlace(3), claim.RoleAcceptance, claim.RoleAcceptance},
		{"tester", nil, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleArchitect, ""},
		{"implementer tester", nil, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer, claim.RoleImplementer},
		{"coder checker", map[string]string{"coder": "implementation", "checker": "testing"}, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, "coder", "coder"},
	} {
		t.Run(tc.words, func(t *testing.T) {
			pool, engine := migratedPool(t), coderEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, strings.Fields(tc.words)...)
			for role, typ := range tc.types {
				execSQL(t, pool, `update plan_steps set type=$3 where issue=$1 and task='a' and role=$2`, root.Key, role, typ)
			}
			moved := moveTaskTo(t, pool, engine, root.Key, tc.to, tc.place)
			read, _ := issueAndWalkAt(t, pool, engine, root.Key)
			for name, issue := range map[string]record.Issue{"move": moved, "read": read} {
				if len(issue.Running) != 1 || issue.Running[0].Role != tc.worker || !issue.RunsAt(tc.to, tc.worker) {
					t.Fatalf("%s reads running %+v, want %s", name, issue.Running, tc.worker)
				}
				open := OpenStepsOf(issue)
				if tc.open == "" {
					if len(open) != 0 {
						t.Fatalf("owner gets phase-worker work: %+v", open)
					}
				} else if len(open) != 1 || open[0].Role != tc.open {
					t.Fatalf("open steps = %+v, want %s", open, tc.open)
				}
			}
		})
	}
	t.Run("a hold keeps the role of the place it left", func(t *testing.T) {
		pool, engine := migratedPool(t), coderEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer:owner", "reviewer")
		moveTaskTo(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
		holdTask(t, pool, engine, root.Key, record.HoldEscalated)
		held, _ := issueAndWalkAt(t, pool, engine, root.Key)
		if held.RunsAt(phase.Held, claim.RoleArchitect) || !held.RunsAt(phase.Implementing, claim.RoleArchitect) || len(OpenStepsOf(held)) != 0 {
			t.Fatalf("held owner's work = %+v", held)
		}
	})
	t.Run("converted default and genuinely unstarted no-plan scope", func(t *testing.T) {
		pool, engine := migratedPool(t), coderEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedAt(t, pool, root, phase.Implementing)
		issue, walk := issueAndWalkAt(t, pool, engine, root.Key)
		if !walk.Stored || walk.Task != plan.DefaultTask || !issue.RunsAt(phase.Implementing, claim.RoleImplementer) {
			t.Fatalf("converted default = %+v, walk %+v", issue, walk)
		}
		unstarted := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().DeletePlan(t.Context(), tx, unstarted.Key, unstarted.Generation)
		})
		issue, walk = issueAndWalkAt(t, pool, engine, unstarted.Key)
		if walk.Stored || len(issue.Running) != 0 || len(OpenStepsOf(issue)) != 0 {
			t.Fatalf("unstarted no-plan issue runs work: %+v, %+v", issue, walk)
		}
		if record.TodaysRole(phase.Implementing) != claim.RoleImplementer || record.TodaysRole(phase.Accepting) != claim.RoleArchitect {
			t.Fatal("legacy default role mapping changed")
		}
	})
}

// The store's read of the running role (Issue.Running) and the walk's (Walk.endingRole) give one
// answer at every place of every plan of the record's place-worker table: the architect exactly
// where the agent at the place is the owner, else the role that works the place. So the SQL and
// the one rule cannot drift apart.
func TestThePlaceRoleOfTheStoreIsTheWalks(t *testing.T) {
	t.Parallel()
	for _, c := range placeRoleCases {
		t.Run(c.steps, func(t *testing.T) {
			pool, engine := migratedPool(t), coderEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedPlaceRolePlan(t, pool, root.Key, root.Generation, c)
			places := []record.TaskPlace{{Kind: record.PlaceRetro}}
			for i := range c.types {
				places = append(places, stepPlace(i+1))
			}
			for _, place := range places {
				to := phase.Retro
				if place.Kind == record.PlaceStep {
					role, _, _ := strings.Cut(strings.Fields(c.steps)[place.Position-1], ":")
					to = plan.RunsAs(role)
				}
				moveTaskTo(t, pool, engine, root.Key, to, place)
				issue, walk := issueAndWalkAt(t, pool, engine, root.Key)
				want := walk.endingRole(to)
				if want == "" || len(issue.Running) != 1 || issue.Running[0].Role != want {
					t.Fatalf("%s at %+v: store %+v, walk role %s", c.steps, place, issue.Running, want)
				}
			}
		})
	}
}
