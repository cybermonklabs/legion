package record

import (
	"cmp"
	"context"
	"go/ast"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// passWriter is one SQL statement of the daemon's non-test Go source that writes plan_tasks.pass:
// the file it is in, relative to the daemon's module, the function it is in, and whether the same
// statement names pass_shadow.
type passWriter struct {
	file, function string
	shadow         bool
}

var (
	// writesPlanTasks is a statement that inserts into or updates plan_tasks.
	writesPlanTasks = regexp.MustCompile(`(?i)\b(insert\s+into|update)\s+plan_tasks\b`)
	// namesPass is the column pass named by itself: not passed_head nor pass_shadow, and not a
	// column of another row (excluded.pass, plan_tasks.pass) a statement reads.
	namesPass = regexp.MustCompile(`(?i)(^|[^a-z0-9_.])pass([^a-z0-9_]|$)`)
)

// A receipt of a fail keeps the gap of the input the fail names (PlanTask.PassGap: pass less
// pass_shadow), and reads as no record only where that gap moved, which only a write of pass by a
// release before 20261222010428 does. So every statement of this release that writes a task's pass
// raises its shadow by the same amount in that statement. The set below is every statement of the
// daemon's non-test source that writes plan_tasks.pass, read from that source: a new task's pass
// and shadow (PutPlan), a carried run's (CarryPlan), and the counts of returns every return and
// restart writes (PutReturnCounts: the core's save of Task.Pass, the engine's recordPass and the
// restart of a stopped task). A statement added anywhere else, or one of these that drops the
// shadow, fails the test naming its file and function.
func TestEveryWriterOfATasksPassRaisesItsShadow(t *testing.T) {
	want := []passWriter{
		{file: "internal/record/plan.go", function: "(*Postgres).CarryPlan", shadow: true},
		{file: "internal/record/plan.go", function: "(*Postgres).PutPlan", shadow: true},
		{file: "internal/record/plan.go", function: "(*Postgres).PutReturnCounts", shadow: true},
	}
	got := passWriters(t, filepath.Join("..", ".."), "cmd", "internal")
	for _, writer := range got {
		if !writer.shadow {
			t.Errorf("%s writes plan_tasks.pass in %s and leaves pass_shadow as it stands: a write of pass alone moves the "+
				"task's gap, which reads every receipt of its fails as no record (PlanTask.PassGap)", writer.file, writer.function)
		}
		if !slices.Contains(want, writer) {
			t.Errorf("%s writes plan_tasks.pass in %s, which the set of the writers of a task's pass does not hold",
				writer.file, writer.function)
		}
	}
	for _, writer := range want {
		if !slices.Contains(got, writer) {
			t.Errorf("%s writes plan_tasks.pass and pass_shadow nowhere in %s, which the set of the writers of a task's pass holds",
				writer.file, writer.function)
		}
	}
}

// passWriters is every string of the non-test Go source under each of dirs of module that inserts
// into or updates plan_tasks naming pass, with the function declaration it is in.
func passWriters(t *testing.T, module string, dirs ...string) []passWriter {
	t.Helper()
	var writers []passWriter
	files := 0
	for _, dir := range dirs {
		files += eachDeclaration(t, module, dir, func(file, function string, decl ast.Decl) {
			ast.Inspect(decl, func(node ast.Node) bool {
				lit, ok := node.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("read the string at %s in %s: %v", file, function, err)
				}
				if writesPlanTasks.MatchString(text) && namesPass.MatchString(text) {
					writers = append(writers, passWriter{file: file, function: function, shadow: strings.Contains(text, "pass_shadow")})
				}
				return true
			})
		})
	}
	if files < 100 {
		t.Fatalf("read %d non-test Go files under %v of %s, want the daemon's whole source", files, dirs, module)
	}
	slices.SortFunc(writers, func(a, b passWriter) int {
		return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.function, b.function))
	})
	return writers
}

// Every write of this release keeps a task's gap (PlanTask.PassGap): a task PutPlan adds starts at
// gap 0 whatever its pass, each count of returns PutReturnCounts writes moves the shadow with the
// pass, and a carried run keeps both. The control is the release before's own write of the counts
// (8ce98428 packages/daemon/internal/record/plan.go:1933), which names no shadow: its return raises
// pass alone and moves the gap by it.
func TestNoWriteOfThisReleaseMovesATasksGap(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	issue := issueFixture(planIssue)
	gen := issue.Generation
	v, tasks, steps := ownersPlan(planIssue, gen, 1, planOwner, planGivenAt)
	tasks[0].Needs, tasks[0].State = nil, TaskPassed
	tasks[0].Place = TaskPlace{Kind: PlaceStep, Position: 1}
	tasks[0].Counts = ReturnCounts{Pass: 2}
	gapOf := func(tx pgx.Tx, generation uint64) (int, int, int) {
		t.Helper()
		a, ok := readPlan(t, tx, planIssue, generation).TaskOf("a")
		if !ok {
			t.Fatalf("the plan of %s at generation %d holds no task a", planIssue, generation)
		}
		return a.Counts.Pass, a.PassShadow, a.PassGap()
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		putPlan(t, tx, v, tasks, steps)
		if pass, shadow, gap := gapOf(tx, gen); pass != 2 || shadow != 2 || gap != 0 {
			t.Fatalf("a task PutPlan adds at pass 2 = pass %d, shadow %d, gap %d; want 2, 2 and 0", pass, shadow, gap)
		}
		for _, pass := range []int{3, 5} {
			must(t, records.PutReturnCounts(ctx, tx, planIssue, gen, "a", ReturnCounts{Pass: pass}))
			if got, shadow, gap := gapOf(tx, gen); got != pass || shadow != pass || gap != 0 {
				t.Fatalf("after the counts of returns at pass %d, a = pass %d, shadow %d, gap %d; want the shadow raised with the pass, gap 0",
					pass, got, shadow, gap)
			}
		}
		must(t, records.MarkRunStarted(ctx, tx, planIssue, gen, planIssue, planGivenAt, true))
		must(t, records.CarryPlan(ctx, tx, planIssue, gen, gen+1, true))
		if pass, shadow, gap := gapOf(tx, gen+1); pass != 5 || shadow != 5 || gap != 0 {
			t.Fatalf("the carried run's a = pass %d, shadow %d, gap %d; want 5, 5 and 0, as the run it carries", pass, shadow, gap)
		}
		// The control: the release before's return writes the pass alone.
		if _, err := tx.Exec(ctx, `update plan_tasks set pass = $4, backward_moves = $5
			where issue = $1 and generation = $2 and task = $3`, planIssue, int64(gen+1), "a", 6, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		if pass, shadow, gap := gapOf(tx, gen+1); pass != 6 || shadow != 5 || gap != 1 {
			t.Fatalf("after the release before's return, a = pass %d, shadow %d, gap %d; want 6, 5 and 1: its write moves the gap",
				pass, shadow, gap)
		}
	})
}
