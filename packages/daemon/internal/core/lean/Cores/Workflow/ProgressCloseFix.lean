import Cores.Workflow.ProgressClose
import Cores.Workflow.ProofsReturn
import Cores.Workflow.ProofsSettle
import Cores.Workflow.C5
import Cores.Workflow.GateRules
import Cores.Workflow.Rows.EnterExact
import Cores.Workflow.SettleAttest
import Cores.Workflow.ProgressAttestPass
import Cores.Workflow.ProgressSettle
import Cores.Workflow.SettleFixpoint
import Cores.Workflow.GateNotice

/-!
# The close of a fact up to its settle's last pass: the state that pass reads, and the settle's fixpoint

`closeFact step s at mid post` is `Settle`, the engine's acts `mid`, `AgentAvailable` at the generation the settle
leaves, then the engine's acts `post` (`Fact.closeFact`). The settle is
`returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none)))`
(`Step.lean`, `settle`). This file reads all of it but the last pass task by task, which `ProgressCloseLacking.lean`
reads (`returnLacking_tasks`):

* `closeFact_eq`: the close as the last pass of the settle (`returnLacking`) of the state the passes before it leave,
  then the acts `mid`, then `agentAvailable` at the settled state's generation, then the acts `post`;
* `settleInput_contract`: the state `returnLacking` reads keeps the rows' contract (`Rows.Contract`: distinct ids, steps
  of the type implementation at step places, bounded lines), the plan's attests and the tree's lingers of the input;
* the tells of a stall at the merge's gate (`tellGateStalled`, `tellGateWorkStalled`): each is the one tell
  `GateNotice.tellGateNotice_cases` reads, handed its own notice, so each writes no task and no row, of the state its
  told record and the effect counter alone, and only adds effects;
* `fix_rule`: what one more pass of the settle would do to a task of the settle's stepping, where that pass changes
  nothing (`settleFix_fixpoint`); `settleInput_fix`: the state the last pass reads is that stepping with the carried
  joins written, the run end and the release keeping every task (`release_none`).
-/

namespace Workflow
namespace Progress
namespace Close

open Workflow.SettleFrame (frame_holdRetro frame_enter)

/-! ## The close, as the settle's last pass and the release of the agents -/

/-- The state the settle's last pass reads: the waits for a verifying ended where no task verifies, the attestations
settled, the runs over ended, the held retros released, the carried joins made again. -/
def settleInput (s : State) («at» : Core.Time) : Stepping :=
  joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := «at» }))
    none))

/-- The state the settle leaves. -/
def settleOutput (s : State) («at» : Core.Time) : State := (returnLacking (settleInput s «at»)).s

theorem step_settle (s : State) («at» : Core.Time) : (step s (NewSettle «at»)).1 = settleOutput s «at» := by
  simp [step, NewSettle, settle, settleOutput, settleInput, EventSettle, EventReport, EventDelivered, EventPullRequest,
    EventAgentAvailable, EventAwaitAgent]

theorem step_agentAvailable (s : State) («at» : Core.Time) (g : Int64) :
    step s (NewAgentAvailable «at» g) = agentAvailable s «at» g none := by
  simp [step, NewAgentAvailable, EventReport, EventDelivered, EventPullRequest, EventAgentAvailable]

/-- **The close** is the engine's acts `mid` on the state the settle leaves, the release of the agents
(`agentAvailable`, no work point) at the generation of the state the settle leaves, then the engine's acts `post`. -/
theorem closeFact_eq (s : State) («at» : Core.Time) (mid post : List Act) :
    closeFact step s «at» mid post =
      runActs step
        (agentAvailable (runActs step (settleOutput s «at») mid) «at» (settleOutput s «at»).generation none).1 post := by
  unfold closeFact
  simp only [step_settle, step_agentAvailable]

/-! ## The state the last pass reads keeps the rows' contract -/

/-- The release of the held retros keeps every task's id. -/
theorem releaseHeldRetro_ids (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (releaseHeldRetro st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let P : Stepping → Prop := fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id)
  unfold Workflow.releaseHeldRetro
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  refine forIn_range_inv P rfl fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  split
  · exact hb
  rename_i hguard
  split
  · exact hb
  generalize retroHoldOf b.s (b.s.tasks.getD ti default) = q
  obtain ⟨hold, holds⟩ := q
  dsimp only
  split
  · exact ((frame_holdRetro b ti _ hold default rfl).1.2.2.1).trans hb
  · have hstep : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hguard
      simpa using hguard.1
    have hlt : ti < b.s.tasks.length := by
      by_cases hn : ti < b.s.tasks.length
      · exact hn
      · have hd0 : b.s.tasks.getD ti default = default := by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn), Option.getD_none]
        rw [hd0, stepAt_nil rfl] at hstep
        exact absurd hstep (by decide)
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id) =
        b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    have hlt' : ti < (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget : (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).getD ti default =
        { b.s.tasks.getD ti default with state := TaskRunning } := C5Frames.getD_set_self hlt
    have hN2 : ((putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning }).map (·.id)).Nodup := by
      rw [hids2, hb]; exact hN
    have hidx : taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
        (b.s.tasks.getD ti default).id = (ti, true) := by
      have h1 := C5Frames.taskIndex_nodup hN2 hlt'
      rw [hget] at h1
      exact h1
    have hf : (taskIndex (putTask b.s.tasks ti { b.s.tasks.getD ti default with state := TaskRunning })
        (b.s.tasks.getD ti default).id).2 = true := by rw [hidx]
    exact ((frame_enter _ _ _ _ _ _ hf hN2).1.2.2.1).trans (hids2.trans hb)

/-- The carried joins keep every task's id. -/
theorem joinCarried_ids (st : Stepping) : (joinCarried st).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let P : Stepping → Prop := fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id)
  unfold Workflow.joinCarried
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  refine forIn_range_inv P rfl fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  generalize stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at» = q
  obtain ⟨step, ok⟩ := q
  dsimp only
  split
  · exact hb
  · show (putTask b.s.tasks ti { b.s.tasks.getD ti default with joinUnqueued := false }).map (·.id) = _
    have hids2 : (putTask b.s.tasks ti { b.s.tasks.getD ti default with joinUnqueued := false }).map (·.id) =
        b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    exact hids2.trans hb

/-- The stepping the settle of the attestations leaves (`settleAttestations`), from the input with its waits for a
verifying ended where no task verifies (`releaseVerifying`): its pass (`settlePass`: the finish, then each task read
once against the tasks the finish left) repeated until a pass changes nothing, so one more pass changes nothing
(`settleFix_fixpoint`), which `fix_rule` reads. -/
def settleFix (s : State) («at» : Core.Time) : Stepping :=
  settleAttestations (releaseVerifying { s, effects := [], «at» := «at» })

/-- The settle of the attestations meets the contract of the event (`Ok`): the input's lines on each task, among them. -/
theorem ok_settleFix (s : State) («at» : Core.Time) : Ok s (NewSettle «at») s.applied (settleFix s «at») := by
  have he : (NewSettle «at»).kind = EventSettle := rfl
  have h0 : Ok s (NewSettle «at») s.applied { s, effects := [], «at» := «at» } :=
    ok_initAt «at» (by rw [he]; decide)
  exact Ok.settleAttestations (Ok.releaseVerifying h0) (settleOK_released he) (Or.inr he)

/-- The state the settle's last pass reads keeps the input's ids, a line of an input task on each task, the plan's
attests and the tree's lingers. -/
theorem settleInput_keeps (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    (settleInput s «at»).s.tasks.map (·.id) = s.tasks.map (·.id) ∧ C5Frames.LinesFrom s (settleInput s «at»).s.tasks ∧
      (settleInput s «at»).s.attests = s.attests ∧ (settleInput s «at»).s.lingers = s.lingers := by
  have he : (NewSettle «at»).kind = EventSettle := rfl
  have h1 := ok_settleFix s «at»
  have h2 := Ok.endOverRuns (starting := none) h1 (Or.inl he)
  have hids2 : (endOverRuns (settleAttestations (releaseVerifying { s, effects := [], «at» := «at» })) none).s.tasks.map
      (·.id) = s.tasks.map (·.id) := by
    rw [endOverRuns_tasks]
    exact (SettleFrame.settled_settle _ (by rw [releaseVerifying_ids]; exact hN)).2.2.1.trans (releaseVerifying_ids _)
  have h3 := Ok.releaseHeldRetro h2 he fun _ => hids2
  have h4 := Ok.joinCarried h3
  refine ⟨?_, h4.lines, h4.settings⟩
  unfold settleInput
  rw [joinCarried_ids, releaseHeldRetro_ids _ (by rw [hids2]; exact hN), hids2]

/-- The rows' contract, of a state whose tasks bear the input's ids and each a line of an input task. -/
theorem contract_of_lines {s x : State} (hc : Rows.Contract s) (hids : x.tasks.map (·.id) = s.tasks.map (·.id))
    (hlines : C5Frames.LinesFrom s x.tasks) : Rows.Contract x := by
  refine ⟨by rw [hids]; exact hc.1, fun u hu => ?_, fun u hu => ?_⟩
  · rcases hlines u hu with ⟨hl, -⟩ | ⟨o, ho, -, hl, -⟩
    · intro step hs; rw [hl] at hs; exact absurd hs List.not_mem_nil
    · intro step hs himp
      exact hc.2.1 o ho step (hl ▸ hs) himp
  · rcases hlines u hu with ⟨hl, -⟩ | ⟨o, ho, -, hl, -⟩
    · rw [hl]; decide
    · rw [← hl]; exact hc.2.2 o ho

/-- The rows' contract of the state the settle's last pass reads, from the input's. -/
theorem settleInput_contract (s : State) («at» : Core.Time) (hc : Rows.Contract s) :
    Rows.Contract (settleInput s «at»).s :=
  contract_of_lines hc (settleInput_keeps s «at» hc.1).1 (settleInput_keeps s «at» hc.1).2.1

/-! ## The tells of a stall at the merge's gate

`tellGateStalled` and `tellGateWorkStalled` are the one tell `GateNotice.tellGateNotice_cases` reads, each handed its
own notice; what they keep is read from that case split. -/

/-- The tell of a stall at the merge's gate (`tellGateStalled`) writes no task and no row: it puts a told record and
emits the architect's notice, or changes nothing where that record stands. -/
theorem tellGateStalled_frame (x : Stepping) (t : Task) :
    (tellGateStalled x t).s.tasks = x.s.tasks ∧ (tellGateStalled x t).s.rows = x.s.rows :=
  GateNotice.tellGateNotice_frame x t (gateStalledNotice x.s t)

/-- The tell of a stall at the merge's gate only adds effects: the architect's notice, or none where its told record
stands. -/
theorem grows_tellGateStalled (st : Stepping) (t : Task) : ProgressEntry.Grows st (tellGateStalled st t) := by
  show ProgressEntry.Grows st (tellGateNotice st t (gateStalledNotice st.s t))
  rcases GateNotice.tellGateNotice_cases st t (gateStalledNotice st.s t) with ⟨-, h⟩ | ⟨-, h⟩ <;> rw [h]
  · exact ProgressEntry.Grows.refl _
  · refine ProgressEntry.Grows.trans ?_ (ProgressEntry.grows_emit _ _)
    exact ProgressEntry.grows_of_eq rfl rfl

/-- The tell of a stall at the merge's gate writes, of the state, its told record and the effect counter alone, or
nothing where that record stands. -/
theorem keeps3_tellGateStalled (x : Stepping) (T : Task) : SettleAttest.Keeps3 x.s (tellGateStalled x T).s :=
  GateNotice.keeps3_tellGateNotice x T (gateStalledNotice x.s T)

/-- The notice of work a blocked join lacks (`tellGateWorkStalled`) writes, of the state, its told record and the
effect counter alone, or nothing where that record stands. -/
theorem keeps3_tellWork (x : Stepping) (T : Task) : SettleAttest.Keeps3 x.s (tellGateWorkStalled x T).s :=
  GateNotice.keeps3_tellGateNotice x T (gateWorkStalledNotice x.s T)

/-- The notice of work a blocked join lacks writes no task. -/
theorem tellWork_tasks (x : Stepping) (T : Task) : (tellGateWorkStalled x T).s.tasks = x.s.tasks :=
  (GateNotice.tellGateNotice_frame x T (gateWorkStalledNotice x.s T)).1

/-! ## The settle of the attestations, read where one more pass changes nothing -/

theorem settleFix_keeps (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    (settleFix s «at»).s.tasks.map (·.id) = s.tasks.map (·.id) ∧ (settleFix s «at»).s.attests = s.attests ∧
      (settleFix s «at»).s.lingers = s.lingers :=
  ⟨(SettleFrame.settled_settle _ (by rw [releaseVerifying_ids]; exact hN)).2.2.1.trans (releaseVerifying_ids _),
    (ok_settleFix s «at»).settings⟩

/-- **One more pass of the settle changes nothing of the settle's stepping**: the settle repeats its pass until a pass
changes nothing (`SettleFixpoint.settle_fixpoint`). -/
theorem settleFix_fixpoint (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    settlePass (settleFix s «at») = settleFix s «at» :=
  SettleFixpoint.settle_fixpoint (releaseVerifying { s, effects := [], «at» := «at» })
    (by rw [releaseVerifying_ids]; exact hN)

theorem int64_succ_ne (x : Int64) : x + 1 ≠ x := by
  intro h
  have h2 := congrArg Int64.toBitVec h
  simp at h2

/-- A move from `B` of a running task `T`, its wait left, leaves it other than `T`, and so does a finish after it:
past its line's last place it is passed or done, else it stands at the next place. -/
theorem movesFrom_ne {s : State} {B : Stepping} {k : Nat} {c : Handoff} {e : Notice} {w : StepRecord} {s' : State}
    {effs : List Effect} {T outT : Task} (hM : SettleAttest.MovesFrom s B k c e w s' effs)
    (hB : B.s.tasks.getD k default = { T with wait := "" }) (hr : T.state = TaskRunning)
    (hD : SettleFrame.DoneOrSame (s'.tasks.getD k default) outT) : outT ≠ T := by
  have hk : k < B.s.tasks.length := by
    refine Classical.byContradiction fun hk => ?_
    rw [show B.s.tasks.getD k default = default by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hk), Option.getD_none]] at hB
    have h2 := congrArg Task.state hB
    simp only at h2
    rw [hr] at h2
    exact absurd h2 (by decide)
  intro heq
  rw [heq] at hD
  by_cases hl : T.«at» + 1 > Int64.ofNat T.line.length
  · have hs := SettleAttest.movesFrom_last_state hM hB hk hl
    rcases hD with h | ⟨-, h⟩
    · rw [← h, hr] at hs
      rcases hs with hs | hs <;> exact absurd hs (by decide)
    · have h2 := congrArg Task.state h
      simp only at h2
      rw [hr] at h2
      exact absurd h2 (by decide)
  · have hat := (SettleAttest.movesFrom_task hM hB hk).2 hl
    rcases hD with h | ⟨-, h⟩
    · rw [← h] at hat
      exact int64_succ_ne _ hat.symm
    · have h2 := congrArg Task.«at» h
      simp only at h2
      exact int64_succ_ne _ (h2.trans hat).symm

/-- A task the settle moved on (`MovedOn`) from a running task is no longer that task. -/
theorem movedOn_ne {st : Stepping} {k : Nat} {outT : Task} {effs : List Effect}
    (h : SettleAttest.MovedOn st k outT effs) (hr : (st.s.tasks.getD k default).state = TaskRunning) :
    outT ≠ st.s.tasks.getD k default := by
  obtain ⟨s', e', -, -, hB, hM, -, hD⟩ := h
  exact movesFrom_ne hM hB hr hD

/-- A task the verifying guard holds, waiting for no verifying, is not the task the hold leaves. -/
theorem verifyingHeld_ne {T : Task} (hh : holdable T = true) (hw : T.wait ≠ WaitVerifying) : verifyingHeld T ≠ T := by
  unfold verifyingHeld
  rw [if_pos hh]
  intro h
  exact hw (congrArg Task.wait h).symm

/-- The hold writes the wait alone, so it keeps the task's state. -/
theorem verifyingHeld_state (T : Task) : (verifyingHeld T).state = T.state := by
  unfold verifyingHeld
  split <;> rfl

/-- A task the hold leaves as it was is not holdable, or already waits for the verifying. -/
theorem verifyingHeld_fixed {T : Task} (h : verifyingHeld T = T) :
    holdable T = false ∨ T.wait = WaitVerifying := by
  unfold verifyingHeld at h
  by_cases hh : holdable T = true
  · rw [if_pos hh] at h
    exact Or.inr (congrArg Task.wait h).symm
  · exact Or.inl (by simpa using hh)

/-- A holdable task passed, or runs and waits for its attestation. -/
theorem holdable_state {x : Task} (h : holdable x = true) :
    x.state = TaskPassed ∨ x.state = TaskRunning ∧ x.wait = WaitAttestation := by
  unfold holdable at h
  simpa only [Bool.or_eq_true, Bool.and_eq_true, beq_iff_eq] using h

/-- An attesting task is one the verifying guard holds. -/
theorem holdable_of_attesting {t : Task} (h : Attesting t) : holdable t = true := by
  unfold holdable
  rcases h with h | ⟨h1, h2⟩
  · simp [h]
  · simp [h1, h2]

/-- A task the hold leaves attesting waits for the verifying. -/
theorem verifyingHeld_wait {X : Task} (ha : Attesting (verifyingHeld X)) : (verifyingHeld X).wait = WaitVerifying := by
  unfold verifyingHeld at ha ⊢
  split
  · rfl
  · rename_i hh
    rw [if_neg hh] at ha
    exact absurd (holdable_of_attesting ha) hh

/-- `firstAttesting`'s loop. -/
def firstAttestingStep (step : LineStep) (r : Option Int64 × Int64) : Id (ForInStep (Option Int64 × Int64)) :=
  if step.attests = true then pure (ForInStep.done (some r.snd, r.snd)) else pure (ForInStep.yield (none, r.snd + 1))

theorem firstAttesting_loop (t : Task) : ∀ (l : List LineStep) (k : Nat), k + l.length ≤ t.line.length →
    (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstAttestingStep).fst = none ∨
    ∃ j, j < t.line.length ∧
      (forIn (m := Id) l ((none : Option Int64), Int64.ofNat (k + 1)) firstAttestingStep).fst =
        some (Int64.ofNat (j + 1)) := by
  intro l
  induction l with
  | nil => intro _ _; exact Or.inl rfl
  | cons x xs ih =>
    intro k hk
    simp only [List.length_cons] at hk
    rw [List.forIn_cons]
    by_cases hx : x.attests = true
    · simp only [firstAttestingStep, hx, ↓reduceIte]
      exact Or.inr ⟨k, by omega, rfl⟩
    · simp only [firstAttestingStep, hx, Bool.false_eq_true, ↓reduceIte]
      have e : Int64.ofNat (k + 1) + 1 = Int64.ofNat (k + 1 + 1) := by
        rw [Int64.ofNat_add (k + 1) 1]; rfl
      show (forIn xs ((none : Option Int64), Int64.ofNat (k + 1) + 1) firstAttestingStep).fst = none ∨ _
      rw [e]
      exact ih (k + 1) (by omega)

/-- The first attesting place of a task with a line is a place of its line. -/
theorem firstAttesting_ok (t : Task) (h0 : 0 < t.line.length) (hN : t.line.length < 2 ^ 62) :
    (stepAt t (firstAttesting t)).2 = true := by
  have hp : ∃ j, j < t.line.length ∧ firstAttesting t = Int64.ofNat (j + 1) := by
    unfold firstAttesting
    simp only [Id.run]
    have hb : (fun step (r : Option Int64 × Int64) =>
        if step.attests = true then (pure (ForInStep.done (some r.snd, r.snd)) : Id _)
        else pure (ForInStep.yield (none, r.snd + 1))) = firstAttestingStep := rfl
    rw [hb]
    have hk := firstAttesting_loop t t.line 0 (by omega)
    have e1 : Int64.ofNat (0 + 1) = 1 := rfl
    rw [e1] at hk
    generalize forIn (m := Id) t.line ((none : Option Int64), (1 : Int64)) firstAttestingStep = st at hk ⊢
    rcases st with ⟨o, p⟩
    rcases hk with h | ⟨j, hj, h⟩
    · simp only at h; subst h; exact ⟨0, h0, rfl⟩
    · simp only at h; subst h; exact ⟨j, hj, rfl⟩
  obtain ⟨j, hj, he⟩ := hp
  rw [he, Rows.stepAt_place t hj hN]

/-- The first attesting place of a task waiting at a step whose work stands (`SettleAttest.WaitsSettled`), its line
shorter than `2 ^ 62` steps, is a place of its line: it stands at a step, so its line is not empty. -/
theorem firstAttesting_ok_of_waits {s : State} {t : Task} (hw : SettleAttest.WaitsSettled s t)
    (hN : t.line.length < 2 ^ 62) : (stepAt t (firstAttesting t)).2 = true := by
  refine firstAttesting_ok t (Nat.pos_of_ne_zero fun h0 => ?_) hN
  have hs := hw.2.2.2.1
  rw [stepAt_nil (List.eq_nil_of_length_eq_zero h0)] at hs
  exact absurd hs (by decide)

/-- **The finish of `Z` makes no task done**, where one more pass of the settle changes nothing of `Z` (`hfix`,
`settleFix_fixpoint`): the rule would leave a task the finish makes done done (`SettleAttest.settle_rule`), and the
pass left it as `Z` had it. -/
theorem fix_finished (Z : Stepping) (hN : (Z.s.tasks.map (·.id)).Nodup) (ha : Z.s.attests = true)
    (hl : Z.s.lingers = false) (hfix : settlePass Z = Z) :
    SettleAttest.finishedTasks Z.s = Z.s.tasks := by
  obtain ⟨m, -, hR⟩ := SettleAttest.settle_rule Z hN ha hl
  have hout : ∀ k, (settlePass Z).s.tasks.getD k default = Z.s.tasks.getD k default := fun k => by
    rw [hfix]
  have hDE := Workflow.finishAttested_tasks Z
  rw [SettleAttest.finishAttested_tasks] at hDE
  obtain ⟨hlen, -, hat⟩ := hDE
  apply List.ext_getElem hlen
  intro i h1 h2
  have e1 : (SettleAttest.finishedTasks Z.s).getD i default = (SettleAttest.finishedTasks Z.s)[i] := by
    simp [List.getD_eq_getElem?_getD, h1]
  have e2 : Z.s.tasks.getD i default = Z.s.tasks[i] := by simp [List.getD_eq_getElem?_getD, h2]
  rw [← e1, ← e2]
  rcases hat i with h | ⟨-, h⟩
  · exact h
  · have h5 := (hR i h2).2.2.2.2.1
    rw [hout] at h5
    exact (h5 (by rw [h])).symm

/-- **What the settle leaves of each task of its result** `Z`, where one more pass changes nothing (`hfix`,
`settleFix_fixpoint`): a passed task whose attestation is complete would be made done; a task the rule rejoins at a
valid first attesting step must see a verifying task at its turn and already stand as `verifyingHeld` leaves it; and a
task the rule moves on would move unless its merge's gate is read and shut (`SettleAttest.settle_rule`). Only the task
that merges can read a gate (`GateRead`, `hM`), so before it the pass moves no task. In place of a rejoin the pass may
queue the ancestry read of a task whose read does not stand and can be asked (`SettleAttest.QueuesRead`), or tell the
architect the stall of a task whose join is blocked (`SettleAttest.TellsUnreadStalled`,
`SettleAttest.TellsWorkStalled`), and it holds such a task instead where a task of the stepping at its turn verifies: at
the fixpoint no such task sees a verifying task at its turn (`noHold`: its first attesting place is a step, since it
waits at a step and its line is shorter than `2 ^ 62` steps, `hB`, the rows' contract's bound; so the hold would have
written its wait, and it waits for its attestation). The read writes of the state the effect counter alone
(`SettleAttest.queue_state`), each notice its told record and the effect counter (`keeps3_tellGateStalled`,
`keeps3_tellWork`), and a hold of a rejoin is already recorded. So the stepping the pass reaches the task that merges
with holds the tasks of the finish of `Z`, which makes no task done (`fix_finished`), and is `Z`'s state but for its
tasks, told messages and effect ids (`SettleAttest.Keeps3`), all the gate reads: the gate is read on `Z` itself. -/
theorem fix_rule (Z : Stepping) (hN : (Z.s.tasks.map (·.id)).Nodup) (ha : Z.s.attests = true)
    (hl : Z.s.lingers = false) (hfix : settlePass Z = Z)
    (hM : ∀ t ∈ Z.s.tasks, ∀ u ∈ Z.s.tasks, merges t = true → merges u = true → t.id = u.id)
    (hB : ∀ u ∈ Z.s.tasks, u.line.length < 2 ^ 62)
    (j : Nat) (hj : j < Z.s.tasks.length) :
    ((Z.s.tasks.getD j default).state = TaskPassed →
        ¬ SettleAttest.AttestationComplete Z.s (Z.s.tasks.getD j default)) ∧
      (SettleAttest.Rejoins Z.s (Z.s.tasks.getD j default) →
        (stepAt (Z.s.tasks.getD j default) (firstAttesting (Z.s.tasks.getD j default))).2 = false ∨
          aTaskVerifies (SettleAttest.settleAt Z j).s.tasks = true ∧
            verifyingHeld (Z.s.tasks.getD j default) = Z.s.tasks.getD j default) ∧
      (SettleAttest.MovesOn Z.s (Z.s.tasks.getD j default) →
        SettleAttest.GateRead (Z.s.tasks.getD j default) ∧
          ¬ SettleAttest.GateOpen Z.s (Z.s.tasks.getD j default)) := by
  obtain ⟨m, -, hR⟩ := SettleAttest.settle_rule Z hN ha hl
  have hout : ∀ k, (settlePass Z).s.tasks.getD k default = Z.s.tasks.getD k default := fun k => by
    rw [hfix]
  -- no task the rule rejoins at its first attesting place; while a task verifies, its hold is already recorded
  have noRej : ∀ k, k < Z.s.tasks.length →
      SettleAttest.Rejoins Z.s (Z.s.tasks.getD k default) →
      (stepAt (Z.s.tasks.getD k default) (firstAttesting (Z.s.tasks.getD k default))).2 = false ∨
        aTaskVerifies (SettleAttest.settleAt Z k).s.tasks = true ∧
          verifyingHeld (Z.s.tasks.getD k default) = Z.s.tasks.getD k default := by
    intro k hk hr
    cases hok : (stepAt (Z.s.tasks.getD k default) (firstAttesting (Z.s.tasks.getD k default))).2
    · exact Or.inl rfl
    · right
      obtain ⟨hno, hyes⟩ := (hR k hk).2.1 hr hok
      cases hv : aTaskVerifies (SettleAttest.settleAt Z k).s.tasks
      · have h := congrArg Task.pass (hno hv).1
        rw [hout] at h
        simp [SettleAttest.Rejoined] at h
      · refine ⟨rfl, ?_⟩
        rcases hyes hv with h | ⟨hp, h⟩
        · rw [hout] at h; exact h.symm
        · exfalso
          have h2 := congrArg Task.state h
          rw [hout] at h2
          simp only at h2
          rw [verifyingHeld_state] at hp
          rw [hp] at h2
          exact absurd h2 (by decide)
  -- no task whose read the pass would queue, or whose stall it would tell, sees a verifying task at its turn: the pass
  -- would hold it instead, and a task waiting for its attestation stands where no hold left it
  have noHold : ∀ k, k < Z.s.tasks.length →
      (SettleAttest.QueuesRead Z.s (Z.s.tasks.getD k default) ∨
        SettleAttest.TellsUnreadStalled Z.s (Z.s.tasks.getD k default) ∨
        SettleAttest.TellsWorkStalled Z.s (Z.s.tasks.getD k default)) →
      aTaskVerifies (SettleAttest.settleAt Z k).s.tasks = false := by
    intro k hk hq
    have hws : SettleAttest.WaitsSettled Z.s (Z.s.tasks.getD k default) := by
      rcases hq with h | h | h
      · exact h.2.1
      · exact h.2.1
      · exact h.2.1
    -- its first attesting place is a step: it waits at a step, and its line is bounded (`hB`)
    have hok : (stepAt (Z.s.tasks.getD k default) (firstAttesting (Z.s.tasks.getD k default))).2 = true :=
      firstAttesting_ok_of_waits hws (hB _ (Rows.getD_mem hk))
    have hne : verifyingHeld (Z.s.tasks.getD k default) ≠ Z.s.tasks.getD k default :=
      verifyingHeld_ne (holdable_of_attesting (Or.inr ⟨hws.1, hws.2.1⟩)) (by rw [hws.2.1]; decide)
    have key : ((settlePass Z).s.tasks.getD k default = verifyingHeld (Z.s.tasks.getD k default) ∨
        (verifyingHeld (Z.s.tasks.getD k default)).state = TaskPassed ∧
          (settlePass Z).s.tasks.getD k default =
            { verifyingHeld (Z.s.tasks.getD k default) with state := TaskDone, wait := "" }) → False := by
      rintro (h | ⟨hp, -⟩)
      · rw [hout] at h
        exact hne h.symm
      · rw [verifyingHeld_state, hws.1] at hp
        exact absurd hp (by decide)
    cases hv : aTaskVerifies (SettleAttest.settleAt Z k).s.tasks
    · rfl
    · exfalso
      rcases hq with h | h | h
      · exact key ((((hR k hk).2.2.2.2.2.2.2.1 h).2 hv).1 hok)
      · exact key ((((hR k hk).2.2.2.2.2.2.2.2.2 h).2 hv).1 hok)
      · exact key ((((hR k hk).2.2.2.2.2.2.2.2.1 h).2 hv).1 hok)
  -- no task the rule moves on where its gate is not read, or opens where the pass reaches it
  have noMove : ∀ k, k < Z.s.tasks.length → SettleAttest.MovesOn Z.s (Z.s.tasks.getD k default) →
      SettleAttest.GateRead (Z.s.tasks.getD k default) ∧
        ¬ SettleAttest.GateOpensAt (SettleAttest.settleAt Z k) k := by
    intro k hk hmv
    have hrun : (Z.s.tasks.getD k default).state = TaskRunning := hmv.1.1
    by_cases hg : SettleAttest.GateRead (Z.s.tasks.getD k default)
    · exact ⟨hg, fun ho => movedOn_ne ((hR k hk).2.2.1 hmv (Or.inr ho)).2 hrun (hout k)⟩
    · exact absurd (hout k) (movedOn_ne ((hR k hk).2.2.1 hmv (Or.inl hg)).2 hrun)
  refine ⟨fun hp hc => ?_, noRej j hj, fun hmv => ?_⟩
  · have h := congrArg Task.state ((hR j hj).1 hp hc)
    rw [hout] at h
    simp only at h
    rw [hp] at h
    exact absurd h (by decide)
  · obtain ⟨hg, hno⟩ := noMove j hj hmv
    refine ⟨hg, fun ho => hno ?_⟩
    -- the finish of `Z` makes no task done
    have hfin : SettleAttest.finishedTasks Z.s = Z.s.tasks := fix_finished Z hN ha hl hfix
    -- before `j` the pass moves no task: only `j`'s task merges, so only its gate is read; a hold of a rejoin it records
    -- is already recorded, a read it queues writes the effect counter alone, and a notice its told record and the
    -- effect counter
    have hL := SettleAttest.settle_loop Z hN ha hl
    have hlenF : (finishAttested Z).s.tasks.length = Z.s.tasks.length := by
      rw [SettleAttest.finishAttested_tasks, hfin]
    have hK0 : SettleAttest.Keeps3 Z.s (finishAttested Z).s :=
      SettleAttest.finishRounds_inv (fun y => SettleAttest.Keeps3 Z.s y.s)
        (fun y hy => hy.trans (SettleAttest.keeps3_finishPass y)) _ _ (SettleAttest.Keeps3.refl _)
    have hstay : ∀ k, k ≤ j → (SettleAttest.settleAt Z k).s.tasks = (finishAttested Z).s.tasks ∧
        SettleAttest.Keeps3 Z.s (SettleAttest.settleAt Z k).s := by
      intro k
      induction k with
      | zero =>
        intro _
        have h0 : SettleAttest.settleAt Z 0 = finishAttested Z := by simp [SettleAttest.settleAt]
        rw [h0]
        exact ⟨rfl, hK0⟩
      | succ k ih =>
        intro hk
        have hkl : k < (finishAttested Z).s.tasks.length := by rw [hlenF]; omega
        obtain ⟨ih1, ih2⟩ := ih (by omega)
        obtain ⟨hs1, -, hs3⟩ := hL.2.2.2.2.2.1 k hkl
        have hXk : (SettleAttest.settleAt Z k).s.tasks.getD k default = Z.s.tasks.getD k default := by
          rw [ih1, SettleAttest.finishAttested_tasks, hfin]
        by_cases hr : SettleAttest.Rejoins Z.s (Z.s.tasks.getD k default)
        · -- no rejoin at the fixpoint; while a task verifies, the hold the rejoin records is already recorded
          have he : SettleAttest.settleAt Z (k + 1) = SettleAttest.settleAt Z k := by
            rcases noRej k (by omega) hr with hno | ⟨hv, hvh⟩
            · exact (hs1 hr).2 hno
            · cases hok : (stepAt (Z.s.tasks.getD k default) (firstAttesting (Z.s.tasks.getD k default))).2
              · exact (hs1 hr).2 hok
              · rw [(hs1 hr).1 hok, SettleAttest.rejoinedFrom_verifying _ k hv]
                refine waitVerifying_of_not_holdable _ k ?_
                rw [hXk]
                exact verifyingHeld_fixed hvh
          rw [he]
          exact ⟨ih1, ih2⟩
        · by_cases hm : SettleAttest.MovesOn Z.s (Z.s.tasks.getD k default)
          · exfalso
            have hid := hM _ (Rows.getD_mem (by omega)) _ (Rows.getD_mem hj) (noMove k (by omega) hm).1.1 hg.1
            have h1 := Rows.taskIndex_nodup hN (show k < Z.s.tasks.length by omega)
            have h2 := Rows.taskIndex_nodup hN hj
            rw [hid] at h1
            omega
          · by_cases hq : SettleAttest.QueuesRead Z.s (Z.s.tasks.getD k default)
            · -- the read queued in place of a rejoin, no task verifying at its turn: no task moves, the effect
              -- counter alone written
              have hv := noHold k (by omega) (Or.inl hq)
              rw [(hs3 hr hm).1 hq]
              unfold SettleAttest.GateStepResult
              rw [if_neg (show ¬ (aTaskVerifies (SettleAttest.settleAt Z k).s.tasks = true) by rw [hv]; decide)]
              refine ⟨?_, ih2.trans (SettleAttest.keeps3_queue _ _ _)⟩
              rcases SettleAttest.queue_state (SettleAttest.settleAt Z k)
                  (SettleAttest.roundsWritten (Z.s.tasks.length + 1) Z).s (Z.s.tasks.getD k default) with h | h
              · rw [h]; exact ih1
              · rw [h]; exact ih1
            · by_cases hu : SettleAttest.TellsUnreadStalled Z.s (Z.s.tasks.getD k default)
              · -- the stall of a blocked join with no read to queue told in place of a rejoin, no task verifying at
                -- its turn: no task moves, a told record and the effect counter alone written
                have hv := noHold k (by omega) (Or.inr (Or.inl hu))
                rw [(hs3 hr hm).2.1 hu]
                unfold SettleAttest.GateStepResult
                rw [if_neg (show ¬ (aTaskVerifies (SettleAttest.settleAt Z k).s.tasks = true) by rw [hv]; decide)]
                exact ⟨(tellGateStalled_frame _ _).1.trans ih1, ih2.trans (keeps3_tellGateStalled _ _)⟩
              · by_cases hw : SettleAttest.TellsWorkStalled Z.s (Z.s.tasks.getD k default)
                · -- the work a blocked join lacks told in place of a rejoin, no task verifying at its turn: no task
                  -- moves, a told record and the effect counter alone written
                  have hv := noHold k (by omega) (Or.inr (Or.inr hw))
                  rw [(hs3 hr hm).2.2.1 hw]
                  unfold SettleAttest.GateStepResult
                  rw [if_neg (show ¬ (aTaskVerifies (SettleAttest.settleAt Z k).s.tasks = true) by
                    rw [hv]; decide)]
                  exact ⟨(tellWork_tasks _ _).trans ih1, ih2.trans (keeps3_tellWork _ _)⟩
                · have he : SettleAttest.settleAt Z (k + 1) = SettleAttest.settleAt Z k := (hs3 hr hm).2.2.2 hq hu hw
                  rw [he]
                  exact ⟨ih1, ih2⟩
    obtain ⟨hjt, hjK⟩ := hstay j (Nat.le_refl j)
    rw [SettleAttest.gateOpensAt_iff hjK j, hjt, SettleAttest.finishAttested_tasks, hfin,
      show SettleAttest.roundsOf Z.s (Z.s.tasks.length + 1) Z.s.tasks = SettleAttest.finishedTasks Z.s from rfl, hfin]
    exact ho

/-- `returnLacking` only adds effects: a hold for a verifying writes a task alone (`waitVerifying`), and a return, a
rejoin, a tell of a stall and a due forward read after that tell or alone only add effects. -/
theorem returnLacking_grows (st : Stepping) : ProgressEntry.Grows st (returnLacking st) := by
  rw [returnLacking_eq]
  split
  · exact ProgressEntry.Grows.refl _
  · refine ProgressSettle.forIn_holds (fun b : Stepping => ProgressEntry.Grows st b) (ProgressEntry.Grows.refl _)
      fun t _ b hb => hb.trans ?_
    show ProgressEntry.Grows b (lackingStep st.s t b)
    unfold lackingStep
    split
    · split
      · rcases waitVerifying_cases b (taskIndex b.s.tasks t.id).1 with h | ⟨-, h⟩ <;> rw [h]
        · exact ProgressEntry.Grows.refl _
        · exact ProgressEntry.grows_putTask _ _ _
      · rw [← returnInput_moved]
        exact ProgressEntry.grows_returnInput _ _ _ _ _
    · split
      · split
        · split
          · exact readForward_of (P := ProgressEntry.Grows b) (grows_tellGateStalled b t)
              (fun f _ => (grows_tellGateStalled b t).trans (ProgressEntry.grows_emit _ f)) _ _
          · exact grows_tellGateStalled _ _
        · exact ProgressEntry.grows_rejoinAttester _ _ _
      · split
        · exact readForward_of (P := ProgressEntry.Grows b) (ProgressEntry.Grows.refl _)
            (fun f _ => ProgressEntry.grows_emit b f) _ _
        · exact ProgressEntry.Grows.refl _

theorem step_settle_effects (s : State) («at» : Core.Time) :
    (step s (NewSettle «at»)).2 = (returnLacking (settleInput s «at»)).effects := by
  simp [step, NewSettle, settle, settleInput, EventSettle, EventReport, EventDelivered, EventPullRequest,
    EventAgentAvailable, EventAwaitAgent]

/-- **The release moves nothing in the close's settle**: from an input that keeps the invariant, the settle of the
attestations (`ProgressReport.settleAttestations_keeps`) and the run end keep it, unless the counter wrapped; the
settle mints ids above 0 (`CloseOK`), so it did not, and no task is held for its children. -/
theorem release_none (s : State) («at» : Core.Time) (hs : Inv s) (hid : IdsPositive (step s (NewSettle «at»)).2) :
    releaseHeldRetro (endOverRuns (settleFix s «at») none) = endOverRuns (settleFix s «at») none := by
  have h0 : ProgressEntry.Keeps [] { s, effects := [], «at» := «at» } := ProgressEntry.Keeps.start hs
  have h1 : ProgressEntry.Keeps [] (settleFix s «at») :=
    ProgressReport.settleAttestations_keeps _ (ProgressEntry.releaseVerifying_keeps h0)
  have h2 : ProgressEntry.Keeps [] (endOverRuns (settleFix s «at») none) :=
    ProgressSettle.endOverRuns_keeps h1 (fun x hx => hx) (fun p hp => by cases hp)
  rcases h2 with hb | hi
  · exfalso
    have g1 := ProgressSettle.grows_releaseHeldRetro_of ProgressEntry.grows_enter
      (endOverRuns (settleFix s «at») none)
    have g2 := ProgressSettle.joinCarried_grows (releaseHeldRetro (endOverRuns (settleFix s «at») none))
    have g3 := returnLacking_grows (settleInput s «at»)
    obtain ⟨f, hf, hle⟩ := ((hb.grows g1).grows g2).grows g3
    rw [step_settle_effects] at hid
    have := hid f hf
    rw [Int64.lt_iff_toInt_lt] at this
    rw [Int64.le_iff_toInt_le] at hle
    simp at this hle
    omega
  · exact ProgressSettle.releaseHeldRetro_inv hi

/-- **The state the settle's last pass reads, from the settle's stepping** (`settleFix`): the run end and the release
keep every task (`release_none`), and the join of the carried joins writes only a task's `joinUnqueued` (`joinedTask`);
the rows, the evidence, the plan's attests, the tree's lingers, whether the issue is out of the workflow, the generation
and the runs are the stepping's. -/
theorem settleInput_fix (s : State) («at» : Core.Time) (hs : Inv s) (hid : IdsPositive (step s (NewSettle «at»)).2) :
    (settleInput s «at»).s.tasks = (settleFix s «at»).s.tasks.map SettleKeeps.joinedTask ∧
      (settleInput s «at»).s.rows = (settleFix s «at»).s.rows ∧
      (settleInput s «at»).s.evidence = (settleFix s «at»).s.evidence ∧
      (settleInput s «at»).s.attests = (settleFix s «at»).s.attests ∧
      (settleInput s «at»).s.lingers = (settleFix s «at»).s.lingers ∧
      (settleInput s «at»).s.outOfWorkflow = (settleFix s «at»).s.outOfWorkflow ∧
      (settleInput s «at»).s.generation = (settleFix s «at»).s.generation ∧
      (settleInput s «at»).s.runs = (settleFix s «at»).s.runs := by
  have hl : (settleFix s «at»).s.lingers = false := (settleFix_keeps s «at» hs.1.1.1).2.2.trans hs.2.1.1
  have hE := ProgressSettle.endOverRuns_eq (settleFix s «at») none
  obtain ⟨-, hJ⟩ := SettleKeeps.joinedAgain_joinCarried (endOverRuns (settleFix s «at») none)
  have he : settleInput s «at» = joinCarried (endOverRuns (settleFix s «at») none) := by
    unfold settleInput
    rw [show settleAttestations (releaseVerifying { s, effects := [], «at» := «at» }) = settleFix s «at» from rfl,
      release_none s «at» hs hid]
  rw [he, hJ (by rw [hE]; exact hl), hE]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- A task the carried joins wrote is the settle's stepping's of the same view, running and waiting for its join. -/
theorem joinedTask_cases (t : Task) :
    SettleKeeps.joinedTask t = t ∨
      (SettleKeeps.joinedTask t = { t with joinUnqueued := false } ∧ t.state = TaskRunning ∧ t.wait = WaitJoin) := by
  unfold SettleKeeps.joinedTask
  split
  · rename_i h
    exact Or.inr ⟨rfl, h.1, h.2.1⟩
  · exact Or.inl rfl

/-- info: 'Workflow.Progress.Close.settleInput_contract' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleInput_contract
/-- info: 'Workflow.Progress.Close.closeFact_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeFact_eq
/-- info: 'Workflow.Progress.Close.settleFix_fixpoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleFix_fixpoint

end Close
end Progress
end Workflow
