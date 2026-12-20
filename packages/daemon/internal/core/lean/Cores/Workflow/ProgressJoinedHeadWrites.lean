import Cores.Workflow.ProgressJoinedHeadEvents
import Cores.Workflow.ProgressSelfCoveredStep11
import Cores.Workflow.ProgressWrites
import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.RetroStart

/-!
# Every engine write, act list, close and fact keeps `JoinedHeadKept` (INFRA-6532)

Each write of `EngineWrite` (`Fact.lean`) from a state that keeps `JoinedHeadKept` reaches one out of the workflow or
one that keeps it, under the write's own premises (its Go guards and contracts, `Fact.lean`): a write that keeps the
tasks, the plan's attests, the runs and the issue's place keeps it as it is (`kept_same`); a write of tasks that
`TaskOut` reads (`kept_set`, `kept_pointwise`) keeps it where the settle's rerun stays safe (`rerunSafe_of`); the end
of every task leaves the ended state (`kept_endTasks`); the run's start, a version, a next change, a new generation and
the review handler's writes each by their own premises. From an issue out of the workflow a write leaves it out or
opens a new generation (`write_out_jh`). The acts, the close and the fact keep it with the rows' contract, `HeadsInv`
and distinct ids (`JHA`, `acts_jha`, `factOf_joinedHeadKept`), each event by the walk (`step_joinedHeadKept`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly
open Progress
open Progress.JoinedHead (Reads JoinedHeadKept RunJ InputsJ RerunSafe DoneNoRun JGt ReadsCommit)

namespace JHWalk

/-! ## Generic lemmas -/

/-- Each task of a state that keeps `JoinedHeadKept` is as `TaskOut` reads it. -/
theorem taskOut_same {s : State} (hK : JoinedHeadKept s) (i : Nat) : TaskOut s i (s.tasks.getD i default) :=
  (anchor_refl (startsJH_of_kept hK [] 0)).2.2.2 i

/-- The settle's rerun stays safe across a write that keeps the issue's place in or out of the workflow, each task's
view where the issue stands ended in the workflow (`Heads.EndedState`), and `DoneNoRun`. -/
theorem rerunSafe_of {s s' : State} (hK : JoinedHeadKept s) (ho : s'.outOfWorkflow = s.outOfWorkflow)
    (hE : s.outOfWorkflow = false → Heads.EndedState s →
      s'.tasks.map Heads.endedView = s.tasks.map Heads.endedView)
    (hD : DoneNoRun s → DoneNoRun s') : RerunSafe s' := by
  cases hos : s.outOfWorkflow
  · rcases hK.2.2.2.2.2.2 with h | h | h
    · exact absurd (hos.symm.trans h) (by decide)
    · exact Or.inr (Or.inl (Heads.ended_of_viewK h (hE hos h)
        (Or.inr (h.1.resolve_left (by rw [hos]; decide)))))
    · exact Or.inr (Or.inr (hD h))
  · exact Or.inl (ho.trans hos)

/-- A write whose output `JHOut` reads, on the input's plan and its place in or out of the workflow, keeping each task's
view where the issue stands ended in the workflow, keeps `JoinedHeadKept`. -/
theorem kept_of_out {s s' : State} (hK : JoinedHeadKept s) (ha : s'.attests = s.attests) (hO : JHOut s (s', []))
    (ho : s'.outOfWorkflow = s.outOfWorkflow)
    (hE : s.outOfWorkflow = false → Heads.EndedState s →
      s'.tasks.map Heads.endedView = s.tasks.map Heads.endedView) :
    JoinedHeadKept s' :=
  JHOut.kept hO ha hK (rerunSafe_of hK ho hE fun hD => hO.doneNoRun ha hD)

/-- A write that keeps the tasks, the plan's attests, the runs and the issue's place keeps `JoinedHeadKept`. -/
theorem kept_same {s s' : State} (hK : JoinedHeadKept s) (ht : s'.tasks = s.tasks) (ha : s'.attests = s.attests)
    (hr : s'.runs = s.runs) (ho : s'.outOfWorkflow = s.outOfWorkflow) : JoinedHeadKept s' :=
  kept_of_out hK ha
    ⟨by show s'.tasks.length = _; rw [ht],
      fun i => by show TaskOut s i (s'.tasks.getD i default); rw [ht]; exact taskOut_same hK i,
      fun r h => Or.inl ⟨r, by rw [← hr]; exact h, rfl, rfl⟩⟩ ho (fun _ _ => by rw [ht])

/-- A write of each task as `TaskOut` reads it, with each run one of `s`'s in task and place, on `s`'s plan and place in
or out of the workflow, keeping each task's view where the issue stands ended in the workflow. -/
theorem kept_pointwise {s s' : State} (hK : JoinedHeadKept s) (ha : s'.attests = s.attests)
    (hR : ∀ r ∈ s'.runs, ∃ r0 ∈ s.runs, r0.task = r.task ∧ r0.place = r.place)
    (ho : s'.outOfWorkflow = s.outOfWorkflow) (hl : s'.tasks.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, TaskOut s k (taskAt s' k) ∧
      (s.outOfWorkflow = false → Heads.EndedState s → Heads.endedView (taskAt s' k) = Heads.endedView (taskAt s k))) :
    JoinedHeadKept s' := by
  have hall : ∀ k, TaskOut s k (s'.tasks.getD k default) := fun k => by
    by_cases hkl : k < s.tasks.length
    · exact (hk k hkl).1
    · rw [getD_default_of_le (show s'.tasks.length ≤ k by omega)]
      have := taskOut_same hK k
      rwa [getD_default_of_le (show s.tasks.length ≤ k by omega)] at this
  refine kept_of_out hK ha ⟨hl, hall, fun r h => Or.inl (hR r h)⟩ ho fun hos hE => ?_
  refine List.ext_getElem (by rw [List.length_map, List.length_map, hl]) fun n h1 h2 => ?_
  have hn : n < s.tasks.length := by simpa using h2
  have hn' : n < s'.tasks.length := by simpa using h1
  have e := (hk n hn).2 hos hE
  simp only [List.getElem_map]
  have g1 : s'.tasks[n] = taskAt s' n := by
    show _ = s'.tasks.getD n default
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn', Option.getD_some]
  have g2 : s.tasks[n] = taskAt s n := by
    show _ = s.tasks.getD n default
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hn, Option.getD_some]
  rw [g1, g2]
  exact e

/-- A write of the task at `i` as `TaskOut` reads it, the other tasks, the plan, the runs and the issue's place kept. -/
theorem kept_set {s s' : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (ht : s'.tasks = s.tasks.set i T)
    (ha : s'.attests = s.attests) (hr : s'.runs = s.runs) (ho : s'.outOfWorkflow = s.outOfWorkflow)
    (hT : TaskOut s i T)
    (hE : s.outOfWorkflow = false → Heads.EndedState s → Heads.endedView T = Heads.endedView (taskAt s i)) :
    JoinedHeadKept s' := by
  refine kept_pointwise hK ha (fun r h => ⟨r, by rw [← hr]; exact h, rfl, rfl⟩) ho (by rw [ht, List.length_set])
    fun k hk => ?_
  have hg : taskAt s' k = if i = k then T else taskAt s k := by
    show s'.tasks.getD k default = _
    rw [ht]
    split
    · rename_i hik
      subst hik
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hk, Option.getD_some]
    · rename_i hik
      rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hik, ← List.getD_eq_getElem?_getD]
  rw [hg]
  split
  · rename_i hik
    subst hik
    exact ⟨hT, hE⟩
  · exact ⟨taskOut_same hK k, fun _ _ => rfl⟩

/-- A task written with a joined head, its shape kept. -/
theorem taskOut_head {s : State} {i : Nat} {T : Task} (hsh : shape T = shape (taskAt s i)) (hj : T.joinedHead ≠ "") :
    TaskOut s i T :=
  ⟨hsh, fun _ => ⟨fun _ => hj, fun h => absurd h hj⟩⟩

/-- A task written with its shape and joined head kept, where the field reads it with a joined head. -/
theorem taskOut_headed {s : State} {i : Nat} {T : Task} (hsh : shape T = shape (taskAt s i))
    (hjh : T.joinedHead = (taskAt s i).joinedHead)
    (hH : Reads s.attests (taskAt s i) → (taskAt s i).joinedHead ≠ "") : TaskOut s i T :=
  ⟨hsh, fun hr => ⟨fun _ => by rw [hjh]; exact hH hr, fun hj => absurd (hjh.symm.trans hj) (hH hr)⟩⟩

/-- A task the field reads that stands out of `Unjoined` has a joined head (`JGt`). -/
theorem head_of_stood {s : State} {u : Task} (hK : JoinedHeadKept s) (hu : u ∈ s.tasks) (hr : Reads s.attests u)
    (hnu : ¬ Unjoined s u) : u.joinedHead ≠ "" :=
  (hK.2.2.1 u hu hr).resolve_right hnu

/-- `Unjoined` reads the wait, the state, the place and the shape alone. -/
theorem unjoined_congr {s : State} {T t : Task} (hsh : shape T = shape t) (hw : T.wait = t.wait)
    (hst : T.state = t.state) (hat : T.«at» = t.«at») : Unjoined s T ↔ Unjoined s t := by
  unfold Unjoined Progress.Unstarted
  rw [hw, hst, hat, firstAttesting_line (shape_eq hsh).2.2,
    attestedInputs_shape (s := s) (s' := s) rfl rfl hsh t.«at»]

/-- A task written with its shape, joined head and inputs, place and state kept, in `Unjoined` where `s`'s task was. -/
theorem taskOut_keep {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (hsh : shape T = shape (taskAt s i)) (hjh : T.joinedHead = (taskAt s i).joinedHead)
    (hji : T.joinedInputs = (taskAt s i).joinedInputs) (hat : T.«at» = (taskAt s i).«at»)
    (hst : T.state = (taskAt s i).state) (hU : Unjoined s (taskAt s i) → Unjoined s T) : TaskOut s i T := by
  refine ⟨hsh, fun hr => ⟨fun hnu => ?_, fun hj => ⟨hjh.symm.trans hj, hji, fun r hr' he hp => ?_, fun hd => ?_⟩⟩⟩
  · rw [hjh]
    exact head_of_stood hK (Rows.getD_mem hi) hr fun h => hnu (hU h)
  · exact hK.2.1 r hr' _ (Rows.getD_mem hi) he.symm (by rw [← hat]; exact hp) hr (hjh.symm.trans hj)
  · unfold isDone at hd ⊢
    rw [← hst]
    exact hd

/-- A task written with its shape, joined head and inputs, wait, state and place kept. -/
theorem taskOut_congr {s : State} {i : Nat} {T : Task} (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (hsh : shape T = shape (taskAt s i)) (hjh : T.joinedHead = (taskAt s i).joinedHead)
    (hji : T.joinedInputs = (taskAt s i).joinedInputs) (hw : T.wait = (taskAt s i).wait)
    (hst : T.state = (taskAt s i).state) (hat : T.«at» = (taskAt s i).«at») : TaskOut s i T :=
  taskOut_keep hK hi hsh hjh hji hat hst fun h => (unjoined_congr hsh hw hst hat).2 h

theorem clearHandoff_runs (s : State) (i : Nat) : (clearHandoff s i).runs = s.runs := by
  unfold clearHandoff
  dsimp only
  repeat' split
  all_goals rfl

theorem clearHandoff_out (s : State) (i : Nat) : (clearHandoff s i).outOfWorkflow = s.outOfWorkflow := by
  unfold clearHandoff
  dsimp only
  repeat' split
  all_goals rfl

theorem moveWrite_runs (s : State) (i : Nat) (t : Task) (merger : Bool) : (moveWrite s i t merger).runs = s.runs := by
  unfold moveWrite
  dsimp only
  split
  · rw [clearHandoff_runs]
    split <;> rfl
  · split <;> rfl

/-- In the workflow, an ended state stands in verifying (`VersionRules.verifying`). -/
theorem verifying_of_ended {s : State} (hos : s.outOfWorkflow = false) (hE : Heads.EndedState s) :
    VersionRules.verifying s = true := by
  rcases hE.1 with h | ⟨u, hu, huv⟩
  · exact absurd (hos.symm.trans h) (by decide)
  · exact List.any_eq_true.mpr ⟨u, hu, by simp [huv]⟩

/-! ## The writes of one task -/

/-- W1: the read's answer is of a task with a run at its place, which has a joined head where the field reads it
(`RunJ`). -/
theorem kept_readAnswer {s : State} {i : Nat} {inputs : List Input} (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (hl : (latestRunAt s.runs (taskAt s i).id (taskAt s i).«at»).2 = true) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinedInputs := PullHeadRules.answered (taskAt s i) inputs,
      readCompared := (readInputs s (taskAt s i)).1, readComparedKnown := true }) := by
  rw [EntryZeroRuns.latestRunAt_ran, List.any_eq_true] at hl
  obtain ⟨r, hr, hm⟩ := hl
  simp only [EntryZeroRuns.atPlace, Bool.and_eq_true, beq_iff_eq] at hm
  exact kept_set hK rfl rfl rfl rfl
    (taskOut_headed rfl rfl fun hrd =>
      hK.2.1 r hr _ (Rows.getD_mem hi) hm.1.symm (by rw [hm.2]; exact Int64.le_refl _) hrd)
    fun _ _ => rfl

/-- W2: the join's answer names a head where the plan attests; no task of an ended state waits for its join. -/
theorem kept_joinAnswer {s : State} {i : Nat} {head : String} {inputs : List Input} {blocked : Bool}
    (hK : JoinedHeadKept s) (hw0 : (taskAt s i).wait = WaitJoin) (hh : s.attests = true → head ≠ "") :
    JoinedHeadKept (withTask s i
      { taskAt s i with wait := "", joinedHead := head, joinedInputs := inputs, joinBlocked := blocked }) :=
  kept_set hK rfl rfl rfl rfl ⟨rfl, fun hr => ⟨fun _ => hh hr.1, fun hj => absurd hj (hh hr.1)⟩⟩
    fun _ h => absurd (hw0.symm.trans (Heads.ended_getD h i).2.2.2.2.2) (by decide)

/-- G6: the merge gate's wait, of a task that runs at a step and waits for neither its join (its contract) nor its
attestation: the task stands out of `Unjoined`, so it has a joined head where the field reads it. -/
theorem kept_waitAttest {s : State} {i : Nat} {ra : List AgentOccupant} (hK : JoinedHeadKept s)
    (hi : i < s.tasks.length) (hrun : (taskAt s i).state = TaskRunning) (hwa : (taskAt s i).wait ≠ WaitAttestation)
    (hok : (stepAt (taskAt s i) (taskAt s i).«at»).2 = true) (hwj : (taskAt s i).wait ≠ WaitJoin) :
    JoinedHeadKept { withTask s i { taskAt s i with wait := WaitAttestation } with runningAgents := ra } := by
  refine kept_set hK rfl rfl rfl rfl (taskOut_headed rfl rfl fun hr => head_of_stood hK (Rows.getD_mem hi) hr ?_)
    fun _ h => absurd hrun (Heads.ended_not_running h i hok)
  rintro (⟨hw, -⟩ | ⟨hw, -⟩ | hu | hd | hv)
  · exact hwj hw
  · exact hwa hw
  · exact Heads.ne_zero_of_stepOk hok hu.2.2
  · rw [hrun] at hd; exact absurd hd (by decide)
  · rw [hrun] at hv; exact absurd hv (by decide)

/-- G7: the head a pass records, never empty for a task that implements nothing. -/
theorem kept_passHead {s : State} {i : Nat} {head : String} {passed : Bool} (hK : JoinedHeadKept s)
    (hne : passed = true → head ≠ "") (hp : implements (taskAt s i) = false → passed = true) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinedHead := head, passedHead := if passed then head else (taskAt s i).passedHead }) :=
  kept_set hK rfl rfl rfl rfl ⟨rfl, fun hr => ⟨fun _ => hne (hp hr.2.1), fun hj => absurd hj (hne (hp hr.2.1))⟩⟩
    fun _ _ => rfl

/-- G8: a join asked again: nothing `TaskOut` reads changes. -/
theorem kept_joinAgain {s : State} {i : Nat} (hK : JoinedHeadKept s) (hi : i < s.tasks.length) :
    JoinedHeadKept (withTask s i { taskAt s i with
      joinAttempt := (taskAt s i).joinAttempt + 1, joinUnqueued := false }) :=
  kept_set hK rfl rfl rfl rfl (taskOut_congr hK hi rfl rfl rfl rfl rfl rfl) fun _ _ => rfl

/-- G30: a join's row finished: nothing `TaskOut` reads changes. -/
theorem kept_joinUnqueue {s : State} {i : Nat} (hK : JoinedHeadKept s) (hi : i < s.tasks.length) :
    JoinedHeadKept (withTask s i { taskAt s i with joinUnqueued := true }) :=
  kept_set hK rfl rfl rfl rfl (taskOut_congr hK hi rfl rfl rfl rfl rfl rfl) fun _ _ => rfl

/-- G9: the start of a ready task that waits for its join: running at place 1, waiting for its join. No run of it stands
at place 1 (its named gap) nor at place 0 (`RunJ`, where it has no joined head); an ended state starts nothing. -/
theorem kept_readyJoin {s : State} {i : Nat} (hK : JoinedHeadKept s) (hR : ReadyAt s i)
    (hV : VersionRules.verifying s = false) (hRun : ∀ r ∈ s.runs, r.task = (taskAt s i).id → r.place ≠ 1) :
    JoinedHeadKept (joinStart s i) := by
  have hU := hR.2.1
  unfold joinStart
  refine kept_set hK (Heads.clearHandoff_core _ i).1 (Heads.clearHandoff_core _ i).2.2 (clearHandoff_runs _ i)
    (clearHandoff_out _ i)
    ⟨rfl, fun hr => ⟨fun hnu => absurd (Or.inl ⟨rfl, hU.1⟩) hnu, fun hj => ⟨hj, rfl, fun r hr' he hp => ?_,
      fun hd => absurd ((isDone_running hU.1).symm.trans hd) (by decide)⟩⟩⟩
    fun hos hE => absurd (hV.symm.trans (verifying_of_ended hos hE)) (by decide)
  have e1 : (1 : Int64).toInt = 1 := by decide
  have e0 : (0 : Int64).toInt = 0 := by decide
  have h1 : r.place.toInt ≤ 1 := by
    have := Int64.le_iff_toInt_le.1 hp
    rw [e1] at this
    exact this
  have h2 : r.place.toInt ≠ 1 := fun h => hRun r hr' he (Int64.toInt_inj.1 (by rw [h, e1]))
  have h3 : r.place ≤ (taskAt s i).«at» := by
    rw [hU.2.2, Int64.le_iff_toInt_le, e0]
    omega
  exact hK.2.1 r hr' _ (Rows.getD_mem hR.1) he.symm h3 hr hj

/-- W3: the engine's move of a task. A task the field reads that the move leaves with no joined head waited at no act
and stays there: it was not passed nor ended, waited neither for its join (the guard) nor, with no joined head, for its
attestation (the engine-path contract), and one the field reads has a need, so the move starts it only through its
join. Otherwise it had a joined head (`JGt`), or the move writes one. -/
theorem kept_engineMove {s : State} {i : Nat} {t : Task} {merger : Bool} {ra : List AgentOccupant}
    (hK : JoinedHeadKept s) (hi : i < s.tasks.length)
    (ht : t = { taskAt s i with «at» := t.«at», state := t.state, wait := t.wait, pass := t.pass,
                                passedHead := t.passedHead, joinedHead := t.joinedHead, joinUnqueued := false })
    (hU : Unstarted (taskAt s i) → ¬ Unstarted t → (taskAt s i).needs = [] ∧ VersionRules.verifying s = false)
    (hnd : ¬ ((taskAt s i).state = TaskPassed ∨ isDone (taskAt s i) = true))
    (hjh : implements (taskAt s i) = false → t.joinedHead = (taskAt s i).joinedHead ∨ t.joinedHead ≠ "")
    (hwj : (taskAt s i).wait ≠ WaitJoin)
    (hwa : (taskAt s i).wait = WaitAttestation → implements (taskAt s i) = false → (taskAt s i).joinedHead ≠ "") :
    JoinedHeadKept { moveWrite s i t merger with runningAgents := ra } := by
  have hsh : shape t = shape (taskAt s i) := by rw [ht]; rfl
  have hji : t.joinedInputs = (taskAt s i).joinedInputs := by rw [ht]
  have hmem := Rows.getD_mem hi
  refine kept_set hK (Heads.moveWrite_core s i t merger).1 (Heads.moveWrite_core s i t merger).2.2
    (moveWrite_runs s i t merger) (moveWrite_outOfWorkflow s i t merger) ⟨hsh, fun hr => ?_⟩ fun hos hE => ?_
  · have himp : implements (taskAt s i) = false := hr.2.1
    have hunj : (taskAt s i).joinedHead = "" → Unstarted (taskAt s i) ∧ Unstarted t := fun h0 => by
      rcases hK.2.2.1 _ hmem hr with h1 | ⟨hw, -⟩ | ⟨hw, -⟩ | hu | hd | hv
      · exact absurd h0 h1
      · exact absurd hw hwj
      · exact absurd h0 (hwa hw himp)
      · refine ⟨hu, Classical.byContradiction fun hUt => ?_⟩
        exact (hK.1 _ hmem himp) (hU hu hUt).1
      · exact absurd (Or.inr (by unfold isDone; rw [hd]; rfl)) hnd
      · exact absurd (Or.inr (by unfold isDone; rw [hv]; rfl)) hnd
    rcases hjh himp with hj | hj
    · refine ⟨fun hnu => ?_, fun h0 => ?_⟩
      · rw [hj]
        intro h0
        exact hnu (Or.inr (Or.inr (Or.inl (hunj h0).2)))
      · have ha0 : (taskAt s i).joinedHead = "" := hj.symm.trans h0
        obtain ⟨hu, hut⟩ := hunj ha0
        refine ⟨ha0, hji, fun r hr' he hp => ?_, fun hd => ?_⟩
        · exact hK.2.1 r hr' _ hmem he.symm (by rw [hu.2.2, ← hut.2.2]; exact hp) hr ha0
        · exact absurd ((isDone_running hut.1).symm.trans hd) (by decide)
    · exact ⟨fun _ => hj, fun h => absurd h hj⟩
  · rcases (hE.2 _ hmem).1 with hd | hu
    · exact absurd (Or.inr hd) hnd
    · have hut : Unstarted t := Classical.byContradiction fun hnu => by
        have := (hU hu hnu).2
        rw [verifying_of_ended hos hE] at this
        exact absurd this (by decide)
      unfold Heads.endedView
      have hid : t.id = (taskAt s i).id := by rw [ht]
      rw [hid, hut.1, hut.2.1, hut.2.2, hu.1, hu.2.1, hu.2.2]

/-! ## The writes of every task -/

/-- G16: the run's start, of a task that stands at its place running at a step waiting for nothing, which has a joined
head where the field reads it. -/
theorem kept_startRun {s : State} {r : OpenRun} {run : Run} {rows : List Row} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup)
    (h2 : ∀ t ∈ s.tasks, t.id = r.task → t.«at» = r.place → (stepAt t t.«at»).2 = true)
    (hrt : run.task = r.task)
    (hex : ∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "") :
    JoinedHeadKept (startWrite s r run rows) := by
  obtain ⟨t, ht, hid, hat, hst, hw⟩ := hex
  have hok := h2 t ht hid hat
  have hH : Reads s.attests t → t.joinedHead ≠ "" := fun hrd => head_of_stood hK ht hrd (by
    rintro (⟨hw', -⟩ | ⟨hw', -⟩ | hu | hd | hv)
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · rw [hw] at hw'; exact absurd hw' (by decide)
    · exact Heads.ne_zero_of_stepOk hok hu.2.2
    · rw [hst] at hd; exact absurd hd (by decide)
    · rw [hst] at hv; exact absurd hv (by decide))
  refine kept_of_out hK rfl ⟨rfl, fun i => taskOut_same hK i, fun r' hr' => ?_⟩ rfl (fun _ _ => rfl)
  have hr2 : r' ∈ (if r.entry = 0 ∧ ¬ (∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place) then s.runs
      else putEntryRun s.runs run) := hr'
  split at hr2
  · exact Or.inl ⟨r', hr2, rfl, rfl⟩
  · unfold putEntryRun at hr2
    rcases Workflow.mem_put hr2 with hm | he
    · exact Or.inl ⟨r', (List.mem_filter.mp hm).1, rfl, rfl⟩
    · refine Or.inr fun u hu huid hrd => ?_
      have hut : u = t := C5Frames.eq_of_ids_nodup hN hu ht (by rw [huid, he, hrt, hid])
      subst hut
      exact hH hrd

/-- G3: a write of the issue's pull requests and rows (`GitHubWrite`): each task keeps all but its own pull request. -/
theorem kept_gitHub {s s' : State} (hK : JoinedHeadKept s) (hG : GitHubWrite s s') : JoinedHeadKept s' := by
  obtain ⟨-, -, htl, htk, hs'⟩ := hG
  refine kept_pointwise hK (by rw [hs']) (fun r h => ⟨r, by rw [hs'] at h; exact h, rfl, rfl⟩) (by rw [hs']) htl
    fun k hk => ?_
  have e := (htk k hk).1
  exact ⟨taskOut_congr hK hk (by rw [e]; rfl) (by rw [e]) (by rw [e]) (by rw [e]) (by rw [e]) (by rw [e]),
    fun _ _ => by rw [e]; rfl⟩

/-- The engine's ancestry read: each task keeps all but `passedHeadOnMain`. -/
theorem kept_ancestry {s : State} {tasks : List Task} (hK : JoinedHeadKept s) (hA : AncestryWrite s tasks) :
    JoinedHeadKept { s with tasks } := by
  obtain ⟨htl, htk⟩ := hA
  refine kept_pointwise hK rfl (fun r h => ⟨r, h, rfl, rfl⟩) rfl htl fun k hk => ?_
  have e := (htk k (by omega)).1
  show TaskOut s k (tasks.getD k default) ∧ _
  exact ⟨taskOut_congr hK hk (by rw [e]; rfl) (by rw [e]) (by rw [e]) (by rw [e]) (by rw [e]) (by rw [e]),
    fun _ _ => by show Heads.endedView (tasks.getD k default) = _; rw [e]; rfl⟩

/-- G25: a member's clear keeps each task but its own pull request, and each run but its given mark. -/
theorem kept_treeClear {s s' : State} (hK : JoinedHeadKept s) (hrl : s'.runs.length = s.runs.length)
    (hrk : ∀ k, k < s.runs.length → s'.runs.getD k default = { s.runs.getD k default with given := false })
    (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → TaskPullCleared (taskAt s k) (taskAt s' k))
    (hs' : s' = { s with
      rows := s'.rows, runs := s'.runs, pullRequest := s'.pullRequest, linked := s'.linked,
      tasks := s'.tasks, closeHeld := s'.closeHeld }) : JoinedHeadKept s' := by
  refine kept_pointwise hK (by rw [hs']) (fun r h => ?_) (by rw [hs']) htl fun k hk => ?_
  · obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem h
    have hk' : k < s.runs.length := by omega
    have e := hrk k hk'
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk, Option.getD_some] at e
    refine ⟨s.runs.getD k default, ?_, by rw [e], by rw [e]⟩
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk', Option.getD_some]
    exact List.getElem_mem hk'
  · rcases htk k hk with e | ⟨-, e⟩ <;>
      exact ⟨taskOut_congr hK hk (by rw [e]; rfl) (by rw [e]) (by rw [e]) (by rw [e]) (by rw [e]) (by rw [e]),
        fun _ _ => by rw [e]; rfl⟩

/-- G24: an orphan's re-admission carries each task, its wait for an agent ended, and no run. -/
theorem kept_readmitCarried {s s' : State} (hK : JoinedHeadKept s) (htl : s'.tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → taskAt s' k = { taskAt s k with
      wait := (if (taskAt s k).wait = WaitAgent then "" else (taskAt s k).wait),
      retroHeldTold := (taskAt s' k).retroHeldTold, joinUnqueued := (taskAt s' k).joinUnqueued,
      agentHeldByChildren := false, pullHead := (taskAt s' k).pullHead,
      pullMergeForward := (taskAt s' k).pullMergeForward })
    (ha : s'.attests = s.attests) (hr : s'.runs = []) (ho : s'.outOfWorkflow = s.outOfWorkflow) :
    JoinedHeadKept s' := by
  refine kept_pointwise hK ha (fun r h => by rw [hr] at h; exact absurd h List.not_mem_nil) ho htl fun k hk => ?_
  have e := htk k hk
  refine ⟨taskOut_keep hK hk (by rw [e]; rfl) (by rw [e]) (by rw [e]) (by rw [e]) (by rw [e]) fun hU => ?_,
    fun _ hE => ?_⟩
  · rw [e]
    by_cases hw : (taskAt s k).wait = WaitAgent
    · rcases hU with ⟨hw', -⟩ | ⟨hw', -⟩ | hu | hd | hv
      · rw [hw] at hw'; exact absurd hw' (by decide)
      · rw [hw] at hw'; exact absurd hw' (by decide)
      · exact absurd (hw.symm.trans hu.2.1) (by decide)
      · exact Or.inr (Or.inr (Or.inr (Or.inl hd)))
      · exact Or.inr (Or.inr (Or.inr (Or.inr hv)))
    · refine (unjoined_congr ?_ ?_ ?_ ?_).2 hU
      · rfl
      · exact ite_eq_right hw
      · rfl
      · rfl
  · have hw : (taskAt s k).wait = "" := (Heads.ended_getD hE k).2.2.2.2.2
    rw [e]
    simp only [Heads.endedView, hw, ite_self]

/-- The end of every task: each written done or verifying, waiting for nothing, with its joined head and inputs, so in
`Unjoined`; it leaves the issue out of the workflow (the leave) or the ended state. -/
theorem kept_endTasks {s : State} {ts : List Task} {leave : Bool} (hK : JoinedHeadKept s)
    (hl : ts.length = s.tasks.length)
    (hk : ∀ k < s.tasks.length, ts.getD k default =
      { taskAt s k with state := (if leave = false ∧ merges (taskAt s k) = true then TaskVerifying else TaskDone),
                        wait := "" })
    (hm : leave = false → ∃ t ∈ s.tasks, merges t = true) :
    ({ s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } : State).outOfWorkflow = true ∨
      JoinedHeadKept { s with tasks := ts, outOfWorkflow := leave || s.outOfWorkflow } := by
  by_cases hlv : leave = true
  · left
    show (leave || s.outOfWorkflow) = true
    rw [hlv]
    rfl
  · right
    refine kept_of_parts hK rfl hl (fun k => ?_) (fun r hr => Or.inl ⟨r, hr, rfl, rfl⟩)
      (Or.inr (Or.inl (Heads.endTasks_ended hl hk hm)))
    by_cases hkl : k < s.tasks.length
    · show TaskOutW s k (ts.getD k default)
      rw [hk k hkl]
      refine ⟨rfl, fun hr => ⟨fun hnu => absurd ?_ hnu,
        fun h0 => ⟨h0, rfl, fun r hr' he hp => hK.2.1 r hr' _ (Rows.getD_mem hkl) he.symm hp hr h0⟩⟩⟩
      split
      · exact Or.inr (Or.inr (Or.inr (Or.inr rfl)))
      · exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
    · show TaskOutW s k (ts.getD k default)
      rw [getD_default_of_le (show ts.length ≤ k by omega)]
      have := (taskOut_same hK k).w
      rwa [getD_default_of_le (show s.tasks.length ≤ k by omega)] at this

/-- G23: a new generation with no plan rows: its one task implements, on a plan that attests nothing, with no run. -/
theorem kept_newRun {s' : State} {st : TaskState} {at_ : Int64} {line : List LineStep}
    (ht : s'.tasks = [noPlanTask st at_ line]) (ha : s'.attests = false) (hr : s'.runs = [])
    (himp : implements (noPlanTask st at_ line) = true) (hI : ImplementingImplements (noPlanTask st at_ line))
    (hIA : ∀ u ∈ s'.tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept s' := by
  refine ⟨fun u hu hi => ?_, fun r h => by rw [hr] at h; exact absurd h List.not_mem_nil,
    fun u _ hrd => absurd hrd.1 (by rw [ha]; decide), fun u _ hrd => absurd hrd.1 (by rw [ha]; decide),
    fun u hu => ?_, hIA, Or.inr (Or.inr fun u _ hrd => absurd hrd.1 (by rw [ha]; decide))⟩
  · rw [ht, List.mem_singleton] at hu
    subst hu
    rw [himp] at hi
    exact absurd hi (by decide)
  · rw [ht, List.mem_singleton] at hu
    subst hu
    exact hI

/-! ## The review handler's writes -/

/-- The engine's review handler, its task loaded and attesting an input where the field could read it. -/
theorem kept_reviewHandler {s : State} {at_ : Core.Time} {v : ReviewFact} (hK : JoinedHeadKept s)
    (hC : Rows.Contract s) (hl : LoadedState (s.tasks.getD (taskIndex s.tasks v.task).1 default))
    (hA : AttestsAnInput s v.task) : JoinedHeadKept (Workflow.reviewHandler s at_ v).1 := by
  have hO := jhOut_reviewHandler s at_ v hC.1 hC.2.2 hK hA
  have ha : (Workflow.reviewHandler s at_ v).1.attests = s.attests :=
    (Writes.moves_reviewHandler hC.2.2 hl).frame.2.2.1
  exact JHOut.kept hO ha hK (rerunSafe_of hK (reviewHandler_outOfWorkflow s at_ v)
    (fun _ hE => by rw [(Heads.reviewHandler_ended (at_ := at_) hE hl).1]) fun hD => hO.doneNoRun ha hD)

/-- The engine's settle of a task's review round, its task loaded and attesting an input where the field reads it. -/
theorem kept_roundSettle {s : State} {at_ : Core.Time} {task : String} {before : Round} {said : String}
    {answered : Bool} (hK : JoinedHeadKept s) (hC : Rows.Contract s)
    (hl : LoadedState (s.tasks.getD (taskIndex s.tasks task).1 default)) (hA : AttestsAnInput s task) :
    JoinedHeadKept (Progress.roundSettle s at_ task before said answered).1 := by
  have hO := jhOut_roundSettle s at_ task before said answered hC.1 hC.2.2 hK hA
  have ha : (Progress.roundSettle s at_ task before said answered).1.attests = s.attests :=
    (Writes.moves_roundSettle hC.2.2 hl).frame.2.2.1
  exact JHOut.kept hO ha hK (rerunSafe_of hK (roundSettle_outOfWorkflow s at_ task before said answered)
    (fun _ hE => by
      rw [(Heads.roundSettle_ended (at_ := at_) (before := before) (said := said) (answered := answered) hE hl).1])
    fun hD => hO.doneNoRun ha hD)

/-! ## The run's start: a line walked beside its merge -/

/-- A line walked beside its merge drops only retros. -/
theorem mem_besideMerge {l : List LineStep} {st : LineStep} (h : st ∈ besideMerge l) : st ∈ l := by
  unfold besideMerge at h
  split at h
  · exact (List.mem_filter.mp h).1
  · exact h

/-- A line walked beside its merge implements where the line does: no retro implements (`Rows.ImplementsAtSteps`). -/
theorem implements_besideMerge {t : Task} (hI : Rows.ImplementsAtSteps t) :
    implements { t with line := besideMerge t.line } = implements t := by
  unfold implements
  dsimp only
  cases h' : t.line.any (·.implements)
  · cases h'' : (besideMerge t.line).any (·.implements)
    · rfl
    · obtain ⟨st, hst, hsi⟩ := List.any_eq_true.mp h''
      rw [List.any_eq_true.mpr ⟨st, mem_besideMerge hst, hsi⟩] at h'
      exact absurd h' (by decide)
  · obtain ⟨st, hst, hsi⟩ := List.any_eq_true.mp h'
    refine List.any_eq_true.mpr ⟨st, ?_, hsi⟩
    unfold besideMerge
    split
    · refine List.mem_filter.mpr ⟨hst, ?_⟩
      have := (hI st hst hsi).2.1
      simpa using this
    · exact hst

/-- G10: the run's start turns the plan attesting. Each task is unstarted, or at its first step running and waiting for
its join (one with no needs implements, by the plan contract, and its line walked beside its merge implements too: no
retro implements); a run's task at or before its place is neither; no task holds joined inputs where it holds no joined
head; and no task has ended. -/
theorem kept_runStarted {s : State} {tasks : List Task} (hK : JoinedHeadKept s)
    (htl : tasks.length = s.tasks.length)
    (htk : ∀ k, k < s.tasks.length → tasks.getD k default = { taskAt s k with line := (tasks.getD k default).line } ∧
      ((tasks.getD k default).line = (taskAt s k).line ∨ (tasks.getD k default).line = besideMerge (taskAt s k).line))
    (hat : ∀ t ∈ s.tasks, Unstarted t ∨
      (t.«at» = 1 ∧ t.state = TaskRunning ∧ t.wait ≠ WaitAttestation ∧ phaseAt t ≠ Retro ∧ phaseAt t ≠ Merging))
    (hwn : ∀ t ∈ s.tasks, ¬ Unstarted t → t.wait = WaitJoin ∨ t.needs = [])
    (hrun : ∀ r ∈ s.runs, ∀ t ∈ s.tasks, t.id = r.task → r.place ≤ t.«at» → ¬ Unstarted t ∧ t.wait ≠ WaitJoin)
    (hin : ∀ t ∈ s.tasks, t.joinedHead = "" → t.joinedInputs = []) :
    JoinedHeadKept { s with attests := true, tasks } := by
  have hof : ∀ u ∈ tasks, ∃ k < s.tasks.length, u = { taskAt s k with line := u.line } ∧
      implements u = implements (taskAt s k) ∧ ∀ st ∈ u.line, st ∈ (taskAt s k).line := fun u hu => by
    obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem hu
    have hk2 : k < s.tasks.length := by omega
    have hg : tasks[k] = tasks.getD k default := by simp [List.getD_eq_getElem?_getD, hk]
    obtain ⟨e, hl⟩ := htk k hk2
    rw [hg]
    refine ⟨k, hk2, e, ?_, ?_⟩
    · rcases hl with hl | hl
      · rw [e]; unfold implements; dsimp only; rw [hl]
      · rw [e]; dsimp only; rw [hl]
        exact implements_besideMerge (hK.2.2.2.2.2.1 _ (Rows.getD_mem hk2))
    · rcases hl with hl | hl <;> rw [hl] <;> intro st hst
      · exact hst
      · exact mem_besideMerge hst
  have himp : ∀ t ∈ s.tasks, ¬ Unstarted t → t.wait ≠ WaitJoin → implements t = true := fun t ht hU hw => by
    cases h' : implements t
    · rcases hwn t ht hU with h | h
      · exact absurd h hw
      · exact absurd h (hK.1 t ht h')
    · rfl
  have hrunning : ∀ t ∈ s.tasks, t.state = TaskRunning := fun t ht => by
    rcases hat t ht with h | ⟨-, h, -⟩
    · exact h.1
    · exact h
  refine ⟨fun u hu hi => ?_, fun r hr u hu hid hp hrd => ?_, fun u hu hrd => ?_, fun u hu hrd hj => ?_,
    fun u hu => ?_, fun u hu => ?_, Or.inr (Or.inr fun u hu _ _ hd => ?_)⟩
  · obtain ⟨k, hk, e, hie, -⟩ := hof u hu
    have hn : u.needs = (taskAt s k).needs := by rw [e]
    rw [hn]
    exact hK.1 _ (Rows.getD_mem hk) (hie ▸ hi)
  · obtain ⟨k, hk, e, hie, -⟩ := hof u hu
    have hmem := Rows.getD_mem hk
    have hid' : (taskAt s k).id = r.task := (congrArg Task.id e).symm.trans hid
    have hp' : r.place ≤ (taskAt s k).«at» := (congrArg Task.«at» e) ▸ hp
    obtain ⟨hU, hw⟩ := hrun r hr _ hmem hid' hp'
    have h1 : implements (taskAt s k) = false := hie ▸ hrd.2.1
    rw [himp _ hmem hU hw] at h1
    exact absurd h1 (by decide)
  · obtain ⟨k, hk, e, hie, -⟩ := hof u hu
    have hmem := Rows.getD_mem hk
    have hw : u.wait = (taskAt s k).wait := by rw [e]
    have hst : u.state = (taskAt s k).state := by rw [e]
    have hat' : u.«at» = (taskAt s k).«at» := by rw [e]
    by_cases hU : Unstarted (taskAt s k)
    · exact Or.inr (Or.inr (Or.inr (Or.inl ⟨hst.trans hU.1, hw.trans hU.2.1, hat'.trans hU.2.2⟩)))
    · rcases hat _ hmem with h | ⟨-, hst', -⟩
      · exact absurd h hU
      · by_cases hwj : (taskAt s k).wait = WaitJoin
        · exact Or.inr (Or.inl ⟨hw.trans hwj, hst.trans hst'⟩)
        · have h1 : implements (taskAt s k) = false := hie ▸ hrd.2.1
          rw [himp _ hmem hU hwj] at h1
          exact absurd h1 (by decide)
  · obtain ⟨k, hk, e, -, -⟩ := hof u hu
    have hjh : u.joinedHead = (taskAt s k).joinedHead := by rw [e]
    have hji : u.joinedInputs = (taskAt s k).joinedInputs := by rw [e]
    rw [hji]
    exact hin _ (Rows.getD_mem hk) (hjh ▸ hj)
  · obtain ⟨k, hk, -, -, hsub⟩ := hof u hu
    exact fun st hst => hK.2.2.2.2.1 _ (Rows.getD_mem hk) st (hsub st hst)
  · obtain ⟨k, hk, -, -, hsub⟩ := hof u hu
    exact fun st hst => hK.2.2.2.2.2.1 _ (Rows.getD_mem hk) st (hsub st hst)
  · obtain ⟨k, hk, e, -, -⟩ := hof u hu
    have hs0 : u.state = (taskAt s k).state := by rw [e]
    have hs : u.state = TaskRunning := hs0.trans (hrunning (taskAt s k) (Rows.getD_mem hk))
    exact absurd ((isDone_running hs).symm.trans hd) (by decide)

/-! ## A version of the plan -/

/-- Index `k` below a prefix's length reads the prefix's step. -/
theorem getD_prefix {l m : List LineStep} (h : l <+: m) {k : Nat} (hk : k < l.length) :
    m.getD k default = l.getD k default := by
  obtain ⟨r, rfl⟩ := h
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD, List.getElem?_append_left hk]

/-- An index at or past a prefix's length reads a step of what follows it. -/
theorem getD_mem_drop {l m : List LineStep} (_h : l <+: m) {k : Nat} (hk1 : l.length ≤ k) (hk2 : k < m.length) :
    m.getD k default ∈ m.drop l.length := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hk2, Option.getD_some]
  have e : m[k] = (m.drop l.length)[k - l.length]'(by rw [List.length_drop]; omega) := by
    rw [List.getElem_drop]; congr 1; omega
  rw [e]
  exact List.getElem_mem _

/-- The step places of a line extended by steps at no step place are the line's, each at its step. -/
theorem stepPlace_prefix {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false) (p : Int64) :
    (isStepPlace u p = true ↔ isStepPlace t p = true) ∧ (isStepPlace t p = true → stepAt u p = stepAt t p) := by
  have hlen : t.line.length ≤ u.line.length := h.length_le
  have ht : t.line.length < 2 ^ 62 := by omega
  have fwd : isStepPlace t p = true → stepAt u p = stepAt t p ∧ isStepPlace u p = true := fun hp => by
    rw [Heads.isStepPlace_eq] at hp
    have h2 : (stepAt t p).2 = true := by
      cases h' : (stepAt t p).2
      · rw [h'] at hp; simp at hp
      · rfl
    obtain ⟨k, hk, rfl⟩ := Heads.stepAt_inv ht h2
    have e1 := Rows.stepAt_place t hk ht
    have e2 := Rows.stepAt_place u (by omega : k < u.line.length) hu
    rw [getD_prefix h hk] at e2
    refine ⟨e2.trans e1.symm, ?_⟩
    rw [Heads.isStepPlace_eq, e2]
    rw [e1] at hp
    exact hp
  refine ⟨⟨fun hp => ?_, fun hp => (fwd hp).2⟩, fun hp => (fwd hp).1⟩
  rw [Heads.isStepPlace_eq] at hp
  have h2 : (stepAt u p).2 = true := by
    cases h' : (stepAt u p).2
    · rw [h'] at hp; simp at hp
    · rfl
  obtain ⟨k, hk, rfl⟩ := Heads.stepAt_inv hu h2
  have e2 := Rows.stepAt_place u hk hu
  rw [e2] at hp
  have hs : Heads.stepPlaced (u.line.getD k default) = true := by simpa using hp
  by_cases hkt : k < t.line.length
  · rw [Heads.isStepPlace_eq, Rows.stepAt_place t hkt ht]
    rw [getD_prefix h hkt] at hs
    simpa using hs
  · rw [hx _ (getD_mem_drop h (by omega) hk)] at hs
    exact absurd hs (by decide)

/-- `LastAccept` of a line extended by steps at no step place is the line's. -/
theorem lastAccept_prefix {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false)
    (hL : Progress.JoinedHead.LastAccept u) : Progress.JoinedHead.LastAccept t := by
  have hP := stepPlace_prefix h hu hx
  refine ⟨?_, fun p hp hq => ?_⟩
  · obtain ⟨p, hp⟩ := hL.1
    exact ⟨p, (hP p).1.1 hp⟩
  · rw [← (hP p).2 hp]
    refine hL.2 p ((hP p).1.2 hp) ?_
    cases h' : isStepPlace u (p + 1)
    · rfl
    · rw [(hP (p + 1)).1.1 h'] at hq; exact absurd hq (by decide)

/-- A task the field reads whose line extends another's by steps at no step place reads as that other does. -/
theorem reads_prefix {a : Bool} {t u : Task} (h : t.line <+: u.line) (hu : u.line.length < 2 ^ 62)
    (hx : ∀ st ∈ u.line.drop t.line.length, Heads.stepPlaced st = false) (hr : Reads a u) : Reads a t := by
  refine ⟨hr.1, ?_, lastAccept_prefix h hu hx hr.2.2⟩
  have hi := hr.2.1
  unfold implements at hi ⊢
  cases h' : t.line.any (·.implements)
  · rfl
  · obtain ⟨st, hst, hsi⟩ := List.any_eq_true.mp h'
    have : u.line.any (·.implements) = true := List.any_eq_true.mpr ⟨st, h.subset hst, hsi⟩
    rw [this] at hi; exact absurd hi (by decide)

/-- **A version keeps a started attester's attested inputs** (`plan/blocks.go:474-498`): the attester keeps its place,
id, needs and step, it implements as it did (`Heads.implements_addsEnd_at`), and its walk finds what it found
(`Heads.implInputs_replan`), as `Heads.replan_failHeld` reads them. -/
theorem attested_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (hN : (s.tasks.map (·.id)).Nodup) (hSt : Heads.StartsKept s)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnd : (tasks.map (·.id)).Nodup) (hI : ∀ u ∈ tasks, Rows.ImplementsAtSteps u)
    {t u : Task} (ht : t ∈ s.tasks) (hts : ¬ Unstarted t) (hae : Heads.AddsEnd t u) (he : u = { t with line := u.line })
    (hBu : u.line.length < 2 ^ 62) (hu : u ∈ tasks) (himp : implements t = false) {id : String}
    (hid : id ∈ attestedInputs s t t.«at») : id ∈ attestedInputs { s with tasks, rows, planRoles } u u.«at» := by
  have hat : u.«at» = t.«at» := by rw [he]
  have himpu : implements u = false := by rw [Heads.implements_addsEnd_at hae (hI u hu)]; exact himp
  unfold attestedInputs at hid ⊢
  rw [hat]
  rcases hsa : stepAt t t.«at» with ⟨st, ok⟩
  rw [hsa] at hid
  cases ok
  · simp at hid
  · have hsu : stepAt u t.«at» = (st, true) := by
      rw [← hsa]; exact Heads.stepAt_addsEnd hae hBu (by rw [hsa])
    rw [hsu]
    dsimp only at hid ⊢
    simp only [himp, himpu, Bool.false_eq_true, ↓reduceIte] at hid ⊢
    split at hid
    · simp at hid
    · rename_i hA
      rw [ite_eq_right hA]
      split at hid
      · simp at hid
      · rename_i hB
        rw [ite_eq_right hB]
        have hid' := List.mem_filter.1 hid
        obtain ⟨hm, heu⟩ := Heads.implInputs_replan (t' := u) hN hSt hkeep hnd hI ht hts (by rw [he]) hid'.1
        exact List.mem_filter.2 ⟨hm, by rw [heu]; exact hid'.2⟩

set_option maxHeartbeats 1000000 in
/-- G22: a version of the plan. A task of an id where a started task stood is that task, its line extended by its retro
and merge (so read as it, `reads_prefix`; its attested inputs kept, `attested_replan`); any other task is unstarted, has
no run at or before its place and holds no joined inputs; the version meets the plan contract; the settle's rerun
stays safe (the ended state's tasks kept, and a done task of the version is a task of `s`). -/
theorem kept_replan {s : State} {tasks : List Task} {rows : List Row} {planRoles : List String}
    (hK : JoinedHeadKept s) (hN : (s.tasks.map (·.id)).Nodup) (hSt : Heads.StartsKept s)
    (hB : ∀ u ∈ tasks, u.line.length < 2 ^ 62) (hIA : ∀ u ∈ tasks, Rows.ImplementsAtSteps u)
    (hkeep : ∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed))
    (hnew : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t')
    (hnd : (tasks.map (·.id)).Nodup) (hP : ∀ t' ∈ tasks, implements t' = false → t'.needs ≠ [])
    (hI : ∀ t' ∈ tasks, ImplementingImplements t')
    (hR : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → ∀ r ∈ s.runs, r.task = t'.id →
      ¬ r.place ≤ t'.«at»)
    (hJI : ∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" → t'.joinedInputs = []) :
    JoinedHeadKept { s with tasks, rows, planRoles } := by
  have hold : ∀ u ∈ tasks, ¬ (∀ t ∈ s.tasks, t.id = u.id → Unstarted t) →
      ∃ t ∈ s.tasks, ¬ Unstarted t ∧ Heads.AddsEnd t u ∧ u = { t with line := u.line } ∧
        (Reads s.attests u → Reads s.attests t) := fun u hu hn => by
    have hex : ∃ t ∈ s.tasks, t.id = u.id ∧ ¬ Unstarted t :=
      Classical.byContradiction fun hc =>
        hn fun t ht hid => Classical.byContradiction fun hU => hc ⟨t, ht, hid, hU⟩
    obtain ⟨t, ht, hid, hU⟩ := hex
    obtain ⟨t', ht', e, hpre, hx, -⟩ := hkeep t ht hU
    have hut : u = t' := C5Frames.eq_of_ids_nodup hnd hu ht' (by rw [e]; exact hid.symm)
    subst hut
    refine ⟨t, ht, hU, ⟨hpre, hx⟩, e, fun hr => reads_prefix hpre (hB _ hu) (fun st hst => ?_) hr⟩
    unfold Heads.stepPlaced
    rcases hx st hst with h | h <;> rw [h] <;> rfl
  refine ⟨fun u hu hi => hP u hu hi, fun r hr u hu hid hp hrd => ?_, fun u hu hrd => ?_, fun u hu hrd hj => ?_,
    fun u hu => hI u hu, fun u hu => hIA u hu, ?_⟩
  · by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
    · exact absurd hp (hR u hu hall r hr hid.symm)
    · obtain ⟨t, ht, -, -, e, hrt⟩ := hold u hu hall
      have huj : u.joinedHead = t.joinedHead := by rw [e]
      rw [huj]
      exact hK.2.1 r hr t ht (by rw [← hid, e]) (by rw [e] at hp; exact hp) (hrt hrd)
  · by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
    · exact Or.inr (Or.inr (Or.inr (Or.inl (hnew u hu hall))))
    · obtain ⟨t, ht, hts, hae, e, hrt⟩ := hold u hu hall
      have hrd' := hrt hrd
      have huw : u.wait = t.wait := by rw [e]
      have hus : u.state = t.state := by rw [e]
      have huj : u.joinedHead = t.joinedHead := by rw [e]
      rcases hK.2.2.1 t ht hrd' with h | ⟨hw, hst⟩ | ⟨hw, hst, -, hai⟩ | h | h | h
      · exact Or.inl (by rw [huj]; exact h)
      · exact Or.inr (Or.inl ⟨huw.trans hw, hus.trans hst⟩)
      · obtain ⟨id, hid⟩ := List.exists_mem_of_ne_nil _ hai
        have hid' := attested_replan (rows := rows) (planRoles := planRoles) hN hSt hkeep hnd hIA ht hts hae e
          (hB u hu) hu hrd'.2.1 hid
        exact Or.inr (Or.inr (Or.inl ⟨huw.trans hw, hus.trans hst,
          firstAttesting_le_attested (List.ne_nil_of_mem hid') (hB u hu), List.ne_nil_of_mem hid'⟩))
      · exact absurd h hts
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl (hus.trans h)))))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (hus.trans h)))))
  · by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
    · exact hJI u hu hall hj
    · obtain ⟨t, ht, -, -, e, hrt⟩ := hold u hu hall
      have hji : u.joinedInputs = t.joinedInputs := by rw [e]
      have huj : u.joinedHead = t.joinedHead := by rw [e]
      rw [hji]
      exact hK.2.2.2.1 t ht (hrt hrd) (huj.symm.trans hj)
  · rcases hK.2.2.2.2.2.2 with ho | hE | hD
    · exact Or.inl ho
    · refine Or.inr (Or.inl ⟨?_, fun u hu => ?_⟩)
      · rcases hE.1 with ho | ⟨v, hv, hvv⟩
        · exact Or.inl ho
        · have hnu : ¬ Unstarted v := fun hU => by rw [hU.1] at hvv; exact absurd hvv (by decide)
          obtain ⟨v', hv', ev, -⟩ := hkeep v hv hnu
          exact Or.inr ⟨v', hv', by rw [ev]; exact hvv⟩
      · by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
        · have hU := hnew u hu hall
          exact ⟨Or.inr hU, hU.2.1⟩
        · obtain ⟨t, ht, -, -, e, -⟩ := hold u hu hall
          have := hE.2 t ht
          rw [e]
          exact this
    · refine Or.inr (Or.inr fun u hu hrd hj hd r hr hid => ?_)
      by_cases hall : ∀ t ∈ s.tasks, t.id = u.id → Unstarted t
      · have hU := hnew u hu hall
        exact absurd ((isDone_running hU.1).symm.trans hd) (by decide)
      · obtain ⟨t, ht, -, -, e, hrt⟩ := hold u hu hall
        have huj : u.joinedHead = t.joinedHead := by rw [e]
        have hus : u.state = t.state := by rw [e]
        have hdt : isDone t = true := by unfold isDone at hd ⊢; rw [← hus]; exact hd
        have hidt : u.id = t.id := by rw [e]
        exact hD t ht (hrt hrd) (huj.symm.trans hj) hdt r hr (hid.trans hidt)

/-! ## The version writes of a running change (`VersionRules`, LEGION 2026-12-19 05:54:34Z and 09:17:15Z) -/

/-- A task the version writes is of a task of the version: a task of the plan in force kept as it stands, or one of
the version's text (an unstarted task of the plan in force given the version's line and needs, or a task new to the
plan), not started, where every task of the plan in force of its id waits at no act. -/
theorem mem_written {s : State} {v : VersionRules.Version} (hN : (s.tasks.map (·.id)).Nodup) {u' : Task}
    (h : u' ∈ VersionRules.written s v) :
    ∃ t ∈ v.tasks, u'.id = t.id ∧ (u' ∈ s.tasks ∨
      ((∀ u ∈ s.tasks, u.id = t.id → Unstarted u) ∧ u'.line = t.line ∧ u'.needs = t.needs ∧ Unstarted u')) := by
  unfold VersionRules.written at h
  obtain ⟨t, ht, rfl⟩ := List.mem_map.mp h
  refine ⟨t, ht, ?_⟩
  generalize hf : s.tasks.find? (·.id == t.id) = o
  cases o with
  | none =>
    refine ⟨rfl, Or.inr ⟨fun u hu hid => ?_, rfl, rfl, rfl, rfl, rfl⟩⟩
    have := List.find?_eq_none.mp hf u hu
    simp [hid] at this
  | some u =>
    have hu := List.mem_of_find?_eq_some hf
    have hid : u.id = t.id := by simpa using List.find?_some hf
    dsimp only
    split
    · rename_i hun
      have hU : Unstarted u := by
        unfold VersionRules.unstarted at hun
        simp only [Bool.and_eq_true, beq_iff_eq] at hun
        exact ⟨hun.1.1, hun.1.2, hun.2⟩
      refine ⟨hid, Or.inr ⟨fun u0 hu0 hid0 => ?_, rfl, rfl, hU⟩⟩
      rw [C5Frames.eq_of_ids_nodup hN hu0 hu (hid0.trans hid.symm)]
      exact hU
    · exact ⟨hid, Or.inl hu⟩

/-- G (versionKept): a version whose request is the judge's to place is written and starts nothing; every task of the
plan in force finished or waiting at no act, so none waits for its attestation; no task it adds or keeps waiting at no
act has a run at or before its place. -/
theorem kept_versionKept {s : State} {v : VersionRules.Version} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hkeep : ∀ t ∈ s.tasks, ∃ t' ∈ v.tasks, t'.id = t.id)
    (hP : ∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ []) (hI : ∀ t' ∈ v.tasks, ImplementingImplements t')
    (hR : ∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → ∀ r ∈ s.runs,
      r.task = t'.id → ¬ r.place ≤ t'.«at»)
    (hJI : ∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
      t'.joinedInputs = [])
    (hIA : ∀ u ∈ VersionRules.written s v, Rows.ImplementsAtSteps u) :
    JoinedHeadKept { s with tasks := VersionRules.written s v } := by
  have himp : ∀ {u t : Task}, u.line = t.line → implements u = implements t := fun hl => by
    unfold implements; rw [hl]
  refine ⟨fun u hu hi => ?_, fun r hr u hu hid hp hrd => ?_, fun u hu hrd => ?_, fun u hu hrd hj => ?_,
    fun u hu => ?_, hIA, ?_⟩
  · obtain ⟨t, ht, hid, hk | ⟨hall, hl, hn, hU⟩⟩ := mem_written hN hu
    · exact hK.1 u hk hi
    · rw [hn]; exact hP t ht (by rw [← himp hl]; exact hi)
  · obtain ⟨t, ht, hid', hk | ⟨hall, -, -, -⟩⟩ := mem_written hN hu
    · exact hK.2.1 r hr u hk hid hp hrd
    · exact absurd hp (hR u hu (fun t0 ht0 hid0 => hall t0 ht0 (hid0.trans hid')) r hr hid.symm)
  · obtain ⟨t, ht, hid, hk | ⟨hall, hl, hn, hU⟩⟩ := mem_written hN hu
    · rcases hK.2.2.1 u hk hrd with h | h | ⟨hw, -⟩ | h | h | h
      · exact Or.inl h
      · exact Or.inr (Or.inl h)
      · exact absurd (hw.symm.trans (hfin u hk).2) (by decide)
      · exact Or.inr (Or.inr (Or.inr (Or.inl h)))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl h))))
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr h))))
    · exact Or.inr (Or.inr (Or.inr (Or.inl hU)))
  · obtain ⟨t, ht, hid, hk | ⟨hall, hl, hn, hU⟩⟩ := mem_written hN hu
    · exact hK.2.2.2.1 u hk hrd hj
    · exact hJI u hu (fun t0 ht0 hid0 => hall t0 ht0 (hid0.trans hid)) hj
  · obtain ⟨t, ht, hid, hk | ⟨hall, hl, hn, hU⟩⟩ := mem_written hN hu
    · exact hK.2.2.2.2.1 u hk
    · unfold ImplementingImplements; rw [hl]; exact hI t ht
  · rcases hK.2.2.2.2.2.2 with ho | hE | hD
    · exact Or.inl ho
    · exact Or.inr (Or.inl (Heads.ended_versionKept hE hN hkeep))
    · refine Or.inr (Or.inr fun u hu hrd hj hd r hr hid => ?_)
      obtain ⟨t, ht, hid', hk | ⟨-, -, -, hU⟩⟩ := mem_written hN hu
      · exact hD u hk hrd hj hd r hr hid
      · exact absurd ((isDone_running hU.1).symm.trans hd) (by decide)

/-- The change a version or the judge opens (`VersionRules.openChange`): the runs cleared, each task kept but for its
mark of ended work and the verifying merge made done. Each task the field reads has a joined head, waits at no act, or
ended, so it keeps `JGt` with no attested input to read. -/
theorem kept_openChange {s : State} {w : List Task} (hP : ∀ u ∈ w, implements u = false → u.needs ≠ [])
    (hG : ∀ u ∈ w, Reads s.attests u → u.joinedHead ≠ "" ∨ Unstarted u ∨ isDone u = true)
    (hJ : ∀ u ∈ w, Reads s.attests u → u.joinedHead = "" → u.joinedInputs = [])
    (hI : ∀ u ∈ w, ImplementingImplements u)
    (hIA : ∀ u ∈ (VersionRules.openChange s w).tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept (VersionRules.openChange s w) := by
  have hmem : ∀ u ∈ (VersionRules.openChange s w).tasks, ∃ t ∈ w,
      u = { t with endedUnmerged := stepsPassed t && (t.passedHead == "" || !onMain t),
                   state := if t.state == TaskVerifying then TaskDone else t.state } := fun u hu => by
    obtain ⟨t, ht, rfl⟩ := List.mem_map.mp hu
    exact ⟨t, ht, rfl⟩
  refine ⟨fun u hu hi => ?_, fun r hr => absurd hr List.not_mem_nil, fun u hu hr => ?_, fun u hu hr hj => ?_,
    fun u hu => ?_, hIA, Or.inr (Or.inr fun u _ _ _ _ r hr => absurd hr List.not_mem_nil)⟩
  all_goals obtain ⟨t, ht, rfl⟩ := hmem u hu
  · exact hP t ht hi
  · have hr' : Reads s.attests t := hr
    rcases hG t ht hr' with h | h | h
    · exact Or.inl h
    · refine Or.inr (Or.inr (Or.inr (Or.inl ⟨?_, h.2.1, h.2.2⟩)))
      show (if t.state == TaskVerifying then TaskDone else t.state) = TaskRunning
      rw [h.1]
      rfl
    · have hd : (if t.state == TaskVerifying then TaskDone else t.state) = TaskDone := by
        unfold isDone at h
        cases hv : (t.state == TaskVerifying)
        · simp only [hv, Bool.false_or, beq_iff_eq] at h
          simp [h]
        · simp
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl hd))))
  · exact hJ t ht hr hj
  · exact hI t ht

/-- **A version over an issue in verifying that adds a task opens the next change** (`EngineWrite.versionChange`): every
task of the plan in force finished, waiting for nothing; the version's plan contracts. -/
theorem kept_versionChange {s : State} {v : VersionRules.Version} (hK : JoinedHeadKept s)
    (hN : (s.tasks.map (·.id)).Nodup)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true) ∧ t.wait = "")
    (hP : ∀ t' ∈ v.tasks, implements t' = false → t'.needs ≠ []) (hI : ∀ t' ∈ v.tasks, ImplementingImplements t')
    (hJI : ∀ t' ∈ VersionRules.written s v, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → t'.joinedHead = "" →
      t'.joinedInputs = [])
    (hIA : ∀ u ∈ (VersionRules.openChange s (VersionRules.written s v)).tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept (VersionRules.openChange s (VersionRules.written s v)) := by
  have himp : ∀ {u t : Task}, u.line = t.line → implements u = implements t := fun hl => by
    unfold implements; rw [hl]
  refine kept_openChange (fun u hu hi => ?_) (fun u hu hrd => ?_) (fun u hu hrd hj => ?_) (fun u hu => ?_) hIA
  all_goals obtain ⟨t, ht, hid, hk | ⟨hall, hl, hn, hU⟩⟩ := mem_written hN hu
  · exact hK.1 u hk hi
  · rw [hn]; exact hP t ht (by rw [← himp hl]; exact hi)
  · rcases (hfin u hk).1 with hp | hd
    · exact Or.inl (head_of_stood hK hk hrd
        (not_unjoined_of_state (by rw [hp]; decide) (by rw [hp]; decide) (by rw [hp]; decide)))
    · exact Or.inr (Or.inr hd)
  · exact Or.inr (Or.inl hU)
  · exact hK.2.2.2.1 u hk hrd hj
  · exact hJI u hu (fun t0 ht0 hid0 => hall t0 ht0 (hid0.trans hid)) hj
  · exact hK.2.2.2.2.1 u hk
  · unfold ImplementingImplements; rw [hl]; exact hI t ht

/-- **The judge of the close opens the change a kept request waited for** (`EngineWrite.keptChange`): every task of the
plan in force finished or waiting at no act, waiting for nothing. -/
theorem kept_keptChange {s : State} (hK : JoinedHeadKept s)
    (hfin : ∀ t ∈ s.tasks, (t.state = TaskPassed ∨ isDone t = true ∨ Unstarted t) ∧ t.wait = "")
    (hIA : ∀ u ∈ (VersionRules.openChange s s.tasks).tasks, Rows.ImplementsAtSteps u) :
    JoinedHeadKept (VersionRules.openChange s s.tasks) := by
  refine kept_openChange (fun u hu => hK.1 u hu) (fun u hu hrd => ?_) (fun u hu => hK.2.2.2.1 u hu)
    (fun u hu => hK.2.2.2.2.1 u hu) hIA
  rcases (hfin u hu).1 with hp | hd | hU
  · exact Or.inl (head_of_stood hK hu hrd
      (not_unjoined_of_state (by rw [hp]; decide) (by rw [hp]; decide) (by rw [hp]; decide)))
  · exact Or.inr (Or.inr hd)
  · exact Or.inr (Or.inl hU)

/-! ## Every write -/

/-- **A write from an issue out of the workflow leaves it out, or opens a new generation** that keeps
`JoinedHeadKept` (its one task implements, on a plan that attests nothing). -/
theorem write_out_jh {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (ho : s.outOfWorkflow = true) (hC' : Rows.Contract s') : s'.outOfWorkflow = true ∨ JoinedHeadKept s' := by
  cases hw with
  | gitHub s' _ hg => exact Or.inl (by rw [hg.2.2.2.2]; exact ho)
  | engineMove i t merger ra => exact Or.inl ((moveWrite_outOfWorkflow s i t merger).trans ho)
  | readyJoin i _ => exact Or.inl ((clearHandoff_out _ i).trans ho)
  | endTasks ts leave => exact Or.inl (by simp only [ho, Bool.or_true])
  | versionChange v _ hout => exact absurd (ho.symm.trans hout) (by decide)
  | versionKept v => exact Or.inl ho
  | keptChange _ hout => exact absurd (ho.symm.trans hout) (by decide)
  | reviewHandler «at» v => exact Or.inl ((reviewHandler_outOfWorkflow s «at» v).trans ho)
  | roundSettle «at» task before said answered =>
    exact Or.inl ((roundSettle_outOfWorkflow s «at» task before said answered).trans ho)
  | newRun s' st «at» line rs _ htasks _ _ _ _ _ himp hII heq =>
    exact Or.inr (kept_newRun htasks (by rw [heq]) (by rw [heq]) himp hII hC'.2.1)
  | readmitCarried s' _ _ _ _ _ _ _ _ _ hout => exact absurd (ho.symm.trans hout) (by decide)
  | treeClear s' _ _ _ _ _ _ _ heq => exact Or.inl (by rw [heq]; exact ho)
  | _ => first | exact Or.inl ho | exact Or.inl rfl

set_option maxHeartbeats 1000000 in
/-- **Every engine write keeps `JoinedHeadKept`** or takes the issue out of the workflow, from a state that meets the
rows' contract, to one that meets it (the contract on acts, `ActsOKN`, gives the latter): each write by its premises
(`Fact.lean`); a version of the plan reads `Heads.StartsKept` (the heads' invariant gives it in the workflow). -/
theorem write_joinedHeadKept {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R)
    (hK : JoinedHeadKept s) (hC : Rows.Contract s) (hC' : Rows.Contract s')
    (hSt : s.outOfWorkflow = true ∨ Heads.StartsKept s) : s'.outOfWorkflow = true ∨ JoinedHeadKept s' := by
  cases hw with
  | readAnswer i inputs hi _ _ hl _ => exact Or.inr (kept_readAnswer hK hi hl)
  | joinAnswer i head inputs blocked hw0 _ hh => exact Or.inr (kept_joinAnswer hK hw0 hh)
  | startRun r run rows _ h2 hrt _ _ _ _ _ _ _ hex =>
    exact Or.inr (kept_startRun hK hC.1 (fun t ht hid hat => (h2 t ht hid hat).2.2.1) hrt hex)
  | retroStart r run _ he _ _ _ _ _ _ hex =>
    obtain ⟨t, ht, hid, -, hp, hcase⟩ := hex
    rcases hcase with ⟨-, -, hph⟩ | ⟨hout, -, -⟩
    · exact Or.inr (kept_same hK rfl rfl
        (Retro.startWrite_runs he (Retro.retro_unstood hC.1 ht hid hph hp)) rfl)
    · exact Or.inl hout
  | retroRestart r run _ _ _ _ _ _ _ _ _ hex =>
    obtain ⟨t, ht, hid, -, -, hw⟩ := hex
    cases hout : s.outOfWorkflow with
    | true => exact Or.inl hout
    | false =>
      obtain ⟨hp0, he, hph⟩ := hw hout
      exact Or.inr (kept_same hK rfl rfl
        (Retro.startWrite_runs he (Retro.retro_unstood hC.1 ht hid hph (Or.inl hp0))) rfl)
  | runEnd => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | gitHub s' _ hG _ => exact Or.inr (kept_gitHub hK hG)
  | snapshot => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | ancestry tasks hA => exact Or.inr (kept_ancestry hK hA)
  | engineMove i t merger ra hi ht _ _ _ _ _ _ hU hnd _ _ _ hjh hwj hwa =>
    exact Or.inr (kept_engineMove hK hi ht hU hnd hjh hwj hwa)
  | wanted => exact Or.inl rfl
  | endTasks ts leave hl hk hm => exact kept_endTasks hK hl hk hm
  | reviewHandler at_ v hl _ hA => exact Or.inr (kept_reviewHandler hK hC hl hA)
  | roundSettle at_ task before said answered hl _ hA => exact Or.inr (kept_roundSettle hK hC hl hA)
  | moved => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | closeHeldWrite => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | tell => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | waitAttest i ra hi _ hrun hwa hok _ _ _ _ _ hwj => exact Or.inr (kept_waitAttest hK hi hrun hwa hok hwj)
  | passHead i head passed hi _ _ _ _ hne _ _ hp => exact Or.inr (kept_passHead hK hne hp)
  | joinAgain i hi _ _ _ _ => exact Or.inr (kept_joinAgain hK hi)
  | readyJoin i hR hV hRun => exact Or.inr (kept_readyJoin hK hR hV hRun)
  | runStarted tasks _ htl htk hat hwn hrun hin => exact Or.inr (kept_runStarted hK htl htk hat hwn hrun hin)
  | signedOff => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | signOffTaken => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | retroOpens => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | rowWrite => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | replan tasks rows planRoles _ _ hkeep hnew hnd _ hP hI hR hJI _ _ =>
    rcases hSt with ho | hS
    · exact Or.inl ho
    · exact Or.inr (kept_replan hK hC.1 hS hC'.2.2 hC'.2.1 hkeep hnew hnd hP hI hR hJI)
  | versionChange v _ _ _ _ hfin _ _ hP hI hJI => exact Or.inr (kept_versionChange hK hC.1 hfin hP hI hJI hC'.2.1)
  | versionKept v _ _ _ hfin hkeep _ hP hI hR hJI =>
    exact Or.inr (kept_versionKept hK hC.1 hfin hkeep hP hI hR hJI hC'.2.1)
  | keptChange _ _ _ _ hfin => exact Or.inr (kept_keptChange hK hfin hC'.2.1)
  | newRun s' st at_ line rs _ htasks _ _ _ _ _ himp hII heq =>
    exact Or.inr (kept_newRun htasks (by rw [heq]) (by rw [heq]) himp hII hC'.2.1)
  | readmitCarried s' rs _ _ htl htk _ _ _ hs' _ =>
    cases ho' : s'.outOfWorkflow
    · exact Or.inr (kept_readmitCarried hK htl htk (by rw [hs']) (by rw [hs'])
        (ho'.trans ‹s.outOfWorkflow = false›.symm))
    · exact Or.inl rfl
  | treeClear s' _ _ _ hrl hrk htl htk hs' => exact Or.inr (kept_treeClear hK hrl hrk htl htk hs')
  | owner => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | tree => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | treeWaits => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | childrenWaitEnd => exact Or.inr (kept_same hK rfl rfl rfl rfl)
  | defaultPlanAtClose st at_ old line hout _ _ _ _ => exact Or.inl hout
  | joinUnqueue i hi _ _ => exact Or.inr (kept_joinUnqueue hK hi)

/-! ## Acts, closes, facts -/

/-- What the acts' walk reads of a state: the issue out of the workflow, or `JoinedHeadKept` with the rows' contract;
`HeadsInv` (a version reads `StartsKept`), and the tasks' distinct ids. -/
def JHA (s : State) : Prop :=
  (s.outOfWorkflow = true ∨ (JoinedHeadKept s ∧ Rows.Contract s)) ∧ Heads.HeadsInv s ∧ (s.tasks.map (·.id)).Nodup

/-- Every core event keeps `JHA`, under the event's contracts (`step_joinedHeadKept`, `Heads.step_headsInv`). -/
theorem step_jha {s : State} {e : Event} (h : JHA s)
    (hM : e.kind = EventAwaitAgent → Progress.StartMatches s e.agentStart)
    (hR : e.kind = EventReport → SelfCovStep.ReportOK s e.report)
    (hC : e.kind = EventReport → e.report.read.head = "" ∨ e.report.read.head = e.report.commit)
    (hRh : e.kind = EventReport → Heads.ReportOfStep s e.report)
    (hP : e.kind = EventPullRequest → Heads.PullOfStep s e.pullRequest) : JHA (step s e).1 := by
  obtain ⟨hJ, hH, hN⟩ := h
  refine ⟨?_, Heads.step_headsInv s e hH hN hRh hP, Heads.step_nodup s e hN⟩
  rcases hJ with ho | ⟨hK, hRc⟩
  · exact Or.inl ((step_outOfWorkflow s e).trans ho)
  · exact Or.inr ⟨(step_joinedHeadKept s e hN hK hM hR hC).1, (MergedNeverBack.step_keeps_contract hRc).2⟩

/-- Every engine write keeps `JHA`, to a state that meets the contract with its rows sorted. -/
theorem write_jha {s s' : State} {Q R : List (String × Int64)} (hw : EngineWrite s s' Q R) (h : JHA s)
    (hC : Progress.Contract s') (hr : Heads.RowsSorted s'.rows) : JHA s' := by
  obtain ⟨hJ, hH, hN⟩ := h
  refine ⟨?_, Heads.write_headsInv hw hH hN hr hC, hC.1.1⟩
  cases ho : s.outOfWorkflow
  · rcases hJ with h' | ⟨hK, hRc⟩
    · exact absurd (ho.symm.trans h') (by decide)
    · exact (write_joinedHeadKept hw hK hRc hC.1 (hH.imp id (·.2))).imp id fun hK' => ⟨hK', hC.1⟩
  · exact (write_out_jh hw ho hC.1).imp id fun hK' => ⟨hK', hC.1⟩

/-- **Every act list the contract on acts admits keeps `JHA`**, read as `Heads.ActsHeads` reads it, each report's read
naming its commit, and ends where `final` holds. -/
theorem acts_jha {guard : State → Act → Prop} {final : State → Prop} :
    ∀ (acts : List Act) (s : State) (P : List (String × Int64)), JHA s →
      ActsOKN step guard final s P acts → Heads.ActsHeads s acts → ReadsCommit acts →
      JHA (runActs step s acts) ∧ final (runActs step s acts)
  | [], _, _, h, hA, _, _ => ⟨h, hA.2⟩
  | .event e :: acts, s, P, h, hA, hH, hRC => by
    obtain ⟨-, hE, hR, -, hA⟩ := hA
    obtain ⟨hRh, hP, hH⟩ := hH
    obtain ⟨hc, hRC⟩ := hRC
    exact acts_jha acts (step s e).1 _ (step_jha h hE.1 hR hc hRh hP) hA hH hRC
  | .write s' :: acts, s, P, h, hA, hH, hRC => by
    obtain ⟨-, Q, R, hw, hCs, -, -, -, hA⟩ := hA
    obtain ⟨hr, hH⟩ := hH
    exact acts_jha acts s' _ (write_jha hw h hCs hr) hA hH hRC

/-- The acts after the close's `AgentAvailable` carry no report (`AvailAct`: a run's end or start, or a `SettleStart`),
so each report's read names its commit. -/
theorem readsCommit_of_avail {final : State → Prop} : ∀ (post : List Act) (x : State) (P : List (String × Int64)),
    ActsOKN step AvailAct final x P post → ReadsCommit post
  | [], _, _, _ => trivial
  | .event e :: post, x, P, h => by
    obtain ⟨hg, -, -, -, hrest⟩ := h
    refine ⟨fun hk => ?_, readsCommit_of_avail post _ _ hrest⟩
    cases hg with
    | settleStart at_ p => exact absurd hk (by simp [NewSettleStartAgain, EventSettleStart, EventReport])
  | .write s' :: post, x, P, h => by
    obtain ⟨-, Q, R, -, -, -, -, -, hrest⟩ := h
    exact readsCommit_of_avail post _ _ hrest

/-- **The close of a fact keeps `JHA`**: its `Settle`, the engine's acts inside it, its `AgentAvailable`, and the acts
after it. -/
theorem close_jha (s : State) (at_ : Core.Time) (mid post : List Act) (h : JHA s) (hCl : CloseOKN step at_ mid post s)
    (hM : Heads.ActsHeads (step s (NewSettle at_)).1 mid) (hP : Heads.ActsHeads (availOf step s at_ mid) post)
    (hRC : ReadsCommit mid) :
    JHA (closeFact step s at_ mid post) := by
  have k1 : (NewSettle at_).kind = EventSettle := rfl
  have k2 : ∀ g, (NewAgentAvailable at_ g).kind = EventAgentAvailable := fun _ => rfl
  have h1 := step_jha (e := NewSettle at_) h (fun he => absurd (k1.symm.trans he) (by decide))
    (fun he => absurd (k1.symm.trans he) (by decide)) (fun he => absurd (k1.symm.trans he) (by decide))
    (fun he => absurd (k1.symm.trans he) (by decide)) (fun he => absurd (k1.symm.trans he) (by decide))
  obtain ⟨h2, -, hpost⟩ := acts_jha mid _ [] h1 hCl.2 hM hRC
  have h3 := step_jha (e := NewAgentAvailable at_ (step s (NewSettle at_)).1.generation) h2
    (fun he => absurd ((k2 _).symm.trans he) (by decide))
    (fun he => absurd ((k2 _).symm.trans he) (by decide)) (fun he => absurd ((k2 _).symm.trans he) (by decide))
    (fun he => absurd ((k2 _).symm.trans he) (by decide)) (fun he => absurd ((k2 _).symm.trans he) (by decide))
  exact (acts_jha post _ [] h3 hpost hP (readsCommit_of_avail post _ _ hpost)).1

/-- **Every fact keeps `JoinedHeadKept`** with the rows' contract, or leaves the issue out of the workflow: its acts and
its close's acts as `FactActsN` admits them and as `Heads.ActsHeads` reads them, each report's read naming its commit,
from a state that keeps `HeadsInv` with distinct ids. -/
theorem factOf_joinedHeadKept {s : State} {acts : List Act} {at_ : Core.Time} {mid post : List Act}
    (hJ : s.outOfWorkflow = true ∨ (JoinedHeadKept s ∧ Rows.Contract s)) (hH : Heads.HeadsInv s)
    (hN : (s.tasks.map (·.id)).Nodup) (hF : FactActsN step at_ mid post s [] acts) (hA : Heads.ActsHeads s acts)
    (hM : Heads.ActsHeads (step (runActs step s acts) (NewSettle at_)).1 mid)
    (hP : Heads.ActsHeads (availOf step (runActs step s acts) at_ mid) post)
    (hRC : ReadsCommit acts ∧ ReadsCommit mid) :
    (factOf step s acts at_ mid post).outOfWorkflow = true ∨
      (JoinedHeadKept (factOf step s acts at_ mid post) ∧ Rows.Contract (factOf step s acts at_ mid post)) := by
  obtain ⟨h1, hCl⟩ := acts_jha acts s [] ⟨hJ, hH, hN⟩ hF hA hRC.1
  exact (close_jha _ at_ mid post h1 hCl hM hP hRC.2).1

end JHWalk
end Workflow

/-- info: 'Workflow.JHWalk.write_joinedHeadKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.JHWalk.write_joinedHeadKept

/-- info: 'Workflow.JHWalk.factOf_joinedHeadKept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Workflow.JHWalk.factOf_joinedHeadKept
