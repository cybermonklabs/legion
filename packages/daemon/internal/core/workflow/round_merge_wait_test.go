package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// RoundWaitsOnMergeState and ReadPullRequestMergeState are the core's two answers over one rule of a
// review round that GitHub's answer about merging a pull request's head can end: the state serves a
// mergeWait where the round waits (projection's mergeWaitView), and the core asks a read wherever
// the round stands on an approval that answer can end (approvalReads), the rounds that wait
// and also those whose recorded state would end them, which no event has moved yet: a CI settlement
// that concludes the head's last check under a recorded `blocked` moves no round, and GitHub's next
// answer is the fact that ends it (deep review of c9979fe5). Every way they answer is here, since a
// judge that drifts from the round the core moves is a round that waits on an answer nobody asks
// for, or a state that says the daemon reads where it does not.
//
// The fixture is task a at its review step, whose reviewer approved h2, the head its own pull
// request o/r#7 stands at, with an answer that ends a round: blocked and MERGEABLE, the head's own
// checks concluded, none running, no review requested, all of it written by the read that
// recorded the state. Each row that waits changes one thing of it, so no row can pass on a part the
// fixture leaves out; each row that is false for a reason of the round, not of the answer, is built
// on a `behind` head, which would wait, so the reason it names is the one that holds.
//
// The carried row is deep review finding 2 of #11469: a forward merge keeps the approval of the
// task's own pull request (Approval names the head the reviewer approved, the pull request stands
// at a later head), and the round waits on GitHub's answer about the new head, as approvalStands
// reads it when the round moves.
func TestARoundWaitsOnTheMergeStateWhereAnApprovalOfItsPullRequestStands(t *testing.T) {
	t.Parallel()
	answered := func(change func(*PullRequest)) PullRequest {
		return pull(func(pr *PullRequest) {
			pr.MergeState, pr.Mergeability = MergeStateBlocked, MergeabilityMergeable
			pr.ReviewRequestsRead, pr.HeadChecks, pr.Checks = true, HeadChecksConcluded, "unit success"
			pr.StateReadAt, pr.EvidenceReadAt = 100, 100
			if change != nil {
				change(pr)
			}
		})
	}
	behind := func(change func(*PullRequest)) PullRequest {
		return answered(func(pr *PullRequest) {
			pr.MergeState = "behind"
			if change != nil {
				change(pr)
			}
		})
	}
	merged := func(pr *PullRequest) { pr.State = PullRequestMerged }
	closed := func(pr *PullRequest) { pr.State = PullRequestClosed }
	// A linked pull request of the round, o/x#9, open and approved at its own head by its own
	// decision; the task's own pull request beside it is approved too and GitHub reports it clean,
	// so only the linked one can make the round wait.
	linked := func(change func(*PullRequest)) State {
		s := reviewing(approved("h2"), answered(func(pr *PullRequest) { pr.MergeState = MergeStateClean }))
		other := behind(func(pr *PullRequest) {
			pr.Repo, pr.Number, pr.Head, pr.Decision = "o/x", 9, "x2", approved("x2")
			if change != nil {
				change(pr)
			}
		})
		s.Linked = []PullRequest{other}
		return s
	}
	own := PullRequestKey{Repo: "o/r", Number: 7}
	for _, tc := range []struct {
		name string
		s    State
		task string
		pr   PullRequestKey
		want bool
		// ends is a round whose approval stands on a state the record holds that ends it: it waits on
		// nothing, and its read is owed all the same.
		ends bool
	}{
		{name: "a task the state does not hold", s: reviewing(approved("h2"), behind(nil)), task: "b", pr: own},
		{name: "a task at its implementer's step", s: with(reviewing(approved("h2"), behind(nil)), func(s *State) { s.Tasks[0].At = 2 }), pr: own},
		{name: "a task held from its review step", s: with(reviewing(approved("h2"), behind(nil)), func(s *State) { s.Tasks[0].State = TaskHeld }), pr: own},
		{name: "a task with no pull request recorded", s: reviewing(approved("h2"), PullRequest{}), pr: own},
		{name: "a pull request the round does not hold", s: reviewing(approved("h2"), behind(nil)), pr: PullRequestKey{Repo: "o/r", Number: 8}},
		{name: "a round no review has decided", s: reviewing(ReviewDecision{}, behind(nil)), pr: own},
		{name: "a round a request for changes decided", s: reviewing(ReviewDecision{State: DecisionChangesRequested, Head: "h2"}, behind(nil)), pr: own},
		{name: "an approval of a head the branch has left", s: reviewing(approved("h1"), behind(nil)), pr: own},
		{name: "an approval of a head the branch has left, another head's approval carried", s: reviewing(approved("h1"),
			behind(func(pr *PullRequest) { pr.Approval = Approval{Yes: true, Head: "h0"} })), pr: own},
		{name: "an approval a forward merge carried to the head", s: reviewing(approved("h1"),
			behind(func(pr *PullRequest) { pr.Approval = Approval{Yes: true, Head: "h1"} })), pr: own, want: true},
		{name: "an approval a forward merge carried, on a head GitHub reports clean", s: reviewing(approved("h1"),
			answered(func(pr *PullRequest) { pr.Approval, pr.MergeState = Approval{Yes: true, Head: "h1"}, MergeStateClean })), pr: own, ends: true},
		{name: "an approval a reset took back", s: reviewing(approved("h1"),
			behind(func(pr *PullRequest) { pr.Approval = Approval{Head: "h1"} })), pr: own},
		// The push event reached the daemon before the synchronize that moves the head, so the
		// approval is of code on its way out (codeOnItsWay).
		{name: "an approval of a head a push is on its way from", s: reviewing(approved("h2"),
			behind(func(pr *PullRequest) { pr.Pushes = []Push{{Before: "h2", SHA: "h3"}} })), pr: own},
		{name: "an approval of a head GitHub reports clean", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.MergeState = MergeStateClean })), pr: own, ends: true},
		{name: "an approval of a head GitHub reports unstable", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.MergeState = MergeStateUnstable })), pr: own, ends: true},
		{name: "an approval of a head GitHub reports has_hooks", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.MergeState = MergeStateHasHooks })), pr: own, ends: true},
		{name: "an approval of the head of a merged pull request", s: reviewing(approved("h2"), behind(merged)), pr: own},
		{name: "an approval of the head of a closed pull request", s: reviewing(approved("h2"), behind(closed)), pr: own},
		// GitHub answered `dirty` twice, a minute apart: the record holds the head conflicting.
		{name: "an approval of a head held in a confirmed conflict", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.MergeState, pr.ConflictingHead = "dirty", "h2" })), pr: own},
		{name: "an approval of a dirty head whose first conflicting read waits for its second", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.MergeState, pr.ConflictRead = "dirty", "h2" })), pr: own, want: true},
		// What holds the head is a rule the daemon cannot read past; the merger's enqueue answers it.
		{name: "an approval of a blocked head that is MERGEABLE, its checks concluded and no review asked for", s: reviewing(approved("h2"),
			answered(nil)), pr: own, ends: true},
		{name: "an approval of a blocked head whose first conflicting read waits", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.ConflictRead = "h2" })), pr: own, want: true},
		{name: "an approval of a blocked head whose mergeability GitHub has not computed", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.Mergeability = MergeabilityUnknown })), pr: own, want: true},
		{name: "an approval of a blocked head on which GitHub holds a review request open", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.ReviewRequests = 1 })), pr: own, want: true},
		{name: "an approval of a blocked head no read has counted the review requests of", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.ReviewRequestsRead = false })), pr: own, want: true},
		{name: "an approval of a blocked head a check of which the read found running", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.HeadChecks = HeadChecksRunning })), pr: own, want: true},
		{name: "an approval of a blocked head no read has given the rollup of", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.HeadChecks = "" })), pr: own, want: true},
		{name: "an approval of a blocked head GitHub reported no check run on", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.Checks = "" })), pr: own, want: true},
		{name: "an approval of a blocked head whose evidence an older read wrote", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.EvidenceReadAt = 50 })), pr: own, want: true},
		{name: "an approval of a head GitHub reports behind", s: reviewing(approved("h2"), behind(nil)), pr: own, want: true},
		{name: "an approval of a head GitHub reports draft", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.MergeState = "draft" })), pr: own, want: true},
		{name: "an approval of a head GitHub has not been read for", s: reviewing(approved("h2"),
			answered(func(pr *PullRequest) { pr.MergeState = "" })), pr: own, want: true},
		// The review step runs again at the task's merge (S3), and its round stands there.
		{name: "an approval of a head GitHub reports behind at the review step's rerun", s: with(reviewing(approved("h2"), behind(nil)),
			func(s *State) { s.Tasks[0].At, s.Tasks[0].Reruns = 6, []int64{4} }), pr: own, want: true},
		{name: "a linked pull request whose approval waits", s: linked(nil), pr: PullRequestKey{Repo: "o/x", Number: 9}, want: true},
		{name: "a linked draft, which merges in no round", s: linked(func(pr *PullRequest) { pr.Draft = true }), pr: PullRequestKey{Repo: "o/x", Number: 9}},
		{name: "a linked pull request whose approval of an earlier head a forward merge would carry for the task's own",
			s: linked(func(pr *PullRequest) { pr.Decision, pr.Approval = approved("x1"), Approval{Yes: true, Head: "x1"} }), pr: PullRequestKey{Repo: "o/x", Number: 9}},
		{name: "the task's own pull request beside a linked one that waits", s: linked(nil), pr: own, ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			task := tc.task
			if task == "" {
				task = "a"
			}
			// Record the completion and the exact linked heads its run read.
			s := tc.s
			s.Rows, s.Runs, s.Linked = slices.Clone(s.Rows), slices.Clone(s.Runs), slices.Clone(s.Linked)
			row := &s.Rows[3]
			if row.Decision.State != "" {
				row.Completed, row.Commit, row.Decision.Entry = 200, row.Decision.Head, 1
				row.Verdict = VerdictPass
				if row.Decision.State == DecisionChangesRequested {
					row.Verdict = VerdictFail
				} else if row.Commit == s.PullRequest.Head && s.PullRequest.Approval.Head == "" {
					s.PullRequest.Approval = Approval{Yes: true, Head: row.Commit}
				}
			}
			for i := range s.Linked {
				pr := &s.Linked[i]
				pr.Decision.Entry = row.Decision.Entry
				for n := range s.Runs {
					run := &s.Runs[n]
					if run.Role == Reviewer && run.Entry == row.Decision.Entry {
						run.LinkedPulls = append(slices.Clone(run.LinkedPulls), PullRead{Repo: pr.Repo, Number: pr.Number, Head: pr.Decision.Head})
					}
				}
			}
			if got := RoundWaitsOnMergeState(s, task, tc.pr); got != tc.want {
				t.Errorf("RoundWaitsOnMergeState of task %s and %s#%d = %v, want %v: %s", task, tc.pr.Repo, tc.pr.Number, got, tc.want, tc.name)
			}
			// A push moves no head and settles no conflict, so its read is the round's alone.
			read := ReadPullRequestMergeState(s, PullRequestEvent{Task: task, Cause: CausePush,
				PullRequest: PullRequest{Repo: tc.pr.Repo, Number: tc.pr.Number}})
			if want := tc.want || tc.ends; read != want {
				t.Errorf("ReadPullRequestMergeState of a push of task %s and %s#%d = %v, want %v: %s", task, tc.pr.Repo, tc.pr.Number, read, want, tc.name)
			}
		})
	}
}

// A passed task that does not merge keeps its last review place while a dependent attests it, so
// its round still stands there (roundStands reads a passed task's place as a running one's), but it
// runs no review: GitHub's answer about its own pull request ends nothing, and neither a push nor a
// CI settlement of the recorded head asks a read of it (ReadPullRequestMergeState's TaskRunning
// guard; 2da69f2c guarded the reviewer's report the same way, readAfterReviewReport). Task a's line
// ends at its review in both cases, as a task that does not merge: the loader refuses a passed task
// whose line holds the merge (workflowcore's mergeContract). The control is the same task running at
// its review, whose standing approval of a behind head owes the read.
func TestAPassedTaskAtItsReviewPlaceAsksNoRoundRead(t *testing.T) {
	t.Parallel()
	behind := pull(func(pr *PullRequest) {
		pr.MergeState, pr.Mergeability = "behind", MergeabilityMergeable
		pr.ReviewRequestsRead, pr.HeadChecks, pr.Checks = true, HeadChecksConcluded, "unit success"
		pr.StateReadAt, pr.EvidenceReadAt = 100, 100
	})
	for _, tc := range []struct {
		name   string
		passed bool
	}{
		{name: "control: the task runs at its review"},
		{name: "the task passed and still stands at its review place", passed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := with(mergeReadReviewing(approved("h2"), behind), func(s *State) {
				s.Tasks[0].Line = s.Tasks[0].Line[:4]
				if tc.passed {
					s.Tasks[0].State = TaskPassed
				}
			})
			if a := s.Tasks[0]; !roundStands(a) || Merges(a) || a.Line[a.At-1].Phase != Reviewing {
				t.Fatalf("UNKNOWN: task a stands at %d of %+v (merges %v, round stands %v), want its last step, a review, and its round standing: the case's premise",
					a.At, a.Line, Merges(a), roundStands(a))
			}
			for _, cause := range []string{CausePush, CauseChecks} {
				p := PullRequestEvent{Task: "a", Cause: cause, PullRequest: PullRequest{Repo: "o/r", Number: 7}}
				if cause == CauseChecks {
					p.PullRequest.Head = s.PullRequest.Head
					s.PullRequestBefore = PullRequestSnapshot{Head: s.PullRequest.Head, State: s.PullRequest.State}
				}
				if got, want := ReadPullRequestMergeState(s, p), !tc.passed; got != want {
					t.Errorf("ReadPullRequestMergeState of a %s of task a's own pull request = %v, want %v", cause, got, want)
				}
			}
		})
	}
}

// mergeOutcomeOf tells the round that waits quietly from the one whose architect and reviewer are
// told, and names what holds a told head: a head with no answer the round can decide on, or a
// check of it still running, waits quietly, for the read or the settlement that is on its way; a
// head whose own checks are over and that only a push, a person or GitHub's own computation will
// clear is told of. A `blocked` or `unknown` head is judged on the evidence the read that recorded
// its state wrote, so an older read's evidence - a rollback's leftover - is no evidence. GitHub's
// `mergeable` null is told once a null read of the run comes at least nullMergeableFloor after the
// run's first, read to read - so the climb's second read 30 seconds after a push to the base, and
// a read that failed at 90 s, tell nothing - or once the first is nullMergeableTellAfter old by the
// clock, beside `blocked` and `unknown` alike. These are the cases of the engine's copy of the rule
// (classify's MergeOutcomeOf), which the core's judge of the round's wait replaced.
func TestAMergeOutcomeTellsOnlyWhatNothingOnItsWayWillClear(t *testing.T) {
	t.Parallel()
	const read, second, minute, hour core.Time = 1_000_000, 1000, 60 * 1000, 60 * 60 * 1000
	base := func(change func(*PullRequest)) PullRequest {
		pr := PullRequest{Head: "h2", State: PullRequestOpen, MergeState: MergeStateBlocked, Mergeability: MergeabilityMergeable,
			ReviewRequestsRead: true, HeadChecks: HeadChecksConcluded, Checks: "unit success", StateReadAt: read, EvidenceReadAt: read}
		change(&pr)
		return pr
	}
	// null is a run of that many null reads of the head, the first at read and the latest span after it.
	null := func(reads int64, span core.Time) func(*PullRequest) {
		return func(pr *PullRequest) {
			pr.Mergeability, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince = MergeabilityUnknown, "", reads, read
			pr.StateReadAt, pr.EvidenceReadAt = read+span, read+span
		}
	}
	unknownNull := func(reads int64, span core.Time) func(*PullRequest) {
		return func(pr *PullRequest) { null(reads, span)(pr); pr.MergeState = MergeStateUnknown }
	}
	older := func(pr *PullRequest) { pr.EvidenceReadAt = pr.StateReadAt - minute }
	const floor, bound core.Time = nullMergeableFloor, nullMergeableTellAfter
	for _, tc := range []struct {
		name string
		pr   PullRequest
		at   core.Time
		want mergeOutcome
	}{
		{"blocked, MERGEABLE, nothing running, no review asked for", base(func(*PullRequest) {}), read, mergeEndsRound},
		{"clean", base(func(pr *PullRequest) { pr.MergeState = MergeStateClean }), read, mergeEndsRound},
		{"unknown and MERGEABLE", base(func(pr *PullRequest) { pr.MergeState = MergeStateUnknown }), read, mergeWaitsQuietly},
		{"blocked with a check of the head running", base(func(pr *PullRequest) { pr.HeadChecks = HeadChecksRunning }), read, mergeWaitsQuietly},
		{"blocked with no rollup read", base(func(pr *PullRequest) { pr.HeadChecks = "" }), read, mergeWaitsQuietly},
		{"blocked with no count read", base(func(pr *PullRequest) { pr.ReviewRequestsRead = false }), read, mergeWaitsQuietly},
		{"blocked with no settlement of the head", base(func(pr *PullRequest) { pr.Checks = "" }), read, mergeWaitsQuietly},
		// Evidence a release before 20261124130001 left beside a read of its own, at a new head or
		// the same one: none open and nothing running, of an older read. It is read as unread.
		{"blocked with an older read's evidence", base(older), read, mergeWaitsQuietly},
		{"blocked with an older read's review request", base(func(pr *PullRequest) { older(pr); pr.ReviewRequests = 1 }), read, mergeWaitsQuietly},
		{"blocked with a first null read", base(null(1, 0)), read + minute, mergeWaitsQuietly},
		// A second null read 30 seconds after the first is the climb after a push to the base,
		// meeting GitHub's routine recompute: below the floor it tells nothing.
		{"blocked with a second null read below the floor", base(null(2, 30*second)), read + 30*second, mergeWaitsQuietly},
		{"blocked with a second null read just below the floor", base(null(2, floor-second)), read + floor - second, mergeWaitsQuietly},
		{"blocked with a second null read at the floor", base(null(2, floor)), read + floor, mergeWaitsToldNullMergeable},
		// A read that failed at 90 s answered no null: the floor is measured between the reads.
		{"blocked with null reads at 0 and 30 s and a fact at the floor", base(null(2, 30*second)), read + floor, mergeWaitsQuietly},
		{"blocked with a first null read the bound old", base(null(1, 0)), read + bound, mergeWaitsToldNullMergeable},
		{"blocked with a first null read just inside the bound", base(null(1, 0)), read + bound - second, mergeWaitsQuietly},
		{"blocked with mergeability not read", base(func(pr *PullRequest) { pr.Mergeability = "" }), read + hour, mergeWaitsQuietly},
		{"blocked with an older read's null reads", base(func(pr *PullRequest) { null(3, 2*floor)(pr); older(pr) }), read + hour, mergeWaitsQuietly},
		{"unknown with a first null read", base(unknownNull(1, 0)), read + minute, mergeWaitsQuietly},
		{"unknown with a second null read below the floor", base(unknownNull(2, 30*second)), read + 30*second, mergeWaitsQuietly},
		{"unknown with a second null read at the floor", base(unknownNull(2, floor)), read + floor, mergeWaitsToldNullMergeable},
		{"unknown with a first null read the bound old", base(unknownNull(1, 0)), read + bound, mergeWaitsToldNullMergeable},
		{"unknown with a check of the head running and null reads", base(func(pr *PullRequest) {
			unknownNull(2, floor)(pr)
			pr.HeadChecks = HeadChecksRunning
		}), read + floor, mergeWaitsQuietly},
		{"blocked with a review request open", base(func(pr *PullRequest) { pr.ReviewRequests = 1 }), read, mergeWaitsToldReviewRequested},
		{"behind", base(func(pr *PullRequest) { pr.MergeState = "behind" }), read, mergeWaitsTold},
		{"draft", base(func(pr *PullRequest) { pr.MergeState = "draft" }), read, mergeWaitsTold},
	} {
		if got := mergeOutcomeOf(tc.pr, tc.at); got != tc.want {
			t.Errorf("%s: mergeOutcomeOf = %d, want %d", tc.name, got, tc.want)
		}
	}
	for outcome, hold := range map[mergeOutcome]string{mergeWaitsToldNullMergeable: "mergeable-null",
		mergeWaitsToldReviewRequested: "review-requested", mergeWaitsTold: "", mergeWaitsQuietly: "", mergeEndsRound: ""} {
		if got := outcome.hold(); got != hold {
			t.Errorf("outcome %d holds %q, want %q", outcome, got, hold)
		}
	}
}
