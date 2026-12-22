package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

// servingOf is the generation a report of claim serves, as the completion route reads it (api's
// claimServes, the claim's ServingRun): the generation of the run whose task the claim's worker took,
// which stays after the core ends that run, so s's generation where s holds an open run of claim of
// that generation or a given run of claim, 0 where it holds neither.
func servingOf(s State, claim string) int64 {
	if slices.ContainsFunc(s.OpenRuns, func(u OpenRun) bool { return u.Claim == claim && u.Generation == s.Generation }) ||
		slices.ContainsFunc(s.Runs, func(u Run) bool { return u.Claim == claim && u.Given }) {
		return s.Generation
	}
	return 0
}

// heldGroupRunsOpen answers the first open run of a task that stands at a group of joined steps
// and waits (Wait not ""), which stands at no step and so holds no run open, nil for none.
func heldGroupRunsOpen(s State) error {
	for _, u := range s.OpenRuns {
		ti, found := taskIndex(s.Tasks, u.Task)
		if !found {
			continue
		}
		if t := s.Tasks[ti]; grouped(t) && t.Wait != "" && u.Generation == s.Generation {
			return fmt.Errorf("task %s waits (%s) at its group with the run of place %d (%s) open", t.ID, t.Wait, u.Place, u.Role)
		}
	}
	return nil
}

// openRunsOf is the places of the open runs of task in s, in s's order.
func openRunsOf(s State, task string) []int64 {
	var places []int64
	for _, u := range s.OpenRuns {
		if u.Task == task {
			places = append(places, u.Place)
		}
	}
	return places
}

// mergingGroupPassed is mergingGroup after its critic's and its tester's passes on m1, each serving
// its open run: the group passed, and its pass waits at the merge's attestation gate at its last
// member, the settle after it not yet run.
func mergingGroupPassed(t *testing.T) State {
	t.Helper()
	s := mergingGroup()
	critic := Report{Key: "m-critic", Claim: trClaim, Role: trCritic, Task: "m", Generation: 3, Entry: 1, Commit: "m1",
		Verdict: VerdictPass, Summary: "passes"}
	critic.Serving = servingOf(s, trClaim)
	s, _ = Step(s, NewReport(200, critic))
	s, effects := Step(s, NewReport(300, mergingTesterPass(s)))
	if m := s.Tasks[0]; m.Wait != WaitAttestation || m.At != 3 {
		t.Fatalf("m after its group passed = %+v (effects %s), want its pass held at the merge's gate at its last member", m, encoded(effects))
	}
	return s
}

// mergingTesterPass is m's tester's pass of m1, serving its open run in s.
func mergingTesterPass(s State) Report {
	return Report{Key: "m-pass", Claim: cTester, Role: Tester, Task: "m", Generation: 3, Serving: servingOf(s, cTester), Entry: 1,
		Commit: "m1", Verdict: VerdictPass, Summary: "tests pass", Body: testBody, Record: "rec-m", Version: 1, Session: "s-tester",
		Read: AttestationRead{Task: "m", Position: 3, Head: "m1", Entry: 1, Inputs: []Input{{Key: "m", Head: "m1"}}}}
}

// A group whose decision holds its task at the attestation gate stands at no step, as a single step
// held there does: the settle after the decision ends every member's run, the pass's (held at its
// last member) and the attested return's (held at its first).
//
// The fault it catches is a member that stands while its task waits, under which the run of the
// member the task stands at stays open, its claim still serves, and a member's report sent again
// reaches the group.
func TestEveryMemberRunEndsAtTheSettleOnceItsGroupIsHeld(t *testing.T) {
	t.Parallel()
	t.Run("a pass held at the merge's gate", func(t *testing.T) {
		after, effects := Step(mergingGroupPassed(t), NewSettle(400))
		if open := openRunsOf(after, "m"); len(open) != 0 {
			t.Fatalf("m's runs open after the settle = %v (effects %s), want none: its group is held at the gate", open, encoded(effects))
		}
	})
	t.Run("an attested return held for attestation", func(t *testing.T) {
		attest := with(attesting(), func(s *State) {
			s.Tasks[2].Line = []LineStep{
				{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
				{Phase: StepPhase, Role: trCritic, Claim: trClaim, Attests: true, Type: TypeReview, Together: true},
			}
			s.Runs = append(s.Runs, Run{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Given: true})
			s.OpenRuns = []OpenRun{
				{Task: "c", Place: 1, Role: Tester, Claim: cTester, Entry: 1, Generation: 3},
				{Task: "c", Place: 2, Role: trCritic, Claim: trClaim, Entry: 1, Generation: 3},
			}
		})
		attest, _ = Step(attest, NewReport(200, cReport(nil)))
		criticFails := cReport(func(r *Report) {
			cFail(r)
			r.Key, r.Claim, r.Role, r.FailedTasks = "critic-fail", trClaim, trCritic, []string{"a"}
			r.Body, r.Record, r.Version = "", "", 0
			r.Read.Position = 2
		})
		attest, effects := Step(attest, NewReport(300, criticFails))
		if c := attest.Tasks[2]; c.Wait != WaitAttestation {
			t.Fatalf("c after its critic failed a = %+v (effects %s), want it held for attestation", c, encoded(effects))
		}
		after, effects := Step(attest, NewSettle(400))
		if open := openRunsOf(after, "c"); len(open) != 0 {
			t.Fatalf("c's runs open after the settle = %v (effects %s), want none: its group's return is held for attestation", open, encoded(effects))
		}
	})
}

// A member's report sent again once its group's decision is held, and the settle ended its run,
// serves no run, and changes no task and spends no key: naming no run, or naming, as the route
// gives it for a claim whose worker took its task (servingOf), the generation of the run the settle
// ended, it is refused HANDOFF_NO_RUN, in words that tell its agent to end its turn. The control is
// the same report before the group decides, which the group takes as its member's.
func TestAResentMemberReportOfAHeldGroupIsRefusedUnspent(t *testing.T) {
	t.Parallel()
	settled, _ := Step(mergingGroupPassed(t), NewSettle(400))
	for _, serving := range []int64{0, settled.Generation} {
		again := mergingTesterPass(settled)
		again.Key, again.Serving = "m-pass-again", serving
		after, effects := Step(settled, NewReport(500, again))
		answered := slices.ContainsFunc(effects, func(f Effect) bool { return f.Kind == EffectRefuse && f.Refuse.Code == "HANDOFF_NO_RUN" })
		if serving != 0 {
			answered = len(effects) == 1 && effects[0].Kind == EffectRefuse && effects[0].Refuse.Status == 409 &&
				effects[0].Refuse.Code == "HANDOFF_NO_RUN" && effects[0].Refuse.Words == lateMemberRefusedWords(settled.Issue, "m", Tester)
		}
		if !answered || !reflect.DeepEqual(after.Tasks, settled.Tasks) || !reflect.DeepEqual(after.Rows, settled.Rows) {
			t.Fatalf("the tester's report sent again at the held group, serving %d = effects %s, tasks %+v; want it refused HANDOFF_NO_RUN and no task or row changed",
				serving, encoded(effects), after.Tasks)
		}
		if slices.ContainsFunc(after.Applied, func(a Applied) bool { return a.Key == "m-pass-again" }) {
			t.Fatalf("the late report's key was spent, serving %d: %+v", serving, after.Applied)
		}
	}

	before := mergingGroup()
	taken, effects := Step(before, NewReport(200, mergingTesterPass(before)))
	if m := taken.Tasks[0]; m.At != 2 || m.Wait != "" || !slices.Equal(m.GroupTaken, []int64{3}) {
		t.Fatalf("m after its tester's report before the group decided = %+v (effects %s), want the group to take it as its member's", m, encoded(effects))
	}
}

// The fault planted: a member's run left open while its group is held at the gate. The check names
// it, so the check can fail, and the settle ends the planted runs, so the state does not last.
func TestAMemberRunLeftOpenWhileItsGroupIsHeldDoesNotLast(t *testing.T) {
	t.Parallel()
	planted := with(mergingGroup(), func(s *State) {
		s.Tasks[0].At, s.Tasks[0].Wait = 3, WaitAttestation
	})
	if err := heldGroupRunsOpen(planted); err == nil {
		t.Fatal("the check passed a held group with its members' runs open: it cannot fail")
	}
	after, effects := Step(planted, NewSettle(400))
	if err := heldGroupRunsOpen(after); err != nil {
		t.Fatalf("after the settle: %v (effects %s)", err, encoded(effects))
	}
}
