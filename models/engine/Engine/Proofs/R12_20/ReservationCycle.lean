import Engine.Proofs.R12_20.ReservationPrefix
import Engine.ParentRearmPrefix
import Engine.Proofs.R9ADelivery.ParentReservationControl

namespace Engine.V7.Proofs.R12_20.ReservationReopening

open Engine.V6 Contracts TimedFleet FairContinuation R12b.ParentTrace
open Engine.V7.Contracts.Proofs.R12a2

abbrev parent : EscalationKey := ⟨0, 0⟩
abbrev child : EscalationKey := ⟨1, 0⟩
private abbrev parentRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev childRow : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private abbrev parentSlot : Admission.Reservation := ⟨3, parent, ⟨1, 0⟩, .needsGrant⟩
abbrev childSlot : Admission.Reservation := ⟨4, child, ⟨1, 0⟩, .needsGrant⟩
private abbrev action (a : Admission.Action) : TimedFleet.Event := .base (.admission a)
private abbrev cancellation : TimedFleet.Event := .base (.engine (.cancelParentChoice duty))
def blockChild : RuleRunner.EligibilityVerdict := ⟨1, ⟨⟨1, 0⟩, false⟩, .blockerEdit 0, 2, some .add⟩

def chosen (m : OpaqueMerge.State) : RuleRunner.State := widen ((returnSegment m).state 2)

private def nativeFleet (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def adm (s : RuleRunner.State) (e : Admission.Action) (a : Admission.State) : RuleRunner.State :=
  nativeFleet s (action e) (s.fleet.afterBase (.admission e) ((fleet s).applyAdmission a))

private theorem liftAdmission {s : RuleRunner.State} {e : Admission.Action} {a : Admission.State} {p : Part}
    (step : Admission.Step (fleet s).admission p e a) (allowed : Fleet.allowAdmission e) (gate : (fleet s).admissionGate e)
    (ordinary : TimedFleet.regular (.admission e)) (guard : s.fleet.baseGuard (.admission e))
    (noMode : s.modeIssue = none) (noGap : s.gap = none)
    (native : Original.permitsNativeFleet s (action e) (adm s e a).fleet)
    (drain : Original.permitsDrainFleet s (action e) (adm s e a).fleet) :
    RuleRunner.Step Original s p (.fleet (action e)) (adm s e a) :=
  .fleet _ (.native (.base _ _ _ _ (.admission _ _ _ _ step allowed gate) ordinary guard))
    (by intro i h; rw [noMode] at h; cases h) noGap trivial (Or.inl rfl) native drain

private def reserved (m : OpaqueMerge.State) :=
  let s := chosen m
  let a := (fleet s).admission
  adm s (.reserve 4) { a with
    world := { a.world with daemon := { a.world.daemon with slots := 1 :: a.world.daemon.slots } }
    occupied := childSlot :: a.occupied
    requests := put a.requests 4 (some childSlot) }

private theorem reserve (m : OpaqueMerge.State) :
    RuleRunner.Step Original (chosen m) .daemon (.fleet (action (.reserve 4))) (reserved m) := by
  let s := chosen m
  have eligible : (fleet s).admission.candidate 1 childRow .needsGrant := by
    refine ⟨⟨rfl, rfl, rfl⟩, rfl, ?_⟩
    intro res found belongs
    obtain rfl : res = parentSlot := List.mem_singleton.mp found
    cases belongs
  have rank : ∀ i row route, (fleet s).admission.candidate i row route → (fleet s).admission.precedesOrTies 1 .needsGrant i route := by
    intro i row route h
    by_cases exactChild : i = 1
    · subst i
      have eq : childRow = row := Option.some.inj h.1.1
      subst row
      cases route with
      | needsGrant => exact Admission.State.precedesSelf _ _ _
      | alreadyWorking => rcases h.2.1 with bad | bad | bad | bad <;> cases bad
    · by_cases root : i = 0
      · subst i
        exact (h.2.2 parentSlot (List.mem_cons_self ..) rfl).elim
      · have publish := h.1.2.2
        change put (put (fun _ => none) 0 (some _) ) 1 (some _) i = some _ at publish
        simp [put, exactChild, root] at publish
  refine liftAdmission (s := s) (.reserve _ 1 4 childRow .needsGrant eligible (by change 1 < 2; decide) rfl rank)
    trivial ⟨0, rfl⟩ trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    rename_i mode
    change (if decide (4 = id ∧ (fleet s).grants id = none) &&
        ((fleet (reserved m)).grants id).any (fun r => decide (r.key.issue = i)) &&
        ((world s).dispatch.issues i).any (fun row => decide (row.modeEpoch = mode)) then
      ((world s).dispatch.issues i).map (fun row =>
        (⟨id, .admissionGrant mode, NativeDrain.issueMode row, row.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = some effect at queued
    by_cases exactId : id = 4
    · subst id
      by_cases exactIssue : i = 1
      · subst i
        by_cases epoch : mode = 0
        · subst mode
          have exactEffect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, childRow, rfl, ⟨(by intro bad; cases bad), rfl, rfl, rfl, rfl⟩⟩
        · change (if decide (0 = mode) then _ else none) = some effect at queued
          simp [Ne.symm epoch] at queued
      · change (if decide (1 = i) && _ then _ else none) = some effect at queued
        simp [Ne.symm exactIssue] at queued
    · simp [Ne.symm exactId] at queued
  · rintro _ ⟨kind, _⟩ committed
    cases kind <;> cases committed

private def cancelled (m : OpaqueMerge.State) :=
  let s := reserved m
  let eng := (fleet s).engine
  nativeFleet s cancellation { s.fleet with fleet := { (fleet s) with engine := { eng with
    cancelledChoices := put eng.cancelledChoices duty (some .childAdmitted) } } }

private theorem cancel (m : OpaqueMerge.State) :
    RuleRunner.Step Original (reserved m) .dispatch (.fleet cancellation) (cancelled m) := by
  let s := reserved m
  have stale : ¬ duty.current (world s) := by
    rintro ⟨_, _, _, _, _, _, _, _, free, _⟩
    exact free rfl (List.mem_cons_self ..)
  have step : TimedFleet.Step s.fleet .dispatch cancellation (cancelled m).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.cancelParentChoice _ duty .childAdmitted rfl stale
      ⟨rfl, List.mem_cons_self ..⟩ rfl rfl) trivial trivial) trivial trivial
  refine .fleet _ (.native step) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row shown => ⟨row, shown, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ shown; cases kind <;> cases shown
  · rintro _ ⟨kind, _⟩ shown; cases kind <;> cases shown

private def blocked (m : OpaqueMerge.State) : RuleRunner.State :=
  let s := cancelled m
  let next := adm s (.eligibility 1) { (fleet s).admission with
    eligibility := put (fleet s).eligibility 1 (some blockChild.eligibility) }
  { next with
    gap := s.gap.map fun (cursor : GapControls.Cursor) => { cursor with published := cursor.published + 1 }
    native := { next.native with
      blockers := fun i => if i = 1 then [0] else s.native.blockers i
      lastVerdict := put s.native.lastVerdict 1 (some 2) } }

private theorem blockAuthorized (m : OpaqueMerge.State) : blockChild.authorized (cancelled m) := by
  refine ⟨rfl, ?_, childRow, rfl, rfl, (by decide : 1 ≠ 0), (by intro h; cases h), (by intro h; cases h)⟩
  · constructor
    · intro h; cases h
    · intro allResolved
      obtain ⟨row, present, terminal | ⟨pr, _, delivery, _⟩⟩ := allResolved 0 (List.mem_cons_self ..)
      all_goals
        change some parentRow = some row at present
        have same := Option.some.inj present
        subst row
      · cases terminal
      · cases delivery

private theorem block (m : OpaqueMerge.State) :
    RuleRunner.Step Original (cancelled m) .dispatch (.eligibility blockChild) (blocked m) := by
  let s := cancelled m
  have authorized := blockAuthorized m
  refine .eligibility s blockChild authorized
    (.native (.base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 1 childRow false rfl) trivial trivial) trivial trivial))
    rfl (Or.inl ⟨(by intro h; cases h), rfl⟩) (by intro i h; cases h) ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
  · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written

private def refused (m : OpaqueMerge.State) :=
  let s := blocked m
  let a := (fleet s).admission
  adm s (.reply 4) { a with
    world := (a.answer childSlot).2
    replies := put a.replies 4 (some (a.answer childSlot).1) }

private theorem refuse (m : OpaqueMerge.State) :
    RuleRunner.Step Original (blocked m) .dispatch (.fleet (action (.reply 4))) (refused m) := by
  refine liftAdmission (s := blocked m) (.answer _ _ childSlot rfl rfl rfl) trivial trivial trivial trivial
    rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row stored => ⟨row, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
  · rintro i ⟨kind, id⟩ written
    cases kind <;> try cases written
    by_cases exactId : id = 4
    · subst id; cases written
    · simp [NativeDrain.captureCommit, Ne.symm exactId] at written

def released (m : OpaqueMerge.State) :=
  let s := refused m
  let a := (fleet s).admission
  adm s (.release 4) { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 1) } }
    occupied := a.occupied.filter (fun q => q.key.issue != 1) }

private theorem release (m : OpaqueMerge.State) :
    RuleRunner.Step Original (refused m) .daemon (.fleet (action (.release 4))) (released m) := by
  refine liftAdmission (s := refused m)
    (.release _ childSlot (List.mem_cons_self ..) (Or.inl ⟨.noCurrentEligibility, rfl⟩))
    trivial trivial trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row stored => ⟨row, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
  · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written

/-- No parent link or issue run changes. The sole loss of currency is the
provisional reservation, and Original can record the child's admission as a
cancellation before it knows that the reservation will be refused. -/
theorem provisionalCancellationReturnsSameDecision (m : OpaqueMerge.State) :
    RuleRunner.Path Original (chosen m) (released m) ∧
    (fleet (chosen m)).engine.decisions duty = some .takeWork ∧
    (fleet (released m)).engine.decisions duty = some .takeWork ∧
    (fleet (released m)).engine.owed duty = some ⟨1, 2⟩ ∧
    (fleet (released m)).engine.cancelledChoices duty = some .childAdmitted ∧
    (fleet (released m)).engine.parentEffects duty = none ∧ duty.current (world (released m)) ∧
    ¬ ParentCancellation.childAdmitted.matches duty (world (released m)) := by
  refine ⟨.next (.next (.next (.next (.next .initial (reserve m)) (cancel m)) (block m)) (refuse m))
    (release m), rfl, rfl, rfl, rfl, rfl, ?_, ?_⟩
  · exact ⟨rfl, parentRow, childRow, rfl, rfl, rfl, rfl, Or.inl rfl,
      (fun _ => by change 1 ∉ ([0] : List Nat); decide), rfl⟩
  · intro rejected
    have held : 1 ∈ ([0] : List Nat) := rejected.2
    exact (by decide : 1 ∉ ([0] : List Nat)) held

theorem releasedCannotRechoose (m : OpaqueMerge.State) (next : V7.State) :
    ¬ V7.Step (fleet (released m)).engine .agent (.decide duty) next := by
  intro edge
  cases edge
  have absent : (fleet (released m)).engine.parentChoices duty = none := by assumption
  cases absent

#print axioms releasedCannotRechoose

abbrev refusedRequest : RuleRunner.RequestRef := .grant 4
abbrev refusedReply : RuleRunner.ReplyPayload := .grant (.refused .noCurrentEligibility)
def settledMail : RuleRunner.SenderState := CloseMail.received (parentTailMail false) refusedRequest refusedReply

def reservationSegment (m : OpaqueMerge.State) : Prefix Original 10 where
  state
    | 0 => widen ((returnSegment m).state 0)
    | 1 => widen ((returnSegment m).state 1)
    | 2 => chosen m
    | 3 => reserved m
    | 4 => cancelled m
    | 5 => blocked m
    | 6 => refused m
    | _ => released m
  owner
    | 0 => .agent
    | 2 | 6 | 8 | 9 => .daemon
    | _ => .dispatch
  event
    | 0 => .fleet (.base (.engine (.decide duty)))
    | 1 => .fleet (.base (.engine (.commitParentChoice duty)))
    | 2 => .fleet (action (.reserve 4))
    | 3 => .fleet cancellation
    | 4 => .eligibility blockChild
    | 5 => .fleet (action (.reply 4))
    | 6 => .fleet (action (.release 4))
    | 7 => .sender (.offer refusedRequest)
    | 8 => .sender (.arrive refusedRequest)
    | _ => .sender (.receive refusedRequest)
  sender
    | 8 => CloseMail.offered (parentTailMail false) refusedRequest
    | 9 => CloseMail.arrived (parentTailMail false) refusedRequest
    | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 => parentTailMail false
    | _ => settledMail
  senderEvent
    | 7 => some (.offer refusedRequest)
    | 8 => some (.arrive refusedRequest)
    | 9 => some (.receive refusedRequest)
    | _ => none
  valid n before := by
    have ⟨choose, commit⟩ := chooseInTwoSlots m
    obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := Original) (s := released m)
      (before := parentTailMail false) (req := refusedRequest) (reply := refusedReply)
      (fun _ h => by cases h) (by intro h; cases h) rfl ⟨rfl, rfl, rfl⟩ rfl
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact choose
    · exact commit
    · exact ⟨reserve m, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨cancel m, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨block m, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨refuse m, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨release m, rfl, Or.inr (Or.inl trivial)⟩
    · exact offer
    · exact arrive
    · exact receive
    · omega

#print axioms provisionalCancellationReturnsSameDecision
#print axioms reservationSegment

end Engine.V7.Proofs.R12_20.ReservationReopening
