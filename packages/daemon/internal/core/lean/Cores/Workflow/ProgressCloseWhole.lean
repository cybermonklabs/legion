import Cores.Workflow.ProgressCloseSettle
import Cores.Workflow.ProgressCloseAvail
import Cores.Workflow.ProgressWhole

/-!
# The close of a fact leaves a next move for each open task, outside the named findings (INFRA-6532)

`close_progress` is `CloseProgress step` (`ProgressWhole.lean`) under the exclusions `Excluded` of the close's
result, each a configuration the copy leaves with no next move (`ProgressClose.lean`; the counterexamples are
`ProgressCloseCx.lean` and `ProgressCloseCx2.lean`, and `ProgressCloseCx.closeProgress_false` refutes `CloseProgress
step` itself).

The proof: the close is the settle's last pass (`returnLacking`) of the state the passes before it leave, then the
release of the agents (`closeFact_eq`); the last pass returns, rejoins or keeps each task (`returnLacking_tasks`), the
release keeps each task or releases it from its wait for its agent (`agentAvailable_frame`), and both keep the fields
the attestation's readers read and every run (`returnLacking_keeps`, `agentAvailable_fields`). So the close's result
stands to the last pass's input as `CloseRel` says (`closeRel`), its attesting tasks are settled
(`attestSettled_of_rel`), and every open task has a next move (`progressing_of_settled`).
-/

namespace Workflow
namespace Progress
namespace Close

theorem SameView.trans {x y z : Task} (h1 : SameView x y) (h2 : SameView y z) : SameView x z := by
  obtain ⟨a1, a2, a3, a4, a5, a6, a7, a8, a9⟩ := h1
  obtain ⟨b1, b2, b3, b4, b5, b6, b7, b8, b9⟩ := h2
  exact ⟨b1.trans a1, b2.trans a2, b3.trans a3, b4.trans a4, b5.trans a5, b6.trans a6, b7.trans a7, b8.trans a8,
    b9.trans a9⟩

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
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, ?_⟩
  rcases hw with rfl | rfl
  · exact empty_ne_attestation
  · exact waitAgent_ne_attestation

theorem lastPassMoved_of_rejoined (x : Task) : SameView x (SettleAttest.Rejoined x) ∧
    (SettleAttest.Rejoined x).state = TaskRunning ∧ (SettleAttest.Rejoined x).wait ≠ WaitAttestation :=
  ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, waitJoin_ne_attestation⟩

theorem not_attesting_of_running {y : Task} (hs : y.state = TaskRunning) (hw : y.wait ≠ WaitAttestation) :
    ¬ Attesting y := by
  rintro (hp | ⟨-, hw'⟩)
  · rw [hp] at hs; exact absurd hs passed_ne_running
  · exact hw hw'

theorem released_view {x y : Task} (h : Released x y) : SameView x y ∧
    ((y.state = TaskRunning ∧ y.wait ≠ WaitAttestation) ∨ (y.state = TaskVerifying ∧ merges y = true)) := by
  obtain ⟨hs, -, ⟨r, rfl⟩ | ⟨r, rfl, hm⟩⟩ := h
  · exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inl ⟨hs, empty_ne_attestation⟩⟩
  · refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, Or.inr ⟨rfl, ?_⟩⟩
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

/-- **The close's result stands to the state its settle's last pass read** as `CloseRel` says. -/
theorem closeRel (s : State) («at» : Core.Time) (hs : Inv s) (hS : Inv (closeFact step s «at»)) :
    CloseRel (settleInput s «at»).s (closeFact step s «at») := by
  have hc5 : Rows.Contract (settleInput s «at»).s := settleInput_contract s «at» hs.1.1
  obtain ⟨hlen6, hall6⟩ := returnLacking_tasks (settleInput s «at») hc5
  obtain ⟨hev6, hat6, hli6, hbe6, hre6, hoc6, -, hrun6⟩ := returnLacking_keeps (settleInput s «at»)
  rw [closeFact_eq] at hS ⊢
  generalize hA5 : (settleInput s «at») = A5 at hc5 hlen6 hall6 hev6 hat6 hli6 hbe6 hre6 hoc6 hrun6
  have hA6 : settleOutput s «at» = (returnLacking A5).s := by rw [← hA5]; rfl
  rw [hA6] at hS ⊢
  generalize (returnLacking A5).s = A6 at hlen6 hall6 hev6 hat6 hli6 hbe6 hre6 hoc6 hrun6 hS ⊢
  obtain ⟨hatS, hliS, hevS, hbeS, hreS, hocS, -⟩ := agentAvailable_fields A6 «at» A6.generation
  generalize hS' : (agentAvailable A6 «at» A6.generation none).1 = S at hS hatS hliS hevS hbeS hreS hocS ⊢
  have hNH := hS.2.1
  have hb : A6.beneath = [] := hbeS ▸ hNH.2.1
  have hr : A6.resting = [] := hreS ▸ hNH.2.2.1
  have hc : A6.openChildren = [] := hocS ▸ hNH.2.2.2.1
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
  have hN6 : (A6.tasks.map (·.id)).Nodup := by rw [hids6]; exact hc5.1
  obtain ⟨hlenS, hallS, hrunS⟩ := agentAvailable_frame A6 «at» A6.generation hN6 hb hr hc
  rw [hS'] at hlenS hallS hrunS
  refine ⟨hlenS.trans hlen6, fun j => ?_, fun j ha => ?_, hevS.trans hev6, hatS.trans hat6, hliS.trans hli6,
    fun id p h => hrunS id p (hrun6 id p h)⟩
  · rcases (hlp j).1 with h5 | ⟨hv5, hs5, hw5⟩ <;> rcases hallS j with h6 | h6
    · rw [h6, h5]; exact Or.inl rfl
    · rw [h5] at h6
      obtain ⟨hv, hst⟩ := released_view h6
      refine Or.inr ⟨hv, ?_⟩
      rcases hst with h | h
      · exact Or.inl h
      · exact Or.inr (Or.inr h)
    · rw [h6]; exact Or.inr ⟨hv5, Or.inl ⟨hs5, hw5⟩⟩
    · obtain ⟨hv, hst⟩ := released_view h6
      refine Or.inr ⟨hv5.trans hv, ?_⟩
      rcases hst with h | h
      · exact Or.inl h
      · exact Or.inr (Or.inr h)
  · rcases hallS j with h6 | h6
    · rw [h6] at ha
      exact (hlp j).2 ha
    · exact absurd ha (released_not_attesting h6)

/-- **The close of a fact leaves a next move for each open task**, outside the excluded configurations of its
result: `CloseProgress step` (`ProgressWhole.lean`) with `Excluded` of the result as a hypothesis. -/
theorem close_progress (reaches : Notice → Prop) (s : State) («at» : Core.Time) (hs : Inv s)
    (hS : Inv (closeFact step s «at»)) (hX : Excluded (closeFact step s «at»))
    (hR : ∀ t n, NoticeOwed (closeFact step s «at») t n → reaches n) :
    Progressing reaches (closeFact step s «at») :=
  progressing_of_settled reaches _ hS hX.mergeAtClosedPull (attestSettled_of_rel hS hX (closeRel s «at» hs hS)) hR

/-- `CloseProgress step`, as `ProgressWhole.lean` states it, with the exclusions of the close's result added. -/
def CloseProgressExcluded (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (reaches : Notice → Prop) (s : State) («at» : Core.Time), Inv s → Inv (closeFact stepFn s «at») →
    IdsPositive (stepFn s (NewSettle «at»)).2 →
    IdsPositive (stepFn (stepFn s (NewSettle «at»)).1 (NewAgentAvailable «at» (stepFn s (NewSettle «at»)).1.generation)).2 →
    Excluded (closeFact stepFn s «at») →
    (∀ t n, NoticeOwed (closeFact stepFn s «at») t n → reaches n) →
    Progressing reaches (closeFact stepFn s «at»)

theorem closeProgressExcluded_step : CloseProgressExcluded step :=
  fun reaches s «at» hs hS _ _ hX hR => close_progress reaches s «at» hs hS hX hR

/-- `CloseProgress step` holds wherever the close's result holds none of the excluded configurations. -/
theorem closeProgress_of_excluded (h : ∀ (s : State) («at» : Core.Time), Inv s → Inv (closeFact step s «at») →
    Excluded (closeFact step s «at»)) : CloseProgress step :=
  fun reaches s «at» hs hS _ _ hR => close_progress reaches s «at» hs hS (h s «at» hs hS) hR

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
