package sessions

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const backendClaude = "claude"

// reconcile is one round of the settle loop: each issue's operation, then each agent's rule, then
// the launch line, then the due waits of agents wanted again.
func (st *stepping) reconcile() {
	for i := range st.s.Issues {
		st.opStep(i)
	}
	st.openReplacements()
	for i := range st.s.Agents {
		st.markOwed(i)
		st.agentRule(i)
	}
	st.line()
	st.wakeDue()
}

func (st *stepping) markOwed(i int) {
	a := &st.s.Agents[i]
	switch {
	case !st.workWanted(*a):
		a.OwedSince = 0
	case a.Proc != ProcReady && a.OwedSince == 0:
		a.OwedSince = st.s.Now
	}
}

// agentRule applies the first of R0 to R5 whose condition holds for agent i.
func (st *stepping) agentRule(i int) {
	a := st.s.Agents[i]
	ctl := a.Issue == ""
	wanted := st.wanted(a)
	switch {
	case ctl && a.Proc == ProcFailed:
		p := &st.s.Agents[i]
		if p.RetryAt == 0 {
			p.RetryAt = st.s.Now + min(st.l.ControllerRetryFirst<<shift(p.Retries, 20), st.l.ControllerRetryMax)
		} else if st.isDue(p.RetryAt) {
			p.Retries++
			p.Proc, p.Failure, p.FailureText, p.Failures, p.Deaths, p.RetryAt = ProcDown, "", "", nil, 0, 0
		}
	case live(a.Proc) && !wanted && !beforeStopping(st.issueOf(a).Op.Phase):
		if a.Proc != ProcReady || !a.Work.Busy {
			st.stop(i, "unwanted")
		}
	case a.Proc == ProcReady && wanted && !st.frozenAgent(a):
		if why := st.replaceWhy(a); why != "" {
			st.stop(i, why)
			st.s.Agents[i].Recover = true
		}
	case a.Proc == ProcWaiting && (!wanted || st.held(a)):
		st.s.Agents[i].Proc, st.s.Agents[i].Line = ProcDown, 0
	case a.Proc == ProcDown && wanted && !st.held(a) && (a.RetryAt == 0 || a.RetryAt <= st.s.Now):
		st.s.LastSeq++
		st.s.Agents[i].Proc, st.s.Agents[i].Line, st.s.Agents[i].RetryAt = ProcWaiting, st.s.LastSeq, 0
	case !ctl && a.Proc == ProcFailed && !assigned(a):
		p := &st.s.Agents[i]
		p.Proc, p.Failure, p.FailureText, p.Failures, p.Deaths = ProcDown, "", "", nil, 0
	}
}

// beforeStopping says an operation in phase has not yet saved the frozen work its agents' stop
// waits for.
func beforeStopping(phase OpPhase) bool {
	return phase == PhaseDraining || phase == PhaseFreezing || phase == PhaseSaving || phase == PhaseThawing
}

// replaceWhy is why R2 replaces the ready, wanted agent a, "" where it does not.
func (st *stepping) replaceWhy(a Agent) string {
	busy := a.Work.Busy
	switch {
	case a.Replace.When == ReplaceNow, a.Replace.When == ReplaceTurnEnd && !busy:
		return a.Replace.Reason
	case a.Issue == "" && st.stalePlugin(a) && !busy:
		return "plugin below the floor"
	case st.beforeTask(a) && a.Work.Queued && !busy:
		if st.stalePlugin(a) && a.Issue != "" {
			return "plugin below the floor"
		}
		return "the head moved"
	}
	return ""
}

func (st *stepping) rank(a Agent) int64 {
	if a.Issue == "" {
		return -1
	}
	return st.issueOf(a).Rank
}

func (st *stepping) hasStep(a Agent) bool {
	return slices.ContainsFunc(a.Wants, func(w Want) bool { return w.Reason == ReasonStep && st.eligible(w, a) })
}

func flag(b bool) int {
	if b {
		return 1
	}
	return 0
}

// line grants launches to the waiting agents in their order, past the pod holds and the start
// bucket.
func (st *stepping) line() {
	var waiting []int
	for i, a := range st.s.Agents {
		if a.Proc == ProcWaiting {
			waiting = append(waiting, i)
		}
	}
	slices.SortFunc(waiting, func(x, y int) int {
		ax, ay := st.s.Agents[x], st.s.Agents[y]
		return cmp.Or(cmp.Compare(st.rank(ax), st.rank(ay)), cmp.Compare(flag(ax.Recover), flag(ay.Recover)),
			cmp.Compare(flag(!st.hasStep(ax)), flag(!st.hasStep(ay))), cmp.Compare(ax.Line, ay.Line), cmp.Compare(ax.Key, ay.Key))
	})
	heldBack := false
	for _, i := range waiting {
		a := st.s.Agents[i]
		if st.gated(a) {
			if h, ok := st.holdAt(st.issueOf(a).Pod); ok && h.Agent != a.Key {
				continue
			}
		}
		if st.l.RatePerMinute > 0 && !st.exempt(a) {
			if heldBack {
				continue
			}
			iv := core.Time(60000 / st.l.RatePerMinute)
			t := max(st.s.RateTAT, st.s.Now)
			if t-st.s.Now > core.Time(st.l.RateBurst-1)*iv {
				heldBack = true
				continue
			}
			st.s.RateTAT = t + iv
		}
		st.grant(i)
	}
}

func (st *stepping) exempt(a Agent) bool {
	return a.OwedSince != 0 && st.s.Now >= a.OwedSince+st.l.RateExemptAfter
}

func (st *stepping) holdAt(pod string) (PodHold, bool) {
	j, ok := slices.BinarySearchFunc(st.s.Holds, PodHold{Pod: pod}, byHold)
	if !ok {
		return PodHold{}, false
	}
	return st.s.Holds[j], true
}

// grant starts launch Launch+1 of agent i in the mode launchMode chooses.
func (st *stepping) grant(i int) {
	a := &st.s.Agents[i]
	if a.Issue == "" {
		switch {
		case a.Ends >= st.l.ControllerSessionEnds:
			a.Fresh, a.FreshWhy, a.Ends = true, "session_ends", 0
		case st.l.ControllerSessionMaxAge > 0 && a.Conversation.Born != 0 && st.s.Now-a.Conversation.Born >= st.l.ControllerSessionMaxAge:
			a.Fresh, a.FreshWhy, a.Ends = true, "session_max_age", 0
		}
	}
	mode := launchMode(a)
	if mode == ModeFresh && (a.Conversation.Session != "" || a.Conversation.File != "") {
		a.Abandoned, a.AbandonedWhy, a.Conversation = a.Conversation, a.FreshWhy, Conversation{}
	}
	a.Fresh = false
	a.Launch++
	a.Mode, a.Proc, a.Line, a.Deadline, a.LaunchHead = mode, ProcLaunching, 0, st.s.Now+st.l.RegisterBound, st.wantHead(*a)
	if mode == ModeByAgent {
		a.ByAgentLaunch = a.Launch
	}
	issue := st.issueOf(*a)
	a.Effect = st.emit(Effect{Kind: EffectStartSession, StartSession: StartSession{Agent: a.Key, Launch: a.Launch, Issue: a.Issue,
		Role: a.Role, Pod: issue.Pod, Mode: mode, Resume: a.Conversation, FreshWhy: a.FreshWhy, InPlaceOfResume: a.InPlaceOfResume,
		Head: a.LaunchHead}})
	a.FreshWhy = ""
	if st.gated(*a) {
		st.s.Holds = put(st.s.Holds, PodHold{Pod: issue.Pod, Agent: a.Key, Launch: a.Launch, Phase: HoldStarting}, byHold)
	}
}

// launchMode is how a's next launch starts its conversation; where it chooses fresh for a reason of
// its own, FreshWhy says which.
func launchMode(a *Agent) string {
	c := a.Conversation
	switch {
	case a.Fresh:
		return ModeFresh
	case c.Session == "" && c.File == "":
		return ModeSpawn
	case c.File == "":
		switch {
		case a.Backend == backendClaude:
			a.FreshWhy = "claude_no_file"
			return ModeFresh
		case a.LookupUnavailable && a.ByAgentLaunch != 0:
			a.FreshWhy = "not_resumed_by_id"
			return ModeFresh
		case a.LookupUnavailable:
			return ModeByAgent
		}
		return ModeByID
	case a.Backend == backendClaude && a.Profile != c.Profile:
		a.FreshWhy = "profile_changed"
		return ModeFresh
	}
	return ModeFile
}
