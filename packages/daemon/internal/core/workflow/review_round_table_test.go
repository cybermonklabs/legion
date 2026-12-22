package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const msRoundC = "effect open round subject=L-7/c/reviewer/round"

func msNoRound(t *testing.T, effects []Effect) {
	t.Helper()
	if slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectOpen && e.Open.Kind == "round" }) {
		t.Errorf("the step asked for a round: %+v", effects)
	}
}

func TestRoundTable(t *testing.T) {
	t.Parallel()
	linked := []PullRequest{msLinkedRejected}
	linkedOnly := msIntegration(PullRequestOpen, ReviewDecision{}, linked)
	linkedOnly.PullRequest = PullRequest{}
	linkedStuck := with(linkedOnly, func(s *State) { s.Rows[0].Decision.Stuck = []string{"undecided@c1"} })
	open := msIntegration(PullRequestOpen, ReviewDecision{}, nil)
	open.PullRequest = PullRequest{}
	otherHead := msIntegration(PullRequestOpen, ReviewDecision{}, nil)
	otherHead.PullRequest.Head = "c2"
	owed := msIntegration(PullRequestOpen, ReviewDecision{}, nil)
	owed.PullRequest = PullRequest{}
	owed.Owed = []Owed{{Effect: 9, Claim: "v", Task: "c", Place: 1, Role: Reviewer, Entry: 2}}
	for _, c := range []struct {
		name    string
		start   State
		verdict string
		want    []string
		check   func(t *testing.T, got State, effects []Effect)
	}{
		{name: "a_linked_rejection_cannot_decide_without_an_own_pull_request", start: linkedOnly, verdict: VerdictPass,
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read", "effect notice", "effect owe_task task=c place=1", "effect open"}},
		{name: "a_stuck_mark_cannot_turn_a_linked_rejection_into_a_decision", start: linkedStuck, verdict: VerdictPass,
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read", "effect notice", "effect owe_task task=c place=1", "effect open"}},
		{name: "completion_with_no_own_pull_request_opens_the_round", start: open, verdict: VerdictPass,
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read", msRoundC},
			check: func(t *testing.T, got State, effects []Effect) {
				if len(effects) == 0 {
					t.Fatalf("the step emitted nothing; want a round open")
				}
				r := effects[len(effects)-1]
				if want := (core.Open{Kind: "round", Subject: "L-7/c/reviewer/round", Episode: int64(r.ID),
					Owner: "L-1/architect", WorkLimit: core.StartBound}); r.Open != want || got.Tasks[1].Round != want.Episode {
					t.Errorf("the round asks %+v with episode %d in state; want %+v", r.Open, got.Tasks[1].Round, want)
				}
			}},
		{name: "completion_at_another_head_is_refused", start: otherHead, verdict: VerdictPass,
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "effect refuse 409 REVIEW_HEAD_MOVED"},
			check: func(t *testing.T, _ State, effects []Effect) { msNoRound(t, effects) }},
		{name: "control_approved_moves_on", start: msIntegration(PullRequestOpen, ReviewDecision{}, nil), verdict: VerdictPass,
			check: func(t *testing.T, got State, effects []Effect) {
				msNoRound(t, effects)
				if c := got.Tasks[1]; c.Wait != WaitAttestation ||
					!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectEndStep && e.Step.Result == ResultPassed }) {
					t.Errorf("c is %+v with effects %+v; want its pass held at the merge's gate", c, effects)
				}
			}},
		{name: "control_rejected_returns", start: msIntegration(PullRequestOpen, ReviewDecision{}, linked), verdict: VerdictFail,
			check: func(t *testing.T, got State, effects []Effect) {
				msNoRound(t, effects)
				if a := got.Tasks[0]; a.State != TaskRunning || a.Pass != 1 {
					t.Errorf("a is %+v; want it returned", a)
				}
			}},
		{name: "control_task_owed_again", start: owed, verdict: VerdictPass,
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "effect refuse 409 HANDOFF_RUN_SUPERSEDED"},
			check: func(t *testing.T, _ State, effects []Effect) { msNoRound(t, effects) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewReport(200, msReviewerReport("c", "c1", "rev-1", c.verdict)))
			if dump := mergedStandsDump(got, effects); c.want != nil && !slices.Equal(dump, c.want) {
				t.Errorf("the step answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.want, "\n  "))
			}
			if c.check != nil {
				c.check(t, got, effects)
			}
		})
	}
}

func TestRoundCopyControls(t *testing.T) {
	t.Parallel()
	base := func(linked []PullRequest, owed []Owed) *stepping {
		s := msBase()
		s.MovedAt = 0
		s.PullRequest = msOwnPull(PullRequestOpen, "c", "c1")
		s.Tasks = []Task{msATask(PullRequestOpen), msCIntegration()}
		s.Runs = []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}}
		s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer}}
		s.Linked, s.Owed = linked, owed
		return &stepping{s: s, at: 200}
	}
	worked := StepRecord{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Entry: 1}
	for _, c := range []struct {
		name  string
		st    *stepping
		kinds []EffectKind
	}{
		{name: "openCase", st: base(nil, nil), kinds: []EffectKind{EffectOpen}},
		{name: "linkedRejectionDoesNotDecide", st: base([]PullRequest{msLinkedRejected}, nil), kinds: []EffectKind{EffectOpen}},
		{name: "owedCase", st: base(nil, []Owed{{Effect: 7, Claim: "v", Task: "c"}}), kinds: []EffectKind{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.st.settleRound(1, Row{Task: "c", Place: 1, Role: Reviewer}, byCompletion, 200, Handoff{}, Notice{}, worked, 0)
			if kinds := effectKindsOf(c.st.effects); !slices.Equal(kinds, c.kinds) {
				t.Fatalf("settleRound emitted %v, want %v", kinds, c.kinds)
			}
			if n := len(c.st.effects); n > 0 {
				e := c.st.effects[n-1]
				if want := (core.Open{Kind: "round", Subject: "L-7/c/reviewer/round", Episode: int64(e.ID),
					Owner: "L-1/architect", WorkLimit: core.StartBound}); e.Open != want {
					t.Errorf("the round asks %+v, want %+v", e.Open, want)
				}
			}
		})
	}
}

func TestRoundHeadGap(t *testing.T) {
	t.Parallel()
	start := with(rGap(0, ReviewDecision{}), func(s *State) { s.PullRequest = PullRequest{} })
	_, effects := Step(start, NewReport(200, rGapReport()))
	if kinds := effectKindsOf(effects); !slices.Equal(kinds, []EffectKind{EffectOpen, EffectReadInputs, EffectMoot, EffectJoin}) {
		t.Fatalf("the step emitted %v, want [open read_attestations moot join]", kinds)
	}
	if m := effects[2].Moot; m != (core.Moot{Kind: "round", Subject: "LEG-7/d/reviewer/round", Episode: int64(effects[0].ID), By: core.NoLongerWanted}) {
		t.Errorf("the rejoin moots %+v; want d's round episode %d", m, effects[0].ID)
	}
	if o := effects[0].Open; o != (core.Open{Kind: "round", Subject: "LEG-7/d/reviewer/round", Episode: int64(effects[0].ID),
		Owner: owner, WorkLimit: core.StartBound}) {
		t.Errorf("the round opens %+v; want d's episode owed by the architect with the start limit", o)
	}
}

func TestAMergeStateReadDoesNotSettleAReviewHeldForVerification(t *testing.T) {
	t.Parallel()
	start := verifyingRunningState(TaskVerifying)
	start.PullRequest = PullRequest{Task: "r", Repo: "o/r", Number: 31, State: PullRequestOpen, Head: "r1"}
	held, _ := Step(start, NewSettle(400))
	if held.Tasks[1].Wait != WaitVerifying {
		t.Fatalf("setup did not hold the reviewer for verification: %+v", held.Tasks[1])
	}
	pull := PullRequest{Task: "r", Repo: "o/r", Number: 31, State: PullRequestOpen, Head: "r1",
		Mergeability: MergeabilityMergeable, MergeState: MergeStateClean}
	read := NewPullRequest(500, PullRequestEvent{Task: "r", Cause: CauseMergeState, PullRequest: pull})
	told := func(effects []Effect) bool {
		return slices.ContainsFunc(effects, func(e Effect) bool {
			return e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck && e.Notice.Task == "r"
		})
	}
	_, effects := Step(start, read)
	if !told(effects) {
		t.Fatalf("the same read before the hold did not tell the owner about the undecided review: %+v", effects)
	}
	got, effects := Step(held, read)
	if told(effects) || got.Tasks[1].Wait != WaitVerifying {
		t.Errorf("the merge-state read settled a held review: task %+v, effects %+v", got.Tasks[1], effects)
	}
}
