package sessions_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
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

// briefStart is how soon after its ready a session that starts briefly ends (R9: "a session that
// starts briefly").
const briefStart core.Time = 1000

// r9Walk is what a walk of a sequence keeps beside the state: when each agent's launch became
// ready, and whether a busy work report came for it since.
type r9Walk struct {
	readyAt map[string]core.Time
	busy    map[string]bool
}

// r9Rule is one input of R9 the compared sequences must reach: hit says whether event e, given to
// state s, is that input.
type r9Rule struct {
	name string
	hit  func(w *r9Walk, s sessions.State, e sessions.Event) bool
}

func r9Agent(s sessions.State, key string) (sessions.Agent, bool) {
	i := slices.IndexFunc(s.Agents, func(a sessions.Agent) bool { return a.Key == key })
	if i < 0 {
		return sessions.Agent{}, false
	}
	return s.Agents[i], true
}

func r9Live(p sessions.Proc) bool {
	return p == sessions.ProcLaunching || p == sessions.ProcBooting || p == sessions.ProcRegistered || p == sessions.ProcReady
}

// r9PodEnds is the live processes of s a pod_ended ends: each its list names by its current launch.
func r9PodEnds(s sessions.State, e sessions.Event) []sessions.Agent {
	if e.Kind != sessions.EventPodEnded {
		return nil
	}
	var out []sessions.Agent
	for _, x := range e.PodEnded.Ended {
		if a, ok := r9Agent(s, x.Agent); ok && a.Launch == x.Launch && r9Live(a.Proc) {
			out = append(out, a)
		}
	}
	return out
}

var r9Rules = []r9Rule{
	{"a pause_set that pauses at the Until of an open wait", func(_ *r9Walk, s sessions.State, e sessions.Event) bool {
		if e.Kind != sessions.EventPauseSet || !e.Paused || s.Paused {
			return false
		}
		now := max(s.Now, e.At)
		return slices.ContainsFunc(s.Waits, func(w sessions.Wait) bool { return w.Episode != 0 && w.Until == now })
	}},
	{"a ready session that ends within briefStart of its ready, before a busy work report",
		func(w *r9Walk, s sessions.State, e sessions.Event) bool {
			var ended []sessions.Ended
			switch e.Kind {
			case sessions.EventEnded:
				ended = []sessions.Ended{e.Ended}
			case sessions.EventPodEnded:
				ended = e.PodEnded.Ended
			}
			now := max(s.Now, e.At)
			return slices.ContainsFunc(ended, func(x sessions.Ended) bool {
				a, ok := r9Agent(s, x.Agent)
				return ok && a.Launch == x.Launch && a.Proc == sessions.ProcReady && !w.busy[a.Key] &&
					now-w.readyAt[a.Key] <= briefStart
			})
		}},
	{"a start_refused of store_unavailable that answers a pending start", func(_ *r9Walk, s sessions.State, e sessions.Event) bool {
		return e.Kind == sessions.EventStartRefused && e.StartRefused.Fact == sessions.FactStoreUnavailable &&
			slices.ContainsFunc(s.Pending, func(p sessions.Pending) bool {
				return p.ID == e.StartRefused.Effect && p.Kind == sessions.EffectStartSession
			})
	}},
	{"a pod_ended that names a live process", func(_ *r9Walk, s sessions.State, e sessions.Event) bool {
		return len(r9PodEnds(s, e)) > 0
	}},
	{"a pod_ended that ends a live process holding a timer", func(_ *r9Walk, s sessions.State, e sessions.Event) bool {
		return slices.ContainsFunc(r9PodEnds(s, e), func(a sessions.Agent) bool { return a.Deadline != 0 || a.RetryAt != 0 })
	}},
}

// r9Reach adds to hits, for each rule, the events of the sequence that meet it.
func r9Reach(l sessions.Limits, events []sessions.Event, hits map[string]int) {
	w := &r9Walk{readyAt: map[string]core.Time{}, busy: map[string]bool{}}
	var s sessions.State
	for _, e := range events {
		for _, r := range r9Rules {
			if r.hit(w, s, e) {
				hits[r.name]++
			}
		}
		next, _ := sessions.Step(l, s, e)
		for _, a := range next.Agents {
			if before, ok := r9Agent(s, a.Key); a.Proc == sessions.ProcReady &&
				(!ok || before.Proc != sessions.ProcReady || before.Launch != a.Launch) {
				w.readyAt[a.Key], w.busy[a.Key] = next.Now, false
			}
		}
		if e.Kind == sessions.EventWork && e.Work.Busy {
			w.busy[e.Agent] = true
		}
		s = next
	}
}

// The compared sequences reach each input of R9 that the sessions core takes (R10): a pause at a
// wait's time, a session that starts briefly, a store that refuses, a pod that goes with its
// processes and their timers.
func TestGeneratorReachesEveryR9Input(t *testing.T) {
	hits := map[string]int{}
	for seed := range uint64(compareSeeds) {
		l := leancopy.SomeLimits(seed)
		r9Reach(l, leancopy.Run(leancopy.NewGen(seed), sessions.Step, l, sessions.State{}, compareEvents), hits)
	}
	for _, r := range r9Rules {
		if hits[r.name] == 0 {
			t.Errorf("no compared sequence has %s", r.name)
			continue
		}
		t.Logf("%d events of the compared sequences have %s", hits[r.name], r.name)
	}
}

// Each rule of TestGeneratorReachesEveryR9Input is met by a sequence written for it, so a rule
// that fails says the generator misses a reachable input.
func TestEveryR9RuleIsReachable(t *testing.T) {
	l := sessions.Defaults()
	wants := map[string][]sessions.Want{impl: {{Reason: sessions.ReasonStep, Ref: "T1"}}}
	launching := func(evs []sessions.Event) sessions.Agent {
		a, ok := r9Agent(play(sessions.State{}, evs), impl)
		if !ok || a.Proc != sessions.ProcLaunching {
			t.Fatalf("the witness's agent is %+v, want launching", a)
		}
		return a
	}
	wait := relaunchAll(t, admittedIssue(wants), 10)
	at := play(sessions.State{}, wait).Now + 1000
	wait = append(wait, sessions.NewWaitDeclared(at, sessions.WaitDeclared{Wait: "w1", Agent: impl, Run: "r", For: 60_000}),
		sessions.NewPauseSet(at+60_000, true))
	brief := admittedIssue(wants)
	brief = append(brief, bootAll(t, play(sessions.State{}, brief), 10)...)
	ready, _ := r9Agent(play(sessions.State{}, brief), impl)
	brief = append(brief, sessions.NewEnded(500, sessions.Ended{Agent: impl, Launch: ready.Launch, Cause: "died"}))
	store := admittedIssue(wants)
	store = append(store, sessions.NewStartRefused(5, sessions.StartRefused{Effect: launching(store).Effect,
		Fact: sessions.FactStoreUnavailable}))
	pod := admittedIssue(wants)
	pod = append(pod, sessions.NewPodEnded(5, sessions.PodEnded{Pod: "pod-1",
		Ended: []sessions.Ended{{Agent: impl, Launch: launching(pod).Launch, Cause: "pod gone"}}}))
	for _, c := range []struct {
		rule   string
		events []sessions.Event
	}{
		{r9Rules[0].name, wait}, {r9Rules[1].name, brief}, {r9Rules[2].name, store}, {r9Rules[3].name, pod},
		{r9Rules[4].name, pod},
	} {
		hits := map[string]int{}
		r9Reach(l, c.events, hits)
		if hits[c.rule] == 0 {
			t.Errorf("the sequence written for %q meets it at no event", c.rule)
			continue
		}
		t.Logf("the sequence written for %q meets it at %d event(s)", c.rule, hits[c.rule])
	}
}
