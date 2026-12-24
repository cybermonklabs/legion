import Engine.Proofs.R12b.Admission
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R12b.SettledCoverage

noncomputable section

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts

private def todo : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def config : NativeTiming.Limits := {}
private def boot : RuleRunner.State := {
  fleet := { fleet := Fleet.AdmissionFixture.empty }
  merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  mode := OpaqueModeDrain.initial .a2
  native := { limits := some config } }

def birth (i : IssueId) : TimedFleet.Event := .base (.engine (.engine (.create i)))

private def birthFleet (s : RuleRunner.State) (i : IssueId) : TimedFleet.State := {
  s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := {
    (world s) with dispatch := (world s).dispatch.createIssue i none todo.row } } } }

private def created (s : RuleRunner.State) (i : IssueId) : RuleRunner.State := {
  s with
  fleet := birthFleet s i
  native := s.native.captureFleet s.fleet (birth i) (birthFleet s i) }

private def before := created (created boot 0) 1

private theorem birthStep (rules : Rules) {s : RuleRunner.State} (i : IssueId)
    (fresh : (world s).dispatch.issues i = none) (unattached : s.modeIssue = none)
    (ungapped : s.gap = none) (noInput : s.native.pendingInput = none)
    (configured : s.native.limits = some config) :
    RuleRunner.Step rules s .dispatch (.fleet (birth i)) (created s i) := by
  have native : TimedFleet.Step s.fleet .dispatch (birth i) (birthFleet s i) :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ i none todo.row fresh rfl) rfl)
      trivial trivial) trivial trivial
  have drain : rules.permitsDrainFleet s (birth i) (birthFleet s i) := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨?_, ?_, ?_⟩
    · intro j x found
      change (world s).dispatch.issues j = some x at found
      by_cases same : j = i
      · subst j
        rw [fresh] at found
        cases found
      · refine ⟨x, ?_, rfl, rfl⟩
        change put (world s).dispatch.issues i (some todo) j = some x
        simpa [put, same] using found
    · rintro j ⟨kind, id⟩ e h
      cases kind <;> cases h
    · rintro j ⟨kind, id⟩ h
      cases kind <;> cases h
  have authorized : rules.permitsNativeFleet s (birth i) (birthFleet s i) := by
    simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, noInput, birth]
  exact .fleet _ (.native native) (by intro j h; rw [unattached] at h; cases h) ungapped trivial
    (Or.inr (by cases rules.parent <;> simp [birth, TimedFleet.ParentCapacityControls.removedRule])) authorized drain

/-- Both issues in the blocker probe have real Dispatch creation edges. -/
theorem blockerProbeCreatedAtBoot :
    RuleRunner.Path Original boot before ∧
    RuleRunner.Path { admission := .usesStaleBlockerVerdict } boot before ∧
      (world boot).dispatch.issues 0 = none ∧ (world boot).dispatch.issues 1 = none ∧
      (world before).dispatch.issues 0 = some todo ∧ (world before).dispatch.issues 1 = some todo := by
  refine ⟨?_, ?_, rfl, rfl, rfl, rfl⟩ <;>
    exact .next (.next .initial (birthStep _ 0 rfl rfl rfl rfl rfl)) (birthStep _ 1 rfl rfl rfl rfl rfl)

#print axioms blockerProbeCreatedAtBoot

private def eligible : RuleRunner.EligibilityVerdict := {
  issue := 0, eligibility := ⟨todo.row.basis, true⟩, source := .other, ordinal := 1 }
private def edit : RuleRunner.EligibilityVerdict := {
  issue := 0, eligibility := ⟨todo.row.basis, false⟩, source := .blockerEdit 1, ordinal := 2, edit := some .add }

def publish (s : RuleRunner.State) (v : RuleRunner.EligibilityVerdict) : TimedFleet.State :=
  { s.fleet with fleet := { s.fleet.fleet with eligibility := put s.fleet.fleet.eligibility v.issue (some v.eligibility) } }

theorem publishMove {s : RuleRunner.State} {v : RuleRunner.EligibilityVerdict}
    (authorization : v.authorized s) : TimedFleet.Step s.fleet .dispatch v.event (publish s v) := by
  obtain ⟨_, _, row, found, basis, _⟩ := authorization
  have samePayload : (⟨row.row.basis, v.eligibility.blockersHold⟩ : Admission.Eligibility) = v.eligibility := by
    rcases field : v.eligibility with ⟨stamp, holds⟩
    rw [field] at basis
    cases basis
    rfl
  unfold publish
  rw [← samePayload]
  exact .base s.fleet .dispatch (.admission (.eligibility v.issue)) _
    (.admission _ _ _ _ (.eligibility _ v.issue row v.eligibility.blockersHold found) trivial trivial) trivial trivial

def after (s : RuleRunner.State) (v : RuleRunner.EligibilityVerdict)
    (next : TimedFleet.State) : RuleRunner.State :=
  { s with
    fleet := next
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 }
    native := { s.native.captureFleet s.fleet v.event next with
      blockers := fun i => if i = v.issue then v.nextBlockers s else s.native.blockers i
      lastVerdict := put s.native.lastVerdict v.issue (some v.ordinal) } }

theorem permitVerdict (s : RuleRunner.State) (v : RuleRunner.EligibilityVerdict)
    (rules : Rules) (next : TimedFleet.State)
    (frame : (world s).dispatch.issues = (NativeDrain.world next).dispatch.issues) :
    rules.permitsDrainFleet s v.event next := by
  unfold RuleRunner.Rules.permitsDrainFleet
  split
  · trivial
  · refine ⟨fun i row found => ⟨row, (congrFun frame i).symm.trans found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> cases impossible
#print axioms publishMove
#print axioms permitVerdict


theorem eligibilityStep {s : RuleRunner.State} {v : RuleRunner.EligibilityVerdict}
    (unbound : s.modeIssue = none) (authorization : v.authorized s) (rules : Rules)
    (lost : ¬ rules.losesVerdict v) :
    RuleRunner.Step rules s .dispatch (.eligibility v) (after s v (publish s v)) :=
  .eligibility _ _ authorization (.native (publishMove authorization)) (by simp [publish, put])
    (Or.inl ⟨lost, rfl⟩) (by simp [RuleRunner.State.keepsMode, unbound])
    (permitVerdict _ _ _ _ rfl)

private def prior := after before eligible (publish before eligible)

private theorem initialVerdict : eligible.authorized before := by
  refine ⟨rfl, ?_, todo, rfl, rfl, trivial⟩
  change true = true ↔ ∀ blocker ∈ ([] : List IssueId), _
  simp

private theorem openBlocker : edit.authorized prior := by
  refine ⟨rfl, ?_, todo, rfl, rfl, ?_⟩
  · constructor
    · intro impossible
      cases impossible
    · intro all
      obtain ⟨row, found, resolved⟩ := all 1 (by simp [edit, prior, after, before, eligible,
        RuleRunner.EligibilityVerdict.nextBlockers])
      have same : todo = row := Option.some.inj (show some todo = some row from found)
      subst row
      rcases resolved with done | ⟨_, landed⟩
      · cases done
      · cases landed.2.1
  · exact ⟨by decide, by decide, by intro absent; cases absent⟩

/-- The two policies have the same configured prefix through the positive
verdict. The typed blocker edit is the next edge in both. -/
theorem blockerProbeMatchedPrehistory :
    RuleRunner.Path Original boot prior ∧
    RuleRunner.Path { admission := .usesStaleBlockerVerdict } boot prior := by
  have starts := blockerProbeCreatedAtBoot
  exact ⟨.next starts.1 (eligibilityStep rfl initialVerdict Original
    (by simp [RuleRunner.Rules.losesVerdict, eligible])),
    .next starts.2.1 (eligibilityStep rfl initialVerdict { admission := .usesStaleBlockerVerdict }
      (by simp [RuleRunner.Rules.losesVerdict, eligible]))⟩

#print axioms blockerProbeMatchedPrehistory

/-- Both configured runners execute the same typed add. Dispatch has the
same blocker relation and new issuance ordinal in the two successors. Only
the daemon's cached eligibility is stale in the selected control. -/
theorem typedBlockerEditFork :
    ∃ initial source good bad : RuleRunner.State, ∃ positive changed : RuleRunner.EligibilityVerdict,
      RuleRunner.Step Original initial .dispatch (.eligibility positive) source ∧
      RuleRunner.Step Original source .dispatch (.eligibility changed) good ∧
      RuleRunner.Step { admission := .usesStaleBlockerVerdict } source .dispatch (.eligibility changed) bad ∧
      changed.source = .blockerEdit 1 ∧ changed.edit = some .add ∧
      (world source).dispatch.issues 0 = (world bad).dispatch.issues 0 ∧
      (fleet source).eligibility 0 = some ⟨todo.row.basis, true⟩ ∧
      (fleet good).eligibility 0 = some ⟨todo.row.basis, false⟩ ∧
      (fleet bad).eligibility 0 = some ⟨todo.row.basis, true⟩ ∧
      good.native.blockers 0 = [1] ∧ bad.native.blockers 0 = [1] ∧
      good.native.lastVerdict 0 = some 2 ∧ bad.native.lastVerdict 0 = some 2 := by
  let badRules : Rules := { admission := .usesStaleBlockerVerdict }
  have old := eligibilityStep rfl initialVerdict Original (by simp [RuleRunner.Rules.losesVerdict, eligible])
  have good := eligibilityStep rfl openBlocker Original (by simp [RuleRunner.Rules.losesVerdict, edit])
  have bad : RuleRunner.Step badRules prior .dispatch (.eligibility edit) (after prior edit prior.fleet) :=
    .eligibility _ _ openBlocker (.native (publishMove openBlocker)) rfl (Or.inr ⟨rfl, rfl⟩)
      (by intro i h; cases h) (permitVerdict _ _ _ _ rfl)
  exact ⟨before, prior, _, _, eligible, edit, old, good, bad, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

private def currentGood := after prior edit (publish prior edit)
private def stale := after prior edit prior.fleet
private def reservation : Admission.Reservation := ⟨3, ⟨0, 0⟩, todo.row.basis, .needsGrant⟩

private theorem staleFirst (j : IssueId) (row : Issue) (route : Admission.Route)
    (candidate : stale.fleet.fleet.admission.candidate j row route) :
    stale.fleet.fleet.admission.precedesOrTies 0 .needsGrant j route := by
  by_cases same : j = 0
  · subst j
    have found : some todo = some row := candidate.1.1
    cases Option.some.inj found
    cases route with
    | needsGrant => exact Admission.State.precedesSelf _ _ _
    | alreadyWorking =>
      rcases candidate.2.1 with h | h | h | h <;> cases h
  · have found := candidate.1.2.2
    change put (fun _ : IssueId => none) 0 (some (⟨todo.row.basis, true⟩ : Admission.Eligibility)) j =
      some ⟨row.row.basis, true⟩ at found
    simp [put, same] at found

private theorem goodHasNoCandidate (i : IssueId) (row : Issue) (route : Admission.Route) :
    ¬ currentGood.fleet.fleet.admission.candidate i row route := by
  intro candidate
  by_cases same : i = 0
  · subst i
    have impossible : some (⟨todo.row.basis, false⟩ : Admission.Eligibility) =
        some ⟨row.row.basis, true⟩ := candidate.1.2.2
    exact Bool.noConfusion (congrArg Admission.Eligibility.blockersHold (Option.some.inj impossible))
  · have found := candidate.1.2.2
    change put (put (fun _ : IssueId => none) 0 (some (⟨todo.row.basis, true⟩ : Admission.Eligibility))) 0
      (some ⟨todo.row.basis, false⟩) i = some ⟨row.row.basis, true⟩ at found
    simp [put, same] at found

private def reservedFleet : TimedFleet.State := {
  stale.fleet with
  fleet := { (fleet stale) with
    occupied := [reservation]
    grants := put (fleet stale).grants 3 (some reservation)
    engine := { (fleet stale).engine with world := { (world stale) with
      daemon := { (world stale).daemon with slots := [0] } } } } }

private theorem staleNativeReserve :
    TimedFleet.Step stale.fleet .daemon (.base (.admission (.reserve 3))) reservedFleet := by
  have ready : stale.fleet.fleet.admission.candidate 0 todo .needsGrant :=
    ⟨⟨rfl, rfl, rfl⟩, rfl, by intro res h; cases h⟩
  exact .base _ _ _ _ (.admission _ _ _ _ (.reserve _ 0 3 todo .needsGrant ready (by decide) rfl staleFirst)
    trivial ⟨0, rfl⟩) trivial trivial

private def blockerHeld : RuleRunner.State := {
  stale with
  fleet := reservedFleet
  native := stale.native.captureFleet stale.fleet (.base (.admission (.reserve 3))) reservedFleet }

/-- The actual admission transition refuses to allocate from the edited
original view, but has a legal one-slot reservation from the stale view. -/
theorem typedBlockerAdmissionOutcomes :
    (∀ t, ¬ TimedFleet.Step currentGood.fleet .daemon (.base (.admission (.reserve 3))) t) ∧
    ∃ t, TimedFleet.Step stale.fleet .daemon (.base (.admission (.reserve 3))) t ∧
      t.fleet.occupied = [reservation] ∧ t.fleet.grants 3 = some reservation := by
  constructor
  · intro t move
    have projected : Admission.Step currentGood.fleet.fleet.admission .daemon (.reserve 3) t.fleet.admission :=
      Fleet.stepProjectsAdmission (TimedFleet.projectsFleet move)
    generalize t.fleet.admission = endpoint at projected
    cases projected
    exact goodHasNoCandidate _ _ _ (by assumption)
  · exact ⟨reservedFleet, staleNativeReserve, rfl, rfl⟩

/-- The stale view permits a real reservation in the configured runner,
including the native queue entry for the same admission grant address. -/
theorem staleBlockerViewReserves :
    ∃ t : RuleRunner.State,
      RuleRunner.Step { admission := .usesStaleBlockerVerdict } stale .daemon
        (.fleet (.base (.admission (.reserve 3)))) t ∧
      (fleet t).occupied = [reservation] ∧ (fleet t).grants 3 = some reservation ∧
      (world t).dispatch.issues 0 = some todo ∧ (fleet t).grantReplies 3 = none ∧
      t.modeIssue = none ∧ t.gap = none ∧ t.native.pendingInput = none ∧ t = blockerHeld := by
  let t := reservedFleet
  have moved := staleNativeReserve
  have held : t.fleet.occupied = [reservation] := rfl
  have registered : t.fleet.grants 3 = some reservation := rfl
  let rules : Rules := { admission := .usesStaleBlockerVerdict }
  let event : TimedFleet.Event := .base (.admission (.reserve 3))
  let recorded := blockerHeld
  have issueFrame := TimedFleet.writesOnlyOwnedFacts moved (.core .issue) (by decide)
  have replyFrame := TimedFleet.writesOnlyOwnedFacts moved .grantReplies (by decide)
  have drain : rules.permitsDrainFleet stale event t := by
    refine ⟨fun i x found => ⟨x, (congrFun issueFrame i).trans found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect authored
      cases kind <;> try cases authored
      rename_i generation
      change (if decide (3 = id ∧ stale.fleet.fleet.grants id = none) &&
        (t.fleet.grants id).any (fun res => decide (res.key.issue = i)) &&
        ((world stale).dispatch.issues i).any (fun row => decide (row.modeEpoch = generation)) then
          ((world stale).dispatch.issues i).map
            (fun x => ⟨id, .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩)
        else none) = some effect at authored
      by_cases atAddress : id = 3
      · subst id
        rw [registered] at authored
        by_cases atIssue : i = 0
        · subst i
          by_cases stamped : generation = 0
          · subst generation
            have exactEffect : (⟨3, .admissionGrant 0, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
              Option.some.inj authored
            subst effect
            exact ⟨rfl, rfl, todo, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩⟩
          · change (if decide (0 = generation) then _ else none) = some effect at authored
            simp [Ne.symm stamped] at authored
        · simp [reservation, Ne.symm atIssue] at authored
      · simp [Ne.symm atAddress] at authored
    · rintro i ⟨kind, id⟩ consumed
      cases kind <;> cases consumed
  have step : RuleRunner.Step rules stale .daemon (.fleet event) recorded :=
    .fleet _ (.native moved) (by intro _ attached; cases attached) rfl trivial (Or.inl rfl)
      ⟨trivial, trivial⟩ drain
  exact ⟨recorded, step, held, registered, (congrFun issueFrame 0).trans rfl,
    (congrFun replyFrame 3).trans rfl, rfl, rfl, rfl, rfl⟩

#print axioms staleBlockerViewReserves

theorem stopFamilyKeepsMode {w : World} {issue j : IssueId} {x y : Issue} {actor : StopActor}
    (root : w.dispatch.issues issue = some x) (found : w.dispatch.issues j = some y) :
    ∃ row, (w.stopFamily (x.key issue) x actor).dispatch.issues j = some row ∧
      row.modeEpoch = y.modeEpoch ∧ row.stepless = y.stepless := by
  classical
  by_cases same : j = issue
  · subst j
    have equal : x = y := Option.some.inj (root.symm.trans found)
    subst y
    exact ⟨x.withStop (x.key issue) actor, by simp [World.stopFamily, Issue.key, put], rfl, rfl⟩
  · by_cases child : w.stopDescendant issue j
    · by_cases done : y.row.status = .done
      · exact ⟨y, by simp [World.stopFamily, Issue.key, put, same, child, found, done], rfl, rfl⟩
      · exact ⟨y.withStop (y.key j) actor,
          by simp [World.stopFamily, Issue.key, put, same, child, found, done], rfl, rfl⟩
    · exact ⟨y, by simp [World.stopFamily, Issue.key, put, same, child, found], rfl, rfl⟩

def stopLabel (i : IssueId) : TimedFleet.Event := .base (.admission (.stopWaiting i))

def stoppedState (s : RuleRunner.State) (i : IssueId) (row : Issue) (actor : StopActor) : RuleRunner.State :=
  let w := (world s).stopFamily (row.key i) row actor
  let f : TimedFleet.State := {
    s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet (stopLabel i) f }

/-- A common authorized stop can settle the waiting issue after the
blocker fork. It does not consume or remove the bad arm's held slot. -/
theorem stopWaitingPreservesReservation (rules : Rules) (s : RuleRunner.State)
    (i : IssueId) (row : Issue) (actor : StopActor)
    (found : (world s).dispatch.issues i = some row) (queued : row.row.status = .todo)
    (authorized : row.custody.authorizesStop actor)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) :
    ∃ t, RuleRunner.Step rules s .dispatch (.fleet (stopLabel i)) t ∧
      (world t).dispatch.issues i = some (row.withStop (row.key i) actor) ∧
      (fleet t).occupied = (fleet s).occupied ∧ (fleet t).grants = (fleet s).grants ∧
      (fleet t).grantReplies = (fleet s).grantReplies ∧
      t.modeIssue = none ∧ t.gap = none ∧ t.native.pendingInput = none ∧ t = stoppedState s i row actor := by
  let w := (world s).stopFamily (row.key i) row actor
  let t := stoppedState s i row actor
  let f := t.fleet
  have dispatch : TimedFleet.Step s.fleet .dispatch (stopLabel i) f :=
    .base _ _ _ _ (.admission _ _ _ _ (.stopWaiting _ i row actor found queued authorized)
      trivial trivial) trivial trivial
  have modes : s.keepsMode f := by
    intro _ h
    rw [unattached] at h
    cases h
  have native : rules.permitsNativeFleet s (stopLabel i) f := by
    cases configured : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, configured, stopLabel, RuleRunner.Rules.allowsNormal, unbuffered]
  have drain : rules.permitsDrainFleet s (stopLabel i) f := by
    cases configured : s.native.limits with
    | none => simp [RuleRunner.Rules.permitsDrainFleet, configured]
    | some limits =>
      simp only [RuleRunner.Rules.permitsDrainFleet, configured]
      refine ⟨fun j x present => stopFamilyKeepsMode (j := j) (actor := actor) found present, ?_, ?_⟩
      · rintro j ⟨kind, rid⟩ effect captured
        cases kind <;> cases captured
      · rintro j ⟨kind, rid⟩ consumed
        cases kind <;> cases consumed
  refine ⟨t, .fleet s (.native dispatch) modes ungapped trivial
    (Or.inr (by cases rules.parent <;> simp [stopLabel, TimedFleet.ParentCapacityControls.removedRule])) native drain,
    ?_, rfl, rfl, rfl, unattached, ungapped, unbuffered, rfl⟩
  change w.dispatch.issues i = _
  simp [w, World.stopFamily, Issue.key, put]

#print axioms stopWaitingPreservesReservation

def refusalEdge (id : Nat) : TimedFleet.Event := .base (.admission (.reply id))

def refusedState (s : RuleRunner.State) (res : Admission.Reservation) (reason : Admission.Refusal) :
    RuleRunner.State :=
  let f : TimedFleet.State := {
    s.fleet with fleet := { (fleet s) with grantReplies := put (fleet s).grantReplies res.id (some (.refused reason)) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet (refusalEdge res.id) f }

/-- The reservation remains a durable request after stop. Dispatch still
answers its exact ID, but no execution grant or new issue revision commits. -/
theorem answerStoppedReservation (rules : Rules) (s : RuleRunner.State)
    (res : Admission.Reservation) (row : Issue)
    (found : (world s).dispatch.issues res.key.issue = some row)
    (stopped : row.row.status = .backlog)
    (sent : (fleet s).grants res.id = some res) (todoRoute : res.route = .needsGrant)
    (unanswered : (fleet s).grantReplies res.id = none)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (unbuffered : s.native.pendingInput = none) :
    ∃ t reason, RuleRunner.Step rules s .dispatch (.fleet (refusalEdge res.id)) t ∧
      (fleet t).grantReplies res.id = some (.refused reason) ∧
      (world t).dispatch.issues = (world s).dispatch.issues ∧
      (fleet t).occupied = (fleet s).occupied ∧ (fleet t).grants = (fleet s).grants ∧
      t.modeIssue = none ∧ t.gap = none ∧ t.native.pendingInput = none ∧ t = refusedState s res reason ∧
      (fleet s).admission.answer res = (.refused reason, world s) := by
  obtain ⟨reason, reply⟩ := stoppedGrantRefused (s := (fleet s).admission) (res := res) found stopped
  let next : Admission.State := { (fleet s).admission with
    world := world s
    replies := put (fleet s).grantReplies res.id (some (.refused reason)) }
  let f : TimedFleet.State := {
    s.fleet with fleet := { (fleet s) with grantReplies := next.replies } }
  let t := refusedState s res reason
  have answer : Admission.Step (fleet s).admission .dispatch (.reply res.id) next := by
    have native := Admission.Step.answer (fleet s).admission res.id res sent todoRoute unanswered
    rw [reply] at native
    exact native
  have actual : TimedFleet.Step s.fleet .dispatch (refusalEdge res.id) f :=
    .base _ _ _ _ (.admission _ _ _ _ answer trivial trivial) trivial trivial
  have native : rules.permitsNativeFleet s (refusalEdge res.id) f := by
    cases configured : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, configured, refusalEdge, RuleRunner.Rules.allowsNormal, unbuffered]
  have drain : rules.permitsDrainFleet s (refusalEdge res.id) f := by
    cases configured : s.native.limits with
    | none => simp [RuleRunner.Rules.permitsDrainFleet, configured]
    | some limits =>
      simp only [RuleRunner.Rules.permitsDrainFleet, configured]
      refine ⟨fun _ x stamped => ⟨x, stamped, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, rid⟩ effect queued
        cases kind <;> cases queued
      · rintro i ⟨kind, rid⟩ committed
        cases kind <;> try cases committed
        by_cases same : rid = res.id
        · subst rid
          simp [NativeDrain.captureCommit, refusalEdge, f, next, put] at committed
        · simp [NativeDrain.captureCommit, refusalEdge, Ne.symm same] at committed
  refine ⟨t, reason, .fleet s (.native actual) ?_ ungapped trivial
    (Or.inr (by cases rules.parent <;> simp [refusalEdge, TimedFleet.ParentCapacityControls.removedRule])) native drain,
    ?_, rfl, rfl, rfl, unattached, ungapped, unbuffered, rfl, reply⟩
  · intro _ attached
    rw [unattached] at attached
    cases attached
  · change put (fleet s).grantReplies res.id (some (.refused reason)) res.id = _
    simp [put]

#print axioms answerStoppedReservation

def releasedState (s : RuleRunner.State) (res : Admission.Reservation) : RuleRunner.State :=
  let e : TimedFleet.Event := .base (.admission (.release res.id))
  let w := { (world s) with daemon := { (world s).daemon with
    slots := (world s).daemon.slots.filter (· != res.key.issue) } }
  let f : TimedFleet.State := { s.fleet with fleet := {
    (fleet s) with
    engine := { (fleet s).engine with world := w }
    occupied := (fleet s).occupied.filter (fun q => q.key.issue != res.key.issue) } }
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

/-- Releasing a refused reservation removes the held slot, not the
record of the request or Dispatch's reply to it. -/
theorem releaseRefusedReservation (rules : Rules) (s : RuleRunner.State)
    (res : Admission.Reservation) (reason : Admission.Refusal)
    (held : res ∈ (fleet s).occupied) (refused : (fleet s).grantReplies res.id = some (.refused reason))
    (releaseEnabled : rules.admission ≠ .dropsStoppedSlotRelease)
    (unattached : s.modeIssue = none) (ungapped : s.gap = none) (unbuffered : s.native.pendingInput = none) :
    ∃ t, RuleRunner.Step rules s .daemon (.fleet (.base (.admission (.release res.id)))) t ∧
      res ∉ (fleet t).occupied ∧ (fleet t).grants = (fleet s).grants ∧
      (fleet t).grantReplies res.id = some (.refused reason) ∧ t = releasedState s res := by
  let e : TimedFleet.Event := .base (.admission (.release res.id))
  let t := releasedState s res
  let f := t.fleet
  have actual : TimedFleet.Step s.fleet .daemon e f :=
    .base _ _ _ _ (.admission _ _ _ _ (.release _ res held (Or.inl ⟨reason, refused⟩)) trivial trivial)
      trivial trivial
  have native : rules.permitsNativeFleet s e f := by
    cases configured : s.native.limits <;>
      simp [RuleRunner.Rules.permitsNativeFleet, configured, e, RuleRunner.Rules.allowsNormal, unbuffered, releaseEnabled]
  have drain : rules.permitsDrainFleet s e f := by
    cases configured : s.native.limits with
    | none => simp [RuleRunner.Rules.permitsDrainFleet, configured]
    | some limits =>
      simp only [RuleRunner.Rules.permitsDrainFleet, configured]
      refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, id⟩ effect captured
        cases kind <;> cases captured
      · rintro i ⟨kind, id⟩ captured
        cases kind <;> cases captured
  refine ⟨t, .fleet s (.native actual) ?_ ungapped trivial
    (Or.inr (by cases rules.parent <;> simp [TimedFleet.ParentCapacityControls.removedRule])) native drain, ?_, rfl, refused, rfl⟩
  · intro _ attached
    rw [unattached] at attached
    cases attached
  · change res ∉ (fleet s).occupied.filter (fun item => item.key.issue != res.key.issue)
    simp

#print axioms releaseRefusedReservation

/-- Both branches can stop at the same authorized Dispatch command. Only
the branch that reserved under stale eligibility must settle a grant reply. -/
theorem blockerArmsReachSettlement :
    ∃ good bad reason,
      RuleRunner.Path Original currentGood good ∧
      RuleRunner.Path { admission := .usesStaleBlockerVerdict } stale bad ∧
      (fleet good).grants 3 = none ∧ (fleet good).grantReplies 3 = none ∧
      (fleet bad).grants 3 = some reservation ∧
      (fleet bad).grantReplies 3 = some (.refused reason) ∧
      reservation ∉ (fleet bad).occupied := by
  let mutant : Rules := { admission := .usesStaleBlockerVerdict }
  obtain ⟨good, stopGood, _, _, goodGrants, goodReplies, _, _, _, _⟩ :=
    stopWaitingPreservesReservation Original currentGood 0 todo (.person 0) rfl rfl rfl rfl rfl rfl
  obtain ⟨held, reserve, occupied, grant, found, noAnswer, mode, gap, buffer, _⟩ := staleBlockerViewReserves
  obtain ⟨parked, stopBad, stopped, stillHeld, sameGrant, sameReply, attached, tracked, pending, _⟩ :=
    stopWaitingPreservesReservation mutant held 0 todo (.person 0) found rfl rfl mode gap buffer
  have stamp : (world parked).dispatch.issues reservation.key.issue =
      some (todo.withStop (todo.key 0) (.person 0)) := stopped
  have sent : (fleet parked).grants reservation.id = some reservation := (congrFun sameGrant 3).trans grant
  have missing : (fleet parked).grantReplies reservation.id = none := (congrFun sameReply 3).trans noAnswer
  obtain ⟨answered, reason, reply, refused, _, holds, grantUnchanged, attached', tracked', pending', _, _⟩ :=
    answerStoppedReservation mutant parked reservation _ stamp rfl sent rfl missing attached tracked pending
  have listed : reservation ∈ (fleet answered).occupied := by
    rw [holds, stillHeld, occupied]
    exact List.mem_cons_self ..
  obtain ⟨bad, release, absent, retained, receipt, _⟩ :=
    releaseRefusedReservation mutant answered reservation reason listed refused (by decide) attached' tracked' pending'
  have records : (fleet answered).grants 3 = some reservation := (congrFun grantUnchanged 3).trans sent
  exact ⟨good, bad, reason, .next .initial stopGood,
    .next (.next (.next (.next .initial reserve) stopBad) reply) release,
    (congrFun goodGrants 3).trans rfl, (congrFun goodReplies 3).trans rfl,
    (congrFun retained 3).trans records, receipt, absent⟩

#print axioms blockerArmsReachSettlement

/-- The refusal offered after release comes from Dispatch's durable reply
for that ID. The mailbox arrival is separate from the receiver's receipt. -/
theorem receiveRefusedGrant (s : RuleRunner.State) (id : Nat) (reservation : Admission.Reservation)
    (reason : Admission.Refusal) (recorded : (fleet s).grants id = some reservation)
    (refused : (fleet s).grantReplies id = some (.refused reason)) :
    ∃ offered arrived received : RuleRunner.SenderState,
      RuleRunner.SenderStep s {} .dispatch (.offer (.grant id)) offered ∧
      RuleRunner.SenderStep s offered .daemon (.arrive (.grant id)) arrived ∧
      RuleRunner.SenderStep s arrived .daemon (.receive (.grant id)) received ∧
      received.reply (.grant id) = some (.grant (.refused reason)) := by
  let req : RuleRunner.RequestRef := .grant id
  have durable : RuleRunner.DurableReply s req = some (.grant (.refused reason)) := by
    change ((fleet s).grantReplies id).map RuleRunner.ReplyPayload.grant = _
    rw [refused]
    rfl
  have written : RuleRunner.RequestRecorded s req := by
    change (fleet s).grants id ≠ none
    rw [recorded]
    intro h
    cases h
  have nonWork (other : Nat) : req ≠ .work other := by
    change RuleRunner.RequestRef.grant id ≠ .work other
    intro impossible
    cases impossible
  let offered : RuleRunner.SenderState := { offered := put (fun _ => none) req (some ()) }
  let arrived : RuleRunner.SenderState := { offered with arrived := put offered.arrived req (some ()) }
  have sent := RuleRunner.SenderStep.offer (s := s) {} req
    nonWork written (by rw [durable]; intro h; cases h) rfl rfl
  have taken := RuleRunner.SenderStep.arrive (s := s) offered req
    nonWork (by simp [offered, put]) rfl rfl
  have stored := RuleRunner.SenderStep.receive (s := s) arrived req (.grant (.refused reason))
    nonWork written durable rfl
    (by simp [arrived, offered, put]) (by simp [arrived, put])
  exact ⟨_, _, _, sent, taken, stored, by simp [put, req]⟩

#print axioms receiveRefusedGrant

#print axioms typedBlockerAdmissionOutcomes
#print axioms typedBlockerEditFork

namespace BlockerTrace

def probe : Admission.Reservation × RuleRunner.EligibilityVerdict := (reservation, edit)

def rules (faulty : Bool) : Rules := if faulty then { admission := .usesStaleBlockerVerdict } else Original

private def tick (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem tickStep (s : RuleRunner.State) (mode : s.modeIssue = none) (gap : s.gap = none)
    (unbuffered : s.native.pendingInput = none) (configured : s.native.limits = some config) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (tick s) := by
  have drain : Original.permitsDrainFleet s .tick (tick s).fleet := by
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet _ (.native (.tick _)) (by intro _ attached; rw [mode] at attached; cases attached)
    gap trivial (Or.inl rfl)
    (by simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, unbuffered]) drain

private def advance : Nat → RuleRunner.State → RuleRunner.State
  | 0, s => s
  | n + 1, s => tick (advance n s)

private def parkedGood := stoppedState (tick currentGood) 0 todo (.person 0)
private def parkedBad := stoppedState blockerHeld 0 todo (.person 0)
private def denied := refusedState parkedBad reservation .noCurrentEligibility
private def released := releasedState denied reservation
def askGrant : RuleRunner.RequestRef := .grant 3
private def rejection : RuleRunner.ReplyPayload := .grant (.refused .noCurrentEligibility)
private def offerMail : RuleRunner.SenderState := { offered := put (fun _ => none) askGrant (some ()) }
private def arriveMail : RuleRunner.SenderState := { offerMail with arrived := put offerMail.arrived askGrant (some ()) }
private def consumeMail : RuleRunner.SenderState := {
  arriveMail with
  reply := put arriveMail.reply askGrant (some rejection)
  offered := put arriveMail.offered askGrant none
  arrived := put arriveMail.arrived askGrant none
  expired := put arriveMail.expired askGrant none }

def sample (faulty : Bool) : Nat → RuleRunner.State
  | 0 => boot
  | 1 => created boot 0
  | 2 => before
  | 3 => prior
  | 4 => if faulty then stale else currentGood
  | 5 => if faulty then blockerHeld else tick currentGood
  | 6 => if faulty then parkedBad else parkedGood
  | 7 => if faulty then denied else advance 1 parkedGood
  | n + 8 => if faulty then released else advance (n + 2) parkedGood

def sender (faulty : Bool) : Nat → RuleRunner.SenderState
  | 9 => if faulty then offerMail else {}
  | 10 => if faulty then arriveMail else {}
  | _ + 11 => if faulty then consumeMail else {}
  | _ => {}

def signal (faulty : Bool) (n : Nat) : Option RuleRunner.SenderAction :=
  if faulty then
    match n with
    | 8 => some (.offer askGrant)
    | 9 => some (.arrive askGrant)
    | 10 => some (.receive askGrant)
    | _ => none
  else none

def owner (faulty : Bool) : Nat → Part
  | 0 | 1 | 2 | 3 | 5 => .dispatch
  | 6 | 8 => if faulty then .dispatch else .daemon
  | _ => .daemon

def event (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (birth 0)
  | 1 => .fleet (birth 1)
  | 2 => .eligibility eligible
  | 3 => .eligibility edit
  | 4 => if faulty then .fleet (.base (.admission (.reserve 3))) else .fleet .tick
  | 5 => .fleet (stopLabel 0)
  | 6 => if faulty then .fleet (refusalEdge 3) else .fleet .tick
  | 7 => if faulty then .fleet (.base (.admission (.release 3))) else .fleet .tick
  | n + 8 => ((signal faulty (n + 8)).map RuleRunner.Event.sender).getD (.fleet .tick)

private theorem reserveBad : RuleRunner.Step (rules true) stale .daemon
    (.fleet (.base (.admission (.reserve 3)))) blockerHeld := by
  obtain ⟨_, edge, _, _, _, _, _, _, _, rfl⟩ := staleBlockerViewReserves
  exact edge

private theorem stopGood : RuleRunner.Step Original (tick currentGood) .dispatch (.fleet (stopLabel 0)) parkedGood := by
  obtain ⟨_, edge, _, _, _, _, _, _, _, rfl⟩ :=
    stopWaitingPreservesReservation Original (tick currentGood) 0 todo (.person 0) rfl rfl rfl rfl rfl rfl
  exact edge

private theorem stopBad : RuleRunner.Step (rules true) blockerHeld .dispatch (.fleet (stopLabel 0)) parkedBad := by
  obtain ⟨_, edge, _, _, _, _, _, _, _, rfl⟩ :=
    stopWaitingPreservesReservation (rules true) blockerHeld 0 todo (.person 0) rfl rfl rfl rfl rfl rfl
  exact edge

private theorem refuseBad : RuleRunner.Step (rules true) parkedBad .dispatch (.fleet (refusalEdge 3)) denied := by
  obtain ⟨_, reason, edge, _, _, _, _, _, _, _, rfl, actual⟩ :=
    answerStoppedReservation (rules true) parkedBad reservation _ (show (world parkedBad).dispatch.issues 0 =
      some (todo.withStop (todo.key 0) (.person 0)) from rfl) rfl rfl rfl rfl rfl rfl rfl
  have same : Admission.Reply.refused .noCurrentEligibility = Admission.Reply.refused reason :=
    congrArg Prod.fst actual
  injection same with sameReason
  subst reason
  exact edge

private theorem releaseBad : RuleRunner.Step (rules true) denied .daemon (.fleet (.base (.admission (.release 3)))) released := by
  obtain ⟨_, edge, _, _, _, rfl⟩ :=
    releaseRefusedReservation (rules true) denied reservation .noCurrentEligibility (List.mem_cons_self ..)
      rfl (by decide) rfl rfl rfl
  exact edge

private theorem excludesWork (id : Nat) : askGrant ≠ .work id := by
  change RuleRunner.RequestRef.grant 3 ≠ .work id
  intro impossible
  cases impossible

private theorem offerBad : RuleRunner.SenderStep released {} .dispatch (.offer askGrant) offerMail :=
  .offer _ _ excludesWork (by intro h; cases h) (by intro h; cases h) rfl rfl

private theorem arriveBad : RuleRunner.SenderStep released offerMail .daemon (.arrive askGrant) arriveMail :=
  .arrive _ _ excludesWork (by simp [offerMail, put]) rfl rfl

private theorem receiveBad : RuleRunner.SenderStep released arriveMail .daemon (.receive askGrant) consumeMail :=
  .receive _ _ rejection excludesWork (by intro h; cases h) rfl rfl
    (by simp [arriveMail, offerMail, put]) (by simp [arriveMail, put])

private theorem priorStep (faulty : Bool) :
    RuleRunner.Step (rules faulty) before .dispatch (.eligibility eligible) prior := by
  apply eligibilityStep rfl initialVerdict
  exact fun h => by cases h

private theorem editBad : RuleRunner.Step (rules true) prior .dispatch (.eligibility edit) stale :=
  .eligibility _ _ openBlocker (.native (publishMove openBlocker)) rfl (Or.inr ⟨rfl, rfl⟩)
    (by intro _ h; cases h) (permitVerdict _ _ _ _ rfl)

private theorem goodStep (n : Nat) (within : n < 11) :
    RuleRunner.Step Original (sample false n) (owner false n) (event false n) (sample false (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact birthStep _ 0 rfl rfl rfl rfl rfl
  · exact birthStep _ 1 rfl rfl rfl rfl rfl
  · exact priorStep false
  · exact eligibilityStep rfl openBlocker Original (by intro h; cases h)
  · exact tickStep _ rfl rfl rfl rfl
  · exact stopGood
  · exact tickStep _ rfl rfl rfl rfl
  · exact tickStep _ rfl rfl rfl rfl
  · exact tickStep _ rfl rfl rfl rfl
  · exact tickStep _ rfl rfl rfl rfl
  · exact tickStep _ rfl rfl rfl rfl
  · omega

private theorem badStep (n : Nat) (within : n < 8) :
    RuleRunner.Step (rules true) (sample true n) (owner true n) (event true n) (sample true (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact birthStep _ 0 rfl rfl rfl rfl rfl
  · exact birthStep _ 1 rfl rfl rfl rfl rfl
  · exact priorStep true
  · exact editBad
  · exact reserveBad
  · exact stopBad
  · exact refuseBad
  · exact releaseBad
  · omega

def blockerPrefix (faulty : Bool) : FairContinuation.Prefix (rules faulty) 11 where
  state := sample faulty
  owner := owner faulty
  event := event faulty
  sender := sender faulty
  senderEvent := signal faulty
  valid n bound := by
    cases faulty with
    | false =>
      have actual := goodStep n bound
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
        first | exact ⟨actual, rfl, Or.inr (Or.inl trivial)⟩ | omega
    | true =>
      by_cases beforeMail : n < 8
      · have actual := badStep n beforeMail
        rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later <;>
          first | exact ⟨actual, rfl, Or.inr (Or.inl trivial)⟩ | omega
      · have point : n = 8 ∨ n = 9 ∨ n = 10 := by omega
        rcases point with rfl | rfl | rfl
        · exact ⟨rfl, ⟨rfl, offerBad⟩, Or.inr (Or.inl trivial)⟩
        · exact ⟨rfl, ⟨rfl, arriveBad⟩, Or.inr (Or.inl trivial)⟩
        · exact ⟨rfl, ⟨rfl, receiveBad⟩, Or.inr (Or.inl trivial)⟩

/-- The protected-delivery control preserves creation and the blocker edit. -/
theorem protectedVerdictBootStep (faulty : Bool) (n : Nat) (early : n < 4) :
    RuleRunner.Step (if faulty then { admission := .missesProtectedVerdict } else Original)
      (sample false n) (owner false n) (event false n) (sample false (n + 1)) := by
  rcases n with _ | _ | _ | _ | later
  · exact birthStep _ 0 rfl rfl rfl rfl rfl
  · exact birthStep _ 1 rfl rfl rfl rfl rfl
  · exact eligibilityStep rfl initialVerdict _ (by cases faulty <;> intro lost <;> cases lost)
  · exact eligibilityStep rfl openBlocker _ (by cases faulty <;> intro lost <;> cases lost)
  · omega

#print axioms protectedVerdictBootStep

theorem sharedBeforeBlockerEdit (n : Nat) (before : n ≤ 3) :
    sample false n = sample true n ∧ sender false n = sender true n := by
  rcases n with _ | _ | _ | _ | later <;> first | exact ⟨rfl, rfl⟩ | omega

#print axioms blockerPrefix
#print axioms sharedBeforeBlockerEdit

private theorem settledNoCandidate (faulty : Bool) (i : IssueId) (row : Issue) (route : Admission.Route) :
    ¬ (fleet (sample faulty 11)).admission.candidate i row route := by
  intro candidate
  cases faulty
  case false =>
    by_cases same : i = 0
    · subst i
      have found : some (⟨todo.row.basis, false⟩ : Admission.Eligibility) =
          some ⟨row.row.basis, true⟩ := candidate.1.2.2
      exact Bool.noConfusion (congrArg Admission.Eligibility.blockersHold (Option.some.inj found))
    · have found := candidate.1.2.2
      change (fleet currentGood).eligibility i = some ⟨row.row.basis, true⟩ at found
      simp [currentGood, prior, before, after, publish, edit, eligible, boot, created, birthFleet,
        Fleet.AdmissionFixture.empty, put, same] at found
  case true =>
    by_cases same : i = 0
    · subst i
      have found : some (todo.withStop (todo.key 0) (.person 0)) = some row := candidate.1.1
      cases Option.some.inj found
      cases route
      · cases candidate.2.1
      · rcases candidate.2.1 with h | h | h | h <;> cases h
    · have found := candidate.1.2.2
      change put (fun _ => none) 0 (some (⟨todo.row.basis, true⟩ : Admission.Eligibility)) i =
        some ⟨row.row.basis, true⟩ at found
      simp [put, same] at found

private theorem settledGrantAnswered (faulty : Bool) (id : Nat) (res : Admission.Reservation)
    (recorded : (fleet (sample faulty 11)).grants id = some res) :
    (fleet (sample faulty 11)).grantReplies id ≠ none := by
  cases faulty
  case false => cases recorded
  case true =>
    by_cases correct : id = 3
    · subst id; intro absent; cases absent
    · change put (fun _ => none) 3 (some reservation) id = some res at recorded
      simp [put, correct] at recorded

private theorem settledMailReceived (faulty : Bool) (req : RuleRunner.RequestRef)
    (durable : RuleRunner.DurableReply (sample faulty 11) req ≠ none) :
    (sender faulty 11).reply req ≠ none := by
  cases faulty
  case false => cases req <;> exact (durable rfl).elim
  case true =>
    cases req with
    | grant id =>
      by_cases correct : id = 3
      · subst id; intro absent; cases absent
      · have absent : RuleRunner.DurableReply (sample true 11) (.grant id) = none := by
          change (put (fun _ => none) 3 (some (.refused .noCurrentEligibility : Admission.Reply)) id).map
            RuleRunner.ReplyPayload.grant = none
          simp [put, correct]
        exact (durable absent).elim
    | work id => exact (durable rfl).elim
    | terminal id => exact (durable rfl).elim
    | parent id => exact (durable rfl).elim

private theorem settledLedger (faulty : Bool) (i : IssueId) :
    (∃ mode, ((sample faulty 11).native.drain.ledger (sample faulty 11).fleet i).phase = .active mode) ∧
      ((sample faulty 11).native.drain.ledger (sample faulty 11).fleet i).process = .running := by
  have free : (sample faulty 11).native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [free]
  cases (NativeDrain.world (sample faulty 11).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩

theorem settledEmpty (faulty : Bool) : (fleet (sample faulty 11)).occupied = [] := by cases faulty <;> rfl

theorem settledAfterBlocker (faulty : Bool) : Settled.CutQuiet (sample faulty 11) (sender faulty 11) := by
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := ?_,
    noCandidate := settledNoCandidate faulty, noAdmitted := Settled.noAdmittedOfEmpty (settledEmpty faulty),
    noAge := ?_, noRetry := ?_,
    noWake := (fun _ _ waiting => by cases faulty <;> cases waiting),
    askCommitted := (fun _ _ intent => by cases faulty <;> cases intent),
    reportClosed := (fun _ _ found => by cases faulty <;> cases found),
    decisionClosed := (fun _ _ found => by cases faulty <;> cases found),
    workAnswered := (fun _ _ found => by cases faulty <;> cases found),
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_,
    noWorkerCancellation := (fun _ => by cases faulty <;> rfl),
    outcomeRecorded := (fun _ _ impossible => by cases faulty <;> cases impossible),
    recordPublished := (fun _ _ impossible => by cases faulty <;> cases impossible),
    ledgerActive := fun i => (settledLedger faulty i).1, ledgerRunning := fun i => (settledLedger faulty i).2,
    grantAnswered := settledGrantAnswered faulty,
    terminalAnswered := ?_, mailReceived := fun req _ => settledMailReceived faulty req, notOffered := ?_, notExpired := ?_ }
  all_goals cases faulty <;> first
    | rfl
    | exact ⟨0, rfl⟩
    | exact (fun _ => rfl)
    | exact (fun _ _ => rfl)
    | exact (fun _ => ⟨_, rfl⟩)
    | (intro _ _ found; cases found)
    | (intro req; by_cases address : req = askGrant <;>
       simp [sender, consumeMail, arriveMail, offerMail, put, address])

def policy (faulty : Bool) : FairContinuation.Policy (rules faulty) Nat Unit := by
  cases faulty
  · exact Settled.policy (settledAfterBlocker false) .original (settledEmpty false) rfl
  · exact Settled.policy (settledAfterBlocker true) .staleBlocker (settledEmpty true) rfl

#print axioms settledAfterBlocker

end BlockerTrace

end Engine.V7.Proofs.R12b
