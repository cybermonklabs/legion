import Cores.Workflow.Review

/-! Sign-off, retro and merge-forward decisions at an entry (`workflow/entry*.go`). -/

namespace Workflow

def keepSignOffMark (st : Stepping) (t : Task) : Stepping := Id.run do
  let mark : SignOffMark := ⟨t.id, t.«at», st.s.generation, st.«at», ""⟩
  let before := fun (a : SignOffMark) => compare (a.task, a.place) (mark.task, mark.place) == .lt
  let earlier := st.s.signOffs.takeWhile before
  let tail := st.s.signOffs.drop earlier.length
  match tail with
  | a :: rest =>
    if a.task == mark.task && a.place == mark.place then
      let mark := if a.generation == mark.generation then { mark with signedAt := a.signedAt } else mark
      return { st with s.signOffs := earlier ++ mark :: rest }
    return { st with s.signOffs := earlier ++ mark :: tail }
  | [] => return { st with s.signOffs := earlier ++ [mark] }

def clearAcceptanceMark (st : Stepping) (task : String) (place : Int64) (role : String) : SignOffMark × Stepping :=
  let (mark, s) := dropSignOffMark st.s task place
  let rows := s.rows.map fun row =>
    if row.task == task && row.place == place && row.role == role then { row with completed := 0 } else row
  (mark, { st with s := { s with rows } })

def enterMerge (st : Stepping) (t : Task) (startsMerger : Bool) : Stepping × Task × SignOffCredit × RetroBesideMerge := Id.run do
  let (step, found) := stepAt t t.«at»
  if !found || step.phase != Merging then return (st, t, default, default)
  let mut st := st
  let mut credit : SignOffCredit := default
  let before := (t.line.take (t.«at» - 1).toNatClampNeg).zipIdx
  if let some (accept, i) := before.reverse.find? (fun (step, _) => step.phase == Accepting) then
    let (mark, next) := clearAcceptanceMark st t.id (Int64.ofNat (i + 1)) accept.role
    st := next
    if startsMerger && mark.place != 0 && mark.generation == st.s.generation then
      credit := ⟨mark.unproved == "", mark.unproved⟩
  if t.retroOpened || t.line.any (·.phase == Retro) then return (st, t, credit, default)
  return (st, { t with retroOpened := true }, credit, ⟨t.id, t.«at», st.s.generation⟩)

def keepEntryRetro (st : Stepping) (t : Task) (retro : RetroBesideMerge) : Stepping :=
  if retro.place == 0 then st else
    { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1 t }

/-- Apply entry selection to the standing the caller already wrote, without emitting effects. -/
def selectMergeEntry (s : State) (task : String) (startsMerger : Bool) :
    State × SignOffCredit × RetroBesideMerge :=
  let (t, found) := taskOf s.tasks task
  if !found then (s, default, default)
  else
    let (st, t, credit, retro) := enterMerge { s, effects := [], «at» := 0 } t startsMerger
    ((keepEntryRetro st t retro).s, credit, retro)

def openEntryRetro (st : Stepping) (retro : RetroBesideMerge) : Stepping :=
  if retro.place == 0 then st else
    (emit st { (default : Effect) with kind := EffectRetroBesideMerge, retro,
      step := { (default : StepRecord) with task := retro.task, place := retro.place } }).2

def creditMergeStart (st : Stepping) (t : Task) : Stepping × Task × RetroBesideMerge :=
  let (st, t, credit, retro) := enterMerge st t true
  let st := if credit.proved || credit.unproved != "" then
    (emit st { (default : Effect) with kind := EffectSignOffCredit, credit,
      step := { (default : StepRecord) with task := t.id, place := t.«at» } }).2 else st
  (st, t, retro)

def forwardAsked (mf : MergeForward) : String := if mf.role == "" then Implementer else mf.role

def openEntryForward (pr : PullRequest) : Bool :=
  pr.state == PullRequestOpen && pr.mergeForward.head != "" && pr.mergeForward.head == pr.head &&
    pr.mergeForward.landed == ""

def entryForwardOwed (mf : MergeForward) (phase : Phase) (worker : String) : Bool :=
  if mf.withdrawn then false else if forwardAsked mf == Merger then phase == Merging
  else if mf.own then phase == mf.phase && worker == forwardAsked mf else true

private def openAgentAsk (pr : PullRequest) : Bool :=
  openEntryForward pr && !pr.mergeForward.withdrawn && forwardAsked pr.mergeForward != Merger

private def entryForwardReason (line : List LineStep) (phase : Phase) : String :=
  if phase == Merging then "merge-next" else if phase == Retro then "" else
    if phase == Accepting && ((line.reverse.find? (fun s => s.phase != Merging && s.phase != Retro)).getD default).phase == Accepting
    then "" else "base-rules-unread"

private def forwardOp (pr : PullRequest) (phase : Phase) (kind role : String) : MergeForwardOp :=
  { (default : MergeForwardOp) with kind, row := ⟨pr.repo, pr.number⟩, head := pr.head, role, phase }

private def withdrawEntry (s : State) (pr : PullRequest) (phase : Phase) (ops : List MergeForwardOp) :
    PullRequest × List MergeForwardOp :=
  if !s.lingers && openAgentAsk pr then
    ({ pr with mergeForward.withdrawn := true }, ops ++ [forwardOp pr phase "withdraw" (forwardAsked pr.mergeForward)])
  else (pr, ops)

private def conflictAtEntry (pr : PullRequest) : Bool := pr.conflictingHead != "" && pr.conflictingHead == pr.head

private def owesEntry (pr : PullRequest) (phase : Phase) (worker : String) : Bool :=
  openEntryForward pr && entryForwardOwed pr.mergeForward phase worker

private def tellEntry (s : State) (pr : PullRequest) (phase : Phase) (ops : List MergeForwardOp) : List MergeForwardOp :=
  if !s.lingers && !s.outOfWorkflow && pr.state == PullRequestOpen && conflictAtEntry pr &&
      !owesEntry pr phase s.entryWorkers.runningRole then ops ++ [forwardOp pr phase "tell" ""] else ops

private def holdEntry (s : State) (pr : PullRequest) (phase : Phase) (role claim : String)
    (ops : List MergeForwardOp) : List MergeForwardOp :=
  let w := s.entryWorkers
  if !s.lingers && w.holdRole != "" && w.holdRole != role && (w.holdClaim == "" || w.holdClaim != claim) then
    ops ++ [forwardOp pr phase "hold" w.holdRole] else ops

private def entryForwardOps (s : State) (e : EntryApplied) : List MergeForwardOp := Id.run do
  let (t, known) := taskOf s.tasks e.task
  let mut pr := s.entryPullRequest
  let (place, valid) := stepAt t e.place
  if s.generation != e.generation || !known || t.«at» != e.place || !valid || pr.number == 0 ||
      t.state == TaskDone || t.state == TaskVerifying ||
      e.kind == "held_release" && t.line.any (·.phase == Retro) then return []
  let current := s.entryCurrentPhase
  let effective := s.entryEffectivePhase
  let w := s.entryWorkers
  let implementation := place.implements && effective == place.phase
  let mut ops : List MergeForwardOp := []
  if openAgentAsk pr && !t.line.any (fun step => step.implements && step.role == forwardAsked pr.mergeForward) then
    let (next, nextOps) := withdrawEntry s pr effective ops
    pr := next
    ops := nextOps
  if implementation && current == effective then
    if pr.mergeForward.head != "" || s.entryForwardReadPresent then
      ops := ops ++ [forwardOp pr effective "drop" ""]
      pr := { pr with mergeForward := default }
    ops := tellEntry s pr effective ops
  else if effective == Testing || effective == Reviewing then
    let (next, nextOps) := withdrawEntry s pr effective ops
    ops := tellEntry s next effective nextOps
  else if owesEntry pr effective w.runningRole then
    let r := s.entryReask
    if !s.lingers && !s.outOfWorkflow && forwardAsked pr.mergeForward == Merger && r.known && !r.left && r.task == e.task &&
        owesEntry r.row r.effective r.runningRole &&
        (forwardAsked r.row.mergeForward == Merger || r.recipient != "" && r.recipient == r.askedClaim) then
      ops := ops ++ [{ forwardOp r.row r.effective "reask" (forwardAsked r.row.mergeForward) with recipient := r.recipient }]
    if owesEntry pr effective w.latestRunRole then
      ops := holdEntry s pr effective (forwardAsked pr.mergeForward) w.askedClaim ops
  else
    let why := entryForwardReason t.line effective
    if !s.lingers && why != "" && pr.state == PullRequestOpen && effective == place.phase && conflictAtEntry pr &&
        (openEntryForward pr || effective == Merging) && !owesEntry pr effective w.latestRunRole &&
        (t.line.take e.place.toNatClampNeg).any (·.implements) then
      let (role, recipient) := if effective == Merging then (Merger, w.mergerClaim) else (w.implementationRole, w.implementationClaim)
      let replaced := if role == Merger && openAgentAsk pr then forwardAsked pr.mergeForward else ""
      pr := { pr with mergeForward := { (default : MergeForward) with head := pr.head, role, phase := effective, own := implementation } }
      ops := ops ++ [{ forwardOp pr effective "ask" role with own := implementation, why, replacedRole := replaced }]
      if !implementation then ops := holdEntry s pr effective role recipient ops
    if !owesEntry pr effective w.runningRole then
      let (next, nextOps) := withdrawEntry s pr effective ops
      pr := next
      ops := nextOps
    ops := tellEntry s pr effective ops
  return ops

def entryApplied (s : State) (at_ : Core.Time) (e : EntryApplied) : State × List Effect :=
  match entryForwardOps s e with
  | [] => (s, [])
  | op :: ops =>
    let st := (emit { s, effects := [], «at» := at_ } { (default : Effect) with
      kind := EffectMergeForward, forwardOps := op :: ops
      step := { (default : StepRecord) with task := e.task, place := e.place } }).2
    (st.s, st.effects)

/-- The observed entry only emits merge-forward work; it never changes task standing. -/
theorem entryApplied_frame (s : State) (at_ : Core.Time) (e : EntryApplied) :
    (entryApplied s at_ e).1 = { s with lastEffect := (entryApplied s at_ e).1.lastEffect } := by
  unfold entryApplied
  split <;> rfl

example :
    let mark : SignOffMark := ⟨"a", 1, 3, 100, ""⟩
    let other := { mark with place := 2 }
    let st : Stepping := { (default : Stepping) with s.signOffs := [mark, other] }
    let t : Task := { (default : Task) with id := "a" }
    let step : LineStep := { (default : LineStep) with phase := Accepting }
    (clearAcceptanceMark st "a" 1 Architect).2.s.signOffs = [other] ∧
      (clearRejoinedRound st t 1 step).s.signOffs = [other] ∧
      (clearRejoinedRound st t 3 step).s.signOffs = [mark, other] ∧
      (clearRejoinedRound st t 1 { step with phase := Reviewing }).s.signOffs = [mark, other] := by
  decide +kernel

end Workflow
