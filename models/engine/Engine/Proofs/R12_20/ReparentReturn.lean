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
  advance s (.engine (.reparented 1)) { eng with world := { w with
    dispatch := w.dispatch.reparentIssue 1 parent row } }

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
      ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => by change 1 ∉ [0]; decide), rfl⟩
    apply baseAdvance (.parentDecides _ duty ⟨1, 2⟩ _ authorChoice rfl stays rfl rfl rfl ⟨rfl, rfl⟩ rfl)
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := personWaitingDelivered merge) rfl
    · intro i row found; exact ⟨row, found, rfl, rfl⟩
    · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
    · rintro i ⟨kind, id⟩ h; cases kind <;> cases h
  have h2 : RuleRunner.Step Original (authored merge) .dispatch (.fleet (.base (.engine (.commitParentChoice duty)))) (committed merge) := by
    have stays : duty.current (world (authored merge)) :=
      ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => by change 1 ∉ [0]; decide), rfl⟩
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
      (.cancelParentChoice _ duty .childMoved rfl (by intro stale; cases stale.1) (Or.inl (by intro h; cases h)) rfl rfl)
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := outward merge) rfl
    · intro i row found; exact ⟨row, found, rfl, rfl⟩
    · rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h
    · rintro i ⟨kind, id⟩ h; cases kind <;> cases h
  have h6 := selectedReparent (s := cancelled merge) rfl rfl rfl rfl 0 (by decide) rfl rfl
  exact ⟨h1, h2, h3, h4, h5, h6⟩

theorem cancelledParentChoiceStaysHistorical (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (personWaitingDelivered merge) (parentReturns merge) ∧
    (fleet (parentReturns merge)).engine.decisions duty = some .takeWork ∧
    (fleet (parentReturns merge)).engine.parentEffects duty = none ∧
    (fleet (parentReturns merge)).engine.cancelledChoices duty = some .childMoved ∧
    ¬ duty.current (world (parentReturns merge)) ∧
    ParentCancellation.childMoved.matches duty (world (parentReturns merge)) := by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := returnEdges merge
  have distinct : duty.linkGeneration ≠ (world (parentReturns merge)).dispatch.parentLinkGeneration 1 := by
    intro same
    cases same
  exact ⟨.next (.next (.next (.next (.next (.next .initial h1) h2) h3) h4) h5) h6, rfl, rfl, rfl,
    ParentDutyKey.notCurrentOfDifferentLinkGeneration distinct, Or.inr distinct⟩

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

def freshReturnDuty : ParentDutyKey := { duty with linkGeneration := 2 }

private def queueReturn (s : RuleRunner.State) : RuleRunner.State :=
  let eng := (fleet s).engine
  advance s (.enqueue freshReturnDuty) { eng with pending := put eng.pending freshReturnDuty (some ⟨1, 2⟩) }

private def commitReturn (s : RuleRunner.State) : RuleRunner.State :=
  let eng := (fleet s).engine
  advance s (.commit freshReturnDuty) { eng with owed := put eng.owed freshReturnDuty (some ⟨1, 2⟩) }

private def authorReturn (s : RuleRunner.State) : RuleRunner.State :=
  let eng := (fleet s).engine
  advance s (.decide freshReturnDuty) { eng with parentChoices := put eng.parentChoices freshReturnDuty (some authorChoice) }

private def decideReturn (s : RuleRunner.State) : RuleRunner.State :=
  let eng := (fleet s).engine
  advance s (.commitParentChoice freshReturnDuty) { eng with decisions := put eng.decisions freshReturnDuty (some .takeWork) }

private def settleReturn (s : RuleRunner.State) : RuleRunner.State :=
  let eng := (fleet s).engine
  advance s (.commitParentEffect freshReturnDuty) { eng with parentEffects := put eng.parentEffects freshReturnDuty (some .takeWork) }

def returnSettled (merge : OpaqueMerge.State) : RuleRunner.State :=
  settleReturn (decideReturn (authorReturn (commitReturn (queueReturn (parentReturns merge)))))

private theorem freshReturnCurrent (merge : OpaqueMerge.State) :
    freshReturnDuty.current (world (parentReturns merge)) :=
  ⟨rfl, _, _, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => by change 1 ∉ [0]; decide), rfl⟩

set_option maxHeartbeats 1500000 in
private theorem freshReturnWrites (merge : OpaqueMerge.State) :
    let s := parentReturns merge
    let q := queueReturn s
    let o := commitReturn q
    let a := authorReturn o
    let d := decideReturn a
    RuleRunner.Step Original s .daemon (.fleet (.base (.engine (.enqueue freshReturnDuty)))) q ∧
    RuleRunner.Step Original q .dispatch (.fleet (.base (.engine (.commit freshReturnDuty)))) o ∧
    RuleRunner.Step Original o .agent (.fleet (.base (.engine (.decide freshReturnDuty)))) a ∧
    RuleRunner.Step Original a .dispatch (.fleet (.base (.engine (.commitParentChoice freshReturnDuty)))) d ∧
    RuleRunner.Step Original d .dispatch (.fleet (.base (.engine (.commitParentEffect freshReturnDuty)))) (settleReturn d) := by
  dsimp only
  have c := freshReturnCurrent merge
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · apply baseAdvance (s := parentReturns merge)
      (.overdueChild _ freshReturnDuty 0 1 1 2 rfl c rfl (by change 1 ∉ [0]; decide) (by decide) (Or.inl rfl) rfl)
      trivial trivial trivial trivial rfl rfl
    · refine ⟨trivial, ?_⟩
      intro entry _ written
      have eq : (⟨1, 2⟩ : ParentDuty) = entry := Option.some.inj written
      subst entry
      exact ⟨⟨c, ⟨⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
        Or.inl rfl, 0, rfl, Nat.le_refl 1⟩, rfl, rfl⟩
    · apply ordinaryDrain (s := parentReturns merge) rfl
      · intro _ row found; exact ⟨row, found, rfl, rfl⟩
      · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
      · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  · apply baseAdvance (s := queueReturn (parentReturns merge)) (.commitDuty _ _ ⟨1, 2⟩ rfl c rfl rfl)
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := queueReturn (parentReturns merge)) rfl
    · intro _ row found; exact ⟨row, found, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  · apply baseAdvance (s := commitReturn (queueReturn (parentReturns merge)))
      (.parentDecides _ _ ⟨1, 2⟩ _ authorChoice rfl c rfl rfl rfl ⟨rfl, rfl⟩ rfl)
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := commitReturn (queueReturn (parentReturns merge))) rfl
    · intro _ row found; exact ⟨row, found, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  · apply baseAdvance (s := authorReturn (commitReturn (queueReturn (parentReturns merge))))
      (.commitParentChoice _ _ authorChoice _ rfl c rfl rfl rfl ⟨rfl, rfl⟩ rfl rfl (by decide))
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := authorReturn (commitReturn (queueReturn (parentReturns merge)))) rfl
    · intro _ row found; exact ⟨row, found, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  · apply baseAdvance (s := decideReturn (authorReturn (commitReturn (queueReturn (parentReturns merge)))))
      (.commitParentEffect _ _ .takeWork rfl c rfl rfl (by decide))
      trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩
    apply ordinaryDrain (s := decideReturn (authorReturn (commitReturn (queueReturn (parentReturns merge))))) rfl
    · intro _ row found; exact ⟨row, found, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h

/-- The exact prefix of the refutation can now settle a different duty
while preserving the child's clock and all of the old durable facts. -/
theorem originalReturnReplaySettlesFreshDuty (merge : OpaqueMerge.State) :
    let history := parentMatchedPrefix merge false
    history.state 27 = personWaitingDelivered merge ∧
    history.sender 27 = parentTailMail false ∧
    RuleRunner.Path Original (history.state 27) (parentReturns merge) ∧
    RuleRunner.Path Original (parentReturns merge) (returnSettled merge) ∧
    (fleet (returnSettled merge)).engine.eligibleSince duty.child = some 0 ∧
    (fleet (returnSettled merge)).engine.decisions duty = some .takeWork ∧
    (fleet (returnSettled merge)).engine.cancelledChoices duty = some .childMoved ∧
    (fleet (returnSettled merge)).engine.parentEffects duty = none ∧
    (parentTailMail false).reply (.parent duty) = some (.parentCommitted ⟨1, 2⟩) ∧
    (fleet (returnSettled merge)).engine.parentEffects freshReturnDuty = some .takeWork := by
  have endPrefix := parentMatchedPrefixEnds merge false
  obtain ⟨queue, owe, choose, decideFresh, settle⟩ := freshReturnWrites merge
  refine ⟨endPrefix.1, endPrefix.2, ?_, ?_, rfl, rfl, rfl, rfl, rfl, rfl⟩
  · rw [endPrefix.1]
    exact (cancelledParentChoiceStaysHistorical merge).1
  · exact .next (.next (.next (.next (.next .initial queue) owe) choose) decideFresh) settle

#print axioms originalReturnReplaySettlesFreshDuty

open Engine.V7.Contracts.Proofs.R12a2

abbrev freshReturnRef : RuleRunner.RequestRef := .parent freshReturnDuty
abbrev freshReturnReply : RuleRunner.ReplyPayload := .parentCommitted ⟨1, 2⟩
def returnSettledMail : RuleRunner.SenderState :=
  CloseMail.received (parentTailMail false) freshReturnRef freshReturnReply

def settleReturnSegment (merge : OpaqueMerge.State) : Prefix Original 8 where
  state
    | 0 => parentReturns merge
    | 1 => queueReturn (parentReturns merge)
    | 2 => commitReturn (queueReturn (parentReturns merge))
    | 3 => authorReturn (commitReturn (queueReturn (parentReturns merge)))
    | 4 => decideReturn (authorReturn (commitReturn (queueReturn (parentReturns merge))))
    | _ => returnSettled merge
  sender
    | 6 => CloseMail.offered (parentTailMail false) freshReturnRef
    | 7 => CloseMail.arrived (parentTailMail false) freshReturnRef
    | 0 | 1 | 2 | 3 | 4 | 5 => parentTailMail false
    | _ => returnSettledMail
  owner
    | 0 | 6 | 7 => .daemon
    | 2 => .agent
    | _ => .dispatch
  event
    | 0 => .fleet (.base (.engine (.enqueue freshReturnDuty)))
    | 1 => .fleet (.base (.engine (.commit freshReturnDuty)))
    | 2 => .fleet (.base (.engine (.decide freshReturnDuty)))
    | 3 => .fleet (.base (.engine (.commitParentChoice freshReturnDuty)))
    | 4 => .fleet (.base (.engine (.commitParentEffect freshReturnDuty)))
    | 5 => .sender (.offer freshReturnRef)
    | 6 => .sender (.arrive freshReturnRef)
    | _ => .sender (.receive freshReturnRef)
  senderEvent
    | 5 => some (.offer freshReturnRef)
    | 6 => some (.arrive freshReturnRef)
    | 7 => some (.receive freshReturnRef)
    | _ => none
  valid n before := by
    obtain ⟨queue, owe, choose, decide, settle⟩ := freshReturnWrites merge
    have vacant : CloseMail.vacant (parentTailMail false) freshReturnRef := ⟨rfl, rfl, rfl⟩
    obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := Original)
      (s := returnSettled merge) (reply := freshReturnReply) (fun _ h => by cases h)
      (by intro impossible; cases impossible) rfl vacant rfl
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact ⟨queue, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨owe, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨choose, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨decide, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨settle, rfl, Or.inr (Or.inl trivial)⟩
    · exact offer
    · exact arrive
    · exact receive
    · omega

#print axioms settleReturnSegment

#print axioms returnSegment

#print axioms cancelledParentChoiceStaysHistorical

end Engine.V7.Proofs.R12_20
