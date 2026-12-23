import Engine.Proofs.R9.ChoiceHistory

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def IdleSame (s t : TimedFleet.State) : Prop :=
  ∀ key, NativeChoice.idleScope s key ↔ NativeChoice.idleScope t key

private def editIssue (f : TimedFleet.State) (issue : Nat) (row : Issue) : TimedFleet.State :=
  let w := NativeDrain.world f
  { f with fleet := { f.fleet with engine := { f.fleet.engine with world := { w with
    dispatch := { w.dispatch with issues := put w.dispatch.issues issue (some row) } } } } }

private theorem idleMetadataEdit (f : TimedFleet.State) (issue : Nat) (before after : Issue)
    (known : (NativeDrain.world f).dispatch.issues issue = some before) (same : after.row = before.row) :
    IdleSame f (editIssue f issue after) := by
  let t := editIssue f issue after
  have forward i x (found : (NativeDrain.world f).dispatch.issues i = some x) :
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.row = x.row := by
    by_cases scope : i = issue
    · subst i
      have equals := Option.some.inj (known.symm.trans found)
      subst x
      exact ⟨after, by simp [t, editIssue, put], same⟩
    · exact ⟨x, by simpa [t, editIssue, put, scope] using found, rfl⟩
  have backward i y (found : (NativeDrain.world t).dispatch.issues i = some y) :
      ∃ x, (NativeDrain.world f).dispatch.issues i = some x ∧ x.row = y.row := by
    by_cases scope : i = issue
    · subst i
      have equals : after = y := Option.some.inj (by simpa [t, editIssue, put] using found)
      subst y
      exact ⟨before, known, same.symm⟩
    · exact ⟨y, by simpa [t, editIssue, put, scope] using found, rfl⟩
  have forwardCurrent key (current : f.current key) : t.current key := by
    obtain ⟨x, found, keyed, active⟩ := current
    obtain ⟨y, stored, operational⟩ := forward key.issue x found
    exact ⟨y, stored, by simpa [Issue.key, operational] using keyed,
      by simpa [Issue.active, operational] using active⟩
  have backwardCurrent key (current : t.current key) : f.current key := by
    obtain ⟨y, found, keyed, active⟩ := current
    obtain ⟨x, stored, operational⟩ := backward key.issue y found
    exact ⟨x, stored, by simpa [Issue.key, operational] using keyed,
      by simpa [Issue.active, operational] using active⟩
  have forwardParent (key : ParentDutyKey) (parent : key.current (NativeDrain.world f)) :
      key.current (NativeDrain.world t) := by
    obtain ⟨linked, p, c, pStored, cStored, pKey, cKey, pLive, slots⟩ := parent
    obtain ⟨p', pNew, pRow⟩ := forward _ p pStored
    obtain ⟨c', cNew, cRow⟩ := forward _ c cStored
    exact ⟨linked, p', c', pNew, cNew, by simpa [Issue.key, pRow] using pKey,
      by simpa [Issue.key, cRow] using cKey, by simpa [Issue.active, pRow] using pLive, slots⟩
  have backwardParent (key : ParentDutyKey) (parent : key.current (NativeDrain.world t)) :
      key.current (NativeDrain.world f) := by
    obtain ⟨linked, p, c, pStored, cStored, pKey, cKey, pLive, slots⟩ := parent
    obtain ⟨p', pNew, pRow⟩ := backward _ p pStored
    obtain ⟨c', cNew, cRow⟩ := backward _ c cStored
    exact ⟨linked, p', c', pNew, cNew, by simpa [Issue.key, pRow] using pKey,
      by simpa [Issue.key, cRow] using cKey, by simpa [Issue.active, pRow] using pLive, slots⟩
  intro key
  constructor
  · rintro ⟨live, admitted, waits, terminal, duties⟩
    refine ⟨forwardCurrent key live, admitted, waits, terminal, ?_⟩
    intro duty opened
    apply duties duty
    cases duty with
    | work id => exact opened
    | refusal id => exact opened
    | parent id => exact ⟨opened.1, backwardParent id opened.2.1, opened.2.2⟩
  · rintro ⟨live, admitted, waits, terminal, duties⟩
    refine ⟨backwardCurrent key live, admitted, waits, terminal, ?_⟩
    intro duty opened
    apply duties duty
    cases duty with
    | work id => exact opened
    | refusal id => exact opened
    | parent id => exact ⟨opened.1, forwardParent id opened.2.1, opened.2.2⟩

/-- A native fence, finish or abort rewrites only the issue's mode
metadata, not the conditions that made the reader idle. -/
theorem nativeReflectKeepsIdleScope (f : TimedFleet.State) (issue : Nat) (row : Issue)
    (mode : OpaqueModeDrain.Mode) (epoch : Nat)
    (known : (NativeDrain.world f).dispatch.issues issue = some row) :
    ∀ key, NativeChoice.idleScope f key ↔ NativeChoice.idleScope (NativeDrain.reflect f issue row mode epoch) key :=
  idleMetadataEdit f issue row { row with modeEpoch := epoch, stepless := decide (mode = .a2) } known rfl

#print axioms nativeReflectKeepsIdleScope

end Engine.V7.Contracts.Proofs.R9
