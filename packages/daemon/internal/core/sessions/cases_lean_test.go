package sessions_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
	"github.com/sjawhar/legion/daemon/internal/core/sessions/leancopy"
)

// The fixed cases of the comparison: each is the sequence of a stall row of INFRA-6532 or of
// v-live-n3, run through the Go step and the copy from an empty state with sessions.Defaults.
const (
	arch   = "INFRA-1/architect"
	impl   = "INFRA-1/implementer"
	merger = "INFRA-1/merger"
	check  = "INFRA-1/check"
	notice = "INFRA-1/notice-recipient"
	issue1 = "INFRA-1"
)

// admittedIssue is an issue in the workflow, admitted, with its pod seen, and its agents desired
// with wants; each agent's launch registers and becomes ready.
func admittedIssue(agents map[string][]sessions.Want) []sessions.Event {
	evs := []sessions.Event{
		sessions.NewIssueFacts(1, sessions.IssueFacts{Issue: issue1, Status: sessions.Workflow, Rank: 1, Owners: []string{arch},
			Pod: "pod-1"}),
		sessions.NewPodSeen(1, sessions.PodSeen{Issue: issue1, Pod: "pod-1", PodUID: "uid-1", Volume: "vol-1"}),
		sessions.NewAdmitted(2, issue1, 7),
	}
	for _, k := range sortedKeys(agents) {
		evs = append(evs, sessions.NewDesired(3, sessions.Desired{Agent: k, Issue: issue1, Role: "worker", Backend: "codex",
			NoPlugin: true, Wants: agents[k]}))
	}
	return evs
}

func sortedKeys(m map[string][]sessions.Want) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	for i := range keys {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	return keys
}

// bootAll answers each start_session of s with registered and ready, one agent at a time.
func bootAll(t *testing.T, s sessions.State, at core.Time) []sessions.Event {
	t.Helper()
	var evs []sessions.Event
	for _, a := range s.Agents {
		if a.Proc == sessions.ProcLaunching {
			evs = append(evs, sessions.NewRegistered(at, sessions.Registered{Agent: a.Key, Launch: a.Launch, Session: "s-" + a.Key}),
				sessions.NewReady(at, a.Key, a.Launch))
		}
	}
	return evs
}

// play applies evs with the Go step and returns the state, so a case can name what came next.
func play(s sessions.State, evs []sessions.Event) sessions.State {
	for _, e := range evs {
		s, _ = sessions.Step(sessions.Defaults(), s, e)
	}
	return s
}

// relaunchAll answers each launch of the agents one at a time, each pod hold ending before the next
// launch takes the pod, until no agent is launching.
func relaunchAll(t *testing.T, evs []sessions.Event, at core.Time) []sessions.Event {
	t.Helper()
	for range 8 {
		s := play(sessions.State{}, evs)
		boot := bootAll(t, s, at)
		if len(boot) == 0 {
			return evs
		}
		at += 60_000
		evs = append(append(evs, boot...), sessions.NewTick(at))
	}
	return evs
}

type fixedCase struct {
	name   string
	events func(t *testing.T) []sessions.Event
	// check reads the Go step's run; the copy must agree with it event by event.
	check func(t *testing.T, s sessions.State, effects []sessions.Effect)
}

func runCase(t *testing.T, evs []sessions.Event) (sessions.State, []sessions.Effect) {
	var s sessions.State
	var all []sessions.Effect
	for _, e := range evs {
		var fx []sessions.Effect
		s, fx = sessions.Step(sessions.Defaults(), s, e)
		all = append(all, fx...)
	}
	return s, all
}

func starts(effects []sessions.Effect) []string {
	var out []string
	for _, e := range effects {
		if e.Kind == sessions.EffectStartSession {
			out = append(out, e.StartSession.Agent)
		}
	}
	return out
}

// podLoss is the issue's pod ending with each running agent of s, at time at.
func podLoss(s sessions.State, at core.Time) sessions.Event {
	var ended []sessions.Ended
	for _, a := range s.Agents {
		if a.Proc == sessions.ProcReady {
			ended = append(ended, sessions.Ended{Agent: a.Key, Launch: a.Launch, Cause: "pod gone"})
		}
	}
	return sessions.NewPodEnded(at, sessions.PodEnded{Pod: "pod-1", Ended: ended})
}

// keptVolume is an admitted issue moved to backlog whose freeze finds no pod but the issue's volume,
// a tick, then the architect's release_kept.
func keptVolume(t *testing.T) []sessions.Event {
	t.Helper()
	evs := admittedIssue(map[string][]sessions.Want{impl: {{Reason: sessions.ReasonStep, Ref: "T1"}}})
	s := play(sessions.State{}, evs)
	evs = append(evs, bootAll(t, s, 4)...)
	evs = append(evs, sessions.NewWork(5, impl, sessions.Work{Quiet: true}),
		sessions.NewIssueFacts(6, sessions.IssueFacts{Issue: issue1, Status: sessions.Backlog, Rank: 1, Owners: []string{arch},
			Pod: "pod-1"}))
	s = play(sessions.State{}, evs)
	evs = append(evs, sessions.NewFrozen(7, sessions.Frozen{Effect: s.Issues[0].Op.Effect, Moved: true,
		Live: sessions.Target{Volume: "vol-1"}}))
	return append(evs, sessions.NewTick(8), sessions.NewReleaseKept(9, issue1, arch))
}

// otherVolume is an admitted issue with no agent moved to backlog: its park saves vol-1 and releases
// pod-1, and the release finds no pod, only vol-2.
func otherVolume(t *testing.T) []sessions.Event {
	t.Helper()
	evs := []sessions.Event{
		sessions.NewIssueFacts(1, sessions.IssueFacts{Issue: issue1, Status: sessions.Workflow, Rank: 1, Owners: []string{arch},
			Pod: "pod-1"}),
		sessions.NewPodSeen(1, sessions.PodSeen{Issue: issue1, Pod: "pod-1", PodUID: "uid-1", Volume: "vol-1"}),
		sessions.NewAdmitted(2, issue1, 7),
		sessions.NewIssueFacts(3, sessions.IssueFacts{Issue: issue1, Status: sessions.Backlog, Rank: 1, Owners: []string{arch},
			Pod: "pod-1"}),
	}
	s := play(sessions.State{}, evs)
	evs = append(evs, sessions.NewSaved(4, sessions.Saved{Effect: s.Issues[0].Op.Effect, OK: true,
		Manifest: []sessions.SavedCopy{{Copy: "c1"}}}))
	s = play(sessions.State{}, evs)
	return append(evs, sessions.NewReleased(5, sessions.Released{Effect: s.Issues[0].Op.Effect, Outcome: sessions.ReleaseMoved,
		Live: sessions.Target{Volume: "vol-2"}}))
}

func fixedCases() []fixedCase {
	return []fixedCase{
		{
			// v-live-n3: an interrupted merger and production check with no open plan step, and a
			// notice's recipient, each relaunched after a pod loss; the implementer with no want is not.
			name: "n3-relaunch-after-pod-loss",
			events: func(t *testing.T) []sessions.Event {
				evs := admittedIssue(map[string][]sessions.Want{
					merger: {{Reason: sessions.ReasonMerger, Ref: "pr-1"}},
					check:  {{Reason: sessions.ReasonCheck, Ref: "check-1"}},
					impl:   {{Reason: sessions.ReasonStep, Ref: "T1"}},
				})
				evs = append(evs, sessions.NewDesired(3, sessions.Desired{Agent: notice, Issue: issue1, Role: "worker",
					Backend: "codex", NoPlugin: true}), sessions.NewNeed(3, notice, "n-1"))
				s := play(sessions.State{}, evs)
				evs = append(evs, bootAll(t, s, 4)...)
				s = play(sessions.State{}, evs)
				// The step ends: the implementer's want goes, so no plan step is open.
				evs = append(evs, sessions.NewDesired(5, sessions.Desired{Agent: impl, Issue: issue1, Role: "worker", Backend: "codex",
					NoPlugin: true}))
				for _, k := range []string{merger, check, notice} {
					evs = append(evs, sessions.NewWork(5, k, sessions.Work{Busy: true, Owes: true}))
				}
				s = play(sessions.State{}, evs)
				evs = append(evs, podLoss(s, 6), sessions.NewTick(6+3*60_000))
				return relaunchAll(t, evs, 6+3*60_000)
			},
			check: func(t *testing.T, s sessions.State, effects []sessions.Effect) {
				var after []string
				for i := len(effects) - 1; i >= 0; i-- {
					if effects[i].Kind == sessions.EffectDown && effects[i].Down.Cause == "pod gone" {
						after = starts(effects[i:])
						break
					}
				}
				for _, k := range []string{merger, check, notice} {
					if !strings.Contains(strings.Join(after, ","), k) {
						t.Errorf("%s was not relaunched after the pod loss: starts %v", k, after)
					}
				}
				if strings.Contains(strings.Join(after, ","), impl) {
					t.Errorf("the implementer, with no want, was relaunched: starts %v", after)
				}
			},
		},
		{
			// v-live-n3 and L8: a backlog allocation whose save failed keeps its slot after a pod loss
			// and starts nothing.
			name: "n3-failed-save-keeps-slot",
			events: func(t *testing.T) []sessions.Event {
				evs := admittedIssue(map[string][]sessions.Want{impl: {{Reason: sessions.ReasonStep, Ref: "T1"}}})
				s := play(sessions.State{}, evs)
				evs = append(evs, bootAll(t, s, 4)...)
				evs = append(evs, sessions.NewWork(5, impl, sessions.Work{Quiet: true}),
					sessions.NewIssueFacts(6, sessions.IssueFacts{Issue: issue1, Status: sessions.Backlog, Rank: 1, Owners: []string{arch},
						Pod: "pod-1"}))
				s = play(sessions.State{}, evs)
				freeze := s.Issues[0].Op.Effect
				evs = append(evs, sessions.NewFrozen(7, sessions.Frozen{Effect: freeze, OK: true}))
				s = play(sessions.State{}, evs)
				evs = append(evs, sessions.NewSaved(8, sessions.Saved{Effect: s.Issues[0].Op.Effect, Cause: "push refused"}))
				s = play(sessions.State{}, evs)
				evs = append(evs, sessions.NewThawed(9, sessions.Thawed{Effect: s.Issues[0].Op.Effect}))
				s = play(sessions.State{}, evs)
				return append(evs, podLoss(s, 10), sessions.NewTick(10+3*60_000))
			},
			check: func(t *testing.T, s sessions.State, effects []sessions.Effect) {
				for _, e := range effects {
					if e.Kind == sessions.EffectReturnSlot {
						t.Errorf("the slot was returned although the save failed: %+v", e)
					}
				}
				if got := s.Issues[0].Op; got.Kind != sessions.OpPark || got.Admission != 7 {
					t.Errorf("the park does not keep the allocation: %+v", got)
				}
				var after []string
				for i := len(effects) - 1; i >= 0; i-- {
					if effects[i].Kind == sessions.EffectDown && effects[i].Down.Cause == "pod gone" {
						after = starts(effects[i:])
						break
					}
				}
				if len(after) > 0 {
					t.Errorf("the backlog issue started %v after the pod loss", after)
				}
			},
		},
		{
			// L7: an admitted issue whose agents are all quiet keeps its pod: no time step releases it.
			name: "l7-quiet-pod-stays",
			events: func(t *testing.T) []sessions.Event {
				evs := admittedIssue(map[string][]sessions.Want{impl: {{Reason: sessions.ReasonStep, Ref: "T1"}}})
				s := play(sessions.State{}, evs)
				evs = append(evs, bootAll(t, s, 4)...)
				evs = append(evs, sessions.NewWork(5, impl, sessions.Work{Quiet: true}),
					sessions.NewWaitDeclared(5, sessions.WaitDeclared{Wait: "w1", Agent: impl, Run: "run-1", For: 15 * 60_000}))
				for _, at := range []core.Time{10 * 60_000, 20 * 60_000, 4 * 60 * 60_000} {
					evs = append(evs, sessions.NewTick(at))
				}
				return evs
			},
			check: func(t *testing.T, s sessions.State, effects []sessions.Effect) {
				for _, e := range effects {
					if e.Kind == sessions.EffectReleasePod || e.Kind == sessions.EffectStopSession || e.Kind == sessions.EffectFreezePod {
						t.Errorf("a quiet admitted issue's pod was acted on: %+v", e)
					}
				}
			},
		},
		{
			// L12: after a pod loss, only the agent that owes work relaunches, and the higher-ranked
			// issue's agent starts first.
			name: "l12-owed-only-in-rank-order",
			events: func(t *testing.T) []sessions.Event {
				evs := admittedIssue(map[string][]sessions.Want{
					impl: {{Reason: sessions.ReasonStep, Ref: "T1"}},
					arch: {{Reason: sessions.ReasonNotice, Ref: "n-0"}},
				})
				evs = append(evs, sessions.NewIssueFacts(1, sessions.IssueFacts{Issue: "INFRA-0", Status: sessions.Workflow, Rank: 0}),
					sessions.NewAdmitted(2, "INFRA-0", 3),
					sessions.NewDesired(3, sessions.Desired{Agent: "INFRA-0/implementer", Issue: "INFRA-0", Role: "worker",
						Backend: "codex", NoPlugin: true, Wants: []sessions.Want{{Reason: sessions.ReasonStep, Ref: "T9"}}}))
				s := play(sessions.State{}, evs)
				evs = append(evs, bootAll(t, s, 4)...)
				evs = append(evs, sessions.NewNoNeed(5, arch, "n-0"), sessions.NewWork(5, impl, sessions.Work{Busy: true, Owes: true}),
					sessions.NewWork(5, "INFRA-0/implementer", sessions.Work{Busy: true, Owes: true}))
				s = play(sessions.State{}, evs)
				var ended []sessions.Ended
				for _, a := range s.Agents {
					if a.Proc == sessions.ProcReady {
						ended = append(ended, sessions.Ended{Agent: a.Key, Launch: a.Launch, Cause: "pod gone"})
					}
				}
				return append(evs, sessions.NewPodEnded(6, sessions.PodEnded{Pod: "pod-1", Ended: ended}),
					sessions.NewTick(6+3*60_000))
			},
			check: func(t *testing.T, s sessions.State, effects []sessions.Effect) {
				var after []string
				for i, e := range effects {
					if e.Kind == sessions.EffectDown && e.Down.Cause == "pod gone" {
						after = starts(effects[i:])
						break
					}
				}
				if strings.Contains(strings.Join(after, ","), arch) {
					t.Errorf("the architect, which owes nothing, was relaunched: %v", after)
				}
				if len(after) < 2 || after[0] != "INFRA-0/implementer" {
					t.Errorf("relaunches %v: want the rank-0 issue's implementer first, then %s", after, impl)
				}
			},
		},
		{
			// B9: a freeze that finds the pod gone and the volume kept releases nothing before a good
			// save and tells the owner save: once; the architect's release_kept releases the volume and
			// tells unsaved:, and the park's allocation is not given back.
			name:   "b9-kept-volume-waits-for-release-kept",
			events: keptVolume,
			check: func(t *testing.T, s sessions.State, effects []sessions.Effect) {
				var notices []string
				var releases []sessions.Target
				for _, e := range effects {
					switch e.Kind {
					case sessions.EffectTell:
						notices = append(notices, e.Tell.Notice)
					case sessions.EffectReleasePod:
						releases = append(releases, e.PodWork.Target)
					case sessions.EffectReturnSlot:
						t.Errorf("the park's allocation was given back while its volume was kept: %+v", e)
					}
				}
				if want := []sessions.Target{{Volume: "vol-1"}}; !slices.Equal(releases, want) {
					t.Errorf("releases %v, want only the kept volume's, on release_kept: %v", releases, want)
				}
				if want := []string{"save:" + issue1 + ":1", "unsaved:" + issue1 + ":1"}; !slices.Equal(notices, want) {
					t.Errorf("notices %v, want %v", notices, want)
				}
			},
		},
		{
			// B9: a good save covers only its own volume: the release of the saved pod finds only vol-2,
			// which stays kept and is told as save:, not released.
			name:   "b9-other-volume-kept",
			events: otherVolume,
			check: func(t *testing.T, s sessions.State, effects []sessions.Effect) {
				var notices []string
				var releases []sessions.Target
				for _, e := range effects {
					switch e.Kind {
					case sessions.EffectTell:
						notices = append(notices, e.Tell.Notice)
					case sessions.EffectReleasePod:
						releases = append(releases, e.PodWork.Target)
					}
				}
				if want := []sessions.Target{{Pod: "pod-1", PodUID: "uid-1", Volume: "vol-1"}}; !slices.Equal(releases, want) {
					t.Errorf("releases %v, want only the saved pod's %v", releases, want)
				}
				if want := []string{"save:" + issue1 + ":1"}; !slices.Equal(notices, want) {
					t.Errorf("notices %v, want %v", notices, want)
				}
				if is := s.Issues[0]; is.Volume != "vol-2" || is.Op.Phase != sessions.PhaseDraining {
					t.Errorf("the issue after the release finds vol-2: %+v, want vol-2 kept and the park draining", is)
				}
			},
		},
	}
}

func TestFixedCases(t *testing.T) {
	for _, c := range fixedCases() {
		t.Run(c.name, func(t *testing.T) {
			evs := c.events(t)
			s, effects := runCase(t, evs)
			c.check(t, s, effects)
			if !linkedAvailable() {
				return
			}
			d, err := leancopy.Compare(leancopy.Copy, sessions.Step, sessions.Defaults(), sessions.State{}, evs)
			if err != nil {
				t.Fatal(err)
			}
			if d != nil {
				t.Errorf("the copy differs: %v", d)
			}
		})
	}
}

// The Go faults: each runs the comparison against a faulted step and names the first event at
// which it differs from the copy; the unchanged step agrees on the same events.
func TestStepAgreesWithLean_PlantedFault(t *testing.T) {
	linked(t)
	waitCase := admittedIssue(map[string][]sessions.Want{impl: {{Reason: sessions.ReasonStep, Ref: "T1"}}})
	waitCase = append(waitCase, sessions.NewWaitDeclared(5, sessions.WaitDeclared{Wait: "w1", Agent: impl, Run: "r", For: 60_000}))
	kept, other := keptVolume(t), otherVolume(t)
	faults := []struct {
		name   string
		events []sessions.Event
		step   leancopy.Stepper
		event  int
		field  string
	}{
		{
			// The wait's obligation owed by the waiting agent rather than its issue's architect.
			name:   "wait-owner-is-the-agent",
			events: waitCase,
			step: func(l sessions.Limits, s sessions.State, e sessions.Event) (sessions.State, []sessions.Effect) {
				next, fx := sessions.Step(l, s, e)
				for i := range fx {
					if fx[i].Kind == sessions.EffectOpen {
						fx[i].Open.Owner = e.WaitDeclared.Agent
					}
				}
				return next, fx
			},
			event: len(waitCase) - 1,
			field: ".Effects[0].Open.Owner",
		},
		{
			// A step that forgets the event's time.
			name:   "now-not-advanced",
			events: waitCase,
			step: func(l sessions.Limits, s sessions.State, e sessions.Event) (sessions.State, []sessions.Effect) {
				next, fx := sessions.Step(l, s, e)
				next.Now = s.Now
				return next, fx
			},
			event: 0,
			field: ".State.Now",
		},
		{
			// Today's rule before B9: a freeze that finds only the volume releases it.
			name:   "kept-volume-released",
			events: kept,
			step: func(l sessions.Limits, s sessions.State, e sessions.Event) (sessions.State, []sessions.Effect) {
				next, fx := sessions.Step(l, s, e)
				if e.Kind == sessions.EventFrozen && e.Frozen.Moved && e.Frozen.Live.Pod == "" && e.Frozen.Live.Volume != "" {
					for i := range next.Issues {
						if next.Issues[i].Op.Kind != sessions.OpNone {
							next.Issues[i].Op.Phase = sessions.PhaseReleasing
						}
					}
				}
				return next, fx
			},
			event: len(kept) - 3,
			field: ".State.Issues[0].Op.Phase",
		},
		{
			// The rule of 4b10405e: after a good save, a release that finds only another volume releases it.
			name:   "other-volume-released",
			events: other,
			step: func(l sessions.Limits, s sessions.State, e sessions.Event) (sessions.State, []sessions.Effect) {
				next, fx := sessions.Step(l, s, e)
				if e.Kind == sessions.EventReleased && e.Released.Outcome == sessions.ReleaseMoved && e.Released.Live.Pod == "" &&
					e.Released.Live.Volume != "" {
					for i := range next.Issues {
						if next.Issues[i].Op.Kind != sessions.OpNone {
							next.Issues[i].Op.Phase = sessions.PhaseReleasing
						}
					}
				}
				return next, fx
			},
			event: len(other) - 1,
			field: ".State.Issues[0].Op.Phase",
		},
	}
	for _, evs := range [][]sessions.Event{waitCase, kept, other} {
		if d, err := leancopy.Compare(leancopy.Copy, sessions.Step, sessions.Defaults(), sessions.State{}, evs); err != nil || d != nil {
			t.Fatalf("the unchanged step differs from the copy: %v %v", d, err)
		}
	}
	for _, f := range faults {
		t.Run(f.name, func(t *testing.T) {
			d, err := leancopy.Compare(leancopy.Copy, f.step, sessions.Defaults(), sessions.State{}, f.events)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil {
				t.Fatal("the comparison passed the faulted step")
			}
			if d.Index != f.event || "."+d.Field != f.field && d.Field != f.field {
				t.Fatalf("the comparison failed at %v, want event %d at %s", d, f.event, f.field)
			}
		})
	}
}
