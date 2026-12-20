import Cores.Workflow.ProgressCloseSettle
import Cores.Workflow.ProgressCloseAvail
import Cores.Workflow.ProgressWhole
import Cores.Workflow.ProgressKept
import Cores.Workflow.AwaitAgentRepeat
import Cores.Workflow.ProgressWrites
import Cores.Workflow.ProgressHeldBlocked
import Cores.Workflow.SettleHolds

/-!
# The close's settle and a wait for a verifying

The part of `ProgressCloseWhole.lean`'s reading that follows a wait for a verifying through the settle's passes: the
settle's first pass (`releaseVerifying`) leaves a task that verifies or no wait for one (`releaseVerifying_stands`); the
settle's stepping, and the state its last pass reads, have a task that verifies for each such wait (`settleFix_holds`,
`settleInput_holds`); and where no task verifies, the last pass holds no task (`lastPass_unverified`), each task moved as
`CloseMoved` says. With them, the lemmas on what the last pass leaves of a task it returns or rejoins.
-/

namespace Workflow
namespace Progress
namespace Close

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
  refine ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, ?_⟩
  rcases hw with rfl | rfl
  · exact empty_ne_attestation
  · exact waitAgent_ne_attestation

theorem lastPassMoved_of_rejoined (x : Task) : SameView x (SettleAttest.Rejoined x) ∧
    (SettleAttest.Rejoined x).state = TaskRunning ∧ (SettleAttest.Rejoined x).wait ≠ WaitAttestation :=
  ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, waitJoin_ne_attestation⟩

/-- A task the last pass returns through a join wait (`JoinReturnedBy`, LEGION 2026-12-20 01:54:16Z) keeps its view,
runs, and waits for its join. -/
theorem lastPassMoved_of_joinReturned {x y : Task} (h : JoinReturnedBy x y) : SameView x y ∧ y.state = TaskRunning ∧
    y.wait ≠ WaitAttestation := by
  unfold JoinReturnedBy at h
  subst h
  exact ⟨⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl, waitJoin_ne_attestation⟩

/-! ## A wait for a verifying, through the settle's passes -/

/-- A task verifies (`aTaskVerifies`) where a task at an index of the list verifies (`verifying_at`, `verifies_at`). -/
theorem aTaskVerifies_getD {l : List Task} :
    aTaskVerifies l = true ↔ ∃ k < l.length, (l.getD k default).state = TaskVerifying :=
  ⟨verifying_at, fun ⟨_, hk, hv⟩ => verifies_at hk hv⟩

/-- Every wait for a verifying has a task that verifies, where a task verifies or no task waits for one. -/
theorem verifyingStands_of {s : State}
    (h : aTaskVerifies s.tasks = true ∨ ∀ j, (s.tasks.getD j default).wait ≠ WaitVerifying) : VerifyingStands s := by
  intro t ht hw
  rcases h with h | h
  · obtain ⟨u, hu, hv⟩ := List.any_eq_true.mp h
    exact ⟨u, hu, by simpa using hv⟩
  · obtain ⟨k, hk, rfl⟩ := List.getElem_of_mem ht
    exact absurd (by simpa [List.getD_eq_getElem?_getD, hk] using hw) (h k)

/-- **The settle's first pass** (`releaseVerifying`) leaves a task that verifies, or no task that waits for a verifying:
where no task verifies it ends every such wait. -/
theorem releaseVerifying_stands (C : Stepping) :
    aTaskVerifies (releaseVerifying C).s.tasks = true ∨
      ∀ j, ((releaseVerifying C).s.tasks.getD j default).wait ≠ WaitVerifying := by
  rw [releaseVerifying_eq]
  cases h : aTaskVerifies C.s.tasks
  · rw [if_neg (show ¬ (false = true) by decide)]
    right
    intro j
    show ((C.s.tasks.map releasedTask).getD j default).wait ≠ WaitVerifying
    by_cases hj : j < C.s.tasks.length
    · rw [List.getD_eq_getElem?_getD, List.getElem?_map, List.getElem?_eq_getElem hj]
      exact releasedTask_wait _
    · have hj' : (C.s.tasks.map releasedTask).length ≤ j := by simpa using Nat.le_of_not_gt hj
      rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none hj']
      decide
  · rw [if_pos (show true = true from rfl)]
    exact Or.inl h

/-- The carried joins write a task's `joinUnqueued` alone. -/
theorem joinedTask_state_wait (t : Task) :
    (SettleKeeps.joinedTask t).state = t.state ∧ (SettleKeeps.joinedTask t).wait = t.wait := by
  rcases joinedTask_cases t with h | ⟨h, -, -⟩ <;> rw [h] <;> exact ⟨rfl, rfl⟩

/-- A verifying task is no task the verifying guard holds: the hold leaves it as it was. -/
theorem verifyingHeld_verifying {X : Task} (h : X.state = TaskVerifying) : verifyingHeld X = X := by
  have hh : ¬ holdable X = true := fun hh => by
    rcases holdable_state hh with hp | ⟨hr, -⟩
    · rw [h] at hp; exact absurd hp (by decide)
    · rw [h] at hr; exact absurd hr (by decide)
  unfold verifyingHeld
  rw [if_neg hh]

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
    split
    · rename_i h
      exact absurd h.1 (by decide)
    · rfl

/-- **The settle's stepping** (`settleFix`): each wait for a verifying has a task that verifies. Its first pass ends
every such wait where no task verifies (`releaseVerifying_stands`); the settle of the attestations keeps each verifying
task (`SettleAttest.settleAttestations_verifying`) and leaves a wait for a verifying only where one stood or a task
verifies at its end (`SettleHolds.settleAttestations_holds`). -/
theorem settleFix_holds (s : State) («at» : Core.Time) (hN : (s.tasks.map (·.id)).Nodup) :
    ∀ j, ((settleFix s «at»).s.tasks.getD j default).wait = WaitVerifying →
      aTaskVerifies (settleFix s «at»).s.tasks = true := by
  have hNR : ((releaseVerifying { s, effects := [], «at» := «at» }).s.tasks.map (·.id)).Nodup := by
    rw [releaseVerifying_ids]; exact hN
  intro j hw
  rcases SettleHolds.settleAttestations_holds _ hNR hw with h | h
  · rcases releaseVerifying_stands { s, effects := [], «at» := «at» } with hv | hno
    · obtain ⟨k, hk, hkv⟩ := aTaskVerifies_getD.mp hv
      refine aTaskVerifies_getD.mpr ⟨k, ?_, ?_⟩
      · have h1 := congrArg List.length (settleFix_keeps s «at» hN).1
        have h2 := congrArg List.length (releaseVerifying_ids { s, effects := [], «at» := «at» })
        simp only [List.length_map] at h1 h2
        omega
      · show ((settleAttestations (releaseVerifying { s, effects := [], «at» := «at» })).s.tasks.getD k
          default).state = TaskVerifying
        rw [SettleAttest.settleAttestations_verifying _ hNR hkv]
        exact hkv
    · exact absurd h (hno j)
  · exact h

/-- The carried joins write neither a state nor a wait: a task of the last pass's input verifies where one of the
settle's stepping does. -/
theorem settleInput_verifies (s : State) («at» : Core.Time) (hs : Inv s)
    (hid : IdsPositive (step s (NewSettle «at»)).2) :
    aTaskVerifies (settleInput s «at»).s.tasks = aTaskVerifies (settleFix s «at»).s.tasks := by
  obtain ⟨ht5, -⟩ := settleInput_fix s «at» hs hid
  rw [aTaskVerifies_states, aTaskVerifies_states, ht5, List.map_map]
  congr 1
  apply List.map_congr_left
  intro t _
  exact (joinedTask_state_wait t).1

/-- **The state the settle's last pass reads**: each wait for a verifying has a task that verifies. -/
theorem settleInput_holds (s : State) («at» : Core.Time) (hs : Inv s) (hid : IdsPositive (step s (NewSettle «at»)).2) :
    ∀ j, ((settleInput s «at»).s.tasks.getD j default).wait = WaitVerifying →
      aTaskVerifies (settleInput s «at»).s.tasks = true := by
  obtain ⟨ht5, -⟩ := settleInput_fix s «at» hs hid
  intro j hw
  rw [ht5, getD_map_joined, (joinedTask_state_wait _).2] at hw
  rw [settleInput_verifies s «at» hs hid]
  exact settleFix_holds s «at» hs.1.1.1 j hw

/-- **The settle's last pass where no task verifies** holds no task: it returns, rejoins or keeps each task
(`returnLacking_tasks`), so each task is moved as `CloseMoved` says, and none waits for a verifying: a kept one waited
for none (`settleInput_holds`), a returned one waits for nothing, its agent or its join, and a rejoined one waits for
its join. -/
theorem lastPass_unverified (s : State) («at» : Core.Time) (hs : Inv s) (hid : IdsPositive (step s (NewSettle «at»)).2)
    (hv : aTaskVerifies (settleInput s «at»).s.tasks = false) (j : Nat) :
    CloseMoved ((settleInput s «at»).s.tasks.getD j default)
        ((returnLacking (settleInput s «at»)).s.tasks.getD j default) ∧
      ((returnLacking (settleInput s «at»)).s.tasks.getD j default).wait ≠ WaitVerifying := by
  have hc5 : Rows.Contract (settleInput s «at»).s := settleInput_contract s «at» hs.1.1
  obtain ⟨hlen6, hall6⟩ := returnLacking_tasks (settleInput s «at») hc5
  have hA5 := settleInput_holds s «at» hs hid
  generalize settleInput s «at» = A5 at hc5 hlen6 hall6 hA5 hv ⊢
  by_cases hj : j < A5.s.tasks.length
  · obtain ⟨hR, hJ, hK, -, hW⟩ := hall6 j hj
    have hX : (A5.s.tasks.getD j default).wait ≠ WaitVerifying := fun h => by
      rw [hA5 j h] at hv; exact absurd hv (by decide)
    cases hrl : returnsLacking A5.s (A5.s.tasks.getD j default)
    · cases hru : rejoinsUnread A5.s (A5.s.tasks.getD j default)
      · rw [hK hrl hru]
        exact ⟨Or.inl rfl, hX⟩
      · obtain ⟨h1, h2⟩ := hJ hru hv
        cases hok : (stepAt (A5.s.tasks.getD j default) (firstAttesting (A5.s.tasks.getD j default))).2
        · rw [h2 hok]
          exact ⟨Or.inl rfl, hX⟩
        · rw [h1 hok]
          have hm := lastPassMoved_of_rejoined (A5.s.tasks.getD j default)
          exact ⟨Or.inr ⟨hm.1, state_of_rejoinsUnread hru, Or.inl hm.2⟩,
            fun h => absurd (show WaitJoin = WaitVerifying from h) (by decide)⟩
    · cases hy : (readInputs A5.s (A5.s.tasks.getD j default)).2
      · have he := (hW hrl hv hy).1
        have hm := lastPassMoved_of_joinReturned he
        refine ⟨Or.inr ⟨hm.1, state_of_returnsLacking hrl, Or.inl hm.2⟩, ?_⟩
        unfold JoinReturnedBy at he
        rw [he]
        exact fun h => absurd (show WaitJoin = WaitVerifying from h) (by decide)
      · have hm := lastPassMoved_of_returned (hR hrl hv hy)
        obtain ⟨w, hw', he⟩ := hR hrl hv hy
        refine ⟨Or.inr ⟨hm.1, state_of_returnsLacking hrl, Or.inl hm.2⟩, ?_⟩
        rw [he]
        rcases hw' with rfl | rfl
        · exact fun h => absurd (show ("" : String) = WaitVerifying from h) (by decide)
        · exact fun h => absurd (show WaitAgent = WaitVerifying from h) (by decide)
  · have hj6 : ¬ j < (returnLacking A5).s.tasks.length := by rw [hlen6]; exact hj
    have e5 : A5.s.tasks.getD j default = default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj), Option.getD_none]
    have e6 : (returnLacking A5).s.tasks.getD j default = default := by
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj6), Option.getD_none]
    rw [e5, e6]
    exact ⟨Or.inl rfl, by decide⟩

end Close
end Progress
end Workflow
