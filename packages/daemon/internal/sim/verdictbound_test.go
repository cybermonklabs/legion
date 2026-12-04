package sim_test

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The collector merges with the base commits only the heads that a recorded read of a merge
// state names, those to the tip of the base branch; of every other head it writes the reading
// and no verdict at all, bounded at the commit GitHub had merged by the push that replaced it.
// This is the proof that the bound loses nothing a run reads: a run reads a head's verdicts
// only to decide a read of the merge state, and it decides each read on the head of the read
// itself (R2), so the verdicts of a head no read names are ones no rule, seed or slowdown can
// reach.
//
// The same window is built twice — once with each head's whole chain of verdicts, as a
// collector of no bound writes it, and once with the chain of each replaced head that no read
// names cut at that bound — and run under every admission rule the simulator registers,
// several seeds and a slowdown that moves every moment of the work. Each run of the two answers
// each conflict question the same way, from the same source: a verdict the bound cut away would
// show here as a decision the run of the cut window drew from its model, or decided against
// another base, instead.
func TestCuttingAReplacedHeadsVerdictsAtTheBoundChangesNoConflictDecision(t *testing.T) {
	t.Parallel()
	whole := boundedWindow(t)
	cut := boundedWindow(t)
	dropped := cutAtTheBound(cut)
	if dropped == 0 {
		t.Fatal("the bound cuts no verdict of this window, so the runs below prove nothing of it")
	}
	for _, admission := range simRules[sim.Admission] {
		for _, seed := range []uint64{1, 2, 3} {
			for _, slowdown := range []float64{1, 1.6} {
				name := fmt.Sprintf("%s/seed=%d/slowdown=%v", admission, seed, slowdown)
				t.Run(name, func(t *testing.T) {
					opts := sim.Options{Admission: admission, Merge: "recorded", Priority: "rank",
						Seed: seed, Slowdown: slowdown}
					full, err := sim.Run(whole, opts)
					if err != nil {
						t.Fatalf("the run of the window of whole verdicts: %v", err)
					}
					bounded, err := sim.Run(cut, opts)
					if err != nil {
						t.Fatalf("the run of the window of cut verdicts: %v", err)
					}
					if full.Conflicts.Counts[sim.FromGitBase] == 0 {
						t.Fatalf("no decision of the run reads the window's verdicts, so it proves nothing of them:\n%s",
							showBoundDecisions(full.Conflicts))
					}
					if !reflect.DeepEqual(full.Conflicts, bounded.Conflicts) {
						t.Errorf("the run of the window whose %d verdicts past the bound were cut answers\n%s\nand the "+
							"run of the whole window answers\n%s", dropped,
							showBoundDecisions(bounded.Conflicts), showBoundDecisions(full.Conflicts))
					}
				})
			}
		}
	}
}

// boundedWindow is the window of this test: a day of one slot, with an issue ahead of the one
// that works a pull request, so that a rule which hands the slot over at another moment moves
// that work and the reads of its merge state with it. The pull request's repository takes six
// first-parent commits on its base branch and the pull request takes three heads over the day,
// with the daemon's recorded reads of its merge state at five moments of its work. Every commit
// of the chain but the third changes the path the heads change, so a head meets four of them,
// and each head's verdicts run the whole chain.
func boundedWindow(t *testing.T) window.Window {
	t.Helper()
	w := window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         boundMoment(t, "10:00"),
		To:           boundMoment(t, "16:00"),
		Caps:         []window.CapAt{{At: boundMoment(t, "00:00"), Cap: 1}},
		TickInterval: window.Duration(time.Hour),
		Paths:        []string{"a.go", "b.go"},
		PathSets:     [][]int{{0}, {1}},
		Issues:       map[string]*window.Issue{},
	}
	ahead := boundIssue(t, "ACME-1", "a0", "", boundWork(t, phase.Implementing, "10:00", "11:00"))
	working := boundIssue(t, "ACME-2", "a1", "acme/repo-1",
		boundWork(t, phase.Implementing, "10:00", "11:00"),
		boundWork(t, phase.Testing, "11:00", "12:00"),
		boundWork(t, phase.Implementing, "12:00", "13:00"),
		boundWork(t, phase.Testing, "13:00", "14:00"),
		boundWork(t, phase.Merging, "14:00", "15:00"))
	working.Timeline.Moves = []window.PhaseMove{
		{At: boundMoment(t, "11:00"), From: "implementing", To: "testing", Trigger: "implementation_ready"},
		{At: boundMoment(t, "12:00"), From: "testing", To: "implementing", Trigger: "conflict", Cause: "conflict"},
		{At: boundMoment(t, "13:00"), From: "implementing", To: "testing", Trigger: "implementation_ready"},
		{At: boundMoment(t, "14:00"), From: "testing", To: "merging", Trigger: "tests_passed"},
		{At: boundMoment(t, "15:00"), From: "merging", To: "done", Trigger: "pull_request_merged"},
	}
	// The record's own answers, each against a head and a base of its own moment: a run whose
	// work stands elsewhere asks git's verdicts instead.
	for _, read := range []struct {
		at, head, base string
		conflict       bool
	}{
		{at: "10:45", head: "h0000001", base: "b0000002"},
		{at: "11:15", head: "h0000001", base: "b0000002"},
		{at: "11:45", head: "h0000001", base: "b0000003", conflict: true},
		{at: "12:15", head: "h0000002", base: "b0000003"},
		{at: "12:45", head: "h0000002", base: "b0000004"},
		{at: "13:15", head: "h0000002", base: "b0000004"},
		{at: "13:45", head: "h0000002", base: "b0000005", conflict: true},
		{at: "14:15", head: "h0000003", base: "b0000005"},
		{at: "14:45", head: "h0000003", base: "b0000006"},
	} {
		state, mergeable := "clean", "MERGEABLE"
		if read.conflict {
			state, mergeable = "dirty", "CONFLICTING"
		}
		working.Timeline.MergeStateReads = append(working.Timeline.MergeStateReads, window.MergeStateRead{
			At: boundMoment(t, read.at), ReadAt: boundMoment(t, read.at), Repo: "acme/repo-1", PullRequest: 20,
			HeadSHA: read.head, Base: "main", BaseSHA: read.base, Mergeable: mergeable, MergeState: state,
		})
	}
	for _, iss := range []*window.Issue{ahead, working} {
		w.Issues[iss.Key] = iss
	}

	// The base branch's chain, oldest first, at the moment GitHub merged each commit. The third
	// commit changes the other path, so no head meets it.
	var commits []window.BaseCommit
	for _, commit := range []struct {
		sha, at string
		paths   int
	}{
		{sha: "b0000001", at: "09:00", paths: 0},
		{sha: "b0000002", at: "10:30", paths: 0},
		{sha: "b0000003", at: "11:30", paths: 1},
		{sha: "b0000004", at: "12:30", paths: 0},
		{sha: "b0000005", at: "13:30", paths: 0},
		{sha: "b0000006", at: "14:30", paths: 0},
	} {
		commits = append(commits, window.BaseCommit{SHA: commit.sha, At: boundMoment(t, commit.at),
			Committed: boundMoment(t, commit.at).Add(-5 * time.Minute), PathSet: commit.paths})
	}
	// Each head's verdicts, as a collector of no bound writes them: one for each commit of the
	// chain after its merge base that changes a path of its own, oldest first. The head of
	// 11:50 stood between two reads of the merge state, so no read of the window names it.
	var heads []window.PRHead
	for _, head := range []struct {
		sha, at string
	}{
		{sha: "h0000001", at: "10:00"},
		{sha: "h0000004", at: "11:50"},
		{sha: "h0000002", at: "12:00"},
		{sha: "h0000003", at: "14:00"},
	} {
		read := window.PRHead{SHA: head.sha, At: boundMoment(t, head.at), From: "commit",
			Tip: "b0000006", MergeBase: "b0000001", PathSet: 0}
		for _, base := range []int{1, 3, 4, 5} {
			read.Verdicts = append(read.Verdicts, window.HeadVerdict{Base: base, Conflict: base%2 == 1, PathCount: base % 2})
		}
		heads = append(heads, read)
	}
	w.Repositories = map[string]*window.Repository{"acme/repo-1": {
		BaseBranch:  "main",
		BaseCommits: commits,
		PullRequests: []window.PullRequest{{
			Number: 20, Issue: "ACME-2", State: "open", Base: "main",
			Created: boundMoment(t, "10:00"), Heads: heads,
		}},
	}}
	return w
}

// cutAtTheBound cuts at the collector's bound the verdicts of each replaced head that no read
// of a merge state names: the head's verdicts of the base commits up to the last place of the
// repository's chain GitHub had merged by the moment of the head that replaces it, and none
// after that place. The verdicts of a head a read names run the whole chain, since a run
// decides that read on the head of the read itself, however far its work moved. It answers how
// many verdicts it cut away.
func cutAtTheBound(w window.Window) int {
	named := map[string]bool{}
	for _, iss := range w.Issues {
		for _, read := range iss.Timeline.MergeStateReads {
			named[cmp.Or(read.HeadSHA, read.RecordedHead)] = true
		}
	}
	dropped := 0
	for _, repo := range w.Repositories {
		for at := range repo.PullRequests {
			pull := &repo.PullRequests[at]
			for i := range pull.Heads {
				head := &pull.Heads[i]
				next := boundOfHead(pull.Heads, i)
				if next.IsZero() || named[head.SHA] {
					continue
				}
				last := -1
				for place, commit := range repo.BaseCommits {
					if !commit.At.IsZero() && !commit.At.After(next) {
						last = place
					}
				}
				kept := slices.DeleteFunc(slices.Clone(head.Verdicts),
					func(verdict window.HeadVerdict) bool { return verdict.Base > last })
				dropped += len(head.Verdicts) - len(kept)
				head.Verdicts = kept
			}
		}
	}
	return dropped
}

// boundOfHead is the moment the head at place i of a pull request's heads was replaced: the
// moment of the first head after it that stands later, and the zero moment for a head that
// stands to the end, which the run reads to the tip of the base branch.
func boundOfHead(heads []window.PRHead, i int) time.Time {
	for _, next := range heads[i+1:] {
		if next.At.After(heads[i].At) {
			return next.At
		}
	}
	return time.Time{}
}

// boundIssue is one issue of this window: it reaches todo at ten with the project's label and
// the rank given, and the record shows it working the segments given, holding a slot over them.
func boundIssue(t *testing.T, key, rank, repo string, segments ...window.WorkSegment) *window.Issue {
	t.Helper()
	iss := &window.Issue{
		Key:     key,
		Project: "ACME",
		Repo:    repo,
		Status:  []window.StatusAt{{At: boundMoment(t, "10:00"), Status: "todo"}},
		Labels:  []window.LabelsAt{{At: boundMoment(t, "10:00"), Labels: []string{"legion"}}},
		Rank:    []window.RankAt{{At: boundMoment(t, "10:00"), Rank: rank}},
	}
	iss.Timeline.Segments = segments
	last := segments[len(segments)-1].End
	iss.Timeline.Slots = []window.SlotSpan{{Start: segments[0].Start, End: last}}
	iss.Timeline.Pods = []window.PodSpan{{Start: segments[0].Start, End: last}}
	iss.Timeline.Leaves = []window.Leave{{At: last, Status: "done"}}
	for _, segment := range segments {
		iss.Timeline.Turns = append(iss.Timeline.Turns, window.Turn{
			Role: segment.Role, Start: segment.Start, End: segment.End, EndedBy: "ended"})
	}
	return iss
}

// boundWork is one recorded work segment of a phase, from one moment of the day to another.
func boundWork(t *testing.T, name phase.Phase, from, to string) window.WorkSegment {
	t.Helper()
	return window.WorkSegment{Phase: string(name), Role: string(phase.RoleFor(name)), Start: boundMoment(t, from),
		End: boundMoment(t, to), EndedBy: "move"}
}

// boundMoment is a moment of this window's day, written as a clock.
func boundMoment(t *testing.T, clock string) time.Time {
	t.Helper()
	moment, err := time.Parse(time.RFC3339, "2001-03-05T"+clock+":00Z")
	if err != nil {
		t.Fatalf("the window's day has no moment %q: %v", clock, err)
	}
	return moment
}

// showBoundDecisions is a run's conflict decisions, one to a line, as a failure shows them.
func showBoundDecisions(report sim.ConflictReport) string {
	lines := make([]string, 0, len(report.Decisions))
	for _, decision := range report.Decisions {
		lines = append(lines, fmt.Sprintf("  %s #%d head %s base %s: conflict %v, from %s %s",
			sim.Moment(decision.At), decision.PullRequest, decision.Head, decision.Base,
			decision.Conflict, decision.Source, decision.Reason))
	}
	return strings.Join(lines, "\n")
}
