package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/cievidence"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	WaitCI         = "ci"
	ToldCIFix      = "ci-fix"
	ToldCIFixAt    = "ci-fix-at"
	ToldCIFailure  = "ci-failure"
	ToldCIAttester = "ci-attester"
	ToldCIStep     = "ci-step"
	NoticeCIFailed = "ci-failed"
)

// CIFix is a second run of an implementation step, not the task's primary cursor.
// It stays attached until the primary step ends so its report can decide what runs next.
type CIFix struct {
	Place      int64    `json:"place"`
	Entry      int64    `json:"entry"`
	Claim      string   `json:"claim"`
	Head       string   `json:"head"`
	Checks     []string `json:"checks"`
	EndHead    string   `json:"endHead,omitempty"`
	Received   bool     `json:"received,omitempty"`
	ReturnTo   int64    `json:"returnTo,omitempty"`
	Report     Handoff  `json:"report,omitempty"`
	Deferred   bool     `json:"deferred,omitempty"`
	StepReport Handoff  `json:"stepReport,omitempty"`
}

func (f *CIFix) runsAt(place, entry int64) bool {
	return f != nil && f.Place == place && f.Entry > 0 && f.EndHead == "" && (entry == 0 || f.Entry == entry)
}

// CIHead is the commit Dispatch checks for the task's open pull request.
func CIHead(t Task) string {
	if t.PullState == PullRequestOpen {
		return t.PullHead
	}
	return ""
}

func firstImplementation(t Task) int64 {
	for i, step := range t.Line {
		if step.Implements {
			return int64(i + 1)
		}
	}
	return 0
}

func ciBlocked(s State, t Task) bool {
	if !s.LeavesCI {
		return false
	}
	if t.CIFix != nil {
		return true
	}
	head := CIHead(t)
	if head == "" {
		return false
	}
	ts, known := testedStatesOf(s.Tested, t.ID, head)
	return !known || CIWaitsForChecks(ts)
}

func CIWaitsForChecks(ts TestedStates) bool {
	if ts.Head != "" && !ts.SetKnown {
		return true
	}
	for _, check := range ts.Checks {
		state, held := checkStateOf(ts.States, check)
		if !held || state.CICase != "" && state.State != stateYes {
			return true
		}
	}
	return false
}

func ciFailures(s State, t Task) []string {
	ts, _ := testedStatesOf(s.Tested, t.ID, CIHead(t))
	return CIFailedChecks(ts)
}

func CIFailedChecks(ts TestedStates) []string {
	if !ts.SetKnown || ts.Head == "" {
		return nil
	}
	var failed []string
	for _, check := range ts.Checks {
		if state, ok := checkStateOf(ts.States, check); ok && ciJobFailed(state) {
			failed = append(failed, check)
		}
	}
	return failed
}

func ciJobFailed(state CheckState) bool {
	conclusion := cievidence.Conclusion(state.CICase)
	return state.State != stateYes && state.Ended && conclusion.Ended() && conclusion.Class() == cievidence.ClassFail
}

func ciFailureSequence(s State, t Task, check string) int64 {
	ts, _ := testedStatesOf(s.Tested, t.ID, CIHead(t))
	state, _ := checkStateOf(ts.States, check)
	return state.Seq
}

func ciMark(s State, t Task, kind, head, check string) Told {
	return Told{Kind: kind, Key: fmt.Sprintf("%s:%d:%s:%s:%s", s.Issue, s.Generation, t.ID, head, check)}
}

func (st *stepping) ciMark(t Task, kind, head, check string) Told {
	return ciMark(st.s, t, kind, head, check)
}

func (st *stepping) ciTell(place int64, t Task, why string) {
	step, ok := stepAt(t, place)
	if !ok {
		return
	}
	st.emit(Effect{Kind: EffectTell, Tell: Tell{Claim: claimOf(st.s, t, place), Role: step.Role, Task: t.ID, Why: why}})
}

func ciBrief(t Task, head string, checks []string) string {
	return fmt.Sprintf("Task %s: CI checks %q failed at %s.", t.ID, checks, head)
}

func (st *stepping) ciOwner(t Task, head, check string) {
	st.ciOwnerNotice(t, head, check, "")
}

func (st *stepping) ciOwnerNotice(t Task, head, check, detail string) {
	mark := st.ciMark(t, ToldCIFailure, head, check)
	if slices.Contains(st.s.Told, mark) {
		return
	}
	st.s.Told = putTold(st.s.Told, mark)
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeCIFailed, Task: t.ID, Place: t.At,
		Why: ciBrief(t, head, []string{check}) + detail}})
}

func (st *stepping) checkUnchangedFix(t Task, f CIFix) {
	if f.EndHead != f.Head || CIHead(t) != f.Head {
		return
	}
	ts, _ := testedStatesOf(st.s.Tested, t.ID, f.Head)
	for _, check := range f.Checks {
		if slices.Contains(st.s.Told, st.ciMark(t, ToldCIFailure, f.Head, check)) {
			continue
		}
		state, _ := checkStateOf(ts.States, check)
		switch {
		case state.State == stateYes:
			continue
		case ciJobFailed(state):
			st.ciOwner(t, f.Head, check)
		default:
			st.askTestingBound(TestingWait{Task: t.ID, Entry: f.Entry, Completed: st.at, Tested: f.Head,
				FixCheck: check, Generation: st.s.Generation})
		}
	}
}

func (st *stepping) ciFixBound(w TestingWait) {
	if !st.s.LeavesCI || st.s.OutOfWorkflow || st.s.Lingers || st.s.Generation != w.Generation {
		return
	}
	t, ok := taskOf(st.s.Tasks, w.Task)
	if !ok || t.State != TaskRunning && t.State != TaskPassed || onMainByOwnPullRequest(t) || w.Tested == "" || CIHead(t) != w.Tested {
		return
	}
	ts, _ := testedStatesOf(st.s.Tested, t.ID, w.Tested)
	if !ts.SetKnown || !slices.Contains(ts.Checks, w.FixCheck) {
		return
	}
	state, _ := checkStateOf(ts.States, w.FixCheck)
	if state.State != stateYes {
		st.ciOwnerNotice(t, w.Tested, w.FixCheck, " Dispatch still has no passing result after the fix.")
	}
}

func (st *stepping) settleCI() {
	if !st.s.LeavesCI || st.s.OutOfWorkflow || st.s.Lingers || st.s.TreeWaits {
		return
	}
	for ti := range st.s.Tasks {
		t := st.s.Tasks[ti]
		if t.State != TaskRunning && t.State != TaskPassed || onMainByOwnPullRequest(t) {
			continue
		}
		st.settleTaskCI(ti, t)
	}
}

func (st *stepping) settleTaskCI(ti int, t Task) {
	head := CIHead(t)
	failed := ciFailures(st.s, t)
	if f := t.CIFix; f != nil {
		if f.EndHead != "" {
			return
		}
		if f.Entry == 0 && f.Head != head {
			t.CIFix = nil
			target := f.ReturnTo
			if f.Received {
				target = earlierCIPlace(target, f.Place)
			}
			if target != 0 {
				st.returnAfterCI(ti, t, target, "The task head changed before its CI fix started."+ciReportText(f.StepReport))
				return
			}
			st.s.Tasks = putTask(st.s.Tasks, ti, t)
		} else if f.Head == head {
			st.addFixChecks(ti, f, t, failed)
			return
		} else {
			for _, check := range failed {
				mark := st.ciMark(t, ToldCIStep, head, fmt.Sprintf("%d:%s", f.Entry, check))
				if !slices.Contains(st.s.Told, mark) {
					st.s.Told = putTold(st.s.Told, mark)
					st.ciTell(f.Place, t, ciBrief(t, head, []string{check}))
				}
			}
			return
		}
	}
	if len(failed) == 0 {
		if t.Wait == WaitCI && !ciBlocked(st.s, t) {
			st.resumeCIPass(ti, lastReport(st.s, t))
		}
		return
	}
	first := firstImplementation(t)
	step, _ := stepAt(t, t.At)
	finished := t.State == TaskPassed || t.Wait == WaitCI || WaitsAtMergeGate(t)
	switch {
	case step.Phase == Retro || step.Phase == Merging:
		for _, check := range failed {
			st.ciOwner(t, head, check)
		}
	case step.Implements && !finished:
		entry, _ := entryRun(st.s.Runs, t.ID, t.At, step.Role)
		for _, check := range failed {
			mark := st.ciMark(t, ToldCIStep, head, fmt.Sprintf("%d:%s", entry.Entry, check))
			if !slices.Contains(st.s.Told, mark) {
				st.s.Told = putTold(st.s.Told, mark)
				st.ciTell(t.At, t, ciBrief(t, head, []string{check}))
			}
		}
	case first == 0:
		st.ciAttester(ti, t, head, failed, finished)
	case finished || t.At > first && isStepPlace(t, t.At):
		var fresh []string
		for _, check := range failed {
			if !slices.Contains(st.s.Told, st.ciMark(t, ToldCIFix, head, check)) {
				fresh = append(fresh, check)
			} else if finished && !slices.Contains(st.s.Told, st.ciFixAt(t, head, check)) {
				st.ciOwner(t, head, check)
			}
		}
		if len(fresh) == 0 {
			return
		}
		f := &CIFix{Place: first, Head: head, Claim: claimOf(st.s, t, first)}
		st.addFixChecks(ti, f, t, fresh)
		if st.s.Tasks[ti].CIFix.Entry == 0 {
			st.ciTell(first, t, ciBrief(t, head, fresh)+" A fix is waiting for you to finish your other step.")
		}
		if !finished {
			st.ciTell(t.At, t, ciBrief(t, head, fresh)+" The implementer is taking the fix. Continue at the commit your step names; leave these failures to the fix and do not push to the task branch.")
		}
	}
}

func (st *stepping) addFixChecks(ti int, f *CIFix, t Task, failed []string) {
	next := *f
	t.CIFix = &next
	for _, check := range failed {
		mark := st.ciMark(t, ToldCIFix, f.Head, check)
		if slices.Contains(st.s.Told, mark) || slices.Contains(next.Checks, check) {
			continue
		}
		next.Checks = append(slices.Clone(next.Checks), check)
		st.s.Told = putTold(st.s.Told, mark)
		st.s.Told = putTold(st.s.Told, st.ciFixAt(t, f.Head, check))
		if next.Entry > 0 {
			st.ciTell(f.Place, t, ciBrief(t, f.Head, []string{check})+" Take this check in the same fix.")
		}
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	if next.Entry > 0 || len(next.Checks) == 0 {
		return
	}
	step := t.Line[f.Place-1]
	if agentRunning(st.s, "", 0, agentOfStep(step, f.Claim)) {
		return
	}
	next.Entry = max(highestEntry(st.s.Runs, step.Role), roleEntry(st.s.Entries, step.Role)) + 1
	st.s.Runs = putRun(st.s.Runs, Run{Task: t.ID, Place: f.Place, Role: step.Role, Claim: f.Claim, Entry: next.Entry, Phase: step.Phase, Given: true})
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.rememberRunningAgent(Task{ID: t.ID, At: f.Place}, step, f.Claim)
	st.owe(EffectOweTask, Owe{Claim: f.Claim, Role: step.Role, Task: t.ID, Place: f.Place, Entry: next.Entry, Phase: step.Phase,
		FixHead: f.Head, FixChecks: next.Checks, Reason: ciBrief(t, f.Head, next.Checks) +
			" Use the task's working copy at this head. Read the job log. Fix failures caused by this change. Push a repair to the task branch. " +
			"For a failure outside the change, push nothing. Record that failure before a rerun. Rerun the job at most once at this head." + ciReportText(next.StepReport)})
}

func (st *stepping) ciFixAt(t Task, head, check string) Told {
	return st.ciMark(t, ToldCIFixAt, head, fmt.Sprintf("%d:%s", ciFailureSequence(st.s, t, check), check))
}

func (st *stepping) ciMergeReturn(w TestingWait) {
	ti, ok := taskIndex(st.s.Tasks, w.Task)
	if !ok || st.s.OutOfWorkflow || st.s.Lingers {
		return
	}
	t := st.s.Tasks[ti]
	if t.State != TaskRunning || standing(t) != Merging || implements(t) || w.Tested == "" || CIHead(t) != w.Tested {
		return
	}
	entry, found := entryRun(st.s.Runs, t.ID, t.At, Merger)
	place := ciAttestingPlace(t)
	if !found || entry.Entry != w.Entry || place == 0 {
		return
	}
	for _, check := range ciFailures(st.s, t) {
		st.s.Told = putTold(st.s.Told, st.ciMark(t, ToldCIAttester, w.Tested, check))
	}
	st.s.Told = putTold(st.s.Told, st.ciMark(t, ToldCIAttester, w.Tested, ""))
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == t.At }, core.NoLongerWanted)
	st.emit(Effect{Kind: EffectEndStep, Step: StepRecord{Task: t.ID, Place: t.At, Role: Merger, Claim: entry.Claim,
		Entry: entry.Entry, Result: ResultFailed, Commit: w.Tested}})
	st.wakeCIAttester(ti, t, place, fmt.Sprintf("Task %s cannot merge at %s: %s. Investigate and name only the affected inputs in a failed attestation.",
		t.ID, w.Tested, w.Reason))
}

func ciInputFailure(s State, t Task, r Report) bool {
	if !s.LeavesCI || r.Verdict != VerdictFail || len(r.FailedTasks) == 0 || implements(t) || r.Commit == "" || r.Commit != CIHead(t) {
		return false
	}
	prefix := ciMark(s, t, ToldCIAttester, r.Commit, "")
	return slices.ContainsFunc(s.Told, func(mark Told) bool {
		return mark.Kind == prefix.Kind && strings.HasPrefix(mark.Key, prefix.Key)
	})
}

func (st *stepping) ciMergedDefects(t Task, r Report) bool {
	all := true
	for _, id := range r.FailedTasks {
		input, ok := taskOf(st.s.Tasks, id)
		if !ok || !onMainByOwnPullRequest(input) {
			all = false
			continue
		}
		body := fmt.Sprintf("Task %s reported a CI failure of input %s, which is already on main.%s", t.ID, id,
			ciReportText(Handoff{Role: r.Role, Summary: r.Summary, Body: r.Body}))
		st.emit(Effect{Kind: EffectCIMergedDefect, Message: Message{Role: r.Role, Body: body}, Step: StepRecord{Commit: r.Commit}})
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: "defect-reported", Task: t.ID, Place: t.At, Why: body}})
	}
	return all
}

// CIReviewHead keeps the review at its starting commit while the repair runs.
func CIReviewHead(fixHead, endHead, current string) string {
	if endHead != "" && endHead != current && fixHead != current {
		return ""
	}
	return fixHead
}

func (st *stepping) ciReviewResult(task string) {
	ti, ok := taskIndex(st.s.Tasks, task)
	if !ok || st.s.Lingers || st.s.OutOfWorkflow {
		return
	}
	t := st.s.Tasks[ti]
	if t.CIFix == nil || t.State != TaskRunning || t.Wait != "" || standing(t) != Reviewing {
		return
	}
	row := rowAt(st.s.Rows, t.ID, t.At, Reviewer)
	if row.Completed == 0 || row.Decision.State == "" || row.Decision.Head != CIReviewHead(t.CIFix.Head, t.CIFix.EndHead, CIHead(t)) {
		return
	}
	word, _ := handoffOf(Reviewing)
	report := Handoff{Word: word, Role: row.Role, Version: row.Version, Session: row.Session, Head: row.Commit,
		Summary: row.Summary, Body: row.Report, Verdict: row.Verdict}
	entry, _ := entryRun(st.s.Runs, t.ID, t.At, Reviewer)
	ended, worked := endingOf(st.s, t, Reviewing, row, entry)
	switch row.Decision.State {
	case DecisionApproved:
		if !st.approveAttestation(t, row) {
			return
		}
		st.moveOn(ti, report, ended, worked)
	case DecisionChangesRequested:
		report.Summary = strings.TrimSpace(report.Summary + "\n" + row.Decision.Body)
		st.returnWork(ti, row.ReturnTo, report, row.Decision.Body, ended, worked)
	}
}

func ciReportText(report Handoff) string {
	if report.Body == "" && report.Summary == "" {
		return ""
	}
	return fmt.Sprintf("\n\nThe %s reported:\n%s", report.Role, strings.TrimSpace(report.Summary+"\n"+report.Body))
}

func ciAttestingPlace(t Task) int64 {
	place := firstAttesting(t)
	if step, ok := stepAt(t, place); ok && step.Attests {
		return place
	}
	return 0
}

func (st *stepping) ciAttester(ti int, t Task, head string, failed []string, finished bool) {
	place := ciAttestingPlace(t)
	var fresh []string
	for _, check := range failed {
		if finished || place == 0 {
			st.ciOwner(t, head, check)
		}
		mark := st.ciMark(t, ToldCIAttester, head, check)
		if place != 0 && !slices.Contains(st.s.Told, mark) {
			fresh = append(fresh, check)
		}
	}
	if len(fresh) == 0 || t.Wait == WaitJoin || t.Wait == WaitVerifying {
		return
	}
	if !finished && (t.At != place || t.Wait != "") {
		return
	}
	for _, check := range fresh {
		st.s.Told = putTold(st.s.Told, st.ciMark(t, ToldCIAttester, head, check))
	}
	why := ciBrief(t, head, fresh) + " Investigate the failure. If it concerns work you attest, fail this step and name only the affected input tasks."
	if finished {
		st.wakeCIAttester(ti, t, place, why)
	} else {
		st.ciTell(place, t, why)
	}
}

func (st *stepping) wakeCIAttester(ti int, t Task, place int64, why string) {
	t.At, t.State, t.Wait = place, TaskRunning, ""
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enterCI(t, false, "Follow the separate failure notice for this task.")
	st.ciTell(place, t, why)
}

func (st *stepping) enterCI(t Task, movedBack bool, reason string) {
	first := len(st.effects)
	st.enter(t, movedBack, Handoff{}, reason, Notice{})
	for i := first; i < len(st.effects); i++ {
		if e := &st.effects[i]; e.Owe.Task == t.ID && (e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent) {
			e.Owe.CIRecheck = true
		}
	}
}

func (st *stepping) ciStepReturn(w TestingWait) {
	ti, ok := taskIndex(st.s.Tasks, w.Task)
	if !ok || st.s.OutOfWorkflow || st.s.Lingers {
		return
	}
	t := st.s.Tasks[ti]
	step, ok := stepAt(t, t.At)
	if !ok || t.CIFix == nil || w.Number <= 0 || w.Number >= t.At {
		return
	}
	entry, ok := entryRun(st.s.Runs, t.ID, t.At, step.Role)
	if !ok || entry.Entry != w.Entry {
		return
	}
	carried := Handoff{Role: step.Role, Summary: w.Reason}
	_, worked := endingOf(st.s, t, step.Phase, rowAt(st.s.Rows, t.ID, t.At, step.Role), entry)
	worked.Claim = entry.Claim
	st.deferCITransition(ti, w.Number, carried, worked)
}

// parkCIPass keeps the last completed step at its place so the next check event can
// release the same pass, or start a repair without undoing the pass.
func (st *stepping) parkCIPass(ti int, t Task, ended Notice, worked StepRecord) {
	already := t.Wait == WaitCI
	t.Wait = WaitCI
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.forgetRunningAgent(t.ID)
	if !already && worked.Entry > 0 {
		st.emit(Effect{Kind: EffectEndStep, Step: worked})
		st.tellEnded(ended)
	}
}

func (st *stepping) resumeCIPass(ti int, carried Handoff) {
	t := st.s.Tasks[ti]
	t.Wait = ""
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.moveOn(ti, carried, Notice{}, StepRecord{})
}

func (st *stepping) reportCIFix(ti int, t Task, r Report) bool {
	f := t.CIFix
	if f == nil || !f.runsAt(f.Place, r.Entry) || r.Entry != f.Entry || r.Claim != f.Claim || t.Line[f.Place-1].Role != r.Role {
		return false
	}
	if current := CIHead(t); current == "" || r.Commit != current {
		st.refuse(409, "HANDOFF_CI_HEAD_CHANGED",
			fmt.Sprintf("Task %s no longer holds repair commit %s. Complete again at its current head.", t.ID, r.Commit))
		return true
	}
	if r.ReturnTo > 0 {
		if words := returnRefusal(st.s.Issue, t, f.Place, t.Line[f.Place-1].Phase, r.ReturnTo); words != "" {
			st.refuseSpent(r, "RETURN_REFUSED", words)
			return true
		}
	}
	next := *f
	next.EndHead = r.Commit
	next.Report = Handoff{Role: r.Role, Summary: r.Summary, Body: r.Body, Head: next.EndHead, Verdict: r.Verdict,
		Version: r.Version, Session: r.Session}
	result := ResultPassed
	if r.Verdict == VerdictFail {
		result = ResultFailed
		next.ReturnTo = earlierCIPlace(next.ReturnTo, cmp.Or(r.ReturnTo, f.Place))
	}
	st.spend(r)
	st.closeOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == f.Place && o.Entry == f.Entry }, core.Advanced)
	st.emit(Effect{Kind: EffectEndStep, Step: StepRecord{Task: t.ID, Place: f.Place, Role: r.Role, Claim: r.Claim, Entry: f.Entry,
		Result: result, Record: r.Record, Commit: next.EndHead, FixChecks: next.Checks}})
	t.CIFix = &next
	if st.s.RunningAgentsKnown {
		if i := slices.IndexFunc(st.s.RunningAgents, func(a AgentOccupant) bool { return a.Task == t.ID && a.Place == f.Place }); i >= 0 {
			st.s.RunningAgents = slices.Delete(slices.Clone(st.s.RunningAgents), i, i+1)
		}
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.checkUnchangedFix(t, next)
	st.afterCIFix(ti, StepRecord{})
	st.settleCI()
	st.settleAttestations()
	return true
}

func earlierCIPlace(a, b int64) int64 {
	if a == 0 {
		return b
	}
	return min(a, b)
}

func (st *stepping) deferCITransition(ti int, target int64, carried Handoff, worked StepRecord) bool {
	t := st.s.Tasks[ti]
	f := t.CIFix
	if f == nil {
		return false
	}
	if target == 0 && f.EndHead == "" && isStepPlace(t, t.At+1) && !t.Line[t.At].Implements {
		return false
	}
	next := *f
	next.Deferred, next.StepReport = true, carried
	if target != 0 {
		worked.Result = ResultFailed
		if target == f.Place && f.EndHead == "" {
			next.Received = true
			if f.Entry > 0 {
				st.ciTell(f.Place, t, ciReportText(carried))
			}
		} else {
			next.ReturnTo = earlierCIPlace(next.ReturnTo, target)
		}
	}
	t.CIFix, t.Wait = &next, WaitCI
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.forgetRunningAgent(t.ID)
	st.afterCIFix(ti, worked)
	return true
}

func (st *stepping) afterCIFix(ti int, worked StepRecord) {
	t := st.s.Tasks[ti]
	f := t.CIFix
	ready := f != nil && f.EndHead != "" && (f.Deferred || t.Wait == WaitCI || t.State == TaskPassed || WaitsAtMergeGate(t))
	var target int64
	if ready {
		target = f.ReturnTo
		if (f.Head != f.EndHead || f.Received) && isStepPlace(t, f.Place+1) {
			target = earlierCIPlace(target, f.Place+1)
		}
	}
	if worked.Entry > 0 {
		if worked.Result == ResultFailed {
			worked.ReturnedTo = target
		}
		st.emit(Effect{Kind: EffectEndStep, Step: worked})
	}
	if !ready {
		return
	}
	t.CIFix = nil
	if target != 0 {
		if target > f.Place && f.Head != f.EndHead && f.Report.Verdict != VerdictFail {
			t.PassedHead, t.PassedHeadOnMain = f.EndHead, false
		}
		st.returnAfterCI(ti, t, target, "Continue the task at "+f.EndHead+" after its CI fix."+ciReportText(f.Report)+ciReportText(f.StepReport))
		return
	}
	if f.Head != f.EndHead && f.Report.Verdict != VerdictFail && (t.State == TaskPassed || WaitsAtMergeGate(t)) {
		t.PassedHead, t.JoinedHead, t.PassedHeadOnMain = f.EndHead, f.EndHead, false
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	// Attesting tasks can ask for their ancestry read as soon as the last
	// pass stands. Their merge/done gates still enforce the CI checks.
	if f.Deferred && (st.s.Attests || isStepPlace(t, t.At+1) || !ciBlocked(st.s, t)) {
		st.resumeCIPass(ti, f.StepReport)
	}
}

func (st *stepping) returnAfterCI(ti int, t Task, target int64, reason string) {
	t.At, t.Wait, t.State, t.Pass = target, "", TaskRunning, t.Pass+1
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enterCI(t, true, reason)
}
