import Cores.Workflow.ProgressCloseSettle
import Cores.Workflow.ProgressCloseAvail
import Cores.Workflow.ProgressWhole
import Cores.Workflow.AwaitAgentRepeat

/-!
# The close of a fact leaves a next move for each open task, outside the named findings (INFRA-6532)

`close_progress` is `CloseProgress step` (`ProgressWhole.lean`) under the exclusions `Excluded` of the close's
result, each a configuration the copy leaves with no next move (`ProgressClose.lean`; the counterexamples are
`ProgressCloseCx.lean` and `ProgressCloseCx2.lean`, and `ProgressCloseCx.closeProgress_false` refutes `CloseProgress
step` itself). `closeProgressExcluded_step` states it as `CloseProgressExcluded step`.

The proof: the close is the settle's last pass (`returnLacking`) of the state the passes before it leave, then the
engine's acts inside the close (`CloseAct`), then the release of the agents (`closeFact_eq`). The last pass returns,
rejoins or keeps each task (`returnLacking_tasks`); each act inside the close keeps each task or moves it to a state
that is neither passed nor waiting for its attestation, of the same view (`closeAct_keeps`: a run's end or start and
the snapshot write no task, the move of a task that has not started puts it at place 1, a hand-off holds its task in a
wait for its agent or enters it from that wait); the release keeps each task or releases it from its wait for its
agent (`agentAvailable_frame`). All three keep the fields the attestation's readers read and every run
(`returnLacking_keeps`, `MidKeeps`, `agentAvailable_fields`). So the close's result stands to the last pass's input as
`CloseRel` says (`closeRel`), its attesting tasks are settled (`attestSettled_of_rel`), and every open task has a next
move (`progressing_of_settled`).

`ProgressCloseActs.lean` is the control that the acts inside the close change the release: the same state and time
give a held start released with no acts (`no_acts_release`), and kept held, with M2 on the task the engine made ready
between the settle and the release, where those acts are made (`acts_hold`, `acts_held_move`).
-/

namespace Workflow
namespace Progress
namespace Close

theorem SameView.trans {x y z : Task} (h1 : SameView x y) (h2 : SameView y z) : SameView x z := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9, a10⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8, b9, b10⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7, b8.trans a8,
    b9.trans a9, b10.trans a10⟩

/-- What the settle's last pass leaves of a task it read: as it was, or of the same view running and not waiting for
its attestation. -/
def LastPassMoved (x y : Task) : Prop :=
  y = x ∨ (SameView x y ∧ y.state = TaskRunning ∧ y.wait ≠ WaitAttestation)

theorem waitAgent_ne_attestation : WaitAgent ≠ WaitAttestation := by decide
theorem waitJoin_ne_attestation : WaitJoin ≠ WaitAttestation := by decide
theorem empty_ne_attestation : ("" : String) ≠ WaitAttestation := by decide

theorem lastPassMoved_of_returned {x y : Task} (h : ReturnedBy x y) : SameView x y ∧ y.state = TaskRunning ∧
    y.wait ≠ WaitAttestation := by
  obtain ⟨w, hw, rfl⟩ := h
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, ?_⟩
  rcases hw with rfl | rfl
  · exact empty_ne_attestation
  · exact waitAgent_ne_attestation

theorem lastPassMoved_of_rejoined (x : Task) : SameView x (SettleAttest.Rejoined x) ∧
    (SettleAttest.Rejoined x).state = TaskRunning ∧ (SettleAttest.Rejoined x).wait ≠ WaitAttestation :=
  ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, waitJoin_ne_attestation⟩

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

theorem closeMoved_of_lastPass {x y : Task} (h : LastPassMoved x y) : CloseMoved x y := by
  rcases h with h | ⟨hv, hs, hw⟩
  · exact Or.inl h
  · exact Or.inr ⟨hv, Or.inl ⟨hs, hw⟩⟩

theorem closeMoved_of_released {x y : Task} (h : Released x y) : CloseMoved x y := by
  obtain ⟨hv, hst⟩ := released_view h
  refine Or.inr ⟨hv, ?_⟩
  rcases hst with h | h
  · exact Or.inl h
  · exact Or.inr (Or.inr h)

/-- `CloseMoved` composes. -/
theorem CloseMoved.trans {x y z : Task} (h1 : CloseMoved x y) (h2 : CloseMoved y z) : CloseMoved x z := by
  rcases h1 with rfl | ⟨hv1, hs1⟩
  · exact h2
  · rcases h2 with rfl | ⟨hv2, hs2⟩
    · exact Or.inr ⟨hv1, hs1⟩
    · exact Or.inr ⟨hv1.trans hv2, hs2⟩

/-! ## The engine's acts inside the close -/

/-- What the engine's acts inside the close keep: the number of tasks, each task as it was or moved (`CloseMoved`), the
fields the attestation's readers read, and every run. -/
def MidKeeps (x y : State) : Prop :=
  y.tasks.length = x.tasks.length ∧ (∀ j, CloseMoved (x.tasks.getD j default) (y.tasks.getD j default)) ∧
    y.evidence = x.evidence ∧ y.attests = x.attests ∧ y.lingers = x.lingers ∧ RunsHeld x.runs y.runs

theorem MidKeeps.refl (x : State) : MidKeeps x x := ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, RunsHeld.refl _⟩

theorem MidKeeps.trans {x y z : State} (h1 : MidKeeps x y) (h2 : MidKeeps y z) : MidKeeps x z :=
  ⟨h2.1.trans h1.1, fun j => (h1.2.1 j).trans (h2.2.1 j), h2.2.2.1.trans h1.2.2.1, h2.2.2.2.1.trans h1.2.2.2.1,
    h2.2.2.2.2.1.trans h1.2.2.2.2.1, h1.2.2.2.2.2.trans h2.2.2.2.2.2⟩

theorem MidKeeps.ids {x y : State} (h : MidKeeps x y) : y.tasks.map (·.id) = x.tasks.map (·.id) :=
  Rows.ids_of_getD h.1 fun j _ => (h.2.1 j).view.1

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
    (ht : ∀ j, CloseMoved (x.tasks.getD j default) (y.s.tasks.getD j default)) : MidKeeps x y.s :=
  ⟨hl, ht, hF.2.2.1, hF.1, hF.2.1, hF.2.2.2.2.2.2.2.2.2.2⟩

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

/-- **What an act inside the close keeps**: a run's end or start and the snapshot write no task; the move of a task that
has not started puts it at its first step, running and waiting for nothing; a hand-off changes nothing, enters its task
from its wait for its agent (verifying where the step takes the merge), or holds it in a wait for its agent. -/
theorem closeAct_keeps {x : State} {a : Act} (h : CloseAct x a) : MidKeeps x (applyAct step x a) := by
  cases h with
  | runEnd r => exact ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, RunsHeld.refl _⟩
  | startRun r => exact ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, RunsHeld.refl _⟩
  | snapshot ra => exact ⟨rfl, fun _ => Or.inl rfl, rfl, rfl, rfl, RunsHeld.refl _⟩
  | readyMove i hi hu hn =>
    have hm : CloseMoved (x.tasks.getD i default) { x.tasks.getD i default with «at» := 1 } :=
      Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩,
        Or.inl ⟨hu.1, fun h => empty_ne_attestation (hu.2.1.symm.trans h)⟩⟩
    obtain ⟨h1, h2⟩ := moved_set hm
    exact ⟨h1, h2, rfl, rfl, rfl, RunsHeld.refl _⟩
  | handOff at_ start =>
    show MidKeeps x (step x (NewAwaitAgent at_ start)).1
    rw [step_awaitAgent_eq (rfl : (NewAwaitAgent at_ start).kind = EventAwaitAgent)]
    show MidKeeps x (awaitAgent x at_ start).1
    rcases AwaitAgentRepeat.awaitAgent_cases x at_ start with h | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩
    · rw [h]; exact MidKeeps.refl x
    · rw [h]
      unfold AwaitAgentRepeat.owes
      have hF := Fields.enterReady (Fields.refl { s := x, effects := [], «at» := at_ })
        (t := x.tasks.getD ti default) (step := stp) (claim := start.claim) (mb := start.movedBack) (c := start.report)
        (reason := start.reason) (n := default) (fromAgent := true) (failed := start.failed)
      rcases enterReady_agent_tasks { s := x, effects := [], «at» := at_ } (x.tasks.getD ti default) stp start.claim
          start.reason start.movedBack start.report default start.failed with ht | ⟨hph, ht⟩
      · exact midKeeps_of_fields hF (by rw [ht]) fun j => by rw [ht]; exact Or.inl rfl
      · have hidx : (taskIndex x.tasks (x.tasks.getD ti default).id).1 = ti := by rw [takes_index hT]
        have hmerge : merges (x.tasks.getD ti default) = true := by
          apply phase_merging_merges
          unfold phaseAt
          rw [hT.2.2.1, hT.2.1]
          exact hph
        have hm : CloseMoved (x.tasks.getD ti default) { x.tasks.getD ti default with state := TaskVerifying } :=
          Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inr (Or.inr ⟨rfl, hmerge⟩)⟩
        obtain ⟨h1, h2⟩ := moved_set hm
        refine midKeeps_of_fields hF ?_ ?_
        · rw [ht]; unfold putTask; rw [hidx]; exact h1
        · intro j; rw [ht]; unfold putTask; rw [hidx]; exact h2 j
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
      have hFq : Fields { s := x, effects := [], «at» := at_ } q := by
        rw [← hq]; exact Fields.forgetRunningAgent (Fields.mootOwed (Fields.refl _))
      have hF := Fields.waitAgent (t := x.tasks.getD ti default) (step := stp) (start := start) (since := since) hFq
      obtain ⟨_, _, _, _, _, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, -, htk, -⟩ :=
        Rows.EnterExact.waitAgent_shape q (x.tasks.getD ti default) stp start since
      have hidx : (taskIndex q.s.tasks (x.tasks.getD ti default).id).1 = ti := by rw [hqt, takes_index hT]
      have hm : CloseMoved (x.tasks.getD ti default) { x.tasks.getD ti default with wait := WaitAgent } :=
        Or.inr ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl ⟨hT.2.2.2.1, waitAgent_ne_attestation⟩⟩
      obtain ⟨h1, h2⟩ := moved_set hm
      refine midKeeps_of_fields hF ?_ ?_
      · rw [htk, hidx, hqt]; exact h1
      · intro j; rw [htk, hidx, hqt]; exact h2 j

/-- **What the engine's acts inside the close keep**, act by act (`closeAct_keeps`), over acts that meet the contract
on the close's acts (`ActsOK` with the guard `CloseAct`). -/
theorem mid_keeps (final : State → Prop) : ∀ (mid : List Act) (x : State) (P : List (String × Int64)),
    ActsOK step CloseAct final x P mid → MidKeeps x (runActs step x mid)
  | [], x, _, _ => MidKeeps.refl x
  | .event e :: mid, x, P, h => by
    simp only [ActsOK] at h
    obtain ⟨hg, -, -, hrest⟩ := h
    exact (closeAct_keeps hg).trans (mid_keeps final mid _ _ hrest)
  | .write s' :: mid, x, P, h => by
    simp only [ActsOK] at h
    obtain ⟨hg, Q, R, -, -, -, -, hrest⟩ := h
    exact (closeAct_keeps hg).trans (mid_keeps final mid _ _ hrest)

/-- **The close's result stands to the state its settle's last pass read** as `CloseRel` says. -/
theorem closeRel (s : State) («at» : Core.Time) (mid : List Act) (hs : Inv s) (hS : Inv (closeFact step s «at» mid))
    (hM : CloseOK step «at» mid s) : CloseRel (settleInput s «at»).s (closeFact step s «at» mid) := by
  have hc5 : Rows.Contract (settleInput s «at»).s := settleInput_contract s «at» hs.1.1
  obtain ⟨hlen6, hall6⟩ := returnLacking_tasks (settleInput s «at») hc5
  obtain ⟨hev6, hat6, hli6, -, -, -, -, hrun6⟩ := returnLacking_keeps (settleInput s «at»)
  have hMid : MidKeeps (settleOutput s «at») (runActs step (settleOutput s «at») mid) := by
    have h2 := hM.2
    rw [step_settle] at h2
    exact mid_keeps _ mid _ [] h2
  rw [closeFact_eq] at hS ⊢
  generalize hA5 : (settleInput s «at») = A5 at hc5 hlen6 hall6 hev6 hat6 hli6 hrun6
  have hA6 : settleOutput s «at» = (returnLacking A5).s := by rw [← hA5]; rfl
  rw [hA6] at hS hMid ⊢
  generalize (returnLacking A5).s = A6 at hlen6 hall6 hev6 hat6 hli6 hrun6 hS hMid ⊢
  generalize runActs step A6 mid = X at hS hMid ⊢
  obtain ⟨hatS, hliS, hevS, hbeS, hreS, hocS, -⟩ := agentAvailable_fields X «at» A6.generation
  generalize hS' : (agentAvailable X «at» A6.generation none).1 = S at hS hatS hliS hevS hbeS hreS hocS ⊢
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
    · obtain ⟨hR, hJ, hK⟩ := hall6 j hj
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
            exact ⟨Or.inr hm, fun ha => absurd ha (not_attesting_of_running hm.2.1 hm.2.2)⟩
      · have hm := lastPassMoved_of_returned (hR hrl)
        exact ⟨Or.inr hm, fun ha => absurd ha (not_attesting_of_running hm.2.1 hm.2.2)⟩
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
  have hNX : (X.tasks.map (·.id)).Nodup := by rw [hMid.ids, hids6]; exact hc5.1
  obtain ⟨hlenS, hallS, hrunS⟩ := agentAvailable_frame X «at» A6.generation hNX hb hr hc
  rw [hS'] at hlenS hallS hrunS
  -- what the acts inside the close and the release leave of each task the last pass left
  have hXS : ∀ j, CloseMoved (A6.tasks.getD j default) (S.tasks.getD j default) := fun j => by
    refine (hMid.2.1 j).trans ?_
    rcases hallS j with h6 | h6
    · rw [h6]; exact Or.inl rfl
    · exact closeMoved_of_released h6
  refine ⟨hlenS.trans (hMid.1.trans hlen6), fun j => (closeMoved_of_lastPass (hlp j).1).trans (hXS j),
    fun j ha => ?_, hevS.trans (hMid.2.2.1.trans hev6), hatS.trans (hMid.2.2.2.1.trans hat6),
    hliS.trans (hMid.2.2.2.2.1.trans hli6), fun id p h => hrunS id p (hMid.2.2.2.2.2 id p (hrun6 id p h))⟩
  have he := closeMoved_attesting (hXS j) ha
  rw [he] at ha
  exact (hlp j).2 ha

/-- **The close of a fact leaves a next move for each open task**, outside the excluded configurations of its result
and under what the settle leaves (`SettleLeft`): `CloseProgress step` (`ProgressWhole.lean`) with those two of the
result as hypotheses. `SettleLeft` is a fact of the close, not an exclusion: the settle's result is a fixpoint of its
pass (`settle_fixpoint`), and its pass rejoins an attester whose evidence is stale or fails an input's current head
(`settle_leaves_no_stale`). `settleLeft_close` proves it of the close's result, and then this hypothesis goes. -/
theorem close_progress (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid : List Act) (hs : Inv s)
    (hS : Inv (closeFact step s «at» mid)) (hM : CloseOK step «at» mid s) (hX : Excluded (closeFact step s «at» mid))
    (hL : SettleLeft (closeFact step s «at» mid))
    (hR : ∀ t n, NoticeOwed (closeFact step s «at» mid) t n → reaches n) :
    Progressing reaches (closeFact step s «at» mid) :=
  progressing_of_settled reaches _ hS hX.mergeAtClosedPull
    (attestSettled_of_rel hS hX hL (closeRel s «at» mid hs hS hM)) hR

/-- `CloseProgress stepFn` (`ProgressWhole.lean`), with the exclusions of the close's result and what the settle
leaves added. -/
def CloseProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time) (mid : List Act), Inv s →
    Inv (closeFact stepFn s «at» mid) → CloseOK stepFn «at» mid s → Excluded (closeFact stepFn s «at» mid) →
    SettleLeft (closeFact stepFn s «at» mid) →
    (∀ t n, NoticeOwed (closeFact stepFn s «at» mid) t n → reaches n) →
    Progressing reaches (closeFact stepFn s «at» mid)

theorem closeProgressExcluded_step : CloseProgressExcluded step :=
  fun reaches s «at» mid hs hS hM hX hL hR => close_progress reaches s «at» mid hs hS hM hX hL hR

/-- `CloseProgress step` holds wherever the close's result holds none of the excluded configurations and the settle
leaves none of its five. -/
theorem closeProgress_of_excluded (h : ∀ (s : State) («at» : Core.Time) (mid : List Act), Inv s →
    Inv (closeFact step s «at» mid) → CloseOK step «at» mid s →
    Excluded (closeFact step s «at» mid) ∧ SettleLeft (closeFact step s «at» mid)) :
    CloseProgress step :=
  fun reaches s «at» mid hs hS hM hR =>
    close_progress reaches s «at» mid hs hS hM (h s «at» mid hs hS hM).1 (h s «at» mid hs hS hM).2 hR

/-- info: 'Workflow.Progress.Close.close_progress' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_progress
/-- info: 'Workflow.Progress.Close.closeProgressExcluded_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeProgressExcluded_step
/-- info: 'Workflow.Progress.Close.closeProgress_of_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeProgress_of_excluded
/-- info: 'Workflow.Progress.Close.closeRel' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closeRel

end Close
end Progress
end Workflow
