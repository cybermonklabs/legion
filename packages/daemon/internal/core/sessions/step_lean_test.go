package sessions_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/sessions"
	"github.com/sjawhar/legion/daemon/internal/core/sessions/leancopy"
)

// The fixed seeds of the ci depth; each seed gives its own limits and a sequence of compareEvents.
const (
	compareSeeds  = 40
	compareEvents = 400
)

func compare(t *testing.T, step leancopy.Stepper, seed uint64, n int) *leancopy.Difference {
	t.Helper()
	l := leancopy.SomeLimits(seed)
	events := leancopy.Run(leancopy.NewGen(seed), sessions.Step, l, sessions.State{}, n)
	d, err := leancopy.Compare(leancopy.Copy, step, l, sessions.State{}, events)
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	return d
}

func TestStepAgreesWithLean(t *testing.T) {
	linked(t)
	for seed := range uint64(compareSeeds) {
		if d := compare(t, sessions.Step, seed, compareEvents); d != nil {
			t.Errorf("seed %d: %v", seed, d)
		}
	}
}

func FuzzStepAgreesWithLean(f *testing.F) {
	if !linkedAvailable() {
		f.Skip("built without the tags leancopy and cgo: no Lean copy is linked")
	}
	for seed := range uint64(8) {
		f.Add(seed, uint16(200))
	}
	f.Fuzz(func(t *testing.T, seed uint64, n uint16) {
		if d := compare(t, sessions.Step, seed, int(n%1000)); d != nil {
			t.Errorf("seed %d, %d events: %v", seed, n%1000, d)
		}
	})
}

// The generator's coverage: over the fixed seeds, every event kind is generated and the Go step
// answers with every effect kind and reaches every process state and operation phase, so the
// comparison meets each row of the step. The kept-volume rule is met too: an operation keeps a volume
// no pod holds before a good save, and a release_kept releases one.
func TestGeneratorReachesEveryInput(t *testing.T) {
	events, effects, procs, phases := map[sessions.EventKind]int{}, map[sessions.EffectKind]int{}, map[sessions.Proc]int{},
		map[sessions.OpPhase]int{}
	kept, keptReleased := 0, 0
	// The rules the fixes of 382ca925, 26e7db7b and e701c51c turn on.
	stoppedWanted, closedRetro, parkKeepsSlot := 0, 0, 0
	for seed := range uint64(compareSeeds) {
		l := leancopy.SomeLimits(seed)
		s := sessions.State{}
		for _, e := range leancopy.Run(leancopy.NewGen(seed), sessions.Step, l, s, compareEvents) {
			events[e.Kind]++
			before := s
			var fx []sessions.Effect
			s, fx = sessions.Step(l, s, e)
			for _, f := range fx {
				effects[f.Kind]++
			}
			if e.Kind == sessions.EventReleaseKept &&
				slices.ContainsFunc(fx, func(f sessions.Effect) bool { return f.Kind == sessions.EffectReleasePod }) {
				keptReleased++
			}
			for _, a := range s.Agents {
				procs[a.Proc]++
			}
			for _, i := range s.Issues {
				phases[i.Op.Phase]++
				if i.Op.Kind != sessions.OpNone && i.PodUID == "" && i.Volume != "" && slices.Contains([]sessions.OpPhase{
					sessions.PhaseDraining, sessions.PhaseFreezing, sessions.PhaseSaving, sessions.PhaseThawing}, i.Op.Phase) {
					kept++
				}
			}
			for _, a := range s.Agents {
				j := slices.IndexFunc(s.Issues, func(x sessions.Issue) bool { return x.Key == a.Issue })
				if j < 0 {
					continue
				}
				i := s.Issues[j]
				if a.TaskStopped && slices.ContainsFunc(a.Wants, func(w sessions.Want) bool {
					return w.Reason == sessions.ReasonStep || w.Reason == sessions.ReasonMerger ||
						w.Reason == sessions.ReasonRetro || w.Reason == sessions.ReasonCheck
				}) && i.Status == sessions.Workflow {
					stoppedWanted++
				}
				if i.Status != sessions.Workflow && i.Status != sessions.Backlog &&
					slices.ContainsFunc(a.Wants, func(w sessions.Want) bool {
						return w.Reason == sessions.ReasonRetro || w.Reason == sessions.ReasonCheck
					}) {
					closedRetro++
				}
			}
			if e.Kind == sessions.EventIssueFacts && e.IssueFacts.Status == sessions.Backlog {
				for _, i := range before.Issues {
					if i.Key == e.IssueFacts.Issue && i.Op.Then == sessions.OpPark && i.Op.Admission != 0 &&
						i.Admission != 0 && i.Admission != i.Op.Admission &&
						(i.Op.Phase == sessions.PhaseRestoring || i.Op.Phase == sessions.PhaseDropping) {
						parkKeepsSlot++
					}
				}
			}
		}
	}
	for _, k := range []sessions.EventKind{sessions.EventDesired, sessions.EventIssueFacts, sessions.EventAdmitted,
		sessions.EventPauseSet, sessions.EventReplacePod, sessions.EventDrift, sessions.EventPodSeen, sessions.EventNeed,
		sessions.EventNoNeed, sessions.EventRetry, sessions.EventWaitDeclared, sessions.EventWaitEnded, sessions.EventForget,
		sessions.EventStopAsked, sessions.EventEnded, sessions.EventPodEnded, sessions.EventInventory, sessions.EventStale,
		sessions.EventRegistered, sessions.EventRegisterRefused, sessions.EventReady, sessions.EventBegin, sessions.EventSpawned,
		sessions.EventStartRefused, sessions.EventStopped, sessions.EventFrozen, sessions.EventThawed, sessions.EventSaved,
		sessions.EventReleased, sessions.EventRestored, sessions.EventDropped, sessions.EventReplace, sessions.EventFail,
		sessions.EventProgress, sessions.EventWork, sessions.EventTick, sessions.EventWorkPoint, sessions.EventRestart,
		sessions.EventReleaseKept} {
		if events[k] == 0 {
			t.Errorf("no sequence has the event %s", k)
		}
	}
	for _, k := range []sessions.EffectKind{sessions.EffectStartSession, sessions.EffectStopSession, sessions.EffectFreezePod,
		sessions.EffectThawPod, sessions.EffectSaveWork, sessions.EffectReleasePod, sessions.EffectRestoreWork,
		sessions.EffectDropSaved, sessions.EffectReturnSlot, sessions.EffectTellReady, sessions.EffectAlarm, sessions.EffectOpen,
		sessions.EffectClose, sessions.EffectMoot, sessions.EffectUp, sessions.EffectDown, sessions.EffectFacts,
		sessions.EffectTell, sessions.EffectWake} {
		if effects[k] == 0 {
			t.Errorf("no sequence makes the Go step emit %s", k)
		}
	}
	for _, p := range []sessions.Proc{sessions.ProcDown, sessions.ProcWaiting, sessions.ProcLaunching, sessions.ProcBooting,
		sessions.ProcRegistered, sessions.ProcReady, sessions.ProcStopping, sessions.ProcFailed} {
		if procs[p] == 0 {
			t.Errorf("no sequence reaches an agent in %s", p)
		}
	}
	for _, p := range []sessions.OpPhase{sessions.PhaseDraining, sessions.PhaseFreezing, sessions.PhaseSaving,
		sessions.PhaseThawing, sessions.PhaseStopping, sessions.PhaseReleasing, sessions.PhaseReleased,
		sessions.PhaseRestoring, sessions.PhaseDropping} {
		if phases[p] == 0 {
			t.Errorf("no sequence reaches an operation in %s", p)
		}
	}
	if kept == 0 {
		t.Error("no sequence reaches an operation that keeps a volume no pod holds before a good save")
	}
	if keptReleased == 0 {
		t.Error("no release_kept releases a kept volume")
	}
	if stoppedWanted == 0 {
		t.Error("no sequence reaches a stopped task's agent wanted for its step, merger, retro or check")
	}
	if closedRetro == 0 {
		t.Error("no sequence reaches a retro or check want of an issue out of the workflow and out of the backlog")
	}
	if parkKeepsSlot == 0 {
		t.Error("no sequence reaches a second move to backlog while a park with an allocation is in flight")
	}
}
