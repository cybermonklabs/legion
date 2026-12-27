package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Attestation is one step's evidence about one implementation input, as task_attestations holds
// it: the input Task, the Attester task, the step Position, the standing Entry and join Attempt
// it was judged against, the reporting run's StepID, and the source and read heads, verdict and report.
type Attestation struct {
	Task       string
	Attester   string
	Position   int64
	Entry      int64
	StepID     string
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
// names (intake.AttestationRead); Head "" is no read. Entry is the standing entry against which
// the route checked ancestry, not the entry the claim serves (Report.Entry).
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
	// ToldFailureClarification is the kind of the told record of a request for changes that names no
	// failed input of a round that reads other than one input (tellClarification; the engine's processed
	// kind of clarifyAttestationFailure at 3e5132c7, workflow/attestation.go:649-667).
	ToldFailureClarification = "attestation-failure-clarification"
)

// Tell is words to the worker of a step of another task than the one the report is of: the Claim
// and Role it runs on, its Task, and Why.
type Tell struct {
	Claim string
	Role  string
	Task  string
	Why   string
}

// LateReview is the report of a review whose request for changes returned its inputs before the
// reviewer completed, sent to the worker of each input it failed: the Claim and Role of that
// input's implementation step, the input Task, the Reviewed task, the Report with its record, and
// the review's head and body. It carries all its carrier tells, since the step that emits it may
// join the reviewed task again and clear the reviewer's row (rejoinedRow) before the carrier runs.
type LateReview struct {
	Claim      string
	Role       string
	Task       string
	Reviewed   string
	Report     Handoff
	ReviewHead string
	ReviewBody string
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
// The gate reads it at the task's joined head (passedHeadCurrent) or its own attesters' source
// heads (attestationCurrent). A review wait reads it at the approved head (settlePass).
func carriedTo(t Task, head string) bool {
	return head == t.PullHead || head != "" && t.Forward == Forward{From: head, To: t.PullHead, Carries: true}
}

// forwardFor reads one exact pair. An existing pull request can have passes from several source
// heads; asking about the next one must not replace the decision about an earlier one.
func forwardFor(t Task, head string) Task {
	if head != "" && (t.Forward.From != head || t.Forward.To != t.PullHead) {
		for _, earlier := range t.ForwardHistory {
			if earlier.From == head && earlier.To == t.PullHead {
				t.Forward = earlier
				break
			}
		}
	}
	return t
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

func ownsWork(t Task) bool {
	return t.PullRequestWork || implements(t)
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

// onMainByOwnPullRequest says whether t's work reached main by its own pull request having merged
// to main, whoever merged it: merged (PullState), and not into another issue's branch
// (PullMergedIntoIssueBase), which is no merge of the task's work (the spec's R24 at v105). It is
// one of the two ways work reaches main (onMain), and the one the move into a merge reads
// (takesMergeAtMove), since that move takes the task's own pull request's merge.
func onMainByOwnPullRequest(t Task) bool {
	return t.PullState == PullRequestMerged && !t.PullMergedIntoIssueBase
}

// onMain says whether t's work is already on main, by either way R7 names ("it merged by itself, or
// a person merged it outside Legion's merge"): its own pull request merged to main
// (onMainByOwnPullRequest), or its last passed head is an ancestor of the head of the issue's base
// branch (PassedHeadOnMain, the fact the loader reads with each task). Every rule of merged work
// reads this one fact (LEGION's decisions of 2026-12-17 23:45Z and 2026-12-18 00:51Z and 03:00Z,
// INFRA-3570).
func onMain(t Task) bool {
	return onMainByOwnPullRequest(t) || t.PassedHeadOnMain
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

// onMainFailure says whether a failure names at least one task (failed, the tasks attestationReport
// settles on: the tasks the report names, or the one input of a failure that names none) and every
// task it names is on main (onMain), an implementing task failed by its own tester or reviewer
// included. Such a failure is main's: no return can take that work back, so a current report of it
// is refused (FAILED_INPUTS_ON_MAIN), recording nothing. LEGION's decision of 2026-12-17 22:48Z
// (INFRA-3570, (i)(a)): any current failure that names only merged work is refused. A late report
// (attestationOf's late) is not refused: it is taken as main takes it, keeping no evidence (LEGION
// 2026-12-18 17:14Z; main 689380f4 workflow/attestation.go:43-45).
func onMainFailure(s State, failed []string) bool {
	return len(failed) > 0 && !slices.ContainsFunc(failed, func(id string) bool {
		input, _ := taskOf(s.Tasks, id)
		return !onMain(input)
	})
}

// Only the tester and configured step paths return directly. The review round preserves a failure
// on work already on main without returning it.
func returnsTask(t Task, r Report) bool {
	at := standing(t)
	return (at == Testing || at == StepPhase) && r.Verdict == VerdictFail
}

// ownOnMainFailure says whether t's own pull request merged to main and the current report r would
// send it back (returnsTask). LEGION's rule of 2026-12-17 22:52Z (INFRA-3570): no step changes a task
// whose own pull request merged to main, except to close it; a failure that would send it back is
// refused, whether or not the plan attests and whatever inputs the failure names. LEGION confirmed on
// 2026-12-18 00:00Z that this holds for an integration task whose failure names inputs not merged:
// their work is on main through the merged task's head, so R7's refusal applies as written.
func ownOnMainFailure(t Task, r Report) bool {
	return onMain(t) && returnsTask(t, r)
}

// A closed pull request cannot reach the completion's commit. A merged one applies
// only at its final head, since it cannot change head again.
func implementsOnSettledPullRequest(s State, t Task, r Report) bool {
	pr := s.PullRequest
	return implementationCompletion(t, standing(t), r.Verdict) &&
		(pr.State == PullRequestClosed || pr.State == PullRequestMerged && pr.Head != r.Commit)
}

// implementationInputs follows needs through integration tasks to the tasks that own the work read.
// It returns those tasks in plan order.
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
		case ownsWork(u):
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

// attestedInputs is the work the step reads: the task's own work after implementation (or from the
// first step for an existing pull request), otherwise the implementation inputs of its needs.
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
	if ownsWork(t) {
		if !t.PullRequestWork && place < lastImplementation(t) {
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
	var inputs []Input
	for _, id := range slices.Concat(t.Needs, implementationInputs(tasks, t)) {
		need, ok := taskOf(tasks, id)
		if !ok || !stepsPassed(need) || need.PassedHead == "" {
			return nil, false
		}
		inputs = putInput(inputs, Input{Key: id, Head: need.PassedHead})
		if slices.Contains(t.Needs, id) && need.JoinedHead != "" && need.JoinedHead != need.PassedHead {
			inputs = putInput(inputs, Input{Key: "work:" + id, Head: need.JoinedHead})
		}
	}
	return inputs, true
}

// completionInputs holds an implementation to the join that started it, not to later repairs of
// an input. An integration task reads the latest passes of its needs instead. A pull request
// cannot have a join; its completions read only the head they attest.
func completionInputs(s State, t Task, place int64) ([]Input, bool) {
	var inputs []Input
	switch {
	case t.PullRequestWork:
	case implements(t):
		for _, in := range t.JoinedInputs {
			if !strings.HasPrefix(in.Key, "attestation:") && !strings.HasPrefix(in.Key, "head:") &&
				!strings.HasPrefix(in.Key, "read:") {
				inputs = append(inputs, in)
			}
		}
	default:
		var ready bool
		if inputs, ready = joinInputs(s.Tasks, t); !ready {
			return nil, false
		}
	}
	for _, id := range attestedInputs(s, t, place) {
		input, _ := taskOf(s.Tasks, id)
		if input.PassedHead == "" || id != t.ID && !stepsPassed(input) {
			return nil, false
		}
		inputs = putInput(inputs, Input{Key: id, Head: input.PassedHead})
	}
	return inputs, true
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
// current report that would send back a task whose own pull request merged to main is refused
// (ownOnMainFailure), and so is a current completion of an implementation whose own pull request is
// closed without merging, or merged at another head (implementsOnSettledPullRequest).
func attestationOf(s State, t Task, row Row, entry Run, r Report, place int64, current, late bool) ([]Attestation, string, string) {
	if current && ownOnMainFailure(t, r) {
		return nil, "FAILED_INPUTS_ON_MAIN", ownOnMainWords(t.ID)
	}
	if current && implementsOnSettledPullRequest(s, t, r) {
		return nil, "HANDOFF_NO_PULL_REQUEST", settledPullRequestWords(t.ID, r.Commit, s.PullRequest)
	}
	if !current || !s.Attests || !isStepPlace(t, place) {
		if len(r.FailedTasks) > 0 {
			return nil, "FAILED_TASKS_UNEXPECTED", failedTasksUnexpectedWords
		}
		return nil, "", ""
	}
	inputs := attestedInputs(s, t, place)
	fails := r.Verdict == VerdictFail || r.Role == Reviewer && (len(r.FailedTasks) > 0 || row.Decision.State == DecisionChangesRequested)
	failed, code, words := attestationReport(t.ID, inputs, r.FailedTasks, fails)
	switch {
	case code != "":
		return nil, code, words
	case r.Role == Reviewer && len(failed) > 0 && row.Decision.State == DecisionApproved:
		return nil, "FAILED_TASKS_NEED_REJECTION", failedNeedRejectionWords
	case (r.Role == Reviewer || place != t.At) && fails && onMain(t):
		// A review or a rerun cannot send inputs of a merged task back.
		return nil, "", ""
	case !late && onMainFailure(s, failed):
		return nil, "FAILED_INPUTS_ON_MAIN", onMainWords(t.ID, failed)
	case len(inputs) == 0 && !t.Line[place-1].Implements, late:
		return nil, "", ""
	case t.Wait != "":
		return nil, "ATTESTATION_WAITING", attestationWaitingWords
	}
	expected, ready := completionInputs(s, t, place)
	if !ready {
		return nil, "ATTESTATION_INPUT_RUNNING", inputRunningWords
	}
	read := r.Read
	proved := read.Head != ""
	if proved && (read.Task != t.ID || read.Position != place || read.Entry != entry.Entry ||
		read.Attempt != t.JoinAttempt || read.Head != r.Commit || !slices.Equal(read.Inputs, expected)) {
		return nil, "ATTESTATION_STALE_READ", staleReadWords
	}
	for _, in := range expected {
		if r.Commit == "" || !(r.Commit == in.Head || t.JoinedHead == r.Commit && headOf(t.JoinedInputs, in.Key) == in.Head || proved) {
			return nil, "ATTESTATION_OLD_HEAD", oldHeadWords(r.Commit, in.Key, in.Head)
		}
	}
	stepID := attestationStepID(s, entry, r)
	var kept []Attestation
	for _, id := range inputs {
		verdict := VerdictPass
		if r.Role == Reviewer && !fails {
			verdict = VerdictRead
		}
		if slices.Contains(failed, id) {
			verdict = VerdictFail
		}
		kept = append(kept, Attestation{Task: id, Attester: t.ID, Position: place, Entry: entry.Entry, StepID: stepID,
			Attempt: t.JoinAttempt, SourceHead: headOf(expected, id), ReadHead: r.Commit, Verdict: verdict, Report: r.Record})
	}
	return kept, "", ""
}

// An accepted report behind the standing entry can attest the current head, but it did not
// read the linked pull request heads of a later launch. The loader reads its own run by entry.
// If that run is missing, leave the reporting step ID empty.
func attestationStepID(s State, entry Run, r Report) string {
	if r.Entry <= 0 || r.Entry >= entry.Entry {
		return entry.StepID
	}
	matches := func(run Run) bool {
		return run.Task == entry.Task && run.Place == entry.Place && run.Role == r.Role && r.Claim != "" && run.Claim == r.Claim && run.Entry == r.Entry
	}
	if matches(s.AttestationRun) {
		return s.AttestationRun.StepID
	}
	if i := slices.IndexFunc(s.Runs, matches); i >= 0 {
		return s.Runs[i].StepID
	}
	return ""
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

// lateReviewReport says whether r is the first report of the reviewer's run of t whose request for
// changes already returned t's inputs (intake.LateAttestationReport): t waits for attestation at
// that step, the run and the row are t's own (another task's never make a report on t late), its
// row is not completed, and r is at the head the request was made at.
func lateReviewReport(s State, t Task, row Row, entry Run, r Report) bool {
	return s.Attests && !ownsWork(t) && entry.Role == Reviewer && entry.Task == t.ID && entry.Place == t.At && entry.Given &&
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

// tellLateReview sends the report of a late review of the task at index ti to the worker of the
// implementation step of each input its evidence of entry failed: the worker that took the work
// back before the report existed. An input on main by its own pull request was never returned: its
// worker hears nothing (LEGION 2026-12-17 22:48Z, (i)(b), INFRA-3570).
func (st *stepping) tellLateReview(ti int, entry int64, carried Handoff, row Row) {
	t := st.s.Tasks[ti]
	for _, id := range failedInputs(st.s, t, t.At, entry) {
		input, _ := taskOf(st.s.Tasks, id)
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

// An imported pull request's head comes from GitHub, not from its own attesters.
func (st *stepping) passAttested(ti int) bool {
	t := st.s.Tasks[ti]
	lastStep := isStepPlace(t, t.At) && !isStepPlace(t, t.At+1)
	implemented := !t.PullRequestWork && t.At == lastImplementation(t)
	changed := t.Wait != ""
	if st.s.Attests && !t.PullRequestWork && isStepPlace(t, t.At) && t.Wait != WaitAttestation && (implemented || lastStep) {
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
		if t.PullRequestWork && st.retryPullRequestAttester(ti) {
			return true
		}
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

func (st *stepping) retryPullRequestAttester(ti int) bool {
	t := st.s.Tasks[ti]
	if t.PullHead == "" || onMain(t) {
		return false
	}
	place := firstMissingOwnAttestation(st.s, t)
	if place == 0 {
		return false
	}
	if t.State != TaskPassed {
		st.waitAttestation(ti)
	}
	if a, ok := evidenceOf(st.s.Evidence, t.ID, t.ID, place); ok && t.PassedHead != "" &&
		validPassedAttestation(a) && forwardDue(forwardFor(t, a.SourceHead), a.SourceHead) {
		st.readForward(t, a.SourceHead)
		return true
	}
	step := t.Line[place-1]
	row := rowAt(st.s.Rows, t.ID, place, step.Role)
	var carried Handoff
	if row.Completed != 0 || row.Commit != "" || row.Record != "" {
		carried = handoffOfRow(step.Phase, row)
	}
	st.returnInput(ti, place, FailedInput{}, carried)
	return true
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

// mergeAttested requires every other task to be done, then admits work on main or work attested at
// its current head. Only tasks that can join inputs need an ancestry read at this gate.
func (st *stepping) mergeAttested(ti int) bool {
	st.finishAttested()
	t := st.s.Tasks[ti]
	if !t.PullRequestWork && !onMain(t) {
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
	if t.PullRequestWork {
		// passAttested already checked the pull request's own attesters. Its needs do not join.
		return t.PullHead != "" && t.PassedHead == t.PullHead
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

// waitAttestation holds the task at index ti in its attestation wait: the wait withdraws the starts
// still owed at the task's place and role (moot, entry superseded), as an entry does before it waits
// for an agent, then forgets the task's occupant; the wait's release owes a fresh entry. A start left
// owed would still be sent while no occupant holds its agent, so a second task could start on that
// agent (INFRA-3570 S2; the copy's Faults/AttestWaitKeepsOwed).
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

<<<<<<< HEAD
// returnAttested returns, for the task at index ti that implements nothing and attests inputs, the
// work of each input its failure failed whose steps passed, done or not, to that input's last
// implementation step, telling the tasks that need the input, and holds the task in its attestation
// wait until the inputs pass again; false where the task returns as any step does.
//
// A failed attestation is revoked on the implementation task it attested, which goes back to its
// implementer by the ordinary entry (the owner's rule, INFRA-3570): a done or verifying input
// returns as a passed one does (revocable), and is done again only once finishAttested makes it so.
// An input whose work is already on main by its own pull request (onMainByOwnPullRequest) stays,
// since no return can take that work back; a failure every one of whose failed inputs is such an
// input is refused before it is taken (attestationOf, FAILED_INPUTS_ON_MAIN). The tasks that need a
// failed input are told its failed head only where it can go back: an input whose work is on main is
// told to nobody (main's returnable, workflow/attestation.go:427-436 at cybermonklabs/legion#9982's
// 22fa0ba1). A failure that holds
// no failed input of its run's entry and join attempt claims nothing (false): it falls to
// returnPlace, which enters the step the report names or runs the attester's own step again. A
// failed input still at work holds the wait, which that input's own pass releases.
func (st *stepping) returnAttested(ti int, carried Handoff, reason string) bool {
||||||| merged common ancestors
// returnAttested returns, for the task at index ti that implements nothing and attests inputs, the
// work of each input its failure failed whose steps passed, done or not, to that input's last
// implementation step, telling the tasks that need the input, and holds the task in its attestation
// wait until the inputs pass again; false where the task returns as any step does.
//
// A failed attestation is revoked on the implementation task it attested, which goes back to its
// implementer by the ordinary entry (the owner's rule, INFRA-3570): a done or verifying input
// returns as a passed one does (revocable), and is done again only once finishAttested makes it so.
// An input whose work is already on main by its own pull request (onMainByOwnPullRequest) stays,
// since no return can take that work back; a failure every one of whose failed inputs is such an
// input is refused before it is taken (attestationOf, FAILED_INPUTS_ON_MAIN). The tasks that need a
// failed input are told its failed head only where it can go back: an input whose work is on main is
// told to nobody (main's returnable, workflow/attestation.go:427-436 at cybermonklabs/legion#9982's
// 22fa0ba1). A failure that holds
// no failed input of its run's entry and join attempt claims nothing (false): it falls to
// returnPlace, which enters the step the report names or runs the attester's own step again. A
// failed input still at work holds the wait, which that input's own pass releases.
func (st *stepping) returnAttested(ti int, carried Handoff) bool {
=======
// returnAttested returns failed inputs to their last implementation step, not the step that
// attested them. A task attesting its own work follows its own failure rule.
func (st *stepping) returnAttested(ti int, carried Handoff) bool {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	t := st.s.Tasks[ti]
	if !st.s.Attests || ownsWork(t) || len(attestedInputs(st.s, t, t.At)) == 0 {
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
	reviewBody := row.Decision.Body
	if carried == (Handoff{}) {
		// A linked rejection's words need not be on the attester's own decision row.
		reviewBody = reason
	}
	for _, id := range failed {
		ii, _ := taskIndex(st.s.Tasks, id)
		input := st.s.Tasks[ii]
		place := lastImplementation(input)
		if !revocable(input) || place == 0 {
			continue
		}
		why := FailedInput{Task: t.ID, Place: t.At, Input: id, Head: input.PassedHead, ReviewHead: row.Decision.Head, ReviewBody: reviewBody}
		st.returnInput(ii, place, why, carried)
	}
	return true
}

<<<<<<< HEAD
// returnInput sends the task at index ii back to place, its last implementation step: running, its
// Pass raised, entered moved back with carried, and the start its entry owes or holds carrying why.
// returnAttested returns each revocable failed input so, and the settle's last pass (returnLacking)
// each task whose own head's read lacks an input. An input that leaves its place for it leaves no
// start owed there. Returning from a merge also abandons its in-place reruns.
// While a task verifies, the input stays where it stands; a passed input or one waiting for
// attestation waits for the verification instead, and a done input stays done.
||||||| merged common ancestors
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
=======
// returnInput returns work through the ordinary entry. A task already verifying holds the return
// until the next change so the issue's verification still refers to the work that reached main.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func (st *stepping) returnInput(ii int, place int64, why FailedInput, carried Handoff) {
	if aTaskVerifies(st.s.Tasks) {
		st.waitVerifying(ii)
		return
	}
	input := st.s.Tasks[ii]
	if place != input.At {
		st.mootOwed(func(o Owed) bool { return o.Task == input.ID && o.Place == input.At }, core.NoLongerWanted)
	}
	input = withoutReruns(input)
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

// settleAttestations settles the issue once a report, the owner's sign-off, or a fact of the engine
// (the settle, EventSettle) wrote the issue's record. It runs rounds: each round is the owner's
// sign-off pass (settleSignOffs), then one whole pass of the attestation settle (settlePass). It
// reaches a fixpoint in at most one round more than the plan has tasks, and returns early when a
// round emits no effect, makes no task done and sets no task waiting for a verifying
// (verifyingWaits), every other write of a round coming with an effect. So no settle ends where one
// more settle with nothing between would move a task: a task one round's moves made finishable,
// rejoinable or releasable is settled in the same settle, and a sign-off's move, which records the
// accepted step's head as the task's passed and joined head and can leave a task that needs it with
// a join no longer current, is followed in the same round by the pass that joins that task again,
// since on a quiet issue no next fact would settle it. One round more than the tasks suffices: a
// task stands signed off only where its acceptance row completed in this visit (SignedOff), so only
// the first round's sign-off pass moves a task, and the rounds are then the attestation settle's
// passes alone, from the stepping that sign-off pass left; a pass that moves a task on lowers the
// count of tasks that run and wait for their attestation, which no pass raises, and the pass after a
// pass that moves no task changes nothing (the copy's SettleFixpoint.settle_bound). Reaching the
// bound right after a round that changed something leaves a fixpoint too.
func (st *stepping) settleAttestations() {
	for range len(st.s.Tasks) + 1 {
		// putTask clones the task list (step.go), so before keeps the round's input tasks, and the
		// done and verifying counts are read only for a round that added no effect.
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
<<<<<<< HEAD
		inputs, ready := joinInputs(settled.Tasks, t)
		if !implements(t) && ready && t.At != 0 &&
||||||| merged common ancestors
		_, ready := joinInputs(settled.Tasks, t)
		if !implements(t) && ready && t.At != 0 &&
=======
		if t.PullRequestWork && t.State == TaskPassed {
			st.retryPullRequestAttester(ti)
			continue
		}
		ready := t.PullRequestWork
		if !ready {
			_, ready = joinInputs(settled.Tasks, t)
		}
		if !ownsWork(t) && ready && t.At != 0 &&
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			(t.State == TaskPassed || t.State == TaskRunning && t.Wait == "" && !t.JoinBlocked) &&
			!joinHolds(t, inputs) {
			st.rejoinAttester(ti, false)
			continue
		}
		step, ok := stepAt(t, t.At)
		if t.State != TaskRunning || t.Wait != WaitAttestation || !ready || !ok {
			continue
		}
		row := rowAt(st.s.Rows, t.ID, t.At, step.Role)
<<<<<<< HEAD
		if row.Completed == 0 {
			if _, ran := latestRunAt(settled.Runs, t.ID, firstAttesting(t)); !implements(t) && t.JoinedHead == "" && !ran {
||||||| merged common ancestors
		if row.Completed == 0 && (row.Decision.State != DecisionApproved || row.Decision.Person) {
			if _, ran := latestRunAt(settled.Runs, t.ID, firstAttesting(t)); !implements(t) && t.JoinedHead == "" && !ran {
=======
		if row.Completed == 0 && (row.Decision.State != DecisionApproved || row.Decision.Person) {
			if _, ran := latestRunAt(settled.Runs, t.ID, firstAttesting(t)); !ownsWork(t) && t.JoinedHead == "" && !ran {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
				st.rejoinAttester(ti, true)
			}
			continue
		}
<<<<<<< HEAD
		if !implements(t) && (rejectedJoin(settled.Evidence, t, step.Phase, row) || unreported(row) || !joinHolds(t, inputs)) {
||||||| merged common ancestors
		rejected := row.Verdict == VerdictFail || row.Decision.State == DecisionChangesRequested
		// A reviewer's row that holds only the completion a rejoin kept (unreported) holds no report on
		// this join: the task is joined again, whatever a person decided, unless its reviewer's own
		// approval decides it, and a person's approval the row holds stays held for the new join's
		// report (rejoinedRow).
		if !implements(t) && (rejected || unreported(row) || !joinedCurrent(settled.Tasks, t)) {
=======
		rejected := row.Verdict == VerdictFail || row.Decision.State == DecisionChangesRequested
		// A reviewer's row that holds only the completion a rejoin kept (unreported) holds no report on
		// this join: the task is joined again, whatever a person decided, unless its reviewer's own
		// approval decides it, and a person's approval the row holds stays held for the new join's
		// report (rejoinedRow).
		if !ownsWork(t) && (rejected || unreported(row) || !joinedCurrent(settled.Tasks, t)) {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			st.rejoinAttester(ti, false)
			continue
		}
<<<<<<< HEAD
		entry, ran := entryRun(st.s.Runs, t.ID, t.At, step.Role)
		approved := step.Phase == Reviewing && ran && row.Decision.Entry == entry.Entry &&
			approvedOnReport(row)
		if step.Phase == Reviewing && !onMain(t) {
			pr := &settled.PullRequest
			stands := carriedTo(t, row.Commit)
			if t.PullNumber != 0 && t.PullNumber == pr.Number && t.PullRepo == pr.Repo {
				stands = approvalStands(*pr, true, row.Commit) ||
					row.Commit != t.PullHead && stands && !codeOnItsWay(*pr)
			}
			if !stands || !approved {
				continue
			}
		}
		if step.Phase == Merging && len(t.Reruns) > 0 {
||||||| merged common ancestors
		// A merged task's wait is not held for its review: it moves on, and its gate opens on its own
		// merge (mergeAttested). A person's approval waits for its reviewer's report, as the round reads
		// it (pullRound): a row the rejoin cleared holds none (rejoinedRow). An approval stands at its
		// head and at each later head to which only merges of main lead from it (carriedTo).
		if step.Phase == Reviewing && !onMain(t) &&
			!(row.Decision.State == DecisionApproved && carriedTo(t, row.Decision.Head) &&
				(!row.Decision.Person || row.Commit != "" || row.Record != "")) {
=======
		// A merged task's wait is not held for its review: it moves on, and its gate opens on its own
		// merge (mergeAttested). A person's approval waits for its reviewer's report, as the round reads
		// it (pullRound): a row the rejoin cleared holds none (rejoinedRow). An approval stands at its
		// head and at each later head to which only merges of main lead from it (carriedTo).
		// An imported task already at its merge gate settled the review. Check its pass in
		// passAttested, where a stale pass can restart the attester instead of holding the round.
		if step.Phase == Reviewing && !onMain(t) && !(t.PullRequestWork && WaitsAtMergeGate(t)) &&
			(!approvedOnReport(row) || !carriedTo(t, row.Decision.Head)) {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
			continue
		}
<<<<<<< HEAD
		word, writer := handoffOf(step.Phase)
		if writer != row.Role {
			word = ""
		}
||||||| merged common ancestors
		word, writer := handoffOf(step.Phase)
		if writer != row.Role {
			word = ""
		}
		entry, _ := entryRun(st.s.Runs, t.ID, t.At, step.Role)
=======
		carried := handoffOfRow(step.Phase, row)
		entry, _ := entryRun(st.s.Runs, t.ID, t.At, step.Role)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		ended, worked := endingOf(st.s, t, step.Phase, row, entry)
<<<<<<< HEAD
		var approvedHead string
		if approved && entry.PullRequest > 0 {
			approvedHead = row.Decision.Head
		}
		if step.Phase == Accepting {
			// A move out of the owner's acceptance is the owner's sign-off, which tells no
			// phase-finished notice (the engine's noticeFor), as the sign-off pass does.
			ended = Notice{}
		}
		owed := len(st.effects)
		st.moveOnWithApproval(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
			Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked, approvedHead, entry.PullRequest)
		st.acceptedMove(step.Phase, t, owed)
||||||| merged common ancestors
		st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
			Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked)
=======
		carried.Record = row.Record
		st.moveOn(ti, carried, ended, worked)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	}
}

<<<<<<< HEAD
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

func rejectedJoin(evidence []Attestation, t Task, phase Phase, row Row) bool {
	if row.Verdict != VerdictFail && row.Decision.State != DecisionChangesRequested {
		return false
	}
	if phase != Reviewing || !onMain(t) || !completionDecided(row, row.Decision) {
		return true
	}
	return slices.ContainsFunc(evidence, func(a Attestation) bool {
		return a.Attester == t.ID && a.Position == t.At && a.Entry == row.Decision.Entry &&
			a.Attempt == t.JoinAttempt && a.Verdict == VerdictFail
	})
}

||||||| merged common ancestors
// approvedOnReport says whether row holds an approval that stands on a report: the reviewer's own,
// or a person's on a row that holds a report, a Commit or a Record, as the settle reads a person's
// approval (settleAttestations) and the round does (pullRound).
=======
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func approvedOnReport(row Row) bool {
	return row.Decision.State == DecisionApproved && completionDecided(row, row.Decision)
}

// Existing pull requests attest their own heads; their needs were already checked at start.
func (st *stepping) finishAttested() {
	for {
		round := st.s
		for _, t := range round.Tasks {
			if !ownsWork(t) || !stepsPassed(t) {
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
			if t.PullRequestWork {
				if !onMain(t) && (t.PullHead == "" || t.PassedHead != t.PullHead || !attesterCovered(round, t)) {
					continue
				}
			} else {
				st.queueAttestationRead(round, t)
				if !inputsDone(round.Tasks, t) || !joinedCurrent(round.Tasks, t) || !taskAttested(round, t.ID) ||
					!attesterCovered(round, t) || !containsAttestationHeads(round, t) || !passedHeadCurrent(round, t) {
					continue
				}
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
// reads (rejoinedRow); the owner's acceptance keeps no completion, since its completion is the
// sign-off of the visit before the rejoin. So a decision recorded before the rejoin neither passes
// nor rejects the new join, and a person's approval waits for a report given on it. A carried join
// (Join.Carried) keeps the start the task's row holds and names no From or Reason: the caller passes
// it for a step that never started, whose first join's start stands for the join that replaces it.
// While a task verifies (aTaskVerifies) it rejoins nothing, carried or not: the task stays where it
// stands, and a passed task or one that waits for its attestation records that the verifying holds
// it (waitVerifying).
func (st *stepping) rejoinAttester(ti int, carried bool) {
	t := st.s.Tasks[ti]
	place := firstAttesting(t)
	step, ok := stepAt(t, place)
	if ownsWork(t) || !ok {
		return
	}
	if aTaskVerifies(st.s.Tasks) {
		st.waitVerifying(ti)
		return
	}
	from := standing(t)
	st.mootOwed(func(o Owed) bool { return o.Task == t.ID }, core.EntrySuperseded)
	// The open round episode ends with the round the rejoin leaves (the copy's rejoinAttester;
	// INFRA-6532 R7 revised 2026-12-19), before the join.
	if t.Round != 0 {
		st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: ObligationRound, Subject: RoundSubject(st.s.Issue, t.ID), Episode: t.Round,
			By: core.NoLongerWanted}})
	}
	// The join is a return out of wherever the task stood, so a task that stood at its merge leaves its
	// owed reruns behind, as every other return out of the merge does (S3; Q2; LEGION 2026-12-18
	// 16:54Z: "its steps all run again in order from the first attesting place").
	t = withoutReruns(t)
	t.At, t.State, t.Wait, t.Pass, t.JoinAttempt, t.Round = place, TaskRunning, WaitJoin, t.Pass+1, t.JoinAttempt+1, 0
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

func joinedCurrent(tasks []Task, t Task) bool {
	inputs, ready := joinInputs(tasks, t)
	return ready && joinHolds(t, inputs)
}

func joinHolds(t Task, inputs []Input) bool {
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

func validPassedAttestation(a Attestation) bool {
	return a.SourceHead != "" && a.Verdict == VerdictPass && a.ReadHead != ""
}

func attestationCurrent(s State, input Task, attester string, place int64) bool {
	a, ok := evidenceOf(s.Evidence, input.ID, attester, place)
	if !ok || input.PassedHead == "" || (input.ID != attester && !stepsPassed(input)) || !validPassedAttestation(a) {
		return false
	}
	if input.PullRequestWork && input.ID == attester {
		return carriedTo(forwardFor(input, a.SourceHead), a.SourceHead)
	}
	return a.SourceHead == input.PassedHead
}

func firstMissingOwnAttestation(s State, t Task) int64 {
	for i, step := range t.Line {
		place := int64(i) + 1
		if step.Attests && isStepPlace(t, place) && !attestationCurrent(s, t, t.ID, place) {
			return place
		}
	}
	return 0
}

// attesterCovered says whether every input every attesting step of t reads passed at its input's
// passed head.
func attesterCovered(s State, t Task) bool {
	for p := int64(1); p <= int64(len(t.Line)); p++ {
		if !isStepPlace(t, p) {
			continue
		}
		for _, id := range attestedInputs(s, t, p) {
			input, _ := taskOf(s.Tasks, id)
			if !attestationCurrent(s, input, t.ID, p) {
				return false
			}
		}
	}
	return true
}

// taskAttested says whether every attester that reads task, and every attester of each input such
// an attester co-reads with it, covered its inputs: a co-read input stays returnable until each of
// those attesters passed.
func taskAttested(s State, task string) bool {
	required := []string{task}
	for grew := true; grew; {
		grew = false
		for _, attester := range s.Tasks {
			if !slices.ContainsFunc(attester.Line, func(step LineStep) bool { return step.Attests }) {
				continue
			}
			inputs := []string{attester.ID}
			if !ownsWork(attester) {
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

// containsAttestationHeads says whether t's join holds each head that neededAttestationHeads
// requires.
func containsAttestationHeads(s State, t Task) bool {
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
// by a step that still attests the input in the current plan and does not read t. Each head is
// under its key attestation:<input>:<attester>:<position>, in key order.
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
