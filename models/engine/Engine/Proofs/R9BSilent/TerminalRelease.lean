import Engine.Proofs.Outbox.GrantHeld
import Engine.Proofs.R9.QuietReplay
import Engine.Proofs.R9.OutboxFrames
import Engine.Proofs.Outbox.IssueBasis

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private abbrev releaseLabel (id : Nat) : TimedFleet.Event := .base (.admission (.release id))

private def releasedFleet (s : Fleet.State) (res : Admission.Reservation) : Fleet.State :=
  s.applyAdmission { s.admission with
    world := { s.engine.world with daemon := { s.engine.world.daemon with
      slots := s.engine.world.daemon.slots.filter (· != res.key.issue) } }
    occupied := s.occupied.filter fun q => q.key.issue != res.key.issue }

private theorem offeredRelease (s : RuleRunner.State) (res : Admission.Reservation)
    (held : res ∈ (fleet s).occupied) (allowed : Outbox.CanReleaseSlot (fleet s) res)
    (quiet : s.native.pendingInput = none) (mode : s.keepsMode s.fleet) (online : R9.ReplayOnline s) :
    ∃ event t, timedEvent event = some (releaseLabel res.id) ∧ RuleRunner.Step Original s .daemon event t ∧
      RuleRunner.NativeUrgency.permits Original s event := by
  let event := releaseLabel res.id
  let result := s.fleet.afterBase (.admission (.release res.id)) (releasedFleet (fleet s) res)
  have lower : Fleet.Step (fleet s) .daemon (.admission (.release res.id)) (releasedFleet (fleet s) res) :=
    .admission _ _ _ _ (.release _ res held allowed) trivial trivial
  have actual : TimedFleet.Step s.fleet .daemon event result := .base _ _ _ _ lower trivial trivial
  have regular : Original.allowsNormal s.native := by simp [RuleRunner.Rules.allowsNormal, quiet]
  have timing : Original.permitsNativeFleet s event result := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨regular, trivial⟩
  have drain : Original.permitsDrainFleet s event result := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible
        cases kind <;> cases impossible
      · rintro _ ⟨kind, _⟩ impossible
        cases kind <;> cases impossible
  have mode' : s.keepsMode result := mode
  cases gap : s.gap with
  | none => exact ⟨.fleet event, _, rfl, .fleet s (.native actual) (RuleRunner.State.keepsModeAtOfKeepsMode mode')
      gap trivial (Or.inl rfl) timing drain, Or.inr (Or.inl regular)⟩
  | some cursor =>
    have routed : GapControls.Step .original (cursor.withFleet s.fleet) .daemon (.fleet event)
        ((cursor.withFleet s.fleet).afterFleet .daemon result) :=
      .native _ actual (Or.inr (online cursor gap)) (Or.inl trivial)
    have gate : Original.permitsNativeGap s (.fleet event) result := by
      unfold RuleRunner.Rules.permitsNativeGap
      split <;> first | trivial | exact timing
    have path : Original.permitsDrainGap s (.fleet event) result := by
      unfold RuleRunner.Rules.permitsDrainGap
      split <;> first | trivial | exact drain
    exact ⟨.gap (.fleet event), _, rfl, .gap s gap routed (RuleRunner.State.keepsModeAtOfKeepsMode mode')
      (Or.inl rfl) gate path, Or.inr (Or.inl regular)⟩

private def ReleaseFrame (s t : Fleet.State) (selected : Nat → Prop) : Prop :=
  (∀ res ∈ s.occupied, res ∈ t.occupied) ∨ ∃ actual : Admission.Reservation,
    actual ∈ s.occupied ∧ t.occupied = s.occupied.filter (fun q => q.key.issue != actual.key.issue) ∧ selected actual.id

private theorem includesSlots {s t : Fleet.State} {selected : Nat → Prop}
    (eq : t.occupied = s.occupied) : ReleaseFrame s t selected :=
  Or.inl (fun _ held => eq.symm ▸ held)

private theorem liftReleaseFrame {s t : Fleet.State} {a b : Nat → Prop}
    (frame : ReleaseFrame s t a) (route : ∀ id, a id → b id) : ReleaseFrame s t b := by
  rcases frame with keeps | ⟨actual, held, filtered, chosen⟩
  · exact Or.inl keeps
  · exact Or.inr ⟨actual, held, filtered, route _ chosen⟩

private theorem fleetReleaseFrame {s t : Fleet.State} {p e} (edge : Fleet.Step s p e t) :
    ReleaseFrame s t (fun id => e = .admission (.release id)) := by
  cases edge <;> try exact includesSlots rfl
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact includesSlots rfl
    case reserve => exact Or.inl (fun _ h => List.mem_cons_of_mem _ h)
    case release => exact Or.inr ⟨_, by assumption, rfl, rfl⟩
    all_goals expose_names; cases allowed

private theorem timedReleaseFrame {s t : TimedFleet.State} {p e} (edge : TimedFleet.Step s p e t) :
    ReleaseFrame s.fleet t.fleet (fun id => e = releaseLabel id) := by
  apply liftReleaseFrame (fleetReleaseFrame (TimedFleet.projectsFleet edge))
  intro id selected
  cases e <;> cases selected <;> rfl

private theorem finalizationPreservesSlots {s t : NativeFinalization.State} {f g p e flag}
    (move : NativeFinalization.StepWith flag s f p e t g) : g.fleet.occupied = f.fleet.occupied := by
  cases move <;> try rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> rfl
  case record => unfold NativeFinalization.recordFleet; split <;> rfl

private theorem typedPreservesSlots {s t : NativeDuties.State} {f g z z' p e}
    (move : NativeDuties.Step s f z p e t g z') : g.fleet.occupied = f.fleet.occupied := by
  cases move <;> try rfl
  case delivery => expose_names; cases duty <;> rfl
  case finalized => expose_names; have unchanged := finalizationPreservesSlots recorded; exact unchanged

private theorem nativeReleaseFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    ReleaseFrame (fleet s) (fleet t) (fun id => timedEvent e = some (releaseLabel id)) := by
  cases step <;> try exact includesSlots rfl
  case fleet =>
    exact liftReleaseFrame (timedReleaseFrame (Audit.originalStep (by assumption))) (fun _ same => by cases same; rfl)
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact liftReleaseFrame (timedReleaseFrame (by assumption)) (fun _ same => by cases same; rfl)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact includesSlots rfl)
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with edge | ⟨_, observation⟩
    · exact liftReleaseFrame (timedReleaseFrame edge) (fun _ same => by cases same; rfl)
    · cases observation <;> exact includesSlots rfl
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact includesSlots rfl |
      exact liftReleaseFrame (timedReleaseFrame (by assumption)) (fun _ same => by cases same <;> rfl)
  case workerClock => expose_names; cases move <;> exact includesSlots rfl
  case workerDueSource => expose_names; cases move <;> exact includesSlots rfl
  case drain =>
    expose_names
    cases move <;> try solve | exact includesSlots rfl | cases identified
    case cancelWorkerReservation => expose_names; cases successor <;> exact includesSlots rfl
  case dutyInput => expose_names; cases move <;> first | exact includesSlots rfl | exact includesSlots (typedPreservesSlots (by assumption))
  case trainInput => expose_names; cases move <;> first | exact includesSlots rfl | exact includesSlots (finalizationPreservesSlots (by assumption))
  case duties => exact includesSlots (typedPreservesSlots (by assumption))
  case finalization => exact includesSlots (finalizationPreservesSlots (by assumption))
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact liftReleaseFrame (timedReleaseFrame (Audit.originalStep publish)) (fun _ impossible => by cases impossible)
    · exact includesSlots rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem releaseFrameAt (r : Runner Original) (n : Nat) :
    ReleaseFrame (fleet (r.state n)) (fleet (r.state (n+1))) (fun id => Seen r n (releaseLabel id)) := by
  cases sender : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp sender).2.1]; exact includesSlots rfl
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) := by
      simpa only [Runner.policy, ite_self] using valid.1
    exact nativeReleaseFrame actual

private theorem concreteFleetRelease {s t : Fleet.State} {p id}
    (move : Fleet.Step s p (.admission (.release id)) t) :
    p = .daemon ∧ ∃ res, res.id = id ∧ res ∈ s.occupied ∧
      t.occupied = s.occupied.filter (fun q => q.key.issue != res.key.issue) := by
  cases move
  cases ‹Admission.Step _ _ _ _›
  exact ⟨rfl, _, rfl, by assumption, rfl⟩

private theorem concreteTimedRelease {s t : TimedFleet.State} {p id}
    (move : TimedFleet.Step s p (releaseLabel id) t) :
    p = .daemon ∧ ∃ res, res.id = id ∧ res ∈ s.fleet.occupied ∧
      t.fleet.occupied = s.fleet.occupied.filter (fun q => q.key.issue != res.key.issue) :=
  concreteFleetRelease (TimedFleet.projectsFleet move)

private theorem releaseRoutes {e : RuleRunner.Event} {id : Nat} (seen : timedEvent e = some (releaseLabel id)) :
    e = .fleet (releaseLabel id) ∨ e = .gap (.fleet (releaseLabel id)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases seen
    | _ => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  all_goals cases seen

private theorem actualTimedRelease {s t : RuleRunner.State} {p e id}
    (step : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (releaseLabel id)) :
    TimedFleet.Step s.fleet p (releaseLabel id) t.fleet := by
  rcases releaseRoutes seen with rfl | rfl
  · cases step with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | assumption |
        (cases ‹AdmissionControls.DispatchObservation _ _ _›) | (expose_names; cases mutant)
    | parent =>
      rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observation⟩
      · exact actual
      · cases observation
  · cases step
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

/-- Service cannot leave an exact terminal reservation held forever, even
if its daemon replay cursor repeatedly loses the connection. -/
theorem terminalReservationCannotStayHeld (r : Runner Original) (n : Nat) (res : Admission.Reservation)
    (limits : Limits) (daemon : DaemonService r) (envoy : EnvoyService r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (eligible : ∀ k ≥ n, Outbox.CanReleaseSlot (fleet (r.state k)) res)
    (held : ∀ k ≥ n, res ∈ (fleet (r.state k)).occupied) :
    ∃ k ≥ n, r.owner k = .daemon ∧ Seen r k (releaseLabel res.id) := by
  apply daemon.1 (releaseLabel res.id) trivial n
  intro j lower
  obtain ⟨k, later, quiet, connected⟩ := R9.nextQuietReplaySample r limits envoy configured n j lower mode
  have after := Nat.le_trans lower later
  obtain ⟨event, t, selected, edge, urgency⟩ := offeredRelease (r.state k) res (held k after) (eligible k after)
    quiet (R9.modeFramePersists r n mode k after) connected
  have pinned : r.policy k = Original := by simp [Runner.policy]
  exact ⟨k, later, event, t, selected, pinned.symm ▸ edge, pinned.symm ▸ urgency⟩


/-- Once the run epoch advances, fair daemon service removes the exact old
reservation; selection of a different slot cannot count as its release. -/
theorem releaseAfterRunEpochAdvances (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (row : Issue) (limits : Limits)
    (daemon : DaemonService r) (envoy : EnvoyService r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (held : res ∈ (fleet (r.state n)).occupied)
    (found : (world (r.state n)).dispatch.issues res.key.issue = some row)
    (retired : res.key.epoch < row.row.basis.epoch) :
    ∃ k ≥ n, r.owner k = .daemon ∧ Seen r k (releaseLabel res.id) ∧
      res ∈ (fleet (r.state k)).occupied ∧ res ∉ (fleet (r.state (k+1))).occupied ∧
      ¬ Working (r.state (k+1)) res.key := by
  have released : ∃ k ≥ n, Seen r k (releaseLabel res.id) := by
    classical
    apply Classical.byContradiction
    intro never
    have always : ∀ k ≥ n, res ∈ (fleet (r.state k)).occupied := by
      intro k after
      obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le after
      clear after
      induction offset with
      | zero => exact held
      | succ j old =>
        rcases releaseFrameAt r (n+j) with keeps | ⟨actual, reserved, filters, selected⟩
        · exact keeps res old
        · by_cases same : res.key.issue = actual.key.issue
          · have equal := Outbox.occupiedReservationsAgree r boot (n+j) res actual old reserved same
            subst actual
            exact (never ⟨n+j, Nat.le_add_right .., selected⟩).elim
          · change res ∈ (fleet (r.state (n+j+1))).occupied
            rw [filters]
            exact List.mem_filter.mpr ⟨old, by simp [same]⟩
    have obsolete (k : Nat) (later : n ≤ k) : Outbox.CanReleaseSlot (fleet (r.state k)) res := by
      obtain ⟨next, known, order⟩ := Outbox.issueRunEpochAdvances r n res.key.issue row found k later
      refine Or.inr ⟨next, known, Or.inl ?_⟩
      intro same
      have epochEq := congrArg EscalationKey.epoch same
      change next.row.basis.epoch = res.key.epoch at epochEq
      omega
    obtain ⟨k, later, _, chosen⟩ := terminalReservationCannotStayHeld r n res limits daemon envoy
      configured mode obsolete always
    exact never ⟨k, later, chosen⟩
  obtain ⟨k, after, selected⟩ := released
  have actual := r.nativeStepAt k (r.event k) rfl (by
    intro a wrong
    change timedEvent (r.event k) = _ at selected
    rw [wrong] at selected
    cases selected)
  have pinned : r.policy k = Original := by simp [Runner.policy]
  rw [pinned] at actual
  obtain ⟨owner, actual, sameId, atCut, filters⟩ := concreteTimedRelease (actualTimedRelease actual selected)
  have original := Outbox.heldReservationHasCanonicalGrant r boot n res held
  have saved := (R9.canonicalRequestsPersist r n).1 res.id res original k after
  have agrees := Outbox.heldReservationHasCanonicalGrant r boot k actual atCut
  rw [sameId] at agrees
  have equal := Option.some.inj (agrees.symm.trans saved)
  subst actual
  have noSlot : ∀ q ∈ (fleet (r.state (k+1))).occupied, q.key ≠ res.key := by
    intro q member same
    change q ∈ (r.state (k+1)).fleet.fleet.occupied at member
    rw [filters] at member
    have distinct := (List.mem_filter.mp member).2
    simp [same] at distinct
  refine ⟨k, after, owner, selected, atCut, fun found => noSlot res found rfl, ?_⟩
  intro working
  rcases working with ⟨q, member, same, _⟩ | ⟨q, member, same, _⟩ <;> exact noSlot q member same

#print axioms releaseAfterRunEpochAdvances
#print axioms terminalReservationCannotStayHeld

end Engine.V7.Contracts.Proofs.R9BSilent
