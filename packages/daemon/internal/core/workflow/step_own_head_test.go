package workflow

import (
	"slices"
	"strings"
	"testing"
)

// A pass at a different stored head must hold even when the route read GitHub. That read can
// race the webhook in either direction. The owner checks the live head first: a matching
// head needs no new push, a newer head can take another completion, and an unread PR
// might need the carry instructions. A matching pull request event or a new completion
// at the current head releases the hold.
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
	}{
		{"the built-in implementer", heldAt("h1"), implementerReport()},
		{"a plan role of the type implementation", with(heldAt("h1"), coding), coded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held, effects := Step(tc.start, NewReport(200, tc.report))
			if at := held.Tasks[0].At; at != 2 {
				t.Fatalf("the pass at h2 on the pull request the state holds open at h1 moved task a to place %d, want it held at 2; effects %s",
					at, encoded(effects))
			}
			told := slices.IndexFunc(effects, func(e Effect) bool {
				return e.Kind == EffectNotice && e.Notice.Kind == NoticePullRequestMissing && e.Notice.To == owner &&
					e.Notice.Task == "a" && e.Notice.Place == 2 && strings.Contains(e.Notice.Why, "h1") && strings.Contains(e.Notice.Why, "h2")
			})
			if kinds := effectKinds(effects); told < 0 || len(kinds) != 1 {
				t.Fatalf("the held pass emitted %s, want one pull-request-missing notice to the owner naming h1 and h2, and no start or refusal",
					encoded(effects))
			}
			why := effects[told].Notice.Why
			if strings.Contains(why, "carry the pull request to the pushed commit") {
				t.Errorf("the held notice asks for a carry after a matching read: %s", why)
			}
			for _, want := range []string{
				"If the live head is h2, do not push again.",
				"ask the operator to restart the daemon so it reads the open pull request again",
				"If the live head is newer and contains h2",
			} {
				if !strings.Contains(why, want) {
					t.Errorf("the held notice omits %q: %s", want, why)
				}
			}
			if strings.Contains(why, "GitHub did not move") {
				t.Errorf("the held notice asserts an unobserved live head: %s", why)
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
		if len(effects) != 1 || effects[0].Notice.Kind != NoticePullRequestMissing ||
			!strings.Contains(effects[0].Notice.Why, "If the live head is older and does not contain h2") ||
			!strings.Contains(effects[0].Notice.Why, "carry the pull request to the pushed commit") {
			t.Fatalf("the unread coder pass needs conditional instructions for a live head behind the report: %s", encoded(effects))
		}
	})
	t.Run("a custom worker reports again at the newer head", func(t *testing.T) {
		t.Parallel()
		held, effects := Step(with(heldAt("h3"), coding), NewReport(200, coded))
		if held.Tasks[0].At != 2 || len(effects) != 1 || effects[0].Notice.Kind != NoticePullRequestMissing {
			t.Fatalf("the report at h2 did not hold at place 2 with one notice: %s", encoded(effects))
		}
		why := effects[0].Notice.Why
		for _, want := range []string{
			"notifications.role.LEG-7/coder",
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
