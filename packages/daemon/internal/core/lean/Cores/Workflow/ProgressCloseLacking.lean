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
import Cores.Workflow.ProgressCloseAvail

/-!
# The close of a fact: its settle's last pass, and the state that pass reads (INFRA-6532)

`closeFact step s at mid post` is `Settle`, the engine's acts `mid`, `AgentAvailable` at the generation the settle
leaves, then the engine's acts `post` (`Fact.closeFact`). The settle is
`returnLacking (joinCarried (releaseHeldRetro (endOverRuns (settleAttestations (releaseVerifying st)) none)))`
(`Step.lean`, `settle`).
This file reads:

* `closeFact_eq`: the close as the last pass of the settle (`returnLacking`) of the state the passes before it leave,
  then the acts `mid`, then `agentAvailable` at the settled state's generation, then the acts `post`;
* `settleInput_contract`: the state `returnLacking` reads keeps the rows' contract (`Rows.Contract`: distinct ids, steps
  of the type implementation at step places, bounded lines), the plan's attests and the tree's lingers of the input;
* `returnLacking_tasks`: what `returnLacking` leaves of each task: one it returns (`returnsLacking`) stands at its last
  implementation step, running, waiting for nothing or its agent, its count of returns raised, every other field kept
  (`Rows.returnInput_exact`); one it rejoins (`rejoinsUnread`) stands rejoined where its first attesting place is a
  step (`RejoinedBy`); every other task is as it was. It is `LackingRules.returnLacking_spec` with the exact form of
  the return.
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

/-- Without a verifying task, a rejoin updates one row only when its chosen place is a step. -/
theorem rejoinAttester_tasks (x : Stepping) (n : Nat) (hv : aTaskVerifies x.s.tasks = false) :
    (rejoinAttester x n).s.tasks =
      if (stepAt (x.s.tasks.getD n default) (SettleAttest.rejoinPlace (x.s.tasks.getD n default))).2 = true
      then x.s.tasks.set n (SettleAttest.Rejoined (x.s.tasks.getD n default)) else x.s.tasks := by
  split
  · rename_i hok
    rw [SettleAttest.rejoin_full_at x n hok]
    exact SettleStill.rejoinedFrom_tasks hv
  · rename_i hok
    rw [SettleAttest.rejoin_noop x n (Bool.of_not_eq_true hok)]

/-- The rejoin of the task at `n`, which implements nothing, where no task verifies: only index `n` written
(`RejoinedBy`). -/
theorem rejoinAttester_spec (x : Stepping) (n : Nat) (hn : n < x.s.tasks.length)
    (hi : implements (x.s.tasks.getD n default) = false) (hv : aTaskVerifies x.s.tasks = false) :
    (rejoinAttester x n).s.tasks.length = x.s.tasks.length ∧
    (∀ j, j ≠ n → (rejoinAttester x n).s.tasks.getD j default = x.s.tasks.getD j default) ∧
    RejoinedBy (x.s.tasks.getD n default) ((rejoinAttester x n).s.tasks.getD n default) := by
  have ht := rejoinAttester_tasks x n hv
  simp only [SettleAttest.rejoinPlace, hi, Bool.false_eq_true, ↓reduceIte] at ht
  by_cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2 = true
  · rw [if_pos hok] at ht
    rw [ht]
    refine ⟨by simp, fun j hj => ?_, fun _ => ?_, fun h => absurd hok (by rw [h]; decide)⟩
    · simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne (Ne.symm hj)]
    · simp [List.getD_eq_getElem?_getD, hn]
  · rw [if_neg hok] at ht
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

theorem runEntries_returnInput_other (st : Stepping) (id : String) (place : Int64)
    (why : FailedInput) (carried : Handoff) (hf : (taskIndex st.s.tasks id).2 = true)
    {x : String} (hx : id ≠ x) (p : Int64) (r : String) :
    runEntries x p r (returnInput st id place why carried).s.runs = runEntries x p r st.s.runs := by
  let T := st.s.tasks.getD (taskIndex st.s.tasks id).1 default
  let L := leftFrom st T place
  let U := { T with «at» := place, state := TaskRunning, wait := "", pass := T.pass + 1 }
  let k := (taskIndex st.s.tasks id).1
  let B := { L with s.tasks := L.s.tasks.set k U }
  have hk := SettleFrame.taskIndex_bound hf
  have htid : T.id = id := SettleFrame.taskIndex_found hf
  have hL : L.s.tasks = st.s.tasks := by unfold L; exact leftFrom_tasks _ _ _
  have hr : L.s.runs = st.s.runs := by
    unfold L
    rw [leftFrom_leavesFor]
    unfold LeavesFor
    split <;> rfl
  have hBi : taskIndex B.s.tasks U.id = (taskIndex st.s.tasks id) := by
    unfold B
    change taskIndex (L.s.tasks.set k U) U.id = _
    rw [hL, show U.id = id from htid, taskIndex_of_ids _ (SettleFrame.map_id_set rfl)]
  have hBU : B.s.tasks.getD (taskIndex B.s.tasks U.id).1 default = U := by
    rw [hBi]
    change (L.s.tasks.set k U).getD k default = U
    rw [hL, SettleFrame.getD_set_self hk]
  have he := runEntries_enter_other B U true carried "" default
    (show U.id ≠ x from htid ▸ hx) p r (by rw [hBU]; exact ⟨rfl, rfl, rfl⟩)
  rw [Rows.returnInput_eq]
  change runEntries x p r (Rows.inputTail L id U why carried).s.runs = _
  rw [ProgressEntry.inputTail_loop]
  obtain ⟨_, hw⟩ := markAgentWait_eq _ _ _ _
  rw [hw]
  change runEntries x p r (enter { L with s.tasks := L.s.tasks.set (taskIndex L.s.tasks id).1 U } U
    true carried "" default).s.runs = _
  rw [show taskIndex L.s.tasks id = taskIndex st.s.tasks id by rw [hL]]
  exact he.trans (by change runEntries x p r L.s.runs = _; rw [hr])

private theorem writeShape_ids {st out : Stepping} {k : Nat} {t : Task}
    (h : WriteShape st out k t) (hk : (st.s.tasks.getD k default).id = t.id) :
    out.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  rcases h.2.2.1 with he | ⟨u, he, huid, -, -⟩
  · rw [he]
  · rw [he]
    exact SettleFrame.map_id_set (hk.trans huid.symm)

theorem returnInput_ids (st : Stepping) (id : String) (place : Int64) (why : FailedInput) (carried : Handoff)
    (hf : (taskIndex st.s.tasks id).2 = true) :
    (returnInput st id place why carried).s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
  let k := (taskIndex st.s.tasks id).1
  let T := st.s.tasks.getD k default
  let L := leftFrom st T place
  let U := { T with «at» := place, state := TaskRunning, wait := "", pass := T.pass + 1 }
  let B := { L with s.tasks := L.s.tasks.set k U }
  have hk := SettleFrame.taskIndex_bound hf
  have htid : U.id = id := SettleFrame.taskIndex_found hf
  have hL : L.s.tasks = st.s.tasks := leftFrom_tasks _ _ _
  have hB : B.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    change (L.s.tasks.set k U).map (·.id) = st.s.tasks.map (·.id)
    rw [hL]
    exact SettleFrame.map_id_set rfl
  have hidx : (taskIndex B.s.tasks U.id).1 = k := by rw [htid, taskIndex_of_ids _ hB]; rfl
  have hget : B.s.tasks.getD (taskIndex B.s.tasks U.id).1 default = U := by
    rw [hidx]
    change (L.s.tasks.set k U).getD k default = U
    rw [hL, SettleFrame.getD_set_self hk]
  have hE : (enter B U true carried "" default).s.tasks.map (·.id) = B.s.tasks.map (·.id) := by
    obtain ⟨pre, hs, _, he | he⟩ := enter_parts B U true carried "" default
    · exact writeShape_ids he (congrArg Task.id hget)
    · have hpre := writeShape_ids hs (congrArg Task.id hget)
      let u := pre.s.tasks.getD (taskIndex pre.s.tasks U.id).1 default
      have hu : (taskIndex pre.s.tasks U.id).2 = true := by
        rw [htid, taskIndex_of_ids _ (hpre.trans hB)]
        exact hf
      have hget' : u.id = U.id := SettleFrame.taskIndex_found hu
      exact (writeShape_ids he (by
        change (pre.s.tasks.getD (taskIndex pre.s.tasks u.id).1 default).id = u.id
        rw [hget']
        exact hget')).trans hpre
  rw [Rows.returnInput_eq, ProgressEntry.inputTail_loop]
  obtain ⟨_, hw⟩ := markAgentWait_eq _ _ _ _
  rw [hw]
  change (enter { L with s.tasks := L.s.tasks.set (taskIndex L.s.tasks id).1 U } U
    true carried "" default).s.tasks.map (·.id) = _
  rw [show taskIndex L.s.tasks id = taskIndex st.s.tasks id by rw [hL]]
  exact hE.trans hB

private theorem runs_waitVerifying (st : Stepping) (i : Nat) : (waitVerifying st i).s.runs = st.s.runs := by
  unfold waitVerifying
  split <;> rfl

private theorem runs_rejoinAttester (st : Stepping) (i : Nat) (carried : Bool) :
    (rejoinAttester st i carried).s.runs = st.s.runs := by
  unfold rejoinAttester
  dsimp only [Id.run, pure, bind]
  split
  · rfl
  · split
    · exact runs_waitVerifying _ _
    · rw [emit_eq, clearRejoinedRound_eq, mootOwed_eq]

/-- The last pass can write a new run only for a task it returns. Rejoins and forward reads do not
change the selected entry. -/
theorem returnLacking_entry (st : Stepping) (id : String) (p : Int64) (r : String)
    (h : ∀ t ∈ st.s.tasks, t.id = id → returnsLacking st.s t = false ∨ aTaskVerifies st.s.tasks = true) :
    (entryRun (returnLacking st).s.runs id p r).1.entry = (entryRun st.s.runs id p r).1.entry := by
  apply entryRun_entry_eq
  rw [returnLacking_eq]
  split
  · rfl
  · let P := fun q : Stepping => q.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧
        runEntries id p r q.s.runs = runEntries id p r st.s.runs
    refine (forIn_invariant_mem _ _ _ P ⟨rfl, rfl⟩ ?_).2
    intro t ht q hq
    have hf := (taskIndex_found (tasks := q.s.tasks) (id := t.id) (by
      rw [hq.1]
      exact List.mem_map_of_mem ht)).1
    unfold lackingStep
    split
    · rename_i hg
      split
      · exact ⟨(waitVerifying_tasks _ _).2.1.trans hq.1,
          (congrArg (runEntries id p r) (runs_waitVerifying _ _)).trans hq.2⟩
      · rename_i hv
        have hne : t.id ≠ id := by
          intro he
          rcases h t ht he with hn | hh
          · simp [hn] at hg
          · exact hv hh
        rw [← returnInput_moved]
        exact ⟨(returnInput_ids _ _ _ _ _ hf).trans hq.1,
          (runEntries_returnInput_other _ _ _ _ _ hf hne p r).trans hq.2⟩
    · split
      · exact ⟨(rejoin_frame _ _ _).1.1.2.2.1.trans hq.1,
          (congrArg (runEntries id p r) (runs_rejoinAttester _ _ _)).trans hq.2⟩
      · split
        · exact readForward_of hq (fun _ _ => hq) _ _
        · exact hq

/-- **The settle's last pass**, task by task: where no task verifies, each task it returns stands returned
(`ReturnedBy`), each it rejoins stands rejoined (`RejoinedBy`); every other task is as it was; and the rows of each task
it neither returns nor rejoins into a step stand (a rejoin clears the round of the step it enters, `clearRejoinedRound`,
LEGION 2026-12-19 11:30:16Z). While a task verifies the pass returns and rejoins nothing
(`SettleAttest.returnLacking_verifying_full`, LEGION's rule). An empty line cannot rejoin; its forward read may add an effect
but changes neither tasks nor rows. -/
theorem returnLacking_tasks (st : Stepping) (hc : Rows.Contract st.s) :
    let out := returnLacking st
    out.s.tasks.length = st.s.tasks.length ∧
    ∀ j < st.s.tasks.length,
      (returnsLacking st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        ReturnedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (rejoinsUnread st.s (st.s.tasks.getD j default) = true → aTaskVerifies st.s.tasks = false →
        RejoinedBy (st.s.tasks.getD j default) (out.s.tasks.getD j default)) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        rejoinsUnread st.s (st.s.tasks.getD j default) = false →
        out.s.tasks.getD j default = st.s.tasks.getD j default) ∧
      (returnsLacking st.s (st.s.tasks.getD j default) = false →
        (rejoinsUnread st.s (st.s.tasks.getD j default) = true →
          (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = false) →
        SettleAttest.RowsOf (st.s.tasks.getD j default).id st out) := by
  dsimp only
  cases hv : aTaskVerifies st.s.tasks
  case true =>
    obtain ⟨L, hL, hrows, hids, hall, -⟩ := SettleAttest.returnLacking_verifying_full st hc.1 hv
    rw [hL]
    exact ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun _ h => absurd h (by decide),
      fun _ h => absurd h (by decide), fun hr hu => (hall j hj).2.2.2 hr hu,
      fun _ _ => SettleAttest.RowsOf.of_eq hrows⟩⟩
  have hnd := hc.1
  let X := fun j => st.s.tasks.getD j default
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
      (j < n → rejoinsUnread st.s (X j) = true → RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
      (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)) →
        x.s.tasks.getD j default = X j) ∧
      (¬ (j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true ∧
            (stepAt (X j) (firstAttesting (X j))).2 = true)) → SettleAttest.RowsOf (X j).id st x))
  have hfin : ∀ x, P st.s.tasks.length x →
      x.s.tasks.length = st.s.tasks.length ∧
      (∀ j < st.s.tasks.length,
        (returnsLacking st.s (X j) = true → false = false → ReturnedBy (X j) (x.s.tasks.getD j default)) ∧
        (rejoinsUnread st.s (X j) = true → false = false → RejoinedBy (X j) (x.s.tasks.getD j default)) ∧
        (returnsLacking st.s (X j) = false → rejoinsUnread st.s (X j) = false → x.s.tasks.getD j default = X j) ∧
        (returnsLacking st.s (X j) = false →
          (rejoinsUnread st.s (X j) = true → (stepAt (X j) (firstAttesting (X j))).2 = false) →
          SettleAttest.RowsOf (X j).id st x)) := by
    rintro x ⟨-, hids, hall⟩
    refine ⟨by simpa using congrArg List.length hids, fun j hj => ⟨fun hr _ => (hall j hj).1 hj hr,
      fun hu _ => (hall j hj).2.1 hj hu, fun hr hu => (hall j hj).2.2.1 (by simp [hr, hu]),
      fun hr hs => (hall j hj).2.2.2 ?_⟩⟩
    rintro ⟨-, h | ⟨h1, h2⟩⟩
    · exact absurd h (by simp [hr])
    · exact absurd (hs h1) (by simp [h2])
  rw [returnLacking_eq]
  split
  · rename_i hg
    simp only [Bool.or_eq_true, Bool.not_eq_true'] at hg
    refine ⟨rfl, fun j hj => ⟨fun hr _ => ?_, fun hu _ => ?_, fun _ _ => rfl, fun _ _ => SettleAttest.RowsOf.refl _ _⟩⟩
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
      refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj => ?_, fun hnot => ?_,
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
          exact (hall j hj).2.1 (by omega) huj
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
      · -- An empty line cannot enter a rejoin; a forward read has the same task and row frame as that no-op.
        have hi : implements (X n) = false := not_implements_of_rejoinsUnread hu
        have hu' : rejoinsUnread st.s (st.s.tasks.getD n default) = true := hu
        have hstepEq : ∃ y, lackingStep st.s (st.s.tasks.getD n default) x = y ∧
            y.s.tasks = (rejoinAttester x n).s.tasks ∧ y.s.rows = (rejoinAttester x n).s.rows := by
          by_cases hl : (X n).line = []
          · have hnoop : rejoinAttester x n = x :=
              SettleAttest.rejoin_noop x n (by
                rw [hxn]
                unfold SettleAttest.rejoinPlace
                exact stepAt_nil hl)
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
            simp only [hguard, hguardRe, Bool.false_eq_true, ↓reduceIte]
            rw [hkk]
        obtain ⟨y, hy, hyt, hyr⟩ := hstepEq
        rw [hy]
        have hvx : aTaskVerifies x.s.tasks = false := by
          have hv0 : aTaskVerifies st.s.tasks = false := hv
          refine Rows.aTaskVerifies_of_each hlenx hv0 fun j hj => ?_
          by_cases hc : j < n ∧ (returnsLacking st.s (X j) = true ∨ rejoinsUnread st.s (X j) = true)
          · rcases hc.2 with hr' | hu''
            · right
              obtain ⟨w, -, hw⟩ := (hall j hj).1 hc.1 hr'
              rw [hw]
              show TaskRunning ≠ TaskVerifying
              decide
            · obtain ⟨h1, h2⟩ := (hall j hj).2.1 hc.1 hu''
              cases hok : (stepAt (X j) (firstAttesting (X j))).2
              · left
                exact h2 hok
              · right
                rw [h1 hok]
                show TaskRunning ≠ TaskVerifying
                decide
          · left
            exact (hall j hj).2.2.1 hc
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
        refine ⟨hcy.1, hcy.2.trans hids, fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj => ?_, fun hnot => ?_,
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
            exact (hall j hj).2.1 (by omega) huj
        · by_cases hjn' : j = n
          · subst hjn'
            exact absurd ⟨Nat.lt_succ_self _, Or.inr hu⟩ hnot
          · rw [hothers j hjn']
            exact (hall j hj).2.2.1 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩
        · by_cases hjn' : j = n
          · subst hjn'
            -- A rejoin that enters no step writes no rows, even if this pass asks a forward read.
            cases hok : (stepAt (X j) (firstAttesting (X j))).2
            · have hrows : y.s.rows = x.s.rows := by
                rw [hyr, SettleAttest.rejoin_noop x j (by
                  rw [hxn]
                  simpa [SettleAttest.rejoinPlace, hi] using hok)]
              exact ((hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩).trans
                (SettleAttest.RowsOf.of_eq hrows)
            · exact absurd ⟨Nat.lt_succ_self _, Or.inr ⟨hu, hok⟩⟩ hnot
          · exact ((hall j hj).2.2.2 fun ⟨h1, h2⟩ => hnot ⟨by omega, h2⟩).trans
              (hrr (hne j n hj hn hjn'))
      · -- the pass leaves the task at `n`, asking at most the read of whether only merges of main lead from its head
        -- to its pull request's head (`readForward`), which writes no task and no row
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
          fun j hj => ⟨fun hjn hrj => ?_, fun hjn huj => ?_, fun hnot => ?_, fun hnot => ?_⟩⟩
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact absurd hrj hr
          · exact (hall j hj).1 (by omega) hrj
        · rw [hgy]
          by_cases hjn' : j = n
          · subst hjn'; exact absurd huj hu
          · exact (hall j hj).2.1 (by omega) huj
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

/-- **What the settle leaves of each task of its result** `Z`, where one more pass changes nothing (`hfix`,
`settleFix_fixpoint`): a passed task whose attestation is complete would be made done; an eligible rejoin with a
valid first attesting step must see a verifying task at its turn and already stand as `verifyingHeld` leaves it;
and a task the rule moves on would move unless its merge's gate is read and shut (`SettleAttest.settle_rule`).
Only the task that merges can read a gate (`GateRead`, `hM`), so before it the pass moves no task. At that task the
stepping is the finish of `Z`, which makes no task done, so the gate is read on `Z` itself. -/
theorem fix_rule (Z : Stepping) (hN : (Z.s.tasks.map (·.id)).Nodup) (ha : Z.s.attests = true)
    (hl : Z.s.lingers = false) (hfix : settlePass Z = Z)
    (hM : ∀ t ∈ Z.s.tasks, ∀ u ∈ Z.s.tasks, merges t = true → merges u = true → t.id = u.id)
    (j : Nat) (hj : j < Z.s.tasks.length) :
    ((Z.s.tasks.getD j default).state = TaskPassed →
        ¬ SettleAttest.AttestationComplete Z.s (Z.s.tasks.getD j default)) ∧
      (SettleAttest.Rejoins Z.s (Z.s.tasks.getD j default) →
        (stepAt (Z.s.tasks.getD j default) (SettleAttest.rejoinPlace (Z.s.tasks.getD j default))).2 = false ∨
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
      (stepAt (Z.s.tasks.getD k default) (SettleAttest.rejoinPlace (Z.s.tasks.getD k default))).2 = false ∨
        aTaskVerifies (SettleAttest.settleAt Z k).s.tasks = true ∧
          verifyingHeld (Z.s.tasks.getD k default) = Z.s.tasks.getD k default := by
    intro k hk hr
    cases hok : (stepAt (Z.s.tasks.getD k default) (SettleAttest.rejoinPlace (Z.s.tasks.getD k default))).2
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
    -- the finish of `Z` makes no task done: the rule would leave such a task done, and the pass left it as `Z` had it
    have hfin : SettleAttest.finishedTasks Z.s = Z.s.tasks := by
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
    -- before `j` the pass moves no task: only `j`'s task merges, so only its gate is read
    have hL := SettleAttest.settle_loop Z hN ha hl
    have hlenF : (finishAttested Z).s.tasks.length = Z.s.tasks.length := by
      rw [SettleAttest.finishAttested_tasks, hfin]
    have hstay : ∀ k, k ≤ j → SettleAttest.settleAt Z k = finishAttested Z := by
      intro k
      induction k with
      | zero => intro _; simp [SettleAttest.settleAt]
      | succ k ih =>
        intro hk
        have hkl : k < (finishAttested Z).s.tasks.length := by rw [hlenF]; omega
        have hS := hL.2.2.2.2.2.1 k hkl
        rw [← ih (by omega)]
        obtain ⟨hs1, -, hs3⟩ := hS
        have hXk : (SettleAttest.settleAt Z k).s.tasks.getD k default = Z.s.tasks.getD k default := by
          rw [ih (by omega), SettleAttest.finishAttested_tasks, hfin]
        by_cases hr : SettleAttest.Rejoins Z.s (Z.s.tasks.getD k default)
        · rcases noRej k (by omega) hr with hno | ⟨hv, hvh⟩
          · exact (hs1 hr).2 hno
          · cases hok : (stepAt (Z.s.tasks.getD k default) (firstAttesting (Z.s.tasks.getD k default))).2
            · exact (hs1 hr).2 hok
            · rw [(hs1 hr).1 hok, SettleAttest.rejoinedFrom_verifying _ k hv]
              refine waitVerifying_of_not_holdable _ k ?_
              rw [hXk]
              exact verifyingHeld_fixed hvh
        · by_cases hm : SettleAttest.MovesOn Z.s (Z.s.tasks.getD k default)
          · exfalso
            have hid := hM _ (Rows.getD_mem (by omega)) _ (Rows.getD_mem hj) (noMove k (by omega) hm).1.1 hg.1
            have h1 := Rows.taskIndex_nodup hN (show k < Z.s.tasks.length by omega)
            have h2 := Rows.taskIndex_nodup hN hj
            rw [hid] at h1
            omega
          · exact hs3 hr hm
    rw [hstay j (Nat.le_refl j)]
    have hK : SettleAttest.Keeps3 Z.s (finishAttested Z).s :=
      SettleAttest.finishRounds_inv (fun y => SettleAttest.Keeps3 Z.s y.s)
        (fun y hy => hy.trans (SettleAttest.keeps3_finishPass y)) _ _ (SettleAttest.Keeps3.refl _)
    rw [SettleAttest.gateOpensAt_iff hK j, SettleAttest.finishAttested_tasks, hfin,
      show SettleAttest.roundsOf Z.s (Z.s.tasks.length + 1) Z.s.tasks = SettleAttest.finishedTasks Z.s from rfl, hfin]
    exact ho

/-- `returnLacking` only adds effects. -/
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
the rows, the evidence, the plan's attests, the tree's lingers and whether the issue is out of the workflow are the
stepping's. -/
theorem settleInput_fix (s : State) («at» : Core.Time) (hs : Inv s) (hid : IdsPositive (step s (NewSettle «at»)).2) :
    (settleInput s «at»).s.tasks = (settleFix s «at»).s.tasks.map SettleKeeps.joinedTask ∧
      (settleInput s «at»).s.rows = (settleFix s «at»).s.rows ∧
      (settleInput s «at»).s.evidence = (settleFix s «at»).s.evidence ∧
      (settleInput s «at»).s.attests = (settleFix s «at»).s.attests ∧
      (settleInput s «at»).s.lingers = (settleFix s «at»).s.lingers ∧
      (settleInput s «at»).s.outOfWorkflow = (settleFix s «at»).s.outOfWorkflow := by
  have hl : (settleFix s «at»).s.lingers = false := (settleFix_keeps s «at» hs.1.1.1).2.2.trans hs.2.1.1
  have hE := ProgressSettle.endOverRuns_eq (settleFix s «at») none
  obtain ⟨-, hJ⟩ := SettleKeeps.joinedAgain_joinCarried (endOverRuns (settleFix s «at») none)
  have he : settleInput s «at» = joinCarried (endOverRuns (settleFix s «at») none) := by
    unfold settleInput
    rw [show settleAttestations (releaseVerifying { s, effects := [], «at» := «at» }) = settleFix s «at» from rfl,
      release_none s «at» hs hid]
  rw [he, hJ (by rw [hE]; exact hl), hE]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem settleInput_runs (s : State) («at» : Core.Time) (hs : Inv s)
    (hid : IdsPositive (step s (NewSettle «at»)).2) :
    (settleInput s «at»).s.runs = (settleFix s «at»).s.runs := by
  have hl : (settleFix s «at»).s.lingers = false := (settleFix_keeps s «at» hs.1.1.1).2.2.trans hs.2.1.1
  have hE := ProgressSettle.endOverRuns_eq (settleFix s «at») none
  obtain ⟨-, hJ⟩ := SettleKeeps.joinedAgain_joinCarried (endOverRuns (settleFix s «at») none)
  unfold settleInput
  rw [show settleAttestations (releaseVerifying { s, effects := [], «at» := «at» }) = settleFix s «at» from rfl,
    release_none s «at» hs hid, hJ (by rw [hE]; exact hl), hE]

/-- A task the carried joins wrote is the settle's stepping's of the same view, running and waiting for its join. -/
theorem joinedTask_cases (t : Task) :
    SettleKeeps.joinedTask t = t ∨
      (SettleKeeps.joinedTask t = { t with joinUnqueued := false } ∧ t.state = TaskRunning ∧ t.wait = WaitJoin) := by
  unfold SettleKeeps.joinedTask
  split
  · rename_i h
    exact Or.inr ⟨rfl, h.1, h.2.1⟩
  · exact Or.inl rfl

/-- info: 'Workflow.Progress.Close.returnLacking_tasks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_tasks
/-- info: 'Workflow.Progress.Close.settleInput_contract' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleInput_contract
/-- info: 'Workflow.Progress.Close.closeFact_eq' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeFact_eq
/-- info: 'Workflow.Progress.Close.settleFix_fixpoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleFix_fixpoint

end Close
end Progress
end Workflow
