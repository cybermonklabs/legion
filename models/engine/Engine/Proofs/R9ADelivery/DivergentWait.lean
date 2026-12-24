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
  let f := s.fleet.afterBase (.engine (.engine e)) {fleet s with engine := {(fleet s).engine with world := w}}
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
    refine ⟨by simp [RuleRunner.Rules.allowsNormal, cut.quiet], ask, ?_,
      cut.current, cut.admitted, cut.architect, ownsWaitWriter cut⟩
    · change put (world s).agents.personAskIntents id (some ask) id = some ask
      simp [put]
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

private theorem divergentAskEdges (merge : OpaqueMerge.State) :
    let a := first merge
    let b := authored a 5
    let c := committed b 5
    let d := authored c 6
    let e := secondWritten merge
    let f := declared e 5
    let g := firstRegistered merge
    RuleRunner.Step Original a .agent (.fleet (label (.authorAsk 5 3))) b ∧
    RuleRunner.Step Original b .dispatch (.fleet (label (.commitAsk 5))) c ∧
    RuleRunner.Step Original c .agent (.fleet (label (.authorAsk 6 3))) d ∧
    RuleRunner.Step Original d .dispatch (.fleet (label (.commitAsk 6))) e ∧
    RuleRunner.Step Original e .agent (.fleet (label (.declarePersonWait 0 5 3))) f ∧
    RuleRunner.Step Original f .daemon (.fleet (label (.acceptPersonWait 0))) g ∧
    RuleRunner.Step Original g .agent (.fleet (label (.declarePersonWait 0 6 3))) (differentDeclaration merge) := by
  let init := first merge
  let a := authored init 5
  let b := committed a 5
  let c := authored b 6
  let d := secondWritten merge
  let e := declared d 5
  let f := firstRegistered merge
  have openSlot (s : RuleRunner.State) (x : (fleet s).occupied = [⟨3, key, ⟨1, 0⟩, .needsGrant⟩])
      (grant : (fleet s).grantReplies 3 = some (.committed ⟨0, 2⟩)) : (fleet s).hasAdmittedSlot key :=
    ⟨_, x.symm ▸ List.mem_cons_self .., rfl, Or.inr ⟨_, grant⟩⟩
  have cuts : LiveCut init ∧ LiveCut a ∧ LiveCut b ∧ LiveCut c ∧ LiveCut d ∧ LiveCut e ∧ LiveCut f := by
    refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;>
      exact ⟨rfl, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, ⟨rfl, rfl⟩,
        List.mem_cons_self .., openSlot _ rfl rfl, ⟨row, rfl, rfl, rfl, rfl, rfl⟩, rfl,
        (by intro h; cases h), rfl, rfl⟩
  obtain ⟨ci, ca, cb, cc, cd, ce, cf⟩ := cuts
  exact ⟨authorEdge init 5 ci rfl rfl, commitEdge a 5 ca rfl rfl rfl rfl rfl,
    authorEdge b 6 cb rfl rfl, commitEdge c 6 cc rfl rfl rfl rfl rfl, declareEdge d 5 cd rfl,
    registerEdge e ce rfl rfl rfl, declareEdge f 6 cf rfl⟩

private theorem divergentPrefix (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (first merge) ∧
    RuleRunner.Path Original (first merge) (differentDeclaration merge) := by
  have prefixTo (n : Nat) (limit : n ≤ 10) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (R9.dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n ih => exact (ih (by omega)).next (R9.dutyDeparturePrefixEdge merge n (by omega)).1
  obtain ⟨a, b, c, d, e, f, g⟩ := divergentAskEdges merge
  exact ⟨prefixTo 10 (by decide), .next (.next (.next (.next (.next (.next (.next .initial a) b) c) d) e) f) g⟩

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
  let g := differentDeclaration merge
  let z := finished g
  obtain ⟨booted, registeredPath⟩ := divergentPrefix merge
  have endEdge : RuleRunner.Step Original g .daemon (.fleet (label (.attemptEnded 3))) z :=
    lift (.endAttempt _ 3 ⟨key, .architect, .running⟩ rfl (by decide)) rfl trivial ⟨_, rfl, rfl⟩
      trivial trivial rfl rfl ⟨trivial, trivial⟩
      (blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl))
  have waiting : (world z).openPersonWait key := ⟨5, ask, rfl, rfl, rfl, rfl⟩
  refine ⟨init, g, z, booted, ?_, registeredPath, ⟨rfl, rfl⟩, endEdge,
    ⟨_, rfl, rfl, rfl⟩, rfl, waiting, rfl,
    ⟨ask, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩⟩, rfl, ?_, ?_, ?_⟩
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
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

private def answered (s : RuleRunner.State) (id owed : Nat) : RuleRunner.State :=
  let f := NativeDuties.recordAnswer s.fleet id owed ask
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.answer id) key owed
    choice := s.native.captureChoice s.fleet f } }

private theorem answerEdge (s : RuleRunner.State) (id owed : Nat)
    (unattached : s.modeIssue = none)
    (known : (world s).dispatch.personAsks id = some ask)
    (unanswered : (world s).dispatch.personAnswers id = none)
    (fresh : NativeDuties.FreshOwed s.native.duties s.fleet owed) :
    RuleRunner.Step Original s .dispatch (.duties (.answer id owed)) (answered s id owed) :=
  .duties _ trivial (.answer _ _ _ id owed ask known unanswered fresh)
    (by intro i h; rw [unattached] at h; cases h)

private def beforeFence (merge : OpaqueMerge.State) := answered (differentDeclaration merge) 6 7

private def fenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := beforeFence merge
  let f := NativeDrain.reflect s.fleet 0 row .a2 1
  { s with fleet := f, native := { s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem fenceEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (beforeFence merge) .dispatch (.drain (.fence 0 .a1)) (fenced merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def completed (s : RuleRunner.State) (addr : NativeDrain.Addr) : RuleRunner.State :=
  let drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose addr .completed)
  { s with native := { s.native with drain } }

private theorem completionEdge (s : RuleRunner.State) (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (gap : s.gap = none) (unattached : s.modeIssue = none)
    (phase : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openEffect : NativeDrain.Open s.native.drain 0 addr effect)
    (receipt : (s.native.drain.rows 0).receipts addr = some 0)
    (strict : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect 0 := by intro kind; cases kind) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 addr)) (completed s addr) := by
  have actual := NativeDrain.Step.complete s.native.drain s.fleet 0 addr effect 0 phase openEffect receipt strict settled
  have agrees : s.keepsMode s.fleet := by intro i h; rw [unattached] at h; cases h
  simpa only [completed, gap, Option.map_none, RuleRunner.Rules.afterNativeDutyDrain] using
    (RuleRunner.Step.drain (rules := Original) s rfl actual agrees (Or.inr (Or.inl rfl)) trivial)

private def ordinarySettled (merge : OpaqueMerge.State) : RuleRunner.State :=
  completed (completed (completed (completed (completed (fenced merge) (.admissionGrant 0, 3))
    (.start, 3)) (.executionGrant, 3)) (.personAsk, 5)) (.personAsk, 6)

private theorem ordinaryCompletionEdges (merge : OpaqueMerge.State) :
    let s := fenced merge
    let a := completed s (.admissionGrant 0, 3)
    let b := completed a (.start, 3)
    let c := completed b (.executionGrant, 3)
    let d := completed c (.personAsk, 5)
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 (.admissionGrant 0, 3))) a ∧
    RuleRunner.Step Original a .dispatch (.drain (.complete 0 (.start, 3))) b ∧
    RuleRunner.Step Original b .dispatch (.drain (.complete 0 (.executionGrant, 3))) c ∧
    RuleRunner.Step Original c .dispatch (.drain (.complete 0 (.personAsk, 5))) d ∧
    RuleRunner.Step Original d .dispatch (.drain (.complete 0 (.personAsk, 6))) (ordinarySettled merge) := by
  let s := fenced merge
  let a := completed s (.admissionGrant 0, 3)
  let b := completed a (.start, 3)
  let c := completed b (.executionGrant, 3)
  let d := completed c (.personAsk, 5)
  have openAddr {s : RuleRunner.State} {addr : NativeDrain.Addr} {effect : OpaqueModeDrain.Effect}
      (stored : (s.native.drain.rows 0).effects addr = some effect)
      (same : NativeDrain.address effect = addr)
      (fresh : (s.native.drain.rows 0).dispositions addr = none)
      (kind : effect.kind ≠ .mergeAuthorization) :
      NativeDrain.Open s.native.drain 0 addr effect := ⟨stored, same, fresh, kind⟩
  have aEdge := completionEdge s (.admissionGrant 0, 3) ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (openAddr rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  have bEdge := completionEdge a (.start, 3) ⟨3, .start, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (openAddr rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
    (by intro _; exact ⟨rfl, _, _, .running, rfl, rfl, rfl, rfl, by decide, rfl⟩)
  have cEdge := completionEdge b (.executionGrant, 3) ⟨3, .executionGrant, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (openAddr rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  have dEdge := completionEdge c (.personAsk, 5) ⟨5, .personAsk, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (openAddr rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  have eEdge := completionEdge d (.personAsk, 6) ⟨6, .personAsk, .a2, 0⟩ rfl rfl
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ (openAddr rfl rfl rfl (by intro h; cases h)) rfl (Nat.zero_lt_succ 0)
  exact ⟨aEdge, bEdge, cEdge, dEdge, eEdge⟩

private theorem completesOrdinary (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (fenced merge) (ordinarySettled merge) := by
  obtain ⟨a, b, c, d, e⟩ := ordinaryCompletionEdges merge
  exact .next (.next (.next (.next (.next .initial a) b) c) d) e

private def deliveredDebt : NativeDutyDrain.Debt := ⟨key, 0, 1, none⟩

private def proposed (s : RuleRunner.State) (id : Nat) : RuleRunner.State :=
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record 0 0 (.work id) ⟨deliveredDebt, .carry⟩ } }

private theorem carryEdge (s : RuleRunner.State) (id : Nat)
    (config : s.native.limits.isSome)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = 1)
    (phase : (s.native.drain.ledger s.fleet 0).phase = .draining .a2 .a1)
    (fresh : s.native.dutyDrain.dispositions (0, 0, .work id) = none)
    (unproposed : s.native.dutyDrain.proposals (0, 0, .work id) = none)
    (frozen : s.native.dutyDrain.snapshots (0, 0, .work id) = some deliveredDebt)
    (strictCut : s.native.dutyDrain.growingCuts (0, 0) = none)
    (eligible : NativeDutyDrain.eligible s.fleet 0 (.work id) = some deliveredDebt) :
    RuleRunner.Step Original s .dispatch (.dutyDrain 0 0 (.work id) ⟨deliveredDebt, .carry⟩) (proposed s id) :=
  .dutyDrain _ _ _ _ _ ⟨config, live, epoch, fresh, .a1, phase, Or.inl ⟨unproposed,
    .carry _ _ ((NativeDutyDrain.State.frozenCut strictCut).trans frozen) eligible ⟨rfl, rfl, rfl, fun _ h => h⟩⟩⟩

private def typedSettled (merge : OpaqueMerge.State) := proposed (proposed (ordinarySettled merge) 4) 7

private theorem storedSnapshot (merge : OpaqueMerge.State) (id : Nat) (which : id = 4 ∨ id = 7) :
    (ordinarySettled merge).native.dutyDrain.snapshots (0, 0, .work id) = some deliveredDebt := by
  have eligible : NativeDutyDrain.eligible (beforeFence merge).fleet 0 (.work id) = some deliveredDebt := by
    rcases which with rfl | rfl <;>
      exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨row, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  change (NativeDutyDrain.eligible (beforeFence merge).fleet 0 (.work id)).orElse (fun _ => none) = _
  rw [eligible]
  rfl

private theorem ordinaryProposalEdges (merge : OpaqueMerge.State) :
    let s := ordinarySettled merge
    let next := proposed s 4
    RuleRunner.Step Original s .dispatch (.dutyDrain 0 0 (.work 4) ⟨deliveredDebt, .carry⟩) next ∧
    RuleRunner.Step Original next .dispatch (.dutyDrain 0 0 (.work 7) ⟨deliveredDebt, .carry⟩) (typedSettled merge) := by
  have current : (fenced merge).fleet.current key := ⟨{row with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩
  exact ⟨carryEdge (ordinarySettled merge) 4 rfl (by intro h; cases h) rfl rfl rfl rfl
      (storedSnapshot merge 4 (Or.inl rfl)) rfl
      (NativeDutyDrain.eligibleOfSource rfl rfl current ⟨_, rfl, rfl, rfl⟩),
    carryEdge (proposed (ordinarySettled merge) 4) 7 rfl (by intro h; cases h) rfl rfl rfl rfl
      (storedSnapshot merge 7 (Or.inr rfl)) rfl
      (NativeDutyDrain.eligibleOfSource rfl rfl current ⟨_, rfl, rfl, rfl⟩)⟩

private theorem completesProposals (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (ordinarySettled merge) (typedSettled merge) := by
  obtain ⟨first, second⟩ := ordinaryProposalEdges merge
  exact .next (.next .initial first) second

private def preFinish (merge : OpaqueMerge.State) (early : Bool) : RuleRunner.State :=
  if early then answered (typedSettled merge) 5 8 else typedSettled merge

private theorem answerCommutesWithProposal (s : RuleRunner.State) (id : Nat) :
    answered (proposed s id) 5 8 = proposed (answered s 5 8) id := rfl

private theorem firstEarlyProposal (merge : OpaqueMerge.State) :
    let s := answered (ordinarySettled merge) 5 8
    RuleRunner.Step Original s .dispatch (.dutyDrain 0 0 (.work 4) ⟨deliveredDebt, .carry⟩) (proposed s 4) := by
  let s := answered (ordinarySettled merge) 5 8
  have eligible : NativeDutyDrain.eligible s.fleet 0 (.work 4) = some deliveredDebt :=
    NativeDutyDrain.eligibleOfSource rfl rfl ⟨{row with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  exact carryEdge s 4 rfl (by intro h; cases h) rfl rfl rfl rfl (storedSnapshot merge 4 (Or.inl rfl)) rfl eligible

private theorem secondEarlyProposal (merge : OpaqueMerge.State) :
    let s := proposed (answered (ordinarySettled merge) 5 8) 4
    RuleRunner.Step Original s .dispatch (.dutyDrain 0 0 (.work 7) ⟨deliveredDebt, .carry⟩) (proposed s 7) := by
  let s := proposed (answered (ordinarySettled merge) 5 8) 4
  have eligible : NativeDutyDrain.eligible s.fleet 0 (.work 7) = some deliveredDebt :=
    NativeDutyDrain.eligibleOfSource rfl rfl ⟨{row with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩
  exact carryEdge s 7 rfl (by intro h; cases h) rfl rfl rfl rfl (storedSnapshot merge 7 (Or.inr rfl)) rfl eligible

private theorem completesEarlyProposals (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (answered (ordinarySettled merge) 5 8) (preFinish merge true) := by
  change RuleRunner.Path Original _ (answered (proposed (proposed (ordinarySettled merge) 4) 7) 5 8)
  rw [answerCommutesWithProposal, answerCommutesWithProposal]
  exact .next (.next .initial (firstEarlyProposal merge)) (secondEarlyProposal merge)

private theorem ordinaryRowsCovered (merge : OpaqueMerge.State) :
    ∀ addr effect, ((ordinarySettled merge).native.drain.rows 0).effects addr = some effect →
      ∃ result, ((ordinarySettled merge).native.drain.rows 0).dispositions addr = some result := by
  intro addr effect known
  have casesOfAddress : addr = (.admissionGrant 0, 3) ∨ addr = (.start, 3) ∨
      addr = (.executionGrant, 3) ∨ addr = (.personAsk, 5) ∨ addr = (.personAsk, 6) := by
    obtain ⟨kind, id⟩ := addr
    cases kind <;> try cases known
    case admissionGrant generation =>
      by_cases same : id = 3
      · subst id
        by_cases gen : generation = 0
        · subst generation
          exact Or.inl rfl
        · change (if decide (0 = generation) then _ else none).orElse (fun _ => none) = some effect at known
          simp [Ne.symm gen] at known
      · change (if decide (3 = id ∧ _) && _ && _ then _ else none).orElse (fun _ => none) = some effect at known
        simp [Ne.symm same] at known
    case start =>
      by_cases same : id = 3
      · subst id; exact Or.inr (Or.inl rfl)
      · change (if decide (3 = id ∧ _) && _ then _ else none).orElse (fun _ => none) = some effect at known
        simp [Ne.symm same] at known
    case executionGrant =>
      by_cases same : id = 3
      · subst id; exact Or.inr (Or.inr (Or.inl rfl))
      · change (if id = 3 then _ else none).orElse (fun _ => none) = some effect at known
        simp [same] at known
    case personAsk =>
      by_cases five : id = 5
      · subst id; exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
      by_cases six : id = 6
      · subst id; exact Or.inr (Or.inr (Or.inr (Or.inr rfl)))
      change (if decide (6 = id ∧ _) && _ then _ else none).orElse
        (fun _ => (if decide (5 = id ∧ _) && _ then _ else none).orElse (fun _ => none)) = some effect at known
      simp [Ne.symm five, Ne.symm six] at known
  rcases casesOfAddress with rfl | rfl | rfl | rfl | rfl <;> exact ⟨.completed, rfl⟩

private theorem ordinaryCoverage (merge : OpaqueMerge.State) :
    ((typedSettled merge).native.drain.ledger (typedSettled merge).fleet 0).covered := by
  intro addr effect known
  change ((typedSettled merge).native.drain.rows 0).effects addr = some effect at known
  change ∃ d, ((typedSettled merge).native.drain.rows 0).dispositions addr = some d
  simp only [typedSettled, proposed] at known ⊢
  exact ordinaryRowsCovered merge addr effect known

private theorem typedResolves (merge : OpaqueMerge.State) (id : Nat) (which : id = 4 ∨ id = 7)
    (early : Bool := false) :
    (preFinish merge early).native.dutyDrain.resolve (preFinish merge early).fleet 0 0 (.work id) =
      some ⟨deliveredDebt, .carry⟩ := by
  cases early <;> rcases which with rfl | rfl <;>
    apply NativeDutyDrain.State.resolveCarry rfl rfl (by intro h; exact h rfl) _
  all_goals try (exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨{row with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩)
  all_goals
    rintro (⟨x, found, bad⟩ | impossible)
    · have known : ({row with modeEpoch := 1} : Issue) = x := Option.some.inj found
      subst x
      rcases bad with run | closed | ⟨_, stopped, _⟩
      · exact run rfl
      · cases closed
      · cases stopped
    · exact impossible

private theorem supportsTypedCut (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) :
    (∃ debt, (typedSettled merge).native.dutyDrain.cut (typedSettled merge).fleet 0 .a2 0 duty = some debt) ∨
    (∃ record, (typedSettled merge).native.dutyDrain.proposals (0, 0, duty) = some record) →
      duty = .work 4 ∨ duty = .work 7 := by
  rintro (⟨debt, found⟩ | ⟨record, found⟩)
  · rw [NativeDutyDrain.State.frozenCut rfl] at found
    have eligible : NativeDutyDrain.eligible (beforeFence merge).fleet 0 duty = some debt := by
      change (NativeDutyDrain.eligible (beforeFence merge).fleet 0 duty).orElse (fun _ => none) = some debt at found
      cases h : NativeDutyDrain.eligible (beforeFence merge).fleet 0 duty <;> simp [h] at found
      exact congrArg some found
    have source := (NativeDutyDrain.eligibleSource eligible).1
    cases duty with
    | parent id => cases source
    | refusal id => cases source
    | work id =>
      by_cases four : id = 4
      · exact Or.inl (congrArg NativeDuties.Duty.work four)
      by_cases seven : id = 7
      · exact Or.inr (congrArg NativeDuties.Duty.work seven)
      change (put (put (fun _ => none) 4 (some _)) 7 (some _) id).map _ = some debt at source
      simp [put, four, seven] at source
  · change put (put (fun _ => none) (0, 0, NativeDuties.Duty.work 4) (some _))
      (0, 0, NativeDuties.Duty.work 7) (some _) (0, 0, duty) = some record at found
    by_cases four : duty = .work 4
    · exact Or.inl four
    by_cases seven : duty = .work 7
    · exact Or.inr seven
    simp [put, four, seven] at found

private theorem typedCoverage (merge : OpaqueMerge.State) (early : Bool) :
    (preFinish merge early).native.dutyDrain.covered (preFinish merge early).fleet 0 .a2 0 := by
  have both (duty : NativeDuties.Duty) (which : duty = .work 4 ∨ duty = .work 7) :
      ((preFinish merge early).native.dutyDrain.resolve (preFinish merge early).fleet 0 0 duty).isSome := by
    rcases which with rfl | rfl
    · rw [typedResolves merge 4 (Or.inl rfl) early]; rfl
    · rw [typedResolves merge 7 (Or.inr rfl) early]; rfl
  have cut (duty : NativeDuties.Duty) : (preFinish merge early).native.dutyDrain.cut (preFinish merge early).fleet 0 .a2 0 duty =
      (typedSettled merge).native.dutyDrain.cut (typedSettled merge).fleet 0 .a2 0 duty := by
    cases early
    · rfl
    · exact (NativeDutyDrain.State.frozenCut rfl).trans (NativeDutyDrain.State.frozenCut rfl).symm
  have proposal (duty : NativeDuties.Duty) : (preFinish merge early).native.dutyDrain.proposals (0, 0, duty) =
      (typedSettled merge).native.dutyDrain.proposals (0, 0, duty) := by
    cases early <;> rfl
  exact ⟨fun duty debt found => both duty (supportsTypedCut merge duty (Or.inl ⟨debt, (cut duty).symm.trans found⟩)),
    fun duty rec found => both duty (supportsTypedCut merge duty (Or.inr ⟨rec, (proposal duty).symm.trans found⟩))⟩

private def legacy (merge : OpaqueMerge.State) (early : Bool := false) : RuleRunner.State :=
  let s := preFinish merge early
  let f := NativeDrain.reflect s.fleet 0 {row with modeEpoch := 1} .a1 1
  { s with fleet := f, native := { s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 {phase := .active .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.finishSwitch 0 1 .a1) } }

private theorem finishes (merge : OpaqueMerge.State) (early : Bool := false) :
    RuleRunner.Step Original (preFinish merge early) .dispatch (.drain (.finishSwitch 0 1 .a1)) (legacy merge early) := by
  have noHeld (id : Nat) : ¬ NativeDrain.HeldPendingGrant (preFinish merge early).fleet 0 id := by
    cases early <;> rintro ⟨res, held, exactId, _, _, _, pending, _⟩
    all_goals
      change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
      obtain rfl := List.mem_singleton.mp held
      change 3 = id at exactId
      subst id
      cases pending
  have noWorker : (preFinish merge early).native.drain.workerCovered (preFinish merge early).fleet 0 := by
    cases early <;> intro worker held
    all_goals
      change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
      cases held
  have covered : ((preFinish merge early).native.drain.ledger (preFinish merge early).fleet 0).covered := by
    cases early <;> exact ordinaryCoverage merge
  have allOrdinary := NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ 1 covered noHeld noWorker
  have typed := typedCoverage merge early
  cases early <;> exact .drain _ rfl (.finishSwitch _ _ 0 {row with modeEpoch := 1} .a2 .a1 1
    rfl (by intro h; cases h) rfl rfl rfl allOrdinary) (by intro _ h; cases h)
    (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr typed))

/-- An independent answer opens debt before the fence, but the accepted
unanswered wait blocks execution until a later answer under installed A1. -/
theorem carriedDutyFirstEnablesInLegacy (merge : OpaqueMerge.State) :
    ∃ before source preinstall installed firstReady,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      NativeDutyDrain.source before.fleet (.work 7) = none ∧
      RuleRunner.Step Original before .dispatch (.duties (.answer 6 7)) source ∧
      DutyOpen source key (.work 7) ∧ (world source).openPersonWait key ∧
      RuleRunner.Path Original source preinstall ∧
      RuleRunner.Step Original preinstall .dispatch (.drain (.finishSwitch 0 1 .a1)) installed ∧
      installed.native.dutyDrain.successors (0, 0, .work 7) = some ⟨deliveredDebt, .a1, 1⟩ ∧
      (world installed).openPersonWait key ∧
      RuleRunner.Step Original installed .dispatch (.duties (.answer 5 8)) firstReady ∧
      (firstReady.native.drain.ledger firstReady.fleet 0).phase = .active .a1 ∧
      DutyExecutable firstReady key (.work 7) ∧ (world firstReady).currentArchitect key 3 := by
  have append {a b c : RuleRunner.State} (left : RuleRunner.Path Original a b) (right : RuleRunner.Path Original b c) :
      RuleRunner.Path Original a c := by
    induction right with
    | initial => exact left
    | next _ edge ih => exact ih.next edge
  obtain ⟨booted, waited⟩ := divergentPrefix merge
  let s := answered (legacy merge) 5 8
  refine ⟨differentDeclaration merge, beforeFence merge, typedSettled merge, legacy merge, s,
    append booted waited, rfl, answerEdge _ _ _ rfl rfl rfl ⟨rfl, rfl⟩, ⟨_, rfl, rfl, rfl⟩,
    ⟨5, ask, rfl, rfl, rfl, rfl⟩, append (append (.next .initial (fenceEdge merge))
      (completesOrdinary merge)) (completesProposals merge), finishes merge, ?_,
    ⟨5, ask, rfl, rfl, rfl, rfl⟩, answerEdge _ _ _ rfl rfl rfl ⟨rfl, rfl⟩,
    rfl, ?_, ⟨rfl, rfl⟩⟩
  · have final := NativeDutyDrain.State.concludesTypedDuty (owner := .a1) (installed := 1)
      rfl rfl (typedResolves merge 7 (Or.inr rfl))
    exact final.2
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨{row with stepless := false, modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨id, _, registered, _, _, unanswered⟩
    have same : 5 = id := Option.some.inj registered
    subst id
    cases unanswered

#print axioms carriedDutyFirstEnablesInLegacy

private def insideDrain (merge : OpaqueMerge.State) (beforeProposal : Bool) : RuleRunner.State :=
  if beforeProposal then ordinarySettled merge else typedSettled merge

private theorem openAfterEarlyAnswer (merge : OpaqueMerge.State) (beforeProposal : Bool) :
    DutyExecutable (answered (insideDrain merge beforeProposal) 5 8) key (.work 7) := by
  cases beforeProposal
  all_goals
    refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨{row with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨id, _, registered, _, _, unanswered⟩
    have same : 5 = id := Option.some.inj registered
    subst id
    cases unanswered

/-- The same answer can enable the debt on either side of its carry
proposal, while the drain still owns the exact debt. Only the later
covered switch writes its final row and installs the successor. -/
theorem carriedDutyEnablesWithinDrain (merge : OpaqueMerge.State) (beforeProposal : Bool) :
    ∃ cut enabled preinstall installed,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) cut ∧
      DutyOpen cut key (.work 7) ∧ ¬ DutyExecutable cut key (.work 7) ∧
      RuleRunner.Step Original cut .dispatch (.duties (.answer 5 8)) enabled ∧
      DutyExecutable enabled key (.work 7) ∧ (world enabled).currentArchitect key 3 ∧
      IssueDrainPhase enabled 0 .a2 .a1 ∧
      enabled.native.dutyDrain.proposals (0, 0, .work 7) =
        (if beforeProposal then none else some ⟨deliveredDebt, .carry⟩) ∧
      enabled.native.dutyDrain.dispositions (0, 0, .work 7) = none ∧
      RuleRunner.Path Original enabled preinstall ∧
      preinstall.native.dutyDrain.proposals (0, 0, .work 7) = some ⟨deliveredDebt, .carry⟩ ∧
      preinstall.native.dutyDrain.dispositions (0, 0, .work 7) = none ∧
      preinstall.native.dutyDrain.successors (0, 0, .work 7) = none ∧
      RuleRunner.Step Original preinstall .dispatch (.drain (.finishSwitch 0 1 .a1)) installed ∧
      installed.native.dutyDrain.dispositions (0, 0, .work 7) = some ⟨deliveredDebt, .carry⟩ ∧
      installed.native.dutyDrain.successors (0, 0, .work 7) = some ⟨deliveredDebt, .a1, 1⟩ := by
  have append {a b c : RuleRunner.State} (left : RuleRunner.Path Original a b) (right : RuleRunner.Path Original b c) :
      RuleRunner.Path Original a c := by
    induction right with
    | initial => exact left
    | next _ edge ih => exact ih.next edge
  obtain ⟨booted, waited⟩ := divergentPrefix merge
  have source := (append booted waited).next (answerEdge _ 6 7 rfl rfl rfl ⟨rfl, rfl⟩)
  have ordinary := append (source.next (fenceEdge merge)) (completesOrdinary merge)
  have actual (cut : RuleRunner.State) (routed : cut.modeIssue = none)
      (known : (world cut).dispatch.personAsks 5 = some ask)
      (pending : (world cut).dispatch.personAnswers 5 = none)
      (fresh : NativeDuties.FreshOwed cut.native.duties cut.fleet 8) :=
    answerEdge cut 5 8 routed known pending fresh
  have enabled := openAfterEarlyAnswer merge beforeProposal
  have final := NativeDutyDrain.State.concludesTypedDuty (owner := .a1) (installed := 1)
    rfl rfl (typedResolves merge 7 (Or.inr rfl) true)
  refine ⟨insideDrain merge beforeProposal, answered (insideDrain merge beforeProposal) 5 8,
    preFinish merge true, legacy merge true, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    rfl, rfl, rfl, finishes merge true, final.1, final.2⟩
  · cases beforeProposal
    · exact append ordinary (completesProposals merge)
    · exact ordinary
  · cases beforeProposal <;> exact ⟨_, rfl, rfl, rfl⟩
  · cases beforeProposal <;> intro h <;> exact h.2.2.2.1 ⟨5, ask, rfl, rfl, rfl, rfl⟩
  · cases beforeProposal <;> exact actual _ rfl rfl rfl ⟨rfl, rfl⟩
  · exact enabled
  · cases beforeProposal <;> exact ⟨rfl, rfl⟩
  · cases beforeProposal <;> rfl
  · cases beforeProposal <;> rfl
  · cases beforeProposal <;> rfl
  · cases beforeProposal
    · exact .initial
    · exact completesEarlyProposals merge

#print axioms carriedDutyEnablesWithinDrain

private def lateSubject : CheckSubject := ⟨0, 2⟩
private def drainRow : Issue := {row with modeEpoch := 1}
private def lateRow : Issue :=
  {drainRow with closeBasis := {drainRow.closeBasis with
    results := put drainRow.closeBasis.results lateSubject none}}

private def withLateCheck (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := typedSettled merge
  let f := NativeDuties.recordCheck s.fleet key drainRow lateSubject none 9
  {s with fleet := f, native := {s.native with
    duties := s.native.duties.markSource (.check lateSubject) key 9
    choice := s.native.captureChoice s.fleet f}}

private theorem lateCheckEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (typedSettled merge) .dispatch (.duties (.check key lateSubject none 9))
      (withLateCheck merge) :=
  .duties _ trivial (.check _ _ _ key lateSubject none 9 drainRow rfl rfl rfl
    (by intro same; cases same) ⟨rfl, rfl⟩) (by intro _ h; cases h)

private theorem lateCheckRetainsOldResolution (merge : OpaqueMerge.State) (id : Nat) (relevant : id = 4 ∨ id = 7) :
    (withLateCheck merge).native.dutyDrain.resolve (withLateCheck merge).fleet 0 0 (.work id) =
      some ⟨deliveredDebt, .carry⟩ := by
  rcases relevant with rfl | rfl <;>
    apply NativeDutyDrain.State.resolveCarry rfl rfl (by intro h; exact h rfl) _
  all_goals try (exact NativeDutyDrain.eligibleOfSource rfl rfl ⟨lateRow, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩)
  all_goals
    rintro (⟨x, found, bad⟩ | impossible)
    · have same : lateRow = x := Option.some.inj found
      subst x
      rcases bad with stale | closed | ⟨_, stopped, _⟩
      · exact stale rfl
      · cases closed
      · cases stopped
    · exact impossible

private theorem lateCheckLeavesTypedCoverage (merge : OpaqueMerge.State) :
    (withLateCheck merge).native.dutyDrain.covered (withLateCheck merge).fleet 0 .a2 0 := by
  have covered (duty : NativeDuties.Duty) (which : duty = .work 4 ∨ duty = .work 7) :
      ((withLateCheck merge).native.dutyDrain.resolve (withLateCheck merge).fleet 0 0 duty).isSome := by
    rcases which with rfl | rfl
    · rw [lateCheckRetainsOldResolution merge 4 (Or.inl rfl)]; rfl
    · rw [lateCheckRetainsOldResolution merge 7 (Or.inr rfl)]; rfl
  refine ⟨?_, fun duty record saved => covered duty (supportsTypedCut merge duty (Or.inr ⟨record, saved⟩))⟩
  intro duty debt saved
  have same : (withLateCheck merge).native.dutyDrain.cut (withLateCheck merge).fleet 0 .a2 0 duty =
      (typedSettled merge).native.dutyDrain.cut (typedSettled merge).fleet 0 .a2 0 duty :=
    (NativeDutyDrain.State.frozenCut rfl).trans (NativeDutyDrain.State.frozenCut rfl).symm
  exact covered duty (supportsTypedCut merge duty (Or.inl ⟨debt, same.symm.trans saved⟩))

private def lateLegacy (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := withLateCheck merge
  let f := NativeDrain.reflect s.fleet 0 lateRow .a1 1
  {s with fleet := f, native := {s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 {phase := .active .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.finishSwitch 0 1 .a1)}}

private theorem finishesWithLateSource (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (withLateCheck merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (lateLegacy merge) := by
  have noHeld (id : Nat) : ¬ NativeDrain.HeldPendingGrant (withLateCheck merge).fleet 0 id := by
    rintro ⟨res, held, exactId, _, _, _, pending, _⟩
    change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
    obtain rfl := List.mem_singleton.mp held
    change 3 = id at exactId
    subst id
    cases pending
  have noWorker : (withLateCheck merge).native.drain.workerCovered (withLateCheck merge).fleet 0 := by
    intro worker held
    change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
    cases held
  have allOrdinary := NativeDrain.State.coveredAtSwitchOfNoneHeld (withLateCheck merge).native.drain
    (withLateCheck merge).fleet 0 1 (ordinaryCoverage merge) noHeld noWorker
  exact .drain _ rfl (.finishSwitch _ _ 0 lateRow .a2 .a1 1
    rfl (by intro h; cases h) rfl rfl rfl allOrdinary) (by intro _ h; cases h)
    (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr (lateCheckLeavesTypedCoverage merge)))

private theorem lateCheckHasNoSnapshot (merge : OpaqueMerge.State) :
    (withLateCheck merge).native.dutyDrain.snapshots (0, 0, .work 9) = none := by
  change (NativeDutyDrain.eligible (beforeFence merge).fleet 0 (.work 9)).orElse (fun _ => none) = none
  cases h : NativeDutyDrain.eligible (beforeFence merge).fleet 0 (.work 9)
  · rfl
  · cases (NativeDutyDrain.eligibleSource h).1

private theorem lateCheckHasNoFinalRows (merge : OpaqueMerge.State) :
    (lateLegacy merge).native.dutyDrain.dispositions (0, 0, .work 9) = none ∧
    (lateLegacy merge).native.dutyDrain.successors (0, 0, .work 9) = none := by
  have noResolution := NativeDutyDrain.State.resolveWithoutProposal
    (s := (withLateCheck merge).native.dutyDrain) (f := (withLateCheck merge).fleet)
    (i := 0) (epoch := 0) (duty := .work 9) rfl rfl
  change ((withLateCheck merge).native.dutyDrain.conclude (withLateCheck merge).fleet 0 .a2 0 .a1 1).dispositions
      (0, 0, .work 9) = none ∧
    ((withLateCheck merge).native.dutyDrain.conclude (withLateCheck merge).fleet 0 .a2 0 .a1 1).successors
      (0, 0, .work 9) = none
  simp [NativeDutyDrain.State.conclude, noResolution]
  exact ⟨rfl, rfl⟩

/-- A source born during the drain can first become executable after
its legacy installation, without a typed carry under the old fence. -/
theorem lateDutyFirstEnablesAfterLegacyInstall (merge : OpaqueMerge.State) :
    ∃ before late installed ready,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      IssueDrainPhase before 0 .a2 .a1 ∧ NativeDutyDrain.source before.fleet (.work 9) = none ∧
      RuleRunner.Step Original before .dispatch (.duties (.check key lateSubject none 9)) late ∧
      NativeDutyDrain.source late.fleet (.work 9) = some deliveredDebt ∧
      late.native.dutyDrain.snapshots (0, 0, .work 9) = none ∧ ¬ DutyExecutable late key (.work 9) ∧
      RuleRunner.Step Original late .dispatch (.drain (.finishSwitch 0 1 .a1)) installed ∧
      installed.native.dutyDrain.dispositions (0, 0, .work 9) = none ∧
      installed.native.dutyDrain.successors (0, 0, .work 9) = none ∧ ¬ DutyExecutable installed key (.work 9) ∧
      RuleRunner.Step Original installed .dispatch (.duties (.answer 5 8)) ready ∧
      (ready.native.drain.ledger ready.fleet 0).phase = .active .a1 ∧
      DutyExecutable ready key (.work 9) ∧ (world ready).currentArchitect key 3 := by
  have append {a b c : RuleRunner.State} (left : RuleRunner.Path Original a b) (right : RuleRunner.Path Original b c) :
      RuleRunner.Path Original a c := by
    induction right with
    | initial => exact left
    | next _ edge ih => exact ih.next edge
  obtain ⟨boot, waits⟩ := divergentPrefix merge
  have source := (append boot waits).next (answerEdge _ 6 7 rfl rfl rfl ⟨rfl, rfl⟩)
  have beforeCheck := append (source.next (fenceEdge merge)) (completesOrdinary merge)
  obtain ⟨noFinal, noSuccessor⟩ := lateCheckHasNoFinalRows merge
  refine ⟨typedSettled merge, withLateCheck merge, lateLegacy merge, answered (lateLegacy merge) 5 8,
    append beforeCheck (completesProposals merge), rfl, rfl, lateCheckEdge merge, rfl, lateCheckHasNoSnapshot merge,
    ?_, finishesWithLateSource merge, noFinal, noSuccessor, ?_,
    answerEdge _ 5 8 rfl rfl rfl ⟨rfl, rfl⟩, rfl, ?_, ⟨rfl, rfl⟩⟩
  · intro executable
    exact executable.2.2.2.1 ⟨5, ask, rfl, rfl, rfl, rfl⟩
  · intro executable
    exact executable.2.2.2.1 ⟨5, ask, rfl, rfl, rfl, rfl⟩
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨{lateRow with stepless := false}, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨id, _, registered, _, _, unanswered⟩
    have same : 5 = id := Option.some.inj registered
    subst id
    cases unanswered

#print axioms lateDutyFirstEnablesAfterLegacyInstall

private def reverseFenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacy merge
  let old := {row with stepless := false, modeEpoch := 1}
  let f := NativeDrain.reflect s.fleet 0 old .a1 2
  {s with fleet := f, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 2).setControl 0 {phase := .draining .a1 .a2, epoch := 2}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a2)}}

private theorem reverseFenceEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacy merge) .dispatch (.drain (.fence 0 .a2)) (reverseFenced merge) :=
  .drain _ rfl (.fence _ _ 0 {row with stepless := false, modeEpoch := 1} .a1 .a2
    rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

/-- The same duty can first become executable while the legacy decider
is draining toward A2. The older carry remains, but this A1 fence does
not put the duty in an A2 snapshot. -/
theorem carriedDutyEnablesDuringReverseDrain (merge : OpaqueMerge.State) :
    ∃ installed fenced ready,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) installed ∧
      (installed.native.drain.ledger installed.fleet 0).phase = .active .a1 ∧
      installed.native.dutyDrain.successors (0, 0, .work 7) = some ⟨deliveredDebt, .a1, 1⟩ ∧
      RuleRunner.Step Original installed .dispatch (.drain (.fence 0 .a2)) fenced ∧
      ¬ DutyExecutable fenced key (.work 7) ∧
      RuleRunner.Step Original fenced .dispatch (.duties (.answer 5 8)) ready ∧
      IssueDrainPhase ready 0 .a1 .a2 ∧
      DutyExecutable ready key (.work 7) ∧ (world ready).currentArchitect key 3 ∧
      ready.native.dutyDrain.snapshots (0, 1, .work 7) = none := by
  have append {a b c : RuleRunner.State} (left : RuleRunner.Path Original a b) (right : RuleRunner.Path Original b c) :
      RuleRunner.Path Original a c := by
    induction right with
    | initial => exact left
    | next _ edge ih => exact ih.next edge
  obtain ⟨boot, waits⟩ := divergentPrefix merge
  have source := (append boot waits).next (answerEdge _ 6 7 rfl rfl rfl ⟨rfl, rfl⟩)
  have ordinary := append (source.next (fenceEdge merge)) (completesOrdinary merge)
  have installed := (append ordinary (completesProposals merge)).next (finishes merge)
  have final := NativeDutyDrain.State.concludesTypedDuty (owner := .a1) (installed := 1)
    rfl rfl (typedResolves merge 7 (Or.inr rfl))
  refine ⟨legacy merge, reverseFenced merge, answered (reverseFenced merge) 5 8, installed, rfl,
    final.2, reverseFenceEdge merge, ?_, answerEdge _ 5 8 rfl rfl rfl ⟨rfl, rfl⟩, rfl,
    ?_, ⟨rfl, rfl⟩, rfl⟩
  · intro executable
    exact executable.2.2.2.1 ⟨5, ask, rfl, rfl, rfl, rfl⟩
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨{row with stepless := false, modeEpoch := 2}, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨askId, _, registered, _, _, unanswered⟩
    have same : 5 = askId := Option.some.inj registered
    subst askId
    cases unanswered

#print axioms carriedDutyEnablesDuringReverseDrain

private theorem noPendingGrantAtExactReaderSlot (f : TimedFleet.State)
    (occupied : f.fleet.occupied = [⟨3, key, ⟨1, 0⟩, .needsGrant⟩])
    (committed : f.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩)) :
    ∀ id, ¬ NativeDrain.HeldPendingGrant f 0 id := by
  rintro id ⟨res, held, same, _, _, _, pending, _⟩
  rw [occupied] at held
  obtain rfl := List.mem_singleton.mp held
  change 3 = id at same
  subst id
  rw [committed] at pending
  cases pending

private def reverseEnabled (merge : OpaqueMerge.State) := answered (reverseFenced merge) 5 8

private def reverseAborted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reverseEnabled merge
  let old := {row with stepless := false, modeEpoch := 2}
  let f := NativeDrain.reflect s.fleet 0 old .a1 3
  {s with fleet := f, native := {s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 .a1 3).setControl 0 {phase := .active .a1, epoch := 3}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.abortSwitch 0 2)}}

private theorem reverseAbortEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reverseEnabled merge) .dispatch (.drain (.abortSwitch 0 2)) (reverseAborted merge) := by
  let s := reverseEnabled merge
  let prior := typedSettled merge
  have noHeld := noPendingGrantAtExactReaderSlot s.fleet rfl rfl
  have atPrevious := noPendingGrantAtExactReaderSlot prior.fleet rfl rfl
  have unchanged := NativeDrain.State.handoverGrantsNoneHeld prior.native.drain prior.fleet 0 .a1 1 atPrevious
  have sameRows : s.native.drain.rows 0 = prior.native.drain.rows 0 := by
    change (prior.native.drain.handoverGrants prior.fleet 0 .a1 1).rows 0 = _
    rw [unchanged]
  have allOrdinary : (s.native.drain.ledger s.fleet 0).covered := by
    intro addr effect seen
    change (s.native.drain.rows 0).effects addr = some effect at seen
    change ∃ d, (s.native.drain.rows 0).dispositions addr = some d
    rw [sameRows] at seen ⊢
    exact ordinaryCoverage merge addr effect seen
  have noWorker : s.native.drain.workerCovered s.fleet 0 := by
    intro worker held
    change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
    cases held
  have typed : s.native.dutyDrain.covered s.fleet 0 .a1 1 := by
    intro duty entry found
    cases duty <;> cases found
  exact .drain _ rfl (.abortSwitch _ _ 0 {row with stepless := false, modeEpoch := 2} .a1 .a2 2
    rfl (by intro h; cases h) rfl rfl rfl
    (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ 3 allOrdinary noHeld noWorker)) (by intro _ h; cases h)
    (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr typed))

/-- A covered reverse abort installs A1 again, preserves the duty's
original source and reservation, and installs no native successor. -/
theorem reverseAbortKeepsCarriedDutyLegacy (merge : OpaqueMerge.State) :
    ∃ ready aborted,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) ready ∧
      IssueDrainPhase ready 0 .a1 .a2 ∧ DutyExecutable ready key (.work 7) ∧
      RuleRunner.Step Original ready .dispatch (.drain (.abortSwitch 0 2)) aborted ∧
      (aborted.native.drain.ledger aborted.fleet 0).phase = .active .a1 ∧
      (aborted.native.drain.ledger aborted.fleet 0).epoch = 3 ∧
      NativeDutyDrain.source aborted.fleet (.work 7) = some deliveredDebt ∧
      aborted.native.dutyDrain.successors (0, 1, .work 7) = none ∧
      (fleet aborted).occupied = (fleet ready).occupied ∧ (world aborted).currentArchitect key 3 := by
  have append {a b c : RuleRunner.State} (left : RuleRunner.Path Original a b) (right : RuleRunner.Path Original b c) :
      RuleRunner.Path Original a c := by
    induction right with
    | initial => exact left
    | next _ edge ih => exact ih.next edge
  obtain ⟨boot, waits⟩ := divergentPrefix merge
  have source := (append boot waits).next (answerEdge _ 6 7 rfl rfl rfl ⟨rfl, rfl⟩)
  have ordinary := append (source.next (fenceEdge merge)) (completesOrdinary merge)
  have legacyPath := (append ordinary (completesProposals merge)).next (finishes merge)
  have during := (legacyPath.next (reverseFenceEdge merge)).next (answerEdge _ 5 8 rfl rfl rfl ⟨rfl, rfl⟩)
  refine ⟨reverseEnabled merge, reverseAborted merge, during, rfl, ?_, reverseAbortEdge merge,
    rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl⟩⟩
  refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨{row with stepless := false, modeEpoch := 2}, rfl, rfl, Or.inl rfl⟩,
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
  rintro ⟨askId, _, registered, _, _, unanswered⟩
  have same : 5 = askId := Option.some.inj registered
  subst askId
  cases unanswered

#print axioms reverseAbortKeepsCarriedDutyLegacy

private def lateReverseFenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := lateLegacy merge
  let old := {lateRow with stepless := false}
  let f := NativeDrain.reflect s.fleet 0 old .a1 2
  {s with fleet := f, native := {s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 2).setControl 0 {phase := .draining .a1 .a2, epoch := 2}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a2)}}

private theorem lateReverseFenceEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (lateLegacy merge) .dispatch (.drain (.fence 0 .a2)) (lateReverseFenced merge) :=
  .drain _ rfl (.fence _ _ 0 {lateRow with stepless := false} .a1 .a2
    rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def lateReverseEnabled (merge : OpaqueMerge.State) := answered (lateReverseFenced merge) 5 8

def lateReverseAborted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := lateReverseEnabled merge
  let old := {lateRow with stepless := false, modeEpoch := 2}
  let f := NativeDrain.reflect s.fleet 0 old .a1 3
  {s with fleet := f, native := {s.native with
    drain := (s.native.drain.handoverGrants s.fleet 0 .a1 3).setControl 0 {phase := .active .a1, epoch := 3}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.abortSwitch 0 2)}}

private theorem lateReverseAbortEdge (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (lateReverseEnabled merge) .dispatch (.drain (.abortSwitch 0 2)) (lateReverseAborted merge) := by
  let s := lateReverseEnabled merge
  let prior := withLateCheck merge
  have noHeld := noPendingGrantAtExactReaderSlot s.fleet rfl rfl
  have atPrevious := noPendingGrantAtExactReaderSlot prior.fleet rfl rfl
  have unchanged := NativeDrain.State.handoverGrantsNoneHeld prior.native.drain prior.fleet 0 .a1 1 atPrevious
  have sameRows : s.native.drain.rows 0 = prior.native.drain.rows 0 := by
    change (prior.native.drain.handoverGrants prior.fleet 0 .a1 1).rows 0 = _
    rw [unchanged]
  have ordinary : (s.native.drain.ledger s.fleet 0).covered := by
    intro addr effect seen
    change (s.native.drain.rows 0).effects addr = some effect at seen
    change ∃ d, (s.native.drain.rows 0).dispositions addr = some d
    rw [sameRows] at seen ⊢
    exact ordinaryCoverage merge addr effect seen
  have noWorker : s.native.drain.workerCovered s.fleet 0 := by
    intro worker held
    change worker ∈ ([] : List NativeDrain.CommittedWorker) at held
    cases held
  have typed : s.native.dutyDrain.covered s.fleet 0 .a1 1 := by
    intro duty entry found
    cases duty <;> cases found
  exact .drain _ rfl (.abortSwitch _ _ 0 {lateRow with stepless := false, modeEpoch := 2} .a1 .a2 2
    rfl (by intro h; cases h) rfl rfl rfl
    (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ 3 ordinary noHeld noWorker)) (by intro _ h; cases h)
    (Or.inr (Or.inr (by intro h; cases h))) (Or.inr (Or.inr typed))

/-- A source born late in the first drain can first become executable
in the reverse drain. A reverse abort retains it under A1, without an old
snapshot, an old typed carry, or a reverse successor. -/
theorem lateDutyEnablesDuringReverseDrainAndAborts (merge : OpaqueMerge.State) :
    ∃ before source installed fenced ready aborted,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) before ∧
      IssueDrainPhase before 0 .a2 .a1 ∧ NativeDutyDrain.source before.fleet (.work 9) = none ∧
      RuleRunner.Step Original before .dispatch (.duties (.check key lateSubject none 9)) source ∧
      RuleRunner.Step Original source .dispatch (.drain (.finishSwitch 0 1 .a1)) installed ∧
      installed.native.dutyDrain.successors (0, 0, .work 9) = none ∧
      RuleRunner.Step Original installed .dispatch (.drain (.fence 0 .a2)) fenced ∧
      ¬ DutyExecutable fenced key (.work 9) ∧
      RuleRunner.Step Original fenced .dispatch (.duties (.answer 5 8)) ready ∧
      IssueDrainPhase ready 0 .a1 .a2 ∧ DutyExecutable ready key (.work 9) ∧
      (world ready).currentArchitect key 3 ∧
      RuleRunner.Step Original ready .dispatch (.drain (.abortSwitch 0 2)) aborted ∧
      (aborted.native.drain.ledger aborted.fleet 0).phase = .active .a1 ∧
      NativeDutyDrain.source aborted.fleet (.work 9) = some deliveredDebt ∧
      aborted.native.dutyDrain.successors (0, 1, .work 9) = none := by
  have append {a b c : RuleRunner.State} (left : RuleRunner.Path Original a b) (right : RuleRunner.Path Original b c) :
      RuleRunner.Path Original a c := by
    induction right with
    | initial => exact left
    | next _ edge ih => exact ih.next edge
  obtain ⟨boot, waits⟩ := divergentPrefix merge
  have source := (append boot waits).next (answerEdge _ 6 7 rfl rfl rfl ⟨rfl, rfl⟩)
  have beforeProposals := append (source.next (fenceEdge merge)) (completesOrdinary merge)
  refine ⟨typedSettled merge, withLateCheck merge, lateLegacy merge, lateReverseFenced merge,
    lateReverseEnabled merge, lateReverseAborted merge, append beforeProposals (completesProposals merge),
    rfl, rfl, lateCheckEdge merge, finishesWithLateSource merge, (lateCheckHasNoFinalRows merge).2,
    lateReverseFenceEdge merge, ?_, answerEdge _ 5 8 rfl rfl rfl ⟨rfl, rfl⟩, rfl, ?_, ⟨rfl, rfl⟩,
    lateReverseAbortEdge merge, rfl, rfl, rfl⟩
  · intro executable
    exact executable.2.2.2.1 ⟨5, ask, rfl, rfl, rfl, rfl⟩
  · refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨{lateRow with stepless := false, modeEpoch := 2}, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
    rintro ⟨askId, _, registered, _, _, unanswered⟩
    have same : 5 = askId := Option.some.inj registered
    subst askId
    cases unanswered

#print axioms lateDutyEnablesDuringReverseDrainAndAborts

/-- This is the exact end state of the checked reverse-abort tape.
Its old architect is still running, and no worker or input is buffered. -/
theorem lateReverseAbortedCanIdle (merge : OpaqueMerge.State) :
    let s := lateReverseAborted merge
    s.native.limits = some {} ∧ s.native.pendingInput = none ∧ s.native.pendingRelease = none ∧
    s.gap = none ∧ s.modeIssue = none ∧
    ((s.native.drain.ledger s.fleet 0).phase = .active .a1) ∧
    (∀ id k, (world s).daemon.attempts id ≠ some ⟨k, .worker, .running⟩) := by
  refine ⟨rfl, rfl, rfl, rfl, rfl, rfl, ?_⟩
  intro id other found
  by_cases same : id = 3
  · subst id
    change some (⟨key, .architect, .running⟩ : Attempt) = some ⟨other, .worker, .running⟩ at found
    cases found
  · change put (put (fun _ => none) 3 (some (⟨key, .architect, .pending⟩ : Attempt)))
      3 (some ⟨key, .architect, .running⟩) id = some ⟨other, .worker, .running⟩ at found
    simp [put, same] at found

#print axioms lateReverseAborted
#print axioms lateReverseAbortedCanIdle

theorem lateReverseAbortedReader (merge : OpaqueMerge.State) :
    (world (lateReverseAborted merge)).currentArchitect ⟨0, 0⟩ 3 := ⟨rfl, rfl⟩

theorem lateReverseAbortedSource (merge : OpaqueMerge.State) :
    NativeDutyDrain.source (lateReverseAborted merge).fleet (.work 9) =
      some ⟨⟨0, 0⟩, 0, 1, none⟩ := rfl

#print axioms lateReverseAbortedReader

theorem lateReverseAbortedHasNoOtherIssue (merge : OpaqueMerge.State) (i : IssueId) (other : i ≠ 0) :
    (world (lateReverseAborted merge)).dispatch.issues i = none := by
  repeat' first
    | rfl
    | (change put _ 0 _ i = none; simp only [put, other, ite_false])

#print axioms lateReverseAbortedHasNoOtherIssue
#print axioms lateReverseAbortedSource

/-- The actual finite reverse-abort tape, with its labels retained for
the causal-input and first-executable checks. -/
def lateReverseTapeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 10 then R9.dutyDepartureState merge n else
  match n with
  | 11 => authored (first merge) 5
  | 12 => committed (authored (first merge) 5) 5
  | 13 => authored (committed (authored (first merge) 5) 5) 6
  | 14 => secondWritten merge
  | 15 => declared (secondWritten merge) 5
  | 16 => firstRegistered merge
  | 17 => differentDeclaration merge
  | 18 => beforeFence merge
  | 19 => fenced merge
  | 20 => completed (fenced merge) (.admissionGrant 0, 3)
  | 21 => completed (completed (fenced merge) (.admissionGrant 0, 3)) (.start, 3)
  | 22 => completed (completed (completed (fenced merge) (.admissionGrant 0, 3)) (.start, 3)) (.executionGrant, 3)
  | 23 => completed (completed (completed (completed (fenced merge) (.admissionGrant 0, 3)) (.start, 3))
      (.executionGrant, 3)) (.personAsk, 5)
  | 24 => ordinarySettled merge
  | 25 => proposed (ordinarySettled merge) 4
  | 26 => typedSettled merge
  | 27 => withLateCheck merge
  | 28 => lateLegacy merge
  | 29 => lateReverseFenced merge
  | 30 => lateReverseEnabled merge
  | _ => lateReverseAborted merge

def lateReverseTapeEvent (n : Nat) : RuleRunner.Event :=
  if n < 10 then R9.dutyDepartureEvent n else
  match n with
  | 10 => .fleet (label (.authorAsk 5 3))
  | 11 => .fleet (label (.commitAsk 5))
  | 12 => .fleet (label (.authorAsk 6 3))
  | 13 => .fleet (label (.commitAsk 6))
  | 14 => .fleet (label (.declarePersonWait 0 5 3))
  | 15 => .fleet (label (.acceptPersonWait 0))
  | 16 => .fleet (label (.declarePersonWait 0 6 3))
  | 17 => .duties (.answer 6 7)
  | 18 => .drain (.fence 0 .a1)
  | 19 => .drain (.complete 0 (.admissionGrant 0, 3))
  | 20 => .drain (.complete 0 (.start, 3))
  | 21 => .drain (.complete 0 (.executionGrant, 3))
  | 22 => .drain (.complete 0 (.personAsk, 5))
  | 23 => .drain (.complete 0 (.personAsk, 6))
  | 24 => .dutyDrain 0 0 (.work 4) ⟨deliveredDebt, .carry⟩
  | 25 => .dutyDrain 0 0 (.work 7) ⟨deliveredDebt, .carry⟩
  | 26 => .duties (.check key lateSubject none 9)
  | 27 => .drain (.finishSwitch 0 1 .a1)
  | 28 => .drain (.fence 0 .a2)
  | 29 => .duties (.answer 5 8)
  | 30 => .drain (.abortSwitch 0 2)
  | _ => .fleet .tick

def lateReverseTapeOwner (n : Nat) : Part :=
  if n < 10 then R9.dutyDepartureOwner n else
  match n with
  | 10 | 12 | 14 | 16 => .agent
  | 15 => .daemon
  | _ => .dispatch

theorem lateReverseTapeEdge (merge : OpaqueMerge.State) (n : Nat) (early : n < 31) :
    ComposedStep Original (lateReverseTapeState merge n) {} (lateReverseTapeOwner n)
      (lateReverseTapeEvent n) none (lateReverseTapeState merge (n + 1)) {} := by
  by_cases initial : n < 10
  · have pre : n ≤ 10 := by omega
    have post : n + 1 ≤ 10 := by omega
    simpa [lateReverseTapeState, lateReverseTapeOwner, lateReverseTapeEvent, initial, pre, post]
      using R9.dutyDeparturePrefixEdge merge n (by omega)
  have start : 10 ≤ n := by omega
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le start
  obtain ⟨a, b, c, d, e, f, g⟩ := divergentAskEdges merge
  obtain ⟨h, i, j, k, l⟩ := ordinaryCompletionEdges merge
  obtain ⟨m, p⟩ := ordinaryProposalEdges merge
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | offset
  all_goals first | omega | refine ⟨?_, rfl, Or.inr (Or.inl trivial)⟩
  · exact a
  · exact b
  · exact c
  · exact d
  · exact e
  · exact f
  · exact g
  · exact answerEdge _ 6 7 rfl rfl rfl ⟨rfl, rfl⟩
  · exact fenceEdge merge
  · exact h
  · exact i
  · exact j
  · exact k
  · exact l
  · exact m
  · exact p
  · exact lateCheckEdge merge
  · exact finishesWithLateSource merge
  · exact lateReverseFenceEdge merge
  · exact answerEdge _ 5 8 rfl rfl rfl ⟨rfl, rfl⟩
  · exact lateReverseAbortEdge merge

theorem lateReverseTapeFirstExecutable (merge : OpaqueMerge.State) :
    DutyExecutable (lateReverseTapeState merge 30) key (.work 9) ∧
    ∀ n < 30, ¬ DutyExecutable (lateReverseTapeState merge n) key (.work 9) := by
  constructor
  · have enabled : DutyExecutable (lateReverseEnabled merge) key (.work 9) := by
      refine ⟨⟨_, rfl, rfl, rfl⟩, ⟨{lateRow with stepless := false, modeEpoch := 2}, rfl, rfl, Or.inl rfl⟩,
        ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, Or.inl ⟨3, rfl, rfl⟩⟩
      rintro ⟨askId, _, registered, _, _, unanswered⟩
      have same : 5 = askId := Option.some.inj registered
      subst askId
      cases unanswered
    exact enabled
  · intro n early executable
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    all_goals first
      | omega
      | exact executable.2.2.2.1 ⟨5, ask, rfl, rfl, rfl, rfl⟩
      | (obtain ⟨_, absent, _, _⟩ := executable.1; cases absent)

#print axioms lateReverseTapeState
#print axioms lateReverseTapeOwner
#print axioms lateReverseTapeEvent
#print axioms lateReverseTapeEdge
#print axioms lateReverseTapeFirstExecutable

theorem lateReverseTapeNoOldSnapshot (merge : OpaqueMerge.State) (n : Nat)
    (afterFence : 18 < n) (beforeFinish : n ≤ 27) :
    (lateReverseTapeState merge n).native.dutyDrain.snapshots (0, 0, .work 9) = none := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (show 19 ≤ n by omega)
  rcases offset with _ | _ | _ | _ | _ | _ | _ | _ | _ | offset <;>
    first | omega | exact lateCheckHasNoSnapshot merge

theorem lateReverseTapeInstallNoTypedRows (merge : OpaqueMerge.State) :
    (lateReverseTapeState merge 28).native.dutyDrain.dispositions (0, 0, .work 9) = none ∧
    (lateReverseTapeState merge 28).native.dutyDrain.successors (0, 0, .work 9) = none :=
  lateCheckHasNoFinalRows merge

#print axioms lateReverseTapeNoOldSnapshot
#print axioms lateReverseTapeInstallNoTypedRows

/-- All five ordinary entries of this prefix have recorded receipts
and actual completion by cut 24. -/
theorem lateReverseTapeOrdinaryCovered (merge : OpaqueMerge.State) :
    ((lateReverseTapeState merge 24).native.drain.ledger (lateReverseTapeState merge 24).fleet 0).covered := by
  have atCut : lateReverseTapeState merge 24 = ordinarySettled merge := rfl
  rw [atCut]
  intro addr effect known
  exact ordinaryRowsCovered merge addr effect known

#print axioms lateReverseTapeOrdinaryCovered

end
end Engine.V7.Contracts.Proofs.R9ADelivery
