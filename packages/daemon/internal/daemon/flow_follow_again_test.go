package daemon

import (
	"context"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The follow prepares two moves from A to B. Another writer moves the second issue to C while the
// follow waits on its listing, so the follow's transaction writes nothing for it and follows it
// again once it commits. The follow's own pass, which the first move pays for, reads C as unread:
// the follow resolved only the first issue. C has one in flight before the other writer's move, at
// its flow limit of one (T=24), and C's waiter was held at the pass before the follow. A reading
// taken right after the commit, before the follow asks for the second issue again, reads B as known
// and C as unread.
func TestFlowRepositoryFollowReadsAnIssueItFollowsAgainAsUnread(t *testing.T) {
	t.Parallel()
	const before, after, third = "acme/widgets", "acme/tools", "acme/gadgets"
	const moved, inC, waiterC = "LEGION-641", "LEGION-642", "LEGION-643"
	ctx := pg.InClass(t.Context(), pg.ClassFacts)
	r, w, branches := newRuntimeCorrectionRig(t)
	type reading struct {
		reasons map[string][]string
		err     error
	}
	afterCommit := make(chan reading, 1)
	followAgain := func(key string) {
		if key == moved {
			var read reading
			read.err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				read.reasons, err = w.flowReadingReasons(ctx, tx, correctionMoment)
				return err
			})
			select {
			case afterCommit <- read:
			default:
			}
		}
		w.requestFollowOf(key)
	}
	r.engine = workflow.New(r.records, workflow.Config{Project: correctionProject, Repositories: w, Steps: config.DesignGateOff.Steps(),
		Clock: func() time.Time { return correctionMoment }, FollowIssue: followAgain}, quietLogger(), workflowtest.Core)
	r.admission = admit.New(r.records, r.engine, 8, correctionProject, quietLogger())
	r.admission.UseClock(func() time.Time { return correctionMoment })
	targets := map[string]*big.Rat{third: big.NewRat(24, 1)}
	r.admission.UseFlowTargets(targets, w.flowReadingReasons)
	w.engine, w.admission = r.engine, r.admission
	if _, err := branches.Named(ctx, ghrepo.MustParse(before)); err != nil {
		t.Fatal(err)
	}
	recordCorrectionRoot(t, r.pool, r.records, moved, "moved by another writer", 1)
	recordCorrectionRoot(t, r.pool, r.records, inC, "one in C", 2)
	correctRecord(t, r.pool, r.records, inC, third, "main", correctionMoment)
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		for _, key := range []string{correctionKey, moved, inC} {
			if _, err := tx.Exec(ctx, `insert into flow_runs(project,issue,began_at,began_by) values ($1,$2,$3,'admission')`,
				correctionProject, key, correctionMoment.Add(-2*time.Hour)); err != nil {
				return err
			}
		}
		return recordtest.WriteIssue(ctx, tx, r.records, record.Issue{Key: waiterC, Tree: waiterC, Project: correctionProject, Title: "waiter in C",
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1,
			Repo: third, GitHubRepo: third, DefaultBranch: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	seedFixtureRank(t, r.pool, correctionProject, nil, []string{waiterC}, nil)
	if _, err := intake.ApplyFact(ctx, r.pool, "flow-test", "before-follow", intake.ProjectResumed{}, r.engine, r.admission); err != nil {
		t.Fatal(err)
	}
	if started := flowCorrectionStart(t, r.pool, waiterC); started != 0 {
		t.Fatalf("before the follow: %s started as run %d, want it held at C's flow limit of one", waiterC, started)
	}
	listing := w.dispatch.(*repositoryDispatch)
	listing.listed = []dispatch.IssueSummary{
		{Key: correctionKey, Title: "root", Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: after},
		{Key: moved, Title: "moved by another writer", Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1, ResolvedRepo: after},
	}
	w.requestFollowOf(correctionKey)
	w.requestFollowOf(moved)
	release := listing.holdListing()
	defer release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.followRecorded(ctx)
	}()
	testwait.Eventually(t, "the follow read the records and waits on its listing", func() bool { return listing.heldListingCount() == 1 })
	correctRecord(t, r.pool, r.records, moved, third, "main", correctionMoment)
	release()
	testwait.Receive(t, "the follow returned", done)

	r.corrected(r.issue(), after, "release/v7.1", after, before)
	var movedRepo string
	if err := r.pool.QueryRow(t.Context(), `select repo from issues where key=$1`, moved).Scan(&movedRepo); err != nil || movedRepo != third {
		t.Fatalf("%s's record after the follow: got %q (%v), want %s, where the other writer moved it", moved, movedRepo, err, third)
	}
	if owed := w.followReasons(); owed == nil {
		t.Fatalf("after the follow nothing is owed, want %s followed again", moved)
	}
	state := &stateRig{pool: r.pool, records: record.NewStore()}
	state.records.PublishState(stateTestRun, nil)
	state.serveState(t, source{runtime: "tmux", admissionCap: 8, startedAt: correctionMoment, now: func() time.Time { return correctionMoment },
		flowReasons: w.flowReadingReasons, flowTargets: targets, stateRun: stateTestRun})
	var starts []servedFlowReadEntry
	for _, entry := range servedFlowEntriesByIssue(t, state)[waiterC] {
		if entry.Kind == "start" {
			starts = append(starts, entry)
		}
	}
	if len(starts) != 1 || starts[0].Repo != third || starts[0].Known || !slices.Equal(starts[0].Reasons, []string{"repository-unread"}) {
		t.Fatalf("%s's start entries at the follow's pass: got %+v, want one on %s, unknown for repository-unread: the follow owes %s a read",
			waiterC, starts, third, moved)
	}
	var read reading
	select {
	case read = <-afterCommit:
	default:
		t.Fatalf("no reading was taken when the follow asked for %s again: the assertions below would prove nothing", moved)
	}
	if read.err != nil {
		t.Fatalf("the reading right after the follow's commit: %v", read.err)
	}
	if got := read.reasons[after]; len(got) != 0 {
		t.Errorf("right after the follow's commit, %s reads %q, want it known: the follow wrote %s onto it", after, got, correctionKey)
	}
	if got := read.reasons[third]; !slices.Equal(got, []string{"repository-unread"}) {
		t.Errorf("right after the follow's commit, %s reads %q, want repository-unread: the follow owes %s a read", third, got, moved)
	}
}
