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
      drain := s.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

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
  have fence : RuleRunner.Step Original authored .dispatch (.drain (.fence 0 .a1)) down :=
    .drain authored rfl (.fence _ _ 0 root .a2 .a1 rfl (by intro impossible; cases impossible)
      rfl rfl rfl (by decide)) (by intro _ impossible; cases impossible)
      (Or.inr (Or.inr (by intro impossible; cases impossible))) trivial
  have cancel : RuleRunner.Step Original down .dispatch (.drain (.cancel 0 address)) done :=
    .drain down rfl (.cancel _ _ 0 address stamp
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ (by intro impossible; cases impossible)
      (by intro _ impossible; cases impossible)) (by intro _ impossible; cases impossible)
      (Or.inr (Or.inl rfl)) trivial
  refine ⟨s, authored, down, done, path 8 (by decide), authorAsk merge, fence, cancel,
    rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, rfl, rfl, ?_, ?_⟩
  · exact ⟨ask, root, .a2, .a1, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
      (show 0 < 1 by decide), rfl, rfl, rfl, rfl⟩
  · rintro ⟨_, _, _, _, other, _⟩
    cases other

#print axioms authoredAskCancelsAtSameRunFence

/-- The exact native cancellation is a disposition, not a successful ask
publication. `authoredAskCancelsAtSameRunFence` supplies the underlying
configured history and rejects an adjacent numeric request ID. -/
theorem typedAskCancellationIsARecoveryDisposition {rules : Rules} (r : Runner rules)
    (input : InputTrace) (origin n issue id : Nat)
    (exactEdge : AskCancellationAt r origin n issue id) :
    DispositionAt r (project r input) origin n issue (.ask id) .cancelled :=
  Or.inr ⟨id, rfl, exactEdge⟩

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
  have fence : RuleRunner.Step Original signed .dispatch (.drain (.fence 0 .a1)) down :=
    .drain signed rfl (.fence _ _ 0 root .a2 .a1 rfl (by intro impossible; cases impossible)
      rfl rfl rfl (by decide)) (by intro _ impossible; cases impossible)
      (Or.inr (Or.inr (by intro impossible; cases impossible))) trivial
  have transfer : RuleRunner.Step Original down .dispatch (.drain (.transfer 0 address 8)) done :=
    .drain down rfl (.transfer _ _ 0 address stamp 8 { root with modeEpoch := 1 } 1
      ⟨(by intro impossible; cases impossible), .a2, .a1, rfl⟩
      ⟨⟨rfl, rfl, rfl, by decide⟩, rfl⟩ rfl (by decide) rfl rfl
      (by intro _ impossible; cases impossible) (by intro impossible; cases impossible)
      (by intro _ impossible; cases impossible)) (by intro _ impossible; cases impossible)
      (Or.inr (Or.inl rfl)) trivial
  exact ⟨s, signed, down, done, path 8 (by decide), authorAsk merge, fence, transfer,
    rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, rfl, rfl, ⟨_, rfl, rfl⟩⟩

#print axioms authoredAskCarriesAtSameRunFence

/-- Carry is not one of the disposition alternatives for an authored ask.
This only rules out the transfer edge, not what happens on its continuation. -/
theorem askTransferEdgeIsNotARecoveryDisposition {rules : Rules} (r : Runner rules)
    (input : InputTrace) (origin n issue id owed : Nat) (signed : PersonAsk)
    (authored : (world (r.state origin)).agents.personAskIntents id = some signed)
    (carried : r.event n = .drain (.transfer issue (.personAsk, id) owed))
    (noAsk : (world (r.state (n+1))).dispatch.personAsks id = none)
    (notReplaced : ¬ IssueReplaced r n signed.key) :
    ∀ outcome, ¬ DispositionAt r (project r input) origin n issue (.ask id) outcome := by
  intro outcome disposition
  cases outcome with
  | committed =>
    change (∃ value, (world (r.state n)).dispatch.personAsks id = none ∧
      (world (r.state (n+1))).dispatch.personAsks id = some value ∧ value.key.issue = issue) at disposition
    obtain ⟨_, _, published, _⟩ := disposition
    rw [noAsk] at published
    cases published
  | refused =>
    obtain ⟨_, _, impossible, _⟩ := disposition
    cases impossible
  | failed =>
    obtain ⟨_, _, impossible, _⟩ := disposition
    cases impossible
  | cancelled =>
    rcases disposition with ⟨_, _, impossible, _⟩ | ⟨askId, _, _, label, _⟩
    · cases impossible
    · rw [carried] at label
      cases label
  | obsolete =>
    obtain ⟨key, ⟨value, found, same, _⟩, replaced⟩ := disposition
    have exactValue := Option.some.inj (authored.symm.trans found)
    subst value
    exact notReplaced (same.symm ▸ replaced)

#print axioms askTransferEdgeIsNotARecoveryDisposition

end Engine.V7.Contracts.Proofs.R9ARecovery
