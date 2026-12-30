package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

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

type Input struct {
	Key  string
	Head string
}

type AttestationRead struct {
	Task     string
	Position int64
	Entry    int64
	Attempt  int64
	Head     string
	Inputs   []Input
}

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

type Told struct {
	Kind string
	Key  string
}

const VerdictRead = "read"

const (
	WaitJoin        = "join"
	WaitAgent       = "agent"
	WaitAttestation = "attestation"
	WaitVerifying   = "verifying"
)

const (
	EffectTell        EffectKind = "tell"
	EffectLateReview  EffectKind = "late_review"
	EffectReadInputs  EffectKind = "read_attestations"
	EffectJoin        EffectKind = "join"
	EffectReadForward EffectKind = "read_forward"
)

const (
	ToldInputHead       = "attestation-input-told"
	ToldFailureOnMain   = "attestation-failure-on-main"
	ToldLinkedUndecided = "linked-rejection-undecided"
)

type Tell struct {
	Claim string
	Role  string
	Task  string
	Why   string
}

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

type ReadInputs struct {
	Task     string
	Attempt  int64
	Position int64
	Entry    int64
}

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

type Forward struct {
	From    string
	To      string
	Carries bool
}

// ForwardAsk is the read of Dispatch's forward-merge answer, from From to To, that a pull request holds
// on its base. Carry says that a round or an attestation waits for it, Approval that it was asked for
// the review app's approval of From, and Answered that Dispatch answered it, deciding or not.
type ForwardAsk struct {
	From     string
	To       string
	Carry    bool
	Approval bool
	Answered bool
}

// ReadForward asks whether To adds only merges of the base to From on the task's pull request.
// Approval asks it for the review app's approval of From, whose round waits for the answer.
type ReadForward struct {
	Task     string
	From     string
	To       string
	Approval bool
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
	st.askForward(ReadForward{Task: t.ID, From: head, To: t.PullHead})
}

// readApprovalForward asks whether pr's head adds only merges of its base to reviewed, the commit the
// review app approved, with the read marked as the approval's (approvalAsks).
func (st *stepping) readApprovalForward(t Task, reviewed string, pr PullRequest) {
	st.askForward(ReadForward{Task: t.ID, From: reviewed, To: pr.Head, Approval: true})
}

// askForward emits one read of a pair in a step. The approval's read also serves an attestation that
// waits on the pair, so where both ask it, the one read is the approval's.
func (st *stepping) askForward(read ReadForward) {
	at := slices.IndexFunc(st.effects, func(e Effect) bool {
		return e.Kind == EffectReadForward && e.Forward.Task == read.Task && e.Forward.From == read.From && e.Forward.To == read.To
	})
	if at >= 0 {
		st.effects[at].Forward.Approval = st.effects[at].Forward.Approval || read.Approval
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
	return t.PullState == PullRequestMerged
}

func onMain(t Task) bool {
	return onMainByOwnPullRequest(t) || t.PassedHeadOnMain
}

func onMainHead(t Task) string {
	switch {
	case onMainByOwnPullRequest(t):
		return t.PullHead
	case t.PassedHeadOnMain:
		return t.PassedHead
	}
	return ""
}

func defectHead(reported string, failed Task) string {
	if reported != "" {
		return reported
	}
	return onMainHead(failed)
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

func rowSendsBack(t Task, row Row) bool {
	at := standing(t)
	return (at == Testing || at == StepPhase) && row.Verdict == VerdictFail ||
		at == Reviewing && row.Decision.State == DecisionChangesRequested
}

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

func mayRejoinAttester(s State, t Task) bool {
	return !mergedFailure(s, t, rowAt(s.Rows, t.ID, t.At, stepRole(t)))
}

func stepRole(t Task) string {
	step, ok := stepAt(t, t.At)
	if !ok {
		return ""
	}
	return step.Role
}

func (st *stepping) recordMergedDefects(t Task, row Row) bool {
	return st.recordNamedMergedDefects(t, row, namedFailed(st.s, t, row))
}

func (st *stepping) recordNamedMergedDefects(t Task, row Row, named []string) bool {
	st.recordDefectsOnMain(t, row, named)
	if !onMainFailure(st.s, named) {
		return false
	}
	row = rowAt(st.s.Rows, row.Task, row.Place, row.Role)
	entry, ok := entryRun(st.s.Runs, t.ID, row.Place, row.Role)
	row.MainFailureRecorded, row.MainFailureNoRun = true, !ok
	row.MainFailureEntry, row.MainFailureAttempt = entry.Entry, t.JoinAttempt
	st.s.Rows = putRow(st.s.Rows, row)
	return true
}

func (st *stepping) recordDefectsOnMain(t Task, row Row, named []string) {
	for _, id := range named {
		if input, _ := taskOf(st.s.Tasks, id); onMain(input) {
			st.recordDefect(t, row.Place, id, row.Role, defectHead(row.Commit, input), row.Summary, row.Record)
		}
	}
}

func (st *stepping) recordDefect(t Task, place int64, failed, role, head, summary, record string) {
	_, ok := entryRun(st.s.Runs, t.ID, place, role)
	st.emit(Effect{Kind: EffectRecordDefect, Defect: Defect{Task: failed, Role: role, Head: head,
		Why: mergedDefectWords(st.s.Issue, t.ID, place, role, failed, summary, record, !ok)}})
}

// RestoreMergedFailure reads the findings committed with the phase row's failed
// completion, by run entry. A late report did not write a current attestation.
func RestoreMergedFailure(s *State, row *Row, findings map[int64][]string) {
	t, ok := taskOf(s.Tasks, row.Task)
	if !ok || t.At != row.Place || row.Completed == 0 ||
		(t.Wait != WaitAttestation && t.Wait != WaitVerifying) {
		return
	}
	step, ok := stepAt(t, row.Place)
	if !ok || step.Role != row.Role {
		return
	}
	if word, writer := handoffOf(step.Phase); word != "" && writer == row.Role && row.Record == "" {
		return
	}
	run, ran := entryRun(s.Runs, t.ID, row.Place, row.Role)
	failed := findings[run.Entry]
	matches := func(id string) bool {
		input, ok := taskOf(s.Tasks, id)
		return ok && onMain(input) && slices.Contains(failed, id)
	}
	current := slices.DeleteFunc(failedInputs(*s, t, row.Place, run.Entry), func(id string) bool {
		evidence, _ := evidenceOf(s.Evidence, id, t.ID, row.Place)
		return evidence.Report != row.Record
	})
	switch {
	case len(current) != 0 && !slices.ContainsFunc(current, func(id string) bool { return !matches(id) }):
		row.FailedTasks = current
	case len(current) == 0 && matches(t.ID):
		row.FailedTasks = nil
	default:
		return
	}
	row.MainFailureRecorded, row.MainFailureNoRun = true, !ran
	row.MainFailureEntry, row.MainFailureAttempt = run.Entry, t.JoinAttempt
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
		taskAttested(st.s, t.ID) && attesterCovered(st.s, t, t.ID) && containsAttestationHeads(st.s, t)
}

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
		before, effects := st.s.Tasks, len(st.effects)
		st.settleSignOffs()
		st.settlePass()
		if len(st.effects) == effects && doneTasks(st.s.Tasks) == doneTasks(before) && verifyingWaits(st.s.Tasks) == verifyingWaits(before) {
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
		merged := mergedFailure(st.s, t, row)
		rejected := (row.Verdict == VerdictFail || row.Decision.State == DecisionChangesRequested) && !merged
		if !implements(t) && (!joinedCurrent(settled.Tasks, t) ||
			mayRejoinAttester(st.s, t) && (rejected || unreported(row))) {
			st.rejoinAttester(ti, false)
			continue
		}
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
			worked.Result = ResultFailed
		}
		if step.Phase == Accepting {
			ended = Notice{}
		}
		owed := len(st.effects)
		st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
			Verdict: row.Verdict, Summary: row.Summary, Body: row.Report, Record: row.Record}, ended, worked)
		st.acceptedMove(step.Phase, t, owed)
	}
}

func (st *stepping) acceptedMove(p Phase, t Task, owed int) {
	if p != Accepting {
		return
	}
	for i := owed; i < len(st.effects); i++ {
		if e := &st.effects[i]; (e.Kind == EffectOweTask || e.Kind == EffectAwaitAgent) && e.Owe.Task == t.ID {
			e.Owe.Accepted = t.At - 1
		}
	}
}

func failedThisReview(s State, t Task, row Row) bool {
	return implements(t) || row.Record != "" && slices.ContainsFunc(s.Evidence, func(a Attestation) bool {
		return a.Attester == t.ID && a.Position == t.At && a.Entry == row.MainFailureEntry &&
			a.Attempt == row.MainFailureAttempt && a.Verdict == VerdictFail && a.Report == row.Record
	})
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
