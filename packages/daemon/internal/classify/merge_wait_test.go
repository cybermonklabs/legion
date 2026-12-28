package classify

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARoundWaitsOnTheMergeStateOnlyWhereAnApprovalStandsOnAHeadGitHubWillNotMergeFrom(t *testing.T) {
	const issue, head = "LEGION-208", "h2"
	reviewing := record.Issue{Key: issue, Tree: issue, Phase: phase.Reviewing}
	implementing := record.Issue{Key: issue, Tree: issue, Phase: phase.Implementing}
	reviewer := func(decision *record.ReviewDecision) record.PhaseRow {
		return record.PhaseRow{Issue: issue, Role: claim.RoleReviewer, Decision: decision}
	}
	approved := func(reviewed string) record.PhaseRow {
		return reviewer(&record.ReviewDecision{State: "approved", Head: reviewed})
	}
	none := 0
	pullRequest := func(state record.MergeState) *record.PullRequest {
		return &record.PullRequest{Issue: issue, Number: 42, HeadSHA: head, State: record.PullRequestOpen, MergeState: state,
			Mergeability: record.MergeabilityMergeable, ReviewsRequested: &none, HeadChecks: record.HeadChecksConcluded,
			CheckRuns: []record.AttemptRun{{Name: "unit", ID: 2, Head: head, Conclusion: record.RunSucceeded}}}
	}
	with := func(state record.MergeState, change func(*record.PullRequest)) *record.PullRequest {
		pr := pullRequest(state)
		change(pr)
		return pr
	}
	withRead := func(clean bool, from, base, task string) *record.PullRequest {
		return with(record.MergeStateDraft, func(pr *record.PullRequest) {
			pr.Base = "main"
			pr.ForwardRead = &record.ForwardRead{
				ForwardMergeRead: record.ForwardMergeRead{From: from, Head: head, BaseBranch: base, Number: pr.Number, Task: task},
				Answer:           &dispatch.ForwardMergeAnswer{Read: true, From: from, To: head, ForwardMergeOnly: clean, Base: "b", ConflictMerges: []string{}},
				Clean:            clean,
			}
		})
	}
	one := 1
	for _, tc := range []struct {
		name     string
		issue    record.Issue
		reviewer record.PhaseRow
		pr       *record.PullRequest
		want     bool
	}{
		{"an issue that is not reviewing", implementing, approved(head), pullRequest(record.MergeStateDraft), false},
		{"an issue with no pull request recorded", reviewing, approved(head), nil, false},
		{"a round no review has decided", reviewing, reviewer(nil), pullRequest(record.MergeStateDraft), false},
		{"a round a request for changes decided", reviewing, reviewer(&record.ReviewDecision{State: "changes_requested", Head: head}), pullRequest(record.MergeStateDraft), false},
		{"an approval without a forward read", reviewing, approved("h1"), pullRequest(record.MergeStateDraft), false},
		{"a clean base merge carries an approval into the merge-state wait", reviewing, approved("h1"), withRead(true, "h1", "main", ""), true},
		{"a read found author changes", reviewing, approved("h1"), withRead(false, "h1", "main", ""), false},
		{"a clean read from a different head", reviewing, approved("h1"), withRead(true, "h0", "main", ""), false},
		{"a clean read for a different base", reviewing, approved("h1"), withRead(true, "h1", "other", ""), false},
		{"a clean read for a different task", reviewing, approved("h1"), withRead(true, "h1", "main", "other"), false},
		{"an approval of a head a push is on its way from", reviewing, approved(head),
			with(record.MergeStateDraft, func(pr *record.PullRequest) { pr.Pushes = []record.ClassifiedPush{{SHA: "h3", Before: head}} }), false},
		{"an approval of a head GitHub reports clean", reviewing, approved(head), pullRequest(record.MergeStateClean), false},
		{"an approval of a head GitHub reports unstable", reviewing, approved(head), pullRequest(record.MergeStateUnstable), false},
		{"an approval of a head GitHub reports has_hooks", reviewing, approved(head), pullRequest(record.MergeStateHasHooks), false},
		{"an approval of the head of a merged pull request", reviewing, approved(head),
			with(record.MergeStateUnknown, func(pr *record.PullRequest) { pr.State = record.PullRequestMerged }), false},
		{"an approval of the head of a closed pull request", reviewing, approved(head),
			with(record.MergeStateDraft, func(pr *record.PullRequest) { pr.State = record.PullRequestClosed }), false},
		{"an approval of a head held in a confirmed conflict", reviewing, approved(head),
			with(record.MergeStateDirty, func(pr *record.PullRequest) { pr.ConflictingHead = head }), false},
		{"an approval of a dirty head whose first conflicting read waits for its second", reviewing, approved(head),
			with(record.MergeStateDirty, func(pr *record.PullRequest) { pr.ConflictRead = &record.ConflictRead{Head: head, Base: "main"} }), true},
		{"an approval of a blocked head that is MERGEABLE, its checks concluded and no review asked for", reviewing, approved(head), pullRequest(record.MergeStateBlocked), false},
		{"an approval of a blocked head whose first conflicting read waits", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) { pr.ConflictRead = &record.ConflictRead{Head: head, Base: "main"} }), true},
		{"an approval of a blocked head whose mergeability GitHub has not computed", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) { pr.Mergeability = record.MergeabilityUnknown }), true},
		{"an approval of a blocked head on which GitHub holds a review request open", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) { pr.ReviewsRequested = &one }), true},
		{"an approval of a blocked head no read has counted the review requests of", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) { pr.ReviewsRequested = nil }), true},
		{"an approval of a blocked head a check of which the read found running", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksRunning }), true},
		{"an approval of a blocked head no read has given the rollup of", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksUnread }), true},
		{"an approval of a blocked head no settlement reached, whose read found nothing of it running", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) { pr.CheckRuns = nil }), false},
		{"an approval of a blocked head no settlement reached, whose older read found nothing running", reviewing, approved(head),
			with(record.MergeStateBlocked, func(pr *record.PullRequest) {
				pr.CheckRuns, pr.StateReadAt = nil, time.Date(2026, 11, 24, 23, 0, 0, 0, time.UTC)
			}), true},
		{"an approval of a head GitHub reports behind", reviewing, approved(head), pullRequest(record.MergeStateBehind), false},
		{"an approval of a head GitHub reports draft", reviewing, approved(head), pullRequest(record.MergeStateDraft), true},
		{"an approval of a head GitHub has not been read for", reviewing, approved(head), pullRequest(record.MergeStateUnread), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RoundWaitsOnMergeState(tc.issue.Phase, tc.issue.ReviewRoundOpen(), tc.reviewer, tc.pr); got != tc.want {
				t.Fatalf("RoundWaitsOnMergeState = %v, want %v: %s", got, tc.want, tc.name)
			}
		})
	}
}

func TestAMergeOutcomeTellsOnlyWhatNothingOnItsWayWillClear(t *testing.T) {
	const head = "h2"
	none, one := 0, 1
	read := time.Date(2026, 11, 24, 23, 0, 0, 0, time.UTC)
	base := func(change func(*record.PullRequest)) record.PullRequest {
		pr := record.PullRequest{HeadSHA: head, State: record.PullRequestOpen, MergeState: record.MergeStateBlocked,
			Mergeability: record.MergeabilityMergeable, ReviewsRequested: &none, HeadChecks: record.HeadChecksConcluded, EvidenceReadAt: read,
			StateReadAt: read, CheckRuns: []record.AttemptRun{{Name: "unit", ID: 2, Head: head, Conclusion: record.RunSucceeded}}}
		change(&pr)
		return pr
	}
	null := func(reads int, span time.Duration) func(*record.PullRequest) {
		return func(pr *record.PullRequest) {
			pr.Mergeability, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince = record.MergeabilityUnknown, record.HeadChecksUnread, reads, read
			pr.StateReadAt, pr.EvidenceReadAt = read.Add(span), read.Add(span)
		}
	}
	unknownNull := func(reads int, span time.Duration) func(*record.PullRequest) {
		return func(pr *record.PullRequest) { null(reads, span)(pr); pr.MergeState = record.MergeStateUnknown }
	}
	older := func(pr *record.PullRequest) { pr.EvidenceReadAt = pr.StateReadAt.Add(-time.Minute) }
	floor := NullMergeableFloor
	for _, tc := range []struct {
		name string
		pr   record.PullRequest
		at   time.Time
		want MergeOutcome
	}{
		{"blocked, MERGEABLE, nothing running, no review asked for", base(func(*record.PullRequest) {}), read, MergeEndsRound},
		{"clean", base(func(pr *record.PullRequest) { pr.MergeState = record.MergeStateClean }), read, MergeEndsRound},
		{"unknown and MERGEABLE", base(func(pr *record.PullRequest) { pr.MergeState = record.MergeStateUnknown }), read, MergeWaitsQuietly},
		{"blocked with a check of the head running", base(func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksRunning }), read, MergeWaitsQuietly},
		{"blocked with no rollup read", base(func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksUnread }), read, MergeWaitsQuietly},
		{"blocked with no count read", base(func(pr *record.PullRequest) { pr.ReviewsRequested = nil }), read, MergeWaitsQuietly},
		{"blocked with no settlement of the head", base(func(pr *record.PullRequest) { pr.CheckRuns = nil }), read, MergeEndsRound},
		{"blocked with no settlement of the head and no rollup read", base(func(pr *record.PullRequest) {
			pr.CheckRuns, pr.HeadChecks = nil, record.HeadChecksUnread
		}), read, MergeWaitsQuietly},
		{"blocked with no settlement of the head and an older read's rollup", base(func(pr *record.PullRequest) { older(pr); pr.CheckRuns = nil }), read, MergeWaitsQuietly},
		{"draft with no settlement of the head", base(func(pr *record.PullRequest) {
			pr.MergeState, pr.CheckRuns = record.MergeStateDraft, nil
		}), read, MergeWaitsTold},
		{"draft whose only stored run is of the head before, with no rollup read", base(func(pr *record.PullRequest) {
			pr.MergeState, pr.HeadChecks, pr.CheckRuns[0].Head = record.MergeStateDraft, record.HeadChecksUnread, "h1"
		}), read, MergeWaitsQuietly},
		{"blocked with an older read's evidence", base(older), read, MergeWaitsQuietly},
		{"blocked with an older read's review request", base(func(pr *record.PullRequest) { older(pr); pr.ReviewsRequested = &one }), read, MergeWaitsQuietly},
		{"blocked with a first null read", base(null(1, 0)), read.Add(time.Minute), MergeWaitsQuietly},
		{"blocked with a second null read below the floor", base(null(2, 30*time.Second)), read.Add(30 * time.Second), MergeWaitsQuietly},
		{"blocked with a second null read just below the floor", base(null(2, floor-time.Second)), read.Add(floor - time.Second), MergeWaitsQuietly},
		{"blocked with a second null read at the floor", base(null(2, floor)), read.Add(floor), MergeWaitsToldNullMergeable},
		{"blocked with null reads at 0 and 30 s and a fact at the floor", base(null(2, 30*time.Second)), read.Add(floor), MergeWaitsQuietly},
		{"blocked with a first null read the bound old", base(null(1, 0)), read.Add(NullMergeableTellAfter), MergeWaitsToldNullMergeable},
		{"blocked with a first null read just inside the bound", base(null(1, 0)), read.Add(NullMergeableTellAfter - time.Second), MergeWaitsQuietly},
		{"blocked with mergeability not read", base(func(pr *record.PullRequest) { pr.Mergeability = "" }), read.Add(time.Hour), MergeWaitsQuietly},
		{"blocked with an older read's null reads", base(func(pr *record.PullRequest) { null(3, 2*floor)(pr); older(pr) }), read.Add(time.Hour), MergeWaitsQuietly},
		{"unknown with a first null read", base(unknownNull(1, 0)), read.Add(time.Minute), MergeWaitsQuietly},
		{"unknown with a second null read below the floor", base(unknownNull(2, 30*time.Second)), read.Add(30 * time.Second), MergeWaitsQuietly},
		{"unknown with a second null read at the floor", base(unknownNull(2, floor)), read.Add(floor), MergeWaitsToldNullMergeable},
		{"unknown with a first null read the bound old", base(unknownNull(1, 0)), read.Add(NullMergeableTellAfter), MergeWaitsToldNullMergeable},
		{"unknown with a check of the head running and null reads", base(func(pr *record.PullRequest) {
			unknownNull(2, floor)(pr)
			pr.HeadChecks = record.HeadChecksRunning
		}), read.Add(floor), MergeWaitsQuietly},
		{"blocked with a review request open", base(func(pr *record.PullRequest) { pr.ReviewsRequested = &one }), read, MergeWaitsToldReviewRequested},
		{"behind", base(func(pr *record.PullRequest) { pr.MergeState = record.MergeStateBehind }), read, MergeEndsRound},
		{"draft", base(func(pr *record.PullRequest) { pr.MergeState = record.MergeStateDraft }), read, MergeWaitsTold},
	} {
		if got := MergeOutcomeOf(tc.pr, tc.at); got != tc.want {
			t.Errorf("%s: MergeOutcomeOf = %d, want %d", tc.name, got, tc.want)
		}
	}
	for outcome, hold := range map[MergeOutcome]record.StuckHold{MergeWaitsToldNullMergeable: record.StuckHoldMergeableNull,
		MergeWaitsToldReviewRequested: record.StuckHoldReviewRequested, MergeWaitsTold: "", MergeWaitsQuietly: "", MergeEndsRound: ""} {
		if got := outcome.Hold(); got != hold {
			t.Errorf("outcome %d holds %q, want %q", outcome, got, hold)
		}
	}
}

func TestAReaderReadsAgainOnlyForAnAnswerTheRoundCannotDecideOn(t *testing.T) {
	none := 0
	complete := func(change func(*record.PullRequest)) record.PullRequest {
		pr := record.PullRequest{MergeState: record.MergeStateBlocked, Mergeability: record.MergeabilityMergeable,
			ReviewsRequested: &none, HeadChecks: record.HeadChecksConcluded}
		change(&pr)
		return pr
	}
	for _, tc := range []struct {
		name   string
		answer record.PullRequest
		want   bool
	}{
		{"blocked and whole", complete(func(*record.PullRequest) {}), false},
		{"blocked with a check running", complete(func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksRunning }), false},
		{"unknown", complete(func(pr *record.PullRequest) { pr.MergeState = record.MergeStateUnknown }), true},
		{"blocked with mergeable null", complete(func(pr *record.PullRequest) { pr.Mergeability = record.MergeabilityUnknown }), true},
		{"blocked with no rollup", complete(func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksUnread }), true},
		{"blocked with no count", complete(func(pr *record.PullRequest) { pr.ReviewsRequested = nil }), true},
		{"behind with no count", complete(func(pr *record.PullRequest) {
			pr.MergeState, pr.ReviewsRequested = record.MergeStateBehind, nil
		}), false},
	} {
		if got := MergeAnswerIncomplete(tc.answer); got != tc.want {
			t.Errorf("%s: MergeAnswerIncomplete = %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestAPushToNoCommitIsNeverCodeOnItsWay(t *testing.T) {
	const head, other = "h2", "h1"
	push := record.ClassifiedPush{SHA: "h3", Before: head, Sender: "author"}
	notZero := record.ClassifiedPush{SHA: strings.Repeat("0", 63), Before: head, Sender: "author"}
	type pushCase struct {
		name     string
		state    record.PullRequestState
		pushes   []record.ClassifiedPush
		onItsWay bool
	}
	cases := []pushCase{
		{"an open pull request holding a push from its head", record.PullRequestOpen, []record.ClassifiedPush{push}, true},
		{"a merged pull request at a head its merge did not name, holding a push from it", record.PullRequestMerged,
			[]record.ClassifiedPush{push}, true},
		{"an open pull request holding a push to 63 zeros", record.PullRequestOpen, []record.ClassifiedPush{notZero}, true},
		{"a merged pull request holding the deletion of its branch and a push from its head", record.PullRequestMerged,
			[]record.ClassifiedPush{{SHA: strings.Repeat("0", 40), Before: head, Sender: "author"}, push}, true},
	}
	for _, zero := range []string{strings.Repeat("0", 40), strings.Repeat("0", 64)} {
		deletion := record.ClassifiedPush{SHA: zero, Before: head, Sender: "author"}
		madeAgain := record.ClassifiedPush{SHA: "h4", Before: zero, Sender: "author"}
		n := len(zero)
		cases = append(cases,
			pushCase{fmt.Sprintf("an open pull request holding the deletion of its branch (%d zeros)", n), record.PullRequestOpen,
				[]record.ClassifiedPush{deletion}, false},
			pushCase{fmt.Sprintf("a merged pull request holding the deletion of its branch (%d zeros)", n), record.PullRequestMerged,
				[]record.ClassifiedPush{deletion}, false},
			pushCase{fmt.Sprintf("a merged pull request holding its branch's deletion and the branch made again (%d zeros)", n),
				record.PullRequestMerged, []record.ClassifiedPush{deletion, madeAgain}, false},
		)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr := record.PullRequest{Issue: "LEGION-208", Number: 42, HeadSHA: head, State: tc.state, Pushes: tc.pushes}
			if got := CodeOnItsWay(pr); got != tc.onItsWay {
				t.Fatalf("CodeOnItsWay = %v, want %v", got, tc.onItsWay)
			}
			if got := ApprovalStands(pr, head); got != !tc.onItsWay {
				t.Fatalf("ApprovalStands of the head = %v, want %v", got, !tc.onItsWay)
			}
			if got := ApprovalSetAside(pr, head); got {
				t.Fatal("ApprovalSetAside of the head = true, want false: the approval stands or waits on the push")
			}
			if got := ApprovalSetAside(pr, other); got != !tc.onItsWay {
				t.Fatalf("ApprovalSetAside of another head = %v, want %v", got, !tc.onItsWay)
			}
		})
	}
}
