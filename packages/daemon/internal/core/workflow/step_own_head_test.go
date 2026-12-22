package workflow

import (
	"slices"
	"strings"
	"testing"
)

// A pass at a different stored head must hold even when the route read GitHub. That read can
// race the webhook in either direction. The step's worker, told directly under the claim its step
// works under, checks the live head first: a matching head needs no new push, a newer head can take
// another completion, and an unread PR might need the carry instructions. The owner is told nothing
// and relays nothing. A matching pull request event or a new completion at the current head
// releases the hold.
func TestAnImplementationPassWaitsForItsOwnPullRequestAtItsCommit(t *testing.T) {
	t.Parallel()
	coding := func(s *State) {
		s.Tasks[0].Line[1] = LineStep{Phase: StepPhase, Role: "coder", Claim: cCoder, Implements: true, Type: TypeImplementation}
		s.Runs[1] = run(2, "coder", cCoder, 1)
	}
	coded := Report{Key: "coder", Claim: cCoder, Role: "coder", Task: "a", Generation: 3, Serving: 3, Entry: 1,
		Commit: "h2", Verdict: VerdictPass, Summary: "coded"}
	for _, tc := range []struct {
		name   string
		start  State
		report Report
		worker string
	}{
		{"the built-in implementer", heldAt("h1"), implementerReport(), cImplementer},
		{"a plan role of the type implementation", with(heldAt("h1"), coding), coded, cCoder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held, effects := Step(tc.start, NewReport(200, tc.report))
			if at := held.Tasks[0].At; at != 2 {
				t.Fatalf("the pass at h2 on the pull request the state holds open at h1 moved task a to place %d, want it held at 2; effects %s",
					at, encoded(effects))
			}
			why, told := toldOnly(effects, tc.worker, tc.report.Role)
			if !told || !strings.Contains(why, "h1") || !strings.Contains(why, "h2") {
				t.Fatalf("the held pass emitted %s, want one pull-request-missing tell to the step's worker %s on %s naming h1 and h2, and no notice, start or refusal",
					encoded(effects), tc.worker, tc.report.Role)
			}
			if strings.Contains(why, "carry the pull request to the pushed commit") {
				t.Errorf("the held tell asks for a carry after a matching read: %s", why)
			}
			for _, want := range []string{
				"If the live head is h2, do not push again.",
				"ask the operator to restart the daemon so it reads the open pull request again",
				"If the live head is newer and contains h2",
				"complete again at the live head",
			} {
				if !strings.Contains(why, want) {
					t.Errorf("the held tell omits %q: %s", want, why)
				}
			}
			if strings.Contains(why, "GitHub did not move") {
				t.Errorf("the held tell asserts an unobserved live head: %s", why)
			}
			if strings.Contains(why, "envoy_publish") || strings.Contains(why, roleTopicPrefix) {
				t.Errorf("the held tell asks for a relay to a topic, though it reaches the worker itself: %s", why)
			}
			moved, effects := Step(held, pullRequestAt(300, heldPullRequest("h2"), true))
			if at := moved.Tasks[0].At; at != 3 || !owesPlace(effects, 3) {
				t.Fatalf("the pull request event at h2 left task a at place %d with effects %s, want it moved to 3 and the step there owed",
					at, encoded(effects))
			}
		})
	}
	t.Run("a pass at the head the state holds", func(t *testing.T) {
		t.Parallel()
		moved, effects := Step(with(heldAt("h2"), coding), NewReport(200, coded))
		if at := moved.Tasks[0].At; at != 3 || !owesPlace(effects, 3) {
			t.Fatalf("the pass at h2 on the pull request the state holds open at h2 left task a at place %d with effects %s, want it moved to 3",
				at, encoded(effects))
		}
	})
	t.Run("an unread live pull request can still be behind", func(t *testing.T) {
		t.Parallel()
		_, effects := Step(with(heldAt("h1"), coding), NewReport(200, unread(coded)))
		why, told := toldOnly(effects, cCoder, "coder")
		if !told || !strings.Contains(why, "If the live head is older and does not contain h2") ||
			!strings.Contains(why, "carry the pull request to the pushed commit") {
			t.Fatalf("the unread coder pass needs conditional instructions to the coder for a live head behind the report: %s", encoded(effects))
		}
	})
	t.Run("a custom worker reports again at the newer head", func(t *testing.T) {
		t.Parallel()
		held, effects := Step(with(heldAt("h3"), coding), NewReport(200, coded))
		why, told := toldOnly(effects, cCoder, "coder")
		if held.Tasks[0].At != 2 || !told {
			t.Fatalf("the report at h2 did not hold at place 2 with one tell to the coder's claim %s: %s", cCoder, encoded(effects))
		}
		for _, want := range []string{
			"If the live head is newer and contains h2",
			"complete again at the live head",
		} {
			if !strings.Contains(why, want) {
				t.Errorf("the coder's recovery omits %q: %s", want, why)
			}
		}
		if strings.Contains(why, "with a report") {
			t.Errorf("the coder cannot submit a handoff report: %s", why)
		}
		newer := coded
		newer.Key, newer.Commit = "coder-at-h3", "h3"
		moved, effects := Step(held, NewReport(300, newer))
		if moved.Tasks[0].At != 3 || !owesPlace(effects, 3) {
			t.Fatalf("the coder's new pass at h3 did not release the hold and owe place 3: %s", encoded(effects))
		}
	})
}

// owesPlace says whether effects owe task a's step at place its start.
func owesPlace(effects []Effect, place int64) bool {
	return slices.ContainsFunc(effects, func(e Effect) bool {
		return e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == place
	})
}

// toldOnly is the words of effects where they are one pull-request-missing tell of task a to the
// claim worker on role, and nothing else: no notice to the owner, no start, no refusal.
func toldOnly(effects []Effect, worker, role string) (string, bool) {
	if len(effects) != 1 {
		return "", false
	}
	e := effects[0]
	if e.Kind != EffectTell || e.Tell.Claim != worker || e.Tell.Role != role || e.Tell.Task != "a" ||
		!strings.HasPrefix(e.Tell.Why, "pull-request-missing: ") {
		return "", false
	}
	return e.Tell.Why, true
}
