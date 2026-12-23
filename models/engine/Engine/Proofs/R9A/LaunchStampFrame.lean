import Engine.Proofs.R9A.StartOrigin
import Engine.Proofs.R9A.SendOrigin

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def StampSupport (f : TimedFleet.State) (d : NativeDrain.State) : Prop :=
  ∀ i id, (f.starts id = none → (d.rows i).effects (.start, id) = none) ∧
    (f.sent id = none → (d.rows i).effects (.executionGrant, id) = none)

private def StampFrame (f g : TimedFleet.State) (s t : NativeDrain.State) : Prop :=
  (∀ id, g.starts id = none → f.starts id = none) →
  (∀ id, g.sent id = none → f.sent id = none) → StampSupport f s → StampSupport g t

private theorem sameStamps {f g : TimedFleet.State} {s t : NativeDrain.State}
    (start : ∀ i id, (t.rows i).effects (.start, id) = (s.rows i).effects (.start, id))
    (execution : ∀ i id, (t.rows i).effects (.executionGrant, id) = (s.rows i).effects (.executionGrant, id)) :
    StampFrame f g s t := by
  intro carriesStart carriesSent known i id
  exact ⟨fun absent => (start i id).trans ((known i id).1 (carriesStart id absent)),
    fun absent => (execution i id).trans ((known i id).2 (carriesSent id absent))⟩

private theorem noCapturedStart (s : NativeDrain.State) (f g : TimedFleet.State) (e : TimedFleet.Event)
    (i id : Nat) (absent : g.starts id = none) :
    NativeDrain.captureQueue s f g e i (.start, id) = none := by
  cases e <;> try rfl
  case base act =>
    cases act <;> try rfl
    case engine e =>
      cases e <;> first | rfl | cases ‹Engine.V6.Event› <;> rfl
    case admission act => cases act <;> rfl
    case terminal act => cases act <;> rfl
  all_goals
    change (if _ && (g.starts id).any _ then _ else none) = _
    simp [absent]

private theorem noCapturedExecution (s : NativeDrain.State) (f g : TimedFleet.State) (e : TimedFleet.Event)
    (i id : Nat) (absent : g.sent id = none) :
    NativeDrain.captureQueue s f g e i (.executionGrant, id) = none := by
  cases e <;> try rfl
  case base act =>
    cases act <;> try rfl
    case engine e =>
      cases e <;> first | rfl | cases ‹Engine.V6.Event› <;> rfl
    case admission act => cases act <;> rfl
    case terminal act => cases act <;> rfl
  case send target =>
    by_cases same : id = target
    · subst target
      simp only [NativeDrain.captureQueue]
      cases (NativeDrain.world f).daemon.attempts id <;> cases (s.rows i).effects (.start, id) <;> simp [absent]
    · simp [NativeDrain.captureQueue, same]

private theorem capturedStamps {f g : TimedFleet.State} {s : NativeDrain.State} {e : TimedFleet.Event} :
    StampFrame f g s (s.afterFleet f e g) := by
  intro carriesStart carriesSent known i id
  constructor
  · intro absent
    change (NativeDrain.captureQueue s f g e i (.start, id)).orElse _ = none
    rw [noCapturedStart s f g e i id absent]
    exact (known i id).1 (carriesStart id absent)
  · intro absent
    change (NativeDrain.captureQueue s f g e i (.executionGrant, id)).orElse _ = none
    rw [noCapturedExecution s f g e i id absent]
    exact (known i id).2 (carriesSent id absent)

private theorem fleetStamps {f g : TimedFleet.State} {s : RuleRunner.NativeState} {e : TimedFleet.Event} :
    StampFrame f g s.drain (s.captureFleet f e g).drain := by
  unfold RuleRunner.NativeState.captureFleet
  split
  · exact capturedStamps
  · exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl)

private theorem gapStamps {f g : TimedFleet.State} {s : RuleRunner.NativeState} {e : GapControls.Event} :
    StampFrame f g s.drain (s.captureGap f e g).drain := by
  unfold RuleRunner.NativeState.captureGap
  split
  · exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl)
  · cases e <;> first | exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl) | exact fleetStamps

private theorem grantHandoverOtherKind (s : NativeDrain.State) (f : TimedFleet.State) (i generation : Nat)
    (target : OpaqueModeDrain.Mode) (j id : Nat) (kind : OpaqueModeDrain.Kind)
    (different : kind ≠ .admissionGrant generation) :
    ((s.handoverGrants f i target generation).rows j).effects (kind, id) = (s.rows j).effects (kind, id) := by
  by_cases same : j = i <;> simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same, different]

private theorem rowEditStamps {f g : TimedFleet.State} {s : NativeDrain.State} {i : IssueId} {row : NativeDrain.Rows}
    (same : row.effects = (s.rows i).effects) : StampFrame f g s (s.setRows i row) := by
  apply sameStamps <;> intro j id <;> by_cases here : j = i <;> simp [NativeDrain.State.setRows, here, same]

private theorem handoverStamps {f g : TimedFleet.State} {s : NativeDrain.State} {i : IssueId} {generation : Nat}
    {target : OpaqueModeDrain.Mode} {ctrl : NativeDrain.Control} :
    StampFrame f g s ((s.handoverGrants f i target generation).setControl i ctrl) := by
  apply sameStamps <;> intro j id
  · exact grantHandoverOtherKind s f i generation target j id .start (by intro no; cases no)
  · exact grantHandoverOtherKind s f i generation target j id .executionGrant (by intro no; cases no)

private theorem drainStamps {f g : TimedFleet.State} {s t : NativeDrain.State} {p e}
    (step : NativeDrain.Step s f p e t g) : StampFrame f g s t := by
  cases step <;> first
  | exact capturedStamps
  | exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl)
  | exact rowEditStamps rfl
  | exact handoverStamps

private theorem attachedOtherKind (s : NativeDrain.State) (f : TimedFleet.State) (i : IssueId)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (j id : Nat) (kind : OpaqueModeDrain.Kind)
    (different : ∀ generation, kind ≠ .admissionGrant generation) :
    (((s.switchAttachedGrants f i next event).followAttached i next event).rows j).effects (kind, id) =
      (s.rows j).effects (kind, id) := by
  have unchanged : ((s.switchAttachedGrants f i next event).rows j).effects (kind, id) =
      (s.rows j).effects (kind, id) := by
    cases event <;> try rfl
    case finishSwitch => exact grantHandoverOtherKind _ _ _ _ _ _ _ _ (different _)
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases next.phase <;> first | rfl | exact grantHandoverOtherKind _ _ _ _ _ _ _ _ (different _)
  unfold NativeDrain.State.followAttached
  split <;> exact unchanged

private theorem attachedStamps {s : RuleRunner.NativeState} {f : TimedFleet.State} {i : IssueId}
    {next : OpaqueModeDrain.State} {event : OpaqueModeDrain.Event} :
    StampFrame f (RuleRunner.reflectMode f i next) s.drain (s.afterAttachedMode f i next event).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · apply sameStamps <;> intro j id
    · exact attachedOtherKind _ _ _ _ _ j id .start (by intro _ no; cases no)
    · exact attachedOtherKind _ _ _ _ _ j id .executionGrant (by intro _ no; cases no)
  · exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl)

private theorem runnerStamps {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    StampFrame s.fleet t.fleet s.native.drain t.native.drain := by
  cases step <;> first
  | exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl)
  | exact fleetStamps
  | exact gapStamps
  | exact attachedStamps
  | skip
  case drain => exact drainStamps (by assumption)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl)
  case releaseEndInput =>
    unfold RuleRunner.NativeState.recordReleaseEnd
    split <;> exact sameStamps (fun _ _ => rfl) (fun _ _ => rfl)

private theorem bootedStampSupport (r : Runner Original) (boot : Boots r) (n : Nat) :
    StampSupport (timed (r.state n)) (r.state n).native.drain := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
    exact fun _ _ => ⟨fun _ => rfl, fun _ => rfl⟩
  | succ n old =>
    cases tag : r.senderEvent n with
    | some action => rwa [((r.senderMoveAt n action).mp tag).2.1]
    | none =>
      have valid := r.valid n
      rw [tag] at valid
      have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      refine runnerStamps step ?_ ?_ old
      · intro id empty
        cases prior : (timed (r.state n)).starts id with
        | none => rfl
        | some ticket => cases empty.symm.trans (startTicketPersists r n id ticket prior (n+1) (by omega))
      · intro id empty
        cases prior : (timed (r.state n)).sent id with
        | none => rfl
        | some used => cases used; cases empty.symm.trans (sentBitPersists r n id prior (n+1) (by omega))

/-- A native start stamp cannot predate its ticket; its execution stamp
cannot predate the exact runtime send. This includes attached switches. -/
theorem unusedLaunchAddresses (r : Runner Original) (boot : Boots r) (n issue id : Nat) :
    ((timed (r.state n)).starts id = none → ((r.state n).native.drain.rows issue).effects (.start, id) = none) ∧
    ((timed (r.state n)).sent id = none → ((r.state n).native.drain.rows issue).effects (.executionGrant, id) = none) :=
  bootedStampSupport r boot n issue id

#print axioms unusedLaunchAddresses

end Engine.V7.Contracts.Proofs.R9A
