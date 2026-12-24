import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet OpaqueModeDrain

private def disposition (s : NativeDrain.State) (issue id : Nat) : Option Disposition :=
  (s.rows issue).dispositions (.start, id)

private theorem handoverKeepsStartDisposition (s : NativeDrain.State) (f : TimedFleet.State)
    (owner issue id epoch : Nat) (mode : Mode) :
    disposition (s.handoverGrants f owner mode epoch) issue id = disposition s issue id := by
  classical
  by_cases exactIssue : issue = owner
  · subst issue
    have different : ((.start, id) : NativeDrain.Addr) ≠ s.oldGrantAddr f owner id := by
      intro same
      cases congrArg Prod.fst same
    simp [disposition, NativeDrain.State.handoverGrants, NativeDrain.State.setRows, different]
  · simp [disposition, NativeDrain.State.handoverGrants, NativeDrain.State.setRows, exactIssue]

private theorem pendingNativeStepKeepsStartDisposition {s t : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (move : NativeDrain.Step s f p e t g) (id : Nat) (ticket : StartClock)
    (before : f.pending id ticket) (after : g.pending id ticket) :
    disposition t ticket.key.issue id = disposition s ticket.key.issue id := by
  cases move <;> try rfl
  case authorizeStartCancellation =>
    expose_names
    by_cases same : ticket.key.issue = i <;> simp [disposition, NativeDrain.State.setRows, same]
  case cancelStart =>
    expose_names
    by_cases same : id = id_1
    · subst id_1
      have result := after.2.1
      simp [NativeDrain.retireStart, put] at result
    · by_cases issue : ticket.key.issue = i <;>
        simp [disposition, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, issue, same]
  case cancel =>
    expose_names
    by_cases issue : ticket.key.issue = i
    · subst i
      by_cases addr : ((.start, id) : NativeDrain.Addr) = a
      · subst a
        exact (noLiveStart (Or.inl rfl) ticket before rfl).elim
      · simp [disposition, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, addr]
    · simp [disposition, NativeDrain.State.setRows, issue]
  case complete =>
    expose_names
    by_cases issue : ticket.key.issue = i
    · subst i
      by_cases addr : ((.start, id) : NativeDrain.Addr) = a
      · subst a
        have kind : effect.kind = .start := congrArg Prod.fst openRow.2.1
        have sameId : effect.id = id := congrArg Prod.snd openRow.2.1
        obtain ⟨_, _, _, _, _, _, result, _⟩ := settled kind
        rw [sameId, before.2.1] at result
        cases result
      · simp [disposition, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, addr]
    · simp [disposition, NativeDrain.State.setRows, issue]
  case transfer =>
    expose_names
    by_cases issue : ticket.key.issue = i
    · subst i
      by_cases addr : ((.start, id) : NativeDrain.Addr) = a
      · subst a
        exact (noLiveStart (Or.inl rfl) ticket before rfl).elim
      · simp [disposition, NativeDrain.State.setRows, NativeDrain.Rows.dispose, put, addr]
    · simp [disposition, NativeDrain.State.setRows, issue]
  case finishSwitch => exact handoverKeepsStartDisposition _ _ _ _ _ _ _
  case abortSwitch => exact handoverKeepsStartDisposition _ _ _ _ _ _ _

private theorem captureKeepsStartDisposition (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : TimedFleet.Event) (issue id : Nat) :
    disposition (s.captureFleet before e after).drain issue id = disposition s.drain issue id := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapKeepsStartDisposition (s : RuleRunner.NativeState) (before after : TimedFleet.State)
    (e : GapControls.Event) (issue id : Nat) :
    disposition (s.captureGap before e after).drain issue id = disposition s.drain issue id := by
  unfold RuleRunner.NativeState.captureGap
  split <;> first | rfl | (cases e <;> first | rfl | exact captureKeepsStartDisposition _ _ _ _ _ _)

private theorem attachedKeepsStartDisposition (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (owner issue id : Nat) (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) :
    disposition (s.afterAttachedMode f owner next event).drain issue id = disposition s.drain issue id := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split <;> try rfl
  unfold NativeDrain.State.followAttached
  suffices same : disposition (s.drain.switchAttachedGrants f owner next event) issue id = disposition s.drain issue id by
    split <;> exact same
  cases event <;> try rfl
  case finishSwitch => exact handoverKeepsStartDisposition _ _ _ _ _ _ _
  case abortSwitch =>
    unfold NativeDrain.State.switchAttachedGrants
    cases next.phase <;> first | rfl | exact handoverKeepsStartDisposition _ _ _ _ _ _ _

/-- No edge can write the start's disposition while keeping that same
issued ticket pending. Attached conclusions hand over only grant rows. -/
theorem pendingTicketKeepsStartDisposition {rules : Rules} {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step rules s p e t) (id : Nat) (ticket : StartClock)
    (before : s.fleet.pending id ticket) (after : t.fleet.pending id ticket) :
    ((t.native.drain.rows ticket.key.issue).dispositions (.start, id)) =
      ((s.native.drain.rows ticket.key.issue).dispositions (.start, id)) := by
  change disposition t.native.drain ticket.key.issue id = disposition s.native.drain ticket.key.issue id
  cases move <;> first
    | rfl
    | exact captureKeepsStartDisposition _ _ _ _ _ _
    | exact gapKeepsStartDisposition _ _ _ _ _ _
    | exact attachedKeepsStartDisposition _ _ _ _ _ _ _
    | exact pendingNativeStepKeepsStartDisposition (by assumption) id ticket before after
    | (cases ‹RuleRunner.Ingress› <;> rfl)
    | (unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl)

/-- An admission grant handover cannot cover an undisposed start
at the same numeric address. -/
theorem coveredDrainCannotLeaveUndisposedStart {rules : Rules} (r : Runner rules) (n id epoch : Nat)
    (ticket : StartClock) (effect : Effect) (old target : Mode) (abort : Bool)
    (start : ((r.state n).native.drain.rows ticket.key.issue).effects (.start, id) = some effect)
    (undisposed : ((r.state n).native.drain.rows ticket.key.issue).dispositions (.start, id) = none)
    (concluded : CutoverConclusion r n ticket.key.issue epoch old target abort) : False := by
  have covered := concluded.2.2.2.2.1
  rcases covered.2.1 (.start, id) effect start with ⟨d, disposed⟩ | ⟨grant, alias, _⟩
  · cases undisposed.symm.trans disposed
  · cases congrArg Prod.fst alias

#print axioms pendingTicketKeepsStartDisposition
#print axioms coveredDrainCannotLeaveUndisposedStart

end Engine.V7.Contracts.Proofs.R9
