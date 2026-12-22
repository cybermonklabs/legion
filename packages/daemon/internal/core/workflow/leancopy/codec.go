// Package leancopy carries internal/core/workflow's values to its Lean copy and back: the
// internal/core/leancodec writers, readers and marks of the workflow types, each struct's fields in
// the order Go declares them, and the exports of the Lean module Cores.Workflow.Link (link.go, with
// the tags leancopy and cgo). Its archive is lake build Cores.Workflow.Link:archive in
// internal/core/lean. Only tests import this package.
package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// The type numbers of Cores/Workflow/Link.lean's roundtrip. From 16 on, each type is numbered where
// a walk of State's, then Event's, then Effect's fields first reaches it.
const (
	KindState uint32 = iota
	KindPullRequest
	KindTask
	KindLineStep
	KindRun
	KindRow
	KindApplied
	KindOwed
	KindEvent
	KindReport
	KindEffect
	KindOwe
	KindHandoff
	KindNotice
	KindRefusal
	KindWorkPoint
	KindMergerReceipt
	KindAttestation
	KindTold
	KindMergeForward
	KindLandedMergeForward
	KindPush
	KindReviewDecision
	KindDeferredStuck
	KindStuckTold
	KindChildrenWait
	KindOpenChild
	KindRestingRoot
	KindInput
	KindReviewRead
	KindAttestationRead
	KindPullRequestEvent
	KindStepRecord
	KindPullRequestKey
	KindTell
	KindLateReview
	KindReadInputs
	KindJoin
	KindMessage
	KindFailedInput
	KindAgentOccupant
	KindAgentWaiter
	KindAgentWaitIdentity
	KindMergerDebt
	KindForward
	KindReadForward
)

func EncodeState(s workflow.State) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	return w.Bytes()
}

func EncodeEvent(e workflow.Event) []byte {
	var w leancodec.Writer
	PutEvent(&w, e)
	return w.Bytes()
}

// EncodeStep writes a step's answer as the Lean copy's step answers it: the next state, then the
// effect list.
func EncodeStep(s workflow.State, effects []workflow.Effect) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	leancodec.List(&w, effects, PutEffect)
	return w.Bytes()
}

// DecodeStep reads what EncodeStep writes; an empty effect list reads as nil.
func DecodeStep(b []byte) (workflow.State, []workflow.Effect, error) {
	r := leancodec.NewReader(b)
	s := GetState(r)
	effects := leancodec.ReadList(r, GetEffect)
	if err := r.Done(); err != nil {
		return workflow.State{}, nil, err
	}
	return s, effects, nil
}

// The kinds of the copy's read export (ReadAnswer, Link.readAnswerBytes): the engine's write of an answer, and the
// loader's read of a digest-only read whose found inputs' digest is the read's, or is not.
const (
	ReadAnswerWrite       uint32 = 0
	ReadDigestOnlyMatch   uint32 = 1
	ReadDigestOnlyNoMatch uint32 = 2
)

// EncodeReadAnswer writes what the copy's write of a read's answer reads (ReadAnswerWrite):
// the state, the id of the task answered, the answer's inputs, the digest and the compared inputs' value.
func EncodeReadAnswer(s workflow.State, task string, inputs []workflow.Input, digest, compared string) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	w.String(task)
	leancodec.List(&w, inputs, PutInput)
	w.String(digest)
	w.String(compared)
	return w.Bytes()
}

// EncodeDigestOnlyRead writes what the copy's read of a digest-only read reads (ReadDigestOnlyMatch,
// ReadDigestOnlyNoMatch): the state and the id of the task read.
func EncodeDigestOnlyRead(s workflow.State, task string) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	w.String(task)
	return w.Bytes()
}

// DecodeTask reads one encoded task, as the copy's write of a read's answer answers it.
func DecodeTask(b []byte) (workflow.Task, error) {
	r := leancodec.NewReader(b)
	t := GetTask(r)
	if err := r.Done(); err != nil {
		return workflow.Task{}, err
	}
	return t, nil
}

func PutState(w *leancodec.Writer, s workflow.State) {
	w.String(s.Issue)
	w.String(s.Tree)
	w.Int64(s.Generation)
	w.String(s.Owner)
	w.Bool(s.Lingers)
	leancodec.List(w, s.Receipts, PutMergerReceipt)
	w.Bool(s.Attests)
	leancodec.List(w, s.Evidence, PutAttestation)
	leancodec.List(w, s.Told, PutTold)
	PutPullRequest(w, s.PullRequest)
	w.String(s.Implementer)
	w.Int64(int64(s.MovedAt))
	leancodec.List(w, s.Tasks, PutTask)
	leancodec.List(w, s.Runs, PutRun)
	leancodec.List(w, s.Rows, PutRow)
	leancodec.List(w, s.Applied, PutApplied)
	leancodec.List(w, s.Owed, PutOwed)
	w.Int64(int64(s.LastEffect))
	w.Bool(s.OutOfWorkflow)
	w.String(s.OwnArchitect)
	PutChildrenWait(w, s.ChildrenWait)
	w.Int64(int64(s.ChildrenWaitedAt))
	w.Bool(s.ExplicitPlan)
	leancodec.List(w, s.OpenChildren, PutOpenChild)
	leancodec.List(w, s.Beneath, (*leancodec.Writer).String)
	leancodec.List(w, s.Resting, PutRestingRoot)
	leancodec.List(w, s.Linked, PutPullRequest)
	w.Bool(s.CloseHeld)
	leancodec.List(w, s.Entries, PutRoleEntry)
	leancodec.List(w, s.AgentWaiters, PutAgentWaiter)
	w.Bool(s.RunningAgentsKnown)
	leancodec.List(w, s.RunningAgents, PutAgentOccupant)
	leancodec.List(w, s.OpenRuns, PutOpenRun)
	w.Bool(s.TreeWaits)
	w.Bool(s.MergeCannotLand)
	leancodec.List(w, s.MergerOwed, PutMergerDebt)
	w.Bool(s.AwaitingPerson)
	w.String(s.OwnState)
	PutStepEntry(w, s.OpenStep)
	leancodec.List(w, s.LostWorkers, PutLostWorker)
	leancodec.List(w, s.SignOffs, putSignOffMark)
	PutPullRequest(w, s.EntryPullRequest)
	w.Bool(s.EntryForwardReadPresent)
	w.String(string(s.EntryCurrentPhase))
	w.String(string(s.EntryEffectivePhase))
	putEntryWorkers(w, s.EntryWorkers)
	putEntryReask(w, s.EntryReask)
}

func PutLostWorker(w *leancodec.Writer, l workflow.LostWorker) {
	w.String(l.Claim)
	w.String(l.Task)
	w.Int64(l.Place)
	w.Int64(l.Entry)
	w.Int64(int64(l.At))
	w.Int64(l.N)
}

func GetLostWorker(r *leancodec.Reader) workflow.LostWorker {
	return workflow.LostWorker{Claim: r.String(), Task: r.String(), Place: r.Int64(), Entry: r.Int64(), At: core.Time(r.Int64()), N: r.Int64()}
}

func MarkLostWorker(at int64, l workflow.LostWorker) workflow.LostWorker {
	return workflow.LostWorker{Claim: leancodec.MarkString(at+1, l.Claim), Task: leancodec.MarkString(at+2, l.Task),
		Place: leancodec.MarkInt64(at+3, l.Place), Entry: leancodec.MarkInt64(at+4, l.Entry),
		At: core.Time(leancodec.MarkInt64(at+5, int64(l.At))), N: leancodec.MarkInt64(at+6, l.N)}
}

func PutStepEntry(w *leancodec.Writer, e workflow.StepEntry) {
	w.String(e.Task)
	w.String(e.Kind)
	w.Int64(e.Place)
	w.Int64(e.Starts)
}

func GetStepEntry(r *leancodec.Reader) workflow.StepEntry {
	return workflow.StepEntry{Task: r.String(), Kind: r.String(), Place: r.Int64(), Starts: r.Int64()}
}

func MarkStepEntry(at int64, e workflow.StepEntry) workflow.StepEntry {
	return workflow.StepEntry{Task: leancodec.MarkString(at+1, e.Task), Kind: leancodec.MarkString(at+2, e.Kind),
		Place: leancodec.MarkInt64(at+3, e.Place), Starts: leancodec.MarkInt64(at+4, e.Starts)}
}

func PutBackward(w *leancodec.Writer, b workflow.Backward) {
	w.String(b.Task)
	w.String(b.Role)
	w.String(string(b.To))
	w.Int64(b.ReturnTo)
	w.String(b.Reason)
	w.String(b.By)
	w.Int64(b.Entry)
	w.Int64(b.Generation)
	PutStepEntry(w, b.Run)
}

func GetBackward(r *leancodec.Reader) workflow.Backward {
	return workflow.Backward{Task: r.String(), Role: r.String(), To: workflow.Phase(r.String()), ReturnTo: r.Int64(),
		Reason: r.String(), By: r.String(), Entry: r.Int64(), Generation: r.Int64(), Run: GetStepEntry(r)}
}

func MarkBackward(at int64, b workflow.Backward) workflow.Backward {
	return workflow.Backward{Task: leancodec.MarkString(at+1, b.Task), Role: leancodec.MarkString(at+2, b.Role),
		To: workflow.Phase(leancodec.MarkString(at+3, string(b.To))), ReturnTo: leancodec.MarkInt64(at+4, b.ReturnTo),
		Reason: leancodec.MarkString(at+5, b.Reason), By: leancodec.MarkString(at+6, b.By),
		Entry: leancodec.MarkInt64(at+7, b.Entry), Generation: leancodec.MarkInt64(at+8, b.Generation),
		Run: MarkStepEntry(at+9, b.Run)}
}

func PutRetry(w *leancodec.Writer, r workflow.Retry) {
	w.String(r.Task)
	w.String(r.Role)
	w.String(r.Claim)
	w.Bool(r.Fresh)
	w.String(r.Reason)
}

func GetRetry(r *leancodec.Reader) workflow.Retry {
	return workflow.Retry{Task: r.String(), Role: r.String(), Claim: r.String(), Fresh: r.Bool(), Reason: r.String()}
}

func MarkRetry(at int64, r workflow.Retry) workflow.Retry {
	return workflow.Retry{Task: leancodec.MarkString(at+1, r.Task), Role: leancodec.MarkString(at+2, r.Role),
		Claim: leancodec.MarkString(at+3, r.Claim), Fresh: leancodec.MarkBool(at+4, r.Fresh),
		Reason: leancodec.MarkString(at+5, r.Reason)}
}

func PutWorkerLost(w *leancodec.Writer, l workflow.WorkerLost) {
	w.String(l.Claim)
	w.String(l.Role)
	w.Int64(l.Limit)
}

func GetWorkerLost(r *leancodec.Reader) workflow.WorkerLost {
	return workflow.WorkerLost{Claim: r.String(), Role: r.String(), Limit: r.Int64()}
}

func MarkWorkerLost(at int64, l workflow.WorkerLost) workflow.WorkerLost {
	return workflow.WorkerLost{Claim: leancodec.MarkString(at+1, l.Claim), Role: leancodec.MarkString(at+2, l.Role),
		Limit: leancodec.MarkInt64(at+3, l.Limit)}
}

func GetState(r *leancodec.Reader) workflow.State {
	s := workflow.State{Issue: r.String(), Tree: r.String(), Generation: r.Int64(), Owner: r.String(),
		Lingers: r.Bool(), Receipts: leancodec.ReadList(r, GetMergerReceipt),
		Attests: r.Bool(), Evidence: leancodec.ReadList(r, GetAttestation), Told: leancodec.ReadList(r, GetTold),
		PullRequest: GetPullRequest(r), Implementer: r.String(), MovedAt: core.Time(r.Int64()),
		Tasks: leancodec.ReadList(r, GetTask), Runs: leancodec.ReadList(r, GetRun),
		Rows: leancodec.ReadList(r, GetRow), Applied: leancodec.ReadList(r, GetApplied),
		Owed: leancodec.ReadList(r, GetOwed), LastEffect: core.EffectID(r.Int64()),
		OutOfWorkflow: r.Bool(),
		OwnArchitect:  r.String(), ChildrenWait: GetChildrenWait(r), ChildrenWaitedAt: core.Time(r.Int64()),
		ExplicitPlan: r.Bool(),
		OpenChildren: leancodec.ReadList(r, GetOpenChild), Beneath: leancodec.ReadList(r, (*leancodec.Reader).String),
		Resting: leancodec.ReadList(r, GetRestingRoot),
		Linked:  leancodec.ReadList(r, GetPullRequest), CloseHeld: r.Bool(), Entries: leancodec.ReadList(r, GetRoleEntry),
		AgentWaiters: leancodec.ReadList(r, GetAgentWaiter), RunningAgentsKnown: r.Bool(),
		RunningAgents: leancodec.ReadList(r, GetAgentOccupant), OpenRuns: leancodec.ReadList(r, GetOpenRun),
		TreeWaits: r.Bool(), MergeCannotLand: r.Bool(), MergerOwed: leancodec.ReadList(r, GetMergerDebt),
		AwaitingPerson: r.Bool(), OwnState: r.String(),
		OpenStep: GetStepEntry(r), LostWorkers: leancodec.ReadList(r, GetLostWorker),
		SignOffs: leancodec.ReadList(r, getSignOffMark), EntryPullRequest: GetPullRequest(r),
		EntryForwardReadPresent: r.Bool(), EntryCurrentPhase: workflow.Phase(r.String()), EntryEffectivePhase: workflow.Phase(r.String()),
		EntryWorkers: getEntryWorkers(r), EntryReask: getEntryReask(r)}
	return s
}

func MarkState(at int64, s workflow.State) workflow.State {
	return workflow.State{Issue: leancodec.MarkString(at+1, s.Issue), Tree: leancodec.MarkString(at+2, s.Tree),
		Generation: leancodec.MarkInt64(at+3, s.Generation), Owner: leancodec.MarkString(at+4, s.Owner),
		Lingers:  leancodec.MarkBool(at+5, s.Lingers),
		Receipts: leancodec.MarkList(at+6, s.Receipts, MarkMergerReceipt),
		Attests:  leancodec.MarkBool(at+7, s.Attests), Evidence: leancodec.MarkList(at+8, s.Evidence, MarkAttestation),
		Told: leancodec.MarkList(at+9, s.Told, MarkTold), PullRequest: MarkPullRequest(at+10, s.PullRequest),
		Implementer: leancodec.MarkString(at+11, s.Implementer),
		MovedAt:     core.Time(leancodec.MarkInt64(at+12, int64(s.MovedAt))),
		Tasks:       leancodec.MarkList(at+13, s.Tasks, MarkTask), Runs: leancodec.MarkList(at+14, s.Runs, MarkRun),
		Rows: leancodec.MarkList(at+15, s.Rows, MarkRow), Applied: leancodec.MarkList(at+16, s.Applied, MarkApplied),
		Owed:          leancodec.MarkList(at+17, s.Owed, MarkOwed),
		LastEffect:    core.EffectID(leancodec.MarkInt64(at+18, int64(s.LastEffect))),
		OutOfWorkflow: leancodec.MarkBool(at+19, s.OutOfWorkflow), OwnArchitect: leancodec.MarkString(at+20, s.OwnArchitect),
		ChildrenWait:     MarkChildrenWait(at+21, s.ChildrenWait),
		ChildrenWaitedAt: core.Time(leancodec.MarkInt64(at+22, int64(s.ChildrenWaitedAt))),
		ExplicitPlan:     leancodec.MarkBool(at+23, s.ExplicitPlan),
		OpenChildren:     leancodec.MarkList(at+24, s.OpenChildren, MarkOpenChild),
		Beneath:          leancodec.MarkList(at+25, s.Beneath, leancodec.MarkString),
		Resting:          leancodec.MarkList(at+26, s.Resting, MarkRestingRoot),
		Linked:           leancodec.MarkList(at+27, s.Linked, MarkPullRequest), CloseHeld: leancodec.MarkBool(at+28, s.CloseHeld),
		Entries: leancodec.MarkList(at+29, s.Entries, MarkRoleEntry), AgentWaiters: leancodec.MarkList(at+30, s.AgentWaiters, MarkAgentWaiter),
		RunningAgentsKnown: leancodec.MarkBool(at+31, s.RunningAgentsKnown), RunningAgents: leancodec.MarkList(at+32, s.RunningAgents, MarkAgentOccupant),
		OpenRuns: leancodec.MarkList(at+33, s.OpenRuns, MarkOpenRun), TreeWaits: leancodec.MarkBool(at+34, s.TreeWaits),
		MergeCannotLand: leancodec.MarkBool(at+35, s.MergeCannotLand), MergerOwed: leancodec.MarkList(at+36, s.MergerOwed, MarkMergerDebt),
		AwaitingPerson: leancodec.MarkBool(at+37, s.AwaitingPerson),
		OwnState:       leancodec.MarkString(at+38, s.OwnState), OpenStep: MarkStepEntry(at+39, s.OpenStep),
		LostWorkers: leancodec.MarkList(at+40, s.LostWorkers, MarkLostWorker),
		SignOffs:    leancodec.MarkList(at+41, s.SignOffs, markSignOffMark), EntryPullRequest: MarkPullRequest(at+42, s.EntryPullRequest),
		EntryForwardReadPresent: leancodec.MarkBool(at+43, s.EntryForwardReadPresent),
		EntryCurrentPhase:       workflow.Phase(leancodec.MarkString(at+44, string(s.EntryCurrentPhase))),
		EntryEffectivePhase:     workflow.Phase(leancodec.MarkString(at+45, string(s.EntryEffectivePhase))),
		EntryWorkers:            markEntryWorkers(at+46, s.EntryWorkers), EntryReask: markEntryReask(at+47, s.EntryReask)}
}

func PutOpenRun(w *leancodec.Writer, o workflow.OpenRun) {
	w.Int64(o.Generation)
	w.String(o.Task)
	w.Int64(o.Place)
	w.String(o.Role)
	w.String(o.Claim)
	w.Int64(o.Entry)
	w.Bool(o.RetroOpen)
	w.Bool(o.Auxiliary)
}

func GetOpenRun(r *leancodec.Reader) workflow.OpenRun {
	return workflow.OpenRun{Generation: r.Int64(), Task: r.String(), Place: r.Int64(), Role: r.String(),
		Claim: r.String(), Entry: r.Int64(), RetroOpen: r.Bool(), Auxiliary: r.Bool()}
}

func MarkOpenRun(at int64, o workflow.OpenRun) workflow.OpenRun {
	return workflow.OpenRun{Generation: leancodec.MarkInt64(at+1, o.Generation), Task: leancodec.MarkString(at+2, o.Task),
		Place: leancodec.MarkInt64(at+3, o.Place), Role: leancodec.MarkString(at+4, o.Role),
		Claim: leancodec.MarkString(at+5, o.Claim), Entry: leancodec.MarkInt64(at+6, o.Entry),
		RetroOpen: leancodec.MarkBool(at+7, o.RetroOpen), Auxiliary: leancodec.MarkBool(at+8, o.Auxiliary)}
}

func PutRoleEntry(w *leancodec.Writer, e workflow.RoleEntry) {
	w.String(e.Role)
	w.Int64(e.Entry)
}

func GetRoleEntry(r *leancodec.Reader) workflow.RoleEntry {
	return workflow.RoleEntry{Role: r.String(), Entry: r.Int64()}
}

func MarkRoleEntry(at int64, e workflow.RoleEntry) workflow.RoleEntry {
	return workflow.RoleEntry{Role: leancodec.MarkString(at+1, e.Role), Entry: leancodec.MarkInt64(at+2, e.Entry)}
}

func PutMergerReceipt(w *leancodec.Writer, m workflow.MergerReceipt) {
	w.String(m.Claim)
	w.String(m.Commit)
	w.Int64(m.Generation)
	w.Int64(m.Entry)
	w.String(m.Task)
}

func GetMergerReceipt(r *leancodec.Reader) workflow.MergerReceipt {
	return workflow.MergerReceipt{Claim: r.String(), Commit: r.String(), Generation: r.Int64(), Entry: r.Int64(), Task: r.String()}
}

func MarkMergerReceipt(at int64, m workflow.MergerReceipt) workflow.MergerReceipt {
	return workflow.MergerReceipt{Claim: leancodec.MarkString(at+1, m.Claim), Commit: leancodec.MarkString(at+2, m.Commit),
		Generation: leancodec.MarkInt64(at+3, m.Generation), Entry: leancodec.MarkInt64(at+4, m.Entry),
		Task: leancodec.MarkString(at+5, m.Task)}
}

func PutMergerDebt(w *leancodec.Writer, d workflow.MergerDebt) {
	w.String(d.Task)
	w.Int64(d.Entry)
}

func GetMergerDebt(r *leancodec.Reader) workflow.MergerDebt {
	return workflow.MergerDebt{Task: r.String(), Entry: r.Int64()}
}

func MarkMergerDebt(at int64, d workflow.MergerDebt) workflow.MergerDebt {
	return workflow.MergerDebt{Task: leancodec.MarkString(at+1, d.Task), Entry: leancodec.MarkInt64(at+2, d.Entry)}
}

func PutAttestation(w *leancodec.Writer, a workflow.Attestation) {
	w.String(a.Task)
	w.String(a.Attester)
	w.Int64(a.Position)
	w.Int64(a.Entry)
	w.Int64(a.Attempt)
	w.String(a.SourceHead)
	w.String(a.ReadHead)
	w.String(a.Verdict)
	w.String(a.Report)
}

func GetAttestation(r *leancodec.Reader) workflow.Attestation {
	return workflow.Attestation{Task: r.String(), Attester: r.String(), Position: r.Int64(), Entry: r.Int64(),
		Attempt: r.Int64(), SourceHead: r.String(), ReadHead: r.String(), Verdict: r.String(), Report: r.String()}
}

func MarkAttestation(at int64, a workflow.Attestation) workflow.Attestation {
	return workflow.Attestation{Task: leancodec.MarkString(at+1, a.Task), Attester: leancodec.MarkString(at+2, a.Attester),
		Position: leancodec.MarkInt64(at+3, a.Position), Entry: leancodec.MarkInt64(at+4, a.Entry),
		Attempt: leancodec.MarkInt64(at+5, a.Attempt), SourceHead: leancodec.MarkString(at+6, a.SourceHead),
		ReadHead: leancodec.MarkString(at+7, a.ReadHead), Verdict: leancodec.MarkString(at+8, a.Verdict),
		Report: leancodec.MarkString(at+9, a.Report)}
}

func PutTold(w *leancodec.Writer, t workflow.Told) {
	w.String(t.Kind)
	w.String(t.Key)
}

func GetTold(r *leancodec.Reader) workflow.Told {
	return workflow.Told{Kind: r.String(), Key: r.String()}
}

func MarkTold(at int64, t workflow.Told) workflow.Told {
	return workflow.Told{Kind: leancodec.MarkString(at+1, t.Kind), Key: leancodec.MarkString(at+2, t.Key)}
}

func PutPullRequest(w *leancodec.Writer, p workflow.PullRequest) {
	w.String(p.State)
	w.String(p.Head)
	w.Bool(p.Draft)
	w.String(p.Repo)
	w.Int64(p.Number)
	w.String(p.Task)
	w.String(p.Branch)
	w.Bool(p.MergedIntoIssueBase)
	w.String(p.WorkingCopy)
	PutMergeForward(w, p.MergeForward)
	leancodec.List(w, p.Pushes, PutPush)
	w.String(p.MergeState)
	w.String(p.Mergeability)
	w.String(p.HeadChecks)
	w.String(p.Checks)
	w.Int64(p.ReviewRequests)
	w.Bool(p.ReviewRequestsRead)
	w.Int64(p.NullMergeableReads)
	w.Int64(int64(p.NullMergeableSince))
	w.Int64(int64(p.StateReadAt))
	w.Int64(int64(p.EvidenceReadAt))
	w.String(p.ConflictRead)
	w.String(p.ConflictingHead)
	PutReviewDecision(w, p.Decision)
	w.Bool(p.CommentReviews)
}

func GetPullRequest(r *leancodec.Reader) workflow.PullRequest {
	return workflow.PullRequest{State: r.String(), Head: r.String(), Draft: r.Bool(), Repo: r.String(), Number: r.Int64(),
		Task: r.String(), Branch: r.String(), MergedIntoIssueBase: r.Bool(), WorkingCopy: r.String(),
		MergeForward: GetMergeForward(r), Pushes: leancodec.ReadList(r, GetPush), MergeState: r.String(),
		Mergeability: r.String(), HeadChecks: r.String(), Checks: r.String(), ReviewRequests: r.Int64(),
		ReviewRequestsRead: r.Bool(), NullMergeableReads: r.Int64(), NullMergeableSince: core.Time(r.Int64()),
		StateReadAt: core.Time(r.Int64()), EvidenceReadAt: core.Time(r.Int64()), ConflictRead: r.String(),
		ConflictingHead: r.String(), Decision: GetReviewDecision(r), CommentReviews: r.Bool()}
}

func MarkPullRequest(at int64, p workflow.PullRequest) workflow.PullRequest {
	return workflow.PullRequest{State: leancodec.MarkString(at+1, p.State), Head: leancodec.MarkString(at+2, p.Head),
		Draft: leancodec.MarkBool(at+3, p.Draft),
		Repo:  leancodec.MarkString(at+4, p.Repo), Number: leancodec.MarkInt64(at+5, p.Number),
		Task: leancodec.MarkString(at+6, p.Task), Branch: leancodec.MarkString(at+7, p.Branch),
		MergedIntoIssueBase: leancodec.MarkBool(at+8, p.MergedIntoIssueBase),
		WorkingCopy:         leancodec.MarkString(at+9, p.WorkingCopy), MergeForward: MarkMergeForward(at+10, p.MergeForward),
		Pushes: leancodec.MarkList(at+11, p.Pushes, MarkPush), MergeState: leancodec.MarkString(at+12, p.MergeState),
		Mergeability: leancodec.MarkString(at+13, p.Mergeability), HeadChecks: leancodec.MarkString(at+14, p.HeadChecks),
		Checks: leancodec.MarkString(at+15, p.Checks), ReviewRequests: leancodec.MarkInt64(at+16, p.ReviewRequests),
		ReviewRequestsRead: leancodec.MarkBool(at+17, p.ReviewRequestsRead),
		NullMergeableReads: leancodec.MarkInt64(at+18, p.NullMergeableReads),
		NullMergeableSince: core.Time(leancodec.MarkInt64(at+19, int64(p.NullMergeableSince))),
		StateReadAt:        core.Time(leancodec.MarkInt64(at+20, int64(p.StateReadAt))),
		EvidenceReadAt:     core.Time(leancodec.MarkInt64(at+21, int64(p.EvidenceReadAt))),
		ConflictRead:       leancodec.MarkString(at+22, p.ConflictRead),
		ConflictingHead:    leancodec.MarkString(at+23, p.ConflictingHead), Decision: MarkReviewDecision(at+24, p.Decision),
		CommentReviews: leancodec.MarkBool(at+25, p.CommentReviews)}
}

func PutMergeForward(w *leancodec.Writer, m workflow.MergeForward) {
	w.String(m.Head)
	w.String(m.Base)
	w.String(m.Role)
	w.String(string(m.Phase))
	w.Bool(m.Own)
	w.String(m.Landed)
	leancodec.List(w, m.Earlier, PutLandedMergeForward)
	w.Bool(m.Withdrawn)
}

func GetMergeForward(r *leancodec.Reader) workflow.MergeForward {
	return workflow.MergeForward{Head: r.String(), Base: r.String(), Role: r.String(), Phase: workflow.Phase(r.String()),
		Own: r.Bool(), Landed: r.String(), Earlier: leancodec.ReadList(r, GetLandedMergeForward), Withdrawn: r.Bool()}
}

func MarkMergeForward(at int64, m workflow.MergeForward) workflow.MergeForward {
	return workflow.MergeForward{Head: leancodec.MarkString(at+1, m.Head), Base: leancodec.MarkString(at+2, m.Base),
		Role: leancodec.MarkString(at+3, m.Role), Phase: workflow.Phase(leancodec.MarkString(at+4, string(m.Phase))),
		Own: leancodec.MarkBool(at+5, m.Own), Landed: leancodec.MarkString(at+6, m.Landed),
		Earlier:   leancodec.MarkList(at+7, m.Earlier, MarkLandedMergeForward),
		Withdrawn: leancodec.MarkBool(at+8, m.Withdrawn)}
}

func PutLandedMergeForward(w *leancodec.Writer, l workflow.LandedMergeForward) {
	w.String(l.Head)
	w.String(l.Landed)
}

func GetLandedMergeForward(r *leancodec.Reader) workflow.LandedMergeForward {
	return workflow.LandedMergeForward{Head: r.String(), Landed: r.String()}
}

func MarkLandedMergeForward(at int64, l workflow.LandedMergeForward) workflow.LandedMergeForward {
	return workflow.LandedMergeForward{Head: leancodec.MarkString(at+1, l.Head), Landed: leancodec.MarkString(at+2, l.Landed)}
}

func PutPush(w *leancodec.Writer, p workflow.Push) {
	w.String(p.Before)
	w.String(p.SHA)
}

func GetPush(r *leancodec.Reader) workflow.Push {
	return workflow.Push{Before: r.String(), SHA: r.String()}
}

func MarkPush(at int64, p workflow.Push) workflow.Push {
	return workflow.Push{Before: leancodec.MarkString(at+1, p.Before), SHA: leancodec.MarkString(at+2, p.SHA)}
}

func PutReviewDecision(w *leancodec.Writer, d workflow.ReviewDecision) {
	w.String(d.State)
	w.String(d.Head)
	w.String(d.Body)
	w.Bool(d.Person)
	w.String(d.Refused)
	PutDeferredStuck(w, d.Deferred)
	w.String(d.ToldHead)
	w.String(d.ToldState)
	leancodec.List(w, d.Told, PutStuckTold)
}

func GetReviewDecision(r *leancodec.Reader) workflow.ReviewDecision {
	return workflow.ReviewDecision{State: r.String(), Head: r.String(), Body: r.String(), Person: r.Bool(),
		Refused: r.String(), Deferred: GetDeferredStuck(r), ToldHead: r.String(), ToldState: r.String(),
		Told: leancodec.ReadList(r, GetStuckTold)}
}

func MarkReviewDecision(at int64, d workflow.ReviewDecision) workflow.ReviewDecision {
	return workflow.ReviewDecision{State: leancodec.MarkString(at+1, d.State), Head: leancodec.MarkString(at+2, d.Head),
		Body: leancodec.MarkString(at+3, d.Body), Person: leancodec.MarkBool(at+4, d.Person),
		Refused: leancodec.MarkString(at+5, d.Refused), Deferred: MarkDeferredStuck(at+6, d.Deferred),
		ToldHead: leancodec.MarkString(at+7, d.ToldHead), ToldState: leancodec.MarkString(at+8, d.ToldState),
		Told: leancodec.MarkList(at+9, d.Told, MarkStuckTold)}
}

func PutDeferredStuck(w *leancodec.Writer, d workflow.DeferredStuck) {
	w.String(d.Repo)
	w.Int64(d.Number)
	w.String(d.Head)
	w.String(d.Record)
	w.Int64(d.Version)
}

func GetDeferredStuck(r *leancodec.Reader) workflow.DeferredStuck {
	return workflow.DeferredStuck{Repo: r.String(), Number: r.Int64(), Head: r.String(), Record: r.String(),
		Version: r.Int64()}
}

func MarkDeferredStuck(at int64, d workflow.DeferredStuck) workflow.DeferredStuck {
	return workflow.DeferredStuck{Repo: leancodec.MarkString(at+1, d.Repo), Number: leancodec.MarkInt64(at+2, d.Number),
		Head: leancodec.MarkString(at+3, d.Head), Record: leancodec.MarkString(at+4, d.Record),
		Version: leancodec.MarkInt64(at+5, d.Version)}
}

func PutStuckTold(w *leancodec.Writer, t workflow.StuckTold) {
	w.String(t.State)
	w.String(t.Hold)
}

func GetStuckTold(r *leancodec.Reader) workflow.StuckTold {
	return workflow.StuckTold{State: r.String(), Hold: r.String()}
}

func MarkStuckTold(at int64, t workflow.StuckTold) workflow.StuckTold {
	return workflow.StuckTold{State: leancodec.MarkString(at+1, t.State), Hold: leancodec.MarkString(at+2, t.Hold)}
}

func PutChildrenWait(w *leancodec.Writer, c workflow.ChildrenWait) {
	w.String(c.Owner)
	w.String(string(c.Start))
	w.String(c.Reason)
	w.Int64(int64(c.Since))
	leancodec.List(w, c.Children, (*leancodec.Writer).String)
}

func GetChildrenWait(r *leancodec.Reader) workflow.ChildrenWait {
	return workflow.ChildrenWait{Owner: r.String(), Start: workflow.Phase(r.String()), Reason: r.String(),
		Since: core.Time(r.Int64()), Children: leancodec.ReadList(r, (*leancodec.Reader).String)}
}

func MarkChildrenWait(at int64, c workflow.ChildrenWait) workflow.ChildrenWait {
	return workflow.ChildrenWait{Owner: leancodec.MarkString(at+1, c.Owner),
		Start: workflow.Phase(leancodec.MarkString(at+2, string(c.Start))), Reason: leancodec.MarkString(at+3, c.Reason),
		Since:    core.Time(leancodec.MarkInt64(at+4, int64(c.Since))),
		Children: leancodec.MarkList(at+5, c.Children, leancodec.MarkString)}
}

func PutOpenChild(w *leancodec.Writer, o workflow.OpenChild) {
	w.String(o.Key)
	w.String(o.Status)
	w.String(o.Cycle)
}

func GetOpenChild(r *leancodec.Reader) workflow.OpenChild {
	return workflow.OpenChild{Key: r.String(), Status: r.String(), Cycle: r.String()}
}

func MarkOpenChild(at int64, o workflow.OpenChild) workflow.OpenChild {
	return workflow.OpenChild{Key: leancodec.MarkString(at+1, o.Key), Status: leancodec.MarkString(at+2, o.Status),
		Cycle: leancodec.MarkString(at+3, o.Cycle)}
}

func PutRestingRoot(w *leancodec.Writer, o workflow.RestingRoot) {
	w.String(o.Key)
	leancodec.List(w, o.Steps, (*leancodec.Writer).String)
	w.String(string(o.Phase))
}

func GetRestingRoot(r *leancodec.Reader) workflow.RestingRoot {
	return workflow.RestingRoot{Key: r.String(), Steps: leancodec.ReadList(r, (*leancodec.Reader).String),
		Phase: workflow.Phase(r.String())}
}

func MarkRestingRoot(at int64, o workflow.RestingRoot) workflow.RestingRoot {
	return workflow.RestingRoot{Key: leancodec.MarkString(at+1, o.Key),
		Steps: leancodec.MarkList(at+2, o.Steps, leancodec.MarkString),
		Phase: workflow.Phase(leancodec.MarkString(at+3, string(o.Phase)))}
}

func PutTask(w *leancodec.Writer, t workflow.Task) {
	w.String(t.ID)
	leancodec.List(w, t.Line, PutLineStep)
	w.Int64(t.At)
	w.String(string(t.State))
	w.Int64(t.Pass)
	w.Bool(t.OwnersRetro)
	leancodec.List(w, t.RetroHeldTold, (*leancodec.Writer).String)
	leancodec.List(w, t.Needs, (*leancodec.Writer).String)
	w.String(t.PassedHead)
	w.String(t.JoinedHead)
	leancodec.List(w, t.JoinedInputs, PutInput)
	w.Int64(t.JoinAttempt)
	w.String(t.Wait)
	w.Bool(t.JoinBlocked)
	w.Bool(t.JoinUnqueued)
	w.String(t.PullState)
	w.String(t.PullHead)
	PutMergeForward(w, t.PullMergeForward)
	w.Bool(t.PullMergedIntoIssueBase)
	w.Bool(t.RetroHeldMovedBack)
	w.Bool(t.PassedHeadOnMain)
	leancodec.List(w, t.ReadCompared, PutInput)
	w.Bool(t.ReadComparedKnown)
	w.String(t.PullRepo)
	w.Int64(t.PullNumber)
	PutForward(w, t.Forward)
	w.Bool(t.AttestationTargets != nil)
	if t.AttestationTargets != nil {
		leancodec.List(w, t.AttestationTargets, (*leancodec.Writer).String)
	}
	w.Bool(t.EndedUnmerged)
	w.Bool(t.WaitingForNeeds)
	w.Bool(t.RecordLeft)
	w.String(t.FirstStepAvailability)
	w.Bool(t.OnIssueBranch)
	w.Bool(t.MergeMoved)
	w.Bool(t.RetroOpened)
}

func GetTask(r *leancodec.Reader) workflow.Task {
	t := workflow.Task{ID: r.String(), Line: leancodec.ReadList(r, GetLineStep), At: r.Int64(),
		State: workflow.TaskState(r.String()), Pass: r.Int64(), OwnersRetro: r.Bool(),
		RetroHeldTold: leancodec.ReadList(r, (*leancodec.Reader).String),
		Needs:         leancodec.ReadList(r, (*leancodec.Reader).String), PassedHead: r.String(), JoinedHead: r.String(),
		JoinedInputs: leancodec.ReadList(r, GetInput), JoinAttempt: r.Int64(), Wait: r.String(), JoinBlocked: r.Bool(),
		JoinUnqueued: r.Bool(),
		PullState:    r.String(), PullHead: r.String(), PullMergeForward: GetMergeForward(r),
		PullMergedIntoIssueBase: r.Bool(), RetroHeldMovedBack: r.Bool(),
		PassedHeadOnMain: r.Bool(), ReadCompared: leancodec.ReadList(r, GetInput), ReadComparedKnown: r.Bool(),
		PullRepo: r.String(), PullNumber: r.Int64(), Forward: GetForward(r)}
	if r.Bool() {
		t.AttestationTargets = leancodec.ReadList(r, (*leancodec.Reader).String)
		if t.AttestationTargets == nil {
			t.AttestationTargets = []string{}
		}
	}
	t.EndedUnmerged = r.Bool()
	t.WaitingForNeeds, t.RecordLeft, t.FirstStepAvailability = r.Bool(), r.Bool(), r.String()
	t.OnIssueBranch = r.Bool()
	t.MergeMoved = r.Bool()
	t.RetroOpened = r.Bool()
	return t
}

func MarkTask(at int64, t workflow.Task) workflow.Task {
	targets := leancodec.MarkList(at+27, t.AttestationTargets, leancodec.MarkString)
	if t.AttestationTargets != nil && targets == nil {
		targets = []string{}
	}
	return workflow.Task{ID: leancodec.MarkString(at+1, t.ID), Line: leancodec.MarkList(at+2, t.Line, MarkLineStep),
		At: leancodec.MarkInt64(at+3, t.At), State: workflow.TaskState(leancodec.MarkString(at+4, string(t.State))),
		Pass:          leancodec.MarkInt64(at+5, t.Pass),
		OwnersRetro:   leancodec.MarkBool(at+6, t.OwnersRetro),
		RetroHeldTold: leancodec.MarkList(at+7, t.RetroHeldTold, leancodec.MarkString),
		Needs:         leancodec.MarkList(at+8, t.Needs, leancodec.MarkString),
		PassedHead:    leancodec.MarkString(at+9, t.PassedHead), JoinedHead: leancodec.MarkString(at+10, t.JoinedHead),
		JoinedInputs: leancodec.MarkList(at+11, t.JoinedInputs, MarkInput),
		JoinAttempt:  leancodec.MarkInt64(at+12, t.JoinAttempt), Wait: leancodec.MarkString(at+13, t.Wait),
		JoinBlocked: leancodec.MarkBool(at+14, t.JoinBlocked), JoinUnqueued: leancodec.MarkBool(at+15, t.JoinUnqueued),
		PullState: leancodec.MarkString(at+16, t.PullState), PullHead: leancodec.MarkString(at+17, t.PullHead),
		PullMergeForward:        MarkMergeForward(at+18, t.PullMergeForward),
		PullMergedIntoIssueBase: leancodec.MarkBool(at+19, t.PullMergedIntoIssueBase),
		RetroHeldMovedBack:      leancodec.MarkBool(at+20, t.RetroHeldMovedBack),
		PassedHeadOnMain:        leancodec.MarkBool(at+21, t.PassedHeadOnMain),
		ReadCompared:            leancodec.MarkList(at+22, t.ReadCompared, MarkInput),
		ReadComparedKnown:       leancodec.MarkBool(at+23, t.ReadComparedKnown),
		PullRepo:                leancodec.MarkString(at+24, t.PullRepo),
		PullNumber:              leancodec.MarkInt64(at+25, t.PullNumber),
		Forward:                 MarkForward(at+26, t.Forward),
		AttestationTargets:      targets,
		EndedUnmerged:           leancodec.MarkBool(at+28, t.EndedUnmerged),
		WaitingForNeeds:         leancodec.MarkBool(at+29, t.WaitingForNeeds),
		RecordLeft:              leancodec.MarkBool(at+30, t.RecordLeft),
		FirstStepAvailability:   leancodec.MarkString(at+31, t.FirstStepAvailability),
		OnIssueBranch:           leancodec.MarkBool(at+32, t.OnIssueBranch),
		MergeMoved:              leancodec.MarkBool(at+33, t.MergeMoved),
		RetroOpened:             leancodec.MarkBool(at+34, t.RetroOpened)}
}

func PutForward(w *leancodec.Writer, f workflow.Forward) {
	w.String(f.From)
	w.String(f.To)
	w.Bool(f.Carries)
}

func GetForward(r *leancodec.Reader) workflow.Forward {
	return workflow.Forward{From: r.String(), To: r.String(), Carries: r.Bool()}
}

func MarkForward(at int64, f workflow.Forward) workflow.Forward {
	return workflow.Forward{From: leancodec.MarkString(at+1, f.From), To: leancodec.MarkString(at+2, f.To),
		Carries: leancodec.MarkBool(at+3, f.Carries)}
}

func PutInput(w *leancodec.Writer, i workflow.Input) {
	w.String(i.Key)
	w.String(i.Head)
}

func GetInput(r *leancodec.Reader) workflow.Input {
	return workflow.Input{Key: r.String(), Head: r.String()}
}

func MarkInput(at int64, i workflow.Input) workflow.Input {
	return workflow.Input{Key: leancodec.MarkString(at+1, i.Key), Head: leancodec.MarkString(at+2, i.Head)}
}

func PutLineStep(w *leancodec.Writer, l workflow.LineStep) {
	w.String(string(l.Phase))
	w.String(l.Role)
	w.String(l.Claim)
	w.Bool(l.Implements)
	w.Bool(l.Attests)
	w.String(l.Type)
	w.Bool(l.Owner)
	w.String(l.Agent)
	w.String(l.ClaimAgent)
	w.String(l.Key)
}

func GetLineStep(r *leancodec.Reader) workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Phase(r.String()), Role: r.String(), Claim: r.String(),
		Implements: r.Bool(), Attests: r.Bool(), Type: r.String(), Owner: r.Bool(), Agent: r.String(), ClaimAgent: r.String(),
		Key: r.String()}
}

func MarkLineStep(at int64, l workflow.LineStep) workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Phase(leancodec.MarkString(at+1, string(l.Phase))),
		Role: leancodec.MarkString(at+2, l.Role), Claim: leancodec.MarkString(at+3, l.Claim),
		Implements: leancodec.MarkBool(at+4, l.Implements), Attests: leancodec.MarkBool(at+5, l.Attests),
		Type: leancodec.MarkString(at+6, l.Type), Owner: leancodec.MarkBool(at+7, l.Owner), Agent: leancodec.MarkString(at+8, l.Agent),
		ClaimAgent: leancodec.MarkString(at+9, l.ClaimAgent), Key: leancodec.MarkString(at+10, l.Key)}
}

func PutRun(w *leancodec.Writer, u workflow.Run) {
	w.String(u.Task)
	w.Int64(u.Place)
	w.String(u.Role)
	w.String(u.Claim)
	w.Int64(u.Entry)
	w.Bool(u.MovedBack)
	w.Bool(u.Given)
	w.String(u.Reviewed)
	w.String(string(u.Phase))
	w.Bool(u.ReviewType)
	w.Bool(u.BeforeWait)
	putAuxiliaryRead(w, u.AuxiliaryRead)
}

func GetRun(r *leancodec.Reader) workflow.Run {
	return workflow.Run{Task: r.String(), Place: r.Int64(), Role: r.String(), Claim: r.String(), Entry: r.Int64(),
		MovedBack: r.Bool(), Given: r.Bool(), Reviewed: r.String(), Phase: workflow.Phase(r.String()), ReviewType: r.Bool(),
		BeforeWait: r.Bool(), AuxiliaryRead: getAuxiliaryRead(r)}
}

func MarkRun(at int64, u workflow.Run) workflow.Run {
	return workflow.Run{Task: leancodec.MarkString(at+1, u.Task), Place: leancodec.MarkInt64(at+2, u.Place),
		Role: leancodec.MarkString(at+3, u.Role), Claim: leancodec.MarkString(at+4, u.Claim),
		Entry: leancodec.MarkInt64(at+5, u.Entry), MovedBack: leancodec.MarkBool(at+6, u.MovedBack),
		Given: leancodec.MarkBool(at+7, u.Given), Reviewed: leancodec.MarkString(at+8, u.Reviewed),
		Phase:      workflow.Phase(leancodec.MarkString(at+9, string(u.Phase))),
		ReviewType: leancodec.MarkBool(at+10, u.ReviewType), BeforeWait: leancodec.MarkBool(at+11, u.BeforeWait),
		AuxiliaryRead: markAuxiliaryRead(at+12, u.AuxiliaryRead)}
}

func PutRow(w *leancodec.Writer, o workflow.Row) {
	w.String(o.Task)
	w.Int64(o.Place)
	w.String(o.Role)
	w.String(o.Claim)
	w.String(o.Commit)
	w.String(o.Verdict)
	w.String(o.Summary)
	w.String(o.Record)
	w.Int64(o.Version)
	w.String(o.Report)
	w.String(o.Session)
	w.Int64(int64(o.Completed))
	leancodec.List(w, o.FailedTasks, (*leancodec.Writer).String)
	PutReviewDecision(w, o.Decision)
	w.Int64(o.Rating)
	w.String(o.Reason)
	w.String(o.ReviewedHead)
	leancodec.List(w, o.Reviews, PutReviewRead)
}

func GetRow(r *leancodec.Reader) workflow.Row {
	return workflow.Row{Task: r.String(), Place: r.Int64(), Role: r.String(), Claim: r.String(),
		Commit: r.String(), Verdict: r.String(), Summary: r.String(), Record: r.String(), Version: r.Int64(),
		Report: r.String(), Session: r.String(), Completed: core.Time(r.Int64()),
		FailedTasks: leancodec.ReadList(r, (*leancodec.Reader).String), Decision: GetReviewDecision(r),
		Rating: r.Int64(), Reason: r.String(), ReviewedHead: r.String(), Reviews: leancodec.ReadList(r, GetReviewRead)}
}

func MarkRow(at int64, o workflow.Row) workflow.Row {
	return workflow.Row{Task: leancodec.MarkString(at+1, o.Task), Place: leancodec.MarkInt64(at+2, o.Place),
		Role: leancodec.MarkString(at+3, o.Role), Claim: leancodec.MarkString(at+4, o.Claim),
		Commit: leancodec.MarkString(at+5, o.Commit), Verdict: leancodec.MarkString(at+6, o.Verdict),
		Summary: leancodec.MarkString(at+7, o.Summary), Record: leancodec.MarkString(at+8, o.Record),
		Version: leancodec.MarkInt64(at+9, o.Version), Report: leancodec.MarkString(at+10, o.Report),
		Session:     leancodec.MarkString(at+11, o.Session),
		Completed:   core.Time(leancodec.MarkInt64(at+12, int64(o.Completed))),
		FailedTasks: leancodec.MarkList(at+13, o.FailedTasks, leancodec.MarkString),
		Decision:    MarkReviewDecision(at+14, o.Decision), Rating: leancodec.MarkInt64(at+15, o.Rating),
		Reason: leancodec.MarkString(at+16, o.Reason), ReviewedHead: leancodec.MarkString(at+17, o.ReviewedHead),
		Reviews: leancodec.MarkList(at+18, o.Reviews, MarkReviewRead)}
}

func PutReviewRead(w *leancodec.Writer, v workflow.ReviewRead) {
	w.String(v.Claim)
	w.String(v.Head)
	w.Int64(v.Entry)
}

func GetReviewRead(r *leancodec.Reader) workflow.ReviewRead {
	return workflow.ReviewRead{Claim: r.String(), Head: r.String(), Entry: r.Int64()}
}

func MarkReviewRead(at int64, v workflow.ReviewRead) workflow.ReviewRead {
	return workflow.ReviewRead{Claim: leancodec.MarkString(at+1, v.Claim), Head: leancodec.MarkString(at+2, v.Head),
		Entry: leancodec.MarkInt64(at+3, v.Entry)}
}

func PutApplied(w *leancodec.Writer, a workflow.Applied) {
	w.String(a.Key)
	w.String(a.Report)
}

func GetApplied(r *leancodec.Reader) workflow.Applied {
	return workflow.Applied{Key: r.String(), Report: r.String()}
}

func MarkApplied(at int64, a workflow.Applied) workflow.Applied {
	return workflow.Applied{Key: leancodec.MarkString(at+1, a.Key), Report: leancodec.MarkString(at+2, a.Report)}
}

func PutOwed(w *leancodec.Writer, o workflow.Owed) {
	w.Int64(int64(o.Effect))
	w.String(o.Claim)
	w.String(o.Task)
	w.Int64(o.Place)
	w.String(o.Role)
	w.Int64(o.Entry)
	w.Bool(o.Auxiliary)
}

func GetOwed(r *leancodec.Reader) workflow.Owed {
	return workflow.Owed{Effect: core.EffectID(r.Int64()), Claim: r.String(), Task: r.String(), Place: r.Int64(),
		Role: r.String(), Entry: r.Int64(), Auxiliary: r.Bool()}
}

func MarkOwed(at int64, o workflow.Owed) workflow.Owed {
	return workflow.Owed{Effect: core.EffectID(leancodec.MarkInt64(at+1, int64(o.Effect))),
		Claim: leancodec.MarkString(at+2, o.Claim), Task: leancodec.MarkString(at+3, o.Task),
		Place: leancodec.MarkInt64(at+4, o.Place), Role: leancodec.MarkString(at+5, o.Role),
		Entry: leancodec.MarkInt64(at+6, o.Entry), Auxiliary: leancodec.MarkBool(at+7, o.Auxiliary)}
}

func PutEvent(w *leancodec.Writer, e workflow.Event) {
	w.String(string(e.Kind))
	w.Int64(int64(e.At))
	PutReport(w, e.Report)
	w.Int64(int64(e.Effect))
	PutWorkPoint(w, e.Point)
	PutPullRequestEvent(w, e.PullRequest)
	w.Int64(e.AgentGeneration)
	PutOwe(w, e.AgentStart)
	w.String(e.Starting.Task)
	w.Int64(e.Starting.Place)
	w.Int64(e.Starting.Entry)
	w.String(e.Starting.Role)
	w.String(e.SignOffTask)
	PutBackward(w, e.Backward)
	PutRetry(w, e.Retry)
	PutWorkerLost(w, e.WorkerLost)
	PutReady(w, e.Ready)
	PutReadyFirstStart(w, e.FirstStart)
	putEntryApplied(w, e.Entry)
}

func GetEvent(r *leancodec.Reader) workflow.Event {
	e := workflow.Event{Kind: workflow.EventKind(r.String()), At: core.Time(r.Int64()), Report: GetReport(r),
		Effect: core.EffectID(r.Int64()), Point: GetWorkPoint(r), PullRequest: GetPullRequestEvent(r),
		AgentGeneration: r.Int64(), AgentStart: GetOwe(r),
		Starting:    workflow.StartPlace{Task: r.String(), Place: r.Int64(), Entry: r.Int64(), Role: r.String()},
		SignOffTask: r.String(), Backward: GetBackward(r), Retry: GetRetry(r), WorkerLost: GetWorkerLost(r),
		Ready: GetReady(r), FirstStart: GetReadyFirstStart(r), Entry: getEntryApplied(r)}
	return e
}

func MarkEvent(at int64, e workflow.Event) workflow.Event {
	return workflow.Event{Kind: workflow.EventKind(leancodec.MarkString(at+1, string(e.Kind))),
		At: core.Time(leancodec.MarkInt64(at+2, int64(e.At))), Report: MarkReport(at+3, e.Report),
		Effect: core.EffectID(leancodec.MarkInt64(at+4, int64(e.Effect))), Point: MarkWorkPoint(at+5, e.Point),
		PullRequest: MarkPullRequestEvent(at+6, e.PullRequest), AgentGeneration: leancodec.MarkInt64(at+7, e.AgentGeneration),
		AgentStart: MarkOwe(at+8, e.AgentStart),
		Starting: workflow.StartPlace{Task: leancodec.MarkString(at+10, e.Starting.Task),
			Place: leancodec.MarkInt64(at+11, e.Starting.Place), Entry: leancodec.MarkInt64(at+12, e.Starting.Entry),
			Role: leancodec.MarkString(at+13, e.Starting.Role)},
		SignOffTask: leancodec.MarkString(at+10, e.SignOffTask), Backward: MarkBackward(at+11, e.Backward),
		Retry: MarkRetry(at+12, e.Retry), WorkerLost: MarkWorkerLost(at+13, e.WorkerLost),
		Ready: MarkReady(at+14, e.Ready), FirstStart: MarkReadyFirstStart(at+15, e.FirstStart), Entry: markEntryApplied(at+16, e.Entry)}
}

func PutReady(w *leancodec.Writer, x workflow.Ready) {
	w.Int64(x.Generation)
	w.String(string(x.Source))
	w.String(x.CompletedTask)
	w.String(x.CompletedRole)
	w.String(x.Trigger)
	w.String(x.Cause)
}

func GetReady(r *leancodec.Reader) workflow.Ready {
	return workflow.Ready{Generation: r.Int64(), Source: workflow.ReadySource(r.String()),
		CompletedTask: r.String(), CompletedRole: r.String(), Trigger: r.String(), Cause: r.String()}
}

func MarkReady(at int64, x workflow.Ready) workflow.Ready {
	return workflow.Ready{Generation: leancodec.MarkInt64(at+1, x.Generation),
		Source:        workflow.ReadySource(leancodec.MarkString(at+2, string(x.Source))),
		CompletedTask: leancodec.MarkString(at+3, x.CompletedTask), CompletedRole: leancodec.MarkString(at+4, x.CompletedRole),
		Trigger: leancodec.MarkString(at+5, x.Trigger), Cause: leancodec.MarkString(at+6, x.Cause)}
}

func PutReadyFirstStart(w *leancodec.Writer, x workflow.ReadyFirstStart) {
	w.Int64(x.Generation)
	w.String(x.Task)
	w.String(string(x.Origin))
	w.String(string(x.Source))
	w.String(x.Trigger)
	w.String(x.CompletedRole)
	w.String(x.Cause)
	w.Bool(x.Opening)
	w.Int64(x.StoppedAt)
	w.Bool(x.Waiting)
	w.Int64(x.Pass)
}

func GetReadyFirstStart(r *leancodec.Reader) workflow.ReadyFirstStart {
	return workflow.ReadyFirstStart{Generation: r.Int64(), Task: r.String(),
		Origin: workflow.ReadyOrigin(r.String()), Source: workflow.ReadySource(r.String()),
		Trigger: r.String(), CompletedRole: r.String(), Cause: r.String(), Opening: r.Bool(),
		StoppedAt: r.Int64(), Waiting: r.Bool(), Pass: r.Int64()}
}

func MarkReadyFirstStart(at int64, x workflow.ReadyFirstStart) workflow.ReadyFirstStart {
	return workflow.ReadyFirstStart{Generation: leancodec.MarkInt64(at+1, x.Generation),
		Task:    leancodec.MarkString(at+2, x.Task),
		Origin:  workflow.ReadyOrigin(leancodec.MarkString(at+3, string(x.Origin))),
		Source:  workflow.ReadySource(leancodec.MarkString(at+4, string(x.Source))),
		Trigger: leancodec.MarkString(at+5, x.Trigger), CompletedRole: leancodec.MarkString(at+6, x.CompletedRole),
		Cause: leancodec.MarkString(at+7, x.Cause), Opening: leancodec.MarkBool(at+8, x.Opening),
		StoppedAt: leancodec.MarkInt64(at+9, x.StoppedAt), Waiting: leancodec.MarkBool(at+10, x.Waiting),
		Pass: leancodec.MarkInt64(at+11, x.Pass)}
}

func PutWorkPoint(w *leancodec.Writer, p workflow.WorkPoint) {
	w.String(p.Kind)
	w.String(p.Subject)
	w.Int64(p.Episode)
}

func GetWorkPoint(r *leancodec.Reader) workflow.WorkPoint {
	return workflow.WorkPoint{Kind: r.String(), Subject: r.String(), Episode: r.Int64()}
}

func MarkWorkPoint(at int64, p workflow.WorkPoint) workflow.WorkPoint {
	return workflow.WorkPoint{Kind: leancodec.MarkString(at+1, p.Kind), Subject: leancodec.MarkString(at+2, p.Subject),
		Episode: leancodec.MarkInt64(at+3, p.Episode)}
}

// PutPullRequestEvent writes p as the Lean copy reads it: its Task, PullRequest and Tells. Whether the
// pull request is the task's own is the core's judgement, from State.PullRequest (State.OwnsPullRequest).
func PutPullRequestEvent(w *leancodec.Writer, p workflow.PullRequestEvent) {
	w.String(p.Task)
	PutPullRequest(w, p.PullRequest)
	w.Bool(p.Tells)
}

func GetPullRequestEvent(r *leancodec.Reader) workflow.PullRequestEvent {
	return workflow.PullRequestEvent{Task: r.String(), PullRequest: GetPullRequest(r), Tells: r.Bool()}
}

func MarkPullRequestEvent(at int64, p workflow.PullRequestEvent) workflow.PullRequestEvent {
	return workflow.PullRequestEvent{Task: leancodec.MarkString(at+1, p.Task),
		PullRequest: MarkPullRequest(at+2, p.PullRequest), Tells: leancodec.MarkBool(at+3, p.Tells)}
}

func PutReport(w *leancodec.Writer, p workflow.Report) {
	w.String(p.Key)
	w.String(p.Claim)
	w.String(p.Role)
	w.String(p.Task)
	w.Int64(p.Generation)
	w.Int64(p.Serving)
	w.String(p.ClaimHolds)
	w.Int64(p.Entry)
	w.String(p.Commit)
	w.String(p.Verdict)
	w.String(p.Summary)
	w.Int64(p.ReturnTo)
	leancodec.List(w, p.FailedTasks, (*leancodec.Writer).String)
	w.String(p.Body)
	w.String(p.Record)
	w.Int64(p.Version)
	w.String(p.Session)
	w.Bool(p.GitHubUnread)
	w.Int64(p.Rating)
	w.String(p.Reason)
	w.Bool(p.OwnClaim)
	PutAttestationRead(w, p.Read)
}

func GetReport(r *leancodec.Reader) workflow.Report {
	return workflow.Report{Key: r.String(), Claim: r.String(), Role: r.String(), Task: r.String(),
		Generation: r.Int64(), Serving: r.Int64(), ClaimHolds: r.String(), Entry: r.Int64(), Commit: r.String(),
		Verdict: r.String(), Summary: r.String(), ReturnTo: r.Int64(),
		FailedTasks: leancodec.ReadList(r, (*leancodec.Reader).String), Body: r.String(),
		Record: r.String(), Version: r.Int64(), Session: r.String(),
		GitHubUnread: r.Bool(), Rating: r.Int64(), Reason: r.String(), OwnClaim: r.Bool(),
		Read: GetAttestationRead(r)}
}

func MarkReport(at int64, p workflow.Report) workflow.Report {
	return workflow.Report{Key: leancodec.MarkString(at+1, p.Key), Claim: leancodec.MarkString(at+2, p.Claim),
		Role: leancodec.MarkString(at+3, p.Role), Task: leancodec.MarkString(at+4, p.Task),
		Generation: leancodec.MarkInt64(at+5, p.Generation), Serving: leancodec.MarkInt64(at+6, p.Serving),
		ClaimHolds: leancodec.MarkString(at+7, p.ClaimHolds), Entry: leancodec.MarkInt64(at+8, p.Entry),
		Commit: leancodec.MarkString(at+9, p.Commit), Verdict: leancodec.MarkString(at+10, p.Verdict),
		Summary: leancodec.MarkString(at+11, p.Summary), ReturnTo: leancodec.MarkInt64(at+12, p.ReturnTo),
		FailedTasks: leancodec.MarkList(at+13, p.FailedTasks, leancodec.MarkString),
		Body:        leancodec.MarkString(at+14, p.Body),
		Record:      leancodec.MarkString(at+15, p.Record), Version: leancodec.MarkInt64(at+16, p.Version),
		Session: leancodec.MarkString(at+17, p.Session), GitHubUnread: leancodec.MarkBool(at+18, p.GitHubUnread),
		Rating: leancodec.MarkInt64(at+19, p.Rating), Reason: leancodec.MarkString(at+20, p.Reason),
		OwnClaim: leancodec.MarkBool(at+21, p.OwnClaim),
		Read:     MarkAttestationRead(at+22, p.Read)}
}

func PutAttestationRead(w *leancodec.Writer, a workflow.AttestationRead) {
	w.String(a.Task)
	w.Int64(a.Position)
	w.Int64(a.Entry)
	w.Int64(a.Attempt)
	w.String(a.Head)
	leancodec.List(w, a.Inputs, PutInput)
}

func GetAttestationRead(r *leancodec.Reader) workflow.AttestationRead {
	return workflow.AttestationRead{Task: r.String(), Position: r.Int64(), Entry: r.Int64(), Attempt: r.Int64(),
		Head: r.String(), Inputs: leancodec.ReadList(r, GetInput)}
}

func MarkAttestationRead(at int64, a workflow.AttestationRead) workflow.AttestationRead {
	return workflow.AttestationRead{Task: leancodec.MarkString(at+1, a.Task), Position: leancodec.MarkInt64(at+2, a.Position),
		Entry: leancodec.MarkInt64(at+3, a.Entry), Attempt: leancodec.MarkInt64(at+4, a.Attempt),
		Head: leancodec.MarkString(at+5, a.Head), Inputs: leancodec.MarkList(at+6, a.Inputs, MarkInput)}
}

func PutEffect(w *leancodec.Writer, e workflow.Effect) {
	w.Int64(int64(e.ID))
	w.String(string(e.Kind))
	PutOwe(w, e.Owe)
	PutNotice(w, e.Notice)
	PutRefusal(w, e.Refuse)
	leancodec.PutOpen(w, e.Open)
	leancodec.PutClose(w, e.Close)
	leancodec.PutMoot(w, e.Moot)
	PutStepRecord(w, e.Step)
	PutPullRequestKey(w, e.Read)
	PutPullRequestKey(w, e.Merge)
	PutTell(w, e.Tell)
	PutLateReview(w, e.Late)
	PutReadInputs(w, e.Inputs)
	PutJoin(w, e.Join)
	PutAgentWaitIdentity(w, e.AgentWait)
	PutMessage(w, e.Message)
	PutReadForward(w, e.Forward)
	leancodec.List(w, e.Children, PutOpenChild)
	PutReadyOp(w, e.Ready)
	putEntryRetro(w, e.Retro)
	putEntryCredit(w, e.Credit)
	leancodec.List(w, e.ForwardOps, putMergeForwardOp)
}

func GetEffect(r *leancodec.Reader) workflow.Effect {
	return workflow.Effect{ID: core.EffectID(r.Int64()), Kind: workflow.EffectKind(r.String()), Owe: GetOwe(r),
		Notice: GetNotice(r), Refuse: GetRefusal(r), Open: leancodec.GetOpen(r), Close: leancodec.GetClose(r),
		Moot: leancodec.GetMoot(r), Step: GetStepRecord(r), Read: GetPullRequestKey(r), Merge: GetPullRequestKey(r), Tell: GetTell(r),
		Late: GetLateReview(r), Inputs: GetReadInputs(r), Join: GetJoin(r), AgentWait: GetAgentWaitIdentity(r), Message: GetMessage(r),
		Forward: GetReadForward(r), Children: leancodec.ReadList(r, GetOpenChild), Ready: GetReadyOp(r),
		Retro: getEntryRetro(r), Credit: getEntryCredit(r), ForwardOps: leancodec.ReadList(r, getMergeForwardOp)}
}

func MarkEffect(at int64, e workflow.Effect) workflow.Effect {
	return workflow.Effect{ID: core.EffectID(leancodec.MarkInt64(at+1, int64(e.ID))),
		Kind: workflow.EffectKind(leancodec.MarkString(at+2, string(e.Kind))), Owe: MarkOwe(at+3, e.Owe),
		Notice: MarkNotice(at+4, e.Notice), Refuse: MarkRefusal(at+5, e.Refuse),
		Open: leancodec.MarkOpen(at+6, e.Open), Close: leancodec.MarkClose(at+7, e.Close),
		Moot: leancodec.MarkMoot(at+8, e.Moot), Step: MarkStepRecord(at+9, e.Step),
		Read: MarkPullRequestKey(at+10, e.Read), Merge: MarkPullRequestKey(at+11, e.Merge),
		Tell: MarkTell(at+12, e.Tell), Late: MarkLateReview(at+13, e.Late),
		Inputs: MarkReadInputs(at+14, e.Inputs), Join: MarkJoin(at+15, e.Join),
		AgentWait: MarkAgentWaitIdentity(at+16, e.AgentWait), Message: MarkMessage(at+17, e.Message),
		Forward: MarkReadForward(at+18, e.Forward), Children: leancodec.MarkList(at+19, e.Children, MarkOpenChild),
		Ready: MarkReadyOp(at+20, e.Ready), Retro: markEntryRetro(at+21, e.Retro), Credit: markEntryCredit(at+22, e.Credit),
		ForwardOps: leancodec.MarkList(at+23, e.ForwardOps, markMergeForwardOp)}
}

func PutReadyOp(w *leancodec.Writer, x workflow.ReadyOp) {
	w.String(string(x.Act))
	w.String(x.Task)
	w.String(string(x.Origin))
	w.String(string(x.Source))
	w.String(x.Trigger)
	w.String(x.CompletedTask)
	w.String(x.CompletedRole)
	w.String(x.Cause)
	w.Bool(x.Opening)
	w.Int64(x.StoppedAt)
	w.Bool(x.Waiting)
	w.Int64(x.Pass)
	w.Bool(x.Join)
	leancodec.List(w, x.Children, PutOpenChild)
}

func GetReadyOp(r *leancodec.Reader) workflow.ReadyOp {
	return workflow.ReadyOp{Act: workflow.ReadyAct(r.String()), Task: r.String(), Origin: workflow.ReadyOrigin(r.String()),
		Source: workflow.ReadySource(r.String()), Trigger: r.String(), CompletedTask: r.String(),
		CompletedRole: r.String(), Cause: r.String(), Opening: r.Bool(), StoppedAt: r.Int64(), Waiting: r.Bool(),
		Pass: r.Int64(), Join: r.Bool(), Children: leancodec.ReadList(r, GetOpenChild)}
}

func MarkReadyOp(at int64, x workflow.ReadyOp) workflow.ReadyOp {
	return workflow.ReadyOp{Act: workflow.ReadyAct(leancodec.MarkString(at+1, string(x.Act))),
		Task: leancodec.MarkString(at+2, x.Task), Origin: workflow.ReadyOrigin(leancodec.MarkString(at+3, string(x.Origin))),
		Source: workflow.ReadySource(leancodec.MarkString(at+4, string(x.Source))), Trigger: leancodec.MarkString(at+5, x.Trigger),
		CompletedTask: leancodec.MarkString(at+6, x.CompletedTask), CompletedRole: leancodec.MarkString(at+7, x.CompletedRole),
		Cause: leancodec.MarkString(at+8, x.Cause), Opening: leancodec.MarkBool(at+9, x.Opening),
		StoppedAt: leancodec.MarkInt64(at+10, x.StoppedAt), Waiting: leancodec.MarkBool(at+11, x.Waiting),
		Pass: leancodec.MarkInt64(at+12, x.Pass), Join: leancodec.MarkBool(at+13, x.Join),
		Children: leancodec.MarkList(at+14, x.Children, MarkOpenChild)}
}

func PutStepRecord(w *leancodec.Writer, s workflow.StepRecord) {
	w.String(s.Task)
	w.Int64(s.Place)
	w.String(s.Role)
	w.String(s.Claim)
	w.Int64(s.Entry)
	w.String(s.Result)
	w.Int64(s.ReturnedTo)
	w.String(s.Record)
	w.String(s.Commit)
	w.Int64(s.Rating)
	w.String(s.Reason)
	w.Int64(s.Generation)
	w.Bool(s.Auxiliary)
}

func GetStepRecord(r *leancodec.Reader) workflow.StepRecord {
	return workflow.StepRecord{Task: r.String(), Place: r.Int64(), Role: r.String(), Claim: r.String(),
		Entry: r.Int64(), Result: r.String(), ReturnedTo: r.Int64(), Record: r.String(), Commit: r.String(),
		Rating: r.Int64(), Reason: r.String(), Generation: r.Int64(), Auxiliary: r.Bool()}
}

func MarkStepRecord(at int64, s workflow.StepRecord) workflow.StepRecord {
	return workflow.StepRecord{Task: leancodec.MarkString(at+1, s.Task), Place: leancodec.MarkInt64(at+2, s.Place),
		Role: leancodec.MarkString(at+3, s.Role), Claim: leancodec.MarkString(at+4, s.Claim),
		Entry: leancodec.MarkInt64(at+5, s.Entry), Result: leancodec.MarkString(at+6, s.Result),
		ReturnedTo: leancodec.MarkInt64(at+7, s.ReturnedTo), Record: leancodec.MarkString(at+8, s.Record),
		Commit: leancodec.MarkString(at+9, s.Commit), Rating: leancodec.MarkInt64(at+10, s.Rating),
		Reason: leancodec.MarkString(at+11, s.Reason), Generation: leancodec.MarkInt64(at+12, s.Generation),
		Auxiliary: leancodec.MarkBool(at+13, s.Auxiliary)}
}

func PutPullRequestKey(w *leancodec.Writer, k workflow.PullRequestKey) {
	w.String(k.Repo)
	w.Int64(k.Number)
}

func GetPullRequestKey(r *leancodec.Reader) workflow.PullRequestKey {
	return workflow.PullRequestKey{Repo: r.String(), Number: r.Int64()}
}

func MarkPullRequestKey(at int64, k workflow.PullRequestKey) workflow.PullRequestKey {
	return workflow.PullRequestKey{Repo: leancodec.MarkString(at+1, k.Repo), Number: leancodec.MarkInt64(at+2, k.Number)}
}

func PutTell(w *leancodec.Writer, t workflow.Tell) {
	w.String(t.Claim)
	w.String(t.Role)
	w.String(t.Task)
	w.String(t.Why)
}

func GetTell(r *leancodec.Reader) workflow.Tell {
	return workflow.Tell{Claim: r.String(), Role: r.String(), Task: r.String(), Why: r.String()}
}

func MarkTell(at int64, t workflow.Tell) workflow.Tell {
	return workflow.Tell{Claim: leancodec.MarkString(at+1, t.Claim), Role: leancodec.MarkString(at+2, t.Role),
		Task: leancodec.MarkString(at+3, t.Task), Why: leancodec.MarkString(at+4, t.Why)}
}

func PutLateReview(w *leancodec.Writer, l workflow.LateReview) {
	w.String(l.Claim)
	w.String(l.Role)
	w.String(l.Task)
	w.String(l.Reviewed)
	PutHandoff(w, l.Report)
	w.String(l.ReviewHead)
	w.String(l.ReviewBody)
}

func GetLateReview(r *leancodec.Reader) workflow.LateReview {
	return workflow.LateReview{Claim: r.String(), Role: r.String(), Task: r.String(), Reviewed: r.String(),
		Report: GetHandoff(r), ReviewHead: r.String(), ReviewBody: r.String()}
}

func MarkLateReview(at int64, l workflow.LateReview) workflow.LateReview {
	return workflow.LateReview{Claim: leancodec.MarkString(at+1, l.Claim), Role: leancodec.MarkString(at+2, l.Role),
		Task: leancodec.MarkString(at+3, l.Task), Reviewed: leancodec.MarkString(at+4, l.Reviewed),
		Report: MarkHandoff(at+5, l.Report), ReviewHead: leancodec.MarkString(at+6, l.ReviewHead),
		ReviewBody: leancodec.MarkString(at+7, l.ReviewBody)}
}

func PutReadInputs(w *leancodec.Writer, i workflow.ReadInputs) {
	w.String(i.Task)
	w.Int64(i.Attempt)
	w.Int64(i.Position)
	w.Int64(i.Entry)
}

func GetReadInputs(r *leancodec.Reader) workflow.ReadInputs {
	return workflow.ReadInputs{Task: r.String(), Attempt: r.Int64(), Position: r.Int64(), Entry: r.Int64()}
}

func MarkReadInputs(at int64, i workflow.ReadInputs) workflow.ReadInputs {
	return workflow.ReadInputs{Task: leancodec.MarkString(at+1, i.Task), Attempt: leancodec.MarkInt64(at+2, i.Attempt),
		Position: leancodec.MarkInt64(at+3, i.Position), Entry: leancodec.MarkInt64(at+4, i.Entry)}
}

func PutJoin(w *leancodec.Writer, j workflow.Join) {
	w.String(j.Task)
	w.Int64(j.Attempt)
	w.String(j.Role)
	w.Int64(j.Place)
	w.String(string(j.Phase))
	w.String(string(j.From))
	w.String(j.Reason)
	w.Bool(j.Carried)
}

func GetJoin(r *leancodec.Reader) workflow.Join {
	return workflow.Join{Task: r.String(), Attempt: r.Int64(), Role: r.String(), Place: r.Int64(),
		Phase: workflow.Phase(r.String()), From: workflow.Phase(r.String()), Reason: r.String(), Carried: r.Bool()}
}

func MarkJoin(at int64, j workflow.Join) workflow.Join {
	return workflow.Join{Task: leancodec.MarkString(at+1, j.Task), Attempt: leancodec.MarkInt64(at+2, j.Attempt),
		Role: leancodec.MarkString(at+3, j.Role), Place: leancodec.MarkInt64(at+4, j.Place),
		Phase: workflow.Phase(leancodec.MarkString(at+5, string(j.Phase))),
		From:  workflow.Phase(leancodec.MarkString(at+6, string(j.From))), Reason: leancodec.MarkString(at+7, j.Reason),
		Carried: leancodec.MarkBool(at+8, j.Carried)}
}

func PutMessage(w *leancodec.Writer, m workflow.Message) {
	w.String(m.To)
	w.String(m.Role)
	w.String(m.Body)
}

func GetMessage(r *leancodec.Reader) workflow.Message {
	return workflow.Message{To: r.String(), Role: r.String(), Body: r.String()}
}

func MarkMessage(at int64, m workflow.Message) workflow.Message {
	return workflow.Message{To: leancodec.MarkString(at+1, m.To), Role: leancodec.MarkString(at+2, m.Role),
		Body: leancodec.MarkString(at+3, m.Body)}
}

func PutReadForward(w *leancodec.Writer, f workflow.ReadForward) {
	w.String(f.Task)
	w.String(f.From)
	w.String(f.To)
}

func GetReadForward(r *leancodec.Reader) workflow.ReadForward {
	return workflow.ReadForward{Task: r.String(), From: r.String(), To: r.String()}
}

func MarkReadForward(at int64, f workflow.ReadForward) workflow.ReadForward {
	return workflow.ReadForward{Task: leancodec.MarkString(at+1, f.Task), From: leancodec.MarkString(at+2, f.From),
		To: leancodec.MarkString(at+3, f.To)}
}

func PutOwe(w *leancodec.Writer, o workflow.Owe) {
	w.String(o.Claim)
	w.String(o.Role)
	w.String(o.Task)
	w.Int64(o.Place)
	w.String(string(o.Phase))
	w.Int64(o.Entry)
	w.Bool(o.MovedBack)
	PutHandoff(w, o.Report)
	w.String(o.Reason)
	PutFailedInput(w, o.Failed)
	w.Bool(o.Resent)
	w.Bool(o.FromAgentWait)
	w.Int64(o.Accepted)
	w.Bool(o.Fresh)
	putAuxiliaryRead(w, o.AuxiliaryRead)
}

func GetOwe(r *leancodec.Reader) workflow.Owe {
	return workflow.Owe{Claim: r.String(), Role: r.String(), Task: r.String(), Place: r.Int64(),
		Phase: workflow.Phase(r.String()), Entry: r.Int64(), MovedBack: r.Bool(), Report: GetHandoff(r),
		Reason: r.String(), Failed: GetFailedInput(r), Resent: r.Bool(), FromAgentWait: r.Bool(), Accepted: r.Int64(),
		Fresh: r.Bool(), AuxiliaryRead: getAuxiliaryRead(r)}
}

func MarkOwe(at int64, o workflow.Owe) workflow.Owe {
	return workflow.Owe{Claim: leancodec.MarkString(at+1, o.Claim), Role: leancodec.MarkString(at+2, o.Role),
		Task: leancodec.MarkString(at+3, o.Task), Place: leancodec.MarkInt64(at+4, o.Place),
		Phase: workflow.Phase(leancodec.MarkString(at+5, string(o.Phase))), Entry: leancodec.MarkInt64(at+6, o.Entry),
		MovedBack: leancodec.MarkBool(at+7, o.MovedBack), Report: MarkHandoff(at+8, o.Report),
		Reason: leancodec.MarkString(at+9, o.Reason), Failed: MarkFailedInput(at+10, o.Failed), Resent: leancodec.MarkBool(at+11, o.Resent),
		FromAgentWait: leancodec.MarkBool(at+12, o.FromAgentWait), Accepted: leancodec.MarkInt64(at+13, o.Accepted),
		Fresh: leancodec.MarkBool(at+14, o.Fresh), AuxiliaryRead: markAuxiliaryRead(at+15, o.AuxiliaryRead)}
}

func putAuxiliaryRead(w *leancodec.Writer, read *workflow.AuxiliaryRead) {
	w.Bool(read != nil)
	if read == nil {
		return
	}
	w.String(read.Head)
	w.Bool(read.Inputs != nil)
	if read.Inputs != nil {
		leancodec.List(w, read.Inputs, PutInput)
	}
}

func getAuxiliaryRead(r *leancodec.Reader) *workflow.AuxiliaryRead {
	if !r.Bool() {
		return nil
	}
	read := &workflow.AuxiliaryRead{Head: r.NonemptyString()}
	if r.Bool() {
		read.Inputs = leancodec.ReadList(r, GetInput)
		if read.Inputs == nil {
			read.Inputs = []workflow.Input{}
		}
	}
	return read
}

func markAuxiliaryRead(at int64, read *workflow.AuxiliaryRead) *workflow.AuxiliaryRead {
	if read == nil {
		return nil
	}
	marked := &workflow.AuxiliaryRead{Head: leancodec.MarkString(at+1, read.Head)}
	if read.Inputs != nil {
		marked.Inputs = leancodec.MarkList(at+2, read.Inputs, MarkInput)
		if marked.Inputs == nil {
			marked.Inputs = []workflow.Input{}
		}
	}
	return marked
}

func PutFailedInput(w *leancodec.Writer, f workflow.FailedInput) {
	w.String(f.Task)
	w.Int64(f.Place)
	w.String(f.Input)
	w.String(f.Head)
	w.String(f.ReviewHead)
	w.String(f.ReviewBody)
	leancodec.List(w, f.Lacking, PutInput)
	w.Bool(f.Unread)
	w.String(f.Moved)
}

func GetFailedInput(r *leancodec.Reader) workflow.FailedInput {
	return workflow.FailedInput{Task: r.String(), Place: r.Int64(), Input: r.String(), Head: r.String(),
		ReviewHead: r.String(), ReviewBody: r.String(), Lacking: leancodec.ReadList(r, GetInput), Unread: r.Bool(),
		Moved: r.String()}
}

func MarkFailedInput(at int64, f workflow.FailedInput) workflow.FailedInput {
	return workflow.FailedInput{Task: leancodec.MarkString(at+1, f.Task), Place: leancodec.MarkInt64(at+2, f.Place),
		Input: leancodec.MarkString(at+3, f.Input), Head: leancodec.MarkString(at+4, f.Head),
		ReviewHead: leancodec.MarkString(at+5, f.ReviewHead), ReviewBody: leancodec.MarkString(at+6, f.ReviewBody),
		Lacking: leancodec.MarkList(at+7, f.Lacking, MarkInput), Unread: leancodec.MarkBool(at+8, f.Unread),
		Moved: leancodec.MarkString(at+9, f.Moved)}
}

func PutHandoff(w *leancodec.Writer, h workflow.Handoff) {
	w.String(h.Word)
	w.Int64(h.Version)
	w.String(h.Role)
	w.String(h.Session)
	w.String(h.Head)
	w.String(h.Verdict)
	w.String(h.Summary)
	w.String(h.Body)
	w.Bool(h.Auxiliary != nil)
	if h.Auxiliary != nil {
		w.String(string(h.Auxiliary.Phase))
		w.String(h.Auxiliary.Record)
	}
	w.String(h.Record)
}

func GetHandoff(r *leancodec.Reader) workflow.Handoff {
	h := workflow.Handoff{Word: r.String(), Version: r.Int64(), Role: r.String(), Session: r.String(),
		Head: r.String(), Verdict: r.String(), Summary: r.String(), Body: r.String()}
	if r.Bool() {
		h.Auxiliary = &workflow.AuxiliaryHandoff{Phase: workflow.Phase(r.String()), Record: r.String()}
	}
	h.Record = r.String()
	return h
}

func MarkHandoff(at int64, h workflow.Handoff) workflow.Handoff {
	var auxiliary *workflow.AuxiliaryHandoff
	if h.Auxiliary != nil {
		auxiliary = &workflow.AuxiliaryHandoff{Phase: workflow.Phase(leancodec.MarkString(at+9, string(h.Auxiliary.Phase))),
			Record: leancodec.MarkString(at+10, h.Auxiliary.Record)}
	}
	return workflow.Handoff{Word: leancodec.MarkString(at+1, h.Word), Version: leancodec.MarkInt64(at+2, h.Version),
		Role: leancodec.MarkString(at+3, h.Role), Session: leancodec.MarkString(at+4, h.Session),
		Head: leancodec.MarkString(at+5, h.Head), Verdict: leancodec.MarkString(at+6, h.Verdict),
		Summary: leancodec.MarkString(at+7, h.Summary), Body: leancodec.MarkString(at+8, h.Body),
		Auxiliary: auxiliary, Record: leancodec.MarkString(at+11, h.Record)}
}

func PutNotice(w *leancodec.Writer, n workflow.Notice) {
	w.String(n.To)
	w.String(n.Kind)
	w.String(n.Task)
	w.Int64(n.Place)
	w.String(n.Why)
	w.String(n.Role)
	w.String(string(n.Phase))
	w.String(n.Summary)
	w.String(n.Verdict)
	w.String(n.Topic)
}

func GetNotice(r *leancodec.Reader) workflow.Notice {
	return workflow.Notice{To: r.String(), Kind: r.String(), Task: r.String(), Place: r.Int64(), Why: r.String(),
		Role: r.String(), Phase: workflow.Phase(r.String()), Summary: r.String(), Verdict: r.String(),
		Topic: r.String()}
}

func MarkNotice(at int64, n workflow.Notice) workflow.Notice {
	return workflow.Notice{To: leancodec.MarkString(at+1, n.To), Kind: leancodec.MarkString(at+2, n.Kind),
		Task: leancodec.MarkString(at+3, n.Task), Place: leancodec.MarkInt64(at+4, n.Place),
		Why: leancodec.MarkString(at+5, n.Why), Role: leancodec.MarkString(at+6, n.Role),
		Phase: workflow.Phase(leancodec.MarkString(at+7, string(n.Phase))), Summary: leancodec.MarkString(at+8, n.Summary),
		Verdict: leancodec.MarkString(at+9, n.Verdict), Topic: leancodec.MarkString(at+10, n.Topic)}
}

func PutRefusal(w *leancodec.Writer, f workflow.Refusal) {
	w.Int64(f.Status)
	w.String(f.Code)
	w.String(f.Words)
	w.Bool(f.Unspent)
}

func GetRefusal(r *leancodec.Reader) workflow.Refusal {
	return workflow.Refusal{Status: r.Int64(), Code: r.String(), Words: r.String(), Unspent: r.Bool()}
}

func MarkRefusal(at int64, f workflow.Refusal) workflow.Refusal {
	return workflow.Refusal{Status: leancodec.MarkInt64(at+1, f.Status), Code: leancodec.MarkString(at+2, f.Code),
		Words: leancodec.MarkString(at+3, f.Words), Unspent: leancodec.MarkBool(at+4, f.Unspent)}
}

// PutAgentOccupant writes a as the copy's AgentOccupant: Task, Place, Agent and ClaimAgent.
func PutAgentOccupant(w *leancodec.Writer, a workflow.AgentOccupant) {
	w.String(a.Task)
	w.Int64(a.Place)
	w.String(a.Agent)
	w.String(a.ClaimAgent)
}

func GetAgentOccupant(r *leancodec.Reader) workflow.AgentOccupant {
	return workflow.AgentOccupant{Task: r.String(), Place: r.Int64(), Agent: r.String(), ClaimAgent: r.String()}
}

func MarkAgentOccupant(p int64, a workflow.AgentOccupant) workflow.AgentOccupant {
	return workflow.AgentOccupant{Task: leancodec.MarkString(p+1, a.Task), Place: leancodec.MarkInt64(p+2, a.Place),
		Agent: leancodec.MarkString(p+3, a.Agent), ClaimAgent: leancodec.MarkString(p+4, a.ClaimAgent)}
}

func PutAgentWaiter(w *leancodec.Writer, a workflow.AgentWaiter) {
	w.Int64(a.Generation)
	w.String(a.Task)
	w.Int64(a.Place)
	w.String(a.Role)
	w.String(a.Claim)
	w.String(a.Agent)
	w.String(a.ClaimAgent)
	w.Int64(int64(a.Since))
	w.Int64(int64(a.Episode))
	PutOwe(w, a.Start)
}

func GetAgentWaiter(r *leancodec.Reader) workflow.AgentWaiter {
	return workflow.AgentWaiter{Generation: r.Int64(), Task: r.String(), Place: r.Int64(), Role: r.String(),
		Claim: r.String(), Agent: r.String(), ClaimAgent: r.String(), Since: core.Time(r.Int64()),
		Episode: core.EffectID(r.Int64()), Start: GetOwe(r)}
}

func MarkAgentWaiter(p int64, a workflow.AgentWaiter) workflow.AgentWaiter {
	return workflow.AgentWaiter{Generation: leancodec.MarkInt64(p+1, a.Generation), Task: leancodec.MarkString(p+2, a.Task),
		Place: leancodec.MarkInt64(p+3, a.Place), Role: leancodec.MarkString(p+4, a.Role),
		Claim: leancodec.MarkString(p+5, a.Claim), Agent: leancodec.MarkString(p+6, a.Agent),
		ClaimAgent: leancodec.MarkString(p+7, a.ClaimAgent), Since: core.Time(leancodec.MarkInt64(p+8, int64(a.Since))),
		Episode: core.EffectID(leancodec.MarkInt64(p+9, int64(a.Episode))), Start: MarkOwe(p+10, a.Start)}
}

func PutAgentWaitIdentity(w *leancodec.Writer, a workflow.AgentWaitIdentity) {
	w.Int64(a.Generation)
	w.Int64(int64(a.Since))
	w.String(a.Agent)
	w.String(a.ClaimAgent)
}

func GetAgentWaitIdentity(r *leancodec.Reader) workflow.AgentWaitIdentity {
	return workflow.AgentWaitIdentity{Generation: r.Int64(), Since: core.Time(r.Int64()), Agent: r.String(), ClaimAgent: r.String()}
}

func MarkAgentWaitIdentity(p int64, a workflow.AgentWaitIdentity) workflow.AgentWaitIdentity {
	return workflow.AgentWaitIdentity{Generation: leancodec.MarkInt64(p+1, a.Generation), Since: core.Time(leancodec.MarkInt64(p+2, int64(a.Since))),
		Agent: leancodec.MarkString(p+3, a.Agent), ClaimAgent: leancodec.MarkString(p+4, a.ClaimAgent)}
}

func putSignOffMark(w *leancodec.Writer, x workflow.SignOffMark) {
	w.String(x.Task)
	w.Int64(x.Place)
	w.Int64(x.Generation)
	w.Int64(int64(x.SignedAt))
	w.String(x.Unproved)
}

func getSignOffMark(r *leancodec.Reader) workflow.SignOffMark {
	return workflow.SignOffMark{Task: r.String(), Place: r.Int64(), Generation: r.Int64(), SignedAt: core.Time(r.Int64()), Unproved: r.String()}
}

func markSignOffMark(at int64, x workflow.SignOffMark) workflow.SignOffMark {
	return workflow.SignOffMark{Task: leancodec.MarkString(at+1, x.Task), Place: leancodec.MarkInt64(at+2, x.Place),
		Generation: leancodec.MarkInt64(at+3, x.Generation), SignedAt: core.Time(leancodec.MarkInt64(at+4, int64(x.SignedAt))),
		Unproved: leancodec.MarkString(at+5, x.Unproved)}
}

func putEntryWorkers(w *leancodec.Writer, x workflow.EntryWorkers) {
	w.String(x.RunningRole)
	w.String(x.LatestRunRole)
	w.String(x.HoldRole)
	w.String(x.ImplementationRole)
	w.String(x.HoldClaim)
	w.String(x.AskedClaim)
	w.String(x.ImplementationClaim)
	w.String(x.MergerClaim)
}

func getEntryWorkers(r *leancodec.Reader) workflow.EntryWorkers {
	return workflow.EntryWorkers{RunningRole: r.String(), LatestRunRole: r.String(), HoldRole: r.String(), ImplementationRole: r.String(),
		HoldClaim: r.String(), AskedClaim: r.String(), ImplementationClaim: r.String(), MergerClaim: r.String()}
}

func markEntryWorkers(at int64, x workflow.EntryWorkers) workflow.EntryWorkers {
	return workflow.EntryWorkers{RunningRole: leancodec.MarkString(at+1, x.RunningRole), LatestRunRole: leancodec.MarkString(at+2, x.LatestRunRole),
		HoldRole: leancodec.MarkString(at+3, x.HoldRole), ImplementationRole: leancodec.MarkString(at+4, x.ImplementationRole),
		HoldClaim: leancodec.MarkString(at+5, x.HoldClaim), AskedClaim: leancodec.MarkString(at+6, x.AskedClaim),
		ImplementationClaim: leancodec.MarkString(at+7, x.ImplementationClaim), MergerClaim: leancodec.MarkString(at+8, x.MergerClaim)}
}

func putEntryReask(w *leancodec.Writer, x workflow.EntryReask) {
	w.Bool(x.Known)
	w.String(x.Task)
	w.Bool(x.Left)
	w.String(string(x.Effective))
	PutPullRequest(w, x.Row)
	w.String(x.RunningRole)
	w.String(x.Recipient)
	w.String(x.AskedClaim)
}

func getEntryReask(r *leancodec.Reader) workflow.EntryReask {
	return workflow.EntryReask{Known: r.Bool(), Task: r.String(), Left: r.Bool(), Effective: workflow.Phase(r.String()),
		Row: GetPullRequest(r), RunningRole: r.String(), Recipient: r.String(), AskedClaim: r.String()}
}

func markEntryReask(at int64, x workflow.EntryReask) workflow.EntryReask {
	return workflow.EntryReask{Known: leancodec.MarkBool(at+1, x.Known), Task: leancodec.MarkString(at+2, x.Task),
		Left: leancodec.MarkBool(at+3, x.Left), Effective: workflow.Phase(leancodec.MarkString(at+4, string(x.Effective))),
		Row: MarkPullRequest(at+5, x.Row), RunningRole: leancodec.MarkString(at+6, x.RunningRole),
		Recipient: leancodec.MarkString(at+7, x.Recipient), AskedClaim: leancodec.MarkString(at+8, x.AskedClaim)}
}

func putEntryApplied(w *leancodec.Writer, x workflow.EntryApplied) {
	w.Int64(x.Generation)
	w.String(x.Task)
	w.Int64(x.Place)
	w.String(string(x.Kind))
}

func getEntryApplied(r *leancodec.Reader) workflow.EntryApplied {
	return workflow.EntryApplied{Generation: r.Int64(), Task: r.String(), Place: r.Int64(), Kind: workflow.EntryKind(r.String())}
}

func markEntryApplied(at int64, x workflow.EntryApplied) workflow.EntryApplied {
	return workflow.EntryApplied{Generation: leancodec.MarkInt64(at+1, x.Generation), Task: leancodec.MarkString(at+2, x.Task),
		Place: leancodec.MarkInt64(at+3, x.Place), Kind: workflow.EntryKind(leancodec.MarkString(at+4, string(x.Kind)))}
}

func putEntryRetro(w *leancodec.Writer, x workflow.RetroBesideMerge) {
	w.String(x.Task)
	w.Int64(x.Place)
	w.Int64(x.Generation)
}

func getEntryRetro(r *leancodec.Reader) workflow.RetroBesideMerge {
	return workflow.RetroBesideMerge{Task: r.String(), Place: r.Int64(), Generation: r.Int64()}
}

func markEntryRetro(at int64, x workflow.RetroBesideMerge) workflow.RetroBesideMerge {
	return workflow.RetroBesideMerge{Task: leancodec.MarkString(at+1, x.Task), Place: leancodec.MarkInt64(at+2, x.Place),
		Generation: leancodec.MarkInt64(at+3, x.Generation)}
}

func putEntryCredit(w *leancodec.Writer, x workflow.SignOffCredit) {
	w.Bool(x.Proved)
	w.String(x.Unproved)
}

func getEntryCredit(r *leancodec.Reader) workflow.SignOffCredit {
	return workflow.SignOffCredit{Proved: r.Bool(), Unproved: r.String()}
}

func markEntryCredit(at int64, x workflow.SignOffCredit) workflow.SignOffCredit {
	return workflow.SignOffCredit{Proved: leancodec.MarkBool(at+1, x.Proved), Unproved: leancodec.MarkString(at+2, x.Unproved)}
}

func putMergeForwardOp(w *leancodec.Writer, x workflow.MergeForwardOp) {
	w.String(string(x.Kind))
	PutPullRequestKey(w, x.Row)
	w.String(x.Head)
	w.String(x.Role)
	w.String(string(x.Phase))
	w.Bool(x.Own)
	w.String(x.Why)
	w.String(x.Recipient)
	w.String(x.ReplacedRole)
}

func getMergeForwardOp(r *leancodec.Reader) workflow.MergeForwardOp {
	return workflow.MergeForwardOp{Kind: workflow.MergeForwardOpKind(r.String()), Row: GetPullRequestKey(r),
		Head: r.String(), Role: r.String(), Phase: workflow.Phase(r.String()), Own: r.Bool(), Why: r.String(),
		Recipient: r.String(), ReplacedRole: r.String()}
}

func markMergeForwardOp(at int64, x workflow.MergeForwardOp) workflow.MergeForwardOp {
	return workflow.MergeForwardOp{Kind: workflow.MergeForwardOpKind(leancodec.MarkString(at+1, string(x.Kind))),
		Row: MarkPullRequestKey(at+2, x.Row), Head: leancodec.MarkString(at+3, x.Head), Role: leancodec.MarkString(at+4, x.Role),
		Phase: workflow.Phase(leancodec.MarkString(at+5, string(x.Phase))), Own: leancodec.MarkBool(at+6, x.Own),
		Why: leancodec.MarkString(at+7, x.Why), Recipient: leancodec.MarkString(at+8, x.Recipient),
		ReplacedRole: leancodec.MarkString(at+9, x.ReplacedRole)}
}
