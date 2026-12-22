import Cores.Workflow.Step
import Cores.Workflow.StepVerifying
import Cores.Workflow.AttestRules
import Lean.Meta.Tactic.Simp.Simproc
import Lean.Elab.Tactic.ElabTerm

/-!
# Reading `Workflow.report`: the cases of a report and the path `report` takes in each

The words `Proofs.lean` (`valid_report_advances`) and `C5.lean` both state their theorems in, and the
lemmas both prove them with, so that each theorem module reads one copy of doc.go's rules.

- `Case.*`: where a report stands, read through the copy's own functions (doc.go's "Where a task
  stands"); each is an `abbrev`, so a fact about one rewrites the unfolded `report`.
- The cases, in the order `report` tests its rules: `InvalidReturnTo`, `NoRun`, `StaleAttempt`, `Serves`, `OfTask`,
  `AnotherAuthor`, `RunSuperseded` (rule 7a), `OfTheWorker`, `StaleEntryAhead`, `StaleEntryBehind`, `StalePlace` (rule
  9a), `Judged`, then rules 10 to 15 (`RefusedLater`), and `Taken`. Rules 1 and 2 (a key `applied` holds, the route's
  write) are gone: the runner never hands the step such a report (`Workflow.report`'s docstring cites its contracts).
- One lemma per refusal (`report_invalidReturnTo` ... `report_superseded`, ... `report_behind`, `report_stalePlace`,
  `report_later`) gives what `report` returns in that case; `report_taken` gives the shape of every taken report's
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
abbrev place (s : State) (r : Report) : Int64 := reportPlace s (task s r) r
/-- `entry`: the role's run at the task's place, or where the role runs no place of the task
(`place` is 0), the report's own run where it is a run of the task and the role (`ownRunOn`). -/
abbrev entryAt (s : State) (r : Report) : Run × Bool := entryRun s.runs (task s r).id (place s r) r.role

abbrev entryOf (s : State) (r : Report) : Run × Bool :=
  if (place s r == 0) = true then ownRunOn s r (task s r).id else ((entryAt s r).1, (entryAt s r).2)

abbrev entry (s : State) (r : Report) : Run := (entryOf s r).1

/-- `checked`: the run rules 7 to 8 judge the report against: `entry`'s run where the role works a place of the task,
and where it works none (`place` 0), the role's newest run of the issue, of any task (`roleEntryRun`). -/
abbrev checkedOf (s : State) (r : Report) : Run × Bool :=
  if (place s r == 0) = true then roleEntryRun s.runs r.role else ((entryAt s r).1, (entryAt s r).2)

abbrev checked (s : State) (r : Report) : Run := (checkedOf s r).1

abbrev row (s : State) (r : Report) : Row :=
  if place s r == 0 && (entryOf s r).2 then
    rowAt s.rows (entry s r).task (entry s r).place r.role
  else rowAt s.rows (task s r).id (place s r) r.role

/-- The step's worker (rule 7): the claim of the step at `place` where no run is, else `checked`'s. -/
def worker (s : State) (r : Report) : String :=
  if (stepAt (task s r) (place s r)).2 && !(entryOf s r).2 then claimOf s (task s r) (place s r)
  else (checked s r).claim

abbrev reported (s : State) (r : Report) : Phase := reportedPhase s r (stands s r)

/-- `current` (doc.go rule 9), as the copy tests it: past rule 9a, a report of its task's phase is of the task's own
current run. -/
abbrev current (s : State) (r : Report) : Bool := reported s r == stands s r

/-- `reportPlaced` (doc.go rule 9a), as the copy tests it. -/
abbrev placed (s : State) (r : Report) : Bool := reportPlaced s (task s r) (place s r) r

/-- `lateReview` (doc.go rule 14b), as the copy tests it. -/
abbrev late (s : State) (r : Report) : Bool := current s r && lateReviewReport s (task s r) (row s r) (entry s r) r

end Case

/-- Whether `applied` holds `key`, and the first entry that does: the runner's read of whether a report spent its key
(`Spent`, `corerun/workflowcore/workflowcore.go:206-210` at 0d2156a2). No rule of `report` reads `applied` since rule 1
went (INFRA-6532 (a)), and Go's `appliedOf` went with it; the theorems read it to say which reports spend their key. -/
def appliedOf (applied : List Applied) (key : String) : Applied × Bool := Id.run do
  for a in applied do
    if a.key == key then
      return (a, true)
  return (default, false)

/-- Before every rule: a `returnTo` below 0. -/
def InvalidReturnTo (r : Report) : Prop := r.returnTo < 0

instance (r : Report) : Decidable (InvalidReturnTo r) := by unfold InvalidReturnTo; infer_instance

section Cases

variable (s : State) (r : Report)

/-- Past the check before every rule: `returnTo` not below 0. It reads no state since rules 1 and 2 went, and keeps
the state argument every case takes. -/
def Fresh (_ : State) (r : Report) : Prop := 0 ≤ r.returnTo

def NoRun : Prop :=
  Fresh s r ∧ r.serving = 0 ∧ (taskIndex s.tasks r.task).2 = true

def StaleAttempt : Prop :=
  Fresh s r ∧ r.serving ≠ 0 ∧ (r.serving ≠ s.generation ∨ r.generation ≠ s.generation)

def Serves : Prop :=
  Fresh s r ∧ (r.serving = 0 ∧ (taskIndex s.tasks r.task).2 = false ∨
    r.serving ≠ 0 ∧ r.serving = s.generation ∧ r.generation = s.generation)

/-- The exact run resolved by the report is an auxiliary run. This lookup precedes the ordinary
task lookup in `workflow/step.go` at `3981c903`. -/
def AuxiliaryReport (s : State) (r : Report) (run : Run) (read : AuxiliaryRead) : Prop :=
  exactReportRun s.runs r = some run ∧ run.auxiliaryRead = some read

/-- The report does not address an auxiliary run. An ordinary exact run is still admitted. -/
def NoAuxiliaryReport (s : State) (r : Report) : Prop :=
  (exactReportRun s.runs r).all (fun run => run.auxiliaryRead.isNone) = true

theorem no_auxiliary_route {s : State} {r : Report} (h : NoAuxiliaryReport s r) :
    auxiliaryReportRun s r = none := by
  cases hx : exactReportRun s.runs r with
  | none => simp [auxiliaryReportRun, hx]
  | some run =>
    cases hr : run.auxiliaryRead
    · simp [auxiliaryReportRun, hx, hr]
    · simp [NoAuxiliaryReport, hx, hr] at h

theorem AuxiliaryReport.lookup {s : State} {r : Report} {run : Run} {read : AuxiliaryRead}
    (h : AuxiliaryReport s r run read) : auxiliaryReportRun s r = some (run, read) := by
  simp [auxiliaryReportRun, h.1, h.2]


/-- The live auxiliary callback passed the run, plan, read and verdict checks. -/
def CheckedAuxiliaryCallback (s : State) (r : Report) (run : Run) (read : AuxiliaryRead) : Prop :=
  Serves s r ∧ r.role ≠ Architect ∧ AuxiliaryReport s r run read ∧ run.task = r.task ∧
    auxiliaryRunOpen s run = true ∧ (taskOf s.tasks run.task).2 = true ∧
    s.lingers = false ∧ s.outOfWorkflow = false ∧ r.commit = read.head ∧
    r.read.head = read.head ∧ r.read.task = run.task ∧ r.read.position = run.place ∧
    r.read.entry = run.entry ∧ r.read.inputs = read.inputs.getD [] ∧
    (r.verdict = VerdictPass ∨ r.verdict = VerdictFail)

abbrev auxiliaryReportResult (s : State) (r : Report) (run : Run) (read : AuxiliaryRead) :=
  attestationReport (taskOf s.tasks run.task).1.id ((read.inputs.getD []).map (·.key))
    r.failedTasks (r.verdict == VerdictFail)

def ValidAuxiliaryResult (s : State) (r : Report) (run : Run) (read : AuxiliaryRead) : Prop :=
  let result := auxiliaryReportResult s r run read
  result.2.1 = "" ∧ onMainFailure s result.1 = false

/-- A merger reporting while an extra read of its task is pending does not enter the ordinary
report clauses. This is the guard between the task lookup and the ordinary passed-task check. -/
def PendingAuxiliaryMerger (s : State) (r : Report) : Prop :=
  (r.role == Merger && auxiliaryPending s (Case.task s r).id 0) = true

/-- The two routes before the ordinary report guards: an extra run's callback, or a merger whose
task has an extra attestation pending. -/
def AuxiliaryRoute (s : State) (r : Report) : Prop :=
  Serves s r ∧ r.role ≠ Architect ∧
    ((∃ run read, AuxiliaryReport s r run read) ∨
      NoAuxiliaryReport s r ∧ (taskIndex s.tasks (scopeTask s r)).2 = true ∧ PendingAuxiliaryMerger s r)

def OfTask : Prop :=
  Serves s r ∧ r.role ≠ Architect ∧ (taskIndex s.tasks (scopeTask s r)).2 = true ∧
    (Case.task s r).state ≠ TaskPassed ∧ NoAuxiliaryReport s r ∧ ¬ PendingAuxiliaryMerger s r

def AnotherAuthor : Prop :=
  OfTask s r ∧ (Case.task s r).id ≠ "" ∧ Case.worker s r ≠ "" ∧ r.claim ≠ "" ∧ r.claim ≠ Case.worker s r

/-- Rule 7a (LEGION 2026-12-19 04:37:14Z, #10082 design row 3): `Owed` holds a start of the report's task at its place
and role above the entry of the run the report is checked against: that run is superseded. -/
def Supersedes : Prop :=
  supersedingEntry s.owed (Case.task s r).id (Case.place s r) r.role (Case.checked s r).entry >
    (Case.checked s r).entry

/-- The step's worker reports (rule 7), and the run it is read against is not superseded (rule 7a). -/
def OfTheWorker : Prop :=
  OfTask s r ∧ ((Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r) ∧
    ¬ Supersedes s r

/-- Rule 7a refuses the report: the step's worker reports, and the run it is read against is superseded. -/
def RunSuperseded : Prop :=
  OfTask s r ∧ ((Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r) ∧
    Supersedes s r

def EntryDiffers : Prop :=
  OfTheWorker s r ∧ r.entry ≠ 0 ∧ (Case.checked s r).entry ≠ 0 ∧ r.entry ≠ (Case.checked s r).entry

def StaleEntryAhead : Prop :=
  EntryDiffers s r ∧ (runsAt s (Case.stands s r) r.role = false ∨ r.entry > (Case.checked s r).entry)

def Answers : Prop :=
  (handoffOf (Case.stands s r)).1 ≠ "" ∧ (Case.checked s r).movedBack = false ∧ r.commit ≠ "" ∧
  r.commit = s.pullRequest.head

def StaleEntryBehind : Prop :=
  EntryDiffers s r ∧ runsAt s (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.checked s r).entry ∧
  ¬ Answers s r

/-- Rule 9a: `r` is of the phase its task stands at, and not of an active place of the task and that place's current
run (`reportPlaced`): phase alone would read it as current. -/
def OtherPlace : Prop := Case.reported s r = Case.stands s r ∧ Case.placed s r = false

/-- Past rules 8 and 9a. -/
def Judged : Prop :=
  OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧ ¬ OtherPlace s r

/-- Rule 9a refuses the report: past rule 8, of its task's phase at another place, of another task's run or a run at
another place, or of a task with no current run there. -/
def StalePlace : Prop :=
  OfTheWorker s r ∧ ¬ StaleEntryAhead s r ∧ ¬ StaleEntryBehind s r ∧ OtherPlace s r

def Current : Prop := Case.current s r = true

def Left : Prop :=
  leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true

abbrev site (s : State) (r : Report) : Int64 := Case.place s r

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

/-- The acceptance report guard (INFRA-3570 S4, `writesAcceptance`): past rule 10, the report would write the row of
an acceptance, the reporting task's or, through the role's highest-entry run, another task's. Only the owner's
sign-off completes an acceptance's row; `report` refuses such a report, spent, `ACCEPTANCE_IS_SIGN_OFF`. -/
def WritesAcceptance : Prop := writesAcceptance s (Case.task s r) (Case.row s r) = true

/-- Rules 10 to 15 refuse `r`, with the acceptance report guard between rules 10 and 11. Rule 10 refuses a report that
is neither current nor left its phase; rule 12 is no rule, since no task stops (doc.go:470-471). -/
def RefusedLater : Prop :=
  ¬ Current s r ∧ ¬ Left s r ∨ WritesAcceptance s r ∨ s.lingers = true ∨ ReturnRefused s r ∨ ForwardFenced s r ∨
  AttestationRefused s r ∨ BodyMismatch s r

def Invalid : Prop :=
  Serves s r ∧ (r.role = Architect ∨ NoAuxiliaryReport s r ∧
    ((taskIndex s.tasks (scopeTask s r)).2 = false ∨
      ¬ PendingAuxiliaryMerger s r ∧ (Case.task s r).state = TaskPassed)) ∨ Judged s r ∧ RefusedLater s r

def Taken : Prop := Judged s r ∧ ¬ RefusedLater s r

instance : Decidable (Fresh s r) := by unfold Fresh; infer_instance
instance : Decidable (NoRun s r) := by unfold NoRun; infer_instance
instance : Decidable (StaleAttempt s r) := by unfold StaleAttempt; infer_instance
instance : Decidable (Serves s r) := by unfold Serves; infer_instance
instance : Decidable (NoAuxiliaryReport s r) := by unfold NoAuxiliaryReport; infer_instance
instance : Decidable (PendingAuxiliaryMerger s r) := by unfold PendingAuxiliaryMerger; infer_instance
instance : Decidable (OfTask s r) := by unfold OfTask; infer_instance
instance : Decidable (AnotherAuthor s r) := by unfold AnotherAuthor; infer_instance
instance : Decidable (Supersedes s r) := by unfold Supersedes; infer_instance
instance : Decidable (OfTheWorker s r) := by unfold OfTheWorker; infer_instance
instance : Decidable (RunSuperseded s r) := by unfold RunSuperseded; infer_instance
instance : Decidable (EntryDiffers s r) := by unfold EntryDiffers; infer_instance
instance : Decidable (StaleEntryAhead s r) := by unfold StaleEntryAhead; infer_instance
instance : Decidable (Answers s r) := by unfold Answers; infer_instance
instance : Decidable (StaleEntryBehind s r) := by unfold StaleEntryBehind; infer_instance
instance : Decidable (OtherPlace s r) := by unfold OtherPlace; infer_instance
instance : Decidable (Judged s r) := by unfold Judged; infer_instance
instance : Decidable (StalePlace s r) := by unfold StalePlace; infer_instance
instance : Decidable (Current s r) := by unfold Current; infer_instance
instance : Decidable (Left s r) := by unfold Left; infer_instance
instance : Decidable (WritesAcceptance s r) := by unfold WritesAcceptance; infer_instance
instance : Decidable (ReturnRefused s r) := by unfold ReturnRefused; infer_instance
instance : Decidable (ForwardFenced s r) := by unfold ForwardFenced; infer_instance
instance : Decidable (AttestationRefused s r) := by unfold AttestationRefused; infer_instance
instance : Decidable (Takes s r) := by unfold Takes; infer_instance
instance : Decidable (BodyMismatch s r) := by unfold BodyMismatch; infer_instance
instance : Decidable (EndsRetro s r) := by unfold EndsRetro; infer_instance
instance : Decidable (RefusedLater s r) := by unfold RefusedLater; infer_instance
instance : Decidable (Invalid s r) := by unfold Invalid; infer_instance
instance : Decidable (Taken s r) := by unfold Taken; infer_instance

/-- Rule 14c as the copy's `attestationOf` refuses. -/
theorem attestationRefused_copy : AttestationRefused s r ↔
    (attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1 ≠
      "" := by
  rw [AttestationRefused, AttestRules.attestationOf_code]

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
    (binarySearchFunc x v cmp).1 < x.length ∧ cmp (x.getD (binarySearchFunc x v cmp).1 default) v = .eq := by
  revert h
  unfold binarySearchFunc
  simp only [Id.run_bind, Id.run_pure, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq, imp_self]

theorem mem_put_self [Inhabited α] (l : List α) (v : α) (cmp : α → α → Ordering) : v ∈ put l v cmp := by
  have hf := @binarySearchFunc_found _ _ _ l v cmp
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp
  · simp only [forall_const] at hf
    simp [List.mem_set hf.1]

theorem mem_put_of_mem [Inhabited α] {l : List α} {v y : α} {cmp : α → α → Ordering} (hy : y ∈ l)
    (hne : cmp y v ≠ .eq) : y ∈ put l v cmp := by
  have hf := @binarySearchFunc_found _ _ _ l v cmp
  unfold put
  rcases hb : binarySearchFunc l v cmp with ⟨i, found⟩
  rw [hb] at hf
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.mem_append, List.mem_cons]
    rw [← List.take_append_drop i l, List.mem_append] at hy
    rcases hy with h | h
    · exact Or.inl h
    · exact Or.inr (Or.inr h)
  · simp only [forall_const] at hf
    simp only [↓reduceIte]
    obtain ⟨j, hj, rfl⟩ := List.mem_iff_getElem.mp hy
    have hij : i ≠ j := by
      rintro rfl
      apply hne
      simpa [List.getD_eq_getElem?_getD, hj] using hf.2
    exact List.mem_iff_getElem.mpr ⟨j, by simpa using hj, by simp [hij]⟩

theorem rowOrder_eq {x y : Row}
    (h : ((compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = .eq) :
    x.task = y.task ∧ x.place = y.place ∧ x.role = y.role := by
  simp only [Ordering.then_eq_eq] at h
  exact ⟨Std.LawfulEqOrd.eq_of_compare h.1, Std.LawfulEqOrd.eq_of_compare h.2.1,
    Std.LawfulEqOrd.eq_of_compare h.2.2⟩

theorem mem_putRow_self (rows : List Row) (row : Row) : row ∈ putRow rows row := mem_put_self _ _ _

theorem mem_putRow_of_mem {rows : List Row} {row y : Row} (hy : y ∈ rows)
    (hne : ¬ (y.task = row.task ∧ y.place = row.place ∧ y.role = row.role)) : y ∈ putRow rows row :=
  mem_put_of_mem hy fun h => hne (rowOrder_eq h)

theorem mem_putRun_self (runs : List Run) (run : Run) : run ∈ putRun runs run := mem_put_self _ _ _

/-! ## Loops -/

theorem forIn_yield_induct {α β : Type} (l : List α) (init : β) (f : α → β → Id (ForInStep β))
    (P : List α → β → Prop) (h0 : P [] init)
    (hs : ∀ done a b, P done b → ∃ b', f a b = ForInStep.yield b' ∧ P (done ++ [a]) b') :
    P l (forIn l init f) := by
  suffices ∀ (l done : List α) (b : β), P done b → P (done ++ l) (forIn l b f) by
    simpa using this l [] init h0
  intro l
  induction l with
  | nil => intro done b h; simp only [List.append_nil]; exact h
  | cons a l ih =>
    intro done b h
    obtain ⟨b', hf, hP⟩ := hs done a b h
    rw [List.forIn_cons, hf]
    have := ih (done ++ [a]) b' hP
    rw [List.append_assoc, List.singleton_append] at this
    exact this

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
  | _, [], _ => ⟨rfl, rfl⟩
  | last, o :: os, a => by
    obtain ⟨h1, h2⟩ := emitted_append mk (last + 1) os a
    exact ⟨by simp [emitted, lastAfter, h1], by simp [lastAfter, h2]⟩

theorem mem_emitted {mk : Owed → Effect} :
    ∀ {last : Core.EffectID} {l : List Owed} {f : Effect}, f ∈ emitted mk last l →
      ∃ o ∈ l, f = { mk o with id := f.id }
  | _, [], _, h => by simp [emitted] at h
  | last, o :: os, f, h => by
    simp only [emitted, List.mem_cons] at h
    rcases h with rfl | h
    · exact ⟨o, by simp, rfl⟩
    · obtain ⟨o', ho', hf⟩ := mem_emitted h
      exact ⟨o', List.mem_cons_of_mem _ ho', hf⟩

theorem emitted_mem {mk : Owed → Effect} :
    ∀ {last : Core.EffectID} {l : List Owed} {o : Owed}, o ∈ l →
      ∃ f ∈ emitted mk last l, f = { mk o with id := f.id }
  | _, [], _, h => by simp at h
  | last, o' :: os, o, h => by
    simp only [List.mem_cons] at h
    rcases h with rfl | h
    · exact ⟨{ mk o with id := last + 1 }, by simp [emitted], rfl⟩
    · obtain ⟨f, hf, he⟩ := emitted_mem (mk := mk) (last := last + 1) h
      exact ⟨f, by simp only [emitted, List.mem_cons]; exact Or.inr hf, he⟩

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
        «at» := st.«at» } := by
  unfold closeOwed
  simp only [Id.run_bind]
  generalize hres : (forIn st.s.owed (st, ([] : List Owed)) _ : Id (Stepping × List Owed)) = res
  obtain ⟨h1, h2⟩ : res.run.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (closeOf st.s.issue outcome) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } ∧
      res.run.2 = st.s.owed.filter (fun o => !m o) := by
    rw [← hres]
    refine forIn_yield_induct (P := fun done (b : Stepping × List Owed) =>
      b.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (done.filter m) },
          effects := st.effects ++ emitted (closeOf st.s.issue outcome) st.s.lastEffect (done.filter m),
          «at» := st.«at» } ∧
      b.2 = done.filter (fun o => !m o)) _ _ _ ⟨by simp [lastAfter, emitted], by simp⟩ ?_
    rintro done a ⟨b1, b2⟩ ⟨h1, h2⟩
    simp only at h1 h2
    subst h1 h2
    obtain ⟨he, hl⟩ := emitted_append (closeOf st.s.issue outcome) st.s.lastEffect (done.filter m) a
    by_cases hm : m a = true
    · refine ⟨_, by simp only [hm, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm, he, hl, emit, closeOf]
    · refine ⟨_, by simp only [hm, Bool.not_false, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm]
  rw [h1, h2]
  by_cases hlen : (st.s.owed.filter (fun o => !m o)).length = st.s.owed.length
  · have hall : st.s.owed.filter (fun o => !m o) = st.s.owed :=
      List.filter_eq_self.mpr (List.length_filter_eq_length_iff.mp hlen)
    simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, hall]
  · simp only [bne_iff_ne, ne_eq, hlen, not_false_eq_true, ↓reduceIte, Id.run_pure]

theorem mootOwed_eq (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    mootOwed st m by_ =
      { s := { st.s with owed := st.s.owed.filter (fun o => !m o),
                         lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
        effects := st.effects ++ emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m),
        «at» := st.«at» } := by
  unfold mootOwed
  simp only [Id.run_bind]
  generalize hres : (forIn st.s.owed (st, ([] : List Owed)) _ : Id (Stepping × List Owed)) = res
  obtain ⟨h1, h2⟩ : res.run.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (st.s.owed.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue by_) st.s.lastEffect (st.s.owed.filter m),
          «at» := st.«at» } ∧
      res.run.2 = st.s.owed.filter (fun o => !m o) := by
    rw [← hres]
    refine forIn_yield_induct (P := fun done (b : Stepping × List Owed) =>
      b.1 =
        { s := { st.s with lastEffect := lastAfter st.s.lastEffect (done.filter m) },
          effects := st.effects ++ emitted (mootOf st.s.issue by_) st.s.lastEffect (done.filter m),
          «at» := st.«at» } ∧
      b.2 = done.filter (fun o => !m o)) _ _ _ ⟨by simp [lastAfter, emitted], by simp⟩ ?_
    rintro done a ⟨b1, b2⟩ ⟨h1, h2⟩
    simp only at h1 h2
    subst h1 h2
    obtain ⟨he, hl⟩ := emitted_append (mootOf st.s.issue by_) st.s.lastEffect (done.filter m) a
    by_cases hm : m a = true
    · refine ⟨_, by simp only [hm, Bool.not_true, Bool.false_eq_true, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm, he, hl, emit, mootOf]
    · refine ⟨_, by simp only [hm, Bool.not_false, ↓reduceIte]; rfl, ?_⟩
      simp [List.filter_append, hm]
  rw [h1, h2]
  by_cases hlen : (st.s.owed.filter (fun o => !m o)).length = st.s.owed.length
  · have hall : st.s.owed.filter (fun o => !m o) = st.s.owed :=
      List.filter_eq_self.mpr (List.length_filter_eq_length_iff.mp hlen)
    simp only [bne_self_eq_false, Bool.false_eq_true, ↓reduceIte, Id.run_pure, hall]
  · simp only [bne_iff_ne, ne_eq, hlen, not_false_eq_true, ↓reduceIte, Id.run_pure]

/-- `clearRejoinedRound` writes the rows and the linked pull requests alone: each row of the entered step's key is the
`rejoinedRow`, and at a reviewer's step no linked pull request holds a decision (LEGION 2026-12-19 11:30:16Z). -/
theorem clearRejoinedRound_eq (st : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    clearRejoinedRound st t place step =
      { st with s.rows := st.s.rows.map (fun row =>
                  if row.task == t.id && row.place == place && row.role == step.role then rejoinedRow row step.phase
                  else row),
                s.linked := if step.role == Reviewer then withoutLinkedDecisions st.s.linked else st.s.linked } := by
  unfold clearRejoinedRound
  dsimp only [Id.run, pure, bind]
  split <;> rfl

/-- `clearRejoinedRound` changes no field but the rows and the linked pull requests. -/
theorem clearRejoinedRound_frame (st : Stepping) (t : Task) (place : Int64) (step : LineStep) :
    ∃ rows linked, clearRejoinedRound st t place step = { st with s.rows := rows, s.linked := linked } :=
  ⟨_, _, clearRejoinedRound_eq st t place step⟩

theorem mem_emitted_moot {issue : String} {by_ : Core.Withdrawal} {last : Core.EffectID} {l : List Owed} {f : Effect}
    (h : f ∈ emitted (mootOf issue by_) last l) : f.kind = EffectMoot ∧ f.moot.by_ = by_ := by
  obtain ⟨o, -, hf⟩ := mem_emitted h
  rw [hf]
  exact ⟨rfl, rfl⟩

theorem mem_emitted_close {issue outcome : String} {last : Core.EffectID} {l : List Owed} {f : Effect}
    (h : f ∈ emitted (closeOf issue outcome) last l) : f.kind = EffectClose := by
  obtain ⟨o, -, hf⟩ := mem_emitted h
  rw [hf]
  rfl

/-- What a task's leaving writes (`leftFrom`, LEGION 2026-12-19 04:37:14Z): only Owed, LastEffect and the moots it
appends. -/
theorem leftFrom_eq (st : Stepping) (t : Task) (d : Int64) :
    ∃ ow L m, leftFrom st t d = { st with s := { st.s with owed := ow, lastEffect := L }, effects := st.effects ++ m } ∧
      ∀ e ∈ m, e.kind = EffectMoot ∧ e.moot.by_ = Core.NoLongerWanted := by
  unfold leftFrom
  split
  · rw [mootOwed_eq]
    exact ⟨_, _, _, rfl, fun e he => mem_emitted_moot he⟩
  · exact ⟨st.s.owed, st.s.lastEffect, [], by rw [List.append_nil], by simp⟩

/-- A task's leaving reads and writes no task: it commutes with writing one. -/
theorem leftFrom_put (p : Stepping) (t : Task) (d : Int64) (k : Nat) (u : Task) :
    { leftFrom p t d with s.tasks := putTask (leftFrom p t d).s.tasks k u } =
      leftFrom { p with s.tasks := putTask p.s.tasks k u } t d := by
  unfold leftFrom
  split
  · rw [mootOwed_eq, mootOwed_eq]
  · rfl

/-! ### The step's methods -/

theorem emit_eq (st : Stepping) (e : Effect) :
    emit st e =
      (st.s.lastEffect + 1,
       { s := { st.s with lastEffect := st.s.lastEffect + 1 },
         effects := st.effects ++ [{ e with id := st.s.lastEffect + 1 }], «at» := st.«at» }) := rfl

theorem owe_eq (st : Stepping) (kind : EffectKind) (o : Owe) :
    owe st kind o =
      { s := { st.s with
          lastEffect := st.s.lastEffect + 1 + 1,
          owed := st.s.owed ++ [
            { effect := st.s.lastEffect + 1, claim := o.claim, task := o.task, place := o.place
              role := o.role, entry := o.entry, auxiliary := o.auxiliaryRead.isSome }] },
        effects := st.effects ++ owedEffects st.s kind (st.s.lastEffect + 1) o, «at» := st.«at» } := by
  simp [owe, emit, owedEffects]

theorem rowOf_cons (x : Row) (rows : List Row) (task : String) (place : Int64) (role : String) :
    rowOf (x :: rows) task place role =
      if (x.task == task && x.place == place && x.role == role) = true then (x, true)
      else rowOf rows task place role := by
  unfold rowOf
  simp only [List.forIn_cons]
  split <;> rfl

theorem rowOf_key {rows : List Row} {task : String} {place : Int64} {role : String}
    (h : (rowOf rows task place role).2 = true) :
    (rowOf rows task place role).1.task = task ∧ (rowOf rows task place role).1.place = place ∧
      (rowOf rows task place role).1.role = role := by
  induction rows with
  | nil => simp [rowOf] at h
  | cons x rows ih =>
    rw [rowOf_cons] at h ⊢
    split
    · rename_i hx
      simpa [and_assoc] using hx
    · rename_i hx
      simp only [hx, Bool.false_eq_true, ↓reduceIte] at h
      exact ih h

theorem rowAt_key (rows : List Row) (task : String) (place : Int64) (role : String) :
    (rowAt rows task place role).task = task ∧ (rowAt rows task place role).place = place ∧
      (rowAt rows task place role).role = role := by
  have hk := @rowOf_key rows task place role
  unfold rowAt
  rcases hr : rowOf rows task place role with ⟨row, ok⟩
  rw [hr] at hk
  cases ok
  · simp
  · simpa using hk



/-! ## A case's facts, in the Bool forms the copy tests -/

theorem behindClause_eq_empty {rb : Bool} {c h : String} {mb : Bool} :
    behindClause rb c h mb = "" ↔ rb = true ∧ mb = false ∧ c ≠ "" ∧ c = h := by
  constructor
  · intro he
    simp only [behindClause, apply_ite Id.run, Id.run_pure] at he
    cases rb <;> cases mb <;> by_cases hc : c = "" <;> by_cases hch : c = h <;> by_cases hh : h = "" <;>
      simp_all
  · rintro ⟨rfl, rfl, hc, rfl⟩
    simp only [behindClause, apply_ite Id.run, Id.run_pure]
    simp [hc]

theorem Fresh.bools {s : State} {r : Report} (h : Fresh s r) : ¬ r.returnTo < 0 :=
  Int64.not_lt.mpr h

/-- Rule 3 passes: the branch on `serving` goes on to rule 4 on either side. -/
theorem ite_serves {s : State} {r : Report} {α : Type} {x y z : α} (h : Serves s r) :
    (if (r.serving == 0) = true then (if (taskIndex s.tasks r.task).snd = true then x else y)
      else (if (r.serving != s.generation || r.generation != s.generation) = true then z else y)) = y := by
  obtain ⟨-, ⟨h0, hf⟩ | ⟨h0, h1, h2⟩⟩ := h
  · simp [h0, hf]
  · have h0' : (r.serving == 0) = false := beq_eq_false_iff_ne.mpr h0
    have h12 : (r.serving != s.generation || r.generation != s.generation) = false := by
      simp only [h1, h2, bne_self_eq_false, Bool.or_self]
    simp only [h0', h12, Bool.false_eq_true, ↓reduceIte]

theorem OfTask.bools {s : State} {r : Report} (h : OfTask s r) :
    (r.role == Architect) = false ∧ (taskIndex s.tasks (scopeTask s r)).snd = true ∧
    ((Case.task s r).state == TaskPassed) = false := by
  obtain ⟨-, h1, h2, h3, -, -⟩ := h
  exact ⟨beq_eq_false_iff_ne.mpr h1, h2, beq_eq_false_iff_ne.mpr h3⟩

theorem OfTask.noAuxiliary {s : State} {r : Report} (h : OfTask s r) : NoAuxiliaryReport s r :=
  h.2.2.2.2.1

theorem OfTask.notPending {s : State} {r : Report} (h : OfTask s r) :
    (r.role == Merger && auxiliaryPending s (Case.task s r).id 0) = false :=
  Bool.eq_false_iff.mpr h.2.2.2.2.2

theorem worker_bool {i w c : String} (h : i = "" ∨ w = "" ∨ c = "" ∨ c = w) :
    (i != "" && w != "" && c != "" && c != w) = false := by
  rcases h with h | h | h | h <;> simp only [h, bne_self_eq_false, Bool.and_false, Bool.false_and]

/-- Rule 7 passes, in the two forms the copy tests the worker in. -/
theorem worker_disj_bools {s : State} {r : Report}
    (hw : (Case.task s r).id = "" ∨ Case.worker s r = "" ∨ r.claim = "" ∨ r.claim = Case.worker s r) :
    (((stepAt (Case.task s r) (Case.place s r)).snd && !(Case.entryOf s r).snd) = true →
      ((Case.task s r).id != "" && claimOf s (Case.task s r) (Case.place s r) != "" && r.claim != "" &&
        r.claim != claimOf s (Case.task s r) (Case.place s r)) = false) ∧
    (¬ ((stepAt (Case.task s r) (Case.place s r)).snd && !(Case.entryOf s r).snd) = true →
      ((Case.task s r).id != "" && (Case.checked s r).claim != "" && r.claim != "" &&
        r.claim != (Case.checked s r).claim) = false) := by
  constructor
  · intro hc
    simp only [Case.worker, hc, ↓reduceIte] at hw
    exact worker_bool hw
  · intro hc
    simp only [Case.worker, hc, Bool.false_eq_true, ↓reduceIte] at hw
    exact worker_bool hw

theorem OfTheWorker.bools {s : State} {r : Report} (h : OfTheWorker s r) :
    (((stepAt (Case.task s r) (Case.place s r)).snd && !(Case.entryOf s r).snd) = true →
      ((Case.task s r).id != "" && claimOf s (Case.task s r) (Case.place s r) != "" && r.claim != "" &&
        r.claim != claimOf s (Case.task s r) (Case.place s r)) = false) ∧
    (¬ ((stepAt (Case.task s r) (Case.place s r)).snd && !(Case.entryOf s r).snd) = true →
      ((Case.task s r).id != "" && (Case.checked s r).claim != "" && r.claim != "" &&
        r.claim != (Case.checked s r).claim) = false) :=
  worker_disj_bools h.2.1

/-- Rules 7 and 7a pass, in the forms the copy tests: the worker's refusal and the superseded run's refusal are not
taken. -/
theorem OfTheWorker.bool {s : State} {r : Report} (h : OfTheWorker s r) :
    ((Case.task s r).id != "" && Case.worker s r != "" && r.claim != "" && r.claim != Case.worker s r) = false ∧
      ¬ supersedingEntry s.owed (Case.task s r).id (Case.place s r) r.role (Case.checked s r).entry >
        (Case.checked s r).entry :=
  ⟨worker_bool h.2.1, h.2.2⟩

/-- Rule 8 passes: none of its refusals answers. -/
theorem entry8_bools {s : State} {r : Report} (hw : OfTheWorker s r) (ha : ¬ StaleEntryAhead s r)
    (hb : ¬ StaleEntryBehind s r)
    (hD : (r.entry != 0 && (Case.checked s r).entry != 0 && r.entry != (Case.checked s r).entry) = true) :
    runsAt s (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.checked s r).entry ∧
      behindClause ((handoffOf (Case.stands s r)).fst != "") r.commit s.pullRequest.head
        (Case.checked s r).movedBack = "" := by
  have hd : EntryDiffers s r := ⟨hw, by simpa only [Bool.and_eq_true, bne_iff_ne, and_assoc] using hD⟩
  have h1 : runsAt s (Case.stands s r) r.role = true := by
    cases hc : runsAt s (Case.stands s r) r.role
    · exact absurd ⟨hd, Or.inl hc⟩ ha
    · rfl
  have h2 : ¬ r.entry > (Case.checked s r).entry := fun hc => ha ⟨hd, Or.inr hc⟩
  have h3 : Answers s r := Classical.byContradiction fun hc => hb ⟨hd, h1, h2, hc⟩
  obtain ⟨h31, h32, h33, h34⟩ := h3
  exact ⟨h1, h2, behindClause_eq_empty.mpr ⟨by simpa only [bne_iff_ne] using h31, h32, h33, h34⟩⟩

/-- Rule 9a refuses `r` exactly where its test holds. -/
theorem otherPlace_bool {s : State} {r : Report} :
    (Case.reported s r == Case.stands s r && !Case.placed s r) = true ↔ OtherPlace s r := by
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true', OtherPlace]

/-- Rules 8 and 9a pass, in the Bool forms the copy tests. -/
theorem Judged.entry_bools {s : State} {r : Report} (h : Judged s r) :
    ((r.entry != 0 && (Case.checked s r).entry != 0 && r.entry != (Case.checked s r).entry) = true →
      runsAt s (Case.stands s r) r.role = true ∧ ¬ r.entry > (Case.checked s r).entry ∧
        behindClause ((handoffOf (Case.stands s r)).fst != "") r.commit s.pullRequest.head
          (Case.checked s r).movedBack = "") ∧
    (Case.reported s r == Case.stands s r && !Case.placed s r) = false :=
  ⟨entry8_bools h.1 h.2.1 h.2.2.1, Bool.eq_false_iff.mpr fun hx => h.2.2.2 (otherPlace_bool.mp hx)⟩

/-- Rule 7 passes: the branch on the worker goes on on either side. -/
theorem ite_worker {c a b : Bool} {α : Type} {x z y : α} (ha : c = true → a = false)
    (hb : ¬ c = true → b = false) :
    (if c = true then (if a = true then x else y) else (if b = true then z else y)) = y := by
  by_cases hc : c = true
  · simp [hc, ha hc]
  · simp [hc, hb hc]

/-- Rule 8 passes. -/
theorem ite_entry8 {d ra : Bool} {gt : Prop} [Decidable gt] {cl : String} {α : Type} {x1 x2 x3 y : α}
    (h : d = true → ra = true ∧ ¬ gt ∧ cl = "") :
    (if d = true then (if (!ra) = true then x1 else if gt then x2 else if (cl != "") = true then x3 else y)
      else y) = y := by
  by_cases hd : d = true
  · obtain ⟨h1, h2, h3⟩ := h hd
    simp [hd, h1, h2, h3]
  · simp [hd]

/-- Rules 8 and 9a pass. -/
theorem ite_entry {d ra g : Bool} {gt : Prop} [Decidable gt] {cl : String} {α : Type} {x1 x2 x3 x4 y : α}
    (h : (d = true → ra = true ∧ ¬ gt ∧ cl = "") ∧ g = false) :
    (if d = true then (if (!ra) = true then x1 else if gt then x2 else if (cl != "") = true then x3 else
        if g = true then x4 else y)
      else if g = true then x4 else y) = y := by
  rw [ite_entry8 h.1, h.2]
  rfl

/-- Rule 13 passes. -/
theorem ite_return {p : Prop} [Decidable p] {w : String} {α : Type} {x y : α} (h : p → (w != "") = false) :
    (if p then (if (w != "") = true then x else y) else y) = y := by
  by_cases hp : p
  · simp [hp, h hp]
  · simp [hp]

theorem takes_bool {s : State} {r : Report} :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) = true ↔
      Takes s r := by
  simp only [Bool.and_eq_true, bne_iff_ne, beq_iff_eq, Takes]

theorem takes_false {s : State} {r : Report} (h : ¬ Takes s r) :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) = false :=
  Bool.eq_false_iff.mpr fun h' => h (takes_bool.mp h')

theorem returnBool_not {s : State} {r : Report} (h : ¬ ReturnRefused s r) :
    r.returnTo > 0 → (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = false :=
  fun hp => by simpa only [bne_eq_false_iff_eq] using Classical.byContradiction fun hw => h ⟨hp, hw⟩

/-- Rules 10 to 15 and the acceptance report guard refuse nothing of a taken report, in the Bool forms the copy tests.
The first part holds the guard with Lingers, so the readers that feed it to `simp` read both. -/
theorem RefusedLater.bools {s : State} {r : Report} (h : ¬ RefusedLater s r) :
    (s.lingers = false ∧ writesAcceptance s (Case.task s r) (Case.row s r) = false) ∧
    (r.returnTo > 0 →
      (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = false) ∧
    (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) (Case.current s r)).2 = false ∧
    ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)).2.1
      != "") = false ∧
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role &&
      r.body == "") = false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) &&
      r.body != "") = false := by
  simp only [RefusedLater, not_or] at h
  obtain ⟨-, hw, hl, hrt, hmf, hat, hb⟩ := h
  refine ⟨⟨by simpa only [Bool.not_eq_true] using hl, by simpa only [WritesAcceptance, Bool.not_eq_true] using hw⟩,
    returnBool_not hrt, by simpa [ForwardFenced] using hmf,
    by simpa [attestationRefused_copy] using hat, ?_, ?_⟩
  · simp only [Bool.and_eq_false_iff, bne_eq_false_iff_eq, beq_eq_false_iff_ne]
    by_cases ht : Takes s r
    · exact Or.inr fun hbody => hb (Or.inl ⟨ht, hbody⟩)
    · simp only [Takes, not_and] at ht
      by_cases h1 : (handoffOf (Case.reported s r)).fst = ""
      · exact Or.inl (Or.inl h1)
      · exact Or.inl (Or.inr (ht h1))
  · simp only [Bool.and_eq_false_iff, Bool.not_eq_false', Bool.and_eq_true, bne_iff_ne, beq_iff_eq,
      bne_eq_false_iff_eq]
    by_cases ht : Takes s r
    · exact Or.inl ht
    · exact Or.inr (Classical.byContradiction fun hbody => hb (Or.inr ⟨ht, hbody⟩))


/-! ## A taken report -/

/-- Only an ordinary owe of the reporting run can be closed as advanced. -/
def runMatch (s : State) (r : Report) (o : Owed) : Bool :=
  !o.auxiliary && o.task == (Case.entry s r).task && o.place == (Case.entry s r).place && o.role == r.role &&
    o.entry == (Case.entry s r).entry

theorem runMatch_auxiliary_control (s : State) (r : Report) :
    let e := Case.entry s r
    let o : Owed := { (default : Owed) with
      task := e.task, place := e.place, role := r.role, entry := e.entry, auxiliary := false }
    runMatch s r o = true ∧ runMatch s r { o with auxiliary := true } = false := by
  simp [runMatch]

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
  | merger {st : Stepping} (T : Task) (entry : Run) : Reach s t r st →
      Reach s t r (mergerCompleted st T r entry)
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
  | pullRequest {st : Stepping} (T : Task) (row : Row) (pr : PullRequest) : Reach s t r st →
      Reach s t r (tellPullRequestAtAnotherHead st T row pr r.gitHubUnread)
  | ite {a b : Stepping} {p : Prop} [Decidable p] : Reach s t r a → Reach s t r b → Reach s t r (if p then a else b)

/-- The output of a taken report: some stepping rule 17 reaches, after the attestations settle. -/
def Finishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, Reach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem ite_app {α β : Type} {p : Prop} [Decidable p] (f : α → β) (a b : α) :
    (if p then f a else f b) = f (if p then a else b) := by
  split <;> rfl

theorem ite_app2 {α γ β : Type} {p : Prop} [Decidable p] (f : α → γ → β) (a a' : α) (b b' : γ) :
    (if p then f a b else f a' b') = f (if p then a else a') (if p then b else b') := by
  split <;> rfl

open Lean Meta in
/-- Substitutes a `have` whose value is no function: the copy's data, not its join points. -/
simproc_decl zetaData (_) := fun e => do
  let .letE _ _ v b _ := e | return .continue
  if v.isLambda then return .continue
  return .visit { expr := b.instantiate1 v }

theorem finishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : Finishes s t r a.run) (hb : Finishes s t r b.run) :
    Finishes s t r (if p then a else b).run := by
  split
  · exact ha
  · exact hb

theorem finishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Finishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

/-- The kinds of a quiet effect. -/
def quietKind (k : EffectKind) : Bool :=
  k != EffectOpen && k != EffectClose && k != EffectMoot && k != EffectOweTask && k != EffectOweEntry &&
    k != EffectAwaitAgent

theorem quiet_of {f : Effect} (h : quietKind f.kind = true) : Quiet f := by
  simp only [quietKind, Bool.and_eq_true, bne_iff_ne] at h
  exact ⟨h.1.1.1.1.1, h.1.1.1.1.2, h.1.1.1.2, h.1.1.2, h.1.2, h.2⟩

/-- `Quiet` of an effect whose kind is a literal, by the kinds' spellings. -/
theorem quiet_iff (f : Effect) :
    Quiet f ↔ f.kind ≠ EffectOpen ∧ f.kind ≠ EffectClose ∧ f.kind ≠ EffectMoot ∧ f.kind ≠ EffectOweTask ∧
      f.kind ≠ EffectOweEntry ∧ f.kind ≠ EffectAwaitAgent := Iff.rfl

theorem finishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : Reach s t r st) :
    Finishes s t r (report.settleStep st) := ⟨st, h, rfl⟩

theorem quiet_kind {f : Effect} {k : EffectKind} (h : f.kind = k)
    (hk : k ≠ EffectOpen ∧ k ≠ EffectClose ∧ k ≠ EffectMoot ∧ k ≠ EffectOweTask ∧ k ≠ EffectOweEntry ∧
      k ≠ EffectAwaitAgent) : Quiet f := by
  subst h
  exact hk

theorem Reach.base' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (row : Row)
    (h : st = takenWith s t r row) : Reach s t r st := Reach.base row h

theorem Reach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect} (h : Reach s t r st)
    (hq : Quiet f) : Reach s t r (emit st f).2 := Reach.plain f hq h

theorem RefusedLater.left {s : State} {r : Report} (h : ¬ RefusedLater s r) (hc : ¬ Current s r) :
    leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := by
  simp only [RefusedLater, not_or] at h
  exact Classical.byContradiction fun hl => h.1 ⟨hc, hl⟩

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
theorem report_taken {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : Finishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6⟩ := RefusedLater.bools hR
  by_cases hC : Current s r
  · have fc : Case.current s r = true := hC
    simp only [Case.late, fc, Bool.true_and] at l3 l4
    simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report, reportBy]
    simp only [↓ite_serves hJ.1.1.1, ↓no_auxiliary_route hJ.1.1.noAuxiliary, hJ.1.1.notPending,
      ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
      Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
      Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Id.run_pure, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, fwk]
    repeat' (with_reducible apply finishes_ite)
    all_goals first | with_reducible apply finishes_settle | with_reducible apply finishes_settle'
    all_goals repeat' reach_step
    all_goals (apply Reach.base'; rfl)
  · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
    have hlf := RefusedLater.left hR hC
    simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4
    simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report, reportBy]
    simp only [↓ite_serves hJ.1.1.1, ↓no_auxiliary_route hJ.1.1.noAuxiliary, hJ.1.1.notPending,
      ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
      Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
      Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
      Bool.and_self, bne_self_eq_false, Id.run_pure, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, fwk, hlf]
    repeat' (with_reducible apply finishes_ite)
    all_goals first | with_reducible apply finishes_settle | with_reducible apply finishes_settle'
    all_goals repeat' reach_step
    all_goals (apply Reach.base'; rfl)



/-- Unfold `report` once, keeping its join points while it merges their calls, then decide the
branches the facts `ls` settle. -/
macro "navigate" "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic| (
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, report, reportBy];
  simp only [Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and,
    Bool.and_true, Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false,
    Bool.and_self, bne_self_eq_false, Id.run_pure, $ls,*]))

/-! ## The refusals -/

abbrev Case.attestationCode (s : State) (r : Report) : String :=
  AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r) (Case.late s r)

/-- The exact refused attestation that requests a fresh join of the reported task. -/
def StaleReadRejoins (s : State) (r : Report) (code : String) : Prop :=
  ((code == "ATTESTATION_STALE_READ" || code == "ATTESTATION_OLD_HEAD") &&
    staleListedJoin s (Case.task s r) && (joinInputs s.tasks (Case.task s r)).2) = true ∧
    code = Case.attestationCode s r

theorem StaleReadRejoins.code {s : State} {r : Report} {code : String} (h : StaleReadRejoins s r code) :
    code = "ATTESTATION_STALE_READ" ∨ code = "ATTESTATION_OLD_HEAD" := by
  have h' := h.1
  simp only [Bool.and_eq_true, Bool.or_eq_true, beq_iff_eq, and_assoc] at h'
  exact h'.1

theorem staleListedJoin_wait {s : State} {t : Task} (h : staleListedJoin s t = true) :
    t.wait = "" := by
  simp only [staleListedJoin, Bool.and_eq_true, beq_iff_eq, and_assoc] at h
  exact h.2.2.2.1

theorem staleListedJoin_offMain {s : State} {t : Task} (h : staleListedJoin s t = true) :
    onMain t = false := by
  simp only [staleListedJoin, Bool.and_eq_true, Bool.not_eq_true', and_assoc] at h
  exact h.2.1

theorem StaleReadRejoins.offMain {s : State} {r : Report} {code : String} (h : StaleReadRejoins s r code) :
    onMain (Case.task s r) = false := by
  have h' := h.1
  simp only [staleListedJoin, Bool.and_eq_true, Bool.not_eq_true', and_assoc] at h'
  exact h'.2.2.1

/-- A later refusal can spend its key, leave the stepping unchanged, or rejoin a stale listed read unspent. -/
def RefShape (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  (∃ code w, out = refuseSpent { s, effects := [], «at» := t } r code w) ∨
  (∃ status code w, out = refuse { s, effects := [], «at» := t } status code w) ∨
  (∃ code w, StaleReadRejoins s r code ∧
    out = refuse (rejoinAttester { s, effects := [], «at» := t }
      (taskIndex s.tasks (scopeTask s r)).1) 409 code w)

private theorem attestationRefusal_shape (s : State) (t : Core.Time) (r : Report) (code w : String)
    (hc : code = Case.attestationCode s r) :
    let base : Stepping := { s, effects := [], «at» := t }
    let next := if (code == "ATTESTATION_STALE_READ" || code == "ATTESTATION_OLD_HEAD") &&
          staleListedJoin s (Case.task s r) && (joinInputs s.tasks (Case.task s r)).2 then
        rejoinAttester base (taskIndex s.tasks (scopeTask s r)).1
      else base
    RefShape s t r (refuse next 409 code w) := by
  dsimp only
  split
  · rename_i h
    exact Or.inr (Or.inr ⟨code, w, ⟨h, hc⟩, rfl⟩)
  · exact Or.inr (Or.inl ⟨409, code, w, rfl⟩)

theorem report_invalidReturnTo {s : State} {t : Core.Time} {r : Report} (h : InvalidReturnTo r) :
    report s t r = refuse { s, effects := [], «at» := t } 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo) := by
  have h' : r.returnTo < 0 := h
  navigate [h']

theorem report_noRun {s : State} {t : Core.Time} {r : Report} (h : NoRun s r) :
    report s t r = servesNoRun { s, effects := [], «at» := t } (s.tasks.getD (taskIndex s.tasks r.task).1 default) r := by
  obtain ⟨hF, h0, hf⟩ := h
  have f0 := Fresh.bools hF
  navigate [f0, beq_iff_eq.mpr h0, hf]

theorem report_stale {s : State} {t : Core.Time} {r : Report} (h : StaleAttempt s r) :
    ∃ w, report s t r = refuseSpent { s, effects := [], «at» := t } r "HANDOFF_STALE_GENERATION" w := by
  obtain ⟨hF, h0, h1⟩ := h
  have f0 := Fresh.bools hF
  have h1' : (r.serving != s.generation || r.generation != s.generation) = true := by
    simpa only [Bool.or_eq_true, bne_iff_ne] using h1
  navigate [f0, beq_eq_false_iff_ne.mpr h0, h1']
  split <;> exact ⟨_, rfl⟩

/-- The live auxiliary callback is completed before any ordinary task or worker guard. -/
theorem report_auxiliary {s : State} {t : Core.Time} {r : Report} {run : Run} {read : AuxiliaryRead}
    (hs : Serves s r) (ha : r.role ≠ Architect) (hx : AuxiliaryReport s r run read)
    (hm : run.task = r.task) :
    report s t r = completeAuxiliary { s, effects := [], «at» := t } run read r := by
  navigate [↓ite_serves hs, Fresh.bools hs.1, beq_eq_false_iff_ne.mpr ha, hx.lookup, hm]

/-- An auxiliary callback cannot finish another task's run. -/
theorem report_auxiliary_other_task {s : State} {t : Core.Time} {r : Report} {run : Run} {read : AuxiliaryRead}
    (hs : Serves s r) (ha : r.role ≠ Architect) (hx : AuxiliaryReport s r run read)
    (hm : run.task ≠ r.task) :
    report s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_NOT_CURRENT_STEP"
      "the extra attestation belongs to another task" := by
  navigate [↓ite_serves hs, Fresh.bools hs.1, beq_eq_false_iff_ne.mpr ha, hx.lookup, bne_iff_ne.mpr hm]

/-- A merger with extra attestation pending is refused before checking its ordinary step. -/
theorem report_pending_auxiliary {s : State} {t : Core.Time} {r : Report}
    (hs : Serves s r) (ha : r.role ≠ Architect) (hx : NoAuxiliaryReport s r)
    (hf : (taskIndex s.tasks (scopeTask s r)).2 = true) (hp : PendingAuxiliaryMerger s r) :
    report s t r = refuse { s, effects := [], «at» := t } 409 "ATTESTATION_WAITING" attestationWaitingWords := by
  have hp' : (r.role == Merger && auxiliaryPending s
      (s.tasks.getD (taskIndex s.tasks (scopeTask s r)).1 default).id 0) = true := hp
  navigate [↓ite_serves hs, Fresh.bools hs.1, beq_eq_false_iff_ne.mpr ha,
    no_auxiliary_route hx, hf, hp']

theorem report_auxiliary_shape {s : State} {t : Core.Time} {r : Report} (h : AuxiliaryRoute s r) :
    (∃ run read, AuxiliaryReport s r run read ∧ run.task = r.task ∧
      report s t r = completeAuxiliary { s, effects := [], «at» := t } run read r) ∨
    ∃ code words, report s t r = refuse { s, effects := [], «at» := t } 409 code words := by
  obtain ⟨hs, ha, ⟨run, read, hx⟩ | ⟨hx, hf, hp⟩⟩ := h
  · by_cases hm : run.task = r.task
    · exact Or.inl ⟨run, read, hx, hm, report_auxiliary hs ha hx hm⟩
    · exact Or.inr ⟨_, _, report_auxiliary_other_task hs ha hx hm⟩
  · exact Or.inr ⟨_, _, report_pending_auxiliary hs ha hx hf hp⟩

theorem report_noTask {s : State} {t : Core.Time} {r : Report}
    (h : Serves s r ∧ (r.role = Architect ∨
      NoAuxiliaryReport s r ∧ ((taskIndex s.tasks (scopeTask s r)).2 = false ∨
        ¬ PendingAuxiliaryMerger s r ∧ (Case.task s r).state = TaskPassed))) :
    ∃ code w, report s t r = refuseSpent { s, effects := [], «at» := t } r code w := by
  obtain ⟨hS, hx⟩ := h
  have f0 := Fresh.bools hS.1
  by_cases ha : r.role = Architect
  · navigate [↓ite_serves hS, f0, beq_iff_eq.mpr ha]
    exact ⟨_, _, rfl⟩
  obtain ⟨hAux, hx⟩ := hx.resolve_left ha
  by_cases hf : (taskIndex s.tasks (scopeTask s r)).2 = false
  · navigate [↓ite_serves hS, ↓no_auxiliary_route hAux, f0, beq_eq_false_iff_ne.mpr ha, hf]
    exact ⟨_, _, rfl⟩
  obtain ⟨hPending, hp⟩ := hx.resolve_left hf
  have hf' : (taskIndex s.tasks (scopeTask s r)).2 = true := by simpa using hf
  navigate [↓ite_serves hS, ↓no_auxiliary_route hAux, f0, beq_eq_false_iff_ne.mpr ha, hf',
    Bool.eq_false_iff.mpr hPending, beq_iff_eq.mpr hp]
  exact ⟨_, _, rfl⟩

theorem report_author {s : State} {t : Core.Time} {r : Report} (h : AnotherAuthor s r) :
    ∃ w, report s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_NOT_THE_STEPS_WORKER" w := by
  obtain ⟨hT, hi, hw1, hw2, hw3⟩ := h
  have f0 := Fresh.bools hT.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hT
  have fwk : ((Case.task s r).id != "" && Case.worker s r != "" && r.claim != "" && r.claim != Case.worker s r) =
      true := by simp only [Bool.and_eq_true, bne_iff_ne]; exact ⟨⟨⟨hi, hw1⟩, hw2⟩, hw3⟩
  simp only [Case.worker] at fwk
  navigate [↓ite_serves hT.1, ↓no_auxiliary_route hT.noAuxiliary, hT.notPending, f0, g1, g2, g3, fwk]
  exact ⟨_, rfl⟩

/-- Rule 7a: a report read against a superseded run is refused `HANDOFF_RUN_SUPERSEDED`, and changes nothing: its key
unspent, no other effect. -/
theorem report_superseded {s : State} {t : Core.Time} {r : Report} (h : RunSuperseded s r) :
    ∃ w, report s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_RUN_SUPERSEDED" w := by
  obtain ⟨hT, hw, hsup⟩ := h
  have f0 := Fresh.bools hT.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hT
  have fwk := worker_bool hw
  simp only [Case.worker] at fwk
  have hs : supersedingEntry s.owed (Case.task s r).id (Case.place s r) r.role (Case.checked s r).entry >
      (Case.checked s r).entry := hsup
  navigate [↓ite_serves hT.1, ↓no_auxiliary_route hT.noAuxiliary, hT.notPending, f0, g1, g2, g3, fwk, hs]
  exact ⟨_, rfl⟩

theorem EntryDiffers.bool {s : State} {r : Report} (h : EntryDiffers s r) :
    (r.entry != 0 && (Case.checked s r).entry != 0 && r.entry != (Case.checked s r).entry) = true := by
  obtain ⟨-, h1, h2, h3⟩ := h
  simp only [Bool.and_eq_true, bne_iff_ne]
  exact ⟨⟨h1, h2⟩, h3⟩

theorem report_ahead {s : State} {t : Core.Time} {r : Report} (h : StaleEntryAhead s r) :
    ∃ code w, report s t r = refuse { s, effects := [], «at» := t } 409 code w := by
  obtain ⟨hd, ha⟩ := h
  have f0 := Fresh.bools hd.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hd.1.1
  have fwk := OfTheWorker.bool hd.1
  simp only [Case.worker] at fwk
  have fd := hd.bool
  rcases ha with ha | ha
  · navigate [↓ite_serves hd.1.1.1, ↓no_auxiliary_route hd.1.1.noAuxiliary, hd.1.1.notPending, f0, g1, g2, g3, fwk, fd, ha]
    exact ⟨_, _, rfl⟩
  · by_cases hra : runsAt s (Case.stands s r) r.role = true
    · navigate [↓ite_serves hd.1.1.1, ↓no_auxiliary_route hd.1.1.noAuxiliary, hd.1.1.notPending, f0, g1, g2, g3, fwk, fd, hra, ha]
      exact ⟨_, _, rfl⟩
    · navigate [↓ite_serves hd.1.1.1, ↓no_auxiliary_route hd.1.1.noAuxiliary, hd.1.1.notPending,
        f0, g1, g2, g3, fwk, fd, Bool.eq_false_iff.mpr hra]
      exact ⟨_, _, rfl⟩

/-- The owe of rule 8c: the run `checked` is owed to `r`'s claim again. -/
def staleOwe (s : State) (r : Report) : Owe :=
  { (default : Owe) with
    claim := r.claim, role := (Case.checked s r).role, task := (Case.checked s r).task,
    place := (Case.checked s r).place, phase := (stepAt (Case.task s r) (Case.checked s r).place).1.phase,
    entry := (Case.checked s r).entry, movedBack := (Case.checked s r).movedBack }

theorem report_behind {s : State} {t : Core.Time} {r : Report} (h : StaleEntryBehind s r) :
    ∃ w, report s t r =
      refuse (if runsFreeAt s.tasks (Case.checked s r).task (Case.checked s r).place then
          if owes s.owed r.claim (Case.checked s r) then
            (emit { s, effects := [], «at» := t } { (default : Effect) with
              kind := EffectOweEntry, owe := { staleOwe s r with resent := true } }).2
          else owe { s, effects := [], «at» := t } EffectOweEntry (staleOwe s r)
        else { s, effects := [], «at» := t }) 409 "HANDOFF_STALE_ENTRY" w := by
  obtain ⟨hd, hra, hgt, hans⟩ := h
  have f0 := Fresh.bools hd.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hd.1.1
  have fwk := OfTheWorker.bool hd.1
  simp only [Case.worker] at fwk
  have fd := hd.bool
  have hcl : (behindClause ((handoffOf (Case.stands s r)).fst != "") r.commit s.pullRequest.head
      (Case.checked s r).movedBack != "") = true := by
    rw [bne_iff_ne, ne_eq, behindClause_eq_empty]
    rintro ⟨h1, h2, h3, h4⟩
    exact hans ⟨by simpa only [bne_iff_ne] using h1, h2, h3, h4⟩
  navigate [↓ite_serves hd.1.1.1, ↓no_auxiliary_route hd.1.1.noAuxiliary, hd.1.1.notPending, f0, g1, g2, g3, fwk, fd, hra, hgt, hcl]
  exact ⟨_, rfl⟩

/-- Rule 9a: past rule 8, a report of its task's phase at another place than the task's active place, of another task's
run or a run at another place, or of a task with no current run there, is refused `HANDOFF_NOT_CURRENT_STEP`, and
changes nothing: its key unspent, no other effect. -/
theorem report_stalePlace {s : State} {t : Core.Time} {r : Report} (h : StalePlace s r) :
    ∃ w, report s t r = refuse { s, effects := [], «at» := t } 409 "HANDOFF_NOT_CURRENT_STEP" w := by
  obtain ⟨hw, ha, hb, hp⟩ := h
  have f0 := Fresh.bools hw.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hw.1
  have fwk := OfTheWorker.bool hw
  simp only [Case.worker] at fwk
  have fe := entry8_bools hw ha hb
  have hg := otherPlace_bool.mpr hp
  navigate [↓ite_serves hw.1.1, ↓no_auxiliary_route hw.1.noAuxiliary, hw.1.notPending,
    ↓ite_entry8 fe, f0, g1, g2, g3, fwk, hg]
  exact ⟨_, rfl⟩

theorem body_bools {s : State} {r : Report} (h : BodyMismatch s r) :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role && r.body == "") = true ∨
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role && r.body == "") = false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) && r.body != "") =
      true := by
  rcases h with ⟨hT, hb⟩ | ⟨hT, hb⟩
  · exact Or.inl (by rw [takes_bool.mpr hT]; simpa only [Bool.true_and, beq_iff_eq] using hb)
  · refine Or.inr ⟨?_, ?_⟩
    · rw [takes_false hT]; rfl
    · rw [takes_false hT]; simpa only [Bool.not_false, Bool.true_and, bne_iff_ne] using hb

theorem body_bools_not {s : State} {r : Report} (h : ¬ BodyMismatch s r) :
    ((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role && r.body == "") =
      false ∧
    (!((handoffOf (Case.reported s r)).fst != "" && (handoffOf (Case.reported s r)).snd == r.role) && r.body != "") =
      false := by
  by_cases hT : Takes s r
  · rw [takes_bool.mpr hT]
    have : r.body ≠ "" := fun hb => h (Or.inl ⟨hT, hb⟩)
    simp only [Bool.true_and, beq_eq_false_iff_ne.mpr this, Bool.not_true, Bool.false_and, and_self]
  · rw [takes_false hT]
    have : r.body = "" := Classical.byContradiction fun hb => h (Or.inr ⟨hT, hb⟩)
    simp only [this, Bool.false_and, bne_self_eq_false, Bool.and_false, and_self]

theorem returnBool {s : State} {r : Report} (h : ReturnRefused s r) :
    r.returnTo > 0 ∧ (returnRefusal s.issue (Case.task s r) (site s r) (Case.reported s r) r.returnTo != "") = true :=
  ⟨h.1, by simpa only [bne_iff_ne] using h.2⟩

local macro "navigateJudged" h:ident "[" ls:Lean.Parser.Tactic.simpLemma,* "]" : tactic => `(tactic|
  navigate [↓ite_serves ($h).1.1.1, ↓no_auxiliary_route ($h).1.1.noAuxiliary, ($h).1.1.notPending, $ls,*])

/-- Past rule 8, rules 10 to 15 and the acceptance report guard refuse the report, spent or not. -/
theorem report_later {s : State} {t : Core.Time} {r : Report} (hJ : Judged s r) (hRL : RefusedLater s r) :
    RefShape s t r (report s t r) := by
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  have fe := hJ.entry_bools
  by_cases hN : ¬ Current s r ∧ ¬ Left s r
  · obtain ⟨hc, hlf⟩ := hN
    have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
    have hl' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = false := Bool.eq_false_iff.mpr hlf
    navigateJudged hJ [↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hl']
    exact Or.inl ⟨_, _, rfl⟩
  -- The acceptance report guard (INFRA-3570 S4).
  by_cases hW : WritesAcceptance s r
  · have hw' : writesAcceptance s (Case.task s r) (Case.row s r) = true := hW
    by_cases hc : Current s r
    · have fc : Case.current s r = true := hc
      navigateJudged hJ [↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hw']
      exact Or.inl ⟨_, _, rfl⟩
    · have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
      have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true :=
        Classical.byContradiction fun h => hN ⟨hc, h⟩
      navigateJudged hJ [↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hlf', hw']
      exact Or.inl ⟨_, _, rfl⟩
  have hwf : writesAcceptance s (Case.task s r) (Case.row s r) = false := by
    simpa only [WritesAcceptance, Bool.not_eq_true] using hW
  have hA : Current s r ∨ ¬ Current s r ∧ Left s r := by
    by_cases hc : Current s r
    · exact Or.inl hc
    exact Or.inr ⟨hc, Classical.byContradiction fun hlf => hN ⟨hc, hlf⟩⟩
  rcases hA with hc | ⟨hc, hlf⟩
  · -- A current report.
    have fc : Case.current s r = true := hc
    by_cases hl : s.lingers = true
    · navigateJudged hJ [↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hwf, hl]
      exact Or.inl ⟨_, _, rfl⟩
    have hl' : s.lingers = false ∧ writesAcceptance s (Case.task s r) (Case.row s r) = false :=
      ⟨Bool.eq_false_iff.mpr hl, hwf⟩
    by_cases hRet : ReturnRefused s r
    · obtain ⟨hp, hw⟩ := returnBool hRet
      navigateJudged hJ [↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hl', hp, hw]
      exact Or.inl ⟨_, _, rfl⟩
    have hw := returnBool_not hRet
    by_cases hF : ForwardFenced s r
    · have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) true).2 = true := by
        simpa only [ForwardFenced, fc] using hF
      navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl', hF']
      exact Or.inl ⟨_, _, rfl⟩
    have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) true).2 = false := by
      simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
    by_cases hAt : AttestationRefused s r
    · have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1 != "") = true := by
        simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_iff_ne] using hAt
      navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl', hF', hAt']
      apply attestationRefusal_shape s t r
      simp only [AttestRules.attestationOf_code, Case.attestationCode, Case.late, fc, Bool.true_and]
    have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r true (lateReviewReport s (Case.task s r) (Case.row s r) (Case.entry s r) r)).2.1 != "") = false := by
      simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_eq_false_iff_eq,
        Decidable.not_not] using hAt
    by_cases hB : BodyMismatch s r
    · rcases body_bools hB with hb | ⟨hb1, hb2⟩
      · navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl', hF', hAt', hb]
        exact Or.inr (Or.inl ⟨_, _, _, rfl⟩)
      · navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hl', hF', hAt', hb1, hb2]
        exact Or.inr (Or.inl ⟨_, _, _, rfl⟩)
    rcases hRL with h | h | h | h | h | h | h
    · exact absurd hc h.1
    · exact absurd h hW
    · exact absurd h hl
    · exact absurd h hRet
    · exact absurd h hF
    · exact absurd h hAt
    · exact absurd h hB
  · -- A report that left its phase.
    have fc : Case.current s r = false := Bool.eq_false_iff.mpr hc
    have hlf' : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true := hlf
    by_cases hl : s.lingers = true
    · navigateJudged hJ [↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hlf', hwf, hl]
      exact Or.inl ⟨_, _, rfl⟩
    have hl' : s.lingers = false ∧ writesAcceptance s (Case.task s r) (Case.row s r) = false :=
      ⟨Bool.eq_false_iff.mpr hl, hwf⟩
    by_cases hRet : ReturnRefused s r
    · obtain ⟨hp, hw⟩ := returnBool hRet
      navigateJudged hJ [↓ite_entry fe, f0, g1, g2, g3, fwk, fc, hlf', hl', hp, hw]
      exact Or.inl ⟨_, _, rfl⟩
    have hw := returnBool_not hRet
    by_cases hF : ForwardFenced s r
    · have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) false).2 = true := by
        simpa only [ForwardFenced, fc] using hF
      navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf', hl', hF']
      exact Or.inl ⟨_, _, rfl⟩
    have hF' : (mergedForwardRefusal s (Case.task s r) r (Case.reported s r) false).2 = false := by
      simpa only [ForwardFenced, fc, Bool.not_eq_true] using hF
    by_cases hAt : AttestationRefused s r
    · have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1 != "") = true := by
        simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_iff_ne] using hAt
      navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf', hl', hF', hAt']
      apply attestationRefusal_shape s t r
      simp only [AttestRules.attestationOf_code, Case.attestationCode, Case.late, fc, Bool.false_and]
    have hAt' : ((attestationOf s (Case.task s r) (Case.row s r) (Case.entry s r) r false false).2.1 != "") = false := by
      simpa only [attestationRefused_copy, Case.late, fc, Bool.true_and, Bool.false_and, bne_eq_false_iff_eq,
        Decidable.not_not] using hAt
    by_cases hB : BodyMismatch s r
    · rcases body_bools hB with hb | ⟨hb1, hb2⟩
      · navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf', hl', hF', hAt', hb]
        exact Or.inr (Or.inl ⟨_, _, _, rfl⟩)
      · navigateJudged hJ [↓ite_entry fe, ↓ite_return hw, f0, g1, g2, g3, fwk, fc, hlf', hl', hF', hAt', hb1, hb2]
        exact Or.inr (Or.inl ⟨_, _, _, rfl⟩)
    rcases hRL with h | h | h | h | h | h | h
    · exact absurd hlf h.2
    · exact absurd h hW
    · exact absurd h hl
    · exact absurd h hRet
    · exact absurd h hF
    · exact absurd h hAt
    · exact absurd h hB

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
    P (forIn l init f) := by
  induction l generalizing init with
  | nil => exact h0
  | cons a l ih =>
    rw [List.forIn_cons]
    have h1 := hs a init h0
    generalize f a init = m at h1 ⊢
    cases m with
    | yield y =>
      have hy : P y := h1
      exact ih y hy
    | done y =>
      have hy : P y := h1
      exact hy


/-- A loop that either goes on with no answer or stops with the one answer `c`, and what follows it. -/
theorem bind_forIn_opt {α γ δ : Type} {c : Bool × Stepping} {Q : δ → Prop}
    (l : List α) (init : Option (Bool × Stepping) × γ)
    (f : α → Option (Bool × Stepping) × γ → Id (ForInStep (Option (Bool × Stepping) × γ)))
    (k : Option (Bool × Stepping) × γ → Id δ)
    (h0 : init.1 = none ∨ init.1 = some c)
    (hs : ∀ a b, b.1 = none ∨ b.1 = some c → (ForInStep.run (f a b)).1 = none ∨ (ForInStep.run (f a b)).1 = some c)
    (hk : ∀ p : Option (Bool × Stepping) × γ, p.1 = none ∨ p.1 = some c → Q (k p)) :
    Q (Id.run (forIn l init f >>= k)) := by
  have key : (Id.run (forIn l init f) : Option (Bool × Stepping) × γ).1 = none ∨
      (Id.run (forIn l init f) : Option (Bool × Stepping) × γ).1 = some c :=
    forIn_invariant l init f (fun p => p.1 = none ∨ p.1 = some c) h0 hs
  exact hk _ key

/-! ## Computations that may err (`Option`) -/

/-- Every result of an `Option` computation meets `I`. -/
def Opt {α : Type} (I : α → Prop) (o : Option α) : Prop := ∀ x, o = some x → I x

theorem opt_pure {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (pure a) := by
  intro x hx
  cases hx
  exact h

theorem opt_failure {α : Type} {I : α → Prop} : Opt I (failure : Option α) := by
  intro x hx
  cases hx

theorem opt_some {α : Type} {I : α → Prop} {a : α} (h : I a) : Opt I (some a) := by
  intro x hx
  cases hx
  exact h

theorem opt_bind {α β : Type} {I : β → Prop} {J : α → Prop} {m : Option α} {k : α → Option β}
    (hm : Opt J m) (hk : ∀ a, J a → Opt I (k a)) : Opt I (m >>= k) := by
  intro x hx
  cases hm' : m with
  | none => rw [hm'] at hx; cases hx
  | some a => rw [hm'] at hx; exact hk a (hm a hm') x hx

/-- A pass that errs (`failure`) has no result. -/
theorem opt_failure_bind {α β : Type} {I : β → Prop} {k : α → Option β} : Opt I ((failure : Option α) >>= k) :=
  opt_bind (J := fun _ => False) opt_failure fun _ hf => hf.elim

theorem opt_ite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : Opt I a)
    (hb : Opt I b) : Opt I (if c then a else b) := by
  split
  · exact ha
  · exact hb

/-- A branch, each side under its condition. -/
theorem opt_dite {α : Type} {I : α → Prop} {c : Prop} [Decidable c] {a b : Option α} (ha : c → Opt I a)
    (hb : ¬ c → Opt I b) : Opt I (if c then a else b) := by
  split
  · rename_i hc; exact ha hc
  · rename_i hc; exact hb hc

/-- A loop in `Option` keeps an invariant each pass keeps, whether the pass goes on or stops. -/
theorem opt_forIn {α β : Type} (l : List α) (init : β) (f : α → β → Option (ForInStep β)) (I : β → Prop)
    (h0 : I init) (hf : ∀ a ∈ l, ∀ b, I b → Opt (fun r => I r.value) (f a b)) : Opt I (forIn l init f) := by
  induction l generalizing init with
  | nil => exact opt_pure h0
  | cons a l ih =>
    rw [List.forIn_cons]
    refine opt_bind (hf a List.mem_cons_self init h0) fun r hr => ?_
    cases r with
    | done b => exact opt_pure hr
    | yield b => exact ih b hr fun a' ha' => hf a' (List.mem_cons_of_mem _ ha')

/--
What a round's approval writes: no effect, and nothing of the state but its attestations. The
attestations it writes are not stated here: `putAttestation` keeps the evidence it has when that
evidence is of a later attempt or entry, so a pass is not always recorded (see the note in
`C5.lean`'s report to `WorkflowProofsReport`).
-/
theorem approveAttestation_shape (st : Stepping) (t : Task) (row : Row) :
    EvidenceOnly st (approveAttestation st t row).2 ∧
    ((approveAttestation st t row).1 = false → (approveAttestation st t row).2 = st) ∧
    (attestedInputs st.s t t.«at» = [] → approveAttestation st t row = (true, st)) := by
  unfold approveAttestation
  simp only [Id.run_pure, Id.run_bind]
  split
  · exact ⟨⟨rfl, rfl⟩, fun h => absurd h (by simp), fun _ => rfl⟩
  split
  · refine ⟨⟨rfl, rfl⟩, fun _ => rfl, fun he => ?_⟩
    rename_i h1 h2
    exact absurd (by simp only [he, List.length_nil, beq_self_eq_true] : ((attestedInputs st.s t t.«at»).length == 0) = true) h1
  · rename_i h1 h2
    have hloop : ∀ l : List Attestation, ∀ init : Stepping, EvidenceOnly st init →
        EvidenceOnly st (Id.run (forIn l init fun a st' => pure (ForInStep.yield
          { st' with s.evidence := putAttestation st'.s.evidence a }))) := by
      intro l init h0
      refine forIn_invariant l init _ (fun st' => EvidenceOnly st st') h0 ?_
      rintro a st' ⟨he, hs⟩
      refine ⟨he, ?_⟩
      show ({ st'.s with evidence := putAttestation st'.s.evidence a } : State) = _
      rw [hs]
      rfl
    refine bind_forIn_opt (c := (false, st)) (init := (none, []))
      (Q := fun d => EvidenceOnly st d.2 ∧ (d.1 = false → d.2 = st) ∧
        (attestedInputs st.s t t.«at» = [] → d = (true, st))) _ _ _ (Or.inl rfl) ?_ ?_
    · intro id b hb
      repeat' split
      all_goals simp only [ForInStep.run]
      all_goals first
        | exact Or.inr rfl
        | exact Or.inl rfl
        | exact hb
    · rintro p (hp | hp)
      · simp only [hp]
        refine ⟨hloop _ st ⟨rfl, rfl⟩, fun h => absurd h (by simp), fun he => ?_⟩
        exact absurd (by simp only [he, List.length_nil, beq_self_eq_true] :
          ((attestedInputs st.s t t.«at»).length == 0) = true) h1
      · simp only [hp]
        exact ⟨⟨rfl, rfl⟩, fun _ => rfl, fun he => absurd (by simp only [he, List.length_nil, beq_self_eq_true] :
          ((attestedInputs st.s t t.«at»).length == 0) = true) h1⟩

/-- info: 'Workflow.approveAttestation_shape' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms approveAttestation_shape

end Workflow
