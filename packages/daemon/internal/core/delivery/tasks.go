package delivery

import (
	"cmp"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func (st *stepping) taskReady(ev TaskReady) {
	if _, exists := st.taskOfID(ev.Agent, ev.Task); exists {
		return
	}
	si := st.ensureSession(ev.Agent)
	waiting := st.s.Sessions[si].Facts.Waiting
	if (ev.Entry > 0 && !ev.Resend && ev.Entry <= st.given(si, ev.Role)) || (ev.NewsOnly && st.holdsNonNews(ev.Agent)) ||
		(ev.Resend && waiting) {
		return
	}
	if waiting {
		st.emit(Effect{Kind: EffectWaitEnded, WaitEnded: WaitEnded{Agent: ev.Agent, Cause: "task", Task: ev.Task}})
	}
	carried := false
	for ti := 0; ti < len(st.s.Tasks); {
		u := st.s.Tasks[ti]
		if u.Agent != ev.Agent || u.Phase != TaskQueued ||
			!(u.NewsOnly || (u.Run == ev.Run && u.Role == ev.Role && u.Entry > 0 && u.Entry < ev.Entry)) {
			ti++
			continue
		}
		if u.Effect != 0 {
			st.cancel(u.Effect)
		}
		for i, o := range st.s.Owed {
			if carriedBy(u)(o) {
				st.s.Owed[i].Carrier = deliverSubject(ev.Agent, ev.Task)
				carried = true
			}
		}
		st.removeTask(ti)
	}
	st.s.LastSeq++
	st.addTask(Task{ID: ev.Task, Agent: ev.Agent, Seq: st.s.LastSeq, Run: ev.Run, Role: ev.Role, Entry: ev.Entry,
		NewsOnly: ev.NewsOnly, Wait: ev.Wait, Assignment: ev.Assignment, Phase: TaskQueued})
	if ev.Entry > 0 {
		e := st.entry(si, ev.Role)
		e.Given = max(e.Given, ev.Entry)
	}
	if !carried {
		ti, _ := st.taskOfID(ev.Agent, ev.Task)
		st.openDeliver(ti)
	}
}

// given is the highest entry of role the session's agent was given, 0 for none.
func (st *stepping) given(si int, role string) int64 {
	for _, e := range st.s.Sessions[si].Entries {
		if e.Role == role {
			return e.Given
		}
	}
	return 0
}

func (st *stepping) holdsNonNews(agent string) bool {
	for _, u := range st.s.Tasks {
		if u.Agent == agent && !u.NewsOnly {
			return true
		}
	}
	return false
}

// entry is the session's record of the entries of role, added where there is none.
func (st *stepping) entry(si int, role string) *RoleEntry {
	entries := st.s.Sessions[si].Entries
	i, found := slices.BinarySearchFunc(entries, role, func(e RoleEntry, r string) int { return cmp.Compare(e.Role, r) })
	if !found {
		st.s.Sessions[si].Entries = slices.Insert(entries, i, RoleEntry{Role: role})
	}
	return &st.s.Sessions[si].Entries[i]
}

func (st *stepping) taskWithdrawn(ev Withdrawn) {
	ti, ok := st.taskOfID(ev.Agent, ev.ID)
	if !ok {
		return
	}
	u := &st.s.Tasks[ti]
	u.Withdrawn = core.TaskWithdrawn
	st.mootCarried(*u, u.Withdrawn)
	switch u.Phase {
	case TaskQueued:
		st.removeTask(ti)
	case TaskRendering, TaskPreparing, TaskPrompting:
		if st.cancel(u.Effect) {
			u.Effect, u.Phase = 0, TaskQueued
			st.removeTask(ti)
		}
	}
}

// dropWithdrawn removes the task at ti when it is back in the queue and withdrawn: nothing sends it
// again. It says whether it removed it.
func (st *stepping) dropWithdrawn(ti int) bool {
	if u := st.s.Tasks[ti]; u.Phase != TaskQueued || u.Withdrawn == "" {
		return false
	}
	st.removeTask(ti)
	return true
}

func (st *stepping) rendered(ev Rendered) {
	if !st.takePending(ev.Effect) {
		return
	}
	ti, ok := st.taskByEffect(ev.Effect)
	if !ok {
		return
	}
	u := &st.s.Tasks[ti]
	u.Effect = 0
	u.Phase = TaskQueued
	if ev.Nothing {
		u.Withdrawn = core.NothingToTell
		st.mootCarried(*u, u.Withdrawn)
		st.removeTask(ti)
		return
	}
	u.Inv.Rendered, u.Inv.Digest = true, ev.Digest
	st.dropWithdrawn(ti)
}

func (st *stepping) prepared(ev Prepared) {
	if !st.takePending(ev.Effect) {
		return
	}
	ti, ok := st.taskByEffect(ev.Effect)
	if !ok {
		return
	}
	u := &st.s.Tasks[ti]
	u.Effect = 0
	u.Phase = TaskQueued
	si, _ := st.session(u.Agent)
	newer := st.observe(si, ev.Obs)
	switch ev.Outcome {
	case PrepareOK:
		u.Inv.Prepared = true
	case PrepareBusy:
		closeInvocation(u)
		if newer {
			st.s.Sessions[si].Activity = ActivityTurn
		}
	case PrepareRefused:
		u.SendAt = st.s.Now + st.l.ProbeInterval
		if !u.Inv.RefusalTold {
			id := "refused:" + deliverSubject(u.Agent, u.ID) + ":" + strconv.FormatInt(u.Inv.ID, 10)
			st.addNotice(id, st.s.Sessions[si].Facts.Owner, "", "the working copy holds work; its start at the branch was refused", false)
			u.Inv.RefusalTold = true
		}
	}
	st.dropWithdrawn(ti)
}

func (st *stepping) promptAnswer(ev PromptAnswer) {
	if !st.takePending(ev.Effect) {
		return
	}
	ti, ok := st.taskByEffect(ev.Effect)
	if !ok {
		return
	}
	u := &st.s.Tasks[ti]
	u.Effect = 0
	si, _ := st.session(u.Agent)
	newer := st.observe(si, ev.Obs)
	switch ev.Outcome {
	case AnswerAccepted:
		u.Inv.Accepted = true
		if u.Phase != TaskPrompting {
			return
		}
		if u.Inv.SawStart {
			u.Phase, u.Deadline = TaskRunning, st.s.Now+st.l.ResultBound
			st.confirm(ti)
			return
		}
		u.Phase = TaskAccepted
		u.Deadline = st.s.Now + st.l.TurnBound
	case AnswerBusy:
		closeInvocation(u)
		u.Phase = TaskQueued
		st.busy(si, u.ID, newer)
	case AnswerRefused:
		closeInvocation(u)
		u.Phase = TaskQueued
		if st.dropWithdrawn(ti) {
			return
		}
		st.chargePrompt(u.Agent)
	case AnswerLost:
		u.Phase = TaskQueued
		if newer || ev.Obs == (Obs{}) {
			st.s.Sessions[si].Activity = ActivityUnknown
		}
	}
	st.dropWithdrawn(ti)
}

// busy records the agent's answer that it is in a turn of its own: a turn task started is not the
// task's, and a newer answer is the session's activity.
func (st *stepping) busy(si int, task string, newer bool) {
	sess := &st.s.Sessions[si]
	if sess.TurnBy == task {
		sess.TurnBy = ""
	}
	if newer {
		sess.Activity = ActivityTurn
	}
}

// staleResult says whether a result of send of launch is no result of u's open invocation.
func staleResult(u Task, launch, send int64) bool {
	return launch != u.Inv.Launch || u.Inv.ID == 0 || send < u.Inv.ID || send > u.Inv.LastSend
}

// Classes of a prompt's result.
const (
	resultRan    = "ran"
	resultBusy   = "busy"
	resultNoTurn = "no_turn"
	resultClears = "clears"
	resultFails  = "fails"
)

func resultClass(ev PromptResult) string {
	switch {
	case !ev.AgentInvoked && ev.Code == "session_busy":
		return resultBusy
	case !ev.AgentInvoked:
		return resultNoTurn
	case !ev.Failed:
		return resultRan
	}
	return classifyError(ev.HTTPStatus, ev.Code)
}

// classifyError says whether a provider's error clears by itself (a retry may pass) or fails every
// retry of the same request.
func classifyError(status int64, code string) string {
	switch {
	case code == "cyber_policy", status >= 500, status == 408, status == 429, status == 401, status == 403:
		return resultClears
	case status >= 400 && status <= 499:
		return resultFails
	}
	return resultClears
}

// ladder is the wait before the m-th retry after a provider error.
func ladder(l Limits, m int64) core.Time {
	return min(l.ProviderRetryFirst<<min(m-1, 5), l.ProviderRetryMax)
}

func (st *stepping) promptResult(ev PromptResult) {
	ti, ok := st.taskOfID(ev.Agent, ev.Task)
	if !ok || staleResult(st.s.Tasks[ti], ev.Launch, ev.Send) {
		return
	}
	u := &st.s.Tasks[ti]
	if u.Effect != 0 {
		st.takePending(u.Effect)
		u.Effect = 0
	}
	si, _ := st.session(u.Agent)
	if st.s.Sessions[si].TurnBy == u.ID {
		st.s.Sessions[si].TurnBy = ""
	}
	newer := st.s.Sessions[si].Launch == ev.Launch && st.observe(si, ev.Obs)
	switch class := resultClass(ev); class {
	case resultRan:
		st.confirm(ti)
		u = &st.s.Tasks[ti]
		st.emit(Effect{Kind: EffectTaskEnded, TaskEnded: TaskEnded{Agent: u.Agent, Task: u.ID, Invocation: u.Inv.ID,
			Completed: ev.Completed, Assignment: u.Assignment}})
		st.removeTask(ti)
		return
	case resultBusy:
		closeInvocation(u)
		u.Phase = TaskQueued
		st.busy(si, u.ID, newer)
	case resultNoTurn:
		closeInvocation(u)
		u.Phase = TaskQueued
		if st.dropWithdrawn(ti) {
			return
		}
		st.chargePrompt(u.Agent)
	case resultClears, resultFails:
		st.confirm(ti)
		u = &st.s.Tasks[ti]
		closeInvocation(u)
		u.Phase = TaskQueued
		u.ProviderErrors++
		u.SendAt = st.s.Now + ladder(st.l, u.ProviderErrors)
		u.Note = ev.Code + ":" + strconv.FormatInt(ev.HTTPStatus, 10)
		if class == resultFails {
			st.emit(Effect{Kind: EffectFail, Fail: Fail{Agent: u.Agent, Launch: ev.Launch, Cause: "provider_error"}})
		}
	}
	if !st.dropWithdrawn(ti) {
		st.requeued(ti)
	}
}

func (st *stepping) lateRefusal(ev LateRefusal) {
	ti, ok := st.taskOfID(ev.Agent, ev.Task)
	if !ok {
		return
	}
	u := &st.s.Tasks[ti]
	if staleResult(*u, ev.Launch, ev.Send) || (u.Phase != TaskAccepted && u.Phase != TaskRunning) {
		return
	}
	si, _ := st.session(u.Agent)
	newer := st.s.Sessions[si].Launch == ev.Launch && st.observe(si, ev.Obs)
	closeInvocation(u)
	u.Phase = TaskQueued
	if ev.Code == "session_busy" {
		st.busy(si, u.ID, newer)
	} else {
		if st.s.Sessions[si].TurnBy == u.ID {
			st.s.Sessions[si].TurnBy = ""
		}
		if st.dropWithdrawn(ti) {
			return
		}
		st.chargePrompt(u.Agent)
	}
	if !st.dropWithdrawn(ti) {
		st.requeued(ti)
	}
}

func (st *stepping) turnOutcome(ev TurnOutcome) {
	si, ok := st.session(ev.Agent)
	if !ok || st.s.Sessions[si].Launch != ev.Launch {
		return
	}
	st.observe(si, ev.Obs)
	if ev.Refused && classifyError(ev.HTTPStatus, ev.Code) == resultFails {
		st.emit(Effect{Kind: EffectFail, Fail: Fail{Agent: ev.Agent, Launch: ev.Launch, Cause: "provider_error"}})
	}
}

// confirm records that a turn of the task at ti started for the prompt it was sent: every wait it
// carries ends, and the session was told how its last launch ended. The record hears of the task's
// first start only.
func (st *stepping) confirm(ti int) {
	u := &st.s.Tasks[ti]
	st.closeCarried(*u, core.Started)
	si, _ := st.session(u.Agent)
	sess := &st.s.Sessions[si]
	sess.EndToTell, sess.EndOOM, sess.Abandoned = "", false, ""
	if u.Started {
		return
	}
	u.Started = true
	st.emit(Effect{Kind: EffectTaskStarted, Task: TaskInvocation{Agent: u.Agent, Task: u.ID, Invocation: u.Inv.ID}})
	if u.Entry > 0 {
		e := st.entry(si, u.Role)
		e.Served = max(e.Served, u.Entry)
	}
}

// closeInvocation makes every result of u's open invocation stale.
func closeInvocation(u *Task) {
	u.Closed = max(u.Closed, u.Inv.LastSend)
	u.Inv = Invocation{}
}

// requeued opens a new deliver episode for the task at ti when it started once and waits again,
// unless it is withdrawn or carries an open one.
func (st *stepping) requeued(ti int) {
	u := st.s.Tasks[ti]
	if !u.Started || u.Withdrawn != "" || st.carries(u) {
		return
	}
	st.openDeliver(ti)
}

func (st *stepping) carries(u Task) bool {
	for _, o := range st.s.Owed {
		if carriedBy(u)(o) {
			return true
		}
	}
	return false
}

// chargePrompt counts a prompt the agent did not take: at the limit its session is replaced, and
// past the retire limit the agent fails.
func (st *stepping) chargePrompt(agent string) {
	si, _ := st.session(agent)
	sess := &st.s.Sessions[si]
	sess.PromptFailures++
	if sess.PromptFailures < st.l.PromptFailureLimit {
		return
	}
	sess.PromptFailures = 0
	sess.PromptRetires++
	if sess.PromptRetires >= st.l.PromptRetireLimit {
		st.emit(Effect{Kind: EffectFail, Fail: Fail{Agent: agent, Launch: sess.Launch, Cause: "prompt_retires_exhausted"}})
		return
	}
	st.emit(Effect{Kind: EffectReplace, Replace: ReplaceAsked{Agent: agent, Launch: sess.Launch, When: "now", Reason: "its prompts failed"}})
}

func (st *stepping) up(ev Up) {
	si := st.ensureSession(ev.Agent)
	sess := &st.s.Sessions[si]
	sess.Launch, sess.Up, sess.Activity, sess.TurnBy = ev.Launch, true, ActivityIdle, ""
	sess.Turn, sess.Seen, sess.Background, sess.Abandoned = 0, Obs{}, false, ev.Abandoned
}

func (st *stepping) down(ev Down) {
	si, ok := st.session(ev.Agent)
	if !ok {
		return
	}
	if st.s.Sessions[si].Launch == ev.Launch {
		sess := &st.s.Sessions[si]
		sess.Up, sess.Activity, sess.TurnBy = false, ActivityUnknown, ""
	}
	for ti := 0; ti < len(st.s.Tasks); ti++ {
		u := &st.s.Tasks[ti]
		if u.Agent != ev.Agent {
			continue
		}
		if u.Phase == TaskQueued {
			if u.Inv.ID != 0 && u.Inv.Launch == ev.Launch {
				closeInvocation(u)
			}
			continue
		}
		if u.Phase == TaskRunning && ev.Cut {
			u.Interrupted = true
			st.emit(Effect{Kind: EffectInvalidateWork, Task: TaskInvocation{Agent: u.Agent, Task: u.ID, Invocation: u.Inv.ID}})
		}
		closeInvocation(u)
		u.Phase, u.Doubt, u.Effect = TaskQueued, false, 0
		if st.dropWithdrawn(ti) {
			ti--
		} else {
			st.requeued(ti)
		}
	}
	// The record a relaunch is sent depends on this launch having ended, never on its cause: an
	// idle stop's down carries no cause, and is told as "stopped".
	cause := ev.Cause
	if cause == "" {
		cause = "stopped"
	}
	st.s.Sessions[si].EndToTell, st.s.Sessions[si].EndOOM = cause, ev.OOM
	st.downNotices(ev.Agent, ev.Launch)
}

// facts stores what the sessions core told of an agent. A block ends the agent's deliver waits; the
// unblock, and the agent's first facts when it is not blocked, owe again each task still waiting, in
// new episodes.
func (st *stepping) facts(ev AgentFacts) {
	si := st.ensureSession(ev.Agent)
	known, was := st.s.Sessions[si].Known, st.s.Sessions[si].Facts.Blocked
	f := ev.Facts
	f.Owners = slices.Clone(f.Owners)
	st.s.Sessions[si].Facts, st.s.Sessions[si].Known = f, true
	switch {
	case known && was == "" && f.Blocked != "":
		st.mootAgent(ev.Agent, blockWithdrawal(f.Blocked))
	case (!known || was != "") && f.Blocked == "":
		for ti, u := range st.s.Tasks {
			if u.Agent == ev.Agent && u.Withdrawn == "" && u.Phase != TaskRunning && !st.carries(u) {
				st.openDeliver(ti)
			}
		}
	}
}

// blockWithdrawal is the word a block moots the agent's deliver obligations by. The sessions core
// blocks an agent by one of three words; task_stopped, the third, takes every word but the first two.
func blockWithdrawal(blocked string) core.Withdrawal {
	switch blocked {
	case BlockedBacklog:
		return core.Backlog
	case BlockedPaused:
		return core.ProjectPause
	}
	return core.TaskStopped
}

// relaunchRecord gives a worker whose last session ended holding nothing the record's task that
// tells its new session how the last one ended.
func (st *stepping) relaunchRecord(si int) bool {
	sess := st.s.Sessions[si]
	if !sess.Up || sess.EndToTell == "" || sess.Facts.Controller {
		return false
	}
	for _, u := range st.s.Tasks {
		if u.Agent == sess.Agent {
			return false
		}
	}
	id := "relaunch:" + sess.Agent + ":" + strconv.FormatInt(sess.Launch, 10)
	st.s.LastSeq++
	st.addTask(Task{ID: id, Agent: sess.Agent, Seq: st.s.LastSeq, Phase: TaskQueued})
	ti, _ := st.taskOfID(sess.Agent, id)
	st.openDeliver(ti)
	return true
}
