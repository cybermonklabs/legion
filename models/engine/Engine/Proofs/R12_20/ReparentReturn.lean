import Engine.Proofs.R12b.ParentScript

namespace Engine.V7.Proofs.R12_20

open Engine.V6 Contracts TimedFleet R12b.ParentTrace FairContinuation

private def authorChoice : ParentChoice := ⟨0, 3, 0, .takeWork⟩
private def destinationRow : V3.IssueRow := ⟨.todo, false, ⟨0, 0⟩⟩

private def advance (s : RuleRunner.State) (a : V7.Action) (eng : V7.State) : RuleRunner.State :=
  let e : TimedFleet.Event := .base (.engine a)
  let f := s.fleet.afterBase (.engine a) { s.fleet.fleet with engine := eng }
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private theorem baseAdvance {s : RuleRunner.State} {p : Part} {a : V7.Action} {eng : V7.State}
    (step : V7.Step (fleet s).engine p a eng) (allowed : Fleet.allowCore a) (gate : (fleet s).engineGate a)
    (regular : TimedFleet.regular (.engine a)) (guard : s.fleet.baseGuard (.engine a))
    (mode : s.modeIssue = none) (gap : s.gap = none)
    (native : Original.permitsNativeFleet s (.base (.engine a)) (advance s a eng).fleet)
    (drain : Original.permitsDrainFleet s (.base (.engine a)) (advance s a eng).fleet) :
    RuleRunner.Step Original s p (.fleet (.base (.engine a))) (advance s a eng) :=
  .fleet _ (.native (.base _ _ _ _ (.engine _ _ _ _ step allowed gate) regular guard))
    (by intro i h; rw [mode] at h; cases h) gap trivial (Or.inl rfl) native drain

private def authored (merge : OpaqueMerge.State) :=
  let s := personWaitingDelivered merge
  let eng := (fleet s).engine
  advance s (.decide duty) { eng with parentChoices := put eng.parentChoices duty (some authorChoice) }

private def committed (merge : OpaqueMerge.State) :=
  let s := authored merge
  let eng := (fleet s).engine
  advance s (.commitParentChoice duty) { eng with decisions := put eng.decisions duty (some .takeWork) }

private def created (merge : OpaqueMerge.State) :=
  let s := committed merge
  let eng := (fleet s).engine
  let w := eng.world
  advance s (.engine (.create 2)) { eng with world := { w with dispatch := w.dispatch.createIssue 2 none destinationRow } }

private def rowFor (s : RuleRunner.State) (i : Nat) : Issue :=
  ((world s).dispatch.issues i).getD { row := destinationRow }

private def moveChild (s : RuleRunner.State) (parent : Nat) : RuleRunner.State :=
  let eng := (fleet s).engine
  let w := eng.world
  let row := rowFor s 1
  advance s (.engine (.reparented 1)) { eng with world := { w with dispatch := { w.dispatch with
    parents := put w.dispatch.parents 1 (some parent)
    issues := put w.dispatch.issues 1 (some { row with row := row.row.edit row.row.status false }) } } }

private def outward (merge : OpaqueMerge.State) := moveChild (created merge) 2
private def cancelled (merge : OpaqueMerge.State) :=
  let s := outward merge
  let eng := (fleet s).engine
  advance s (.cancelParentChoice duty) { eng with cancelledChoices := put eng.cancelledChoices duty (some .childMoved) }

def parentReturns (merge : OpaqueMerge.State) := moveChild (cancelled merge) 0

private theorem ordinaryDrain {s : RuleRunner.State} {a : V7.Action} {eng : V7.State}
    (configured : s.native.limits = some {})
    (frame : ∀ i row, (world s).dispatch.issues i = some row → ∃ next,
      (world (advance s a eng)).dispatch.issues i = some next ∧ next.modeEpoch = row.modeEpoch ∧ next.stepless = row.stepless)
    (clean : ∀ i addr e, NativeDrain.captureQueue s.native.drain s.fleet (advance s a eng).fleet (.base (.engine a)) i addr = some e → False)
    (blank : ∀ i addr, NativeDrain.captureCommit s.fleet (advance s a eng).fleet (.base (.engine a)) i addr = true → False) :
    Original.permitsDrainFleet s (.base (.engine a)) (advance s a eng).fleet := by
  rw [RuleRunner.Rules.permitsDrainFleet, configured]
  exact ⟨frame, (fun i addr e seen => (clean i addr e seen).elim), fun i addr seen => (blank i addr seen).elim⟩

private theorem movedDrain {s : RuleRunner.State} (configured : s.native.limits = some {})
    (stored : (world s).dispatch.issues 1 = some (rowFor s 1)) (parent : Nat) :
    Original.permitsDrainFleet s (.base (.engine (.engine (.reparented 1)))) (moveChild s parent).fleet := by
  apply ordinaryDrain configured
  · intro i row found
    by_cases child : i = 1
    · subst i
      have same := Option.some.inj (found.symm.trans stored)
      subst row
      exact ⟨_, rfl, rfl, rfl⟩
    · refine ⟨row, ?_, rfl, rfl⟩
      change put (world s).dispatch.issues 1 _ i = some row
      simpa [put, child] using found
  · rintro i ⟨kind, id⟩ e h; cases kind <;> cases h
  · rintro i ⟨kind, id⟩ h; cases kind <;> cases h

private theorem selectedReparent {s : RuleRunner.State} (configured : s.native.limits = some {})
    (mode : s.modeIssue = none) (gap : s.gap = none) (empty : s.native.pendingInput = none)
    (parent : Nat) (distinct : 1 ≠ parent) (stored : (world s).dispatch.issues 1 = some (rowFor s 1))
    (existsParent : (world s).dispatch.issues parent = some (rowFor s parent)) :
    RuleRunner.Step Original s .dispatch (.fleet (.base (.engine (.engine (.reparented 1))))) (moveChild s parent) := by
  apply baseAdvance (.engine _ _ _ _ (.reparent _ 1 parent _ _ _ stored existsParent distinct rfl) rfl)
    trivial trivial trivial trivial mode gap
  · simp only [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, empty], trivial⟩
  · exact movedDrain configured stored parent

/-- The Original can durably commit a choice, cancel it while the child is
elsewhere, and see the same exact child run return. -/
private theorem returnEdges (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (personWaitingDelivered merge) .agent
      (.fleet (.base (.engine (.decide duty)))) (authored merge) ∧
    RuleRunner.Step Original (authored merge) .dispatch
      (.fleet (.base (.engine (.commitParentChoice duty)))) (committed merge) ∧
    RuleRunner.Step Original (committed merge) .dispatch
      (.fleet (.base (.engine (.engine (.create 2))))) (created merge) ∧
    RuleRunner.Step Original (created merge) .dispatch
      (.fleet (.base (.engine (.engine (.reparented 1))))) (outward merge) ∧
    RuleRunner.Step Original (outward merge) .dispatch
      (.fleet (.base (.engine (.cancelParentChoice duty)))) (cancelled merge) ∧
    RuleRunner.Step Original (cancelled merge) .dispatch
      (.fleet (.base (.engine (.engine (.reparented 1))))) (parentReturns merge) := by
  have h1 : RuleRunner.Step Original (personWaitingDelivered merge) .agent (.fleet (.base (.engine (.decide duty)))) (authored merge) := by
    have stays : duty.current (world (personWaitingDelivered merge)) :=
      ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => by change 1 ∉ [0]; decide⟩
    apply baseAdvance (.parentDecides _ duty ⟨1, 2⟩ _ authorChoice rfl stays rfl rfl rfl ⟨rfl, rfl⟩ rfl)
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := personWaitingDelivered merge) rfl
    · intro i row found; exact ⟨row, found, rfl, rfl⟩
    · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
    · rintro i ⟨kind, id⟩ h; cases kind <;> cases h
  have h2 : RuleRunner.Step Original (authored merge) .dispatch (.fleet (.base (.engine (.commitParentChoice duty)))) (committed merge) := by
    have stays : duty.current (world (authored merge)) :=
      ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => by change 1 ∉ [0]; decide⟩
    apply baseAdvance (.commitParentChoice _ duty authorChoice _ rfl stays rfl rfl rfl ⟨rfl, rfl⟩ rfl rfl (by decide))
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := authored merge) rfl
    · intro i row found; exact ⟨row, found, rfl, rfl⟩
    · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
    · rintro i ⟨kind, id⟩ h; cases kind <;> cases h
  have h3 : RuleRunner.Step Original (committed merge) .dispatch (.fleet (.base (.engine (.engine (.create 2))))) (created merge) := by
    apply baseAdvance (s := committed merge) (.engine _ _ _ _ (.create _ 2 none destinationRow rfl rfl) rfl)
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := committed merge) rfl
    · intro i row found
      by_cases new : i = 2
      · subst i; cases found
      · refine ⟨row, ?_, rfl, rfl⟩
        change put (world (committed merge)).dispatch.issues 2 _ i = some row
        simpa [put, new] using found
    · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
    · rintro i ⟨kind, id⟩ h; cases kind <;> cases h
  have h4 := selectedReparent (s := created merge) rfl rfl rfl rfl 2 (by decide) rfl rfl
  have h5 : RuleRunner.Step Original (outward merge) .dispatch (.fleet (.base (.engine (.cancelParentChoice duty)))) (cancelled merge) := by
    apply baseAdvance (s := outward merge)
      (.cancelParentChoice _ duty .childMoved rfl (by intro stale; cases stale.1) (by intro h; cases h) rfl rfl)
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := outward merge) rfl
    · intro i row found; exact ⟨row, found, rfl, rfl⟩
    · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
    · rintro i ⟨kind, id⟩ h; cases kind <;> cases h
  have h6 := selectedReparent (s := cancelled merge) rfl rfl rfl rfl 0 (by decide) rfl rfl
  exact ⟨h1, h2, h3, h4, h5, h6⟩

theorem cancelledParentChoiceBecomesCurrentAgain (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (personWaitingDelivered merge) (parentReturns merge) ∧
    (fleet (parentReturns merge)).engine.decisions duty = some .takeWork ∧
    (fleet (parentReturns merge)).engine.parentEffects duty = none ∧
    (fleet (parentReturns merge)).engine.cancelledChoices duty = some .childMoved ∧
    duty.current (world (parentReturns merge)) ∧
    ¬ ParentCancellation.childMoved.matches duty (world (parentReturns merge)) := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := returnEdges merge
  refine ⟨.next (.next (.next (.next (.next (.next .initial h1) h2) h3) h4) h5) h6, rfl, rfl, rfl, ?_, ?_⟩
  · exact ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, fun _ => by change 1 ∉ [0]; decide⟩
  · exact fun notMoved => notMoved rfl

def returnSegment (merge : OpaqueMerge.State) : Prefix Original 6 where
  state
    | 0 => personWaitingDelivered merge
    | 1 => authored merge
    | 2 => committed merge
    | 3 => created merge
    | 4 => outward merge
    | 5 => cancelled merge
    | _ => parentReturns merge
  owner n := if n = 0 then .agent else .dispatch
  event
    | 0 => .fleet (.base (.engine (.decide duty)))
    | 1 => .fleet (.base (.engine (.commitParentChoice duty)))
    | 2 => .fleet (.base (.engine (.engine (.create 2))))
    | 3 | 5 => .fleet (.base (.engine (.engine (.reparented 1))))
    | _ => .fleet (.base (.engine (.cancelParentChoice duty)))
  sender _ := parentTailMail false
  senderEvent _ := none
  valid n before := by
    obtain ⟨a, b, c, d, e, f⟩ := returnEdges merge
    rcases n with _ | _ | _ | _ | _ | _ | later
    · exact ⟨a, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨b, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨c, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨d, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨e, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨f, rfl, Or.inr (Or.inl trivial)⟩
    · omega

#print axioms returnSegment

#print axioms cancelledParentChoiceBecomesCurrentAgain

end Engine.V7.Proofs.R12_20
