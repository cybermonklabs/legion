import Engine.Proofs.R12b.AdmissionRetention
import Engine.Proofs.R9A.ReleaseService
import Engine.Proofs.R9.OutboxFrames
import Engine.Proofs.R9.OutboxMode

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet
open Engine.V7.Contracts.Proofs

private def releaseEvent (id : Nat) : TimedFleet.Event := .base (.admission (.release id))

private def Releaseable (s : RuleRunner.State) (res : Admission.Reservation) : Prop :=
  (∃ why, (fleet s).grantReplies res.id = some (.refused why)) ∨
    ∃ row, (world s).dispatch.issues res.key.issue = some row ∧
      (row.key res.key.issue ≠ res.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
        row.row.status = .icebox ∨ row.row.status = .triage)

private def afterRelease (s : RuleRunner.State) (res : Admission.Reservation) : TimedFleet.State :=
  let w := { (world s) with daemon := { (world s).daemon with slots := (world s).daemon.slots.filter (· != res.key.issue) } }
  { s.fleet with fleet := { (fleet s) with
    engine := { (fleet s).engine with world := w }
    occupied := (fleet s).occupied.filter (fun item => item.key.issue != res.key.issue) } }

private theorem releaseEnabled (s : RuleRunner.State) (res : Admission.Reservation) {limits : Limits}
    (held : res ∈ (fleet s).occupied) (reason : Releaseable s res)
    (configured : s.native.limits = some limits) (quiet : s.native.pendingInput = none)
    (online : ∀ cursor, s.gap = some cursor → cursor.connected = true) (keeps : s.keepsMode s.fleet) :
    ∃ e t, timedEvent e = some (releaseEvent res.id) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  let f := afterRelease s res
  let e := releaseEvent res.id
  have actual : TimedFleet.Step s.fleet .daemon e f :=
    .base _ _ _ _ (.admission _ _ _ _ (.release _ res held reason) trivial trivial) trivial trivial
  have preserved : s.keepsMode f := fun i on => keeps i on
  have native : Original.permitsNativeFleet s e f := by
    simp [RuleRunner.Rules.permitsNativeFleet, configured, e, releaseEvent, RuleRunner.Rules.allowsNormal, quiet]
  have drain : Original.permitsDrainFleet s e f := by
    simp only [RuleRunner.Rules.permitsDrainFleet, configured]
    refine ⟨fun i row current => ⟨row, current, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect added; cases kind <;> cases added
    · rintro i ⟨kind, id⟩ committed; cases kind <;> cases committed
  have ordinary (event : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s event :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  cases gap : s.gap with
  | none =>
    exact ⟨.fleet e, _, rfl, .fleet _ (.native actual) (RuleRunner.State.keepsModeAtOfKeepsMode preserved)
      gap trivial (Or.inl rfl) native drain, ordinary _⟩
  | some cursor =>
    let g := cursor.withFleet s.fleet
    have move : GapControls.Step .original g .daemon (.fleet e) (g.afterFleet .daemon f) :=
      .native _ actual (Or.inr (online cursor gap)) (Or.inl trivial)
    have nativeGap : Original.permitsNativeGap s (.fleet e) (g.afterFleet .daemon f).fleet := by
      simpa only [RuleRunner.Rules.permitsNativeGap, configured, GapControls.State.afterFleet] using native
    have drainGap : Original.permitsDrainGap s (.fleet e) (g.afterFleet .daemon f).fleet := by
      simpa only [RuleRunner.Rules.permitsDrainGap, configured, GapControls.State.afterFleet] using drain
    exact ⟨.gap (.fleet e), _, rfl, .gap _ gap move preserved (Or.inl rfl) nativeGap drainGap, ordinary _⟩

private theorem actualRelease {s t : RuleRunner.State} {p e id}
    (step : RuleRunner.Step Original s p e t) (label : timedEvent e = some (releaseEvent id)) :
    Admission.Step (fleet s).admission p (.release id) (fleet t).admission := by
  have project {s t : TimedFleet.State} {p id} (actual : TimedFleet.Step s p (releaseEvent id) t) :
      Admission.Step s.fleet.admission p (.release id) t.fleet.admission :=
    Fleet.stepProjectsAdmission (TimedFleet.projectsFleet actual)
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, releaseEvent] at label
  case fleet => rcases label with rfl; exact project (Audit.originalStep (by assumption))
  case admission =>
    rcases label with rfl
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact project (by assumption)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _›)
      | contradiction
  case parent =>
    rcases label with rfl
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact project (by assumption)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _›)
      | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try simp at label
    rcases label with rfl
    exact project (by assumption)
  case eligibility => simp [RuleRunner.EligibilityVerdict.event] at label
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp at label
  case duties =>
    cases ‹NativeDuties.Event› <;> simp [NativeDuties.Event.timedEvent] at label
    cases ‹NativeDuties.Duty› <;> simp at label
  case creditWrongDelivery => simp [NativeDuties.Event.timedEvent] at label
  case dropFinalization => simp [NativeDuties.Event.timedEvent] at label

private theorem exactReleaseRemovesReservation {s t : Admission.State} {p id}
    (edge : Admission.Step s p (.release id) t) (res : Admission.Reservation) (sameId : res.id = id)
    (recorded : s.requests res.id = some res) (holdsRequests : ∀ x ∈ s.occupied, s.requests x.id = some x) :
    res ∉ t.occupied := by
  cases edge
  expose_names
  have record := holdsRequests r held
  rw [sameId] at recorded
  have same := Option.some.inj (recorded.symm.trans record)
  subst res
  intro still
  have filter := (List.mem_filter.mp still).2
  simp at filter

private theorem selectedReleaseRemoves (r : Runner Original) (boot : Boots r) (n : Nat)
    (res : Admission.Reservation) (held : res ∈ (fleet (r.state n)).occupied) (seen : Seen r n (releaseEvent res.id)) :
    res ∉ (fleet (r.state (n + 1))).occupied := by
  have edge := r.nativeStepAt n _ rfl (by intro sender impossible; unfold Seen at seen; rw [impossible] at seen; cases seen)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at edge
  have table := (originalAdmissionLedger r boot n).2.1
  exact exactReleaseRemovesReservation (actualRelease edge seen) res rfl (table res held) table

private theorem nativeReservedFresh {s t : Admission.State} {id : Nat}
    (step : Admission.Step s .daemon (.reserve id) t) : s.requests id = none := by
  cases step
  assumption

private theorem absencePersists (r : Runner Original) (n : Nat) (res : Admission.Reservation)
    (written : (fleet (r.state n)).grants res.id = some res) (absent : res ∉ (fleet (r.state n)).occupied) :
    ∀ m ≥ n, res ∉ (fleet (r.state m)).occupied := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact absent
  | succ d before =>
    intro next
    have impossible := originalReservationUsesNativeReserve r (n + d) res ⟨next, before⟩
    have still := (R9.canonicalRequestsPersist r n).1 res.id res written (n + d) (Nat.le_add_right ..)
    have fresh := nativeReservedFresh impossible
    change (fleet (r.state (n + d))).grants res.id = none at fresh
    rw [fresh] at still
    cases still

private theorem releaseEventually (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) (fair : Temporal r) (n : Nat) (res : Admission.Reservation)
    (retained : res ∈ (fleet (r.state n)).occupied) (always : ∀ k ≥ n, Releaseable (r.state k) res) :
    ∃ m > n, ∀ k ≥ m, res ∉ (fleet (r.state k)).occupied := by
  have written := (originalAdmissionLedger r boot n).2.1 res retained
  have persisted := (R9.canonicalRequestsPersist r n).1 res.id res written
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := fits
  have configured (k : Nat) := (r.configurationIsImmutable k).trans initial
  have coherent (m : Nat) (later : m ≥ n) : (r.state m).keepsMode (r.state m).fleet :=
    R9.bootedOutboxMode r boot (.grant res.id res) m (persisted m later)
  apply Classical.byContradiction
  intro never
  have still (m : Nat) (later : m ≥ n) : res ∈ (fleet (r.state m)).occupied := by
    apply Classical.byContradiction
    intro absent
    have strict : n < m := by
      by_cases same : n = m
      · subst m; exact (absent retained).elim
      · omega
    exact never ⟨m, strict, absencePersists r m res (persisted m later) absent⟩
  have offers (lower : Nat) (later : lower ≥ n) :
      ∃ m ≥ lower, ∃ e t, timedEvent e = some (releaseEvent res.id) ∧
        RuleRunner.Step (r.policy m) (r.state m) .daemon e t ∧ RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) e := by
    obtain ⟨m, ge, quiet, online⟩ := Proofs.R9A.quietConnectedSample r input.limits fair.2.2.1 configured lower
      (fun k past => coherent k (Nat.le_trans later past))
    have beyond := Nat.le_trans later ge
    obtain ⟨e, t, selected, actual, allowed⟩ := releaseEnabled (r.state m) res (still m beyond) (always m beyond)
      (configured m) quiet online (coherent m beyond)
    have original : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, ge, e, t, selected, original.symm ▸ actual, original.symm ▸ allowed⟩
  obtain ⟨m, later, _, selected⟩ := fair.1.1 (releaseEvent res.id) trivial n offers
  have absent := selectedReleaseRemoves r boot m res (still m later) selected
  exact absent (still (m + 1) (by omega))

private theorem obsoleteStays (r : Runner Original) {n : Nat} {res : Admission.Reservation} {row : Issue}
    (current : (world (r.state n)).dispatch.issues res.key.issue = some row) (older : res.key.epoch < row.row.basis.epoch) :
    ∀ k ≥ n, Releaseable (r.state k) res := by
  intro k after
  obtain ⟨next, found, advances⟩ := IssueRows.originalIssueRowAdvances r after current
  exact Or.inr ⟨next, found, Or.inl (fun same =>
    (Nat.ne_of_lt (Nat.lt_of_lt_of_le older advances.epoch)) (congrArg EscalationKey.epoch same).symm)⟩

/-- Actual stop, closure, and refusal cannot leave the original slot
occupied forever. Fairness offers release at a real connected quiet cut,
and the durable reservation ID prevents resurrection after removal. -/
theorem originalSlotDischarge (r : Runner Original) (boot : Boots r) (input : InputTrace)
    (fits : FitsInputs r input) (fair : Temporal r) : SlotDischarge r := by
  constructor
  · intro n res before after stop held foundBefore foundAfter exactKey old marker _ _
    have written := (originalAdmissionLedger r boot n).2.1 res held
    by_cases stays : res ∈ (fleet (r.state (n + 1))).occupied
    · have changed : before.stopped ≠ after.stopped := fun same => old (same.trans marker)
      have raised := IssueRows.originalFreshStopAdvancesEpoch r n res.key.issue foundBefore foundAfter changed
      have epoch : res.key.epoch = before.row.basis.epoch := congrArg EscalationKey.epoch exactKey
      obtain ⟨m, released, neverReturns⟩ := releaseEventually r boot input fits fair (n + 1) res stays
        (obsoleteStays r foundAfter (epoch.symm ▸ raised))
      exact ⟨m, by omega, neverReturns⟩
    · have stillWritten := (R9.canonicalRequestsPersist r n).1 res.id res written (n + 1) (Nat.le_succ n)
      exact ⟨n + 1, Nat.lt_succ_self _, absencePersists r (n + 1) res stillWritten stays⟩
  · intro n res held cause
    apply releaseEventually r boot input fits fair n res held
    rcases cause with ⟨why, refused⟩ | ⟨row, found, _, done⟩
    · intro k later
      exact Or.inl ⟨why, originalGrantRepliesPersist r later refused⟩
    · obtain ⟨current, observed, le, live⟩ := originalOccupiedIssue r boot n res held
      have same := Option.some.inj (observed.symm.trans found)
      subst current
      have past : res.key.epoch < row.row.basis.epoch := by
        refine Nat.lt_of_le_of_ne le ?_
        intro equal
        have bad := live equal
        simp [IssueRows.AdmissibleStatus, done] at bad
      exact obsoleteStays r found past

/-- A held reservation that survives its exact new stop forever falsifies
the stop arm of admission discharge, even if Dispatch later refuses it. -/
theorem stoppedSlotRetentionRefutesDischarge {rules : Rules} (r : Runner rules) (n : Nat)
    (res : Admission.Reservation) (stop : StopReceipt) (same : stop.stopped = res.key)
    (stopped : NewStop r n stop) (stillHeld : ∀ m ≥ n, res ∈ (fleet (r.state m)).occupied) :
    ¬ SlotDischarge r := by
  intro discharged
  rcases stopped with ⟨owner, before, after, atBefore, atAfter, key, wasOpen, receives, _⟩
  rw [same] at atBefore atAfter key
  obtain ⟨m, later, absent⟩ := discharged.1 n res before after stop (stillHeld n (Nat.le_refl n))
    atBefore atAfter key.symm wasOpen receives same owner
  exact (absent m (Nat.le_refl m)) (stillHeld m (Nat.le_of_lt later))

#print axioms stoppedSlotRetentionRefutesDischarge

#print axioms originalSlotDischarge

end Engine.V7.Proofs.R12b
