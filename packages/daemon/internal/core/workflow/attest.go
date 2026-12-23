package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Attestation is one step's evidence about one implementation input, as task_attestations holds
// it: the input Task, the Attester task and the Position of its step, the Entry and join Attempt it
// was read on, the input's SourceHead, the ReadHead the step read, its Verdict and its Report.
type Attestation struct {
	Task       string
	Attester   string
	Position   int64
	Entry      int64
	Attempt    int64
	SourceHead string
	ReadHead   string
	Verdict    string
	Report     string
}

// Input is one key of a map of heads and the head it names: a task's joined inputs, a completion's
// expected inputs or an ancestry read's.
type Input struct {
	Key  string
	Head string
}

// AttestationRead is the completion route's ancestry read of the commit an attesting completion
// names (intake.AttestationRead); Head "" is no read. Entry is the entry of the run the completion
// is of, as the route read it, not the entry the claim serves (Report.Entry).
type AttestationRead struct {
	Task     string
	Position int64
	Entry    int64
	Attempt  int64
	Head     string
	Inputs   []Input
}

// MergeForward is the record's ask that Role merge Base forward onto Head, made while the issue
// stood at Phase, and the merges forward of the same stretch of work that landed before it, oldest
// first (record.MergeForward); Head "" is no ask.
type MergeForward struct {
	Head      string
	Base      string
	Role      string
	Phase     Phase
	Own       bool
	Landed    string
	Earlier   []LandedMergeForward
	Withdrawn bool
}

// asked reads an ask that names no role as the implementer's, as a daemon before the merger was
// asked wrote every ask.
func (m MergeForward) asked() string {
	if m.Role == "" {
		return Implementer
	}
	return m.Role
}

type LandedMergeForward struct {
	Head   string
	Landed string
}

// Told is a message the attestation sends once, as processed_events marks it: its Kind and Key.
type Told struct {
	Kind string
	Key  string
}

// VerdictRead is a reviewer's completed read of an input, which only its round's approval makes a
// pass.
const VerdictRead = "read"

// What a running task's step waits for before its start is delivered (record.StepWait), and
// WaitVerifying, what a task the guard holds while another task verifies waits for: the end of that
// verifying, since nothing re-attests or returns it until then (aTaskVerifies, waitVerifying). A
// passed task holds it, and a running task that waited for its attestation, which it waits for
// again once the verifying ends (releaseVerifying).
const (
	WaitJoin        = "join"
	WaitAgent       = "agent"
	WaitAttestation = "attestation"
	WaitVerifying   = "verifying"
)

// The effects of attestation.
const (
	EffectTell        EffectKind = "tell"
	EffectLateReview  EffectKind = "late_review"
	EffectReadInputs  EffectKind = "read_attestations"
	EffectJoin        EffectKind = "join"
	EffectReadForward EffectKind = "read_forward"
)

// The kinds of Told: an input's head told to the tasks that need it; a rejection whose failure is
// main's told to the reviewer (tellRejection); a linked pull request's rejection that no own decision
// names a task for, told to the reviewer.
const (
	ToldInputHead       = "attestation-input-told"
	ToldFailureOnMain   = "attestation-failure-on-main"
	ToldLinkedUndecided = "linked-rejection-undecided"
)

// Tell is words to the worker of a step of another task than the one the report is of: the Claim
// and Role it runs on, its Task, and Why.
type Tell struct {
	Claim string
	Role  string
	Task  string
	Why   string
}

// LateReview carries all its carrier tells, since the step that emits it may join the reviewed
// task again and clear the reviewer's row (rejoinedRow) before the carrier runs. It uses the rework
// head because moving back within rework changes the return count.
type LateReview struct {
	Claim       string
	Role        string
	Task        string
	Reviewed    string
	Report      Handoff
	ReviewHead  string
	ReviewBody  string
	ReworkHead  string
	ReworkPlace int64
}

// FailedInput is why an attesting step's failure returns an input's work to it: the attesting
// Task and its step's Place, the failed Input at its passed Head, and the review's head and body.
// Where the settle returns a task whose own head's read lacks inputs, Lacking is each input that read
// compared that the head does not contain, in key order (main's lackingInputs); where it returns a
// task no read can serve, Unread says its step has no run in this generation; where it returns a task
// whose pass at Head went stale, Moved is the head its pull request moved to by a commit that is no
// merge of main (movedFrom). The runner names them in the start, in main's words
// (cybermonklabs/legion#9982, workflow/attestation.go:787-808).
type FailedInput struct {
	Task       string
	Place      int64
	Input      string
	Head       string
	ReviewHead string
	ReviewBody string
	Lacking    []Input
	Unread     bool
	Moved      string
}

// ReadInputs is the ancestry read of a passed task's head that its attestation waits for
// (record.TaskBranch with ReadAttestations): the Task, its join Attempt, and the Position and Entry
// of its step's latest run.
type ReadInputs struct {
	Task     string
	Attempt  int64
	Position int64
	Entry    int64
}

// Join is the join of Task's needs at Attempt (record.TaskBranch) and the start it holds until the
// join is made (record.WaitedStart): the Role, Place and Phase of the step, the phase From the move
// left, moved back, and the Reason. Carried marks a join whose start the task's row keeps as it is:
// the join of a wait a re-admission carried from a generation the issue has left (the settle's
// joinCarried), and the rejoin of a task whose step never started (rejoinAttester's carried). It
// carries no From, MovedBack or Reason of its own.
type Join struct {
	Task    string
	Attempt int64
	Role    string
	Place   int64
	Phase   Phase
	From    Phase
	Reason  string
	Carried bool
}

// Forward is Dispatch's answer to the read of whether only merges of main lead from From to To on a
// task's own pull request (record.ForwardRead, Dispatch's base_merges_only): Carries where every
// commit From..To that main lacks is a merge commit of exactly two parents, one of them a commit of
// main, whatever tree it records. From "" is no answer: no read, a read still pending, or one
// Dispatch could not read.
type Forward struct {
	From    string
	To      string
	Carries bool
}

// ReadForward is the read a pass at From waits for, of Task's own pull request, which holds To:
// whether only merges of main lead from From to To (EffectReadForward).
type ReadForward struct {
	Task string
	From string
	To   string
}

// carriedTo says whether a pass at head stands at the head t's own pull request holds: head is that
// head, or only merges of main lead from head to it, whatever they change, as Dispatch answered the
// read of the pair (each pass, the owner's acceptance included, carries across a merge of main).
// The merge's gate reads it at t's joined head (passedHeadCurrent), and the
// settle reads it at a review's approved head (settleAttestations).
func carriedTo(t Task, head string) bool {
	return head == t.PullHead || head != "" && t.Forward == Forward{From: head, To: t.PullHead, Carries: true}
}

// movedFrom says whether a pass at head went stale: t's own pull request is open at another head, and
// Dispatch answered the read of the pair that a commit other than a merge of main leads there (such
// a commit makes the pass stale, so its step runs again).
func movedFrom(t Task, head string) bool {
	return t.PullState == PullRequestOpen && head != "" && head != t.PullHead && t.Forward == Forward{From: head, To: t.PullHead}
}

// forwardDue says whether a pass at head waits for the read of whether only merges of main lead from
// head to the head t's open pull request holds: the pull request stands at another head, and no answer
// names that pair.
func forwardDue(t Task, head string) bool {
	return t.PullState == PullRequestOpen && head != "" && head != t.PullHead && (t.Forward.From != head || t.Forward.To != t.PullHead)
}

// readForward asks the read of whether only merges of main lead from head to the head t's own pull
// request holds, once in a step.
func (st *stepping) readForward(t Task, head string) {
	read := ReadForward{Task: t.ID, From: head, To: t.PullHead}
	if slices.ContainsFunc(st.effects, func(e Effect) bool { return e.Kind == EffectReadForward && e.Forward == read }) {
		return
	}
	st.emit(Effect{Kind: EffectReadForward, Forward: read})
}

func implements(t Task) bool {
	return slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Implements })
}

// stepsPassed counts a task in verifying, the done task that merges while its issue's close waits.
func stepsPassed(t Task) bool {
	return t.State == TaskPassed || t.State == TaskVerifying || t.State == TaskDone
}

func isDone(t Task) bool {
	return t.State == TaskVerifying || t.State == TaskDone
}

// aTaskVerifies says whether a task of tasks verifies: the done task that merges, while its issue's
// close waits. While one does, nothing re-attests or returns an input; the next change does it
// (LEGION's rule). So the settle rejoins no attester (rejoinAttester), its last pass
// returns no task (returnLacking), and a task either would move records the verifying it waits for
// (waitVerifying), until a settle that finds no task verifying gives it back its wait
// (releaseVerifying).
func aTaskVerifies(tasks []Task) bool {
	return slices.ContainsFunc(tasks, func(t Task) bool { return t.State == TaskVerifying })
}

// onMainByOwnPullRequest reports whether t's own pull request merged into its base as the task's
// work. A merge into another issue's branch or a join branch does not count. The move into merging
// uses this narrower check because it takes the task's own pull request's merge.
func onMainByOwnPullRequest(t Task) bool {
	return t.PullState == PullRequestMerged && !t.PullMergedIntoIssueBase
}

// onMain uses the task's own recorded merge or an on-main fact in the supplied state.
func onMain(t Task) bool {
	return onMainByOwnPullRequest(t) || t.PassedHeadOnMain
}

// onMainHead is the head of t's work on main as the state records it: its own pull request's head
// where that pull request merged as the issue's work (onMainByOwnPullRequest), else its passed head
// where the base of its branch holds it (PassedHeadOnMain), and "" where its work is not on main.
func onMainHead(t Task) string {
	switch {
	case onMainByOwnPullRequest(t):
		return t.PullHead
	case t.PassedHeadOnMain:
		return t.PassedHead
	}
	return ""
}

// defectHead is the head a defect of the work on main of failed records (recordDefect): the commit
// the failing completion reported, or, where it reported none, the head of failed's work on main the
// record holds (onMainHead). The contract lets a tester's and a reviewer's completion name no
// commit. The fallback is the recorded head of the failed task's work on main.
func defectHead(reported string, failed Task) string {
	if reported != "" {
		return reported
	}
	return onMainHead(failed)
}

// revocable says whether a failure sends input t back to its last implementation step: its steps
// passed and its work is not on main (onMain: a merge into another issue's branch leaves it
// revocable).
func revocable(t Task) bool {
	return stepsPassed(t) && !onMain(t)
}

// standsOnMain says whether t's steps passed and its work is on main (onMain), whoever put it
// there. No return can bring an input its head lacks (revocable is false), and it holds no task that
// needs it nor the merge's gate (inputDone), so the issue reaches verifying, whose checks raise a
// defect of main's. It is done only as any task is, through finishAttested (LEGION's decision of
// 2026-12-16 22:42Z, INFRA-3570).
func standsOnMain(t Task) bool {
	return stepsPassed(t) && onMain(t)
}

// inputDone says whether need holds no task that needs it, nor the merge's gate: it is done or
// verifying, or stands as on main (standsOnMain).
func inputDone(need Task) bool {
	return isDone(need) || standsOnMain(need)
}

// onMainFailure says whether a failure names at least one task (failed) and every task it names is
// on main (onMain), an implementing task failed by its own tester or reviewer included. Such a
// failure holds no task (R7): no change of that work can answer it, so the defect the issue records
// of it carries it to the next change (recordMergedDefects).
func onMainFailure(s State, failed []string) bool {
	return len(failed) > 0 && !slices.ContainsFunc(failed, func(id string) bool {
		input, _ := taskOf(s.Tasks, id)
		return !onMain(input)
	})
}

// rowSendsBack says whether row, the completion of t's step at its place, would send t back: a test
// or step that failed, or, where t stands at its review, the reviewer's row requests changes on t's
// own pull request, which rejects the round (pullRound).
func rowSendsBack(t Task, row Row) bool {
	at := standing(t)
	return (at == Testing || at == StepPhase) && row.Verdict == VerdictFail ||
		at == Reviewing && row.Decision.State == DecisionChangesRequested
}

// namedFailed is each task the completion row of t's step at its place fails (R24: "its report names
// each task that it attests and that failed"): at a step place of a plan that attests, whose step
// attests inputs, the inputs row names, or its one input where it names none and fails, as
// attestationOf settles them (attestationReport); at a step that attests nothing, t itself where
// row would send it back (rowSendsBack).
func namedFailed(s State, t Task, row Row) []string {
	inputs := attestedInputs(s, t, t.At)
	if !isStepPlace(t, t.At) || len(inputs) == 0 {
		if rowSendsBack(t, row) {
			return []string{t.ID}
		}
		return nil
	}
	fails := row.Verdict == VerdictFail || row.Role == Reviewer && (len(row.FailedTasks) > 0 || row.Decision.State == DecisionChangesRequested)
	failed, code, _ := attestationReport(t.ID, inputs, row.FailedTasks, fails)
	if code != "" {
		return nil
	}
	return failed
}

// mergedFailure identifies a recorded on-main failure of this step's current run and join attempt
// that still holds no task: every task other than t that it names (namedFailed) is still on main. A
// later merge does not turn an older returned failure into a recorded defect, and an input that
// leaves main again (its base's ancestry cleared) makes the failure one of work not on main, which
// the settle judges as any other. A failure of t's own work keeps its mark: t's move on, as after a
// pass, writes its passed head, which can clear t's own ancestry fact in the same step, and that
// must not send back a task the pass would let go on. A failure recorded with no run of its step
// (MainFailureNoRun, a held claim's completion) stands only while the step still has no run: a run
// started there is no longer that failure's run.
func mergedFailure(s State, t Task, row Row) bool {
	entry, ok := entryRun(s.Runs, t.ID, row.Place, row.Role)
	if !row.MainFailureRecorded || row.MainFailureNoRun != !ok || row.MainFailureEntry != entry.Entry ||
		row.MainFailureAttempt != t.JoinAttempt {
		return false
	}
	return !slices.ContainsFunc(namedFailed(s, t, row), func(id string) bool {
		input, _ := taskOf(s.Tasks, id)
		return id != t.ID && !onMain(input)
	})
}

// mayRejoinAttester says whether the failure of t's own step, where it stood and was recorded as a
// defect (mergedFailure), does not hold the rejoin the settle is about to make: that failure sends
// no task back, so it is no reason to read t's inputs again, and its report stays (R7). It holds
// only the rejoin its own row's failure would drive, at t's place: a join no longer current reads
// the inputs again whatever the row says, and that rejoin's new attempt retires the mark.
func mayRejoinAttester(s State, t Task) bool {
	return !mergedFailure(s, t, rowAt(s.Rows, t.ID, t.At, stepRole(t)))
}

// stepRole is the role of the step t stands at, "" where t stands at no step.
func stepRole(t Task) string {
	step, ok := stepAt(t, t.At)
	if !ok {
		return ""
	}
	return step.Role
}

// recordMergedDefects records each named task on main and marks a failure that holds no task.
func (st *stepping) recordMergedDefects(t Task, row Row, _ Report) bool {
	return st.recordNamedMergedDefects(t, row, namedFailed(st.s, t, row))
}

func (st *stepping) recordNamedMergedDefects(t Task, row Row, named []string) bool {
	for _, id := range named {
		if input, _ := taskOf(st.s.Tasks, id); onMain(input) {
			st.recordDefect(t, row.Place, id, row.Role, defectHead(row.Commit, input), row.Summary, row.Record)
		}
	}
	if !onMainFailure(st.s, named) {
		return false
	}
	// Keep the reviewed head written earlier in this report.
	row = rowAt(st.s.Rows, row.Task, row.Place, row.Role)
	entry, ok := entryRun(st.s.Runs, t.ID, row.Place, row.Role)
	row.MainFailureRecorded, row.MainFailureNoRun = true, !ok
	row.MainFailureEntry, row.MainFailureAttempt = entry.Entry, t.JoinAttempt
	st.s.Rows = putRow(st.s.Rows, row)
	return true
}

func (st *stepping) recordDefect(t Task, place int64, failed, role, head, summary, record string) {
	_, ok := entryRun(st.s.Runs, t.ID, place, role)
	st.emit(Effect{Kind: EffectRecordDefect, Defect: Defect{Task: failed, Role: role, Head: head,
		Why: mergedDefectWords(st.s.Issue, t.ID, place, role, failed, summary, record, !ok)}})
}

// RestoreMergedFailures reconstructs the settle guard from a defect's existing report
// reference and the evidence of the step that reported it. Only a current attestation
// can release the review gate; a report attached to an ended run leaves that evidence alone.
func RestoreMergedFailures(s *State, defects []Defect) {
	for i := range s.Rows {
		row := &s.Rows[i]
		t, ok := taskOf(s.Tasks, row.Task)
		if !ok || row.Place != t.At || row.Completed == 0 || row.Record == "" ||
			(t.Wait != WaitAttestation && t.Wait != WaitVerifying) {
			continue
		}
		run, ran := entryRun(s.Runs, t.ID, row.Place, row.Role)
		matches := func(id string) bool {
			input, ok := taskOf(s.Tasks, id)
			if !ok || !onMain(input) {
				return false
			}
			why := mergedDefectWords(s.Issue, t.ID, row.Place, row.Role, id, row.Summary, row.Record, !ran)
			return slices.ContainsFunc(defects, func(d Defect) bool {
				return d.Role == row.Role && d.Head == defectHead(row.Commit, input) && d.Why == why
			})
		}
		var failed, current []string
		for _, id := range failedInputs(*s, t, row.Place, run.Entry) {
			failed = append(failed, id)
			evidence, _ := evidenceOf(s.Evidence, id, t.ID, row.Place)
			if evidence.Report == row.Record {
				current = append(current, id)
			}
		}
		switch {
		case len(current) != 0 && !slices.ContainsFunc(current, func(id string) bool { return !matches(id) }):
			row.FailedTasks = current
		case ran && run.EndedReport == row.Record && len(current) == 0 && onMainFailure(*s, failed) &&
			slices.ContainsFunc(failed, matches):
			row.FailedTasks = failed
		case len(attestedInputs(*s, t, row.Place)) == 0 && matches(t.ID) &&
			(!ran || run.EndedReport == row.Record):
			row.FailedTasks = nil
		default:
			continue
		}
		row.MainFailureRecorded, row.MainFailureNoRun = true, !ran
		row.MainFailureEntry, row.MainFailureAttempt = run.Entry, t.JoinAttempt
	}
}

// implementsOnSettledPullRequest says whether the current report r is the completion of t's
// implementation while t's own pull request, as the state holds it, can change no more and does not
// hold r's commit: it is closed without merging (PullRequestClosed), or merged, into any branch, at
// another head than r.Commit. Such a completion is refused, with its reason, and the issue stays in
// implementing (LEGION's rulings of 2026-12-18 09:36Z and 15:40Z on its progress decision of
// 2026-12-17 23:07Z, INFRA-3570). A completion is held only while its pull request can still change:
// with no pull request known yet, the implementer's row records it, t stays in implementing, and the
// pull request event that brings a pull request to the commit it reports moves t on (report,
// pullRequestEvent). A completion at a merged pull request's head applies (appliesImplementation).
func implementsOnSettledPullRequest(s State, t Task, r Report) bool {
	pr := s.PullRequest
	return standing(t) == Implementing &&
		(pr.State == PullRequestClosed || pr.State == PullRequestMerged && pr.Head != r.Commit)
}

// implementationInputs is each task that implements whose work t reads: t's needs, through each
// need that implements nothing to its own needs, in the plan's order.
func implementationInputs(tasks []Task, t Task) []string {
	var seen, found []string
	var visit func(string)
	visit = func(id string) {
		if slices.Contains(seen, id) {
			return
		}
		seen = append(seen, id)
		u, ok := taskOf(tasks, id)
		switch {
		case !ok:
		case implements(u):
			found = append(found, id)
		default:
			for _, need := range u.Needs {
				visit(need)
			}
		}
	}
	for _, need := range t.Needs {
		visit(need)
	}
	var inputs []string
	for _, u := range tasks {
		if slices.Contains(found, u.ID) {
			inputs = append(inputs, u.ID)
		}
	}
	return inputs
}

// attestedInputs is the work the step at place of t attests: t's own where t implements and its
// last implementation step is behind the step, since a step before it reads no implementation of
// the task yet; else the implementation inputs t reads.
func attestedInputs(s State, t Task, place int64) []string {
	if !s.Attests {
		return nil
	}
	return plannedAttestedInputs(s.Tasks, t, place)
}

func plannedAttestedInputs(tasks []Task, t Task, place int64) []string {
	if step, ok := stepAt(t, place); !ok || !step.Attests {
		return nil
	}
	if implements(t) {
		if place < lastImplementation(t) {
			return nil
		}
		return []string{t.ID}
	}
	return implementationInputs(tasks, t)
}

func currentAttestationPass(tasks []Task, a Attestation, passedHead string) bool {
	return core.CurrentAttestationPass(a.Verdict, a.SourceHead, passedHead, a.Task, func() []string {
		if attester, ok := taskOf(tasks, a.Attester); ok {
			return plannedAttestedInputs(tasks, attester, a.Position)
		}
		return nil
	})
}

// lastImplementation is the place of t's last step of the type implementation, which a failed
// attestation returns the task's work to and whose pass records its head; 0 where none is.
func lastImplementation(t Task) int64 {
	for p := int64(len(t.Line)); p >= 1; p-- {
		if t.Line[p-1].Implements {
			return p
		}
	}
	return 0
}

// joinInputs is the heads t's join takes, its direct needs' and its implementation inputs' passed
// heads and the joined work of a direct need beyond its pass, and whether each has passed at a
// recorded head.
func joinInputs(tasks []Task, t Task) ([]Input, bool) {
	return joinInputsForReport(tasks, t, false)
}

func joinInputsForReport(tasks []Task, t Task, fails bool) ([]Input, bool) {
	var inputs []Input
	for _, id := range slices.Concat(t.Needs, implementationInputs(tasks, t)) {
		need, ok := taskOf(tasks, id)
		if !ok || need.PassedHead == "" || !stepsPassed(need) && !reworkReady(t, need, fails) {
			return nil, false
		}
		inputs = putInput(inputs, Input{Key: id, Head: need.PassedHead})
		if slices.Contains(t.Needs, id) && need.JoinedHead != "" && need.JoinedHead != need.PassedHead &&
			(stepsPassed(need) || headOf(t.JoinedInputs, "work:"+id) == need.JoinedHead) {
			inputs = putInput(inputs, Input{Key: "work:" + id, Head: need.JoinedHead})
		}
	}
	return inputs, true
}

func reworksHead(t Task, head string) bool {
	return (t.State == TaskRunning || t.State == TaskHeld) && t.Pass > 0 && t.At > 0 && t.At <= lastImplementation(t) &&
		head != "" && t.PassedHead == head
}

func reworkReady(attester, input Task, fails bool) bool {
	return fails && reworksHead(input, headOf(attester.JoinedInputs, input.ID))
}

// completionInputs is the heads a completion of the step at place of t must have read: for a task
// that implements, the join that started its work, so later repairs of an input do not move it, but
// the keys of what was read of it: an attestation head (attestation:), the head its own read covered
// (head:) and the digest of the inputs that read compared (read:), as main's
// record.StoredPlan.CompletionInputs leaves them out (cybermonklabs/legion#9982, 22fa0ba1,
// record/attestations.go:121) and the completion route's proof does (api/attestation.go); for one
// that only attests, the inputs' latest passes; and each attested input's passed head.
func completionInputs(s State, t Task, place int64, fails bool) ([]Input, bool) {
	var inputs []Input
	if implements(t) {
		for _, in := range t.JoinedInputs {
			if !strings.HasPrefix(in.Key, "attestation:") && !strings.HasPrefix(in.Key, "head:") &&
				!strings.HasPrefix(in.Key, "read:") {
				inputs = append(inputs, in)
			}
		}
	} else {
		var ready bool
		if inputs, ready = joinInputsForReport(s.Tasks, t, fails); !ready {
			return nil, false
		}
	}
	for _, id := range attestedInputs(s, t, place) {
		input, _ := taskOf(s.Tasks, id)
		if input.PassedHead == "" || id != t.ID && !stepsPassed(input) && !reworkReady(t, input, fails) {
			return nil, false
		}
		inputs = putInput(inputs, Input{Key: id, Head: input.PassedHead})
	}
	return inputs, true
}

// SharedReturnReadInputs supplies the heads for a route's ancestry read when the ordinary input
// snapshot is not ready. Step judges the report again after the read.
func SharedReturnReadInputs(s State, t Task, place int64, row Row, r Report) ([]Input, bool) {
	inputs := attestedInputs(s, t, place)
	fails := reportFails(r, row)
	_, code, _ := attestationReport(t.ID, inputs, r.FailedTasks, fails)
	if fails && code == "" {
		for _, id := range inputs {
			input, _ := taskOf(s.Tasks, id)
			if reworkReady(t, input, fails) {
				return completionInputs(s, t, place, fails)
			}
		}
	}
	return nil, false
}

func headOf(inputs []Input, key string) string {
	if i, found := slices.BinarySearchFunc(inputs, key, func(in Input, key string) int { return cmp.Compare(in.Key, key) }); found {
		return inputs[i].Head
	}
	return ""
}

func evidenceOf(evidence []Attestation, task, attester string, position int64) (Attestation, bool) {
	for _, a := range evidence {
		if a.Task == task && a.Attester == attester && a.Position == position {
			return a, true
		}
	}
	return Attestation{}, false
}

// failedInputs is each input the step at place of t attests whose evidence of entry and t's join
// attempt failed it.
func failedInputs(s State, t Task, place, entry int64) []string {
	var failed []string
	for _, id := range attestedInputs(s, t, place) {
		if a, ok := evidenceOf(s.Evidence, id, t.ID, place); ok && a.Verdict == VerdictFail && a.Entry == entry && a.Attempt == t.JoinAttempt {
			failed = append(failed, id)
		}
	}
	return failed
}

// putAttestation keeps a, unless the evidence of its step is of a later join attempt or entry,
// which a read of an earlier one does not replace.
func putAttestation(evidence []Attestation, a Attestation) []Attestation {
	if old, ok := evidenceOf(evidence, a.Task, a.Attester, a.Position); ok && cmp.Or(cmp.Compare(a.Attempt, old.Attempt), cmp.Compare(a.Entry, old.Entry)) < 0 {
		return evidence
	}
	return put(evidence, a, func(x, y Attestation) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Attester, y.Attester), cmp.Compare(x.Position, y.Position))
	})
}

func putInput(inputs []Input, in Input) []Input {
	return put(inputs, in, func(x, y Input) int { return cmp.Compare(x.Key, y.Key) })
}

func taskOf(tasks []Task, id string) (Task, bool) {
	if i, ok := taskIndex(tasks, id); ok {
		return tasks[i], true
	}
	return Task{}, false
}

func putTold(told []Told, m Told) []Told {
	return put(told, m, func(x, y Told) int { return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Key, y.Key)) })
}

// owedMergeForward says whether the record's open ask of the head pr stands at is still owed by
// the role it asks while the issue stands at at (record.OwedMergeForward): the merger's in merging
// alone, and one made at the implementation step only while its worker is the role it asked.
func owedMergeForward(s State, pr PullRequest, at Phase) bool {
	mf := pr.MergeForward
	switch {
	case pr.State != PullRequestOpen || mf.Head == "" || mf.Head != pr.Head || mf.Landed != "" || mf.Withdrawn:
		return false
	case mf.asked() == Merger:
		return at == Merging
	case mf.Own:
		return at == mf.Phase && workerAt(s.Tasks, pr.Task, at) == mf.asked()
	}
	return true
}

// workerAt is the role that works task at p (record.Issue.RunWorkerAt): the role of the step a
// running task stands at there, any task's where task is "", the architect at admitted, and no
// role otherwise, since a role is read from a step the issue runs and never from the phase alone.
func workerAt(tasks []Task, task string, p Phase) string {
	for _, t := range tasks {
		if task != "" && t.ID != task {
			continue
		}
		if step, ok := stepAt(t, t.At); ok && t.State == TaskRunning && step.Phase == p {
			return step.Role
		}
	}
	if p == Admitted {
		return Architect
	}
	return ""
}

// mergedForwardRefusal is the words of rule 14a's refusal of a current report r of t at a head a
// merge forward the record keeps replaced, or naming no head once one landed, and whether r meets
// it.
func mergedForwardRefusal(s State, t Task, r Report, reported Phase, current bool) (string, bool) {
	switch {
	case !current:
		return "", false
	case reported != Planning && reported != Testing && reported != Reviewing && reported != StepPhase && reported != Retro:
		return "", false
	}
	pr := s.PullRequest
	mf := pr.MergeForward
	if mf.Head == "" || r.Commit == pr.Head {
		return "", false
	}
	step, _ := stepAt(t, t.At)
	f := mergedForward{issue: s.Issue, role: r.Role, reported: reported, number: pr.Number, head: pr.Head, base: mf.Base,
		review: step.Type == TypeReview}
	if r.Commit == "" {
		f.landed = mf.Landed
		if f.landed == "" && len(mf.Earlier) > 0 {
			f.landed = mf.Earlier[len(mf.Earlier)-1].Landed
		}
		if f.landed == "" {
			return "", false
		}
	} else {
		replaced, ok := replacedBy(mf, r.Commit)
		if !ok {
			return "", false
		}
		f.replaced, f.landed = replaced.Head, replaced.Landed
	}
	if worker, holds := heldWorker(s, pr, reported); holds && worker == r.Role {
		f.wait = true
		if asked := mf.asked(); oneAgent(s, t, r.Role, asked) {
			f.wait, f.own = false, asked
		}
	}
	return f.words(), true
}

// replacedBy is the merge forward of the record's stretch of work whose merge replaced commit: the
// ask, where it landed and commit is its head, else the newest of those that landed before it.
func replacedBy(mf MergeForward, commit string) (LandedMergeForward, bool) {
	if mf.Landed != "" && mf.Head == commit {
		return LandedMergeForward{Head: mf.Head, Landed: mf.Landed}, true
	}
	for i := len(mf.Earlier) - 1; i >= 0; i-- {
		if mf.Earlier[i].Head == commit {
			return mf.Earlier[i], true
		}
	}
	return LandedMergeForward{}, false
}

// heldWorker is the worker of pr's task at at whom the record's ask holds, and whether it holds
// one (record.MergeForwardHolds): an ask still owed holds the worker its hold reaches, unless that
// worker is the role it asked, whose merge it is.
func heldWorker(s State, pr PullRequest, at Phase) (string, bool) {
	if !owedMergeForward(s, pr, at) {
		return "", false
	}
	worker := workerAt(s.Tasks, pr.Task, at)
	if !holdReaches(worker) || worker == pr.MergeForward.asked() {
		return "", false
	}
	return worker, true
}

// holdReaches is whether a merge forward holds role while it uses the shared workspace head.
func holdReaches(role string) bool {
	switch role {
	case Planner, Tester, Reviewer, Merger:
		return true
	case "", Architect, Implementer:
		return false
	}
	return true
}

// oneAgent says whether t's worker of role a and its worker of role b are one claim.
func oneAgent(s State, t Task, a, b string) bool {
	worker := taskWorker(s, t, a)
	return worker != "" && worker == taskWorker(s, t, b)
}

// taskWorker is the claim of t's latest run of role, else the claim its step of role starts on.
func taskWorker(s State, t Task, role string) string {
	if run, ok := lastRunOfRole(s.Runs, t.ID, role); ok {
		return run.Claim
	}
	if step, ok := stepAt(t, rolePlace(t, role)); ok {
		return step.Claim
	}
	return ""
}

func lastRunOfRole(runs []Run, task, role string) (Run, bool) {
	var found Run
	ran := false
	for _, run := range runs {
		if run.Task == task && run.Role == role && (!ran || run.Entry > found.Entry) {
			found, ran = run, true
		}
	}
	return found, ran
}

// attestationOf judges the inputs a report r of t attests (rules 14b and 14c): the evidence its
// taking keeps, and the code and words of its refusal, "" where none. Before every other clause, a
// current completion of an implementation whose own pull request is closed without merging, or
// merged at another head, is refused (implementsOnSettledPullRequest). A failure that names work
// already on main is taken as any other: it stands (recordMergedDefects).
func attestationOf(s State, t Task, row Row, entry Run, r Report, current, late bool) ([]Attestation, string, string) {
	if current && implementsOnSettledPullRequest(s, t, r) {
		return nil, "HANDOFF_NO_PULL_REQUEST", settledPullRequestWords(t.ID, r.Commit, s.PullRequest)
	}
	if !current || !s.Attests || !isStepPlace(t, t.At) {
		if len(r.FailedTasks) > 0 {
			return nil, "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords
		}
		return nil, "", ""
	}
	inputs := attestedInputs(s, t, t.At)
	fails := reportFails(r, row)
	failed, code, words := attestationReport(t.ID, inputs, r.FailedTasks, fails)
	switch {
	case code != "":
		return nil, code, words
	case r.Role == Reviewer && len(failed) > 0 && row.Decision.State == DecisionApproved:
		return nil, "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords
	case len(inputs) == 0 && !t.Line[t.At-1].Implements, late:
		return nil, "", ""
	case t.Wait != "":
		return nil, "ATTESTATION_WAITING", attestationWaitingWords
	}
	expected, ready := completionInputs(s, t, t.At, fails)
	if !ready {
		return nil, "ATTESTATION_INPUT_RUNNING", inputRunningWords
	}
	// The read's entry is the entry of the run r is read against, as the route read it (the route's
	// roleEntry). r's own entry, the one its claim serves, is held to that run only where both are
	// above 0, as rule 8 holds it (step.go's r.Entry != 0 && entry.Entry != 0): it stands for the
	// run where it is the run's entry, or where it is below it and is the entry of no run of another
	// step (entryStale). Rule 8 took such a report as this run's, a verdict on the head the pull
	// request stands at of an entry no move back raised. A claim that serves no entry, and a run
	// whose start raised none (the boot's open of an uncounted run, record.RunEntry), are compared
	// with nothing, here as there: no completion of theirs is refused at every try.
	read := r.Read
	proved := read.Head != ""
	if proved && (read.Task != t.ID || read.Position != t.At || read.Entry != entry.Entry || entryStale(s.Runs, entry, r) ||
		read.Attempt != t.JoinAttempt || read.Head != r.Commit || !slices.Equal(read.Inputs, expected)) {
		return nil, "ATTESTATION_STALE_READ", staleReadWords(s.Runs, t, entry, r, expected)
	}
	for _, in := range expected {
		if r.Commit == "" || !(r.Commit == in.Head || t.JoinedHead == r.Commit && headOf(t.JoinedInputs, in.Key) == in.Head || proved) {
			return nil, "ATTESTATION_OLD_HEAD", oldHeadWords(r.Commit, in.Key, in.Head)
		}
	}
	var kept []Attestation
	for _, id := range inputs {
		verdict := VerdictPass
		if r.Role == Reviewer && !fails {
			verdict = VerdictRead
		}
		if slices.Contains(failed, id) {
			verdict = VerdictFail
		} else if fails {
			input, _ := taskOf(s.Tasks, id)
			if reworkReady(t, input, fails) {
				continue
			}
		}
		kept = append(kept, Attestation{Task: id, Attester: t.ID, Position: t.At, Entry: entry.Entry, Attempt: t.JoinAttempt,
			SourceHead: headOf(expected, id), ReadHead: r.Commit, Verdict: verdict, Report: r.Record})
	}
	return kept, "", ""
}

func reportFails(r Report, row Row) bool {
	return r.Verdict == VerdictFail || r.Role == Reviewer && (len(r.FailedTasks) > 0 || row.Decision.State == DecisionChangesRequested)
}

// entryStale says whether r's entry, the entry r's claim serves, stands for no entry of run, the run
// of the step r is read against: both entries are above 0, as rule 8 requires, r's is not run's, and
// it is not one below it that no run of another step raised (otherStepOfEntry). Entries count per
// issue and role, so a claim's earlier entry can be its run of another task or place.
func entryStale(runs []Run, run Run, r Report) bool {
	e := r.Entry
	_, _, other := otherStepOfEntry(runs, r, e, run)
	return e != 0 && run.Entry != 0 && e != run.Entry && !(e < run.Entry && !other)
}

// otherStepOfEntry is the task and the step of the run of another step than run whose start raised
// entry e, the entry r's claim serves: the step the route resolved for r (r.Task and r.Place, from
// record.Store.RunOfEntry) where it is not run's, else, where e is above 0, the run in runs of r's
// claim and role at e whose task or place is not run's (a claim that serves no entry serves no
// run's); false where neither is.
func otherStepOfEntry(runs []Run, r Report, e int64, run Run) (string, int64, bool) {
	if r.Place != 0 && (r.Task != run.Task || r.Place != run.Place) {
		return r.Task, r.Place, true
	}
	for _, other := range runs {
		if e != 0 && other.Claim == r.Claim && other.Role == r.Role && other.Entry == e && (other.Task != run.Task || other.Place != run.Place) {
			return other.Task, other.Place, true
		}
	}
	return "", 0, false
}

// attestationReport is the inputs a report of task's step fails, failed naming them and fails
// whether it is a failure, and the code and words of its refusal where the names are wrong or
// missing: one input is failed unnamed.
func attestationReport(task string, inputs, failed []string, fails bool) ([]string, string, string) {
	if len(inputs) == 0 {
		if len(failed) > 0 {
			return nil, "FAILED_TASKS_UNEXPECTED", noInputsWords
		}
		return nil, "", ""
	}
	if !fails && len(failed) > 0 {
		return nil, "FAILED_TASKS_NEED_FAILURE", passNamesFailedWords
	}
	for i, id := range failed {
		if !slices.Contains(inputs, id) || slices.Contains(failed[:i], id) {
			return nil, "FAILED_TASK_INVALID", failedTaskInvalidWords(id, task)
		}
	}
	if fails && len(failed) == 0 {
		if len(inputs) != 1 {
			return nil, "FAILED_TASKS_REQUIRED", failedTasksRequiredWords(task, inputs)
		}
		return inputs, "", ""
	}
	return failed, "", ""
}

// lateFailureOfMain reads the inputs of the ended step, not the step the task now stands at.
// Nothing from the old run can replace the task's current attestation evidence.
func lateFailureOfMain(s State, t Task, row Row, entry Run, r Report) []string {
	if entry.Task != t.ID || entry.Place != row.Place || entry.Claim != r.Claim ||
		entry.Entry == 0 || r.Entry != entry.Entry || !isStepPlace(t, entry.Place) || !ranUnreported(row, entry, r.Claim) {
		return nil
	}
	switch r.Role {
	case Tester:
		if r.Verdict != VerdictFail {
			return nil
		}
	case Reviewer:
		if len(r.FailedTasks) == 0 || row.Decision.State == DecisionApproved {
			return nil
		}
	default:
		return nil
	}
	inputs := attestedInputs(s, t, entry.Place)
	failed, code, _ := attestationReport(t.ID, inputs, r.FailedTasks, true)
	if code != "" {
		return nil
	}
	if len(inputs) == 0 && onMain(t) {
		return []string{t.ID}
	}
	for _, id := range failed {
		if input, _ := taskOf(s.Tasks, id); onMain(input) {
			return failed
		}
	}
	return nil
}

// lateReviewReport says whether r is the first report of the reviewer's run of t whose request for
// changes already returned t's inputs (intake.LateAttestationReport): t waits for attestation at
// that step, the run and the row are t's own (another task's never make a report on t late), its
// row is not completed, and r is at the head the request was made at.
func lateReviewReport(s State, t Task, row Row, entry Run, r Report) bool {
	return s.Attests && !implements(t) && entry.Role == Reviewer && entry.Task == t.ID && entry.Place == t.At && entry.Given &&
		isStepPlace(t, t.At) && t.Wait == WaitAttestation && row.Task == t.ID && row.Place == t.At && row.Completed == 0 &&
		row.Decision.State == DecisionChangesRequested && row.Decision.Head == r.Commit && r.Commit != ""
}

// keepAttestations keeps the evidence a taken report of the task at index ti attests, and the
// heads its ancestry read proved joined at its commit, the task's own head left out.
func (st *stepping) keepAttestations(ti int, r Report, kept []Attestation) {
	for _, a := range kept {
		st.s.Evidence = putAttestation(st.s.Evidence, a)
	}
	if r.Read.Head == "" {
		return
	}
	t := st.s.Tasks[ti]
	t.JoinedHead, t.JoinedInputs = r.Commit, nil
	for _, in := range r.Read.Inputs {
		if in.Key != t.ID {
			t.JoinedInputs = append(t.JoinedInputs, in)
		}
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

func (st *stepping) tellLateReview(ti int, entry int64, carried Handoff, row Row) {
	t := st.s.Tasks[ti]
	for _, id := range failedInputs(st.s, t, t.At, entry) {
		input, _ := taskOf(st.s.Tasks, id)
		a, _ := evidenceOf(st.s.Evidence, id, t.ID, t.At)
		if st.tellSharedReturn(input, a.SourceHead, t, row, carried) {
			continue
		}
		place := lastImplementation(input)
		if place == 0 || onMain(input) {
			continue
		}
		role := input.Line[place-1].Role
		run, ok := lastRunOfRole(st.s.Runs, id, role)
		if !ok {
			continue
		}
		st.emit(Effect{Kind: EffectLateReview, Late: LateReview{Claim: run.Claim, Role: role, Task: id, Reviewed: t.ID, Report: carried,
			ReviewHead: row.Decision.Head, ReviewBody: row.Decision.Body}})
	}
}

func (st *stepping) tellSharedReturn(input Task, source string, attester Task, row Row, carried Handoff) bool {
	l, ok := SharedReturnTarget(st.s, input, source)
	if ok && carried.Version != 0 {
		l.Reviewed, l.Report = attester.ID, carried
		l.ReviewHead, l.ReviewBody = row.Decision.Head, row.Decision.Body
		st.emit(Effect{Kind: EffectLateReview, Late: l})
	}
	return ok
}

// SharedReturnTarget identifies the worker and episode without moving the task. Both completion
// and a GitHub rejection can supply the last fact needed for a return.
func SharedReturnTarget(s State, input Task, source string) (LateReview, bool) {
	if onMain(input) || !reworksHead(input, source) {
		return LateReview{}, false
	}
	place := lastImplementation(input)
	step := input.Line[place-1]
	target := LateReview{Role: step.Role, Task: input.ID, ReworkHead: input.PassedHead, ReworkPlace: place}
	for _, run := range s.OpenRuns {
		if run.Generation == s.Generation && run.Task == input.ID && run.Place == place && run.Role == step.Role {
			target.Claim = run.Claim
			return target, true
		}
	}
	target.Claim = claimOf(s, input, place)
	return target, true
}

// stepHead is the head the pass of t's step names, its row's commit or, at a review, the approved
// head; where neither names one, the head of the task's own pull request.
func stepHead(t Task, step LineStep, row Row) string {
	head := row.Commit
	if step.Phase == Reviewing && row.Decision.State == DecisionApproved {
		head = row.Decision.Head
	}
	if head == "" && t.PullState != "" {
		head = t.PullHead
	}
	return head
}

// acceptedHead is the head the owner's sign-off of t names, read as the engine's sign-off reads it:
// from the row of the step the acceptance accepts (the step before it, the engine's
// acceptedRoleOn), else the head of t's own pull request; at an acceptance that is t's first step,
// the pull request's head alone. The acceptance's own row, the sign-off, names no head (the
// loader's signOffRows).
func acceptedHead(rows []Row, t Task) string {
	if t.At > 1 {
		accepted := t.Line[t.At-2]
		return stepHead(t, accepted, rowAt(rows, t.ID, t.At-1, accepted.Role))
	}
	if t.PullState != "" {
		return t.PullHead
	}
	return ""
}

// namedHead is the head a pass of t's step names: acceptedHead at an acceptance, else stepHead of
// the step's own row.
func namedHead(rows []Row, t Task, step LineStep, row Row) string {
	if step.Phase == Accepting {
		return acceptedHead(rows, t)
	}
	return stepHead(t, step, row)
}

// passHead is the head passAttested records of a pass: namedHead, and, last, at the owner's
// acceptance of a task that implements nothing where it names none, the head the task joined, as
// the engine's sign-off of such a task passes it (engine_transition.go's head block).
func passHead(rows []Row, t Task, step LineStep, row Row) string {
	head := namedHead(rows, t, step, row)
	if head == "" && step.Phase == Accepting && !implements(t) {
		head = t.JoinedHead
	}
	return head
}

// passAttested records, on an attesting plan, the head of the pass of the task at index ti at its
// last implementation step or its last step (passHead), and holds a task of a line that merges at
// its last step, waiting for attestation, until mergeAttested lets it on; true where it holds the
// task. A task that moves leaves its step's wait behind. The on-main fact is of the passed head the
// loader read it at, so a pass at another head drops it.
func (st *stepping) passAttested(ti int) bool {
	t := st.s.Tasks[ti]
	lastStep := isStepPlace(t, t.At) && !isStepPlace(t, t.At+1)
	implemented := t.At == lastImplementation(t)
	changed := t.Wait != ""
	if st.s.Attests && isStepPlace(t, t.At) && t.Wait != WaitAttestation && (implemented || lastStep) {
		step := t.Line[t.At-1]
		head := passHead(st.s.Rows, t, step, rowAt(st.s.Rows, t.ID, t.At, step.Role))
		if implemented || !implements(t) {
			t.PassedHeadOnMain = t.PassedHeadOnMain && head == t.PassedHead
			t.PassedHead = head
		}
		t.JoinedHead, changed = head, true
	}
	if st.s.Attests && Merges(t) && lastStep && t.At < int64(len(t.Line)) {
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
		if !st.mergeAttested(ti) {
			st.waitAttestation(ti)
			return true
		}
		t = st.s.Tasks[ti]
		changed = t.Wait != ""
	}
	if changed {
		t.Wait = ""
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
	return false
}

// doneState is the state of t past its last place: passed, waiting for attestation, on an
// attesting plan where t does not merge, since only the merge's gate attests the task that merges.
func doneState(s State, t Task) TaskState {
	if s.Attests && !Merges(t) {
		return TaskPassed
	}
	return TaskDone
}

// Merges says whether t merges: a place of its line is the merge.
func Merges(t Task) bool {
	return slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging })
}

// mergeAttested is the attestation gate of the move of the task at index ti into its retro and
// merge: each task whose attestation is complete is done first (finishAttested) and, for a task whose
// work is not on main, the ancestry read the task's attestation waits for is asked
// (queueAttestationRead, doc.go "To settle the attestations": the read is asked wherever the gate of
// such a task is read, also where another task keeps it shut); then every other task must be done,
// and the task's work on main (onMain: the task stands as merged at its gate, also where the read of
// its own head lacks an input, so its merge moves the issue to verifying; LEGION's decision of
// 2026-12-17 04:13Z, INFRA-3570) or its own head current, joined with its done inputs and attested.
// No read of a task whose work is on main is asked at its gate: no read of its head can send merged
// work back (main's mergeAttested, workflow/attestation.go:867-871 at cybermonklabs/legion#9982's
// 22fa0ba1, read through onMain).
func (st *stepping) mergeAttested(ti int) bool {
	st.finishAttested()
	t := st.s.Tasks[ti]
	if !onMain(t) {
		st.queueAttestationRead(st.s, t)
	}
	for _, u := range st.s.Tasks {
		if u.ID != t.ID && !inputDone(u) {
			return false
		}
	}
	if onMain(t) {
		return true
	}
	return passedHeadCurrent(st.s, t) && inputsDone(st.s.Tasks, t) && joinedCurrent(st.s.Tasks, t) &&
		taskAttested(st.s, t.ID) && attesterCovered(st.s, t, t.ID) && containsAttestationHeads(st.s, t)
}

// WaitsAtMergeGate says whether t waits for attestation at its merge's gate: its line merges, its
// place is its last step with a place of its line after it, and its step waits for attestation.
// The runner loads the task's own pull request at a Settle so the move into its merge can take
// a merge already made.
func WaitsAtMergeGate(t Task) bool {
	return t.Wait == WaitAttestation && Merges(t) && isStepPlace(t, t.At) && !isStepPlace(t, t.At+1) &&
		t.At < int64(len(t.Line))
}

// waitAttestation holds the task at index ti in its attestation wait: the wait withdraws the starts
// still owed at the task's place and role (moot, entry superseded), as an entry does before it waits
// for an agent, then forgets the task's occupant; the wait's release owes a fresh entry. A start left
// owed would still be sent while no occupant holds its agent, so a second task could start on that
// agent.
func (st *stepping) waitAttestation(ti int) {
	if t := st.s.Tasks[ti]; t.Wait != WaitAttestation {
		st.mootOwed(func(o Owed) bool {
			s, _ := stepAt(t, t.At)
			return o.Task == t.ID && o.Place == t.At && o.Role == s.Role
		}, core.EntrySuperseded)
		st.forgetRunningAgent(t.ID)
		t.Wait = WaitAttestation
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
}

// returnAttested holds the attester until its failed inputs are ready again. If there is no failed
// input for this run and join attempt, it returns false so the step returns as any other does.
// Inputs already on main stay where they are; completion records their defects instead of sending
// them back. If every named input is on main, the completion goes on as after a pass without
// taking this return path.
// A verifying task holds new returns, not delivery of reports for rework already under way.
// An input still at work holds the wait until its own pass.
func (st *stepping) returnAttested(ti int, carried Handoff) bool {
	t := st.s.Tasks[ti]
	if !st.s.Attests || implements(t) || len(attestedInputs(st.s, t, t.At)) == 0 {
		return false
	}
	role := t.Line[t.At-1].Role
	row := rowAt(st.s.Rows, t.ID, t.At, role)
	entry, _ := entryRun(st.s.Runs, t.ID, t.At, role)
	failed := failedInputs(st.s, t, t.At, entry.Entry)
	if len(failed) == 0 {
		return false
	}
	st.waitAttestation(ti)
	for _, id := range failed {
		if input, _ := taskOf(st.s.Tasks, id); onMain(input) {
			continue
		}
		a, _ := evidenceOf(st.s.Evidence, id, t.ID, t.At)
		st.tellInputHead(id, a.SourceHead, "failed", a.ReadHead)
	}
	for _, id := range failed {
		ii, _ := taskIndex(st.s.Tasks, id)
		input := st.s.Tasks[ii]
		a, _ := evidenceOf(st.s.Evidence, id, t.ID, t.At)
		if st.tellSharedReturn(input, a.SourceHead, t, row, carried) {
			continue
		}
		place := lastImplementation(input)
		if !revocable(input) || place == 0 {
			continue
		}
		why := FailedInput{Task: t.ID, Place: t.At, Input: id, Head: input.PassedHead, ReviewHead: row.Decision.Head, ReviewBody: row.Decision.Body}
		st.returnInput(ii, place, why, carried)
	}
	return true
}

// returnInput sends the task at index ii back to place, its last implementation step: running, its
// Pass raised, entered moved back with carried, and the start its entry owes or holds carrying why.
// returnAttested returns each revocable failed input so, and the settle's last pass (returnLacking)
// each task whose own head's read lacks an input. An input that leaves its place for it leaves no
// start owed there: each is mooted, no longer wanted.
//
// It is the one function that returns an input, so it holds the rule for every path: while a task
// verifies (aTaskVerifies) nothing returns an input; the task stays where it stands, and a passed one,
// or one that waits for its attestation, records the verifying it waits for (waitVerifying), while a
// done input stays done (LEGION's rule and ruling (a)).
func (st *stepping) returnInput(ii int, place int64, why FailedInput, carried Handoff) {
	if aTaskVerifies(st.s.Tasks) {
		st.waitVerifying(ii)
		return
	}
	input := st.s.Tasks[ii]
	if place != input.At {
		st.mootOwed(func(o Owed) bool { return o.Task == input.ID && o.Place == input.At }, core.NoLongerWanted)
	}
	input.At, input.State, input.Wait, input.Pass = place, TaskRunning, "", input.Pass+1
	st.s.Tasks = putTask(st.s.Tasks, ii, input)
	owed := len(st.effects)
	st.enter(input, true, carried, "", Notice{})
	for i := len(st.effects) - 1; i >= owed; i-- {
		if (st.effects[i].Kind == EffectOweTask || st.effects[i].Kind == EffectAwaitAgent) && st.effects[i].Owe.Task == input.ID {
			st.effects[i].Owe.Failed = why
			if st.effects[i].Kind == EffectAwaitAgent {
				st.setAgentWaitFailure(st.effects[i].ID, why)
			}
			break
		}
	}
}

// tellInputHead tells the worker of each task that implements and needs input, directly or through
// other tasks, that input's attestation verdict at head, once for each verdict and head: the
// worker of the task's latest given run at or before its step, its implementation step where the
// task passed or waits for attestation.
func (st *stepping) tellInputHead(input, source, verdict, head string) {
	for _, id := range tasksWaitingOn(st.s.Tasks, input) {
		t, _ := taskOf(st.s.Tasks, id)
		if !implements(t) || t.At == 0 || !(t.State == TaskRunning || t.State == TaskPassed) {
			continue
		}
		place := t.At
		if t.State == TaskPassed || t.Wait == WaitAttestation {
			place = lastImplementation(t)
		}
		recipient, ok := inputHeadRecipient(st.s.Runs, t, place)
		if !ok {
			continue
		}
		told := Told{Kind: ToldInputHead, Key: fmt.Sprintf("%s:%d:%s:%s:%s:%s:%s", st.s.Issue, st.s.Generation, id, input, source, verdict, head)}
		if slices.Contains(st.s.Told, told) {
			continue
		}
		st.s.Told = putTold(st.s.Told, told)
		st.emit(Effect{Kind: EffectTell, Tell: Tell{Claim: recipient.Claim, Role: recipient.Role, Task: id,
			Why: inputHeadWords(input, st.s.Issue, verdict, head, source, id)}})
	}
}

// inputHeadRecipient is the latest run of t's step place at or before place whose latest run was
// given its task.
func inputHeadRecipient(runs []Run, t Task, place int64) (Run, bool) {
	var found Run
	ok := false
	for p := int64(1); p <= place; p++ {
		if !isStepPlace(t, p) {
			continue
		}
		if run, ran := latestRunAt(runs, t.ID, p); ran && run.Given {
			found, ok = run, true
		}
	}
	return found, ok
}

func latestRunAt(runs []Run, task string, place int64) (Run, bool) {
	var found Run
	ran := false
	for _, run := range runs {
		if run.Task == task && run.Place == place && (!ran || run.Entry > found.Entry) {
			found, ran = run, true
		}
	}
	return found, ran
}

// tasksWaitingOn is each task that needs task, directly or through other tasks, and is not done,
// in the plan's order.
func tasksWaitingOn(tasks []Task, task string) []string {
	needing := []string{task}
	for grew := true; grew; {
		grew = false
		for _, t := range tasks {
			if !slices.Contains(needing, t.ID) && slices.ContainsFunc(t.Needs, func(need string) bool { return slices.Contains(needing, need) }) {
				needing, grew = append(needing, t.ID), true
			}
		}
	}
	var waiting []string
	for _, t := range tasks {
		if t.ID != task && slices.Contains(needing, t.ID) && !isDone(t) {
			waiting = append(waiting, t.ID)
		}
	}
	return waiting
}

// settleAttestations settles an attesting plan once a report, or a fact of the engine (the settle,
// EventSettle), wrote the issue's record. It repeats its whole pass (settlePass), and reaches a
// fixpoint in at most one pass more than the plan has tasks; it returns early when a pass emits no
// effect, makes no task done and sets no task waiting for a verifying (verifyingWaits), every other
// write of a pass coming with an effect. So no settle ends where one more settle with nothing between
// would move a task: a task the pass's own moves made finishable, rejoinable or releasable is settled
// in the same settle, since on a quiet issue no next fact would settle it. One pass more than the
// tasks suffices: a pass that moves a task on lowers the count of tasks that run and wait for their
// attestation, which no pass raises. The pass after a pass that moves no task changes nothing.
// Reaching the bound right after a pass that changed something leaves a fixpoint too.
func (st *stepping) settleAttestations() {
	for range len(st.s.Tasks) + 1 {
		effects, done, verifying := len(st.effects), doneTasks(st.s.Tasks), verifyingWaits(st.s.Tasks)
		st.settlePass()
		if len(st.effects) == effects && doneTasks(st.s.Tasks) == done && verifyingWaits(st.s.Tasks) == verifying {
			return
		}
	}
}

// settlePass is one whole pass of the settle: tasks whose attestation is complete are done
// (finishAttested); a task that only attests and whose join is no longer current, or that waits for
// attestation at a step whose work stands and failed or requested changes, reads its inputs again
// (rejoinAttester), whether or not its own work is on main, as main's settle does (6ad3bb3e
// workflow/attestation.go:672-677 and :719; LEGION 2026-12-18 20:16Z, which LEGION extended to the
// wait on 2026-12-19 02:28:59Z): the rejoin sends none of its merged work back, since it implements
// nothing; and a task that waits for attestation at a step whose work stands passes it, at reviewing
// on a person's approval only where its reviewer's row holds a report, a Commit or a Record, as the
// round reads a person's approval (pullRound): the rejoin keeps of the row's report only what this
// settle's rejoin reads (rejoinedRow), so the report of the round before it passes nothing. The wait of
// a task whose work is on main is not held for its review (LEGION 2026-12-17 22:52Z, INFRA-3570). A
// task that has not started (At 0, its first step not yet entered), passed or running, is not
// rejoined: its first start reads its inputs, and a rejoin in its place would count a pass and move a
// start back that never ran. A task that only attests and waits for
// attestation before its first join (no joined head, and no run of its own at its first attesting
// place), where a request for changes sent an input back before its step ever ran, has no work that
// stands on a join: once its join is ready it reads its inputs again, and since its step never
// started, the start its first join kept stands for the new join (Carried). While a task verifies,
// rejoinAttester holds such a task for the verifying instead, as it holds every rejoin (aTaskVerifies, waitVerifying).
//
// Obligations (C5): it opens, closes and withdraws only what the moves it makes do. A task sent back
// (rejoinAttester) has each task still owed for it withdrawn as entry superseded. A task moved on
// (moveOn) opens what the entry of its next place opens (the step obligation of the task it owes
// there, or the start obligation of a busy agent's held start) and withdraws what that entry
// supersedes. Making a task done opens, closes and withdraws none.
func (st *stepping) settlePass() {
	if !st.s.Attests || st.s.Lingers {
		return
	}
	st.finishAttested()
	settled := st.s
	for _, t := range settled.Tasks {
		ti, _ := taskIndex(st.s.Tasks, t.ID)
		_, ready := joinInputs(settled.Tasks, t)
		if !implements(t) && ready && t.At != 0 &&
			(t.State == TaskPassed || t.State == TaskRunning && t.Wait == "" && !t.JoinBlocked) &&
			!joinedCurrent(settled.Tasks, t) {
			st.rejoinAttester(ti, false)
			continue
		}
		step, ok := stepAt(t, t.At)
		if t.State != TaskRunning || t.Wait != WaitAttestation || !ready || !ok {
			continue
		}
		// A step's work stands once its row completed, or on a reviewer's own approval (doc.go): a row
		// of any role not completed, or no row at all (the zero row rowAt answers), stands not yet.
		row := rowAt(st.s.Rows, t.ID, t.At, step.Role)
		if row.Completed == 0 && (row.Decision.State != DecisionApproved || row.Decision.Person) {
			if _, ran := latestRunAt(settled.Runs, t.ID, firstAttesting(t)); !implements(t) && t.JoinedHead == "" && !ran {
				st.rejoinAttester(ti, true)
			}
			continue
		}
		// A failure that names only work on main holds no task (mergedFailure, R7): the step went on as
		// after a pass, so it is neither a rejection nor a review the wait is held for.
		merged := mergedFailure(st.s, t, row)
		rejected := (row.Verdict == VerdictFail || row.Decision.State == DecisionChangesRequested) && !merged
		// A reviewer's row that holds only the completion a rejoin kept (unreported) holds no report on
		// this join: the task is joined again, whatever a person decided, unless its reviewer's own
		// approval decides it, and a person's approval the row holds stays held for the new join's
		// report (rejoinedRow).
		if !implements(t) && (!joinedCurrent(settled.Tasks, t) ||
			mayRejoinAttester(st.s, t) && (rejected || unreported(row))) {
			st.rejoinAttester(ti, false)
			continue
		}
		// A current failure of merged work can waive review approval. A late failure
		// must not start the next step. A person's approval still needs a report.
		if step.Phase == Reviewing && !onMain(t) && !(merged && failedThisReview(st.s, t, row)) &&
			!(row.Decision.State == DecisionApproved && carriedTo(t, row.Decision.Head) &&
				(!row.Decision.Person || row.Commit != "" || row.Record != "")) {
			continue
		}
		word, writer := handoffOf(step.Phase)
		if writer != row.Role {
			word = ""
		}
		entry, _ := entryRun(st.s.Runs, t.ID, t.At, step.Role)
		ended, worked := endingOf(st.s, t, step.Phase, row, entry)
		if merged {
			// The fail stands (R7): the run the gate held ends failed, returning nowhere.
			worked.Result = ResultFailed
		}
		st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
			Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}, ended, worked)
	}
}

// failedThisReview distinguishes current failure evidence from a late report that did not attest.
func failedThisReview(s State, t Task, row Row) bool {
	// A late input review is only possible on a task that does not implement.
	return implements(t) || row.Record != "" && slices.ContainsFunc(s.Evidence, func(a Attestation) bool {
		return a.Attester == t.ID && a.Position == t.At && a.Entry == row.MainFailureEntry &&
			a.Attempt == row.MainFailureAttempt && a.Verdict == VerdictFail && a.Report == row.Record
	})
}

// approvedOnReport says whether row holds an approval that stands on a report: the reviewer's own,
// or a person's on a row that holds a report, a Commit or a Record, as the settle reads a person's
// approval (settleAttestations) and the round does (pullRound).
func approvedOnReport(row Row) bool {
	return row.Decision.State == DecisionApproved && (!row.Decision.Person || row.Commit != "" || row.Record != "")
}

// finishAttested makes done, until a round makes none, each passed task whose needs are done, whose
// join is current, whose every attester covered it and whose own head is current and, where it
// implements or merges, holds its inputs' attestation heads; before each round it tells the tasks
// that need each passed implementation its attested heads, and asks the ancestry read each passed
// task waits for.
func (st *stepping) finishAttested() {
	for {
		round := st.s
		for _, t := range round.Tasks {
			if !implements(t) || !stepsPassed(t) {
				continue
			}
			for _, a := range round.Evidence {
				if a.Task == t.ID && currentAttestationPass(round.Tasks, a, t.PassedHead) {
					st.tellInputHead(t.ID, t.PassedHead, "passed", a.ReadHead)
				}
			}
		}
		for i, t := range round.Tasks {
			if t.State != TaskPassed {
				continue
			}
			st.queueAttestationRead(round, t)
			if !inputsDone(round.Tasks, t) || !joinedCurrent(round.Tasks, t) || !taskAttested(round, t.ID) ||
				!attesterCovered(round, t, t.ID) || !containsAttestationHeads(round, t) || !passedHeadCurrent(round, t) {
				continue
			}
			done := st.s.Tasks[i]
			done.State, done.Wait = TaskDone, ""
			st.s.Tasks = putTask(st.s.Tasks, i, done)
		}
		if doneTasks(st.s.Tasks) == doneTasks(round.Tasks) {
			return
		}
	}
}

func doneTasks(tasks []Task) int {
	n := 0
	for _, t := range tasks {
		if t.State == TaskDone {
			n++
		}
	}
	return n
}

// verifyingWaits counts the tasks that wait for a verifying (WaitVerifying), which the settle's
// loop reads beside doneTasks: a pass whose one write sets such a wait is not a pass that changes
// nothing.
func verifyingWaits(tasks []Task) int {
	n := 0
	for _, t := range tasks {
		if t.Wait == WaitVerifying {
			n++
		}
	}
	return n
}

// queueAttestationRead asks the ancestry read of t's head, as s holds t, where its needs are done
// and no read of its own current head stands for the inputs it needs now (readStands), unless this
// step asked it already. A head is read once for those inputs: a read that stands answers for them,
// whether it found every one or lacks one (readLacksInput). The read names the entry of t's run at
// its place; where the current generation holds none, no read is asked (unreadable). Main's
// queueAttestationRead, workflow/attestation.go:1003-1027 at cybermonklabs/legion#9982's 22fa0ba1.
func (st *stepping) queueAttestationRead(s State, t Task) {
	if !inputsDone(s.Tasks, t) || readStands(s, t) {
		return
	}
	run, ok := latestRunAt(s.Runs, t.ID, t.At)
	if !ok {
		return
	}
	read := ReadInputs{Task: t.ID, Attempt: t.JoinAttempt, Position: t.At, Entry: run.Entry}
	if slices.ContainsFunc(st.effects, func(e Effect) bool { return e.Kind == EffectReadInputs && e.Inputs == read }) {
		return
	}
	st.emit(Effect{Kind: EffectReadInputs, Inputs: read})
}

// rejoinAttester sends the task at index ti, which attests and implements nothing, back to its
// first attesting step to read its inputs' corrected work: a pass is counted, the task's owed
// tasks are withdrawn, and the step's start waits for the join of its needs at the next attempt.
// The rejoin enters that step, so it clears the step's round as an entry does (clearRejoinedRound:
// as enteredRow does, and at the reviewer's step every linked pull request's decision), but its
// row keeps of the report it held the completion's time and verdict, which this settle's rejoin
// reads (rejoinedRow). So a decision recorded before the rejoin neither passes nor rejects the new
// join, and a person's approval waits for a report given on it. A carried join (Join.Carried) keeps
// the start the task's row holds and names no From or Reason: the caller passes it for a step that
// never started, whose first join's start stands for the join that replaces it. While a task
// verifies (aTaskVerifies) it rejoins nothing, carried or not: the task stays where it stands, and a
// passed task or one that waits for its attestation records that the verifying holds it
// (waitVerifying).
func (st *stepping) rejoinAttester(ti int, carried bool) {
	t := st.s.Tasks[ti]
	place := firstAttesting(t)
	step, ok := stepAt(t, place)
	if implements(t) || !ok {
		return
	}
	if aTaskVerifies(st.s.Tasks) {
		st.waitVerifying(ti)
		return
	}
	from := standing(t)
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID }, core.EntrySuperseded)
	t.At, t.State, t.Wait, t.Pass, t.JoinAttempt = place, TaskRunning, WaitJoin, t.Pass+1, t.JoinAttempt+1
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.clearRejoinedRound(t, place, step)
	join := Join{Task: t.ID, Attempt: t.JoinAttempt, Role: step.Role, Place: place, Phase: step.Phase, Carried: carried}
	if !carried {
		join.From, join.Reason = from, rejoinReason
	}
	st.emit(Effect{Kind: EffectJoin, Join: join})
}

// waitVerifying sets the task at index ti, where it passed or runs waiting for its attestation,
// waiting for the verifying that holds its rejoin or its return (WaitVerifying), so its next move,
// the end of that verifying, is read from the task. Any other task keeps its wait: an idle running
// task runs its step, and its next move is that step's. The settle that finds no task verifying
// ends the wait (releaseVerifying).
func (st *stepping) waitVerifying(ti int) {
	t := st.s.Tasks[ti]
	if !(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation) || t.Wait == WaitVerifying {
		return
	}
	t.Wait = WaitVerifying
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

// releaseVerifying gives each task that waits for a verifying back the wait the guard held it in,
// where no task verifies any more: a passed task waits for nothing, and any other task for its
// attestation again, since only a passed task, or a running one that waited for its attestation,
// is held (waitVerifying). A task held for its claim since keeps that wait through its hold, and its
// hold's release makes it running at it (record's ReleaseTask). So the settle that reads it does what
// the verifying held back: it rejoins or returns the task where it still would.
func (st *stepping) releaseVerifying() {
	if aTaskVerifies(st.s.Tasks) {
		return
	}
	for ti, t := range st.s.Tasks {
		if t.Wait != WaitVerifying {
			continue
		}
		t.Wait = WaitAttestation
		if t.State == TaskPassed {
			t.Wait = ""
		}
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
}

func firstAttesting(t Task) int64 {
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if t.Line[p-1].Attests {
			return p
		}
	}
	return 1
}

func inputsDone(tasks []Task, t Task) bool {
	for _, id := range t.Needs {
		if need, ok := taskOf(tasks, id); !ok || !inputDone(need) {
			return false
		}
	}
	return true
}

// joinedCurrent says whether t's join holds each head its join takes now.
func joinedCurrent(tasks []Task, t Task) bool {
	inputs, ready := joinInputs(tasks, t)
	if !ready {
		return false
	}
	for _, in := range inputs {
		if headOf(t.JoinedInputs, in.Key) != in.Head && t.JoinedHead != in.Head {
			return false
		}
	}
	return true
}

// ownHeadCovered says whether an ancestry read of t's joined head, the head of its last own pass,
// stands. Only that read says which inputs the head holds: a pass carries its join's inputs to its
// new head unread (passAttested), and a pull request merged at that head proves where the branch
// stood, not what it holds (cybermonklabs/legion#9982).
func ownHeadCovered(t Task) bool {
	return t.JoinedHead != "" && headOf(t.JoinedInputs, "head:"+t.ID) == t.JoinedHead
}

// attesterCovered says whether every input every attesting step of t reads is covered at its input's
// passed head, read at a head of t's: passed there, or, for an input other than task whose work is
// already on main (onMain), failed there, since such a fail holds no task but the one it fails (R7).
// task is the task the cover is read for: t at its own gate and finish, the attested task at its
// finish (taskAttested), so a fail never lets on the task it fails.
func attesterCovered(s State, t Task, task string) bool {
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if !isStepPlace(t, p) {
			continue
		}
		for _, id := range attestedInputs(s, t, p) {
			input, _ := taskOf(s.Tasks, id)
			a, ok := evidenceOf(s.Evidence, id, t.ID, p)
			covers := a.Verdict == VerdictPass || a.Verdict == VerdictFail && id != task && onMain(input)
			if !ok || input.PassedHead == "" || id != t.ID && !stepsPassed(input) ||
				a.SourceHead != input.PassedHead || !covers || a.ReadHead == "" {
				return false
			}
		}
	}
	return true
}

// taskAttested says whether every attester that reads task, and every attester of each input such
// an attester co-reads with it, covered its inputs for task (attesterCovered): a co-read input stays
// returnable until each of those attesters passed it, or failed it where its work is on main.
func taskAttested(s State, task string) bool {
	required := []string{task}
	for grew := true; grew; {
		grew = false
		for _, attester := range s.Tasks {
			if !slices.ContainsFunc(attester.Line, func(step LineStep) bool { return step.Attests }) {
				continue
			}
			inputs := []string{attester.ID}
			if !implements(attester) {
				inputs = implementationInputs(s.Tasks, attester)
			}
			if !slices.ContainsFunc(inputs, func(id string) bool { return slices.Contains(required, id) }) {
				continue
			}
			if !attesterCovered(s, attester, task) {
				return false
			}
			for _, id := range inputs {
				if !slices.Contains(required, id) {
					required, grew = append(required, id), true
				}
			}
		}
	}
	return true
}

// containsAttestationHeads holds an implementing or merging task's join to each current attestation
// head required by heldAttestationHeads. Other tasks are not held to those heads. The first task that
// implements or merges on each path to the merge checks them instead, so sibling testers can finish
// without each having to contain the other's head.
func containsAttestationHeads(s State, t Task) bool {
	return !implements(t) && !Merges(t) || heldAttestationHeads(s, t)
}

// heldAttestationHeads says whether t's join holds the head at which each of its inputs was
// attested by an attester that does not read t (record.StoredPlan.NeededAttestationHeads).
func heldAttestationHeads(s State, t Task) bool {
	inputs := implementationInputs(s.Tasks, t)
	for _, a := range s.Evidence {
		if !slices.Contains(inputs, a.Task) || reads(s.Tasks, a.Attester, t.ID) {
			continue
		}
		if input, ok := taskOf(s.Tasks, a.Task); !ok || !currentAttestationPass(s.Tasks, a, input.PassedHead) {
			continue
		}
		key := fmt.Sprintf("attestation:%s:%s:%d", a.Task, a.Attester, a.Position)
		if t.JoinedHead != a.ReadHead && headOf(t.JoinedInputs, key) != a.ReadHead {
			return false
		}
	}
	return true
}

// neededAttestationHeads lists the heads at which t's implementation inputs passed attestation
// by a step that still attests that input in the current plan and whose task does not read t.
// Each head is under its attestation:<input>:<attester>:<position> key, in key order. The fence
// applies only when t implements or merges, but the read compares these inputs for every task,
// matching the inputs the loader recovers from record.StoredPlan.ReadInputs.
func neededAttestationHeads(s State, t Task) []Input {
	inputs := implementationInputs(s.Tasks, t)
	var heads []Input
	for _, a := range s.Evidence {
		if !slices.Contains(inputs, a.Task) || reads(s.Tasks, a.Attester, t.ID) {
			continue
		}
		if input, ok := taskOf(s.Tasks, a.Task); !ok || !currentAttestationPass(s.Tasks, a, input.PassedHead) {
			continue
		}
		heads = putInput(heads, Input{Key: fmt.Sprintf("attestation:%s:%s:%d", a.Task, a.Attester, a.Position), Head: a.ReadHead})
	}
	return heads
}

// readInputs is what an ancestry read of t's own head compares with it: the inputs its join takes now
// and the heads at which its inputs were attested (neededAttestationHeads), in key order; not ready
// while an input is running (main's record.StoredPlan.ReadInputs, record/attestations.go:166-176 at
// 22fa0ba1).
func readInputs(s State, t Task) ([]Input, bool) {
	inputs, ready := joinInputs(s.Tasks, t)
	if !ready {
		return nil, false
	}
	for _, in := range neededAttestationHeads(s, t) {
		inputs = putInput(inputs, in)
	}
	return inputs, true
}

// readStands says whether a read of t's own current head stands for the inputs t needs now: the read
// covered the joined head (ownHeadCovered), and the inputs it compared (ReadCompared, main's
// read:<task>) are the inputs t needs now (readInputs), which are ready. A read answers only for the
// inputs it compared: where they change, an input passed again or an attestation added, the read no
// longer stands, and the head is read again (queueAttestationRead); no task is finished
// (passedHeadCurrent) or returned (readLacksInput) on the old answer (main's
// record.StoredPlan.ReadStands, record/attestations.go:178-188, and workflow/attestation.go:220-229,
// :246-253 and :1009-1012 at cybermonklabs/legion#9982's 22fa0ba1).
func readStands(s State, t Task) bool {
	inputs, ready := readInputs(s, t)
	return ready && ownHeadCovered(t) && t.ReadComparedKnown && slices.Equal(t.ReadCompared, inputs)
}

// passedHeadCurrent says whether t's final head, the head of its last own pass, is current: a read
// of it stands for the inputs t needs now (readStands), and its pull request, where it has one,
// stands at that head or at a later head to which only merges of main lead from it
// (carriedTo).
func passedHeadCurrent(s State, t Task) bool {
	return t.JoinedHead != "" && (t.PullState == "" || carriedTo(t, t.JoinedHead)) && readStands(s, t)
}

// lackingInputs is each input t's read compares (readInputs) that its head does not contain, neither
// its joined head nor held under its key, in key order: what the start of a returned task names for
// its implementer to merge (main's lackingInputs, workflow/attestation.go:830-840 at 22fa0ba1).
func lackingInputs(s State, t Task) []Input {
	inputs, _ := readInputs(s, t)
	var lacking []Input
	for _, in := range inputs {
		if headOf(t.JoinedInputs, in.Key) != in.Head && t.JoinedHead != in.Head {
			lacking = append(lacking, in)
		}
	}
	return lacking
}

// readLacksInput says whether t implements, its needs are done, a read of its own current head stands
// for the inputs it needs now (readStands), and that read lacks one of them: one its join takes now
// (joinedCurrent), or the head at which an input was attested by an attester that does not read t
// (containsAttestationHeads). The head cannot change, so no read of it says otherwise: the settle
// returns t to its last implementation step (returnLacking), unless it stands as on main (LEGION's
// decision of 2026-12-16 22:36Z, INFRA-3570; main's workflow/attestation.go:216-229 at 22fa0ba1).
func readLacksInput(s State, t Task) bool {
	return implements(t) && inputsDone(s.Tasks, t) && readStands(s, t) &&
		(!joinedCurrent(s.Tasks, t) || !containsAttestationHeads(s, t))
}

// unreadable says whether the read of t's head is due but can never be asked: its needs are done and
// its join is ready (readInputs), no read of its own current head stands for the inputs it needs now
// (readStands), and no run of t at its place stands (latestRunAt). Runs holds the runs of the issue's
// current generation alone, so a task a re-admission carried into a new generation, its place and
// joined head with it, has none, and the read of its head names that run's entry
// (queueAttestationRead). While an input t reads through an attester still runs, its join is not
// ready and t waits. The settle's last pass returns such a task that implements, passed or waiting for
// attestation at the merge's gate, to its last implementation step through the ordinary start
// (LEGION's decisions of 2026-12-17 06:33Z and 08:05Z), and rejoins such a task that implements
// nothing, passed or waiting at the gate (rejoinAttester, 08:05Z; main's workflow/attestation.go:800-804
// at 22fa0ba1), unless it stands as on main (returnLacking). Main's unreadable, :1037-1054. INFRA-3570.
func unreadable(s State, t Task) bool {
	_, ready := readInputs(s, t)
	_, ran := latestRunAt(s.Runs, t.ID, t.At)
	return inputsDone(s.Tasks, t) && ready && !readStands(s, t) && !ran
}

// reads says whether task from reads the head of task to: from is to, or needs it directly or
// through other tasks.
func reads(tasks []Task, from, to string) bool {
	var seen []string
	var visit func(string) bool
	visit = func(id string) bool {
		if id == to {
			return true
		}
		if slices.Contains(seen, id) {
			return false
		}
		seen = append(seen, id)
		t, ok := taskOf(tasks, id)
		return ok && slices.ContainsFunc(t.Needs, visit)
	}
	return visit(from)
}
