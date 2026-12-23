import Engine.Proofs.R9.TerminalEnable
import Engine.Proofs.R9.TypedTerminalStamp
import Engine.Proofs.R9.AttachedTerminalWindow
import Engine.Proofs.R9.ModeEpoch

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private def ModeFields (s t : TimedFleet.State) : Prop :=
  ∀ i x, (NativeDrain.world s).dispatch.issues i = some x →
    ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless

private theorem sameIssueTableModeFields {f t : TimedFleet.State}
    (eq : (NativeDrain.world t).dispatch.issues = (NativeDrain.world f).dispatch.issues) : ModeFields f t :=
  fun i x stored => ⟨x, (congrFun eq i).trans stored, rfl, rfl⟩

private theorem basisOnlyModeFields {f t : TimedFleet.State} {i : IssueId} {x : Issue} {basis : CloseBasis}
    (known : (NativeDrain.world f).dispatch.issues i = some x)
    (changed : (NativeDrain.world t).dispatch.issues =
      put (NativeDrain.world f).dispatch.issues i (some { x with closeBasis := basis })) : ModeFields f t := by
  intro j row before
  rw [changed]
  by_cases same : j = i
  · subst j
    have eq := Option.some.inj (known.symm.trans before)
    subst row
    exact ⟨{ x with closeBasis := basis }, by simp [put], rfl, rfl⟩
  · exact ⟨row, by simpa [put, same] using before, rfl, rfl⟩

private theorem finalizationModeFields {allow} {s next : NativeFinalization.State} {f t p e}
    (move : NativeFinalization.StepWith allow s f p e next t) : ModeFields f t := by
  cases move <;> try exact sameIssueTableModeFields rfl
  case select =>
    expose_names
    exact basisOnlyModeFields (x := x) found rfl
  case approve =>
    expose_names
    exact basisOnlyModeFields (x := x) found rfl
  case observeOpen =>
    expose_names
    unfold NativeFinalization.observeOpenFleet
    split
    · exact basisOnlyModeFields (x := x) found rfl
    · exact sameIssueTableModeFields rfl
  case record =>
    expose_names
    unfold NativeFinalization.recordFleet
    split
    · exact basisOnlyModeFields (x := x) found rfl
    · exact sameIssueTableModeFields rfl

private theorem dutyModeFields {s next : NativeDuties.State} {z z' : NativeFinalization.State} {f t p e}
    (move : NativeDuties.Step s f z p e next t z') : ModeFields f t := by
  cases move <;> try exact sameIssueTableModeFields rfl
  case delivery =>
    expose_names
    cases duty <;> exact sameIssueTableModeFields rfl
  case check =>
    expose_names
    exact basisOnlyModeFields (x := x) found rfl
  case finalized =>
    expose_names
    have frame := finalizationModeFields recorded
    exact fun i x stored => frame i x stored

private theorem trainIntakeModeFields {s next : NativeFinalization.State} {f t p e}
    (move : NativeFinalization.Intake s f p e next t) : ModeFields f t := by
  cases move <;> first | exact sameIssueTableModeFields rfl | exact finalizationModeFields (by assumption)

private theorem dutyIntakeModeFields {drop} {s next : NativeDuties.State} {z z' : NativeFinalization.State}
    {f t p duty attempt} (move : NativeDuties.DutyIntake drop s f z p duty attempt next t z') : ModeFields f t := by
  cases move <;> first | exact sameIssueTableModeFields rfl | exact dutyModeFields (by assumption)

private theorem workerModeFields {limits spent sourceFor workers next f t p e}
    (move : NativeWorker.Step limits spent sourceFor workers f p e next t) : ModeFields f t := by
  cases move <;> exact sameIssueTableModeFields rfl

/-- Unlike a boot of the same process, fencing the issue legitimately ends
this window. The caller tracks the actual issue epoch rather than assuming
that a request stays eligible after a fence. -/
private theorem sameEpochStepWindow {rules : Rules} {s t : RuleRunner.State} {p e i limits}
    (move : RuleRunner.Step rules s p e t) (configured : s.native.limits = some limits)
    (address : NativeDrain.Addr) (mode : OpaqueModeDrain.Mode)
    (notGrant : ∀ generation, address.1 ≠ .admissionGrant generation)
    (active : (s.native.drain.ledger s.fleet i).phase = .active mode)
    {x y : Issue} (known : (world s).dispatch.issues i = some x)
    (stored : (world t).dispatch.issues i = some y) (sameEpoch : y.modeEpoch = x.modeEpoch) :
    SameTerminalWindow s.native.drain t.native.drain s.fleet t.fleet i address ∧
      NativeDrain.issueMode y = NativeDrain.issueMode x := by
  have ordinary (fields : ModeFields s.fleet t.fleet)
      (control : t.native.drain.control i = s.native.drain.control i)
      (disposition : (t.native.drain.rows i).dispositions address = (s.native.drain.rows i).dispositions address) :
      SameTerminalWindow s.native.drain t.native.drain s.fleet t.fleet i address ∧
        NativeDrain.issueMode y = NativeDrain.issueMode x := by
    obtain ⟨row, found, epoch, stepless⟩ := fields i x known
    have eq := Option.some.inj (stored.symm.trans found)
    subst y
    have modeEq : NativeDrain.issueMode row = NativeDrain.issueMode x := by simp only [NativeDrain.issueMode, stepless]
    exact ⟨ordinaryWindow address known found epoch modeEq control disposition, modeEq⟩
  by_cases fleetEvent : ∃ label, e.capturedFleet = some label
  · obtain ⟨label, seen⟩ := fleetEvent
    obtain ⟨guard, after, _⟩ := move.captureEdge (by simp [configured]) seen
    exact ordinary guard.1 (by rw [after]; rfl) (by rw [after]; rfl)
  cases move <;> try solve
  | exact ordinary (sameIssueTableModeFields rfl) rfl rfl
  | exact (fleetEvent ⟨_, rfl⟩).elim
  case workerDueSource =>
    expose_names
    cases move <;> exact ordinary (sameIssueTableModeFields rfl) rfl rfl
  case trainInput =>
    expose_names
    exact ordinary (trainIntakeModeFields move) rfl rfl
  case dutyInput =>
    expose_names
    exact ordinary (dutyIntakeModeFields move) rfl rfl
  case duties =>
    expose_names
    exact ordinary (dutyModeFields move) rfl rfl
  case finalization =>
    expose_names
    exact ordinary (finalizationModeFields move) rfl rfl
  case creditWrongDelivery =>
    expose_names
    have original := dutyModeFields move
    have credit : ModeFields fleet (NativeFinalization.withDelivery fleet key issue (some .landedProtected)) :=
      basisOnlyModeFields (x := issue) found rfl
    refine ordinary (fun j old known => ?_) rfl rfl
    obtain ⟨mid, seen, firstEpoch, firstMode⟩ := original j old known
    obtain ⟨row, saved, nextEpoch, nextMode⟩ := credit j mid seen
    exact ⟨row, saved, nextEpoch.trans firstEpoch, nextMode.trans firstMode⟩
  case workerClock =>
    expose_names
    refine ordinary (fun j old saved => ?_) rfl rfl
    obtain ⟨row, found, epoch, stepless⟩ := workerModeFields move j old saved
    exact ⟨row, (congrFun (afterWorkerClockIssueRows rules next event) j).trans found, epoch, stepless⟩
  case ingress =>
    expose_names
    cases event <;> exact ordinary (sameIssueTableModeFields rfl) rfl rfl
  case releaseEndInput =>
    expose_names
    have drainFrame : (s.native.recordReleaseEnd s.fleet.fleet.release episode).drain = s.native.drain := by
      unfold RuleRunner.NativeState.recordReleaseEnd
      split <;> rfl
    exact ordinary (sameIssueTableModeFields rfl)
      (congrArg (fun d : NativeDrain.State => d.control i) drainFrame)
      (congrArg (fun d : NativeDrain.State => (d.rows i).dispositions address) drainFrame)
  case mode =>
    expose_names
    exact attachedKeepsTerminalWindow (.mode s move bound observes drain) configured bound address mode
      notGrant active known stored sameEpoch
  case drain =>
    expose_names
    by_cases thisOne : i = issue
    · subst i
      exact nativeOwnerKeepsActiveWindow move identified address mode active known stored sameEpoch
    · obtain ⟨ledger, rowEq⟩ := nativeCutoverFramesOtherIssue move identified thisOne
      have found := rowEq.trans known
      have eq := Option.some.inj (stored.symm.trans found)
      subst y
      exact ⟨⟨congrArg (fun l : NativeDrain.Ledger => l.phase) ledger,
        congrArg (fun l : NativeDrain.Ledger => l.epoch) ledger,
        congrArg (fun l : NativeDrain.Ledger => l.dispositions address) ledger⟩, rfl⟩
  case gap =>
    expose_names
    cases move <;> try solve
    | exact (fleetEvent ⟨_, rfl⟩).elim
    | refine ordinary (sameIssueTableModeFields rfl) ?_ ?_ <;>
        simp [RuleRunner.NativeState.captureGap, configured, RuleRunner.NativeState.afterFleet]
    case retire =>
      have unchanged := TimedFleet.writesOnlyOwnedFacts ‹TimedFleet.Step _ .daemon _ _›
        (.core .issue) (by decide : Part.daemon ≠ .dispatch)
      refine ordinary (sameIssueTableModeFields unchanged) ?_ ?_ <;>
        simp [RuleRunner.NativeState.captureGap, configured, RuleRunner.NativeState.afterFleet]

private theorem configuredAt (r : Runner Original) (limits : Limits)
    (initial : (r.state 0).native.limits = some limits) (n : Nat) : (r.state n).native.limits = some limits :=
  (r.configurationIsImmutable n).trans initial

theorem composedWindow {r : Runner Original} {n i : Nat} {limits : Limits}
    (initial : (r.state 0).native.limits = some limits) (address : NativeDrain.Addr) (mode : OpaqueModeDrain.Mode)
    (notGrant : ∀ generation, address.1 ≠ .admissionGrant generation)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) i).phase = .active mode)
    {x y : Issue} (known : (world (r.state n)).dispatch.issues i = some x)
    (stored : (world (r.state (n + 1))).dispatch.issues i = some y) (sameEpoch : y.modeEpoch = x.modeEpoch) :
    SameTerminalWindow (r.state n).native.drain (r.state (n + 1)).native.drain
      (timed (r.state n)) (timed (r.state (n + 1))) i address ∧ NativeDrain.issueMode y = NativeDrain.issueMode x := by
  have valid := r.valid n
  cases tag : r.senderEvent n with
  | none =>
    rw [tag] at valid
    exact sameEpochStepWindow valid.1 (configuredAt r limits initial n) address mode notGrant active known stored sameEpoch
  | some action =>
    have unchanged := ((r.senderMoveAt n action).mp tag).2.1
    rw [unchanged] at stored ⊢
    have equal := Option.some.inj (stored.symm.trans known)
    subst y
    exact ⟨⟨rfl, rfl, rfl⟩, rfl⟩

private theorem terminalReadyMode {req : TerminalRequest} {w : World} (ready : req.ready w) :
    ∃ x, w.dispatch.issues req.key.issue = some x ∧ x.modeEpoch = requestEpoch req := by
  cases req with
  | close key actor mode attempt =>
    obtain ⟨x, found, _, _, _, _, _, epoch, _⟩ := ready
    exact ⟨x, found, epoch.symm⟩
  | stop key actor mode attempt =>
    obtain ⟨x, found, _, _, _, epoch, _⟩ := ready
    exact ⟨x, found, epoch.symm⟩

private theorem visibleFromWindow {r : Runner Original} {n id : Nat} {req : TerminalRequest} {effect : OpaqueModeDrain.Effect}
    {row : Issue} (seen : (world (r.state n)).dispatch.issues req.key.issue = some row)
    (epoch : row.modeEpoch = effect.epoch) (mode : NativeDrain.issueMode row = effect.mode)
    (active : ((r.state n).native.drain.ledger (timed (r.state n)) req.key.issue).phase = .active effect.mode)
    (nativeEpoch : ((r.state n).native.drain.ledger (timed (r.state n)) req.key.issue).epoch = effect.epoch)
    (queued : ((r.state n).native.drain.rows req.key.issue).effects (.terminalRequest, id) = some effect)
    (receipt : ((r.state n).native.drain.rows req.key.issue).receipts (.terminalRequest, id) = none)
    (disposition : ((r.state n).native.drain.rows req.key.issue).dispositions (.terminalRequest, id) = none) :
    ParkedTerminalStamp (r.state n) id req :=
  ⟨effect, row, queued, seen, active, nativeEpoch, epoch, mode, receipt, disposition⟩

/-- The exact typed stamp of any still-ready pending terminal request survives
its whole originating mode epoch. Later phases cannot appropriate that stamp,
and a request without its matching committed answer has no receipt. -/
theorem pendingReadyTerminalKeepsStamp (r : Runner Original) (boot : Boots r) (limits : Limits)
    (initial : (r.state 0).native.limits = some limits) (n id : Nat) (req : TerminalRequest)
    (sent : (fleet (r.state n)).finalRequests id = some req) (pending : (fleet (r.state n)).finalReplies id = none)
    (ready : req.ready (world (r.state n))) : ParkedTerminalStamp (r.state n) id req := by
  have configured (m : Nat) : (r.state m).native.limits.isSome = true := by rw [configuredAt r limits initial m]; rfl
  obtain ⟨author, earlier, submitted, written⟩ := terminalRequestHasActualOrigin r boot n id req sent
  obtain ⟨payload, x, effect, _, saved, _, found, stamp, empty, queued, active⟩ :=
    terminalStampOnSubmission r author id (configured author) submitted
  have exactRequest := Option.some.inj (saved.symm.trans written)
  subst payload
  obtain ⟨nowRow, nowSeen, nowEpoch⟩ := terminalReadyMode ready
  have nowStamp : nowRow.modeEpoch = effect.epoch := by rw [stamp]; exact nowEpoch
  have noDisposition := (nativeRowsHaveProvenance r boot author req.key.issue (.terminalRequest, id) empty).2
  have rowAt (m : Nat) (issued : author ≤ m) (byNow : m ≤ n) :
      ∃ row, (world (r.state m)).dispatch.issues req.key.issue = some row ∧ row.modeEpoch = effect.epoch := by
    obtain ⟨row, stored, lower⟩ := issueModeEpochNeverBackwards r limits initial author req.key.issue x found m issued
    obtain ⟨rowNow, storedNow, upper⟩ := issueModeEpochNeverBackwards r limits initial m req.key.issue row stored n byNow
    have sameRow := Option.some.inj (storedNow.symm.trans nowSeen)
    subst rowNow
    refine ⟨row, stored, Nat.le_antisymm ?_ ?_⟩
    · exact Nat.le_trans upper (Nat.le_of_eq nowStamp)
    · exact Nat.le_trans (Nat.le_of_eq active.2.2.2.1.symm) lower
  have lifetime (k : Nat) (byNow : author + k ≤ n) :
      ∃ row, (world (r.state (author + k))).dispatch.issues req.key.issue = some row ∧
      row.modeEpoch = effect.epoch ∧ NativeDrain.issueMode row = effect.mode ∧
      ((r.state (author + k)).native.drain.ledger (timed (r.state (author + k))) req.key.issue).phase = .active effect.mode ∧
      ((r.state (author + k)).native.drain.ledger (timed (r.state (author + k))) req.key.issue).epoch = effect.epoch ∧
      ((r.state (author + k)).native.drain.rows req.key.issue).dispositions (.terminalRequest, id) = none := by
    induction k with
    | zero => exact ⟨x, found, active.2.2.2.1, active.2.2.2.2, active.2.1, active.2.2.1, noDisposition⟩
    | succ k prior =>
      obtain ⟨old, oldSeen, oldEpoch, oldMode, oldPhase, ledgerEpoch, oldDisposition⟩ := prior (by omega)
      obtain ⟨row, stored, epoch⟩ := rowAt (author + k + 1) (by omega) byNow
      obtain ⟨⟨phaseSame, epochSame, dispositionSame⟩, modeSame⟩ :=
        composedWindow initial (.terminalRequest, id) effect.mode (by intro _ h; cases h)
          oldPhase oldSeen stored (epoch.trans oldEpoch.symm)
      exact ⟨row, stored, epoch, modeSame.trans oldMode, phaseSame.trans oldPhase,
        epochSame.trans ledgerEpoch, dispositionSame.trans oldDisposition⟩
  have windowAtNow : ∃ row, (world (r.state n)).dispatch.issues req.key.issue = some row ∧
      row.modeEpoch = effect.epoch ∧ NativeDrain.issueMode row = effect.mode ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) req.key.issue).phase = .active effect.mode ∧
      ((r.state n).native.drain.ledger (timed (r.state n)) req.key.issue).epoch = effect.epoch ∧
      ((r.state n).native.drain.rows req.key.issue).dispositions (.terminalRequest, id) = none := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_lt earlier)
    exact lifetime k (Nat.le_refl _)
  obtain ⟨row, seen, epoch, mode, phase, ledgerEpoch, disposition⟩ := windowAtNow
  exact visibleFromWindow seen epoch mode phase ledgerEpoch
    (queuedEffectPersists r (author + 1) req.key.issue (.terminalRequest, id) effect queued n (Nat.succ_le_of_lt earlier))
    (pendingTerminalHasNoNativeReceipt r boot configured n id req sent pending) disposition

#print axioms composedWindow
#print axioms pendingReadyTerminalKeepsStamp

end Engine.V7.Contracts.Proofs.R9
