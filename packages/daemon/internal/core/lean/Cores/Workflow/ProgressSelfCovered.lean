import Cores.Workflow.ProgressCloseCx3
import Cores.Workflow.DoneOnly

/-!
# A passed task that implements holds its own current pass at each of its attesting places (`SelfCovered`, INFRA-6532)

`SelfCovered s`: each task of `s` that implements and passed holds, at each attesting place of its line and for each
input its step there reads (for a task that implements, itself: `attestedInputs`, `Attest.lean:118-125`), its own
evidence as `attesterCovered` reads it (`Attest.lean:650-661`): found by `evidenceOf`, of that input's current passed
head (`taskOf`), a pass. The read head is `PassReadHead`'s (`ProgressPassHead.lean`). `ProgressCloseCx.selfStale` and
`ProgressCloseCx3.selfFail` fail it (`selfStale_selfFail_fail`); a current pass keeps it (`selfCovered_control`).

What is proved here:

* `SelfCovered` reads the plan's attests, the evidence and each task's id, needs, line, state and passed head
  (`selfCovered_congr`); which engine writes keep it is the inductive form's (`ProgressSelfCoveredStep*`);
* `SelfCovered` is not kept by today's copy and contract: three routes, each from a state that keeps `Inv` and
  `SelfCovered`, by facts that meet `FactActs`, to a state that keeps `Inv` and fails `SelfCovered` (`r2_route`,
  `r3_route`, `r5_route`, kernel-checked). Each uses an act or a state the Go never makes, and the contract that
  excludes it is stated below, cited to the Go at daemon-cutover 1f57adef, with the theorem that the route breaks it
  (`rN_excluded`):
  - R2 (an own pass of an entry above every run of its role): a report whose run is in no run row, or older than the
    task's own pass: `ReportFresh`.
  - R3 (an attesting planning step): `AttestingShape`.
  - R5 (evidence not in key order): `EvidenceSorted`.
  Each of the three states still moves: the passed task's own pass is of an old head, so its read no longer stands
  and M4 reads it again (`r2_moves`, `r3_moves`, `r5_moves`, kernel-checked). The `¬ Progressing` conjunct these
  routes carried before the merge of cybermonklabs/legion#9982 is false on this copy, and was dropped.
  - R1 (the re-admission route of `ProgressCloseCx.cx_ownAttestationStale`'s docstring) no longer breaks
    `SelfCovered`: the started run's row makes the tester's report fresh, so its pass replaces the task's old one
    (`r1_covered`); `r1_route` and `r1_excluded` are deleted.
  - R4 and R4' (the engine's move of an implementing task past its test step, at a new passed head or with every
    field kept): `EngineWrite.engineMove` now refuses both, a move one place on only from a step that attests nothing
    (`EngineMoveAhead`, `r4_moves_refused`); `EngineMoveFields` and `EngineMovePlace`, the narrowings that excluded
    them before, stay stated (`r4_excluded`, `r4'_excluded`).

What is not proved here: that every core event keeps `SelfCovered` under these contracts. `SelfCovered` alone is not
inductive over the events: a task running past an attesting place carries no obligation, and passes later
(`moveOn`, `Step.lean:290-294`) with whatever its evidence holds. The inductive form needs, for every task that
implements and does not merge, its own current pass at each attesting place behind it, and its proof walks every
function of the step with a per-task frame (as `DoneOnlyWalk.lean` does for `KeepsDone`); the report's evidence write
must be shown accepted by `putAttestation` (`ReportFresh`) and found by `evidenceOf` (`EvidenceSorted`).
-/

namespace Workflow
namespace Progress

open Close.Cx

/-- **The invariant.** Each task that implements and passed holds, at each attesting place of its line and for each
input its step there reads, its own evidence as the coverage reads it: found, of the input's current passed head, a
pass. -/
def SelfCovered (s : State) : Prop :=
  ∀ t ∈ s.tasks, implements t = true → t.state = TaskPassed →
    ∀ k < t.line.length, isStepPlace t (Int64.ofNat (k + 1)) = true →
      ∀ id ∈ attestedInputs s t (Int64.ofNat (k + 1)),
        (evidenceOf s.evidence id t.id (Int64.ofNat (k + 1))).2 = true ∧
          (evidenceOf s.evidence id t.id (Int64.ofNat (k + 1))).1.sourceHead = (taskOf s.tasks id).1.passedHead ∧
          (evidenceOf s.evidence id t.id (Int64.ofNat (k + 1))).1.verdict = VerdictPass

instance (s : State) : Decidable (SelfCovered s) := by unfold SelfCovered; infer_instance

/-! ## The controls -/

/-- `selfStale` (own pass of `a` at `h0`, `a` passed at `h1`) and `selfFail` (own fail of `a` at `h1`) fail it. -/
theorem selfStale_selfFail_fail : ¬ SelfCovered selfStale ∧ ¬ SelfCovered selfFail := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- The same task with its own current pass keeps it: the check can pass. -/
theorem selfCovered_control :
    SelfCovered { selfStale with evidence := selfStale.evidence.map fun a => { a with sourceHead := "h1" } } := by
  decide +kernel

/-! ## What it reads -/

/-- What `SelfCovered` reads of a task: with the mark of a task carried from an ended change whose work did not merge,
which the attested inputs read (`attestedInputs`, LEGION 2026-12-19 07:25:55Z). -/
def selfView (t : Task) : String × List String × List LineStep × TaskState × String × Bool :=
  (t.id, t.needs, t.line, t.state, t.passedHead, t.endedUnmerged)

theorem shape_of_view {a b : List Task} (h : a.map selfView = b.map selfView) :
    a.map DoneOnly.shape = b.map DoneOnly.shape := by
  have := congrArg (List.map fun v : String × List String × List LineStep × TaskState × String × Bool =>
    (v.1, v.2.1, v.2.2.1, v.2.2.2.2.2)) h
  have e : DoneOnly.shape = fun x : Task => (x.id, x.needs, x.line, x.endedUnmerged) := rfl
  rw [e]
  simpa [List.map_map, Function.comp_def, selfView] using this

theorem getD_view {a b : List Task} (h : a.map selfView = b.map selfView) (i : Nat) :
    selfView (a.getD i default) = selfView (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  simp only [List.getD_eq_getElem?_getD]
  rcases ha : a[i]? with _ | x <;> rcases hb : b[i]? with _ | y <;> simp_all

theorem taskOf_view {a b : List Task} (h : a.map selfView = b.map selfView) (id : String) :
    (taskOf a id).1.passedHead = (taskOf b id).1.passedHead := by
  unfold taskOf
  rw [SettleAttest.taskIndex_ids (DoneOnly.ids_of_shape (shape_of_view h)) id]
  generalize taskIndex b id = p
  obtain ⟨i, ok⟩ := p
  cases ok
  · rfl
  · have := getD_view h i
    simp only [selfView, Prod.mk.injEq] at this
    exact this.2.2.2.2.1

/-- `SelfCovered` reads the plan's attests, the evidence and each task's id, needs, line, state and passed head. -/
theorem selfCovered_congr {s s' : State} (ha : s'.attests = s.attests) (he : s'.evidence = s.evidence)
    (hv : s'.tasks.map selfView = s.tasks.map selfView) (h : SelfCovered s) : SelfCovered s' := by
  intro t' ht' himp hp k hk hpl id hid
  obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem ht'
  have hlen : s'.tasks.length = s.tasks.length := by simpa using congrArg List.length hv
  have hj' : j < s.tasks.length := hlen ▸ hj
  have hvj : selfView s'.tasks[j] = selfView s.tasks[j] := by
    have := getD_view hv j
    simpa [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hj'] using this
  have hsh : DoneOnly.shape s'.tasks[j] = DoneOnly.shape s.tasks[j] := by
    simp only [selfView, Prod.mk.injEq] at hvj
    simp [DoneOnly.shape, hvj.1, hvj.2.1, hvj.2.2.1, hvj.2.2.2.2.2]
  simp only [selfView, Prod.mk.injEq] at hvj
  obtain ⟨hid', -, hline, hst, -, -⟩ := hvj
  have hai := DoneOnly.attestedInputs_shape (s := s') (s' := s) ha (shape_of_view hv) hsh (Int64.ofNat (k + 1))
  rw [hai] at hid
  have himp' : implements s.tasks[j] = true := by rw [← DoneOnly.implements_shape hsh]; exact himp
  have hpl' : isStepPlace s.tasks[j] (Int64.ofNat (k + 1)) = true := by
    rw [← DoneOnly.isStepPlace_shape hsh]; exact hpl
  obtain ⟨h1, h2, h3⟩ := h s.tasks[j] (List.getElem_mem hj') himp' (hst ▸ hp) k (hline ▸ hk) hpl' id hid
  rw [he, hid', taskOf_view hv id]
  exact ⟨h1, h2, h3⟩

theorem view_set {l : List Task} {i : Nat} {t : Task} (h : selfView t = selfView (l.getD i default)) :
    (l.set i t).map selfView = l.map selfView := by
  refine List.ext_getElem (by simp) fun j h1 h2 => ?_
  simp only [List.getElem_map, List.getElem_set]
  split
  · rename_i hij
    subst hij
    have : l.getD i default = l[i]'(by simpa using h2) := by
      simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (show i < l.length by simpa using h2)]
    rw [h, this]
  · rfl

/-- What a task that implements attests at a place: itself, at an attesting step place not before its last
implementation, on a plan that attests (`Attest.lean:118-125`). -/
theorem attested_impl {s : State} {u : Task} {p : Int64} (himp : implements u = true) :
    attestedInputs s u p = (if !s.attests then [] else if !(stepAt u p).2 || !(stepAt u p).1.attests then []
      else if p < lastImplementation u then [] else [u.id]) := by
  unfold attestedInputs
  rcases stepAt u p with ⟨step, ok⟩
  simp [himp]

theorem mem_attested_impl {s : State} {u : Task} {p : Int64} {id : String} (himp : implements u = true)
    (h : id ∈ attestedInputs s u p) : id = u.id := by
  rw [attested_impl himp] at h
  split at h
  · simp at h
  split at h
  · simp at h
  split at h
  · simp at h
  simpa using h

/-- With distinct ids, `taskOf` finds the task of an id at its index. -/
theorem taskOf_self {l : List Task} (hN : (l.map (·.id)).Nodup) {j : Nat} (hj : j < l.length) :
    taskOf l l[j].id = (l[j], true) := by
  have h1 := Rows.taskIndex_nodup hN hj
  have hg : l.getD j default = l[j] := by simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]
  rw [hg] at h1
  have h2 : (taskIndex l l[j].id).2 = true := by
    rw [C5Frames.taskIndex_eq]
    have : (l.findIdx? fun t => t.id == l[j].id).isSome := by
      rw [List.findIdx?_isSome]
      exact List.any_eq_true.mpr ⟨l[j], List.getElem_mem hj, by simp⟩
    rcases hf : l.findIdx? (fun t => t.id == l[j].id) with _ | k
    · simp [hf] at this
    · simp [hf]
  unfold taskOf
  generalize taskIndex l l[j].id = p at h1 h2
  obtain ⟨a, b⟩ := p
  simp only at h1 h2
  subst h1 h2
  simp [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj]

/-! ## The contracts the routes break, each kept by the Go (daemon-cutover 1f57adef, `packages/daemon/internal/`) -/

/-- **Loader contract (the plan's lines), kept by the Go.** A step that attests implements nothing and is a tester's
testing step, a reviewer's reviewing step, or a step of a role that is not Legion's. The loader sets a step's
`Attests` from `record.AttestingStep` (`corerun/workflowcore/line.go:160-178`), which holds only of a step whose role's
type is testing or review and is not the owner's acceptance (`record/attestations.go:17-20`); its `Implements` is the
type implementation (`line.go:174`), so the two exclude each other; a step's phase is its role's (`plan.RunsAs`,
`plan/plan.go:561-568`, through `record.Line`, `record/plan.go:739-741`, and `line.go:172`), and a step's type is its
role's (`record.PlanStep.Type`, `record/plan.go:397-399`): Legion's roles of type testing and review are the tester
(testing), the reviewer (reviewing) and the acceptance (`plan/plan.go:513-519`), and every other role runs as step
and is no name of Legion's (`plan.IsLegionName`, `plan/plan.go:526`). -/
def AttestingShape (s : State) : Prop :=
  ∀ t ∈ s.tasks, ∀ step ∈ t.line, step.attests = true → step.implements = false ∧
    (step.phase = Testing ∧ step.role = Tester ∨ step.phase = Reviewing ∧ step.role = Reviewer ∨
      step.phase = StepPhase ∧ isLegionRole step.role = false)

instance (s : State) : Decidable (AttestingShape s) := by unfold AttestingShape; infer_instance

/-- **Loader contract (the evidence's order), kept by the Go.** The evidence stands in strictly ascending order of its
key (task, attester, position): the loader sorts it so (`corerun/workflowcore/load.go:374-388`), from
`task_attestations`, one row per key, and the core's `putAttestation` keeps the order (`Attest.lean:177-181`). -/
def EvidenceSorted (s : State) : Prop :=
  s.evidence.Pairwise fun a b =>
    ((compare a.task b.task).then ((compare a.attester b.attester).then (compare a.position b.position))) = .lt

instance (s : State) : Decidable (EvidenceSorted s) := by unfold EvidenceSorted; infer_instance

/-- `ReportFresh`'s reading of the task `t` of the state. -/
def ReportFreshAt (s : State) (r : Report) (t : Task) : Prop :=
  t.id = scopeTask s r → t.state = TaskRunning → (stepAt t t.«at»).1.role = r.role →
    (entryRun s.runs t.id t.«at» r.role).2 = true ∧
      ((evidenceOf s.evidence t.id t.id t.«at»).2 = true →
        (evidenceOf s.evidence t.id t.id t.«at»).1.attempt < t.joinAttempt ∨
          (evidenceOf s.evidence t.id t.id t.«at»).1.attempt = t.joinAttempt ∧
            (evidenceOf s.evidence t.id t.id t.«at»).1.entry ≤ (entryRun s.runs t.id t.«at» r.role).1.entry)

instance (s : State) (r : Report) (t : Task) : Decidable (ReportFreshAt s r t) := by
  unfold ReportFreshAt; infer_instance

/-- **Event contract (a report), kept by the Go.** A report of a run (`serving ≠ 0`) whose role is the role of its
task's current step names that step's run: a run row of the generation, no older than the task's own evidence at that
place. Go applies a completion with `serving ≠ 0` only where the claim serves a run of the issue's generation at the
phase its task stands at, for the role of the run the claim works (`api/handoff.go:393-411`, `claimServes`
`:772-798`, the fact `:576-579`), a run the loader reads into `runs` (`corerun/workflowcore/load.go:524-545`). Each
run's entry is raised above every entry of its role (`core/workflow/step.go:434`), whose highest the loader reads over
every run of every generation (`load.go:566-596`); an attestation carries its run's entry and the task's join attempt
(`core/workflow/attest.go:617`), and the attempt only grows (`record/plan.go:1736-1741`). So the task's own evidence at
its place is of an earlier attempt, or of an entry no later than the run that reports now. -/
def ReportFresh (s : State) (r : Report) : Prop :=
  r.serving ≠ 0 → ∀ t ∈ s.tasks, ReportFreshAt s r t

instance (s : State) (r : Report) : Decidable (ReportFresh s r) := by unfold ReportFresh; infer_instance

/-- **The engine's move writes the place, the state and the wait alone (kept by the Go).** Every move of the engine
goes through `Engine.moveTask` (`workflow/line.go:515-540`), which writes the task through `record.MoveTask`
(`record/plan.go:1673-1712`: the place, the state, the stop and hold reasons, `endsStepWait` `:1742-1744`, `endsJoin`
`:1750`) and sets `w.Place, w.State, …, w.Wait = place, state, …, StepWaitNone` (`line.go:533-535`). No Lean task
field mirrors `join_reported` or `join_return_to`; `joinUnqueued` is the loader's reading of a running task waiting for
a join (`corerun/workflowcore/load.go:242-248`), so false once the wait ends; `joinBlocked` is read from the join's
conflicts (`load.go:241`), which no move writes. The narrowing of `EngineWrite.engineMove` this states is the
integrator's (`Fact.lean`). A start from waiting that joins its needs (`line.go:536-544`) leaves a join wait, which
today's `engineMove` already excludes (`t.wait = ""`). -/
def EngineMoveFields (s : State) (i : Nat) (t : Task) : Prop :=
  t = { s.tasks.getD i default with «at» := t.«at», state := t.state, wait := "", joinUnqueued := false }

instance (s : State) (i : Nat) (t : Task) : Decidable (EngineMoveFields s i t) := by
  unfold EngineMoveFields; infer_instance

/-- **The engine's move goes back, or one place on from a step that does not attest (kept by the Go).** The callers of
`Engine.moveTask` that leave a task running at a step: a worker's or architect's move back to an earlier place
(`workflow/engine_backward.go:226`, from `api/architect.go:1670`), the owner's sign-off one place on from its accepting
step (`workflow/engine_acceptance.go:320`), the gate's opening (`workflow/engine_phase_start.go:436`), the start of a
task its needs made ready, from place 0 to its first step (`workflow/tasks.go:96`), and the review's approval one
place on from the reviewing step (`workflow/review.go:1775`), which in Go follows the engine's `approveAttestation`
writing the task's own pass (`review.go:1767-1770`). The engine's review write (`EngineWrite.reviewHandler`,
`EngineWrite.roundSettle`) writes that evidence with the move, so the review's approval is not an `engineMove`. -/
def EngineMovePlace (s : State) (i : Nat) (t : Task) : Prop :=
  t.state = TaskRunning → t.«at» ≤ (s.tasks.getD i default).«at» ∨
    t.«at» = (s.tasks.getD i default).«at» + 1 ∧
      (stepAt (s.tasks.getD i default) (s.tasks.getD i default).«at»).1.attests = false

instance (s : State) (i : Nat) (t : Task) : Decidable (EngineMovePlace s i t) := by
  unfold EngineMovePlace; infer_instance

namespace SelfCov

def rank (_ : String) : Nat := 0

def planStep : LineStep := { (default : LineStep) with phase := Planning, role := Planner, claim := "p", attests := true }
def lintStep : LineStep := { (default : LineStep) with phase := StepPhase, role := "lint", claim := "l" }

def testerAt (gen entry : Int64) : Report :=
  { (default : Report) with
    key := s!"test-{entry}", claim := "t", role := Tester, task := "a", generation := gen, serving := gen, entry,
    commit := "h1", verdict := VerdictPass, summary := "pass", body := "{\"test\":2}", write := WriteWritten,
    record := "rec-t2", version := 1, session := "s-t" }

/-! ### R1: the re-admission (a report whose run is in no run row) -/

/-- `a` at its test step again at `h1`, its start owed, its earlier pass at `h0` (entry 1) on record. -/
def r1Task : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep], «at» := 2, state := TaskRunning, pass := 1, passedHead := "h1",
    joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }] }

def r1Old : Attestation :=
  { (default : Attestation) with
    task := "a", attester := "a", position := 2, entry := 1, sourceHead := "h0", readHead := "r0", verdict := VerdictPass,
    report := "rec-t1" }

def r1Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r1Task], evidence := [r1Old],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 1, given := true },
             { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := Tester, entry := 2 }],
    owed := [{ effect := 5, claim := "t", task := "a", place := 2, role := Tester, entry := 2 }] }

/-- The orphan's re-admission into generation 4 that carries its run (`EngineWrite.readmitCarried`): `a` where it
stood, its owe carried (`carriedOwes`: the new generation runs `a` at its place), the issue rooting its own tree. -/
def r1Readmitted : State := { r1Pre with generation := 4, runs := [], tree := r1Pre.issue }

def r1Start : Owe :=
  { (default : Owe) with claim := "t", role := Tester, task := "a", place := 2, phase := Testing, entry := 2 }

def r1Run : OpenRun :=
  { (default : OpenRun) with generation := 4, task := "a", place := 2, role := Tester, claim := "t", entry := 2 }

/-- The run row of `a`'s test run, as the start of the run writes it (`startWrite`, `putEntryRun`). -/
def r1RunRow : Run := { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 2 }

/-- The engine's start of `a`'s test run in generation 4 (`EngineWrite.startRun`). -/
def r1Started : State := startWrite r1Readmitted r1Run r1RunRow (withoutSignOffAt r1Readmitted "a" 2)

def r1Acts0 : List Act := [.write r1Readmitted, .event (NewAwaitAgent 150 r1Start), .write r1Started]

def r1Mid : State := factOf step r1Pre r1Acts0 160 [] []

def r1Acts1 : List Act := [.event (NewDelivered 200 5), .event (NewReport 210 (testerAt 4 2))]

def r1Out : State := factOf step r1Mid r1Acts1 300 [] []

/-- **R1 no longer breaks `SelfCovered`** (the re-admission route of `ProgressCloseCx.cx_ownAttestationStale`'s
docstring). `a` is re-admitted into generation 4 carrying its owe, its test run is started again and the tester's
report of entry 2 arrives. The start of that run writes its run row (`startWrite`, `putEntryRun`), so the report is
one `putAttestation` applies (`ReportFresh`): its pass of `h1` replaces `a`'s pass of `h0`, and the state the fact
reaches holds `a`'s own current pass. The route `r1_route` and the contract `r1_excluded` that excluded it are
deleted. -/
theorem r1_covered : ReportFresh (step r1Mid (NewDelivered 200 5)).1 (testerAt 4 2) ∧ SelfCovered r1Out := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ### R2: an own pass of an entry above every run of its role -/

def r2Old : Attestation := { r1Old with entry := 9 }

def r2Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r1Task], evidence := [r2Old],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := Tester, entry := 2 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 2, role := Tester, claim := "t", entry := 2 }] }

def r2Acts : List Act := [.event (NewReport 210 (testerAt 3 2))]

def r2Out : State := factOf step r2Pre r2Acts 300 [] []

/-- **R2**: `a`'s own pass at `h0` is of entry 9, above every run and entry of the tester (2); the tester's pass at
`h1` (entry 2) is lower, so `putAttestation` keeps the old one; `a` passes at `h1` holding a pass of `h0`. -/
theorem r2_route :
    Inv r2Pre ∧ SelfCovered r2Pre ∧ FactActs step 300 [] [] r2Pre [] r2Acts ∧ Inv r2Out ∧ ¬ SelfCovered r2Out := by
  refine ⟨by inv_dec rank, by decide +kernel, ?_, by inv_dec rank, by decide +kernel⟩
  refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- **R2's task now moves.** The route's old conjunct `¬ Progressing (fun _ => True) r2Out` is false on this copy:
`a` passed holding a pass of `h0` while its head is `h1`, so its read no longer stands (`readStands`, the own head's
cover of cybermonklabs/legion#9982), its inputs are done and its place has run; its read is due and M4 moves it. -/
theorem r2_moves : NextMove (fun _ => True) r2Out (r2Out.tasks.getD 0 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- R2's report is one the Go never applies: its run (entry 2) is older than the task's own pass (entry 9). -/
theorem r2_excluded : ¬ ReportFresh r2Pre (testerAt 3 2) := by decide +kernel

/-- R2's control: where the old pass is of entry 1 the report's pass replaces it. -/
theorem r2_control : ReportFresh { r2Pre with evidence := [r1Old] } (testerAt 3 2) ∧
    SelfCovered (factOf step { r2Pre with evidence := [r1Old] } r2Acts 300 [] []) := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-! ### R3: an attesting planning step -/

def r3Task : Task := { r1Task with line := [implStep, planStep] }

def r3Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r3Task],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true },
             { (default : Run) with task := "a", place := 2, role := Planner, claim := "p", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := Planner, entry := 2 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 2, role := Planner, claim := "p", entry := 2 }] }

def r3Report : Report :=
  { (default : Report) with
    key := "plan-2", claim := "p", role := Planner, task := "a", generation := 3, serving := 3, entry := 2,
    commit := "h1", verdict := VerdictFail, summary := "plan fails", body := "{\"plan\":2}", write := WriteWritten,
    record := "rec-p2", version := 1, session := "s-p" }

def r3Acts : List Act := [.event (NewReport 210 r3Report)]

def r3Out : State := factOf step r3Pre r3Acts 300 [] []

/-- **R3** (`selfFail`'s configuration, with no re-admission): the planner's step attests `a`; its failing report keeps
a fail of `a` at `h1`, and the planning step moves on whatever the verdict (`Step.lean:700-701`); `a` passes at `h1`
holding its own fail. -/
theorem r3_route :
    Inv r3Pre ∧ SelfCovered r3Pre ∧ FactActs step 300 [] [] r3Pre [] r3Acts ∧ Inv r3Out ∧ ¬ SelfCovered r3Out := by
  refine ⟨by inv_dec rank, by decide +kernel, ?_, by inv_dec rank, by decide +kernel⟩
  refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- **R3's task now moves**, as R2's does (`r2_moves`): the route's old conjunct `¬ Progressing (fun _ => True) r3Out`
is false on this copy. -/
theorem r3_moves : NextMove (fun _ => True) r3Out (r3Out.tasks.getD 0 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- R3's plan is one the Go never loads: an attesting planning step (`AttestingShape`). -/
theorem r3_excluded : ¬ AttestingShape r3Pre := by decide +kernel

/-! ### R4 and R4': the engine's move of an implementing task past its test -/

def r4Task : Task :=
  { (default : Task) with
    id := "a", line := [implStep, testStep, lintStep], «at» := 1, state := TaskRunning, passedHead := "h0",
    joinedHead := "h0", joinedInputs := [{ key := "head:a", head := "h0" }] }

def r4Pre : State :=
  { (default : State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect", attests := true, movedAt := 100,
    runningAgentsKnown := true, lastEffect := 5, tasks := [r4Task],
    runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 2, given := true }],
    entries := [{ role := Implementer, entry := 2 }, { role := "lint", entry := 3 }],
    openRuns := [{ (default : OpenRun) with
      generation := 3, task := "a", place := 1, role := Implementer, claim := "i", entry := 2 }] }

/-- R4's move: to place 3 at a new passed head `h1`, its own head read at `h1`. -/
def r4Moved : Task :=
  { r4Task with «at» := 3, passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:a", head := "h1" }] }

/-- R4''s move: to place 3, every field but the place kept. -/
def r4'Moved : Task := { r4Task with «at» := 3 }

/-- **R4 and R4' now move no task**: both moved `a` from its implementation step (place 1) to place 3, past its test
step, and on to a pass with no own pass at its test place. `EngineWrite.engineMove` now admits a move one place on only
from a step that attests nothing (`EngineMoveAhead`, `Fact.lean`), so neither jump is an engine write; the routes
`r4_route` and `r4'_route` were deleted. -/
theorem r4_moves_refused :
    ¬ EngineMoveAhead (r4Pre.tasks.getD 0 default) r4Moved ∧ ¬ EngineMoveAhead (r4Pre.tasks.getD 0 default) r4'Moved := by
  refine ⟨?_, ?_⟩ <;> (unfold EngineMoveAhead; decide +kernel)

/-- R4's move is one the Go never makes: `record.MoveTask` writes no passed head (`EngineMoveFields`). -/
theorem r4_excluded : ¬ EngineMoveFields r4Pre 0 r4Moved := by decide +kernel

/-- R4''s move is one the Go never makes: no engine move jumps a task forward over a step (`EngineMovePlace`). -/
theorem r4'_excluded : ¬ EngineMovePlace r4Pre 0 r4'Moved := by decide +kernel

/-! ### R5: evidence out of key order -/

/-- A row of a smaller key after `a`'s own pass. -/
def r5Other : Attestation := { (default : Attestation) with task := "0", attester := "0", verdict := VerdictFail }

def r5Pre : State := { r2Pre with evidence := [r1Old, r5Other] }

def r5Out : State := factOf step r5Pre r2Acts 300 [] []

/-- **R5**: the evidence is not in key order; the tester's pass of entry 2 is accepted, but `put`'s binary search
inserts it after the old row, which `evidenceOf`'s first match still finds; `a` passes at `h1` holding a pass of
`h0`. -/
theorem r5_route :
    Inv r5Pre ∧ SelfCovered r5Pre ∧ ReportFresh r5Pre (testerAt 3 2) ∧ FactActs step 300 [] [] r5Pre [] r2Acts ∧
      Inv r5Out ∧ ¬ SelfCovered r5Out := by
  refine ⟨by inv_dec rank, by decide +kernel, by decide +kernel, ?_, by inv_dec rank, by decide +kernel⟩
  refine ⟨trivial, by decide +kernel, by decide +kernel, ?_⟩
  exact ⟨by decide +kernel, by decide +kernel, rfl, by decide +kernel, rfl, trivial⟩

/-- **R5's task now moves**, as R2's does (`r2_moves`): the route's old conjunct `¬ Progressing (fun _ => True) r5Out`
is false on this copy. -/
theorem r5_moves : NextMove (fun _ => True) r5Out (r5Out.tasks.getD 0 default) :=
  .read (by decide +kernel) (by decide +kernel)

/-- R5's state is one the Go never loads (`EvidenceSorted`); R1-R4 keep it. -/
theorem r5_excluded : ¬ EvidenceSorted r5Pre ∧ EvidenceSorted r2Pre := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

end SelfCov

end Progress
end Workflow

/-- info: 'Workflow.Progress.selfStale_selfFail_fail' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.selfStale_selfFail_fail
/-- info: 'Workflow.Progress.selfCovered_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.selfCovered_control
/-- info: 'Workflow.Progress.SelfCov.r1_covered' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r1_covered
/-- info: 'Workflow.Progress.SelfCov.r2_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r2_route
/-- info: 'Workflow.Progress.SelfCov.r2_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r2_moves
/-- info: 'Workflow.Progress.SelfCov.r2_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r2_excluded
/-- info: 'Workflow.Progress.SelfCov.r2_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r2_control
/-- info: 'Workflow.Progress.SelfCov.r3_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r3_route
/-- info: 'Workflow.Progress.SelfCov.r3_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r3_moves
/-- info: 'Workflow.Progress.SelfCov.r3_excluded' does not depend on any axioms -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r3_excluded
/-- info: 'Workflow.Progress.SelfCov.r4_moves_refused' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r4_moves_refused
/-- info: 'Workflow.Progress.SelfCov.r4_excluded' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r4_excluded
/-- info: 'Workflow.Progress.SelfCov.r4'_excluded' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r4'_excluded
/-- info: 'Workflow.Progress.SelfCov.r5_route' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r5_route
/-- info: 'Workflow.Progress.SelfCov.r5_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r5_moves
/-- info: 'Workflow.Progress.SelfCov.r5_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.Progress.SelfCov.r5_excluded
