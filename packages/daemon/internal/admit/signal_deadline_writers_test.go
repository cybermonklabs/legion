package admit

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// deadlineWriter is one writer of the signal deadline, applied at or past the moment of the
// deadline T a kill committed: passes are the expected committed passes, keeps whether it leaves
// T as it stands, and why says what decides it. arrange readies the row before the writer, write
// applies the writer, and neither applies T's firing.
type deadlineWriter struct {
	name    string
	passes  []signals.PassKind
	keeps   bool
	why     string
	arrange func(t *testing.T, pool *pgxpool.Pool, run *writerRun)
	write   func(t *testing.T, pool *pgxpool.Pool, run *writerRun)
}

// writerRun is one row's run: lt, the live test whose admission applies T's firing after the
// writer (a writer that boots a daemon again hands its own), the deadline T, and the turn edge an
// arrange hands its writer.
type writerRun struct {
	lt   *liveTest
	due  record.SignalDeadline
	edge intake.TurnEdge
}

// writersHolder is the slot holder of every row, idle since 10:30 (idleHolderTest).
const writersHolder = "ACME-350"

// passesFrom is each pass committed from the from-th on, in order.
func (lt *liveTest) passesFrom(from int) []signals.PassKind {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return slices.Clone(lt.passes[from:])
}

// deadlineWriters exercises the passes and input facts that can affect the signal deadline.
// Only a pass that may admit ordinary new runs replaces a due deadline.
func deadlineWriters() []deadlineWriter {
	tick := func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
		t.Helper()
		tickThrough(t, pool, run.lt.admission, "tick-at-the-deadline")
	}
	fire := func(id string) func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
		return func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
			t.Helper()
			applyThrough(t, pool, run.lt.admission, "signals", id, intake.SignalDeadline{At: run.due.Due, Fence: run.due.Fence})
		}
	}
	return []deadlineWriter{
		{name: "a tick's pass with the rule on", passes: []signals.PassKind{signals.PassTick}, keeps: true,
			why:   "signals.Decide holds ordinary new runs at a tick, leaving the crossing to its firing",
			write: tick},
		{name: "a report of model requests that moves no series", keeps: true,
			why:     "it runs no pass, so it starts nothing; the tick's pass before it recorded the series past the crossing, so nothing moved",
			arrange: tick,
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.at(run.due.Due.Add(5 * time.Second))
				run.lt.request(t, pool, "r1", run.due.Due.Add(time.Second), 10)
			}},
		{name: "a slot holder's turn edge that moves no series", keeps: true,
			why: "it runs no pass, so it starts nothing; the tick's pass before it read the holder's turn, which the claim recorded, so nothing moved",
			arrange: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.edge = holderTurnStarts(t, pool, writersHolder)
				tick(t, pool, run)
			},
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				applyThrough(t, pool, run.lt.admission, "supervise", "turn-start", run.edge)
			}},
		{name: "the deadline's own pass", passes: []signals.PassKind{signals.PassDeadline},
			why:   "the firing's pass may admit ordinary new runs and is owed the crossing",
			write: fire("fire-at-the-deadline")},
		{name: "a setting change's pass", passes: []signals.PassKind{signals.PassEvent},
			why: "an event's pass may admit ordinary new runs, as the firing's may",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.settings.set(on(map[string]float64{signals.Kills: 1, signals.Queue: 2}))
				applyThrough(t, pool, run.lt.admission, "api", "setting-queue-limit", intake.SignalSettingChanged{Change: settingChange(signals.Queue, new(2.0),
					store.PauseActor{Kind: store.PauseByOperator}, run.due.Due, "the owner set the merge queue's limit at 2 hours")})
			}},
		{name: "the resume's pass after a firing spent while paused", passes: []signals.PassKind{signals.PassEvent},
			why: "the paused firing changed nothing; the resume's event pass may admit ordinary new runs",
			arrange: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				t.Helper()
				pause := pauseProject(t, pool, acmeProject, run.due.Due.Add(-time.Minute))
				passes := run.lt.passCount()
				fire("fire-while-paused")(t, pool, run)
				if got := run.lt.passCount(); got != passes {
					t.Errorf("the firing while the project is paused committed %d passes, want none: a paused project's pass returns at the pause", got-passes)
				}
				if got := committedDeadline(t, pool); got != run.due {
					t.Errorf("the firing while the project is paused left the committed deadline at %+v, want %+v as it stood", got, run.due)
				}
				if got := openedWord(t, pool, gateQueued); got != "the trees open of [ACME-301] are []" {
					t.Errorf("after the firing while the project is paused: %s, want the root still waiting for the resume's pass", got)
				}
				endTestPause(t, pool, pause, run.due.Due)
			},
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.resume(t, pool, "resume-after-the-pause")
			}},
		{name: "a queue event's pass", passes: []signals.PassKind{signals.PassEvent},
			why: "an event's pass may admit ordinary new runs, as the firing's may",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				run.lt.queued(t, pool, 7, run.due.Due.Add(-30*time.Minute), run.due.Due.Add(-10*time.Minute))
			}},
		{name: "the boot's pass", passes: []signals.PassKind{signals.PassEvent},
			why: "boot at or past the deadline runs an event pass that may admit ordinary new runs",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				restarted := newLiveTest(t, 2, nil, on(map[string]float64{signals.Kills: 1}))
				restarted.at(run.due.Due)
				applyThrough(t, pool, restarted.admission, "daemon", "boot-again", intake.DaemonBooted{Boot: 2})
				run.lt = restarted
			}},
		{name: "the Dispatch consumer's position's pass", passes: []signals.PassKind{signals.PassEvent},
			why: "the consumer release runs an event pass that may admit ordinary new runs",
			write: func(t *testing.T, pool *pgxpool.Pool, run *writerRun) {
				applyThrough(t, pool, run.lt.admission, "dispatch", "position", intake.DispatchConsumerPosition{AckFloorStream: 1, Idle: true})
			}},
	}
}

// Each writer of the project's one signal deadline either leaves a committed deadline that is
// due as it stands, at its moment and under its fence, so its firing still runs its pass, or runs
// the crossing's start itself: only a pass that may admit ordinary new runs replaces it
// (commitDeadline's startsNewRuns). Each row commits the deadline T of a kill that
// holds a new run with a slot free, sets the clock at or past T, applies its writer and then
// T's firing, and the root has started. A row that keeps finds T committed after its writer, and
// T's firing runs its pass, which starts the root; a row that replaces finds the root started by
// its writer's own pass and T no longer committed, so T's firing is stale and runs no pass.
func TestSignalDeadlineWriterInventory(t *testing.T) {
	t.Parallel()
	rows := deadlineWriters()
	started := "the trees open of [ACME-301] are [ACME-301]"
	waiting := "the trees open of [ACME-301] are []"
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			lt, due := killDeadlineTest(t, pool, writersHolder)
			lt.at(due.Due)
			run := &writerRun{lt: lt, due: due}
			if row.arrange != nil {
				row.arrange(t, pool, run)
				if got := committedDeadline(t, pool); got != due {
					t.Fatalf("before the writer the committed deadline is %+v, want %+v: the row's arrangement must leave T to its writer", got, due)
				}
			}
			if now := run.lt.admission.now(); now.Before(due.Due) {
				t.Fatalf("the writer runs at %s, before the deadline's moment %s", now, due.Due)
			}
			daemon, from := run.lt, run.lt.passCount()
			row.write(t, pool, run)
			if run.lt != daemon {
				from = 0
			}
			wrote := run.lt.passesFrom(from)
			if !slices.Equal(wrote, row.passes) {
				t.Errorf("the writer committed the passes %v, want %v", wrote, row.passes)
			}
			after := committedDeadline(t, pool)
			if row.keeps {
				if after != due {
					t.Errorf("after the writer the committed deadline is %+v, want T, %+v, at its moment and under its fence: %s", after, due, row.why)
				}
				if got := openedWord(t, pool, gateQueued); got != waiting {
					t.Errorf("after the writer: %s, want the root left to the firing's pass", got)
				}
			} else {
				if after == due {
					t.Errorf("after the writer the committed deadline is still T, %+v, want a new fence or none: %s", due, row.why)
				}
				if got := openedWord(t, pool, gateQueued); got != started {
					t.Errorf("after the writer: %s, want the root started by the writer's own pass: %s", got, row.why)
				}
			}
			from = run.lt.passCount()
			applyThrough(t, pool, run.lt.admission, "signals", "fire-after-the-writer", intake.SignalDeadline{At: due.Due, Fence: due.Fence})
			fired := run.lt.passesFrom(from)
			if row.keeps && !slices.Equal(fired, []signals.PassKind{signals.PassDeadline}) {
				t.Errorf("T's firing after the writer committed the passes %v, want its deadline's pass", fired)
			}
			if !row.keeps && len(fired) != 0 {
				t.Errorf("T's firing after the writer committed the passes %v, want none: the writer replaced T, so its firing is stale", fired)
			}
			if got := openedWord(t, pool, gateQueued); got != started {
				t.Errorf("after the writer and T's firing: %s, want the root started", got)
			}
		})
	}
}
