package raw

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A window whose log holds no read of a pull request's merge state, as every window recorded
// before the daemon's line for it does, still holds a read at the end of each stretch of work
// in which a head could conflict with its base (R2): the reader builds one at the end of each
// stretch past implementing, on the head the pull request stood on there and the commit the
// base branch stood at, and marks it as one it built.
//
// ACME-1 of this window works three such stretches: testing from 10:30, which a failed test
// sent back at 10:40; reviewing from 10:45, which the review sent back at 10:55; and merging,
// which the merge of its pull request closed at 12:00, by when the base branch had taken two
// more commits.
func TestAWindowWithNoLoggedReadGetsOneBuiltAtEachStretchEnd(t *testing.T) {
	t.Parallel()
	w, err := Build(rawFixture("r2-complete"), BuildOptions{})
	if err != nil {
		t.Fatalf("Build(r2-complete): %v", err)
	}
	head := "1111111111111111111111111111111111111111"
	want := []window.MergeStateRead{
		{
			At: mustAt(t, "2001-03-05T10:40:00Z"), Repo: "acme/repo-1", PullRequest: 10, HeadSHA: head,
			Base: "main", BaseSHA: "0000000000000000000000000000000000000001",
			Mergeable: "MERGEABLE", Built: true,
		},
		{
			At: mustAt(t, "2001-03-05T10:55:00Z"), Repo: "acme/repo-1", PullRequest: 10, HeadSHA: head,
			Base: "main", BaseSHA: "0000000000000000000000000000000000000001",
			Mergeable: "MERGEABLE", Built: true,
		},
		{
			At: mustAt(t, "2001-03-05T12:00:00Z"), Repo: "acme/repo-1", PullRequest: 10, HeadSHA: head,
			Base: "main", BaseSHA: "3333333333333333333333333333333333333333",
			Mergeable: "MERGEABLE", Built: true,
		},
	}
	iss := w.Issues["ACME-1"]
	if iss == nil {
		t.Fatal("the window holds no ACME-1")
	}
	if !reflect.DeepEqual(iss.Timeline.MergeStateReads, want) {
		t.Errorf("the reader built\n  %+v\nwant\n  %+v", iss.Timeline.MergeStateReads, want)
	}
	for key, each := range w.Issues {
		if key != "ACME-1" && len(each.Timeline.MergeStateReads) > 0 {
			t.Errorf("the reader built %d reads for %s, which works no stretch of its own",
				len(each.Timeline.MergeStateReads), key)
		}
	}
}

// A window whose log holds a read of a merge state holds the daemon's own reads of every state
// it read, so the reader builds none: the issue that conflicted keeps its one logged read, and
// the issue whose stretches the log shows no read of gets none.
func TestAWindowWhoseLogHoldsAReadGetsNoneBuilt(t *testing.T) {
	t.Parallel()
	w := stretchWindow(t)
	logged := window.MergeStateRead{
		At: mustAt(t, "2001-03-05T11:30:00Z"), Repo: "acme/repo-1", PullRequest: 10,
		HeadSHA: "h1", Base: "main", BaseSHA: "b1", Mergeable: "CONFLICTING", MergeState: "dirty",
	}
	w.Issues["ACME-1"].Timeline.MergeStateReads = []window.MergeStateRead{logged}
	buildStretchReads(&w)
	if got := w.Issues["ACME-1"].Timeline.MergeStateReads; !reflect.DeepEqual(got, []window.MergeStateRead{logged}) {
		t.Errorf("the issue with a logged read holds\n  %+v\nwant its logged read alone", got)
	}
	if got := w.Issues["ACME-2"].Timeline.MergeStateReads; len(got) > 0 {
		t.Errorf("the reader built %d reads for ACME-2 in a window whose log holds a read of its own", len(got))
	}
}

// A stretch that ended in a conflict gets a read of a conflicting merge state, which is the
// outcome the record holds: the run that keeps it answers the conflict the record shows.
func TestAStretchThatEndedInAConflictGetsAConflictingRead(t *testing.T) {
	t.Parallel()
	w := stretchWindow(t)
	buildStretchReads(&w)
	want := []window.MergeStateRead{{
		At: mustAt(t, "2001-03-05T12:00:00Z"), Repo: "acme/repo-1", PullRequest: 20, HeadSHA: "h2",
		Base: "main", BaseSHA: "b2", Mergeable: "CONFLICTING", Built: true,
	}}
	if got := w.Issues["ACME-2"].Timeline.MergeStateReads; !reflect.DeepEqual(got, want) {
		t.Errorf("the reader built\n  %+v\nwant\n  %+v", got, want)
	}
}

// A read the reader builds stands on the base of its own pull request's branch: a pull request
// into main on the last commit main had merged by then, and one into a stack branch on that
// branch's. The stack branch stack-ACME-7 took s1 at 11:30, after main's b2 at eleven, so the read
// at noon of #20, a pull request into main, stands on b2 and not on s1, and that of #10, which
// stands into the stack branch here, on s1.
func TestABuiltReadStandsOnTheBaseOfItsPullRequestsOwnBranch(t *testing.T) {
	t.Parallel()
	w := stretchWindow(t)
	repo := w.Repositories["acme/repo-1"]
	for i := range repo.BaseCommits {
		repo.BaseCommits[i].Branch = "main"
	}
	repo.BaseCommits = append(repo.BaseCommits,
		window.BaseCommit{SHA: "s1", At: mustAt(t, "2001-03-05T11:30:00Z"), Branch: "stack-ACME-7"})
	repo.PullRequests[0].Base = "stack-ACME-7"
	buildStretchReads(&w)
	for _, row := range []struct{ issue, base, sha string }{
		{issue: "ACME-1", base: "stack-ACME-7", sha: "s1"},
		{issue: "ACME-2", base: "main", sha: "b2"},
	} {
		reads := w.Issues[row.issue].Timeline.MergeStateReads
		if len(reads) != 1 || reads[0].Base != row.base || reads[0].BaseSHA != row.sha {
			t.Errorf("the reader built %+v for %s; want one read on %s at %s", reads, row.issue, row.base, row.sha)
		}
	}
}

// stretchWindow is the window of these tests: two issues of one repository, each with a pull
// request of its own, each working one stretch in testing that a move at noon ended — the one
// by a failed test and the other by a conflict. The base branch took b1 at ten and b2 at
// eleven, so each read the reader builds stands on b2.
func stretchWindow(t *testing.T) window.Window {
	t.Helper()
	at := func(clock string) time.Time { return mustAt(t, "2001-03-05T"+clock+":00Z") }
	issue := func(key, cause string) *window.Issue {
		return &window.Issue{
			Key: key, Project: "ACME", Repo: "acme/repo-1",
			Timeline: window.IssueTimeline{
				Segments: []window.WorkSegment{{Phase: "testing", Start: at("11:00"), End: at("12:00")}},
				Moves: []window.PhaseMove{{
					At: at("12:00"), From: "testing", To: "implementing",
					Trigger: string(TriggerBackward), Cause: cause,
				}},
			},
		}
	}
	return window.Window{
		Format: window.Format, Project: "ACME",
		From: at("09:00"), To: at("20:00"),
		Issues: map[string]*window.Issue{
			"ACME-1": issue("ACME-1", CauseTestFailed),
			"ACME-2": issue("ACME-2", CauseConflict),
		},
		Repositories: map[string]*window.Repository{"acme/repo-1": {
			BaseBranch: "main",
			BaseCommits: []window.BaseCommit{
				{SHA: "b1", At: at("10:00")},
				{SHA: "b2", At: at("11:00")},
			},
			PullRequests: []window.PullRequest{
				{Number: 10, Issue: "ACME-1", Base: "main", Created: at("10:30"),
					Heads: []window.PRHead{{SHA: "h1", At: at("10:30")}}},
				{Number: 20, Issue: "ACME-2", Base: "main", Created: at("10:30"),
					Heads: []window.PRHead{{SHA: "h2", At: at("10:30")}}},
			},
		}},
	}
}
