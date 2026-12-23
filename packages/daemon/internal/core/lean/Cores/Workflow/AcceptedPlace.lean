import Cores.Workflow.SignOffRules
import Cores.Workflow.SettleAttest

/-!
# The start a sign-off's move enters names the step the owner accepted (INFRA-6532 S4)

LEGION's decision of 2026-12-18 (00:59Z, and 01:16Z on the busy agent): the workflow core's start effect names the
owner's sign-off. `Owe.accepted` is the place of the step the sign-off accepted, set on the start of the step a
sign-off's move enters, an `owe_task` or the `await_agent` that holds it for its busy agent, and 0 on every other owe.

Two moves make a sign-off: the sign-off pass (`settleSignOffs`, the rule `SignOffRules.SignOffOne`), and, where the
merge's gate held that move, the attestation pass's move out of an owner's acceptance (`settlePass`, the rule
`SettleAttest.MovedStep`); each round of the attestation settle runs both (`attestRound`). Each rule now states the
move's effects with the place marked (`markAccepted`, `acceptedEffects`). `signOffOne_names` and `movedStep_names` read
the rules: every start of the moved task that the move
emits carries the place before the acceptance, and on a sign-off that place is a step of the task's line, the step the
owner accepted. `copy_signOffs_name` and `copy_attestation_moves_name` hold them of the copy's passes at every stepping
whose task ids are distinct, through the rules' proofs (`SignOffRules.signOffs_settled`, `SettleAttest.settle_chain`).
That every other owe carries 0 is `AcceptedOnly.only_signOffs_name`.
-/

namespace Workflow

namespace AcceptedPlace

open SignOffRules SettleAttest

/-- Each start of task `id` among the effects from `n` on, an `owe_task` or an `await_agent`, carries `a`. -/
def StartsName (effs : List Effect) (n : Nat) (id : String) (a : Int64) : Prop :=
  ∀ f ∈ effs.drop n, (f.kind = EffectOweTask ∨ f.kind = EffectAwaitAgent) → f.owe.task = id → f.owe.accepted = a

/-- The mark names `a` on every start of `id` it reaches. -/
theorem markAccepted_names (l : List Effect) (n : Nat) (id : String) (a : Int64) :
    StartsName (markAccepted l n id a) n id a := by
  intro f hf hk ht
  unfold markAccepted at hf
  rw [List.drop_append, List.drop_of_length_le (List.length_take_le n l), List.nil_append] at hf
  obtain ⟨g, -, rfl⟩ := List.mem_map.mp (List.mem_of_mem_drop hf)
  exact acceptedMark_start id a g hk ht

/-- S4's sign-off, of task `T` from `X` to `Y`: each start of `T` the move emits names `T`'s place before the
acceptance, the place whose next place is the acceptance (the step the owner accepted; no step where the acceptance is
`T`'s first, Go's `acceptedMove` names that place all the same). -/
def SignOffNames (X Y : Stepping) (T : Task) : Prop :=
  StartsName Y.effects X.effects.length T.id (T.«at» - 1) ∧ (stepAt T (T.«at» - 1 + 1)).1.phase = Accepting

/-- The sign-off pass's rule names the accepted place: every start a sign-off's move emits carries the place of the
step the owner accepted. A move the merge's gate holds emits no start. -/
theorem signOffOne_names {k : Nat} {X Y : Stepping} (h : SignOffOne k X Y) (hk : k < X.s.tasks.length)
    (hs : SignedOff X.s (X.s.tasks.getD k default)) : SignOffNames X Y (X.s.tasks.getD k default) := by
  refine ⟨?_, ?_⟩
  · cases hp : (passAttested X k).1
    · obtain ⟨-, effs, -, hY⟩ := (h.1 hs).1 hp
      rw [hY]
      exact markAccepted_names _ _ _ _
    · intro f hf hkind _
      rw [(h.1 hs).2 hp] at hf
      obtain ⟨l, he, hq⟩ := held_quiet (E := endStepOf (workedEnd (AcceptanceEnd X.s (X.s.tasks.getD k default))))
        hk hp rfl
      rw [he, List.drop_left] at hf
      rcases hkind with h2 | h2
      · exact absurd h2 (hq f hf).1
      · exact absurd h2 (hq f hf).2
  · rw [Int64.sub_add_cancel]
    exact hs.2.2.2.1

/-- The attestation settle's rule names the accepted place of a move out of an owner's acceptance: every start the
move emits carries the place before the acceptance. -/
theorem movedStep_names {st : Stepping} {k : Nat} {X Y : Stepping} (h : MovedStep st k X Y)
    (hg : ¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt X k)
    (hph : (stepAt (st.s.tasks.getD k default) (st.s.tasks.getD k default).«at»).1.phase = Accepting) :
    StartsName Y.effects X.effects.length (st.s.tasks.getD k default).id
      ((st.s.tasks.getD k default).«at» - 1) := by
  unfold MovedStep at h
  dsimp only at h
  obtain ⟨-, -, -, effs, -, hY⟩ := h.1 hg
  rw [hY]
  unfold acceptedEffects
  simp only [hph, beq_self_eq_true, ↓reduceIte]
  exact markAccepted_names _ _ _ _

/-- The copy's sign-off pass names the accepted place, at every stepping whose task ids are distinct: along the pass
(`settleSignOffs`), each task signed off when the pass reaches it is moved by a move whose starts name the step the
owner accepted. The moves of the attestation pass that each round of the settle runs with it are the attestation
pass's, named by `movedStep_names` (INFRA-6532 S4). -/
theorem copy_signOffs_name (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (hl : st.s.lingers = false)
    (hh : ¬ AcceptanceHeld st.s) :
    ∃ X : Nat → Stepping, X 0 = st ∧ X st.s.tasks.length = settleSignOffs st ∧
      ∀ k < st.s.tasks.length, SignedOff (X k).s ((X k).s.tasks.getD k default) →
        SignOffNames (X k) (X (k + 1)) ((X k).s.tasks.getD k default) := by
  obtain ⟨X, h0, hn, hX, -, -⟩ := SignOffRules.signOffs_soFar st hN hl hh
  have hlen : ∀ m, m ≤ st.s.tasks.length → (X m).s.tasks.length = st.s.tasks.length := by
    intro m
    induction m with
    | zero => intro _; rw [h0]
    | succ m ih =>
      intro hm
      exact (signOffOne_frame (hX m (by omega))).2.trans (ih (by omega))
  exact ⟨X, h0, hn, fun k hk hs => signOffOne_names (hX k hk) (by rw [hlen k (by omega)]; exact hk) hs⟩

/-- The copy's attestation pass names the accepted place, at every stepping whose task ids are distinct: along the
pass (`settlePass`), each task that moves on by the rule out of an owner's acceptance, where the merge's gate lets it
through, is moved by a move whose starts name the place before the acceptance. -/
theorem copy_attestation_moves_name (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (ha : st.s.attests = true) (hl : st.s.lingers = false) :
    ∃ X : Nat → Stepping, X (finishedTasks st.s).length = settlePass st ∧
      ∀ k < (finishedTasks st.s).length, SettleAttest.MovesOn st.s (st.s.tasks.getD k default) →
        (¬ GateRead (st.s.tasks.getD k default) ∨ GateOpensAt (X k) k) →
        (stepAt (st.s.tasks.getD k default) (st.s.tasks.getD k default).«at»).1.phase = Accepting →
        StartsName (X (k + 1)).effects (X k).effects.length (st.s.tasks.getD k default).id
          ((st.s.tasks.getD k default).«at» - 1) := by
  obtain ⟨X, -, -, -, hend, hs, -⟩ := settle_chain st hN ha hl
  exact ⟨X, hend, fun k hk hm hg hph => movedStep_names ((hs k hk).2.1 hm) hg hph⟩

/-- info: 'Workflow.AcceptedPlace.markAccepted_names' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms markAccepted_names
/-- info: 'Workflow.AcceptedPlace.signOffOne_names' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffOne_names
/-- info: 'Workflow.AcceptedPlace.movedStep_names' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms movedStep_names
/-- info: 'Workflow.AcceptedPlace.copy_signOffs_name' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_signOffs_name
/--
info: 'Workflow.AcceptedPlace.copy_attestation_moves_name' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms copy_attestation_moves_name

end AcceptedPlace

end Workflow
