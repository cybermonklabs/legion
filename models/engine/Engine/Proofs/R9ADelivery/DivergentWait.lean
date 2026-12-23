import Engine.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue :=
  { row := ⟨.in_progress, true, ⟨2, 0⟩⟩
    closeBasis := {issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds)} }
private def ask : PersonAsk := ⟨key, 4, .workDecision 4⟩
private abbrev label (e : V6.Event) : TimedFleet.Event := .base (.engine (.engine e))
private def first (merge : OpaqueMerge.State) := R9.dutyDepartureState merge 10

private def update (s : RuleRunner.State) (e : V6.Event) (w : World) : RuleRunner.State :=
  let f := {s.fleet with fleet := {fleet s with engine := {(fleet s).engine with world := w}}}
  {s with fleet := f, native := s.native.captureFleet s.fleet (label e) f}

private def authored (s : RuleRunner.State) (id : Nat) :=
  update s (.authorAsk id 3) {(world s) with agents := {(world s).agents with
    personAskIntents := put (world s).agents.personAskIntents id (some ask)}}

private def committed (s : RuleRunner.State) (id : Nat) :=
  update s (.commitAsk id) {(world s) with dispatch := {(world s).dispatch with
    personAsks := put (world s).dispatch.personAsks id (some ask)}}

private def declared (s : RuleRunner.State) (id : Nat) :=
  update s (.declarePersonWait 0 id 3) {(world s) with agents := {(world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents 0 (some id)}}

private def registered (s : RuleRunner.State) :=
  update s (.acceptPersonWait 0) {(world s) with daemon := {(world s).daemon with
    personWaits := put (world s).daemon.personWaits 0 (some 5)}}

private def finished (s : RuleRunner.State) :=
  update s (.attemptEnded 3) {(world s) with daemon := {(world s).daemon with
    attempts := put (world s).daemon.attempts 3 (some (⟨key, .architect, .ended⟩ : Attempt))}}

private theorem lift {s : RuleRunner.State} {w : World} {p e}
    (move : Move (world s) p e w) (current : V7.Event.currentV7 e = true)
    (regular : TimedFleet.regular (.engine (.engine e))) (sample : s.fleet.baseGuard (.engine (.engine e)))
    (allowed : Fleet.allowCore (.engine e)) (gate : (fleet s).engineGate (.engine e))
    (gap : s.gap = none) (unattached : s.modeIssue = none)
    (native : Original.permitsNativeFleet s (label e) (update s e w).fleet)
    (drain : Original.permitsDrainFleet s (label e) (update s e w).fleet) :
    RuleRunner.Step Original s p (.fleet (label e)) (update s e w) :=
  .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) regular sample))
    (by apply RuleRunner.State.keepsModeAtOfKeepsMode; intro i h; rw [unattached] at h; cases h)
    gap trivial (Or.inl rfl) native drain

private theorem blankCapture {s t : RuleRunner.State} {e : TimedFleet.Event}
    (found : ∀ i, (world t).dispatch.issues i = (world s).dispatch.issues i)
    (queued : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet t.fleet e i a = none)
    (consumed : ∀ i a, NativeDrain.captureCommit s.fleet t.fleet e i a = false) :
    Original.permitsDrainFleet s e t.fleet := by
  unfold RuleRunner.Rules.permitsDrainFleet
  split
  · trivial
  · refine ⟨fun i x stored => ⟨x, (found i).trans stored, rfl, rfl⟩, ?_, ?_⟩
    · intro i a effect written
      rw [queued i a] at written
      cases written
    · intro i a written
      rw [consumed i a] at written
      cases written

private structure LiveCut (s : RuleRunner.State) : Prop where
  config : s.native.limits = some {}
  quiet : s.native.pendingInput = none
  gap : s.gap = none
  mode : s.modeIssue = none
  found : (world s).dispatch.issues 0 = some row
  current : (timed s).current key
  architect : (world s).currentArchitect key 3
  slot : 0 ∈ (world s).daemon.slots
  admitted : (fleet s).hasAdmittedSlot key
  owner : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key
  stamp : (s.native.drain.rows 0).effects (.start, 3) = some ⟨3, .start, .a2, 0⟩
  alive : (s.native.drain.ledger s.fleet 0).process ≠ .crashed
  epoch : (s.native.drain.ledger s.fleet 0).epoch = 0
  active : (s.native.drain.ledger s.fleet 0).phase = .active .a2

private theorem ownsWaitWriter {s : RuleRunner.State} (cut : LiveCut s) : Original.permitsWaitWriter s key 3 := by
  refine Or.inl ⟨cut.owner, ?_⟩
  change (s.native.drain.rows 0).effects (.start, 3) = some ⟨3, .start, .a2, (s.native.drain.ledger s.fleet 0).epoch⟩
  rw [cut.epoch]
  exact cut.stamp

private theorem authorEdge (s : RuleRunner.State) (id : Nat) (cut : LiveCut s)
    (newAsk : (world s).agents.personAskIntents id = none)
    (newEffect : (s.native.drain.rows 0).effects (.personAsk, id) = none) :
    RuleRunner.Step Original s .agent (.fleet (label (.authorAsk id 3))) (authored s id) := by
  have native : Original.permitsNativeFleet s (label (.authorAsk id 3)) (authored s id).fleet := by
    rw [RuleRunner.Rules.permitsNativeFleet, cut.config]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, cut.quiet], ask, by simp [authored, update, world, fleet, put],
      cut.current, cut.admitted, cut.architect, ownsWaitWriter cut⟩
    all_goals intro _ h; cases h
  refine lift (.authorAsk _ id 0 3 ask row cut.found rfl rfl newAsk cut.architect cut.slot)
    rfl trivial trivial trivial trivial cut.gap cut.mode native ?_
  rw [RuleRunner.Rules.permitsDrainFleet, cut.config]
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, j⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (id = j ∧ (world s).agents.personAskIntents j = none) &&
      ((world (authored s id)).agents.personAskIntents j).any (fun a => decide (a.key.issue = i)) then
      ((world s).dispatch.issues i).map (fun x => ⟨j, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases exactId : j = id
    · subst j
      have stored : (world (authored s id)).agents.personAskIntents id = some ask := by
        change put (world s).agents.personAskIntents id (some ask) id = _
        simp [put]
      rw [stored] at captured
      by_cases exactIssue : i = 0
      · subst i
        rw [ite_eq_left (by simp [newAsk, ask, key]), cut.found] at captured
        have exactEffect : (⟨id, .personAsk, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, newEffect, row, cut.found, ⟨cut.alive, cut.active, cut.epoch, rfl, rfl⟩⟩
      · simp [ask, key, Ne.symm exactIssue] at captured
    · simp [Ne.symm exactId] at captured
  · rintro _ ⟨kind, _⟩ consumed
    cases kind <;> cases consumed

private theorem commitEdge (s : RuleRunner.State) (id : Nat) (cut : LiveCut s)
    (intent : (world s).agents.personAskIntents id = some ask)
    (fresh : (world s).dispatch.personAsks id = none)
    (stamped : (s.native.drain.rows 0).effects (.personAsk, id) = some ⟨id, .personAsk, .a2, 0⟩)
    (unreceived : (s.native.drain.rows 0).receipts (.personAsk, id) = none)
    (undisposed : (s.native.drain.rows 0).dispositions (.personAsk, id) = none) :
    RuleRunner.Step Original s .dispatch (.fleet (label (.commitAsk id))) (committed s id) := by
  have native : Original.permitsNativeFleet s (label (.commitAsk id)) (committed s id).fleet := by
    rw [RuleRunner.Rules.permitsNativeFleet, cut.config]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, cut.quiet], trivial⟩
    all_goals intro _ h; cases h
  refine lift (.commitAsk _ id ask row intent cut.found rfl fresh) rfl trivial trivial trivial trivial
    cut.gap cut.mode native ?_
  rw [RuleRunner.Rules.permitsDrainFleet, cut.config]
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro i ⟨kind, j⟩ written
    cases kind <;> try cases written
    change (decide (id = j ∧ (world s).dispatch.personAsks j = none) &&
      ((world (committed s id)).dispatch.personAsks j).any (fun a => decide (a.key.issue = i))) = true at written
    have exactId := (of_decide_eq_true (Bool.and_eq_true_iff.mp written).1).1
    subst j
    have present : (world (committed s id)).dispatch.personAsks id = some ask := by
      change put (world s).dispatch.personAsks id (some ask) id = _
      simp [put]
    rw [present] at written
    have exactIssue : i = 0 := (of_decide_eq_true (Bool.and_eq_true_iff.mp written).2).symm
    subst i
    refine ⟨?_, fun impossible => by cases stamped.symm.trans impossible⟩
    intro effect stored
    have same := Option.some.inj (stamped.symm.trans stored)
    subst effect
    exact ⟨row, cut.found, Or.inl ⟨cut.alive, cut.active, cut.epoch, rfl, rfl⟩, unreceived, undisposed, trivial⟩

private theorem declareEdge (s : RuleRunner.State) (id : Nat) (cut : LiveCut s)
    (shown : (world s).dispatch.personAsks id = some ask) :
    RuleRunner.Step Original s .agent (.fleet (label (.declarePersonWait 0 id 3))) (declared s id) := by
  have native : Original.permitsNativeFleet s (label (.declarePersonWait 0 id 3)) (declared s id).fleet := by
    rw [RuleRunner.Rules.permitsNativeFleet, cut.config]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, cut.quiet], ask, shown, rfl, cut.current, cut.admitted,
      cut.architect, ownsWaitWriter cut⟩
    all_goals intro _ h; cases h
  exact lift (.declarePersonWait _ id 0 3 ask row shown cut.found rfl rfl cut.architect cut.slot)
    rfl trivial trivial trivial trivial cut.gap cut.mode native
    (blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))

private theorem registerEdge (s : RuleRunner.State) (cut : LiveCut s)
    (shown : (world s).dispatch.personAsks 5 = some ask) (declared : (world s).agents.personWaitIntents 0 = some 5)
    (fresh : (world s).daemon.personWaits 0 = none) :
    RuleRunner.Step Original s .daemon (.fleet (label (.acceptPersonWait 0))) (registered s) := by
  have native : Original.permitsNativeFleet s (label (.acceptPersonWait 0)) (registered s).fleet := by
    rw [RuleRunner.Rules.permitsNativeFleet, cut.config]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, cut.quiet], 5, ask, declared, shown, rfl, rfl,
      cut.current, cut.admitted⟩
    all_goals intro _ h; cases h
  exact lift (.acceptPersonWait _ 0 5 declared fresh) rfl trivial trivial trivial trivial cut.gap cut.mode native
    (blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))

private def secondWritten (merge : OpaqueMerge.State) := committed (authored (committed (authored (first merge) 5) 5) 6) 6
private def firstRegistered (merge : OpaqueMerge.State) := registered (declared (secondWritten merge) 5)
private def differentDeclaration (merge : OpaqueMerge.State) := declared (firstRegistered merge) 6

/-- The accepted wait and newly declared wait can differ at a real departure.
The old unanswered registration blocks retry; the new declaration is not an
accepted wait. The same native duty and clock are still open. -/
theorem departureUnderDivergentWait (merge : OpaqueMerge.State) :
    ∃ live before after : RuleRunner.State,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) live ∧ DutyExecutable live key (.work 4) ∧
      RuleRunner.Path Original live before ∧ (world before).currentArchitect key 3 ∧
      RuleRunner.Step Original before .daemon (.fleet (label (.attemptEnded 3))) after ∧
      DutyOpen after key (.work 4) ∧ DutyClock after (.work 4) = DutyClock live (.work 4) ∧
      (world after).openPersonWait key ∧ (world after).agents.personWaitIntents 0 = some 6 ∧
      RegisteredWait after key 5 ∧ (world after).dispatch.personAnswers 5 = none ∧
      (∀ id, ¬ CurrentWait after key id) ∧ ¬ ArchitectOwed after key ∧
      ∀ id, ¬ (world after).currentArchitect key id := by
  let init := first merge
  let a := authored init 5
  let b := committed a 5
  let c := authored b 6
  let d := secondWritten merge
  let e := declared d 5
  let f := firstRegistered merge
  let g := differentDeclaration merge
  let z := finished g
  have prefixTo (n : Nat) (limit : n ≤ 10) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n ih => exact (ih (by omega)).next (R9.dutyDeparturePrefixEdge merge n (by omega)).1
  have openSlot (s : RuleRunner.State) (x : (fleet s).occupied = [⟨3, key, ⟨1, 0⟩, .needsGrant⟩])
      (grant : (fleet s).grantReplies 3 = some (.committed ⟨0, 2⟩)) : (fleet s).hasAdmittedSlot key :=
    ⟨_, x.symm ▸ List.mem_cons_self .., rfl, Or.inr ⟨_, grant⟩⟩
  have cuts : LiveCut init ∧ LiveCut a ∧ LiveCut b ∧ LiveCut c ∧ LiveCut d ∧ LiveCut e ∧ LiveCut f ∧ LiveCut g := by
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;>
      exact ⟨rfl, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩,
        List.mem_cons_self .., openSlot _ rfl rfl, ⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl,
        (by intro h; cases h), rfl, rfl⟩
  obtain ⟨ci, ca, cb, cc, cd, ce, cf, cg⟩ := cuts
  have aEdge := authorEdge init 5 ci rfl rfl
  have bEdge := commitEdge a 5 ca rfl rfl rfl rfl rfl
  have cEdge := authorEdge b 6 cb rfl rfl
  have dEdge := commitEdge c 6 cc rfl rfl rfl rfl rfl
  have eEdge := declareEdge d 5 cd rfl
  have fEdge := registerEdge e ce rfl rfl rfl
  have gEdge := declareEdge f 6 cf rfl
  have endEdge : RuleRunner.Step Original g .daemon (.fleet (label (.attemptEnded 3))) z :=
    lift (.endAttempt _ 3 ⟨key, .architect, .running⟩ rfl (by decide)) rfl trivial ⟨_, rfl, rfl⟩
      trivial trivial rfl rfl ⟨trivial, trivial⟩
      (blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))
  have waiting : (world z).openPersonWait key := ⟨5, ask, rfl, rfl, rfl, rfl⟩
  refine ⟨init, g, z, prefixTo 10 (by decide), ?_,
    .next (.next (.next (.next (.next (.next (.next .initial aEdge) bEdge) cEdge) dEdge) eEdge) fEdge) gEdge,
    cg.architect, endEdge, ⟨_, rfl, rfl, rfl⟩, rfl, waiting, rfl,
    ⟨ask, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩⟩, rfl, ?_, ?_, ?_⟩
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ci.current, ci.admitted, ?_, Or.inl ⟨3, ci.architect⟩⟩
    rintro ⟨_, _, absent, _⟩
    cases absent
  · rintro id ⟨_, _, _, _, old, new, _⟩
    have impossible : 5 = 6 := (Option.some.inj old).trans (Option.some.inj new).symm
    cases impossible
  · rintro ⟨⟨_, _, _, _, _, _, _, denied, _⟩, _⟩
    exact denied waiting
  · intro id stale
    have same : 3 = id := Option.some.inj stale.1
    subst id
    cases stale.2

#print axioms departureUnderDivergentWait

end
end Engine.V7.Contracts.Proofs.R9ADelivery
