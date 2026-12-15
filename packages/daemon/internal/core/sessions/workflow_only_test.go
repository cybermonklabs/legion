package sessions_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// An issue's agent starts only while its issue is in the workflow, whoever wants it (INFRA-3570 plan
// item 7; INFRA-6532 R9 relaunch_only_desired). The retro (Dispatch status retro) and the production
// check (R22, before done) both run in the workflow, so their wants of a closed issue, or of an issue
// the core has no facts of, start nothing.
func TestRetroAndCheckStartOnlyInTheWorkflow(t *testing.T) {
	t.Parallel()
	issue := func(at core.Time, status sessions.Status) sessions.Event {
		return sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: "I", Status: status, Rank: 1, Owners: []string{"arch"}})
	}
	starts := func(events []sessions.Event) []sessions.StartSession {
		l := sessions.Defaults()
		var s sessions.State
		var out []sessions.StartSession
		for _, e := range events {
			var fx []sessions.Effect
			s, fx = sessions.Step(l, s, e)
			for _, x := range fx {
				if x.Kind == sessions.EffectStartSession {
					out = append(out, x.StartSession)
				}
			}
		}
		return out
	}
	for _, reason := range []string{sessions.ReasonRetro, sessions.ReasonCheck} {
		want := sessions.NewDesired(3, sessions.Desired{Agent: "w", Issue: "I", NoPlugin: true,
			Wants: []sessions.Want{{Reason: reason, Ref: "I"}}})
		t.Run("control: the "+reason+" of an issue in the workflow starts", func(t *testing.T) {
			t.Parallel()
			got := starts([]sessions.Event{issue(1, sessions.Workflow), sessions.NewAdmitted(2, "I", 7), want})
			if len(got) != 1 || got[0].Agent != "w" {
				t.Fatalf("the steps start %+v, want the agent w", got)
			}
		})
		t.Run("the "+reason+" of a closed issue starts nothing", func(t *testing.T) {
			t.Parallel()
			if got := starts([]sessions.Event{issue(1, sessions.Workflow), issue(2, sessions.Closed), want}); len(got) != 0 {
				t.Errorf("the steps start %+v for a closed issue", got)
			}
		})
		t.Run("the "+reason+" of an issue with no facts starts nothing", func(t *testing.T) {
			t.Parallel()
			if got := starts([]sessions.Event{want}); len(got) != 0 {
				t.Errorf("the steps start %+v for an issue the core has no facts of", got)
			}
		})
	}
}
