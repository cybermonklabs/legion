import Cores.Close.Guarantee

/-!
# `Close.Rules`: the close's judge, with the five rules over the judge before them

`Rules.closeWaitOf` over `Rules.Facts` is `record.CloseWaitOf`: the comparison holds it to the Go
(`Close.Link`, Go's `internal/record/leancopy`), and guarantee 7b is proved over it
(`Close.RulesGuarantee`). `closeWaitOf` (`Close.Wait`) is the judge before the five rules, whose
check rules this judge reads unchanged; `Close.RuleCases` shows its answer beside the ruled one.
Each rule is named by its row of the assumption ledger:

- CL-1: an approved check block, still current, with no check of its id in the answer holds the
  close (`Wait.unlisted`). Dispatch's reader contract is checked, not assumed.
- CL-5: a stored answer that is JSON `null` is unread, as an empty or undecodable one is.
- CL-18/20: a read counts only where the entry into verifying is stamped (not zero) in the issue's
  generation, the read is of that generation, and it began after the entry. The engine stamps no
  entry at its boot: the store migration `20261218183712_close_entry_generation` writes the entries
  of the rows an earlier release stored once (`Migrated`), and the engine loads each issue in
  verifying or on a next change with an entry of its current generation (`Loaded`, the loader
  contract).
- CL-24: the production term reads every production check of the generation, and leaves out only
  an assessment a corrective merge replaced, by `ProductionCheck.ReplacedAssessment`'s rule.
- CL-27: every open defect row holds the close, but a check row whose check the answer lists,
  counted and passing, and a production row while production checking is on and its term is
  empty.

`Facts.copyFacts` is the facts as the engine gave them to the judge before the rules: replaced
assessments filtered out before the judge, a `null` answer decoded as an empty one, and no
generation or check of a defect read. The faults under `Faults/Rule*` plant that behaviour of each
rule in the ruled judge.
-/

namespace Close.Rules

open Close

/-- A stored answer as the judge reads it: none stored (or one that does not decode), JSON `null`,
or a decoded answer. -/
inductive Answer where
  | absent
  | null
  | decoded (answer : CheckReadAnswer)
  deriving DecidableEq, Repr

/-- `record.CheckRead`, with its generation. -/
structure Read where
  generation : UInt64
  readAt : Time
  failure : String
  answer : Answer
  deriving DecidableEq, Repr

/-- `record.ProductionCheck`, with the fields `ReplacedAssessment` reads. -/
structure ProductionCheck where
  repo : String
  number : Int64
  mergeSHA : String
  closedAt : Option Time
  outcome : String
  generation : UInt64
  relookSeq : Int64
  deriving DecidableEq, Repr

/-- `record.Defect`, with the check a check row names. -/
structure Defect where
  id : Int64
  kind : String
  check : String
  mergedAt : Option Time
  withdrawnAt : Option Time
  deriving DecidableEq, Repr

def Defect.isOpen (d : Defect) : Bool := d.withdrawnAt.isNone && d.mergedAt.isNone

/-- A task of the issue's plan in force whose passed head no merged head of the issue holds: the task's id and that
head. LEGION's decision of 2026-12-18 15:49Z (INFRA-3570, on ProgressProof's `mainGate`): the issue is never closed over
such a head, since a close over it loses work (R16, "no work is lost"); it moves on to a next change whose input is
that head (R22), and the architect plans it. -/
structure UnmergedHead where
  task : String
  head : String
  deriving DecidableEq, Repr

/-- The facts of the ruled judge: `record.CloseFacts`, with the generation the entry was stamped
in, the merge the issue's newest next change follows (`Issue.NextChangeFollows` and its
repository), and each task's passed head that no merged head holds (`unmerged`). -/
structure Facts where
  repo : String
  merge : Merge
  merges : List Merge
  renames : List Rename
  entered : Time
  enteredGeneration : UInt64
  beneath : List String
  openChildren : List String
  pullRequests : List HeldPullRequest
  read : Option Read
  generation : UInt64
  production : List ProductionCheck
  productionOn : Bool
  defects : List Defect
  openChange : Bool
  followsNumber : Int64
  followsRepo : String
  /-- The missing block ids (`Wait.unlisted`) the owner was already told of, as the stored wait
  keeps them (`Wait.told`). -/
  told : List String
  /-- Each task of the plan in force whose passed head is an ancestor of no merged head of the issue, in plan order:
  the loader's input (`record.CloseFacts.Unmerged`, which no Go reads yet). -/
  unmerged : List UnmergedHead
  deriving DecidableEq, Repr

/-- The ruled wait: `record.CloseWait` with the approved checks the answer does not list, and each task's passed head
that no merged head holds. -/
structure Wait where
  beneath : List String
  openChildren : List String
  pullRequests : List HeldPullRequest
  checks : List CheckWait
  unlisted : List String
  unapproved : Bool
  unread : Bool
  production : String
  defects : List String
  requests : List String
  openChange : Bool
  /-- The missing block ids the owner is to be told of now: each one missing that was not told. -/
  tell : List String
  /-- The told mark the wait stores: each block id still missing, told now or before. -/
  told : List String
  /-- Each task's passed head that no merged head holds: the close holds on it, and the next change carries it. -/
  unmerged : List UnmergedHead
  deriving DecidableEq, Repr

def Wait.done (w : Wait) : Bool :=
  w.beneath.isEmpty && w.openChildren.isEmpty && w.pullRequests.isEmpty && w.checks.isEmpty &&
    w.unlisted.isEmpty && !w.unapproved && !w.unread && w.production == "" && w.defects.isEmpty &&
    w.requests.isEmpty && !w.openChange && w.unmerged.isEmpty

namespace Facts

variable (f : Facts)

/-- The facts the copy's check rules read: the repository, the merges and the renames. -/
def checking : CloseFacts :=
  ⟨f.repo, f.merge, f.merges, f.renames, f.entered, [], [], [], none, f.generation, [], false, [], false⟩

/-- `Issue.nextChangeFollows`: the merge the issue's newest next change follows, by number and
repository. -/
def follows (repo : String) (number : Int64) : Bool :=
  f.followsNumber != 0 && number == f.followsNumber && equalFold repo f.followsRepo

/-- `ProductionCheck.ReplacedAssessment`: a result-triggered assessment of the merge a next change
followed, after the generation merged another pull request. -/
def replaced (c : ProductionCheck) : Bool :=
  c.generation != 0 && c.generation == f.generation && 0 < c.relookSeq && f.follows c.repo c.number &&
    f.merge.number != 0 && !f.follows f.merge.repo f.merge.number

/-- CL-5 and CL-18/20: the read's answer where it counts. -/
def fresh : Option CheckReadAnswer :=
  match f.read with
  | none => none
  | some r =>
    if r.failure != "" || !r.readAt.after f.entered || f.entered.isZero || f.enteredGeneration != f.generation ||
        r.generation != f.generation then none
    else match r.answer with
      | .decoded a => some a
      | _ => none

/-- The copy's production check of a ruled one. -/
def copyCheck (c : ProductionCheck) : Close.ProductionCheck :=
  ⟨c.number, c.mergeSHA, c.closedAt, c.outcome, c.generation⟩

/-- CL-24: the checks of the production term: every check but a replaced assessment. -/
def assessed : List ProductionCheck := f.production.filter fun c => !f.replaced c

/-- The production term over the assessed checks. -/
def productionFacts : CloseFacts :=
  ⟨f.repo, f.merge, f.merges, f.renames, f.entered, [], [], [], none, f.generation, f.assessed.map copyCheck,
    f.productionOn, [], f.openChange⟩

def productionTerm : String := Close.productionTerm f.productionFacts

/-- Whether every check of the answer with block id `id` counts and passes, and one does. -/
def passesAll (a : CheckReadAnswer) (id : String) : Bool :=
  let same := a.results.filter (·.blockID == id)
  !same.isEmpty && same.all fun c =>
    (f.checking.checkAtNewestMerge c a).2 && (f.checking.checkAtNewestMerge c a).1.state == CheckStatePass

/-- CL-27: whether an open row is answered by another term of the wait, the read's answer being
`answer`. -/
def answered (answer : Option CheckReadAnswer) (d : Defect) : Bool :=
  if d.kind == DefectKindCheck then
    match answer with
    | some a => f.passesAll a d.check
    | none => false
  else if d.kind == DefectKindProduction then f.productionOn && f.productionTerm == ""
  else false

def defectIds (answer : Option CheckReadAnswer) : List String :=
  f.defects.filterMap fun d =>
    if !d.isOpen || d.kind == DefectKindRequest || f.answered answer d then none else some (toString d.id.toInt)

def requestIds : List String :=
  f.defects.filterMap fun d =>
    if d.isOpen && d.kind == DefectKindRequest then some (toString d.id.toInt) else none

/-- The facts as the engine gave them to the judge before the rules: replaced assessments filtered out before
the judge, a `null` answer decoded as an empty one, and no generation of the read, check of a
defect or entry's generation read. -/
def copyFacts : CloseFacts :=
  ⟨f.repo, f.merge, f.merges, f.renames, f.entered, f.beneath, f.openChildren, f.pullRequests,
    f.read.map (fun r => ⟨r.readAt, r.failure, match r.answer with
      | .absent => none
      | .null => some ⟨[], none, none, []⟩
      | .decoded a => some a⟩),
    f.generation, (f.production.filter fun c => !f.replaced c).map copyCheck, f.productionOn,
    f.defects.map (fun d => ⟨d.id, d.kind, d.mergedAt, d.withdrawnAt⟩), f.openChange⟩

end Facts

/-- CL-1: each approved check block, still current, with no check of its id in the answer. -/
def unlisted (a : CheckReadAnswer) : List String :=
  match a.approval with
  | none => []
  | some ap =>
    if ap.version == 0 then []
    else ap.approved.filterMap fun b =>
      if b.type == CheckBlockType && (currentCheck ap.current b.id).isSome && !a.results.any (·.blockID == b.id)
      then some b.id else none

/-- The ruled judge over a reading of the read, `fresh`. Where the read does not count, no block is
known missing: nothing is told and the told mark stays. Where it counts, the owner is told of each
missing block id not told before, and the mark becomes the ids still missing, so an id is told
again only after it was listed. Each task's passed head that no merged head holds is held as the
facts give it, whether or not the read counts (LEGION 2026-12-18 15:49Z). -/
def closeWaitBy (fresh : Facts → Option CheckReadAnswer) (f : Facts) : Wait :=
  let wait : Wait :=
    ⟨f.beneath, f.openChildren, f.pullRequests, [], [], false, false, f.productionTerm, f.defectIds (fresh f),
      f.requestIds, f.openChange, [], f.told, f.unmerged⟩
  match fresh f with
  | none => { wait with unread := true }
  | some a =>
    { wait with checks := f.checking.waitingChecks a, unread := f.checking.unreadCheck a, unlisted := unlisted a,
                unapproved := unapprovedSince a.approval,
                tell := (unlisted a).filter (fun id => !f.told.contains id), told := unlisted a }

/-- The ruled judge. -/
def closeWaitOf : Facts → Wait := closeWaitBy Facts.fresh

/-- The judgments of a run of facts, each with the told mark the judgment before it stored. -/
def tellsOf (judge : Facts → Wait) : List String → List Facts → List (List String)
  | _, [] => []
  | told, f :: fs => (judge { f with told := told }).tell :: tellsOf judge (judge { f with told := told }).told fs

/-- The loader contract on migrated rows (CL-18/20): each issue the daemon reads in verifying or
on a next change (`record.OnNextChange`) has an entry of its current generation, the stored wait's
`Entered` (`issues.close_wait`'s `entered`) not zero and its `EnteredGeneration`
(`enteredGeneration`) the issue's `Generation`. The entry is the upgrade's, which the store
migration `20261218183712_close_entry_generation` writes once for each row an earlier release
stored (`Migrated`), or one the engine stamps later in the issue's generation (workflow's
`enterWait` and `enteredAt`): at the merge's entry into verifying (`enterVerifying`, and a
lingering tree's `closeMerged`, through `storeEnteredWait`), at a lingering tree's entry again
(`reenterVerifying`), and at a next change's start (`StartNextChange`) and end (`endChange`). The
boot stamps none. -/
def Loaded (f : Facts) : Prop := f.entered.isZero = false ∧ f.enteredGeneration = f.generation

instance (f : Facts) : Decidable (Loaded f) := inferInstanceAs (Decidable (_ ∧ _))

/-- What the store migration `20261218183712_close_entry_generation` writes, once, at the upgrade's
moment `deployAt`, to an issue in verifying or on a next change: a row that meets the contract
stays as it was, and a row whose stored wait is missing, names no entry or the zero one, or names
an entry of another generation (an earlier release's names none) is entered at `deployAt` in its
generation, every other key of its stored wait kept. -/
def Migrated (deployAt : Time) (before after : Facts) : Prop :=
  (Loaded before → after = before) ∧
    (¬ Loaded before → after = { before with entered := deployAt, enteredGeneration := before.generation })

instance (deployAt : Time) (before after : Facts) : Decidable (Migrated deployAt before after) :=
  inferInstanceAs (Decidable (_ ∧ _))

/-- The entry update on one row selected by the migration's verifying or next-change predicate. -/
def stampEntry (atTime : Time) (f : Facts) : Facts :=
  if f.entered.isZero || f.enteredGeneration != f.generation then
    { f with entered := atTime, enteredGeneration := f.generation }
  else f

end Close.Rules
