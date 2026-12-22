package daemon

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// unclassifiedLine is the line admission writes, once for the run, for an issue its tick holds that
// no held word is true of (admit's logUnclassified).
const unclassifiedLine = "admission: the record holds an issue no held word is true of"

// unclassifiedMeeting is the log handler of the admission two ticks share. It records every line,
// and holds the first tick that writes unclassifiedLine until the second writes it too, or until a
// tick has ended (ended), or until its bound runs out. A tick writes the line after it marked the
// issue in Admission.unclassifiedLogged, so the first tick waits here past its mark while the second
// runs to its own: the two ticks then meet the field with nothing between them but the guard
// under test. Every other line passes at once, and none takes the meeting's lock, so a line one tick
// logs orders nothing of the other's.
type unclassifiedMeeting struct {
	ended chan struct{}
	mu    sync.Mutex
	lines []string
	met   int
	both  chan struct{}
}

func (m *unclassifiedMeeting) Enabled(context.Context, slog.Level) bool { return true }
func (m *unclassifiedMeeting) WithAttrs([]slog.Attr) slog.Handler       { return m }
func (m *unclassifiedMeeting) WithGroup(string) slog.Handler            { return m }

func (m *unclassifiedMeeting) Handle(_ context.Context, r slog.Record) error {
	if r.Message != unclassifiedLine {
		return nil
	}
	m.mu.Lock()
	m.lines = append(m.lines, r.Message)
	m.met++
	first := m.met == 1
	if m.met == 2 {
		close(m.both)
	}
	m.mu.Unlock()
	if first {
		select {
		case <-m.both:
		case <-m.ended:
		case <-time.After(crossWait):
		}
	}
	return nil
}

func (m *unclassifiedMeeting) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.lines)
}

// seedUnclassified records, in CAPTURE's database pool, a tree whose root holds a slot with its gate
// open, and a member standing mid-phase with no slot: nothing holds the member that admission has a
// word for, and nothing starts it either, so a tick holds it unclassified.
func seedUnclassified(t *testing.T, pool *store.Pool) {
	t.Helper()
	const root, stranded = "CAPTURE-4010", "CAPTURE-4011"
	seedTickIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: root, Tree: root, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	holdSlot(t, pool, root)
	openTree(t, secondPool(t, pool, "CAPTURE"), "CAPTURE", root)
	approved := 1
	putOutboxGate(t, pool, record.NewStore(), record.DesignGate{Issue: root, ArtifactID: "artifact-open", LatestVersion: 1, ApprovedVersion: &approved,
		EverOpened: true})
	parent := root
	seedTickIssue(t, pool, record.Issue{Key: stranded, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "CAPTURE",
		Title: stranded, Tree: root, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", HandedOver: true})
}

// Admission.unclassifiedLogged is written only by the tick's logUnclassified, and the tick is an
// exclusive operation, so two writers never meet in production; the test makes them meet on purpose.
// One admission applies two ControllerTick facts through Admission.Apply from two goroutines, each in
// a transaction of its own without the barrier, on two databases seeded alike, so no row lock of
// one database orders the two. The admission's log handler holds the first tick that logs the
// unclassified issue there, past its mark of the field, until the second tick has met the field
// (unclassifiedMeeting). The issue is logged once in all, the second tick finding the first's mark,
// and the race detector reports nothing. The negative control removes the field's guard (a.mu):
// the two ticks then reach the map with nothing ordering them, and the race detector reports it.
func TestUnclassifiedLoggedIsGuardedForTwoFactsAtOnce(t *testing.T) {
	t.Parallel()
	var pools []*store.Pool
	for range 2 {
		pool := isolatedOutboxPool(t)
		seedUnclassified(t, pool)
		pools = append(pools, secondPool(t, pool, "CAPTURE"))
	}
	meeting := &unclassifiedMeeting{ended: make(chan struct{}), both: make(chan struct{})}
	records := projectRecords{Store: record.NewStore(), project: "CAPTURE"}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "CAPTURE", slog.New(meeting))
	var ended sync.Once
	errs := make(chan error, len(pools))
	var ticks sync.WaitGroup
	for _, pool := range pools {
		ticks.Go(func() {
			defer ended.Do(func() { close(meeting.ended) })
			errs <- store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
				return err
			})
		})
	}
	ticks.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a tick: %v", err)
		}
	}
	if got := meeting.count(); got != 1 {
		t.Fatalf("the two ticks logged the unclassified issue %d times, want once: the second finds the first's mark", got)
	}
}
