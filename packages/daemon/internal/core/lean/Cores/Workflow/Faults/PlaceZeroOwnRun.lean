import Cores.Workflow.SettleAttest

/-!
# PlaceZeroOwnRun: a report whose role works no step of its task read on the role's newest run

`report` here is the copy's `reportBy` (`Step.lean`) over another place-0 run: where the reporting role works no step of
the report's task (`rolePlace` 0), it reads the role's run of its highest entry on the issue (`roleEntryRun`), of any
task, and that run's row, where the copy reads the report's own run, of that task and role (`ownRunOn`, doc.go:449-453).
Every other line is the copy's: both check the worker and the entry there against the role's newest run (rules 7 to 8,
`checked`). A version of the plan that takes task `t`'s merge off its line leaves `t`'s merger run at place 0 (the
loader's `runOf`, `corerun/workflowcore/load.go`); `t`'s late merger completion, which names no entry, is then read on
`m`'s newer merger run: it completes `m`'s merge row and reports `m`'s step, so `m` stands at its merge with its merger's
report taken, whether `m` holds a pull request or not.

- `PlaceZeroOwnRow`: a report whose role works no step of its task, taken as a report of a phase its task left, leaves
  the row of every run of another task as it was: in the step's output on a plan that does not attest, and in the
  stepping the attestations then settle on one that attests, whose own moves are the settle's.
- `fires`: on `own` (`t`'s merger run under its own claim, `m`'s under none) the plant completes `m`'s merge row and
  names `m`'s step; the copy completes `t`'s own row at place 0 and names `t`'s step. `fires_shared`: under the merger's
  one claim, `m` holding an open pull request, the plant completes `m`'s merge row; the copy refuses the report, whose
  claim names `m`'s run, and writes no row.
- `refutes`: `PlaceZeroOwnRow` refuses the plant, on `own`.
- `control`: the copy meets `PlaceZeroOwnRow` (from `valid_report_advances`); `control_own`: where `t`'s run is the
  merger's newest, the plant is the copy, and both complete `t`'s own row. `control_worker`: where `m`'s newer merger
  run is under another claim than `t`'s report, both refuse it `HANDOFF_NOT_THE_STEPS_WORKER`, unspent, no row written.
  `control_same_phase`: a late report of the phase its task stands in, of a step the plan took off its line (the
  linter's, while `t` stands at its checker step), is refused by rule 9a, `HANDOFF_NOT_CURRENT_STEP`, by the plant as
  by the copy.
-/

namespace Workflow.Faults.PlaceZeroOwnRun

open Workflow

/-- The plant's place-0 read: the role's newest run of the issue, of any task. -/
def newestRun (s : State) (r : Report) (_ : String) : Run × Bool := roleEntryRun s.runs r.role

/-- The copy's `report` with its place-0 read changed: the role's newest run of the issue where the role works no step
of the task. -/
def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := reportBy newestRun s «at» r

/-- The copy's `step` over the planted `report`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report else Workflow.step s e

/-! ## The rule -/

/-- Every run of a task other than `r`'s keeps, in `rows`, the row `s` holds for it. -/
def OthersKept (s : State) (r : Report) (rows : List Row) : Prop :=
  ∀ u ∈ s.runs, u.task ≠ (Case.task s r).id → rowAt rows u.task u.place u.role = rowAt s.rows u.task u.place u.role

/-- Every `report_step` the step emits names `r`'s task: the run a move already ended whose step it records is `r`'s
own, read on its own run (`ownRunOn`), not another task's. -/
def ReportsOwnTask (s : State) (r : Report) (effects : List Effect) : Prop :=
  ∀ f ∈ effects, f.kind = EffectReportStep → f.step.task = (Case.task s r).id

/-- doc.go:444-448 and rule 10: a report whose role works no step of its task (`Case.place` 0), taken as the report of
a phase its task left, writes the row of no run of another task and names only its own task's step: in the step's output
on a plan that does not attest, and on one that attests in the stepping the attestations then settle (`Settles`), whose
own moves are the settle's. -/
def PlaceZeroOwnRow (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (t : Core.Time) (r : Report), Case.place s r = 0 → Taken s r → ¬ Current s r →
    PlanCases s (OthersKept s r (stepFn s (NewReport t r)).1.rows ∧ ReportsOwnTask s r (stepFn s (NewReport t r)).2)
      (∃ pre : Stepping, Settles pre (stepFn s (NewReport t r)) ∧ OthersKept s r pre.s.rows ∧ ReportsOwnTask s r pre.effects)

theorem rowAt_task (rows : List Row) (task : String) (place : Int64) (role : String) :
    (rowAt rows task place role).task = task := by
  rw [CaseRules.rowAt_rule]
  exact CaseRules.rowThere_task _ _ _ _

theorem ownRunOn_task {s : State} {r : Report} {task : String} (h : (ownRunOn s r task).2 = true) :
    (ownRunOn s r task).1.task = task := by
  rw [CaseRules.ownRunOn_eq] at h ⊢
  by_cases hc : ((reportedRun s r).2 && (reportedRun s r).1.task == task && (reportedRun s r).1.role == r.role) = true
  · rw [CaseRules.ite_t hc]
    simp only [Bool.and_eq_true, beq_iff_eq] at hc
    exact hc.1.2
  · rw [CaseRules.ite_f hc] at h
    exact absurd h (by decide)

/-- Where `r`'s role works no step of its task, the row `report` reads is that task's. -/
theorem caseRow_task {s : State} {r : Report} (h0 : Case.place s r = 0) :
    (Case.row s r).task = (Case.task s r).id := by
  have hp : (Case.place s r == 0) = true := by rw [h0]; rfl
  have he : Case.entryOf s r = ownRunOn s r (Case.task s r).id := by
    simp only [Case.entryOf, hp, ↓reduceIte]
  by_cases hr : (ownRunOn s r (Case.task s r).id).2 = true
  · have hc : (Case.place s r == 0 && (Case.entryOf s r).2) = true := by rw [he, hp, hr]; rfl
    simp only [Case.row, hc, ↓reduceIte, Case.entry, rowAt_task]
    rw [he]
    exact ownRunOn_task hr
  · have hc : (Case.place s r == 0 && (Case.entryOf s r).2) = false := by
      rw [he, hp]
      simpa using hr
    simp only [Case.row, hc, Bool.false_eq_true, ↓reduceIte, rowAt_task]

/-- The row rule 17 writes is the row `report` reads, completed: of its task where its role works no step of it. -/
theorem completedRow_task {s : State} {t : Core.Time} {r : Report} (h0 : Case.place s r = 0) :
    (completedRow s t r).task = (Case.task s r).id := by
  have hrated : (ratedRow s t r).task = (Case.row s r).task := by
    unfold ratedRow
    split <;> rfl
  have hc : (completedRow s t r).task = (ratedRow s t r).task := by
    unfold completedRow
    split <;> rfl
  rw [hc, hrated, caseRow_task h0]

theorem othersKept_putRow {s : State} {r : Report} {row : Row} (h : row.task = (Case.task s r).id) :
    OthersKept s r (putRow s.rows row) := by
  intro u _ hu
  unfold rowAt
  rw [SettleAttest.rowOf_putRow_ne (fun e => hu (e.symm.trans h))]

/-- Where `r`'s role works no step of its task and the report is taken as one of a phase its task left, the run
`report` reads is of that task: it left its phase only where its own run ran (`leftItsPhase`'s `ranUnreported`, so the
run is `given`), and at place 0 that run is `ownRunOn`'s, of the report's task. -/
theorem caseEntry_task {s : State} {r : Report} (h0 : Case.place s r = 0) (hT : Taken s r) (hnc : ¬ Current s r) :
    (Case.entry s r).task = (Case.task s r).id := by
  have hleft : leftItsPhase s (Case.task s r) (Case.row s r) (Case.entry s r) r = true :=
    RefusedLater.left hT.2 hnc
  rw [CaseRules.leftItsPhase_rule, decide_eq_true_iff] at hleft
  have hgiven : (Case.entry s r).given = true := hleft.2.2.2.1
  have hp : (Case.place s r == 0) = true := by rw [h0]; rfl
  have hent : Case.entry s r = (ownRunOn s r (Case.task s r).id).1 := by
    simp only [Case.entry, Case.entryOf, hp, ↓reduceIte]
  rw [hent]
  by_cases hc : ((reportedRun s r).2 && (reportedRun s r).1.task == (Case.task s r).id &&
      (reportedRun s r).1.role == r.role) = true
  · exact ownRunOn_task (by rw [CaseRules.ownRunOn_eq, CaseRules.ite_t hc])
  · exfalso
    rw [hent] at hgiven
    rw [CaseRules.ownRunOn_eq] at hgiven
    rw [CaseRules.ite_f hc] at hgiven
    exact absurd hgiven (by decide)

/-- The one `report_step` a taken place-0 report of a left phase emits names the report's task. -/
theorem reportStep_task {s : State} {t : Core.Time} {r : Report} (h0 : Case.place s r = 0) (hT : Taken s r)
    (hnc : ¬ Current s r) : ∀ g ∈ reportStep s t r, g.step.task = (Case.task s r).id := by
  intro g hg
  unfold reportStep at hg
  split at hg
  · rw [List.mem_singleton] at hg
    subst hg
    show (Case.entry s r).task = (Case.task s r).id
    exact caseEntry_task h0 hT hnc
  · exact absurd hg (by simp)

/-- `Same` keeps each effect, id apart: an effect of `a` has an effect of `b` of the same kind and step record. -/
theorem same_mem {a b : List Effect} (h : a.map unId = b.map unId) {f : Effect} (hf : f ∈ a) :
    ∃ g ∈ b, g.kind = f.kind ∧ g.step = f.step := by
  have hm : unId f ∈ b.map unId := h ▸ List.mem_map.mpr ⟨f, hf, rfl⟩
  obtain ⟨g, hg, hgf⟩ := List.mem_map.mp hm
  refine ⟨g, hg, ?_, ?_⟩
  · have := congrArg Effect.kind hgf; simpa only [unId] using this
  · have := congrArg Effect.step hgf; simpa only [unId] using this

/-- A list each of whose `report_step`s names the task gives a stepping whose output does too, id apart. -/
theorem reportsOwnTask_of_same {s : State} {r : Report} {effs L : List Effect}
    (hL : ∀ g ∈ L, g.kind = EffectReportStep → g.step.task = (Case.task s r).id)
    (h : effs.map unId = L.map unId) : ReportsOwnTask s r effs := by
  intro f hf hk
  obtain ⟨g, hg, hkind, hstep⟩ := same_mem h hf
  rw [← hstep]
  exact hL g hg (hkind.trans hk)

/-- CLOSED: the copy meets `PlaceZeroOwnRow`. A report of a phase its task left writes rule 17's rows
(`MergerOutcome`, `LeftOutcome`: `takenRows`), its completed row put over `s.rows`, and that row is the report's task's
(`completedRow_task`). -/
theorem control : PlaceZeroOwnRow Workflow.step := by
  intro s t r h0 hT hnc
  have hv := Workflow.valid_report_advances.at s t r
  have hrows : takenRows s t r = putRow s.rows (completedRow s t r) := by
    have hn : ¬ (Case.current s r = true ∧ Case.stands s r = StepPhase) := fun h => hnc h.1
    simp only [takenRows, hn, ↓reduceIte]
  have hk : ∀ rows, rows = takenRows s t r → OthersKept s r rows := by
    intro rows h
    rw [h, hrows]
    exact othersKept_putRow (completedRow_task h0)
  have hLm : ∀ g ∈ closes s r ++ [{ (default : Effect) with kind := EffectJudgeClose }] ++ reportStep s t r,
      g.kind = EffectReportStep → g.step.task = (Case.task s r).id := by
    intro g hg hki
    rcases List.mem_append.mp hg with hg | hg
    · rcases List.mem_append.mp hg with hg | hg
      · unfold closes at hg
        rw [mem_emitted_close hg] at hki
        exact absurd hki (by decide)
      · rw [List.mem_singleton] at hg; subst hg; exact absurd hki (by decide)
    · exact reportStep_task h0 hT hnc g hg
  have hLl : ∀ g ∈ closes s r ++ reportStep s t r,
      g.kind = EffectReportStep → g.step.task = (Case.task s r).id := by
    intro g hg hki
    rcases List.mem_append.mp hg with hg | hg
    · unfold closes at hg
      rw [mem_emitted_close hg] at hki
      exact absurd hki (by decide)
    · exact reportStep_task h0 hT hnc g hg
  by_cases hm : MergerCompletes s r
  · have hc := hv.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1 hT hnc hm
    refine ⟨fun ha => ⟨hk _ (hc.1 ha).2.2.2.1, reportsOwnTask_of_same hLm (hc.1 ha).2.2.2.2.2.2.2⟩, fun ha => ?_⟩
    obtain ⟨pre, hp, ho⟩ := hc.2 ha
    exact ⟨pre, hp, hk _ ho.2.2.2.1, reportsOwnTask_of_same hLm ho.2.2.2.2.2.2.2⟩
  · have hc := hv.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1 hT hnc hm
    refine ⟨fun ha => ⟨hk _ (hc.1 ha).2.2.2.1, reportsOwnTask_of_same hLl (hc.1 ha).2.2.2.2.2.2.2⟩, fun ha => ?_⟩
    obtain ⟨pre, hp, ho⟩ := hc.2 ha
    exact ⟨pre, hp, hk _ ho.2.2.2.1, reportsOwnTask_of_same hLl ho.2.2.2.2.2.2.2⟩

/-! ## The witness -/

def implStep (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true,
                              type := TypeImplementation }

def mergeStep (claim : String) : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim }

/-- `t` runs again at its implementer step, its merge off its line. -/
def tTask : Task := { (default : Task) with id := "t", line := [implStep "i"], «at» := 1, state := TaskRunning }

/-- `m` stands at its merge, its own pull request in state `pull`. -/
def mTask (claim pull : String) : Task :=
  { (default : Task) with id := "m", line := [implStep "i2", mergeStep claim], «at» := 2, state := TaskRunning,
                          pullState := pull, pullHead := if pull == "" then "" else "m1" }

/-- `t`'s merger run of entry 1 under `claim`, at place 0, recorded at merging. -/
def tRun (claim : String) : Run :=
  { (default : Run) with task := "t", place := 0, role := Merger, claim, entry := 1, given := true, phase := Merging }

def implRun : Run :=
  { (default : Run) with task := "t", place := 1, role := Implementer, claim := "i", entry := 1, given := true,
                         phase := Implementing }

/-- `m`'s merger run of entry 2 under `claim`, open, its row not written. -/
def mRun (claim : String) : Run :=
  { (default : Run) with task := "m", place := 2, role := Merger, claim, entry := 2, given := true, phase := Merging }

def state (mClaim pull : String) (runs : List Run) : State :=
  { (default : State) with issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", movedAt := 100,
                           tasks := [tTask, mTask mClaim pull], runs }

/-- `t`'s merger run under its own claim `c`, `m`'s under none. -/
def own : State := state "" "" [tRun "c", implRun, mRun ""]

/-- Both merger runs under the merger's one claim, `m` holding an open pull request. -/
def shared : State := state "merger" PullRequestOpen [tRun "merger", implRun, mRun "merger"]

/-- `t`'s merger run the merger's newest: `m`'s run not started. -/
def ownNewest : State := state "merger" "" [tRun "merger", implRun]

/-- `t`'s late merger completion under `claim`, naming no entry. -/
def lateMerger (claim : String) : Report :=
  { (default : Report) with key := "late-merger", claim, role := Merger, task := "t", generation := 3, serving := 3,
                            commit := "t1", summary := "merged", record := "rec-t", version := 1, session := "s-t" }

/-- On `own` the plant completes `m`'s merge row and names `m`'s step; the copy completes `t`'s own row at place 0 and
names `t`'s step, `m`'s row untouched. -/
theorem fires :
    (rowAt (step own (NewReport 200 (lateMerger "c"))).1.rows "m" 2 Merger).completed = 200 ∧
      (step own (NewReport 200 (lateMerger "c"))).2.map (fun f => (f.kind, f.step.task)) = [(EffectReportStep, "m")] ∧
      (rowAt (Workflow.step own (NewReport 200 (lateMerger "c"))).1.rows "m" 2 Merger).completed = 0 ∧
      (rowAt (Workflow.step own (NewReport 200 (lateMerger "c"))).1.rows "t" 0 Merger).completed = 200 ∧
      (Workflow.step own (NewReport 200 (lateMerger "c"))).2.map (fun f => (f.kind, f.step.task)) =
        [(EffectReportStep, "t")] := by
  decide +kernel

/-- Under the merger's one claim, `m` holding an open pull request: the plant completes `m`'s merge row and names `m`'s
step; the copy, the report's claim naming `m`'s run, reads no run of `t`, refuses it and writes no row. -/
theorem fires_shared :
    (rowAt (step shared (NewReport 200 (lateMerger "merger"))).1.rows "m" 2 Merger).completed = 200 ∧
      (step shared (NewReport 200 (lateMerger "merger"))).2.map (fun f => (f.kind, f.step.task)) =
        [(EffectReportStep, "m")] ∧
      (Workflow.step shared (NewReport 200 (lateMerger "merger"))).1.rows = [] ∧
      (Workflow.step shared (NewReport 200 (lateMerger "merger"))).2.map (fun f => (f.kind, f.refuse.code)) =
        [(EffectRefuse, "HANDOFF_NOT_CURRENT_PHASE")] := by
  decide +kernel

/-- CLOSED: `PlaceZeroOwnRow` refuses the plant: on `own`, `t`'s report is taken as a report of a phase `t` left, and
the plant writes `m`'s merge row. -/
theorem refutes : ¬ PlaceZeroOwnRow step := by
  intro h
  have hw := ((h own 200 (lateMerger "c") (by decide +kernel) (by decide +kernel) (by decide +kernel)).1 rfl).1
  have hm := congrArg Row.completed (hw (mRun "") (by decide +kernel) (by decide +kernel))
  exact absurd hm (by decide +kernel)

/-- The control on the witness's own run: where `t`'s run is the merger's newest, the plant is the copy, and the
report completes `t`'s own row at place 0. -/
theorem control_own :
    step ownNewest (NewReport 200 (lateMerger "merger")) = Workflow.step ownNewest (NewReport 200 (lateMerger "merger")) ∧
      (rowAt (Workflow.step ownNewest (NewReport 200 (lateMerger "merger"))).1.rows "t" 0 Merger).completed = 200 := by
  decide +kernel

/-- `t`'s merger run under its own claim `c`, `m`'s newer one under the merger's claim. -/
def otherClaim : State := state "merger" "" [tRun "c", implRun, mRun "merger"]

/-- The control of the worker check: it reads the role's newest run of the issue. `t`'s report under `c` is read on its
own run, but `m`'s newer merger run is under another claim, so the copy refuses it `HANDOFF_NOT_THE_STEPS_WORKER`,
unspent, and writes no row; the plant, whose place-0 read finds `m`'s run, gives the same answer. -/
theorem control_worker :
    step otherClaim (NewReport 200 (lateMerger "c")) = Workflow.step otherClaim (NewReport 200 (lateMerger "c")) ∧
      (Workflow.step otherClaim (NewReport 200 (lateMerger "c"))).2.map (fun f => (f.kind, f.refuse.code)) =
        [(EffectRefuse, "HANDOFF_NOT_THE_STEPS_WORKER")] ∧
      (Workflow.step otherClaim (NewReport 200 (lateMerger "c"))).1.rows = [] ∧
      (Workflow.step otherClaim (NewReport 200 (lateMerger "c"))).1.applied = [] := by
  decide +kernel

/-- `t` stands at its checker step, of a role of the deployment run as phase step; the linter's run of `t` at place 0
(the plan took the linter's step off `t`'s line), recorded at step, is the linter's newest. -/
def checkStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "checker", claim := "checker" }

def checkTask : Task := { (default : Task) with id := "t", line := [checkStep], «at» := 1, state := TaskRunning }

def samePhase : State :=
  { (default : State) with issue := "L-8", tree := "L-1", generation := 3, owner := "L-1/architect", movedAt := 100,
                           tasks := [checkTask],
                           runs := [{ (default : Run) with task := "t", place := 1, role := "checker", claim := "checker",
                                                           entry := 1, given := true, phase := StepPhase },
                                    { (default : Run) with task := "t", place := 0, role := "linter", claim := "linter-2",
                                                           entry := 1, given := true, phase := StepPhase }] }

/-- The linter's late pass of `t`, of its own run of entry 1. -/
def lateLinter : Report :=
  { (default : Report) with key := "late-linter", claim := "linter-2", role := "linter", task := "t", generation := 3,
                            serving := 3, entry := 1, commit := "t1", verdict := VerdictPass, summary := "lints clean" }

/-- The control of the phase the task stands in: the linter's late pass of `t`, of phase step while `t` stands at its
checker step, is of no active place of `t`, and rule 9a refuses it `HANDOFF_NOT_CURRENT_STEP`, unspent, in the copy;
the plant, whose place-0 read finds the same run (the linter's newest), gives the same answer. -/
theorem control_same_phase :
    step samePhase (NewReport 200 lateLinter) = Workflow.step samePhase (NewReport 200 lateLinter) ∧
      (Workflow.step samePhase (NewReport 200 lateLinter)).2.map (fun f => (f.kind, f.refuse.code)) =
        [(EffectRefuse, "HANDOFF_NOT_CURRENT_STEP")] := by
  decide +kernel

/-- The plant is the copy at every event that is not a report. -/
theorem control_other_events {s : State} {e : Event} (h : ¬ e.kind = EventReport) :
    step s e = Workflow.step s e := by
  simp only [step, beq_iff_eq, h, ↓reduceIte]

/-- info: 'Workflow.Faults.PlaceZeroOwnRun.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.PlaceZeroOwnRun.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.PlaceZeroOwnRun.fires_shared' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_shared
/-- info: 'Workflow.Faults.PlaceZeroOwnRun.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.PlaceZeroOwnRun.control_own' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_own
/-- info: 'Workflow.Faults.PlaceZeroOwnRun.control_worker' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_worker
/-- info: 'Workflow.Faults.PlaceZeroOwnRun.control_same_phase' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_same_phase

end Workflow.Faults.PlaceZeroOwnRun
