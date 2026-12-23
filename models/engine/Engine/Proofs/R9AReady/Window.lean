import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.R9AReady.SendStamp

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet R9A

/-- Matching endpoint run and mode epochs identify the same uninterrupted
lease, because neither coordinate can decrease between their samples. -/
theorem sentCurrentWindow (r : Runner Original) (input : InputTrace) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (send finish id : Nat) (ticket : StartClock)
    (stored : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (last : (timed (r.state finish)).current ticket.key)
    (exactMode : ∀ row, (world (r.state finish)).dispatch.issues ticket.key.issue = some row →
      row.modeEpoch = (project r input).attemptMode id) :
    (∀ n, send ≤ n → n ≤ finish → (timed (r.state n)).current ticket.key) ∧
    ∀ n, send ≤ n → n ≤ finish → ∀ row, (world (r.state n)).dispatch.issues ticket.key.issue = some row →
      row.modeEpoch = (project r input).attemptMode id := by
  obtain ⟨_, ⟨initial, initialRead, initialKey, initialActive⟩, _⟩ := exactSendPassesEpoch r cfg send id ticket stored sent
  obtain ⟨_, _, _, sendRow, sendRead, sendMode⟩ := sentExecutionStamp r input boot cfg send id ticket stored sent
  have sameInitial := Option.some.inj (sendRead.symm.trans initialRead)
  subst sendRow
  obtain ⟨finalRow, finalRead, finalKey, _⟩ := last
  have between (n : Nat) (fromSend : send ≤ n) (toEnd : n ≤ finish) (row : Issue)
      (read : (world (r.state n)).dispatch.issues ticket.key.issue = some row) :
      row.row.basis.epoch = ticket.key.epoch ∧ row.modeEpoch = (project r input).attemptMode id := by
    obtain ⟨before, beforeRead, firstRun, firstMode⟩ := issueEpochsNeverDecrease r send ticket.key.issue initial initialRead n fromSend
    have sameBefore := Option.some.inj (beforeRead.symm.trans read)
    subst before
    obtain ⟨after, afterRead, lastRun, lastMode⟩ := issueEpochsNeverDecrease r n ticket.key.issue row read finish toEnd
    have sameAfter := Option.some.inj (afterRead.symm.trans finalRead)
    subst after
    have firstKey : ticket.key.epoch = initial.row.basis.epoch := congrArg EscalationKey.epoch initialKey
    have lastKey : ticket.key.epoch = finalRow.row.basis.epoch := congrArg EscalationKey.epoch finalKey
    have lastModeExact := exactMode _ finalRead
    exact ⟨Nat.le_antisymm (by rwa [← lastKey] at lastRun) (by rwa [firstKey]),
      Nat.le_antisymm (by rwa [lastModeExact] at lastMode) (by rwa [← sendMode])⟩
  refine ⟨?_, fun n lower upper row read => (between n lower upper row read).2⟩
  intro n lower upper
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le lower
  clear lower
  induction d with
  | zero => exact ⟨initial, initialRead, initialKey, initialActive⟩
  | succ d prior =>
    obtain ⟨old, read, _, active⟩ := prior (by omega)
    obtain ⟨next, nextRead, _, _, remains⟩ := currentRowsAt r (send + d) ticket.key.issue old read
    have beforeEpoch := (between (send + d) (by omega) (by omega) old read).1
    have nextEpoch := (between (send + (d + 1)) (by omega) upper next nextRead).1
    exact ⟨next, nextRead, congrArg (EscalationKey.mk ticket.key.issue) nextEpoch.symm,
      remains active (nextEpoch.trans beforeEpoch.symm)⟩

#print axioms sentCurrentWindow

end Engine.V7.Contracts.Proofs.R9AReady
