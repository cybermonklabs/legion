package workflow

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const ownArchitect = "LEG-7/architect"

func TestOwnersRetro(t *testing.T) {
	t.Parallel()
	for _, c := range ownersRetroSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := clone(s)
				got, effects := Step(s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the state Step was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.state) {
					t.Errorf("after event %d (%s) the state is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.state), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.state
			}
		})
	}
}

// ownersRetroSequences are the retro of a task none of whose steps implements, which the issue's
// own architect works (claimOf).
func ownersRetroSequences() []sequence {
	auditedBy := with(atTesting(), func(s *State) {
		s.OwnArchitect = ownArchitect
		s.Tasks = []Task{{ID: "b", At: 1, State: TaskRunning, OwnersRetro: true, Line: []LineStep{
			{Phase: StepPhase, Role: "auditor", Claim: cAuditor},
			{Phase: Retro, Role: Implementer, Claim: cImplementer},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}}}
		s.Runs = []Run{{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Entry: 1, Given: true}}
		s.Rows = nil
	})
	auditedRow := Row{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Commit: "h2", Verdict: VerdictPass, Summary: "audited", Completed: 200}
	ownersRetro := with(auditedBy, func(s *State) {
		s.Applied = []Applied{{Key: "auditor-pass"}}
		s.Rows = []Row{auditedRow}
		s.MovedAt = 200
		s.Tasks[0].At = 2
		s.Runs = append(s.Runs, Run{Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Entry: 1, Given: true})
		s.Owed = []Owed{{Effect: 1, Claim: ownArchitect, Task: "b", Place: 2, Role: Implementer, Entry: 1}}
		s.LastEffect = 4
	})
	retroBy := func(claim, key string) Report {
		return Report{Key: key, Claim: claim, Role: Implementer, Task: "b", Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Summary: "retro",
			Rating: 4, Reason: "fit", MustRate: true}
	}
	const notTheOwner = "LEG-7/implementer is a claim of the implementer of LEG-7, and LEG-7/architect works its step: only that claim's completion reports the step; this completion changed nothing"
	ownersRetroUnstarted := with(auditedBy, func(s *State) { s.Tasks[0].At = 2 })

	return []sequence{
		{
			name:    "the retro of a task none of whose steps implements is owed to the issue's own architect, which alone reports it",
			control: "the retro of a task whose owner does it is started on the line step's claim",
			start:   auditedBy,
			steps: []step{
				{NewReport(200, auditorReport(VerdictPass)), ownersRetro, []Effect{
					{ID: 1, Kind: EffectOweTask, Owe: Owe{Claim: ownArchitect, Role: Implementer, Task: "b", Place: 2, Phase: Retro, Entry: 1,
						Report: Handoff{Role: "auditor", Head: "h2", Verdict: VerdictPass, Summary: "audited"}}},
					openStep(2, "LEG-7/b/2/implementer/1", 1),
					finished(3, "b", 1, "auditor", StepPhase, "audited", VerdictPass),
					stepEnd(4, StepRecord{Task: "b", Place: 1, Role: "auditor", Claim: cAuditor, Entry: 1, Result: ResultPassed, Commit: "h2"}),
				}},
				{NewReport(300, retroBy(cImplementer, "retro-implementer")), refused(ownersRetro, 5), []Effect{refuse(5, 409, "HANDOFF_NOT_THE_STEPS_WORKER", notTheOwner)}},
				{NewReport(400, retroBy(ownArchitect, "retro-owner")), with(ownersRetro, func(s *State) {
					s.Applied = []Applied{{Key: "auditor-pass"}, {Key: "retro-owner"}}
					s.Rows = []Row{auditedRow, {Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Commit: "h2", Summary: "retro", Completed: 400,
						Rating: 4, Reason: "fit"}}
					s.MovedAt = 400
					s.Tasks[0].At = 3
					s.Runs = append(s.Runs, Run{Task: "b", Place: 3, Role: Merger, Claim: cMerger, Entry: 1, Given: true})
					s.Owed = []Owed{{Effect: 7, Claim: cMerger, Task: "b", Place: 3, Role: Merger, Entry: 1}}
					s.LastEffect = 11
				}), []Effect{
					closeStep(6, "LEG-7/b/2/implementer/1", 1, core.Advanced),
					{ID: 7, Kind: EffectOweTask, Owe: Owe{Claim: cMerger, Role: Merger, Task: "b", Place: 3, Phase: Merging, Entry: 1,
						Report: Handoff{Role: Implementer, Head: "h2", Summary: "retro"}}},
					openStep(8, "LEG-7/b/3/merger/1", 7),
					finished(9, "b", 2, Implementer, Retro, "retro", ""),
					stepEnd(10, StepRecord{Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Entry: 1, Result: ResultPassed, Commit: "h2"}),
					{ID: 11, Kind: EffectRateRetro, Step: StepRecord{Task: "b", Place: 2, Role: Implementer, Claim: ownArchitect, Entry: 1, Rating: 4, Reason: "fit"}},
				}},
			},
		},
		{
			name:    "a report of an owner's retro no run of which has started is held to the issue's own architect",
			control: "the step's worker fence reads the line step's claim where no run of an owner's retro has started",
			start:   ownersRetroUnstarted,
			steps: []step{
				{NewReport(300, retroBy(cImplementer, "retro-implementer")), refused(ownersRetroUnstarted, 1), []Effect{refuse(1, 409, "HANDOFF_NOT_THE_STEPS_WORKER", notTheOwner)}},
			},
		},
	}
}
