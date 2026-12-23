import Engine.Proofs.R9.DrainOwedCut
import Engine.Proofs.FairContinuation.Prefix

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


private def rebasedCheckBasis (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := markGrowing (readyDrainCut merge)
  let w := world s
  let f := { s.fleet with fleet := { fleet s with engine := { (fleet s).engine with world :=
    { w with dispatch := { w.dispatch with issues := put w.dispatch.issues 0 (some readyRow) } } } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet basisLabel f }

private theorem basisEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step growing (markGrowing (readyDrainCut merge)) .dispatch (.fleet basisLabel) (rebasedCheckBasis merge) := by
  let s := markGrowing (readyDrainCut merge)
  let f := (rebasedCheckBasis merge).fleet
  have raw : TimedFleet.Step s.fleet .dispatch basisLabel f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.recordBasis _ 0 oldRow boundBasis rfl rfl) rfl)
      trivial trivial) trivial trivial
  have native : growing.permitsNativeFleet s basisLabel f := by
    refine ⟨trivial, fun before after old new => ?_⟩
    have first : oldRow = before := Option.some.inj old
    have second : readyRow = after := Option.some.inj new
    subst before
    subst after
    exact ⟨rfl, rfl⟩
  have drain : growing.permitsDrainFleet s basisLabel f := by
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

private def appendCheck (s : RuleRunner.State) (x : Issue) (i : Nat) : RuleRunner.State :=
  let f := NativeDuties.recordCheck s.fleet lateKey x (lateSubject i) (some .holds) i
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.check (lateSubject i)) lateKey i
    choice := s.native.captureChoice s.fleet f } }

private theorem appendCheckEdge (s : RuleRunner.State) (x : Issue) (i : Nat)
    (found : (world s).dispatch.issues 0 = some x) (same : x.key 0 = lateKey)
    (basis : x.closeBasis.issueRevision = x.row.basis.revision)
    (freshCheck : x.closeBasis.results (lateSubject i) = none)
    (freshOwed : NativeDuties.FreshOwed s.native.duties s.fleet i)
    (unattached : s.modeIssue = none) :
    RuleRunner.Step growing s .dispatch (.duties (.check lateKey (lateSubject i) (some .holds) i))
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

private theorem tickLateStep (s : RuleRunner.State) (unattached : s.modeIssue = none)
    (gap : s.gap = none) (quiet : s.native.pendingInput = none) (limits : Limits)
    (config : s.native.limits = some limits) :
    RuleRunner.Step growing s .daemon (.fleet .tick) (tickLate s) := by
  have native : growing.permitsNativeFleet s .tick (tickLate s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial⟩
  have drain : growing.permitsDrainFleet s .tick (tickLate s).fleet := by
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

private def seed (merge : OpaqueMerge.State) : Stage 0 := by
  let initial := rebasedCheckBasis merge
  let row := { readyRow with closeBasis := { boundBasis with
    results := put boundBasis.results (lateSubject 0) (some .holds) } }
  refine ⟨lateChecked merge, row, rfl, rfl, Or.inl rfl, rfl, rfl, rfl, rfl, rfl, rfl,
    ?_, ?_, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ => rfl, fun _ _ => rfl,
    lateDebt initial, rfl, lateCheckIsOpen merge, rfl⟩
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

private theorem previousStillEligible (p : Stage n) :
    NativeDutyDrain.eligible (checked p).fleet 0 (.work n) = some p.debt := by
  obtain ⟨source, issue, _, openDuty⟩ := NativeDutyDrain.eligibleSource p.eligible
  have oldRow : (world (checked p)).dispatch.obligations n = (world p.state).dispatch.obligations n := by
    change put (world p.state).dispatch.obligations (n + 1)
      (some ⟨lateKey, p.state.fleet.now, p.state.fleet.now + p.state.fleet.startLimit⟩) n = _
    simp [put]
  refine NativeDutyDrain.eligibleOfSource ?_ issue ?_ ?_
  · change ((world (checked p)).dispatch.obligations n).map _ = some p.debt
    rw [oldRow]
    exact source
  · rw [p.debtKey]
    exact checkedCurrent p
  · obtain ⟨row, found, key, undecided⟩ := openDuty
    exact ⟨row, oldRow.trans found, key, undecided⟩

private def carried (p : Stage n) : RuleRunner.State := carryLate (checked p) n p.debt

private def advance (p : Stage n) : Stage (n + 1) := by
  let t := tickLate (carried p)
  have limits : t.native.limits = some {} := p.limits
  refine ⟨t, nextRow p, checkedRow p, p.key, p.active, p.revision, ?_, limits, p.quiet, p.unattached, p.untracked,
    ?_, ?_, p.undecided, p.noSnapshot, p.noInherited, p.noDisposition, ?_, freshDebt p, rfl, checkedEligible p, p.grows⟩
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

private def growingPrefixOwner (n : Nat) : Part :=
  if n < 4 then RuleRunner.grantLaunchOwner n else .dispatch

private def growingPrefixEvent (n : Nat) : RuleRunner.Event :=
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
    simpa only [lateTailState, lateTailOwner, lateTailEvent, rem, div, next] using checkedIsActual (stage merge (sample / 3))
  · have div : (sample + 1) / 3 = sample / 3 := by omega
    have next : (sample + 1) % 3 = 2 := by omega
    simpa only [lateTailState, lateTailOwner, lateTailEvent, rem, div, next] using carriedIsActual (stage merge (sample / 3))
  · have div : (sample + 1) / 3 = sample / 3 + 1 := by omega
    have next : (sample + 1) % 3 = 0 := by omega
    simpa only [lateTailState, lateTailOwner, lateTailEvent, rem, div, next, stage] using advanceIsActual (stage merge (sample / 3))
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

#print axioms growingLatePrefix
#print axioms growingLateTail
#print axioms growingLateTailClockRuns

#print axioms recurringLateDutyRounds

#print axioms lateDutyObstructsReadyDrain

end
end Engine.V7.Contracts.Proofs.R9
