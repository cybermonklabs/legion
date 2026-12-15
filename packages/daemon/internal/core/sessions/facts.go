package sessions

import (
	"cmp"
	"slices"
)

// ownerOperator is the owner of what no agent owns: a person.
const ownerOperator = "operator"

func (st *stepping) agentAt(key string) (int, bool) {
	return slices.BinarySearchFunc(st.s.Agents, key, func(a Agent, k string) int { return cmp.Compare(a.Key, k) })
}

func (st *stepping) issueAt(key string) (int, bool) {
	return slices.BinarySearchFunc(st.s.Issues, key, func(i Issue, k string) int { return cmp.Compare(i.Key, k) })
}

// issueOf is a's issue, the zero issue for the controller or an issue the core has no facts of.
func (st *stepping) issueOf(a Agent) Issue {
	if a.Issue == "" {
		return Issue{}
	}
	if i, ok := st.issueAt(a.Issue); ok {
		return st.s.Issues[i]
	}
	return Issue{}
}

// controller is the key of the first agent, in key order, with no issue; "" when none is.
func (st *stepping) controller() string {
	for _, a := range st.s.Agents {
		if a.Issue == "" {
			return a.Key
		}
	}
	return ""
}

func starting(p Proc) bool {
	return p == ProcLaunching || p == ProcBooting || p == ProcRegistered
}

func live(p Proc) bool {
	return starting(p) || p == ProcReady
}

func (st *stepping) blocked(a Agent) string {
	if a.Issue == "" {
		return ""
	}
	switch {
	case st.issueOf(a).Status == Backlog:
		return BlockedBacklog
	case st.s.Paused:
		return BlockedPaused
	case a.TaskStopped:
		return BlockedTaskStopped
	}
	return ""
}

func (st *stepping) recipient(a Agent) bool {
	if a.Proc == ProcFailed || st.blocked(a) != "" {
		return false
	}
	i := st.issueOf(a)
	return a.Issue == "" || (i.Status == Workflow && i.Admission != 0 && i.Op.Kind != OpPark)
}

// eligible says whether w wants a session of a now. A desired session is the agent of an open step,
// the retro, the merger, the production check or a notice's recipient (INFRA-6532 R9): a want of
// reason architect is none of them. The stopped task wants no agent (INFRA-3570 v51 R42). An
// issue's agent is wanted only while its issue is in the workflow, where the retro and the
// production check run too.
func (st *stepping) eligible(w Want, a Agent) bool {
	i := st.issueOf(a)
	switch w.Reason {
	case ReasonController:
		return a.Issue == ""
	case ReasonStep, ReasonMerger:
		return i.Status == Workflow && i.Admission != 0 && !st.s.Paused && !a.TaskStopped
	case ReasonRetro, ReasonCheck:
		return i.Status == Workflow && !st.s.Paused && !a.TaskStopped
	case ReasonNotice:
		return st.recipient(a)
	}
	return false
}

func (st *stepping) wanted(a Agent) bool {
	return slices.ContainsFunc(a.Wants, func(w Want) bool { return st.eligible(w, a) })
}

func (st *stepping) workWanted(a Agent) bool {
	return slices.ContainsFunc(a.Wants, func(w Want) bool { return w.Reason != ReasonNotice && st.eligible(w, a) })
}

func assigned(a Agent) bool {
	return slices.ContainsFunc(a.Wants, func(w Want) bool { return w.Reason != ReasonNotice })
}

func (st *stepping) held(a Agent) bool {
	op := st.issueOf(a).Op
	return a.Issue != "" && op.Kind != OpNone && op.Phase != PhaseDropping
}

func (st *stepping) frozenAgent(a Agent) bool {
	return a.Issue != "" && st.issueOf(a).Op.Frozen
}

func (st *stepping) gated(a Agent) bool {
	return a.Issue != "" && st.issueOf(a).Pod != ""
}

// wantHead and wantPlanAgent read the first eligible want, in list order, that names one.
func (st *stepping) wantHead(a Agent) string {
	for _, w := range a.Wants {
		if w.Head != "" && st.eligible(w, a) {
			return w.Head
		}
	}
	return ""
}

func (st *stepping) wantPlanAgent(a Agent) string {
	for _, w := range a.Wants {
		if w.PlanAgent != "" && st.eligible(w, a) {
			return w.PlanAgent
		}
	}
	return ""
}

func (st *stepping) stalePlugin(a Agent) bool {
	return !a.NoPlugin && a.Plugin < st.l.PluginFloor
}

func (st *stepping) headMoved(a Agent) bool {
	head := st.wantHead(a)
	return head != "" && head != a.LaunchHead
}

func (st *stepping) beforeTask(a Agent) bool {
	return a.Proc == ProcReady && ((st.stalePlugin(a) && a.Issue != "") || st.headMoved(a))
}

func (st *stepping) sendable(a Agent) bool {
	return a.Proc == ProcReady && st.wanted(a) && !st.held(a) && a.Replace.When != ReplaceNow && !st.beforeTask(a)
}

// owners is a's issue's owners without a itself, nil for the controller.
func (st *stepping) owners(a Agent) []string {
	if a.Issue == "" {
		return nil
	}
	var out []string
	for _, o := range st.issueOf(a).Owners {
		if o != a.Key {
			out = append(out, o)
		}
	}
	return out
}

func (st *stepping) ownerOf(a Agent) string {
	if a.Issue == "" {
		return ownerOperator
	}
	if o := st.owners(a); len(o) > 0 {
		return o[0]
	}
	if c := st.controller(); c != "" {
		return c
	}
	return ownerOperator
}

func (st *stepping) ownerOfIssue(key string) string {
	if i, ok := st.issueAt(key); ok && len(st.s.Issues[i].Owners) > 0 {
		return st.s.Issues[i].Owners[0]
	}
	if c := st.controller(); c != "" {
		return c
	}
	return ownerOperator
}

func (st *stepping) hasWait(agent string) bool {
	_, ok := st.waitOf(agent)
	return ok
}

func (st *stepping) factsOf(a Agent) Facts {
	return Facts{
		Launch:     a.Launch,
		Ready:      a.Proc == ProcReady,
		Sendable:   st.sendable(a),
		Recipient:  st.recipient(a),
		Blocked:    st.blocked(a),
		Frozen:     st.frozenAgent(a),
		Controller: a.Issue == "",
		Owner:      st.ownerOf(a),
		Owners:     st.owners(a),
		Waiting:    st.hasWait(a.Key),
		Role:       a.Role,
	}
}

func sameFacts(x, y Facts) bool {
	return x.Launch == y.Launch && x.Ready == y.Ready && x.Sendable == y.Sendable && x.Recipient == y.Recipient &&
		x.Blocked == y.Blocked && x.Frozen == y.Frozen && x.Controller == y.Controller && x.Owner == y.Owner &&
		slices.Equal(x.Owners, y.Owners) && x.Waiting == y.Waiting && x.Role == y.Role
}
