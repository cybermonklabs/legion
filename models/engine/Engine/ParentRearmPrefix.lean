import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev enact (e : V6.Event) : TimedFleet.Event := .base (.engine (.engine e))
private abbrev core (e : V7.Action) : TimedFleet.Event := .base (.engine e)
private abbrev admit (e : Admission.Action) : TimedFleet.Event := .base (.admission e)
private def pendingKey : ParentDutyKey := ⟨⟨0, 0⟩, ⟨1, 0⟩, .childOverdue, 0, 0⟩
private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def working : Issue := { todo with row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def limits : Limits := { admission := fun _ => 1, replace := fun _ => 2 }
private def initial (merge : OpaqueMerge.State) : RuleRunner.State := {
  fleet := { fleet := { engine := { world := {}, capacity := 2 } } }
  merge := merge
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some limits } }

private def captured (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def base (s : RuleRunner.State) (e : Fleet.Action) (t : Fleet.State) : RuleRunner.State :=
  captured s (.base e) (s.fleet.afterBase e t)

private theorem noBound {s : RuleRunner.State} (noneBound : s.modeIssue = none) (t : TimedFleet.State) : s.keepsMode t := by
  intro i tracked
  rw [noneBound] at tracked
  cases tracked

private theorem liftBase {s : RuleRunner.State} {e : Fleet.Action} {p t}
    (edge : Fleet.Step (fleet s) p e t) (gap : s.gap = none) (unbound : s.modeIssue = none)
    (guard : Original.permitsFleetEvent s (.base e))
    (native : Original.permitsNativeFleet s (.base e) (base s e t).fleet)
    (drain : Original.permitsDrainFleet s (.base e) (base s e t).fleet)
    (regular : TimedFleet.regular e) (clock : s.fleet.baseGuard e) :
    RuleRunner.Step Original s p (.fleet (.base e)) (base s e t) :=
  .fleet s (.native (.base _ _ _ t edge regular clock))
    (RuleRunner.State.keepsModeAtOfKeepsMode (noBound unbound _)) gap guard (.inl rfl) native drain

private def addIssue (s : RuleRunner.State) (i : Nat) (parent : Option Nat) : RuleRunner.State :=
  let w := world s
  base s (.engine (.engine (.create i))) { fleet s with
    engine := { (fleet s).engine with world := { w with dispatch := w.dispatch.createIssue i parent todo.row } } }

private theorem addIssueStep (s : RuleRunner.State) (i : Nat) (parent : Option Nat)
    (fresh : (world s).dispatch.issues i = none) (gap : s.gap = none) (bound : s.modeIssue = none)
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none) :
    RuleRunner.Step Original s .dispatch (.fleet (enact (.create i))) (addIssue s i parent) := by
  apply liftBase (.engine _ _ _ _ (.engine _ _ _ _ (.create _ i parent todo.row fresh rfl) rfl) trivial trivial)
    gap bound trivial (by simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet])
  · simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨?_, ?_, ?_⟩
    · intro j row found
      change (world s).dispatch.issues j = some row at found
      have other : j ≠ i := fun h => by subst j; rw [fresh] at found; cases found
      refine ⟨row, ?_, rfl, rfl⟩
      change ((s.fleet.afterBase (.engine (.engine (.create i))) _).fleet.engine.world.dispatch.issues j) = _
      rw [TimedFleet.afterBaseFleet]
      simpa [Dispatch.createIssue, put, other] using found
    · rintro j ⟨kind, addr⟩ effect recorded
      cases kind <;> cases recorded
    · rintro j ⟨kind, addr⟩ committed
      cases kind <;> cases committed
  · trivial
  · trivial

private def publish (s : RuleRunner.State) (v : RuleRunner.EligibilityVerdict) : RuleRunner.State :=
  let a := (fleet s).admission
  let t := s.fleet.afterBase (.admission (.eligibility v.issue))
    ((fleet s).applyAdmission { a with eligibility := put a.eligibility v.issue (some v.eligibility) })
  { s with
    fleet := t
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 }
    native := { s.native.captureFleet s.fleet v.event t with
      blockers := fun i => if i = v.issue then v.nextBlockers s else s.native.blockers i
      lastVerdict := put s.native.lastVerdict v.issue (some v.ordinal) } }

private theorem publishStep (s : RuleRunner.State) (v : RuleRunner.EligibilityVerdict) (x : Issue)
    (allowed : v.authorized s) (row : (world s).dispatch.issues v.issue = some x)
    (basis : x.row.basis = v.eligibility.basis) (bound : s.modeIssue = none)
    (config : s.native.limits = some limits) :
    RuleRunner.Step Original s .dispatch (.eligibility v) (publish s v) := by
  let a := (fleet s).admission
  cases v with
  | mk i payload source ordinal edit =>
    cases payload with
    | mk basis' holds =>
      change x.row.basis = basis' at basis
      subst basis'
      let v : RuleRunner.EligibilityVerdict := ⟨i, ⟨x.row.basis, holds⟩, source, ordinal, edit⟩
      refine .eligibility s v allowed (.native (.base _ _ _ _
        (.admission _ _ _ _ (.eligibility a i x holds row) trivial trivial) trivial trivial))
        ?_ (Or.inl ⟨?_, rfl⟩) (noBound bound _) ?_
      · change put a.eligibility i (some ⟨x.row.basis, holds⟩) i = some ⟨x.row.basis, holds⟩
        simp [put]
      · cases source <;> intro h <;> cases h
      · simp only [RuleRunner.Rules.permitsDrainFleet, config]
        refine ⟨fun j before known => ⟨before, ?_, rfl, rfl⟩, ?_, ?_⟩
        · exact known
        · rintro j ⟨kind, addr⟩ effect recorded
          cases kind <;> cases recorded
        · rintro j ⟨kind, addr⟩ committed
          cases kind <;> cases committed

private def reserve (s : RuleRunner.State) (i id : Nat) : RuleRunner.State :=
  let a := (fleet s).admission
  let res : Admission.Reservation := ⟨id, todo.key i, todo.row.basis, .needsGrant⟩
  base s (.admission (.reserve id)) ((fleet s).applyAdmission { a with
    world := { a.world with daemon := { a.world.daemon with slots := i :: a.world.daemon.slots } }
    occupied := res :: a.occupied
    requests := put a.requests id (some res) })

private theorem reserveStep (s : RuleRunner.State) (i id : Nat)
    (candidate : (fleet s).admission.candidate i todo .needsGrant)
    (unique : ∀ j row route, (fleet s).admission.candidate j row route → j = i)
    (free : (fleet s).occupied.length < (fleet s).engine.capacity) (new : (fleet s).grants id = none)
    (openRelease : (fleet s).startsOpen) (gap : s.gap = none) (bound : s.modeIssue = none)
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (unfenced : s.native.drain.control i = none)
    (unstamped : (s.native.drain.rows i).effects (.admissionGrant 0, id) = none) :
    RuleRunner.Step Original s .daemon (.fleet (admit (.reserve id))) (reserve s i id) := by
  let rs := reserve s i id
  have ranks : ∀ j row route, (fleet s).admission.candidate j row route →
      (fleet s).admission.precedesOrTies i .needsGrant j route := by
    intro j row route other
    have exactIssue := unique j row route other
    subst j
    have same := Option.some.inj (other.1.1.symm.trans candidate.1.1)
    subst row
    cases route
    · exact Admission.State.precedesSelf _ _ _
    · rcases other.2.1 with h | h | h | h <;> cases h
  have raw : Fleet.Step (fleet s) .daemon (.admission (.reserve id)) _ :=
    .admission _ _ _ _ (.reserve _ i id todo .needsGrant candidate free new ranks) trivial openRelease
  apply liftBase raw gap bound trivial
    (by simp [RuleRunner.Rules.permitsNativeFleet, configured, RuleRunner.Rules.allowsNormal, quiet])
  · simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro j ⟨kind, number⟩ effect wrote
      cases kind <;> try cases wrote
      rename_i generation
      change (if decide (id = number ∧ (fleet s).grants number = none) &&
          ((fleet rs).grants number).any (fun r => decide (r.key.issue = j)) &&
          ((world s).dispatch.issues j).any (fun x => decide (x.modeEpoch = generation)) then
        (world s).dispatch.issues j |>.map (fun x =>
          ⟨number, .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩)
        else none) = some effect at wrote
      split at wrote
      · rename_i author
        obtain ⟨left, epoch⟩ := Bool.and_eq_true_iff.mp author
        obtain ⟨named, issue⟩ := Bool.and_eq_true_iff.mp left
        have numberIsId := (of_decide_eq_true named).1
        subst number
        have sameIssue : i = j := of_decide_eq_true (by
          change (put (fleet s).grants id (some ⟨id, todo.key i, todo.row.basis, .needsGrant⟩) id).any _ = true at issue
          simpa [put, Issue.key] using issue)
        subst j
        have found : (world s).dispatch.issues i = some todo := candidate.1.1
        rw [found] at epoch wrote
        have sameEpoch : todo.modeEpoch = generation := of_decide_eq_true epoch
        subst generation
        have saved := Option.some.inj wrote
        subst effect
        exact ⟨rfl, unstamped, todo, candidate.1.1, by
          change (s.native.drain.ledger s.fleet i).activeAt todo ⟨id, .admissionGrant 0, .a2, 0⟩
          change (NativeDrain.world s.fleet).dispatch.issues i = some todo at found
          simp [NativeDrain.Ledger.activeAt, NativeDrain.State.ledger, unfenced, found, NativeDrain.issueMode, todo]⟩
      · cases wrote
    · rintro j ⟨kind, number⟩ committed
      cases kind <;> cases committed
  · trivial
  · trivial

private def parentAdded (merge : OpaqueMerge.State) := addIssue (initial merge) 0 none
private def childAdded (merge : OpaqueMerge.State) := addIssue (parentAdded merge) 1 (some 0)
private def eligibleVerdict (i : Nat) : RuleRunner.EligibilityVerdict := ⟨i, ⟨todo.row.basis, true⟩, .other, 1, none⟩
private def blockedVerdict : RuleRunner.EligibilityVerdict := ⟨1, ⟨todo.row.basis, false⟩, .blockerEdit 0, 2, some .add⟩
private def parentEligible (merge : OpaqueMerge.State) := publish (childAdded merge) (eligibleVerdict 0)
private def parentHeld (merge : OpaqueMerge.State) := reserve (parentEligible merge) 0 3

private def answer (s : RuleRunner.State) (id : Nat) (res : Admission.Reservation) : RuleRunner.State :=
  let a := (fleet s).admission
  base s (.admission (.reply id)) ((fleet s).applyAdmission { a with
    world := (a.answer res).2
    replies := put a.replies id (some (a.answer res).1) })

private def parentRes : Admission.Reservation := ⟨3, ⟨0, 0⟩, todo.row.basis, .needsGrant⟩
private def childRes : Admission.Reservation := ⟨4, ⟨1, 0⟩, todo.row.basis, .needsGrant⟩
private def parentWorking (merge : OpaqueMerge.State) := answer (parentHeld merge) 3 parentRes
private def childWaiting (merge : OpaqueMerge.State) :=
  let s := parentWorking merge
  base s (.engine (.eligibleChild pendingKey.child)) { fleet s with
    engine := { (fleet s).engine with eligibleSince := put (fleet s).engine.eligibleSince pendingKey.child (some 0) } }
private def overdue (merge : OpaqueMerge.State) :=
  let s := childWaiting merge
  captured s .tick { s.fleet with now := s.fleet.now + 1 }
private def originalEnvelope : ParentDuty := ⟨1, 3⟩
private def parentQueued (merge : OpaqueMerge.State) :=
  let s := overdue merge
  base s (.engine (.enqueue pendingKey)) { fleet s with
    engine := { (fleet s).engine with pending := put (fleet s).engine.pending pendingKey (some originalEnvelope) } }
private def childEligible (merge : OpaqueMerge.State) := publish (parentQueued merge) (eligibleVerdict 1)
private def childHeld (merge : OpaqueMerge.State) := reserve (childEligible merge) 1 4
private def parentRefused (merge : OpaqueMerge.State) :=
  let s := childHeld merge
  base s (.engine (.refuseStaleDuty pendingKey)) { fleet s with
    engine := { (fleet s).engine with refused := put (fleet s).engine.refused pendingKey (some ()) } }
private def childBlocked (merge : OpaqueMerge.State) := publish (parentRefused merge) blockedVerdict
private def childRefused (merge : OpaqueMerge.State) := answer (childBlocked merge) 4 childRes
private def childReleased (merge : OpaqueMerge.State) :=
  let s := childRefused merge
  let a := (fleet s).admission
  base s (.admission (.release 4)) ((fleet s).applyAdmission { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 1) } }
    occupied := a.occupied.filter fun r => r.key.issue != 1 })

private theorem freshVerdict (s : RuleRunner.State) (i : Nat)
    (row : (world s).dispatch.issues i = some todo)
    (blockers : s.native.blockers i = []) (fresh : s.native.lastVerdict i = none) :
    (eligibleVerdict i).authorized s := by
  refine ⟨by simp [eligibleVerdict, fresh], ?_, todo, row, rfl, trivial⟩
  change true = true ↔ ∀ blocker ∈ s.native.blockers i, _
  simp [blockers]

private theorem parentReserveStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentEligible merge) .daemon (.fleet (admit (.reserve 3))) (parentHeld merge) := by
  apply reserveStep _ 0 3 ⟨⟨rfl, rfl, rfl⟩, rfl, by change ∀ r ∈ ([] : List Admission.Reservation), _; simp⟩
    _ (by change 0 < 2; decide) rfl ⟨0, rfl⟩ rfl rfl rfl rfl rfl rfl
  intro j row route candidate
  by_cases parent : j = 0
  · exact parent
  · have published := candidate.1.2.2
    change put (fun _ => (none : Option Admission.Eligibility)) 0
      (some ⟨todo.row.basis, true⟩) j = some ⟨row.row.basis, true⟩ at published
    simp [put, parent] at published

private theorem parentAnswerStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentHeld merge) .dispatch (.fleet (admit (.reply 3))) (parentWorking merge) := by
  let s := parentHeld merge
  let t := (parentWorking merge).fleet
  have edge : Fleet.Step (fleet s) .dispatch (.admission (.reply 3)) _ :=
    .admission _ _ _ _ (.answer _ 3 parentRes rfl rfl rfl) trivial trivial
  apply liftBase edge rfl rfl trivial ⟨trivial, trivial⟩ _ trivial trivial
  refine ⟨?_, ?_, ?_⟩
  · intro i row found
    by_cases atParent : i = 0
    · subst i
      have same : todo = row := Option.some.inj found
      subst row
      exact ⟨working, rfl, rfl, rfl⟩
    · refine ⟨row, ?_, rfl, rfl⟩
      change (world s).dispatch.issues i = some row at found
      change put (world s).dispatch.issues 0 (some working) i = some row
      simpa [put, atParent] using found
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro i ⟨kind, id⟩ written
    cases kind <;> try cases written
    rename_i generation
    by_cases same : id = 3
    · subst id
      have owner : i = 0 := by
        change (decide (0 = i) && _) = true at written
        exact (of_decide_eq_true (Bool.and_eq_true_iff.mp written).1).symm
      subst i
      have stamp : generation = 0 := by
        change decide (0 = generation) = true at written
        exact (of_decide_eq_true written).symm
      subst generation
      refine ⟨?_, fun _ => rfl⟩
      intro effect known
      have typed : (⟨3, .admissionGrant 0, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj known
      subst effect
      exact ⟨todo, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · change (decide (3 = id ∧ _) && _ && _ && _) = true at written
      simp [Ne.symm same] at written

private theorem flatDrain {s : RuleRunner.State} {t : TimedFleet.State} {e : TimedFleet.Event}
    (configured : s.native.limits = some limits)
    (same : (NativeDrain.world t).dispatch.issues = (world s).dispatch.issues)
    (noWrite : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet t e i a = none)
    (noCommit : ∀ i a, NativeDrain.captureCommit s.fleet t e i a = false) :
    Original.permitsDrainFleet s e t := by
  simp only [RuleRunner.Rules.permitsDrainFleet, configured]
  refine ⟨fun i row found => ⟨row, by rw [same]; exact found, rfl, rfl⟩, ?_, ?_⟩
  · intro i a effect wrote
    rw [noWrite i a] at wrote
    cases wrote
  · intro i a wrote
    rw [noCommit i a] at wrote
    cases wrote

private theorem waitStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentWorking merge) .daemon
      (.fleet (core (.eligibleChild pendingKey.child))) (childWaiting merge) := by
  apply liftBase (s := parentWorking merge) (.engine _ _ _ _ (.eligibleChild _ pendingKey.child 0 todo rfl rfl rfl rfl rfl)
    trivial trivial) rfl rfl trivial ⟨trivial, trivial⟩ _ trivial trivial
  exact flatDrain rfl rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem tickStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childWaiting merge) .daemon (.fleet .tick) (overdue merge) := by
  exact .fleet _ (.native (.tick _)) (RuleRunner.State.keepsModeAtOfKeepsMode (noBound rfl _))
    rfl trivial (.inl rfl) ⟨trivial, trivial⟩
    (flatDrain rfl rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl))

private theorem currentAtOverdue (merge : OpaqueMerge.State) : pendingKey.current (world (overdue merge)) :=
  ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => by change 1 ∉ ([0] : List Nat); decide), rfl⟩

private theorem enqueueStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (overdue merge) .daemon (.fleet (core (.enqueue pendingKey))) (parentQueued merge) := by
  apply liftBase (s := overdue merge) (.engine _ _ _ _ (.overdueChild _ pendingKey 0 1 1 3 rfl (currentAtOverdue merge)
    rfl (by change 1 ∉ ([0] : List Nat); decide) (by decide) (Or.inl rfl) rfl)
    trivial trivial) rfl rfl trivial _ _ trivial trivial
  · refine ⟨trivial, fun entry _ written => ?_⟩
    have same : originalEnvelope = entry := Option.some.inj written
    subst entry
    exact ⟨⟨currentAtOverdue merge, ⟨parentRes, (by change parentRes ∈ [parentRes]; simp), rfl, Or.inr ⟨_, rfl⟩⟩,
      Or.inl rfl, 0, rfl, by change 0 + 1 ≤ 1; decide⟩, rfl, rfl⟩
  · exact flatDrain rfl rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem childReserveStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childEligible merge) .daemon (.fleet (admit (.reserve 4))) (childHeld merge) := by
  apply reserveStep _ 1 4 ⟨⟨rfl, rfl, rfl⟩, rfl, ?_⟩ _ (by change 1 < 2; decide) rfl
    ⟨0, rfl⟩ rfl rfl rfl rfl rfl rfl
  · intro res held
    change res ∈ [parentRes] at held
    have same : res = parentRes := by simpa using held
    subst res
    decide
  · intro j row route candidate
    by_cases child : j = 1
    · exact child
    · by_cases parent : j = 0
      · subst j
        exact (candidate.2.2 parentRes (by change parentRes ∈ [parentRes]; simp) rfl).elim
      · have published := candidate.1.2.2
        change put (put (fun _ => (none : Option Admission.Eligibility)) 0
          (some ⟨todo.row.basis, true⟩)) 1 (some ⟨todo.row.basis, true⟩) j =
          some ⟨row.row.basis, true⟩ at published
        simp [put, parent, child] at published

private theorem staleWhenHeld (merge : OpaqueMerge.State) : ¬ pendingKey.current (world (childHeld merge)) := by
  rintro ⟨_, _, _, _, _, _, _, _, misses, _⟩
  exact misses rfl (by change 1 ∈ ([1, 0] : List Nat); simp)

private theorem staleReplyStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childHeld merge) .dispatch
      (.fleet (core (.refuseStaleDuty pendingKey))) (parentRefused merge) := by
  apply liftBase (s := childHeld merge) (.engine _ _ _ _ (.refuseStaleDuty _ pendingKey originalEnvelope rfl
    (staleWhenHeld merge) rfl rfl) trivial trivial) rfl rfl trivial ⟨trivial, trivial⟩ _ trivial trivial
  exact flatDrain rfl rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem blockerEditAllowed (merge : OpaqueMerge.State) :
    blockedVerdict.authorized (parentRefused merge) := by
  refine ⟨rfl, ?_, todo, rfl, rfl, ⟨by decide, (by change 0 ∉ ([] : List Nat); simp),
    (by intro impossible; cases impossible)⟩⟩
  constructor
  · intro no
    cases no
  · intro all
    have ⟨row, present, resolved⟩ := all 0 (by change 0 ∈ ([0] : List Nat); simp)
    have same : working = row := Option.some.inj present
    subst row
    rcases resolved with done | ⟨pr, _, receipt, _⟩
    · cases done
    · cases receipt

private theorem childAnswerStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childBlocked merge) .dispatch (.fleet (admit (.reply 4))) (childRefused merge) := by
  apply liftBase (s := childBlocked merge) (.admission _ _ _ _ (.answer _ 4 childRes rfl rfl rfl) trivial trivial)
    rfl rfl trivial ⟨trivial, trivial⟩ _ trivial trivial
  refine flatDrain rfl rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) ?_
  rintro issue ⟨kind, id⟩
  cases kind <;> try rfl
  rename_i epoch
  change (decide (4 = id ∧ _) && (match (fleet (childRefused merge)).grantReplies id with
    | some (.committed _) => true | _ => false) && _ && _) = false
  by_cases same : id = 4
  · subst id
    rfl
  · simp [Ne.symm same]

private theorem releaseStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childRefused merge) .daemon (.fleet (admit (.release 4))) (childReleased merge) := by
  apply liftBase (s := childRefused merge) (.admission _ _ _ _ (.release _ childRes (by change childRes ∈ [childRes, parentRes]; simp)
    (Or.inl ⟨.noCurrentEligibility, rfl⟩)) trivial trivial) rfl rfl trivial ⟨trivial, trivial⟩ _ trivial trivial
  exact flatDrain rfl rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

/-- A stale refusal was correct while the child held its provisional slot.
Once that slot is released without moving the child to another run, the same
overdue envelope is current again but the old exact key is still refused. -/
theorem bootToParentEnvelopeCurrentAfterRefusal (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (initial merge) (childReleased merge) ∧
    ¬ pendingKey.current (world (childHeld merge)) ∧
    pendingKey.current (world (childReleased merge)) ∧
    (fleet (childReleased merge)).engine.firstOrRearmed pendingKey (timed (childReleased merge)).now ∧
    (fleet (childReleased merge)).engine.eligibleSince pendingKey.child = some 0 ∧
    (fleet (childReleased merge)).engine.pending pendingKey = some originalEnvelope ∧
    (fleet (childReleased merge)).engine.owed pendingKey = none ∧
    (fleet (childReleased merge)).engine.refused pendingKey = some () := by
  have createdParent := addIssueStep (initial merge) 0 none rfl rfl rfl rfl rfl
  have createdChild := addIssueStep (parentAdded merge) 1 (some 0) rfl rfl rfl rfl rfl
  have parentVerdict := publishStep (childAdded merge) (eligibleVerdict 0) todo (freshVerdict _ _ rfl rfl rfl)
    rfl rfl rfl rfl
  have childVerdict := publishStep (parentQueued merge) (eligibleVerdict 1) todo (freshVerdict _ _ rfl rfl rfl)
    rfl rfl rfl rfl
  have blocked := publishStep (parentRefused merge) blockedVerdict todo (blockerEditAllowed merge) rfl rfl rfl rfl
  have toEnqueue := Fleet.Path.next (.next (.next (.next (.next (.next (.next (.next .initial
    createdParent) createdChild) parentVerdict) (parentReserveStep merge)) (parentAnswerStep merge))
      (waitStep merge)) (tickStep merge)) (enqueueStep merge)
  have toRelease := Fleet.Path.next (.next (.next (.next (.next (.next toEnqueue childVerdict)
    (childReserveStep merge)) (staleReplyStep merge)) blocked) (childAnswerStep merge)) (releaseStep merge)
  exact ⟨toRelease, staleWhenHeld merge, ⟨rfl, working, todo, rfl, rfl, rfl, rfl, Or.inl rfl,
    (fun _ => by change 1 ∉ ([0] : List Nat); decide), rfl⟩, Or.inl rfl, rfl, rfl, rfl, rfl⟩


private abbrev originalRequest : RuleRunner.RequestRef := .parent pendingKey

private def RefusalReplay (s : RuleRunner.State) : Prop :=
  ∃ offered observed lost replayed arrived received,
    RuleRunner.SenderStep s {} .dispatch (.offer originalRequest) offered ∧
    RuleRunner.SenderStep s offered .daemon (.arrive originalRequest) observed ∧
    RuleRunner.SenderStep s observed .daemon (.lose originalRequest) lost ∧
    RuleRunner.SenderStep s lost .dispatch (.offer originalRequest) replayed ∧
    RuleRunner.SenderStep s replayed .daemon (.arrive originalRequest) arrived ∧
    RuleRunner.SenderStep s arrived .daemon (.receive originalRequest) received ∧
    received.reply originalRequest = some .parentRefused

private theorem offerAndReplayRefusal (s : RuleRunner.State)
    (recorded : RuleRunner.RequestRecorded s originalRequest)
    (refused : RuleRunner.DurableReply s originalRequest = some .parentRefused) : RefusalReplay s := by
  have nonWork : ∀ id, originalRequest ≠ .work id := by
    intro id same
    cases same
  obtain ⟨offered, observed, lost, replayed, arrived, received, offer, observe, lose, reoffer, _,
    arrive, receive, result, _⟩ :=
    RuleRunner.senderRecoversWithoutRetry s originalRequest .parentRefused nonWork recorded refused
  exact ⟨offered, observed, lost, replayed, arrived, received, offer, observe, lose, reoffer, arrive, receive, result⟩

private def rearmFault : Rules := { parent := .dropsRefusedParentRearm }
private abbrev rearmEvent : TimedFleet.Event := core (.rearmDuty pendingKey)

private def parentRearmed (merge : OpaqueMerge.State) :=
  let s := childReleased merge
  base s (.engine (.rearmDuty pendingKey)) { fleet s with
    engine := { (fleet s).engine with owed := put (fleet s).engine.owed pendingKey (some originalEnvelope) } }

private theorem currentAfterRelease (merge : OpaqueMerge.State) :
    pendingKey.current (world (childReleased merge)) :=
  (bootToParentEnvelopeCurrentAfterRefusal merge).2.2.1

private theorem actualParentRearm (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childReleased merge) .dispatch (.fleet rearmEvent) (parentRearmed merge) := by
  apply liftBase (s := childReleased merge) (.engine _ _ _ _ (.rearmDuty _ pendingKey originalEnvelope
    rfl rfl (currentAfterRelease merge) rfl) trivial trivial) rfl rfl trivial ⟨trivial, trivial⟩ _ trivial trivial
  exact flatDrain rfl rfl (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem faultKeepsBase {s t : RuleRunner.State} {p a}
    (step : RuleRunner.Step Original s p (.fleet (.base a)) t)
    (kept : rearmFault.parent.keeps (.base a)) :
    RuleRunner.Step rearmFault s p (.fleet (.base a)) t := by
  cases step with
  | fleet move mode gap permits _ native drain =>
    exact .fleet _ move mode gap permits kept native drain
  | admission move mode gap permits _ native drain =>
    exact .admission _ move mode gap permits kept native drain
  | parent move mode gap permits native drain =>
    rcases ParentCapacityControls.originalMoves move with actual | ⟨rfl, observation⟩
    · exact .parent _ (.native actual kept) mode gap permits native drain
    · exact .parent _ (.observed observation) mode gap permits native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem faultKeepsVerdict {s t : RuleRunner.State} {v}
    (step : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step rearmFault s .dispatch (.eligibility v) t := by
  cases step
  exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption)

private theorem faultKeepsTick {s t : RuleRunner.State}
    (step : RuleRunner.Step Original s .daemon (.fleet .tick) t) :
    RuleRunner.Step rearmFault s .daemon (.fleet .tick) t := by
  cases step with
  | fleet move mode gap permits _ native drain =>
    exact .fleet _ move mode gap permits (Or.inr trivial) native drain
  | admission move mode gap permits _ native drain =>
    exact .admission _ move mode gap permits (Or.inr trivial) native drain
  | parent move mode gap permits native drain =>
    rcases ParentCapacityControls.originalMoves move with actual | ⟨impossible, _⟩
    · exact .parent _ (.native actual (Or.inr trivial)) mode gap permits native drain
    · cases impossible

private theorem faultReachesRefusal (merge : OpaqueMerge.State) :
    RuleRunner.Path rearmFault (initial merge) (childReleased merge) := by
  have createdParent := faultKeepsBase (addIssueStep (initial merge) 0 none rfl rfl rfl rfl rfl) (Or.inr trivial)
  have createdChild := faultKeepsBase (addIssueStep (parentAdded merge) 1 (some 0) rfl rfl rfl rfl rfl)
    (Or.inr trivial)
  have parentVerdict := faultKeepsVerdict
    (publishStep (childAdded merge) (eligibleVerdict 0) todo (freshVerdict _ _ rfl rfl rfl) rfl rfl rfl rfl)
  have childVerdict := faultKeepsVerdict
    (publishStep (parentQueued merge) (eligibleVerdict 1) todo (freshVerdict _ _ rfl rfl rfl) rfl rfl rfl rfl)
  have blocked := faultKeepsVerdict
    (publishStep (parentRefused merge) blockedVerdict todo (blockerEditAllowed merge) rfl rfl rfl rfl)
  have toEnqueue := Fleet.Path.next (.next (.next (.next (.next (.next (.next (.next .initial
    createdParent) createdChild) parentVerdict) (faultKeepsBase (parentReserveStep merge) (Or.inr trivial)))
    (faultKeepsBase (parentAnswerStep merge) (Or.inr trivial))) (faultKeepsBase (waitStep merge) (Or.inr trivial)))
      (faultKeepsTick (tickStep merge))) (faultKeepsBase (enqueueStep merge) (Or.inr trivial))
  exact .next (.next (.next (.next (.next (.next toEnqueue childVerdict)
    (faultKeepsBase (childReserveStep merge) (Or.inr trivial)))
    (faultKeepsBase (staleReplyStep merge) (Or.inr trivial))) blocked)
    (faultKeepsBase (childAnswerStep merge) (Or.inr trivial))) (faultKeepsBase (releaseStep merge) (Or.inr trivial))

private theorem faultBlocksRealRearm (s t : RuleRunner.State) (e : RuleRunner.Event)
    (label : e = .fleet rearmEvent ∨ e = .gap (.fleet rearmEvent)) :
    ¬ RuleRunner.Step rearmFault s .dispatch e t := by
  intro step
  rcases label with rfl | rfl
  · cases step with
    | fleet _ _ _ _ kept _ _ => exact kept.resolve_left (by decide)
    | admission _ _ _ _ kept _ _ => exact kept.resolve_left (by decide)
    | parent move _ _ _ _ =>
      cases move with
      | native _ kept => exact kept.resolve_left (by decide)
      | observed observation => cases observation
  · cases step
    exact (show rearmFault.parent.keeps rearmEvent from by assumption).resolve_left (by decide)

/-- The actual rearm consumes the retained payload, and the old exchanged
reply is still replayable after a real offer/loss/arrival/receipt. Only the
selected rearm fault leaves that common current cut without its handler. -/
theorem refusedParentRearmControl (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (initial merge) (childReleased merge) ∧
    RuleRunner.Path rearmFault (initial merge) (childReleased merge) ∧
    pendingKey.current (world (childReleased merge)) ∧
    (fleet (childReleased merge)).engine.owed pendingKey = none ∧
    RuleRunner.Step Original (childReleased merge) .dispatch (.fleet rearmEvent) (parentRearmed merge) ∧
    (fleet (parentRearmed merge)).engine.owed pendingKey = some originalEnvelope ∧
    (fleet (parentRearmed merge)).engine.pending pendingKey = some originalEnvelope ∧
    (fleet (parentRearmed merge)).engine.refused pendingKey = some () ∧
    DispatchHandler rearmEvent ∧ RefusalReplay (childReleased merge) ∧ RefusalReplay (parentRearmed merge) ∧
    ∀ t, ¬ RuleRunner.Step rearmFault (childReleased merge) .dispatch (.fleet rearmEvent) t ∧
      ¬ RuleRunner.Step rearmFault (childReleased merge) .dispatch (.gap (.fleet rearmEvent)) t := by
  refine ⟨(bootToParentEnvelopeCurrentAfterRefusal merge).1, faultReachesRefusal merge,
    currentAfterRelease merge, rfl, actualParentRearm merge, rfl, rfl, rfl, trivial,
    offerAndReplayRefusal _ (by intro absent; cases absent) rfl,
    offerAndReplayRefusal _ (by intro absent; cases absent) rfl, ?_⟩
  exact fun t => ⟨faultBlocksRealRearm _ t _ (Or.inl rfl), faultBlocksRealRearm _ t _ (Or.inr rfl)⟩

#print axioms refusedParentRearmControl

#print axioms bootToParentEnvelopeCurrentAfterRefusal

end Engine.V7.Contracts.Proofs.R9
