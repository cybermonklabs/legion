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
	// (ii-b): no decision anywhere, and no pull request of c's to decide: the round stays open.
	open := msIntegration(PullRequestOpen, ReviewDecision{}, nil)
	open.PullRequest = PullRequest{}
	// (ii-c): c's own pull request moved to c2 after the reviewer approved c1.
	otherHead := msIntegration(PullRequestOpen, msDecision(DecisionApproved, "c1"), nil)
	otherHead.PullRequest.Head = "c2"
	// A task still owed: c's reviewer is owed again on a later entry, whose run the record does not hold. The
	// report of the run of entry 1 is superseded by that owed start and refused HANDOFF_RUN_SUPERSEDED before any
	// round is judged; settleRound's own guard on a still-owed task is TestRoundCopyControls' owedCase.
	owed := msIntegration(PullRequestOpen, ReviewDecision{}, nil)
	owed.PullRequest = PullRequest{}
	owed.Owed = []Owed{{Effect: 9, Claim: "v", Task: "c", Place: 1, Role: Reviewer, Entry: 2}}
	linkedUndecidedWant := []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
		"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read",
		"told linked-rejection-undecided L-7:3:c:1:1:o/r#13:l1", "effect " + msLinkedUndecided, msRoundC}
	report := NewReport(200, msReviewerReport("c", "c1", "rev-1"))
	for _, c := range []struct {
		name  string
		start State
		want  []string
		check func(t *testing.T, got State, effects []Effect)
	}{
		// (ii-a), ProgressProof's state: a linked pull request requests changes while c's own row holds no
		// decision: the reviewer is told the request names no task, and the round is asked for.
		{name: "ii_a_linked_rejection_own_undecided", start: msIntegration(PullRequestOpen, ReviewDecision{}, linked),
			want: linkedUndecidedWant},
		{name: "ii_a_control_a_stuck_mark_is_not_a_decision_for_linked_rejection",
			start: msIntegration(PullRequestOpen, ReviewDecision{Stuck: []string{"undecided@c1"}}, linked),
			want:  linkedUndecidedWant},
		{name: "ii_b_open_round", start: open,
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
		{name: "ii_c_stuck_at_another_head", start: otherHead,
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "evidence a<-c read", "effect notice", msRoundC},
			check: func(t *testing.T, _ State, effects []Effect) {
				if len(effects) == 0 || effects[0].Notice.Kind != NoticeReviewStuck || !strings.Contains(effects[0].Notice.Why, "does not approve head c2") {
					t.Errorf("the effects are %+v, want first the review-stuck notice of the approval set aside", effects)
				}
			}},
		// Controls: an approval that moves, a rejection that returns, and a task still owed ask for none.
		{name: "control_approved_moves_on", start: msIntegration(PullRequestOpen, msDecision(DecisionApproved, "c1"), nil),
			check: func(t *testing.T, got State, effects []Effect) {
				msNoRound(t, effects)
				if c := got.Tasks[1]; c.Wait != WaitAttestation ||
					!slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectEndStep && e.Step.Result == ResultPassed }) {
					t.Errorf("c is %+v with effects %+v; want its pass held at the merge's gate", c, effects)
				}
			}},
		{name: "control_rejected_returns", start: msIntegration(PullRequestOpen, msDecision(DecisionApproved, "c1"), linked),
			check: func(t *testing.T, got State, effects []Effect) {
				msNoRound(t, effects)
				if a := got.Tasks[0]; a.State != TaskRunning || a.Pass != 1 {
					t.Errorf("a is %+v; want it returned", a)
				}
			}},
		{name: "control_task_owed_again", start: owed,
			want: []string{"task a: at=1 state=passed wait= pass=0 pull=open joinAttempt=0",
				"task c: at=1 state=running wait= pass=0 pull=open joinAttempt=1", "effect refuse 409 HANDOFF_RUN_SUPERSEDED"},
			check: func(t *testing.T, _ State, effects []Effect) { msNoRound(t, effects) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, report)
			if dump := mergedStandsDump(got, effects); c.want != nil && !slices.Equal(dump, c.want) {
				t.Errorf("the step answered\n  %s\nwant\n  %s", strings.Join(dump, "\n  "), strings.Join(c.want, "\n  "))
			}
			if c.check != nil {
				c.check(t, got, effects)
			}
		})
	}
}

// The copy's Faults/SilentRound.lean controls (its theorem controls): settleRound
// itself, on its openCase, undecidedCase and owedCase steppings, with the reviewer's run c/1 entry 1 as worked.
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
		{name: "undecidedCase", st: base([]PullRequest{msLinkedRejected}, nil), kinds: []EffectKind{EffectRoleMessage, EffectOpen}},
		{name: "owedCase", st: base(nil, []Owed{{Effect: 7, Claim: "v", Task: "c"}}), kinds: []EffectKind{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.st.settleRound(1, Row{Task: "c", Place: 1, Role: Reviewer}, byCompletion, 200, Handoff{}, Notice{}, worked)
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
			if c.name == "undecidedCase" && c.st.effects[0].Message.Role != Reviewer {
				t.Errorf("the linked rejection's message role is %q, want %q", c.st.effects[0].Message.Role, Reviewer)
			}
		})
	}
}

// The copy's Proofs.lean valid_report_advances_coverage_26 and _27 (0c7a203b): a reviewer's approval, or its
// request for changes, whose input attestation does not hold (input a passed at h1, the decision at h2, the report
// at h1) asks for the round, then the settle asks a's read and rejoins d.
func TestRoundHeadGap(t *testing.T) {
	t.Parallel()
	gap := func(d ReviewDecision) State {
		return State{Issue: "L-7", Tree: "L-1", Generation: 3, Owner: "L-1/architect", Attests: true,
			PullRequest: PullRequest{State: PullRequestOpen, Head: "h2", MergeState: MergeStateClean},
			Tasks: []Task{
				{ID: "a", At: 1, State: TaskPassed, PassedHead: "h1", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: "i", Implements: true}}},
				{ID: "d", At: 1, State: TaskRunning, Needs: []string{"a"}, Line: []LineStep{{Phase: Reviewing, Role: Reviewer, Claim: "v", Attests: true}}},
			},
			Runs: []Run{{Task: "a", Place: 1, Role: Implementer, Claim: "i", Entry: 1, Given: true},
				{Task: "d", Place: 1, Role: Reviewer, Claim: "v", Entry: 1, Given: true}},
			Rows: []Row{{Task: "d", Place: 1, Role: Reviewer, Decision: d}}}
	}
	report := Report{Key: "reviewer-1", Claim: "v", Role: Reviewer, Task: "d", Generation: 3, Serving: 3, Entry: 1, Commit: "h1",
		Body: "{}", Record: "rec", Version: 1, Session: "s"}
	for _, c := range []struct {
		name string
		d    ReviewDecision
	}{
		{name: "coverage_26_approval", d: ReviewDecision{State: DecisionApproved, Head: "h2"}},
		{name: "coverage_27_rejection", d: ReviewDecision{State: DecisionChangesRequested, Head: "h2", Body: "fix"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, effects := Step(gap(c.d), NewReport(200, report))
			// The completion opens d's round, and the settle's rejoin of d moots it before the join
			// (INFRA-6532 R7, revised 2026-12-19; the copy's rejoinAttester).
			if kinds := effectKindsOf(effects); !slices.Equal(kinds, []EffectKind{EffectOpen, EffectReadInputs, EffectMoot, EffectJoin}) {
				t.Fatalf("the step emitted %v, want [open read_attestations moot join]", kinds)
			}
			if m := effects[2].Moot; m != (core.Moot{Kind: "round", Subject: "L-7/d/reviewer/round", Episode: int64(effects[0].ID), By: core.NoLongerWanted}) {
				t.Errorf("the rejoin moots %+v; want d's round episode %d", m, effects[0].ID)
			}
			if o := effects[0].Open; o != (core.Open{Kind: "round", Subject: "L-7/d/reviewer/round", Episode: int64(effects[0].ID),
				Owner: "L-1/architect", WorkLimit: core.StartBound}) {
				t.Errorf("the round opens %+v; want d's episode owed by the architect with the start limit", o)
			}
		})
	}
}
