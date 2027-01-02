package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"maps"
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
	replayOther  = "OTHER-2"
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
	r := fencedStopRig(t, pool)
	r.seq = 7
	return r
}

func fencedStopRig(t *testing.T, pool *pgxpool.Pool) *replayRig {
	t.Helper()
	r := &replayRig{t: t, pool: pool, fence: &stopFence{Store: record.NewStore()}, logged: &bytes.Buffer{}}
	r.engine = New(r.fence, Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }},
		slog.New(slog.NewTextHandler(r.logged, nil)), testCore)
	return r
}

func (r *replayRig) deliver(bySeq int64) error {
	r.t.Helper()
	return r.deliverBy(replaySource, bySeq)
}

func (r *replayRig) deliverBy(by string, bySeq int64) error {
	r.t.Helper()
	return r.deliverTo(replayMember, by, bySeq)
}

func (r *replayRig) deliverTo(issue, by string, bySeq int64) error {
	r.t.Helper()
	r.seq++
	return r.deliverAt(issue, by, bySeq, r.seq)
}

func (r *replayRig) deliverAt(issue, by string, bySeq, recipientSeq int64) error {
	r.t.Helper()
	r.facts++
	_, err := intake.ApplyFact(context.Background(), testpg.ForProject(r.pool), "dispatch", fmt.Sprintf("stop-%d", r.facts),
		intake.StopReached{Issue: issue, By: by, Cause: record.StopBacklog, BySeq: bySeq, Seq: recipientSeq},
		r.engine, admissionStub{}, custodyStopNotice{r.engine.store})
	return err
}

func (r *replayRig) mustDeliver(bySeq int64) {
	r.t.Helper()
	r.mustDeliverBy(replaySource, bySeq)
}

func (r *replayRig) mustDeliverBy(by string, bySeq int64) {
	r.t.Helper()
	if err := r.deliverBy(by, bySeq); err != nil {
		r.t.Fatalf("deliver the stop of %s by %s at %d: %v", replayMember, by, bySeq, err)
	}
}

// resume is the member's own person todo, the move that clears its stop and makes the issue one a
// stop reaches again, so a replay after it can only be held back by the fence.
func (r *replayRig) resume() {
	r.t.Helper()
	r.facts++
	applyFacts(r.t, r.pool, r.engine)(fmt.Sprintf("member-todo-%d", r.facts), r.todo())
	if got := issueRecord(r.t, r.pool, replayMember); got.StoppedBy != "" || got.Phase == phase.Done {
		r.t.Fatalf("%s after its person's todo stands at %s, stopped by %q; want it back in the workflow with no stop",
			replayMember, got.Phase, got.StoppedBy)
	}
}

func (r *replayRig) todo() intake.DispatchIssue {
	r.seq++
	return intake.DispatchIssue{Key: replayMember, Seq: r.seq, Type: "issue.updated", Status: "todo", Title: replayMember,
		Parent: xprojRoot, Rank: "V", PersonActor: "smoke", StatusChanged: true}
}

// applied checks what the stop did: whether the member stands stopped, how many times the stop
// applied, and the fence's row.
func (r *replayRig) applied(when string, stopped bool, applications int, seen int64) {
	r.t.Helper()
	by, rows := "", map[string]int64{}
	if stopped {
		by = replaySource
	}
	if seen != 0 {
		rows[replaySource] = seen
	}
	r.stands(when, by, map[string]int{replaySource: applications}, rows)
}

func (r *replayRig) stands(when, stoppedBy string, applications map[string]int, seen map[string]int64) {
	r.t.Helper()
	got := issueRecord(r.t, r.pool, replayMember)
	if got.StoppedBy != stoppedBy || stoppedBy != "" && got.Phase != phase.Done {
		r.t.Fatalf("%s %s stands at %s, stopped by %q; want stopped by %q", replayMember, when, got.Phase, got.StoppedBy, stoppedBy)
	}
	for by, want := range applications {
		line := fmt.Sprintf("msg=\"workflow: a stop reached an issue\" issue=%s by=%s", replayMember, by)
		if n := strings.Count(r.logged.String(), line); n != want {
			r.t.Fatalf("the stop of %s by %s applied %d times %s, want %d", replayMember, by, n, when, want)
		}
	}
	var stops map[string]record.StopSeen
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		stops, err = record.NewStore().StopsSeen(r.t.Context(), tx, replayMember)
		return err
	})
	rows := make(map[string]int64, len(stops))
	for by, stop := range stops {
		rows[by] = stop.BySeq
	}
	if !maps.Equal(rows, seen) {
		r.t.Fatalf("the stops seen of %s %s = %v, want %v", replayMember, when, rows, seen)
	}
}

func (r *replayRig) fenceAnswered(want ...stopAnswer) {
	r.t.Helper()
	if got := r.fence.asked(); !slices.Equal(got, want) {
		r.t.Fatalf("the fence answered %+v, want %+v", got, want)
	}
}

// resumedMeanwhile stores the member's todo between the first check of a stop and the workflow's own, as
// a start does that commits while the stop waits for it.
type resumedMeanwhile struct{ *replayRig }

func (r resumedMeanwhile) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	todo := r.todo()
	if _, err := (custodyResume{r.engine.store}).Apply(ctx, tx, todo); err != nil {
		return intake.Result{}, err
	}
	return r.engine.Apply(ctx, tx, todo)
}

func TestAStopFromAnotherProjectAppliesOnceAcrossReplay(t *testing.T) {
	t.Parallel()
	t.Run("the same fact twice", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(3)
		r.mustDeliver(3)
		r.applied("after the same stop twice", true, 1, 3)
		r.fenceAnswered(stopAnswer{seq: 3, claimed: true}, stopAnswer{seq: 3, claimed: false})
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
	t.Run("a later stop of the same source while it is held, then its own todo, then that stop again", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(3)
		r.mustDeliver(5)
		r.resume()
		r.mustDeliver(5)
		r.applied("after its resume and the replay of the stop it took while held", false, 1, 5)
		r.mustDeliver(6)
		r.applied("after a stop of the same source made after its resume", true, 2, 6)
		r.fenceAnswered(stopAnswer{seq: 3, claimed: true}, stopAnswer{seq: 5, claimed: true}, stopAnswer{seq: 5, claimed: false},
			stopAnswer{seq: 6, claimed: true})
	})
	t.Run("two sources' stops while it is held are each remembered on their own", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliverBy(replaySource, 5)
		r.mustDeliverBy(replayOther, 3)
		r.resume()
		r.mustDeliverBy(replayOther, 3)
		r.mustDeliverBy(replaySource, 5)
		r.stands("after its resume and the replay of both sources' stops", "", map[string]int{replaySource: 1, replayOther: 0},
			map[string]int64{replaySource: 5, replayOther: 3})
		r.mustDeliverBy(replayOther, 4)
		r.stands("after a stop of the second source made after its resume, older than the first source's", replayOther,
			map[string]int{replaySource: 1, replayOther: 1}, map[string]int64{replaySource: 5, replayOther: 4})
	})
	t.Run("a held recipient Dispatch now shows done takes no receipt of a later stop", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(3)
		r.applied("after the first stop", true, 1, 3)
		mirrorChild(t, r.pool, replayMember, xprojRoot, record.DoneStatus, r.seq+1)
		var rows []record.DispatchIssueRow
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			var err error
			rows, err = record.NewStore().DispatchIssuesOf(t.Context(), tx, []string{replayMember})
			return err
		})
		if got := issueRecord(t, r.pool, replayMember); got.StoppedBy != replaySource || len(rows) != 1 || rows[0].Status != record.DoneStatus ||
			rows[0].Seq <= got.LastDispatchSeq {
			t.Fatalf("premise: %s stopped by %q at %d, mirror rows %+v; want the mark of %s kept and a newer mirror row at done",
				replayMember, got.StoppedBy, got.LastDispatchSeq, rows, replaySource)
		}
		r.mustDeliverBy(replayOther, 4)
		r.stands("after another source's stop of the recipient Dispatch now shows done", replaySource,
			map[string]int{replaySource: 1, replayOther: 0}, map[string]int64{replaySource: 3})
	})
	t.Run("a stop older than the issue's own todo, which is stored while the stop waits", func(t *testing.T) {
		t.Parallel()
		r := newReplayRig(t)
		r.mustDeliver(3)
		r.seq++
		if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(r.pool), "dispatch", "stop-that-waits",
			intake.StopReached{Issue: replayMember, By: replayOther, Cause: record.StopBacklog, BySeq: 4, Seq: r.seq},
			resumedMeanwhile{r}, r.engine); err != nil {
			t.Fatalf("deliver the stop that waits: %v", err)
		}
		r.stands("after the stop that waited for its todo", "", map[string]int{replaySource: 1, replayOther: 0}, map[string]int64{replaySource: 3})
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

const (
	beneathRecipient = "LEGION-300"
	beneathClosed    = "LEGION-301"
	beneathRoot      = "LEGION-302"
)

func newBeneathRig(t *testing.T, recorded bool) *replayRig {
	t.Helper()
	pool := migratedPool(t)
	if recorded {
		liveRootOf(t, pool, beneathRecipient, 0)
		seedWorkingClaim(t, pool, beneathRecipient, beneathRecipient)
	}
	for _, seeded := range []struct {
		key, parent string
		at          phase.Phase
		status      string
	}{
		{beneathClosed, beneathRecipient, phase.Done, record.DoneStatus},
		{beneathRoot, beneathClosed, phase.Implementing, "in_progress"},
	} {
		parent := seeded.parent
		seedAt(t, pool, record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: seeded.key, Parent: &parent, Project: "LEGION", Title: seeded.key, Phase: seeded.at, Generation: 1,
			Status: seeded.status, DispatchStatus: seeded.status, Rank: "W", LastDispatchSeq: 1}, seeded.at)
	}
	seedSlot(t, pool, record.Slot{Issue: beneathRoot, Index: 1})
	seedWorkingClaim(t, pool, beneathRoot, beneathRoot)
	return fencedStopRig(t, pool)
}

func (r *replayRig) mustDeliverTo(issue, by string, bySeq int64) {
	r.t.Helper()
	if err := r.deliverTo(issue, by, bySeq); err != nil {
		r.t.Fatalf("deliver the stop of %s by %s at %d: %v", issue, by, bySeq, err)
	}
}

func (r *replayRig) resumeRoot(key, parent string) {
	r.t.Helper()
	recorded := issueRecord(r.t, r.pool, key)
	r.facts++
	r.seq = max(r.seq, recorded.LastDispatchSeq) + 1
	applyFacts(r.t, r.pool, r.engine)(fmt.Sprintf("root-todo-%d", r.facts), intake.DispatchIssue{Key: key, Seq: r.seq,
		Type: "issue.updated", Status: "todo", Title: recorded.Title, Parent: parent, Rank: recorded.Rank, PersonActor: "smoke", StatusChanged: true})
	if got := issueRecord(r.t, r.pool, key); got.StoppedBy != "" {
		r.t.Fatalf("%s after its person's todo is stopped by %q, want no stop", key, got.StoppedBy)
	}
}

func (r *replayRig) releases(key string) int {
	r.t.Helper()
	n := 0
	for _, row := range superviseRowsOf(r.t, r.pool, key, "end_session") {
		if row.Release {
			n++
		}
	}
	return n
}

func (r *replayRig) holds(when, key, by string, before int, released bool) int {
	r.t.Helper()
	got, n := issueRecord(r.t, r.pool, key), r.releases(key)
	if got.StoppedBy != by || (n > before) != released || by != "" && got.Phase == phase.Implementing {
		r.t.Fatalf("%s %s stands at %s stopped by %q with %d ends that release its process, %d before; want stopped by %q, out of its run if stopped, released again: %t",
			key, when, got.Phase, got.StoppedBy, n, before, by, released)
	}
	return n
}

// noNewEnds checks that no session end of any kind was written for key since before. The executor
// acts on an end_session row by its claim token alone, past the claim's last start, so a late stop
// that writes one ends the resumed run's sessions even where it marks nothing.
func (r *replayRig) noNewEnds(when, key string, before int) {
	r.t.Helper()
	if n := r.ends(key); n != before {
		r.t.Fatalf("%s %s has %d session ends, %d before; want no new one", key, when, n, before)
	}
}

func (r *replayRig) ends(key string) int {
	r.t.Helper()
	return len(superviseRowsOf(r.t, r.pool, key, "end_session"))
}

// Dispatch sends its own notice of a stop to every open descendant of the stopped issue (TREE option
// B), so a received stop walks beneath no recipient it does not leave: one this project does not
// record, or one another stop holds. A walk there would stop, on a replay, work opened beneath since
// the stop. Each open issue beneath is stopped by its own notice, once.
func TestAStopFromAnotherProjectWalksBeneathNoRecipientItDoesNotLeave(t *testing.T) {
	t.Parallel()
	t.Run("a recipient this project does not record", func(t *testing.T) {
		t.Parallel()
		r := newBeneathRig(t, false)
		r.mustDeliverTo(beneathRecipient, replaySource, 3)
		r.holds("after the stop of the unrecorded issue above it", beneathRoot, "", 0, false)
		r.holds("after the stop of the unrecorded issue above it", beneathClosed, "", 0, false)
		r.fenceAnswered()

		r.mustDeliverTo(beneathRoot, replaySource, 3)
		released := r.holds("after its own notice of the same stop", beneathRoot, replaySource, 0, true)
		r.resumeRoot(beneathRoot, beneathClosed)
		ends := r.ends(beneathRoot)
		r.mustDeliverTo(beneathRecipient, replaySource, 3)
		r.mustDeliverTo(beneathRoot, replaySource, 3)
		r.holds("after its own todo and the replay of both notices", beneathRoot, "", released, false)
		r.noNewEnds("after its own todo and the replay of both notices", beneathRoot, ends)
	})
	t.Run("a recipient another stop holds", func(t *testing.T) {
		t.Parallel()
		r := newBeneathRig(t, true)
		r.mustDeliverTo(beneathRecipient, replaySource, 3)
		recipient := r.holds("after the first stop", beneathRecipient, replaySource, 0, true)
		r.holds("after the first stop of the issue above it", beneathRoot, "", 0, false)
		r.mustDeliverTo(beneathRoot, replaySource, 3)
		root := r.holds("after its own notice of the first stop", beneathRoot, replaySource, 0, true)
		r.resumeRoot(beneathRoot, beneathClosed)

		ends := r.ends(beneathRoot)
		r.mustDeliverTo(beneathRecipient, replayOther, 4)
		r.holds("after a second project's stop of the held recipient", beneathRoot, "", root, false)
		r.noNewEnds("after a second project's stop of the held recipient", beneathRoot, ends)
		r.holds("after a second project's stop of the held recipient", beneathRecipient, replaySource, recipient, false)
		r.holds("after a second project's stop of the held recipient", beneathClosed, "", 0, false)

		r.mustDeliverTo(beneathRoot, replayOther, 4)
		root = r.holds("after its own notice of the second stop", beneathRoot, replayOther, root, true)
		r.resumeRoot(beneathRoot, beneathClosed)
		r.mustDeliverTo(beneathRecipient, replayOther, 4)
		r.mustDeliverTo(beneathRoot, replayOther, 4)
		r.holds("after its own todo and the second stop's replay", beneathRoot, "", root, false)
	})
	t.Run("recipient becomes recorded before replay", func(t *testing.T) {
		t.Parallel()
		r := newBeneathRig(t, false)
		r.mustDeliverTo(beneathRecipient, replaySource, 3)
		r.mustDeliverTo(beneathRoot, replaySource, 3)
		released := r.holds("after its own notice of the stop", beneathRoot, replaySource, 0, true)
		r.resumeRoot(beneathRoot, beneathClosed)
		liveRootOf(t, r.pool, beneathRecipient, 0)
		ends := r.ends(beneathRoot)
		r.mustDeliverTo(beneathRecipient, replaySource, 3)
		r.holds("after its own todo, the record of the issue the stop names, and the stop's replay", beneathRoot, "", released, false)
		r.noNewEnds("after its own todo, the record of the issue the stop names, and the stop's replay", beneathRoot, ends)
	})
	t.Run("a stop with no source sequence that names an unrecorded issue", func(t *testing.T) {
		t.Parallel()
		r := newBeneathRig(t, false)
		if err := r.deliverTo(beneathRecipient, replaySource, 0); err != nil {
			t.Fatalf("the stop of %s with no source sequence = %v, want it taken as a stop of nothing here", beneathRecipient, err)
		}
		r.holds("after a stop with no source sequence", beneathRoot, "", 0, false)
		r.fenceAnswered()
	})
}

const (
	unrecordedTop    = "LEGION-310"
	unrecordedMiddle = "LEGION-311"
	behindUnrecorded = "LEGION-312"
)

// Dispatch sends its own notice of a stop to every open descendant of the stopped issue, in every
// project. A recorded root whose parent this project does not record is out of reach of a walk from
// an issue above that parent, so its own notice is what stops it, and the receive path reads
// nothing from Dispatch to find it.
func TestARootBeneathAnUnrecordedParentIsStoppedByItsOwnNoticeOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	middle := unrecordedMiddle
	seedAt(t, pool, record.Issue{Key: behindUnrecorded, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: behindUnrecorded, Parent: &middle, Project: "LEGION", Title: behindUnrecorded, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: behindUnrecorded, Index: 0})
	seedWorkingClaim(t, pool, behindUnrecorded, behindUnrecorded)
	r := fencedStopRig(t, pool)

	r.mustDeliverTo(unrecordedTop, replaySource, 3)
	r.holds("after the stop of the unrecorded issue two levels above it", behindUnrecorded, "", 0, false)
	r.noNewEnds("after the stop of the unrecorded issue two levels above it", behindUnrecorded, 0)
	r.fenceAnswered()

	r.mustDeliverTo(behindUnrecorded, replaySource, 3)
	released := r.holds("after its own notice of the same stop", behindUnrecorded, replaySource, 0, true)
	r.fenceAnswered(stopAnswer{seq: 3, claimed: true})

	r.resumeRoot(behindUnrecorded, unrecordedMiddle)
	ends := r.ends(behindUnrecorded)
	r.mustDeliverTo(unrecordedTop, replaySource, 3)
	r.mustDeliverTo(behindUnrecorded, replaySource, 3)
	r.holds("after its own todo and a replay of each notice", behindUnrecorded, "", released, false)
	r.noNewEnds("after its own todo and a replay of each notice", behindUnrecorded, ends)
	r.fenceAnswered(stopAnswer{seq: 3, claimed: true}, stopAnswer{seq: 3, claimed: false})
}
