import Cores.Workflow.Step
import Cores.ProgressLine.Workflow.AttestRules
import Lean.Meta.Tactic.Simp.Simproc
import Lean.Elab.Tactic.ElabTerm

namespace ProgressLine
open _root_.Workflow

/-!
# Reading `Workflow.report`: the cases of a report and the path `report` takes in each

The words `Proofs.lean` (`valid_report_advances`) and `C5.lean` both state their theorems in, and the
lemmas both prove them with, so that each theorem module reads one copy of doc.go's rules.

- `Case.*`: where a report stands, read through the copy's own functions (doc.go's "Where a task
  stands"); each is an `abbrev`, so a fact about one rewrites the unfolded `report`.
- The cases, in the order `report` tests its rules: `InvalidReturnTo`, `AppliedSame`, `ChangedRetry`,
  the write failure, `NoRun`, `StaleAttempt`, `Serves`, `OfTask`, `AnotherAuthor`, `OfTheWorker`,
  `StaleEntryAhead`, `StaleEntryBehind`, `Judged`, then rule 9a, a current report of a task that waits for its join
  (`JoinWaiting`, LEGION 2026-12-19 18:27:35Z), rules 10 to 16 and rule 16a, the merger's report of a merge the record
  holds no pull request of (`NoPullMerge`, LEGION 2026-12-18 23:26Z) (`RefusedLater`), and `Taken`.
- One lemma per refusal (`report_invalidReturnTo` ... `report_behind`, `report_joinWaiting`, `report_later`,
  `report_noPull`) gives what `report` returns in that case; `report_taken` gives the shape of every taken report's
  output (`Finishes`: a `Reach` chain of the step's movers, then `settleAttestations`).

`report` is one `Id.run do` block whose join points `simp` would otherwise copy into every branch:
`zetaData` substitutes only the `have`s that hold data, and `ite_app` folds the branches that call
the same join point, so one unfolding stays small enough to navigate.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

namespace Case

abbrev index (s : State) (r : Report) : Nat := (taskIndex s.tasks (scopeTask s r)).1
abbrev task (s : State) (r : Report) : Task := s.tasks.getD (index s r) default
abbrev stands (s : State) (r : Report) : Phase := standing (task s r)
abbrev place (s : State) (r : Report) : Int64 := rolePlace (task s r) r.role
/-- `entry`: the role's run at the task's place, or where the role runs no place of the task
(`place` is 0), its run of the highest entry on the issue. -/
abbrev entryAt (s : State) (r : Report) : Run × Bool := entryRun s.runs (task s r).id (place s r) r.role

abbrev entryOf (s : State) (r : Report) : Run × Bool :=
  if (place s r == 0) = true then roleEntryRun s.runs r.role else ((entryAt s r).1, (entryAt s r).2)

abbrev entry (s : State) (r : Report) : Run := (entryOf s r).1

abbrev row (s : State) (r : Report) : Row :=
  if place s r == 0 && (entryOf s r).2 then
    rowAt s.rows (entry s r).task (entry s r).place r.role
  else rowAt s.rows (task s r).id (place s r) r.role

def worker (s : State) (r : Report) : String :=
  if (stepAt (task s r) (place s r)).2 && !(entryOf s r).2 then claimOf s (task s r) (place s r)
  else (entry s r).claim

abbrev reported (s : State) (r : Report) : Phase := reportedPhase s r (stands s r)

/-- `current` (doc.go rule 9), as the copy tests it. -/
abbrev current (s : State) (r : Report) : Bool :=
  reported s r == stands s r && (stands s r != StepPhase || runsAt s.tasks StepPhase r.role)

/-- `lateReview` (doc.go rule 14b), as the copy tests it. -/
abbrev late (s : State) (r : Report) : Bool := current s r && lateReviewReport s (task s r) (row s r) (entry s r) r

end Case

/-- Before every rule: a `returnTo` below 0. -/
def InvalidReturnTo (r : Report) : Prop := r.returnTo < 0

instance (r : Report) : Decidable (InvalidReturnTo r) := by unfold InvalidReturnTo; infer_instance

section Cases

variable (s : State) (r : Report)


def AppliedSame : Prop :=
  0 ≤ r.returnTo ∧ (appliedOf s.applied r.key).2 = true ∧ (appliedOf s.applied r.key).1.report = r.body

def ChangedRetry : Prop :=
  0 ≤ r.returnTo ∧
    ((appliedOf s.applied r.key).2 = true ∧ (appliedOf s.applied r.key).1.report ≠ r.body ∨
     (appliedOf s.applied r.key).2 = false ∧ r.write = WriteKeyReused)

def Fresh : Prop :=
  0 ≤ r.returnTo ∧ (appliedOf s.applied r.key).2 = false ∧ r.write ≠ WriteKeyReused ∧ r.write ≠ WriteFailed

def NoRun : Prop :=
  Fresh s r ∧ r.serving = 0 ∧ (taskIndex s.tasks r.task).2 = true

def StaleAttempt : Prop :=
  Fresh s r ∧ r.serving ≠ 0 ∧ (r.serving ≠ s.generation ∨ r.generation ≠ s.generation)

def Serves : Prop :=
  Fresh s r ∧ (r.serving = 0 ∧ (taskIndex s.tasks r.task).2 = false ∨
    r.serving ≠ 0 ∧ r.serving = s.generation ∧ r.generation = s.generation)

def OfTask : Prop :=
  Serves s r ∧ r.role ≠ Architect ∧ (taskIndex s.tasks (scopeTask s r)).2 = true ∧
    (Case.task s r).state ≠ TaskPassed

def AnotherAuthor : Prop :=
  OfTask s r ∧ (Case.task s r).id ≠ "" ∧ Case.worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ Case.worker s r

def OfTheWorker : Prop :=
  OfTask s r ∧ ((Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r)

def EntryDiffers : Prop :=
  OfTheWorker s r ∧ r.entry ≠ 0 ∧ (Case.entry s r).entry ≠ 0 ∧ r.entry ≠ (Case.entry s r).entry

def StaleEntryAhead : Prop :=
  EntryDiffers s r ∧ (runsAt s.tasks (Case.stands s r) r.role = false ∨ r.entry > (Case.entry s r).entry)

def Answers : Prop :=
  (handoffOf (Case.stands s r)).1 ≠ "" ∧ (Case.entry s r).movedBack = false ∧ r.commit ≠ "" ∧
  r.commit = s.pullRequest.head

def StaleEntryBehind : Prop :=
  EntryDiffers s r ∧ runsAt s.tasks (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.entry s r).entry ∧
  ¬ Answers s r

def Judged : Prop :=
  OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r

def Current : Prop := Case.current s r = true

def Left : Prop :=
  leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true

def site : Int64 :=
  if Case.current s r then (Case.task s r).«at» else stepOfRole (Case.task s r) r.role

def ReturnRefused : Prop :=
  r.returnTo > 0 ∧ returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo ≠ ""

def ForwardFenced : Prop :=
  (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) (Case.current s r)).2 = true

/-- Rule 14c refuses `r` (doc.go lines 494-507, `AttestRules.attestCode`). -/
def AttestationRefused : Prop :=
  AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r) ≠ ""

def Takes : Prop :=
  (handoffOf (Case.reported s r)).1 ≠ "" ∧ (handoffOf (Case.reported s r)).2 = r.role

def BodyMismatch : Prop :=
  Takes s r ∧ r.body = "" ∨ ¬ Takes s r ∧ r.body ≠ ""

def EndsRetro : Prop :=
  Current s r ∧ Case.stands s r = Retro

def RatingMismatch : Prop :=
  EndsRetro s r ∧ r.rating = 0 ∧ r.mustRate = true ∨ ¬ EndsRetro s r ∧ r.rating ≠ 0

/-- Rule 16b, HeadsRecorded's rule (LEGION 2026-12-18 08:34Z, item (8), #10082): a current report whose taking passes
its task's step where that pass records a head, and that names none (`passesHeadless`). -/
def HeadMissing : Prop :=
  Current s r ∧ passesHeadless s (Case.task s r) (Case.stands s r) { Case.row s r with commit := r.commit } r = true

/-- Rule 16a (LEGION 2026-12-18 23:26Z, INFRA-6532 cx_mergeAtClosedPull): a current merger's report at T's merge while
the record holds no pull request of T (the state's pull request has no state: the loader reads none, as
`corerun/workflowcore/load.go:323-330` at #10082 0d2156a2 leaves it where `pullRequestRow` finds no row). Rules 16a and
16b never meet: 16b reads a planning, implementing, testing or reviewing step, 16a the merge. -/
def NoPullMerge : Prop :=
  Current s r ∧ Case.stands s r = Merging ∧ r.role = Merger ∧ s.pullRequest.state = ""

/-- Rule 9a (LEGION 2026-12-19 18:27:35Z, INFRA-6532, on ClassifyLateCompletion's finding): a current report of a task
that waits for its join. The step has no run until the join ends, so the report is of a run from before the join (a
rejoin's ended run, or a stopped, removed and re-added task's old run). Rule 10 reads only a report that is not
current, so the two never meet. -/
def JoinWaiting : Prop :=
  Current s r ∧ (Case.task s r).wait = WaitJoin

/-- Rules 9a and 10 to 16b refuse `r`. Rule 10 refuses a report that is neither current nor left its phase; rule 12
is no rule, since no task stops (doc.go:470-471). -/
def RefusedLater : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∨ s.lingers = true ∨ ReturnRefused s r ∨ ForwardFenced s r ∨
  AttestationRefused s r ∨ BodyMismatch s r ∨ RatingMismatch s r ∨ HeadMissing s r ∨ NoPullMerge s r ∨
    JoinWaiting s r

def Invalid : Prop :=
  0 ≤ r.returnTo ∧ (appliedOf s.applied r.key).2 = false ∧ r.write ≠ WriteKeyReused ∧ r.write = WriteFailed ∨
  Serves s r ∧
    (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed) ∨
  Judged s r ∧ RefusedLater s r

def Taken : Prop := Judged s r ∧ ¬ RefusedLater s r

instance : Decidable (AppliedSame s r) := by unfold AppliedSame; infer_instance
instance : Decidable (ChangedRetry s r) := by unfold ChangedRetry; infer_instance
instance : Decidable (Fresh s r) := by unfold Fresh; infer_instance
instance : Decidable (NoRun s r) := by unfold NoRun; infer_instance
instance : Decidable (StaleAttempt s r) := by unfold StaleAttempt; infer_instance
instance : Decidable (Serves s r) := by unfold Serves; infer_instance
instance : Decidable (OfTask s r) := by unfold OfTask; infer_instance
instance : Decidable (AnotherAuthor s r) := by unfold AnotherAuthor; infer_instance
instance : Decidable (OfTheWorker s r) := by unfold OfTheWorker; infer_instance
instance : Decidable (EntryDiffers s r) := by unfold EntryDiffers; infer_instance
instance : Decidable (StaleEntryAhead s r) := by unfold StaleEntryAhead; infer_instance
instance : Decidable (Answers s r) := by unfold Answers; infer_instance
instance : Decidable (StaleEntryBehind s r) := by unfold StaleEntryBehind; infer_instance
instance : Decidable (Judged s r) := by unfold Judged; infer_instance
instance : Decidable (Current s r) := by unfold Current; infer_instance
instance : Decidable (Left s r) := by unfold Left; infer_instance
instance : Decidable (ReturnRefused s r) := by unfold ReturnRefused; infer_instance
instance : Decidable (ForwardFenced s r) := by unfold ForwardFenced; infer_instance
instance : Decidable (AttestationRefused s r) := by unfold AttestationRefused; infer_instance
instance : Decidable (Takes s r) := by unfold Takes; infer_instance
instance : Decidable (BodyMismatch s r) := by unfold BodyMismatch; infer_instance
instance : Decidable (EndsRetro s r) := by unfold EndsRetro; infer_instance
instance : Decidable (RatingMismatch s r) := by unfold RatingMismatch; infer_instance
instance : Decidable (HeadMissing s r) := by unfold HeadMissing; infer_instance
instance : Decidable (NoPullMerge s r) := by unfold NoPullMerge; infer_instance
instance : Decidable (JoinWaiting s r) := by unfold JoinWaiting; infer_instance
instance : Decidable (RefusedLater s r) := by unfold RefusedLater; infer_instance
instance : Decidable (Invalid s r) := by unfold Invalid; infer_instance
instance : Decidable (Taken s r) := by unfold Taken; infer_instance

/-- Rule 14c as the copy's `attestationOf` refuses. -/
theorem attestationRefused_copy : AttestationRefused s r ↔
    (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1 ≠
      "" := by sorry

end Cases


/-- The effect `id` that owes `o` as `kind`, and the open of its wait, whose episode is `id`. -/
def owedEffects (s : State) (kind : EffectKind) (id : Core.EffectID) (o : Owe) : List Effect :=
  [{ (default : Effect) with id, kind, owe := o },
   { (default : Effect) with
     id := id + 1, kind := EffectOpen,
     «open» := { kind := ObligationStep, subject := subjectOf s.issue o.task o.place o.role o.entry,
                 episode := id, owner := s.owner, workLimit := Core.DeliverBound, «until» := 0 } }]


/-! ## The step's sorted lists -/

theorem binarySearchFunc_found [Inhabited α] {x : List α} {v : β} {cmp : α → β → Ordering}
    (h : (binarySearchFunc x v cmp).2 = true) :
    (binarySearchFunc x v cmp).1 < x.length ∧ cmp (x.getD (binarySearchFunc x v cmp).1 default) v = .eq := by sorry

theorem mem_put_self [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) : v ∈ put l v cmp := by sorry

theorem mem_put_of_mem [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (hy : y ∈ l)
    (hne : cmp y v ≠ .eq) : y ∈ put l v cmp := by sorry

theorem rowOrder_eq {x y : Row}
    (h : ((compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = .eq) :
    x.task = y.task ∧ x.place = y.place ∧ x.role = y.role := by sorry

theorem mem_putRow_self (rows : List Row) (row : Row) : row ∈ putRow rows row := by sorry

theorem mem_putRow_of_mem {rows : List Row} {row y : Row} (hy : y ∈ rows)
    (hne : ¬ (y.task = row.task ∧ y.place = row.place ∧ y.role = row.role)) : y ∈ putRow rows row := by sorry

theorem mem_putRun_self (runs : List Run) (run : Run) : run ∈ putRun runs run := by sorry

/-! ## Loops -/

theorem forIn_yield_induct {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done a b, P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by sorry

/-- The effects one pass over owed tasks emits after the id `last`, one per task, ids counting up. -/
def emitted (mk : Owed → Effect) : Core.EffectID → List Owed → List Effect
  | _, [] => []
  | last, o :: os => { mk o with id := last + 1 } :: emitted mk (last + 1) os

def lastAfter : Core.EffectID → List Owed → Core.EffectID
  | last, [] => last
  | last, _ :: os => lastAfter (last + 1) os

theorem emitted_append (mk : Owed → Effect) :
    ∀ (last : Core.EffectID) (l : List Owed) (a : Owed),
      emitted mk last (l ++ [a]) = emitted mk last l ++ [{ mk a with id := lastAfter last l + 1 }] ∧
      lastAfter last (l ++ [a]) = lastAfter last l + 1
  := by sorry

theorem mem_emitted {mk : Owed → Effect} :
    ∀ {last : Core.EffectID} {l : List Owed} {f : Effect}, f ∈ emitted mk last l →
      ∃ o ∈ l, f = { mk o with id := f.id }
  := by sorry

theorem emitted_mem {mk : Owed → Effect} :
    ∀ {last : Core.EffectID} {l : List Owed} {o : Owed}, o ∈ l →
      ∃ f ∈ emitted mk last l, f = { mk o with id := f.id }
  := by sorry

/-- The close `closeOwed` emits for the owed task `o`, but for its id. -/
def closeOf (issue outcome : String) (o : Owed) : Effect :=
  { (default : Effect) with
    kind := EffectClose,
    close := { kind := ObligationStep, subject := subjectOf issue o.task o.place o.role o.entry, episode := o.effect,
               outcome } }

/-- The moot `mootOwed` emits for the owed task `o`, but for its id. -/
def mootOf (issue : String) (by_ : Core.Withdrawal) (o : Owed) : Effect :=
  { (default : Effect) with
    kind := EffectMoot,
    moot := { kind := ObligationStep, subject := subjectOf issue o.task o.place o.role o.entry, episode := o.effect,
              by_ } }

theorem closeOwed_eq (st : Stepping) (m : Owed → Bool) (outcome : String) :
    closeOwed st m outcome =
      { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                         lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
        effects := st.effects ++ emitted (closeOf st.s.issue outcome) st.s.lastEffect (st.s.owed.filter m),
        «at» := st.«at» } := by sorry

theorem mootOwed_eq (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    mootOwed st m by_ =
      { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                         lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
        effects := st.effects ++ emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m),
        «at» := st.«at» } := by sorry

theorem mem_emitted_moot {issue : String} {by_ : Core.Withdrawal} {last : Core.EffectID} {l : List Owed} {f : Effect}
    (h : f ∈ emitted (mootOf issue by_) last l) : f.kind = EffectMoot ∧ f.moot.by_ = by_ := by sorry

theorem mem_emitted_close {issue outcome : String} {last : Core.EffectID} {l : List Owed} {f : Effect}
    (h : f ∈ emitted (closeOf issue outcome) last l) : f.kind = EffectClose := by sorry

/-! ### The step's methods -/

theorem emit_eq (st : Stepping) (e : Effect) :
    emit st e =
      (st.s.lastEffect + 1,
       { s := { st.s with lastEffect := st.s.lastEffect + 1 },
         effects := st.effects ++ [{ e with id := st.s.lastEffect + 1 }], «at» := st.«at» }) := by sorry

theorem owe_eq (st : Stepping) (kind : EffectKind) (o : Owe) :
    owe st kind o =
      { s := { st.s with
          lastEffect := st.s.lastEffect + 1 + 1,
          owed := st.s.owed ++ [{ effect := st.s.lastEffect + 1, claim := o.claim, task := o.task,
                                  place := o.place, role := o.role, entry := o.entry }] },
        effects := st.effects ++ owedEffects st.s kind (st.s.lastEffect + 1) o, «at» := st.«at» } := by sorry

theorem rowOf_cons (x : Row) (rows : List Row) (task : String) (place : Int64) (role : String) :
    rowOf (x :: rows) task place role =
      if (x.task == task && x.place == place && x.role == role) = true then (x, true)
      else rowOf rows task place role := by sorry

theorem rowOf_key {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = true) :
    (rowOf rows task place role).1.task = task ∧ (rowOf rows task place role).1.place = place ∧
      (rowOf rows task place role).1.role = role := by sorry

theorem rowAt_key (rows : List Row) (task : String) (place : Int64) (role : String) :
    (rowAt rows task place role).task = task ∧ (rowAt rows task place role).place = place ∧
      (rowAt rows task place role).role = role := by sorry

/-! ## A case's facts, in the Bool forms the copy tests -/

theorem behindClause_eq_empty {rb : Bool} {c h : String} {mb : Bool} :
    behindClause rb c h mb = "" ↔ rb = true ∧ mb = false ∧ c ≠ "" ∧ c = h := by sorry

theorem Fresh.bools {s : State} {r : Report} (h : Fresh s r) :
    ¬ r.returnTo < 0 ∧ (appliedOf s.applied r.key).snd = false ∧ (r.write == WriteKeyReused) = false ∧
    (r.write == WriteFailed) = false := by sorry

/-- Rule 3 passes: the branch on `serving` goes on to rule 4 on either side. -/
theorem ite_serves {s : State} {r : Report} {α : Type} {x y z : α} (h : Serves s r) :
    (if (r.serving == 0) = true then (if (taskIndex s.tasks r.task).snd = true then x else y)
      else (if (r.serving != s.generation || r.generation != s.generation) = true then z else y)) = y := by sorry

theorem OfTask.bools {s : State} {r : Report} (h : OfTask s r) :
    (r.role == Architect) = false ∧ (taskIndex s.tasks (scopeTask s r)).snd = true ∧
    ((Case.task s r).state == TaskPassed) = false := by sorry

theorem worker_bool {i w c : String} (h : i = "" ∨ w = "" ∨ c = "" ∨ c = w) :
    (i != "" && w != "" && c != "" && c != w) = false := by sorry

theorem OfTheWorker.bools {s : State} {r : Report} (h : OfTheWorker s r) :
    (((stepAt (Case.task s r) (Case.place s r)).snd && !(Case.entryOf s r).snd) = true →
      ((Case.task s r).id != "" && claimOf s (Case.task s r) (Case.place s r) != "" && r.claim != "" &&
        r.claim != claimOf s (Case.task s r) (Case.place s r)) = false) ∧
    (¬ ((stepAt (Case.task s r) (Case.place s r)).snd && !(Case.entryOf s r).snd) = true →
      ((Case.task s r).id != "" && (Case.entry s r).claim != "" && r.claim != "" &&
        r.claim != (Case.entry s r).claim) = false) := by sorry

theorem OfTheWorker.bool {s : State} {r : Report} (h : OfTheWorker s r) :
    ((Case.task s r).id != "" && Case.worker s r != "" && r.claim != "" && r.claim != Case.worker s r) = false := by sorry

theorem Judged.entry_bools {s : State} {r : Report} (h : Judged s r)
    (hD : (r.entry != 0 && (Case.entry s r).entry != 0 && r.entry != (Case.entry s r).entry) = true) :
    runsAt s.tasks (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.entry s r).entry ∧
      behindClause ((handoffOf (Case.stands s r)).fst != "") r.commit s.pullRequest.head
        (Case.entry s r).movedBack = "" := by sorry

/-- Rule 7 passes: the branch on the worker goes on on either side. -/
theorem ite_worker {c a b : Bool} {α : Type} {x z y : α} (ha : c = true → a = false)
    (hb : ¬ c = true → b = false) :
    (if c = true then (if a = true then x else y) else (if b = true then z else y)) = y := by sorry

/-- Rule 8 passes. -/
theorem ite_entry {d ra : Bool} {gt : Prop} [Decidable gt] {cl : String} {α : Type} {x1 x2 x3 y : α}
    (h : d = true → ra = true ∧ ¬ gt ∧ cl = "") :
    (if d = true then (if (!ra) = true then x1 else if gt then x2 else if (cl != "") = true then x3 else y)
      else y) = y := by sorry

/-- Rule 13 passes. -/
theorem ite_return {p : Prop} [Decidable p] {w : String} {α : Type} {x y : α} (h : p → (w != "") = false) :
    (if p then (if (w != "") = true then x else y) else y) = y := by sorry

theorem takes_bool {s : State} {r : Report} :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) = true ↔
      Takes s r := by sorry

theorem takes_false {s : State} {r : Report} (h : ¬ Takes s r) :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) = false := by sorry

theorem returnBool_not {s : State} {r : Report} (h : ¬ ReturnRefused s r) :
    r.returnTo > 0 → (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = false := by sorry

/-- Rules 9a and 10 to 16b refuse nothing of a taken report, in the Bool forms the copy tests. -/
theorem RefusedLater.bools {s : State} {r : Report} (h : ¬ RefusedLater s r) :
    s.lingers = false ∧
    (r.returnTo > 0 →
      (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = false) ∧
    (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) (Case.current s r)).2 = false ∧
    ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1
      != "") = false ∧
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
      r.body == "") = false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
      r.body != "") = false ∧
    (Case.current s r && Case.stands s r == Retro && r.rating == 0 && r.mustRate) = false ∧
    (!(Case.current s r && Case.stands s r == Retro) && r.rating != 0) = false ∧
    (Case.current s r &&
      passesHeadless s (Case.task s r) (Case.stands s r) { Case.row s r with commit := r.commit } r) = false ∧
    (Case.current s r && Case.stands s r == Merging && r.role == Merger && s.pullRequest.state == "") = false ∧
    (Case.current s r && (Case.task s r).wait == WaitJoin) = false := by sorry

/-! ## A taken report -/

/-- `o` is the owed task of `r`'s run: the task, place, role and entry of the run `r` reports for. -/
def runMatch (s : State) (r : Report) (o : Owed) : Bool :=
  o.task == (Case.entry s r).task && o.place == (Case.entry s r).place && o.role == r.role &&
    o.entry == (Case.entry s r).entry

/-- The step once rule 17 took `r` with the completed row `row`: the key spent, the row written, `movedAt`
the time, and the wait of the run's owed task closed as advanced. -/
def takenWith (s : State) (t : Core.Time) (r : Report) (row : Row) : Stepping :=
  closeOwed { s := { s with applied := putApplied s.applied { key := r.key, report := r.body },
                            rows := putRow s.rows row, movedAt := t }, effects := [], «at» := t }
    (runMatch s r) Core.Advanced

/-- An effect that is no trigger, no `Open`, no `Close` and no `Moot`. -/
def Quiet (f : Effect) : Prop :=
  f.kind ≠ EffectOpen ∧ f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot ∧ f.kind ≠ EffectOweTask ∧
    f.kind ≠ EffectOweEntry ∧ f.kind ≠ EffectAwaitAgent

/-- What rule 17 does with a taken report, before the attestations settle. -/
inductive Reach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | base {st : Stepping} (row : Row) : st = takenWith s t r row → Reach s t r st
  | keep {st : Stepping} (ti : Nat) (kept : List Attestation) : Reach s t r st →
      Reach s t r (keepAttestations st ti r kept)
  | merger {st : Stepping} (entry : Run) : Reach s t r st →
      Reach s t r (mergerCompleted { st with s.mergerOwed := false } r entry)
  | plain {st : Stepping} (f : Effect) : Quiet f → Reach s t r st → Reach s t r (emit st f).2
  | rows {st : Stepping} (rows : List Row) : Reach s t r st → Reach s t r { st with s.rows := rows }
  | moveOn {st : Stepping} (ti : Nat) (c : Handoff) (n : Notice) (w : StepRecord) : Reach s t r st →
      Reach s t r (moveOn st ti c n w)
  | returnWork {st : Stepping} (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
      (w : StepRecord) : Reach s t r st → Reach s t r (returnWork st ti rt c reason n w)
  | settleRound {st : Stepping} (ti : Nat) (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : Reach s t r st → Reach s t r (settleRound st ti row before at' c n w)
  | lateReview {st : Stepping} (ti : Nat) (entry : Int64) (c : Handoff) (row : Row) : Reach s t r st →
      Reach s t r (tellLateReview st ti entry c row)
  | pullRequest {st : Stepping} (T : Task) (commit : String) (pr : PullRequest) : Reach s t r st →
      Reach s t r (tellPullRequestAtAnotherHead st T commit pr)
  | ite {a b : Stepping} {p : Prop} [Decidable p] : Reach s t r a → Reach s t r b → Reach s t r (if p then a else b)

/-- The output of a taken report: some stepping rule 17 reaches, after the attestations settle. -/
def Finishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, Reach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem ite_app {α β : Type} {p : Prop} [Decidable p] (f : α → β) (a b : α) :
    (if p then f a else f b) = f (if p then a else b) := by sorry

theorem ite_app2 {α γ β : Type} {p : Prop} [Decidable p] (f : α → γ → β) (a a' : α) (b b' : γ) :
    (if p then f a b else f a' b') = f (if p then a else a') (if p then b else b') := by sorry

open Lean Meta in
/-- Substitutes a `have` whose value is no function: the copy's data, not its join points. -/
simproc_decl zetaData (_) := fun e => do
  let .letE _ _ v b _ := e | return .continue
  if v.isLambda then return .continue
  return .visit { expr := b.instantiate1 v }

theorem finishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : Finishes s t r a.run) (hb : Finishes s t r b.run) :
    Finishes s t r (if p then a else b).run := by sorry

theorem finishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Finishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := by sorry

/-- The kinds of a quiet effect. -/
def quietKind (k : EffectKind) : Bool :=
  k != EffectOpen && k != EffectClose && k != EffectMoot && k != EffectOweTask && k != EffectOweEntry &&
    k != EffectAwaitAgent

theorem quiet_of {f : Effect} (h : quietKind f.kind = true) : Quiet f := by sorry

/-- `Quiet` of an effect whose kind is a literal, by the kinds' spellings. -/
theorem quiet_iff (f : Effect) :
    Quiet f ↔ f.kind ≠ EffectOpen ∧ f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot ∧ f.kind ≠ EffectOweTask ∧
      f.kind ≠ EffectOweEntry ∧ f.kind ≠ EffectAwaitAgent := by sorry

theorem finishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Finishes s t r (report.settleStep st) := by sorry

theorem quiet_kind {f : Effect} {k : EffectKind} (h : f.kind = k)
    (hk : k ≠ EffectOpen ∧ k ≠ EffectClose ∧ k ≠ EffectMoot ∧ k ≠ EffectOweTask ∧ k ≠ EffectOweEntry ∧
      k ≠ EffectAwaitAgent) : Quiet f := by sorry

theorem Reach.base' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (row : Row)
    (h : st = takenWith s t r row) : Reach s t r st := by sorry

theorem Reach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect} (h : Reach s t r st)
    (hq : Quiet f) : Reach s t r (emit st f).2 := by sorry

theorem RefusedLater.left {s : State} {r : Report} (h : ¬ RefusedLater s r) (hc : ¬ Current s r) :
    leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := by sorry

open Lean Elab Tactic Meta in
/-- One step of `Reach` by the head of the stepping the goal names. -/
elab "reach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let ctor ← (match n with
    | some ``Workflow.moveOn => `(tactic| apply Reach.moveOn)
    | some ``Workflow.returnWork => `(tactic| apply Reach.returnWork)
    | some ``Workflow.settleRound => `(tactic| apply Reach.settleRound)
    | some ``Workflow.tellLateReview => `(tactic| apply Reach.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead => `(tactic| apply Reach.pullRequest)
    | some ``Workflow.keepAttestations => `(tactic| apply Reach.keep)
    | some ``Workflow.mergerCompleted => `(tactic| apply Reach.merger)
    | some ``ite => `(tactic| apply Reach.ite)
    | some ``Prod.snd => do
      let inner := match x with
        | .proj _ _ e => e
        | _ => x.appArg!
      let f ← Term.exprToSyntax inner.appArg!
      `(tactic| refine Reach.plain' (f := $f) ?_ (quiet_of rfl))
    | some ``Workflow.Stepping.mk => `(tactic| apply Reach.rows)
    | _ => throwError "reach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

-- The second unfolding of `report` carries the first's facts into a longer term; it needs the room.
set_option maxHeartbeats 1000000 in
theorem report_taken {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : Finishes s t r (report s t r) := by sorry

/-- Unfold `report` once, keeping its join points while it merges their calls, then decide the
branches the facts `ls` settle. -/
macro "navigate" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report];
  simp only [Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Id.run_pure, $ls,*]))

/-! ## The refusals -/

/-- A refused report leaves a refusal, spent or not. -/
def RefShape (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  (∃ code w, out = refuseSpent { s, effects := [], «at» := t } r code w) ∨
  (∃ status code w, out = refuse { s, effects := [], «at» := t } status code w)

theorem report_invalidReturnTo {s : State} {t : Core.Time} {r : Report} (h : InvalidReturnTo r) :
    report s t r = refuse { s, effects := [], «at» := t } 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo) := by sorry

theorem report_appliedSame {s : State} {t : Core.Time} {r : Report} (h : AppliedSame s r) :
    report s t r = (s, []) := by sorry

theorem report_changedRetry {s : State} {t : Core.Time} {r : Report} (h : ChangedRetry s r) :
    report s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue) := by sorry

theorem report_writeFailed {s : State} {t : Core.Time} {r : Report}
    (h : 0 ≤ r.returnTo ∧ (appliedOf s.applied r.key).2 = false ∧ r.write ≠ WriteKeyReused ∧ r.write = WriteFailed) :
    report s t r = refuse { s, effects := [], «at» := t } 502 "DISPATCH_WRITE_FAILED" (writeFailedWords s.issue) := by sorry

theorem report_noRun {s : State} {t : Core.Time} {r : Report} (h : NoRun s r) :
    report s t r = servesNoRun { s, effects := [], «at» := t } (s.tasks.getD (taskIndex s.tasks r.task).1 default) r := by sorry

theorem report_stale {s : State} {t : Core.Time} {r : Report} (h : StaleAttempt s r) :
    ∃ w, report s t r = refuseSpent { s, effects := [], «at» := t } r "HANDOFF_STALE_GENERATION" w := by sorry

theorem report_noTask {s : State} {t : Core.Time} {r : Report}
    (h : Serves s r ∧
      (r.role = Architect ∨ (taskIndex s.tasks (scopeTask s r)).2 = false ∨ (Case.task s r).state = TaskPassed)) :
    ∃ code w, report s t r = refuseSpent { s, effects := [], «at» := t } r code w := by sorry

theorem report_author {s : State} {t : Core.Time} {r : Report} (h : AnotherAuthor s r) :
    ∃ w, report s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_NOT_THE_STEPS_WORKER" w := by sorry

theorem EntryDiffers.bool {s : State} {r : Report} (h : EntryDiffers s r) :
    (r.entry != 0 && (Case.entry s r).entry != 0 && r.entry != (Case.entry s r).entry) = true := by sorry

theorem report_ahead {s : State} {t : Core.Time} {r : Report} (h : StaleEntryAhead s r) :
    ∃ code w, report s t r = refuse { s, effects := [], «at» := t } 409 code w := by sorry

/-- The owe of rule 8c: the run `entry` is owed to `r`'s claim again. -/
def staleOwe (s : State) (r : Report) : Owe :=
  { (default : Owe) with
    claim := r.claim, role := (Case.entry s r).role, task := (Case.entry s r).task, place := (Case.entry s r).place,
    phase := (stepAt (Case.task s r) (Case.entry s r).place).1.phase, entry := (Case.entry s r).entry,
    movedBack := (Case.entry s r).movedBack }

theorem report_behind {s : State} {t : Core.Time} {r : Report} (h : StaleEntryBehind s r) :
    ∃ w, report s t r =
      refuse (if runsFreeAt s.tasks (Case.entry s r).task (Case.entry s r).place then
          if owes s.owed r.claim (Case.entry s r) then
            (emit { s, effects := [], «at» := t } { (default : Effect) with
              kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
          else owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)
        else { s, effects := [], «at» := t }) 409 "HANDOFF_STALE_ENTRY" w := by sorry

theorem body_bools {s : State} {r : Report} (h : BodyMismatch s r) :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role && r.body == "") = true ∨
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role && r.body == "") = false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) && r.body != "") =
      true := by sorry

theorem body_bools_not {s : State} {r : Report} (h : ¬ BodyMismatch s r) :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role && r.body == "") =
      false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) && r.body != "") =
      false := by sorry

theorem rating_bools {s : State} {r : Report} (h : RatingMismatch s r) :
    (Case.current s r && Case.stands s r == Retro && r.rating == 0 && r.mustRate) = true ∨
    (Case.current s r && Case.stands s r == Retro && r.rating == 0 && r.mustRate) = false ∧
    (!(Case.current s r && Case.stands s r == Retro) && r.rating != 0) = true := by sorry

theorem rating_bools_not {s : State} {r : Report} (h : ¬ RatingMismatch s r) :
    (Case.current s r && Case.stands s r == Retro && r.rating == 0 && r.mustRate) = false ∧
    (!(Case.current s r && Case.stands s r == Retro) && r.rating != 0) = false := by sorry

theorem returnBool {s : State} {r : Report} (h : ReturnRefused s r) :
    r.returnTo > 0 ∧ (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = true := by sorry

theorem noPullMerge_bool {s : State} {r : Report} (h : NoPullMerge s r) :
    (Case.current s r && Case.stands s r == Merging && r.role == Merger && s.pullRequest.state == "") = true := by sorry

theorem joinWaiting_bool {s : State} {r : Report} (h : JoinWaiting s r) :
    ((Case.task s r).wait == WaitJoin) = true := by sorry

/-- Rule 9a passes a current report of a task that does not wait for its join. -/
theorem joinWaiting_bool_not {s : State} {r : Report} (h : ¬ JoinWaiting s r) (hc : Current s r) :
    ((Case.task s r).wait == WaitJoin) = false := by sorry

/-- **Rule 9a**: past rule 8, a current report of a task that waits for its join is refused 409 HANDOFF_JOIN_WAITING,
its key unspent, whatever the step's type and whether the plan attests (LEGION 2026-12-19 18:27:35Z, INFRA-6532). -/
theorem report_joinWaiting {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hW : JoinWaiting s r) :
    report s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_JOIN_WAITING"
      (joinWaitingWords s.issue (Case.task s r).id) := by sorry

/-- Rule 16a: rules 9a and 10 to 16b pass a current report, and the merger reports a merge of a task the record holds
no pull request of: refused 409 MERGE_NO_PULL_REQUEST, its key unspent (LEGION 2026-12-18 23:26Z). -/
theorem report_noPull {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hjw : ¬ JoinWaiting s r)
    (hl : s.lingers = false) (hRet : ¬ ReturnRefused s r) (hF : ¬ ForwardFenced s r) (hAt : ¬ AttestationRefused s r)
    (hB : ¬ BodyMismatch s r) (hRat : ¬ RatingMismatch s r) (hN : NoPullMerge s r) :
    report s t r = refuse { s, effects := [], «at» := t } 409 "MERGE_NO_PULL_REQUEST"
      (mergeNoPullRequestWords s.issue (Case.task s r).id) := by sorry

/-- Past rule 8, rules 9a and 10 to 16b refuse the report, spent or not. -/
theorem report_later {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hRL : RefusedLater s r) :
    RefShape s t r (report s t r) := by sorry

/-! ## What a round's attestation writes -/

/-- What a loop's pass hands on, whether it goes on or stops. -/
def ForInStep.run {β : Type} : ForInStep β → β
  | .yield b => b
  | .done b => b

/-- A step that writes only the state's attestations, and emits nothing. -/
def EvidenceOnly (st p : Stepping) : Prop :=
  p.effects = st.effects ∧ p.s = { st.s with evidence := p.s.evidence }

theorem forIn_invariant {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β)) (P : β → Prop)
    (h0 : P init)
    (hs : ∀ a b, P b → P (ForInStep.run (f a b))) :
    P (forIn l init f) := by sorry

/-- A loop that either goes on with no answer or stops with the one answer `c`, and what follows it. -/
theorem bind_forIn_opt {α γ δ : Type} {c : Bool × Stepping} {Q : δ → Prop}
    (l : List α) (init : Option (Bool × Stepping) × γ)
    (f : α → Option (Bool × Stepping) × γ → Id (ForInStep (Option (Bool × Stepping) × γ)))
    (k : Option (Bool × Stepping) × γ → Id δ)
    (h0 : init.1 = none ∨ init.1 = some c)
    (hs : ∀ a b, b.1 = none ∨ b.1 = some c → (ForInStep.run (f a b)).1 = none ∨ (ForInStep.run (f a b)).1 = some c)
    (hk : ∀ p : Option (Bool × Stepping) × γ, p.1 = none ∨ p.1 = some c → Q (k p)) :
    Q (Id.run (forIn l init f >>= k)) := by sorry

/--
What a round's approval writes: no effect, and nothing of the state but its attestations. The
attestations it writes are not stated here: `putAttestation` keeps the evidence it has when that
evidence is of a later attempt or entry, so a pass is not always recorded (see the note in
`C5.lean`'s report to `WorkflowProofsReport`).
-/
theorem approveAttestation_shape (st : Stepping) (t : Task) (row : Row) :
    EvidenceOnly st (approveAttestation st t row).2 ∧
    ((approveAttestation st t row).1 = false → (approveAttestation st t row).2 = st) ∧
    (attestedInputs st.s t t.«at» = [] → approveAttestation st t row = (true, st)) := by sorry

end Workflow

end ProgressLine
