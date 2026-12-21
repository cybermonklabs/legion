import Cores.Close.Strings

/-!
# `Close.Wait`: the check rules of `record.CloseWaitOf`, and the judge before the five rules

The copy of `internal/record/close_wait.go`'s check rules, which the close's judge
`Rules.closeWaitOf` reads unchanged: `CheckMerge`, `basisRepository`, `CloseCheckOf`,
`liveWaitsForResult`, `checkAtNewestMerge`, `mergeBranchBasis`, `AfterMergeBasis`'s answer,
`checkAtMergeHead`, `subjectAtHead`, `productionTerm` (over the checks `Rules` assesses),
`ProductionCheck.CountsFor`, `ProductionCheckState`, `UnapprovedChecks` and `sameCheckBlock`, each
a definition of the same name. `closeWaitOf`, `freshAnswer` and `CloseWait.done` are the judge
before the five rules, which `Close.RuleCases` and `Faults/RuleFaults` set beside the ruled one.
A Go loop that returns at its first match is a `find?`, and
one that appends is a `filterMap`, in the order Go walks. `checkAtMergeHead` and
`checkAtNewestMerge` are split in two: `readAtMergeHead` and `readAtNewestMerge` answer the block
whose Dispatch answer decides the check (none where Go answers `CheckWait{}`), and `waitOf` is
`CloseCheckOf` of it, so the proofs can say which answer a counted check passed by.
-/

namespace Close

/-- `record.Merge{}`: no merge, at Go's zero time. -/
def Merge.zero : Merge := ⟨0, "", "", "", "", Time.zero⟩

namespace CloseFacts

variable (f : CloseFacts)

/-- One merge of `CheckMerge`'s walk of `Merges` for the check repository `scope`: `none` once a
merge time it compares is unknown, which supplies no authority. -/
def newerMerge (scope : String) : Option Merge → Merge → Option Merge
  | none, _ => none
  | some newest, m =>
    if !same f.renames scope m.repo || (m.number == newest.number && same f.renames m.repo newest.repo) then
      some newest
    else if newest.merged && (newest.mergedAt.isZero || m.mergedAt.isZero) then none
    else if !newest.merged || m.mergedAt.after newest.mergedAt ||
        (m.mergedAt == newest.mergedAt && newest.number < m.number) then some m
    else some newest

/-- `CloseFacts.CheckMerge`: the merge a check must prove, and whether one is known. -/
def checkMerge (check : CheckBlock) : Merge × Bool :=
  let scope := trimSpace check.ciRepo
  if scope == "" then (f.merge, true)
  else
    let scope := repositoryName scope
    if !parses scope then (Merge.zero, false)
    else
      let start := if same f.renames scope f.merge.repo then f.merge else Merge.zero
      match f.merges.foldl (f.newerMerge scope) (some start) with
      | none => (Merge.zero, false)
      | some newest => (newest, newest.merged)

/-- `CloseFacts.basisRepository`. -/
def basisRepository (basis : CheckBasis) : String := if basis.repo == "" then f.repo else basis.repo

end CloseFacts

/-- `liveWaitsForResult`. -/
def liveWaitsForResult (reason : String) : Bool :=
  reason == ReasonProgramNotNamed || reason == ReasonNoDeploy || reason == ReasonDeployNotMerged ||
    reason == ReasonNoResultFromDeploy

/-- `CloseCheckOf`. -/
def closeCheckOf (check : CheckBlock) : CheckWait :=
  let s := check.passStands
  let w : CheckWait := ⟨check.blockID, CheckStateUnknown, s.answer, s.reason, "", ""⟩
  if s.answer == PassStandsYes then { w with state := CheckStatePass }
  else if s.answer == PassStandsNo && s.reason == ReasonFail then
    { w with state := CheckStateFail, commit := s.commit, result := s.results.head?.getD "" }
  else if (s.answer == PassStandsNo && s.reason == ReasonNoResult) ||
      (s.answer == PassStandsUnknown && liveWaitsForResult s.reason) then
    { w with state := CheckStateNoResult }
  else w

/-- `record.CheckWait{}`. -/
def CheckWait.none : CheckWait := ⟨"", "", "", "", "", ""⟩

namespace CloseFacts

variable (f : CloseFacts)

/-- `freshAnswer`: the newest read's answer where the read answered, began after the issue's newest
entry into verifying, and its answer decodes. -/
def freshAnswer : Option CheckReadAnswer :=
  match f.read with
  | none => none
  | some r => if r.failure != "" || !r.readAt.after f.entered then none else r.answer

/-- `mergeBranchBasis`: the first branch basis of the check's merge's repository, on the merge's
base where `onBase`. -/
def mergeBranchBasis (check : CheckBlock) (onBase : Bool) : Option CheckBasis :=
  let (merge, known) := f.checkMerge check
  if !known || merge.repo == "" || merge.base == "" || merge.sha == "" then none
  else
    check.comparedWith.find? fun basis =>
      basis.kind == BasisBranch && same f.renames (f.basisRepository basis) merge.repo &&
        (!onBase || basis.branch == merge.base)

/-- Whether `AfterMergeBasis` counts the check: an after_merge check whose basis names the recorded
merge, or whose basis merge daemon-collected ancestry binds to it. -/
def afterMergeCounts (check : CheckBlock) (ancestry : List MergeAncestry) : Bool :=
  if check.when != CheckAfterMerge then false
  else
    match f.mergeBranchBasis check true with
    | none => false
    | some basis =>
      if basis.mergeCommit == "" then false
      else
        let merge := (f.checkMerge check).1
        sameCommit basis.mergeCommit merge.sha ||
          ancestry.any fun proof =>
            same f.renames proof.repo merge.repo && proof.base == merge.base &&
              sameCommit proof.recordedMerge merge.sha && sameCommit proof.basisMerge basis.mergeCommit

/-- `subjectAtHead`. -/
def subjectAtHead (check : CheckBlock) (merge : Merge) : Option PassStandsSubject :=
  check.passStands.subjects.find? fun subject =>
    sameCommit subject.basis.commit merge.head && same f.renames (f.basisRepository subject.basis) merge.repo

/-- The check with its state at one of its subjects, as `checkAtMergeHead`'s `atSubject` reads it:
the subject's answer, reason and results, and its basis's commit. -/
def _root_.Close.CheckBlock.atSubject (check : CheckBlock) (subject : PassStandsSubject) : CheckBlock :=
  { check with passStands := ⟨subject.answer, subject.reason, [], subject.results, subject.basis.commit⟩ }

/-- The check as `checkAtMergeHead` reads it: the block whose Dispatch answer decides the check
(the check itself, the check at its subject, or the diagnostic read's block), and whether a read
holds the head it is read at. `none` is Go's `CheckWait{}`. -/
def readAtMergeHead (check : CheckBlock) (atMergeHead : Option (List CheckBlock)) : Option CheckBlock × Bool :=
  match f.checkMerge check with
  | (merge, known) =>
    if !known || merge.head == "" then (none, false)
    else if check.passStands.reason == ReasonNotYetDue ||
        (check.passStands.answer == PassStandsUnknown && check.passStands.reason == ReasonReadFailed) then
      (some check, true)
    else if !check.branches.isEmpty && check.passStands.subjects.any (fun subject => !subject.basis.merged) then
      (none, false)
    else
      match f.subjectAtHead check merge with
      | some subject => (some (check.atSubject subject), true)
      | none =>
        if check.branches.isEmpty then
          match atMergeHead with
          | none => (none, false)
          | some reads =>
            if !sameCommit merge.head f.merge.head || !same f.renames merge.repo f.merge.repo then (none, false)
            else
              match reads.find? (fun read => read.blockID == check.blockID && read.when == CheckBeforeMerge &&
                  read.comparedWith.any (fun basis => basis.kind == BasisNamed && sameCommit basis.commit merge.head)) with
              | some read => (some read, true)
              | none => (none, false)
        else
          match check.passStands.subjects with
          | [] => (some check, true)
          | subject :: _ =>
            if trimSpace check.ciRepo != "" && !same f.renames (f.basisRepository subject.basis) merge.repo then
              (none, false)
            else (some (check.atSubject subject), true)

/-- The check as `checkAtNewestMerge` reads it, by the check's class: the block whose Dispatch
answer decides it, and whether the read holds the issue's newest merge for it. -/
def readAtNewestMerge (check : CheckBlock) (answer : CheckReadAnswer) : Option CheckBlock × Bool :=
  if check.when == CheckAfterMerge then (some check, f.afterMergeCounts check answer.mergeAncestry)
  else if check.when == CheckDefaultBranch then
    match f.mergeBranchBasis check false with
    | none => (none, false)
    | some basis =>
      let merge := (f.checkMerge check).1
      if basis.branch == merge.base then (some check, sameCommit basis.mergeCommit merge.sha)
      else (some check, true)
  else if check.when == CheckBeforeMerge then f.readAtMergeHead check answer.atMergeHead
  else (none, false)

end CloseFacts

/-- `CloseCheckOf` of the block a read decides by, and `CheckWait{}` for none. -/
def waitOf : Option CheckBlock → CheckWait
  | none => CheckWait.none
  | some check => closeCheckOf check

namespace CloseFacts

variable (f : CloseFacts)

/-- `checkAtMergeHead`. -/
def checkAtMergeHead (check : CheckBlock) (atMergeHead : Option (List CheckBlock)) : CheckWait × Bool :=
  let read := f.readAtMergeHead check atMergeHead
  (waitOf read.1, read.2)

/-- `checkAtNewestMerge`: the check as the close reads it, and whether the read holds the issue's
newest merge for it. -/
def checkAtNewestMerge (check : CheckBlock) (answer : CheckReadAnswer) : CheckWait × Bool :=
  let read := f.readAtNewestMerge check answer
  (waitOf read.1, read.2)

end CloseFacts

/-- `ProductionCheck.OfMerge`. -/
def ProductionCheck.ofMerge (c : ProductionCheck) (merge : Merge) : Bool :=
  if c.mergeSHA != "" && merge.sha != "" then sameCommit c.mergeSHA merge.sha
  else c.mergeSHA == merge.sha && c.number == merge.number

/-- `ProductionCheck.CountsFor`. -/
def ProductionCheck.countsFor (c : ProductionCheck) (generation : UInt64) (merge : Merge) : Bool :=
  c.generation != 0 && c.generation == generation && c.ofMerge merge

/-- `ProductionCheckState`: how a check holds the close, or "" once it passes. -/
def productionCheckState (c : ProductionCheck) : String :=
  if c.closedAt.isNone then ProductionOpen
  else if c.outcome == CheckRecorded then ""
  else if c.outcome == CheckDefect then ProductionDefect
  else ProductionNotRun

/-- `productionTerm`: the first state that holds among the checks of the generation, once a check
of the newest merge is among them. -/
def productionTerm (f : CloseFacts) : String :=
  if !f.productionOn then ""
  else
    let ofGeneration := f.production.filter fun c => c.generation != 0 && c.generation == f.generation
    if !ofGeneration.any (fun c => c.countsFor f.generation f.merge) then
      if f.openChange then ProductionAwaitingChange else ProductionOpening
    else ((ofGeneration.map productionCheckState).find? (· != "")).getD ""

/-- A name's value in a block's attributes. -/
def attributeValue (attributes : List Attribute) (name : String) : Option String :=
  (attributes.find? (·.name == name)).map (·.value)

/-- `sameCheckBlock`. -/
def sameCheckBlock (approved now : DocumentBlock) : Bool :=
  approved.text == now.text &&
    approved.attributes.all (fun a => attributeValue now.attributes a.name == some a.value) &&
    now.attributes.all (fun a => (attributeValue approved.attributes a.name).isSome ||
      a.name == CheckSubjectAttribute || a.name == CheckProgramAttribute)

/-- The current version's check block of `id`, as Go's map keyed by id keeps it: the last. -/
def currentCheck (current : List DocumentBlock) (id : String) : Option DocumentBlock :=
  (current.filter fun b => b.type == CheckBlockType && b.id == id).getLast?

/-- `UnapprovedChecks`. -/
def unapprovedChecks : Option CheckApproval → List String
  | none => []
  | some approval =>
    if approval.version == 0 then []
    else
      approval.approved.filterMap fun approved =>
        if approved.type != CheckBlockType then none
        else
          match currentCheck approval.current approved.id with
          | some now => if sameCheckBlock approved now then none else some approved.id
          | none => some approved.id

/-- `unapprovedSince`. -/
def unapprovedSince (approval : Option CheckApproval) : Bool := !(unapprovedChecks approval).isEmpty

/-- The ids `CloseWaitOf` lists as defects: each open row that is no check's reason, no production
check's reason and no request. -/
def defectIds (defects : List Defect) : List String :=
  defects.filterMap fun d =>
    if !d.isOpen || d.kind == DefectKindCheck || d.kind == DefectKindProduction || d.kind == DefectKindRequest then none
    else some (toString d.id.toInt)

/-- The ids `CloseWaitOf` lists as requests: each open request. -/
def requestIds (defects : List Defect) : List String :=
  defects.filterMap fun d =>
    if !d.isOpen || d.kind == DefectKindCheck || d.kind == DefectKindProduction then none
    else if d.kind == DefectKindRequest then some (toString d.id.toInt)
    else none

/-- The checks of a fresh answer that count and do not pass, in the answer's order. -/
def CloseFacts.waitingChecks (f : CloseFacts) (answer : CheckReadAnswer) : List CheckWait :=
  answer.results.filterMap fun check =>
    let (state, fresh) := f.checkAtNewestMerge check answer
    if fresh && state.state != CheckStatePass then some state else none

/-- Whether a check of a fresh answer does not count for the newest merge. -/
def CloseFacts.unreadCheck (f : CloseFacts) (answer : CheckReadAnswer) : Bool :=
  answer.results.any fun check => !(f.checkAtNewestMerge check answer).2

/-- `CloseWaitOf`: what the close waits for, from the facts the workflow read. -/
def closeWaitOf (f : CloseFacts) : CloseWait :=
  let wait : CloseWait :=
    { beneath := f.beneath, openChildren := f.openChildren, pullRequests := f.pullRequests, checks := [],
      unapproved := false, unread := false, production := productionTerm f, defects := defectIds f.defects,
      requests := requestIds f.defects, openChange := f.openChange }
  match f.freshAnswer with
  | none => { wait with unread := true }
  | some answer =>
    { wait with checks := f.waitingChecks answer, unread := f.unreadCheck answer,
                unapproved := unapprovedSince answer.approval }

/-- `CloseWait.Done`: the close waits for nothing. -/
def CloseWait.done (w : CloseWait) : Bool :=
  w.beneath.isEmpty && w.openChildren.isEmpty && w.pullRequests.isEmpty && w.checks.isEmpty &&
    !w.unapproved && !w.unread && w.production == "" && w.defects.isEmpty && w.requests.isEmpty &&
    !w.openChange

end Close
