import Cores.Workflow.ProgressCloseSettle
import Cores.Workflow.ProgressCloseAvail
import Cores.Workflow.ProgressWhole
import Cores.Workflow.ProgressKept
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.ProgressWrites
import Cores.Workflow.ProgressHeldBlocked
import Cores.Workflow.ProgressCloseVerifying

/-!
# The close of a fact leaves a next move for each open task (INFRA-6532)

`closeProgress_step` is `CloseProgressKept step`: the close's part of guarantee 1 stated in full, `CloseProgress step`
(`ProgressWhole.lean`) where the close's result keeps `Kept` (`ProgressKept.lean`), with no exclusion. The proof splits
on each stall the copy leaves (`ProgressClose.lean`), on the close's result, one predicate each (`Excluded`'s
fields).
Each stall branch is a `sorry` commented with its classification row, its after-cutover pull request and the control
that reaches it (`Workflow.Progress.Stalls`, `ProgressStalls.lean` and `ProgressStallsReview.lean`); the gap's branches
name the invariant `SelfCovered`. The last branch is the reading `close_progress`. The close-shaped counterexamples of the
stalls are `Close.Cx.CloseCx` (`ProgressCloseCx.lean`, `ProgressCloseCx2.lean`, `ProgressCloseCx3.lean`: `Inv` before and
after, `CloseOK`, `Kept` of the result, the stall, and no `Progressing`), and `Close.Cx.factKeepsProgress_false`
refutes `FactKeepsProgress step`.

The reading: the close is the settle of the attestations (its pass repeated until a pass changes nothing, `settleFix`,
so one more pass changes nothing of it: `settleFix_fixpoint`), the run end, the
release of tasks held for their children, the carried joins, the settle's last pass (`returnLacking`), then the
engine's acts before the `AgentAvailable` (`mid`: the end of the settle's apply and the hand-offs it queued), the
release of the agents, then the engine's acts after it (`post`: that apply's end and its hand-offs; `closeFact_eq`).
From an input that keeps the invariant the run end and the release keep every task (`release_none`), and the carried
joins write only a task's `joinUnqueued` (`settleInput_fix`). Where no task verifies, the last pass returns, rejoins or
keeps each task (it keeps a task of its rejoin case that stalls at its merge's gate, tells the stall and asks any due
forward read); while one does, it keeps each task or holds one it would return or rejoin for that verifying, and tells
nothing (`returnLacking_tasks_verifying`). It keeps the generation, and writes the rows of the tasks it returns alone
(`returnLacking_tasks`); each act of the engine inside the close keeps
each task, moves a running one to a state that is neither passed nor waiting for its attestation, of the same view, or
writes the gate snapshot of a task waiting for its join (`MidMoved`), and writes the rows of no attesting task
(`closeAct_keeps`: a run's end or start, a `SettleStart`, the snapshot and the move time write no task; the join
carrier's capture of the gate's inputs writes a waiting task's gate snapshot and the joined head it captures; the start
of a task that has not started puts it at place 1, waiting for nothing or for its join; the clear of a handoff writes
the rows of a running task alone; a merge forward writes a running task's pull request; a hand-off (`awaitAgent`), whose
task waits for nothing or its agent (`StartMatches`), changes nothing, enters the task from its held start, or holds it
in a wait for its agent; the two holds leave no state the contract on acts admits); the release keeps each task or
releases it from its wait for its agent, and writes that task's rows alone (`agentAvailable_midKeeps`). All keep the
fields the attestation's readers read, whether the issue is out of the workflow, and every run (`returnLacking_keeps`,
`MidKeeps`), and no act makes a wait for a verifying (`MidKeeps.holds`). A task waiting for its join runs on the close's
result (`Carried`), so a capture is a move the close makes (`MidMoved.close`). So the close's result stands to the last
pass's input as `CloseRel` says (`closeRel`) and to the settle's stepping as `FixRel` says (`fixRel`), every wait for a
verifying it leaves has a task that verifies (`close_verifying`), its attesting tasks are settled
(`attestSettled_of_rel`), and every open task has a next move (`progressing_of_settled`).

`ProgressCloseActs.lean` is the control that the acts before the `AgentAvailable` change the release: the same state and
time give a held start released with no acts (`no_acts_release`); with Go's acts (LEGION's fix of the held start, main's
order) the engine's start of a ready task of the same agent is handed off before the release, queued behind the held
start, and the release starts the held start (`acts_hold`, `acts_release`, `acts_held_move`); in the order before the
fix the release runs while the ready task holds the agent, and neither starts in the fact (`regression_hold`).
-/

namespace Workflow
namespace Progress
namespace Close

/-- What the settle's last pass leaves of a task it read: as it was, or, where it ran or passed, of the same view
running and not waiting for its attestation, or, while a task verifies, a task the verifying guard holds waiting for
that verifying (`verifyingHeld`). -/
def LastPassMoved (x y : Task) : Prop :=
  y = x ∨ (SameView x y ∧ (x.state = TaskRunning ∨ x.state = TaskPassed) ∧ y.state = TaskRunning ∧
    y.wait ≠ WaitAttestation) ∨ (holdable x = true ∧ y = { x with wait := WaitVerifying })

theorem not_attesting_of_running {y : Task} (hs : y.state = TaskRunning) (hw : y.wait ≠ WaitAttestation) :
    ¬ Attesting y := by
  rintro (hp | ⟨-, hw'⟩)
  · rw [hp] at hs; exact absurd hs passed_ne_running
  · exact hw hw'

theorem released_view {x y : Task} (h : Released x y) : SameView x y ∧
    ((y.state = TaskRunning ∧ y.wait ≠ WaitAttestation) ∨ (y.state = TaskVerifying ∧ merges y = true)) := by
  obtain ⟨hs, -, ⟨r, rfl⟩ | ⟨r, rfl, hm⟩⟩ := h
  · exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl ⟨hs, empty_ne_attestation⟩⟩
  · refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inr ⟨rfl, ?_⟩⟩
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

theorem closeLeaves_of_lastPass {x y : Task} (h : LastPassMoved x y) : CloseLeaves x y := by
  rcases h with h | ⟨hv, hx, hs, hw⟩ | h
  · exact Or.inl (Or.inl h)
  · exact Or.inl (Or.inr ⟨hv, hx, Or.inl ⟨hs, hw⟩⟩)
  · exact Or.inr h

theorem closeMoved_of_released {x y : Task} (h : Released x y) : CloseMoved x y := by
  obtain ⟨hv, hst⟩ := released_view h
  refine Or.inr ⟨hv, Or.inl h.1, ?_⟩
  rcases hst with h | h
  · exact Or.inl h
  · exact Or.inr (Or.inr h)

/-- What an act inside the close leaves of a task: moved as the close moves it (`CloseMoved`), or, where the join
carrier captures the gate's inputs of a task that waits for its join (`CloseAct.captureGateJoin`), of the same view and
state, still waiting for its join, with the gate snapshot it captured. A task that waits for its join runs (`Carried`),
so on a state that keeps the invariant that is a move the close makes too (`MidMoved.close`). -/
def MidMoved (x y : Task) : Prop :=
  CloseMoved x y ∨ (SameView x y ∧ y.state = x.state ∧ y.wait = WaitJoin)

theorem MidMoved.refl (x : Task) : MidMoved x x := Or.inl (Or.inl rfl)

theorem MidMoved.view {x y : Task} (h : MidMoved x y) : SameView x y := by
  rcases h with h | ⟨v, -, -⟩
  · exact h.view
  · exact v

/-- An attesting task an act leaves was attesting: a capture keeps the task's state and leaves it waiting for its join. -/
theorem MidMoved.attesting {x y : Task} (h : MidMoved x y) (ha : Attesting y) : Attesting x := by
  rcases h with h | ⟨-, hs, hw⟩
  · rw [← closeMoved_attesting h ha]; exact ha
  · rcases ha with hp | ⟨-, hw'⟩
    · exact Or.inl (hs.symm.trans hp)
    · rw [hw] at hw'; exact absurd hw' waitJoin_ne_attestation

/-- `MidMoved` composes: a capture after a move leaves the moved state, now waiting for a join; a move after a capture
moves from the captured task's state, which is the task's. -/
theorem MidMoved.trans {x y z : Task} (h1 : MidMoved x y) (h2 : MidMoved y z) : MidMoved x z := by
  rcases h1 with h1 | ⟨v1, s1, w1⟩
  · rcases h2 with h2 | ⟨v2, s2, w2⟩
    · exact Or.inl (h1.trans h2)
    · rcases h1 with rfl | ⟨v1, hx1, hs1⟩
      · exact Or.inr ⟨v2, s2, w2⟩
      · refine Or.inl (Or.inr ⟨v1.trans v2, hx1, ?_⟩)
        rcases hs1 with ⟨hr, -⟩ | ha | ⟨hv, hm⟩
        · exact Or.inl ⟨s2.trans hr, by rw [w2]; exact waitJoin_ne_attestation⟩
        · exact Or.inr (Or.inl (s2.trans ha))
        · refine Or.inr (Or.inr ⟨s2.trans hv, ?_⟩)
          unfold merges at hm ⊢
          rw [v2.2.1]
          exact hm
  · rcases h2 with h2 | ⟨v2, s2, w2⟩
    · rcases h2 with rfl | ⟨v2, hx2, hs2⟩
      · exact Or.inr ⟨v1, s1, w1⟩
      · refine Or.inl (Or.inr ⟨v1.trans v2, ?_, hs2⟩)
        rw [← s1]
        exact hx2
    · exact Or.inr ⟨v1.trans v2, s2.trans s1, w2⟩

/-- Where a task waiting for its join runs, what an act leaves of a task is a move the close makes. -/
theorem MidMoved.close {x y : Task} (h : MidMoved x y) (hr : y.wait = WaitJoin → y.state = TaskRunning) :
    CloseMoved x y := by
  rcases h with h | ⟨v, hs, hw⟩
  · exact h
  · have hy := hr hw
    exact Or.inr ⟨v, Or.inl (hs.symm.trans hy), Or.inl ⟨hy, by rw [hw]; exact waitJoin_ne_attestation⟩⟩

/-- The tasks of a write of one index with a task an act leaves of the one there. -/
theorem midMoved_set {l : List Task} {k : Nat} {T : Task} (h : MidMoved (l.getD k default) T) :
    (l.set k T).length = l.length ∧ ∀ j, MidMoved (l.getD j default) ((l.set k T).getD j default) := by
  refine ⟨List.length_set .., fun j => ?_⟩
  by_cases hj : k = j
  · subst hj
    by_cases hk : k < l.length
    · rw [show (l.set k T).getD k default = T by simp [List.getD_eq_getElem?_getD, hk]]
      exact h
    · rw [show (l.set k T).getD k default = l.getD k default by
        simp [List.getD_eq_getElem?_getD, hk]]
      exact MidMoved.refl _
  · rw [show (l.set k T).getD j default = l.getD j default by
      simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne hj]]
    exact MidMoved.refl _

/-! ## The engine's acts inside the close -/

/-- What the engine's acts inside the close keep: the number of tasks, each task as it was, moved, or with its gate's
inputs captured while it waits for its join (`MidMoved`), the fields the attestation's readers read, whether the issue
is out of the workflow, every run, the rows of an id that only attesting tasks bear, the tree's holds, and the
generation; and no act makes a wait for a verifying. -/
structure MidKeeps (x y : State) : Prop where
  length : y.tasks.length = x.tasks.length
  moved : ∀ j, MidMoved (x.tasks.getD j default) (y.tasks.getD j default)
  evidence : y.evidence = x.evidence
  attests : y.attests = x.attests
  lingers : y.lingers = x.lingers
  outOfWorkflow : y.outOfWorkflow = x.outOfWorkflow
  runs : RunsHeld x.runs y.runs
  rows : ∀ id, (∀ u ∈ y.tasks, u.id = id → Attesting u) → ∀ p r, rowOf y.rows id p r = rowOf x.rows id p r
  beneath : y.beneath = x.beneath
  resting : y.resting = x.resting
  openChildren : y.openChildren = x.openChildren
  generation : y.generation = x.generation
  holds : ∀ j, (y.tasks.getD j default).wait = WaitVerifying → (x.tasks.getD j default).wait = WaitVerifying

theorem MidKeeps.refl (x : State) : MidKeeps x x :=
  ⟨rfl, fun _ => MidMoved.refl _, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
    fun _ h => h⟩

theorem MidKeeps.trans {x y z : State} (h1 : MidKeeps x y) (h2 : MidKeeps y z) : MidKeeps x z := by
  refine ⟨h2.length.trans h1.length, fun j => (h1.moved j).trans (h2.moved j), h2.evidence.trans h1.evidence,
    h2.attests.trans h1.attests, h2.lingers.trans h1.lingers, h2.outOfWorkflow.trans h1.outOfWorkflow,
    h1.runs.trans h2.runs, fun id hid p r => (h2.rows id hid p r).trans (h1.rows id (fun u hu he => ?_) p r),
    h2.beneath.trans h1.beneath, h2.resting.trans h1.resting, h2.openChildren.trans h1.openChildren,
    h2.generation.trans h1.generation, fun j h => h1.holds j (h2.holds j h)⟩
  obtain ⟨j, hj, hju⟩ := List.getElem_of_mem hu
  have hyj : y.tasks.getD j default = u := by simp [List.getD_eq_getElem?_getD, hj, hju]
  have hzj : j < z.tasks.length := by rw [h2.length]; exact hj
  have hmv := h2.moved j
  rw [hyj] at hmv
  have hza : Attesting (z.tasks.getD j default) :=
    hid _ (Rows.getD_mem hzj) (by rw [hmv.view.1]; exact he)
  exact hmv.attesting hza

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

/-- A write of one index with a task that waits for a verifying only where the task there did makes no new wait for a
verifying. -/
theorem holds_set {l : List Task} {k : Nat} {T : Task}
    (h : T.wait = WaitVerifying → (l.getD k default).wait = WaitVerifying) :
    ∀ j, ((l.set k T).getD j default).wait = WaitVerifying → (l.getD j default).wait = WaitVerifying := by
  intro j hj
  by_cases hkj : k = j
  · subst hkj
    by_cases hk : k < l.length
    · rw [show (l.set k T).getD k default = T by simp [List.getD_eq_getElem?_getD, hk]] at hj
      exact h hj
    · rwa [show (l.set k T).getD k default = l.getD k default by simp [List.getD_eq_getElem?_getD, hk]] at hj
  · rwa [show (l.set k T).getD j default = l.getD j default by
      simp [List.getD_eq_getElem?_getD, List.getElem?_set_ne hkj]] at hj

/-- The fields of a stepping from `x` that `Fields` keeps, as `MidKeeps` reads them. -/
theorem midKeeps_of_fields {x : State} {at_ : Core.Time} {y : Stepping} (hF : Fields { s := x, effects := [], «at» := at_ } y)
    (hl : y.s.tasks.length = x.tasks.length)
    (ht : ∀ j, CloseMoved (x.tasks.getD j default) (y.s.tasks.getD j default))
    (hr : ∀ id, (∀ u ∈ y.s.tasks, u.id = id → Attesting u) → ∀ p r, rowOf y.s.rows id p r = rowOf x.rows id p r)
    (hh : ∀ j, (y.s.tasks.getD j default).wait = WaitVerifying → (x.tasks.getD j default).wait = WaitVerifying) :
    MidKeeps x y.s :=
  ⟨hl, fun j => Or.inl (ht j), hF.2.2.1, hF.1, hF.2.1, hF.2.2.2.2.2.2.2.2.1, hF.2.2.2.2.2.2.2.2.2.2, hr, hF.2.2.2.1,
    hF.2.2.2.2.1, hF.2.2.2.2.2.1, hF.2.2.2.2.2.2.1, hh⟩

/-- Two lists of rows that agree at each index, but where neither row is of the task `id`, give the same row of `id`. -/
theorem rowOf_pointwise {id : String} (p : Int64) (r : String) :
    ∀ (l l' : List Row), l'.length = l.length →
      (∀ k, k < l'.length → l'.getD k default = l.getD k default ∨
        ((l.getD k default).task ≠ id ∧ (l'.getD k default).task ≠ id)) →
      rowOf l' id p r = rowOf l id p r
  | [], [], _, _ => rfl
  | [], _ :: _, h, _ => by simp at h
  | _ :: _, [], h, _ => by simp at h
  | x :: xs, y :: ys, hlen, h => by
    rw [rowOf_cons, rowOf_cons, rowOf_pointwise p r xs ys (by simpa using hlen) fun k hk => by
      simpa using h (k + 1) (by simpa using hk)]
    rcases h 0 (by simp) with he | ⟨hx, hy⟩
    · simp only [List.getD_cons_zero] at he
      rw [he]
    · simp only [List.getD_cons_zero] at hx hy
      have h1 : (x.task == id) = false := by simpa using hx
      have h2 : (y.task == id) = false := by simpa using hy
      simp [h1, h2]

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
    exact midKeeps_of_fields hF hl hm (hrows _ hl hm hre) fun j hj => by rw [ht] at hj; exact hj
  · have hi : (taskIndex y.tasks (y.tasks.getD ti default).id).1 = ti := by rw [hidx]
    have hmv : CloseMoved (y.tasks.getD ti default) { y.tasks.getD ti default with state := TaskVerifying } :=
      Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hrun, Or.inr (Or.inr ⟨rfl, hmerge hph⟩)⟩
    obtain ⟨h1, h2⟩ := moved_set hmv
    have hl : (enterReady { s := y, effects := [], «at» := at_ } (y.tasks.getD ti default) stp claim mb c reason default
        true failed).s.tasks.length = y.tasks.length := by
      rw [ht]; unfold putTask; rw [hi]; exact h1
    have hm : ∀ j, CloseMoved (y.tasks.getD j default) ((enterReady { s := y, effects := [], «at» := at_ }
        (y.tasks.getD ti default) stp claim mb c reason default true failed).s.tasks.getD j default) := fun j => by
      rw [ht]; unfold putTask; rw [hi]; exact h2 j
    exact midKeeps_of_fields hF hl hm (hrows _ hl hm hre) fun j hj => by
      rw [ht] at hj; unfold putTask at hj; rw [hi] at hj
      exact holds_set (l := y.tasks) (k := ti) (T := { y.tasks.getD ti default with state := TaskVerifying })
        (fun h => h) j hj

/-- **What an act inside the close keeps**: a run's end or start, a `SettleStart` (`endOverRuns`: open runs, owes and
the effect counter alone), the snapshot and the move time write no task; the join carrier's capture of the gate's
inputs (`CloseAct.captureGateJoin`) writes the gate snapshot of a task that waits for its join and its joined head,
which it captures as it stands, so the task keeps its view, its state and its wait (`MidMoved`); the start of a task
that has not started puts it at its first step, running, waiting for nothing or for its join; the clear of a handoff
writes the rows of a running task that does not attest alone; a merge forward writes a running task's pull request; a
hand-off (`awaitAgent`) changes nothing, enters the task from its held start (verifying where the step takes the
merge), or holds it in a wait for its agent. A hand-off's task runs (`AwaitAgentRepeat.Takes`) and waits for nothing or
for its agent, at a step that is no merge (`StartMatches`, the event's contract), so it does not attest, and the rows it
writes are its own. The stop of a lost role and the hold of a start on the issue's children leave a hold, which the
contract on acts refuses (`hn`). -/
theorem closeAct_keeps {x : State} {a : Act} (h : CloseAct x a) (hok : ∀ e, a = .event e → EventOK x e)
    (hn : ∀ s', a = .write s' → NoHolds s') : MidKeeps x (applyAct step x a) := by
  cases h with
  | runEnd r =>
    exact ⟨rfl, fun _ => MidMoved.refl _, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      fun _ h => h⟩
  | startRun r =>
    exact ⟨rfl, fun _ => MidMoved.refl _, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      fun _ h => h⟩
  | snapshot ra =>
    exact ⟨rfl, fun _ => MidMoved.refl _, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      fun _ h => h⟩
  | captureGateJoin i head snapshot hw hh _ _ =>
    -- the capture writes the gate snapshot and the joined head it reads, of a task that waits for its join; it keeps
    -- the task's wait, so it makes no wait for a verifying
    have hm : MidMoved (x.tasks.getD i default) (capturedGateTask (x.tasks.getD i default) head snapshot) :=
      Or.inr ⟨⟨rfl, rfl, rfl, rfl, hh.symm, rfl, rfl, rfl, rfl, rfl⟩, rfl, hw⟩
    obtain ⟨h1, h2⟩ := midMoved_set hm
    exact ⟨h1, h2, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      holds_set (l := x.tasks) (k := i) (T := capturedGateTask (x.tasks.getD i default) head snapshot) (fun h => h)⟩
  | moved m =>
    exact ⟨rfl, fun _ => MidMoved.refl _, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      fun _ h => h⟩
  | settleStart at_ p =>
    show MidKeeps x (step x (NewSettleStartAgain at_ p.task p.place p.entry p.role)).1
    rw [ProgressSettle.step_settleStart (rfl : (NewSettleStartAgain at_ p.task p.place p.entry p.role).kind =
      EventSettleStart)]
    show MidKeeps x (endOverRuns { s := x, effects := [], «at» := _ } (some _)).s
    rw [ProgressSettle.endOverRuns_eq]
    exact ⟨rfl, fun _ => MidMoved.refl _, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      fun _ h => h⟩
  | readyMove i hi hu _ =>
    have hm : CloseMoved (x.tasks.getD i default) { x.tasks.getD i default with «at» := 1 } :=
      Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hu.1,
        Or.inl ⟨hu.1, fun h => empty_ne_attestation (hu.2.1.symm.trans h)⟩⟩
    obtain ⟨h1, h2⟩ := moved_set hm
    exact ⟨h1, fun j => Or.inl (h2 j), rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      holds_set (l := x.tasks) (k := i) (T := { x.tasks.getD i default with «at» := 1 }) (fun h => h)⟩
  | readyJoin i hi hu _ _ =>
    have hm : CloseMoved (x.tasks.getD i default) (joinWaiting (x.tasks.getD i default)) :=
      Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hu.1,
        Or.inl ⟨hu.1, waitJoin_ne_attestation⟩⟩
    obtain ⟨h1, h2⟩ := moved_set hm
    exact ⟨h1, fun j => Or.inl (h2 j), rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      holds_set (l := x.tasks) (k := i) (T := joinWaiting (x.tasks.getD i default))
        (fun h => absurd (show WaitJoin = WaitVerifying from h) (by decide))⟩
  | clearHandoff i rows linked hi hr hw hc =>
    refine ⟨rfl, fun _ => MidMoved.refl _, rfl, rfl, rfl, rfl, RunsHeld.refl _, fun id hid p r => ?_, rfl, rfl, rfl,
      rfl, fun _ h => h⟩
    show rowOf rows id p r = rowOf x.rows id p r
    have hne : (x.tasks.getD i default).id ≠ id := fun he =>
      not_attesting_of_running hr hw (hid _ (Rows.getD_mem hi) he)
    obtain ⟨hlen, hpt, -⟩ := hc
    refine rowOf_pointwise p r _ _ hlen fun k hk => ?_
    rcases hpt k hk with h | ⟨ht, h⟩
    · exact Or.inl h
    · refine Or.inr ⟨fun h' => hne (ht.symm.trans h'), fun h' => hne (ht.symm.trans ?_)⟩
      rw [h] at h'
      exact h'
  | mergeForward i pm tm hi hr hw =>
    have hm : CloseMoved (x.tasks.getD i default) { (x.tasks.getD i default) with pullMergeForward := tm } :=
      Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hr, Or.inl ⟨hr, hw⟩⟩
    obtain ⟨h1, h2⟩ := moved_set hm
    exact ⟨h1, fun j => Or.inl (h2 j), rfl, rfl, rfl, rfl, RunsHeld.refl _, fun _ _ _ _ => rfl, rfl, rfl, rfl, rfl,
      holds_set (l := x.tasks) (k := i) (T := { (x.tasks.getD i default) with pullMergeForward := tm })
        (fun h => h)⟩
  | stop i hi _ => exact absurd (hn _ rfl) (Writes.not_noHolds_of_mem (Writes.mem_withTask hi) (Or.inl rfl))
  | childrenHold i cw since mf hi _ =>
    exact absurd (hn _ rfl) (Writes.not_noHolds_of_mem (s := childrenHeld x i cw since mf) (Writes.mem_withTask hi)
      (Or.inr (Or.inr rfl)))
  | handOff at_ start =>
    have hS : StartMatches x start := (hok _ rfl).1 rfl
    show MidKeeps x (step x (NewAwaitAgent at_ start)).1
    rw [step_awaitAgent_eq (rfl : (NewAwaitAgent at_ start).kind = EventAwaitAgent)]
    show MidKeeps x (awaitAgent x at_ start).1
    rcases AwaitAgentRepeat.awaitAgent_cases x at_ start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩
    · rw [h]; exact MidKeeps.refl x
    · rw [h]
      unfold AwaitAgentRepeat.owes
      have hti : ti < x.tasks.length := by
        have h := SettleFrame.taskIndex_bound (show (taskIndex x.tasks start.task).2 = true by rw [hT.1])
        rw [hT.1] at h
        exact h
      have hidx := takes_index hT
      have hid : (x.tasks.getD ti default).id = start.task := by
        have h := SettleFrame.taskIndex_found (show (taskIndex x.tasks start.task).2 = true by rw [hT.1])
        rw [hT.1] at h
        exact h
      have hwt := (hS.2 _ (Rows.getD_mem hti) hid hT.2.2.1).2.1
      have hnat : ¬ Attesting (x.tasks.getD ti default) := by
        rcases hwt with hw | hw
        · exact not_attesting_of_running hT.2.2.2.1 (by rw [hw]; exact empty_ne_attestation)
        · exact not_attesting_of_running hT.2.2.2.1 (by rw [hw]; exact waitAgent_ne_attestation)
      have hmerge : stp.phase = Merging → merges (x.tasks.getD ti default) = true := fun hph =>
        absurd (hT.2.2.2.2.2.1.symm.trans hph) hS.1
      exact enterAgent_keeps hti rfl hidx hT.2.2.2.1 hnat hmerge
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
        Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hT.2.2.2.1,
          Or.inl ⟨hT.2.2.2.1, waitAgent_ne_attestation⟩⟩
      obtain ⟨h1, h2⟩ := moved_set hm
      refine midKeeps_of_fields hF ?_ ?_ (fun _ _ p r => by rw [rows_waitAgent, hqr]) ?_
      · rw [htk, hidx, hqt]; exact h1
      · intro j; rw [htk, hidx, hqt]; exact h2 j
      · intro j hj
        rw [htk, hidx, hqt] at hj
        exact holds_set (fun h => absurd (show WaitAgent = WaitVerifying from h) (by decide)) j hj

/-- Acts that meet the contract on acts end where `final` holds. -/
theorem acts_final {stepFn : State → Event → State × List Effect} {guard : State → Act → Prop}
    {final : State → Prop} : ∀ (acts : List Act) (x : State) (P : List (String × Int64)),
      ActsOK stepFn guard final x P acts → final (runActs stepFn x acts)
  | [], _, _, h => h.2
  | .event e :: acts, x, P, h => acts_final acts _ _ h.2.2.2
  | .write s' :: acts, x, P, h => by
    obtain ⟨-, Q, R, -, -, -, -, hrest⟩ := h
    exact acts_final acts _ _ hrest

/-- **What the engine's acts inside the close keep**, act by act (`closeAct_keeps`), over acts that meet the contract
on the close's acts (`ActsOK`) whose guard admits only `CloseAct`s: the acts before the `AgentAvailable` (`CloseAct`)
and after it (`AvailAct`, `AvailAct.closeAct`). -/
theorem mid_keeps {guard : State → Act → Prop} (hg : ∀ x a, guard x a → CloseAct x a) (final : State → Prop) :
    ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
      ActsOK step guard final x P mid → MidKeeps x (runActs step x mid)
  | [], x, _, _ => MidKeeps.refl x
  | .event e :: mid, x, P, h => by
    simp only [ActsOK] at h
    obtain ⟨hc, hok, -, hrest⟩ := h
    exact (closeAct_keeps (hg _ _ hc) (fun _ he => by cases he; exact hok) (fun _ he => by cases he)).trans
      (mid_keeps hg final mid _ _ hrest)
  | .write s' :: mid, x, P, h => by
    simp only [ActsOK] at h
    obtain ⟨hc, Q, R, -, -, hn, -, hrest⟩ := h
    exact (closeAct_keeps (hg _ _ hc) (fun _ he => by cases he) (fun _ he => by cases he; exact hn)).trans
      (mid_keeps hg final mid _ _ hrest)

/-- **The close's `AgentAvailable` keeps what the engine's acts keep** (`MidKeeps`), over a state whose task ids are
distinct and that holds no tree hold: it keeps each task or releases it from its wait for its agent, which leaves it of
the same view and attesting nothing, and writes the rows of the tasks it releases alone (`agentAvailable_frame`,
`agentAvailable_fields`). -/
theorem agentAvailable_midKeeps (X : State) (at_ : Core.Time) (g : Int64) (hN : (X.tasks.map (·.id)).Nodup)
    (hb : X.beneath = []) (hr : X.resting = []) (hc : X.openChildren = []) :
    MidKeeps X (agentAvailable X at_ g none).1 := by
  obtain ⟨hat, hli, hev, hbe, hre, hoc, hgen, -, hoo, -⟩ := agentAvailable_fields X at_ g
  obtain ⟨hlen, hall, hrun, hrow⟩ := agentAvailable_frame X at_ g hN hb hr hc
  refine ⟨hlen, fun j => ?_, hev, hat, hli, hoo, hrun, fun id hid p r => hrow id (fun u hu he => ?_) p r, hbe, hre,
    hoc, hgen, fun j hj => ?_⟩
  · rcases hall j with h | h
    · rw [h]; exact MidMoved.refl _
    · exact Or.inl (closeMoved_of_released h)
  rotate_left
  · rcases hall j with h | ⟨-, -, ⟨r, h⟩ | ⟨r, h, -⟩⟩
    · rw [h] at hj; exact hj
    · rw [h] at hj; exact absurd (show ("" : String) = WaitVerifying from hj) (by decide)
    · rw [h] at hj; exact absurd (show ("" : String) = WaitVerifying from hj) (by decide)
  · obtain ⟨k, hk, hku⟩ := List.getElem_of_mem hu
    have hXk : X.tasks.getD k default = u := by simp [List.getD_eq_getElem?_getD, hk, hku]
    have hkY : k < (agentAvailable X at_ g none).1.tasks.length := by rw [hlen]; exact hk
    have hu' : X.tasks.getD k default = (agentAvailable X at_ g none).1.tasks.getD k default := by
      rcases hall k with h | h
      · exact h.symm
      · refine absurd (hid _ (Rows.getD_mem hkY) ?_) (released_not_attesting h)
        rw [(released_view h).1.1, hXk]; exact he
    have ha : Attesting u := by
      rw [← hXk, hu']
      exact hid _ (Rows.getD_mem hkY) (by rw [← hu', hXk]; exact he)
    rintro ⟨hrun, hw⟩
    rcases ha with hp | ⟨-, hw'⟩
    · rw [hp] at hrun; exact absurd hrun passed_ne_running
    · rw [hw] at hw'; exact waitAgent_ne_attestation hw'

/-- **The close's result stands to the state its settle's last pass read** as `CloseRel` says, and keeps the rows of
each of its attesting tasks. While a task verifies, the last pass holds each task it would return or rejoin and may
emit forward-read effects; otherwise it writes rows only for a return or a rejoin into a step, and leaves a task that
stalls at its merge's gate as it was while telling the stall. The engine's acts and release of agents preserve the
attesters' rows (`MidKeeps`); a carried gate capture moves its waiting task (`MidMoved.close`), and every step keeps
the generation. -/
theorem closeRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hS : Inv (closeFact step s «at» mid post)) (hM : CloseOK step «at» mid post s) :
    CloseRel (settleInput s «at»).s (closeFact step s «at» mid post) ∧
      (∀ j, Attesting ((closeFact step s «at» mid post).tasks.getD j default) → ∀ p r,
        rowOf (closeFact step s «at» mid post).rows ((closeFact step s «at» mid post).tasks.getD j default).id p r =
          rowOf (settleInput s «at»).s.rows ((closeFact step s «at» mid post).tasks.getD j default).id p r) ∧
      MidKeeps (settleOutput s «at») (closeFact step s «at» mid post) := by
  have hc5 : Rows.Contract (settleInput s «at»).s := settleInput_contract s «at» hs.1.1
  obtain ⟨hlen6, hall6⟩ := returnLacking_tasks (settleInput s «at») hc5
  have hver := returnLacking_tasks_verifying (settleInput s «at») hc5
  have hrows6 : ∀ j < (settleInput s «at»).s.tasks.length,
      returnsLacking (settleInput s «at»).s ((settleInput s «at»).s.tasks.getD j default) = false →
      (rejoinsUnread (settleInput s «at»).s ((settleInput s «at»).s.tasks.getD j default) = true →
        aTaskVerifies (settleInput s «at»).s.tasks = false →
        ((((settleInput s «at»).s.tasks.getD j default).state == TaskRunning &&
          !passMoved (settleInput s «at»).s ((settleInput s «at»).s.tasks.getD j default)) &&
          gateSnapshotSame (settleInput s «at»).s ((settleInput s «at»).s.tasks.getD j default)) = false →
        (stepAt ((settleInput s «at»).s.tasks.getD j default)
          (firstAttesting ((settleInput s «at»).s.tasks.getD j default))).2 = false) → ∀ p r,
        rowOf (returnLacking (settleInput s «at»)).s.rows ((settleInput s «at»).s.tasks.getD j default).id p r =
          rowOf (settleInput s «at»).s.rows ((settleInput s «at»).s.tasks.getD j default).id p r :=
    fun j hj hr hu p r => (hall6 j hj).2.2.2 hr hu p r
  obtain ⟨hev6, hat6, hli6, -, -, -, hgen6, hrun6⟩ := returnLacking_keeps (settleInput s «at»)
  have hoo6 : (returnLacking (settleInput s «at»)).s.outOfWorkflow = (settleInput s «at»).s.outOfWorkflow :=
    (Fields.returnLacking (Fields.refl _)).2.2.2.2.2.2.2.2.1
  -- the engine's acts before the `AgentAvailable`, and the contract on the acts after it
  have h2 := hM.2
  rw [step_settle] at h2
  have hMid := mid_keeps (fun _ _ h => h) _ mid _ [] h2
  obtain ⟨-, hpost⟩ := acts_final mid _ [] h2
  rw [step_agentAvailable] at hpost
  have hPost := mid_keeps (fun _ _ h => AvailAct.closeAct h) _ post _ [] hpost
  -- where no task verifies, the last pass holds no task and leaves no wait for a verifying
  have hlp0 := lastPass_unverified s «at» hs hM.1
  rw [closeFact_eq] at hS ⊢
  generalize hA5 : (settleInput s «at») = A5 at hc5 hlen6 hall6 hver hrows6 hev6 hat6 hli6 hgen6 hrun6 hoo6 hlp0
  have hA6 : settleOutput s «at» = (returnLacking A5).s := by rw [← hA5]; rfl
  rw [hA6] at hS hMid hPost ⊢
  generalize hResult : (returnLacking A5).s = A6 at hlen6 hall6 hver hrows6 hev6 hat6 hli6 hgen6 hrun6 hoo6 hS hMid hPost hlp0 ⊢
  generalize runActs step A6 mid = X at hS hMid hPost ⊢
  obtain ⟨-, -, -, hbeS, hreS, hocS, -, -, -, -⟩ := agentAvailable_fields X «at» A6.generation
  have hNH := hS.2.1
  have hb : X.beneath = [] := hbeS.symm.trans (hPost.beneath.symm.trans hNH.2.1)
  have hr : X.resting = [] := hreS.symm.trans (hPost.resting.symm.trans hNH.2.2.1)
  have hc : X.openChildren = [] := hocS.symm.trans (hPost.openChildren.symm.trans hNH.2.2.2.1)
  -- what the last pass leaves of each task: where no task verifies, returned, rejoined, told stalled at its merge's gate
  -- (left as it was), or left; while one does, kept or held. An attesting task it leaves that waits for no verifying it
  -- neither returned nor rejoined into a step, and, no task verifying, it stalls at its merge's gate or the rejoin would
  -- enter no step
  have hlp : ∀ j, LastPassMoved (A5.s.tasks.getD j default) (A6.tasks.getD j default) ∧
      (Attesting (A6.tasks.getD j default) → (A6.tasks.getD j default).wait ≠ WaitVerifying →
        returnsLacking A5.s (A5.s.tasks.getD j default) = false ∧
        (rejoinsUnread A5.s (A5.s.tasks.getD j default) = true →
          (aTaskVerifies A5.s.tasks = false →
            (((A5.s.tasks.getD j default).state == TaskRunning && !passMoved A5.s (A5.s.tasks.getD j default)) &&
              gateSnapshotSame A5.s (A5.s.tasks.getD j default)) = false) →
          (stepAt (A5.s.tasks.getD j default) (firstAttesting (A5.s.tasks.getD j default))).2 = false)) := by
    intro j
    by_cases hj : j < A5.s.tasks.length
    · cases hv : aTaskVerifies A5.s.tasks
      · obtain ⟨hR, hJ, hK, -⟩ := hall6 j hj
        cases hrl : returnsLacking A5.s (A5.s.tasks.getD j default)
        · cases hru : rejoinsUnread A5.s (A5.s.tasks.getD j default)
          · rw [hK hrl (fun h => absurd (h.symm.trans hru) (by decide))]
            exact ⟨Or.inl rfl, fun _ _ => ⟨rfl, fun h => absurd h (by decide)⟩⟩
          · cases hst : (((A5.s.tasks.getD j default).state == TaskRunning &&
                !passMoved A5.s (A5.s.tasks.getD j default)) &&
                gateSnapshotSame A5.s (A5.s.tasks.getD j default))
            · -- rejoined: no task verifies, so the rejoin is no hold
              have hJ' := hJ hru hv hst
              cases hok : (stepAt (A5.s.tasks.getD j default) (firstAttesting (A5.s.tasks.getD j default))).2
              · rw [hJ'.2 hok]
                exact ⟨Or.inl rfl, fun _ _ => ⟨rfl, fun _ _ => rfl⟩⟩
              · rw [hJ'.1 hok]
                have hm := lastPassMoved_of_rejoined (A5.s.tasks.getD j default)
                exact ⟨Or.inr (Or.inl ⟨hm.1, state_of_rejoinsUnread hru, hm.2⟩),
                  fun ha => absurd ha (not_attesting_of_running hm.2.1 hm.2.2)⟩
            · -- stalled at its merge's gate, no task verifying: the pass tells the stall and leaves the task as it was
              rw [hK hrl (fun _ => ⟨hv, hst⟩)]
              exact ⟨Or.inl rfl, fun _ _ => ⟨rfl, fun _ h => absurd (h rfl) (by decide)⟩⟩
        · have hm := lastPassMoved_of_returned (hR hrl hv)
          exact ⟨Or.inr (Or.inl ⟨hm.1, state_of_returnsLacking hrl, hm.2⟩),
            fun ha => absurd ha (not_attesting_of_running hm.2.1 hm.2.2)⟩
      · -- a task verifies: the pass keeps or holds each task, and an attesting task waiting for no verifying is one it
        -- did not hold, so one it would neither return nor rejoin into a step
        obtain ⟨hK, hRet, hRej⟩ := hver hv j hj
        have heldNo : A6.tasks.getD j default = verifyingHeld (A5.s.tasks.getD j default) →
            Attesting (A6.tasks.getD j default) → (A6.tasks.getD j default).wait ≠ WaitVerifying → False :=
          fun he ha hw => by
            rw [he] at ha hw
            exact hw (verifyingHeld_wait ha)
        refine ⟨?_, fun ha hw => ⟨?_, fun hu _ => ?_⟩⟩
        · rcases hK with h | h
          · exact Or.inl h
          · rw [h]
            unfold verifyingHeld
            split
            · exact Or.inr (Or.inr ⟨‹_›, rfl⟩)
            · exact Or.inl rfl
        · cases hrl : returnsLacking A5.s (A5.s.tasks.getD j default)
          · rfl
          · exact (heldNo (hRet hrl) ha hw).elim
        · cases hok : (stepAt (A5.s.tasks.getD j default) (firstAttesting (A5.s.tasks.getD j default))).2
          · rfl
          · exact (heldNo (hRej hu hok) ha hw).elim
    · have hj6 : ¬ j < A6.tasks.length := by rw [hlen6]; exact hj
      have e5 : A5.s.tasks.getD j default = default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]
      have e6 : A6.tasks.getD j default = default := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj6), Option.getD_none]
      rw [e5, e6]
      refine ⟨Or.inl rfl, fun ha _ => ?_⟩
      rcases ha with hp | ⟨hp, -⟩ <;> exact absurd hp (by decide)
  have hids6 : A6.tasks.map (·.id) = A5.s.tasks.map (·.id) :=
    Rows.ids_of_getD hlen6 fun j _ => by
      rcases (hlp j).1 with h | ⟨h, -⟩ | ⟨-, h⟩
      · rw [h]
      · exact h.1
      · exact (congrArg Task.id h).trans rfl
  have hNX : (X.tasks.map (·.id)).Nodup := by rw [hMid.ids, hids6]; exact hc5.1
  -- the engine's acts, the release and the acts after it, as one `MidKeeps` from the last pass's result
  have hM6 := hMid.trans ((agentAvailable_midKeeps X «at» A6.generation hNX hb hr hc).trans hPost)
  generalize runActs step (agentAvailable X «at» A6.generation none).1 post = S at hS hM6 ⊢
  -- a task the join carrier's capture left waiting for its join runs on the close's result (`Carried`), so the capture
  -- moved it as the close moves a task (`MidMoved.close`)
  have hJR : ∀ j, (S.tasks.getD j default).wait = WaitJoin → (S.tasks.getD j default).state = TaskRunning := by
    intro j hw
    by_cases hj : j < S.tasks.length
    · obtain ⟨-, hwt, -⟩ := carried_of_inv hS (Rows.getD_mem hj)
      -- `Carried`'s waits: none, a running task's own wait, or the verifying's hold; only the second is a join's
      rcases hwt with h | ⟨h, -⟩ | ⟨-, h⟩
      · rw [hw] at h; exact absurd h (by decide)
      · exact h
      · rw [hw] at h; exact absurd (show WaitJoin = WaitVerifying from h) (by decide)
    · rw [show S.tasks.getD j default = default by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]] at hw
      exact absurd hw (by decide)
  have hXS : ∀ j, CloseMoved (A6.tasks.getD j default) (S.tasks.getD j default) := fun j =>
    (hM6.moved j).close (hJR j)
  have hNS : (S.tasks.map (·.id)).Nodup := by rw [hM6.ids, hids6]; exact hc5.1
  have hLeaves : ∀ j, CloseLeaves (A5.s.tasks.getD j default) (S.tasks.getD j default) :=
    fun j => (closeLeaves_of_lastPass (hlp j).1).trans_moved (hXS j)
  refine ⟨⟨hM6.length.trans hlen6, hLeaves,
    fun j ha hw => ?_, fun hv j => ⟨(hlp0 hv j).1.trans (hXS j), fun hw => (hlp0 hv j).2 (hM6.holds j hw)⟩,
    hM6.evidence.trans hev6, hM6.attests.trans hat6,
    hM6.lingers.trans hli6, hM6.outOfWorkflow.trans hoo6,
    fun id p h => hM6.runs id p (hrun6 id p h), hM6.generation.trans hgen6⟩, fun j ha p r => ?_, hM6⟩
  · have he := closeMoved_attesting (hXS j) ha
    rw [he] at ha hw
    exact (hlp j).2 ha hw
  · -- only the attesting task at `j` bears its id
    have hjS : j < S.tasks.length := by
      refine Classical.byContradiction fun hj => ?_
      rw [show S.tasks.getD j default = default by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]] at ha
      rcases ha with hp | ⟨hp, -⟩ <;> exact absurd hp (by decide)
    have honly : ∀ u ∈ S.tasks, u.id = (S.tasks.getD j default).id → u = S.tasks.getD j default := fun u hu he =>
      C5Frames.eq_of_ids_nodup hNS hu (Rows.getD_mem hjS) he
    have h1 := hM6.rows (S.tasks.getD j default).id (fun u hu he => by rw [honly u hu he]; exact ha) p r
    rw [h1]
    cases hv : aTaskVerifies A5.s.tasks
    · have hj5 : j < A5.s.tasks.length := by rw [← hlen6, ← hM6.length]; exact hjS
      have haA6 : Attesting (A6.tasks.getD j default) := closeMoved_attesting (hXS j) ha ▸ ha
      obtain ⟨hret, hrej⟩ := (hlp j).2 haA6 (hlp0 hv j).2
      rw [(hLeaves j).view.1]
      exact hrows6 j hj5 hret (fun hu hv' hG => hrej hu (fun _ => hG)) p r
    · obtain ⟨-, -, hrows, -, -, -⟩ := SettleAttest.returnLacking_verifying A5 hc5.1 hv
      rw [← hResult, hrows]

/-- A task the carried joins wrote is moved from the settle's stepping's (`CloseMoved`): of the same view, running,
waiting for its join. -/
theorem closeMoved_joined (x : Task) : CloseMoved x (SettleKeeps.joinedTask x) := by
  rcases joinedTask_cases x with h | ⟨h, hr, hw⟩
  · exact Or.inl h
  · rw [h]
    refine Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl hr, Or.inl ⟨hr, ?_⟩⟩
    show x.wait ≠ WaitAttestation
    rw [hw]; exact waitJoin_ne_attestation

/-- **The close's result stands to the settle's stepping** (`settleFix`, the copy's settle of the attestations, its pass
repeated until a pass changes nothing) as `FixRel` says: one more pass changes nothing of it (`settleFix_fixpoint`),
the run end and the release keep every task and the carried joins write only `joinUnqueued` (`settleInput_fix`), then
the close reads as `closeRel` says. -/
theorem fixRel (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hS : Inv (closeFact step s «at» mid post)) (hM : CloseOK step «at» mid post s) :
    FixRel (settleFix s «at») (closeFact step s «at» mid post) := by
  obtain ⟨hR, hrows, -⟩ := closeRel s «at» mid post hs hS hM
  obtain ⟨ht, hrw, hev, hat, hli, hoo, hgen, hruns⟩ := settleInput_fix s «at» hs hM.1
  have hmZA : ∀ j, CloseMoved ((settleFix s «at»).s.tasks.getD j default)
      ((settleInput s «at»).s.tasks.getD j default) := fun j => by
    rw [ht, getD_map_joined]
    exact closeMoved_joined _
  exact ⟨hR.length.trans (by rw [ht, List.length_map]), fun j => (hmZA j).trans_leaves (hR.moved j),
    hR.evidence.trans hev, hR.attests.trans hat, hR.lingers.trans hli, hR.outOfWorkflow.trans hoo,
    fun j ha p r => (hrows j ha p r).trans (by rw [hrw]), settleFix_fixpoint s «at» (nodup_of_inv hs),
    fun hv j => by
      have hv5 : aTaskVerifies (settleInput s «at»).s.tasks = false := by
        rw [settleInput_verifies s «at» hs hM.1]; exact hv
      exact ⟨(hmZA j).trans (hR.unverified hv5 j).1, (hR.unverified hv5 j).2⟩,
    hR.generation.trans hgen, fun id p h => hR.runs id p (by rw [hruns]; exact h)⟩

/-- `HeldBlocked` reads the tasks, the held starts, the running steps, the generation and the issue's architect alone. -/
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

/-- The acts after the close's `AgentAvailable` (`AvailAct`: a run's end or start, a `SettleStart`, which writes the open
runs, the owes and the effect counter alone, `endOverRuns_eq`) keep `HeldBlocked`. -/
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

/-- **No held start's agent is free at the close's end** (Main's decision of 2026-12-19): the close's `AgentAvailable`
reads a state that keeps the invariant, at its generation (the acts before it keep the generation, `MidKeeps`), and
leaves every held start blocked (`agentAvailable_blocked`); the acts after it keep that (`post_heldBlocked`). -/
theorem close_heldBlocked (s : State) («at» : Core.Time) (mid post : List Act)
    (hX : Inv (runActs step (step s (NewSettle «at»)).1 mid)) (hM : CloseOK step «at» mid post s) :
    HeldBlocked (closeFact step s «at» mid post) := by
  have h2 := hM.2
  have hMid := mid_keeps (fun _ _ h => h) _ mid _ [] h2
  obtain ⟨-, hpost⟩ := acts_final mid _ [] h2
  rw [step_settle] at hX hMid hpost
  rw [step_agentAvailable] at hpost
  rw [closeFact_eq]
  have hg : (settleOutput s «at»).generation = (runActs step (settleOutput s «at») mid).generation :=
    hMid.generation.symm
  rw [hg] at hpost ⊢
  exact post_heldBlocked post _ [] hpost (agentAvailable_blocked _ «at» hX)

/-! ## Every wait for a verifying the close leaves has a task that verifies -/

/-- **Every wait for a verifying the close leaves has a task that verifies** (LEGION's rule and ruling (a)).
Each wait for a verifying in the state the settle's last pass reads has a task that verifies (`settleInput_holds`: the
settle's first pass ends every such wait where no task verifies, the settle of the attestations writes one only while a
task verifies, the carried joins write neither a state nor a wait). Where no task verifies there, the last pass holds no
task and leaves no wait for a verifying (`lastPass_unverified`, read through `CloseRel.unverified`); where one does, the
last pass keeps it (`returnLacking_tasks_verifying`). The engine's acts and the release of the agents keep each
verifying task (`closeMoved_verifying`) and make no wait for a verifying (`MidKeeps.holds`). -/
theorem close_verifying (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hS : Inv (closeFact step s «at» mid post)) (hM : CloseOK step «at» mid post s) :
    VerifyingStands (closeFact step s «at» mid post) := by
  have hc5 : Rows.Contract (settleInput s «at»).s := settleInput_contract s «at» hs.1.1
  obtain ⟨hlen6, -⟩ := returnLacking_tasks (settleInput s «at») hc5
  obtain ⟨hR, -, hM6⟩ := closeRel s «at» mid post hs hS hM
  have hlenS : (closeFact step s «at» mid post).tasks.length = (settleInput s «at»).s.tasks.length :=
    hM6.length.trans hlen6
  cases hv : aTaskVerifies (settleInput s «at»).s.tasks
  · -- no task verifies: the last pass holds no task, and no task of the result waits for a verifying
    exact verifyingStands_of (Or.inr fun j => (hR.unverified hv j).2)
  · -- a task verifies: the last pass keeps it, and so do the acts after it
    obtain ⟨k, hk, hkv⟩ := aTaskVerifies_getD.mp hv
    have h6 : ((returnLacking (settleInput s «at»)).s.tasks.getD k default).state = TaskVerifying := by
      rcases (returnLacking_tasks_verifying (settleInput s «at») hc5 hv k hk).1 with h | h
      · rw [h]; exact hkv
      · rw [h, verifyingHeld_verifying hkv]; exact hkv
    -- an act keeps a verifying task, or writes its gate's inputs and keeps its state (`MidMoved`)
    have hSk : ((closeFact step s «at» mid post).tasks.getD k default).state = TaskVerifying := by
      rcases hM6.moved k with h | ⟨-, hs', -⟩
      · rw [closeMoved_verifying h h6]; exact h6
      · rw [hs']; exact h6
    exact verifyingStands_of (Or.inl (aTaskVerifies_getD.mpr ⟨k, by rw [hlenS]; exact hk, hSk⟩))

/-- **The reading of the close**: where the close's result holds none of the stalls the copy leaves (`Excluded`),
every open task of the result has a next move. One more pass of the settle changes nothing of its stepping
(`settleFix_fixpoint`), so it leaves no finish, no rejoin and no move but at a shut gate or a hold already recorded
(`fix_rule`, read through `fixRel`); every pass of the result records a read head (`Kept.passReadHead`); no held
start's agent is free (`close_heldBlocked`); every wait for a verifying has a task that verifies (`close_verifying`). -/
theorem close_progress (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act) (hs : Inv s)
    (hX : Inv (runActs step (step s (NewSettle «at»)).1 mid))
    (hS : Inv (closeFact step s «at» mid post)) (hM : CloseOK step «at» mid post s)
    (hK : Kept (closeFact step s «at» mid post))
    (hX' : Excluded (closeFact step s «at» mid post))
    (hR : ∀ t n, NoticeOwed (closeFact step s «at» mid post) t n → reaches n) :
    Progressing reaches (closeFact step s «at» mid post) :=
  progressing_of_settled reaches _ hS hX'
    (attestSettled_of_rel hS hK.passReadHead hX' (closeRel s «at» mid post hs hS hM).1
      (fixRel s «at» mid post hs hS hM) (close_verifying s «at» mid post hs hS hM)) hR
    (close_heldBlocked s «at» mid post hX hM) (close_verifying s «at» mid post hs hS hM)

/-- `CloseProgress stepFn` (`ProgressWhole.lean`) where the close's result keeps `Kept`: the close's part of guarantee 1,
in full, with no exclusion. -/
def CloseProgressKept (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid post : List Act), Inv s →
    Inv (runActs stepFn (stepFn s (NewSettle «at»)).1 mid) →
    Inv (closeFact stepFn s «at» mid post) → CloseOK stepFn «at» mid post s → Kept (closeFact stepFn s «at» mid post) →
    (∀ t n, NoticeOwed (closeFact stepFn s «at» mid post) t n → reaches n) →
    Progressing reaches (closeFact stepFn s «at» mid post)

/-- **The close of a fact leaves a next move for each open task** (`CloseProgressKept step`), split on each stall
#10082's copy leaves: each stall branch is the SHARED row's `sorry` (or the gap's), and the last branch is the reading
(`close_progress`). -/
theorem closeProgress_step : CloseProgressKept step := by
  intro reaches s «at» mid post hs hX hS hM hK hR
  by_cases h1 : ∃ t ∈ (closeFact step s «at» mid post).tasks, MergeAtClosedPull (closeFact step s «at» mid post) t
  · -- SHARED stall: the classification-2026-12-18 row "Merger report with no pull request" (ClassifyB). After the
    -- cutover: infra-6532/merger-no-pull-refused 1921529e, infra-6532/merge-closed-pull 990193e6. Reached by:
    -- `Workflow.Progress.Stalls.mergeAtClosedPull_stalls`
    sorry
  by_cases h2 : ∃ t ∈ (closeFact step s «at» mid post).tasks, ReviewRoundOpen (closeFact step s «at» mid post) t
  · -- SHARED stall: Review round. After-cutover PR: the round's runner effect (`infra-6532/s3-round`). Reached by:
    -- `Workflow.Progress.Stalls.reviewRound_stalls`
    sorry
  by_cases h3 : StaleOwnEvidence (closeFact step s «at» mid post)
  · -- SHARED stall: Stale-evidence rerun, its two guards, rules 16 and 20. After-cutover PR: stale evidence
    -- (`infra-6532/stale-evidence`). Reached by: `Workflow.Progress.Stalls.staleEvidence_stalls`
    sorry
  by_cases h4 : FinishedAttesterUncovered (closeFact step s «at» mid post)
  · -- SHARED stall: Stale-evidence rerun, its done-attester rerun. After-cutover PR: stale evidence, its done-attester
    -- rerun incl. on main (`infra-6532/reach-rules` 383d1656). Reached by:
    -- `Workflow.Progress.Stalls.finishedAttester_stalls`, `Workflow.Witnesses.ReachFinishedOnMain.route_stalls` (on
    -- main) and `route_off_main_stalls` (off main)
    sorry
  by_cases h5 : PullMovedAfterPass (closeFact step s «at» mid post)
  · -- SHARED stall: Pull request moved after the pass; review approved behind the head. After-cutover PR: pull moved
    -- after its pass and the approval re-entry (`infra-6532/pull-moved-after-pass`). Reached by:
    -- `Workflow.Progress.Stalls.pullMoved_stalls`
    sorry
  by_cases h6 : ApprovalNotAtHead (closeFact step s «at» mid post)
  · -- SHARED stall: Pull request moved after the pass; review approved behind the head. After-cutover PR: pull moved
    -- after its pass and the approval re-entry (`infra-6532/pull-moved-after-pass`). Reached by:
    -- `Workflow.Progress.Stalls.approvalNotAtHead_stalls`
    sorry
  by_cases h7 : TesterMissingAttestationHead (closeFact step s «at» mid post)
  · -- SHARED stall: Attestation-head scope. After-cutover PR: attestation-head scope (`infra-6532/attest-head-scope`).
    -- Reached by: `Workflow.Progress.Stalls.attestHeadScope_stalls`
    sorry
  by_cases h8 : MergeMissingAttestationHead (closeFact step s «at» mid post)
  · -- A passed merge task still stalls here. The gate-waiting route rejoins instead
    -- (`Workflow.Witnesses.ReachMergeMissing.route_rejoins`).
    sorry
  by_cases h9 : WorkNotStanding (closeFact step s «at» mid post)
  · -- SHARED stall: Review handler: HANDOFF_HEAD_REQUIRED, the unstood rejoin, completion time max(t, 1).
    -- After-cutover PR: the unstood rejoin (INFRA-6532 plan task t-g1-rhb). Reached by:
    -- `Workflow.Progress.Stalls.workNotStanding_stalls`, `Workflow.Progress.Stalls.reviewHandler_stalls`
    sorry
  by_cases h10 : ¬ HeadsRecorded (closeFact step s «at» mid post)
  · -- SHARED stall: Review handler: HANDOFF_HEAD_REQUIRED (a pass at no head). After-cutover PR: the review handler as
    -- an engine write (`infra-6532/review-handler`). Reached by: `Workflow.Progress.Stalls.headsUnrecorded_stalls`
    sorry
  by_cases h11 : MainGateWaits (closeFact step s «at» mid post)
  · -- SHARED stall: mainGate stall and the close over an unmerged head. After-cutover PR: mainGate's workflow half
    -- (`infra-6532/main-gate`). Reached by: `Workflow.Progress.Stalls.mainGate_stalls`
    sorry
  by_cases h12 : OwnAttestationStale (closeFact step s «at» mid post)
  · -- GAP: SelfCovered. Closed by: the self-cover invariant over every engine write, proved on infra-6532/progress (05e22ad4: ProgressSelfCoveredStep10.runFacts_selfCovered, with KeptAll.frame in ProgressKeptAll.lean), ported to #10082 after the cutover
    sorry
  by_cases h13 : FailedAtHead (closeFact step s «at» mid post)
  · -- GAP: SelfCovered. Closed by: the self-cover invariant over every engine write, proved on infra-6532/progress (05e22ad4: ProgressSelfCoveredStep10.runFacts_selfCovered, with KeptAll.frame in ProgressKeptAll.lean), ported to #10082 after the cutover
    sorry
  exact close_progress reaches s «at» mid post hs hX hS hM hK
    ⟨fun t ht h => h1 ⟨t, ht, h⟩, fun t ht h => h2 ⟨t, ht, h⟩, h3, h4, h5, h6, h7, h8, h9,
      Classical.not_not.mp h10, h11, h12, h13⟩ hR

/-- info: 'Workflow.Progress.Close.close_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_progress
/-- info: 'Workflow.Progress.Close.closeProgress_step' depends on axioms: [propext, sorryAx, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeProgress_step
/-- info: 'Workflow.Progress.Close.closeRel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeRel
/-- info: 'Workflow.Progress.Close.fixRel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fixRel
/-- info: 'Workflow.Progress.Close.close_heldBlocked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_heldBlocked
/-- info: 'Workflow.Progress.Close.post_heldBlocked' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms post_heldBlocked
/-- info: 'Workflow.Progress.Close.close_verifying' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_verifying

end Close
end Progress
end Workflow
