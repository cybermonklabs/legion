import Cores.Workflow.ProgressAttestPass
import Cores.Workflow.SignOffEvent
import Cores.Workflow.C5

/-!
# The owner's sign-off keeps the invariant within a fact (INFRA-6532 S4)

The sign-off pass (`settleSignOffs`, `Step.lean`) moves on each task that stands signed off at its owner's acceptance
(`signedOff`: running there, waiting for nothing, at a step), in task order, on every plan, by `moveOn`
(`moveOn_keeps`: on a plan that attests the move records the pass and may hold the task waiting for its attestation at
the merge's gate, which the lemma covers as it covers every move on), then marks the accepted place on the starts that
move emitted (`acceptedMove`, which writes no field the invariant reads and keeps every effect's id,
`ProgressReport.acceptedMove_keeps`): `settleSignOffs_keeps`. A `Settle` runs the pass after the settle of the
attestations (`ProgressEventsWhole.eventKeeps_settle`).

The event `sign_off` (`signOff`, `signOff_cases`) is refused, which adds its refusal alone; or, where the acceptance has
no step before it, changes nothing; or writes the acceptance's row, which no part of the invariant reads
(`ProgressEntry.rows_keeps`), and runs the pass: `eventKeeps_signOff`, the guarantee's case of the event.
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

/-- **The sign-off pass keeps every property of a stepping that its moves keep**: the move on of a task signed off at
its acceptance (`moveOn`, at an index of the list, of a running task at a step), then the mark of the accepted place
(`acceptedMove`). -/
theorem settleSignOffs_of (K : Stepping → Prop)
    (hMove : ∀ st ti c n w, K st → ti < st.s.tasks.length →
      (st.s.tasks.getD ti default).state = TaskRunning →
      (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
      K (moveOn st ti c n w))
    (hAcc : ∀ st p t n, K st → K (acceptedMove p t n st))
    (st : Stepping) (h : K st) : K (settleSignOffs st) := by
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact h
  refine forIn_range_inv K h fun ti b hb => ?_
  dsimp only [Id.run, pure, bind]
  split
  · exact hb
  rename_i hsigned
  have hs : signedOff b.s (b.s.tasks.getD ti default) = true := by simpa using hsigned
  have hS := (SignOffRules.signedOff_iff _ _).mp hs
  generalize entryRun b.s.runs (b.s.tasks.getD ti default).id (b.s.tasks.getD ti default).«at»
    (stepAt (b.s.tasks.getD ti default) (b.s.tasks.getD ti default).«at»).1.role = q
  obtain ⟨entry, _⟩ := q
  dsimp only
  generalize endingOf b.s (b.s.tasks.getD ti default) Accepting _ entry = q
  obtain ⟨_, worked⟩ := q
  dsimp only
  try dsimp only [ForInStep.value]
  exact hAcc _ _ _ _ (hMove _ _ _ _ _ hb (index_lt_of_stepAt hS.1) hS.2.1 hS.1)

/-- **The sign-off pass keeps the invariant within a fact.** -/
theorem settleSignOffs_keeps {P : List (String × Int64)} (st : Stepping) (h : ProgressEntry.Keeps P st) :
    ProgressEntry.Keeps P (settleSignOffs st) :=
  settleSignOffs_of (ProgressEntry.Keeps P)
    (fun _ _ c n w hK hi hr hok => ProgressEntry.moveOn_keeps hK hi (Or.inl ⟨hr, hok⟩) (fun _ hx _ => hx) c n w)
    (fun _ p t n hK => ProgressReport.acceptedMove_keeps hK p t n) st h

/-- What the event `sign_off` answers (`signOff`): its refusal alone, from the state; nothing, where the acceptance has no
step before it; or the sign-off pass over the state with the acceptance's row written. -/
theorem signOff_cases (s : State) (at_ : Core.Time) (task : String) :
    (∃ code words, signOff s at_ task = refuse { s, effects := [], «at» := at_ } 409 code words) ∨
    signOff s at_ task = (s, []) ∨
    ∃ rows : List Row, signOff s at_ task =
      ((settleSignOffs { s := { s with rows }, effects := [], «at» := at_ }).s,
        (settleSignOffs { s := { s with rows }, effects := [], «at» := at_ }).effects) := by
  unfold signOff
  dsimp only
  split
  · exact Or.inl ⟨_, _, rfl⟩
  · split
    · exact Or.inr (Or.inl rfl)
    · exact Or.inr (Or.inr ⟨_, rfl⟩)

/-- **The owner's sign-off keeps the invariant within a fact** (INFRA-6532 S4): `EventKeeps step EventSignOff`. A refusal
adds its refusal alone; a sign-off of an acceptance with no step before it changes nothing; any other writes the
acceptance's row, which no part of the invariant reads, then runs the sign-off pass (`settleSignOffs_keeps`). -/
theorem eventKeeps_signOff : EventKeeps step EventSignOff := by
  intro e s P hk h _ hid
  rw [SignOffEvent.step_signOff_kind hk] at hid ⊢
  have hpend : pendAfter P e = P := by simp [pendAfter, hk, EventAwaitAgent, EventSettleStart, EventSignOff]
  rw [hpend]
  have h0 : ProgressEntry.Keeps P { s, effects := [], «at» := e.«at» } := ProgressEntry.Keeps.start h
  rcases signOff_cases s e.«at» e.signOffTask with ⟨code, words, he⟩ | he | ⟨rows, he⟩ <;> rw [he] at hid ⊢
  · exact ProgressEntry.Keeps.invAt (ProgressEntry.emit_keeps h0 _) hid
  · exact h
  · exact (settleSignOffs_keeps _ (ProgressEntry.rows_keeps h0 rows)).invAt hid

/-- info: 'Workflow.ProgressSignOff.settleSignOffs_of' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleSignOffs_of
/-- info: 'Workflow.ProgressSignOff.settleSignOffs_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleSignOffs_keeps
/-- info: 'Workflow.ProgressSignOff.signOff_cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOff_cases
/-- info: 'Workflow.ProgressSignOff.eventKeeps_signOff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms eventKeeps_signOff

end Workflow.ProgressSignOff
