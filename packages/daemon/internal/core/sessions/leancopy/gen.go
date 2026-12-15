package leancopy

import (
	"math/rand/v2"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// Gen makes event sequences for the comparison: each event is built with the sessions package's
// constructor of its kind, over a small set of agents, issues and pods so events meet the rows they
// name, and a result or begin names an effect the state holds in Pending most of the time.
type Gen struct {
	r *rand.Rand
	// ready is each agent's ready launch in the state Next read last: a launch ready now and not
	// then is one the last event made ready, which no work report has followed.
	ready map[string]int64
}

func NewGen(seed uint64) *Gen {
	return &Gen{r: rand.New(rand.NewPCG(seed, 6532)), ready: map[string]int64{}}
}

// The universe: the controller (no issue) and four workers on three issues.
var (
	genAgents = []struct{ key, issue string }{
		{"ctl", ""}, {"a1", "I1"}, {"a2", "I1"}, {"a3", "I2"}, {"a4", "I3"},
	}
	genIssues = []string{"I1", "I2", "I3"}
	genPods   = []string{"", "p1", "p2"}
	genUIDs   = []string{"", "u1", "u2"}
	// The step refuses a wait id that holds "/".
	genWaits = []string{"w1", "w2", "x/w"}
	// What a fenced result may find in place of its target: nothing, a volume no pod holds, another pod.
	genLive    = []sessions.Target{{}, {Volume: "v1"}, {Pod: "p2", PodUID: "u2", Volume: "v1"}}
	genRefs    = []string{"n1", "n2", "ext:x"}
	genWords   = []string{"", "a", "b", "claude", "codex"}
	genReasons = []string{sessions.ReasonStep, sessions.ReasonMerger, sessions.ReasonArchitect, sessions.ReasonRetro,
		sessions.ReasonCheck, sessions.ReasonController, sessions.ReasonNotice}
	genStatuses = []sessions.Status{sessions.Workflow, sessions.Backlog, sessions.Closed}
	genDrift    = []string{"floor", "roles", "minor"}
	// Time steps: none, a little, past each default bound.
	genDeltas = []core.Time{0, 0, 1, 1000, 10_000, 30_000, 120_000, 600_000, 1_800_000, 3_600_000, 4 * 3_600_000}
)

func (g *Gen) pick(n int) int { return g.r.IntN(n) }

func (g *Gen) word() string { return genWords[g.pick(len(genWords))] }

func (g *Gen) bool() bool { return g.r.IntN(2) == 0 }

func (g *Gen) agent(s sessions.State) (string, string) {
	a := genAgents[g.pick(len(genAgents))]
	return a.key, a.issue
}

func (g *Gen) issue() string { return genIssues[g.pick(len(genIssues))] }

func (g *Gen) live() sessions.Target { return genLive[g.pick(len(genLive))] }

// launch is the agent's current launch most of the time, else another.
func (g *Gen) launch(s sessions.State, key string) int64 {
	for _, a := range s.Agents {
		if a.Key == key {
			if g.pick(5) > 0 {
				return a.Launch
			}
			return a.Launch + int64(g.pick(3)) - 1
		}
	}
	return int64(g.pick(3))
}

// effect is the id of a pending effect of one of kinds most of the time, else any id.
func (g *Gen) effect(s sessions.State, kinds ...sessions.EffectKind) core.EffectID {
	var ids []core.EffectID
	for _, p := range s.Pending {
		for _, k := range kinds {
			if p.Kind == k {
				ids = append(ids, p.ID)
			}
		}
	}
	if len(ids) > 0 && g.pick(6) > 0 {
		return ids[g.pick(len(ids))]
	}
	return core.EffectID(g.pick(int(s.LastEffect) + 2))
}

func (g *Gen) wants(ctl bool) []sessions.Want {
	var ws []sessions.Want
	for range g.pick(3) {
		r := genReasons[g.pick(len(genReasons))]
		if r == sessions.ReasonController && !ctl {
			continue
		}
		ws = append(ws, sessions.Want{Reason: r, Ref: genRefs[g.pick(len(genRefs))], PlanAgent: g.word(), Head: g.word()})
	}
	return ws
}

func (g *Gen) conversation() sessions.Conversation {
	if g.bool() {
		return sessions.Conversation{}
	}
	return sessions.Conversation{Session: g.word(), File: g.word(), PlanAgent: g.word(), Profile: g.word(),
		Born: core.Time(g.pick(3) * 1000)}
}

func (g *Gen) process(s sessions.State) sessions.Process {
	key, _ := g.agent(s)
	return sessions.Process{Agent: key, Launch: g.launch(s, key), Pod: genPods[g.pick(len(genPods))],
		PodUID: genUIDs[g.pick(len(genUIDs))]}
}

func (g *Gen) ended(s sessions.State) sessions.Ended {
	key, _ := g.agent(s)
	return sessions.Ended{Agent: key, Launch: g.launch(s, key), Cause: g.word(), OOM: g.pick(4) == 0, Outside: g.pick(4) == 0}
}

func (g *Gen) manifest() []sessions.SavedCopy {
	var m []sessions.SavedCopy
	for i := range g.pick(3) {
		m = append(m, sessions.SavedCopy{Copy: []string{"c1", "c2"}[i%2], Ref: g.word(), Commit: g.word()})
	}
	return m
}

// followUp is the answer an executor, the runtime or the agent gives next to something the state
// waits on, soon after: a launch's spawn, registration and readiness, a stop's result, an
// operation's result. ok is false when the state waits on nothing.
func (g *Gen) followUp(s sessions.State) (sessions.Event, bool) {
	at := s.Now + []core.Time{0, 1, 1000}[g.pick(3)]
	var options []sessions.Event
	for _, a := range s.Agents {
		switch a.Proc {
		case sessions.ProcLaunching:
			options = append(options, sessions.NewSpawned(at, sessions.Spawned{Effect: a.Effect, Pod: a.Pod, PodUID: "u1"}),
				sessions.NewRegistered(at, sessions.Registered{Agent: a.Key, Launch: a.Launch, Session: g.word(), File: g.word(),
					Plugin: int64(g.pick(4)), Born: at}))
		case sessions.ProcBooting:
			options = append(options, sessions.NewRegistered(at, sessions.Registered{Agent: a.Key, Launch: a.Launch,
				Session: g.word(), File: g.word(), Plugin: int64(g.pick(4)), Born: at}))
		case sessions.ProcRegistered:
			options = append(options, sessions.NewReady(at, a.Key, a.Launch))
		case sessions.ProcReady:
			options = append(options, sessions.NewWork(at, a.Key, sessions.Work{Busy: g.bool(), Owes: g.bool(), Queued: g.bool(),
				Quiet: g.bool()}))
		case sessions.ProcStopping:
			if a.Effect != 0 {
				options = append(options, sessions.NewStopped(at, a.Effect, sessions.StopStopped))
			}
		}
	}
	for _, i := range s.Issues {
		op := i.Op
		if op.Effect == 0 {
			continue
		}
		ok, moved := g.pick(4) > 0, g.pick(5) == 0
		switch op.Phase {
		case sessions.PhaseFreezing:
			options = append(options, sessions.NewFrozen(at, sessions.Frozen{Effect: op.Effect, OK: ok, Cause: g.word(), Moved: moved,
				Live: g.live()}))
		case sessions.PhaseThawing:
			options = append(options, sessions.NewThawed(at, sessions.Thawed{Effect: op.Effect, Moved: moved, Live: g.live()}))
		case sessions.PhaseSaving:
			options = append(options, sessions.NewSaved(at, sessions.Saved{Effect: op.Effect, OK: ok, Cause: g.word(),
				Manifest: g.manifest(), Moved: moved, Live: g.live()}))
		case sessions.PhaseReleasing:
			outcome := sessions.ReleaseReleased
			if moved {
				outcome = sessions.ReleaseMoved
			} else if !ok {
				outcome = []string{sessions.ReleaseUnsaved, sessions.ReleaseFailed}[g.pick(2)]
			}
			options = append(options, sessions.NewReleased(at, sessions.Released{Effect: op.Effect, Outcome: outcome, Live: g.live()}))
		case sessions.PhaseRestoring:
			options = append(options, sessions.NewRestored(at, sessions.Restored{Effect: op.Effect, OK: ok, Pod: "p2", PodUID: "u2"}))
		case sessions.PhaseDropping:
			options = append(options, sessions.NewDropped(at, op.Effect))
		}
	}
	if len(options) == 0 {
		return sessions.Event{}, false
	}
	return options[g.pick(len(options))], true
}

// Next is an event for state s. Two inputs of R9 have moves of their own, as random times and
// agents almost never meet them: a pause at the exact time an open wait is due, and the end of a
// launch soon after it became ready, before any work report for it.
func (g *Gen) Next(s sessions.State) sessions.Event {
	if a, ok := g.newlyReady(s); ok && g.pick(3) == 0 {
		return g.briefEnd(s, a)
	}
	if w, ok := g.pausable(s); ok && g.pick(10) == 0 {
		return sessions.NewPauseSet(w.Until, true)
	}
	if g.pick(3) == 0 {
		if e, ok := g.followUp(s); ok {
			return e
		}
	}
	at := s.Now + genDeltas[g.pick(len(genDeltas))]
	// A park in flight holding an allocation is driven through its chain: back to the workflow, a new
	// admission, and the second move to backlog the rule of ops.go:35-43 answers.
	if k, back := g.heldPark(s); k != "" && g.pick(2) == 0 {
		if back == "" {
			return sessions.NewAdmitted(at, k, int64(g.pick(4)+1))
		}
		return sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: k, Status: back, Rank: int64(g.pick(4)),
			Pod: genPods[g.pick(len(genPods))]})
	}
	if g.pick(20) == 0 && at > 0 {
		at = s.Now - 1
	}
	key, iss := g.agent(s)
	switch g.pick(43) {
	case 0, 1, 2:
		if g.pick(6) == 0 {
			iss = g.issue()
		}
		return sessions.NewDesired(at, sessions.Desired{Agent: key, Issue: iss, Role: g.word(),
			Backend: []string{"claude", "codex"}[g.pick(2)], Profile: g.word(), NoPlugin: g.pick(4) == 0,
			Wants: g.wants(iss == ""), TaskStopped: g.pick(6) == 0, Kept: g.conversation()})
	case 3, 4:
		var owners []string
		for range g.pick(3) {
			k, _ := g.agent(s)
			owners = append(owners, k)
		}
		// An issue whose park in flight holds an allocation goes back to the workflow, and from there
		// to the backlog again, so the second move reaches the rule that keeps the park's allocation
		// (ops.go:35-43).
		if k, back := g.heldPark(s); back != "" {
			return sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: k, Status: back, Rank: int64(g.pick(4)),
				Owners: owners, Pod: genPods[g.pick(len(genPods))]})
		}
		return sessions.NewIssueFacts(at, sessions.IssueFacts{Issue: g.issue(), Status: genStatuses[g.pick(len(genStatuses))],
			Rank: int64(g.pick(4)), Owners: owners, Pod: genPods[g.pick(len(genPods))]})
	case 5, 6:
		// A run admitted while a park holds an allocation gives the second move something to give back.
		if k, _ := g.heldPark(s); k != "" && g.pick(2) == 0 {
			return sessions.NewAdmitted(at, k, int64(g.pick(4)+1))
		}
		return sessions.NewAdmitted(at, g.issue(), int64(g.pick(4)))
	case 7:
		return sessions.NewPauseSet(at, g.pick(3) == 0)
	case 8:
		return sessions.NewReplacePod(at, g.issue(), g.word())
	case 9:
		var kinds []string
		for _, k := range genDrift {
			if g.bool() {
				kinds = append(kinds, k)
			}
		}
		return sessions.NewDrift(at, sessions.Drift{Issue: g.issue(), PodUID: genUIDs[g.pick(len(genUIDs))], Kinds: kinds})
	case 10:
		return sessions.NewPodSeen(at, sessions.PodSeen{Issue: g.issue(), Pod: genPods[g.pick(len(genPods))],
			PodUID: genUIDs[g.pick(len(genUIDs))], Volume: g.word()})
	case 11:
		return sessions.NewNeed(at, key, genRefs[g.pick(len(genRefs))])
	case 12:
		return sessions.NewNoNeed(at, key, genRefs[g.pick(len(genRefs))])
	case 13:
		return sessions.NewRetry(at, sessions.Retry{Agent: key, By: g.word(), Fresh: g.bool(), Force: g.bool()})
	case 14:
		return sessions.NewWaitDeclared(at, sessions.WaitDeclared{Wait: genWaits[g.pick(len(genWaits))], Agent: key,
			Run: g.word(), For: []core.Time{-1, 0, 1000, 60_000, 3_600_000}[g.pick(5)]})
	case 15:
		// Now and then a cause the core refuses from outside: woken, new_wait, or a word it does not know.
		causes := []string{sessions.WaitEndedTask, sessions.WaitEndedNews, sessions.WaitEndedFresh, sessions.WaitEndedRunEnd,
			sessions.WaitEndedTask, sessions.WaitEndedNews, sessions.WaitEndedFresh, sessions.WaitEndedRunEnd, "woken", "new_wait",
			"no such cause"}
		return sessions.NewWaitEnded(at, sessions.WaitEnded{Agent: key, Wait: []string{"", "w1", "w2"}[g.pick(3)],
			Cause: causes[g.pick(len(causes))], Task: g.word()})
	case 16:
		return sessions.NewForget(at, key, g.word())
	case 17:
		return sessions.NewStopAsked(at, key, g.word())
	case 18:
		return sessions.NewEnded(at, g.ended(s))
	case 19:
		var ended []sessions.Ended
		for range g.pick(3) {
			ended = append(ended, g.ended(s))
		}
		return sessions.NewPodEnded(at, sessions.PodEnded{Pod: genPods[g.pick(len(genPods))], Ended: ended})
	case 20:
		var live, gone []sessions.Process
		for range g.pick(3) {
			live = append(live, g.process(s))
		}
		for range g.pick(2) {
			gone = append(gone, g.process(s))
		}
		return sessions.NewInventory(at, sessions.Inventory{Complete: g.bool(), Live: live, Gone: gone})
	case 21:
		return sessions.NewStale(at, sessions.Stale{Agent: key, Launch: g.launch(s, key),
			What: []string{sessions.StaleAddress, sessions.StaleProfile}[g.pick(2)]})
	case 22, 23:
		return sessions.NewRegistered(at, sessions.Registered{Agent: key, Launch: g.launch(s, key), Session: g.word(),
			File: g.word(), Profile: g.word(), Plugin: int64(g.pick(4)), Born: core.Time(g.pick(3) * 1000)})
	case 24:
		return sessions.NewRegisterRefused(at, sessions.RegisterRefused{Agent: key, Launch: g.launch(s, key),
			Cause: []string{sessions.RefusedAnotherSession, sessions.RefusedNamesHeld, sessions.RefusedRefused}[g.pick(3)]})
	case 25, 26:
		return sessions.NewReady(at, key, g.launch(s, key))
	case 27:
		return sessions.NewBegin(at, g.effect(s, sessions.EffectFreezePod, sessions.EffectThawPod, sessions.EffectSaveWork,
			sessions.EffectReleasePod, sessions.EffectRestoreWork, sessions.EffectDropSaved))
	case 28:
		return sessions.NewSpawned(at, sessions.Spawned{Effect: g.effect(s, sessions.EffectStartSession),
			Pod: genPods[g.pick(len(genPods))], PodUID: genUIDs[g.pick(len(genUIDs))]})
	case 29:
		facts := []string{sessions.FactSessionMissing, sessions.FactResumeDirectoryUnknown, sessions.FactLookupUnavailable,
			sessions.FactNamesHeld, sessions.FactPromptTooLarge, sessions.FactStoreUnavailable, sessions.FactLifecycleClosed,
			sessions.FactPodAwaitsReplacement, sessions.FactRefused}
		return sessions.NewStartRefused(at, sessions.StartRefused{Effect: g.effect(s, sessions.EffectStartSession),
			Fact: facts[g.pick(len(facts))], Text: g.word()})
	case 30:
		return sessions.NewStopped(at, g.effect(s, sessions.EffectStopSession),
			[]string{sessions.StopStopped, sessions.StopAbsent, sessions.StopRefused}[g.pick(3)])
	case 31:
		return sessions.NewFrozen(at, sessions.Frozen{Effect: g.effect(s, sessions.EffectFreezePod), OK: g.pick(3) > 0, Cause: g.word(),
			Moved: g.pick(6) == 0, Live: g.live()})
	case 32:
		return sessions.NewThawed(at, sessions.Thawed{Effect: g.effect(s, sessions.EffectThawPod), Moved: g.pick(6) == 0,
			Live: g.live()})
	case 33:
		return sessions.NewSaved(at, sessions.Saved{Effect: g.effect(s, sessions.EffectSaveWork), OK: g.pick(3) > 0,
			Cause: g.word(), Manifest: g.manifest(), Moved: g.pick(6) == 0, Live: g.live()})
	case 34:
		return sessions.NewReleased(at, sessions.Released{Effect: g.effect(s, sessions.EffectReleasePod),
			Outcome: []string{sessions.ReleaseReleased, sessions.ReleaseReleased, sessions.ReleaseUnsaved, sessions.ReleaseFailed,
				sessions.ReleaseMoved}[g.pick(5)],
			Cause: g.word(), Live: g.live()})
	case 35:
		return sessions.NewRestored(at, sessions.Restored{Effect: g.effect(s, sessions.EffectRestoreWork), OK: g.pick(3) > 0,
			Cause: g.word(), Pod: genPods[g.pick(len(genPods))], PodUID: genUIDs[g.pick(len(genUIDs))], Volume: g.word()})
	case 36:
		return sessions.NewDropped(at, g.effect(s, sessions.EffectDropSaved))
	case 37:
		switch g.pick(3) {
		case 0:
			return sessions.NewReplace(at, sessions.ReplaceAsked{Agent: key, Launch: g.launch(s, key),
				When: []string{sessions.ReplaceNow, sessions.ReplaceTurnEnd}[g.pick(2)], Reason: g.word()})
		case 1:
			return sessions.NewFail(at, sessions.Fail{Agent: key, Launch: g.launch(s, key), Cause: g.word()})
		default:
			return sessions.NewProgress(at, key)
		}
	case 38:
		return sessions.NewWork(at, key, sessions.Work{Busy: g.bool(), Owes: g.bool(), Queued: g.bool(), Quiet: g.bool()})
	case 39:
		if len(s.Waits) > 0 && g.pick(5) > 0 {
			w := s.Waits[g.pick(len(s.Waits))]
			return sessions.NewWorkPoint(at, sessions.KindWait, w.Agent+"/"+w.ID, w.Episode)
		}
		return sessions.NewWorkPoint(at, []string{sessions.KindWait, "deliver"}[g.pick(2)], []string{"a1/w1", "a3/w2", "w1"}[g.pick(3)],
			int64(g.pick(4)))
	case 40:
		return sessions.NewReleaseKept(at, g.keptIssue(s), g.word())
	default:
		if g.pick(8) == 0 {
			return sessions.NewRestart(at)
		}
		return sessions.NewTick(at)
	}
}

// heldPark steers an issue through the two moves to backlog that reach the rule keeping a park's
// allocation (ops.go:35-43): a first move while a restore or drop is in flight schedules the park
// with the run's allocation, the return to the workflow and a new admission give the second move
// something to give back, and the second move is the one the rule answers.
func (g *Gen) heldPark(s sessions.State) (string, sessions.Status) {
	for _, i := range s.Issues {
		if (i.Op.Phase != sessions.PhaseRestoring && i.Op.Phase != sessions.PhaseDropping) || g.pick(4) == 0 {
			continue
		}
		if i.Op.Then != sessions.OpPark || i.Op.Admission == 0 {
			if i.Status != sessions.Backlog && i.Admission != 0 {
				return i.Key, sessions.Backlog
			}
			continue
		}
		if i.Status == sessions.Backlog {
			return i.Key, sessions.Workflow
		}
		if i.Admission != 0 && i.Admission != i.Op.Admission {
			return i.Key, sessions.Backlog
		}
		return i.Key, ""
	}
	return "", ""
}

// keptIssue is, most of the time, an issue whose operation keeps a volume no pod holds, where one
// does, so release_kept meets the rule it is for.
func (g *Gen) keptIssue(s sessions.State) string {
	for _, i := range s.Issues {
		if i.Op.Kind != sessions.OpNone && i.PodUID == "" && i.Volume != "" && g.pick(5) > 0 {
			return i.Key
		}
	}
	return g.issue()
}

// some is an element of xs that meets ok, searched from a random place, where one does.
func some[T any](g *Gen, xs []T, ok func(T) bool) (T, bool) {
	var none T
	if len(xs) == 0 {
		return none, false
	}
	from := g.pick(len(xs))
	for k := range xs {
		if x := xs[(from+k)%len(xs)]; ok(x) {
			return x, true
		}
	}
	return none, false
}

// newlyReady records the ready launches of s and answers one that was not ready in the state Next
// read before, where one is.
func (g *Gen) newlyReady(s sessions.State) (sessions.Agent, bool) {
	fresh, found := some(g, s.Agents, func(a sessions.Agent) bool {
		l, seen := g.ready[a.Key]
		return a.Proc == sessions.ProcReady && (!seen || l != a.Launch)
	})
	clear(g.ready)
	for _, a := range s.Agents {
		if a.Proc == sessions.ProcReady {
			g.ready[a.Key] = a.Launch
		}
	}
	return fresh, found
}

// briefEnd ends a's launch, by its own end or its pod's, within a second of its ready.
func (g *Gen) briefEnd(s sessions.State, a sessions.Agent) sessions.Event {
	at := s.Now + []core.Time{0, 1, 1000}[g.pick(3)]
	x := sessions.Ended{Agent: a.Key, Launch: a.Launch, Cause: g.word(), OOM: g.pick(4) == 0, Outside: g.pick(4) == 0}
	if g.bool() {
		return sessions.NewEnded(at, x)
	}
	return sessions.NewPodEnded(at, sessions.PodEnded{Pod: a.Pod, Ended: []sessions.Ended{x}})
}

// pausable is an open wait whose time has not passed, of an agent on an issue, while no pause
// holds: a pause at its Until withdraws it at the instant it falls due. A controller's wait is left
// out, as a pause does not withdraw it.
func (g *Gen) pausable(s sessions.State) (sessions.Wait, bool) {
	if s.Paused {
		return sessions.Wait{}, false
	}
	return some(g, s.Waits, func(w sessions.Wait) bool {
		i := slices.IndexFunc(s.Agents, func(a sessions.Agent) bool { return a.Key == w.Agent })
		return w.Episode != 0 && w.Until >= s.Now && i >= 0 && s.Agents[i].Issue != ""
	})
}
