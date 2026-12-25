import Cores.Workflow.ProgressCloseFix
import Cores.Workflow.LackingTold

/-!
# The close of a fact: its settle's last pass, task by task

The settle's last pass (`returnLacking`) reads the state `settleInput` names. `ProgressCloseFix.lean` reads the close
as that pass between the settle's other passes and the engine's acts (`closeFact_eq`), the rows' contract that state
keeps (`settleInput_contract`), the tells of a stall at the merge's gate, and the settle's fixpoint (`fix_rule`). This
file reads:

* `returnLacking_tasks`: what `returnLacking` leaves of each task where no task verifies: one it returns
  (`returnsLacking`) stands at its last implementation step, running, waiting for nothing or its agent, its count of
  returns raised, every other field kept (`Rows.returnInput_exact`); one it rejoins (`rejoinsUnread`) stands rejoined
  where its first attesting place is a step (`RejoinedBy`), unless it stalls at its merge's gate
  (`LackingRules.stallsAtGate`), where the pass tells the stall (`tellGateStalled`), asks any due forward read, and
  leaves it; every other task is as it was. It is `LackingRules.returnLacking_spec` with the exact form of the return.
  While a task verifies the pass returns, rejoins and tells nothing, and holds each task it would return or rejoin for
  that verifying (`returnLacking_tasks_verifying`).
-/

namespace Workflow
namespace Progress
namespace Close

<<<<<<< HEAD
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
    have hids2 : (putTask b.s.tasks ti
        { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }).map (·.id) =
        b.s.tasks.map (·.id) := C5Frames.map_id_set rfl
    have hlt' : ti < (putTask b.s.tasks ti
        { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }).length := by
      unfold putTask
      rw [List.length_set]
      exact hlt
    have hget : (putTask b.s.tasks ti
        { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }).getD ti default =
        { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false } :=
      C5Frames.getD_set_self hlt
    have hN2 : ((putTask b.s.tasks ti
        { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false }).map (·.id)).Nodup := by
      rw [hids2, hb]; exact hN
    have hidx : taskIndex (putTask b.s.tasks ti
        { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false })
        (b.s.tasks.getD ti default).id = (ti, true) := by
      have h1 := C5Frames.taskIndex_nodup hN2 hlt'
      rw [hget] at h1
      exact h1
    have hf : (taskIndex (putTask b.s.tasks ti
        { b.s.tasks.getD ti default with state := TaskRunning, retroHeldMovedBack := false })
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

||||||| parent of 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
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

=======
>>>>>>> 1bf5146b19f66 (proof(daemon): compose gate progress with sg5)
/-! ## The settle's last pass, task by task -/

/-- `Rows.Contract` reads each task's id and line alone. -/
theorem contract_congr {a b : State} (hc : Rows.Contract a) (hl : b.tasks.length = a.tasks.length)
    (h : ∀ j < a.tasks.length, (b.tasks.getD j default).id = (a.tasks.getD j default).id ∧
      (b.tasks.getD j default).line = (a.tasks.getD j default).line) :
    Rows.Contract b ∧ b.tasks.map (·.id) = a.tasks.map (·.id) := by
  obtain ⟨hnd, hsteps, hN⟩ := hc
  have hids : b.tasks.map (·.id) = a.tasks.map (·.id) :=
    Rows.ids_of_getD hl fun j hj => (h j hj).1
  refine ⟨⟨by rw [hids]; exact hnd, fun u hu => ?_, fun u hu => ?_⟩, hids⟩
  · obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
    have hj' : j < a.tasks.length := by omega
    have hline := (h j hj').2
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hj',
      Option.getD_some] at hline
    intro step hs himp
    exact hsteps a.tasks[j] (List.getElem_mem hj') step (hline ▸ hs) himp
  · obtain ⟨j, hj, rfl⟩ := List.getElem_of_mem hu
    have hj' : j < a.tasks.length := by omega
    have hline := (h j hj').2
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hj, List.getElem?_eq_getElem hj',
      Option.getD_some] at hline
    rw [hline]
    exact hN a.tasks[j] (List.getElem_mem hj')

theorem implements_of_returnsLacking {s : State} {t : Task} (h : returnsLacking s t = true) : implements t = true := by
  cases hi : implements t
  · have hl : readLacksInput s t = false := by
      unfold readLacksInput
      simp [hi]
    unfold returnsLacking at h
    simp [hl, hi] at h
  · rfl

theorem not_implements_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    implements t = false := by
  cases hi : implements t
  · rfl
  · unfold rejoinsUnread at h
    simp [hi] at h

/-- `Y` is `X` rejoined by the settle's last pass: where its first attesting place is on its line, back there, running,
waiting for the join of its next attempt (`Rejoined`); else as it was. -/
def RejoinedBy (X Y : Task) : Prop :=
  ((stepAt X (firstAttesting X)).2 = true → Y = SettleAttest.Rejoined X) ∧
    ((stepAt X (firstAttesting X)).2 = false → Y = X)

/-- `Y` is `X` returned by the settle's last pass: at its last implementation step, running, waiting for nothing or for
its agent, its count of returns raised; every other field kept. -/
def ReturnedBy (X Y : Task) : Prop :=
  ∃ w, (w = "" ∨ w = WaitAgent) ∧
    Y = { X with «at» := lastImplementation X, state := TaskRunning, wait := w, pass := X.pass + 1 }

/-- What a rejoin writes of the tasks where no task verifies (`aTaskVerifies`): the task at `n` rejoined where it
implements nothing and its first attesting place is a step; else nothing. While a task verifies, the rejoin is the wait
for that verifying (`SettleAttest.rejoin_verifying`). It is `LackingRules.rejoin_tasks` of a rejoin that carries no
join. -/
theorem rejoinAttester_tasks (x : Stepping) (n : Nat) (hv : aTaskVerifies x.s.tasks = false) :
    (rejoinAttester x n).s.tasks =
      if implements (x.s.tasks.getD n default) = false ∧
          (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
      then x.s.tasks.set n (SettleAttest.Rejoined (x.s.tasks.getD n default)) else x.s.tasks :=
  LackingRules.rejoin_tasks x n hv

/-- The rejoin of the task at `n`, which implements nothing, where no task verifies: only index `n` written
(`RejoinedBy`). -/
theorem rejoinAttester_spec (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) (hv : aTaskVerifies x.s.tasks = false) :
    (rejoinAttester x n).s.tasks.length = x.s.tasks.length ∧
    (∀ j, j ≠ n → (rejoinAttester x n).s.tasks.getD j default = x.s.tasks.getD j default) ∧
    RejoinedBy (x.s.tasks.getD n default) ((rejoinAttester x n).s.tasks.getD n default) := by
  have ht := rejoinAttester_tasks x n hv
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true ⟨hi, hok⟩)] at ht
    rw [ht]
    refine ⟨by simp, fun j hj => ?_, fun _ => ?_, fun h => absurd hok (by rw [h]; decide)⟩
    · simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
    · simp [List.getD_eq_getElem?_getD, hn]
  · rw [ite_eq_right_of_eq_false _ _ (eq_false (fun h => hok h.2))] at ht
    rw [ht]
    exact ⟨rfl, fun _ _ => rfl, fun h => absurd h hok, fun _ => rfl⟩

/-- `markAgentWait` writes the held starts alone. -/
theorem rows_markAgentWait (q : Stepping) (n : Nat) (id : String) (why : FailedInput) :
    (markAgentWait q n id why).s.rows = q.s.rows := by
  obtain ⟨ws, h⟩ := markAgentWait_eq q n id why
  rw [h]

/-- `returnInput`'s tail writes the rows of the input it enters alone. -/
theorem rowsOf_inputTail (st : Stepping) (id : String) (input : Task) (why : FailedInput) (carried : Handoff)
    (hidB : (st.s.tasks.getD (taskIndex st.s.tasks id).1 default).id = input.id)
    (hf : (taskIndex st.s.tasks id).2 = true) {x : String} (hx : input.id ≠ x) :
    SettleAttest.RowsOf x st (Rows.inputTail st id input why carried) := by
  have hlt := SettleFrame.taskIndex_bound hf
  have hii : input.id = id := hidB.symm.trans (SettleFrame.taskIndex_found hf)
  obtain ⟨-, -, -, hE⟩ := enters (B := st) (i := (taskIndex st.s.tasks id).1) (T' := input) hidB
    (by rw [hii]) hlt true carried "" default
  intro p r
  rw [ProgressEntry.inputTail_loop, rows_markAgentWait]
  show rowOf (enter { st with s.tasks := st.s.tasks.set (taskIndex st.s.tasks id).1 input } input true carried ""
    default).s.rows x p r = _
  rcases SettleAttest.entry_rows hE with h | ⟨row, hrow, h⟩
  · rw [h]
  · rw [h, SettleAttest.rowOf_putRow_ne (by rw [hrow]; exact hx)]

/-- A return of the input `id` writes the rows of that input alone: its leave of its place (`leftFrom`, LEGION
2026-12-19 04:37:14Z) writes no row. -/
theorem rowsOf_returnInput (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (hf : (taskIndex st.s.tasks id).2 = true) {x : String} (hx : id ≠ x) :
    SettleAttest.RowsOf x st (returnInput st id place why carried) := by
  rw [Rows.returnInput_eq]
  dsimp only
  generalize hX : st.s.tasks.getD (taskIndex st.s.tasks id).1 default = X
  have hLt : (leftFrom st X place).s.tasks = st.s.tasks := by
    rw [leftFrom_leavesFor]; exact LeavesFor_tasks _ _ _
  have hLr : (leftFrom st X place).s.rows = st.s.rows := by
    rw [leftFrom_leavesFor]; unfold LeavesFor; split <;> rfl
  have hT := rowsOf_inputTail (leftFrom st X place) id
    { X with «at» := place, state := TaskRunning, wait := "", pass := X.pass + 1 } why carried
    (by rw [hLt, hX]) (by rw [hLt]; exact hf) (x := x) (by
      show X.id ≠ x
      rw [← hX, SettleFrame.taskIndex_found hf]
      exact hx)
  intro p r
  rw [hT p r, hLr]

-- the guard of `lackingStep`'s hold, tell and rejoin is read with one lemma set whatever its order (`Bool.and_true`,
-- `Bool.true_and`, …), so some of those lemmas go unused
set_option linter.unusedSimpArgs false in
/-- **The settle's last pass**, task by task: where no task verifies, each task it returns stands returned
(`ReturnedBy`); each it rejoins stands rejoined (`RejoinedBy`), unless it has an unchanged, non-moved gate snapshot,
where the pass tells its stall, asks any due forward read, and leaves it as it was. Other tasks remain as they were;
rows stand unless their task is returned or rejoined into a step. While a task verifies, the pass holds each return or
rejoin, keeps rows and may emit a forward-read effect (`SettleAttest.returnLacking_verifying_full`). An empty line cannot
rejoin; a forward read, after a stall's tell or on its own, changes neither tasks nor rows. -/
theorem returnLacking_tasks (st : Stepping) (hc : Rows.Contract st.s) :
    let out := returnLacking st
    out.s.tasks.length = st.s.tasks.length ∧
    ∀ j < st.s.tasks.length,
      (returnsLacking st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        ReturnedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        (((st.s.tasks.getD j default).state == TaskRunning && !passMoved st.s (st.s.tasks.getD j default)) &&
          gateSnapshotSame st.s (st.s.tasks.getD j default)) = false →
        RejoinedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false ∧
          (((st.s.tasks.getD j default).state == TaskRunning && !passMoved st.s (st.s.tasks.getD j default)) &&
            gateSnapshotSame st.s (st.s.tasks.getD j default)) = true) →
        out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
          (((st.s.tasks.getD j default).state == TaskRunning && !passMoved st.s (st.s.tasks.getD j default)) &&
            gateSnapshotSame st.s (st.s.tasks.getD j default)) = false →
          (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = false) →
        SettleAttest.RowsOf (st.s.tasks.getD j default).id st out) := by
  dsimp only
  cases hv : aTaskVerifies st.s.tasks
  case true =>
    obtain ⟨L, hL, hrows, hids, hall, -⟩ := SettleAttest.returnLacking_verifying_full st hc.1 hv
    rw [hL]
    exact ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun _ h => absurd h (by decide),
      fun _ h _ => absurd h (by decide),
      fun hr hu => (hall j hj).2.2.2 hr (Bool.eq_false_iff.mpr fun h => absurd (hu h).1 (by decide)),
      fun _ _ => SettleAttest.RowsOf.of_eq hrows⟩⟩
  have hnd := hc.1
  let X := fun j => st.s.tasks.getD j default
  -- the task at `j` stalls at its merge's gate (`LackingRules.stallsAtGate`)
  let G := fun j => ((X j).state == TaskRunning && !passMoved st.s (X j)) && gateSnapshotSame st.s (X j)
  have hne : ∀ j n, j < st.s.tasks.length → n < st.s.tasks.length → j ≠ n → (X n).id ≠ (X j).id := by
    intro j n hj hn hjn he
    have h1 := Rows.taskIndex_nodup hnd hj
    have h2 := Rows.taskIndex_nodup hnd hn
    have : (taskIndex st.s.tasks (X n).id).1 = (taskIndex st.s.tasks (X j).id).1 := by rw [he]
    exact hjn (h1.symm.trans (this.symm.trans h2))
  let P : Nat → Stepping → Prop := fun n x =>
    Rows.Contract x.s ∧ x.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
    (∀ j < st.s.tasks.length,
      (j < n → returnsLacking st.s (X j) = true → ReturnedBy (X j) (x.s.tasks.getD j default)) ∧
      (j < n → rejoinsUnread st.s (X j) = true → G j = false → RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
      (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true ∧ G j = false)) →
        x.s.tasks.getD j default = X j) ∧
      (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true ∧ G j = false ∧
            (stepAt (X j) (firstAttesting (X j))).2 = true)) → SettleAttest.RowsOf (X j).id st x))
  have hfin : ∀ x, P st.s.tasks.length x →
      x.s.tasks.length = st.s.tasks.length ∧
      (∀ j < st.s.tasks.length,
        (returnsLacking st.s (X j) = true → false = false → ReturnedBy (X j) (x.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (X j) = true → false = false → G j = false →
          RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
        (returnsLacking st.s (X j) = false → (rejoinsUnread st.s (X j) = true → false = false ∧ G j = true) →
          x.s.tasks.getD j default = X j) ∧
        (returnsLacking st.s (X j) = false →
          (rejoinsUnread st.s (X j) = true → false = false → G j = false →
            (stepAt (X j) (firstAttesting (X j))).2 = false) →
          SettleAttest.RowsOf (X j).id st x)) := by
    rintro x ⟨-, hids, hall⟩
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun hr _ => (hall j hj).1 hj hr,
      fun hu _ hs => (hall j hj).2.1 hj hu hs, fun hr hs => (hall j hj).2.2.1 ?_,
      fun hr hs => (hall j hj).2.2.2 ?_⟩⟩
    · rintro ⟨-, h | ⟨h1, h2⟩⟩
      · exact absurd (h.symm.trans hr) (by decide)
      · exact absurd ((hs h1).2.symm.trans h2) (by decide)
    · rintro ⟨-, h | ⟨h1, h2, h3⟩⟩
      · exact absurd (h.symm.trans hr) (by decide)
      · exact absurd ((hs h1 rfl h2).symm.trans h3) (by decide)
  rw [returnLacking_eq]
  split
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    refine ⟨rfl, fun j hj => ⟨fun hr _ => ?_, fun hu _ _ => ?_, fun _ _ => rfl,
      fun _ _ => SettleAttest.RowsOf.refl _ _⟩⟩
    · exfalso
      unfold returnsLacking at hr
      rcases hg with hg | hg <;> simp [hg] at hr
    · exfalso
      unfold rejoinsUnread at hu
      rcases hg with hg | hg <;> simp [hg] at hu
  · refine hfin _ (SettleFrame.forIn_pos st.s.tasks st _ P ⟨hc, rfl, fun j _ => ⟨fun h => absurd h (Nat.not_lt_zero _),
      fun h => absurd h (Nat.not_lt_zero _), fun _ => rfl, fun _ => SettleAttest.RowsOf.refl _ _⟩⟩ ?_)
    intro n hn x hx
    refine ⟨lackingStep st.s (st.s.tasks.getD n default) x, rfl, ?_⟩
    obtain ⟨hcx, hids, hall⟩ := hx
    have hlenx : x.s.tasks.length = st.s.tasks.length := by simpa using congrArg List.length hids
    have hxn : x.s.tasks.getD n default = X n := (hall n hn).2.2.1 (by omega)
    have hidn : (x.s.tasks.getD n default).id = (st.s.tasks.getD n default).id := by rw [hxn]
    have hkk : (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 = n := by
      rw [← hidn]
      exact Rows.taskIndex_nodup hcx.1 (by omega)
    have hlt : lackingTask x (st.s.tasks.getD n default) = X n := by
      show x.s.tasks.getD (taskIndex x.s.tasks (st.s.tasks.getD n default).id).1 default = X n
      rw [hkk, hxn]
    by_cases hr : returnsLacking st.s (X n) = true
    · -- the pass returns the task at `n`
      have himp : implements (X n) = true := implements_of_returnsLacking hr
      have hXmem : X n ∈ st.s.tasks := Rows.getD_mem hn
      have h0 : lastImplementation (X n) ≠ 0 := (Rows.lastImplementation_spec (X n) (hc.2.2 _ hXmem)).2 himp
      have hstep := (Rows.lastImplementation_spec (X n) (hc.2.2 _ hXmem)).1 h0
      obtain ⟨ha, hrr, hm⟩ := hc.2.1 _ hXmem _ (Rows.mem_of_stepAt hstep.2) hstep.2
      have hguard : (returnsLacking st.s (st.s.tasks.getD n default) &&
          lastImplementation (lackingTask x (st.s.tasks.getD n default)) != 0) = true := by
        rw [hlt]
        simp only [Bool.and_eq_true, bne_iff_ne, ne_eq]
        exact ⟨hr, h0⟩
      have hstepEq : lackingStep st.s (st.s.tasks.getD n default) x =
          returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
            (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default := by
        unfold lackingStep
        simp only [hguard, hv, Bool.false_eq_true, ↓reduceIte]
        rw [← returnInput_moved, hlt]
        show returnInput x _ (lastImplementation (x.s.tasks.getD (taskIndex x.s.tasks _).1 default)) _ default = _
        rw [hkk, hxn]
      rw [hstepEq]
      obtain ⟨hlen', hothers, -, _M, -, hB, hNB⟩ := Rows.returnInput_exact x (st.s.tasks.getD n default).id
        (lastImplementation (X n)) (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default n hkk (by omega) hidn
        (by rw [hxn]; exact ha) (by rw [hxn]; exact hrr) (by rw [hxn]; exact hm)
      have hret : ReturnedBy (X n) ((returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
          (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default).s.tasks.getD n default) := by
        by_cases hb : Rows.Busy x.s { x.s.tasks.getD n default with
            «at» := lastImplementation (X n), state := TaskRunning, wait := "",
            pass := (x.s.tasks.getD n default).pass + 1 }
        · refine ⟨WaitAgent, Or.inr rfl, ?_⟩
          rw [(hB hb).1, hxn]
        · refine ⟨"", Or.inl rfl, ?_⟩
          rw [(hNB hb).1, hxn]
      have hfx : (taskIndex x.s.tasks (st.s.tasks.getD n default).id).2 = true :=
        taskIndex_found_of (by omega) hidn
      have hrows : ∀ j < st.s.tasks.length, j ≠ n → SettleAttest.RowsOf (X j).id x
          (returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
            (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default) := fun j hj hjn =>
        rowsOf_returnInput x _ _ _ _ hfx (hne j n hj hn hjn)
      generalize returnInput x (st.s.tasks.getD n default).id (lastImplementation (X n))
        (lackingWhy st.s (st.s.tasks.getD n default) (X n)) default = y at hlen' hothers hret hrows ⊢
      have hyx : ∀ j, j ≠ n → y.s.tasks.getD j default = x.s.tasks.getD j default := hothers
      have hcy := contract_congr hcx hlen' fun j hj => by
        by_cases hjn : j = n
        · subst hjn
          obtain ⟨w, -, hw⟩ := hret
          rw [hw, hxn]
          exact ⟨rfl, rfl⟩
        · rw [hyx j hjn]
          exact ⟨rfl, rfl⟩
      refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_, fun hnot => ?_,
        fun hnot => ?_⟩⟩
      · by_cases hjn' : j = n
        · subst hjn'
          exact hret
        · rw [hyx j hjn']
          exact (hall j hj).1 (by omega) hrj
      · by_cases hjn' : j = n
        · subst hjn'
          rw [not_implements_of_rejoinsUnread huj] at himp
          exact absurd himp (by decide)
        · rw [hyx j hjn']
          exact (hall j hj).2.1 (by omega) huj hsj
      · by_cases hjn' : j = n
        · subst hjn'
          exact absurd ⟨Nat.lt_succ_self _, Or.inl hr⟩ hnot
        · rw [hyx j hjn']
          exact (hall j hj).2.2.1 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
      · by_cases hjn' : j = n
        · subst hjn'
          exact absurd ⟨Nat.lt_succ_self _, Or.inl hr⟩ hnot
        · exact ((hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩).trans (hrows j hj hjn')
    · have hr' : returnsLacking st.s (st.s.tasks.getD n default) = false := Bool.eq_false_iff.mpr hr
      have hguard : (returnsLacking st.s (st.s.tasks.getD n default) &&
          lastImplementation (lackingTask x (st.s.tasks.getD n default)) != 0) = false := by
        rw [hr', Bool.false_and]
      by_cases hu : rejoinsUnread st.s (X n) = true
      · -- A nonempty line can rejoin or tell; an empty line can only ask a forward read.
        have hi : implements (X n) = false := not_implements_of_rejoinsUnread hu
        have hu' : rejoinsUnread st.s (st.s.tasks.getD n default) = true := hu
        by_cases hs : G n = true
        · -- no task verifying, the pass tells the stall of the task at `n` at its merge's gate, then asks its due
          -- forward read (`readForward`); it leaves the task and the rows
          have hs' : (((st.s.tasks.getD n default).state == TaskRunning &&
              !passMoved st.s (st.s.tasks.getD n default)) &&
              gateSnapshotSame st.s (st.s.tasks.getD n default)) = true := hs
          have hrun : (X n).state = TaskRunning := by
            have hs0 := hs
            simp only [G, Bool.and_eq_true, beq_iff_eq] at hs0
            exact hs0.1.1
          have hnonempty : (X n).line.isEmpty = false := by
            cases hline : (X n).line with
            | nil =>
              have hm : merges (X n) = false := by simp [merges, hline]
              have hu0 := hu
              unfold rejoinsUnread at hu0
              simp [hrun, hm] at hu0
              exact absurd hu0.1.1.2 (by decide)
            | cons a as => simp [hline]
          have hq' : (rejoinsUnread st.s (st.s.tasks.getD n default) &&
              !(lackingTask x (st.s.tasks.getD n default)).line.isEmpty) = true := by
            rw [hu', hlt, hnonempty]
            rfl
          have hstepEq : ∃ y, lackingStep st.s (st.s.tasks.getD n default) x = y ∧ y.s.tasks = x.s.tasks ∧
              y.s.rows = x.s.rows := by
            obtain ⟨g1, g2⟩ := tellGateStalled_frame x (st.s.tasks.getD n default)
            unfold lackingStep
            simp only [hguard, hq', hv, hs', Bool.false_eq_true, Bool.not_false, Bool.true_and, Bool.and_true,
              ↓reduceIte]
            split
            · exact ⟨_, rfl, by rw [readForward_tasks, g1], by rw [readForward_rows, g2]⟩
            · exact ⟨_, rfl, g1, g2⟩
          obtain ⟨y, hy, g1, g2⟩ := hstepEq
          rw [hy]
          have hlen' : y.s.tasks.length = x.s.tasks.length := by rw [g1]
          have hcy := contract_congr hcx hlen' fun j _ => by
            rw [g1]
            exact ⟨rfl, rfl⟩
          refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_, fun hnot => ?_,
            fun hnot => ?_⟩⟩
          · rw [g1]
            by_cases hjn' : j = n
            · subst hjn'
              exact absurd hrj hr
            · exact (hall j hj).1 (by omega) hrj
          · rw [g1]
            by_cases hjn' : j = n
            · subst hjn'
              exact absurd (hs.symm.trans hsj) (by decide)
            · exact (hall j hj).2.1 (by omega) huj hsj
          · rw [g1]
            by_cases hjn' : j = n
            · subst hjn'
              exact hxn
            · exact (hall j hj).2.2.1 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
          · exact ((hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩).trans (SettleAttest.RowsOf.of_eq g2)
        · -- An empty line can only ask a forward read; otherwise the pass rejoins.
          have hsG : G n = false := Bool.eq_false_iff.mpr hs
          have hs' : (((st.s.tasks.getD n default).state == TaskRunning &&
              !passMoved st.s (st.s.tasks.getD n default)) &&
              gateSnapshotSame st.s (st.s.tasks.getD n default)) = false := hsG
          have hstepEq : ∃ y, lackingStep st.s (st.s.tasks.getD n default) x = y ∧
              y.s.tasks = (rejoinAttester x n).s.tasks ∧ y.s.rows = (rejoinAttester x n).s.rows := by
            by_cases hl : (X n).line = []
            · have hnoop : rejoinAttester x n = x :=
                SettleAttest.rejoin_noop x n (by rw [hxn]; exact stepAt_nil hl)
              have hguardRe : (rejoinsUnread st.s (st.s.tasks.getD n default) &&
                  !(lackingTask x (st.s.tasks.getD n default)).line.isEmpty) = false := by
                rw [hlt, hl]
                simp
              unfold lackingStep
              simp only [hguard, hguardRe, Bool.false_eq_true, ↓reduceIte]
              rw [hnoop]
              split
              · exact ⟨_, rfl, readForward_tasks _ _ _, readForward_rows _ _ _⟩
              · exact ⟨x, rfl, rfl, rfl⟩
            · have hl' : (X n).line.isEmpty = false := by
                cases hline : (X n).line with
                | nil => exact absurd hline hl
                | cons a l => simp
              have hguardRe : (rejoinsUnread st.s (st.s.tasks.getD n default) &&
                  !(lackingTask x (st.s.tasks.getD n default)).line.isEmpty) = true := by
                rw [hu', hlt, hl']
                rfl
              refine ⟨rejoinAttester x n, ?_, rfl, rfl⟩
              unfold lackingStep
              simp only [hguard, hguardRe, hv, hs', Bool.false_eq_true, Bool.not_false, Bool.true_and,
                Bool.and_true, Bool.false_and, Bool.and_false, ↓reduceIte]
              rw [hkk]
          obtain ⟨y, hy, hyt, hyr⟩ := hstepEq
          rw [hy]
          -- no task of the stepping the pass reached `n` with verifies: each task it wrote it returned or rejoined
          have hvx : aTaskVerifies x.s.tasks = false := by
            have hv0 : aTaskVerifies st.s.tasks = false := hv
            refine Rows.aTaskVerifies_of_each hlenx hv0 fun j hj => ?_
            by_cases hc' : j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true ∧ G j = false)
            · rcases hc'.2 with hr'' | ⟨hu'', hs''⟩
              · right
                obtain ⟨w, -, hw⟩ := (hall j hj).1 hc'.1 hr''
                rw [hw]
                show TaskRunning ≠ TaskVerifying
                decide
              · obtain ⟨h1, h2⟩ := (hall j hj).2.1 hc'.1 hu'' hs''
                cases hok : (stepAt (X j) (firstAttesting (X j))).2
                · left
                  exact h2 hok
                · right
                  rw [h1 hok]
                  show TaskRunning ≠ TaskVerifying
                  decide
            · left
              exact (hall j hj).2.2.1 hc'
          obtain ⟨hlen', hothers, hrej⟩ := rejoinAttester_spec x n (by omega) (by rw [hxn]; exact hi) hvx
          rw [← hyt] at hlen' hothers hrej
          rw [hxn] at hrej
          have hrr : ∀ {id : String}, (X n).id ≠ id → SettleAttest.RowsOf id x y := fun hne =>
            (SettleAttest.rowsOf_rejoin x n (by rw [hxn]; exact hne)).trans (SettleAttest.RowsOf.of_eq hyr)
          have hcy := contract_congr hcx hlen' fun j hj => by
            by_cases hjn : j = n
            · subst hjn
              obtain ⟨h1, h2⟩ := hrej
              rw [hxn]
              cases hok : (stepAt (X j) (firstAttesting (X j))).2
              · rw [h2 hok]
                exact ⟨rfl, rfl⟩
              · rw [h1 hok]
                exact ⟨rfl, rfl⟩
            · rw [hothers j hjn]
              exact ⟨rfl, rfl⟩
          refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_, fun hnot => ?_,
            fun hnot => ?_⟩⟩
          · by_cases hjn' : j = n
            · subst hjn'
              exact absurd hrj hr
            · rw [hothers j hjn']
              exact (hall j hj).1 (by omega) hrj
          · by_cases hjn' : j = n
            · subst hjn'
              exact hrej
            · rw [hothers j hjn']
              exact (hall j hj).2.1 (by omega) huj hsj
          · by_cases hjn' : j = n
            · subst hjn'
              exact absurd ⟨Nat.lt_succ_self _, Or.inr ⟨hu, hsG⟩⟩ hnot
            · rw [hothers j hjn']
              exact (hall j hj).2.2.1 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
          · by_cases hjn' : j = n
            · subst hjn'
              -- Entering no step preserves the rows, even if the pass asks a forward read.
              cases hok : (stepAt (X j) (firstAttesting (X j))).2
              · have hrows : y.s.rows = x.s.rows := by
                  rw [hyr, SettleAttest.rejoin_noop x j (by rw [hxn]; exact hok)]
                exact ((hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩).trans
                  (SettleAttest.RowsOf.of_eq hrows)
              · exact absurd ⟨Nat.lt_succ_self _, Or.inr ⟨hu, hsG, hok⟩⟩ hnot
            · exact ((hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩).trans
                (hrr (hne j n hj hn hjn'))
      · -- the pass leaves the task at `n`
        have hu' : rejoinsUnread st.s (st.s.tasks.getD n default) = false := Bool.eq_false_iff.mpr hu
        have hstepEq : ∃ y, lackingStep st.s (st.s.tasks.getD n default) x = y ∧ y.s.tasks = x.s.tasks ∧
            y.s.rows = x.s.rows := by
          unfold lackingStep
          simp only [hguard, hu', Bool.false_and, Bool.false_eq_true, ↓reduceIte]
          split
          · exact ⟨_, rfl, readForward_tasks _ _ _, readForward_rows _ _ _⟩
          · exact ⟨x, rfl, rfl, rfl⟩
        obtain ⟨y, hy, hyt, hyr⟩ := hstepEq
        rw [hy]
        have hgy : ∀ j, y.s.tasks.getD j default = x.s.tasks.getD j default := fun j => by rw [hyt]
        have hcy : Rows.Contract y.s := by unfold Rows.Contract; rw [hyt]; exact hcx
        refine ⟨hcy, by rw [hyt]; exact hids,
          fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj hsj => ?_, fun hnot => ?_, fun hnot => ?_⟩⟩
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact absurd hrj hr
          · exact (hall j hj).1 (by omega) hrj
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact absurd huj hu
          · exact (hall j hj).2.1 (by omega) huj hsj
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact hxn
          · exact (hall j hj).2.2.1 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
        · exact ((hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩).trans (SettleAttest.RowsOf.of_eq hyr)

/-- **The settle's last pass while a task verifies** (LEGION's rule and ruling (a)): each task as it was, or
held for that verifying (`verifyingHeld`); each task it would return, and each it would rejoin into a step, held
(`SettleAttest.returnLacking_verifying_full`). -/
theorem returnLacking_tasks_verifying (st : Stepping) (hc : Rows.Contract st.s) (hv : aTaskVerifies st.s.tasks = true) :
    ∀ j < st.s.tasks.length,
      ((returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∨
        (returnLacking st).s.tasks.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = true →
        (returnLacking st).s.tasks.getD j default = verifyingHeld (st.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true →
        (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
        (returnLacking st).s.tasks.getD j default = verifyingHeld (st.s.tasks.getD j default)) := by
  intro j hj
  have hXmem := Rows.getD_mem hj
  obtain ⟨L, hL, -, -, hall, -⟩ := SettleAttest.returnLacking_verifying_full st hc.1 hv
  obtain ⟨h1, hjoin, h2, h3⟩ := hall j hj
  have hret : returnsLacking st.s (st.s.tasks.getD j default) = true →
      (returnLacking st).s.tasks.getD j default = verifyingHeld (st.s.tasks.getD j default) := fun hr => by
    rw [hL]
    exact h1 hr ((Rows.lastImplementation_spec _ (hc.2.2 _ hXmem)).2 (implements_of_returnsLacking hr))
  refine ⟨?_, hret, fun hu hok => ?_⟩
  · rw [hL]
    by_cases hn : returnsLacking st.s (st.s.tasks.getD j default) = true ∨
        rejoinsUnread st.s (st.s.tasks.getD j default) = true
    · exact h2 hn
    · exact Or.inl (h3 (by simpa using (not_or.mp hn).1) (by simpa using (not_or.mp hn).2))
  · have hi := not_implements_of_rejoinsUnread hu
    have hr : returnsLacking st.s (st.s.tasks.getD j default) = false := by
      cases h : returnsLacking st.s (st.s.tasks.getD j default)
      · rfl
      · rw [implements_of_returnsLacking h] at hi; exact absurd hi (by decide)
    rw [hL]
    exact hjoin hu (Or.inl hr) hi hok

/-- info: 'Workflow.Progress.Close.returnLacking_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_tasks

end Close
end Progress
end Workflow
