import Engine.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def root : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ask : PersonAsk := ⟨key, 4, .workDecision 7⟩
private abbrev askEvent : TimedFleet.Event := .base (.engine (.engine (.authorAsk 5 3)))
private abbrev address : NativeDrain.Addr := (.personAsk, 5)
private def stamp : OpaqueModeDrain.Effect := ⟨5, .personAsk, .a2, 0⟩

private def authored (s : RuleRunner.State) : RuleRunner.State :=
  let x := world s
  let w := { x with agents := { x.agents with personAskIntents := put x.agents.personAskIntents 5 (some ask) } }
  let f := { s.fleet with fleet := { fleet s with engine := { (fleet s).engine with world := w } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet askEvent f }

private theorem authorAsk (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (R9.dutyDepartureState merge 8) .agent (.fleet askEvent)
      (authored (R9.dutyDepartureState merge 8)) := by
  let s := R9.dutyDepartureState merge 8
  let t := authored s
  have held : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have move : Move (world s) .agent (.authorAsk 5 3) (world t) :=
    .authorAsk _ 5 0 3 ask root rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)
  have native : Original.permitsNativeFleet s askEvent t.fleet :=
    ⟨trivial, ask, rfl, ⟨root, rfl, rfl, Or.inl rfl⟩, held, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨root, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  have drain : Original.permitsDrainFleet s askEvent t.fleet := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      change (if decide (5 = id ∧ (world s).agents.personAskIntents id = none) &&
        ((world t).agents.personAskIntents id).any (fun a => decide (a.key.issue = i)) then
        (world s).dispatch.issues i |>.map (fun x => ⟨id, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩)
        else none) = some effect at captured
      by_cases exactId : id = 5
      · subst id
        by_cases exactIssue : i = 0
        · subst i
          have exactStamp : stamp = effect := Option.some.inj captured
          subst effect
          exact ⟨rfl, rfl, root, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
        · have stored : (world t).agents.personAskIntents 5 = some ask := rfl
          rw [stored] at captured
          simp [ask, key, Ne.symm exactIssue] at captured
      · simp [Ne.symm exactId] at captured
    · rintro _ ⟨kind, _⟩ written
      cases kind <;> cases written
  exact .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move rfl)
    trivial trivial) trivial trivial)) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) native drain

private noncomputable def fenced (s : RuleRunner.State) : RuleRunner.State :=
  let f := NativeDrain.reflect s.fleet 0 root .a2 1
  { s with fleet := f, native := { s.native with
      drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem askFixtureFence (merge : OpaqueMerge.State) :
    let s := authored (R9.dutyDepartureState merge 8)
    RuleRunner.Step Original s .dispatch (.drain (.fence 0 .a1)) (fenced s) := by
  dsimp only
  exact .drain _ rfl (.fence _ _ 0 root .a2 .a1 rfl (by intro impossible; cases impossible)
    rfl rfl rfl (by decide)) (by intro _ impossible; cases impossible)
    (Or.inr (Or.inr (by intro impossible; cases impossible))) trivial

private noncomputable def cancelled (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := { s.native with
      drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose address .cancelled)
      dutyDrain := Original.afterNativeDutyDrain s 0 s.fleet (.cancel 0 address) } }

/-- The original configured runner can cancel the exact authored ask at a
mode fence, without answering it or replacing its issue run. -/
theorem authoredAskCancelsAtSameRunFence (merge : OpaqueMerge.State) :
    ∃ before signed guarded discarded : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .agent (.fleet askEvent) signed ∧
      RuleRunner.Step Original signed .dispatch (.drain (.fence 0 .a1)) guarded ∧
      RuleRunner.Step Original guarded .dispatch (.drain (.cancel 0 address)) discarded ∧
      (world before).agents.personAskIntents 5 = none ∧
      (world signed).agents.personAskIntents 5 = some ask ∧
      (world discarded).agents.personAskIntents 5 = some ask ∧
      (world discarded).dispatch.personAsks 5 = none ∧
      discarded.fleet.current key ∧ discarded.native.limits.isSome = true ∧
      (discarded.native.drain.rows 0).dispositions address = some .cancelled ∧
      AskDrainCancellation signed guarded discarded 0 5 ∧
      ¬ AskDrainCancellation signed guarded discarded 0 6 := by
  let s := R9.dutyDepartureState merge 8
  let authored := authored s
  let down := fenced authored
  let done := cancelled down
  have path (n : Nat) (through : n ≤ 8) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n ih => exact .next (ih (by omega)) (R9.dutyDeparturePrefixEdge merge n (by omega)).1
  have fence := askFixtureFence merge
  have cancel : RuleRunner.Step Original down .dispatch (.drain (.cancel 0 address)) done :=
    .drain down rfl (.cancel _ _ 0 address stamp
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ (by intro guarded; rcases guarded with bad | bad <;> cases bad)
      (by intro _ impossible; cases impossible)) (by intro _ impossible; cases impossible)
      (Or.inr (Or.inl rfl)) trivial
  refine ⟨s, authored, down, done, path 8 (by decide), authorAsk merge, fence, cancel,
    rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, rfl, rfl, ?_, ?_⟩
  · exact ⟨ask, stamp, rfl, ⟨rfl, ask, root, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, rfl,
      ⟨{ root with modeEpoch := 1 }, .a2, .a1, rfl, rfl, rfl, rfl, (show 0 < 1 by decide),
        rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩⟩
  · rintro ⟨_, _, other, _⟩
    cases other

#print axioms authoredAskCancelsAtSameRunFence

/-- The exact native cancellation is a disposition, not a successful ask
publication. `authoredAskCancelsAtSameRunFence` supplies the underlying
configured history and rejects an adjacent numeric request ID. -/
theorem typedAskCancellationIsARecoveryDisposition {rules : Rules} (r : Runner rules)
    (input : InputTrace) (origin n issue id : Nat)
    (exactEdge : AskCancellationAt r origin n issue id) :
    DispositionAt r (project r input) origin n issue (.ask id) .cancelled :=
  Or.inr (Or.inl ⟨id, rfl, exactEdge⟩)

#print axioms typedAskCancellationIsARecoveryDisposition

private noncomputable def carried (s : RuleRunner.State) : RuleRunner.State :=
  let f := NativeDrain.writeObligation s.fleet 8 ⟨key, s.fleet.now, 1⟩
  { s with fleet := f, native := { s.native with
      drain := s.native.drain.setRows 0 { (s.native.drain.rows 0).dispose address (.transferred none) with
        transfers := put (s.native.drain.rows 0).transfers address (some 8) }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.transfer 0 address 8)
      choice := s.native.captureChoice s.fleet f } }

/-- The same configured authored ask can instead be carried. This creates
the named work obligation but neither publishes nor cancels the ask. -/
theorem authoredAskCarriesAtSameRunFence (merge : OpaqueMerge.State) :
    ∃ before signed guarded transferred : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .agent (.fleet askEvent) signed ∧
      RuleRunner.Step Original signed .dispatch (.drain (.fence 0 .a1)) guarded ∧
      RuleRunner.Step Original guarded .dispatch (.drain (.transfer 0 address 8)) transferred ∧
      (world transferred).dispatch.personAsks 5 = none ∧ transferred.fleet.current key ∧
      (transferred.native.drain.rows 0).dispositions address = some (.transferred none) ∧
      (transferred.native.drain.rows 0).transfers address = some 8 ∧
      RecoveryActionStamp signed guarded 0 (.ask 5) key stamp ∧
      NativeRecoveryDrainRecord guarded transferred key stamp (.transferred none) ∧
      ¬ RecoveryActionStamp signed guarded 0 (.ask 5) key { stamp with kind := .workDecision } ∧
      ¬ NativeRecoveryDrainRecord guarded transferred key stamp .completed ∧
      ∃ owed, (world transferred).dispatch.obligations 8 = some owed ∧ owed.key = key := by
  let s := R9.dutyDepartureState merge 8
  let signed := authored s
  let down := fenced signed
  let done := carried down
  have path (n : Nat) (through : n ≤ 8) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n ih => exact .next (ih (by omega)) (R9.dutyDeparturePrefixEdge merge n (by omega)).1
  have fence := askFixtureFence merge
  have transfer : RuleRunner.Step Original down .dispatch (.drain (.transfer 0 address 8)) done :=
    .drain down rfl (.transfer _ _ 0 address stamp 8 { root with modeEpoch := 1 } 1
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ rfl (by decide) rfl rfl
      (by intro _ impossible; cases impossible) (by intro guarded; rcases guarded with bad | bad <;> cases bad)
      (by intro _ impossible; cases impossible)) (by intro _ impossible; cases impossible)
      (Or.inr (Or.inl rfl)) trivial
  refine ⟨s, signed, down, done, path 8 (by decide), authorAsk merge, fence, transfer,
    rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, rfl, rfl,
    ⟨rfl, ask, root, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩, ?_, ?_, ?_, ⟨_, rfl, rfl⟩⟩
  · exact ⟨{ root with modeEpoch := 1 }, .a2, .a1, rfl, rfl, rfl, rfl, (show 0 < 1 by decide),
      rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
      8, _, by decide, rfl, rfl, rfl, rfl, rfl, rfl, trivial⟩
  · rintro ⟨_, _, _, _, _, _, _, _, wrong, _⟩
    cases wrong
  · rintro ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, wrong, _⟩
    cases wrong

#print axioms authoredAskCarriesAtSameRunFence

private abbrev grantAddr : NativeDrain.Addr := (.admissionGrant 0, 3)
private abbrev startAddr : NativeDrain.Addr := (.start, 3)
private abbrev executionAddr : NativeDrain.Addr := (.executionGrant, 3)

private def completeOld (s : RuleRunner.State) (addr : NativeDrain.Addr) : RuleRunner.State :=
  let drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose addr .completed)
  { s with native := { s.native with drain } }

private theorem completeOldEdge (s : RuleRunner.State) (addr : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (untracked : s.gap = none) (unattached : s.modeIssue = none)
    (draining : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openRow : NativeDrain.Open s.native.drain 0 addr effect)
    (receipt : (s.native.drain.rows 0).receipts addr = some 0)
    (earlier : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect 0) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 addr)) (completeOld s addr) := by
  have route : s.keepsMode s.fleet := by intro _ attached; rw [unattached] at attached; cases attached
  simpa only [completeOld, untracked, Option.map_none, RuleRunner.Rules.afterNativeDutyDrain] using
    (RuleRunner.Step.drain (rules := Original) s rfl
      (.complete _ _ 0 addr effect 0 draining openRow receipt earlier settled) route (Or.inr (Or.inl rfl)) trivial)

private noncomputable def transferredAsk (merge : OpaqueMerge.State) : RuleRunner.State :=
  carried (fenced (authored (R9.dutyDepartureState merge 8)))

private noncomputable def settledAsk (merge : OpaqueMerge.State) : RuleRunner.State :=
  completeOld (completeOld (completeOld (transferredAsk merge) grantAddr) startAddr) executionAddr

private theorem oldAddresses (merge : OpaqueMerge.State) (addr : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (present : ((settledAsk merge).native.drain.rows 0).effects addr = some effect) :
    addr = grantAddr ∨ addr = startAddr ∨ addr = executionAddr ∨ addr = address := by
  obtain ⟨kind, id⟩ := addr
  cases kind <;> try cases present
  case admissionGrant generation =>
    by_cases same : id = 3
    · subst id
      by_cases gen : generation = 0
      · subst generation
        exact Or.inl rfl
      · change (if decide (0 = generation) then _ else none).orElse (fun _ => none) = some effect at present
        simp [Ne.symm gen] at present
    · change (if decide (3 = id ∧ _) && _ && _ then _ else none).orElse (fun _ => none) = some effect at present
      simp [Ne.symm same] at present
  case start =>
    by_cases same : id = 3
    · subst id
      exact Or.inr (Or.inl rfl)
    · change (if decide (3 = id ∧ _) && _ then _ else none).orElse (fun _ => none) = some effect at present
      simp [Ne.symm same] at present
  case executionGrant =>
    by_cases same : id = 3
    · subst id
      exact Or.inr (Or.inr (Or.inl rfl))
    · change (if id = 3 then _ else none).orElse (fun _ => none) = some effect at present
      simp [same] at present
  case personAsk =>
    by_cases same : id = 5
    · subst id
      exact Or.inr (Or.inr (Or.inr rfl))
    · change (if decide (5 = id ∧ _) && _ then _ else none).orElse (fun _ => none) = some effect at present
      simp [Ne.symm same] at present

/-- The carried ask's successor is still the exact inherited obligation
when the real switch installs the new mode. Before the switch the issue is
still draining, even though the transfer has already been recorded. -/
theorem transferredAskInstallsExactSuccessor (merge : OpaqueMerge.State) :
    let transferred := transferredAsk merge
    let settled := settledAsk merge
    (transferred.native.drain.ledger transferred.fleet 0).phase = .draining .a2 .a1 ∧
    RuleRunner.Path Original transferred settled ∧
    ∃ installed, RuleRunner.Step Original settled .dispatch (.drain (.finishSwitch 0 1 .a1)) installed ∧
      (installed.native.drain.ledger installed.fleet 0).phase = .active .a1 ∧
      (installed.native.drain.ledger installed.fleet 0).epoch = 1 ∧
      (installed.native.drain.rows 0).transfers address = some 8 ∧
      (world transferred).dispatch.obligations 8 = (world installed).dispatch.obligations 8 ∧
      installed.native.dutyDrain.inherited (0, 0, .work 8) =
        some (address, ⟨key, transferred.fleet.now, 1, none⟩) := by
  let s := transferredAsk merge
  let completeGrant := completeOld s grantAddr
  let completeStart := completeOld completeGrant startAddr
  let covered := settledAsk merge
  have a := completeOldEdge s grantAddr ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (show 0 < 1 by decide)
      (by intro impossible; cases impossible)
  have b := completeOldEdge completeGrant startAddr ⟨3, .start, .a2, 0⟩ rfl rfl
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (show 0 < 1 by decide)
      (by intro _; exact ⟨rfl, _, _, .running, rfl, rfl, rfl, rfl, by decide, rfl⟩)
  have c := completeOldEdge completeStart executionAddr ⟨3, .executionGrant, .a2, 0⟩ rfl rfl
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨rfl, rfl, rfl, by decide⟩ rfl (show 0 < 1 by decide)
      (by intro impossible; cases impossible)
  have ready : (covered.native.drain.ledger covered.fleet 0).covered := by
    intro addr effect found
    rcases oldAddresses merge addr effect found with rfl | rfl | rfl | rfl
    · exact ⟨.completed, rfl⟩
    · exact ⟨.completed, rfl⟩
    · exact ⟨.completed, rfl⟩
    · exact ⟨.transferred none, rfl⟩
  have noGrant (id : Nat) : ¬ NativeDrain.HeldPendingGrant covered.fleet 0 id := by
    rintro ⟨res, held, idEq, _, _, _, pending, _⟩
    change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
    have same := List.mem_singleton.mp held
    subst res
    change 3 = id at idEq
    subst id
    cases pending
  have sourceCovered : (covered.native.dutyDrain).covered covered.fleet 0 .a2 0 := by
    constructor
    · intro duty debt found
      rw [NativeDutyDrain.State.frozenCut rfl] at found
      cases duty <;> cases found
    · intro _ _ found
      cases found
  let finalFleet := NativeDrain.reflect covered.fleet 0 { root with modeEpoch := 1 } .a1 1
  let final := { covered with fleet := finalFleet, native := { covered.native with
    drain := covered.native.drain.setControl 0 { phase := .active .a1, epoch := 1 }
    dutyDrain := Original.afterNativeDutyDrain covered 0 finalFleet (.finishSwitch 0 1 .a1) } }
  have actual := NativeDrain.Step.finishSwitch covered.native.drain covered.fleet 0
    { root with modeEpoch := 1 } .a2 .a1 1 rfl (by intro impossible; cases impossible)
    rfl rfl rfl (covered.native.drain.coveredAtSwitchOfNoneHeld _ _ _ ready noGrant)
  have noHandover := covered.native.drain.handoverGrantsNoneHeld covered.fleet 0 .a1 1 noGrant
  rw [noHandover] at actual
  refine ⟨rfl, .next (.next (.next .initial a) b) c, final, ?_, rfl, rfl, rfl, rfl, rfl⟩
  exact .drain covered rfl actual (by intro _ impossible; cases impossible)
    (Or.inr (Or.inr (by intro impossible; cases impossible))) (Or.inr (Or.inr sourceCovered))

#print axioms transferredAskInstallsExactSuccessor

/-- A later clock tick can retain a finished record but cannot count as the
actual disposition edge. Transfer requires the installing compare-and-set. -/
theorem tickIsNotANativeActionDisposition {rules : Rules} (r : Runner rules)
    (input : InputTrace) (origin n issue : Nat) (action : ActionId)
    (tick : r.event n = .fleet .tick) :
    ¬ DispositionAt r (project r input) origin n issue action .drained := by
  rintro ⟨write, key, stamp, outcome, _, _, _, _, ⟨selected, _⟩, edge, _⟩
  cases outcome with
  | completed =>
    change write = n at edge
    subst write
    obtain ⟨_, event⟩ := selected
    rw [tick] at event
    cases event
  | cancelled =>
    change write = n at edge
    subst write
    rcases selected with ⟨_, event⟩ | ⟨_, _, event⟩ <;> rw [tick] at event <;> cases event
  | transferred deadline =>
    obtain ⟨_, _, _, _, abort, _, installed, _⟩ := edge
    rcases installed.2.1 with event | ⟨_, event⟩ <;> cases abort <;> rw [tick] at event <;> cases event
  | grantHandedOver generation => exact selected

#print axioms tickIsNotANativeActionDisposition

end Engine.V7.Contracts.Proofs.R9ARecovery
