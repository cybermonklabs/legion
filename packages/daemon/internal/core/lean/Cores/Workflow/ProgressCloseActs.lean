import Cores.Workflow.ProgressCloseWhole
import Cores.Workflow.ProgressHolds

/-!
# The engine's acts inside the close change the release of the agents (INFRA-6532)

A control for the close's shape (`closeFact stepFn s at mid post`, `Fact.lean`), in the order Go runs it with LEGION's
fix of the held start (HeldReleaseFix 216cc20f, `HeldRelease.closeFact`; main's order, `workflow/run_end.go:125-144` at
main 6ad3bb3e, `handOnAgents` after the settle's starts; Main's decision of 2026-12-19): the engine's acts at the end of
the `Settle`'s apply and every hand-off they queue (`mid`), `AgentAvailable`, then that apply's own end (`post`,
`AvailAct`); and a plant: the order #10082 ran before the fix. Ported from G1On10082's control
(`origin/infra-6532/g1-on-head` 75bf59e7 and 124b950f, `ProgressCloseActs.lean`).

`s0` is `C5Witness.freed` with its task `b` replaced by `u`, and the record's running steps known and empty. Task `a`
(index 0) holds its implementer start (episode 1) for agent `x`. Task `u` (index 1) has not started: place 0, running,
waiting for nothing, with no needs. Its one step, an implementer's step under claim `j`, runs as the same agent `x`.
This is the engine test's case (`workflow/held_release_test.go`: #10082's side `origin/infra-6532/held-release-test-10082`
31b64a10, main's `origin/infra-6532/held-release-test-main` 29a37362): `a` waits for `x`, which is free, and the
fact's settle starts `u`, also of `x`.

* With no acts (`mid = post = []`), no running step holds `x`, so the release starts `a`: its wait ends and its start is
  owed (`no_acts_release`).
* With the acts Go makes (`midU`, `postU`; the close's contract holds of them, `closeU_ok`): the engine starts `u`, which
  needs no task, at its first step (`CloseAct.readyMove`, `startReady`, `workflow/tasks.go:185`) and queues its
  hand-off (`handOff`, `workflow/effects_tasks.go:83-93`); the hand-off's load reads the running steps, which list `u`
  under `x` (`CloseAct.snapshot`, `pods/pods.go:389-391`). Between these acts and `u`'s hand-off `u` stands idle at its
  step with no run and nothing owed (its start is owed to the fact), and holds `x` (`between_acts`). The hand-off
  (`giveStarts`, `workflow/run_end.go:346-352`: a `SettleStart`, then `AwaitAgent`) finds `x` waited for by `a`'s
  earlier held start, so the core holds `u`'s start behind it and forgets `u`'s running step: no running step holds `x`
  (`acts_hold`, `acts_unoccupied`). Then the close's `AgentAvailable` releases `a`: its wait ends, its start is owed and
  its running step put; `u` waits behind `a`'s running step, as on main ("the same settle starts a, and u waits behind
  it"). That apply's own end starts `a`'s run (`postU`, `postU_acts`: a `SettleStart`, then `record.StartRun`;
  `corerun/workflowcore/carry.go:1051-1079` at 216cc20f), so `a`'s run is open at the close's end (`acts_release`).
  Both tasks have a next move: `a` M1, `u` M2 behind `a` (`acts_held_move`, `acts_progress`).
* **The plant: the order before the fix** (`regressionMid`, then `regressionPost` after the `AgentAvailable`: `u`'s
  hand-off after it, `preFixClose`). The close's contract refuses it: `u`'s hand-off is no act of the `AgentAvailable`
  apply's end (`regression_refused`). Under the contract it ran by (`CloseOKPreFix`; `regression_ok`) it leaves the
  REGRESSION the engine test found: the release runs while `u` holds `x`, so `a` stays held, and `u`'s hand-off then
  queues `u` behind `a` with no running step holding `x`, so no act of the fact starts either (`regression_hold`).
  Nothing blocks `a`'s held start, so `a` has no next move (M2 needs a blocker), and guarantee 1 over that contract is
  false (`preFix_refuted`); `acts_release` and `acts_progress` are its control.
-/

namespace Workflow
namespace Progress
namespace Close
namespace ActsControl

open Workflow.C5Witness (freed)

instance (s : State) (i : Nat) : Decidable (ReadyAt s i) := by unfold ReadyAt; infer_instance

instance (s : State) (ra : List AgentOccupant) : Decidable (SnapshotOf s ra) := by unfold SnapshotOf; infer_instance

/-- Task `u`: not started, no needs, one implementer's step under claim `j`, as planned agent `x`. -/
def uTask : Task :=
  { (default : Task) with
    id := "u", «at» := 0, state := TaskRunning,
    line := [{ (default : LineStep) with
      phase := Implementing, role := Implementer, claim := "j", implements := true, agent := "x" }] }

/-- `C5Witness.freed` with task `b` replaced by `u`, the running steps known and empty. -/
def s0 : State :=
  { freed with tasks := [freed.tasks.getD 0 default, uTask], runningAgentsKnown := true, runningAgents := [] }

/-- The state the close's `Settle` leaves. -/
def s1 : State := (step s0 (NewSettle 300)).1

/-- The record's running step of `u`, under agent `x`. -/
def occU : AgentOccupant := { task := "u", place := 1, agent := "x", claimAgent := "j", childrenHeld := false }

/-- The engine's start of `u` at its first step (`CloseAct.readyMove`, `readyWrite`). -/
def x1 : State := readyWrite s1 1

/-- The running steps the next load reads, which list `u` (`CloseAct.snapshot`). -/
def x2 : State := { x1 with runningAgents := [occU] }

/-- `u`'s start, as the hand-off gives it to the core (`Events.Start`, `corerun/workflowcore/events.go:156-192`). -/
def startU : Owe :=
  { (default : Owe) with claim := "j", role := Implementer, task := "u", place := 1, phase := Implementing }

/-- The `SettleStart` before `u`'s hand-off (`workflow/run_end.go:348`). -/
def settleU : Event := NewSettleStartAgain 300 "u" 1 0 ""

/-- `u`'s hand-off (`workflow/run_end.go:352`). -/
def handU : Event := NewAwaitAgent 300 startU

/-- The state `u`'s `SettleStart` leaves. -/
def h1 : State := (step x2 settleU).1

/-- The state `u`'s hand-off leaves. -/
def h2 : State := (step h1 handU).1

/-- The engine's acts before the `AgentAvailable`: `u` started, the running steps read, `u`'s hand-off. -/
def midU : List Act := [.write x1, .write x2, .event settleU, .event handU]

/-- The state the `AgentAvailable` leaves. -/
def y0 : State := (step h2 (NewAgentAvailable 300 s1.generation)).1

/-- The `SettleStart` before the start of `a`'s owed step, at its entry (`workflow/steps.go:344`). -/
def settleA : Event := NewSettleStartAgain 300 "a" 2 1 Implementer

/-- The state `a`'s `SettleStart` leaves. -/
def y1 : State := (step y0 settleA).1

/-- `a`'s open run at its implementation step, in the generation (`record.StartRun`, `workflow/steps.go:369`). -/
def runA : OpenRun :=
  { (default : OpenRun) with
    generation := s0.generation, task := "a", place := 2, role := Implementer, claim := "i", entry := 1 }

/-- `a`'s run among the generation's runs. -/
def runOfA : Run := { (default : Run) with task := "a", place := 2, role := Implementer, claim := "i", entry := 1 }

/-- The rows `a`'s run's start leaves (`StartRows`: the owner's sign-off at the place deleted). -/
def rowsA : List Row := withoutSignOffAt y1 "a" 2

/-- The state `a`'s run's start leaves: the close's result. -/
def y2 : State := startWrite y1 runA runOfA rowsA

/-- The engine's acts after the `AgentAvailable`, at that apply's end: the start of `a`'s released step. -/
def postU : List Act := [.event settleA, .write y2]

/-- The record's running step of `a`, under agent `x`, as the release puts it. -/
def occA : AgentOccupant := { task := "a", place := 2, agent := "x", claimAgent := "i", childrenHeld := false }

/-- `u`'s move to its first step is the engine write `engineMove` admits, its start left owed. -/
theorem x1_write : EngineWrite s1 x1 [((taskAt s1 1).id, 1)] [] := by
  have h := readyWrite_engineMove s1 1 (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel)
  rw [ite_eq_left (by decide +kernel)] at h
  have e : ({ readyWrite s1 1 with runningAgents := s1.runningAgents } : State) = x1 := by decide +kernel
  rw [e] at h
  exact h

/-- Each act of `midU` is one the close admits (`CloseAct`). -/
theorem midU_acts : CloseActs step s1 midU :=
  ⟨CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel), CloseAct.snapshot x1 [occU],
    CloseAct.settleStart x2 300 { task := "u", place := 1 }, CloseAct.handOff _ 300 startU, trivial⟩

/-- Each act of `postU` is one of the `AgentAvailable` apply's end (`AvailAct`). -/
theorem postU_acts : AvailAct y0 (.event settleA) ∧ AvailAct y1 (.write y2) :=
  ⟨AvailAct.settleStart y0 300 { task := "a", place := 2, entry := 1, role := Implementer },
    AvailAct.startRun y1 runA runOfA rowsA (by decide +kernel) (by decide +kernel) (by decide +kernel) rfl rfl rfl rfl
      rfl (by decide +kernel) (Or.inl rfl) (by unfold StartsStep; decide +kernel) (by decide +kernel)⟩

/-- **The close meets its contract with these acts** (`CloseOK`): `u`'s start, owed to the fact from its move, is given
by its hand-off before the `AgentAvailable`, where no start is owed; the start of `a`, which the release owes, is owed
to the close from its `SettleStart` and given by its run's start; every write leaves the loader's contract, no hold
and the running steps; each event meets its contract and mints ids above 0. -/
theorem closeU_ok : CloseOK step 300 midU postU s0 :=
  ⟨by decide +kernel, CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel), _, _, x1_write,
    by contract_dec, by decide +kernel, by decide +kernel,
    CloseAct.snapshot x1 [occU], [], [], EngineWrite.snapshot x1 [occU] (by decide +kernel),
    by contract_dec, by decide +kernel, by decide +kernel,
    CloseAct.settleStart x2 300 { task := "u", place := 1 }, by decide +kernel, by decide +kernel,
    CloseAct.handOff _ 300 startU, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    postU_acts.1, by decide +kernel, by decide +kernel,
    postU_acts.2, [], [("a", 2)],
    EngineWrite.startRun y1 runA runOfA rowsA (by decide +kernel) (by decide +kernel) rfl rfl rfl rfl rfl
      (by decide +kernel) (Or.inl rfl) (by unfold StartsStep; decide +kernel) (by decide +kernel) (by decide +kernel),
    by contract_dec, by decide +kernel, by decide +kernel, by decide +kernel, trivial⟩

/-- **With no acts the release starts `a`**: its wait ends and its start is owed. -/
theorem no_acts_release :
    (s0.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart s1 (s1.tasks.getD 0 default) 0 ∧
      ((closeFact step s0 300 [] []).tasks.getD 0 default).wait = "" ∧
      StartOwed (closeFact step s0 300 [] []) ((closeFact step s0 300 [] []).tasks.getD 0 default) := by
  decide +kernel

/-- **The state between `u`'s start and its hand-off** (the close's own state `CloseOK` names): `u` stands idle at its
first step with no run and nothing owed, its start owed to the fact, and holds the agent `a`'s held start waits for. -/
theorem between_acts :
    Idle (x2.tasks.getD 1 default) ∧ ¬ OpenRunAt x2 (x2.tasks.getD 1 default) ∧
      ¬ StartOwed x2 (x2.tasks.getD 1 default) ∧ HeldStart x2 (x2.tasks.getD 0 default) 0 ∧
      OccupantHolds x2 0 occU := by
  decide +kernel

/-- **`u`'s hand-off holds `u`'s start behind `a`'s**: both wait for their agent on held starts of the generation,
`a`'s the earlier, and no running step holds it, before the `AgentAvailable`. -/
theorem acts_hold :
    h2.runningAgents = [] ∧ (h2.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart h2 (h2.tasks.getD 0 default) 0 ∧
      (h2.tasks.getD 1 default).state = TaskRunning ∧ (h2.tasks.getD 1 default).wait = WaitAgent ∧
      HeldStart h2 (h2.tasks.getD 1 default) 1 ∧ EarlierHolds h2 1 0 := by
  decide +kernel

/-- No running step holds an agent when the `AgentAvailable` reads the state. -/
theorem acts_unoccupied (i : Nat) (a : AgentOccupant) : ¬ OccupantHolds h2 i a :=
  fun h => by
    have hm := h.1
    rw [acts_hold.1] at hm
    cases hm

/-- **The close releases `a`**, as main does: its wait ends, its start is owed, its running step is put and the start of
its step opens its run (M1); `u` waits for its agent behind `a`'s running step. -/
theorem acts_release :
    closeFact step s0 300 midU postU = y2 ∧
      (y2.tasks.map (·.id)) = ["a", "u"] ∧ (y2.tasks.map (·.id)).Nodup ∧ y2.outOfWorkflow = false ∧
      Idle (y2.tasks.getD 0 default) ∧ StartOwed y2 (y2.tasks.getD 0 default) ∧
      OpenRunAt y2 (y2.tasks.getD 0 default) ∧ ReportOwed y2 (y2.tasks.getD 0 default) ∧
      y2.runningAgents = [occA] ∧
      (y2.tasks.getD 1 default).state = TaskRunning ∧ (y2.tasks.getD 1 default).wait = WaitAgent ∧
      HeldStart y2 (y2.tasks.getD 1 default) 0 ∧ OccupantHolds y2 0 occA ∧ y2.agentWaiters.length = 1 := by
  refine ⟨rfl, ?_⟩
  decide +kernel

/-- **`u`'s next move after the close is M2**: the one running step that holds its agent is `a`'s (its blocker), whose
next move is M1 (its start owed), and no held start precedes `u`'s. -/
theorem acts_held_move (reaches : Notice → Prop) :
    NextMove reaches (closeFact step s0 300 midU postU)
      ((closeFact step s0 300 midU postU).tasks.getD 1 default) := by
  obtain ⟨he, -, hN, -, hi, ho, -, -, hra, hs1, hw1, hh1, hocc, -⟩ := acts_release
  rw [he]
  have ha : y2.tasks.getD 0 default ∈ y2.tasks := Rows.getD_mem (by decide +kernel)
  have hid : (y2.tasks.getD 0 default).id = occA.task := by decide +kernel
  refine NextMove.held 0 hs1 hw1 hh1 (Or.inl ⟨occA, hocc⟩) (fun a h => ?_) (fun a h v hv hva => ?_)
    (fun j hj => absurd hj.1 (Nat.not_lt_zero j))
  · have hm := h.1
    rw [hra, List.mem_singleton] at hm
    subst hm
    exact ⟨_, ha, hid⟩
  · have hm := h.1
    rw [hra, List.mem_singleton] at hm
    subst hm
    have : v = y2.tasks.getD 0 default := C5Frames.eq_of_ids_nodup hN hv ha (hva.trans hid.symm)
    subst this
    exact NextMove.owed hi ho

/-- **Every open task has a next move after the close**: `a`'s is M1, `u`'s is M2 behind `a`. -/
theorem acts_progress (reaches : Notice → Prop) : Progressing reaches (closeFact step s0 300 midU postU) := by
  have hu := acts_held_move reaches
  obtain ⟨he, hids, -, -, hi, ho, -⟩ := acts_release
  rw [he] at hu ⊢
  have ha : NextMove reaches y2 (y2.tasks.getD 0 default) := NextMove.owed hi ho
  have hlen : y2.tasks.length = 2 := by
    have := congrArg List.length hids
    simpa using this
  intro _ t ⟨ht, _⟩
  obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
  have hget : y2.tasks[k] = y2.tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
  rw [hget]
  rcases (by omega : k = 0 ∨ k = 1) with rfl | rfl
  · exact ha
  · exact hu

/-! ## The order before the fix -/

/-- The close in the order #10082 ran before the fix (`events.go:77`, then `giveStarts("")`, `run_end.go:194`, at
#10082's head 0d2156a2): the `Settle`, the engine's acts `mid`, the `AgentAvailable`, then the hand-offs `post`. It is
the state the close computes (`closeFact`); what differs is the contract it ran by (`CloseOKPreFix`). -/
def preFixClose (s : State) («at» : Core.Time) (mid post : List Act) : State :=
  closeFact step s «at» mid post

/-- The state the `AgentAvailable` leaves where `u`'s hand-off comes after it, #10082's order before the fix. -/
def r0 : State := (step x2 (NewAgentAvailable 300 s1.generation)).1

/-- The engine's acts before the `AgentAvailable` in that order: `u` started, the running steps read. -/
def regressionMid : List Act := [.write x1, .write x2]

/-- The engine's acts after the `AgentAvailable` in that order: `u`'s hand-off. -/
def regressionPost : List Act := [.event settleU, .event handU]

/-- An event of the `AgentAvailable` apply's end is a `SettleStart`: that apply gives no hand-off. -/
theorem availAct_event {s : State} {e : Event} (h : AvailAct s (.event e)) : e.kind = EventSettleStart := by
  cases h
  rfl

/-- **The close's contract refuses the order before the fix**: `u`'s hand-off after the `AgentAvailable` is no act of
that apply's end (`AvailAct`). -/
theorem regression_refused : ¬ CloseOK step 300 regressionMid regressionPost s0 := by
  intro h
  obtain ⟨-, hpost⟩ := acts_final regressionMid _ [] h.2
  simp only [regressionPost, ActsOK] at hpost
  exact absurd (availAct_event hpost.2.2.2.1) (by decide +kernel)

/-- **The REGRESSION the fix removes** (the engine test's case, `origin/infra-6532/held-release-test-10082` 31b64a10):
in the order before the fix the release reads `u` holding `x` and keeps `a` held, then `u`'s hand-off queues `u` behind
`a` and forgets `u`'s running step: at the close's end both wait for `x`, which no running step holds, and no act of
the fact starts either. -/
theorem regression_hold :
    (r0.tasks.getD 0 default).wait = WaitAgent ∧ HeldStart r0 (r0.tasks.getD 0 default) 0 ∧
      (preFixClose s0 300 regressionMid regressionPost).runningAgents = [] ∧
      ((preFixClose s0 300 regressionMid regressionPost).tasks.getD 0 default).wait = WaitAgent ∧
      HeldStart (preFixClose s0 300 regressionMid regressionPost)
        ((preFixClose s0 300 regressionMid regressionPost).tasks.getD 0 default) 0 ∧
      ((preFixClose s0 300 regressionMid regressionPost).tasks.getD 1 default).wait = WaitAgent ∧
      HeldStart (preFixClose s0 300 regressionMid regressionPost)
        ((preFixClose s0 300 regressionMid regressionPost).tasks.getD 1 default) 1 ∧
      EarlierHolds (preFixClose s0 300 regressionMid regressionPost) 1 0 ∧
      ¬ StartOwed (preFixClose s0 300 regressionMid regressionPost)
        ((preFixClose s0 300 regressionMid regressionPost).tasks.getD 0 default) := by
  decide +kernel

/-- `ActsOK` whose end reads the starts the acts still owe: the contract on the acts before the `AgentAvailable` in the
order before the fix, whose hand-offs the engine gave after it. -/
def PreActs (stepFn : State → Event → State × List Effect) (guard : State → Act → Prop)
    (final : State → List (String × Int64) → Prop) : State → List (String × Int64) → List Act → Prop
  | s, P, [] => final s P
  | s, P, .event e :: acts => guard s (.event e) ∧ EventOK s e ∧ IdsPositive (stepFn s e).2 ∧
      PreActs stepFn guard final (stepFn s e).1 (pendAfter P e) acts
  | s, P, .write s' :: acts => guard s (.write s') ∧
    (∃ Q R, EngineWrite s s' Q R ∧ Contract s' ∧ NoHolds s' ∧ Occupants s' ∧
      PreActs stepFn guard final s' ((P ++ Q).filter fun p => p ∉ R) acts)

/-- The close's contract in the order before the fix: the engine's acts before the `AgentAvailable` may leave starts
owed, which its acts after it give, a hand-off among them. -/
def CloseOKPreFix (stepFn : State → Event → State × List Effect) («at» : Core.Time) (mid post : List Act)
    (s : State) : Prop :=
  IdsPositive (stepFn s (NewSettle «at»)).2 ∧
    PreActs stepFn CloseAct
      (fun x P => IdsPositive (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 ∧
        ActsOK stepFn CloseAct (fun _ => True)
          (stepFn x (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).1 P post)
      (stepFn s (NewSettle «at»)).1 [] mid

/-- A fact whose close runs in the order before the fix: its acts, then `preFixClose`'s order. -/
def preFixFact (stepFn : State → Event → State × List Effect) (s : State) (acts : List Act) («at» : Core.Time)
    (mid post : List Act) : State :=
  factOf stepFn s acts «at» mid post

/-- Guarantee 1 over a fact whose close runs in the order before the fix (`CloseOKPreFix`), under the proof's
invariant and `Kept`: every open task has a next move after it. -/
def FactKeepsProgressPreFix (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) (acts : List Act) («at» : Core.Time) (mid post : List Act), Inv s →
    Kept s → ActsOK stepFn (fun _ _ => True) (CloseOKPreFix stepFn «at» mid post) s [] acts →
    (∀ t n, NoticeOwed (preFixFact stepFn s acts «at» mid post) t n → reaches n) →
    Progressing reaches (preFixFact stepFn s acts «at» mid post)

/-- **The order before the fix meets the contract it ran by** (`CloseOKPreFix`). -/
theorem regression_ok : CloseOKPreFix step 300 regressionMid regressionPost s0 :=
  ⟨by decide +kernel, CloseAct.readyMove s1 1 (by decide +kernel) (by decide +kernel), _, _, x1_write,
    by contract_dec, by decide +kernel, by decide +kernel,
    CloseAct.snapshot x1 [occU], [], [], EngineWrite.snapshot x1 [occU] (by decide +kernel),
    by contract_dec, by decide +kernel, by decide +kernel,
    by decide +kernel,
    CloseAct.settleStart r0 300 { task := "u", place := 1 }, by decide +kernel, by decide +kernel,
    CloseAct.handOff _ 300 startU, by decide +kernel, by decide +kernel, by decide +kernel, trivial⟩

/-- **Guarantee 1 is false over the order before the fix** (G1On10082's `preFix_refuted`, 8b4a8ec1): from `s0`, which
keeps the invariant and `Kept`, the fact with no acts and the pre-fix close meets `CloseOKPreFix`, and at its end
nothing blocks `a`'s held start (no running step, no earlier held start), so `a` has no next move
(`Holds.held_free_no_move`; M2 needs a blocker, Main's decision of 2026-12-19). `acts_release` and `acts_progress` are
its control: the close in the fix's order leaves both tasks a next move. -/
theorem preFix_refuted : ¬ FactKeepsProgressPreFix step := by
  intro h
  have hP := h (fun _ => True) s0 [] 300 regressionMid regressionPost (by inv_dec)
    ⟨by unfold PassReadHead; decide +kernel, by unfold PassedNoMerge; decide +kernel⟩ ⟨rfl, regression_ok⟩
    (fun _ _ _ => trivial)
  change Progressing (fun _ => True) (preFixClose s0 300 regressionMid regressionPost) at hP
  obtain ⟨-, -, hra, hw0, -, -, -, -, -⟩ := regression_hold
  generalize hE : preFixClose s0 300 regressionMid regressionPost = E at hP hra hw0
  have hu : (E.agentWaiters.getD 1 default).task = "u" := by rw [← hE]; decide +kernel
  refine Holds.held_free_no_move (t := E.tasks.getD 0 default) (by rw [← hE]; decide +kernel) hw0
    (fun i hH hb => ?_) (hP (by rw [← hE]; decide +kernel) _ ⟨Rows.getD_mem (by rw [← hE]; decide +kernel),
      by rw [← hE]; decide +kernel⟩)
  rcases hb with ⟨a, ha⟩ | ⟨j, hj⟩
  · have hm := ha.1
    rw [hra] at hm
    cases hm
  · have hi : i = 0 := by
      have h1 := hH.1
      have h2 := hH.2.1
      have hlen : E.agentWaiters.length = 2 := by rw [← hE]; decide +kernel
      rcases (by omega : i = 0 ∨ i = 1) with rfl | rfl
      · rfl
      · have ha' : (E.tasks.getD 0 default).id = "a" := by rw [← hE]; decide +kernel
        rw [hu, ha'] at h2
        exact absurd h2 (by decide)
    subst hi
    exact absurd hj.1 (Nat.not_lt_zero j)

/-- info: 'Workflow.Progress.Close.ActsControl.x1_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms x1_write
/-- info: 'Workflow.Progress.Close.ActsControl.midU_acts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms midU_acts
/-- info: 'Workflow.Progress.Close.ActsControl.postU_acts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms postU_acts
/-- info: 'Workflow.Progress.Close.ActsControl.closeU_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeU_ok
/-- info: 'Workflow.Progress.Close.ActsControl.no_acts_release' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_acts_release
/-- info: 'Workflow.Progress.Close.ActsControl.between_acts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms between_acts
/-- info: 'Workflow.Progress.Close.ActsControl.acts_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_hold
/-- info: 'Workflow.Progress.Close.ActsControl.acts_unoccupied' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_unoccupied
/-- info: 'Workflow.Progress.Close.ActsControl.acts_release' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_release
/-- info: 'Workflow.Progress.Close.ActsControl.acts_held_move' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_held_move
/-- info: 'Workflow.Progress.Close.ActsControl.acts_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_progress
/-- info: 'Workflow.Progress.Close.ActsControl.regression_hold' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms regression_hold
/-- info: 'Workflow.Progress.Close.ActsControl.regression_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms regression_refused
/-- info: 'Workflow.Progress.Close.ActsControl.regression_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms regression_ok
/-- info: 'Workflow.Progress.Close.ActsControl.preFix_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms preFix_refuted

end ActsControl
end Close
end Progress
end Workflow
