import Engine.Proofs.R12a.StartFork
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.StartFork

open Engine.V6 TimedFleet FairContinuation ReadyClose

private abbrev policy (bad : Bool) : Rules := if bad then fault else Original

private noncomputable abbrev frame (m : OpaqueMerge.State) (bad : Bool) (clock : Nat) : RuleRunner.State :=
  if bad then idleAt m clock else StopContinuation.clockSample (startReleased m) clock

private noncomputable def bareEnding (m : OpaqueMerge.State) (bad : Bool) : Runner (policy bad) :=
  match bad with
  | false => recoveringTail m
  | true => missedTail m

private noncomputable def rememberedFrame (m : OpaqueMerge.State) (bad : Bool) (clock : Nat)
    (snapshot : Option Fleet.State) : RuleRunner.State :=
  let s := frame m bad clock
  { s with fleet := { s.fleet with recoverySnapshot := snapshot } }

private noncomputable def ending (m : OpaqueMerge.State) (bad : Bool)
    (snapshot : Option Fleet.State) : Runner (policy bad) :=
  match snapshot with
  | none => bareEnding m bad
  | some saved =>
    let tail := bareEnding m bad
    { state := fun n => retainRecovery (tail.state n) saved
      owner := tail.owner
      event := tail.event
      sender := tail.sender
      senderEvent := tail.senderEvent
      valid := fun n => by
        have old : ComposedStep (policy bad) (tail.state n) (tail.sender n) (tail.owner n)
            (tail.event n) (tail.senderEvent n) (tail.state (n + 1)) (tail.sender (n + 1)) := by
          cases bad <;> exact tail.valid n
        refine retainRecoveryComposed ?_ ?_ ?_ old (fun _ => ?_) saved
        · cases bad
          · exact Or.inl rfl
          · exact Or.inr rfl
        · cases bad <;> rfl
        · cases bad <;> rfl
        · cases bad
          · trivial
          · change GrantRecoveryEvent (startRoundLabel n)
            unfold startRoundLabel
            split <;> trivial }

private def clockAt (bad : Bool) (n : Nat) : Nat := if bad then 4 + n / 2 else n

private theorem ended {m : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {a : Attempt}
    (found : (world (frame m bad clock)).daemon.attempts id = some a) : a.phase = .ended := by
  cases bad
  · exact releasedAttemptsEnded m found
  · cases found

private theorem noPending {m : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {ticket : StartClock}
    (pending : (frame m bad clock).fleet.pending id ticket) : False := by
  have phase := ended (m := m) (bad := bad) (clock := clock) pending.2.2
  cases phase

private theorem noWorker {m : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {k : EscalationKey}
    (found : (world (frame m bad clock)).daemon.attempts id = some ⟨k, .worker, .running⟩) : False := by
  have phase := ended (m := m) (bad := bad) (clock := clock) found
  cases phase

private theorem slotKey {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {k : EscalationKey}
    (slot : (fleet (frame m bad clock)).hasAdmittedSlot k) : bad = true ∧ k = key := by
  obtain ⟨res, held, same, _⟩ := slot
  cases bad
  · exact (List.not_mem_nil held).elim
  · have chosen : res = startSlot := List.mem_singleton.mp held
    subst res
    exact ⟨rfl, same.symm⟩

private theorem noParent {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {duty : ParentDutyKey}
    (current : duty.current (world (frame m bad clock))) : False := by
  have found := current.1
  cases bad <;> change put (fun _ => none) 0 (none : Option IssueId) duty.child.issue = _ at found
  all_goals by_cases same : duty.child.issue = 0 <;> simp [put, same] at found

private theorem noGrant {m : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {res : Admission.Reservation}
    (stored : (fleet (frame m bad clock)).grants id = some res)
    (unanswered : (fleet (frame m bad clock)).grantReplies id = none) : False := by
  cases bad <;> change (if id = 3 then some startSlot else none) = some res at stored
  all_goals
    split at stored
    · rename_i same; subst id; cases unanswered
    · cases stored

private theorem noTerminal {m : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {req : TerminalRequest}
    (stored : (fleet (frame m bad clock)).finalRequests id = some req)
    (unanswered : (fleet (frame m bad clock)).finalReplies id = none) : False := by
  cases bad
  · change (if id = 2 then some architectStop else none) = some req at stored
    split at stored
    · rename_i same; subst id; cases unanswered
    · cases stored
  · cases stored

private theorem noRelease {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {r : Admission.Reservation}
    (held : r ∈ (fleet (frame m bad clock)).admission.occupied)
    (reason : let a := (fleet (frame m bad clock)).admission
      (∃ why, a.replies r.id = some (.refused why)) ∨ ∃ x, a.world.dispatch.issues r.key.issue = some x ∧
        (x.key r.key.issue ≠ r.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage)) : False := by
  cases bad
  · exact List.not_mem_nil held
  · have same : r = startSlot := List.mem_singleton.mp held
    subst r
    rcases reason with ⟨_, declined⟩ | ⟨row, found, changed | done | backlog | icebox | triage⟩
    · cases declined
    all_goals
      have equal : issue = row := Option.some.inj found
      subst row
      first | exact changed rfl | contradiction

private theorem noReadyWork {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {d : DispatchDuty}
    (ready : d.effect.ready (world (frame m bad clock))) : False := by
  cases d
  case deliver => obtain ⟨_, _, reported, _⟩ := ready; cases bad <;> cases reported
  case commit => obtain ⟨_, _, _, _, _, _, authored, _⟩ := ready; cases bad <;> cases authored

private theorem noCandidate {m : OpaqueMerge.State} {clock i : Nat} {x : Issue} {route : Admission.Route}
    (candidate : (fleet (frame m false clock)).admission.candidate i x route) : False := by
  have found := candidate.1.1
  have stale := candidate.1.2.2
  by_cases root : i = 0
  · subst i
    cases Option.some.inj found
    cases stale
  · change (if i = 0 then some RuleRunner.grantLaunchVerdict.eligibility else none) = some _ at stale
    simp [root] at stale

private theorem noBase {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {p e t}
    (step : Fleet.Step (fleet (frame m bad clock)) p e t) (needed : CloseBaseNeed e) : False := by
  cases step
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact needed
    all_goals first
    | exact noParent (m := m) (bad := bad) (clock := clock) (by assumption)
    | (cases ‹Move _ _ _ _› <;> first | exact needed | (cases bad <;> contradiction))
    | (cases bad <;> contradiction)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact needed
    case reserve =>
      cases bad
      · exact noCandidate (m := m) (clock := clock) (by assumption)
      · exact (Nat.lt_irrefl 1) (by assumption)
    case answer => exact noGrant (m := m) (bad := bad) (clock := clock) (by assumption) (by assumption)
    case release => exact noRelease (m := m) (bad := bad) (clock := clock) (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact needed
    case enqueue => exact noReadyWork (m := m) (bad := bad) (clock := clock) (by assumption)
    all_goals cases bad <;> contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact needed
    | exact noTerminal (m := m) (bad := bad) (clock := clock) (by assumption) (by assumption)
  all_goals exact needed

private theorem onlyTimedStart {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {snapshot : Option Fleet.State}
    {p e t} (move : TimedFleet.Step (rememberedFrame m bad clock snapshot).fleet p e t) (needed : CloseTimedNeed e) :
    bad = true ∧ ∃ id, e = .start key id := by
  cases move <;> try exact needed.elim
  case base => exact (noBase (by assumption) needed).elim
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    have gate := ‹Fleet.State.engineGate _ (.retryArchitect _ _)›
    obtain ⟨isMissed, same⟩ := slotKey (m := m) (bad := bad) (clock := clock) gate.2
    exact ⟨isMissed, _, by rw [same]⟩
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    cases ‹Engine.V7.Step _ _ _ _›
    cases bad <;> contradiction
  case send => exact (noPending (by assumption)).elim
  case timeout => exact (noPending (by assumption)).elim
  case retire => exact (noPending (by assumption)).elim
  case finishRelease => cases ‹Fleet.Step _ _ _ _›; cases bad <;> contradiction

private theorem onlyObservedStart {m : OpaqueMerge.State} {bad : Bool} {clock : Nat}
    {snapshot : Option Fleet.State} {p e t label}
    (step : RuleRunner.Step (policy bad) (rememberedFrame m bad clock snapshot) p e t)
    (seen : timedEvent e = some label) (needed : CloseTimedNeed label) :
    bad = true ∧ ∃ id, label = .start key id := by
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet =>
    subst label
    cases bad
    · exact onlyTimedStart (Audit.originalStep (by assumption)) needed
    · cases ‹Audit.MoveWith _ _ _ _ _› <;> first | exact onlyTimedStart (by assumption) needed | contradiction
  case admission =>
    subst label
    cases bad <;> cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact onlyTimedStart (by assumption) needed
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact needed.elim
  case parent =>
    subst label
    cases bad <;> rcases ParentCapacityControls.originalMoves (by assumption) with move | ⟨_, observed⟩
    all_goals first | exact onlyTimedStart move needed | (cases observed <;> exact needed.elim)
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases bad <;> cases disabled
  case gap => cases bad <;> contradiction
  case acceptReady | recoverReady => subst label; exact needed.elim
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases seen <;> exact needed.elim
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | exact False.elim (by assumption)
    | (try simp at seen) <;> subst label <;> exact needed.elim
  case eligibility => subst label; exact needed.elim

private def fallbackLedger (s : RuleRunner.State) (i : IssueId) : NativeDrain.Control :=
  (((world s).dispatch.issues i).map fun row =>
    ({ phase := .active (NativeDrain.issueMode row), epoch := row.modeEpoch } : NativeDrain.Control)).getD {}

private theorem noDrain {m : OpaqueMerge.State} {bad : Bool} {clock i : Nat} {old next}
    (phase : ((frame m bad clock).native.drain.ledger (frame m bad clock).fleet i).phase = .draining old next) : False := by
  let s := frame m bad clock
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  change ((s.native.drain.control i).getD (fallbackLedger s i)).phase = .draining old next at phase
  rw [blank] at phase
  change (fallbackLedger s i).phase = .draining old next at phase
  unfold fallbackLedger at phase
  cases found : (world s).dispatch.issues i <;> rw [found] at phase <;> cases phase

private theorem noCrash {m : OpaqueMerge.State} {bad : Bool} {clock i : Nat} :
    ((frame m bad clock).native.drain.ledger (frame m bad clock).fleet i).process ≠ .crashed := by
  let s := frame m bad clock
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  change ((s.native.drain.control i).getD (fallbackLedger s i)).process ≠ .crashed
  rw [blank]
  unfold fallbackLedger
  cases (world s).dispatch.issues i <;> intro crashed <;> cases crashed

private theorem noChoice {m : OpaqueMerge.State} {bad : Bool} {clock since : Nat} {k : EscalationKey}
    (candidate : (frame m bad clock).native.choice.candidate k since) : False := by
  cases bad
  · change (NativeChoice.State.capture _ _ (startReleased m).fleet).candidate k since at candidate
    have idle : NativeChoice.idleScope (startReleased m).fleet k := by
      rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
      · exact idle
      · exact ready.1
    have impossible : false = true := (slotKey (m := m) (bad := false) (clock := clock) idle.2.1).1
    cases impossible
  · repeat first
    | exact candidate
    | (rcases candidate with ⟨candidate, _⟩ | ⟨⟨_, _, _, absent⟩, _, _, _⟩ <;> try cases absent)

private theorem noNativeEdge {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {snapshot : Option Fleet.State}
    {p e t} (move : RuleRunner.Step (policy bad) (rememberedFrame m bad clock snapshot) p e t)
    (needed : CloseNativeNeed e) : False := by
  cases move <;> try exact needed
  case openChoice => exact noChoice (by assumption)
  case retireOlder => exact ‹_ ≠ AttemptPhase.ended› (ended (by assumption))
  case replaceSilent =>
    have live := ‹World.currentArchitect _ _ _›
    cases ended (m := m) (bad := bad) (clock := clock) live.2
  case expireQueue => exact noPending (by assumption)
  case applyCarriedWorkerNudge =>
    obtain ⟨_, absent, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    cases bad <;> cases absent
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact needed | exact noWorker (by assumption)
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact noWorker (by assumption)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact needed
    case authorizeStartCancellation => exact noPending (by assumption)
    case cancelStart => exact noPending (by assumption)
    case finishSwitch => exact noDrain (by assumption)
    case abortSwitch => exact noDrain (by assumption)
    case boot => exact noCrash (by assumption)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact needed
    case session => cases bad <;> contradiction
    case finalized => cases ‹NativeFinalization.Step _ _ _ _ _ _›; cases bad <;> contradiction
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact needed
    cases bad <;> contradiction
  all_goals cases bad <;> contradiction

private theorem noScoped {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {snapshot : Option Fleet.State}
    {selects e t} (need : ScopedNeed selects) (selected : selects (rememberedFrame m bad clock snapshot) e)
    (step : RuleRunner.Step (policy bad) (rememberedFrame m bad clock snapshot) .dispatch e t) : False := by
  cases need
  case conclusion =>
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · exact noNativeEdge step trivial
    · exact noNativeEdge step trivial
    · cases bad <;> cases attached
  case nativeDisposition => obtain ⟨⟨_, _, phase⟩, _⟩ := selected; exact noDrain phase
  case attachedDisposition => cases bad <;> cases selected.1
  case dutyDisposition =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, phase, _⟩ := allowed.2.2.2.2
    exact noDrain phase
  case rejectDecision => cases bad <;> cases selected.1.2.1
  case preTicketCancellation =>
    obtain ⟨_, _, enabled⟩ := selected
    obtain ⟨_, _, _, phase⟩ := enabled.1
    exact noDrain phase

private theorem endingFrame (m : OpaqueMerge.State) (bad : Bool) (snapshot : Option Fleet.State) (n : Nat) :
    (ending m bad snapshot).state n = rememberedFrame m bad (clockAt bad n) snapshot := by
  cases bad <;> cases snapshot <;> rfl

private theorem onlyStartServices (m : OpaqueMerge.State) (bad : Bool) (snapshot : Option Fleet.State)
    {p selects} (need : NativeNeed p selects) : Services (ending m bad snapshot) p selects := by
  intro first recurring
  obtain ⟨n, _, e, t, selected, step, _⟩ := recurring first (Nat.le_refl _)
  rw [endingFrame] at selected step
  have actual : RuleRunner.Step (policy bad) (rememberedFrame m bad (clockAt bad n) snapshot) p e t := by
    cases bad <;> cases snapshot <;> exact step
  cases need
  case daemonTimed label handler =>
    obtain ⟨_, _, rfl⟩ := onlyObservedStart actual selected (closeHandler (Or.inl handler))
    exact handler.elim
  case dispatchTimed label handler =>
    obtain ⟨_, _, rfl⟩ := onlyObservedStart actual selected (closeHandler (Or.inr handler))
    exact handler.elim
  case start target =>
    obtain ⟨id, seen⟩ := selected
    obtain ⟨rfl, selectedId, equal⟩ := onlyObservedStart actual seen trivial
    cases equal
    cases snapshot <;> refine ⟨2 * first, by omega, rfl, 3, ?_⟩
    all_goals
      change timedEvent (startRoundLabel (2 * first)) = _
      simp [startRoundLabel, show (2 * first) % 2 = 0 by omega, timedEvent, RuleRunner.Event.capturedFleet]
  case enqueue =>
    obtain ⟨_, seen⟩ := selected
    obtain ⟨_, _, impossible⟩ := onlyObservedStart actual seen trivial
    cases impossible
  case commitAsk =>
    obtain ⟨_, _, impossible⟩ := onlyObservedStart actual selected trivial
    cases impossible
  case reconnect | session | workerSource | finalized | choice =>
    obtain ⟨_, rfl⟩ := selected
    exact (noNativeEdge actual trivial).elim
  all_goals cases selected; exact (noNativeEdge actual trivial).elim

#print axioms onlyStartServices

private def finalSender (bad : Bool) : RuleRunner.SenderState :=
  if bad then finalMissedSender else grantAndStop grantPayload 6

private theorem offersCleared (bad : Bool) (req : RuleRunner.RequestRef) : (finalSender bad).offered req = none := by
  cases bad
  · exact (grantAndStopClear grantPayload req).1
  · by_cases same : req = .grant 3 <;>
      simp [finalSender, finalMissedSender, settleOne, replySettled, replyArrived, replyOffered, put, same]

private theorem repliesSettled {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} (req : RuleRunner.RequestRef)
    (notWork : ∀ id, req ≠ .work id) (recorded : RuleRunner.RequestRecorded (frame m bad clock) req) :
    (finalSender bad).reply req ≠ none := by
  cases req with
  | work id => exact (notWork id rfl).elim
  | parent id => cases bad <;> exact (recorded rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; cases bad <;> intro absent <;> cases absent
    · have noneRecorded : (fleet (frame m bad clock)).grants id = none := by
        cases bad <;> change (if id = 3 then _ else none) = none <;> simp [same]
      exact (recorded noneRecorded).elim
  | terminal id =>
    cases bad
    · by_cases same : id = 2
      · subst id; intro absent; cases absent
      · have noneRecorded : (fleet (frame m false clock)).finalRequests id = none := by
          change (if id = 2 then _ else none) = none
          simp [same]
        exact (recorded noneRecorded).elim
    · exact (recorded rfl).elim

private theorem noSender {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {snapshot : Option Fleet.State}
    {p action next} (step : RuleRunner.SenderStep (rememberedFrame m bad clock snapshot)
      (finalSender bad) p action next) : False := by
  cases step <;> first
  | exact repliesSettled _ (by assumption) (by assumption) (by assumption)
  | (have offered := ‹(finalSender bad).offered _ = some ()›;
     rw [offersCleared] at offered; cases offered)

private theorem noDuty {m : OpaqueMerge.State} {bad : Bool} {clock : Nat} {snapshot : Option Fleet.State}
    {duty attempt next f train}
    (step : NativeDuties.Step (frame m bad clock).native.duties (rememberedFrame m bad clock snapshot).fleet
      (frame m bad clock).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, k, _, _, live, _, _, rfl, _⟩ := step.deliveryExactly
  have found := live.2
  rw [NativeDuties.deliver_current] at found
  have phase := ended (m := m) (bad := bad) (clock := clock) (a := ⟨k, .architect, .running⟩) found
  cases phase

private theorem endingTemporal (merge : OpaqueMerge.State) (bad : Bool) (snapshot : Option Fleet.State) :
    Temporal (ending merge bad snapshot) := by
  apply temporalOfServices (attachment := R9.modeAttachmentFixed (ending merge bad snapshot))
  · exact onlyStartServices merge bad snapshot
  · intro selects need first recurring
    obtain ⟨n, _, e, t, selected, step, _⟩ := recurring first (Nat.le_refl _)
    rw [endingFrame] at selected step
    have actual : RuleRunner.Step (policy bad) (rememberedFrame merge bad (clockAt bad n) snapshot)
        .dispatch e t := by cases bad <;> cases snapshot <;> exact step
    exact (noScoped need selected actual).elim
  · intro p action _ first recurring
    obtain ⟨n, _, t, step, _⟩ := recurring first (Nat.le_refl _)
    have actual : RuleRunner.SenderStep (rememberedFrame merge bad (clockAt bad n) snapshot)
        (finalSender bad) p action t := by cases bad <;> cases snapshot <;> exact step
    exact (noSender actual).elim
  · intro duty attempt first recurring
    obtain ⟨n, _, ⟨next, f, train, step, _⟩, _⟩ := recurring first (Nat.le_refl _)
    rw [endingFrame] at step
    exact (noDuty step).elim
  · intro n deadline
    cases bad <;> cases snapshot
    all_goals first
    | exact ⟨max n deadline, Nat.le_max_left _ _, Nat.le_max_right _ _⟩
    | refine ⟨2 * (n + deadline), by omega, ?_⟩
      change deadline ≤ 4 + (2 * (n + deadline)) / 2
      omega
  · intro n episode active _
    cases bad <;> cases snapshot <;> cases active

theorem recoveringTailTemporal (merge : OpaqueMerge.State) : Temporal (recoveringTail merge) :=
  endingTemporal merge false none

theorem missedTailTemporal (merge : OpaqueMerge.State) : Temporal (missedTail merge) :=
  endingTemporal merge true none

noncomputable def recoveringRebootTail (merge : OpaqueMerge.State) (snapshot : Fleet.State) : Runner Original :=
  ending merge false (some snapshot)

noncomputable def missedRebootTail (merge : OpaqueMerge.State) (snapshot : Fleet.State) : Runner fault :=
  ending merge true (some snapshot)

theorem recoveringRebootTailTemporal (merge : OpaqueMerge.State) (snapshot : Fleet.State) :
    Temporal (recoveringRebootTail merge snapshot) :=
  endingTemporal merge false (some snapshot)

theorem missedRebootTailTemporal (merge : OpaqueMerge.State) (snapshot : Fleet.State) :
    Temporal (missedRebootTail merge snapshot) :=
  endingTemporal merge true (some snapshot)

#print axioms recoveringRebootTail
#print axioms missedRebootTail
#print axioms recoveringRebootTailTemporal
#print axioms missedRebootTailTemporal

#print axioms recoveringTailTemporal
#print axioms missedTailTemporal

theorem recoveringTemporal (merge : OpaqueMerge.State) : Temporal (recoveringRun merge) :=
  (recoveringPrefix merge).temporalJoin (recoveringTail merge) rfl rfl rfl
    (recoveringCarry merge) (recoveringTailTemporal merge)

theorem missedTemporal (merge : OpaqueMerge.State) : Temporal (missedRun merge) :=
  (missedPrefix merge).temporalJoin (missedTail merge) rfl rfl rfl
    (missedCarry merge) (missedTailTemporal merge)

theorem recoveringBoots (merge : OpaqueMerge.State) : Boots (recoveringRun merge) := by
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ absent; cases absent
  · intro _ absent; cases absent

theorem missedBoots (merge : OpaqueMerge.State) : Boots (missedRun merge) := by
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro _ absent; cases absent
  · intro _ absent; cases absent

theorem onlySkippedRecovery : SingleFault fault := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro p listed
  simp only [List.mem_cons, List.not_mem_nil, or_false] at listed
  rcases listed with same | same | same | same | same | same | same | same |
    same | same | same | same | same | same | same <;>
    subst p <;> exact fun mismatch => mismatch rfl

theorem certifiedLaunchOfR9A (original : R9A) : CertifiedOriginal Temporal (fun r b => r9A r b) :=
  fun r input boot causal fair => (original r input boot causal fair).1

#print axioms certifiedLaunchOfR9A

theorem startOwedOfR9A (original : R9A) : r12_01_startOwed := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := recoveringRun merge
  let bad := missedRun merge
  let g := project good recoveringInput
  let b := project bad missedInput
  have bootGood := recoveringBoots merge
  have causalGood := recoveringCausal merge
  have fairGood := recoveringTemporal merge
  have same := recoveringMatched merge
  unfold r12_01_startOwed ExactControl
  exact ⟨onlySkippedRecovery, certifiedLaunchOfR9A original, good, bad, recoveringInput, missedInput, 4, key,
    bootGood, missedBoots merge, causalGood, missedCausal merge, rfl, recoveringMatchedArrivals,
    recoveryCausalArrivals merge, same.1, same.2, fairGood, missedTemporal merge,
    recoveringOffered merge g, missedOffered merge b, recoveringOutcome merge g, missedOutcome merge b,
    (original good recoveringInput bootGood causalGood fairGood).1, missedBreaksR9A merge b⟩

#print axioms recoveringTemporal
#print axioms missedTemporal
#print axioms startOwedOfR9A

end Engine.V7.Contracts.Proofs.R12a.StartFork
