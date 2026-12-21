import Cores.ProgressLine.Workflow.ProgressCloseSettle
import Cores.ProgressLine.Workflow.ProgressCloseAvail
import Cores.ProgressLine.Workflow.ProgressWhole
import Cores.ProgressLine.Workflow.AwaitAgentRepeat
import Cores.ProgressLine.Workflow.ProgressHeldBlocked
import Cores.ProgressLine.Workflow.StartRunFrame
import Cores.ProgressLine.Workflow.ProgressEventsWhole
import Cores.ProgressLine.Workflow.ProgressWrites

namespace ProgressLine
open _root_.Workflow

/-!
# The close of a fact leaves a next move for each open task, outside the named findings (INFRA-6532)

`close_progress` is `CloseProgress step` (`ProgressWhole.lean`) under `Kept` (`ProgressKept.lean`) and the exclusions
`Excluded` of the close's result, each a configuration the copy leaves with no next move (`ProgressClose.lean`; the
counterexamples are `ProgressCloseCx.lean`, `ProgressCloseCx2.lean` and `ProgressCloseCx3.lean`, and
`ProgressCloseCx.closeProgress_false` refutes `CloseProgress step` itself). `closeProgressExcluded_step` states it as
`CloseProgressExcluded step`.

The proof: the close is the settle of the attestations (its pass, the rerun of the done attesters then `settlePass`,
repeated to a fixpoint of both, `settleFix`), the run end, the release of tasks held for their children, the carried
joins, the settle's last pass (`returnLacking`), then the engine's acts inside the close (`CloseAct`: the end of the
settle's apply and the hand-offs it queued, in the order of LEGION's fix of the held start), the release of the agents,
then the acts of that release's apply's own end (`AvailAct`: the start of each held start it released; `closeFact_eq`).
From an input that keeps the invariant the run end and the release keep every task
(`release_none`), and the carried joins write only a task's `joinUnqueued` (`settleInput_fix`). The last pass returns,
rejoins or keeps each task, and writes the rows of the tasks it returns alone (`returnLacking_tasks`); each act inside
the close keeps each task or moves a running one to a state that is neither passed nor waiting for its attestation, of
the same view, and writes the rows of no attesting task (`closeAct_keeps`: a run's end, a `SettleStart`, the snapshot
and the issue's move mark write no task; a run's start, at the place where its task runs waiting for nothing, writes
the rows of that task's id alone (`StartRows`); the start of a ready task puts it at place 1, waiting for nothing or for
its join, and clears its own row's handoff; a hand-off ends its task's wait, enters it from that wait, or holds it in a
wait for its agent); the release keeps each task or releases it from its wait for its agent, and writes that task's
rows alone (`agentAvailable_frame`). All three keep the fields the attestation's readers read, whether the issue is
out of the workflow, and every run (`returnLacking_keeps`, `MidKeeps`, `agentAvailable_fields`). Where the plan does
not attest, no task of the input attests, and the run's start recorded inside the close (`runStarted`) changes each
task's line alone, so no task of the result attests (`MidOK`, `NoAttesting`).
The acts after the release are `CloseAct`s too (`AvailAct.closeAct`): a run's end or start, or a `SettleStart`, each of
which keeps every task (`availAct_keeps`, `post_keeps`), the held starts, the running steps and the generation
(`post_heldBlocked`). So the state the release leaves stands to the last pass's input as `CloseRel` says (`availRel`),
and so does the close's result (`closeRel`, `closeRel_post`), and to the settle's fixpoint as `FixRel` says (`fixRel`),
or no task of it attests; its attesting tasks are settled (`attestSettled_of_rel`), and every open task has a next move
(`progressing_of_settled`).

`ProgressCloseActs.lean` is the control that the acts before the `AgentAvailable` change the release: the same state
and time give a held start released with no acts (`no_acts_release`); with Go's acts in the order of LEGION's fix of
the held start (HeldReleaseFix, main's order) the engine's start of a ready task of the same agent is handed off before
the release, queued behind the held start, and the release starts the held start (`acts_hold`, `acts_release`,
`acts_held_move`); in the order before the fix the release runs while the ready task holds the agent, and neither
starts in the fact (`regression_hold`).
-/

namespace Workflow
namespace Progress
namespace Close

theorem SameView.trans {x y z : Task} (h1 : SameView x y) (h2 : SameView y z) : SameView x z := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10, a11⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8, b9, b10, b11⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7, b8.trans a8,
    b9.trans a9, b10.trans a10, b11.trans a11⟩

/-- What the settle's last pass leaves of a task it read: as it was, or, where it ran or passed, of the same view
running and not waiting for its attestation. -/
def LastPassMoved (x y : Task) : Prop :=
  y = x ∨ (SameView x y ∧ (x.state = TaskRunning ∨ x.state = TaskPassed) ∧ y.state = TaskRunning ∧
    y.wait ≠ WaitAttestation)

theorem waitAgent_ne_attestation : WaitAgent ≠ WaitAttestation := by decide
theorem waitJoin_ne_attestation : WaitJoin ≠ WaitAttestation := by decide
theorem empty_ne_attestation : ("" : String) ≠ WaitAttestation := by decide

/-- A task the last pass returns or rejoins runs or passed: it passed, or waits at the merge's gate. -/
theorem state_of_lastPass {t : Task} (h : (t.state == TaskPassed ||
    t.state == TaskRunning && t.wait == WaitAttestation && merges t) = true) :
    t.state = TaskRunning ∨ t.state = TaskPassed := by
  by_cases hp : t.state = TaskPassed
  · exact Or.inr hp
  · by_cases hr : t.state = TaskRunning
    · exact Or.inl hr
    · simp [hp, hr] at h

theorem state_of_returnsLacking {s : State} {t : Task} (h : returnsLacking s t = true) :
    t.state = TaskRunning ∨ t.state = TaskPassed := by
  unfold returnsLacking at h
  simp only [Bool.and_eq_true] at h
  exact state_of_lastPass h.1.2

theorem state_of_rejoinsUnread {s : State} {t : Task} (h : rejoinsUnread s t = true) :
    t.state = TaskRunning ∨ t.state = TaskPassed := by
  unfold rejoinsUnread at h
  simp only [Bool.and_eq_true] at h
  exact state_of_lastPass h.1.1.2

theorem lastPassMoved_of_returned {x y : Task} (h : ReturnedBy x y) : SameView x y ∧ y.state = TaskRunning ∧
    y.wait ≠ WaitAttestation := by
  obtain ⟨w, hw, rfl⟩ := h
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, ?_⟩
  rcases hw with rfl | rfl
  · exact empty_ne_attestation
  · exact waitAgent_ne_attestation

theorem lastPassMoved_of_rejoined (x : Task) : SameView x (SettleAttest.Rejoined x) ∧
    (SettleAttest.Rejoined x).state = TaskRunning ∧ (SettleAttest.Rejoined x).wait ≠ WaitAttestation :=
  ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, waitJoin_ne_attestation⟩

theorem not_attesting_of_running {y : Task} (hs : y.state = TaskRunning) (hw : y.wait ≠ WaitAttestation) :
    ¬ Attesting y := by
  rintro (hp | ⟨-, hw'⟩)
  · rw [hp] at hs; exact absurd hs passed_ne_running
  · exact hw hw'

theorem released_view {x y : Task} (h : Released x y) : SameView x y ∧
    ((y.state = TaskRunning ∧ y.wait ≠ WaitAttestation) ∨ (y.state = TaskVerifying ∧ merges y = true)) := by
  obtain ⟨hs, -, ⟨r, rfl⟩ | ⟨r, rfl, hm⟩⟩ := h
  · exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl ⟨hs, empty_ne_attestation⟩⟩
  · refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inr ⟨rfl, ?_⟩⟩
    have := phase_merging_merges hm
    unfold merges at this ⊢
    exact this

theorem released_not_attesting {x y : Task} (h : Released x y) : ¬ Attesting y := by
  obtain ⟨-, h⟩ := released_view h
  rcases h with ⟨hs, hw⟩ | ⟨hs, -⟩
  · exact not_attesting_of_running hs hw
  · rintro (hp | ⟨hr, -⟩)
    · rw [hp] at hs; exact absurd hs passed_ne_verifying
    · rw [hr] at hs; exact absurd hs running_ne_verifying

theorem closeMoved_of_lastPass {x y : Task} (h : LastPassMoved x y) : CloseMoved x y := by
  rcases h with h | ⟨hv, hx, hs, hw⟩
  · exact Or.inl h
  · exact Or.inr ⟨hv, hx, Or.inl ⟨hs, hw⟩⟩

theorem closeMoved_of_released {x y : Task} (h : Released x y) : CloseMoved x y := by
  obtain ⟨hv, hst⟩ := released_view h
  refine Or.inr ⟨hv, Or.inl h.1, ?_⟩
  rcases hst with h | h
  · exact Or.inl h
  · exact Or.inr (Or.inr h)

/-- `CloseMoved` composes. -/
theorem CloseMoved.trans {x y z : Task} (h1 : CloseMoved x y) (h2 : CloseMoved y z) : CloseMoved x z := by
  rcases h1 with rfl | ⟨hv1, hx1, hs1⟩
  · exact h2
  · rcases h2 with rfl | ⟨hv2, -, hs2⟩
    · exact Or.inr ⟨hv1, hx1, hs1⟩
    · exact Or.inr ⟨hv1.trans hv2, hx1, hs2⟩

/-! ## The engine's acts inside the close -/

/-- What the engine's acts inside the close keep: the number of tasks, each task as it was or moved (`CloseMoved`), the
fields the attestation's readers read, whether the issue is out of the workflow, every run, and the rows of an id that
only attesting tasks bear. -/
structure MidKeeps (x y : State) : Prop where
  length : y.tasks.length = x.tasks.length
  moved : ∀ j, CloseMoved (x.tasks.getD j default) (y.tasks.getD j default)
  evidence : y.evidence = x.evidence
  attests : y.attests = x.attests
  lingers : y.lingers = x.lingers
  outOfWorkflow : y.outOfWorkflow = x.outOfWorkflow
  runs : RunsHeld x.runs y.runs
  rows : ∀ id, (∀ u ∈ y.tasks, u.id = id → Attesting u) → ∀ p r, rowOf y.rows id p r = rowOf x.rows id p r

theorem MidKeeps.refl (x : State) : MidKeeps x x :=
  ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl⟩

theorem MidKeeps.trans {x y z : State} (h1 : MidKeeps x y) (h2 : MidKeeps y z) : MidKeeps x z := by
  refine ⟨h2.length.trans h1.length, fun j => (h1.moved j).trans (h2.moved j), h2.evidence.trans h1.evidence,
    h2.attests.trans h1.attests, h2.lingers.trans h1.lingers, h2.outOfWorkflow.trans h1.outOfWorkflow,
    h1.runs.trans h2.runs, fun id hid p r => (h2.rows id hid p r).trans (h1.rows id (fun u hu he => ?_) p r)⟩
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hyj : y.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hzj : j < z.tasks.length := by rw [h2.length]; exact hj
  have hmv := h2.moved j
  rw [hyj] at hmv
  have hza : Attesting (z.tasks.getD j default) :=
    hid _ (Rows.getD_mem hzj) (by rw [hmv.view.1]; exact he)
  rw [← closeMoved_attesting hmv hza]
  exact hza

theorem MidKeeps.ids {x y : State} (h : MidKeeps x y) : y.tasks.map (·.id) = x.tasks.map (·.id) :=
  Rows.ids_of_getD h.length fun j _ => (h.moved j).view.1

/-- The tasks of a write of one index with a task moved from the one there. -/
theorem moved_set {l : List Task} {k : Nat} {T : Task} (h : CloseMoved (l.getD k default) T) :
    (l.set k T).length = l.length ∧ ∀ j, CloseMoved (l.getD j default) ((l.set k T).getD j default) := by
  refine ⟨List.length_set .., fun j => ?_⟩
  by_cases hj : k = j
  · subst hj
    by_cases hk : k < l.length
    · rw [show (l.set k T).getD k default = T by simp [List.getD_eq_getElem?_getD, hk]]
      exact h
    · rw [show (l.set k T).getD k default = l.getD k default by
        simp [List.getD_eq_getElem?_getD, hk]]
      exact Or.inl rfl
  · rw [show (l.set k T).getD j default = l.getD j default by
      simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne hj]]
    exact Or.inl rfl

/-- The fields of a stepping from `x` that `Fields` keeps, as `MidKeeps` reads them. -/
theorem midKeeps_of_fields {x : State} {at_ : Core.Time} {y : Stepping} (hF : Fields { s := x, effects := [], «at» := at_ } y)
    (hl : y.s.tasks.length = x.tasks.length)
    (ht : ∀ j, CloseMoved (x.tasks.getD j default) (y.s.tasks.getD j default))
    (hr : ∀ id, (∀ u ∈ y.s.tasks, u.id = id → Attesting u) → ∀ p r, rowOf y.s.rows id p r = rowOf x.rows id p r) :
    MidKeeps x y.s :=
  ⟨hl, ht, hF.2.2.1, hF.1, hF.2.1, hF.2.2.2.2.2.2.2.2.1, hF.2.2.2.2.2.2.2.2.2.2, hr⟩

/-- A hand-off's task takes its index: the task `taskIndex` finds for the start is at index `ti`. -/
theorem takes_index {x : State} {start : Owe} {ti : Nat} {stp : LineStep}
    (hT : AwaitAgentRepeat.Takes x start ti stp) :
    taskIndex x.tasks (x.tasks.getD ti default).id = (ti, true) := by
  have hti := hT.1
  have hid : (x.tasks.getD ti default).id = start.task := by
    have h := SettleFrame.taskIndex_found (show (taskIndex x.tasks start.task).2 = true by rw [hti])
    rw [hti] at h
    exact h
  rw [hid, hti]

/-- `waitAgent` writes no row. -/
theorem rows_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.rows = st.s.rows := by
  unfold waitAgent
  dsimp only [Id.run, pure, bind]
  exact SettleAttest.rows_mootAgentTask _ _ _

/-- The free branch's end of the wait of the task at `ti`, which runs (`AwaitAgentRepeat.endWait`), keeps what the acts
inside the close keep: the task runs and waits for nothing, of the same view, and no row changes. -/
theorem endWait_keeps {x : State} {ti : Nat} (hrun : (x.tasks.getD ti default).state = TaskRunning) :
    MidKeeps x (AwaitAgentRepeat.endWait x ti) := by
  have hm : CloseMoved (x.tasks.getD ti default) { x.tasks.getD ti default with wait := "" } :=
    Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hrun, Or.inl ⟨hrun, empty_ne_attestation⟩⟩
  obtain ⟨h1, h2⟩ := moved_set hm
  exact ⟨h1, h2, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl⟩

/-- An entry from a held start (`fromAgent`) of the task at index `ti`, which runs and does not attest, keeps what the
acts inside the close keep: it writes the task only at a merge the step takes (verifying), and the rows of its own id
alone. -/
theorem enterAgent_keeps {y : State} {at_ : Core.Time} {ti : Nat} {T : Task} {stp : LineStep} {claim reason : String}
    {mb : Bool} {c : Handoff} {failed : FailedInput} (hti : ti < y.tasks.length) (hyT : y.tasks.getD ti default = T)
    (hidx : taskIndex y.tasks T.id = (ti, true)) (hrun : T.state = TaskRunning) (hnat : ¬ Attesting T)
    (hmerge : stp.phase = Merging → merges T = true) :
    MidKeeps y (enterReady { s := y, effects := [], «at» := at_ } T stp claim mb c reason default true failed).s := by
  subst hyT
  have hrows : ∀ (z : Stepping), z.s.tasks.length = y.tasks.length →
      (∀ j, CloseMoved (y.tasks.getD j default) (z.s.tasks.getD j default)) →
      (∀ id, (y.tasks.getD ti default).id ≠ id → ∀ p r, rowOf z.s.rows id p r = rowOf y.rows id p r) →
      ∀ id, (∀ u ∈ z.s.tasks, u.id = id → Attesting u) → ∀ p r, rowOf z.s.rows id p r = rowOf y.rows id p r := by
    intro z hl hm hr id hid p r
    refine hr id (fun he => hnat ?_) p r
    have hya := hid _ (Rows.getD_mem (by rw [hl]; exact hti)) (by rw [(hm ti).view.1]; exact he)
    rw [← closeMoved_attesting (hm ti) hya]
    exact hya
  have hre : ∀ id, (y.tasks.getD ti default).id ≠ id → ∀ p r,
      rowOf (enterReady { s := y, effects := [], «at» := at_ } (y.tasks.getD ti default) stp claim mb c reason default
        true failed).s.rows id p r = rowOf y.rows id p r :=
    fun id hne p r => rowOf_enterReady_agent _ _ _ _ _ _ _ _ _ hne p r
  have hF := Fields.enterReady (Fields.refl { s := y, effects := [], «at» := at_ })
    (t := y.tasks.getD ti default) (step := stp) (claim := claim) (mb := mb) (c := c) (reason := reason)
    (n := default) (fromAgent := true) (failed := failed)
  rcases enterReady_agent_tasks { s := y, effects := [], «at» := at_ } (y.tasks.getD ti default) stp claim reason mb c
      default failed with ht | ⟨hph, ht⟩
  · have hl : (enterReady { s := y, effects := [], «at» := at_ } (y.tasks.getD ti default) stp claim mb c reason default
        true failed).s.tasks.length = y.tasks.length := by
      rw [ht]
    have hm : ∀ j, CloseMoved (y.tasks.getD j default) ((enterReady { s := y, effects := [], «at» := at_ }
        (y.tasks.getD ti default) stp claim mb c reason default true failed).s.tasks.getD j default) := fun j => by
      rw [ht]; exact Or.inl rfl
    exact midKeeps_of_fields hF hl hm (hrows _ hl hm hre)
  · have hi : (taskIndex y.tasks (y.tasks.getD ti default).id).1 = ti := by rw [hidx]
    have hmv : CloseMoved (y.tasks.getD ti default) { y.tasks.getD ti default with state := TaskVerifying } :=
      Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hrun,
        Or.inr (Or.inr ⟨rfl, hmerge hph⟩)⟩
    obtain ⟨h1, h2⟩ := moved_set hmv
    have hl : (enterReady { s := y, effects := [], «at» := at_ } (y.tasks.getD ti default) stp claim mb c reason default
        true failed).s.tasks.length = y.tasks.length := by
      rw [ht]; unfold putTask; rw [hi]; exact h1
    have hm : ∀ j, CloseMoved (y.tasks.getD j default) ((enterReady { s := y, effects := [], «at» := at_ }
        (y.tasks.getD ti default) stp claim mb c reason default true failed).s.tasks.getD j default) := fun j => by
      rw [ht]; unfold putTask; rw [hi]; exact h2 j
    exact midKeeps_of_fields hF hl hm (hrows _ hl hm hre)

/-- The rows of an id a filter keeps, where the filter keeps every row of that id. -/
theorem rowOf_filter_keep {rows : List Row} {P : Row → Bool} {id : String} (h : ∀ w : Row, w.task = id → P w = true)
    (p : Int64) (r : String) : rowOf (rows.filter P) id p r = rowOf rows id p r := by
  rw [SettleAttest.rowOf_filter, List.filter_filter, SettleAttest.rowOf_filter id p r rows]
  congr 1
  apply List.filter_congr
  intro w _
  by_cases hw : w.task = id
  · simp [hw, h w hw]
  · simp [hw]

/-- A fresh row of another task leaves the rows of `id`. -/
theorem rowOf_putFresh_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putFresh rows row) id p r = rowOf rows id p r := by
  have hkeep : rowOf (rows.filter fun w => !(w.task == row.task && w.place == row.place && w.role == row.role)) id p r =
      rowOf rows id p r :=
    rowOf_filter_keep (fun w hw => by simp [hw, Ne.symm h]) p r
  unfold putFresh
  dsimp only
  split
  · exact hkeep
  · rw [SettleAttest.rowOf_putRow_ne h]; exact hkeep

/-- The handoff cleared at a move (`clearHandoff`) keeps the tasks and every field `MidKeeps` reads, and the rows of
every id but its task's. -/
theorem clearHandoff_keeps (s : State) (i : Nat) :
    (clearHandoff s i).tasks = s.tasks ∧ (clearHandoff s i).evidence = s.evidence ∧
      (clearHandoff s i).attests = s.attests ∧ (clearHandoff s i).lingers = s.lingers ∧
      (clearHandoff s i).outOfWorkflow = s.outOfWorkflow ∧ (clearHandoff s i).runs = s.runs ∧
      ∀ id, (taskAt s i).id ≠ id → ∀ p r, rowOf (clearHandoff s i).rows id p r = rowOf s.rows id p r := by
  unfold clearHandoff
  dsimp only
  split
  · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ _ _ _ => rfl⟩
  · split
    · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun _ _ _ _ => rfl⟩
    · exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, fun id hne p r => rowOf_putFresh_ne hne p r⟩

/-- The start of a ready task at index `i` (`readyWrite`, `joinStart`) keeps what the acts inside the close keep: the
task, which has not started, moves to its first step, running and not waiting for its attestation, of the same view;
the handoff cleared writes the rows of its own id alone. -/
theorem start_keeps {x : State} {i : Nat} (hi : i < x.tasks.length) (hU : Unstarted (taskAt x i)) {T : Task}
    (hT : CloseMoved (taskAt x i) T) (hTid : T.id = (taskAt x i).id) (hTr : T.state = TaskRunning)
    (hTw : T.wait ≠ WaitAttestation) : MidKeeps x (clearHandoff (withTask x i T) i) := by
  obtain ⟨hl, hm⟩ := moved_set hT
  obtain ⟨ht, hev, hat, hli, hoo, hru, hro⟩ := clearHandoff_keeps (withTask x i T) i
  have hTi : taskAt (withTask x i T) i = T := by
    simp [taskAt, withTask, List.getD_eq_getElem?_getD, hi]
  refine ⟨by rw [ht]; exact hl, fun j => by rw [ht]; exact hm j, hev, hat, hli, hoo, by rw [hru]; exact RunsHeld.refl _,
    fun id hall p r => ?_⟩
  have hne : (taskAt (withTask x i T) i).id ≠ id := by
    rw [hTi]
    intro he
    have hmem : T ∈ (clearHandoff (withTask x i T) i).tasks := by
      rw [ht]; exact List.mem_iff_getElem.mpr ⟨i, by simp [withTask, hi], by simp [withTask]⟩
    exact not_attesting_of_running hTr hTw (hall T hmem he)
  exact hro id hne p r

/-- `putEntryRun` keeps a run of every task and place: the runs it drops are of the new run's task and place. -/
theorem runsHeld_putEntryRun (runs : List Run) (run : Run) : RunsHeld runs (putEntryRun runs run) := by
  intro id p hp
  rw [EntryZeroRuns.latestRunAt_ran, List.any_eq_true] at hp
  obtain ⟨x, hx, hxp⟩ := hp
  unfold putEntryRun
  by_cases hk : (x.task == run.task && x.place == run.place && x.role == run.role) = true
  · rw [EntryZeroRuns.latestRunAt_ran, List.any_eq_true]
    refine ⟨run, mem_putRun_self _ run, ?_⟩
    simp only [Bool.and_eq_true, beq_iff_eq] at hk
    show (run.task == id && run.place == p) = true
    rw [← hk.1.1, ← hk.1.2]
    exact hxp
  · have hxf : x ∈ runs.filter fun u => !(u.task == run.task && u.place == run.place && u.role == run.role) :=
      List.mem_filter.mpr ⟨hx, by simp [Bool.eq_false_iff.mpr hk]⟩
    exact runsHeld_putRun _ run id p (by rw [EntryZeroRuns.latestRunAt_ran, List.any_eq_true]; exact ⟨x, hxf, hxp⟩)

/-- No task of `s` attests: none passed, none waits for its attestation. -/
def NoAttesting (s : State) : Prop := ∀ u ∈ s.tasks, ¬ Attesting u

theorem noAttesting_of_keeps {y z : State} (h : MidKeeps y z) (hy : NoAttesting y) : NoAttesting z := by
  intro u hu ha
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hzj : z.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hjy : j < y.tasks.length := by rw [← h.length]; exact hj
  have hmv := h.moved j
  rw [hzj] at hmv
  have he := closeMoved_attesting hmv ha
  exact hy _ (Rows.getD_mem hjy) (he ▸ ha)

/-- What an act inside the close keeps: `MidKeeps`, or, where the plan did not attest, the run's start recorded
(`runStarted`), after which no task attests and the ids stand. -/
def MidOK (x y : State) : Prop :=
  MidKeeps x y ∨ (x.attests = false ∧ y.tasks.map (·.id) = x.tasks.map (·.id) ∧ NoAttesting y)

theorem MidOK.trans {x y z : State} (h1 : MidOK x y) (h2 : MidOK y z) : MidOK x z := by
  rcases h1 with h1 | ⟨hx, hixy, hy⟩ <;> rcases h2 with h2 | ⟨hy', hiyz, hz⟩
  · exact Or.inl (h1.trans h2)
  · exact Or.inr ⟨h1.attests ▸ hy', hiyz.trans h1.ids, hz⟩
  · exact Or.inr ⟨hx, h2.ids.trans hixy, noAttesting_of_keeps h2 hy⟩
  · exact Or.inr ⟨hx, hiyz.trans hixy, hz⟩

theorem MidOK.ids {x y : State} (h : MidOK x y) : y.tasks.map (·.id) = x.tasks.map (·.id) := by
  rcases h with h | ⟨-, h, -⟩
  · exact h.ids
  · exact h

/-- Where the plan does not attest no task attests, and `MidOK` keeps that. -/
theorem MidOK.none {x y : State} (h : MidOK x y) (hN : x.attests = false → NoAttesting x) :
    y.attests = false → NoAttesting y := by
  rcases h with h | ⟨-, -, hy⟩
  · intro hf; exact noAttesting_of_keeps h (hN (h.attests ▸ hf))
  · exact fun _ => hy

/-- A run's start, at the place where its task runs waiting for nothing, keeps every task and writes the rows of that
task's id alone (`StartRows`). -/
theorem startRun_midKeeps {x : State} {r : OpenRun} {run : Run} {rows : List Row}
    (hex : ∃ t ∈ x.tasks, t.id = r.task ∧ t.«at» = r.place ∧ t.state = TaskRunning ∧ t.wait = "")
    (hsr : StartRows x r rows) : MidKeeps x (startWrite x r run rows) := by
  obtain ⟨t, ht, htid, -, htr, htw⟩ := hex
  refine ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, ?_, fun id hall p rl => ?_⟩
  · show RunsHeld x.runs (if r.entry = 0 ∧ ¬ (∃ t ∈ x.tasks, t.id = r.task ∧ t.«at» = r.place) then x.runs
      else putEntryRun x.runs run)
    split
    · exact RunsHeld.refl _
    · exact runsHeld_putEntryRun _ _
  · have hne : r.task ≠ id := by
      intro he
      exact not_attesting_of_running htr (by rw [htw]; exact empty_ne_attestation) (hall t ht (htid.trans he))
    have hkeep : rowOf (withoutSignOffAt x r.task r.place) id p rl = rowOf x.rows id p rl :=
      rowOf_filter_keep (fun w hw => by simp [hw, Ne.symm hne]) p rl
    show rowOf rows id p rl = rowOf x.rows id p rl
    rcases hsr with h | ⟨-, -, claim, rh, reviews, h⟩
    · rw [h]; exact hkeep
    · rw [h, rowOf_putFresh_ne hne]; exact hkeep

/-- A run's start that writes no row (the retro's starts, `CloseAct.retroStart`, `retroRestart`) keeps every task: the
runs are kept or the run put among them (`startWrite`), the rows unchanged. -/
theorem startWrite_rows_midKeeps (x : State) (r : OpenRun) (run : Run) : MidKeeps x (startWrite x r run x.rows) := by
  refine ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, ?_, fun _ _ _ _ => rfl⟩
  show RunsHeld x.runs (if r.entry = 0 ∧ ¬ (∃ t ∈ x.tasks, t.id = r.task ∧ t.«at» = r.place) then x.runs
    else putEntryRun x.runs run)
  split
  · exact RunsHeld.refl _
  · exact runsHeld_putEntryRun _ _

/-- A `SettleStart` writes the open runs, the owes and the effect counter alone (`endOverRuns_eq`), so it keeps every
task. -/
theorem settleStart_midKeeps (x : State) (at_ : Core.Time) (p : StartPlace) :
    MidKeeps x (step x (NewSettleStartAgain at_ p.task p.place p.entry p.role)).1 := by
  rw [ProgressSettle.step_settleStart (rfl : (NewSettleStartAgain at_ p.task p.place p.entry p.role).kind =
    EventSettleStart)]
  show MidKeeps x (endOverRuns { s := x, effects := [], «at» := _ } (some _)).s
  rw [ProgressSettle.endOverRuns_eq]
  exact ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl⟩

/-- **What an act inside the close keeps**: a run's end, a `SettleStart` (which writes the open runs, the owes and the
effect counter alone, `endOverRuns_eq`) and the snapshot write no task, and a run's start, at the place where its task
runs waiting for nothing, writes the rows of that task's id alone (`StartRows`); the start of a ready task moves it to
its first step, running and waiting for nothing or for its join, and clears the handoff of its own row; the issue's move
mark writes no task; a hand-off changes nothing, ends its task's wait (where the core owes the start already), ends it
and enters the task (verifying where the step takes the merge), or holds it in a wait for its agent (LEGION's rule of
2026-12-18 08:34Z: the free branch ends the wait). A hand-off's task runs (`AwaitAgentRepeat.Takes`) and, where it is
entered, waits for nothing, so it does not attest, and the rows it writes are its own. The run's start recorded
(`runStarted`) where the plan did not attest changes each task's line alone, so no task attests after it, as none did
before. -/
theorem closeAct_keeps {x : State} {a : Act} (h : CloseAct x a) (hN : x.attests = false → NoAttesting x) :
    MidOK x (applyAct step x a) := by
  cases h with
  | runEnd r => exact Or.inl ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl⟩
  | startRun r run rows _ hex _ _ _ _ _ _ _ hsr => exact Or.inl (startRun_midKeeps hex hsr)
  | retroStart r run => exact Or.inl (startWrite_rows_midKeeps x r run)
  | retroRestart r run => exact Or.inl (startWrite_rows_midKeeps x r run)
  | settleStart at_ p => exact Or.inl (settleStart_midKeeps x at_ p)
  | snapshot ra => exact Or.inl ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl⟩
  | runStarted tasks hfa hlen htk _ =>
    refine Or.inr ⟨hfa, Rows.ids_of_getD hlen fun j hj => by
      show (tasks.getD j default).id = _; rw [(htk j hj).1], fun u hu ha => ?_⟩
    change u ∈ tasks at hu
    obtain ⟨k, hk, hku⟩ := List.getElem_of_mem hu
    have hkx : k < x.tasks.length := hlen ▸ hk
    have hT := (htk k hkx).1
    have hgu : tasks.getD k default = u := by simp [List.getD_eq_getElem?_getD, hk, hku]
    rw [hgu] at hT
    rw [hT] at ha
    exact hN hfa (x.tasks.getD k default) (Rows.getD_mem hkx) ha
  | readyMove i hR =>
    refine Or.inl ?_
    obtain ⟨hi, hU, -, -, h1⟩ := hR
    show MidKeeps x (readyWrite x i)
    have hrun : ({ taskAt x i with «at» := 1, joinUnqueued := false } : Task).state = TaskRunning := hU.1
    have hnv : ({ taskAt x i with «at» := 1, joinUnqueued := false } : Task).state ≠ TaskVerifying := by
      rw [hrun]; decide
    have hst : (stepAt ({ taskAt x i with «at» := 1, joinUnqueued := false } : Task)
        ({ taskAt x i with «at» := 1, joinUnqueued := false } : Task).«at»).2 = true := h1
    have hw : readyWrite x i = clearHandoff (withTask x i { taskAt x i with «at» := 1, joinUnqueued := false }) i := by
      unfold readyWrite moveWrite
      dsimp only
      rw [if_neg hnv, if_pos ⟨hrun, hst⟩]
    rw [hw]
    exact start_keeps hi hU (Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hU.1,
      Or.inl ⟨hU.1, fun h => empty_ne_attestation (hU.2.1.symm.trans h)⟩⟩) rfl hU.1
      (fun h => empty_ne_attestation (hU.2.1.symm.trans h))
  | readyJoin i hR =>
    refine Or.inl ?_
    obtain ⟨hi, hU, -, -, -⟩ := hR
    show MidKeeps x (joinStart x i)
    unfold joinStart
    exact start_keeps hi hU (Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hU.1,
      Or.inl ⟨hU.1, waitJoin_ne_attestation⟩⟩) rfl hU.1 waitJoin_ne_attestation
  | moved m hm => exact Or.inl ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl⟩
  | handOff at_ start =>
    refine Or.inl ?_
    show MidKeeps x (step x (NewAwaitAgent at_ start)).1
    rw [step_awaitAgent_eq (rfl : (NewAwaitAgent at_ start).kind = EventAwaitAgent)]
    show MidKeeps x (awaitAgent x at_ start).1
    rcases AwaitAgentRepeat.awaitAgent_cases x at_ start with h | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩
    · rw [h]; exact MidKeeps.refl x
    · rw [h]; exact endWait_keeps hT.2.2.2.1
    · rw [h]
      unfold AwaitAgentRepeat.owes
      have hti : ti < x.tasks.length := by
        have h := SettleFrame.taskIndex_bound (show (taskIndex x.tasks start.task).2 = true by rw [hT.1])
        rw [hT.1] at h
        exact h
      have hti' : ti < (AwaitAgentRepeat.endWait x ti).tasks.length := by
        unfold AwaitAgentRepeat.endWait putTask
        rw [List.length_set]
        exact hti
      have hyT : (AwaitAgentRepeat.endWait x ti).tasks.getD ti default = { x.tasks.getD ti default with wait := "" } := by
        unfold AwaitAgentRepeat.endWait putTask
        simp [List.getD_eq_getElem?_getD, hti]
      have hidx : taskIndex (AwaitAgentRepeat.endWait x ti).tasks ({ x.tasks.getD ti default with wait := "" } : Task).id =
          (ti, true) := by
        rw [SettleAttest.taskIndex_ids (AwaitAgentRepeat.endWait_ids x ti)]
        exact takes_index hT
      have hmerge : stp.phase = Merging → merges ({ x.tasks.getD ti default with wait := "" } : Task) = true := by
        intro hph
        show merges (x.tasks.getD ti default) = true
        apply phase_merging_merges
        unfold phaseAt
        rw [hT.2.2.1, hT.2.1]
        exact hph
      exact (endWait_keeps hT.2.2.2.1).trans (enterAgent_keeps hti' hyT hidx hT.2.2.2.1
        (not_attesting_of_running hT.2.2.2.1 empty_ne_attestation) hmerge)
    · rw [h]
      unfold AwaitAgentRepeat.held
      generalize hq : forgetRunningAgent (mootOwed { s := x, effects := [], «at» := at_ }
        (fun o => o.task == (x.tasks.getD ti default).id && o.place == (x.tasks.getD ti default).«at» &&
          o.role == stp.role) Core.EntrySuperseded) (x.tasks.getD ti default).id = q
      have hqt : q.s.tasks = x.tasks := by
        rw [← hq]
        obtain ⟨ra, hra⟩ := forgetRunningAgent_eq (mootOwed { s := x, effects := [], «at» := at_ }
          (fun o => o.task == (x.tasks.getD ti default).id && o.place == (x.tasks.getD ti default).«at» &&
            o.role == stp.role) Core.EntrySuperseded) (x.tasks.getD ti default).id
        rw [hra]
        exact SettleFrame.mootOwed_tasks _ _ _
      have hqr : q.s.rows = x.rows := by
        rw [← hq, SettleAttest.rows_forget, SettleAttest.rows_mootOwed]
      have hFq : Fields { s := x, effects := [], «at» := at_ } q := by
        rw [← hq]; exact Fields.forgetRunningAgent (Fields.mootOwed (Fields.refl _))
      have hF := Fields.waitAgent (t := x.tasks.getD ti default) (step := stp) (start := start) (since := since) hFq
      obtain ⟨_, _, _, _, _, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, htk, -⟩ :=
        Rows.EnterExact.waitAgent_shape q (x.tasks.getD ti default) stp start since
      have hidx : (taskIndex q.s.tasks (x.tasks.getD ti default).id).1 = ti := by rw [hqt, takes_index hT]
      have hm : CloseMoved (x.tasks.getD ti default) { x.tasks.getD ti default with wait := WaitAgent } :=
        Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hT.2.2.2.1,
          Or.inl ⟨hT.2.2.2.1, waitAgent_ne_attestation⟩⟩
      obtain ⟨h1, h2⟩ := moved_set hm
      refine midKeeps_of_fields hF ?_ ?_ fun _ _ p r => by rw [rows_waitAgent, hqr]
      · rw [htk, hidx, hqt]; exact h1
      · intro j; rw [htk, hidx, hqt]; exact h2 j

/-- **What the engine's acts inside the close keep**, act by act (`closeAct_keeps`), over acts that meet the contract
on the close's acts (`ActsOK` with the guard `CloseAct`), from a state where no task attests if the plan does not. -/
theorem mid_keeps (final : State → Prop) : ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step CloseAct final x P mid → (x.attests = false → NoAttesting x) → MidOK x (runActs step x mid)
  | [], x, _, _, _ => Or.inl (MidKeeps.refl x)
  | .event e :: mid, x, P, h, hN => by
    simp only [ActsOK] at h
    obtain ⟨hg, -, -, hrest⟩ := h
    have h1 := closeAct_keeps hg hN
    exact h1.trans (mid_keeps final mid _ _ hrest (h1.none hN))
  | .write s' :: mid, x, P, h, hN => by
    simp only [ActsOK] at h
    obtain ⟨hg, Q, R, -, -, -, -, hrest⟩ := h
    have h1 := closeAct_keeps hg hN
    exact h1.trans (mid_keeps final mid _ _ hrest (h1.none hN))

/-- **An act after the close's `AgentAvailable` keeps every task** (`AvailAct`: a run's end, a run's start at the place
where its task runs waiting for nothing, or a `SettleStart`; `startRun_midKeeps`, `settleStart_midKeeps`). -/
theorem availAct_keeps {x : State} {a : Act} (h : AvailAct x a) : MidKeeps x (applyAct step x a) := by
  cases h with
  | runEnd r => exact ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl⟩
  | startRun r run rows _ hex _ _ _ _ _ _ _ hsr => exact startRun_midKeeps hex hsr
  | retroStart r run => exact startWrite_rows_midKeeps x r run
  | retroRestart r run => exact startWrite_rows_midKeeps x r run
  | settleStart at_ p => exact settleStart_midKeeps x at_ p

/-- **The acts after the close's `AgentAvailable` keep every task**, act by act (`availAct_keeps`). -/
theorem post_keeps (final : State → Prop) : ∀ (post : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step AvailAct final x P post → MidKeeps x (runActs step x post)
  | [], x, _, _ => MidKeeps.refl x
  | .event e :: post, x, P, h => by
    simp only [ActsOK] at h
    obtain ⟨hg, -, -, hrest⟩ := h
    exact (availAct_keeps hg).trans (post_keeps final post _ _ hrest)
  | .write s' :: post, x, P, h => by
    simp only [ActsOK] at h
    obtain ⟨hg, Q, R, -, -, -, -, hrest⟩ := h
    exact (availAct_keeps hg).trans (post_keeps final post _ _ hrest)

/-- **`CloseRel` and the attesting tasks' rows carry over acts that keep every task** (`MidKeeps`): a task that attests
after them is the one before them at its index, and only it bears its id, so its rows stand. -/
theorem closeRel_post {I A S : State} (hN : (A.tasks.map (·.id)).Nodup)
    (h : (CloseRel I A ∧ ∀ j, Attesting (A.tasks.getD j default) → ∀ p r,
        rowOf A.rows (A.tasks.getD j default).id p r = rowOf I.rows (A.tasks.getD j default).id p r) ∨
      NoAttesting A)
    (hM : MidKeeps A S) :
    (CloseRel I S ∧ ∀ j, Attesting (S.tasks.getD j default) → ∀ p r,
        rowOf S.rows (S.tasks.getD j default).id p r = rowOf I.rows (S.tasks.getD j default).id p r) ∨
      NoAttesting S := by
  rcases h with ⟨hR, hrows⟩ | hno
  · refine Or.inl ⟨⟨hM.length.trans hR.length, fun j => (hR.moved j).trans (hM.moved j), fun j ha => ?_,
      hM.evidence.trans hR.evidence, hM.attests.trans hR.attests, hM.lingers.trans hR.lingers,
      hM.outOfWorkflow.trans hR.outOfWorkflow, fun id p hp => hM.runs id p (hR.runs id p hp)⟩, fun j ha p r => ?_⟩
    · have he := closeMoved_attesting (hM.moved j) ha
      rw [he] at ha
      exact hR.attesting j ha
    · have he := closeMoved_attesting (hM.moved j) ha
      have haA : Attesting (A.tasks.getD j default) := he ▸ ha
      have hjS : j < S.tasks.length := by
        refine Classical.byContradiction fun hj => ?_
        rw [show S.tasks.getD j default = default by
          simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]] at ha
        rcases ha with hp | ⟨hp, -⟩ <;> exact absurd hp (by decide)
      have hNS : (S.tasks.map (·.id)).Nodup := by rw [hM.ids]; exact hN
      have h1 := hM.rows (S.tasks.getD j default).id (fun u hu hid => by
        rw [C5Frames.eq_of_ids_nodup hNS hu (Rows.getD_mem hjS) hid]; exact ha) p r
      rw [h1, he]
      exact hrows j haA p r
  · exact Or.inr (noAttesting_of_keeps hM hno)

/-- A task the carried joins wrote is moved from the fixpoint's (`CloseMoved`): of the same view, running, waiting for
its join. -/
theorem closeMoved_joined (x : Task) : CloseMoved x (SettleKeeps.joinedTask x) := by
  rcases joinedTask_cases x with h | ⟨h, hr, hw⟩
  · exact Or.inl h
  · rw [h]
    refine Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hr, Or.inl ⟨hr, ?_⟩⟩
    show x.wait ≠ WaitAttestation
    rw [hw]; exact waitJoin_ne_attestation

/-- **The state the close's `AgentAvailable` leaves stands to the state its settle's last pass read** as `CloseRel`
says, and keeps the rows of each of its attesting tasks: the last pass writes the rows of the tasks it returns, a
hand-off those of its task, which runs and waits for nothing or its agent, and the release those of the tasks it
releases from that wait. Or no task of it attests: the plan did not attest, and the run's start recorded inside the
close (`runStarted`) attests none. -/
theorem availRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hS : Inv (availOf step s «at» mid)) (hM : CloseOK step «at» mid post s) :
    (CloseRel (settleInput s «at»).s (availOf step s «at» mid) ∧
      ∀ j, Attesting ((availOf step s «at» mid).tasks.getD j default) → ∀ p r,
        rowOf (availOf step s «at» mid).rows ((availOf step s «at» mid).tasks.getD j default).id p r =
          rowOf (settleInput s «at»).s.rows ((availOf step s «at» mid).tasks.getD j default).id p r) ∨
      NoAttesting (availOf step s «at» mid) := by
  have hc5 : Rows.Contract (settleInput s «at»).s := settleInput_contract s «at» hs.1.1
  obtain ⟨hlen6, hall6⟩ := returnLacking_tasks (settleInput s «at») hc5
  have hrows6 : ∀ j < (settleInput s «at»).s.tasks.length,
      returnsLacking (settleInput s «at»).s ((settleInput s «at»).s.tasks.getD j default) = false → ∀ p r,
        rowOf (returnLacking (settleInput s «at»)).s.rows ((settleInput s «at»).s.tasks.getD j default).id p r =
          rowOf (settleInput s «at»).s.rows ((settleInput s «at»).s.tasks.getD j default).id p r :=
    fun j hj hr p r => (hall6 j hj).2.2.2 hr p r
  obtain ⟨hev6, hat6, hli6, -, -, -, -, hrun6⟩ := returnLacking_keeps (settleInput s «at»)
  have hoo6 : (returnLacking (settleInput s «at»)).s.outOfWorkflow = (settleInput s «at»).s.outOfWorkflow :=
    (Fields.returnLacking (Fields.refl _)).2.2.2.2.2.2.2.2.1
  have hMid : ((settleOutput s «at»).attests = false → NoAttesting (settleOutput s «at»)) →
      MidOK (settleOutput s «at») (runActs step (settleOutput s «at») mid) := fun hN => by
    have h2 := hM.2
    rw [step_settle] at h2
    exact mid_keeps _ mid _ [] h2 hN
  -- where the plan does not attest no task of the input attests, and the settle and the carried joins make none attest
  have hN5 : (settleInput s «at»).s.attests = false → NoAttesting (settleInput s «at»).s := by
    intro hf u hu ha
    have hsa : s.attests = false := (settleInput_keeps s «at» hs.1.1.1).2.2.1 ▸ hf
    obtain ⟨ht, -⟩ := settleInput_fix s «at» hs hM.1
    rw [ht] at hu
    obtain ⟨v, hv, rfl⟩ := List.mem_map.mp hu
    have hve := closeMoved_attesting (closeMoved_joined v) ha
    rw [hve] at ha
    have hfix : (settleFix s «at»).s = s := by
      unfold settleFix
      rw [SettleFrame.settle_idle _ (Or.inl hsa)]
    rw [hfix] at hv
    exact absurd (attests_of_attesting hs hv ha) (by rw [hsa]; decide)
  rw [availOf_eq] at hS ⊢
  generalize hA5 : (settleInput s «at») = A5 at hc5 hlen6 hall6 hrows6 hev6 hat6 hli6 hrun6 hoo6 hN5
  have hA6 : settleOutput s «at» = (returnLacking A5).s := by rw [← hA5]; rfl
  rw [hA6] at hS hMid ⊢
  generalize (returnLacking A5).s = A6 at hlen6 hall6 hrows6 hev6 hat6 hli6 hrun6 hoo6 hS hMid ⊢
  generalize runActs step A6 mid = X at hS hMid ⊢
  obtain ⟨hatS, hliS, hevS, hbeS, hreS, hocS, -, -, hooS, -⟩ := agentAvailable_fields X «at» A6.generation
  generalize hS' : (agentAvailable X «at» A6.generation none).1 = S at hS hatS hliS hevS hbeS hreS hocS hooS ⊢
  have hNH := hS.2.1
  have hb : X.beneath = [] := hbeS ▸ hNH.2.1
  have hr : X.resting = [] := hreS ▸ hNH.2.2.1
  have hc : X.openChildren = [] := hocS ▸ hNH.2.2.2.1
  -- what the last pass leaves of each task
  have hlp : ∀ j, LastPassMoved (A5.s.tasks.getD j default) (A6.tasks.getD j default) ∧
      (Attesting (A6.tasks.getD j default) → returnsLacking A5.s (A5.s.tasks.getD j default) = false ∧
        (rejoinsUnread A5.s (A5.s.tasks.getD j default) = true →
          (stepAt (A5.s.tasks.getD j default) (firstAttesting (A5.s.tasks.getD j default))).2 = false)) := by
    intro j
    by_cases hj : j < A5.s.tasks.length
    · obtain ⟨hR, hJ, hK, -⟩ := hall6 j hj
      cases hrl : returnsLacking A5.s (A5.s.tasks.getD j default)
      · cases hru : rejoinsUnread A5.s (A5.s.tasks.getD j default)
        · rw [hK hrl hru]
          exact ⟨Or.inl rfl, fun _ => ⟨rfl, fun h => absurd h (by decide)⟩⟩
        · obtain ⟨h1, h2⟩ := hJ hru
          cases hok : (stepAt (A5.s.tasks.getD j default) (firstAttesting (A5.s.tasks.getD j default))).2
          · rw [h2 hok]
            exact ⟨Or.inl rfl, fun _ => ⟨rfl, fun _ => rfl⟩⟩
          · rw [h1 hok]
            have hm := lastPassMoved_of_rejoined (A5.s.tasks.getD j default)
            exact ⟨Or.inr ⟨hm.1, state_of_rejoinsUnread hru, hm.2⟩,
              fun ha => absurd ha (not_attesting_of_running hm.2.1 hm.2.2)⟩
      · have hm := lastPassMoved_of_returned (hR hrl)
        exact ⟨Or.inr ⟨hm.1, state_of_returnsLacking hrl, hm.2⟩,
          fun ha => absurd ha (not_attesting_of_running hm.2.1 hm.2.2)⟩
    · have hj6 : ¬ j < A6.tasks.length := by rw [hlen6]; exact hj
      have e5 : A5.s.tasks.getD j default = default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]
      have e6 : A6.tasks.getD j default = default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj6), Option.getD_none]
      rw [e5, e6]
      refine ⟨Or.inl rfl, fun ha => ?_⟩
      rcases ha with hp | ⟨hp, -⟩ <;> exact absurd hp (by decide)
  have hids6 : A6.tasks.map (·.id) = A5.s.tasks.map (·.id) :=
    Rows.ids_of_getD hlen6 fun j _ => by
      rcases (hlp j).1 with h | ⟨h, -⟩
      · rw [h]
      · exact h.1
  have hN6 : A6.attests = false → NoAttesting A6 := by
    intro hf u hu ha
    obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
    have h6j : A6.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
    have hj5 : j < A5.s.tasks.length := by rw [← hlen6]; exact hj
    rw [← h6j] at ha
    have he := closeMoved_attesting (closeMoved_of_lastPass (hlp j).1) ha
    rw [he] at ha
    exact hN5 (hat6 ▸ hf) _ (Rows.getD_mem hj5) ha
  have hMid' := hMid hN6
  have hNX : (X.tasks.map (·.id)).Nodup := by rw [hMid'.ids, hids6]; exact hc5.1
  obtain ⟨hlenS, hallS, hrunS, hrowS⟩ := agentAvailable_frame X «at» A6.generation hNX hb hr hc
  rw [hS'] at hlenS hallS hrunS hrowS
  rcases hMid' with hMid | ⟨-, -, hNXa⟩
  rotate_left
  · -- no task attests after the acts inside the close, and the release makes none attest
    refine Or.inr fun u hu ha => ?_
    obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
    have hSj : S.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
    rw [← hSj] at ha
    rcases hallS j with h | h
    · have hjX : j < X.tasks.length := by rw [← hlenS]; exact hj
      rw [h] at ha
      exact hNXa _ (Rows.getD_mem hjX) ha
    · exact released_not_attesting h ha
  -- what the acts inside the close and the release leave of each task the last pass left
  have hXS : ∀ j, CloseMoved (A6.tasks.getD j default) (S.tasks.getD j default) := fun j => by
    refine (hMid.moved j).trans ?_
    rcases hallS j with h6 | h6
    · rw [h6]; exact Or.inl rfl
    · exact closeMoved_of_released h6
  refine Or.inl ⟨⟨hlenS.trans (hMid.length.trans hlen6), fun j => (closeMoved_of_lastPass (hlp j).1).trans (hXS j),
    fun j ha => ?_, hevS.trans (hMid.evidence.trans hev6), hatS.trans (hMid.attests.trans hat6),
    hliS.trans (hMid.lingers.trans hli6), hooS.trans (hMid.outOfWorkflow.trans hoo6),
    fun id p h => hrunS id p (hMid.runs id p (hrun6 id p h))⟩, fun j ha p r => ?_⟩
  · have he := closeMoved_attesting (hXS j) ha
    rw [he] at ha
    exact (hlp j).2 ha
  · -- the attesting task at `j` is the last pass's input's, and only it bears its id
    have hjS : j < S.tasks.length := by
      refine Classical.byContradiction fun hj => ?_
      rw [show S.tasks.getD j default = default by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]] at ha
      rcases ha with hp | ⟨hp, -⟩ <;> exact absurd hp (by decide)
    have hjX : j < X.tasks.length := by rw [← hlenS]; exact hjS
    have hSX : S.tasks.getD j default = X.tasks.getD j default := by
      rcases hallS j with h | h
      · exact h
      · exact absurd ha (released_not_attesting h)
    have haX : Attesting (X.tasks.getD j default) := hSX ▸ ha
    have hXA6 : X.tasks.getD j default = A6.tasks.getD j default := closeMoved_attesting (hMid.moved j) haX
    have haA6 : Attesting (A6.tasks.getD j default) := hXA6 ▸ haX
    have hA65 : A6.tasks.getD j default = A5.s.tasks.getD j default := by
      rcases (hlp j).1 with h | ⟨-, -, hs, hw⟩
      · exact h
      · exact absurd haA6 (not_attesting_of_running hs hw)
    have hidS : (S.tasks.getD j default).id = (X.tasks.getD j default).id := by rw [hSX]
    have honly : ∀ u ∈ X.tasks, u.id = (S.tasks.getD j default).id → u = X.tasks.getD j default := fun u hu he =>
      C5Frames.eq_of_ids_nodup hNX hu (Rows.getD_mem hjX) (he.trans hidS)
    have h1 := hrowS (S.tasks.getD j default).id (fun u hu he => by
      rw [honly u hu he]
      rintro ⟨hrun, hw⟩
      rcases haX with hp | ⟨-, hw'⟩
      · rw [hp] at hrun; exact absurd hrun passed_ne_running
      · rw [hw] at hw'; exact waitAgent_ne_attestation hw') p r
    have h2 := hMid.rows (S.tasks.getD j default).id (fun u hu he => by rw [honly u hu he]; exact haX) p r
    have hj5 : j < A5.s.tasks.length := by rw [← hlen6, ← hMid.length]; exact hjX
    have h3 := hrows6 j hj5 ((hlp j).2 haA6).1 p r
    rw [h1, h2, show (S.tasks.getD j default).id = (A5.s.tasks.getD j default).id by rw [hSX, hXA6, hA65], h3]

/-- The carried joins' task at each index, as `joinedTask` writes it. -/
theorem getD_map_joined (l : List Task) (j : Nat) :
    (l.map SettleKeeps.joinedTask).getD j default = SettleKeeps.joinedTask (l.getD j default) := by
  by_cases hj : j < l.length
  · simp [List.getD_eq_getElem?_getD, hj]
  · have hj' : (l.map SettleKeeps.joinedTask).length ≤ j := by rw [List.length_map]; exact Nat.le_of_not_gt hj
    have h1 : (l.map SettleKeeps.joinedTask).getD j default = default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none hj', Option.getD_none]
    have h2 : l.getD j default = default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]
    rw [h1, h2]
    unfold SettleKeeps.joinedTask
    rw [if_neg]
    intro h
    exact absurd h.1 (by decide)

/-- `clearHandoff` keeps the issue's generation. -/
theorem clearHandoff_generation (s : State) (i : Nat) : (clearHandoff s i).generation = s.generation := by
  unfold clearHandoff
  dsimp only
  split
  · rfl
  · split <;> rfl

/-- Each write inside the close keeps the issue's generation. -/
theorem closeWrite_generation {x s' : State} (h : CloseAct x (.write s')) : s'.generation = x.generation := by
  cases h with
  | runEnd => rfl
  | startRun => rfl
  | retroStart => rfl
  | retroRestart => rfl
  | snapshot => rfl
  | readyMove i =>
    unfold readyWrite moveWrite
    dsimp only
    repeat' split
    all_goals (try rw [clearHandoff_generation])
    all_goals rfl
  | readyJoin i =>
    unfold joinStart
    rw [clearHandoff_generation]
    rfl
  | moved => rfl
  | runStarted => rfl

/-- The engine's acts inside the close keep the issue's generation: a core event keeps it (`step_runs_sublist`), and so
does each write (`closeWrite_generation`). -/
theorem mid_generation {final : State → Prop} : ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step CloseAct final x P mid → (runActs step x mid).generation = x.generation
  | [], _, _, _ => rfl
  | .event e :: mid, x, P, h => by
    obtain ⟨-, -, -, hrest⟩ := h
    exact (mid_generation mid _ _ hrest).trans (step_runs_sublist x e).2
  | .write s' :: mid, x, P, h => by
    obtain ⟨hg, Q, R, -, -, -, -, hrest⟩ := h
    exact (mid_generation mid _ _ hrest).trans (closeWrite_generation hg)

/-- The engine's acts inside the close keep the invariant, ending with no start owed: a `SettleStart`
(`eventKeeps_settleStart`), a hand-off (`eventKeeps_awaitAgent`), or an engine write (`writeKeeps`). -/
theorem midActs_keep {final : State → Prop} : ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
    InvAt P x → ActsOK step CloseAct final x P mid → Inv (runActs step x mid)
  | [], x, P, h, hF => by
    obtain ⟨hP, -⟩ := hF
    subst hP
    exact h
  | .event e :: mid, x, P, h, hF => by
    obtain ⟨hg, hok, hid, hF⟩ := hF
    have hk : InvAt (pendAfter P e) (step x e).1 := by
      cases hg with
      | settleStart at_ p => exact ProgressSettle.eventKeeps_settleStart _ x P rfl h hok hid
      | handOff at_ start => exact ProgressEventsWhole.eventKeeps_awaitAgent _ x P rfl h hok hid
    exact midActs_keep mid _ _ hk hF
  | .write s' :: mid, x, P, h, hF => by
    obtain ⟨-, Q, R, hw, hc, hn, ho, hF⟩ := hF
    exact midActs_keep mid s' _ (writeKeeps x s' P Q R h hw hc hn ho) hF

/-- Acts that meet the contract on acts end where `final` holds. -/
theorem acts_final {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final : State → Prop} : ∀ (acts : List Act) (x : State) (P : List (String × Int64)),
      ActsOK stepFn guard final x P acts → final (runActs stepFn x acts)
  | [], _, _, h => h.2
  | .event e :: acts, x, P, h => acts_final acts _ _ h.2.2.2
  | .write s' :: acts, x, P, h => by
    obtain ⟨-, Q, R, -, -, -, -, hrest⟩ := h
    exact acts_final acts _ _ hrest

/-- **The state the close's `AgentAvailable` leaves keeps the invariant**, and the acts after it meet their contract: its
`Settle` (`eventKeeps_settle`), the engine's acts before it (`midActs_keep`), and the `AgentAvailable`
(`eventKeeps_agentAvailable`). -/
theorem avail_inv_step (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) :
    Inv (availOf step s «at» mid) ∧ ActsOK step AvailAct (fun _ => True) (availOf step s «at» mid) [] post := by
  have a1 := ProgressEventsWhole.eventKeeps_settle (NewSettle «at») s [] rfl hs (eventOK_settle s «at») hM.1
  rw [pendAfter_settle] at a1
  have hX := midActs_keep mid _ [] a1 hM.2
  obtain ⟨hid, hpost⟩ := acts_final mid _ [] hM.2
  have a3 := ProgressEventsWhole.eventKeeps_agentAvailable
    (NewAgentAvailable «at» (step s (NewSettle «at»)).1.generation) _ [] rfl hX (eventOK_agentAvailable _ _ _) hid
  rw [pendAfter_agentAvailable] at a3
  exact ⟨a3, hpost⟩

/-- **The close's result stands to the state its settle's last pass read** as `CloseRel` says, and keeps the rows of
each of its attesting tasks, or no task of it attests: the state the `AgentAvailable` leaves does (`availRel`), and the
acts after it keep every task (`post_keeps`, `closeRel_post`). -/
theorem closeRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) :
    (CloseRel (settleInput s «at»).s (closeFact step s «at» mid post) ∧
      ∀ j, Attesting ((closeFact step s «at» mid post).tasks.getD j default) → ∀ p r,
        rowOf (closeFact step s «at» mid post).rows ((closeFact step s «at» mid post).tasks.getD j default).id p r =
          rowOf (settleInput s «at»).s.rows ((closeFact step s «at» mid post).tasks.getD j default).id p r) ∨
      NoAttesting (closeFact step s «at» mid post) := by
  obtain ⟨hA, hpost⟩ := avail_inv_step s «at» mid post hs hM
  exact closeRel_post (nodup_of_inv hA) (availRel s «at» mid post hs hA hM) (post_keeps _ post _ [] hpost)

/-- **The close's result stands to the settle's fixpoint** (`settleFix`, a fixpoint of the rerun of the done attesters
and of the settle's pass) as `FixRel` says: the run end and the release keep every task and the carried joins write
only `joinUnqueued` (`settleInput_fix`), then the close reads as `closeRel` says. Or no task of it attests. -/
theorem fixRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) :
    FixRel (settleFix s «at») (closeFact step s «at» mid post) ∨ NoAttesting (closeFact step s «at» mid post) := by
  rcases closeRel s «at» mid post hs hM with ⟨hR, hrows⟩ | hno
  · obtain ⟨ht, hrw, hev, hat, hli, hoo⟩ := settleInput_fix s «at» hs hM.1
    have hmZA : ∀ j, CloseMoved ((settleFix s «at»).s.tasks.getD j default)
        ((settleInput s «at»).s.tasks.getD j default) := fun j => by
      rw [ht, getD_map_joined]
      exact closeMoved_joined _
    exact Or.inl ⟨hR.length.trans (by rw [ht, List.length_map]), fun j => (hmZA j).trans (hR.moved j),
      hR.evidence.trans hev, hR.attests.trans hat, hR.lingers.trans hli, hR.outOfWorkflow.trans hoo,
      fun j ha p r => (hrows j ha p r).trans (by rw [hrw]), settleFix_contract s «at» hs.1.1,
      settleFix_rerun s «at» hs.1.1.1, settleFix_fixpoint s «at» hs.1.1.1⟩
  · exact Or.inr hno

/-- `HeldBlocked` reads the tasks, the held starts, the running steps, the generation and the issue's architect alone
(ported from G1On10082's copy, `origin/infra-6532/g1-on-head` 124b950f). -/
theorem heldBlocked_congr {a b : State} (ht : b.tasks = a.tasks) (hw : b.agentWaiters = a.agentWaiters)
    (hr : b.runningAgents = a.runningAgents) (hk : b.runningAgentsKnown = a.runningAgentsKnown)
    (hg : b.generation = a.generation) (ho : b.ownArchitect = a.ownArchitect) (h : HeldBlocked a) :
    HeldBlocked b := by
  have hv : ∀ w, invalidAgentWait b w = invalidAgentWait a w := Release.invalidAgentWait_congr hg ht ho
  have hid : ∀ i, heldIdentity b i = heldIdentity a i := fun i => by
    unfold heldIdentity startIdentity
    rw [ht, hw, hr, hk]
  intro t htm hs hwt i hH
  have hH' : HeldStart a t i := by
    unfold HeldStart at hH ⊢
    rw [hw, hg, hv] at hH
    exact hH
  rcases h t (ht ▸ htm) hs hwt i hH' with ⟨x, hx⟩ | ⟨j, hj⟩
  · refine Or.inl ⟨x, ?_⟩
    unfold OccupantHolds at hx ⊢
    rw [hr, hw, hid]
    exact hx
  · refine Or.inr ⟨j, ?_⟩
    unfold EarlierHolds at hj ⊢
    rw [hw, hg, hv, ht, hid]
    exact hj

/-- **The acts after the close's `AgentAvailable` keep `HeldBlocked`** (`AvailAct`: a run's end or start, which write
the open runs, the runs, the entries and the rows alone, or a `SettleStart`, which writes the open runs, the owes and the
effect counter alone, `endOverRuns_eq`). Ported from G1On10082's copy (`origin/infra-6532/g1-on-head` 124b950f). -/
theorem post_heldBlocked {final : State → Prop} : ∀ (post : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step AvailAct final x P post → HeldBlocked x → HeldBlocked (runActs step x post)
  | [], _, _, _, h => h
  | .event e :: post, x, P, hA, h => by
    obtain ⟨hg, -, -, hrest⟩ := hA
    refine post_heldBlocked post _ _ hrest ?_
    cases hg with
    | settleStart at_ p =>
      show HeldBlocked (step x (NewSettleStartAgain at_ p.task p.place p.entry p.role)).1
      rw [ProgressSettle.step_settleStart (rfl : (NewSettleStartAgain at_ p.task p.place p.entry p.role).kind =
        EventSettleStart)]
      show HeldBlocked (endOverRuns { s := x, effects := [], «at» := _ } (some _)).s
      rw [ProgressSettle.endOverRuns_eq]
      exact heldBlocked_congr rfl rfl rfl rfl rfl rfl h
  | .write s' :: post, x, P, hA, h => by
    obtain ⟨hg, Q, R, -, -, -, -, hrest⟩ := hA
    refine post_heldBlocked post _ _ hrest ?_
    cases hg with
    | runEnd r => exact heldBlocked_congr rfl rfl rfl rfl rfl rfl h
    | startRun r => exact heldBlocked_congr rfl rfl rfl rfl rfl rfl h
    | retroStart r => exact heldBlocked_congr rfl rfl rfl rfl rfl rfl h
    | retroRestart r => exact heldBlocked_congr rfl rfl rfl rfl rfl rfl h

/-- **No held start's agent is free at the close's end** (Main's decision of 2026-12-19): the close's `AgentAvailable`
reads a state that keeps the invariant (`midActs_keep`), at its generation (the acts before it keep the generation,
`mid_generation`), and leaves every held start blocked (`agentAvailable_blocked`); the acts after it keep that
(`post_heldBlocked`). -/
theorem close_heldBlocked (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hM : CloseOK step «at» mid post s) : HeldBlocked (closeFact step s «at» mid post) := by
  have a1 := ProgressEventsWhole.eventKeeps_settle (NewSettle «at») s [] rfl hs (eventOK_settle s «at») hM.1
  rw [pendAfter_settle] at a1
  have hX := midActs_keep mid _ [] a1 hM.2
  have hg := mid_generation mid _ [] hM.2
  obtain ⟨-, hpost⟩ := acts_final mid _ [] hM.2
  rw [step_settle] at hX hg hpost
  rw [step_agentAvailable, ← hg] at hpost
  rw [closeFact_eq, ← hg]
  exact post_heldBlocked post _ [] hpost (agentAvailable_blocked _ «at» hX)

/-- **The close of a fact leaves a next move for each open task**, outside the excluded configurations of its result:
`CloseProgress step` (`ProgressWhole.lean`) with `Kept` and `Excluded` of the result as hypotheses. The settle's
fixpoint, with the rerun of the done attesters first in each pass, and its rejoins, returns and re-entries leave no
finish, no rejoin, no rerun, no review to enter again and no move owed (`fix_rule`, `rerun_back`, read through
`fixRel`); every pass of the result records a read head (`Kept.passReadHead`); no held start's agent is free
(`close_heldBlocked`). -/
theorem close_progress (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hS : Inv (closeFact step s «at» mid post)) (hM : CloseOK step «at» mid post s)
    (hK : Kept (closeFact step s «at» mid post)) (hX : Excluded (closeFact step s «at» mid post))
    (hR : ∀ t ∈ (closeFact step s «at» mid post).tasks, ∀ n,
      NoticeOwed (closeFact step s «at» mid post) t n → reaches n) :
    Progressing reaches (closeFact step s «at» mid post) := by
  refine progressing_of_settled reaches _ hS hX.mergeAtClosedPull ?_ hR (close_heldBlocked s «at» mid post hs hM)
  rcases closeRel s «at» mid post hs hM with ⟨hRel, -⟩ | hno
  · rcases fixRel s «at» mid post hs hM with hF | hno
    · exact attestSettled_of_rel hS hK.passReadHead hK.passedNoMerge hX hRel hF
    · exact fun t ht _ ha => absurd ha (hno t ht)
  · exact fun t ht _ ha => absurd ha (hno t ht)

/-- `CloseProgress stepFn` (`ProgressWhole.lean`), with `Kept` and the exclusions of the close's result added. -/
def CloseProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (closeFact stepFn s «at» mid post) → CloseOK stepFn «at» mid post s →
    Kept (closeFact stepFn s «at» mid post) → Excluded (closeFact stepFn s «at» mid post) →
    (∀ t ∈ (closeFact stepFn s «at» mid post).tasks, ∀ n,
      NoticeOwed (closeFact stepFn s «at» mid post) t n → reaches n) →
    Progressing reaches (closeFact stepFn s «at» mid post)

theorem closeProgressExcluded_step : CloseProgressExcluded step :=
  fun reaches s «at» mid post hs hS hM hK hX hR => close_progress reaches s «at» mid post hs hS hM hK hX hR

/-- `CloseProgress step` holds wherever the close's result keeps `Kept` and holds none of the excluded configurations. -/
theorem closeProgress_of_excluded (h : ∀ (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (closeFact step s «at» mid post) → CloseOK step «at» mid post s →
      Kept (closeFact step s «at» mid post) ∧ Excluded (closeFact step s «at» mid post)) :
    CloseProgress step :=
  fun reaches s «at» mid post hs hS hM hR =>
    close_progress reaches s «at» mid post hs hS hM (h s «at» mid post hs hS hM).1
      (h s «at» mid post hs hS hM).2 hR

/-- info: 'ProgressLine.Workflow.Progress.Close.close_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_progress
/-- info: 'ProgressLine.Workflow.Progress.Close.closeProgressExcluded_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeProgressExcluded_step
/-- info: 'ProgressLine.Workflow.Progress.Close.closeProgress_of_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeProgress_of_excluded
/-- info: 'ProgressLine.Workflow.Progress.Close.closeRel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeRel
/-- info: 'ProgressLine.Workflow.Progress.Close.availRel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms availRel
/-- info: 'ProgressLine.Workflow.Progress.Close.fixRel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixRel
/-- info: 'ProgressLine.Workflow.Progress.Close.close_heldBlocked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_heldBlocked
/-- info: 'ProgressLine.Workflow.Progress.Close.mid_generation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mid_generation
/-- info: 'ProgressLine.Workflow.Progress.Close.midActs_keep' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms midActs_keep
/-- info: 'ProgressLine.Workflow.Progress.Close.avail_inv_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms avail_inv_step
/-- info: 'ProgressLine.Workflow.Progress.Close.post_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms post_keeps
/-- info: 'ProgressLine.Workflow.Progress.Close.post_heldBlocked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms post_heldBlocked
/-- info: 'ProgressLine.Workflow.Progress.Close.closeRel_post' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeRel_post

end Close
end Progress
end Workflow

end ProgressLine
