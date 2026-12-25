import Engine.Proofs.R12_20.ProductiveDefs

/-! # Reusable prefix steps for the productive-holder trace

Each lemma is one Original step from an arbitrary configured, unattached,
untracked state, under the exact facts the step reads. `liftFleetStep` and
its siblings move an Original step to either comparison rule. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

/-! ## Lifting to the comparison rules -/

theorem keepsOrdinary (faulty : Bool) {e : TimedFleet.Event}
    (ordinary : ¬ ParentCapacityControls.removedRule e) : (arm faulty).keeps e := by
  cases faulty
  · exact Or.inl rfl
  · exact Or.inr ordinary

theorem liftFleetStep (faulty : Bool) {s t : RuleRunner.State} {p : Part} {e : TimedFleet.Event}
    (move : RuleRunner.Step Original s p (.fleet e) t) (ordinary : ¬ ParentCapacityControls.removedRule e) :
    RuleRunner.Step (rulesOf faulty) s p (.fleet e) t := by
  have kept := keepsOrdinary faulty ordinary
  cases move with
  | fleet native mode gap guard _ allow drain => exact .fleet _ native mode gap guard kept allow drain
  | admission observed mode gap guard _ allow drain => exact .admission _ observed mode gap guard kept allow drain
  | parent native mode gap guard allow drain =>
    cases native with
    | native actual _ => exact .parent _ (.native actual kept) mode gap guard allow drain
    | observed observed => exact .parent _ (.observed observed) mode gap guard allow drain
    | dropsOverdueChildDuty _ _ fault => cases fault
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

theorem liftEligibility (faulty : Bool) {s t : RuleRunner.State} {verdict : RuleRunner.EligibilityVerdict}
    (edge : RuleRunner.Step Original s .dispatch (.eligibility verdict) t) :
    RuleRunner.Step (rulesOf faulty) s .dispatch (.eligibility verdict) t := by
  cases edge
  exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption)

theorem liftAcceptReady (faulty : Bool) {s t : RuleRunner.State} {id : SessionId}
    (edge : RuleRunner.Step Original s .daemon (.acceptReady id) t) :
    RuleRunner.Step (rulesOf faulty) s .daemon (.acceptReady id) t := by
  cases edge
  exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption) (by assumption) (by assumption)

/-! ## Native-drain ledger of an uncontrolled issue -/

theorem ledgerOfRow (d : NativeDrain.State) (f : TimedFleet.State) (i : IssueId) (x : Issue)
    (uncontrolled : d.control i = none) (found : f.fleet.engine.world.dispatch.issues i = some x) :
    (d.ledger f i).phase = .active (NativeDrain.issueMode x) ∧ (d.ledger f i).epoch = x.modeEpoch ∧
      (d.ledger f i).process = .running := by
  simp [NativeDrain.State.ledger, uncontrolled, NativeDrain.world, found]

theorem stampActive (d : NativeDrain.State) (f : TimedFleet.State) (i : IssueId) (x : Issue)
    (id : Nat) (kind : OpaqueModeDrain.Kind)
    (uncontrolled : d.control i = none) (found : f.fleet.engine.world.dispatch.issues i = some x)
    (stepless : x.stepless = true) (epoch : x.modeEpoch = 0) :
    (d.ledger f i).activeAt x ⟨id, kind, .a2, 0⟩ := by
  obtain ⟨phase, ep, process⟩ := ledgerOfRow d f i x uncontrolled found
  refine ⟨by rw [process]; decide, ?_, by rw [ep, epoch], epoch, ?_⟩
  · rw [phase]; simp [NativeDrain.issueMode, stepless]
  · simp [NativeDrain.issueMode, stepless]

/-! ## Steps -/

section Steps

variable (s : RuleRunner.State) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
  (configured : s.native.limits = some {}) (unbuffered : s.native.pendingInput = none)

include unattached in
private theorem keepsAll (t : TimedFleet.State) (e : RuleRunner.Event) : s.keepsModeAt e t := by
  intro _ h; rw [unattached] at h; cases h

include unattached in
private theorem keepsAll' (t : TimedFleet.State) : s.keepsMode t := by
  intro _ h; rw [unattached] at h; cases h

include unattached ungapped configured unbuffered in
theorem createStep (i : IssueId) (parent : Option IssueId) (new : (world s).dispatch.issues i = none) :
    RuleRunner.Step Original s .dispatch (.fleet (createLabel i)) (created s i parent) := by
  have edge : TimedFleet.Step s.fleet .dispatch (createLabel i) (created s i parent).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ i parent todoRow new rfl) rfl) trivial trivial)
      trivial trivial
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨?_, ?_, ?_⟩
    · intro j x seen
      by_cases same : j = i
      · subst j
        cases seen.symm.trans new
      · refine ⟨x, ?_, rfl, rfl⟩
        change put (world s).dispatch.issues i (some { row := todoRow }) j = some x
        simpa [put, same] using seen
    · rintro j ⟨kind, id⟩ effect h; cases kind <;> cases h
    · rintro j ⟨kind, id⟩ h; cases kind <;> cases h

include unattached ungapped configured in
theorem publishStep (i : IssueId) (found : (world s).dispatch.issues i = some todoIssue)
    (fresh : s.native.lastVerdict i = none) (unblocked : s.native.blockers i = []) :
    RuleRunner.Step Original s .dispatch (.eligibility (verdict i)) (published s i) := by
  have authorization : (verdict i).authorized s := by
    refine ⟨by simp [verdict, fresh], ?_, todoIssue, found, rfl, trivial⟩
    simp [verdict, RuleRunner.EligibilityVerdict.nextBlockers, unblocked]
  have actual : TimedFleet.Step s.fleet .dispatch (verdict i).event (published s i).fleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ i todoIssue true found) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s (verdict i).event (published s i).fleet := by
    rw [RuleRunner.Rules.permitsDrainFleet, configured]
    exact ⟨fun _ x seen => ⟨x, seen, rfl, rfl⟩, by rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h,
      by rintro _ ⟨kind, _⟩ h; cases kind <;> cases h⟩
  have payload : (published s i).fleet.fleet.eligibility (verdict i).issue = some (verdict i).eligibility := by
    show put (fleet s).eligibility i (some (verdict i).eligibility) i = some (verdict i).eligibility
    simp [put]
  exact .eligibility _ _ authorization (.native actual) payload (Or.inl ⟨(by intro h; cases h), rfl⟩)
    (keepsAll' s unattached _) drain

include unattached ungapped configured unbuffered in
theorem reserveStep (i id : Nat) (opened : (fleet s).release = .ready 0)
    (candidate : (fleet s).admission.candidate i todoIssue .needsGrant)
    (free : (fleet s).occupied.length < (fleet s).engine.capacity)
    (fresh : (fleet s).grants id = none)
    (rank : ∀ j y other, (fleet s).admission.candidate j y other →
      (fleet s).admission.precedesOrTies i .needsGrant j other)
    (found : (world s).dispatch.issues i = some todoIssue)
    (uncontrolled : s.native.drain.control i = none)
    (rowFresh : (s.native.drain.rows i).effects (.admissionGrant 0, id) = none) :
    RuleRunner.Step Original s .daemon (.fleet (reserveLabel id))
      (reserved s i ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩) := by
  have edge : TimedFleet.Step s.fleet .daemon (reserveLabel id) (reserved s i ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩).fleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.reserve _ i id todoIssue .needsGrant candidate free fresh rank) trivial
      ⟨0, opened⟩) trivial trivial
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ x seen => ⟨x, seen, rfl, rfl⟩, ?_, ?_⟩
    · rintro j ⟨kind, id'⟩ effect queued
      cases kind <;> try cases queued
      rename_i generation
      change (if decide (id = id' ∧ (fleet s).grants id' = none) &&
          ((put (fleet s).grants id (some ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩)) id').any
            (fun r => decide (r.key.issue = j)) &&
          (((world s).dispatch.issues j).any fun x => decide (x.modeEpoch = generation)) then
        ((world s).dispatch.issues j).map
          (fun x => (⟨id', .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
        else none) = some effect at queued
      by_cases hid : id' = id
      · subst id'
        by_cases hj : j = i
        · subst j
          by_cases hg : generation = 0
          · subst generation
            simp [fresh, put, found, todoIssue, NativeDrain.issueMode] at queued
            subst effect
            exact ⟨rfl, rowFresh, todoIssue, found, stampActive _ _ _ _ _ _ uncontrolled found rfl rfl⟩
          · simp [fresh, put, found, todoIssue, Ne.symm hg] at queued
        · simp [fresh, put, Ne.symm hj] at queued
      · simp [Ne.symm hid] at queued
    · rintro j ⟨kind, id'⟩ h; cases kind <;> cases h

theorem answerCommits (s : RuleRunner.State) (i id : Nat)
    (found : (world s).dispatch.issues i = some todoIssue)
    (elig : (fleet s).eligibility i = some ⟨⟨1, 0⟩, true⟩) :
    (fleet s).admission.answer ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩ =
      (.committed ⟨0, 2⟩, { (world s) with dispatch := { (world s).dispatch with
        issues := put (world s).dispatch.issues i (some activeIssue) } }) := by
  simp [Admission.State.answer, Fleet.State.admission, found, elig, V3.grantAdmission, todoIssue, todoRow,
    V3.IssueRow.edit, activeIssue]

include unattached ungapped configured unbuffered in
theorem grantStep (i id : Nat)
    (sent : (fleet s).grants id = some ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩)
    (unanswered : (fleet s).grantReplies id = none)
    (found : (world s).dispatch.issues i = some todoIssue)
    (elig : (fleet s).eligibility i = some ⟨⟨1, 0⟩, true⟩)
    (uncontrolled : s.native.drain.control i = none)
    (stamped : (s.native.drain.rows i).effects (.admissionGrant 0, id) = some ⟨id, .admissionGrant 0, .a2, 0⟩)
    (unreceived : (s.native.drain.rows i).receipts (.admissionGrant 0, id) = none)
    (undisposed : (s.native.drain.rows i).dispositions (.admissionGrant 0, id) = none) :
    RuleRunner.Step Original s .dispatch (.fleet (replyLabel id)) (granted s ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩) := by
  have answer := answerCommits s i id found elig
  have edge : TimedFleet.Step s.fleet .dispatch (replyLabel id) (granted s ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩).fleet :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ id _ sent rfl unanswered) trivial trivial) trivial trivial
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨?_, ?_, ?_⟩
    · intro j x seen
      show ∃ y, (((fleet s).admission.answer ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩).2.dispatch.issues j) = some y ∧
        y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless
      rw [answer]
      by_cases same : j = i
      · subst j
        have exact : todoIssue = x := Option.some.inj (found.symm.trans seen)
        subst x
        exact ⟨activeIssue, by simp [put], rfl, rfl⟩
      · exact ⟨x, by simpa [put, same] using seen, rfl, rfl⟩
    · rintro j ⟨kind, id'⟩ effect h; cases kind <;> cases h
    · rintro j ⟨kind, id'⟩ received
      cases kind <;> try cases received
      rename_i generation
      change (decide (id = id' ∧ (fleet s).grantReplies id' = none) &&
          (match ((put (fleet s).grantReplies id (some ((fleet s).admission.answer
            ⟨id, ⟨i, 0⟩, ⟨1, 0⟩, .needsGrant⟩).1)) id') with
            | some (.committed _) => true | _ => false) &&
          (((fleet s).grants id').any fun r => decide (r.key.issue = j)) &&
          (((world s).dispatch.issues j).any fun x => decide (x.modeEpoch = generation))) = true at received
      by_cases hid : id' = id
      · subst id'
        by_cases hj : j = i
        · subst j
          by_cases hg : generation = 0
          · subst generation
            refine ⟨?_, fun missing => ?_⟩
            · intro effect present
              rw [stamped] at present
              cases present
              exact ⟨todoIssue, found, Or.inl (stampActive _ _ _ _ _ _ uncontrolled found rfl rfl),
                unreceived, undisposed, trivial⟩
            · rw [stamped] at missing; cases missing
          · simp [sent, found, todoIssue, Ne.symm hg] at received
        · simp [sent, Ne.symm hj] at received
      · simp [Ne.symm hid] at received

include unattached ungapped configured unbuffered in
theorem startStep (key : EscalationKey) (id : SessionId) (x : Issue)
    (found : (world s).dispatch.issues key.issue = some x) (current : key = x.key key.issue)
    (active : x.active) (stepless : x.stepless = true) (epoch : x.modeEpoch = 0) (zero : key.epoch = 0)
    (held : key.issue ∈ (world s).daemon.slots) (unused : (world s).daemon.attempts id = none)
    (noWait : ¬ (world s).openPersonWait key)
    (noRetry : (fleet s).engine.retries key = none) (opened : (fleet s).release = .ready 0)
    (admitted : (fleet s).hasAdmittedSlot key) (unique : ¬ LiveOrReplacing (world s) key)
    (fresh : s.fleet.starts id = none) (unanswered : s.fleet.results id = none)
    (unclaimed : (world s).workerIdUnclaimed id)
    (uncontrolled : s.native.drain.control key.issue = none)
    (rowFresh : (s.native.drain.rows key.issue).effects (.start, id) = none) :
    RuleRunner.Step Original s .daemon (.fleet (.start key id)) (started s key id) := by
  have edge : TimedFleet.Step s.fleet .daemon (.start key id) (started s key id).fleet :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ key id x 0 found current active held unused noWait
      (by rw [noRetry]; exact Nat.le_refl 0)) trivial ⟨⟨0, opened⟩, admitted⟩)
      (by rw [noRetry]; exact Nat.zero_le _) unique fresh unanswered
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial, Original.permitsEpochZero _ _ zero,
      Or.inl ⟨x, found, current, stepless, by
        rw [(ledgerOfRow _ _ _ _ uncontrolled found).1]; simp [NativeDrain.issueMode, stepless],
        (ledgerOfRow _ _ _ _ uncontrolled found).2.1⟩, unclaimed⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ y seen => ⟨y, seen, rfl, rfl⟩, ?_, ?_⟩
    · rintro j ⟨kind, id'⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (id = id' ∧ key.issue = j ∧ s.fleet.starts id' = none) &&
          ((put s.fleet.starts id (some ⟨key, .architect, s.fleet.now + s.fleet.startLimit⟩)) id').any
            (fun ticket => decide (ticket.key = key)) then
        ((world s).dispatch.issues j).map (fun x => ⟨id', .start, NativeDrain.issueMode x, x.modeEpoch⟩)
        else none) = some effect at queued
      by_cases hid : id' = id
      · subst id'
        by_cases hj : j = key.issue
        · subst j
          simp [fresh, put, found, NativeDrain.issueMode, stepless, epoch] at queued
          subst effect
          exact ⟨rfl, rowFresh, x, found, stampActive _ _ _ _ _ _ uncontrolled found stepless epoch⟩
        · simp [Ne.symm hj] at queued
      · simp [Ne.symm hid] at queued
    · rintro j ⟨kind, id'⟩ h; cases kind <;> cases h

include unattached ungapped configured unbuffered in
theorem sendStep (key : EscalationKey) (id : SessionId) (x : Issue) (ticket : StartClock)
    (found : (world s).dispatch.issues key.issue = some x) (current : key = x.key key.issue)
    (active : x.active) (stepless : x.stepless = true) (epoch : x.modeEpoch = 0) (zero : key.epoch = 0)
    (pending : s.fleet.pending id ticket) (opened : (fleet s).release = .ready 0)
    (attempt : (world s).daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (uncontrolled : s.native.drain.control key.issue = none)
    (intent : (s.native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, 0⟩)
    (grantFresh : (s.native.drain.rows key.issue).effects (.executionGrant, id) = none)
    (unreceived : (s.native.drain.rows key.issue).receipts (.start, id) = none)
    (undisposed : (s.native.drain.rows key.issue).dispositions (.start, id) = none) :
    RuleRunner.Step Original s .daemon (.fleet (.send id)) (sentTo s key id) := by
  have edge : TimedFleet.Step s.fleet .daemon (.send id) (sentTo s key id).fleet :=
    .send _ _ ticket _ pending (.engine _ _ _ _ (.engine _ _ _ _ (.sendStart _ id _ x attempt rfl found current) rfl)
      trivial ⟨0, opened⟩)
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped (Or.inl rfl) (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    refine ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial, ?_⟩
    intro a known
    rw [attempt] at known
    cases known
    exact ⟨Or.inl ⟨x, found, current, active⟩, Original.permitsEpochZero _ _ zero⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ y seen => ⟨y, seen, rfl, rfl⟩, ?_, ?_⟩
    · rintro j ⟨kind, id'⟩ effect queued
      cases kind <;> try cases queued
      by_cases hid : id' = id
      · subst id'
        by_cases hj : j = key.issue
        · subst j
          simp [NativeDrain.captureQueue, NativeDrain.world, attempt, intent, put] at queued
          subst effect
          exact ⟨rfl, grantFresh, x, found, stampActive _ _ _ _ _ _ uncontrolled found stepless epoch⟩
        · cases row : (s.native.drain.rows j).effects (.start, id) with
          | none => simp [NativeDrain.captureQueue, NativeDrain.world, attempt, row] at queued
          | some intent' =>
            simp [NativeDrain.captureQueue, NativeDrain.world, attempt, row, Ne.symm hj] at queued
      · simp [NativeDrain.captureQueue, hid] at queued
    · rintro j ⟨kind, id'⟩ recorded
      cases kind <;> try cases recorded
      have exactId : id' = id := by
        by_cases same : id' = id
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
      subst id'
      have exactIssue : j = key.issue := by
        simp [NativeDrain.captureCommit, NativeDrain.world, attempt, put] at recorded
        exact recorded.symm
      subst j
      refine ⟨?_, fun missing => ?_⟩
      · intro effect present
        rw [intent] at present
        cases present
        exact ⟨x, found, Or.inl (stampActive _ _ _ _ _ _ uncontrolled found stepless epoch), unreceived,
          undisposed, stepless⟩
      · rw [intent] at missing; cases missing

include unattached in
theorem acceptReadyStep (key : EscalationKey) (id : SessionId) (due : Nat) (x : Issue)
    (configured' : s.native.limits = some {})
    (buffered : s.native.pendingInput = some (.ready id))
    (pending : s.fleet.pending id ⟨key, .architect, due⟩) (sent : s.fleet.sent id = some ())
    (timely : s.fleet.now < due)
    (found : (world s).dispatch.issues key.issue = some x) (current : key = x.key key.issue)
    (active : x.active) (stepless : x.stepless = true) (epoch : x.modeEpoch = 0) (zero : key.epoch = 0)
    (attempt : (world s).daemon.attempts id = some ⟨key, .architect, .pending⟩)
    (requested : (world s).daemon.runtimeOutbox id = some key)
    (uncontrolled : s.native.drain.control key.issue = none)
    (grant : (s.native.drain.rows key.issue).effects (.executionGrant, id) = some ⟨id, .executionGrant, .a2, 0⟩)
    (unreceived : (s.native.drain.rows key.issue).receipts (.executionGrant, id) = none)
    (undisposed : (s.native.drain.rows key.issue).dispositions (.executionGrant, id) = none) :
    RuleRunner.Step Original s .daemon (.acceptReady id) (awake s key id ⟨key, .architect, due⟩) := by
  have ready : Original.authorizesReady s ⟨key, .architect, due⟩ :=
    ⟨Or.inl ⟨x, found, current, active⟩, Or.inr (Original.permitsEpochZero _ _ zero)⟩
  have fired : Move (world s) .daemon (.receiveRunning id) (awakeWorld s key id) :=
    .receiveRunning _ _ ⟨key, .architect, .pending⟩ x attempt rfl requested found current
  have drain : Original.permitsDrainFleet s (.connected id)
      (NativeTiming.acceptReady s.fleet id ⟨key, .architect, due⟩ (awakeWorld s key id)) := by
    rw [RuleRunner.Rules.permitsDrainFleet, configured']
    refine ⟨fun _ y seen => ⟨y, seen, rfl, rfl⟩, ?_, ?_⟩
    · rintro j ⟨kind, id'⟩ effect captured; cases kind <;> cases captured
    · rintro j ⟨kind, id'⟩ committed
      cases kind <;> try cases committed
      have exactId : id' = id := by
        by_cases same : id' = id
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at committed
      subst id'
      have exactIssue : j = key.issue := by
        simp [NativeDrain.captureCommit, NativeDrain.world, NativeTiming.acceptReady, awakeWorld, attempt,
          put] at committed
        exact committed.symm
      subst j
      refine ⟨?_, fun missing => ?_⟩
      · intro effect present
        rw [grant] at present
        cases present
        exact ⟨x, found, Or.inl (stampActive _ _ _ _ _ _ uncontrolled found stepless epoch), unreceived,
          undisposed, stepless⟩
      · rw [grant] at missing; cases missing
  exact .acceptReady s id ⟨key, .architect, due⟩ _ buffered pending sent ready timely fired
    (keepsAll' s unattached _) drain

include unattached ungapped configured unbuffered in
theorem declareStep (x : Issue) (found : (world s).dispatch.issues 0 = some x)
    (stepless : x.stepless = true) (epoch : x.modeEpoch = 0)
    (running : (world s).daemon.attempts 3 = some runningParent)
    (absent : (world s).agents.waitRequests 0 = none)
    (uncontrolled : s.native.drain.control 0 = none)
    (rowFresh : (s.native.drain.rows 0).effects (.wait 1, 7) = none) :
    RuleRunner.Step Original s .agent (.fleet declareLabel) (declared s) := by
  have edge : TimedFleet.Step s.fleet .agent declareLabel (declared s).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.declareWait _ childWait ⟨_, running, rfl, rfl⟩) rfl)
      trivial trivial) trivial trivial
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ y seen => ⟨y, seen, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      rename_i deadline
      change (if (decide (0 = i ∧ (world s).agents.waitRequests i ≠
          put (world s).agents.waitRequests 0 (some childWait) i) &&
        ((put (world s).agents.waitRequests 0 (some childWait) i).any
          (fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = deadline))))
        then ((world s).dispatch.issues i).map
          (fun x => (⟨id, .wait deadline, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
        else none) = some effect at captured
      by_cases hi : i = 0
      · subst i
        by_cases hd : id = 7
        · subst id
          by_cases ht : deadline = 1
          · subst deadline
            simp [absent, put, childWait, parentKey, found, NativeDrain.issueMode, stepless, epoch] at captured
            subst effect
            exact ⟨rfl, rowFresh, x, found, stampActive _ _ _ _ _ _ uncontrolled found stepless epoch⟩
          · simp [absent, put, childWait, parentKey, Ne.symm ht] at captured
        · simp [absent, put, childWait, Ne.symm hd] at captured
      · simp [Ne.symm hi] at captured
    · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

include unattached ungapped configured unbuffered in
theorem acceptWaitStep (x : Issue) (found : (world s).dispatch.issues 0 = some x)
    (current : parentKey = x.key 0) (stepless : x.stepless = true) (epoch : x.modeEpoch = 0)
    (requested : (world s).agents.waitRequests 0 = some childWait)
    (unaccepted : (world s).daemon.acceptedWaits 0 = none)
    (uncontrolled : s.native.drain.control 0 = none)
    (stamped : (s.native.drain.rows 0).effects (.wait 1, 7) = some ⟨7, .wait 1, .a2, 0⟩)
    (unreceived : (s.native.drain.rows 0).receipts (.wait 1, 7) = none)
    (undisposed : (s.native.drain.rows 0).dispositions (.wait 1, 7) = none) :
    RuleRunner.Step Original s .daemon (.fleet acceptLabel) (waiting s) := by
  have edge : TimedFleet.Step s.fleet .daemon acceptLabel (waiting s).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.acceptWait _ childWait x 0 requested found current
      (by rw [unaccepted]; intro h; cases h)) rfl) trivial trivial) trivial trivial
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun _ y seen => ⟨y, seen, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ fired
      cases kind <;> try cases fired
      rename_i deadline
      change (decide (0 = i ∧ (world s).daemon.acceptedWaits i ≠
          put (world s).daemon.acceptedWaits 0 (some childWait) i) &&
        ((put (world s).daemon.acceptedWaits 0 (some childWait) i).any
          (fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = deadline)))) = true at fired
      by_cases hi : i = 0
      · subst i
        by_cases hd : id = 7
        · subst id
          by_cases ht : deadline = 1
          · subst deadline
            refine ⟨?_, fun missing => ?_⟩
            · intro effect present
              rw [stamped] at present
              cases present
              exact ⟨x, found, Or.inl (stampActive _ _ _ _ _ _ uncontrolled found stepless epoch), unreceived,
                undisposed, trivial⟩
            · rw [stamped] at missing; cases missing
          · simp [unaccepted, put, childWait, parentKey, Ne.symm ht] at fired
        · simp [unaccepted, put, childWait, Ne.symm hd] at fired
      · simp [Ne.symm hi] at fired

include unattached ungapped configured unbuffered in
theorem eligibleStep (found : (world s).dispatch.issues 1 = some todoIssue)
    (fresh : (fleet s).engine.eligibleSince childKey = none) :
    RuleRunner.Step Original s .daemon (.fleet eligibleLabel) (eligible s) := by
  have edge : TimedFleet.Step s.fleet .daemon eligibleLabel (eligible s).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.eligibleChild _ childKey 0 todoIssue found rfl rfl rfl fresh) trivial trivial)
      trivial trivial
  refine .fleet _ (.native edge) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    exact ⟨fun _ y seen => ⟨y, seen, rfl, rfl⟩, by rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h,
      by rintro i ⟨kind, id⟩ h; cases kind <;> cases h⟩

include unattached ungapped configured unbuffered in
theorem tickStep : RuleRunner.Step Original s .daemon (.fleet .tick) (ticked s) := by
  refine .fleet _ (.native (.tick _)) (keepsAll s unattached _ _) ungapped trivial (Or.inl rfl) ?_ ?_
  · rw [RuleRunner.Rules.permitsNativeFleet, configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, unbuffered], trivial⟩
  · rw [RuleRunner.Rules.permitsDrainFleet, configured]
    exact ⟨fun _ y seen => ⟨y, seen, rfl, rfl⟩, by rintro i ⟨kind, id⟩ effect h; cases kind <;> cases h,
      by rintro i ⟨kind, id⟩ h; cases kind <;> cases h⟩

end Steps

#print axioms keepsOrdinary
#print axioms liftFleetStep
#print axioms liftEligibility
#print axioms liftAcceptReady
#print axioms ledgerOfRow
#print axioms stampActive
#print axioms createStep
#print axioms publishStep
#print axioms reserveStep
#print axioms answerCommits
#print axioms grantStep
#print axioms startStep
#print axioms sendStep

end Engine.V7.Proofs.R12_20.Productive
