import Cores.Workflow.ProgressAttestPass
import Cores.Workflow.SignOffEvent
import Cores.Workflow.C5
import Cores.Workflow.SignOffRest

/-!
# The owner's sign-off keeps the invariant within a fact (INFRA-6532 S4)

The sign-off pass (`settleSignOffs`, `Step.lean`) moves on each task that stands signed off at its owner's acceptance
(`signedOff`: running there, waiting for nothing, at a step), in task order, on every plan, by `moveOn`
(`moveOn_keeps`: on a plan that attests the move records the pass and may hold the task waiting for its attestation at
the merge's gate, which the lemma covers as it covers every move on), then marks the accepted place on the starts that
move emitted (`acceptedMove`, which writes no field the invariant reads and keeps every effect's id,
`ProgressReport.acceptedMove_keeps`). The settle and the sign-off event run the pass to rest, the attestation settle
between its rounds (`settleSignOffsToRest`, `settleSignOffsToRest_keeps`); a `Settle` runs it after the settle of the
attestations (`ProgressEventsWhole.eventKeeps_settle`).

The event `sign_off` (`signOff`, `signOff_cases`) is refused, which adds its refusal alone; or writes the acceptance's
row, which no part of the invariant reads (`ProgressEntry.rows_keeps`), and runs the pass: `eventKeeps_signOff`, the
guarantee's case of the event.
-/

namespace Workflow.ProgressSignOff

open Workflow Progress

/-- A task the sign-off pass reads at a step stands at an index of the list: past the list, the default task stands at
no step. -/
theorem index_lt_of_stepAt {l : List Task} {i : Nat}
    (h : (stepAt (l.getD i default) (l.getD i default).«at»).2 = true) : i < l.length := by
  refine Classical.byContradiction fun hge => ?_
  have hd : l.getD i default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (by omega), Option.getD_none]
  rw [hd, stepAt_nil rfl] at h
  exact absurd h (by decide)

/-- **The sign-off pass's loop keeps every property of a stepping that its moves keep**: the move on of a task signed off
at its acceptance (`moveOn`, at an index of the list, of a running task at a step), then the mark of the accepted place
(`acceptedMove`). -/
theorem signOffLoop_of (K : Stepping → Prop)
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st))
    (st : Stepping) (h : K st) : K (signOffLoop st) :=
  SignOffRest.signOffLoop_guarded K
    (fun b ti t hb hcur hs =>
      have hS := (SignOffRules.signedOff_iff _ _).mp hs
      have hr : (b.s.tasks.getD ti default).state = TaskRunning := by rw [hcur]; exact hS.2.1
      have hok : (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).2 = true := by
        rw [hcur]; exact hS.1
      hAcc _ _ _ _ (hMove b ti _ _ _ hb (index_lt_of_stepAt hok) hr hok))
    st h

/-- The sign-off pass run to rest only adds effects, keeping their ids: the pass's moves, and the attestation settle's
between its rounds. -/
theorem grows_settleSignOffsToRest (st : Stepping) : ProgressEntry.Grows st (settleSignOffsToRest st) :=
  SignOffRest.settleSignOffsToRest_induct (ProgressEntry.Grows st)
    (fun y hy => signOffLoop_of (ProgressEntry.Grows st)
      (fun x ti c n w hx _ _ _ => hx.trans (ProgressEntry.grows_moveOn x ti c n w))
      (fun x p t n hx => hx.trans (ProgressReport.grows_acceptedMove p t n x)) y hy)
    (fun _ _ hy _ _ => hy.trans (ProgressReport.settleAttestations_grows _)) st (ProgressEntry.Grows.refl st)

/-- **The sign-off pass run to rest keeps the invariant within a fact**: the pass's moves of a running task at a step,
and the attestation settle between its rounds (`ProgressReport.settleAttestations_keeps`). -/
theorem settleSignOffsToRest_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settleSignOffsToRest st) :=
  SignOffRest.settleSignOffsToRest_induct (ProgressEntry.Keeps P)
    (fun y hy => signOffLoop_of (ProgressEntry.Keeps P)
      (fun _ _ c n w hK hi hr hok => ProgressEntry.moveOn_keeps hK hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
      (fun _ p t n hK => ProgressReport.acceptedMove_keeps hK p t n) y hy)
    (fun _ _ hy _ _ => ProgressReport.settleAttestations_keeps _ hy) st h

/-- What the event `sign_off` answers (`signOff`): its refusal alone, from the state; or the sign-off pass run to rest
over the state with the acceptance's row written, an acceptance that is the task's first step included. -/
theorem signOff_cases (s : State) (at_ : Core.Time) (task : String) :
    (∃ code words, signOff s at_ task = refuse { s, effects := [], «at» := at_ } 409 code words) ∨
    ∃ rows : List Row, signOff s at_ task =
      ((settleSignOffsToRest { s := { s with rows }, effects := [], «at» := at_ }).s,
        (settleSignOffsToRest { s := { s with rows }, effects := [], «at» := at_ }).effects) := by
  unfold signOff
  dsimp only
  split
  · exact Or.inl ⟨_, _, rfl⟩
  · exact Or.inr ⟨_, rfl⟩

/-- **The owner's sign-off keeps the invariant within a fact** (INFRA-6532 S4): `EventKeeps step EventSignOff`. A refusal
adds its refusal alone; any other writes the acceptance's row, which no part of the invariant reads, then runs the
sign-off pass to rest (`settleSignOffsToRest_keeps`). -/
theorem eventKeeps_signOff : EventKeeps step EventSignOff := by
  intro e s P hk h _ hid
  rw [SignOffEvent.step_signOff_kind hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventSignOff]
  rw [hpend]
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  rcases signOff_cases s e.«at» e.signOffTask with ⟨code, words, he⟩ | ⟨rows, he⟩ <;> rw [he] at hid ⊢
  · exact ProgressEntry.Keeps.invAt (ProgressEntry.emit_keeps h0 _) hid
  · exact (settleSignOffsToRest_keeps _ (ProgressEntry.rows_keeps h0 rows)).invAt hid

/-- info: 'Workflow.ProgressSignOff.signOffLoop_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffLoop_of
/--
info: 'Workflow.ProgressSignOff.grows_settleSignOffsToRestToRest' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms grows_settleSignOffsToRest
/--
info: 'Workflow.ProgressSignOff.settleSignOffsToRest_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms settleSignOffsToRest_keeps
/-- info: 'Workflow.ProgressSignOff.signOff_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_cases
/-- info: 'Workflow.ProgressSignOff.eventKeeps_signOff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_signOff

end Workflow.ProgressSignOff
