package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func pauseTestProject(t *testing.T, pool *pgxpool.Pool, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ($1, $2, 'operator', 'the model provider is down') returning id`, testProject, at).Scan(&id); err != nil {
		t.Fatalf("pause %s: %v", testProject, err)
	}
	return id
}

func endTestPause(t *testing.T, pool *pgxpool.Pool, id int64, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update project_pauses
		set ended_at = $2, ended_by_kind = 'operator', ended_by_session = '' where id = $1`, id, at); err != nil {
		t.Fatalf("resume %s: %v", testProject, err)
	}
}

func slottedKeys(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var keys []string
	for _, slot := range slots(t, pool) {
		keys = append(keys, slot.Issue)
	}
	return keys
}

func TestAPausedProjectPromotesNothingUntilItsPauseEnds(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const existing, waiting = "LEGION-901", "LEGION-NEXT"
	fixture := architectWakeRoot(existing)
	fixture.state, fixture.given, fixture.task = supervise.StateWorking, fixture.entry-1, false
	seedArchitectWakeRoot(t, pool, fixture)
	seedWaiting(t, pool, waiting, "B")
	registerController(t, pool)
	admission := quiet(t, 2)
	var reads []string
	admission.UseTaskReader(func(key string) { reads = append(reads, key) })
	held := slottedKeys(t, pool)

	pause := pauseTestProject(t, pool, fixedNow)
	tick(t, pool, admission, "paused-tick")
	apply(t, pool, admission, "paused-fact", intake.DispatchIssue{Key: waiting, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: waiting, Rank: "B", HandedOver: handed}, engineStub{})

	if got := slottedKeys(t, pool); !slices.Equal(got, held) {
		t.Fatalf("slots while paused = %v, want %v alone: a paused project promotes nothing", got, held)
	}
	if got := issue(t, pool, waiting); got.Status != "todo" {
		t.Fatalf("%s stands %q while paused, want todo: it was promoted", waiting, got.Status)
	}
	for _, key := range []string{existing, waiting} {
		if starts := convergeStarts(t, pool, key); len(starts) != 0 {
			t.Fatalf("start rows of %s while paused = %+v, want none: a paused project sends no owed entry", key, starts)
		}
	}
	if len(reads) != 0 {
		t.Fatalf("admission asked Dispatch to refresh %v while the project was paused", reads)
	}
	assertControllerNotices(t, pool, nil)

	endTestPause(t, pool, pause, fixedNow)
	tick(t, pool, admission, "resumed-tick")
	if got := slottedKeys(t, pool); !slices.Equal(got, append(held, waiting)) {
		t.Fatalf("slots once the pause ended = %v, want %v and %s", got, held, waiting)
	}
	applyFactPass(t, pool, admission, "resumed-again")
	if starts := convergeStarts(t, pool, existing); len(starts) != 0 {
		t.Fatalf("starts of %s after the pause = %+v, want none: its architect is at work one entry behind, so an admission pass sends it no owed entry, and the plugin's own ask recovers it",
			existing, starts)
	}
	if starts := architectStarts(t, pool, waiting); starts != 1 || !slices.Contains(reads, waiting) {
		t.Fatalf("after the pause %s has %d architect starts and Dispatch reads %v, want one start and a fresh read", waiting, starts, reads)
	}
	assertControllerNotices(t, pool, nil)
}

func TestTheResumesPassPromotesAndQueuesNoTickNotice(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedWaiting(t, pool, "LEGION-NEXT", "B")
	registerController(t, pool)
	admission := quiet(t, 1)
	pause := pauseTestProject(t, pool, fixedNow)
	apply(t, pool, admission, "paused-fact", intake.DispatchIssue{Key: "LEGION-NEXT", ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: "LEGION-NEXT", Rank: "B", HandedOver: handed}, engineStub{})
	if got := slottedKeys(t, pool); len(got) != 0 {
		t.Fatalf("slots while paused = %v, want none", got)
	}

	endTestPause(t, pool, pause, fixedNow)
	if _, err := applyRankedFact(t, context.Background(), pool, "pause", "project-resumed", intake.ProjectResumed{},
		engineStub{}, admission); err != nil {
		t.Fatalf("apply the resume's pass: %v", err)
	}

	if got := slottedKeys(t, pool); !slices.Equal(got, []string{"LEGION-NEXT"}) {
		t.Fatalf("slots after the resume's pass = %v, want LEGION-NEXT: the pass promotes", got)
	}
	var ticks int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox
		where kind = 'controller_notice' and payload->>'kind' = 'tick'`).Scan(&ticks); err != nil {
		t.Fatalf("read the tick notices: %v", err)
	}
	if ticks != 0 {
		t.Fatalf("tick notices after the resume's pass = %d, want none: the resume wakes nobody by itself", ticks)
	}
}
