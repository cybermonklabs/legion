import Engine.Contracts
import Engine.NativeDrainControls
import Engine.Proofs.R12a2.ReleaseSample
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.FairContinuation.Script
import Engine.Proofs.R12a2.StopCleanup
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12a2.SettledTail

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6
open TimedFleet
open RuleRunner

private def Bounded (s : TimedFleet.State) : Prop := s.fleet.occupied.length ≤ s.fleet.engine.capacity

private theorem admissionBounded {s t : Admission.State} {p e} (admission : Admission.Step s p e t)
    (before : s.occupied.length ≤ s.capacity) : t.occupied.length ≤ t.capacity := by
  cases admission <;> first
  | exact before
  | exact Nat.succ_le_of_lt (by assumption)
  | exact Nat.le_trans (List.length_filter_le _ _) before

private theorem timedBounded {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (before : Bounded s) : Bounded t :=
  admissionBounded (Fleet.stepProjectsAdmission (TimedFleet.projectsFleet step)) before

private theorem observedBounded {s t : TimedFleet.State} {e}
    (observation : AdmissionControls.DispatchObservation s e t) (before : Bounded s) : Bounded t := by
  cases observation <;> exact before

private theorem originalCapacityStep {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (before : Bounded s.fleet) : Bounded t.fleet := by
  cases step <;> try exact before
  case fleet => exact timedBounded (Audit.originalStep (by assumption)) before
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedBounded (by assumption) before
    | exact observedBounded (by assumption) before
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact before
    | exact timedBounded (by assumption) before
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedBounded native before
    · exact observedBounded observed before
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact before
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact before
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first | exact before | exact timedBounded (by assumption) before | skip
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact before
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact before
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact before
  case trainInput =>
    have move := ‹NativeFinalization.Intake _ _ _ _ _ _›
    rcases move.effectOrUnchanged with effect | ⟨_, rfl⟩
    · cases effect <;> try exact before
      case observeOpen =>
        unfold NativeFinalization.observeOpenFleet
        split <;> exact before
      case record =>
        unfold NativeFinalization.recordFleet
        split <;> exact before
    · exact before
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact before
    case delivery => cases ‹NativeDuties.Duty› <;> exact before
    case finalized =>
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      unfold NativeFinalization.recordFleet
      split <;> exact before
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact before
    case observeOpen =>
      unfold NativeFinalization.observeOpenFleet
      split <;> exact before
    case record =>
      unfold NativeFinalization.recordFleet
      split <;> exact before
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedBounded (Audit.originalStep (by assumption)) before
    · exact before
  case creditWrongDelivery =>
    have fault := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

theorem originalCapacity (r : Runner Original) (boot : Boots r) :
    ∀ n, (fleet (r.state n)).occupied.length ≤ (fleet (r.state n)).engine.capacity := by
  intro n
  induction n with
  | zero =>
    obtain ⟨capacity, _, _, empty⟩ := boot.1
    change Bounded (r.state 0).fleet
    rw [empty]
    exact Nat.zero_le capacity
  | succ n bounded =>
    have valid := r.valid n
    cases tag : r.senderEvent n with
    | none =>
      rw [tag] at valid
      have original : r.policy n = Original := by simp [Runner.policy]
      have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := valid.1
      rw [original] at move
      exact originalCapacityStep move bounded
    | some action =>
      rw [tag] at valid
      rw [valid.2.1.1]
      exact bounded

/-- An original grant answer checks the exact basis, status, managed label,
and latest published eligibility at the same Dispatch edge. -/
theorem committedGrantChecksCurrentBasis {s : Admission.State} {res : Admission.Reservation} {g : V3.Grant}
    (committed : (s.answer res).1 = .committed g) :
    ∃ x, s.world.dispatch.issues res.key.issue = some x ∧ x.row.basis = res.basis ∧
      x.row.status = .todo ∧ x.row.managed = true ∧ s.eligibility res.key.issue = some ⟨x.row.basis, true⟩ := by
  cases found : s.world.dispatch.issues res.key.issue with
  | none => simp [Admission.State.answer, found] at committed
  | some x =>
    by_cases verdict : s.eligibility res.key.issue = some ⟨x.row.basis, true⟩
    · simp only [Admission.State.answer, found, verdict, ite_true] at committed
      cases grant : V3.grantAdmission x.row res.basis true with
      | none => simp [grant] at committed
      | some val =>
        have guard : x.row.basis = res.basis ∧ x.row.status = .todo ∧ x.row.managed = true ∧ true = true := by
          unfold V3.grantAdmission at grant
          split at grant
          · assumption
          · cases grant
        exact ⟨x, rfl, guard.1, guard.2.1, guard.2.2.1, verdict⟩
    · simp [Admission.State.answer, found, verdict] at committed

#print axioms committedGrantChecksCurrentBasis
#print axioms originalCapacity

private def contender : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def firstHold : Admission.Reservation := ⟨3, ⟨0, 0⟩, contender.row.basis, .needsGrant⟩
private def secondHold : Admission.Reservation := ⟨4, ⟨1, 0⟩, contender.row.basis, .needsGrant⟩
private def twoSlots : Rules := { fleet := .oversubscribes }
private def createSecond : TimedFleet.Event := .base (.engine (.engine (.create 1)))
private def verdictSecond : EligibilityVerdict :=
  { issue := 1, eligibility := ⟨contender.row.basis, true⟩, source := .other, ordinal := 1 }

private def addSecond (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := grantLaunchState merge 2
  let w := world s
  let t := { s.fleet with fleet := { s.fleet.fleet with
    engine := { s.fleet.fleet.engine with world := { w with dispatch := w.dispatch.createIssue 1 (some 0) contender.row } } } }
  { s with fleet := t, native := s.native.captureFleet s.fleet createSecond t }

private def twoEligible (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := addSecond merge
  let t := { s.fleet with fleet := { s.fleet.fleet with
    eligibility := put s.fleet.fleet.eligibility 1 (some verdictSecond.eligibility) } }
  { s with fleet := t, native := { s.native.captureFleet s.fleet verdictSecond.event t with
    blockers := fun i => if i = 1 then verdictSecond.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict 1 (some verdictSecond.ordinal) } }

private theorem createSecondEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantLaunchState merge 2) .dispatch (.fleet createSecond) (addSecond merge) := by
  let s := grantLaunchState merge 2
  let t := (addSecond merge).fleet
  have move : TimedFleet.Step s.fleet .dispatch createSecond t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 1 (some 0) contender.row rfl rfl) rfl)
      trivial trivial) trivial trivial
  refine .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases same : i = 1
    · subst i; cases found
    · refine ⟨x, ?_, rfl, rfl⟩
      change put (world s).dispatch.issues 1 (some contender) i = some x
      rw [put, ite_eq_right same]
      exact found
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private theorem secondVerdictEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (addSecond merge) .dispatch (.eligibility verdictSecond) (twoEligible merge) := by
  let s := addSecond merge
  let t := (twoEligible merge).fleet
  have authorized : verdictSecond.authorized s := by
    refine ⟨rfl, ?_, contender, rfl, rfl, trivial⟩
    change true = true ↔ ∀ b ∈ ([] : List IssueId), _
    simp
  have move : TimedFleet.Step s.fleet .dispatch verdictSecond.event t :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 1 contender true rfl) trivial trivial) trivial trivial
  refine .eligibility _ _ authorized (.native move) rfl (.inl ⟨id, rfl⟩)
    (by intro _ impossible; cases impossible) ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

def reserveComponent (s : TimedFleet.State) (r : Admission.Reservation) : TimedFleet.State :=
  let w := s.fleet.engine.world
  { s with fleet := { s.fleet with
    engine := { s.fleet.engine with world := { w with daemon := {
      w.daemon with slots := r.key.issue :: w.daemon.slots } } }
    occupied := r :: s.fleet.occupied
    grants := put s.fleet.grants r.id (some r) } }

def reserveSample (s : RuleRunner.State) (r : Admission.Reservation) : RuleRunner.State :=
  let t := reserveComponent s.fleet r
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base (.admission (.reserve r.id))) t }

theorem authoredReservation {s : RuleRunner.State} {r : Admission.Reservation} {x : Issue}
    (fresh : s.fleet.fleet.grants r.id = none)
    (row : (world s).dispatch.issues r.key.issue = some x)
    (epoch : x.modeEpoch = 0) (mode : NativeDrain.issueMode x = .a2)
    (blank : (s.native.drain.rows r.key.issue).effects (.admissionGrant 0, r.id) = none)
    (allowed : (s.native.drain.ledger s.fleet r.key.issue).activeAt x ⟨r.id, .admissionGrant 0, .a2, 0⟩) :
    s.native.drain.permitsFleet s.fleet (.base (.admission (.reserve r.id)))
      (reserveComponent s.fleet r) .original := by
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, j⟩ e captured
    cases kind <;> try cases captured
    expose_names
    change (if decide (r.id = j ∧ s.fleet.fleet.grants j = none) &&
        ((reserveComponent s.fleet r).fleet.grants j).any (fun res => decide (res.key.issue = i)) &&
        ((world s).dispatch.issues i).any (fun x => decide (x.modeEpoch = generation)) then
      ((world s).dispatch.issues i).map
        (fun x => ⟨j, .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some e at captured
    by_cases atId : j = r.id
    · subst j
      have request : (reserveComponent s.fleet r).fleet.grants r.id = some r := by simp [reserveComponent, put]
      rw [request] at captured
      by_cases address : i = r.key.issue
      · subst i
        by_cases freshGeneration : generation = 0
        · subst generation
          have same : (⟨r.id, .admissionGrant 0, .a2, 0⟩ : OpaqueModeDrain.Effect) = e := by
            simpa [fresh, row, epoch, mode] using captured
          subst e
          exact ⟨rfl, blank, x, row, allowed⟩
        · simp [fresh, row, epoch, Ne.symm freshGeneration] at captured
      · simp [Ne.symm address] at captured
    · simp [Ne.symm atId] at captured
  · rintro _ ⟨kind, _⟩ captured
    cases kind <;> cases captured

#print axioms reserveComponent
#print axioms reserveSample
#print axioms authoredReservation

private theorem noOtherContender (merge : OpaqueMerge.State) (i : IssueId) (x : Issue)
    (found : (world (twoEligible merge)).dispatch.issues i = some x) :
    (i = 0 ∨ i = 1) ∧ x = contender := by
  by_cases first : i = 0
  · subst i; exact ⟨.inl rfl, (Option.some.inj found).symm⟩
  by_cases second : i = 1
  · subst i; exact ⟨.inr rfl, (Option.some.inj found).symm⟩
  change put (put (fun _ : IssueId => none) 0 (some contender)) 1 (some contender) i = some x at found
  simp [put, first, second] at found

private theorem reserveFirstSlot (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (twoEligible merge) .daemon (.fleet (.base (.admission (.reserve 3))))
      (reserveSample (twoEligible merge) firstHold) := by
  let s := twoEligible merge
  have candidate : (fleet s).admission.candidate 0 contender .needsGrant :=
    ⟨⟨rfl, rfl, rfl⟩, rfl, by intro r absent; cases absent⟩
  have order (j : IssueId) (x : Issue) (route : Admission.Route)
      (other : (fleet s).admission.candidate j x route) :
      (fleet s).admission.precedesOrTies 0 .needsGrant j route := by
    obtain ⟨rfl | rfl, _⟩ := noOtherContender merge j x other.1.1
    · exact Nat.le_refl _
    · exact Nat.zero_le _
  have move : TimedFleet.Step s.fleet .daemon (.base (.admission (.reserve 3))) (reserveComponent s.fleet firstHold) :=
    .base _ _ _ _ (.admission _ _ _ _ (.reserve _ 0 3 contender .needsGrant candidate (Nat.zero_lt_succ 0) rfl order)
      trivial ⟨0, rfl⟩) trivial trivial
  exact .fleet _ (.native move) (by intro _ impossible; cases impossible) rfl trivial (.inl rfl)
    ⟨trivial, trivial⟩ (authoredReservation rfl rfl rfl rfl rfl
      ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩)

private theorem reserveSecondSlot (merge : OpaqueMerge.State) :
    let first := reserveSample (twoEligible merge) firstHold
    RuleRunner.Step twoSlots first .daemon (.fleet (.base (.admission (.reserve 4)))) (reserveSample first secondHold) := by
  let s := reserveSample (twoEligible merge) firstHold
  have candidate : (fleet s).admission.candidate 1 contender .needsGrant := by
    refine ⟨⟨rfl, rfl, rfl⟩, rfl, ?_⟩
    intro r held
    change r ∈ [firstHold] at held
    obtain rfl := List.mem_singleton.mp held
    decide
  have order (j : IssueId) (x : Issue) (route : Admission.Route)
      (other : (fleet s).admission.candidate j x route) :
      (fleet s).admission.precedesOrTies 1 .needsGrant j route := by
    obtain ⟨rfl | rfl, _⟩ := noOtherContender merge j x other.1.1
    · exact (other.2.2 firstHold (List.mem_cons_self ..) rfl).elim
    · exact Nat.le_refl _
  exact .fleet s (.oversubscribes _ 1 4 contender rfl candidate rfl order ⟨0, rfl⟩)
    (by intro _ impossible; cases impossible) rfl trivial (.inl rfl) ⟨trivial, trivial⟩
    (authoredReservation rfl rfl rfl rfl rfl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩)

/-- Both eligible issues come from actual configured boot and Dispatch
observations. It is the second real reservation that exceeds capacity. -/
theorem configuredContendersSpendLastSlotTwice (merge : OpaqueMerge.State) :
    let cut := twoEligible merge
    let good := reserveSample cut firstHold
    let bad := reserveSample good secondHold
    RuleRunner.Path Original (grantLaunchState merge 0) cut ∧
    RuleRunner.Step Original cut .daemon (.fleet (.base (.admission (.reserve 3)))) good ∧
    RuleRunner.Step twoSlots good .daemon (.fleet (.base (.admission (.reserve 4)))) bad ∧
    (fleet cut).occupied = [] ∧ (fleet good).occupied = [firstHold] ∧
    (fleet bad).occupied = [secondHold, firstHold] ∧ (fleet bad).engine.capacity = 1 := by
  exact ⟨.next (.next (.next (.next .initial (grantLaunchStep merge 0 (by decide)))
    (grantLaunchStep merge 1 (by decide))) (createSecondEdge merge)) (secondVerdictEdge merge),
    reserveFirstSlot merge, reserveSecondSlot merge, rfl, rfl, rfl, rfl⟩

#print axioms configuredContendersSpendLastSlotTwice

def grantAnswerEvent (r : Admission.Reservation) : TimedFleet.Event := .base (.admission (.reply r.id))
private def answerComponent (s : TimedFleet.State) (r : Admission.Reservation) : TimedFleet.State :=
  let next := (s.fleet.admission.answer r)
  s.afterBase (.admission (.reply r.id)) (s.fleet.applyAdmission {
    s.fleet.admission with world := next.2, replies := put s.fleet.grantReplies r.id (some next.1) })

def answerSample (s : RuleRunner.State) (r : Admission.Reservation) : RuleRunner.State :=
  let t := answerComponent s.fleet r
  { s with fleet := t, native := s.native.captureFleet s.fleet (grantAnswerEvent r) t }

structure ToldGrant (s : RuleRunner.State) (r : Admission.Reservation) (x : Issue) : Prop where
  configured : s.native.limits = some {}
  attached : s.modeIssue = none
  gap : s.gap = none
  quiet : s.native.pendingInput = none
  request : (fleet s).grants r.id = some r
  pending : (fleet s).grantReplies r.id = none
  route : r.route = .needsGrant
  epoch : x.modeEpoch = 0
  issue : (world s).dispatch.issues r.key.issue = some x
  eligible : (fleet s).eligibility r.key.issue = some ⟨x.row.basis, true⟩
  authored : (s.native.drain.rows r.key.issue).effects (.admissionGrant 0, r.id) = some ⟨r.id, .admissionGrant 0, .a2, 0⟩
  live : (s.native.drain.ledger s.fleet r.key.issue).activeAt x ⟨r.id, .admissionGrant 0, .a2, 0⟩
  unreceived : (s.native.drain.rows r.key.issue).receipts (.admissionGrant 0, r.id) = none
  undisposed : (s.native.drain.rows r.key.issue).dispositions (.admissionGrant 0, r.id) = none

private theorem grantRecorded {s : RuleRunner.State} {r : Admission.Reservation} {x : Issue}
    {nextRow : V3.IssueRow} {grant : V3.Grant} (h : ToldGrant s r x)
    (commit : V3.grantAdmission x.row r.basis true = some (nextRow, grant)) :
    ((fleet s).admission.answer r).1 = .committed grant ∧
    ((fleet s).admission.answer r).2.dispatch.issues =
      put (world s).dispatch.issues r.key.issue (some { x with row := nextRow }) := by
  have current : (fleet s).admission.world.dispatch.issues r.key.issue = some x := h.issue
  have basis : (fleet s).admission.eligibility r.key.issue = some ⟨x.row.basis, true⟩ := h.eligible
  simp [Admission.State.answer, current, basis, commit]
  rfl

theorem configuredGrantAnswer {rules : Rules} {s : RuleRunner.State} {r : Admission.Reservation} {x : Issue}
    {nextRow : V3.IssueRow} {grant : V3.Grant}
    (h : ToldGrant s r x) (commit : V3.grantAdmission x.row r.basis true = some (nextRow, grant))
    (mode : rules.mode = .original) (parent : rules.parent = .original) :
    RuleRunner.Step rules s .dispatch (.fleet (grantAnswerEvent r)) (answerSample s r) ∧
    (fleet (answerSample s r)).grantReplies r.id = some (.committed grant) ∧
    (fleet (answerSample s r)).occupied = (fleet s).occupied := by
  let t := answerComponent s.fleet r
  have replies : t.fleet.grantReplies r.id = some (.committed grant) := by
    have stored := (grantRecorded h commit).1
    change put s.fleet.fleet.grantReplies r.id (some ((fleet s).admission.answer r).1) r.id = _
    rw [stored]
    simp [put]
  have move : TimedFleet.Step s.fleet .dispatch (grantAnswerEvent r) t :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ r.id r h.request h.route h.pending) trivial trivial) trivial trivial
  refine ⟨.fleet _ (.native move) (by intro i missing; rw [h.attached] at missing; cases missing)
    h.gap trivial (.inl parent) ?_ ?_, replies, rfl⟩
  · simp only [Rules.permitsNativeFleet, h.configured, grantAnswerEvent]
    exact ⟨by simp [Rules.allowsNormal, h.quiet], trivial⟩
  · rw [Rules.permitsDrainFleet, h.configured, mode]
    refine ⟨?_, ?_, ?_⟩
    · intro i prior seen
      have frame : (NativeDrain.world t).dispatch.issues =
          put (world s).dispatch.issues r.key.issue (some { x with row := nextRow }) :=
        (grantRecorded h commit).2
      by_cases same : i = r.key.issue
      · subst i
        have known := Option.some.inj (h.issue.symm.trans seen)
        subst prior
        let activated : Issue := { x with row := nextRow }
        refine ⟨activated, ?_, rfl, rfl⟩
        rw [frame]
        simp [put, activated]
      · exact ⟨prior, (by rw [frame, put, ite_eq_right same]; exact seen), rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ captured
      cases kind <;> cases captured
    · rintro i ⟨kind, j⟩ recorded
      cases kind <;> try cases recorded
      expose_names
      change (decide (r.id = j ∧ s.fleet.fleet.grantReplies j = none) &&
        (match t.fleet.grantReplies j with | some (.committed _) => true | _ => false) &&
        (s.fleet.fleet.grants j).any (fun row => decide (row.key.issue = i)) &&
        ((world s).dispatch.issues i).any (fun x => decide (x.modeEpoch = generation))) = true at recorded
      have same : j = r.id := by
        by_cases exactId : j = r.id
        · exact exactId
        · simp [Ne.symm exactId] at recorded
      subst j
      have rootKey : r.key.issue = i := by
        have old : s.fleet.fleet.grants r.id = some r := h.request
        simp only [Bool.and_eq_true] at recorded
        have address := recorded.1.2
        rw [old] at address
        exact of_decide_eq_true address
      have root : i = r.key.issue := rootKey.symm
      subst i
      have current : (world s).dispatch.issues r.key.issue = some x := h.issue
      have generationMatches : generation = 0 := by
        simp only [Bool.and_eq_true] at recorded
        have stamp := recorded.2
        rw [current] at stamp
        have stampMatches : x.modeEpoch = generation := of_decide_eq_true stamp
        exact stampMatches.symm.trans h.epoch
      subst generation
      refine ⟨?_, ?_⟩
      · intro e found
        have same := Option.some.inj (h.authored.symm.trans found)
        subst e
        exact ⟨x, h.issue, .inl h.live, h.unreceived, h.undisposed, trivial⟩
      · intro absent
        rw [h.authored] at absent
        cases absent

#print axioms grantAnswerEvent
#print axioms answerSample
#print axioms ToldGrant
#print axioms configuredGrantAnswer

private def firstOnly (merge : OpaqueMerge.State) : RuleRunner.State := reserveSample (twoEligible merge) firstHold
private def bothHeld (merge : OpaqueMerge.State) : RuleRunner.State := reserveSample (firstOnly merge) secondHold
private def goodGrant (merge : OpaqueMerge.State) : RuleRunner.State := answerSample (firstOnly merge) firstHold
private def badGrantOne (merge : OpaqueMerge.State) : RuleRunner.State := answerSample (bothHeld merge) firstHold
private def badGrantBoth (merge : OpaqueMerge.State) : RuleRunner.State := answerSample (badGrantOne merge) secondHold

private theorem firstGrantContext (merge : OpaqueMerge.State) (bad : Bool) :
    ToldGrant (if bad then bothHeld merge else firstOnly merge) firstHold contender := by
  cases bad <;>
    exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
      ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl⟩

private theorem secondGrantContext (merge : OpaqueMerge.State) :
    ToldGrant (badGrantOne merge) secondHold contender :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl⟩

theorem configuredLastSlotGrantFork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (firstOnly merge) .dispatch (.fleet (grantAnswerEvent firstHold)) (goodGrant merge) ∧
    RuleRunner.Step twoSlots (bothHeld merge) .dispatch (.fleet (grantAnswerEvent firstHold)) (badGrantOne merge) ∧
    RuleRunner.Step twoSlots (badGrantOne merge) .dispatch (.fleet (grantAnswerEvent secondHold)) (badGrantBoth merge) ∧
    (fleet (goodGrant merge)).occupied = [firstHold] ∧
    (fleet (goodGrant merge)).grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
    (fleet (badGrantBoth merge)).occupied = [secondHold, firstHold] ∧
    (fleet (badGrantBoth merge)).grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
    (fleet (badGrantBoth merge)).grantReplies 4 = some (.committed ⟨0, 2⟩) := by
  have good := configuredGrantAnswer (rules := Original) (firstGrantContext merge false) rfl rfl rfl
  have first := configuredGrantAnswer (rules := twoSlots) (firstGrantContext merge true) rfl rfl rfl
  have second := configuredGrantAnswer (rules := twoSlots) (secondGrantContext merge) rfl rfl rfl
  exact ⟨good.1, first.1, second.1, good.2.2, good.2.1, second.2.2, rfl, second.2.1⟩

#print axioms configuredLastSlotGrantFork

/-- The actual second reservation already refutes the capacity conjunct.
The subsequent grant answers establish the separate exact outcome of the control. -/
theorem lastSlotSampleRefutesGrantProgress (merge : OpaqueMerge.State)
    (r : Runner twoSlots) (b : Boundary) (n : Nat) (atBoth : r.state n = bothHeld merge) :
    ¬ GrantProgress r b := by
  intro holds
  have bounded := holds.2.2.1 n
  rw [atBoth] at bounded
  exact (Nat.not_succ_le_self 1) bounded

#print axioms lastSlotSampleRefutesGrantProgress

private def lastSlotPolicy (bad : Bool) : Rules := if bad then twoSlots else Original

private theorem sameContentionFleet {s t : RuleRunner.State} {p} {e : Fleet.Action}
    (step : RuleRunner.Step Original s p (.fleet (.base e)) t) :
    RuleRunner.Step twoSlots s p (.fleet (.base e)) t := by
  have enabled (next : TimedFleet.State) :
      Original.permitsNativeFleet s (.base e) next → twoSlots.permitsNativeFleet s (.base e) next := by
    intro allowed
    cases config : s.native.limits with
    | none => simp [Rules.permitsNativeFleet, config, twoSlots]
    | some limits =>
      simp only [Rules.permitsNativeFleet, config] at allowed ⊢
      refine ⟨?_, ?_⟩
      · have normal := allowed.1
        cases pending : s.native.pendingInput with
        | none => simp [Rules.allowsNormal, pending]
        | some input => cases input <;> simp [Rules.allowsNormal, pending] at normal
      · cases e <;> try exact allowed.2
        case engine act =>
          cases act <;> try exact allowed.2
          case engine event => cases event <;> exact allowed.2
        case admission act => cases act <;> exact allowed.2
        case work act => cases act <;> exact allowed.2
  cases step with
  | fleet move mode gap permit parent native drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap permit parent (enabled _ native) drain
  | admission move mode gap permit parent native drain =>
    exact .admission _ move mode gap permit parent (enabled _ native) drain
  | parent move mode gap permit native drain =>
    exact .parent _ move mode gap permit (enabled _ native) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem sameContentionVerdict {s t : RuleRunner.State} {v : EligibilityVerdict}
    (step : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step twoSlots s .dispatch (.eligibility v) t := by
  cases step
  exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private def lastSlotState (merge : OpaqueMerge.State) (bad : Bool) : Nat → RuleRunner.State
  | 0 => grantLaunchState merge 0
  | 1 => grantLaunchState merge 1
  | 2 => grantLaunchState merge 2
  | 3 => addSecond merge
  | 4 => twoEligible merge
  | 5 => firstOnly merge
  | 6 => if bad then bothHeld merge else firstOnly merge
  | 7 => if bad then badGrantOne merge else goodGrant merge
  | _ => if bad then badGrantBoth merge else goodGrant merge

private def lastSlotEvent (bad : Bool) : Nat → RuleRunner.Event
  | 0 => grantLaunchEvent 0
  | 1 => grantLaunchEvent 1
  | 2 => .fleet createSecond
  | 3 => .eligibility verdictSecond
  | 4 => .fleet (.base (.admission (.reserve 3)))
  | 5 => if bad then .fleet (.base (.admission (.reserve 4))) else .fleet releaseSample
  | 6 => .fleet (grantAnswerEvent firstHold)
  | _ => if bad then .fleet (grantAnswerEvent secondHold) else .fleet releaseSample

private def lastSlotOwner (bad : Bool) : Nat → Part
  | 4 | 5 => .daemon
  | 7 => if bad then .dispatch else .daemon
  | _ => .dispatch

private theorem lastSlotStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 8) :
    RuleRunner.Step (lastSlotPolicy bad) (lastSlotState merge bad n) (lastSlotOwner bad n)
      (lastSlotEvent bad n) (lastSlotState merge bad (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  · cases bad
    · exact grantLaunchStep merge 0 (by decide)
    · exact sameContentionFleet (grantLaunchStep merge 0 (by decide))
  · cases bad
    · exact grantLaunchStep merge 1 (by decide)
    · exact sameContentionVerdict (grantLaunchStep merge 1 (by decide))
  · cases bad
    · exact createSecondEdge merge
    · exact sameContentionFleet (createSecondEdge merge)
  · cases bad
    · exact secondVerdictEdge merge
    · exact sameContentionVerdict (secondVerdictEdge merge)
  · cases bad
    · exact reserveFirstSlot merge
    · exact sameContentionFleet (reserveFirstSlot merge)
  · cases bad
    · exact releaseSampleStep rfl rfl rfl rfl
    · exact reserveSecondSlot merge
  · cases bad
    · exact (configuredLastSlotGrantFork merge).1
    · exact (configuredLastSlotGrantFork merge).2.1
  · cases bad
    · exact releaseSampleStep rfl rfl rfl rfl
    · exact (configuredLastSlotGrantFork merge).2.2.1
  · omega

private def lastSlotPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (lastSlotPolicy bad) 8 where
  state := lastSlotState merge bad
  sender _ := {}
  owner := lastSlotOwner bad
  event := lastSlotEvent bad
  senderEvent _ := none
  valid n before := by
    refine CloseMail.normalLocalStep (lastSlotStep merge bad n before) ?_
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | omega | (cases bad <;> trivial)

#print axioms lastSlotPrefix

private theorem lastSlotProbeFacts (merge : OpaqueMerge.State) (bad : Bool) :
    let p := lastSlotPrefix merge bad
    (fleet (p.state 4)).engine.capacity = 1 ∧ firstHold.id ≠ secondHold.id ∧
      firstHold.key.issue ≠ secondHold.key.issue ∧ (fleet (p.state 4)).occupied = [] ∧
      firstHold.route = .needsGrant ∧ secondHold.route = .needsGrant := by
  exact ⟨rfl, by decide, by decide, rfl, rfl, rfl⟩

private theorem lastSlotReservedGood (merge : OpaqueMerge.State) :
    let s := (lastSlotPrefix merge false).state 8
    firstHold ∈ (fleet s).occupied ∧
      (∃ g, (fleet s).grantReplies firstHold.id = some (.committed g)) ∧
      secondHold ∉ (fleet s).occupied := by
  have fork := (configuredLastSlotGrantFork merge).2.2.2
  refine ⟨List.mem_cons_self .., ⟨_, fork.2.1⟩, ?_⟩
  intro present
  have same : secondHold = firstHold := List.mem_singleton.mp present
  have impossible : (4 : Nat) = 3 := congrArg Admission.Reservation.id same
  cases impossible

private theorem lastSlotReservedBad (merge : OpaqueMerge.State) :
    let s := (lastSlotPrefix merge true).state 8
    firstHold ∈ (fleet s).occupied ∧ secondHold ∈ (fleet s).occupied ∧
      ∀ res ∈ [firstHold, secondHold], ∃ g, (fleet s).grantReplies res.id = some (.committed g) := by
  refine ⟨List.mem_cons_of_mem _ (List.mem_cons_self ..), List.mem_cons_self .., ?_⟩
  intro r member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl <;> exact ⟨⟨0, 2⟩, rfl⟩

#print axioms lastSlotProbeFacts
#print axioms lastSlotReservedGood
#print axioms lastSlotReservedBad

private def grantedContender : Issue := { contender with row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def bothAnswers (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then badGrantBoth merge else goodGrant merge

private def contentionStopRequested (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.submitted (bothAnswers merge bad)

private noncomputable def contentionStopped (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopCleanup.stopped (contentionStopRequested merge bad) grantedContender

private theorem contentionStopRequest (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (lastSlotPolicy bad) (bothAnswers merge bad) .agent (.fleet StopCleanup.submit)
      (contentionStopRequested merge bad) := by
  apply StopCleanup.submitStop (x := grantedContender)
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;>
      exact ⟨grantedContender, rfl, rfl, rfl, rfl, by intro _ impossible; cases impossible⟩
  · cases bad <;> rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl

private theorem contentionStopAnswer (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (lastSlotPolicy bad) (contentionStopRequested merge bad) .dispatch (.fleet StopCleanup.answer)
      (contentionStopped merge bad) := by
  apply StopCleanup.commitStop
  · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · rfl
  · exact .inl rfl
  · rfl
  · rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> rfl
  · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
  · cases bad <;> rfl
  · cases bad <;> rfl

theorem contentionStopBoth (merge : OpaqueMerge.State) (bad : Bool) :
    let s := contentionStopped merge bad
    RuleRunner.Step (lastSlotPolicy bad) (bothAnswers merge bad) .agent (.fleet StopCleanup.submit)
      (contentionStopRequested merge bad) ∧
    RuleRunner.Step (lastSlotPolicy bad) (contentionStopRequested merge bad) .dispatch (.fleet StopCleanup.answer) s ∧
    (world s).dispatch.issues 0 = some (grantedContender.withStop firstHold.key (.person 0)) ∧
    (world s).dispatch.issues 1 = some ((if bad then grantedContender else contender).withStop secondHold.key (.person 0)) := by
  let prior := world (contentionStopRequested merge bad)
  have child : prior.dispatch.parents 1 = some 0 := by cases bad <;> rfl
  have present : prior.dispatch.issues 1 = some (if bad then grantedContender else contender) := by cases bad <;> rfl
  have openChild : (if bad then grantedContender else contender).row.status ≠ .done := by cases bad <;> decide
  have stoppedChild := prior.stopFamilyCommitsDescendant firstHold.key grantedContender
    (if bad then grantedContender else contender) (.person 0) 1 (by decide) (.child child) present openChild
  have stoppedRoot : (world (contentionStopped merge bad)).dispatch.issues 0 =
      some (grantedContender.withStop firstHold.key (.person 0)) := by
    change (prior.stopFamily firstHold.key grantedContender (.person 0)).dispatch.issues 0 = _
    simp [World.stopFamily, firstHold, put]
  refine ⟨contentionStopRequest merge bad, contentionStopAnswer merge bad, stoppedRoot, ?_⟩
  cases bad <;> exact stoppedChild

#print axioms contentionStopBoth

private def freeContentionFleet (s : RuleRunner.State) (r : Admission.Reservation) : TimedFleet.State :=
  let w := world s
  let f := fleet s
  let i := r.key.issue
  { s.fleet with fleet := { f with
    engine := { f.engine with world := { w with daemon := { w.daemon with slots := w.daemon.slots.filter (· != i) } } }
    occupied := f.occupied.filter (fun res => res.key.issue != i) } }

def freeContention (s : RuleRunner.State) (r : Admission.Reservation) : RuleRunner.State :=
  let t := freeContentionFleet s r
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base (.admission (.release r.id))) t }

theorem releaseContentionEdge {rules : Rules} {s : RuleRunner.State} {r : Admission.Reservation} {x : Issue}
    (ctx : StopCleanup.Context rules s) (held : r ∈ (fleet s).occupied)
    (found : (world s).dispatch.issues r.key.issue = some x) (stale : x.key r.key.issue ≠ r.key)
    (keepsRelease : rules.admission ≠ .dropsStoppedSlotRelease := by decide) :
    RuleRunner.Step rules s .daemon (.fleet (.base (.admission (.release r.id)))) (freeContention s r) := by
  have raw : TimedFleet.Step s.fleet .daemon (.base (.admission (.release r.id))) (freeContentionFleet s r) :=
    .base _ _ _ _ (.admission _ _ _ _ (.release _ r held (.inr ⟨x, found, .inl stale⟩)) trivial trivial) trivial trivial
  refine .fleet _ (.native raw) (by intro i attached; rw [ctx.unattached] at attached; cases attached)
    ctx.ungapped trivial (.inl ctx.parent) ?_ ?_
  · simp only [Rules.permitsNativeFleet, ctx.cfg, ite_eq_right keepsRelease]
    exact ⟨by simp [Rules.allowsNormal, ctx.quiet], trivial⟩
  · rw [Rules.permitsDrainFleet, ctx.cfg]
    refine ⟨fun _ row present => ⟨row, present, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible

#print axioms freeContention
#print axioms releaseContentionEdge

private noncomputable def contentionChildReleased (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := contentionStopped merge bad
  if bad then freeContention s secondHold else s

private noncomputable def contentionReleased (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  freeContention (contentionChildReleased merge bad) firstHold

theorem configuredContentionReleasesBothSlots (merge : OpaqueMerge.State) (bad : Bool) :
    let rules := lastSlotPolicy bad
    RuleRunner.Step rules (contentionStopped merge bad) .daemon
      (if bad then .fleet (.base (.admission (.release 4))) else .fleet releaseSample) (contentionChildReleased merge bad) ∧
    RuleRunner.Step rules (contentionChildReleased merge bad) .daemon (.fleet (.base (.admission (.release 3))))
      (contentionReleased merge bad) ∧
    (fleet (contentionReleased merge bad)).occupied = [] := by
  refine ⟨?_, ?_, ?_⟩
  · cases bad
    · exact releaseSampleStep rfl rfl rfl rfl
    · exact releaseContentionEdge (r := secondHold) ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
        (List.mem_cons_self ..) (contentionStopBoth merge true).2.2.2 (by decide)
  · have found : (world (contentionChildReleased merge bad)).dispatch.issues 0 =
        some (grantedContender.withStop firstHold.key (.person 0)) := by
      cases bad
      · exact (contentionStopBoth merge false).2.2.1
      · exact (contentionStopBoth merge true).2.2.1
    refine releaseContentionEdge (r := firstHold) ?_ ?_ found ?_ (by cases bad <;> decide)
    · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
    · cases bad <;> exact List.mem_cons_self ..
    · decide
  · cases bad <;> rfl

#print axioms configuredContentionReleasesBothSlots

private def grantPayload : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def contentionFirstMail : SenderState := CloseMail.received {} (.grant 3) grantPayload
private def contentionBothMail (bad : Bool) : SenderState :=
  if bad then CloseMail.received contentionFirstMail (.grant 4) grantPayload else contentionFirstMail
private def contentionFinalMail (bad : Bool) : SenderState :=
  CloseMail.received (contentionBothMail bad) (.terminal 8) (.terminal .committed)

private abbrev MailExchange (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (req : RequestRef) (reply : ReplyPayload) : Prop :=
  ComposedStep rules s before .dispatch (.sender (.offer req)) (some (.offer req)) s
    (CloseMail.offered before req) ∧
  ComposedStep rules s (CloseMail.offered before req) (SenderOwner req) (.sender (.arrive req))
    (some (.arrive req)) s (CloseMail.arrived before req) ∧
  ComposedStep rules s (CloseMail.arrived before req) (SenderOwner req) (.sender (.receive req))
    (some (.receive req)) s (CloseMail.received before req reply)

theorem contentionGrantMail (merge : OpaqueMerge.State) (bad : Bool) :
    MailExchange (lastSlotPolicy bad) (contentionReleased merge bad) {} (.grant 3) grantPayload := by
  apply CloseMail.exchange (by intro _ impossible; cases impossible)
  · cases bad <;> intro impossible <;> cases impossible
  · cases bad <;> rfl
  · exact ⟨rfl, rfl, rfl⟩
  · cases bad <;> rfl

theorem contentionExtraGrantMail (merge : OpaqueMerge.State) :
    MailExchange twoSlots (contentionReleased merge true) contentionFirstMail (.grant 4) grantPayload ∧
    ¬ RequestRecorded (contentionReleased merge false) (.grant 4) := by
  refine ⟨CloseMail.exchange (by intro _ impossible; cases impossible) ?_ rfl ⟨rfl, rfl, rfl⟩ rfl, ?_⟩
  · intro impossible
    cases impossible
  · exact fun h => h rfl

theorem contentionStopMail (merge : OpaqueMerge.State) (bad : Bool) :
    MailExchange (lastSlotPolicy bad) (contentionReleased merge bad) (contentionBothMail bad)
      (.terminal 8) (.terminal .committed) := by
  apply CloseMail.exchange (by intro _ impossible; cases impossible)
  · cases bad <;> intro impossible <;> cases impossible
  · cases bad <;> rfl
  · cases bad <;> exact ⟨rfl, rfl, rfl⟩
  · cases bad <;> rfl

#print axioms contentionGrantMail
#print axioms contentionExtraGrantMail
#print axioms contentionStopMail

private noncomputable def contentionTape (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 8 then lastSlotState merge bad n else
    match n with
    | 9 => contentionStopRequested merge bad
    | 10 => contentionStopped merge bad
    | 11 => contentionChildReleased merge bad
    | _ => contentionReleased merge bad

private def contentionWire (bad : Bool) : Nat → Option SenderAction
  | 12 => some (.offer (.grant 3))
  | 13 => some (.arrive (.grant 3))
  | 14 => some (.receive (.grant 3))
  | 15 => if bad then some (.offer (.grant 4)) else none
  | 16 => if bad then some (.arrive (.grant 4)) else none
  | 17 => if bad then some (.receive (.grant 4)) else none
  | 18 => some (.offer (.terminal 8))
  | 19 => some (.arrive (.terminal 8))
  | 20 => some (.receive (.terminal 8))
  | _ => none

private def contentionSender (bad : Bool) (n : Nat) : SenderState :=
  if n ≤ 12 then {} else
    match n with
    | 13 => CloseMail.offered {} (.grant 3)
    | 14 => CloseMail.arrived {} (.grant 3)
    | 15 => contentionFirstMail
    | 16 => if bad then CloseMail.offered contentionFirstMail (.grant 4) else contentionFirstMail
    | 17 => if bad then CloseMail.arrived contentionFirstMail (.grant 4) else contentionFirstMail
    | 18 => contentionBothMail bad
    | 19 => CloseMail.offered (contentionBothMail bad) (.terminal 8)
    | 20 => CloseMail.arrived (contentionBothMail bad) (.terminal 8)
    | _ => contentionFinalMail bad

private def contentionOwner (bad : Bool) (n : Nat) : Part :=
  if n < 8 then lastSlotOwner bad n else
    match n with
    | 8 | 19 | 20 => .agent
    | 9 | 12 | 18 => .dispatch
    | 15 => if bad then .dispatch else .daemon
    | _ => .daemon

private def contentionEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 8 then lastSlotEvent bad n else
    match n with
    | 8 => .fleet StopCleanup.submit
    | 9 => .fleet StopCleanup.answer
    | 10 => if bad then .fleet (.base (.admission (.release 4))) else .fleet releaseSample
    | 11 => .fleet (.base (.admission (.release 3)))
    | _ => ((contentionWire bad n).map RuleRunner.Event.sender).getD (.fleet releaseSample)

private theorem contentionFollows (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 21) :
    ComposedStep (lastSlotPolicy bad) (contentionTape merge bad n) (contentionSender bad n)
      (contentionOwner bad n) (contentionEvent bad n) (contentionWire bad n)
      (contentionTape merge bad (n + 1)) (contentionSender bad (n + 1)) := by
  have physical {s t : RuleRunner.State} {p e mail} (step : RuleRunner.Step (lastSlotPolicy bad) s p e t)
      (quiet : s.native.pendingInput = none) : ComposedStep (lastSlotPolicy bad) s mail p e none t mail :=
    CloseMail.normalLocalStep step (by simp [Rules.allowsNormal, quiet])
  by_cases early : n < 8
  · have next : n + 1 ≤ 8 := by omega
    have here : n ≤ 8 := by omega
    have beforeMail : n ≤ 12 := by omega
    have afterMail : n + 1 ≤ 12 := by omega
    have wire : contentionWire bad n = none := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
    simp only [contentionTape, contentionSender, contentionOwner, contentionEvent, here, next, beforeMail,
      afterMail, wire, early, ite_true]
    exact (lastSlotPrefix merge bad).valid n early
  have rest : n = 8 ∨ n = 9 ∨ n = 10 ∨ n = 11 ∨ n = 12 ∨ n = 13 ∨ n = 14 ∨ n = 15 ∨
      n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 ∨ n = 20 := by omega
  rcases rest with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact physical (contentionStopRequest merge bad) (by cases bad <;> rfl)
  · exact physical (contentionStopAnswer merge bad) (by cases bad <;> rfl)
  · exact physical (configuredContentionReleasesBothSlots merge bad).1 (by cases bad <;> rfl)
  · exact physical (configuredContentionReleasesBothSlots merge bad).2.1 (by cases bad <;> rfl)
  · exact (contentionGrantMail merge bad).1
  · exact (contentionGrantMail merge bad).2.1
  · exact (contentionGrantMail merge bad).2.2
  · cases bad
    · exact physical (releaseSampleStep rfl rfl rfl rfl) rfl
    · exact (contentionExtraGrantMail merge).1.1
  · cases bad
    · exact physical (releaseSampleStep rfl rfl rfl rfl) rfl
    · exact (contentionExtraGrantMail merge).1.2.1
  · cases bad
    · exact physical (releaseSampleStep rfl rfl rfl rfl) rfl
    · exact (contentionExtraGrantMail merge).1.2.2
  · exact (contentionStopMail merge bad).1
  · exact (contentionStopMail merge bad).2.1
  · exact (contentionStopMail merge bad).2.2

private noncomputable def contentionPrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (lastSlotPolicy bad) 21 where
  state := contentionTape merge bad
  sender := contentionSender bad
  owner := contentionOwner bad
  event := contentionEvent bad
  senderEvent := contentionWire bad
  valid := contentionFollows merge bad

#print axioms contentionPrefix

private theorem contentionNoOtherIssue (merge : OpaqueMerge.State) (bad : Bool) {i : IssueId}
    (notRoot : i ≠ 0) (notChild : i ≠ 1) :
    (world (contentionReleased merge bad)).dispatch.issues i = none := by
  let prior := world (contentionStopRequested merge bad)
  have noIssue : prior.dispatch.issues i = none := by
    cases bad
    · change put (put (put (fun _ : IssueId => none) 0 (some contender)) 1 (some contender))
        0 (some grantedContender) i = none
      simp [put, notRoot, notChild]
    · change put (put (put (put (fun _ : IssueId => none) 0 (some contender)) 1 (some contender))
        0 (some grantedContender)) 1 (some grantedContender) i = none
      simp [put, notRoot, notChild]
  have stopped : ((prior.stopFamily firstHold.key grantedContender (.person 0)).dispatch.issues i) = none := by
    unfold World.stopFamily
    simp [firstHold, put, notRoot, noIssue]
  cases bad <;> exact stopped

private theorem contentionNoCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId)
    (row : Issue) (route : Admission.Route) :
    ¬ (fleet (contentionReleased merge bad)).admission.candidate i row route := by
  rintro ⟨⟨known, _, _⟩, launch, _⟩
  change (world (contentionReleased merge bad)).dispatch.issues i = some row at known
  have stoppedFields := (contentionStopBoth merge bad).2.2
  by_cases root : i = 0
  · subst i
    have found : (world (contentionReleased merge bad)).dispatch.issues 0 =
        some (grantedContender.withStop firstHold.key (.person 0)) := by cases bad <;> exact stoppedFields.1
    have same := Option.some.inj (known.symm.trans found)
    subst row
    cases route with
    | needsGrant => cases launch
    | alreadyWorking => rcases launch with h | h | h | h <;> cases h
  · by_cases child : i = 1
    · subst i
      have found : (world (contentionReleased merge bad)).dispatch.issues 1 =
          some ((if bad then grantedContender else contender).withStop secondHold.key (.person 0)) := by
        cases bad <;> exact stoppedFields.2
      have same := Option.some.inj (known.symm.trans found)
      subst row
      cases route with
      | needsGrant => cases bad <;> cases launch
      | alreadyWorking => cases bad <;> rcases launch with h | h | h | h <;> cases h
    · rw [contentionNoOtherIssue merge bad root child] at known
      cases known

private theorem contentionSettled (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.Settled (contentionReleased merge bad) (contentionFinalMail bad) := by
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_
    noReleaseActor := ?_, ready := ⟨0, ?_⟩, attemptsEnded := ?_
    noCandidates := contentionNoCandidate merge bad
    noSlots := ?_, noEligibleAge := ?_, noRetry := (by intro; cases bad <;> exact .inl rfl), noPersonWait := ?_
    noAskIntent := ?_, noReport := ?_, noWorkChoice := ?_, noWorkRequests := ?_
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_
    noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_
    noSavedReady := (by intro; cases bad <;> rfl)
    drainControlEmpty := (by intro; cases bad <;> rfl)
    noWorkerCancellation := (by intro; cases bad <;> rfl)
    grantAnswered := ?_, terminalAnswered := ?_
    mailReceived := ?_, mailNotOffered := ?_, mailNotExpired := ?_ }
  all_goals try (cases bad <;> rfl)
  all_goals try (intro k; cases bad <;> rfl)
  all_goals try (intro k since; cases bad <;> rfl)
  · intro _ _ found; cases bad <;> cases found
  · intro _ _ found; cases bad <;> cases found
  · intro _ _ found; cases bad <;> cases found
  · intro id res asked _ unanswered
    by_cases first : id = 3
    · subst id; cases bad <;> cases unanswered
    by_cases second : id = 4
    · subst id
      cases bad
      · cases asked
      · cases unanswered
    · cases bad
      · change put (fun _ : Nat => none) 3 (some firstHold) id = some res at asked
        simp [put, first] at asked
      · change put (put (fun _ : Nat => none) 3 (some firstHold)) 4 (some secondHold) id = some res at asked
        simp [put, first, second] at asked
  · intro id req asked unanswered
    by_cases stop : id = 8
    · subst id; cases bad <;> cases unanswered
    · cases bad <;>
        change put (fun _ : Nat => none) 8 (some StopCleanup.request) id = some req at asked <;>
        simp [put, stop] at asked
  · intro req durable
    cases req with
    | work id => cases bad <;> exact (durable rfl).elim
    | parent key => cases bad <;> exact (durable rfl).elim
    | grant id =>
      by_cases first : id = 3
      · subst id; cases bad <;> intro impossible <;> cases impossible
      by_cases second : id = 4
      · subst id
        cases bad
        · exact (durable rfl).elim
        · intro impossible; cases impossible
      · cases bad
        · change (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩ : Admission.Reply)) id).map _ ≠ none at durable
          exact (durable (by simp [put, first])).elim
        · change (put (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩ : Admission.Reply))) 4
            (some (.committed ⟨0, 2⟩)) id).map _ ≠ none at durable
          exact (durable (by simp [put, first, second])).elim
    | terminal id =>
      by_cases stop : id = 8
      · subst id; cases bad <;> intro impossible <;> cases impossible
      · cases bad <;>
          change (put (fun _ : Nat => none) 8 (some (.committed : TerminalReply)) id).map _ ≠ none at durable <;>
          exact (durable (by simp [put, stop])).elim
  · cases bad
    · exact CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl))
    · exact CloseMail.receivedClearsOffers
        (CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)))
  · cases bad
    · exact CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl))
    · exact CloseMail.receivedClearsExpirations
        (CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)))

private noncomputable def contentionTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (lastSlotPolicy bad) := by
  cases bad
  · exact SettledTail.quietRun (contentionSettled merge false) .original
  · exact SettledTail.quietRun (contentionSettled merge true) .oversubscribed

private theorem contentionJoinInitial (merge : OpaqueMerge.State) (bad : Bool) :
    (contentionTail merge bad).originalUntil = 0 ∧
    (contentionTail merge bad).state 0 = (contentionPrefix merge bad).state 21 ∧
    (contentionTail merge bad).sender 0 = (contentionPrefix merge bad).sender 21 := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

private noncomputable def contentionRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (lastSlotPolicy bad) :=
  let init := contentionJoinInitial merge bad
  (contentionPrefix merge bad).join (contentionTail merge bad) init.1 init.2.1 init.2.2

private theorem contentionCarry (merge : OpaqueMerge.State) (bad : Bool) :
    (contentionPrefix merge bad).ReleaseCarry := by
  intro n before ep active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | omega | (cases bad <;> cases active)

theorem contentionArmsTemporal (merge : OpaqueMerge.State) (bad : Bool) :
    Temporal (contentionRun merge bad) := by
  let init := contentionJoinInitial merge bad
  have fair : Temporal (contentionTail merge bad) := by
    cases bad
    · exact SettledTail.quietRunTemporal (contentionSettled merge false) .original
    · exact SettledTail.quietRunTemporal (contentionSettled merge true) .oversubscribed
  exact (contentionPrefix merge bad).temporalJoin (contentionTail merge bad) init.1 init.2.1 init.2.2
    (contentionCarry merge bad) fair

#print axioms contentionArmsTemporal

private theorem contentionBefore (merge : OpaqueMerge.State) (bad : Bool) :
    (∀ n ≤ 21, (contentionRun merge bad).state n = contentionTape merge bad n ∧
      (contentionRun merge bad).sender n = contentionSender bad n) ∧
    (∀ n < 21, (contentionRun merge bad).owner n = contentionOwner bad n ∧
      (contentionRun merge bad).event n = contentionEvent bad n ∧
      (contentionRun merge bad).senderEvent n = contentionWire bad n) :=
  let init := contentionJoinInitial merge bad
  (contentionPrefix merge bad).joinBefore (contentionTail merge bad) init.1 init.2.1 init.2.2

private theorem contentionAfter (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (later : 21 ≤ n) :
    (contentionRun merge bad).owner n = .daemon ∧ (contentionRun merge bad).event n = .fleet .tick ∧
      (contentionRun merge bad).senderEvent n = none := by
  let p := contentionPrefix merge bad
  let t := contentionTail merge bad
  let init := contentionJoinInitial merge bad
  let j := n - 21
  have index : n = 21 + j := by dsimp [j]; omega
  rw [index]
  exact ⟨(p.joinOwnerAtTail t init.1 init.2.1 init.2.2 j).trans (by cases bad <;> rfl),
    (p.joinEventAtTail t init.1 init.2.1 init.2.2 j).trans (by cases bad <;> rfl),
    (p.joinSenderEventAtTail t init.1 init.2.1 init.2.2 j).trans (by cases bad <;> rfl)⟩

@[local simp] private theorem contentionOwnerAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (contentionRun merge bad).owner n = if n < 21 then contentionOwner bad n else .daemon := by
  split
  · exact ((contentionBefore merge bad).2 n (by assumption)).1
  · exact (contentionAfter merge bad n (by omega)).1

@[local simp] private theorem contentionEventAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (contentionRun merge bad).event n = if n < 21 then contentionEvent bad n else .fleet .tick := by
  split
  · exact ((contentionBefore merge bad).2 n (by assumption)).2.1
  · exact (contentionAfter merge bad n (by omega)).2.1

@[local simp] private theorem contentionWireAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (contentionRun merge bad).senderEvent n = if n < 21 then contentionWire bad n else none := by
  split
  · exact ((contentionBefore merge bad).2 n (by assumption)).2.2
  · exact (contentionAfter merge bad n (by omega)).2.2

private def contentionScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 2 => some (.dispatch createSecond)
  | 3 => some (.eligibility verdictSecond)
  | 8 => some (.agent StopCleanup.submit)
  | 13 => some (.senderAccepted (.grant 3))
  | 16 => some (.senderAccepted (.grant 4))
  | 19 => some (.senderAccepted (.terminal 8))
  | _ => none

private def contentionAccept (bad : Bool) (n : Nat) : Bool :=
  bad || decide (n ≠ 16)

private def contentionInput (bad : Bool) : InputTrace :=
  FairContinuation.sampleScript contentionScript (contentionAccept bad) {}

private theorem contentionMandatory (bad : Bool) (n : Nat) (entry : Input)
    (registered : contentionScript n = some entry) (mandatory : ¬ ResponseInput entry) :
    contentionAccept bad n = true := by
  by_cases extra : n = 16
  · subst n
    have same : Input.senderAccepted (.grant 4) = entry := Option.some.inj registered
    subst entry
    exact (mandatory trivial).elim
  · simp [contentionAccept, extra]

@[local simp] private theorem contentionInputAt (bad : Bool) (n : Nat) :
    (contentionInput bad).at n = if contentionAccept bad n then contentionScript n else none := by
  simp [contentionInput]

@[local simp] private theorem contentionPast (n : Nat) : ¬ n + 21 < 21 := by omega

attribute [local simp] contentionScript contentionAccept contentionOwner contentionEvent contentionWire
attribute [local simp] lastSlotEvent lastSlotOwner createSecond grantAnswerEvent releaseSample
attribute [local simp] StopCleanup.submit StopCleanup.answer timedEvent RuleRunner.Event.capturedFleet
attribute [local simp] NativeDuties.Event.timedEvent nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc
attribute [local simp] RuleRunner.EligibilityVerdict.event

@[local simp] private theorem contentionCreate : grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[local simp] private theorem contentionEligibility : grantLaunchEvent 1 = .eligibility grantLaunchVerdict := rfl

local macro "contention_indices " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | beyond)

local macro "contention_samples " n:Lean.Parser.Tactic.elimTarget "," b:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| contention_indices $n <;> cases $b <;> simp (disch := omega))

set_option maxHeartbeats 1000000 in
private theorem contentionFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (contentionRun merge bad) (contentionInput bad) := by
  unfold FitsInputs NativeInputsFit
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (contentionMandatory bad), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, ?_⟩
  · intro n entry; contention_samples n, bad
  · intro n entry; contention_samples n, bad <;> (intro _ seen; cases seen <;> simp_all)
  · intro n id; contention_samples n, bad
  · intro n stop; contention_samples n, bad
  · intro n id; contention_samples n, bad
  · intro n ask; contention_samples n, bad
  · intro n ep; contention_samples n, bad
  · intro n ep; contention_samples n, bad
  · intro n id; contention_samples n, bad
  · intro n; contention_samples n, bad
  · intro n e; contention_samples n, bad
  · intro n req; contention_samples n, bad
  · intro n req; contention_samples n, bad
  · intro n req; contention_samples n, bad
  · intro n e; contention_samples n, bad
  · intro n e; contention_samples n, bad <;> (intro seen; cases seen; trivial)
  · rw [((contentionBefore merge bad).1 0 (by decide)).1]
    cases bad <;> rfl

theorem contentionArmsCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (contentionRun merge bad) (contentionInput bad) := by
  refine ⟨contentionFits merge bad, ?_, ?_, ?_⟩
  · intro n id; contention_samples n, bad
  · intro n stop; contention_samples n, bad
  · intro n req; contention_samples n, bad
    all_goals
      intro seen
      subst req
      refine ⟨_, Nat.le_refl _, ?_⟩
      intro impossible
      cases impossible

#print axioms contentionArmsCausal

private theorem contentionArrivals (merge : OpaqueMerge.State) :
    CausalArrivals (contentionRun merge false) (contentionRun merge true)
      (contentionInput false) (contentionInput true) := by
  have common {n : Nat} (other : n ≠ 16) : (contentionInput false).at n = (contentionInput true).at n := by
    simp [other]
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id seen _
    by_cases extra : n = 16
    · subst n; cases seen
    · exact (common extra).symm
  · intro n id seen _
    by_cases extra : n = 16
    · subst n; cases seen
    · exact common extra
  · intro n req seen _
    by_cases extra : n = 16
    · subst n; cases seen
    · exact (common extra).symm
  · intro n req seen cause
    by_cases extra : n = 16
    · subst n
      have fixed : RequestRef.grant 4 = req := Input.senderAccepted.inj (Option.some.inj seen)
      subst req
      obtain ⟨m, before, durable⟩ := cause
      have state := ((contentionBefore merge false).1 m (by omega)).1
      rw [state] at durable
      contention_indices m <;> first | omega | exact (durable rfl).elim
    · exact common extra
  · intro n item seen _
    by_cases extra : n = 16
    · subst n; cases seen
    · exact (common extra).symm
  · intro n item seen _
    by_cases extra : n = 16
    · subst n; cases seen
    · exact common extra
  · intro n duty attempt seen _
    by_cases extra : n = 16
    · subst n; cases seen
    · exact (common extra).symm
  · intro n duty attempt seen _
    by_cases extra : n = 16
    · subst n; cases seen
    · exact common extra

private theorem contentionMatches : MatchedArrivals (contentionInput false) (contentionInput true) 4 false := by
  apply FairContinuation.sampleScriptMatches
  · intro n before
    have other : n ≠ 16 := by omega
    simp [other]
  · intro n entry registered mandatory
    rw [contentionMandatory false n entry registered mandatory, contentionMandatory true n entry registered mandatory]

private theorem contentionBoot (merge : OpaqueMerge.State) (bad : Bool) : Boots (contentionRun merge bad) := by
  have start := (contentionBefore merge bad).1 0 (by decide)
  unfold Boots
  dsimp only
  rw [start.1, start.2]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

private theorem contentionFault : SingleFault twoSlots := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst property <;> exact fun mismatch => mismatch rfl

private theorem contentionSamePrefix (merge : OpaqueMerge.State) :
    (∀ n ≤ 4, (contentionRun merge false).state n = (contentionRun merge true).state n ∧
      (contentionRun merge false).sender n = (contentionRun merge true).sender n) ∧
    (∀ n < 4, (contentionRun merge false).owner n = (contentionRun merge true).owner n ∧
      (contentionRun merge false).event n = (contentionRun merge true).event n ∧
      (contentionRun merge false).senderEvent n = (contentionRun merge true).senderEvent n) := by
  constructor
  · intro n early
    have good := (contentionBefore merge false).1 n (by omega)
    have bad := (contentionBefore merge true).1 n (by omega)
    rw [good.1, good.2, bad.1, bad.2]
    have atTape : n ≤ 8 := by omega
    have atMail : n ≤ 12 := by omega
    simp [contentionTape, contentionSender, atTape, atMail, lastSlotState]
    rcases n with _ | _ | _ | _ | _ | n <;> first | rfl | omega
  · intro n early
    have good := (contentionBefore merge false).2 n (by omega)
    have bad := (contentionBefore merge true).2 n (by omega)
    rw [good.1, good.2.1, good.2.2, bad.1, bad.2.1, bad.2.2]
    rcases n with _ | _ | _ | _ | n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

theorem lastSlotOfGrantProgress (original : CertifiedOriginal Temporal GrantProgress) : r12_09_lastSlot := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := contentionRun merge false
  let bad := contentionRun merge true
  let i := contentionInput false
  let j := contentionInput true
  have goodBoot := contentionBoot merge false
  have badBoot := contentionBoot merge true
  have goodFaithful := contentionArmsCausal merge false
  have badFaithful := contentionArmsCausal merge true
  have goodFair := contentionArmsTemporal merge false
  have badFair := contentionArmsTemporal merge true
  have common := contentionSamePrefix merge
  refine ⟨contentionFault, original, good, bad, i, j, 4, (firstHold, secondHold),
    goodBoot, badBoot, goodFaithful, badFaithful, rfl, contentionMatches, contentionArrivals merge,
    common.1, common.2, goodFair, badFair, lastSlotProbeFacts merge false, lastSlotProbeFacts merge true,
    ⟨8, by decide, lastSlotReservedGood merge⟩, ⟨8, by decide, lastSlotReservedBad merge⟩,
    original good i goodBoot goodFaithful goodFair, ?_⟩
  apply lastSlotSampleRefutesGrantProgress merge bad (project bad j) 6
  change (contentionRun merge true).state 6 = bothHeld merge
  exact ((contentionBefore merge true).1 6 (by decide)).1

#print axioms lastSlotOfGrantProgress

end Engine.V7.Contracts.Proofs.R12a2
