import Engine.Proofs.R9BControl.TimedOffers
import Engine.Proofs.R9.DrainOwedCut
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.R9Wake.WakeReplaySender

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

noncomputable section

private def lateKey : EscalationKey := ⟨0, 0⟩
private def lateSubject (num : Nat) : CheckSubject := ⟨num, 2⟩
private def oldRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩, modeEpoch := 1 }
private def boundBasis : CloseBasis := { oldRow.closeBasis with issueRevision := 2 }
private def readyRow : Issue := { oldRow with closeBasis := boundBasis }
private abbrev basisLabel : TimedFleet.Event := .base (.engine (.engine (.basisRecorded 0)))

def growing : Rules := { growsDutyCut := true }

private def markGrowing (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := { s.native with dutyDrain := { s.native.dutyDrain with
    growingCuts := put s.native.dutyDrain.growingCuts (0, 0) (some ()) } } }

private theorem launchFleetUsesGrowth {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p (.fleet e) t) : RuleRunner.Step growing s p (.fleet e) t := by
  cases edge with
  | fleet move keeps free ordinary parent native drain => exact .fleet _ move keeps free ordinary parent native drain
  | admission move keeps free ordinary parent native drain => exact .admission _ move keeps free ordinary parent native drain
  | parent move keeps free ordinary native drain => exact .parent _ move keeps free ordinary native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem launchEligibilityUsesGrowth {s t : RuleRunner.State} {p verdict}
    (edge : RuleRunner.Step Original s p (.eligibility verdict) t) : RuleRunner.Step growing s p (.eligibility verdict) t := by
  cases edge with
  | eligibility verdict authorization observed payload applied keeps drain =>
    exact .eligibility _ verdict authorization observed payload applied keeps drain

private theorem growingFence (merge : OpaqueMerge.State) :
    RuleRunner.Step growing (RuleRunner.grantLaunchState merge 4) .dispatch (.drain (.fence 0 .a1))
      (markGrowing (firstDrainCut merge)) :=
  .drain _ rfl (.fence _ _ 0 { oldRow with modeEpoch := 0 } .a2 .a1 rfl
    (by intro impossible; cases impossible) rfl rfl rfl (by decide)) (by intro i h; cases h)
    (Or.inr (Or.inr (by intro h; cases h))) trivial

private theorem growingCompletesGrant (merge : OpaqueMerge.State) :
    RuleRunner.Step growing (markGrowing (firstDrainCut merge)) .dispatch
      (.drain (.complete 0 (.admissionGrant 0, 3))) (markGrowing (readyDrainCut merge)) :=
  .drain (markGrowing (firstDrainCut merge)) rfl (.complete _ _ 0 (.admissionGrant 0, 3) ⟨3, .admissionGrant 0, .a2, 0⟩ 0
    ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
    ⟨rfl, rfl, rfl, (by intro impossible; cases impossible)⟩ rfl (show 0 < 1 from by decide))
    (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private theorem growingReady (merge : OpaqueMerge.State) :
    RuleRunner.Path growing (RuleRunner.grantLaunchState merge 0) (markGrowing (readyDrainCut merge)) :=
  .next (.next (.next (.next (.next (.next .initial
    (launchFleetUsesGrowth (RuleRunner.grantLaunchStep merge 0 (by decide))))
    (launchEligibilityUsesGrowth (RuleRunner.grantLaunchStep merge 1 (by decide))))
    (launchFleetUsesGrowth (RuleRunner.grantLaunchStep merge 2 (by decide))))
    (launchFleetUsesGrowth (RuleRunner.grantLaunchStep merge 3 (by decide))))
    (growingFence merge)) (growingCompletesGrant merge)


private def readyForBasis (merge : OpaqueMerge.State) (grows : Bool) : RuleRunner.State :=
  let s := readyDrainCut merge
  { s with native := { s.native with dutyDrain :=
    if grows then (markGrowing s).native.dutyDrain else s.native.dutyDrain } }

private def recordBasis (s : RuleRunner.State) : RuleRunner.State :=
  let w := world s
  let f := { s.fleet with fleet := { fleet s with engine := { (fleet s).engine with world :=
    { w with dispatch := { w.dispatch with issues := put w.dispatch.issues 0 (some readyRow) } } } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet basisLabel f }

private abbrev rebasedCheckBasis (merge : OpaqueMerge.State) := recordBasis (readyForBasis merge true)

private theorem basisEdgeFor (merge : OpaqueMerge.State) (grows : Bool) :
    let s := readyForBasis merge grows
    RuleRunner.Step { growsDutyCut := grows } s .dispatch (.fleet basisLabel) (recordBasis s) := by
  let rules : Rules := { growsDutyCut := grows }
  let s := readyForBasis merge grows
  let f := (recordBasis s).fleet
  have raw : TimedFleet.Step s.fleet .dispatch basisLabel f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 oldRow boundBasis rfl rfl) rfl)
      trivial trivial) trivial trivial
  have native : rules.permitsNativeFleet s basisLabel f := by
    refine ⟨trivial, fun before after old new => ?_⟩
    have first : oldRow = before := Option.some.inj old
    have second : readyRow = after := Option.some.inj new
    subst before
    subst after
    exact ⟨rfl, rfl⟩
  have drain : rules.permitsDrainFleet s basisLabel f := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases same : i = 0
      · subst i
        have eq : oldRow = x := Option.some.inj found
        subst x
        exact ⟨readyRow, rfl, rfl, rfl⟩
      · change put (world (RuleRunner.grantLaunchState merge 4)).dispatch.issues 0 (some oldRow) i = some x
          at found
        have missing : (world (RuleRunner.grantLaunchState merge 4)).dispatch.issues i = none := by
          change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0
            (some { oldRow with modeEpoch := 0 }) i = none
          simp [put, same]
        simp [put, same, missing] at found
    · rintro i ⟨kind, id⟩ effect wrote
      cases kind <;> cases wrote
    · rintro i ⟨kind, id⟩ wrote
      cases kind <;> cases wrote
  exact .fleet s (.native raw) (by intro i h; cases h) rfl trivial (Or.inl rfl) native drain

private theorem basisEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step growing (markGrowing (readyDrainCut merge)) .dispatch (.fleet basisLabel)
      (rebasedCheckBasis merge) := basisEdgeFor merge true

private def appendCheck (s : RuleRunner.State) (x : Issue) (i : Nat) : RuleRunner.State :=
  let f := NativeDuties.recordCheck s.fleet lateKey x (lateSubject i) (some .holds) i
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.check (lateSubject i)) lateKey i
    choice := s.native.captureChoice s.fleet f } }

private theorem appendCheckEdge {rules : Rules} (s : RuleRunner.State) (x : Issue) (i : Nat)
    (found : (world s).dispatch.issues 0 = some x) (same : x.key 0 = lateKey)
    (basis : x.closeBasis.issueRevision = x.row.basis.revision)
    (freshCheck : x.closeBasis.results (lateSubject i) = none)
    (freshOwed : NativeDuties.FreshOwed s.native.duties s.fleet i)
    (unattached : s.modeIssue = none) :
    RuleRunner.Step rules s .dispatch (.duties (.check lateKey (lateSubject i) (some .holds) i))
      (appendCheck s x i) :=
  .duties _ trivial (.check _ _ _ lateKey (lateSubject i) (some .holds) i x found same.symm basis
    (by rw [freshCheck]; intro h; cases h) freshOwed)
    (by intro j h; rw [unattached] at h; cases h)

private def lateChecked (merge : OpaqueMerge.State) : RuleRunner.State := appendCheck (rebasedCheckBasis merge) readyRow 0

private theorem lateCheckEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step growing (rebasedCheckBasis merge) .dispatch
      (.duties (.check lateKey (lateSubject 0) (some .holds) 0)) (lateChecked merge) :=
  appendCheckEdge _ readyRow 0 rfl rfl rfl rfl ⟨rfl, rfl⟩ rfl

private def lateDebt (s : RuleRunner.State) : NativeDutyDrain.Debt := ⟨lateKey, s.fleet.now, s.fleet.now + 1, none⟩

private theorem lateCheckIsOpen (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (lateChecked merge).fleet 0 (.work 0) = some (lateDebt (rebasedCheckBasis merge)) := by
  apply NativeDutyDrain.eligibleOfSource
  · rfl
  · rfl
  · exact ⟨{ readyRow with closeBasis := { boundBasis with results := put boundBasis.results (lateSubject 0) (some .holds) } },
      rfl, rfl, Or.inl rfl⟩
  · exact ⟨_, rfl, rfl, rfl⟩

private theorem lateCheckUncovered (merge : OpaqueMerge.State) :
    ¬ (lateChecked merge).native.dutyDrain.covered (lateChecked merge).fleet 0 .a2 0 := by
  intro covered
  have late : (lateChecked merge).native.dutyDrain.cut (lateChecked merge).fleet 0 .a2 0 (.work 0) =
      some (lateDebt (rebasedCheckBasis merge)) := by
    unfold NativeDutyDrain.State.cut
    have snapshot : (lateChecked merge).native.dutyDrain.snapshots (0, 0, .work 0) = none := rfl
    have inherited : (lateChecked merge).native.dutyDrain.inherited (0, 0, .work 0) = none := rfl
    have marked : (lateChecked merge).native.dutyDrain.growingCuts (0, 0) = some () := rfl
    rw [snapshot, inherited, marked]
    simp [lateCheckIsOpen merge]
  have none : (lateChecked merge).native.dutyDrain.resolve (lateChecked merge).fleet 0 0 (.work 0) = none :=
    NativeDutyDrain.State.resolveWithoutProposal rfl rfl
  have required := covered.1 _ _ late
  rw [none] at required
  cases required

/-- An actual post-fence Dispatch check enlarges the old coverage set even
though the fenced snapshot contains no such duty. The old native grant was
already disposed, and the exact Dispatch conclusion was enabled before
this late duty arrived. -/
theorem lateDutyObstructsReadyDrain (merge : OpaqueMerge.State) :
    RuleRunner.Path growing (RuleRunner.grantLaunchState merge 0) (lateChecked merge) ∧
    (∃ next, RuleRunner.Step Original (readyDrainCut merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) next) ∧
    (lateChecked merge).native.dutyDrain.snapshots (0, 0, .work 0) = none ∧
    NativeDutyDrain.eligible (lateChecked merge).fleet 0 (.work 0) = some (lateDebt (rebasedCheckBasis merge)) ∧
    (∀ next target, ¬ RuleRunner.Step growing (lateChecked merge) .dispatch (.drain (.finishSwitch 0 1 target)) next) ∧
    (∀ next, ¬ RuleRunner.Step growing (lateChecked merge) .dispatch (.drain (.abortSwitch 0 1)) next) := by
  have configured := bootToReadyDrainCut merge
  refine ⟨.next (.next (growingReady merge) (basisEdge merge)) (lateCheckEdge merge), configured.2.1, rfl,
    lateCheckIsOpen merge, ?_, ?_⟩
  · intro next target step
    cases step
    expose_names
    have gate : growing.permitsNativeDutyDrain (lateChecked merge) 0 (.finishSwitch 0 1 target) := by
      obtain rfl : 0 = issue := Option.some.inj identified
      exact duties
    rcases gate with empty | mutant | covered
    · cases empty
    · cases mutant
    · exact lateCheckUncovered merge covered
  · intro next step
    cases step
    expose_names
    have gate : growing.permitsNativeDutyDrain (lateChecked merge) 0 (.abortSwitch 0 1) := by
      obtain rfl : 0 = issue := Option.some.inj identified
      exact duties
    rcases gate with empty | mutant | covered
    · cases empty
    · cases mutant
    · exact lateCheckUncovered merge covered

private abbrev addr (id : Nat) : NativeDutyDrain.Address := (0, 0, .work id)

private theorem lateCutOfEligible {s : RuleRunner.State} {id : Nat} {debt : NativeDutyDrain.Debt}
    (grows : s.native.dutyDrain.growingCuts (0, 0) = some ())
    (snapshot : s.native.dutyDrain.snapshots (addr id) = none)
    (inherited : s.native.dutyDrain.inherited (addr id) = none)
    (eligible : NativeDutyDrain.eligible s.fleet 0 (.work id) = some debt) :
    s.native.dutyDrain.cut s.fleet 0 .a2 0 (.work id) = some debt := by
  simp [NativeDutyDrain.State.cut, grows, snapshot, inherited, eligible]

private theorem notCoveredWithFreshLate {s : RuleRunner.State} {id : Nat} {debt : NativeDutyDrain.Debt}
    (grows : s.native.dutyDrain.growingCuts (0, 0) = some ())
    (snapshot : s.native.dutyDrain.snapshots (addr id) = none)
    (inherited : s.native.dutyDrain.inherited (addr id) = none)
    (eligible : NativeDutyDrain.eligible s.fleet 0 (.work id) = some debt)
    (notProposed : s.native.dutyDrain.proposals (addr id) = none)
    (notDisposed : s.native.dutyDrain.dispositions (addr id) = none) :
    ¬ s.native.dutyDrain.covered s.fleet 0 .a2 0 := by
  intro covered
  have needed := covered.1 (.work id) debt (lateCutOfEligible grows snapshot inherited eligible)
  rw [NativeDutyDrain.State.resolveWithoutProposal notDisposed notProposed] at needed
  cases needed

private def carryLate (s : RuleRunner.State) (id : Nat) (debt : NativeDutyDrain.Debt) : RuleRunner.State :=
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record 0 0 (.work id) ⟨debt, .carry⟩ } }

private theorem carryLateStep (s : RuleRunner.State) (id : Nat) (debt : NativeDutyDrain.Debt) (limits : Limits)
    (config : s.native.limits = some limits)
    (control : s.native.drain.control 0 = some ⟨.draining .a2 .a1, 1, .running⟩)
    (grows : s.native.dutyDrain.growingCuts (0, 0) = some ())
    (snapshot : s.native.dutyDrain.snapshots (addr id) = none)
    (inherited : s.native.dutyDrain.inherited (addr id) = none)
    (eligible : NativeDutyDrain.eligible s.fleet 0 (.work id) = some debt)
    (notProposed : s.native.dutyDrain.proposals (addr id) = none)
    (notDisposed : s.native.dutyDrain.dispositions (addr id) = none) :
    RuleRunner.Step growing s .dispatch (.dutyDrain 0 0 (.work id) ⟨debt, .carry⟩) (carryLate s id debt) := by
  have ledger : (s.native.drain.ledger s.fleet 0).toControl = ⟨.draining .a2 .a1, 1, .running⟩ := by
    change (s.native.drain.control 0).getD _ = _
    rw [control]
    rfl
  have live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed := by
    change (s.native.drain.ledger s.fleet 0).toControl.process ≠ .crashed
    rw [ledger]
    intro impossible
    cases impossible
  have epoch : (s.native.drain.ledger s.fleet 0).epoch = 1 := congrArg NativeDrain.Control.epoch ledger
  have phase : (s.native.drain.ledger s.fleet 0).phase = .draining .a2 .a1 :=
    congrArg NativeDrain.Control.phase ledger
  exact .dutyDrain s _ _ _ _ ⟨by simp [config], live, epoch, notDisposed, .a1, phase,
    Or.inl ⟨notProposed, .carry debt debt (lateCutOfEligible grows snapshot inherited eligible) eligible
      ⟨rfl, rfl, rfl, fun _ same => same⟩⟩⟩

private def tickLate (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem tickLateStep {grows : Bool} (s : RuleRunner.State) (unattached : s.modeIssue = none)
    (gap : s.gap = none) (quiet : s.native.pendingInput = none) (limits : Limits)
    (config : s.native.limits = some limits) :
    RuleRunner.Step { growsDutyCut := grows } s .daemon (.fleet .tick) (tickLate s) := by
  let rules : Rules := { growsDutyCut := grows }
  have native : rules.permitsNativeFleet s .tick (tickLate s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial⟩
  have drain : rules.permitsDrainFleet s .tick (tickLate s).fleet := by
    rw [RuleRunner.Rules.permitsDrainFleet, config]
    refine ⟨fun _ x row => ⟨x, row, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro _ ⟨kind, _⟩ committed
      cases kind <;> cases committed
  exact .fleet s (.native (.tick s.fleet)) (by intro i h; rw [unattached] at h; cases h)
    gap trivial (Or.inl rfl) native drain

private structure Stage (id : Nat) where
  state : RuleRunner.State
  row : Issue
  rowFound : (world state).dispatch.issues 0 = some row
  key : row.key 0 = lateKey
  active : row.active
  revision : row.closeBasis.issueRevision = row.row.basis.revision
  control : state.native.drain.control 0 = some ⟨.draining .a2 .a1, 1, .running⟩
  limits : state.native.limits = some {}
  quiet : state.native.pendingInput = none
  unattached : state.modeIssue = none
  untracked : state.gap = none
  freshCheck : ∀ i > id, row.closeBasis.results (lateSubject i) = none
  freshOwed : ∀ i > id, NativeDuties.FreshOwed state.native.duties state.fleet i
  undecided : ∀ i, (world state).dispatch.decided i = none
  noSnapshot : ∀ i, state.native.dutyDrain.snapshots (addr i) = none
  noInherited : ∀ i, state.native.dutyDrain.inherited (addr i) = none
  noDisposition : ∀ i, state.native.dutyDrain.dispositions (addr i) = none
  freshProposal : ∀ i ≥ id, state.native.dutyDrain.proposals (addr i) = none
  debt : NativeDutyDrain.Debt
  debtKey : debt.key = lateKey
  eligible : NativeDutyDrain.eligible state.fleet 0 (.work id) = some debt
  grows : state.native.dutyDrain.growingCuts (0, 0) = some ()
  closed : row.closed = none
  stopped : row.stopped = none
  pastCarried : ∀ prior < id, ∃ debt : NativeDutyDrain.Debt, debt.key = lateKey ∧
    state.native.dutyDrain.proposals (addr prior) = some ⟨debt, .carry⟩ ∧
    NativeDutyDrain.eligible state.fleet 0 (.work prior) = some debt

  nonWorkEmpty : ∀ duty, (∀ id, duty ≠ .work id) →
    state.native.dutyDrain.snapshots (0, 0, duty) = none ∧
    state.native.dutyDrain.proposals (0, 0, duty) = none ∧ NativeDutyDrain.source state.fleet duty = none

private def seed (merge : OpaqueMerge.State) : Stage 0 := by
  let initial := rebasedCheckBasis merge
  let row := { readyRow with closeBasis := { boundBasis with
    results := put boundBasis.results (lateSubject 0) (some .holds) } }
  refine ⟨lateChecked merge, row, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    ?_, ?_, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ _ => rfl,
    lateDebt initial, rfl, lateCheckIsOpen merge, rfl, rfl, rfl, ?_, ?_⟩
  · intro i higher
    have different : lateSubject i ≠ lateSubject 0 := fun same => by
      have eq := congrArg CheckSubject.check same
      change i = 0 at eq
      omega
    change put boundBasis.results (lateSubject 0) (some .holds) (lateSubject i) = none
    simp [put, different, boundBasis, oldRow]
  · intro i higher
    have different : i ≠ 0 := by omega
    change put (fun _ => none) 0 (some _) i = none ∧
      put (fun _ => none) 0 (some _) i = none
    simp [put, different]
  · intro prior impossible
    omega
  · intro duty notWork
    cases duty with
    | work id => exact (notWork id rfl).elim
    | parent _ | refusal _ => exact ⟨rfl, rfl, rfl⟩

private def nextRow (p : Stage n) : Issue :=
  { p.row with closeBasis := { p.row.closeBasis with
    results := put p.row.closeBasis.results (lateSubject (n + 1)) (some .holds) } }

private def checked (p : Stage n) : RuleRunner.State := appendCheck p.state p.row (n + 1)

private theorem checkedRow (p : Stage n) : (world (checked p)).dispatch.issues 0 = some (nextRow p) := by
  change put (world p.state).dispatch.issues 0 (some (nextRow p)) 0 = some (nextRow p)
  simp [put]

private theorem checkedCurrent (p : Stage n) : (checked p).fleet.current lateKey :=
  ⟨nextRow p, checkedRow p, p.key.symm, p.active⟩

private def freshDebt (p : Stage n) : NativeDutyDrain.Debt :=
  ⟨lateKey, p.state.fleet.now, p.state.fleet.now + p.state.fleet.startLimit,
    (world p.state).daemon.nudged (n + 1)⟩

private theorem checkedEligible (p : Stage n) :
    NativeDutyDrain.eligible (checked p).fleet 0 (.work (n + 1)) = some (freshDebt p) := by
  have write : (world (checked p)).dispatch.obligations (n + 1) =
      some ⟨lateKey, p.state.fleet.now, p.state.fleet.now + p.state.fleet.startLimit⟩ := by
    change put (world p.state).dispatch.obligations (n + 1)
      (some ⟨lateKey, p.state.fleet.now, p.state.fleet.now + p.state.fleet.startLimit⟩) (n + 1) = _
    simp [put]
  apply NativeDutyDrain.eligibleOfSource
  · change ((world (checked p)).dispatch.obligations (n + 1)).map _ = some (freshDebt p)
    rw [write]
    rfl
  · rfl
  · exact checkedCurrent p
  · exact ⟨_, write, rfl, p.undecided (n + 1)⟩

private theorem existingStillEligible (p : Stage n) (id : Nat) (debt : NativeDutyDrain.Debt)
    (before : id ≤ n) (debtKey : debt.key = lateKey)
    (eligible : NativeDutyDrain.eligible p.state.fleet 0 (.work id) = some debt) :
    NativeDutyDrain.eligible (checked p).fleet 0 (.work id) = some debt := by
  obtain ⟨source, issue, _, openDuty⟩ := NativeDutyDrain.eligibleSource eligible
  have oldRow : (world (checked p)).dispatch.obligations id = (world p.state).dispatch.obligations id := by
    change put (world p.state).dispatch.obligations (n + 1)
      (some ⟨lateKey, p.state.fleet.now, p.state.fleet.now + p.state.fleet.startLimit⟩) id = _
    simp [put, show id ≠ n + 1 by omega]
  refine NativeDutyDrain.eligibleOfSource ?_ issue ?_ ?_
  · change ((world (checked p)).dispatch.obligations id).map _ = some debt
    rw [oldRow]
    exact source
  · rw [debtKey]
    exact checkedCurrent p
  · obtain ⟨row, found, key, undecided⟩ := openDuty
    exact ⟨row, oldRow.trans found, key, undecided⟩

private theorem previousStillEligible (p : Stage n) :
    NativeDutyDrain.eligible (checked p).fleet 0 (.work n) = some p.debt :=
  existingStillEligible p n p.debt (Nat.le_refl _) p.debtKey p.eligible

private def carried (p : Stage n) : RuleRunner.State := carryLate (checked p) n p.debt

private def advance (p : Stage n) : Stage (n + 1) := by
  let t := tickLate (carried p)
  have limits : t.native.limits = some {} := p.limits
  refine ⟨t, nextRow p, checkedRow p, p.key, p.active, p.revision, ?_, limits, p.quiet, p.unattached, p.untracked,
    ?_, ?_, p.undecided, p.noSnapshot, p.noInherited, p.noDisposition, ?_, freshDebt p, rfl, checkedEligible p, p.grows,
      p.closed, p.stopped, ?_, ?_⟩
  · have configured : (carried p).native.limits = some {} := p.limits
    change ((carried p).native.captureFleet (carried p).fleet .tick t.fleet).drain.control 0 = _
    have control : (carried p).native.drain.control 0 = _ := p.control
    simpa [RuleRunner.NativeState.captureFleet, NativeDrain.State.afterFleet, configured] using control
  · intro i later
    have different : lateSubject i ≠ lateSubject (n + 1) := fun same => by
      have equal := congrArg CheckSubject.check same
      change i = n + 1 at equal
      omega
    change put p.row.closeBasis.results (lateSubject (n + 1)) (some .holds) (lateSubject i) = none
    simpa only [put, ite_eq_right different] using p.freshCheck i (by omega)
  · intro i later
    have different : i ≠ n + 1 := by omega
    have old := p.freshOwed i (by omega)
    constructor
    · have configured : (carried p).native.limits = some {} := p.limits
      change ((carried p).native.captureFleet (carried p).fleet .tick t.fleet).duties.sources i = none
      simp only [RuleRunner.NativeState.captureFleet, configured, Option.isSome_some,
        ite_true, NativeDuties.State.captureFleet]
      change put p.state.native.duties.sources (n + 1) (some (.check (lateSubject (n + 1)), lateKey)) i = none
      simpa only [put, ite_eq_right different] using old.1
    · change put (world p.state).dispatch.obligations (n + 1)
        (some ⟨lateKey, p.state.fleet.now, p.state.fleet.now + p.state.fleet.startLimit⟩) i = none
      simpa only [put, ite_eq_right different] using old.2
  · intro i later
    have different : addr i ≠ addr n := fun same => by
      exact (by omega : i ≠ n) (NativeDuties.Duty.work.inj (congrArg Prod.snd (congrArg Prod.snd same)))
    change put p.state.native.dutyDrain.proposals (addr n) (some ⟨p.debt, .carry⟩) (addr i) = none
    simpa only [put, ite_eq_right different] using p.freshProposal i (by omega)
  · intro prior earlier
    by_cases justCarried : prior = n
    · subst prior
      exact ⟨p.debt, p.debtKey, by
        change put p.state.native.dutyDrain.proposals (addr n) (some ⟨p.debt, .carry⟩) (addr n) = _
        simp [put], previousStillEligible p⟩
    · obtain ⟨debt, key, carriedBefore, openBefore⟩ := p.pastCarried prior (by omega)
      refine ⟨debt, key, ?_, existingStillEligible p prior debt (by omega) key openBefore⟩
      have different : addr prior ≠ addr n := fun eq =>
        justCarried (NativeDuties.Duty.work.inj (congrArg (fun a : NativeDutyDrain.Address => a.2.2) eq))
      change put p.state.native.dutyDrain.proposals (addr n) (some ⟨p.debt, .carry⟩) (addr prior) = _
      simpa only [put, ite_eq_right different] using carriedBefore
  · intro duty notWork
    obtain ⟨snapshot, proposal, absent⟩ := p.nonWorkEmpty duty notWork
    refine ⟨snapshot, ?_, ?_⟩
    · have different : ((0, 0, duty) : NativeDutyDrain.Address) ≠ addr n := fun eq =>
        notWork n (congrArg (fun a : NativeDutyDrain.Address => a.2.2) eq)
      change put p.state.native.dutyDrain.proposals (addr n) (some ⟨p.debt, .carry⟩) (0, 0, duty) = none
      simpa only [put, ite_eq_right different] using proposal
    · cases duty with
      | work id => exact (notWork id rfl).elim
      | parent _ | refusal _ => exact absent

private def stage (merge : OpaqueMerge.State) : (n : Nat) → Stage n
  | 0 => seed merge
  | n + 1 => advance (stage merge n)

private theorem checkedIsActual (p : Stage n) :
    RuleRunner.Step growing p.state .dispatch (.duties (.check lateKey (lateSubject (n + 1)) (some .holds) (n + 1)))
      (checked p) :=
  appendCheckEdge _ p.row _ p.rowFound p.key p.revision (p.freshCheck _ (Nat.lt_succ_self _))
    (p.freshOwed _ (Nat.lt_succ_self _)) p.unattached

private theorem carriedIsActual (p : Stage n) :
    RuleRunner.Step growing (checked p) .dispatch (.dutyDrain 0 0 (.work n) ⟨p.debt, .carry⟩) (carried p) :=
  carryLateStep _ _ _ _ p.limits p.control p.grows (p.noSnapshot _) (p.noInherited _)
    (previousStillEligible p) (p.freshProposal _ (Nat.le_refl _)) (p.noDisposition _)

private theorem advanceIsActual (p : Stage n) :
    RuleRunner.Step growing (carried p) .daemon (.fleet .tick) (advance p).state :=
  tickLateStep _ p.unattached p.untracked p.quiet _ p.limits

private def NeverConcludesAt (s : RuleRunner.State) : Prop :=
  (∀ next target, ¬ RuleRunner.Step growing s .dispatch (.drain (.finishSwitch 0 1 target)) next) ∧
  (∀ next, ¬ RuleRunner.Step growing s .dispatch (.drain (.abortSwitch 0 1)) next)

private theorem uncoveredRejectsConclusion (s : RuleRunner.State)
    (config : s.native.limits = some {})
    (control : s.native.drain.control 0 = some ⟨.draining .a2 .a1, 1, .running⟩)
    (uncovered : ¬ s.native.dutyDrain.covered s.fleet 0 .a2 0) : NeverConcludesAt s := by
  have impossible (e : NativeDrain.Event)
      (kind : (∃ target, e = .finishSwitch 0 1 target) ∨ e = .abortSwitch 0 1)
      (guard : growing.permitsNativeDutyDrain s 0 e) : False := by
    have ledger : (s.native.drain.ledger s.fleet 0).toControl = ⟨.draining .a2 .a1, 1, .running⟩ := by
      change (s.native.drain.control 0).getD _ = _
      rw [control]
      rfl
    have phase := congrArg NativeDrain.Control.phase ledger
    have stamp := congrArg NativeDrain.Control.epoch ledger
    have gate : growing.permitsDutyConclusion s 0 (.draining .a2 .a1) 1 := by
      rcases kind with ⟨target, rfl⟩ | rfl <;>
        simpa only [RuleRunner.Rules.permitsNativeDutyDrain, phase, stamp] using guard
    rcases gate with noLimits | wrongRule | covered
    · rw [config] at noLimits
      cases noLimits
    · cases wrongRule
    · exact uncovered covered
  constructor
  · intro next target selected
    cases selected
    expose_names
    obtain rfl : 0 = issue := Option.some.inj identified
    exact impossible _ (Or.inl ⟨target, rfl⟩) duties
  · intro next selected
    cases selected
    expose_names
    obtain rfl : 0 = issue := Option.some.inj identified
    exact impossible _ (Or.inr rfl) duties

/-- The selected growing-cut mutant has an unbounded check/carry/tick schedule from
the admitted cut. Each round services the previous duty but leaves the new
one uncovered, and time advances. The separate service check must still
establish whole-run fairness and causal inputs for this schedule. -/
theorem recurringLateDutyRounds (merge : OpaqueMerge.State) :
    ∃ before checkedAt carriedAt : Nat → RuleRunner.State, ∃ debt : Nat → NativeDutyDrain.Debt,
      RuleRunner.Path growing (RuleRunner.grantLaunchState merge 0) (before 0) ∧
      (∀ n, RuleRunner.Step growing (before n) .dispatch
        (.duties (.check lateKey (lateSubject (n + 1)) (some .holds) (n + 1))) (checkedAt n) ∧
        RuleRunner.Step growing (checkedAt n) .dispatch (.dutyDrain 0 0 (.work n) ⟨debt n, .carry⟩) (carriedAt n) ∧
        RuleRunner.Step growing (carriedAt n) .daemon (.fleet .tick) (before (n + 1)) ∧
        (before (n + 1)).fleet.now = (before n).fleet.now + 1) ∧
      ∀ n,
        NeverConcludesAt (before n) ∧ NeverConcludesAt (checkedAt n) ∧ NeverConcludesAt (carriedAt n) := by
  refine ⟨fun n => (stage merge n).state, fun n => checked (stage merge n), fun n => carried (stage merge n),
    fun n => (stage merge n).debt, (lateDutyObstructsReadyDrain merge).1, ?_, ?_⟩
  · intro n
    exact ⟨checkedIsActual _, carriedIsActual _, advanceIsActual _, rfl⟩
  · intro n
    let p := stage merge n
    refine ⟨uncoveredRejectsConclusion _ p.limits p.control
      (notCoveredWithFreshLate p.grows (p.noSnapshot n) (p.noInherited n) p.eligible
        (p.freshProposal n (Nat.le_refl n)) (p.noDisposition n)),
      uncoveredRejectsConclusion _ p.limits p.control ?_, uncoveredRejectsConclusion _ p.limits p.control ?_⟩
    · exact notCoveredWithFreshLate p.grows (p.noSnapshot (n + 1)) (p.noInherited (n + 1)) (checkedEligible p)
        (p.freshProposal (n + 1) (Nat.le_succ n)) (p.noDisposition (n + 1))
    · exact notCoveredWithFreshLate p.grows ((advance p).noSnapshot (n + 1)) ((advance p).noInherited (n + 1))
        (checkedEligible p) ((advance p).freshProposal (n + 1) (Nat.le_refl _))
        ((advance p).noDisposition (n + 1))

private def growingPrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 5 then RuleRunner.grantLaunchState merge n else
  match n with
  | 5 => markGrowing (firstDrainCut merge)
  | 6 => markGrowing (readyDrainCut merge)
  | 7 => rebasedCheckBasis merge
  | _ => lateChecked merge

def growingPrefixOwner (n : Nat) : Part :=
  if n < 4 then RuleRunner.grantLaunchOwner n else .dispatch

def growingPrefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 4 then RuleRunner.grantLaunchEvent n else
  match n with
  | 4 => .drain (.fence 0 .a1)
  | 5 => .drain (.complete 0 (.admissionGrant 0, 3))
  | 6 => .fleet basisLabel
  | _ => .duties (.check lateKey (lateSubject 0) (some .holds) 0)

/-- The growing marker is written by the real fence, not injected at the
start of the recurrent tail. -/
def growingLatePrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix growing 8 where
  state := growingPrefixState merge
  owner := growingPrefixOwner
  event := growingPrefixEvent
  sender _ := {}
  senderEvent _ := none
  valid n prior := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | extra
    · exact ⟨launchFleetUsesGrowth (RuleRunner.grantLaunchStep merge 0 (by decide)), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchEligibilityUsesGrowth (RuleRunner.grantLaunchStep merge 1 (by decide)), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchFleetUsesGrowth (RuleRunner.grantLaunchStep merge 2 (by decide)), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchFleetUsesGrowth (RuleRunner.grantLaunchStep merge 3 (by decide)), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨growingFence merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨growingCompletesGrant merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨basisEdge merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨lateCheckEdge merge, rfl, Or.inr (Or.inl trivial)⟩
    · omega

private def fixedPrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 5 then RuleRunner.grantLaunchState merge n else
  match n with
  | 5 => firstDrainCut merge
  | 6 => readyDrainCut merge
  | 7 => recordBasis (readyDrainCut merge)
  | _ => appendCheck (recordBasis (readyDrainCut merge)) readyRow 0

/-- Both prefixes create and grant the same issue, fence it, dispose the
old grant, and record the same exact post-fence check. -/
def fixedLatePrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 8 where
  state := fixedPrefixState merge
  owner := growingPrefixOwner
  event := growingPrefixEvent
  sender _ := {}
  senderEvent _ := none
  valid n prior := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | extra
    · exact ⟨RuleRunner.grantLaunchStep merge 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨RuleRunner.grantLaunchStep merge 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨RuleRunner.grantLaunchStep merge 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨RuleRunner.grantLaunchStep merge 3 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.drain _ rfl (.fence _ _ 0 { oldRow with modeEpoch := 0 } .a2 .a1 rfl
        (by intro h; cases h) rfl rfl rfl (by decide)) (by intro i h; cases h)
        (Or.inr (Or.inr (by intro h; cases h))) trivial, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.drain (firstDrainCut merge) rfl (.complete _ _ 0 (.admissionGrant 0, 3) ⟨3, .admissionGrant 0, .a2, 0⟩ 0
        ⟨(by intro h; cases h), .a2, .a1, rfl⟩ ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl
        (show 0 < 1 from by decide)) (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial,
        rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨basisEdgeFor merge false, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨appendCheckEdge _ readyRow 0 rfl rfl rfl rfl ⟨rfl, rfl⟩ rfl, rfl, Or.inr (Or.inl trivial)⟩
    · omega

#print axioms fixedLatePrefix

private def fixedCheckedRow : Issue :=
  { readyRow with closeBasis := { boundBasis with results := put boundBasis.results (lateSubject 0) (some .holds) } }

private abbrev fixedCut (merge : OpaqueMerge.State) := (fixedLatePrefix merge).state 8

private theorem fixedOrdinaryCovered (merge : OpaqueMerge.State) :
    (fixedCut merge).native.drain.coveredAtSwitch (fixedCut merge).fleet 0 1 := by
  have ordinary := (bootToReadyDrainCut merge).2.1
  obtain ⟨_, finish⟩ := ordinary
  have covered : (readyDrainCut merge).native.drain.coveredAtSwitch (readyDrainCut merge).fleet 0 1 := by
    cases finish
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    assumption
  apply (fixedCut merge).native.drain.coveredAtSwitchOfNoneHeld (fixedCut merge).fleet 0 1
  · intro address effect found
    rcases covered.2 address effect found with disposed | ⟨id, _, pending, _⟩
    · exact disposed
    · obtain ⟨res, held, identified, _, _, _, unanswered, _⟩ := pending
      change res ∈ [⟨3, lateKey, ⟨1, 0⟩, .needsGrant⟩] at held
      obtain rfl := List.mem_singleton.mp held
      change 3 = id at identified
      subst id
      cases unanswered
  · intro id pending
    obtain ⟨res, held, identified, _, _, _, unanswered, _⟩ := pending
    change res ∈ [⟨3, lateKey, ⟨1, 0⟩, .needsGrant⟩] at held
    have same : res = ⟨3, lateKey, ⟨1, 0⟩, .needsGrant⟩ := by simpa using held
    subst res
    change 3 = id at identified
    subst id
    cases unanswered

private theorem fixedTypedCovered (merge : OpaqueMerge.State) :
    (fixedCut merge).native.dutyDrain.covered (fixedCut merge).fleet 0 .a2 0 := by
  constructor
  · intro duty debt found
    rw [NativeDutyDrain.State.frozenCut rfl] at found
    cases duty <;> cases found
  · intro _ _ found
    cases found

/-- Original concludes on the same reservation without absorbing the duty
authored after the fence into the retiring decider's cut. -/
noncomputable def fixedLateFinished (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := fixedCut merge
  let f := NativeDrain.reflect s.fleet 0 fixedCheckedRow .a1 1
  let drain := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 { phase := .active .a1, epoch := 1 }
  let dutyDrain := Original.afterNativeDutyDrain s 0 f (.finishSwitch 0 1 .a1)
  { s with fleet := f, native := { s.native with drain, dutyDrain } }

theorem fixedLateFinish (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fixedCut merge) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (fixedLateFinished merge) :=
  .drain _ rfl (.finishSwitch _ _ 0 fixedCheckedRow .a2 .a1 1 rfl (by intro h; cases h)
    rfl rfl rfl (fixedOrdinaryCovered merge)) (by intro i h; cases h)
    (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr (fixedTypedCovered merge)))

theorem fixedLateFinishPreservesDebt (merge : OpaqueMerge.State) :
    (fleet (fixedLateFinished merge)).occupied = (fleet (fixedCut merge)).occupied ∧
    (fixedLateFinished merge).native.duties.sources 0 = some (.check (lateSubject 0), lateKey) ∧
    NativeDutyDrain.source (fixedLateFinished merge).fleet (.work 0) = some ⟨lateKey, 0, 1, none⟩ :=
  ⟨rfl, rfl, rfl⟩

#print axioms fixedLateFinish
#print axioms fixedLateFinishPreservesDebt

private noncomputable def fixedTailState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => fixedCut merge
  | 1 => fixedLateFinished merge
  | n + 2 => tickLate (fixedTailState merge (n + 1))

private theorem fixedTailFrame (merge : OpaqueMerge.State) (n : Nat) :
    (fixedTailState merge n).modeIssue = none ∧ (fixedTailState merge n).gap = none ∧
    (fixedTailState merge n).native.pendingInput = none ∧ (fixedTailState merge n).native.limits = some {} := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl⟩
  | succ n ih => cases n <;> first | exact ⟨rfl, rfl, rfl, rfl⟩ | exact ih

noncomputable def fixedLateTail (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) : Runner Original where
  state := fixedTailState merge
  owner n := if n = 0 then .dispatch else .daemon
  event n := if n = 0 then .drain (.finishSwitch 0 1 .a1) else .fleet .tick
  sender _ := sender
  senderEvent _ := none
  valid n := by
    cases n with
    | zero => exact ⟨fixedLateFinish merge, rfl, Or.inr (Or.inl trivial)⟩
    | succ n =>
      have ⟨mode, gap, quiet, config⟩ := fixedTailFrame merge (n + 1)
      exact ⟨tickLateStep (grows := false) _ mode gap quiet {} config, rfl,
        Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

private theorem fixedTailClock (merge : OpaqueMerge.State) (n : Nat) :
    (fixedTailState merge (n + 1)).fleet.now = n := by
  induction n with
  | zero => rfl
  | succ n ih => exact congrArg (· + 1) ih

theorem fixedLateTailClockRuns (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) :
    ClockRuns (fixedLateTail merge sender) := by
  intro n due
  refine ⟨n + due + 1, by omega, ?_⟩
  change due ≤ (fixedTailState merge (n + due + 1)).fleet.now
  rw [fixedTailClock]
  omega

#print axioms fixedLateTail
#print axioms fixedLateTailClockRuns

private def lateTailState (merge : OpaqueMerge.State) (sample : Nat) : RuleRunner.State :=
  let p := stage merge (sample / 3)
  match sample % 3 with
  | 0 => p.state
  | 1 => checked p
  | _ => carried p

private def lateTailOwner (sample : Nat) : Part :=
  if sample % 3 = 2 then .daemon else .dispatch

private def lateTailEvent (merge : OpaqueMerge.State) (sample : Nat) : RuleRunner.Event :=
  let round := sample / 3
  match sample % 3 with
  | 0 => .duties (.check lateKey (lateSubject (round + 1)) (some .holds) (round + 1))
  | 1 => .dutyDrain 0 0 (.work round) ⟨(stage merge round).debt, .carry⟩
  | _ => .fleet .tick

private theorem lateTailValid (merge : OpaqueMerge.State) (sample : Nat) :
    RuleRunner.Step growing (lateTailState merge sample) (lateTailOwner sample)
      (lateTailEvent merge sample) (lateTailState merge (sample + 1)) := by
  have bound : sample % 3 < 3 := Nat.mod_lt _ (by decide)
  rcases rem : sample % 3 with _ | _ | _ | tooLate
  · have div : (sample + 1) / 3 = sample / 3 := by omega
    have next : (sample + 1) % 3 = 1 := by omega
    simp only [lateTailState, lateTailOwner, lateTailEvent, rem, next]
    rw [div]
    exact checkedIsActual (stage merge (sample / 3))
  · have div : (sample + 1) / 3 = sample / 3 := by omega
    have next : (sample + 1) % 3 = 2 := by omega
    simp only [lateTailState, lateTailOwner, lateTailEvent, rem, next]
    rw [div]
    exact carriedIsActual (stage merge (sample / 3))
  · have div : (sample + 1) / 3 = sample / 3 + 1 := by omega
    have next : (sample + 1) % 3 = 0 := by omega
    simp only [lateTailState, lateTailOwner, lateTailEvent, rem, next]
    rw [div]
    exact advanceIsActual (stage merge (sample / 3))
  · omega

private theorem lateTailQuiet (merge : OpaqueMerge.State) (sample : Nat) :
    (lateTailState merge sample).native.pendingInput = none := by
  unfold lateTailState
  split <;> exact (stage merge (sample / 3)).quiet

private theorem lateTailClock (merge : OpaqueMerge.State) (sample : Nat) :
    (lateTailState merge sample).fleet.now = sample / 3 := by
  have rounds (n : Nat) : (stage merge n).state.fleet.now = n := by
    induction n with
    | zero => rfl
    | succ k ih =>
      change (stage merge k).state.fleet.now + 1 = k + 1
      rw [ih]
  unfold lateTailState
  split <;> exact rounds (sample / 3)

/-- The mutation has an actual continuing tape with an unbounded clock.
The fixed sender state is supplied by the prefix after the grant reply has
arrived. The remaining `Temporal` obligations concern handler selection. -/
def growingLateTail (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) : Runner growing where
  state := lateTailState merge
  owner := lateTailOwner
  event := lateTailEvent merge
  sender _ := sender
  senderEvent _ := none
  valid n := by
    refine ⟨lateTailValid merge n, rfl, Or.inr (Or.inl ?_)⟩
    exact (by simp [RuleRunner.Rules.allowsNormal, lateTailQuiet merge n])

theorem growingLateTailClockRuns (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) :
    ClockRuns (growingLateTail merge sender) := by
  intro n deadline
  refine ⟨max n (3 * deadline), Nat.le_max_left .., ?_⟩
  change deadline ≤ (lateTailState merge (max n (3 * deadline))).fleet.now
  rw [lateTailClock]
  have bound := Nat.le_max_right n (3 * deadline)
  omega

private theorem lateTailRejectsConclusion (merge : OpaqueMerge.State) (sample : Nat) :
    NeverConcludesAt (lateTailState merge sample) := by
  let p := stage merge (sample / 3)
  unfold lateTailState
  split
  · exact uncoveredRejectsConclusion _ p.limits p.control
      (notCoveredWithFreshLate p.grows (p.noSnapshot _) (p.noInherited _) p.eligible
        (p.freshProposal _ (Nat.le_refl _)) (p.noDisposition _))
  · exact uncoveredRejectsConclusion _ p.limits p.control
      (notCoveredWithFreshLate p.grows (p.noSnapshot _) (p.noInherited _) (checkedEligible p)
        (p.freshProposal _ (Nat.le_succ _)) (p.noDisposition _))
  · exact uncoveredRejectsConclusion _ p.limits p.control
      (notCoveredWithFreshLate p.grows ((advance p).noSnapshot _) ((advance p).noInherited _)
        (checkedEligible p) ((advance p).freshProposal _ (Nat.le_refl _)) ((advance p).noDisposition _))

private theorem lateTailControl (merge : OpaqueMerge.State) (sample : Nat) :
    (lateTailState merge sample).native.drain.control = (firstDrainCut merge).native.drain.control := by
  have stages (n : Nat) : (stage merge n).state.native.drain.control = (firstDrainCut merge).native.drain.control := by
    induction n with
    | zero => rfl
    | succ k ih =>
      let p := stage merge k
      change ((carried p).native.captureFleet (carried p).fleet .tick (tickLate (carried p)).fleet).drain.control = _
      have configured : (carried p).native.limits = some {} := p.limits
      have same : (carried p).native.drain.control = (firstDrainCut merge).native.drain.control := ih
      simpa [RuleRunner.NativeState.captureFleet, NativeDrain.State.afterFleet, configured] using same
  unfold lateTailState
  split <;> exact stages (sample / 3)

private theorem offRootDrainAbsent (merge : OpaqueMerge.State) (sample issue : Nat) (different : issue ≠ 0)
    (old target : OpaqueModeDrain.Mode) :
    ((lateTailState merge sample).native.drain.ledger (lateTailState merge sample).fleet issue).phase ≠
      .draining old target := by
  have empty : (lateTailState merge sample).native.drain.control issue = none := by
    rw [lateTailControl]
    change put (fun _ => none) 0 (some _) issue = none
    simp [put, different]
  unfold NativeDrain.State.ledger
  rw [empty]
  cases (NativeDrain.world (lateTailState merge sample).fleet).dispatch.issues issue <;> simp

private theorem offeredConclusionPhase {s t : RuleRunner.State} {issue epoch : Nat} {e : NativeDrain.Event}
    (same : (∃ target, e = .finishSwitch issue epoch target) ∨ e = .abortSwitch issue epoch)
    (move : RuleRunner.Step growing s .dispatch (.drain e) t) :
    (s.native.drain.ledger s.fleet issue).epoch = epoch ∧
      ∃ old target, (s.native.drain.ledger s.fleet issue).phase = .draining old target := by
  rcases same with ⟨target, rfl⟩ | rfl <;>
    cases move <;> cases ‹NativeDrain.Step _ _ _ _ _ _› <;> exact ⟨by assumption, _, _, by assumption⟩

/-- Conclusion fairness does not invent authorization. There is never a
legal conclusion in the selected mutant's late-duty tail, at any epoch. -/
theorem growingLateTailConclusionFair (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) :
    DrainConclusionService (growingLateTail merge sender) := by
  intro issue epoch n recurring
  obtain ⟨m, _, event, output, selected, actual, _⟩ := recurring n (Nat.le_refl _)
  have unattached : (lateTailState merge 0).modeIssue = none := rfl
  rcases selected with ⟨target, rfl⟩ | rfl | ⟨attached, _⟩
  · have edge : RuleRunner.Step growing (lateTailState merge m) .dispatch (.drain (.finishSwitch issue epoch target)) output := by
      have policy : (growingLateTail merge sender).policy m = growing := by
        change (if m < 0 then Original else growing) = growing
        simp
      rw [policy] at actual
      exact actual
    obtain ⟨atEpoch, old, targetMode, draining⟩ := offeredConclusionPhase (Or.inl ⟨target, rfl⟩) edge
    by_cases root : issue = 0
    · subst issue
      have pinned : ((lateTailState merge m).native.drain.ledger (lateTailState merge m).fleet 0).epoch = 1 := by
        unfold NativeDrain.State.ledger
        rw [lateTailControl]
        rfl
      have generation := atEpoch.symm.trans pinned
      rw [generation] at edge
      exact ((lateTailRejectsConclusion merge m).1 output target edge).elim
    · exact (offRootDrainAbsent merge m issue root old targetMode draining).elim
  · have edge : RuleRunner.Step growing (lateTailState merge m) .dispatch (.drain (.abortSwitch issue epoch)) output := by
      have policy : (growingLateTail merge sender).policy m = growing := by
        change (if m < 0 then Original else growing) = growing
        simp
      rw [policy] at actual
      exact actual
    obtain ⟨atEpoch, old, targetMode, draining⟩ := offeredConclusionPhase (Or.inr rfl) edge
    by_cases root : issue = 0
    · subst issue
      have pinned : ((lateTailState merge m).native.drain.ledger (lateTailState merge m).fleet 0).epoch = 1 := by
        unfold NativeDrain.State.ledger
        rw [lateTailControl]
        rfl
      have generation := atEpoch.symm.trans pinned
      rw [generation] at edge
      exact ((lateTailRejectsConclusion merge m).2 output edge).elim
    · exact (offRootDrainAbsent merge m issue root old targetMode draining).elim
  · change (lateTailState merge 0).modeIssue = some issue at attached
    rw [unattached] at attached
    cases attached

private theorem storedCarryEndsOffer {s : RuleRunner.State} {id : Nat} {x : Issue}
    {debt : NativeDutyDrain.Debt} {record : NativeDutyDrain.Disposition}
    (key : debt.key = lateKey) (found : (world s).dispatch.issues 0 = some x) (current : x.key 0 = lateKey)
    (closed : x.closed = none) (stopped : x.stopped = none)
    (proposal : s.native.dutyDrain.proposals (addr id) = some ⟨debt, .carry⟩)
    (eligible : NativeDutyDrain.eligible s.fleet 0 (.work id) = some debt)
    (allowed : s.dutyDrainMayRecord 0 0 (.work id) record) : False := by
  obtain ⟨_, _, _, fresh, _, _, mayRecord⟩ := allowed
  rcases mayRecord with ⟨none, _⟩ | ⟨_, _, _, notCarry, resolved⟩
  · rw [proposal] at none
    cases none
  · have openWork := (NativeDutyDrain.eligibleSource eligible).2.2.2
    obtain ⟨_, _, _, undecided⟩ := openWork
    have carry := NativeDutyDrain.State.resolveCarry fresh proposal
      (by intro handled; exact handled undecided) (by
        rintro (⟨row, present, invalid⟩ | impossible)
        · rw [key] at present invalid
          change (world s).dispatch.issues 0 = some row at present
          have same := Option.some.inj (found.symm.trans present)
          subst row
          rcases invalid with different | closedHere | ⟨stop, stored, _⟩
          · exact different current.symm
          · rw [closed] at closedHere
            cases closedHere
          · rw [stopped] at stored
            cases stored
        · cases impossible) eligible
    exact notCarry (congrArg NativeDutyDrain.Disposition.conclusion (Option.some.inj (resolved.symm.trans carry)))

private theorem pastWorkNoOffer (merge : OpaqueMerge.State) (sample id : Nat) (earlier : id < sample / 3)
    (record : NativeDutyDrain.Disposition) :
    ¬ (lateTailState merge sample).dutyDrainMayRecord 0 0 (.work id) record := by
  let p := stage merge (sample / 3)
  obtain ⟨debt, key, saved, eligible⟩ := p.pastCarried id earlier
  unfold lateTailState
  split
  · exact storedCarryEndsOffer key p.rowFound p.key p.closed p.stopped saved eligible
  · exact storedCarryEndsOffer key (checkedRow p) p.key p.closed p.stopped saved
      (existingStillEligible p id debt (by omega : id ≤ sample / 3) key eligible)
  · have other : addr id ≠ addr (sample / 3) := fun same =>
      (Nat.ne_of_lt earlier) (NativeDuties.Duty.work.inj (congrArg (fun a : NativeDutyDrain.Address => a.2.2) same))
    have stillSaved : (carried p).native.dutyDrain.proposals (addr id) = some ⟨debt, .carry⟩ := by
      change put p.state.native.dutyDrain.proposals (addr (sample / 3)) (some ⟨p.debt, .carry⟩) (addr id) = _
      simpa only [put, ite_eq_right other] using saved
    exact storedCarryEndsOffer key (checkedRow p) p.key p.closed p.stopped stillSaved
      (existingStillEligible p id debt (by omega : id ≤ sample / 3) key eligible)

private theorem nonWorkNoOffer (merge : OpaqueMerge.State) (sample : Nat) (duty : NativeDuties.Duty)
    (nonWork : ∀ id, duty ≠ .work id) (record : NativeDutyDrain.Disposition) :
    ¬ (lateTailState merge sample).dutyDrainMayRecord 0 0 duty record := by
  let p := stage merge (sample / 3)
  obtain ⟨snapshot, proposals, absent⟩ := p.nonWorkEmpty duty nonWork
  have empty {s : RuleRunner.State} (snap : s.native.dutyDrain.snapshots (0, 0, duty) = none)
      (unproposed : s.native.dutyDrain.proposals (0, 0, duty) = none)
      (noSource : NativeDutyDrain.source s.fleet duty = none) : ¬ s.dutyDrainMayRecord 0 0 duty record := by
    rintro ⟨_, _, _, _, _, _, ⟨_, can⟩ | ⟨_, saved, _, _⟩⟩
    · have noCut : s.native.dutyDrain.cut s.fleet 0 .a2 0 duty = none := by
        simp [NativeDutyDrain.State.cut, snap, NativeDutyDrain.eligible, noSource]
      cases can <;> rw [noCut] at * <;> contradiction
    · rw [unproposed] at saved
      cases saved
  unfold lateTailState
  split
  · exact empty snapshot proposals absent
  · apply empty (s := checked p) snapshot proposals
    cases duty with
    | work id => exact (nonWork id rfl).elim
    | parent _ | refusal _ => exact absent
  · have other : ((0, 0, duty) : NativeDutyDrain.Address) ≠ addr (sample / 3) := fun eq =>
      nonWork _ (congrArg (fun a : NativeDutyDrain.Address => a.2.2) eq)
    have stillEmpty : (carried p).native.dutyDrain.proposals (0, 0, duty) = none := by
      change put p.state.native.dutyDrain.proposals (addr (sample / 3)) (some ⟨p.debt, .carry⟩) (0, 0, duty) = _
      simpa only [put, ite_eq_right other] using proposals
    apply empty (s := carried p) snapshot stillEmpty
    cases duty with
    | work id => exact (nonWork id rfl).elim
    | parent _ | refusal _ => exact absent

/-- Each fixed late duty is carried once. The next outstanding duty is
different, so it does not count as repeated availability of the earlier
duty's reservation, epoch, and record. -/
theorem growingLateTailDutyFair (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (issue epoch : Nat)
    (duty : NativeDuties.Duty) : ServicesAt (growingLateTail merge sender) .dispatch
      (DutyDispositionSelects issue epoch duty) := by
  intro n recurring
  let bound := match duty with | .work id => 3 * (id + 1) | _ => 0
  obtain ⟨m, later, event, output, ⟨record, _, offered⟩, _, _⟩ :=
    recurring (max n bound) (Nat.le_max_left ..)
  change (lateTailState merge m).dutyDrainMayRecord issue epoch duty record at offered
  have facts := offered
  obtain ⟨_, _, epochAt, _, target, phase, _⟩ := facts
  by_cases root : issue = 0
  · subst issue
    have installed : ((lateTailState merge m).native.drain.ledger (lateTailState merge m).fleet 0).epoch = 1 := by
      unfold NativeDrain.State.ledger
      rw [lateTailControl]
      rfl
    have first : epoch = 0 := by omega
    rw [first] at offered
    cases duty with
    | work id =>
      have afterBound : 3 * (id + 1) ≤ m := Nat.le_trans (Nat.le_max_right n bound) later
      exact (pastWorkNoOffer merge m id (by omega) record offered).elim
    | refusal id => exact (nonWorkNoOffer merge m (.refusal id) (by intro _ impossible; cases impossible) record offered).elim
    | parent id => exact (nonWorkNoOffer merge m (.parent id) (by intro _ impossible; cases impossible) record offered).elim
  · exact (offRootDrainAbsent merge m issue root .a2 target phase).elim

private theorem tickKeepsOrdinaryDrain (d : NativeDrain.State) (before after : TimedFleet.State) :
    d.afterFleet before .tick after = d := by
  unfold NativeDrain.State.afterFleet
  have rows : (fun i =>
      { d.rows i with
        effects := fun a => (NativeDrain.captureQueue d before after .tick i a).orElse
          (fun _ => (d.rows i).effects a)
        receipts := fun a => if NativeDrain.captureCommit before after .tick i a then
          ((d.rows i).effects a).map OpaqueModeDrain.Effect.epoch else (d.rows i).receipts a }) = d.rows := by
    funext i
    have effects : (fun a => (NativeDrain.captureQueue d before after .tick i a).orElse
        (fun _ => (d.rows i).effects a)) = (d.rows i).effects := by
      funext a
      obtain ⟨kind, _⟩ := a
      cases kind <;> rfl
    have receipts : (fun a => if NativeDrain.captureCommit before after .tick i a then
        ((d.rows i).effects a).map OpaqueModeDrain.Effect.epoch else (d.rows i).receipts a) =
        (d.rows i).receipts := by
      funext a
      obtain ⟨kind, _⟩ := a
      cases kind <;> rfl
    rw [effects, receipts]
  rw [rows]

private theorem lateTailOrdinaryDrain (merge : OpaqueMerge.State) (sample : Nat) :
    (lateTailState merge sample).native.drain = (readyDrainCut merge).native.drain := by
  have stages (n : Nat) : (stage merge n).state.native.drain = (readyDrainCut merge).native.drain := by
    induction n with
    | zero => rfl
    | succ k ih =>
      let p := stage merge k
      have configured : (carried p).native.limits.isSome = true := by simp [show (carried p).native.limits = some {} from p.limits]
      change (if (carried p).native.limits.isSome then (carried p).native.drain.afterFleet
        (carried p).fleet .tick (tickLate (carried p)).fleet else (carried p).native.drain) = _
      rw [configured]
      exact (tickKeepsOrdinaryDrain ..).trans ih
  unfold lateTailState
  split <;> exact stages (sample / 3)

private theorem offeredFinishHasCoverage {s t : RuleRunner.State} {issue epoch target}
    (edge : RuleRunner.Step Original s .dispatch (.drain (.finishSwitch issue epoch target)) t) :
    s.native.drain.coveredAtSwitch s.fleet issue epoch := by
  cases edge
  cases ‹NativeDrain.Step _ _ _ _ _ _›
  assumption

private theorem rootOrdinaryAlreadyDisposed (merge : OpaqueMerge.State) (address : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (found : ((readyDrainCut merge).native.drain.rows 0).effects address = some effect) :
    ∃ disposition, ((readyDrainCut merge).native.drain.rows 0).dispositions address = some disposition := by
  obtain ⟨after, edge⟩ := (bootToReadyDrainCut merge).2.1
  rcases (offeredFinishHasCoverage edge).2 address effect found with handled | ⟨id, _, pending, _⟩
  · exact handled
  · obtain ⟨res, held, same, _, _, _, unanswered, _⟩ := pending
    change res ∈ [⟨3, lateKey, ⟨1, 0⟩, .needsGrant⟩] at held
    obtain rfl := List.mem_singleton.mp held
    change 3 = id at same
    subst id
    cases unanswered

/-- The old ordinary reservation receipt was disposed before the tail;
only late typed work is serviced there. -/
theorem growingLateTailDispositionFair (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) :
    DrainDispositionService (growingLateTail merge sender) := by
  refine ⟨?_, ?_, growingLateTailDutyFair merge sender⟩
  · intro issue epoch address source n recurring
    obtain ⟨m, _, _, _, selected, _, _⟩ := recurring n (Nat.le_refl _)
    obtain ⟨⟨old, target, phase⟩, _, effect, unresolved, _⟩ := selected
    by_cases root : issue = 0
    · subst issue
      change ((lateTailState merge m).native.drain.rows 0).effects address = some source at effect
      change ((lateTailState merge m).native.drain.rows 0).dispositions address = none at unresolved
      rw [lateTailOrdinaryDrain] at effect unresolved
      obtain ⟨disposition, written⟩ := rootOrdinaryAlreadyDisposed merge address source effect
      rw [written] at unresolved
      cases unresolved
    · exact (offRootDrainAbsent merge m issue root old target phase).elim
  · intro issue epoch source n recurring
    obtain ⟨m, _, _, _, selected, _, _⟩ := recurring n (Nat.le_refl _)
    have attach : (lateTailState merge m).modeIssue = some issue := selected.1
    have unattached : (lateTailState merge m).modeIssue = none := by
      unfold lateTailState
      split <;> exact (stage merge (m / 3)).unattached
    rw [unattached] at attach
    cases attach

theorem growingLateTailEventCases (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (m : Nat) :
    let r := growingLateTail merge sender
    (r.owner m = .dispatch ∨ r.owner m = .daemon) ∧ r.senderEvent m = none ∧
    ((∃ key subject value owed, r.event m = .duties (.check key subject value owed)) ∨
      (∃ duty accepted, r.event m = .dutyDrain 0 0 duty accepted) ∨ r.event m = .fleet .tick) := by
  dsimp only
  constructor
  · change (if m % 3 = 2 then Part.daemon else .dispatch) = .dispatch ∨
      (if m % 3 = 2 then Part.daemon else .dispatch) = .daemon
    split
    · exact Or.inr rfl
    · exact Or.inl rfl
  · refine ⟨rfl, ?_⟩
    change (∃ key subject value owed, lateTailEvent merge m = .duties (.check key subject value owed)) ∨
      (∃ duty accepted, lateTailEvent merge m = .dutyDrain 0 0 duty accepted) ∨ lateTailEvent merge m = .fleet .tick
    unfold lateTailEvent
    split
    · exact Or.inl ⟨_, _, _, _, rfl⟩
    · exact Or.inr (Or.inl ⟨_, _, rfl⟩)
    · exact Or.inr (Or.inr rfl)

#print axioms growingLateTailEventCases
private theorem tailOnlyRecordedGrant (merge : OpaqueMerge.State) (sample : Nat) :
    ∀ req, RuleRunner.RequestRecorded (lateTailState merge sample) req → req = .grant 3 := by
  have stages (n : Nat) : ∀ req, RuleRunner.RequestRecorded (stage merge n).state req → req = .grant 3 := by
    induction n with
    | zero =>
      intro req recorded
      cases req <;> try exact (recorded rfl).elim
      case grant id =>
        by_cases exactId : id = 3
        · subst id; rfl
        · change put (fun _ => none) 3 (some _) id ≠ none at recorded
          simp [put, exactId] at recorded
    | succ k prior =>
      intro req recorded
      cases req <;> exact prior _ recorded
  intro req recorded
  unfold lateTailState at recorded
  split at recorded <;> cases req <;> exact stages (sample / 3) _ recorded

theorem growingLateTailSenderFair (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    (settled : sender.reply (.grant 3) ≠ none)
    (wireEmpty : ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none)
    {owner : Part} {action : RuleRunner.SenderAction} (service : FairContinuation.SenderNeed owner action) :
    SenderService (growingLateTail merge sender) owner action := by
  intro n opportunities
  obtain ⟨m, _, next, edge, _⟩ := opportunities n (Nat.le_refl _)
  have noOffer := settledGrantDisablesSenderService (lateTailState merge m) sender 3
    (tailOnlyRecordedGrant merge m) settled wireEmpty service
  exact (noOffer ⟨next, edge, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, lateTailQuiet merge m]))⟩).elim

private theorem lateTailNoRequest (merge : OpaqueMerge.State) (sample : Nat) :
    (lateTailState merge sample).request = none := by
  have stages (n : Nat) : (stage merge n).state.request = none := by
    induction n with
    | zero => rfl
    | succ _ ih => exact ih
  unfold lateTailState
  split <;> exact stages (sample / 3)

private theorem lateTailNoReplay (merge : OpaqueMerge.State) (sample : Nat) :
    (lateTailState merge sample).gap = none := by
  unfold lateTailState
  split <;> exact (stage merge (sample / 3)).untracked

private theorem requestRequiresAttachment {rules : Rules} {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step rules s p (.request e) t) : ∃ c, s.request = some c := by
  cases step
  exact ⟨_, by assumption⟩

private theorem reconnectRequiresReplay {rules : Rules} {s t : RuleRunner.State} {p mark}
    (step : RuleRunner.Step rules s p (.gap (.reconnect mark)) t) : ∃ c, s.gap = some c := by
  cases step
  exact ⟨_, by assumption⟩

private theorem lateTailPolicy (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (m : Nat) :
    (growingLateTail merge sender).policy m = growing := by
  change (if m < 0 then Original else growing) = growing
  simp

theorem growingLateTailEnvoyFair (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    (settled : sender.reply (.grant 3) ≠ none)
    (wireEmpty : ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none) :
    EnvoyService (growingLateTail merge sender) := by
  let senderService {owner action} (need : FairContinuation.SenderNeed owner action) :=
    growingLateTailSenderFair merge sender settled wireEmpty need
  refine ⟨?_, ?_, ?_, fun req => ⟨senderService (.offer req), senderService (.arrive req), senderService (.receive req)⟩⟩
  · intro id n available
    obtain ⟨m, _, _, _, rfl, actual, _⟩ := available n (Nat.le_refl _)
    obtain ⟨_, attached⟩ := requestRequiresAttachment actual
    change (lateTailState merge m).request = _ at attached
    rw [lateTailNoRequest] at attached
    cases attached
  · intro id n available
    obtain ⟨m, _, _, _, rfl, actual, _⟩ := available n (Nat.le_refl _)
    obtain ⟨_, attached⟩ := requestRequiresAttachment actual
    change (lateTailState merge m).request = _ at attached
    rw [lateTailNoRequest] at attached
    cases attached
  · intro n available
    obtain ⟨m, _, _, _, ⟨_, label⟩, actual, _⟩ := available n (Nat.le_refl _)
    rw [label] at actual
    obtain ⟨_, attached⟩ := reconnectRequiresReplay actual
    change (lateTailState merge m).gap = _ at attached
    rw [lateTailNoReplay] at attached
    cases attached

theorem growingLateTailReleaseFair (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) :
    ReleaseOperatorService (growingLateTail merge sender) := by
  have ready (n : Nat) : (fleet (stage merge n).state).release = .ready 0 := by
    induction n with
    | zero => rfl
    | succ _ ih => exact ih
  intro n episode active _
  have same : (fleet (lateTailState merge n)).release = .ready 0 := by
    unfold lateTailState
    split <;> exact ready _
  change (fleet (lateTailState merge n)).release = .active episode at active
  rw [same] at active
  cases active

/-- At the first tail sample the old carry is already offered. The tape takes
the new check first; pointwise scheduler coverage would instead require a
legal transition selecting the old carry at this very sample. -/
theorem growingTailFirstCarryOffTape (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) :
    let r := growingLateTail merge sender
    (∃ e t, DutyDispositionSelects 0 0 (.work 0) (r.state 0) e ∧
      RuleRunner.Step growing (r.state 0) .dispatch e t ∧
      RuleRunner.NativeUrgency.permits growing (r.state 0) e) ∧
    ¬ DutyDispositionSelects 0 0 (.work 0) (r.state 0) (r.event 0) := by
  dsimp only
  let p := seed merge
  have edge := carryLateStep p.state 0 p.debt {} p.limits p.control p.grows
    (p.noSnapshot 0) (p.noInherited 0) p.eligible (p.freshProposal 0 (Nat.le_refl 0))
    (p.noDisposition 0)
  have offered : p.state.dutyDrainMayRecord 0 0 (.work 0) ⟨p.debt, .carry⟩ := by
    cases edge
    assumption
  refine ⟨⟨_, _, ⟨_, rfl, offered⟩, edge, ?_⟩, ?_⟩
  · exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, growingLateTail, lateTailQuiet]))
  · rintro ⟨record, impossible, _⟩
    cases impossible

#print axioms growingTailFirstCarryOffTape

#print axioms growingLateTailEnvoyFair
#print axioms growingLateTailReleaseFair
#print axioms growingLateTailDispositionFair
#print axioms growingLateTailDutyFair
#print axioms growingLateTailConclusionFair
#print axioms growingLatePrefix
#print axioms growingLateTail
#print axioms growingLateTailClockRuns

#print axioms recurringLateDutyRounds

#print axioms lateDutyObstructsReadyDrain

private def frozenReservation : Admission.Reservation := ⟨3, lateKey, ⟨1, 0⟩, .needsGrant⟩

theorem fixedLateCutoverOwed (merge : OpaqueMerge.State) (r : Runner Original) (n : Nat)
    (before : r.state n = fixedCut merge) (after : r.state (n + 1) = fixedLateFinished merge)
    (owner : r.owner n = .dispatch) (finish : r.event n = .drain (.finishSwitch 0 1 .a1)) :
    CutoverOwed r n lateKey := by
  have held : frozenReservation ∈ (fleet (fixedCut merge)).occupied := by
    change frozenReservation ∈ [frozenReservation]
    simp
  have pending : ∀ id, ¬ NativeDrain.HeldPendingGrant (fixedCut merge).fleet 0 id := by
    intro id
    rintro ⟨res, member, same, _, _, _, unanswered, _⟩
    change res ∈ [frozenReservation] at member
    obtain rfl := List.mem_singleton.mp member
    change 3 = id at same
    subst id
    cases unanswered
  refine ⟨fixedCheckedRow, .a2, .a1, frozenReservation, ?_, rfl, ?_, rfl, ?_, ?_, n, Nat.le_refl _, ?_, ?_⟩
  · rw [before]
    rfl
  · rw [before]
    exact held
  · rw [before]
    rfl
  · rw [before]
    rfl
  · intro k first last
    obtain rfl : k = n := Nat.le_antisymm last first
    rw [before]
    exact ⟨⟨⟨fixedCheckedRow, rfl, rfl, rfl⟩, held, rfl⟩, rfl, rfl⟩
  · left
    refine ⟨false, ?_, ?_⟩
    · unfold CutoverConclusion
      dsimp only
      rw [before, after]
      exact ⟨owner, Or.inl finish, rfl, rfl, fixedOrdinaryCovered merge, rfl, rfl, rfl, rfl, rfl,
        fun id awaiting => (pending id awaiting).elim⟩
    · rw [after]
      exact ⟨⟨{ fixedCheckedRow with stepless := false }, rfl, rfl, rfl⟩, held, rfl⟩

theorem growingLateCutoverNeverEnds (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    (r : Runner growing) (n : Nat)
    (state : ∀ k, r.state (n + k) = (growingLateTail merge sender).state k)
    (event : ∀ k, r.event (n + k) = (growingLateTail merge sender).event k) :
    ¬ CutoverOwed r n lateKey := by
  rintro ⟨row, old, target, res, _, _, _, _, _, _, m, later, _, outcome⟩
  have noDrain (k : Nat) (e : NativeDrain.Event) : r.event (n + k) ≠ .drain e := by
    rw [event]
    rcases (growingLateTailEventCases merge sender k).2.2 with ⟨_, _, _, _, step⟩ | ⟨_, _, step⟩ | step <;>
      rw [step] <;> intro impossible <;> cases impossible
  rcases outcome with ⟨abort, conclusion, _⟩ | terminal
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    rcases conclusion.2.1 with native | ⟨attachment, _⟩
    · exact noDrain k _ native
    · have absent : (lateTailState merge k).modeIssue = none := by
        unfold lateTailState
        split <;> exact (stage merge (k / 3)).unattached
      rw [state] at attachment
      change (lateTailState merge k).modeIssue = _ at attachment
      rw [absent] at attachment
      cases attachment
  · obtain ⟨k, after, _, release, _⟩ := terminal.2.2.1
    obtain ⟨sample, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_trans later (Nat.le_of_lt after))
    unfold Seen at release
    rw [event] at release
    rcases (growingLateTailEventCases merge sender sample).2.2 with ⟨_, _, _, _, step⟩ | ⟨_, _, step⟩ | step <;>
      rw [step] at release <;> cases release

#print axioms fixedLateCutoverOwed
#print axioms growingLateCutoverNeverEnds

private theorem initialChoiceAbsent (merge : OpaqueMerge.State) (key : EscalationKey) (since : Nat) :
    ¬ (lateChecked merge).native.choice.candidate key since := by
  intro candidate
  rcases candidate with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
  · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
    · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
      · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
        · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
          · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
            · exact c
            · cases h
          · cases h
        · cases h
      · cases h
    · cases h
  · cases h

theorem growingLateFailsR9B (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    (r : Runner growing) (b : Boundary) (n : Nat)
    (state : ∀ k, r.state (n + k) = (growingLateTail merge sender).state k)
    (event : ∀ k, r.event (n + k) = (growingLateTail merge sender).event k) :
    ¬ r9B r b := by
  have cut : r.state n = lateChecked merge := state 0
  have notOwned : ¬ RuleRunner.nativeDeciderOwns (lateChecked merge).native.drain (lateChecked merge).fleet lateKey := by
    rintro ⟨_, _, _, _, phase, _⟩
    cases phase
  intro noStranding
  have row : (world (r.state n)).dispatch.issues lateKey.issue = some fixedCheckedRow := by rw [cut]; rfl
  have working : Working (r.state n) lateKey := by
    rw [cut]
    left
    exact ⟨frozenReservation, List.mem_singleton.mpr rfl, rfl, Or.inr ⟨_, rfl⟩⟩
  rcases noStranding.1 n lateKey fixedCheckedRow working row rfl (by intro h; cases h)
      (by intro stop h; cases h) with executable | release | waiting | draining | legacy
  · rcases executable with grant | architect | pending | wake | terminal | work | live | worker | choice
    · unfold PendingGrant at grant
      rw [cut] at grant
      obtain ⟨res, held, _, _, _, unanswered, _⟩ := grant
      change res ∈ [frozenReservation] at held
      obtain rfl := List.mem_singleton.mp held
      cases unanswered
    · exact notOwned (cut ▸ architect.1.2.2)
    · rw [cut] at pending
      obtain ⟨_, _, impossible, _⟩ := pending
      cases impossible
    · rw [cut] at wake
      obtain ⟨_, ⟨_, impossible, _⟩, _⟩ := wake
      cases impossible
    · rw [cut] at terminal
      obtain ⟨_, _, impossible, _⟩ := terminal
      cases impossible
    · rw [cut] at work
      obtain ⟨_, _, impossible, _⟩ := work
      cases impossible
    · rw [cut] at live
      obtain ⟨_, ⟨_, impossible⟩, _⟩ := live
      cases impossible
    · obtain ⟨_, owed, _⟩ := worker
      exact notOwned (cut ▸ owed.2.2.2.1)
    · unfold PendingChoice at choice
      rw [cut] at choice
      obtain ⟨since, candidate, _⟩ := choice
      exact initialChoiceAbsent merge lateKey since candidate
  · rcases release.1 with architect | ⟨_, worker⟩ | ⟨_, _, _, pending⟩
    · exact notOwned (cut ▸ architect.2.2)
    · exact notOwned (cut ▸ worker.2.2.2.1)
    · unfold PendingStart at pending
      rw [cut] at pending
      cases pending.1
  · rw [cut] at waiting
    obtain ⟨_, ⟨_, impossible, _⟩, _⟩ := waiting
    cases impossible
  · exact growingLateCutoverNeverEnds merge sender r n state event draining
  · obtain ⟨other, _, found, _, legacyMode, _⟩ := legacy
    rw [cut] at found
    have same : other = fixedCheckedRow := Option.some.inj found.symm
    subst other
    cases legacyMode

#print axioms growingLateFailsR9B

open FairContinuation R9BControl

private theorem runningOfRootControl (s : RuleRunner.State) (c : NativeDrain.Control)
    (actual : s.native.drain.control = put (fun _ => none) 0 (some c)) (live : c.process ≠ .crashed) :
    ∀ issue, (s.native.drain.ledger s.fleet issue).process ≠ .crashed := by
  intro issue
  unfold NativeDrain.State.ledger
  rw [actual]
  by_cases root : issue = 0
  · subst issue
    simpa [put] using live
  · simp only [put, ite_eq_right root, Option.getD_none]
    cases (NativeDrain.world s.fleet).dispatch.issues issue <;> intro h <;> cases h

private theorem quietAfterCheck (s : RuleRunner.State) (row : Issue) (id : Nat) (prior : QuietOffers s)
    (configured : s.native.limits = some {}) : QuietOffers (appendCheck s row id) := by
  refine ⟨prior.gap, prior.request, prior.attached, prior.attempts, prior.starts, prior.saved, ?_,
    prior.failures, prior.outcomes, prior.recorded, ?_, prior.decisions⟩
  · intro issue
    change ¬ ((s.native.drain.ledger (appendCheck s row id).fleet issue).process = .crashed)
    intro crashed
    cases control : s.native.drain.control issue with
    | some saved =>
      apply prior.running issue
      simpa only [NativeDrain.State.ledger, control, Option.getD_some] using crashed
    | none =>
      simp only [NativeDrain.State.ledger, control, Option.getD_none] at crashed
      cases lookup : (NativeDrain.world (appendCheck s row id).fleet).dispatch.issues issue <;>
        try rw [lookup] at crashed
      all_goals cases crashed
  · intro key since found
    change (s.native.captureChoice s.fleet (appendCheck s row id).fleet).candidate key since at found
    simp only [RuleRunner.NativeState.captureChoice, configured, Option.isSome_some, ite_true,
      NativeChoice.State.capture] at found
    rcases found with ⟨old, _⟩ | ⟨⟨_, attempt, _, live⟩, _⟩
    · exact prior.candidate key since old
    · change (world s).daemon.attempts attempt = _ at live
      rw [prior.attempts attempt] at live
      cases live

private theorem quietAfterTick (s : RuleRunner.State) (prior : QuietOffers s) (configured : s.native.limits = some {}) :
    QuietOffers (tickLate s) := by
  refine ⟨prior.gap, prior.request, prior.attached, prior.attempts, prior.starts, prior.saved, ?_,
    ?_, prior.outcomes, prior.recorded, ?_, prior.decisions⟩
  · intro issue
    have drain : (tickLate s).native.drain = s.native.drain := by
      simp [tickLate, RuleRunner.NativeState.captureFleet, configured, tickKeepsOrdinaryDrain]
    rw [drain]
    exact prior.running issue
  · simpa [tickLate, RuleRunner.NativeState.captureFleet, configured, NativeDuties.State.captureFleet] using prior.failures
  · simpa [tickLate, RuleRunner.NativeState.captureFleet, NativeChoice.observesFleet, configured] using prior.candidate

private theorem quietAfterCarry (s : RuleRunner.State) (id : Nat) (debt : NativeDutyDrain.Debt)
    (prior : QuietOffers s) : QuietOffers (carryLate s id debt) :=
  ⟨prior.gap, prior.request, prior.attached, prior.attempts, prior.starts, prior.saved, prior.running,
    prior.failures, prior.outcomes, prior.recorded, prior.candidate, prior.decisions⟩

private theorem quietAtStage (merge : OpaqueMerge.State) (n : Nat) : QuietOffers (stage merge n).state := by
  induction n with
  | zero =>
    exact ⟨rfl, rfl, rfl, (fun _ => rfl), (fun _ => rfl), (fun _ => rfl),
      runningOfRootControl _ ⟨.draining .a2 .a1, 1, .running⟩ rfl (by intro h; cases h),
      (fun _ => rfl), (fun _ => rfl), (fun _ => rfl), initialChoiceAbsent merge, (fun _ => rfl)⟩
  | succ n prior =>
    let p := stage merge n
    have checkedQuiet : QuietOffers (checked p) := quietAfterCheck _ _ _ prior p.limits
    exact quietAfterTick _ (quietAfterCarry _ _ _ checkedQuiet) p.limits

private theorem growingTailQuietOffers (merge : OpaqueMerge.State) (n : Nat) :
    QuietOffers (lateTailState merge n) := by
  let p := stage merge (n / 3)
  have prior := quietAtStage merge (n / 3)
  have checkedQuiet : QuietOffers (checked p) := quietAfterCheck _ _ _ prior p.limits
  unfold lateTailState
  split
  · exact prior
  · exact checkedQuiet
  · exact quietAfterCarry _ _ _ checkedQuiet

private theorem fixedFinishedControl (merge : OpaqueMerge.State) :
    (fixedLateFinished merge).native.drain.control =
      put (fun _ => none) 0 (some ⟨.active .a1, 1, .running⟩) := by
  funext i
  change put (put (fun _ => none) 0 (some (⟨.draining .a2 .a1, 1, .running⟩ : NativeDrain.Control)))
      0 (some (⟨.active .a1, 1, .running⟩ : NativeDrain.Control)) i = _
  by_cases root : i = 0 <;> simp [put, root]

private theorem fixedTailQuietOffers (merge : OpaqueMerge.State) (n : Nat) :
    QuietOffers (fixedTailState merge n) := by
  induction n with
  | zero =>
    exact ⟨rfl, rfl, rfl, (fun _ => rfl), (fun _ => rfl), (fun _ => rfl),
      runningOfRootControl _ ⟨.draining .a2 .a1, 1, .running⟩ rfl (by intro h; cases h),
      (fun _ => rfl), (fun _ => rfl), (fun _ => rfl), initialChoiceAbsent merge, (fun _ => rfl)⟩
  | succ n prior =>
    cases n with
    | zero =>
      exact ⟨rfl, rfl, rfl, (fun _ => rfl), (fun _ => rfl), (fun _ => rfl),
        runningOfRootControl _ ⟨.active .a1, 1, .running⟩ (fixedFinishedControl merge) (by intro h; cases h),
        (fun _ => rfl), (fun _ => rfl), (fun _ => rfl), initialChoiceAbsent merge, (fun _ => rfl)⟩
    | succ n => exact quietAfterTick _ prior (fixedTailFrame merge (n + 1)).2.2.2

private theorem timedQuietAfterCheck (s : RuleRunner.State) (row : Issue) (id : Nat)
    (found : (world s).dispatch.issues 0 = some row) (prior : TimedOffersQuiet s) :
    TimedOffersQuiet (appendCheck s row id) := by
  let t := appendCheck s row id
  let updated := { row with closeBasis := { row.closeBasis with
    results := put row.closeBasis.results (lateSubject id) (some .holds) } }
  have rows : (world t).dispatch.issues = put (world s).dispatch.issues 0 (some updated) := rfl
  have unchanged (issue : Nat) (x : Issue) (seen : (world t).dispatch.issues issue = some x) :
      ∃ y, (world s).dispatch.issues issue = some y ∧
        x.key issue = y.key issue ∧ x.row.status = y.row.status ∧ x.stepless = y.stepless ∧ x.modeEpoch = y.modeEpoch := by
    rw [rows] at seen
    by_cases root : issue = 0
    · subst issue
      have same : updated = x := Option.some.inj (by simpa only [put, ite_true] using seen)
      subst x
      exact ⟨row, found, rfl, rfl, rfl, rfl⟩
    · exact ⟨x, by simpa only [put, ite_eq_right root] using seen, rfl, rfl, rfl, rfl⟩
  refine ⟨prior.limits, ?_, prior.starts, prior.release, prior.full, prior.grantsSettled, ?_,
    prior.work, prior.terminal, prior.decisions, prior.reports, prior.parents, prior.parentPending,
    prior.parentOwed, prior.parentChoice, prior.parentDecision, prior.asks, prior.waits, prior.attempts⟩
  · intro key active
    obtain ⟨x, rowAt, keyAt, stepless, phase, mode⟩ := active
    obtain ⟨y, previous, sameKey, _, sameMode, sameEpoch⟩ := unchanged key.issue x rowAt
    have control : (s.native.drain.ledger s.fleet key.issue).toControl =
        (t.native.drain.ledger t.fleet key.issue).toControl := by
      change (s.native.drain.control key.issue).getD _ = (s.native.drain.control key.issue).getD _
      change (NativeDrain.world s.fleet).dispatch.issues key.issue = some y at previous
      change (NativeDrain.world t.fleet).dispatch.issues key.issue = some x at rowAt
      rw [previous, rowAt]
      simp [NativeDrain.issueMode, sameMode, sameEpoch]
    exact prior.noOwner key ⟨y, previous, keyAt.trans sameKey, sameMode.symm.trans stepless,
      (congrArg NativeDrain.Control.phase control).trans phase,
      (congrArg NativeDrain.Control.epoch control).trans (mode.trans sameEpoch)⟩
  · intro res held
    obtain ⟨notRefused, live⟩ := prior.occupiedLive res held
    refine ⟨notRefused, ?_⟩
    intro row found
    obtain ⟨y, previous, sameKey, sameStatus, _, _⟩ := unchanged res.key.issue row found
    obtain ⟨key, status⟩ := live y previous
    exact ⟨sameKey.trans key, sameStatus.trans status⟩

private theorem timedQuietAfterCarry (s : RuleRunner.State) (id : Nat) (debt : NativeDutyDrain.Debt)
    (prior : TimedOffersQuiet s) : TimedOffersQuiet (carryLate s id debt) :=
  ⟨prior.limits, prior.noOwner, prior.starts, prior.release, prior.full, prior.grantsSettled,
    prior.occupiedLive, prior.work, prior.terminal, prior.decisions, prior.reports, prior.parents,
    prior.parentPending, prior.parentOwed, prior.parentChoice, prior.parentDecision, prior.asks, prior.waits, prior.attempts⟩

private theorem timedQuietAfterTick (s : RuleRunner.State) (prior : TimedOffersQuiet s) :
    TimedOffersQuiet (tickLate s) := by
  refine ⟨prior.limits, ?_, prior.starts, prior.release, prior.full, prior.grantsSettled,
    prior.occupiedLive, prior.work, prior.terminal, prior.decisions, prior.reports, prior.parents,
    prior.parentPending, prior.parentOwed, prior.parentChoice, prior.parentDecision, prior.asks, prior.waits, prior.attempts⟩
  have drain : (tickLate s).native.drain = s.native.drain := by
    simp [tickLate, RuleRunner.NativeState.captureFleet, prior.limits, tickKeepsOrdinaryDrain]
  rw [drain]
  exact prior.noOwner

private theorem initialTimedQuiet (merge : OpaqueMerge.State) (fixed finished : Bool) :
    TimedOffersQuiet (if finished then fixedLateFinished merge else if fixed then fixedCut merge else lateChecked merge) := by
  cases fixed <;> cases finished <;>
    refine ⟨rfl, (by
      intro key active
      obtain ⟨row, known, _, mode, phase, _⟩ := active
      by_cases root : key.issue = 0
      · rw [root] at known phase
        first
        | cases phase
        | have same := Option.some.inj known
          subst row
          cases mode
      · repeat (first | (change (if key.issue = 0 then _ else _) = some row at known; rw [ite_eq_right root] at known))
        cases known), (fun _ => rfl), (fun _ impossible => by cases impossible),
      (by change 1 ≤ 1; exact Nat.le_refl _), (by
        intro id res recorded
        by_cases same : id = 3
        · subst id
          intro h
          cases h
        · change put (fun _ => none) 3 (some _) id = some res at recorded
          simp [put, same] at recorded), (by
        intro r held
        change r ∈ [frozenReservation] at held
        obtain rfl := List.mem_singleton.mp held
        refine ⟨(fun _ impossible => by cases impossible), ?_⟩
        intro x lookup
        have same := Option.some.inj lookup
        subst x
        exact ⟨rfl, rfl⟩),
      (fun _ => rfl), (fun _ => rfl), (fun _ => rfl), (fun _ => rfl),
      (fun child => by change put (fun _ => none) 0 none child = none; simp [put]),
      (fun _ => rfl), (fun _ => rfl), (fun _ => rfl), (fun _ => rfl),
      (fun _ => rfl), (fun _ => rfl), (fun _ => rfl)⟩

private theorem growingTailTimedQuiet (merge : OpaqueMerge.State) (n : Nat) :
    TimedOffersQuiet (lateTailState merge n) := by
  have stageQuiet (k : Nat) : TimedOffersQuiet (stage merge k).state := by
    induction k with
    | zero => exact initialTimedQuiet merge false false
    | succ k prior =>
      let p := stage merge k
      exact timedQuietAfterTick _ (timedQuietAfterCarry _ _ _
        (timedQuietAfterCheck _ _ _ p.rowFound prior))
  let p := stage merge (n / 3)
  have checkedQuiet : TimedOffersQuiet (checked p) := timedQuietAfterCheck _ _ _ p.rowFound (stageQuiet _)
  unfold lateTailState
  split
  · exact stageQuiet _
  · exact checkedQuiet
  · exact timedQuietAfterCarry _ _ _ checkedQuiet

private theorem fixedTailTimedQuiet (merge : OpaqueMerge.State) (n : Nat) : TimedOffersQuiet (fixedTailState merge n) := by
  induction n with
  | zero => exact initialTimedQuiet merge true false
  | succ n prior =>
    cases n with
    | zero => exact initialTimedQuiet merge true true
    | succ n => exact timedQuietAfterTick _ prior

private theorem fixedTailInstalled (merge : OpaqueMerge.State) (n : Nat) :
    (fixedTailState merge (n + 1)).native.drain = (fixedLateFinished merge).native.drain ∧
    (world (fixedTailState merge (n + 1))).dispatch.issues = (world (fixedLateFinished merge)).dispatch.issues := by
  induction n with
  | zero => exact ⟨rfl, rfl⟩
  | succ n prior =>
    have drain : (tickLate (fixedTailState merge (n + 1))).native.drain = (fixedTailState merge (n + 1)).native.drain := by
      simp [tickLate, RuleRunner.NativeState.captureFleet, (fixedTailFrame merge (n + 1)).2.2.2, tickKeepsOrdinaryDrain]
    exact ⟨drain.trans prior.1, prior.2⟩

private theorem fixedTailNoDrain (merge : OpaqueMerge.State) (n issue : Nat) (old target : OpaqueModeDrain.Mode) :
    ((fixedTailState merge (n + 1)).native.drain.ledger (fixedTailState merge (n + 1)).fleet issue).phase ≠
      .draining old target := by
  obtain ⟨drain, rows⟩ := fixedTailInstalled merge n
  change (NativeDrain.world (fixedTailState merge (n + 1)).fleet).dispatch.issues =
    (NativeDrain.world (fixedLateFinished merge).fleet).dispatch.issues at rows
  unfold NativeDrain.State.ledger
  rw [drain, rows, fixedFinishedControl]
  by_cases root : issue = 0
  · subst issue
    simp [put]
  · simp only [put, ite_eq_right root, Option.getD_none]
    cases (NativeDrain.world (fixedLateFinished merge).fleet).dispatch.issues issue <;> intro h <;> cases h

private theorem fixedOnlyRecordedGrant (merge : OpaqueMerge.State) (n : Nat) :
    ∀ req, RuleRunner.RequestRecorded (fixedTailState merge n) req → req = .grant 3 := by
  intro req recorded
  have grants (m : Nat) : (fleet (fixedTailState merge m)).grants = (fleet (fixedCut merge)).grants := by
    induction m with
    | zero => rfl
    | succ m prior => cases m <;> first | rfl | exact prior
  have quiet := fixedTailTimedQuiet merge n
  cases req with
  | work id => exact (recorded (quiet.work id)).elim
  | terminal id => exact (recorded (quiet.terminal id)).elim
  | parent key => exact (recorded (quiet.parentPending key)).elim
  | grant id =>
    by_cases same : id = 3
    · subst id
      rfl
    · change (fleet (fixedTailState merge n)).grants id ≠ none at recorded
      rw [grants] at recorded
      change put (fun _ => none) 3 (some _) id ≠ none at recorded
      simp [put, same] at recorded

private theorem growingScopedNeverRecurrent (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    {selects} (need : ScopedNeed selects) (n : Nat) :
    ¬ Recurs (fun k => NativeOffer ((growingLateTail merge sender).policy k)
      ⟨lateTailState merge k, sender⟩ .dispatch (selects (lateTailState merge k))) n := by
  intro recurring
  cases need with
  | conclusion issue epoch =>
    obtain ⟨m, _, _, chosen⟩ := growingLateTailConclusionFair merge sender issue epoch n (by
      intro k later
      obtain ⟨m, past, e, t, selector, edge, urgent⟩ := recurring k later
      refine ⟨m, past, e, t, ?_, edge, urgent⟩
      rcases selector with native | abort | ⟨attached, _⟩
      · exact Or.inl native
      · exact Or.inr (Or.inl abort)
      · rw [(growingTailQuietOffers merge m).attached] at attached
        cases attached)
    have notDrain (e : NativeDrain.Event) : (growingLateTail merge sender).event m ≠ .drain e := by
      rcases (growingLateTailEventCases merge sender m).2.2 with ⟨_, _, _, _, label⟩ | ⟨_, _, label⟩ | label <;>
        rw [label] <;> intro h <;> cases h
    rcases chosen with ⟨_, finish⟩ | abort | ⟨bound, _⟩
    · exact notDrain _ finish
    · exact notDrain _ abort
    · cases bound
  | nativeDisposition issue epoch address source =>
    obtain ⟨m, _, _, _, selector, _, _⟩ := recurring n (Nat.le_refl _)
    obtain ⟨⟨old, target, phase⟩, _, found, missing, _⟩ := selector
    by_cases root : issue = 0
    · subst issue
      change ((lateTailState merge m).native.drain.rows 0).effects address = some source at found
      change ((lateTailState merge m).native.drain.rows 0).dispositions address = none at missing
      rw [lateTailOrdinaryDrain] at found missing
      obtain ⟨_, handled⟩ := rootOrdinaryAlreadyDisposed merge address source found
      rw [missing] at handled
      cases handled
    · exact offRootDrainAbsent merge m issue root old target phase
  | attachedDisposition issue epoch source =>
    obtain ⟨m, _, _, _, selector, _, _⟩ := recurring n (Nat.le_refl _)
    have attached := selector.1
    rw [(growingTailQuietOffers merge m).attached] at attached
    cases attached
  | dutyDisposition issue epoch duty =>
    let bound := match duty with | .work id => 3 * (id + 1) | _ => 0
    obtain ⟨m, past, ⟨e, t, ⟨record, _, offered⟩, _, _⟩⟩ := recurring (max n bound) (Nat.le_max_left ..)
    have facts := offered
    obtain ⟨_, _, epochAt, _, target, phase, _⟩ := facts
    by_cases root : issue = 0
    · subst issue
      have installed : ((lateTailState merge m).native.drain.ledger (lateTailState merge m).fleet 0).epoch = 1 := by
        unfold NativeDrain.State.ledger
        rw [lateTailControl]
        rfl
      have first : epoch = 0 := by omega
      rw [first] at offered
      cases duty with
      | work id =>
        have afterBound : 3 * (id + 1) ≤ m := Nat.le_trans (Nat.le_max_right n bound) past
        exact pastWorkNoOffer merge m id (by omega) record offered
      | refusal id => exact nonWorkNoOffer merge m (.refusal id) (by intro _ h; cases h) record offered
      | parent key => exact nonWorkNoOffer merge m (.parent key) (by intro _ h; cases h) record offered
    · exact offRootDrainAbsent merge m issue root .a2 target phase
  | rejectDecision id decision =>
    obtain ⟨m, _, e, _, selector, _, _⟩ := recurring n (Nat.le_refl _)
    exact (growingTailQuietOffers merge m).noReject id decision e selector

private theorem fixedScopedNeverRecurrent (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    {selects} (need : ScopedNeed selects) (n : Nat) :
    ¬ Recurs (fun k => NativeOffer ((fixedLateTail merge sender).policy k)
      ⟨fixedTailState merge k, sender⟩ .dispatch (selects (fixedTailState merge k))) n := by
  intro recurring
  obtain ⟨sample, past, e, _, selector, edge, _⟩ := recurring (n + 1) (by omega)
  cases sample with
  | zero => omega
  | succ sample =>
    cases need with
    | conclusion issue epoch =>
      rcases selector with ⟨target, rfl⟩ | rfl | ⟨attached, _⟩
      · cases edge
        cases ‹NativeDrain.Step _ _ _ _ _ _›
        exact fixedTailNoDrain merge sample issue _ _ (by assumption)
      · cases edge
        cases ‹NativeDrain.Step _ _ _ _ _ _›
        exact fixedTailNoDrain merge sample issue _ _ (by assumption)
      · rw [(fixedTailQuietOffers merge (sample + 1)).attached] at attached
        cases attached
    | nativeDisposition issue _ _ _ =>
      obtain ⟨⟨old, target, phase⟩, _⟩ := selector
      exact fixedTailNoDrain merge sample issue old target phase
    | attachedDisposition _ _ _ =>
      have attached := selector.1
      rw [(fixedTailQuietOffers merge (sample + 1)).attached] at attached
      cases attached
    | dutyDisposition issue epoch duty =>
      obtain ⟨_, _, _, _, _, _, target, phase, _⟩ := selector
      exact fixedTailNoDrain merge sample issue .a2 target phase
    | rejectDecision id decision =>
      exact (fixedTailQuietOffers merge (sample + 1)).noReject id decision e selector

theorem growingLateTailDrainsQuietly (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    (settled : sender.reply (.grant 3) ≠ none)
    (wireEmpty : ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none) :
    DrainsQuietly (growingLateTail merge sender) := by
  refine ⟨?_, growingScopedNeverRecurrent merge sender, ?_, ?_,
    growingLateTailClockRuns merge sender, growingLateTailReleaseFair merge sender⟩
  · intro p selects need n recur
    obtain ⟨m, _, offered⟩ := recur n (Nat.le_refl _)
    rw [lateTailPolicy] at offered
    exact (growingTailQuietOffers merge m).noNative (growingTailTimedQuiet merge m).noPlain need sender offered
  · intro p action need n recur
    obtain ⟨m, _, next, edge, _⟩ := recur n (Nat.le_refl _)
    exact settledGrantDisablesSenderService _ sender 3 (tailOnlyRecordedGrant merge m) settled wireEmpty need
      ⟨next, edge, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, lateTailQuiet]))⟩
  · intro duty attempt n recur
    obtain ⟨m, _, offered⟩ := recur n (Nat.le_refl _)
    exact (growingTailQuietOffers merge m).noDuty offered

theorem fixedLateTailDrainsQuietly (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState)
    (settled : sender.reply (.grant 3) ≠ none)
    (wireEmpty : ∀ req, sender.offered req = none ∧ sender.arrived req = none ∧ sender.expired req = none) :
    DrainsQuietly (fixedLateTail merge sender) := by
  refine ⟨?_, fixedScopedNeverRecurrent merge sender, ?_, ?_, fixedLateTailClockRuns merge sender, ?_⟩
  · intro p selects need n recur
    obtain ⟨m, _, offered⟩ := recur n (Nat.le_refl _)
    have policy : (fixedLateTail merge sender).policy m = Original := by simp [Runner.policy, fixedLateTail]
    rw [policy] at offered
    exact (fixedTailQuietOffers merge m).noNative (fixedTailTimedQuiet merge m).noPlain need sender offered
  · intro p action need n recur
    obtain ⟨m, _, next, edge, _⟩ := recur n (Nat.le_refl _)
    have quiet := (fixedTailFrame merge m).2.2.1
    exact settledGrantDisablesSenderService _ sender 3 (fixedOnlyRecordedGrant merge m) settled wireEmpty need
      ⟨next, edge, Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩
  · intro duty attempt n recur
    obtain ⟨m, _, offered⟩ := recur n (Nat.le_refl _)
    exact (fixedTailQuietOffers merge m).noDuty offered
  · intro m ep live _
    exact ((fixedTailTimedQuiet merge m).release ep live).elim

#print axioms growingLateTailDrainsQuietly
#print axioms fixedLateTailDrainsQuietly

theorem fixedTailNoArchitectExit (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (n : Nat) :
    let s := (fixedLateTail merge sender).state n
    (∃ x, (world s).dispatch.issues 0 = some x ∧ x.key 0 = ⟨0, 0⟩ ∧ x.closed = none ∧ x.stopped = none) ∧
    (∀ id, s.fleet.starts id = none) ∧ (world s).daemon.personWaits 0 = none ∧
    (∀ episode, (fleet s).release ≠ .active episode) ∧
    s.gap = none ∧ (s.native.drain.ledger s.fleet 0).process ≠ .crashed := by
  dsimp only
  have timed := fixedTailTimedQuiet merge n
  have other := fixedTailQuietOffers merge n
  refine ⟨?_, timed.starts, timed.waits 0, timed.release, other.gap, other.running 0⟩
  cases n with
  | zero => exact ⟨fixedCheckedRow, rfl, rfl, rfl, rfl⟩
  | succ n =>
    refine ⟨{ fixedCheckedRow with stepless := false }, ?_, rfl, rfl, rfl⟩
    change (world (fixedTailState merge (n + 1))).dispatch.issues 0 = _
    rw [(fixedTailInstalled merge n).2]
    rfl

/-- A correctly concluded later cutover is not a launch or an issue
replacement. The old architect branch does not count it as an exit. -/
theorem originalPreFenceMisclassified (merge : OpaqueMerge.State) (r : Runner Original) (b : Boundary)
    (state : r.state 4 = RuleRunner.grantLaunchState merge 4)
    (joint : JointLaunchAvailability r b (.architect lateKey))
    (noReplace : ∀ m ≥ 4, ¬ IssueReplaced r m lateKey)
    (noRelease : ∀ m ≥ 4, ∀ ep, (fleet (r.state m)).release ≠ .active ep)
    (noWait : ∀ m ≥ 4, (world (r.state m)).daemon.personWaits 0 = none)
    (noStart : ∀ m ≥ 4, ∀ id, (r.state m).fleet.starts id = none) : ¬ r9B r b := by
  have preRow : (world (r.state 4)).dispatch.issues 0 = some { oldRow with modeEpoch := 0 } := by rw [state]; rfl
  have held : Working (r.state 4) lateKey := by
    rw [state]
    exact Or.inl ⟨frozenReservation, List.mem_singleton.mpr rfl, rfl, Or.inr ⟨_, rfl⟩⟩
  have noReleaseAt (m : Nat) (later : 4 ≤ m) : ¬ LiveRelease r m lateKey := by
    rintro ⟨_, _, _, ep, _, _, active, _⟩
    exact noRelease m later ep active
  have noCandidate (since : Nat) : ¬ (r.state 4).native.choice.candidate lateKey since := by
    rw [state]
    intro c
    rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
    · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
      · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
        · rcases c with ⟨c, _⟩ | ⟨⟨_, _, _, h⟩, _, _, _⟩
          · exact c
          · cases h
        · cases h
      · cases h
    · cases h
  intro clause
  rcases clause.1 4 lateKey { oldRow with modeEpoch := 0 } held preRow rfl
      (by intro h; cases h) (by intro _ h; cases h) with exec | release | wait | draining | legacy
  · rcases exec with grant | architect | pending | wake | terminal | work | live | worker | choice
    · unfold PendingGrant at grant
      rw [state] at grant
      obtain ⟨res, member, _, _, _, unanswered, _⟩ := grant
      change res ∈ [frozenReservation] at member
      obtain rfl := List.mem_singleton.mp member
      cases unanswered
    · obtain ⟨_, m, later, outcome⟩ := architect
      rcases outcome with replaced | paused | started | ⟨_, waiting, _⟩
      · exact noReplace m later replaced
      · exact noReleaseAt m later paused
      · obtain ⟨id, _, written, _⟩ := started joint
        have existsStart := written.1.2.1
        rw [noStart (m + 1) (by omega) id] at existsStart
        cases existsStart
      · obtain ⟨_, _, _, _, accepted, _⟩ := waiting
        change (world (r.state m)).daemon.personWaits 0 = _ at accepted
        rw [noWait m later] at accepted
        cases accepted
    · rw [state] at pending
      obtain ⟨_, _, absent, _⟩ := pending
      cases absent
    · rw [state] at wake
      obtain ⟨_, ⟨_, absent, _⟩, _⟩ := wake
      cases absent
    · rw [state] at terminal
      obtain ⟨_, _, absent, _⟩ := terminal
      cases absent
    · rw [state] at work
      obtain ⟨_, _, absent, _⟩ := work
      cases absent
    · rw [state] at live
      obtain ⟨_, ⟨_, absent⟩, _⟩ := live
      cases absent
    · rw [state] at worker
      obtain ⟨_, owed, _⟩ := worker
      obtain ⟨_, _, absent, _⟩ := owed.2.2.2.2
      cases absent
    · obtain ⟨since, candidate, _⟩ := choice
      exact noCandidate since candidate
  · exact noReleaseAt 4 (by decide) release
  · rw [state] at wait
    obtain ⟨_, ⟨_, absent, _⟩, _⟩ := wait
    cases absent
  · obtain ⟨_, _, _, _, _, _, _, _, phase, _⟩ := draining
    rw [state] at phase
    cases phase
  · obtain ⟨x, _, found, _, oldMode, _⟩ := legacy
    have identity := Option.some.inj (preRow.symm.trans found)
    subst x
    cases oldMode

#print axioms originalPreFenceMisclassified

end
end Engine.V7.Contracts.Proofs.R9
