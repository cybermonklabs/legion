import Engine.Proofs.R9.DeparturePrefix

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def root : Issue := {row := ⟨.in_progress, true, ⟨2, 0⟩⟩}
private def asked : PersonAsk := ⟨key, 4, .workDecision 7⟩
private abbrev label (e : V6.Event) : TimedFleet.Event := .base (.engine (.engine e))
private def running (merge : OpaqueMerge.State) := dutyDepartureState merge 8

private def update (s : RuleRunner.State) (e : V6.Event) (w : World) : RuleRunner.State :=
  let f := { s.fleet with fleet := { fleet s with engine := { (fleet s).engine with world := w } } }
  { s with fleet := f, native := s.native.captureFleet s.fleet (label e) f }

private def authored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := running merge
  let w := world s
  update s (.authorAsk 5 3) { w with agents := { w.agents with
    personAskIntents := put w.agents.personAskIntents 5 (some asked) } }

private def committed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authored merge
  let w := world s
  update s (.commitAsk 5) { w with dispatch := { w.dispatch with
    personAsks := put w.dispatch.personAsks 5 (some asked) } }

private def declared (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := committed merge
  let w := world s
  update s (.declarePersonWait 0 5 3) { w with agents := { w.agents with
    personWaitIntents := put w.agents.personWaitIntents 0 (some 5) } }

private def accepted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := declared merge
  let w := world s
  update s (.acceptPersonWait 0) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 (some 5) } }

private def departedWait (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := accepted merge
  let w := world s
  update s (.attemptEnded 3) { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .ended⟩) } }

private def answeredWait (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := departedWait merge
  let f := NativeDuties.recordAnswer s.fleet 5 7 asked
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.answer 5) key 7
    choice := s.native.captureChoice s.fleet f } }

private def fencedWait (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := answeredWait merge
  let f := NativeDrain.reflect s.fleet 0 root .a2 1
  { s with fleet := f, native := { s.native with
    drain := s.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private def wokenWait (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := fencedWait merge
  let w := world s
  update s (.wakePersonWait 0) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 none } }

private theorem lift {rules : Rules} {s : RuleRunner.State} {w : World} {p e}
    (move : Move (world s) p e w) (current : V7.Event.currentV7 e = true)
    (regular : TimedFleet.regular (.engine (.engine e))) (sample : s.fleet.baseGuard (.engine (.engine e)))
    (allowed : Fleet.allowCore (.engine e)) (gate : (fleet s).engineGate (.engine e))
    (gap : s.gap = none) (unattached : s.modeIssue = none)
    (native : rules.permitsNativeFleet s (label e) (update s e w).fleet)
    (drain : rules.permitsDrainFleet s (label e) (update s e w).fleet)
    (kept : rules.parent = .original := by rfl) :
    RuleRunner.Step rules s p (.fleet (label e)) (update s e w) :=
  .fleet s (.native (.base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ move current) allowed gate) regular sample))
    (by apply RuleRunner.State.keepsModeAtOfKeepsMode; intro i h; rw [unattached] at h; cases h)
    gap trivial (Or.inl kept) native drain

private theorem blankCapture {rules : Rules} {s t : RuleRunner.State} {e : TimedFleet.Event}
    (found : ∀ i, (world t).dispatch.issues i = (world s).dispatch.issues i)
    (authored : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet t.fleet e i a = none)
    (consumed : ∀ i a, NativeDrain.captureCommit s.fleet t.fleet e i a = false) :
    rules.permitsDrainFleet s e t.fleet := by
  unfold RuleRunner.Rules.permitsDrainFleet
  split
  · trivial
  · refine ⟨fun i row saved => ⟨row, (found i).trans saved, rfl, rfl⟩, ?_, ?_⟩
    · intro i a effect written
      rw [authored i a] at written
      cases written
    · intro i a written
      rw [consumed i a] at written
      cases written

private theorem authoredStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (running merge) .agent (.fleet (label (.authorAsk 5 3))) (authored merge) := by
  let s := running merge
  let t := authored merge
  have held : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  refine lift (.authorAsk _ 5 0 3 asked root rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..))
    rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, asked, rfl, ⟨root, rfl, rfl, Or.inl rfl⟩, held, ⟨rfl, rfl⟩⟩ ?_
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
        have stamp : (⟨5, .personAsk, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, root, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · have stored : (world t).agents.personAskIntents 5 = some asked := rfl
        rw [stored] at captured
        simp [asked, key, Ne.symm exactIssue] at captured
    · simp [Ne.symm exactId] at captured
  · rintro _ ⟨kind, _⟩ written
    cases kind <;> cases written

private theorem committedStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authored merge) .dispatch (.fleet (label (.commitAsk 5))) (committed merge) := by
  let s := authored merge
  let t := committed merge
  refine lift (.commitAsk _ 5 asked root rfl rfl rfl rfl) rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ written
    cases kind <;> try cases written
    change (decide (5 = id ∧ (world s).dispatch.personAsks id = none) &&
      ((world t).dispatch.personAsks id).any (fun a => decide (a.key.issue = i))) = true at written
    have exactId := (of_decide_eq_true (Bool.and_eq_true_iff.mp written).1).1
    subst id
    have exactIssue : i = 0 := (of_decide_eq_true (Bool.and_eq_true_iff.mp written).2).symm
    subst i
    refine ⟨?_, fun impossible => by cases impossible⟩
    intro effect stamp
    have same : (⟨5, .personAsk, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj stamp
    subst effect
    exact ⟨root, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩

private theorem declaredStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (committed merge) .agent (.fleet (label (.declarePersonWait 0 5 3))) (declared merge) := by
  refine lift (.declarePersonWait _ 5 0 3 asked root rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..))
    rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, asked, rfl, rfl, ⟨root, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ⟨rfl, rfl⟩⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem acceptedStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (declared merge) .daemon (.fleet (label (.acceptPersonWait 0))) (accepted merge) := by
  refine lift (.acceptPersonWait _ 0 5 rfl rfl) rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, 5, asked, rfl, rfl, rfl, rfl, ⟨root, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem departedStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (accepted merge) .daemon (.fleet (label (.attemptEnded 3))) (departedWait merge) := by
  refine lift (.endAttempt _ 3 ⟨key, .architect, .running⟩ rfl (by decide)) rfl trivial ⟨_, rfl, rfl⟩
    trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem answeredStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (departedWait merge) .dispatch (.duties (.answer 5 7)) (answeredWait merge) :=
  .duties _ trivial (.answer _ _ _ 5 7 asked rfl rfl ⟨rfl, rfl⟩) (by intro i h; cases h)

private theorem fencedStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (answeredWait merge) .dispatch (.drain (.fence 0 .a1)) (fencedWait merge) :=
  .drain _ rfl (.fence _ _ 0 root .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def earlyWakeRule : Rules := { wakesAfterFence := true }

private theorem oldWokeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step earlyWakeRule (fencedWait merge) .daemon (.fleet (label (.wakePersonWait 0))) (wokenWait merge) := by
  refine lift (.wakePersonWait _ 0 5 rfl rfl) rfl trivial
    ⟨5, asked, {root with modeEpoch := 1}, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
    trivial trivial rfl rfl ⟨trivial, 5, asked, rfl, rfl, rfl, rfl,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, Or.inr rfl⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem fencedWakeRefused (merge : OpaqueMerge.State) (next : RuleRunner.State) :
    ¬ RuleRunner.Step Original (fencedWait merge) .daemon (.fleet (label (.wakePersonWait 0))) next := by
  intro step
  have native : ∃ f, Original.permitsNativeFleet (fencedWait merge) (label (.wakePersonWait 0)) f := by
    cases step <;> exact ⟨_, by assumption⟩
  obtain ⟨_, _, id, payload, idFound, askFound, _, _, _, owns⟩ := native
  have knownId : 5 = id := Option.some.inj idFound
  subst id
  have same : asked = payload := Option.some.inj askFound
  subst payload
  rcases owns with active | bad
  · obtain ⟨_, _, _, _, bad, _⟩ := active
    cases bad
  · cases bad

private theorem runningFromBoot (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (running merge) := by
  have go (n : Nat) (bound : n ≤ 8) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n prior => exact (prior (by omega)).next (dutyDeparturePrefixEdge merge n (by omega)).1
  exact go 8 (by decide)

/-- At a configured boot-reachable cut the selected fault wakes the
answered registration during its drain. The original cannot clear that
same registration until its native ownership returns. -/
theorem fencedWakeNativeControl (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (fencedWait merge) ∧
    CurrentWait (fencedWait merge) key 5 ∧ (world (fencedWait merge)).dispatch.personAnswers 5 = some () ∧
    ((fencedWait merge).native.drain.ledger (fencedWait merge).fleet 0).phase = .draining .a2 .a1 ∧
    (∀ next, ¬ RuleRunner.Step Original (fencedWait merge) .daemon (.fleet (label (.wakePersonWait 0))) next) ∧
    RuleRunner.Step earlyWakeRule (fencedWait merge) .daemon (.fleet (label (.wakePersonWait 0))) (wokenWait merge) ∧
    (world (wokenWait merge)).daemon.personWaits 0 = none ∧ (fleet (wokenWait merge)).hasAdmittedSlot key ∧
    DutyOpen (wokenWait merge) key (.work 7) ∧ ¬ ArchitectOwed (wokenWait merge) key ∧
    (∀ attempt, ¬ (world (wokenWait merge)).currentArchitect key attempt) ∧
    (∀ id ticket, ¬ PendingStart (wokenWait merge) id ticket) := by
  have started := runningFromBoot merge
  have untilWait := (started.next (authoredStep merge)).next (committedStep merge)
  have registered := (untilWait.next (declaredStep merge)).next (acceptedStep merge)
  have toFence := ((registered.next (departedStep merge)).next (answeredStep merge)).next (fencedStep merge)
  refine ⟨toFence, ⟨asked, rfl, rfl, rfl, rfl, rfl, {root with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩,
    rfl, rfl, fencedWakeRefused merge, oldWokeStep merge, rfl, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    ⟨_, rfl, rfl, rfl⟩, ?_, ?_, ?_⟩
  · intro owed
    obtain ⟨_, _, _, _, impossible, _⟩ := owed.2.2
    cases impossible
  · intro id live
    have exactId : 3 = id := Option.some.inj live.1
    subst id
    cases live.2
  · intro id ticket pending
    by_cases exactId : id = 3
    · subst id
      cases pending.2.1
    · have found := pending.1
      change put (fun _ => none) 3 (some _) id = some ticket at found
      simp [put, exactId] at found

#print axioms fencedWakeNativeControl

private abbrev aGrant : NativeDrain.Addr := (.admissionGrant 0, 3)
private abbrev aStart : NativeDrain.Addr := (.start, 3)
private abbrev aExecution : NativeDrain.Addr := (.executionGrant, 3)
private abbrev aAsk : NativeDrain.Addr := (.personAsk, 5)
private def answerDebt : NativeDutyDrain.Debt := ⟨key, 0, 1, none⟩

private def markComplete (s : RuleRunner.State) (addr : NativeDrain.Addr) : RuleRunner.State :=
  let drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose addr .completed)
  { s with native := { s.native with drain } }

private theorem comp (s : RuleRunner.State) (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (untracked : s.gap = none) (unattached : s.modeIssue = none)
    (phase : (s.native.drain.ledger s.fleet 0).phase = .draining .a2 .a1)
    (available : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (openEffect : NativeDrain.Open s.native.drain 0 addr effect)
    (receipt : (s.native.drain.rows 0).receipts addr = some 0)
    (earlier : 0 < (s.native.drain.ledger s.fleet 0).epoch) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 addr)) (markComplete s addr) := by
  have edge := NativeDrain.Step.complete s.native.drain s.fleet 0 addr effect 0
    ⟨available, .a2, .a1, phase⟩ openEffect receipt earlier
  have agrees : s.keepsMode s.fleet := by intro i h; rw [unattached] at h; cases h
  simpa only [markComplete, untracked, Option.map_none, RuleRunner.Rules.afterNativeDutyDrain] using
    (RuleRunner.Step.drain (rules := Original) s rfl edge agrees (Or.inr (Or.inl rfl)) trivial)

private def settled (merge : OpaqueMerge.State) : RuleRunner.State :=
  markComplete (markComplete (markComplete (markComplete (fencedWait merge) aGrant) aStart) aExecution) aAsk

private theorem settles (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (fencedWait merge) (settled merge) := by
  have a := comp (fencedWait merge) aGrant ⟨3, .admissionGrant 0, .a2, 0⟩
    rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have b := comp (markComplete (fencedWait merge) aGrant) aStart ⟨3, .start, .a2, 0⟩
    rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have c := comp (markComplete (markComplete (fencedWait merge) aGrant) aStart) aExecution ⟨3, .executionGrant, .a2, 0⟩
    rfl rfl rfl (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have d := comp (markComplete (markComplete (markComplete (fencedWait merge) aGrant) aStart) aExecution)
    aAsk ⟨5, .personAsk, .a2, 0⟩ rfl rfl rfl (by intro h; cases h)
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  exact .next (.next (.next (.next .initial a) b) c) d

private def intent : NativeDutyDrain.Disposition := ⟨answerDebt, .carry⟩
private def withCarry (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := settled merge
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record 0 0 (.work 7) intent } }

private theorem answerOpenBeforeFence (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (answeredWait merge).fleet 0 (.work 7) = some answerDebt :=
  NativeDutyDrain.eligibleOfSource rfl rfl ⟨root, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩

private theorem answerOpenAtFence (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (settled merge).fleet 0 (.work 7) = some answerDebt :=
  NativeDutyDrain.eligibleOfSource rfl rfl ⟨{root with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩

private theorem answerSnapshot (merge : OpaqueMerge.State) :
    (settled merge).native.dutyDrain.snapshots (0, 0, .work 7) = some answerDebt := by
  change (NativeDutyDrain.eligible (answeredWait merge).fleet 0 (.work 7)).orElse (fun _ => none) = some answerDebt
  rw [answerOpenBeforeFence]
  rfl

private theorem carryAnswer (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (settled merge) .dispatch (.dutyDrain 0 0 (.work 7) intent) (withCarry merge) :=
  .dutyDrain _ _ _ _ _ ⟨rfl, (by intro h; cases h), rfl, rfl, .a1, rfl, Or.inl ⟨rfl,
    .carry answerDebt answerDebt ((NativeDutyDrain.State.frozenCut rfl).trans (answerSnapshot merge))
      (answerOpenAtFence merge) ⟨rfl, rfl, rfl, fun _ h => h⟩⟩⟩

private theorem carryProposalRecorded (merge : OpaqueMerge.State) :
    (withCarry merge).native.dutyDrain.proposals (0, 0, .work 7) = some intent := rfl

private theorem noAnswerDisposition (merge : OpaqueMerge.State) :
    (withCarry merge).native.dutyDrain.dispositions (0, 0, .work 7) = none := rfl

private theorem answerNotDecided (merge : OpaqueMerge.State) :
    (world (withCarry merge)).dispatch.decided 7 = none := rfl

private theorem answerNotInvalidated (merge : OpaqueMerge.State) :
    ¬ ∃ row, (world (withCarry merge)).dispatch.issues 0 = some row ∧
      (key ≠ row.key 0 ∨ row.closed = some key ∨ ∃ stop, row.stopped = some stop ∧ stop.stopped = key) := by
  rintro ⟨row, found, bad⟩
  have same : ({root with modeEpoch := 1} : Issue) = row := Option.some.inj found
  subst row
  rcases bad with impossible | impossible | ⟨_, impossible, _⟩
  · exact impossible rfl
  · cases impossible
  · cases impossible

private theorem resolvesWorkCarry (d : NativeDutyDrain.State) (f : TimedFleet.State)
    (absent : d.dispositions (0, 0, .work 7) = none)
    (proposed : d.proposals (0, 0, .work 7) = some intent)
    (undecided : (NativeDuties.world f).dispatch.decided 7 = none)
    (current : ¬ ∃ row, (NativeDuties.world f).dispatch.issues 0 = some row ∧
      (key ≠ row.key 0 ∨ row.closed = some key ∨ ∃ stop, row.stopped = some stop ∧ stop.stopped = key))
    (eligible : NativeDutyDrain.eligible f 0 (.work 7) = some answerDebt) :
    d.resolve f 0 0 (.work 7) = some intent :=
  NativeDutyDrain.State.resolveCarry (s := d) (f := f) (i := 0) (epoch := 0) (duty := .work 7) (debt := answerDebt)
    absent proposed (fun h => h undecided) (fun h => h.elim current False.elim) eligible

private theorem writeDutyDrainKeepsFleet (s : RuleRunner.State) (d : NativeDutyDrain.State) :
    ({s with native := {s.native with dutyDrain := d}} : RuleRunner.State).fleet = s.fleet := rfl

section
attribute [local irreducible] settled

private theorem carryKeepsFleet (merge : OpaqueMerge.State) :
    (withCarry merge).fleet = (settled merge).fleet := by
  simp only [withCarry, writeDutyDrainKeepsFleet]

end

section
attribute [local irreducible] withCarry settled

private theorem resolveAnswer (merge : OpaqueMerge.State) :
    (withCarry merge).native.dutyDrain.resolve (withCarry merge).fleet 0 0 (.work 7) = some intent := by
  have eligible : NativeDutyDrain.eligible (withCarry merge).fleet 0 (.work 7) = some answerDebt := by
    rw [carryKeepsFleet]
    exact answerOpenAtFence merge
  exact resolvesWorkCarry (withCarry merge).native.dutyDrain (withCarry merge).fleet
    (noAnswerDisposition merge) (carryProposalRecorded merge) (answerNotDecided merge)
    (answerNotInvalidated merge) eligible

end

private theorem exactCutSupport (merge : OpaqueMerge.State) (duty : NativeDuties.Duty)
    (debt : NativeDutyDrain.Debt)
    (stored : (withCarry merge).native.dutyDrain.cut (withCarry merge).fleet 0 .a2 0 duty = some debt) :
    duty = .work 7 := by
  rw [NativeDutyDrain.State.frozenCut rfl] at stored
  have fromFence : NativeDutyDrain.eligible (answeredWait merge).fleet 0 duty = some debt := by
    change (NativeDutyDrain.eligible (answeredWait merge).fleet 0 duty).orElse (fun _ => none) = some debt at stored
    simpa using stored
  have source := (NativeDutyDrain.eligibleSource fromFence).1
  cases duty with
  | work id =>
    by_cases exactId : id = 7
    · subst id
      rfl
    · change ((put (fun _ => none) 7 (some (⟨key, 0, 1⟩ : OwedRecord)) id).map _) = some debt at source
      simp [put, exactId] at source
  | refusal id => cases source
  | parent id => cases source

private theorem waitCovered (merge : OpaqueMerge.State) :
    (withCarry merge).native.dutyDrain.covered (withCarry merge).fleet 0 .a2 0 := by
  have done : ((withCarry merge).native.dutyDrain.resolve (withCarry merge).fleet 0 0 (.work 7)).isSome := by
    rw [resolveAnswer]
    rfl
  constructor
  · intro duty debt stored
    obtain rfl := exactCutSupport merge duty debt stored
    exact done
  · intro duty record known
    by_cases same : duty = .work 7
    · subst duty
      exact done
    · have different : ((0, 0, duty) : NativeDutyDrain.Address) ≠ (0, 0, .work 7) :=
        fun bad => same (congrArg (fun a : NativeDutyDrain.Address => a.2.2) bad)
      change put (fun _ => none) (0, 0, NativeDuties.Duty.work 7) (some intent) (0, 0, duty) =
        some record at known
      simp [put, different] at known

private theorem oldWakeAddresses (merge : OpaqueMerge.State) (addr : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect)
    (present : ((fencedWait merge).native.drain.rows 0).effects addr = some effect) :
    addr = aGrant ∨ addr = aStart ∨ addr = aExecution ∨ addr = aAsk := by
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

private theorem completingKeepsEffects (s : RuleRunner.State) (addr : NativeDrain.Addr) :
    ((markComplete s addr).native.drain.rows 0).effects = (s.native.drain.rows 0).effects := rfl

private theorem completedEffectsUnchanged (merge : OpaqueMerge.State) :
    ((withCarry merge).native.drain.rows 0).effects = ((fencedWait merge).native.drain.rows 0).effects := by
  change ((settled merge).native.drain.rows 0).effects = _
  simp only [settled, completingKeepsEffects]

private theorem recordedOldDisposition (merge : OpaqueMerge.State) (addr : NativeDrain.Addr)
    (specific : addr = aGrant ∨ addr = aStart ∨ addr = aExecution ∨ addr = aAsk) :
    ((withCarry merge).native.drain.rows 0).dispositions addr = some .completed := by
  rcases specific with rfl | rfl | rfl | rfl <;> rfl

private theorem ordinaryWakeCoverage (merge : OpaqueMerge.State) :
    ((withCarry merge).native.drain.ledger (withCarry merge).fleet 0).covered := by
  intro addr effect stored
  have initial := (congrFun (completedEffectsUnchanged merge) addr).symm.trans stored
  exact ⟨.completed, recordedOldDisposition merge addr (oldWakeAddresses merge addr effect initial)⟩

private theorem noPendingWakeGrant (merge : OpaqueMerge.State) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (withCarry merge).fleet 0 id := by
  rintro ⟨res, held, exactId, _, _, _, pending, _⟩
  change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
  have same : res = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := by simpa using held
  subst res
  change 3 = id at exactId
  subst id
  cases pending

private theorem allOldEffects (merge : OpaqueMerge.State) (generation : Nat) :
    let s := withCarry merge
    s.native.drain.coveredAtSwitch s.fleet 0 generation :=
  NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ generation
    (ordinaryWakeCoverage merge) (noPendingWakeGrant merge)

private def switchWake (merge : OpaqueMerge.State) (abort : Bool) : RuleRunner.State :=
  let s := withCarry merge
  let mode := if abort then OpaqueModeDrain.Mode.a2 else .a1
  let generation := if abort then 2 else 1
  let reflected := NativeDrain.reflect s.fleet 0 {root with modeEpoch := 1} mode generation
  let drain := (s.native.drain.handoverGrants s.fleet 0 mode generation).setControl 0
    {phase := .active mode, epoch := generation}
  let e : NativeDrain.Event := if abort then .abortSwitch 0 1 else .finishSwitch 0 1 .a1
  { s with
    fleet := reflected
    native := { s.native with drain, dutyDrain := Original.afterNativeDutyDrain s 0 reflected e } }

private theorem abortWakes (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (withCarry merge) .dispatch (.drain (.abortSwitch 0 1)) (switchWake merge true) :=
  .drain _ rfl (.abortSwitch _ _ 0 {root with modeEpoch := 1} .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (allOldEffects merge 2)) (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (waitCovered merge)))

private theorem handoffWait (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (withCarry merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (switchWake merge false) :=
  .drain _ rfl (.finishSwitch _ _ 0 {root with modeEpoch := 1} .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (allOldEffects merge 1)) (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (waitCovered merge)))

private def wakeAfterAbort (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := switchWake merge true
  let w := world s
  update s (.wakePersonWait 0) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 none } }

private theorem readsAbortWake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (switchWake merge true) .daemon (.fleet (label (.wakePersonWait 0))) (wakeAfterAbort merge) := by
  refine lift (.wakePersonWait _ 0 5 rfl rfl) rfl trivial
    ⟨5, asked, {root with modeEpoch := 2}, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩
    trivial trivial rfl rfl ⟨trivial, 5, asked, rfl, rfl, rfl, rfl, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      Or.inl ⟨{root with modeEpoch := 2}, rfl, rfl, rfl, rfl, rfl⟩⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

/-- The same answered ask and its clock survive both covered conclusions.
Abort returns the same slot to A2 and its actual wake clears that ask.
Finish to A1 carries the debt, but does not perform a native wake. -/
theorem answeredWaitCutoverControl (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (fencedWait merge) (withCarry merge) ∧
    RuleRunner.Step Original (withCarry merge) .dispatch (.drain (.abortSwitch 0 1)) (switchWake merge true) ∧
    RuleRunner.Step Original (withCarry merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (switchWake merge false) ∧
    RuleRunner.Step Original (switchWake merge true) .daemon (.fleet (label (.wakePersonWait 0))) (wakeAfterAbort merge) ∧
    (world (wakeAfterAbort merge)).daemon.personWaits 0 = none ∧
    (fleet (wakeAfterAbort merge)).occupied = (fleet (fencedWait merge)).occupied ∧
    NativeDutyDrain.source (wakeAfterAbort merge).fleet (.work 7) = some answerDebt ∧
    CurrentWait (switchWake merge false) key 5 ∧ (world (switchWake merge false)).dispatch.personAnswers 5 = some () ∧
    (fleet (switchWake merge false)).occupied = (fleet (fencedWait merge)).occupied ∧
    ((switchWake merge false).native.dutyDrain.successors (0, 0, .work 7)) = some ⟨answerDebt, .a1, 1⟩ := by
  refine ⟨(settles merge).next (carryAnswer merge), abortWakes merge, handoffWait merge, readsAbortWake merge,
    rfl, rfl, rfl, ⟨asked, rfl, rfl, rfl, rfl, rfl, {root with modeEpoch := 1, stepless := false},
      rfl, rfl, Or.inl rfl⟩, rfl, rfl, ?_⟩
  exact (NativeDutyDrain.State.concludesTypedDuty rfl rfl (resolveAnswer merge)).2

#print axioms answeredWaitCutoverControl

end
end Engine.V7.Contracts.Proofs.R9
