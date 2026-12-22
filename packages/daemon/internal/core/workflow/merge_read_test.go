package workflow

import (
	"slices"
	"testing"
)

func mergeReads(effects []Effect) []PullRequestKey {
	var reads []PullRequestKey
	for _, effect := range effects {
		if effect.Kind == EffectReadMergeState {
			reads = append(reads, effect.Read)
		}
	}
	return reads
}

// The merge-state observer reads an existing pass from the review completion.
func mergeReadReviewing(d ReviewDecision, pr PullRequest) State {
	s := reviewing(d, pr)
	row := &s.Rows[3]
	row.Decision.Entry = 1
	row.Commit, row.Completed, row.Verdict = d.Head, 50, VerdictPass
	if d.State == DecisionApproved && pr.Approval.Head == "" && d.Head == pr.Head {
		s.PullRequest.Approval = Approval{Yes: true, Head: d.Head}
	}
	return s
}

func TestBranchPushReadsMergeStateOnlyWhileReviewWaits(t *testing.T) {
	t.Parallel()
	pr := pull(func(pr *PullRequest) { pr.MergeState = "" })
	s := mergeReadReviewing(approved("h2"), pr)
	e := NewPullRequest(200, PullRequestEvent{Task: "a", PullRequest: pr, Cause: CausePush})
	_, effects := Step(s, e)
	if got := mergeReads(effects); !slices.Equal(got, []PullRequestKey{{Repo: "o/r", Number: 7}}) {
		t.Errorf("push while the review waits read %v, want o/r#7 once", got)
	}
	s.Tasks[0].At = 2
	_, effects = Step(s, e)
	if got := mergeReads(effects); len(got) != 0 {
		t.Errorf("push while implementing read %v, want none", got)
	}
}

func TestMergeStateAnswerAndRetryDoNotAskForAnotherRead(t *testing.T) {
	t.Parallel()
	pr := pull(func(pr *PullRequest) { pr.MergeState = "" })
	s := mergeReadReviewing(approved("h2"), pr)
	for _, cause := range []string{CauseMergeState, CauseMergeStateUnread, "the operator's retry of the reviewer"} {
		_, effects := Step(s, NewPullRequest(200, PullRequestEvent{Task: "a", PullRequest: pr, Cause: cause}))
		if got := mergeReads(effects); len(got) != 0 {
			t.Errorf("%s read %v, want none", cause, got)
		}
	}
}

func checkHeadObservation(t *testing.T, cause, priorState, priorHead, observed string, linked, want bool) {
	t.Helper()
	pr := pull(nil)
	s := reviewing(ReviewDecision{}, pr)
	s.Tasks[0].At = 2
	s.PullRequestBefore = PullRequestSnapshot{State: priorState, Head: priorHead}
	if linked {
		pr.Number = 8
		s.Linked = []PullRequest{pr}
	}
	pr.Head = observed
	_, effects := Step(s, NewPullRequest(200, PullRequestEvent{Task: "a", PullRequest: pr, Cause: cause}))
	var expected []PullRequestKey
	if want {
		expected = []PullRequestKey{{Repo: pr.Repo, Number: pr.Number}}
	}
	if got := mergeReads(effects); !slices.Equal(got, expected) {
		t.Errorf("%s, prior %q at %q, observed %q, linked %t: read %v, want %v", cause, priorState, priorHead, observed, linked, got, expected)
	}
}

func TestFirstOpenAsksForAMergeStateRead(t *testing.T) {
	t.Parallel()
	checkHeadObservation(t, CauseOpened, "", "", "h2", false, true)
	checkHeadObservation(t, CauseOpened, PullRequestOpen, "h2", "h2", false, false)
}

func TestSameHeadReopenAsksForAMergeStateRead(t *testing.T) {
	t.Parallel()
	checkHeadObservation(t, CauseOpened, PullRequestClosed, "h2", "h2", false, true)
}

func TestSynchronizedHeadAsksForAMergeStateRead(t *testing.T) {
	t.Parallel()
	checkHeadObservation(t, CauseSynchronized, PullRequestOpen, "h1", "h2", false, true)
	checkHeadObservation(t, CauseSynchronized, PullRequestOpen, "h1", "h2", true, true)
}

func TestSameHeadSynchronizeDoesNotAskForAMergeStateRead(t *testing.T) {
	t.Parallel()
	checkHeadObservation(t, CauseSynchronized, PullRequestOpen, "h2", "h2", false, false)
	checkHeadObservation(t, CauseSynchronized, PullRequestOpen, "h2", "h2", true, false)
}

func TestCISettledAtAnUnrecordedHeadAsksForAMergeStateRead(t *testing.T) {
	t.Parallel()
	checkHeadObservation(t, CauseChecks, PullRequestOpen, "h2", "h3", false, true)
	checkHeadObservation(t, CauseChecks, PullRequestOpen, "h2", "h2", false, false)
}

func TestReadOnlyObservationRequiresAHeldPullRequest(t *testing.T) {
	t.Parallel()
	own := pull(func(pr *PullRequest) { pr.MergeState = "" })
	link := own
	link.Number, link.Decision = 8, approved("h2")
	link.Decision.Entry = 1
	holder := mergeReadReviewing(approved("h2"), own)
	holder.Runs[3].LinkedPulls = []PullRead{{Repo: link.Repo, Number: link.Number, Head: link.Head}}
	holder.Linked = []PullRequest{link}
	other := mergeReadReviewing(approved("h2"), own)
	other.Issue = "LEG-8"
	for _, tc := range []struct {
		name string
		s    State
		pr   PullRequest
		want []PullRequestKey
	}{
		{"held link", holder, link, []PullRequestKey{{Repo: "o/r", Number: 8}}},
		{"unheld link", other, link, nil},
		{"holder's own", holder, own, []PullRequestKey{{Repo: "o/r", Number: 7}}},
	} {
		_, effects := Step(tc.s, NewPullRequest(200, PullRequestEvent{Task: "a", PullRequest: tc.pr, Cause: CauseReviewRequests}))
		if got := mergeReads(effects); !slices.Equal(got, tc.want) {
			t.Errorf("%s: read %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestLinkedDraftDoesNotReadMergeStateForATechnicalReview(t *testing.T) {
	t.Parallel()
	read := []PullRequestKey{{Repo: "o/r", Number: 8}}
	for _, tc := range []struct {
		name      string
		cause     string
		draft     bool
		place     int64
		priorHead string
		want      []PullRequestKey
	}{
		{"review request on a draft", CauseReviewRequests, true, 4, "h2", nil},
		{"review request on a ready pull request", CauseReviewRequests, false, 4, "h2", read},
		{"draft head moved", CauseSynchronized, true, 4, "h1", read},
		{"draft base moved", CauseBasePushed, true, 4, "h2", read},
		{"draft conflict settlement outside review", CauseChecks, true, 2, "h2", read},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := reviewing(ReviewDecision{}, pull(nil))
			s.Rows[3] = completedReviewRow(VerdictPass, DecisionApproved)
			s.Tasks[0].At = tc.place
			link := pull(func(pr *PullRequest) {
				pr.Number, pr.Draft, pr.ConflictingHead = 8, tc.draft, pr.Head
				pr.MergeState, pr.Mergeability = "dirty", MergeabilityConflicting
			})
			link.Decision = s.Rows[3].Decision
			s.Runs[3].LinkedPulls = []PullRead{{Repo: link.Repo, Number: link.Number, Head: link.Head}}
			s.Linked = []PullRequest{link}
			s.PullRequestBefore = PullRequestSnapshot{Head: tc.priorHead, State: PullRequestOpen}
			_, effects := Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: link, Cause: tc.cause}))
			if got := mergeReads(effects); !slices.Equal(got, tc.want) {
				t.Errorf("merge-state reads = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSettlementRefreshesAFirstConflictOnlyWhereHeadChecksDecide(t *testing.T) {
	t.Parallel()
	pr := pull(func(pr *PullRequest) { pr.ConflictRead = pr.Head })
	acceptance := LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true}
	for _, tc := range []struct {
		name      string
		at        int64
		line      []LineStep
		want      bool
		mergeOwed bool
	}{
		{name: "implementing", at: 2, want: true},
		{name: "testing without a technical review", at: 3},
		{name: "reviewing without a technical review", at: 4},
		{name: "before the merge", at: 5},
		{name: "accepting with a review still to run", at: 4, line: slices.Insert(line(), 3, acceptance), want: true},
		{name: "accepting as the final step", at: 5, line: slices.Insert(line(), 4, acceptance)},
		{name: "an outstanding forward merge already answers it", at: 2, mergeOwed: true},
	} {
		pull := pr
		if tc.mergeOwed {
			pull.MergeForward = MergeForward{Head: pull.Head, Base: "main"}
		}
		s := reviewing(ReviewDecision{}, pull)
		s.Tasks[0].At = tc.at
		if tc.line != nil {
			s.Tasks[0].Line = tc.line
		}
		s.PullRequestBefore = PullRequestSnapshot{Head: pull.Head, State: pull.State}
		_, effects := Step(s, NewPullRequest(200, PullRequestEvent{Task: "a", PullRequest: pull, Cause: CauseChecks}))
		var want []PullRequestKey
		if tc.want {
			want = []PullRequestKey{{Repo: pull.Repo, Number: pull.Number}}
		}
		if got := mergeReads(effects); !slices.Equal(got, want) {
			t.Errorf("%s: read %v, want %v", tc.name, got, want)
		}
	}
}
