import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

abbrev CurrentWorld (w : World) (key : EscalationKey) : Prop :=
  ∃ row, w.dispatch.issues key.issue = some row ∧ key = row.key key.issue ∧ row.active

def StoppedWorld (s t : World) (key : EscalationKey) : Prop :=
  ∃ row actor, s.dispatch.issues key.issue = some row ∧ key = row.key key.issue ∧
    t.dispatch.issues key.issue = some (row.withStop key actor)

def ClosedWorld (s t : World) (key : EscalationKey) (epoch : Nat) : Prop :=
  ∃ row, s.dispatch.issues key.issue = some row ∧ key = row.key key.issue ∧ row.modeEpoch = epoch ∧
    t.dispatch.issues key.issue = some { row with row := row.row.edit .done true, closed := some key }

theorem currentFromSameRows {s t : World} {key : EscalationKey}
    (same : t.dispatch.issues = s.dispatch.issues) (live : CurrentWorld s key) : CurrentWorld t key := by
  obtain ⟨row, found, exactKey, active⟩ := live
  exact ⟨row, (congrFun same _).trans found, exactKey, active⟩

theorem currentFromFreshRow {s t : World} {key : EscalationKey} {i : Nat} {row : Issue}
    (absent : s.dispatch.issues i = none) (saved : t.dispatch.issues = put s.dispatch.issues i (some row))
    (live : CurrentWorld s key) : CurrentWorld t key := by
  obtain ⟨old, found, exactKey, active⟩ := live
  have other : key.issue ≠ i := by intro same; rw [same, absent] at found; cases found
  exact ⟨old, by rw [saved]; simpa [put, other] using found, exactKey, active⟩

theorem currentFromEditedRow {s t : World} {key : EscalationKey} {i : Nat} {old row : Issue}
    (found : s.dispatch.issues i = some old) (saved : t.dispatch.issues = put s.dispatch.issues i (some row))
    (kept : old.active → old.key i = row.key i ∧ row.active)
    (live : CurrentWorld s key) : CurrentWorld t key := by
  obtain ⟨current, stored, exactKey, active⟩ := live
  by_cases here : key.issue = i
  · have same := Option.some.inj ((here ▸ stored).symm.trans found)
    subst current
    obtain ⟨keyEq, rowActive⟩ := kept active
    exact ⟨row, by simp [saved, put, here], exactKey.trans (by rwa [here]), rowActive⟩
  · exact ⟨current, by rw [saved]; simpa [put, here] using stored, exactKey, active⟩

theorem currentFromSameRow {s t : World} {key : EscalationKey} {i : Nat} {old row : Issue}
    (found : s.dispatch.issues i = some old) (saved : t.dispatch.issues = put s.dispatch.issues i (some row))
    (same : row.row = old.row) (live : CurrentWorld s key) : CurrentWorld t key :=
  currentFromEditedRow found saved (fun active => ⟨by simp [Issue.key, same], by simpa [Issue.active, same] using active⟩) live

private theorem inactiveAt {row : Issue} {status : IssueStatus} (actual : row.row.status = status)
    (inactive : status ≠ .in_progress ∧ status ≠ .testing ∧ status ≠ .needs_review ∧ status ≠ .retro) : ¬ row.active := by
  intro active
  rw [Issue.active, actual] at active
  rcases active with h | h | h | h
  · exact inactive.1 h
  · exact inactive.2.1 h
  · exact inactive.2.2.1 h
  · exact inactive.2.2.2 h

private theorem grantNeedsTodo {row after : V3.IssueRow} {read : V3.Basis} {grant : V3.Grant}
    (granted : V3.grantAdmission row read true = some (after, grant)) : row.status = .todo := by
  unfold V3.grantAdmission at granted
  split at granted
  · rename_i ready
    exact ready.2.1
  · cases granted

private theorem stopFamilyEndsExactRun {s : World} {key rootKey : EscalationKey} {root : Issue} {actor : StopActor}
    (known : s.dispatch.issues rootKey.issue = some root) (rootScope : rootKey = root.key rootKey.issue)
    (live : CurrentWorld s key) :
    CurrentWorld (s.stopFamily rootKey root actor) key ∨ StoppedWorld s (s.stopFamily rootKey root actor) key := by
  obtain ⟨row, found, scope, active⟩ := live
  by_cases here : key.issue = rootKey.issue
  · have same : row = root := Option.some.inj ((here ▸ found).symm.trans known)
    subst row
    have exactRoot : key = rootKey := (by simpa only [here, ← rootScope] using scope)
    subst rootKey
    exact Or.inr ⟨root, actor, found, scope, by simp [World.stopFamily, put]⟩
  · by_cases child : s.stopDescendant rootKey.issue key.issue = true
    · have openRow : row.row.status ≠ .done := fun done => inactiveAt done (by decide) active
      refine Or.inr ⟨row, actor, found, scope, ?_⟩
      have saved : (s.stopFamily rootKey root actor).dispatch.issues key.issue = some (row.withStop (row.key key.issue) actor) := by
        simp [World.stopFamily, put, here, child, found, openRow]
      rwa [← scope] at saved
    · exact Or.inl ⟨row, by simp [World.stopFamily, put, here, child, found], scope, active⟩

private theorem coreWorldKeepsRun {s t : World} {p e key} (move : Move s p e t)
    (allowed : Fleet.allowCore (.engine e)) (live : CurrentWorld s key) : CurrentWorld t key := by
  cases move <;> try exact currentFromSameRows rfl live <;> try exact (show False from allowed).elim
  case create => exact currentFromFreshRow (by assumption) rfl live
  case resume =>
    expose_names
    exact currentFromEditedRow found rfl (fun active => False.elim (inactiveAt stopped (by decide) active)) live
  case reparent =>
    expose_names
    exact currentFromEditedRow found rfl (fun active => ⟨rfl, active⟩) live
  case recordBasis =>
    expose_names
    exact currentFromSameRow existing rfl rfl live
  case fenceMode =>
    expose_names
    exact currentFromSameRow found rfl rfl live
  all_goals exact (False.elim allowed)

private theorem engineWorldTerminal {s t : V7.State} {p e key} (move : V7.Step s p e t)
    (allowed : Fleet.allowCore e) (live : CurrentWorld s.world key) :
    CurrentWorld t.world key ∨ (p = .dispatch ∧ StoppedWorld s.world t.world key) := by
  cases move <;> try exact Or.inl (currentFromSameRows rfl live)
  case engine => exact Or.inl (coreWorldKeepsRun (by assumption) allowed live)
  case stopForChild =>
    expose_names
    rcases stopFamilyEndsExactRun found epoch live with same | terminal
    · exact Or.inl same
    · exact Or.inr ⟨rfl, terminal⟩

private theorem admissionWorldTerminal {s t : Admission.State} {p e key} (move : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) (live : CurrentWorld s.world key) :
    CurrentWorld t.world key ∨ (p = .dispatch ∧ StoppedWorld s.world t.world key) := by
  cases move <;> try exact Or.inl (currentFromSameRows rfl live)
  case stopWaiting =>
    expose_names
    rcases stopFamilyEndsExactRun (rootKey := x.key i) found rfl live with same | terminal
    · exact Or.inl same
    · exact Or.inr ⟨rfl, terminal⟩
  case answer =>
    unfold Admission.State.answer
    split <;> try exact Or.inl (currentFromSameRows rfl live)
    split <;> try exact Or.inl (currentFromSameRows rfl live)
    split <;> try exact Or.inl (currentFromSameRows rfl live)
    exact Or.inl (currentFromEditedRow (by assumption) rfl
      (fun active => False.elim (inactiveAt (grantNeedsTodo (by assumption)) (by decide) active)) live)
  all_goals exact allowed.elim

private theorem workKeepsRun {s t : WorkState} {p e key} (move : WorkStep s p e t)
    (allowed : Fleet.allowWork e) (live : CurrentWorld s.engine.world key) : CurrentWorld t.engine.world key := by
  cases move <;> try exact currentFromSameRows rfl live <;> try exact (show False from allowed).elim
  case execute =>
    expose_names
    cases duty <;> cases ‹Move _ _ _ _› <;> exact currentFromSameRows rfl live
  all_goals exact (False.elim allowed)

private theorem terminalCommitWorld {s t : World} {req : TerminalRequest} {key}
    (move : TerminalCommit req s t) (live : CurrentWorld s key) :
    CurrentWorld t key ∨ StoppedWorld s t key ∨
      ∃ actor epoch authority, req = .close key actor epoch authority ∧ ClosedWorld s t key epoch := by
  cases req with
  | stop stopped actor epoch attempt =>
    cases move
    rcases stopFamilyEndsExactRun (by assumption) (by assumption) live with same | terminal
    · exact Or.inl same
    · exact Or.inr (Or.inl terminal)
  | close closed actor epoch authority =>
    cases move
    expose_names
    obtain ⟨old, stored, exactKey, active⟩ := live
    by_cases here : key.issue = closed.issue
    · have same : old = x := Option.some.inj ((here ▸ stored).symm.trans found)
      subst old
      have sameKey : key = closed := exactKey.trans (by rw [here]; exact (by assumption : closed = x.key closed.issue).symm)
      subst closed
      exact Or.inr (Or.inr ⟨_, _, _, rfl, x, stored, exactKey, (by assumption : epoch = x.modeEpoch).symm, by simp [put]⟩)
    · exact Or.inl ⟨old, by simpa [put, here] using stored, exactKey, active⟩

def ClosedFleet (s t : Fleet.State) (event : Fleet.Action) (key : EscalationKey) : Prop :=
  ∃ id actor epoch authority, event = .terminal (.answer id) ∧
    s.finalRequests id = some (.close key actor epoch authority) ∧ s.finalReplies id = none ∧
    t.finalReplies id = some .committed ∧ ClosedWorld s.engine.world t.engine.world key epoch

/-- No other fleet writer can end a currently active run. Retiring a
child during a parent stop produces a receipt naming the child, not the parent. -/
theorem fleetTerminalOrCurrent {s t : Fleet.State} {p e key} (move : Fleet.Step s p e t)
    (live : CurrentWorld s.engine.world key) :
    CurrentWorld t.engine.world key ∨ (p = .dispatch ∧ (StoppedWorld s.engine.world t.engine.world key ∨ ClosedFleet s t e key)) := by
  cases move <;> try exact Or.inl (currentFromSameRows rfl live)
  case engine =>
    rcases engineWorldTerminal (by assumption) (by assumption) live with same | ⟨owner, stopped⟩
    · exact Or.inl same
    · exact Or.inr ⟨owner, Or.inl stopped⟩
  case admission =>
    rcases admissionWorldTerminal (by assumption) (by assumption) live with same | ⟨owner, stopped⟩
    · exact Or.inl same
    · exact Or.inr ⟨owner, Or.inl stopped⟩
  case work => exact Or.inl (workKeepsRun (by assumption) (by assumption) live)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> try exact Or.inl (currentFromSameRows rfl live)
    case accept =>
      expose_names
      rcases terminalCommitWorld commit live with same | stopped | ⟨actor, epoch, authority, payload, closed⟩
      · exact Or.inl same
      · exact Or.inr ⟨rfl, Or.inl stopped⟩
      · refine Or.inr ⟨rfl, Or.inr ⟨id, actor, epoch, authority, rfl, payload ▸ sent, pending, ?_, closed⟩⟩
        simp [Fleet.State.applyTerminal, put]
    all_goals expose_names; exact (show False from allowed).elim

#print axioms fleetTerminalOrCurrent

end Engine.V7.Contracts.Proofs.R9BDrain
