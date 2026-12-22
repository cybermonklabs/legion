package workflow

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The move back, the retry and the lost worker: three requests the workflow core takes, each a rule
// of the core and no hold. A move back (backward) is a return of the task its requester works: it is
// judged by the report's place check and moves by the report's return, and a move by an attesting
// step returns its own task alone. A retry (retry) is the one restart of a step's worker: it re-sends
// the entry the step stands on, or keeps the start held for a busy agent, fresh where it asks for a
// fresh session. A lost worker (workerLost) owes the entry of its claim's step again, with its open,
// so the issue's architect is told while no session works it. The Lean copy's Step.lean holds the
// same rules, its S6Guarantees.lean their guarantees.

// taskAtIndex is the task at index i of tasks, the zero task where tasks holds none there.
func taskAtIndex(tasks []Task, i int) Task {
	if i < 0 || i >= len(tasks) {
		return Task{}
	}
	return tasks[i]
}

// planless says whether the issue holds no plan rows: its one task has no id (the copy's noPlan).
func planless(s State) bool {
	return len(s.Tasks) == 1 && s.Tasks[0].ID == ""
}

// mergeTask is the index of the first task whose line holds the merge, which a move back that reads
// no other task is of; 0 where none does.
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

// claimRunTask is the task of claim's run of the highest entry, "" where it runs none.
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

// actStanding is where a task stands for an act on it, as the engine's scope reads it: a passed task,
// which waits for its attestation, stands done.
func actStanding(t Task) Phase {
	if t.State == TaskPassed {
		return Done
	}
	return standing(t)
}

// backwardScope is the index of the task a move back is of, and its refusal (Code "" for none): the
// owner's, from accepting, on the task it names or the one task there; a phase worker's on the task
// its route names, else the task of its claim's run; else the task that merges. An issue with no plan
// rows is its one task.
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

// earlierPlaces is the places of line's steps that run as to and are positive places before at,
// lowest first.
func earlierPlaces(line []LineStep, at int64, to Phase) []int64 {
	var found []int64
	for i, step := range line {
		if p := int64(i) + 1; step.Phase == to && 0 < p && p < at {
			found = append(found, p)
		}
	}
	return found
}

// backwardPlace is the one place of t's line before the place it stands at that runs as to, 0 for
// none: none where t stands at no place of stands, none where no earlier place runs as to, and none
// where more than one does, whose two nearest, the lower first, it answers where to is step.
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

// backwardReturnFits says whether step n a move back names is an earlier step of t, which stands at
// a step of a plan: where backwardReturnRefusal answers no words.
func backwardReturnFits(t Task, n int64) bool {
	_, ok := stepAt(t, t.At)
	return t.ID != "" && t.At != 0 && ok && n <= stepCount(t) && n < t.At
}

// backwardReturnRefusal is the report's place check of a move back that names step n, read at the
// place t stands at, in the move's own words: "" where n is an earlier step of t. A task of a plan at
// no act stands at no step.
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

// moveBack is the move back of the task at ti to target, as the end of a failed step's return moves
// it (returnWork), with no return of the inputs: its count of returns raised once, the place entered
// moved back with the move's reason, and the run it left ended failed, returned to target.
func (st *stepping) moveBack(ti int, target int64, reason string, ended Notice, worked StepRecord) {
	t := taskAtIndex(st.s.Tasks, ti)
	t.Wait, t.At, t.Pass = "", target, t.Pass+1
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, true, Handoff{}, reason, ended)
	worked.Result, worked.ReturnedTo = ResultFailed, target
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

// backwardJudged is what a move back decides: a refusal, which changes nothing, or the index of the
// task it moves and the place it moves that task to.
type backwardJudged struct {
	refused bool
	refusal Refusal
	ti      int
	target  int64
}

func backwardRefused(status int64, code, words string) backwardJudged {
	return backwardJudged{refused: true, refusal: Refusal{Status: status, Code: code, Words: words}}
}

// backwardFenced is the refusal of a move back by a fence against a record that moved since its
// requester read it, or of a claim that does not work the step: unspent, so the same request is
// judged again (Refusal.Unspent).
func backwardFenced(status int64, code, words string) backwardJudged {
	judged := backwardRefused(status, code, words)
	judged.refusal.Unspent = true
	return judged
}

// backwardRoles is the roles running the step t stands at, as the move back's guard reads them: the
// role of that step where t runs there, at a place of stands; none else.
func backwardRoles(t Task, stands Phase) []string {
	if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Phase == stands {
		return []string{step.Role}
	}
	return nil
}

// backwardEntry is the run a move back of role is of: the role's run at the place of t its step
// stands at, else the role's run of the highest entry.
func backwardEntry(s State, t Task, role string) (Run, bool) {
	if place := rolePlace(t, role); place != 0 {
		return entryRun(s.Runs, t.ID, place, role)
	}
	return roleEntryRun(s.Runs, role)
}

// backwardWorker is the claim that works the step a move back of role is of.
func backwardWorker(s State, t Task, role string) string {
	if run, ok := backwardEntry(s, t, role); ok {
		return run.Claim
	}
	return claimOf(s, t, rolePlace(t, role))
}

func backwardToAttester(attests bool, t Task, b Backward) bool {
	return attests && b.Role == Merger && b.To == Implementing && b.ReturnTo == 0 &&
		actStanding(t) == Merging && !implements(t)
}

// BackwardMergerTask identifies the task whose merger's pull request the loader must read.
// The current entry and pull request still have to pass backwardGuard.
func BackwardMergerTask(s State, b Backward) (Task, bool) {
	if b.Role != Merger {
		return Task{}, false
	}
	ti, refusal := backwardScope(s, b)
	t := taskAtIndex(s.Tasks, ti)
	return t, refusal.Code == "" && backwardToAttester(s.Attests, t, b)
}

func backwardWaitsForFix(t Task, target int64) bool {
	return t.ID != "" && t.CIFix != nil && isStepPlace(t, target)
}

func currentBackwardMerger(s State, t Task, b Backward, entry Run) bool {
	return !s.OutOfWorkflow && entry.Entry > 0 && (b.Entry == 0 || b.Entry == entry.Entry) &&
		slices.ContainsFunc(s.OpenRuns, func(r OpenRun) bool {
			return r.Generation == s.Generation && r.Task == t.ID && r.Place == t.At &&
				r.Role == Merger && r.Claim == entry.Claim && r.Entry == entry.Entry
		})
}

// backwardGuard is the guard of a move back of the task at ti to target, two the two nearest earlier
// places that run as step where to is step and is no one place, in the engine's order: a target
// named; two earlier steps that run as step; an earlier place that serves the move; the requester
// running the task's step; the task's work not on main; the tree not lingering; a worker's move of
// the entry its role stands on, by the claim that works the step.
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
	if backwardToAttester(s.Attests, t, b) {
		pr := s.PullRequest
		switch {
		case pr.State != PullRequestOpen || pr.Head == "":
			return backwardRefused(409, "BACKWARD_REFUSED", backwardNoOpenPullWords(t.ID, s.Issue))
		case !currentBackwardMerger(s, t, b, entry):
			return backwardRefused(409, "BACKWARD_REFUSED", backwardMergerEntryWords(t.ID, s.Issue))
		case t.PullState != PullRequestOpen || pr.Number <= 0 || pr.Number != t.PullNumber ||
			pr.Repo != t.PullRepo || pr.Head != t.PullHead:
			return backwardRefused(409, "BACKWARD_REFUSED", backwardMergerPullWords(t.ID, s.Issue))
		}
	} else if backwardWaitsForFix(t, target) && (entry.Entry <= 0 || s.OutOfWorkflow) {
		return backwardRefused(409, "BACKWARD_REFUSED", backwardFixEntryWords(t.ID, s.Issue))
	}
	return backwardJudged{ti: ti, target: target}
}

// backwardJudge is what a move back (request_backward_move) decides. The architect's is fenced on the
// generation and the run of accepting its route read; its ownership is the runner's common fence.
// Then the task is read (backwardScope), a parent waiting on its children refused, and the step
// ReturnTo names judged by the report's place check, else the one earlier place that runs as To; then
// the guard (backwardGuard).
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
	if backwardToAttester(s.Attests, t, b) {
		if place := ciAttestingPlace(t); place > 0 && place < t.At {
			return backwardGuard(s, b, ti, place, nil)
		}
	}
	target, two := backwardPlace(t, stands, b.To)
	return backwardGuard(s, b, ti, target, two)
}

// applyBackward is a move back of the task at ti to target that nothing refuses. A move out of the
// retro or the merge first carries the open defects of the task's generation (carry_defects, before
// the start that names them); the task returns to the place (moveBack), its owner is told the
// phase-finished notice in the move's words, and the reason is posted on the issue, but where the
// move holds the start for the issue's open children: there the wait, named by the move's words,
// stands in for the move, as main's engine posted no reason for a move its children guard held
// (holdForChildren). A move back out of the merge ends no retro beside it.
func (st *stepping) applyBackward(ti int, target int64, b Backward) {
	s := st.s
	t := taskAtIndex(s.Tasks, ti)
	entry, _ := backwardEntry(s, t, b.Role)
	if backwardToAttester(s.Attests, t, b) {
		st.ciMergeReturn(TestingWait{Task: t.ID, Entry: entry.Entry, Tested: t.PullHead, Reason: b.Reason})
		return
	}
	if backwardWaitsForFix(t, target) {
		st.ciStepReturn(TestingWait{Task: t.ID, Entry: entry.Entry, Number: target, Reason: b.Reason})
		return
	}
	stands := actStanding(t)
	here, _ := stepAt(t, t.At)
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

// backward is a move back (request_backward_move): its refusal changes nothing, else it moves
// (applyBackward).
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

// retryScope is the task a retry is of: the task it names, else the task of its claim's run of its
// role of the highest entry, else the first task whose step at its place is its role's (running, or
// held before its retro, retryRole); else the first task, whose works check refuses it.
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

// retryRole is the role that works t's step for a retry: for a task held before its retro for its
// children (TaskHeldForChildren), the implementer of that retro, whether the task stands at its
// retro or, on the line of the retro beside the merge, at its merge (the engine's record.RunningOf:
// a parent held for its children runs the implementer's step of its retro on either line); for any
// other task its step's role.
func retryRole(t Task, step LineStep) string {
	if t.State == TaskHeldForChildren {
		return Implementer
	}
	return step.Role
}

// restartKind names what a retry or a lost worker decides (restart).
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

// restart is what a retry or a lost worker decides: a refusal, which changes nothing; nothing; the
// start of the task at ti held again from since as start; owe, the entry its step stands on, owed
// with its open, or re-sent where the core owes it already; the start of the task at ti's step
// entered as a move enters it, fresh where fresh, where no run of that step was ever entered; or, for
// a lost worker at its bound, no owe and the issue's architect told that the restarts stopped. lost,
// where set, is the point of the lost worker the core keeps (State.LostWorkers), with a re-owe or a
// stop, and limit the bound it was judged under.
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

// restartOut is what a retry's or a lost worker's decision does. A start held again is held as a
// hand-off of a busy agent's start holds it (awaitAgent): the task's owes at its place and role
// withdrawn, its running agent forgotten, and the start waiting for its agent (waitAgent), whose
// earlier wait it ends.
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
		st.awaitChildren(r.ti, t, false, Handoff{}, r.reason, Notice{Phase: step.Phase, Role: step.Role, Why: r.reason})
	}
	return st.s, st.effects
}

// heldStart is the wait t holds for its agent at its place in the state's generation, as a retry
// reads it: the time it waits since, the start it holds, and whether that start is a core-owned
// start held fresh (the last such wait); where none stands, the retry's time and a start of worker
// with the retry's reason.
func heldStart(s State, t Task, worker, reason string, at core.Time) (core.Time, Owe, bool) {
	since, start, fresh := at, Owe{Claim: worker, Reason: reason}, false
	for _, w := range s.AgentWaiters {
		if w.Generation == s.Generation && w.Task == t.ID && w.Place == t.At {
			since, start, fresh = w.Since, w.Start, w.Episode != 0 && w.Start.Fresh
		}
	}
	return since, start, fresh
}

// stepWorker is the claim that works t's step of role at its place: the claim of its run there, else
// the claim its line gives.
func stepWorker(s State, t Task, role string) string {
	if run, ok := entryRun(s.Runs, t.ID, t.At, role); ok {
		return run.Claim
	}
	return claimOf(s, t, t.At)
}

// retryOwe is the entry t's step of the retry's role stands on, owed again to its worker, with the
// retry's reason and Fresh.
func retryOwe(s State, t Task, step LineStep, r Retry) Owe {
	run, _ := entryRun(s.Runs, t.ID, t.At, r.Role)
	return Owe{Claim: stepWorker(s, t, r.Role), Role: r.Role, Task: t.ID, Place: t.At, Phase: step.Phase,
		Entry: run.Entry, MovedBack: run.MovedBack, Reason: r.Reason, Fresh: r.Fresh}
}

// retryJudge is what the one restart of the worker of a step decides. The role must work the task's
// step (PHASE_NOT_RESTARTED); a parent held before its retro is refused as its hold says; a lingering
// tree moves nothing; a retry asked for one claim is refused where another claim works the step now.
// A start held for a busy agent stays held: a fresh retry holds it again fresh, from the time it
// waits since, where it was not fresh, and a plain retry, or a fresh one of a start held fresh,
// changes nothing. A task that runs free at its step has the entry its step stands on owed again to
// the step's worker, raising no entry: re-sent where the core owes it already, so one owe stands for
// it, else owed with its open, fresh where the retry asks for a fresh session (Owe.Fresh, which the
// sessions core reads at the start). Where no run of that step was ever entered (a store from before
// runs), the retry owes the step's start as a move's entry does (enterFresh: a new entry, its owe
// with its open, fresh as the retry asks). A task that waits for its join or its attestation
// is refused.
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
	// An open child that holds the step's phase holds the retried start for the children, as the
	// engine's retry of the phase did (childrenHoldingSamePhaseStart), its reason the retry's.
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

// retry is the one restart of a step's worker (retryJudge, restartOut).
func retry(s State, at core.Time, r Retry) (State, []Effect) {
	return restartOut(s, at, retryJudge(s, at, r))
}

// lostRun is the run of w's claim in w's role of the highest entry.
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

// lostAtRun is the number of the points the state keeps of lost workers of p's claim at p's task,
// place and entry, whenever each fell: the count has no time window. A worker that never reaches
// ready fails its claim about once an hour, since supervise holds its restarted launch until the
// oldest of the claim's launch_failure_limit failed launches is an hour old, so failures that
// spacing keeps apart would never meet in any fixed window. A new run of the step counts from none.
func lostAtRun(s State, p LostWorker) int64 {
	var n int64
	for _, q := range s.LostWorkers {
		if q.Claim == p.Claim && q.Task == p.Task && q.Place == p.Place && q.Entry == p.Entry {
			n++
		}
	}
	return n
}

// keepLost adds the point p, where set, to the lost workers the state keeps, numbered after every
// point the state keeps of the same claim at the same task, place and entry (LostWorker.N).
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

// workerLostJudge is what the end of a step's worker's session with none running decides at at:
// where its claim's run is the one the step stands on, at a place of that role where the task runs
// free, and the core owes no task for that entry, the entry is owed again to the claim with its
// open, so the obligation of a task owed to a desired worker with no running session stands, told
// to the issue's architect. Each such end is a point the core keeps (State.LostWorkers): once
// w.Limit of them, this one counted, fall at that claim's run, whenever each fell, the entry is not
// owed again, and the architect is told that the restarts stopped. A retry, a ready agent or a
// delivered start clears no point; a new run of the step counts from none. A limit of 0 bounds nothing.
// Nothing else changes: no hold, no new entry, and in a lingering tree or an issue out of the
// workflow nothing at all.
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

// workerLost is the end of a step's worker's session with none running (workerLostJudge, restartOut).
func workerLost(s State, at core.Time, w WorkerLost) (State, []Effect) {
	return restartOut(s, at, workerLostJudge(s, at, w))
}
