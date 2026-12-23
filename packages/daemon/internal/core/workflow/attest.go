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

func carriedTo(t Task, head string) bool {
	return head == t.PullHead || head != "" && t.Forward == Forward{From: head, To: t.PullHead, Carries: true}
}

func movedFrom(t Task, head string) bool {
	return t.PullState == PullRequestOpen && head != "" && head != t.PullHead && t.Forward == Forward{From: head, To: t.PullHead}
}

func forwardDue(t Task, head string) bool {
	return t.PullState == PullRequestOpen && head != "" && head != t.PullHead && (t.Forward.From != head || t.Forward.To != t.PullHead)
}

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

func stepsPassed(t Task) bool {
	return t.State == TaskPassed || t.State == TaskVerifying || t.State == TaskDone
}

func isDone(t Task) bool {
	return t.State == TaskVerifying || t.State == TaskDone
}

func aTaskVerifies(tasks []Task) bool {
	return slices.ContainsFunc(tasks, func(t Task) bool { return t.State == TaskVerifying })
}

func onMainByOwnPullRequest(t Task) bool {
	return t.PullState == PullRequestMerged && !t.PullMergedIntoIssueBase
}

func onMain(t Task) bool {
	return onMainByOwnPullRequest(t) || t.PassedHeadOnMain
}

func revocable(t Task) bool {
	return stepsPassed(t) && !onMain(t)
}

func standsOnMain(t Task) bool {
	return stepsPassed(t) && onMain(t)
}

func inputDone(need Task) bool {
	return isDone(need) || standsOnMain(need)
}

func onMainFailure(s State, failed []string) bool {
	return len(failed) > 0 && !slices.ContainsFunc(failed, func(id string) bool {
		input, _ := taskOf(s.Tasks, id)
		return !onMain(input)
	})
}

func returnsTask(t Task, row Row, r Report) bool {
	at := standing(t)
	return (at == Testing || at == StepPhase) && r.Verdict == VerdictFail ||
		at == Reviewing && row.Decision.State == DecisionChangesRequested
}

func ownOnMainFailure(t Task, row Row, r Report) bool {
	return onMain(t) && returnsTask(t, row, r)
}

func implementsOnSettledPullRequest(s State, t Task, r Report) bool {
	pr := s.PullRequest
	return standing(t) == Implementing &&
		(pr.State == PullRequestClosed || pr.State == PullRequestMerged && pr.Head != r.Commit)
}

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

func lastImplementation(t Task) int64 {
	for p := int64(len(t.Line)); p >= 1; p-- {
		if t.Line[p-1].Implements {
			return p
		}
	}
	return 0
}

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

func failedInputs(s State, t Task, place, entry int64) []string {
	var failed []string
	for _, id := range attestedInputs(s, t, place) {
		if a, ok := evidenceOf(s.Evidence, id, t.ID, place); ok && a.Verdict == VerdictFail && a.Entry == entry && a.Attempt == t.JoinAttempt {
			failed = append(failed, id)
		}
	}
	return failed
}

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

func holdReaches(role string) bool {
	switch role {
	case Planner, Tester, Reviewer, Merger:
		return true
	case "", Architect, Implementer:
		return false
	}
	return true
}

func oneAgent(s State, t Task, a, b string) bool {
	worker := taskWorker(s, t, a)
	return worker != "" && worker == taskWorker(s, t, b)
}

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

func attestationOf(s State, t Task, row Row, entry Run, r Report, current, late bool) ([]Attestation, string, string) {
	if current && ownOnMainFailure(t, row, r) {
		return nil, "FAILED_INPUTS_ON_MAIN", ownOnMainWords(t.ID)
	}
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
	case !late && onMainFailure(s, failed):
		return nil, "FAILED_INPUTS_ON_MAIN", onMainWords(t.ID, failed)
	case len(inputs) == 0 && !t.Line[t.At-1].Implements, late:
		return nil, "", ""
	case t.Wait != "":
		return nil, "ATTESTATION_WAITING", attestationWaitingWords
	}
	expected, ready := completionInputs(s, t, t.At, fails)
	if !ready {
		return nil, "ATTESTATION_INPUT_RUNNING", inputRunningWords
	}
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

func entryStale(runs []Run, run Run, r Report) bool {
	e := r.Entry
	_, _, other := otherStepOfEntry(runs, r, e, run)
	return e != 0 && run.Entry != 0 && e != run.Entry && !(e < run.Entry && !other)
}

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

func lateReviewReport(s State, t Task, row Row, entry Run, r Report) bool {
	return s.Attests && !implements(t) && entry.Role == Reviewer && entry.Task == t.ID && entry.Place == t.At && entry.Given &&
		isStepPlace(t, t.At) && t.Wait == WaitAttestation && row.Task == t.ID && row.Place == t.At && row.Completed == 0 &&
		row.Decision.State == DecisionChangesRequested && row.Decision.Head == r.Commit && r.Commit != ""
}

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

func namedHead(rows []Row, t Task, step LineStep, row Row) string {
	if step.Phase == Accepting {
		return acceptedHead(rows, t)
	}
	return stepHead(t, step, row)
}

func passHead(rows []Row, t Task, step LineStep, row Row) string {
	head := namedHead(rows, t, step, row)
	if head == "" && step.Phase == Accepting && !implements(t) {
		head = t.JoinedHead
	}
	return head
}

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
		taskAttested(st.s, t.ID) && attesterCovered(st.s, t) && containsAttestationHeads(st.s, t)
}

// WaitsAtMergeGate says whether t waits for attestation at its merge's gate: its line merges, its
// place is its last step with a place of its line after it, and its step's Wait is attestation (the
// copy's GateRead and wait). The runner loads such a task's own pull request at a Settle, so the move
// into its merge takes a merge already made (LEGION's decision of 2026-12-17 05:01Z, INFRA-3570).
func WaitsAtMergeGate(t Task) bool {
	return t.Wait == WaitAttestation && Merges(t) && isStepPlace(t, t.At) && !isStepPlace(t, t.At+1) &&
		t.At < int64(len(t.Line))
}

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

func (st *stepping) settleAttestations() {
	for range len(st.s.Tasks) + 1 {
		effects, done, verifying := len(st.effects), doneTasks(st.s.Tasks), verifyingWaits(st.s.Tasks)
		st.settlePass()
		if len(st.effects) == effects && doneTasks(st.s.Tasks) == done && verifyingWaits(st.s.Tasks) == verifying {
			return
		}
	}
}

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
		row := rowAt(st.s.Rows, t.ID, t.At, step.Role)
		if row.Completed == 0 && (row.Decision.State != DecisionApproved || row.Decision.Person) {
			if _, ran := latestRunAt(settled.Runs, t.ID, firstAttesting(t)); !implements(t) && t.JoinedHead == "" && !ran {
				st.rejoinAttester(ti, true)
			}
			continue
		}
		rejected := row.Verdict == VerdictFail || row.Decision.State == DecisionChangesRequested
		if !implements(t) && (rejected || unreported(row) || !joinedCurrent(settled.Tasks, t)) {
			st.rejoinAttester(ti, false)
			continue
		}
		if step.Phase == Reviewing && !onMain(t) &&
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
		st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
			Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}, ended, worked)
	}
}

func approvedOnReport(row Row) bool {
	return row.Decision.State == DecisionApproved && (!row.Decision.Person || row.Commit != "" || row.Record != "")
}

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
				!attesterCovered(round, t) || !containsAttestationHeads(round, t) || !passedHeadCurrent(round, t) {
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

func verifyingWaits(tasks []Task) int {
	n := 0
	for _, t := range tasks {
		if t.Wait == WaitVerifying {
			n++
		}
	}
	return n
}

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

func (st *stepping) waitVerifying(ti int) {
	t := st.s.Tasks[ti]
	if !(t.State == TaskPassed || t.State == TaskRunning && t.Wait == WaitAttestation) || t.Wait == WaitVerifying {
		return
	}
	t.Wait = WaitVerifying
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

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

func ownHeadCovered(t Task) bool {
	return t.JoinedHead != "" && headOf(t.JoinedInputs, "head:"+t.ID) == t.JoinedHead
}

func attesterCovered(s State, t Task) bool {
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if !isStepPlace(t, p) {
			continue
		}
		for _, id := range attestedInputs(s, t, p) {
			input, _ := taskOf(s.Tasks, id)
			a, ok := evidenceOf(s.Evidence, id, t.ID, p)
			if !ok || input.PassedHead == "" || id != t.ID && !stepsPassed(input) ||
				a.SourceHead != input.PassedHead || a.Verdict != VerdictPass || a.ReadHead == "" {
				return false
			}
		}
	}
	return true
}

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
			if !attesterCovered(s, attester) {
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

func containsAttestationHeads(s State, t Task) bool {
	return !implements(t) && !Merges(t) || heldAttestationHeads(s, t)
}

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

func readStands(s State, t Task) bool {
	inputs, ready := readInputs(s, t)
	return ready && ownHeadCovered(t) && t.ReadComparedKnown && slices.Equal(t.ReadCompared, inputs)
}

func passedHeadCurrent(s State, t Task) bool {
	return t.JoinedHead != "" && (t.PullState == "" || carriedTo(t, t.JoinedHead)) && readStands(s, t)
}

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

func readLacksInput(s State, t Task) bool {
	return implements(t) && inputsDone(s.Tasks, t) && readStands(s, t) &&
		(!joinedCurrent(s.Tasks, t) || !containsAttestationHeads(s, t))
}

func unreadable(s State, t Task) bool {
	_, ready := readInputs(s, t)
	_, ran := latestRunAt(s.Runs, t.ID, t.At)
	return inputsDone(s.Tasks, t) && ready && !readStands(s, t) && !ran
}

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
