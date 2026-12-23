import Engine.Proofs.R9A.StartOrigin

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private inductive Launch : TimedFleet.Event → Prop where
  | architect (key : EscalationKey) (id : SessionId) : Launch (.start key id)
  | worker (key : EscalationKey) (id : SessionId) : Launch (.worker key id)

private theorem launchRoute {s t : RuleRunner.State} {p event label}
    (move : RuleRunner.Step Original s p event t) (seen : timedEvent event = some label)
    (launch : Launch label) : TimedFleet.Step s.fleet p label t.fleet := by
  cases move <;> simp [timedEvent, RuleRunner.Event.capturedFleet] at seen
  case fleet =>
    subst label
    exact Audit.originalStep (by assumption)
  case admission =>
    subst label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native m => exact m
    | observed observed => cases launch <;> cases observed
    | _ => contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp at seen
    subst label
    assumption
  case parent =>
    subst label
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with m | ⟨_, seen⟩
    · exact m
    · cases launch <;> cases seen
  case acceptReady => subst label; cases launch
  case recoverReady => subst label; cases launch
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at seen
    subst label
    cases launch
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.timedEvent] at seen
    · cases ‹NativeDuties.Duty› <;> simp at seen
      subst label
      cases launch
    all_goals subst label; cases launch
  case eligibility =>
    simp [RuleRunner.EligibilityVerdict.event] at seen
    subst label
    cases launch
  case dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
  all_goals simp [NativeDuties.Event.timedEvent] at seen

private theorem launchAt (r : Runner Original) (n : Nat) (event : TimedFleet.Event)
    (seen : Seen r n event) (launch : Launch event) :
    TimedFleet.Step (timed (r.state n)) (r.owner n) event (timed (r.state (n + 1))) := by
  have actual := r.nativeStepAt n (r.event n) rfl (by
    intro a impossible
    change timedEvent (r.event n) = some event at seen
    rw [impossible] at seen
    cases seen)
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy] at actual
  exact launchRoute actual seen launch

private theorem timedLaunchResults {s t : TimedFleet.State} {p event}
    (launch : Launch event) (edge : TimedFleet.Step s p event t) : t.results = s.results := by
  cases launch <;> cases edge <;> rfl

theorem launchResultsUnchanged (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (label : Seen r n (.start key id) ∨ Seen r n (.worker key id)) :
    (timed (r.state (n+1))).results id = (timed (r.state n)).results id := by
  rcases label with architect | worker
  · exact congrFun (timedLaunchResults (.architect key id) (launchAt r n _ architect (.architect key id))) id
  · exact congrFun (timedLaunchResults (.worker key id) (launchAt r n _ worker (.worker key id))) id

#print axioms launchResultsUnchanged

private theorem architectFields {s t : TimedFleet.State} {p key id}
    (edge : TimedFleet.Step s p (.start key id) t) :
    t.starts id = some ⟨key, .architect, s.now + s.startLimit⟩ ∧ s.fleet.admission.wanted key ∧
    s.fleet.startsOpen ∧ ((s.fleet.engine.retries key).getD {}).nextAt ≤ s.now ∧
    ¬ LiveOrReplacing s.fleet.engine.world key := by
  cases edge
  expose_names
  refine ⟨by simp [put], ?_, ?_, retryDue, unique⟩
  · cases move
    expose_names
    obtain ⟨r, held, same, commit⟩ : s.fleet.hasAdmittedSlot key := gate.2
    cases ‹Engine.V7.Step _ _ (.retryArchitect key id) _›
    expose_names
    exact ⟨_, r, held, same, found, current.symm, active, noWait, commit⟩
  · cases move
    exact (‹s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key›).1

private theorem workerFields {s t : TimedFleet.State} {p key id}
    (edge : TimedFleet.Step s p (.worker key id) t) :
    t.starts id = some ⟨key, .worker, s.now + s.startLimit⟩ ∧ s.fleet.hasAdmittedSlot key ∧
      ∃ req work, s.fleet.engine.world.dispatch.work key.issue req = some work ∧
        req.runEpoch = key.epoch ∧ work.worker = id := by
  cases edge
  expose_names
  refine ⟨by simp [put], ?_, ?_⟩
  · cases move
    exact (‹s.fleet.startsOpen ∧ s.fleet.hasAdmittedSlot key›).2
  · cases move
    cases ‹Engine.V7.Step _ _ (.workerIntent key id) _›
    exact ⟨_, _, by assumption, by assumption, by assumption⟩

/-- A start label identifies the actual new ticket and its architect start
conditions. The mode owner check is separate from the timed-fleet move. -/
theorem architectLaunchWrites (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (seen : Seen r n (.start key id)) :
    (timed (r.state (n + 1))).starts id = some ⟨key, .architect, (timed (r.state n)).now + (timed (r.state n)).startLimit⟩ ∧
    (fleet (r.state n)).admission.wanted key ∧ ¬ LiveOrReplacing (world (r.state n)) key ∧
    (fleet (r.state n)).startsOpen ∧
    ((fleet (r.state n)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state n)).now := by
  obtain ⟨starts, wanted, openGate, retryDue, unique⟩ := architectFields (launchAt r n _ seen (.architect key id))
  exact ⟨starts, wanted, unique, openGate, retryDue⟩

/-- A worker launch is bound to the existing exact work request and held slot. -/
theorem workerLaunchWrites (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (seen : Seen r n (.worker key id)) :
    (timed (r.state (n + 1))).starts id = some ⟨key, .worker, (timed (r.state n)).now + (timed (r.state n)).startLimit⟩ ∧
    (fleet (r.state n)).hasAdmittedSlot key ∧
    ∃ req work, (world (r.state n)).dispatch.work key.issue req = some work ∧
      req.runEpoch = key.epoch ∧ work.worker = id :=
  workerFields (launchAt r n _ seen (.worker key id))

private theorem actualWorkerWrite {s t : TimedFleet.State} {p key id}
    (edge : TimedFleet.Step s p (.worker key id) t) :
    s.starts id = none ∧ t.starts id = some ⟨key, .worker, s.now + s.startLimit⟩ ∧
      t.fleet.engine.world.daemon.attempts id = some ⟨key, .worker, .pending⟩ := by
  cases edge
  refine ⟨by assumption, by simp [put], ?_⟩
  cases ‹Fleet.Step _ _ (.engine (.workerIntent key id)) _›
  cases ‹Engine.V7.Step _ _ (.workerIntent _ _) _›
  simp [put]

private theorem actualArchitectWrite {s t : TimedFleet.State} {p key id}
    (edge : TimedFleet.Step s p (.start key id) t) :
    s.starts id = none ∧ t.starts id = some ⟨key, .architect, s.now + s.startLimit⟩ ∧
      t.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .pending⟩ := by
  cases edge
  refine ⟨by assumption, by simp [put], ?_⟩
  cases ‹Fleet.Step _ _ (.engine (.retryArchitect key id)) _›
  cases ‹Engine.V7.Step _ _ (.retryArchitect _ _) _›
  simp [put]

theorem workerLabelWritesExactTicket (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (seen : Seen r n (.worker key id)) :
    StartWritten r n id ⟨key, .worker, (timed (r.state n)).now + (timed (r.state n)).startLimit⟩ :=
  actualWorkerWrite (launchAt r n _ seen (.worker key id))

theorem architectLabelWritesExactTicket (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (seen : Seen r n (.start key id)) :
    StartWritten r n id ⟨key, .architect, (timed (r.state n)).now + (timed (r.state n)).startLimit⟩ :=
  actualArchitectWrite (launchAt r n _ seen (.architect key id))

#print axioms workerLabelWritesExactTicket
#print axioms architectLabelWritesExactTicket
#print axioms architectLaunchWrites
#print axioms workerLaunchWrites

end Engine.V7.Contracts.Proofs.R9A
