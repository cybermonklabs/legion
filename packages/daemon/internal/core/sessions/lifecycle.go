package sessions

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func byWant(x, y Want) int {
	return cmp.Or(cmp.Compare(x.Reason, y.Reason), cmp.Compare(x.Ref, y.Ref))
}

func byHold(x, y PodHold) int { return cmp.Compare(x.Pod, y.Pod) }

func (st *stepping) desired(ev Desired) {
	i, ok := st.agentAt(ev.Agent)
	if ok && st.s.Agents[i].Issue != ev.Issue {
		return
	}
	if !ok {
		st.s.Agents = put(st.s.Agents, Agent{Key: ev.Agent, Issue: ev.Issue, Proc: ProcDown, Conversation: ev.Kept},
			func(x, y Agent) int { return cmp.Compare(x.Key, y.Key) })
		i, _ = st.agentAt(ev.Agent)
	}
	a := &st.s.Agents[i]
	var wants []Want
	for _, w := range ev.Wants {
		if w.Reason != ReasonNotice {
			wants = append(wants, w)
		}
	}
	for _, w := range a.Wants {
		if w.Reason == ReasonNotice {
			wants = append(wants, w)
		}
	}
	slices.SortStableFunc(wants, byWant)
	a.Wants = slices.CompactFunc(wants, func(x, y Want) bool { return byWant(x, y) == 0 })
	a.Role, a.Backend, a.Profile, a.NoPlugin, a.TaskStopped = ev.Role, ev.Backend, ev.Profile, ev.NoPlugin, ev.TaskStopped
	if p := st.wantPlanAgent(*a); p != "" && a.Conversation.PlanAgent != "" && p != a.Conversation.PlanAgent {
		a.Fresh, a.FreshWhy = true, "another agent's step"
		if live(a.Proc) {
			askReplace(a, ReplaceTurnEnd, "another agent's step")
		}
	}
}

// askReplace asks for a's replacement at when, unless one is asked for now already.
func askReplace(a *Agent, when, why string) {
	if when == ReplaceNow || a.Replace.When != ReplaceNow {
		a.Replace = Replace{When: when, Reason: why}
	}
}

func (st *stepping) need(ev Need, add bool) {
	i, ok := st.agentAt(ev.Agent)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	w := Want{Reason: ReasonNotice, Ref: ev.Ref}
	j, found := slices.BinarySearchFunc(a.Wants, w, byWant)
	switch {
	case add && !found:
		a.Wants = slices.Insert(a.Wants, j, w)
	case !add && found:
		a.Wants = removed(a.Wants, j)
	}
}

func (st *stepping) retry(ev Retry) {
	i, ok := st.agentAt(ev.Agent)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	switch {
	case a.Proc == ProcFailed:
		a.Proc, a.Failure, a.FailureText, a.Failures = ProcDown, "", "", nil
		a.Deaths, a.RetryAt, a.Retries = 0, 0, 0
		if ev.Fresh {
			a.Fresh, a.FreshWhy = true, "retry by "+ev.By
		}
	case ev.Force && a.Proc == ProcStopping:
		st.settleDown(i)
	}
}

func (st *stepping) forget(ev Asked) {
	i, ok := st.agentAt(ev.Agent)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	a.Fresh, a.FreshWhy = true, "fresh session asked by "+ev.By
	if live(a.Proc) {
		askReplace(a, ReplaceTurnEnd, "fresh session")
	}
}

func (st *stepping) stopAsked(ev Asked) {
	if i, ok := st.agentAt(ev.Agent); ok && live(st.s.Agents[i].Proc) {
		st.stop(i, "stopped by "+ev.By)
	}
}

// launchOf is the index of the agent whose current launch launch is.
func (st *stepping) launchOf(agent string, launch int64) (int, bool) {
	i, ok := st.agentAt(agent)
	return i, ok && st.s.Agents[i].Launch == launch
}

// effectOf is the index of the agent whose start or stop in flight is effect.
func (st *stepping) effectOf(effect core.EffectID) (int, bool) {
	for i, a := range st.s.Agents {
		if a.Effect == effect {
			return i, true
		}
	}
	return 0, false
}

func (st *stepping) spawned(ev Spawned) {
	i, ok := st.effectOf(ev.Effect)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	if a.Proc != ProcLaunching && a.Proc != ProcRegistered {
		return
	}
	if a.Proc == ProcLaunching {
		a.Proc = ProcBooting
	}
	a.Pod = ev.Pod
	if h, ok := st.holdOf(a.Key, a.Launch); ok && st.s.Holds[h].Phase == HoldStarting {
		st.s.Holds[h].Phase, st.s.Holds[h].Until = HoldLoading, st.s.Now+st.l.PodLoadBound
	}
}

func (st *stepping) startRefused(ev StartRefused) {
	i, ok := st.effectOf(ev.Effect)
	if !ok || st.s.Agents[i].Proc != ProcLaunching {
		return
	}
	a := &st.s.Agents[i]
	st.removeHold(a.Key, a.Launch)
	a.Proc, a.Effect, a.Deadline, a.Recover = ProcDown, 0, 0, true
	switch ev.Fact {
	case FactSessionMissing:
		a.Fresh, a.FreshWhy = true, "gone"
	case FactResumeDirectoryUnknown:
		a.Fresh, a.FreshWhy, a.InPlaceOfResume = true, "resume_directory_unknown", true
	case FactLookupUnavailable:
		a.LookupUnavailable = true
	case FactNamesHeld:
		st.failAgent(i, "session_conflict", ev.Text)
	case FactPromptTooLarge:
		st.failAgent(i, "launch_refused", ev.Text)
	case FactStoreUnavailable, FactLifecycleClosed, FactPodAwaitsReplacement:
		a.RetryAt = st.s.Now + st.l.ProbeInterval
	default:
		st.chargeLaunch(i, "launch_refused")
	}
}

func (st *stepping) registered(ev Registered) {
	i, ok := st.launchOf(ev.Agent, ev.Launch)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	if a.Proc != ProcLaunching && a.Proc != ProcBooting {
		return
	}
	if !a.NoPlugin && ev.Plugin < st.l.PluginFloor {
		st.stop(i, "plugin below the floor")
		st.chargeLaunch(i, "stale_plugin")
		return
	}
	old := a.Conversation.Session
	a.Proc, a.Deadline, a.Plugin = ProcRegistered, st.s.Now+st.l.ReadyBound, ev.Plugin
	a.Conversation = Conversation{Session: ev.Session, File: ev.File, PlanAgent: st.wantPlanAgent(*a), Profile: ev.Profile, Born: ev.Born}
	if a.ByAgentLaunch == a.Launch && ev.Session == old {
		a.ByAgentLaunch = 0
	}
	if h, ok := st.holdOf(a.Key, a.Launch); ok {
		st.s.Holds[h].Phase, st.s.Holds[h].Until = HoldSettling, st.s.Now+st.l.PodLoadSettle
	}
}

func (st *stepping) registerRefused(ev RegisterRefused) {
	i, ok := st.launchOf(ev.Agent, ev.Launch)
	if !ok || !starting(st.s.Agents[i].Proc) {
		return
	}
	a := &st.s.Agents[i]
	switch ev.Cause {
	case RefusedAnotherSession:
		if a.ByAgentLaunch == a.Launch {
			st.stop(i, "resume by id gave another session")
			a = &st.s.Agents[i]
			a.Fresh, a.FreshWhy = true, "not_resumed_by_id"
		}
	case RefusedNamesHeld:
		st.failAgent(i, "session_conflict", "")
	default:
		st.failAgent(i, "launch_refused", "")
	}
}

func (st *stepping) ready(ev AgentLaunch) {
	i, ok := st.launchOf(ev.Agent, ev.Launch)
	if !ok || st.s.Agents[i].Proc != ProcRegistered {
		return
	}
	a := &st.s.Agents[i]
	a.Proc, a.Deadline, a.Failures, a.Recover, a.Retries, a.InPlaceOfResume, a.OwedSince = ProcReady, 0, nil, false, 0, false, 0
	abandoned := a.AbandonedWhy
	a.AbandonedWhy = ""
	st.emit(Effect{Kind: EffectUp, Up: Up{Agent: a.Key, Launch: a.Launch, Abandoned: abandoned}})
	st.emit(Effect{Kind: EffectTellReady, Launch: AgentLaunch{Agent: ev.Agent, Launch: ev.Launch}})
}

func (st *stepping) ended(ev Ended) {
	i, ok := st.launchOf(ev.Agent, ev.Launch)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	if a.Proc == ProcStopping {
		st.settleDown(i)
		return
	}
	if !live(a.Proc) {
		return
	}
	prev := a.Proc
	st.removeHold(a.Key, a.Launch)
	st.emit(Effect{Kind: EffectDown, Down: Down{Agent: a.Key, Launch: a.Launch, Cause: ev.Cause, OOM: ev.OOM, Cut: true}})
	if a.Issue == "" {
		a.Ends++
	}
	if prev != ProcReady && !ev.Outside {
		st.chargeLaunch(i, "died")
	}
	if prev == ProcReady && !ev.Outside && a.Work.Owes {
		a.Deaths++
		if a.Deaths >= st.l.LaunchFailureLimit {
			a.Failure = "died"
			st.tellFailed(i, "died")
		} else {
			a.RetryAt = st.s.Now + st.backoff(a.Deaths)
		}
	}
	a.Recover, a.Effect, a.Deadline, a.Replace = true, 0, 0, Replace{}
	a.Proc = ProcDown
	if a.Failure != "" {
		a.Proc = ProcFailed
	}
}

func (st *stepping) inventory(ev Inventory) {
	listedIn := func(list []Process, a Agent) bool {
		return slices.ContainsFunc(list, func(p Process) bool { return p.Agent == a.Key && p.Launch == a.Launch })
	}
	for _, a := range slices.Clone(st.s.Agents) {
		if a.Proc != ProcBooting && a.Proc != ProcRegistered && a.Proc != ProcReady && a.Proc != ProcStopping {
			continue
		}
		if (ev.Complete && !listedIn(ev.Live, a)) || (!ev.Complete && listedIn(ev.Gone, a)) {
			st.ended(Ended{Agent: a.Key, Launch: a.Launch, Cause: "gone across the daemon's restart", Outside: true})
		}
	}
	for _, p := range ev.Live {
		i, ok := st.launchOf(p.Agent, p.Launch)
		if ok && (live(st.s.Agents[i].Proc) || st.s.Agents[i].Proc == ProcStopping) {
			continue
		}
		st.emit(Effect{Kind: EffectStopSession, StopSession: StopSession{Agent: p.Agent, Launch: p.Launch, Why: "orphan"}})
	}
}

func (st *stepping) stale(ev Stale) {
	i, ok := st.launchOf(ev.Agent, ev.Launch)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	switch {
	case a.Proc == ProcReady && ev.What == StaleAddress:
		a.Replace = Replace{When: ReplaceNow, Reason: "stale address"}
	case a.Proc == ProcReady && ev.What == StaleProfile:
		askReplace(a, ReplaceTurnEnd, "stale role profile")
	case (a.Proc == ProcBooting || a.Proc == ProcRegistered) && ev.What == StaleAddress:
		st.stop(i, "stale address")
		st.s.Agents[i].Recover = true
	}
}

func (st *stepping) stopped(ev Stopped) {
	i, ok := st.effectOf(ev.Effect)
	if !ok || st.s.Agents[i].Proc != ProcStopping {
		return
	}
	switch ev.Outcome {
	case StopStopped, StopAbsent:
		st.settleDown(i)
	default:
		st.s.Agents[i].Effect, st.s.Agents[i].Deadline = 0, st.s.Now+st.l.StopRetry
	}
}

func (st *stepping) replace(ev ReplaceAsked) {
	i, ok := st.launchOf(ev.Agent, ev.Launch)
	if !ok {
		return
	}
	a := &st.s.Agents[i]
	if a.Proc == ProcReady && (ev.When == ReplaceNow || a.Replace.When == "") {
		a.Replace = Replace{When: ev.When, Reason: ev.Reason}
	}
}

func (st *stepping) fail(ev Fail) {
	if i, ok := st.launchOf(ev.Agent, ev.Launch); ok && live(st.s.Agents[i].Proc) {
		st.failAgent(i, ev.Cause, "")
	}
}

func (st *stepping) progress(agent string) {
	if i, ok := st.agentAt(agent); ok {
		st.s.Agents[i].Deaths = 0
		if st.s.Agents[i].Issue == "" {
			st.s.Agents[i].Ends = 0
		}
	}
}

func (st *stepping) work(agent string, w Work) {
	if i, ok := st.agentAt(agent); ok {
		st.s.Agents[i].Work = w
	}
}

func (st *stepping) registrationDue(key string) {
	i, ok := st.agentAt(key)
	if !ok || !starting(st.s.Agents[i].Proc) || !st.isDue(st.s.Agents[i].Deadline) {
		return
	}
	st.stop(i, "never registered")
	st.chargeLaunch(i, "never_registered")
	if a := &st.s.Agents[i]; a.Mode == ModeByAgent {
		a.Fresh, a.FreshWhy = true, "not_resumed_by_id"
	}
}

func (st *stepping) restopDue(key string) {
	i, ok := st.agentAt(key)
	if !ok {
		return
	}
	a := st.s.Agents[i]
	if a.Proc != ProcStopping || a.Effect != 0 || !st.isDue(a.Deadline) {
		return
	}
	id := st.emit(Effect{Kind: EffectStopSession, StopSession: StopSession{Agent: a.Key, Launch: a.Launch, Why: a.StopWhy,
		Release: st.issueOf(a).Status == Closed}})
	st.s.Agents[i].Effect, st.s.Agents[i].Deadline = id, st.s.Now+st.l.StopRetry
}

func (st *stepping) holdDue(pod string) {
	j, ok := slices.BinarySearchFunc(st.s.Holds, PodHold{Pod: pod}, byHold)
	if ok && st.isDue(st.s.Holds[j].Until) {
		st.s.Holds = removed(st.s.Holds, j)
	}
}

// stop sends the stop of a's launch and tells the delivery core its session is cut; a busy agent's
// down carries why, so the delivery core can tell the next session what cut its work.
func (st *stepping) stop(i int, why string) {
	a := st.s.Agents[i]
	id := st.emit(Effect{Kind: EffectStopSession, StopSession: StopSession{Agent: a.Key, Launch: a.Launch, Why: why,
		Release: st.issueOf(a).Status == Closed}})
	p := &st.s.Agents[i]
	p.Proc, p.Effect, p.Deadline, p.StopWhy, p.Replace = ProcStopping, id, st.s.Now+st.l.StopBound, why, Replace{}
	st.removeHold(a.Key, a.Launch)
	cause := ""
	if a.Work.Busy {
		cause = why
	}
	st.emit(Effect{Kind: EffectDown, Down: Down{Agent: a.Key, Launch: a.Launch, Cause: cause, Cut: true}})
}

func (st *stepping) settleDown(i int) {
	a := &st.s.Agents[i]
	a.Proc = ProcDown
	if a.Failure != "" {
		a.Proc = ProcFailed
	}
	a.Effect, a.Deadline, a.StopWhy = 0, 0, ""
	st.removeHold(a.Key, a.Launch)
}

// chargeLaunch counts a failed launch in the window; the count at the limit fails the agent.
func (st *stepping) chargeLaunch(i int, cause string) {
	a := &st.s.Agents[i]
	var failures []core.Time
	for _, t := range a.Failures {
		if st.s.Now-t < st.l.LaunchWindow {
			failures = append(failures, t)
		}
	}
	failures = append(failures, st.s.Now)
	if n := int64(len(failures)); n > st.l.LaunchFailureLimit && st.l.LaunchFailureLimit > 0 {
		failures = failures[n-st.l.LaunchFailureLimit:]
	}
	a.Failures = failures
	if int64(len(failures)) >= st.l.LaunchFailureLimit {
		a.Failure = cause
		st.tellFailed(i, cause)
		if a.Proc == ProcDown {
			a.Proc = ProcFailed
		}
		return
	}
	a.RetryAt = st.s.Now + st.backoff(int64(len(failures)))
}

func (st *stepping) failAgent(i int, cause, text string) {
	a := &st.s.Agents[i]
	a.Failure, a.FailureText = cause, text
	st.tellFailed(i, cause)
	if live(a.Proc) {
		st.stop(i, "failed")
		return
	}
	a.Proc = ProcFailed
}

func (st *stepping) tellFailed(i int, cause string) {
	a := st.s.Agents[i]
	st.emit(Effect{Kind: EffectTell, Tell: Tell{Notice: "failed:" + a.Key + ":" + strconv.FormatInt(a.Launch, 10),
		To: st.ownerOf(a), Issue: a.Issue, Cause: cause}})
}

func (st *stepping) backoff(n int64) core.Time {
	return min(st.l.LaunchBackoff<<shift(n-1, st.l.LaunchBackoffDoublings), st.l.LaunchBackoffMax)
}

// shift is min(k, limit), never below 0, so a shift by it is defined for every k and limit.
func shift(k, limit int64) int64 {
	return max(min(k, limit), 0)
}

func (st *stepping) holdOf(agent string, launch int64) (int, bool) {
	for j, h := range st.s.Holds {
		if h.Agent == agent && h.Launch == launch {
			return j, true
		}
	}
	return 0, false
}

func (st *stepping) removeHold(agent string, launch int64) {
	if j, ok := st.holdOf(agent, launch); ok {
		st.s.Holds = removed(st.s.Holds, j)
	}
}
