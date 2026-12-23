import Engine.Proofs.R9.WakeTicketSettlement

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private inductive SentFailure : TimedFleet.Event → SessionId → (Nat → StartResult) → Prop where
  | timeout (id : SessionId) : SentFailure (.timeout id) id .timedOut
  | refused (id : SessionId) : SentFailure (.runtimeRefused id) id .runtimeRefused

private theorem sentFailureLifts {s t : TimedFleet.State} {owner event id result}
    (label : SentFailure event id result) (edge : TimedFleet.Step s owner event t) :
    owner = .daemon ∧ t.results id = some (result s.now) := by
  cases label <;> cases edge <;> exact ⟨rfl, by simp [put]⟩

private theorem sentFailureRoutes {e : RuleRunner.Event} {event id result} (label : SentFailure event id result)
    (seen : timedEvent e = some event) : e = .fleet event ∨ e = .gap (.fleet event) := by
  cases e <;> try contradiction
  case fleet action => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap routed =>
    cases routed <;> try contradiction
    exact Or.inr (congrArg (fun action => RuleRunner.Event.gap (.fleet action)) (Option.some.inj seen))
  case acceptReady => cases label <;> cases seen
  case recoverReady => cases label <;> cases seen
  case dutyInput duty reader => cases duty <;> cases label <;> cases seen
  case duties e =>
    cases e with
    | delivery duty reader => cases duty <;> cases label <;> cases seen
    | _ => cases label <;> cases seen
  case eligibility =>
    cases label <;> simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem sentFailureRecords {s t : RuleRunner.State} {owner e event id result}
    (label : SentFailure event id result) (seen : timedEvent e = some event)
    (edge : RuleRunner.Step Original s owner e t) :
    owner = .daemon ∧ t.fleet.results id = some (result s.fleet.now) := by
  rcases sentFailureRoutes label seen with rfl | rfl
  · cases edge with
    | fleet => exact sentFailureLifts label (Audit.originalStep (by assumption))
    | admission => cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native actual => exact sentFailureLifts label actual
      | observed actual => cases label <;> cases actual
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
      · exact sentFailureLifts label actual
      · cases label <;> cases obs
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  · cases edge with
    | gap => cases ‹GapControls.Step _ _ _ _ _› with
      | native => exact sentFailureLifts label (by assumption)
    | gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem observedSentFailure (r : Runner Original) (n : Nat) {event id result}
    (label : SentFailure event id result) (seen : Seen r n event) :
    r.owner n = .daemon ∧ (timed (r.state (n + 1))).results id = some (result (timed (r.state n)).now) := by
  change timedEvent (r.event n) = some event at seen
  have actual := r.nativeStepAt n _ rfl (by intro sender impossible; rw [impossible] at seen; cases seen)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at actual
  exact sentFailureRecords label seen actual

/-- A selected sent runtime failure writes its own timestamped result, even
when the mode fence leaves no active native owner for a new launch. -/
theorem selectedWakeFailureRecordsResult (r : Runner Original) (n id : Nat) :
    (Seen r n (.timeout id) → r.owner n = .daemon ∧
      (timed (r.state (n + 1))).results id = some (.timedOut (timed (r.state n)).now)) ∧
    (Seen r n (.runtimeRefused id) → r.owner n = .daemon ∧
      (timed (r.state (n + 1))).results id = some (.runtimeRefused (timed (r.state n)).now)) :=
  ⟨observedSentFailure r n (.timeout id), observedSentFailure r n (.refused id)⟩

/-- At the settlement cut, no branch leaves this exact ticket pending.
The public settlement report therefore names a real exit edge, not a
change to the query or a projected marker. -/
theorem settledStartHasExactExit (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (pending : (timed (r.state n)).pending id ticket)
    (settled : StartSettled r (project r input) n id ticket) : R9A.PendingExit id ticket (r.event n) := by
  apply (R9A.pendingOrExactExit r n id ticket pending).resolve_left
  intro still
  rcases settled with ⟨_, _, _, running⟩ | ⟨disposition, notSent⟩ | ⟨_, ended, _⟩
  · cases congrArg Attempt.phase (Option.some.inj (running.symm.trans still.2.2))
  · rcases disposition with sent | ⟨_, obsolete⟩ | ⟨_, _, _, _, _, ended⟩
    · exact notSent sent
    · cases obsolete.symm.trans still.2.1
    · cases congrArg Attempt.phase (Option.some.inj (ended.symm.trans still.2.2))
  · cases congrArg Attempt.phase (Option.some.inj (ended.symm.trans still.2.2))

/-- The same ticket settles on a real edge, while the same answered-work
record and its source persist through that edge. This does not identify
settlement with delivery or claim that a drain has concluded. -/
theorem pendingWakeSettlesKeepingAnswer (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n id owed ask : Nat)
    (ticket : StartClock) (key : EscalationKey) (record : OwedRecord)
    (pending : (timed (r.state n)).pending id ticket)
    (due : SettlementDue r (project r input) n id ticket)
    (source : (r.state n).native.duties.sources owed = some (.answer ask, key))
    (stored : (world (r.state n)).dispatch.obligations owed = some record) :
    ∃ k ≥ n, (timed (r.state k)).pending id ticket ∧ StartSettled r (project r input) k id ticket ∧
      R9A.PendingExit id ticket (r.event k) ∧
      (r.state (k + 1)).native.duties.sources owed = some (.answer ask, key) ∧
      (world (r.state (k + 1))).dispatch.obligations owed = some record := by
  obtain ⟨k, after, still, settled⟩ :=
    settlementDueHasExactCut r input boot causal service configured n id ticket pending due
  exact ⟨k, after, still, settled, settledStartHasExactExit r input k id ticket still settled,
    wakeAnswerDebtAtSettlement r n k owed ask key record after source stored⟩

#print axioms pendingWakeSettlesKeepingAnswer
#print axioms settledStartHasExactExit
#print axioms selectedWakeFailureRecordsResult

end Engine.V7.Contracts.Proofs.R9
