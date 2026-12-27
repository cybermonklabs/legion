package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// stopFence records each answer of the stop fence, so a replay the fence turned down reads apart
// from one that never reached it: the two leave the same end state.
type stopFence struct {
	record.Store
	mu      sync.Mutex
	answers []stopAnswer
}

type stopAnswer struct {
	seq     int64
	claimed bool
}

func (f *stopFence) ClaimStopSeen(ctx context.Context, tx pgx.Tx, issue, by string, seq int64, at time.Time) (bool, error) {
	claimed, err := f.Store.ClaimStopSeen(ctx, tx, issue, by, seq, at)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, stopAnswer{seq: seq, claimed: claimed})
	return claimed, err
}

func (f *stopFence) asked() []stopAnswer {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.answers)
}

type replayRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	fence  *stopFence
	engine *Engine
	logged *bytes.Buffer
	seq    int64
	facts  int
}

const (
	xprojRoot    = "LEGION-208"
	replayMember = "LEGION-209"
	replaySource = "OTHER-1"
)

// The recipient stands at Dispatch sequence 7 and the source's stops carry 3 to 6, so a fence keyed
// on the recipient's sequence instead of the source's reads apart from the right one.
func newReplayRig(t *testing.T) *replayRig {
	t.Helper()
	pool := migratedPool(t)
	liveRootOf(t, pool, xprojRoot, 0)
	parent := xprojRoot
	seedAt(t, pool, record.Issue{Key: replayMember, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: xprojRoot, Parent: &parent, Project: "LEGION", Title: replayMember, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 7}, phase.Implementing)
	seedWorkingClaim(t, pool, replayMember, xprojRoot)
	r := &replayRig{t: t, pool: pool, fence: &stopFence{Store: record.NewStore()}, logged: &bytes.Buffer{}, seq: 7}
	r.engine = New(r.fence, Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }},
		slog.New(slog.NewTextHandler(r.logged, nil)), testCore)
	return r
}

func (r *replayRig) deliver(bySeq int64) error {
	r.t.Helper()
	r.facts++
	_, err := intake.ApplyFact(context.Background(), testpg.ForProject(r.pool), "dispatch", fmt.Sprintf("stop-%d", r.facts),
		intake.StopReached{Issue: replayMember, By: replaySource, Cause: record.StopBacklog, BySeq: bySeq}, r.engine, admissionStub{})
	return err
}

func (r *replayRig) mustDeliver(bySeq int64) {
	r.t.Helper()
	if err := r.deliver(bySeq); err != nil {
		r.t.Fatalf("deliver the stop of %s by %s at %d: %v", replayMember, replaySource, bySeq, err)
	}
}

// resume is the member's own person todo, the move that clears its stop and makes the issue one a
// stop reaches again, so a replay after it can only be held back by the fence.
func (r *replayRig) resume() {
	r.t.Helper()
	r.seq++
	r.facts++
	applyFacts(r.t, r.pool, r.engine)(fmt.Sprintf("member-todo-%d", r.facts), intake.DispatchIssue{Key: replayMember, Seq: r.seq,
		Type: "issue.updated", Status: "todo", Title: replayMember, Parent: xprojRoot, Rank: "V", PersonActor: "smoke", StatusChanged: true})
	if got := issueRecord(r.t, r.pool, replayMember); got.StoppedBy != "" || got.Phase == phase.Done {
		r.t.Fatalf("%s after its person's todo stands at %s, stopped by %q; want it back in the workflow with no stop",
			replayMember, got.Phase, got.StoppedBy)
	}
}

// applied checks what the stop did: whether the member stands stopped, how many times the stop
// applied, and the fence's row.
func (r *replayRig) applied(when string, stopped bool, applications int, seen int64) {
	r.t.Helper()
	got := issueRecord(r.t, r.pool, replayMember)
	if (got.StoppedBy == replaySource) != stopped || stopped && got.Phase != phase.Done {
		r.t.Fatalf("%s %s stands at %s, stopped by %q; want stopped by %s: %t", replayMember, when, got.Phase, got.StoppedBy, replaySource, stopped)
	}
	line := fmt.Sprintf("msg=\"workflow: a stop reached an issue\" issue=%s by=%s", replayMember, replaySource)
	if n := strings.Count(r.logged.String(), line); n != applications {
		r.t.Fatalf("the stop of %s by %s applied %d times %s, want %d", replayMember, replaySource, n, when, applications)
	}
	var stops map[string]record.StopSeen
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		stops, err = record.NewStore().StopsSeen(r.t.Context(), tx, replayMember)
		return err
	})
	if seen == 0 && len(stops) != 0 || seen != 0 && (len(stops) != 1 || stops[replaySource].BySeq != seen) {
		r.t.Fatalf("the stops seen of %s %s = %+v, want %s at %d", replayMember, when, stops, replaySource, seen)
	}
}

func (r *replayRig) fenceAnswered(want ...stopAnswer) {
	r.t.Helper()
	if got := r.fence.asked(); !slices.Equal(got, want) {
		r.t.Fatalf("the fence answered %+v, want %+v", got, want)
	}
}

func TestAStopFromAnotherProjectAppliesOnceAcrossReplay(t *testing.T) {
	t.Parallel()
	t.Run("the same fact twice", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(3)
		r.mustDeliver(3)
		r.applied("after the same stop twice", true, 1, 3)
		// The stop's own mark turns the second delivery down before it reaches the fence.
		r.fenceAnswered(stopAnswer{seq: 3, claimed: true})
	})
	t.Run("the same fact again after the issue's own todo", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(3)
		r.resume()
		r.mustDeliver(3)
		r.applied("after its resume and the stop's replay", false, 1, 3)
		r.fenceAnswered(stopAnswer{seq: 3, claimed: true}, stopAnswer{seq: 3, claimed: false})
	})
	t.Run("an older sequence after a newer one of the same source", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(5)
		r.resume()
		r.mustDeliver(4)
		r.applied("after the older stop", false, 1, 5)
		r.mustDeliver(6)
		r.applied("after a newer stop of the same source", true, 2, 6)
		r.fenceAnswered(stopAnswer{seq: 5, claimed: true}, stopAnswer{seq: 4, claimed: false}, stopAnswer{seq: 6, claimed: true})
	})
	t.Run("a stop with no source sequence", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		if err := r.deliver(0); err == nil {
			t.Fatalf("the stop of %s with no source sequence was applied without an error, want it refused", replayMember)
		}
		r.applied("after a stop with no source sequence", false, 0, 0)
		r.fenceAnswered()
	})
}
