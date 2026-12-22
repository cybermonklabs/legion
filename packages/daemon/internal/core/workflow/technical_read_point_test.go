package workflow

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const technicalReadPointSubject = "LEG-7/a/4/technical-read"

func technicalReadPointState() State {
	return with(trReviewed(trConflicting(), 7), func(s *State) {
		s.Rows[3].Decision.Deferred = trDeferred()
		s.Rows[3].Decision.Deferred.Episode = 7
		s.TechnicalReadPull = s.PullRequest
		s.TechnicalReads = []WorkPoint{{Kind: "technical_read", Subject: technicalReadPointSubject, Episode: 7}}
	})
}

func TestTechnicalReadPointExpiresTheMatchingReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*State)
		notice bool
	}{
		{name: "waiting for GitHub", notice: true},
		{name: "a linked wait still names the reason of the task's own round", notice: true, change: func(s *State) {
			s.TechnicalReadPull.Number, s.Rows[3].Decision.Deferred.Number = 43, 43
		}},
		{name: "merge forward owes the answer", change: func(s *State) {
			s.TechnicalReadPull.MergeForward = MergeForward{Head: "h2", Role: Implementer, Phase: Reviewing}
		}},
		{name: "pull request moved", change: func(s *State) { s.TechnicalReadPull.Head = "h3" }},
		{name: "handoff changed", change: func(s *State) { s.Rows[3].Version++ }},
		{name: "task departed", change: func(s *State) { s.Tasks = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := technicalReadPointState()
			if tc.change != nil {
				tc.change(&s)
			}
			e := NewWorkPoint(1_800_200, "technical_read", technicalReadPointSubject, 7)
			next, effects := Step(s, e)
			if next.Rows[3].Decision.Deferred != (DeferredStuck{}) {
				t.Fatalf("the point did not clear its wait: %+v", next.Rows[3].Decision.Deferred)
			}
			want := []Effect{{ID: 8, Kind: EffectMoot, Moot: core.Moot{Kind: "technical_read", Subject: technicalReadPointSubject,
				Episode: 7, By: core.NoLongerWanted}}}
			if tc.notice {
				want = append(want, Effect{ID: 9, Kind: EffectNotice, Notice: Notice{To: owner, Kind: NoticeReviewStuck,
					Task: "a", Place: 4, Role: Reviewer, Phase: Reviewing, Summary: "the wait for a merge-state answer expired",
					Why:   "the reviewer has not recorded a verdict on pull request acme/widgets#42: complete the review with approve or changes and commit h2 through handoff_complete; GitHub reviews do not decide the round",
					Topic: reviewerTopic}})
			}
			if !reflect.DeepEqual(effects, want) {
				t.Fatalf("the point emitted %s, want %s", encoded(effects), encoded(want))
			}
			if replay, effects := Step(next, e); len(effects) != 0 || !reflect.DeepEqual(replay, next) {
				t.Fatalf("the point acted twice: %s", encoded(effects))
			}
		})
	}
}

func TestTechnicalReadExpiryTellsAnUndecidedHeadOnce(t *testing.T) {
	t.Parallel()
	const at core.Time = 1_800_200
	expired, effects := Step(technicalReadPointState(), NewWorkPoint(at, "technical_read", technicalReadPointSubject, 7))
	if !slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectNotice && f.Notice.Kind == NoticeReviewStuck &&
			f.Notice.Summary == "the wait for a merge-state answer expired"
	}) {
		t.Fatalf("expiry did not tell the owner: %s", encoded(effects))
	}

	answer := expired.PullRequest
	answer.ConflictingHead = ""
	answer.MergeState, answer.Mergeability = MergeStateBlocked, MergeabilityMergeable
	answer.HeadChecks, answer.ReviewRequestsRead = HeadChecksRunning, true
	answer.StateReadAt, answer.EvidenceReadAt = at+1, at+1
	answered, effects := Step(expired, NewPullRequest(at+1, PullRequestEvent{Task: "a", Cause: CauseMergeState, PullRequest: answer}))
	if len(effects) != 0 {
		t.Errorf("a merge-state answer with the same undecided head repeated the notice: %s", encoded(effects))
	}
	if got := expired.Rows[3].Decision.Stuck; !slices.Equal(got, []string{"undecided@h2"}) {
		t.Errorf("expiry recorded %v, want [undecided@h2]", got)
	}

	// An approval while checks run leaves the round open for a different finding on the same head.
	approved, _ := Step(answered, NewPullRequest(at+2, PullRequestEvent{Task: "a", Cause: CauseReview, PullRequest: answer,
		Review: Review{Repo: answer.Repo, Number: answer.Number, ID: 1, Head: answer.Head,
			State: DecisionApproved, CanWrite: true, Submitted: at + 2}}))
	if got := approved.Rows[3].Decision.State; got != DecisionApproved {
		t.Fatalf("the control's review did not approve the head: decision = %q", got)
	}
	answer.HeadChecks, answer.Checks, answer.ReviewRequests = HeadChecksConcluded, headChecksLine, 1
	answer.StateReadAt, answer.EvidenceReadAt = at+3, at+3
	held, effects := Step(approved, NewPullRequest(at+3, PullRequestEvent{Task: "a", Cause: CauseMergeState, PullRequest: answer}))
	if !slices.ContainsFunc(effects, func(f Effect) bool {
		return f.Kind == EffectNotice && f.Notice.Kind == NoticeReviewStuck && f.Notice.Summary == byMergeState
	}) {
		t.Errorf("a distinct merge hold on the same head did not tell the owner: %s", encoded(effects))
	}
	if d := held.Rows[3].Decision; d.ToldHead != "h2" || !slices.Equal(d.Told, []StuckTold{{Hold: "review-requested"}}) {
		t.Errorf("the distinct merge hold recorded %q %v, want h2 and review-requested", d.ToldHead, d.Told)
	}
}

func TestTechnicalReadPointLeavesAValidHeldWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*State)
	}{
		{"held at review", func(s *State) { s.Tasks[0].State = TaskHeld }},
		{"serial testing", func(s *State) { s.Tasks[0].At = 3 }},
		{"lingering", func(s *State) { s.Lingers = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := technicalReadPointState()
			tc.change(&s)
			next, effects := Step(s, NewWorkPoint(1_800_200, "technical_read", technicalReadPointSubject, 7))
			if len(effects) != 0 || !reflect.DeepEqual(next, s) {
				t.Fatalf("the point disturbed the wait: %s (%s)", encoded(next.Rows[3]), encoded(effects))
			}
		})
	}
}

func TestStaleTechnicalReadPointDoesNotTouchNewerHandoff(t *testing.T) {
	t.Parallel()
	s := technicalReadPointState()
	for _, point := range []Event{
		NewWorkPoint(1_800_200, "technical_read", technicalReadPointSubject, 6),
		NewWorkPoint(1_800_200, "technical_read", "LEG-7/a/3/technical-read", 7),
		NewWorkPoint(1_800_200, "technical_read", "LEG-7/b/4/technical-read", 7),
	} {
		if next, effects := Step(s, point); len(effects) != 0 || !reflect.DeepEqual(next, s) {
			t.Fatalf("the stale point %+v disturbed the newer wait: %s", point.Point, encoded(effects))
		}
	}
}

func TestAHeadMoveInvalidatesATechnicalReadDuringSerialTesting(t *testing.T) {
	t.Parallel()
	s := technicalReadPointState()
	s.Tasks[0].At = 3
	pr := s.PullRequest
	pr.Head = "h3"
	next, effects := Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", Cause: CausePush, PullRequest: pr}))
	if next.Rows[3].Decision.Deferred != (DeferredStuck{}) {
		t.Fatalf("the head move left the old wait in serial testing: %+v", next.Rows[3].Decision.Deferred)
	}
	want := []Effect{{ID: 8, Kind: EffectMoot, Moot: core.Moot{Kind: "technical_read", Subject: technicalReadPointSubject,
		Episode: 7, By: core.NoLongerWanted}}}
	if !reflect.DeepEqual(effects, want) {
		t.Fatalf("the head move emitted %s, want %s", encoded(effects), encoded(want))
	}
}

func TestCIObservationOfAnotherHeadDoesNotInvalidateATechnicalRead(t *testing.T) {
	t.Parallel()
	s := technicalReadPointState()
	s.PullRequestBefore = PullRequestSnapshot{Head: "h2", State: PullRequestOpen}
	pr := s.PullRequest
	pr.Head = "h3"
	next, effects := Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", Cause: CauseChecks, PullRequest: pr}))
	if got := next.Rows[3].Decision.Deferred; got != s.Rows[3].Decision.Deferred {
		t.Fatalf("the CI observation changed the wait at the stored head: %+v (%+v)", got, effects)
	}
	for _, f := range effects {
		if f.Kind == EffectMoot && f.Moot.Kind == "technical_read" {
			t.Fatalf("the CI observation withdrew a wait on the recorded head: %+v", f)
		}
	}
}

func TestDecisiveMergeStateClosesTheTechnicalReadAsAnswered(t *testing.T) {
	t.Parallel()
	s := technicalReadPointState()
	pr := s.PullRequest
	pr.Mergeability = MergeabilityMergeable
	next, effects := Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", Cause: CauseMergeState, PullRequest: pr}))
	if next.Rows[3].Decision.Deferred != (DeferredStuck{}) || len(next.TechnicalReads) != 0 {
		t.Fatalf("the merge-state answer did not end the wait: %+v", next.Rows[3].Decision.Deferred)
	}
	want := Effect{ID: 8, Kind: EffectClose, Close: core.Close{Kind: "technical_read", Subject: technicalReadPointSubject,
		Episode: 7, Outcome: core.Answered}}
	if len(effects) == 0 || !reflect.DeepEqual(effects[0], want) {
		t.Fatalf("the decisive read emitted %s, want the answered close first: %s", encoded(effects), encoded(want))
	}
}

func TestOnlyTheMatchingMergeStateAnswerEndsATechnicalRead(t *testing.T) {
	t.Parallel()
	s := technicalReadPointState()
	s.PullRequest.Mergeability = MergeabilityMergeable
	other := s.PullRequest
	other.Number++
	s.Linked = []PullRequest{other}
	next, _ := Step(s, NewPullRequest(300, PullRequestEvent{Task: "a", Cause: CauseMergeState, PullRequest: other}))
	if next.Rows[3].Decision.Deferred != s.Rows[3].Decision.Deferred {
		t.Fatal("a linked pull request's answer ended the wait on the task's own pull request")
	}
	for _, tc := range []struct {
		name    string
		at      int64
		held    bool
		lingers bool
	}{
		{name: "held", at: 4, held: true},
		{name: "serial testing", at: 3},
		{name: "lingering", at: 4, lingers: true},
	} {
		held := s
		held.Tasks = slices.Clone(s.Tasks)
		held.Tasks[0].At, held.Lingers = tc.at, tc.lingers
		if tc.held {
			held.Tasks[0].State = TaskHeld
		}
		next, effects := Step(held, NewPullRequest(300, PullRequestEvent{Task: "a", Cause: CauseMergeState, PullRequest: s.PullRequest}))
		if next.Rows[3].Decision.Deferred != (DeferredStuck{}) || len(effects) != 1 || effects[0].Kind != EffectClose || effects[0].Close.Outcome != core.Answered {
			t.Errorf("%s: matching answer left wait %+v and emitted %+v, want only an answered close", tc.name, next.Rows[3].Decision.Deferred, effects)
		}
	}
}
