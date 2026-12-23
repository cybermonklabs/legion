import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

def CanReleaseSlot (s : Fleet.State) (res : Admission.Reservation) : Prop :=
  (∃ why, s.grantReplies res.id = some (.refused why)) ∨
  ∃ row, s.engine.world.dispatch.issues res.key.issue = some row ∧
    (row.key res.key.issue ≠ res.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
      row.row.status = .icebox ∨ row.row.status = .triage)

/-- Only the real admission handlers extend or remove capacity. Allocation
records the exact revision and excludes another reservation of that issue. -/
inductive SlotChange (s t : Fleet.State) : Prop where
  | unchanged (held : t.occupied = s.occupied) (saved : t.grants = s.grants)
      (replies : t.grantReplies = s.grantReplies := by rfl)
  | reserve (res : Admission.Reservation) (row : Issue)
      (current : s.engine.world.dispatch.issues res.key.issue = some row)
      (basis : res.basis = row.row.basis) (key : res.key = row.key res.key.issue)
      (route : Admission.Issue.route row res.route)
      (free : ∀ other ∈ s.occupied, other.key.issue ≠ res.key.issue)
      (fresh : s.grants res.id = none)
      (held : t.occupied = res :: s.occupied)
      (stored : t.grants = put s.grants res.id (some res))
      (replies : t.grantReplies = s.grantReplies)
  | release (res : Admission.Reservation) (held : res ∈ s.occupied) (allowed : CanReleaseSlot s res)
      (changed : t.occupied = s.occupied.filter (fun other => other.key.issue != res.key.issue))
      (saved : t.grants = s.grants)
      (replies : t.grantReplies = s.grantReplies)
  | answer (id : Nat) (res : Admission.Reservation) (reply : Admission.Reply)
      (asked : s.grants id = some res) (route : res.route = .needsGrant)
      (held : t.occupied = s.occupied) (saved : t.grants = s.grants)
      (fresh : s.grantReplies id = none)
      (recorded : t.grantReplies = put s.grantReplies id (some reply))

private theorem fleetSlotChange {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) : SlotChange s t := by
  cases move <;> try exact .unchanged rfl rfl
  case admission =>
    cases ‹Admission.Step _ _ _ _›
    case reserve =>
      expose_names
      exact .reserve ⟨id, x.key i, x.row.basis, route⟩ x eligible.1.1 rfl rfl eligible.2.1 eligible.2.2 fresh rfl rfl rfl
    case release => exact .release _ (by assumption) (by assumption) rfl rfl rfl
    case answer => exact .answer _ _ _ (by assumption) (by assumption) rfl rfl (by assumption) rfl
    all_goals try exact .unchanged rfl rfl
    all_goals expose_names; exact (show False from allowed).elim

private theorem timedSlotChange {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    SlotChange s.fleet t.fleet := fleetSlotChange (TimedFleet.projectsFleet move)

private theorem observationSlotChange {s t : TimedFleet.State} {e} (move : AdmissionControls.DispatchObservation s e t) :
    SlotChange s.fleet t.fleet := by cases move <;> exact .unchanged rfl rfl

private theorem trainSlotChange {flag s t f next p e} (move : NativeFinalization.StepWith flag s f p e t next) :
    SlotChange f.fleet next.fleet := by
  cases move <;> try exact .unchanged rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact .unchanged rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact .unchanged rfl rfl

private theorem readySlotChange {s : TimedFleet.State} {id clock w} :
    SlotChange s.fleet (NativeTiming.acceptReady s id clock w).fleet := by
  unfold NativeTiming.acceptReady
  split <;> exact .unchanged rfl rfl

private theorem finalizedSlotChange {flag s t f next p e} (move : NativeFinalization.StepWith flag s f p e t next)
    (key : EscalationKey) (owe : Nat) : SlotChange f.fleet (NativeDuties.openOwed next key owe).fleet := by
  cases trainSlotChange move with
  | unchanged held saved replies => exact .unchanged held saved replies
  | reserve res row current basis scope route free fresh held stored replies =>
    exact .reserve res row current basis scope route free fresh held stored replies
  | release res held allowed changed saved replies => exact .release res held allowed changed saved replies
  | answer id res reply asked route held saved fresh recorded => exact .answer id res reply asked route held saved fresh recorded

private theorem nativeSlotChange {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    SlotChange (fleet s) (fleet t) := by
  cases move <;> try exact .unchanged rfl rfl
  case fleet => exact timedSlotChange (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedSlotChange (by assumption)
    | exact observationSlotChange (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact timedSlotChange actual
    · exact observationSlotChange observed
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact .unchanged rfl rfl
    case native => exact timedSlotChange (by assumption)
    case retire => exact timedSlotChange (by assumption)
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact .unchanged rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact .unchanged rfl rfl
  case drain =>
    have addressed := ‹NativeDrain.Event.cutoverIssue _ = _›
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | exact .unchanged rfl rfl | cases addressed
    case cancelWorkerReservation =>
      expose_names
      cases successor <;> exact .unchanged rfl rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact .unchanged rfl rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact .unchanged rfl rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact trainSlotChange actual
    · exact .unchanged rfl rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact .unchanged rfl rfl
    case delivery => contradiction
    case finalized => exact finalizedSlotChange (by assumption) _ _
  case finalization => exact trainSlotChange (by assumption)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedSlotChange (Audit.originalStep publish)
    · exact .unchanged rfl rfl

theorem slotChangeAt (r : Runner Original) (n : Nat) : SlotChange (fleet (r.state n)) (fleet (r.state (n+1))) := by
  cases sender : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp sender).2.1]; exact .unchanged rfl rfl
  | none =>
    have actual := r.valid n
    rw [sender] at actual
    exact nativeSlotChange (by simpa only [Runner.policy, ite_self] using actual.1)

#print axioms slotChangeAt

end Engine.V7.Contracts.Proofs.Outbox
