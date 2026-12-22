package daemon

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// todoCheckMeeting is the interleaving the held todo wake's test forces at admission's check
// (admit.Admission.UseTodoCheckHook): the first event to reach the hook waits until the other has
// reached it too, or pg_locks shows the other's transaction waiting on the barrier, and then both
// go on; the second goes on as it arrives.
type todoCheckMeeting struct {
	mu      sync.Mutex
	arrived int
	both    chan struct{}
	waiting func() bool
}

func (m *todoCheckMeeting) reached(string) {
	m.mu.Lock()
	m.arrived++
	first := m.arrived == 1
	if m.arrived == 2 {
		close(m.both)
	}
	m.mu.Unlock()
	if !first {
		return
	}
	deadline := time.Now().Add(treesWait)
	for time.Now().Before(deadline) {
		select {
		case <-m.both:
			return
		default:
		}
		if m.waiting() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The held controller-todo wake is a check of the whole project and then an insert: an event of an
// unrecorded, unlabelled issue in todo checks that no todo wake is pending and holds one
// (admit's holdTodoWake). Two such events of two issues are applied at once from two goroutines
// through intake.ApplyFact (store.TransactScoped), each on a store pool of its own on the same
// database, so they meet only at the database's barrier, and the hook after the check forces their
// interleaving (todoCheckMeeting). Each update takes its own issue key, then the project's
// todo-wake read refuses that shared attempt. The second exclusive attempt waits on the barrier
// while the first holds the wake and commits; then the second's check finds it pending. Exactly
// one held wake is in the outbox. The negative control gives DispatchIssue the shared barrier
// with no fence (treelock.SharedUnfencedForTests): both checks answer none before either inserts,
// two wakes are held, and the test fails.
func TestTwoUnlabelledTodoEventsHoldOneWake(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	project := testpg.Project
	now := time.Now().UTC()
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutRankState(ctx, tx, project, record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: now}})
	}); err != nil {
		t.Fatalf("seed the rank state: %v", err)
	}
	poolOf := func() *store.Pool {
		st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
		if err != nil {
			t.Fatalf("open a store: %v", err)
		}
		t.Cleanup(st.Close)
		st.Pool().UseProject(project)
		return st.Pool()
	}
	pools := []*store.Pool{poolOf(), poolOf()}
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: project, Clock: func() time.Time { return now }}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 2, project, log)
	meeting := &todoCheckMeeting{both: make(chan struct{}), waiting: func() bool {
		var waits bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_locks where not granted and `+thisDatabase+` and `+barrierWhere+`)`, project).Scan(&waits); err != nil {
			t.Errorf("read the barrier's waiters: %v", err)
			return true
		}
		return waits
	}}
	admission.UseTodoCheckHook(meeting.reached)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i, key := range []string{project + "-10", project + "-11"} {
		wg.Go(func() {
			_, err := intake.ApplyFact(ctx, pools[i], "dispatch", "todo-"+key, intake.DispatchIssue{Key: key, Seq: 1, Type: "issue.updated",
				Status: "todo", Title: key, Rank: "A", ResolvedRepo: liveRepo}, engine, admission)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("an event: %v", err)
		}
	}
	var held int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where next_at = $1`, record.TodoHeldAt).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 1 {
		t.Fatalf("the two events hold %d todo wakes, want one", held)
	}
}
