import Engine.Proofs.R9ADelivery.AbortIdleTimed
import Engine.Proofs.FairContinuation.ModelSchedule

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet FairContinuation

private noncomputable abbrev sample (merge : OpaqueMerge.State) (n : Nat) := (staleAbortTail merge).state n
private def root : EscalationKey := ⟨0, 0⟩
private def checkedRow : Issue :=
  { row := ⟨.in_progress, true, ⟨2, 0⟩⟩
    modeEpoch := 2
    closeBasis := { issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds) } }

private theorem onlyAttempt (merge : OpaqueMerge.State) (n id : Nat) {a : Attempt}
    (found : (world (sample merge n)).daemon.attempts id = some a) :
    id = 3 ∧ a = ⟨root, .architect, .running⟩ := by
  by_cases same : id = 3
  · subst id
    exact ⟨rfl, (Option.some.inj found).symm⟩
  · change put (put (fun _ => none) 3 (some (⟨root, .architect, .pending⟩ : Attempt)))
      3 (some ⟨root, .architect, .running⟩) id = some a at found
    simp [put, same] at found

private theorem control (merge : OpaqueMerge.State) (n issue : Nat) :
    ((sample merge n).native.drain.ledger (sample merge n).fleet issue).toControl =
      {phase := .active .a2, epoch := if issue = 0 then 2 else 0} := by
  by_cases same : issue = 0
  · subst issue
    rfl
  · have absent : (sample merge n).native.drain.control issue = none := by
      change put (put (fun _ => none) 0 (some _)) 0 (some _) issue = none
      simp [put, same]
    have missing : (world (sample merge n)).dispatch.issues issue = none := by
      change put (put (put (put (put (put (fun _ => none) 0 (some _)) 0 (some _))
        0 (some _)) 0 (some _)) 0 (some _)) 0 (some _) issue = none
      simp [put, same]
    change ((sample merge n).native.drain.control issue).getD
      ((((world (sample merge n)).dispatch.issues issue).map _).getD _) = _
    rw [absent, missing]
    simp [same]

private theorem notDraining (merge : OpaqueMerge.State) (n issue : Nat) {old target : OpaqueModeDrain.Mode}
    (phase : ((sample merge n).native.drain.ledger (sample merge n).fleet issue).phase = .draining old target) : False := by
  have active := congrArg NativeDrain.Control.phase (control merge n issue)
  cases active.symm.trans phase

private theorem notDown (merge : OpaqueMerge.State) (n issue : Nat)
    (down : ((sample merge n).native.drain.ledger (sample merge n).fleet issue).process = .crashed) : False := by
  have running := congrArg NativeDrain.Control.process (control merge n issue)
  cases running.symm.trans down

private theorem noPending (merge : OpaqueMerge.State) (n id : Nat) {ticket : StartClock}
    (pending : (sample merge n).fleet.pending id ticket) : False := by
  obtain ⟨_, _, written⟩ := pending
  have phase := congrArg Attempt.phase (onlyAttempt merge n id written).2
  cases phase

private theorem missingWorker (merge : OpaqueMerge.State) (n id : Nat) {key : EscalationKey}
    (running : (world (sample merge n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False := by
  cases (onlyAttempt merge n id running).2

private theorem stepGap {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.gap e) t) :
    ∃ c, s.gap = some c := by cases step; exact ⟨_, by assumption⟩
private theorem stepRequest {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.request e) t) :
    ∃ c, s.request = some c := by cases step; exact ⟨_, by assumption⟩
private theorem stepMode {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p (.mode e) t) :
    ∃ i, s.modeIssue = some i := by cases step; exact ⟨_, by assumption⟩
private theorem expirePending {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.queueExpired id) t) : ∃ ticket, s.fleet.pending id ticket := by
  obtain ⟨_, ticket, pending, _, _, _⟩ := step.queueExpiry
  exact ⟨ticket, pending⟩
private theorem recoverSaved {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.recoverReady id) t) : ∃ frame, s.native.savedReady id = some frame := by
  cases step; exact ⟨_, by assumption⟩
private theorem retireSaved {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.retireReady id) t) : ∃ frame, s.native.savedReady id = some frame := by
  cases step; exact ⟨_, by assumption⟩
private theorem workerDueRunning {s t : RuleRunner.State} {p id since}
    (step : RuleRunner.Step Original s p (.workerClock (.due id since)) t) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem workerExhaustRunning {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step Original s p (.workerClock (.exhaust id)) t) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem workerSourceRunning {s t : RuleRunner.State} {p id since owed}
    (step : RuleRunner.Step Original s p (.workerDueSource (.commit id since owed)) t) :
    ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := by
  cases step
  cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem sessionFailure {s t : RuleRunner.State} {p id seq owed}
    (step : RuleRunner.Step Original s p (.duties (.session id seq owed)) t) :
    ∃ key, s.native.duties.failures id = some ⟨key, seq⟩ := by
  cases step
  cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
  exact ⟨_, by assumption⟩
private theorem finalizedOutcome {s t : RuleRunner.State} {p key result owed}
    (step : RuleRunner.Step Original s p (.duties (.finalized key result owed)) t) :
    s.native.finalization.outcomes key = some result := by
  cases step
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeFinalization.Step _ _ _ _ _ _›
    assumption
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case dropFinalization =>
    have fault : Original.fleet = .dropsFinalizationRecord := by assumption
    cases fault
private theorem publishRecorded {s t : RuleRunner.State} {p key result}
    (step : RuleRunner.Step Original s p (.finalization (.publish key result)) t) :
    s.native.finalization.recorded key = some result := by
  cases step
  cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
  assumption
private theorem idleNeeded {s t : RuleRunner.State} {p key owed}
    (step : RuleRunner.Step Original s p (.openChoice key owed) t) : NativeChoice.idleScope s.fleet key := by
  cases step <;> first | assumption | contradiction

private theorem noIdleChoice (merge : OpaqueMerge.State) (n : Nat) {key : EscalationKey}
    (idle : NativeChoice.idleScope (sample merge n).fleet key) : False := by
  obtain ⟨row, found, same, _⟩ := idle.1
  have onlyIssue : key.issue = 0 := by
    by_cases atRoot : key.issue = 0
    · exact atRoot
    · change put (put (put (put (put (put (fun _ => none) 0 (some _)) 0 (some _))
        0 (some _)) 0 (some _)) 0 (some _)) 0 (some _) key.issue = some row at found
      simp [put, atRoot] at found
  rw [onlyIssue] at found same
  have exactRow : row = checkedRow := (Option.some.inj found).symm
  subst row
  have sameRoot : key = root := same
  subst key
  exact idle.2.2.2.2 (.work 4) ⟨_, rfl, rfl, rfl⟩

private theorem noSilentReplace (merge : OpaqueMerge.State) (n id attempt : Nat) {next : RuleRunner.State}
    (step : RuleRunner.Step Original (sample merge n) .daemon (.replaceSilent id attempt) next) : False := by
  obtain ⟨owed, _, _, _, _, _, _, _, _, read, _, _⟩ := step.replacedDeliveredDuty
  change (none : Option EscalationKey) = some owed.key at read
  cases read

private theorem noOlderRetirement (merge : OpaqueMerge.State) (n id : Nat) {next : RuleRunner.State}
    (step : RuleRunner.Step Original (sample merge n) .daemon (.retireOlder id) next) : False := by
  obtain ⟨_, attempt, row, found, current, older, _, _⟩ := step.retireOlderEffect
  have same := (onlyAttempt merge n id found).2
  subst attempt
  have actual : (world (sample merge n)).dispatch.issues 0 = some checkedRow := rfl
  have exactRow := Option.some.inj (current.symm.trans actual)
  subst row
  exact Nat.lt_irrefl 0 older

private theorem cancelNeedsDrain {s t : RuleRunner.State} {p issue id}
    (step : RuleRunner.Step Original s p (.drain (.cancelStart issue id)) t) : NativeDrain.InDrain s.native.drain s.fleet issue :=
  step.drainEffect.cancelledStartExactly.2.1
private theorem exactDrainGuard {s t : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (step : NativeDrain.Step s f p e t g) :
    match e with
    | .authorizeStartCancellation issue _ => NativeDrain.InDrain s f issue
    | .finishSwitch issue _ owner => ∃ old, (s.ledger f issue).phase = .draining old owner
    | .abortSwitch issue _ => ∃ old target, (s.ledger f issue).phase = .draining old target
    | .boot issue => (s.ledger f issue).process = .crashed
    | _ => True := by
  cases step <;> first | exact True.intro | assumption | exact ⟨_, by assumption⟩ | exact ⟨_, _, by assumption⟩

private theorem authorizeNeedsDrain {s t : RuleRunner.State} {p issue id}
    (step : RuleRunner.Step Original s p (.drain (.authorizeStartCancellation issue id)) t) :
    NativeDrain.InDrain s.native.drain s.fleet issue :=
  exactDrainGuard step.drainEffect
private theorem finishNeedsDrain {s t : RuleRunner.State} {p issue epoch owner}
    (step : RuleRunner.Step Original s p (.drain (.finishSwitch issue epoch owner)) t) :
    ∃ old, (s.native.drain.ledger s.fleet issue).phase = .draining old owner :=
  exactDrainGuard step.drainEffect
private theorem abortNeedsDrain {s t : RuleRunner.State} {p issue epoch}
    (step : RuleRunner.Step Original s p (.drain (.abortSwitch issue epoch)) t) :
    ∃ old target, (s.native.drain.ledger s.fleet issue).phase = .draining old target :=
  exactDrainGuard step.drainEffect
private theorem bootNeedsCrash {s t : RuleRunner.State} {p issue}
    (step : RuleRunner.Step Original s p (.drain (.boot issue)) t) :
    (s.native.drain.ledger s.fleet issue).process = .crashed :=
  exactDrainGuard step.drainEffect

private theorem noNativeOffer (merge : OpaqueMerge.State) (n : Nat) {part selects}
    (need : NativeNeed part selects) {e next} (selected : selects e)
    (step : RuleRunner.Step Original (sample merge n) part e next) : False := by
  cases need with
  | daemonTimed e tagged => exact staleAbortExcludesTimedServices merge n (Or.inl tagged) selected step
  | dispatchTimed e tagged => exact staleAbortExcludesTimedServices merge n (Or.inr (Or.inl tagged)) selected step
  | start key => obtain ⟨id, label⟩ := selected; exact staleAbortExcludesTimedServices merge n (Or.inr (Or.inr (Or.inl ⟨key, id, rfl⟩))) label step
  | enqueue duty => obtain ⟨id, label⟩ := selected; exact staleAbortExcludesTimedServices merge n (Or.inr (Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩)))) label step
  | commitAsk id => exact staleAbortExcludesTimedServices merge n (Or.inr (Or.inr (Or.inr (Or.inl ⟨id, rfl⟩)))) selected step
  | endObsolete id => subst e; obtain ⟨_, found⟩ := stepGap step; cases found
  | retry id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases found
  | receive id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases found
  | publishReply id => subst e; obtain ⟨_, found⟩ := stepRequest step; cases found
  | reconnect => obtain ⟨mark, rfl⟩ := selected; obtain ⟨_, found⟩ := stepGap step; cases found
  | expire id => subst e; obtain ⟨_, pending⟩ := expirePending step; exact noPending merge n id pending
  | workerDue id since => subst e; obtain ⟨_, running⟩ := workerDueRunning step; exact missingWorker merge n id running
  | workerExhaust id => subst e; obtain ⟨_, running⟩ := workerExhaustRunning step; exact missingWorker merge n id running
  | workerSource id since => obtain ⟨_, rfl⟩ := selected; obtain ⟨_, running⟩ := workerSourceRunning step; exact missingWorker merge n id running
  | session id seq => obtain ⟨_, rfl⟩ := selected; obtain ⟨_, found⟩ := sessionFailure step; cases found
  | silent id attempt => subst e; exact noSilentReplace merge n id attempt step
  | cancel issue id => subst e; obtain ⟨_, _, _, phase⟩ := cancelNeedsDrain step; exact notDraining merge n issue phase
  | authorizeCancel issue id => subst e; obtain ⟨_, _, _, phase⟩ := authorizeNeedsDrain step; exact notDraining merge n issue phase
  | retire id => subst e; exact noOlderRetirement merge n id step
  | recoverReady id => subst e; obtain ⟨_, found⟩ := recoverSaved step; cases found
  | retireReady id => subst e; obtain ⟨_, found⟩ := retireSaved step; cases found
  | finalized key result => obtain ⟨_, rfl⟩ := selected; cases finalizedOutcome step
  | publishFinal key result => subst e; cases publishRecorded step
  | drainBoot issue => subst e; exact notDown merge n issue (bootNeedsCrash step)
  | attachedBoot => subst e; obtain ⟨_, found⟩ := stepMode step; cases found
  | choice key => obtain ⟨_, rfl⟩ := selected; exact noIdleChoice merge n (idleNeeded step)

private theorem noScopedOffer (merge : OpaqueMerge.State) (n : Nat) {selects}
    (need : ScopedNeed selects) {e next} (selected : selects (sample merge n) e)
    (step : RuleRunner.Step Original (sample merge n) .dispatch e next) : False := by
  cases need with
  | conclusion issue epoch =>
    change (∃ target, e = .drain (.finishSwitch issue epoch target)) ∨ e = .drain (.abortSwitch issue epoch) ∨ _ at selected
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · obtain ⟨_, phase⟩ := finishNeedsDrain step
      exact notDraining merge n issue phase
    · obtain ⟨_, _, phase⟩ := abortNeedsDrain step
      exact notDraining merge n issue phase
    · cases attached
  | nativeDisposition issue epoch address source =>
    obtain ⟨⟨_, _, phase⟩, _⟩ := selected
    exact notDraining merge n issue phase
  | attachedDisposition issue epoch source => cases selected.1
  | dutyDisposition issue epoch duty =>
    obtain ⟨_, _, _, _, _, _, _, phase, _⟩ := selected
    exact notDraining merge n issue phase

private theorem noRunnableSettledSender {s : RuleRunner.State} {before next : RuleRunner.SenderState}
    {p action} (step : RuleRunner.SenderStep s before p action next)
    (idle : ∀ req, before.offered req = none) (noneExpired : ∀ req, before.expired req = none)
    (received : ∀ req, (∀ id, req ≠ .work id) → RuleRunner.RequestRecorded s req → before.reply req ≠ none) :
    match action with
    | .offer _ | .arrive _ | .receive _ | .retry _ => False
    | _ => True := by
  cases step <;> try exact True.intro
  case offer => expose_names; exact received req nonWork recorded fresh
  case arrive => expose_names; cases (idle req).symm.trans offered
  case receive => expose_names; cases (idle req).symm.trans offered
  case retry => expose_names; cases (noneExpired req).symm.trans expired

private theorem noSettledSender {s : RuleRunner.State} {before next : RuleRunner.SenderState}
    {p action} (need : SenderNeed p action) (step : RuleRunner.SenderStep s before p action next)
    (idle : ∀ req, before.offered req = none) (noneExpired : ∀ req, before.expired req = none)
    (received : ∀ req, (∀ id, req ≠ .work id) → RuleRunner.RequestRecorded s req → before.reply req ≠ none) :
    False := by
  cases need <;> exact noRunnableSettledSender step idle noneExpired received

private theorem noSenderOffer (merge : OpaqueMerge.State) (n : Nat) {p action}
    (need : SenderNeed p action) {next} (step : RuleRunner.SenderStep (sample merge n) ((staleAbortTail merge).sender n) p action next) : False := by
  have idle (req : RuleRunner.RequestRef) : ((staleAbortTail merge).sender n).offered req = none := by
    by_cases same : req = .grant 3
    · subst req; rfl
    · change put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none req = none
      simp [put, same]
  have noneExpired (req : RuleRunner.RequestRef) : ((staleAbortTail merge).sender n).expired req = none := by
    change put (fun _ => none) (.grant 3) none req = none
    by_cases same : req = .grant 3 <;> simp [put, same]
  have onlyGrant (req : RuleRunner.RequestRef) (nonWork : ∀ id, req ≠ .work id)
      (recorded : RuleRunner.RequestRecorded (sample merge n) req) : req = .grant 3 := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | terminal id => exact (recorded rfl).elim
    | parent id => exact (recorded rfl).elim
    | grant id =>
      by_cases same : id = 3
      · simp [same]
      · exfalso; apply recorded
        change put (fun _ => none) 3 (some _) id = none
        simp [put, same]
  apply noSettledSender need step idle noneExpired
  intro req nonWork recorded
  have same := onlyGrant req nonWork recorded
  subst req
  intro fresh
  cases fresh

private theorem noDeliveryOffer (merge : OpaqueMerge.State) (n : Nat) (duty : NativeDuties.Duty) (id : Nat) :
    ¬ DutyDeliveryEnabled (staleAbortTail merge) n duty id := by
  rintro ⟨⟨_, _, _, step, _, active⟩, _⟩
  obtain ⟨_, _, key, _, _, reader, _, read, delivered, _⟩ := step.deliveryExactly
  rw [delivered, NativeDuties.deliver_current] at reader
  obtain ⟨rfl, exactKey⟩ := onlyAttempt merge n id reader.2
  have same : key = root := congrArg Attempt.key exactKey
  subst key
  have accountable := active root (by rw [read]; simp [put])
  rcases accountable with absent | ⟨_, old | missing⟩
  · cases absent
  · change (((sample merge n).native.drain.rows 0).effects (.start, 3)) = some ⟨3, .start, .a2, 2⟩ at old
    have correct : (((sample merge n).native.drain.rows 0).effects (.start, 3)) = some ⟨3, .start, .a2, 0⟩ := by
      exact abortTailOldStartStamp merge n
    cases correct.symm.trans old
  · cases missing.1

/-- Every recurring service selector has been checked against its real
write/transmission guard. No assumption says that an old session must end. -/
theorem staleAbortTailTemporal (merge : OpaqueMerge.State) : Temporal (staleAbortTail merge) := by
  apply temporalOfServices
  · intro part selects need n repeats
    obtain ⟨m, _, label, next, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    have uniform : (staleAbortTail merge).policy m = Original := by simp [Runner.policy]
    rw [uniform] at actual
    exact (noNativeOffer merge m need picked actual).elim
  · intro selects need n repeats
    obtain ⟨m, _, label, next, picked, actual, _⟩ := repeats n (Nat.le_refl _)
    have uniform : (staleAbortTail merge).policy m = Original := by simp [Runner.policy]
    rw [uniform] at actual
    exact (noScopedOffer merge m need picked actual).elim
  · intro part action need n repeats
    obtain ⟨m, _, next, actual, _⟩ := repeats n (Nat.le_refl _)
    exact (noSenderOffer merge m need actual).elim
  · intro duty id n repeats
    obtain ⟨m, _, enabled⟩ := repeats n (Nat.le_refl _)
    exact (noDeliveryOffer merge m duty id enabled).elim
  · intro n; rfl
  · intro n deadline
    refine ⟨n + deadline, Nat.le_add_right .., ?_⟩
    change deadline ≤ n + deadline + 1
    omega
  · intro n episode active _
    cases active

#print axioms staleAbortTailTemporal

end Engine.V7.Contracts.Proofs.R9ADelivery
