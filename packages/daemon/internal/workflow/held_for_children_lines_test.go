package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/childwait"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// startDefaultTerminalReview leaves the project's integration task at its final review.
func startDefaultTerminalReview(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, serial bool) {
	t.Helper()
	steps, err := plan.ParseSteps("implementer reviewer")
	if err != nil {
		t.Fatal(err)
	}
	engine.cfg.DefaultSteps = steps
	firstStep(t, pool, engine, key)
	if serial {
		walksTodaysLine(t, pool, key, issueOf(t, pool, engine, key).Generation)
	}
	move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
}

func expectTerminalChildWait(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, start phase.Phase, children ...string) record.ChildrenWait {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	wait := issue.ChildrenWait
	if issue.Phase != phase.AwaitingChildren || wait == nil || wait.Start != start ||
		wait.Owner.String() != plan.DefaultTask || wait.Owner.Generation() != issue.Generation ||
		!slices.Equal(wait.Children, children) {
		t.Fatalf("%s stands in %s with wait %+v; want %s for its current default task and children %v", key, issue.Phase, wait, start, children)
	}
	return *wait
}

func reconcileTerminalChildWait(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, wantMoved bool) {
	t.Helper()
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if issue.ChildrenWait == nil || !childwait.TerminalPhase(string(issue.ChildrenWait.Start)) {
			return fmt.Errorf("%s has no saved terminal start: %+v", key, issue.ChildrenWait)
		}
		moved, err := engine.ReconcileChildrenWait(ctx, tx, issue, nil)
		if err == nil && moved != wantMoved {
			return fmt.Errorf("reconcile of %s moved work = %t, want %t", key, moved, wantMoved)
		}
		return err
	})
}

// outboxReader is what reads the outbox (queuedSince, lastOutboxID): the pool, or a transaction,
// which reads the rows it queued itself.
type outboxReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// queuedSince is each outbox row q reads queued after mark, of any issue, oldest first, decoded as
// the outbox decodes it.
func queuedSince(ctx context.Context, q outboxReader, mark int64) ([]heldRow, error) {
	rows, err := q.Query(ctx, `select id, kind, issue, payload from outbox where id > $1 order by id`, mark)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var queued []heldRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			return nil, err
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
		}
		queued = append(queued, heldRow{issue: row.Issue, payload: payload})
	}
	return queued, rows.Err()
}

// queuedOn is the payload of each of queued that is queued on LEGION-208 and is a P, oldest first.
func queuedOn[P record.OutboxPayload](queued []heldRow) []P {
	var on []P
	for _, row := range queued {
		if payload, ok := row.payload.(P); ok && row.issue == "LEGION-208" {
			on = append(on, payload)
		}
	}
	return on
}

// roleMessagesSince is each role message queued on LEGION-208 after mark, as "role: body".
func roleMessagesSince(t *testing.T, pool *pgxpool.Pool, mark int64) []string {
	t.Helper()
	queued, err := queuedSince(t.Context(), pool, mark)
	if err != nil {
		t.Fatalf("read the outbox rows queued since row %d: %v", mark, err)
	}
	told := []string{}
	for _, message := range queuedOn[record.RoleMessage](queued) {
		told = append(told, message.Role+": "+message.Body)
	}
	return told
}

// stillClock is time that never moves (supervise.Clock): a machine's timers are armed and never
// fire, so a machine does only what the retry asked of it.
type stillClock struct{}

func (stillClock) Now() time.Time { return retroOpened }

func (stillClock) AfterFunc(time.Duration, func()) supervise.Cancel { return unarmedTimer{} }

func (stillClock) At(time.Time, func()) supervise.Cancel { return unarmedTimer{} }

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// unarmedTimer is the timer stillClock arms: it never fires.
type unarmedTimer struct{}

func (unarmedTimer) Stop() bool { return true }

// relaunchSpecs is a launch the fake runtime accepts (supervise.Specs): the machine fills in whom
// it is for.
type relaunchSpecs struct{}

func (relaunchSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{"/dev/null"}}}, nil
}

func TestADefaultTerminalChildWaitProjectsNoOpenWorkerAndStartsItsOwnPlace(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, line := range retroLines {
		t.Run(line.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			stepRoot(t, pool, phase.Admitted)
			// The issue row's moved_at defaults to the database's wall clock at its insert, which
			// stands after the engine's test clock, and MarkIssueMoved never moves the stamp back.
			// Date the seed's movement at the engine's clock, as a daemon's own clock dates it, so
			// the movements below are recorded.
			execSQL(t, pool, "update issues set moved_at = $2 where key = $1", key, engine.now())
			startDefaultTerminalReview(t, pool, engine, key, line.oldLine)
			seedMirrorChild(t, pool, heldParentNeverReleased, "backlog", key)
			clock := &checkClock{now: engine.now().Add(time.Minute)}
			engine.cfg.Clock = clock.Now
			start, place := phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}
			if line.oldLine {
				start, place = phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}
			}

			approveReview(t, pool, engine)

			wait := expectTerminalChildWait(t, pool, engine, key, start, heldParentNeverReleased)
			issue := issueOf(t, pool, engine, key)
			if task := taskOf(t, pool, engine, key); wait.Owner != task.ID || task.Place != place || task.State != record.TaskRunning {
				t.Fatalf("waiting task = %+v; want default at %+v", task, place)
			}
			if !wait.Since.Equal(engine.now()) || !issue.MovedAt.Equal(wait.Since) || issue.ChildrenWaitedAt != nil {
				t.Fatalf("movement %s, wait since %s, late-report fence %v; want terminal wait at %s and no fence",
					issue.MovedAt, wait.Since, issue.ChildrenWaitedAt, engine.now())
			}
			if wait.TaskPull != (record.PullRequestSnapshot{Known: true, Repo: "sjawhar/legion", Number: 42}) {
				t.Fatalf("the saved terminal start selected %+v, want its own pull request #42", wait.TaskPull)
			}
			if got := record.StartedParents([]record.Issue{issue}, nil); !slices.Equal(got, []string{key}) {
				t.Fatalf("admission candidates = %v, want %s", got, key)
			}
			if awaitsMerge(issue) || len(OpenStepsOf(issue)) != 0 || record.RetroTaskHolds(issue, issue.Generation) {
				t.Fatalf("the terminal wait projects live merge/retro work: %+v", issue)
			}
			if got := supervisesSince(t, pool, key, 0); len(phaseStartsOf(got, phase.Retro))+len(phaseStartsOf(got, phase.Merging))+len(retroStartsOf(got)) != 0 {
				t.Fatalf("the wait opened terminal work: %+v", got)
			}
			mark := lastOutboxID(t, pool)
			clock.now = clock.now.Add(time.Minute)
			reconcileTerminalChildWait(t, pool, engine, key, false)
			if got := supervisesSince(t, pool, key, mark); len(got) != 0 {
				t.Fatalf("an open child allowed supervise requests: %+v", got)
			}
			if after := expectTerminalChildWait(t, pool, engine, key, start, heldParentNeverReleased); !reflect.DeepEqual(after, wait) {
				t.Fatalf("the same open child changed the wait: got %+v, want %+v", after, wait)
			}
			if after := issueOf(t, pool, engine, key); !after.MovedAt.Equal(wait.Since) {
				t.Fatalf("a reconcile with the child still open moved the issue at %s; want the original %s", after.MovedAt, wait.Since)
			}

			mirrorChild(t, pool, heldParentNeverReleased, key, "done", 2)
			reconcileTerminalChildWait(t, pool, engine, key, true)
			assertWalksAt(t, pool, engine, key, start, place)
			if after := issueOf(t, pool, engine, key); after.ChildrenWait != nil || after.ChildrenWaitedAt != nil {
				t.Fatalf("after the terminal start: wait %+v, late-report fence %v; want neither", after.ChildrenWait, after.ChildrenWaitedAt)
			}
			if !line.oldLine {
				assertMergerBesideTheRetro(t, pool, key, issue.Generation, mark)
				return
			}
			starts := supervisesSince(t, pool, key, mark)
			if retros := phaseStartsOf(starts, phase.Retro); len(retros) != 1 || retros[0].Role != claim.RoleImplementer || retros[0].Entry == 0 {
				t.Fatalf("sequential retro starts = %+v, want one implementer entry", retros)
			}
			if mergers := phaseStartsOf(starts, phase.Merging); len(mergers) != 0 {
				t.Fatalf("sequential merger starts = %+v before the retro reports, want none", mergers)
			}
		})
	}
}
