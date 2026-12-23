package workflow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func taskAtIndex(tasks []Task, i int) Task {
	if i < 0 || i >= len(tasks) {
		return Task{}
	}
	return tasks[i]
}

func planless(s State) bool {
	return len(s.Tasks) == 1 && s.Tasks[0].ID == ""
}

func mergeTask(tasks []Task) int {
	for i, t := range tasks {
		for _, step := range t.Line {
			if step.Phase == Merging {
				return i
			}
		}
	}
	return 0
}

func claimRunTask(runs []Run, claim string) string {
	if claim == "" {
		return ""
	}
	var latest *Run
	for i := range runs {
		if runs[i].Claim == claim && (latest == nil || runs[i].Entry > latest.Entry) {
			latest = &runs[i]
		}
	}
	if latest == nil {
		return ""
	}
	return latest.Task
}

func actStanding(t Task) Phase {
	if t.State == TaskPassed {
		return Done
	}
	return standing(t)
}

func backwardScope(s State, b Backward) (int, Refusal) {
	if planless(s) {
		if b.Task != "" {
			return 0, Refusal{Status: 409, Code: "TASK_NOT_AT_PHASE", Words: taskOfNoPlanWords(s.Issue, b.Task)}
		}
		return 0, Refusal{}
	}
	if b.Role == Architect {
		if b.Task != "" {
			ti, ok := taskIndex(s.Tasks, b.Task)
			if !ok {
				return 0, Refusal{Status: 409, Code: "TASK_NOT_AT_PHASE", Words: taskNotAtPhaseWords(s.Issue, b.Task, "", Accepting)}
			}
			if stands := actStanding(taskAtIndex(s.Tasks, ti)); stands != Accepting {
				return 0, Refusal{Status: 409, Code: "TASK_NOT_AT_PHASE", Words: taskNotAtPhaseWords(s.Issue, b.Task, stands, Accepting)}
			}
			return ti, Refusal{}
		}
		var ids []string
		for _, t := range s.Tasks {
			if actStanding(t) == Accepting {
				ids = append(ids, t.ID)
			}
		}
		switch {
		case len(ids) == 1:
			ti, _ := taskIndex(s.Tasks, ids[0])
			return ti, Refusal{}
		case len(ids) > 1:
			return 0, Refusal{Status: 409, Code: "TASK_REQUIRED", Words: taskRequiredWords(s.Issue, ids, Accepting)}
		}
		return mergeTask(s.Tasks), Refusal{}
	}
	task := b.Task
	if task == "" {
		task = claimRunTask(s.Runs, b.By)
	}
	if task != "" {
		if ti, ok := taskIndex(s.Tasks, task); ok {
			return ti, Refusal{}
		}
	}
	return mergeTask(s.Tasks), Refusal{}
}

func earlierPlaces(line []LineStep, at int64, to Phase) []int64 {
	var found []int64
	for i, step := range line {
		if p := int64(i) + 1; step.Phase == to && 0 < p && p < at {
			found = append(found, p)
		}
	}
	return found
}

func backwardPlace(t Task, stands, to Phase) (int64, []int64) {
	if step, ok := stepAt(t, t.At); !ok || step.Phase != stands {
		return 0, nil
	}
	found := earlierPlaces(t.Line, t.At, to)
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) >= 2 && to == StepPhase:
		return 0, found[len(found)-2:]
	}
	return 0, nil
}

func backwardReturnFits(t Task, n int64) bool {
	_, ok := stepAt(t, t.At)
	return t.ID != "" && t.At != 0 && ok && n <= stepCount(t) && n < t.At
}

func backwardReturnRefusal(issue string, t Task, stands Phase, n int64) string {
	if t.ID != "" && t.At == 0 {
		return backwardAtNoActWords(n, t.ID, issue)
	}
	if t.ID == "" {
		return backwardReturnNoPlanWords(n, issue)
	}
	if _, ok := stepAt(t, t.At); !ok {
		var words []string
		for i, step := range t.Line {
			if isStepPlace(t, int64(i)+1) {
				words = append(words, stepListWord(step))
			}
		}
		return backwardReturnNoStepWords(n, t.ID, issue, stands, strings.Join(words, " "))
	}
	site := t.At
	here, _ := stepAt(t, site)
	sent := fmt.Sprintf("step %d (%s)", site, stepWord(here))
	switch here.Phase {
	case Retro:
		sent = "retro"
	case Merging:
		sent = "merge"
	}
	steps := stepCount(t)
	if n > steps {
		return backwardReturnPastWords(n, t.ID, issue, steps, sent)
	}
	if n >= site {
		named, _ := stepAt(t, n)
		return backwardReturnNotBeforeWords(n, stepWord(named), t.ID, issue, sent)
	}
	return ""
}

func (st *stepping) moveBack(ti int, target int64, reason string, ended Notice, worked StepRecord) {
	t := taskAtIndex(st.s.Tasks, ti)
	t.Wait, t.At, t.Pass = "", target, t.Pass+1
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, true, Handoff{}, reason, ended)
	worked.Result, worked.ReturnedTo = ResultFailed, target
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

type backwardJudged struct {
	refused bool
	refusal Refusal
	ti      int
	target  int64
}

func backwardRefused(status int64, code, words string) backwardJudged {
	return backwardJudged{refused: true, refusal: Refusal{Status: status, Code: code, Words: words}}
}

func backwardFenced(status int64, code, words string) backwardJudged {
	judged := backwardRefused(status, code, words)
	judged.refusal.Unspent = true
	return judged
}

func backwardRoles(t Task, stands Phase) []string {
	if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Phase == stands {
		return []string{step.Role}
	}
	return nil
}

func backwardEntry(s State, t Task, role string) (Run, bool) {
	if place := rolePlace(t, role); place != 0 {
		return entryRun(s.Runs, t.ID, place, role)
	}
	return roleEntryRun(s.Runs, role)
}

func backwardWorker(s State, t Task, role string) string {
	if run, ok := backwardEntry(s, t, role); ok {
		return run.Claim
	}
	return claimOf(s, t, rolePlace(t, role))
}

func backwardGuard(s State, b Backward, ti int, target int64, two []int64) backwardJudged {
	t := taskAtIndex(s.Tasks, ti)
	stands := actStanding(t)
	roles := backwardRoles(t, stands)
	entry, _ := backwardEntry(s, t, b.Role)
	switch {
	case b.To == "":
		return backwardRefused(409, "BACKWARD_REFUSED", backwardNoToWords(b.Role, s.Issue))
	case len(two) == 2 && len(roles) > 0:
		first, _ := stepAt(t, two[0])
		last, _ := stepAt(t, two[1])
		return backwardRefused(409, "BACKWARD_REFUSED", backwardTwoWords(t.ID, s.Issue, two[0], stepWord(first), two[1], stepWord(last), stands, theRoles(roles)))
	case target == 0 && len(two) != 2:
		return backwardRefused(409, "BACKWARD_REFUSED", backwardUnservedWords(stands, b.To, b.Role, s.Issue))
	case !slices.Contains(roles, b.Role):
		owners := "no role's"
		if len(roles) > 0 {
			owners = theRoles(roles) + "'s"
		}
		return backwardRefused(409, "BACKWARD_REFUSED", backwardNotTheRoleWords(stands, s.Issue, owners, b.Role, b.To))
	case onMain(t):
		return backwardRefused(409, "BACKWARD_REFUSED", backwardMergedWords(b.Role, s.Issue, b.To))
	case s.Lingers:
		return backwardRefused(409, "TREE_LINGERING", backwardLingeringWords(s.Tree, b.Role, b.To, s.Issue))
	case b.Entry != 0 && b.Entry < entry.Entry:
		return backwardRefused(409, "BACKWARD_REFUSED", backwardStaleWords(s.Issue, b.Role, stands, entry.Entry, b.Entry))
	}
	if worker := backwardWorker(s, t, b.Role); b.Role != Architect && b.By != "" && t.ID != "" && worker != "" && b.By != worker {
		return backwardFenced(409, "BACKWARD_REFUSED", backwardNotTheWorkerWords(b.By, b.Role, s.Issue, worker))
	}
	return backwardJudged{ti: ti, target: target}
}

func backwardJudge(s State, b Backward) backwardJudged {
	if b.Role == Architect && b.Generation != 0 && b.Generation != s.Generation {
		return backwardFenced(409, "BACKWARD_STALE_GENERATION", backwardStaleGenerationWords(s.Issue, b.Generation, s.Generation))
	}
	if b.Role == Architect && b.Run != s.OpenStep {
		return backwardFenced(409, "BACKWARD_STALE_ENTRY", backwardStaleEntryWords(s.Issue, b.Run, s.OpenStep))
	}
	ti, refusal := backwardScope(s, b)
	if refusal.Code != "" {
		return backwardJudged{refused: true, refusal: refusal}
	}
	t := taskAtIndex(s.Tasks, ti)
	stands := actStanding(t)
	if stands == AwaitingChildren {
		return backwardRefused(409, waitingOnChildren, waitingRefusalWords(s, t, b.Role))
	}
	if b.ReturnTo > 0 && b.To != "" {
		if !backwardReturnFits(t, b.ReturnTo) {
			return backwardRefused(409, "BACKWARD_REFUSED", backwardReturnRefusal(s.Issue, t, stands, b.ReturnTo))
		}
		if named, _ := stepAt(t, b.ReturnTo); named.Phase != b.To {
			return backwardRefused(409, "BACKWARD_REFUSED", backwardReturnPhaseWords(b.ReturnTo, b.ReturnTo, stepWord(named), t.ID, named.Phase, b.To))
		}
		return backwardGuard(s, b, ti, b.ReturnTo, nil)
	}
	target, two := backwardPlace(t, stands, b.To)
	return backwardGuard(s, b, ti, target, two)
}

func (st *stepping) applyBackward(ti int, target int64, b Backward) {
	s := st.s
	t := taskAtIndex(s.Tasks, ti)
	stands := actStanding(t)
	here, _ := stepAt(t, t.At)
	entry, _ := backwardEntry(s, t, b.Role)
	ended, worked := endingOf(s, t, stands, rowAt(s.Rows, t.ID, t.At, here.Role), entry)
	to, _ := stepAt(t, target)
	ended.Summary, ended.Verdict, ended.Why = "", "", backwardNoticeWords(to.Phase, here.Role, b.Reason)
	st.s.MovedAt = st.at
	if stands == Retro || stands == Merging {
		st.emit(Effect{Kind: EffectCarryDefects, Step: StepRecord{Task: t.ID, Place: t.At, Role: here.Role}})
	}
	st.moveBack(ti, target, b.Reason, ended, worked)
	if taskAtIndex(st.s.Tasks, ti).State == TaskAwaitingChildren {
		return
	}
	st.emit(Effect{Kind: EffectPost, Message: Message{Role: b.Role, Body: BackwardMoveReason(stands, to.Phase, b.Role, b.Reason)}})
}

func backward(s State, at core.Time, b Backward) (State, []Effect) {
	st := &stepping{s: s, at: at}
	judged := backwardJudge(s, b)
	if judged.refused {
		st.emit(Effect{Kind: EffectRefuse, Refuse: judged.refusal})
		return st.s, st.effects
	}
	st.applyBackward(judged.ti, judged.target, b)
	return st.s, st.effects
}

func retryScope(s State, r Retry) int {
	if r.Task != "" {
		if ti, ok := taskIndex(s.Tasks, r.Task); ok {
			return ti
		}
	}
	if r.Claim != "" {
		var latest *Run
		for i := range s.Runs {
			if run := &s.Runs[i]; run.Claim == r.Claim && run.Role == r.Role && (latest == nil || run.Entry > latest.Entry) {
				latest = run
			}
		}
		if latest != nil {
			if ti, ok := taskIndex(s.Tasks, latest.Task); ok {
				return ti
			}
		}
	}
	for i, t := range s.Tasks {
		if step, ok := stepAt(t, t.At); ok && (t.State == TaskRunning || t.State == TaskHeldForChildren) && retryRole(t, step) == r.Role {
			return i
		}
	}
	return 0
}

func retryRole(t Task, step LineStep) string {
	if t.State == TaskHeldForChildren {
		return Implementer
	}
	return step.Role
}

type restartKind int

const (
	restartRefused restartKind = iota
	restartNothing
	restartRehold
	restartReowe
	restartResend
	restartEnter
	restartStopped
	restartAwaitChildren
)

type restart struct {
	kind    restartKind
	refusal Refusal
	ti      int
	start   Owe
	since   core.Time
	owe     Owe
	fresh   bool
	reason  string
	lost    *LostWorker
	limit   int64
}

func restartRefusal(status int64, code, words string) restart {
	return restart{kind: restartRefused, refusal: Refusal{Status: status, Code: code, Words: words}}
}

func restartOut(s State, at core.Time, r restart) (State, []Effect) {
	st := &stepping{s: s, at: at}
	switch r.kind {
	case restartRefused:
		return st.refuse(r.refusal.Status, r.refusal.Code, r.refusal.Words)
	case restartRehold:
		t := taskAtIndex(s.Tasks, r.ti)
		step, _ := stepAt(t, t.At)
		st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At && o.Role == step.Role }, core.EntrySuperseded)
		st.forgetRunningAgent(t.ID)
		st.waitAgent(t, step, r.start, r.since)
	case restartReowe:
		st.keepLost(r.lost)
		st.owe(EffectOweEntry, r.owe)
	case restartResend:
		o := r.owe
		o.Resent = true
		st.emit(Effect{Kind: EffectOweEntry, Owe: o})
	case restartStopped:
		st.keepLost(r.lost)
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: s.Owner, Kind: NoticeRestartsStopped, Task: r.owe.Task, Place: r.owe.Place,
			Role: r.owe.Role, Phase: r.owe.Phase, Why: restartsStoppedWords(s.Issue, r.owe, r.limit)}})
	case restartEnter:
		st.enterFresh(taskAtIndex(s.Tasks, r.ti), false, Handoff{}, r.reason, Notice{}, r.fresh)
	case restartAwaitChildren:
		t := taskAtIndex(s.Tasks, r.ti)
		step := t.Line[t.At-1]
		st.forgetRunningAgent(t.ID)
		st.awaitChildren(r.ti, t, false, Handoff{}, r.reason, Notice{Phase: step.Phase, Role: step.Role, Why: r.reason})
	}
	return st.s, st.effects
}

func heldStart(s State, t Task, worker, reason string, at core.Time) (core.Time, Owe, bool) {
	since, start, fresh := at, Owe{Claim: worker, Reason: reason}, false
	for _, w := range s.AgentWaiters {
		if w.Generation == s.Generation && w.Task == t.ID && w.Place == t.At {
			since, start, fresh = w.Since, w.Start, w.Episode != 0 && w.Start.Fresh
		}
	}
	return since, start, fresh
}

func stepWorker(s State, t Task, role string) string {
	if run, ok := entryRun(s.Runs, t.ID, t.At, role); ok {
		return run.Claim
	}
	return claimOf(s, t, t.At)
}

func retryOwe(s State, t Task, step LineStep, r Retry) Owe {
	run, _ := entryRun(s.Runs, t.ID, t.At, r.Role)
	return Owe{Claim: stepWorker(s, t, r.Role), Role: r.Role, Task: t.ID, Place: t.At, Phase: step.Phase,
		Entry: run.Entry, MovedBack: run.MovedBack, Reason: r.Reason, Fresh: r.Fresh}
}

func retryJudge(s State, at core.Time, r Retry) restart {
	ti := retryScope(s, r)
	t := taskAtIndex(s.Tasks, ti)
	step, onLine := stepAt(t, t.At)
	works := onLine && retryRole(t, step) == r.Role && (t.State == TaskRunning || t.State == TaskHeldForChildren)
	switch {
	case s.OutOfWorkflow || !works:
		return restartRefusal(409, "PHASE_NOT_RESTARTED", phaseNotRestartedWords(r.Role, s.Issue, stoodAt(t)))
	case t.State == TaskHeldForChildren:
		return restartRefusal(409, "HELD_FOR_CHILDREN", retryHeldParentWords(s, t))
	case s.Lingers:
		return restartRefusal(409, "TREE_LINGERING", restartLingeringWords(s.Tree, r.Role, s.Issue))
	}
	worker := stepWorker(s, t, r.Role)
	if r.Claim != "" && isIssueKey(s.Issue) && worker != r.Claim {
		return restartRefusal(409, "PHASE_NOT_RESTARTED", stepMovedWords(r.Role, s.Issue, worker, r.Claim))
	}
	if t.Wait == WaitAgent {
		since, start, heldFresh := heldStart(s, t, worker, r.Reason, at)
		if !r.Fresh || heldFresh {
			return restart{kind: restartNothing}
		}
		start.Claim, start.Role, start.Task, start.Place, start.Phase, start.Fresh = claimOf(s, t, t.At), step.Role, t.ID, t.At, step.Phase, true
		return restart{kind: restartRehold, ti: ti, start: start, since: since}
	}
	run, ran := entryRun(s.Runs, t.ID, t.At, r.Role)
	if _, free := freeTaskAt(s.Tasks, t.ID, t.At); !free {
		return restartRefusal(409, "PHASE_NOT_RESTARTED", phaseNotRestartedWords(r.Role, s.Issue, stoodAt(t)))
	}
	if (&stepping{s: s}).childrenHold(t, step.Phase) {
		return restart{kind: restartAwaitChildren, ti: ti, reason: r.Reason}
	}
	if !ran || run.Entry == 0 {
		return restart{kind: restartEnter, ti: ti, fresh: r.Fresh, reason: r.Reason}
	}
	if owes(s.Owed, worker, run) {
		return restart{kind: restartResend, owe: retryOwe(s, t, step, r)}
	}
	return restart{kind: restartReowe, owe: retryOwe(s, t, step, r)}
}

func retry(s State, at core.Time, r Retry) (State, []Effect) {
	return restartOut(s, at, retryJudge(s, at, r))
}

func lostRun(s State, w WorkerLost) (Run, bool) {
	var latest *Run
	for i := range s.Runs {
		if run := &s.Runs[i]; run.Claim == w.Claim && run.Role == w.Role && (latest == nil || run.Entry > latest.Entry) {
			latest = run
		}
	}
	if latest == nil {
		return Run{}, false
	}
	return *latest, true
}

func lostAtRun(s State, p LostWorker) int64 {
	var n int64
	for _, q := range s.LostWorkers {
		if q.Claim == p.Claim && q.Task == p.Task && q.Place == p.Place && q.Entry == p.Entry {
			n++
		}
	}
	return n
}

func (st *stepping) keepLost(p *LostWorker) {
	if p == nil {
		return
	}
	point := *p
	for _, q := range st.s.LostWorkers {
		if q.Claim == point.Claim && q.Task == point.Task && q.Place == point.Place && q.Entry == point.Entry && q.N >= point.N {
			point.N = q.N + 1
		}
	}
	st.s.LostWorkers = append(st.s.LostWorkers, point)
}

func workerLostJudge(s State, at core.Time, w WorkerLost) restart {
	if s.Lingers || s.OutOfWorkflow || w.Claim == "" {
		return restart{kind: restartNothing}
	}
	run, ok := lostRun(s, w)
	if !ok {
		return restart{kind: restartNothing}
	}
	ti, _ := taskIndex(s.Tasks, run.Task)
	t := taskAtIndex(s.Tasks, ti)
	current, _ := entryRun(s.Runs, run.Task, run.Place, w.Role)
	step, onLine := stepAt(t, run.Place)
	_, free := freeTaskAt(s.Tasks, run.Task, run.Place)
	if run.Entry == 0 || current.Entry != run.Entry || !free || owes(s.Owed, w.Claim, run) ||
		!onLine || step.Role != w.Role {
		return restart{kind: restartNothing}
	}
	owe := Owe{Claim: w.Claim, Role: w.Role, Task: run.Task, Place: run.Place, Phase: step.Phase, Entry: run.Entry, MovedBack: run.MovedBack}
	point := &LostWorker{Claim: w.Claim, Task: run.Task, Place: run.Place, Entry: run.Entry, At: at, N: 1}
	if w.Limit > 0 && lostAtRun(s, *point)+1 >= w.Limit {
		return restart{kind: restartStopped, owe: owe, lost: point, limit: w.Limit}
	}
	return restart{kind: restartReowe, owe: owe, lost: point}
}

func workerLost(s State, at core.Time, w WorkerLost) (State, []Effect) {
	return restartOut(s, at, workerLostJudge(s, at, w))
}
