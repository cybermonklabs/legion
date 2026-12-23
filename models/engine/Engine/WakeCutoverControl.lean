import Engine.DeparturePrefix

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
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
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
    ⟨trivial, asked, rfl, ⟨root, rfl, rfl, Or.inl rfl⟩, held, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨root, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ ?_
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
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨root, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ ?_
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
    (earlier : 0 < (s.native.drain.ledger s.fleet 0).epoch)
    (settled : s.native.drain.mayCompleteStart s.fleet 0 effect 0 := by intro kind; cases kind) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 addr)) (markComplete s addr) := by
  have edge := NativeDrain.Step.complete s.native.drain s.fleet 0 addr effect 0
    ⟨available, .a2, .a1, phase⟩ openEffect receipt earlier settled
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
    (by intro _; exact ⟨rfl, _, _, .ended, rfl, rfl, rfl, rfl, by decide, rfl⟩)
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

private def returnedIssue : Issue := {root with modeEpoch := 2}
private def nextAttempt : Attempt := ⟨key, .architect, .pending⟩
private def retryTicket : StartClock := ⟨key, .architect, 1⟩

private def wakeCaptured (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def pendingOnAnswer (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := switchWake merge true
  let w := world s
  wakeCaptured s (.start key 4) { s.fleet with
    starts := put s.fleet.starts 4 (some retryTicket)
    fleet := { fleet s with engine := { (fleet s).engine with world := { w with
      daemon := { w.daemon with attempts := put w.daemon.attempts 4 (some nextAttempt) } } } } }

private theorem noAttemptBeforePending (merge : OpaqueMerge.State) :
    ¬ LiveOrReplacing (world (switchWake merge true)) key := by
  rintro ⟨id, attempt, found, _, _, phase⟩
  by_cases same : id = 3
  · subst id
    have exactAttempt : (⟨key, .architect, .ended⟩ : Attempt) = attempt := Option.some.inj found
    subst attempt
    rcases phase with h | h <;> cases h
  · change put (put (put (fun _ => none) 3 (some ⟨key, .architect, .pending⟩)) 3
      (some ⟨key, .architect, .running⟩)) 3 (some ⟨key, .architect, .ended⟩) id = some attempt at found
    simp [put, same] at found

private theorem queuePendingOnAnswer (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (switchWake merge true) .daemon (.fleet (.start key 4)) (pendingOnAnswer merge) := by
  let s := switchWake merge true
  let t := pendingOnAnswer merge
  have admitted : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have notUnanswered : ¬ (world s).openPersonWait key := by
    rintro ⟨id, _, register, _, _, missing⟩
    have idEq : 5 = id := Option.some.inj register
    subst id
    cases missing
  have actual : TimedFleet.Step s.fleet .daemon (.start key 4) t.fleet :=
    .start _ _ _ (fleet t) (.engine _ _ _ _ (.retryArchitect _ key 4 returnedIssue 0 rfl rfl
      (Or.inl rfl) (List.mem_cons_self ..) rfl notUnanswered (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, admitted⟩)
      (Nat.le_refl 0) (noAttemptBeforePending merge) rfl rfl
  refine .fleet s (.native actual) (by intro i missing; cases missing) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero Original _ _ rfl,
      Or.inl ⟨returnedIssue, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ known => by cases known⟩ ?_
  refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (4 = id ∧ key.issue = i ∧ s.fleet.starts id = none) &&
      (t.fleet.starts id).any (fun ticket => decide (ticket.key = key)) then
      (world s).dispatch.issues i |>.map (fun x => ⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases same : id = 4
    · subst id
      by_cases scope : i = 0
      · subst i
        have found : (⟨4, .start, .a2, 2⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, returnedIssue, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · simp [key, Ne.symm scope] at captured
    · simp [Ne.symm same] at captured
  · rintro _ ⟨kind, _⟩ written
    cases kind <;> cases written

private def clearAnswered (s : RuleRunner.State) : RuleRunner.State :=
  let w := world s
  update s (.wakePersonWait 0) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 none } }

private theorem nativeClearAnswer (s : RuleRunner.State)
    (cfg : s.native.limits = some {}) (quiet : s.native.pendingInput = none)
    (noGap : s.gap = none) (unattached : s.modeIssue = none)
    (registered : (world s).daemon.personWaits 0 = some 5)
    (answer : (world s).dispatch.personAnswers 5 = some ())
    (payload : (world s).dispatch.personAsks 5 = some asked)
    (issue : (world s).dispatch.issues 0 = some returnedIssue)
    (held : (fleet s).hasAdmittedSlot key) (nativeOwner : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key) :
    RuleRunner.Step Original s .daemon (.fleet (label (.wakePersonWait 0))) (clearAnswered s) := by
  refine lift (.wakePersonWait _ 0 5 registered answer) rfl trivial
    ⟨5, asked, returnedIssue, registered, answer, payload, issue, rfl, Or.inl rfl⟩
    trivial trivial noGap unattached ?_ ?_
  · unfold RuleRunner.Rules.permitsNativeFleet
    rw [cfg]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], 5, asked, registered, payload, answer, rfl, held,
      Or.inl nativeOwner⟩
  · exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem wakeUnsent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (pendingOnAnswer merge) .daemon (.fleet (label (.wakePersonWait 0)))
      (clearAnswered (pendingOnAnswer merge)) :=
  nativeClearAnswer _ rfl rfl rfl rfl rfl rfl rfl rfl
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩ ⟨returnedIssue, rfl, rfl, rfl, rfl, rfl⟩

private def fencePendingWake (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := clearAnswered (pendingOnAnswer merge)
  let f := NativeDrain.reflect s.fleet 0 returnedIssue .a2 3
  { s with fleet := f, native := { s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 3).setControl 0 {phase := .draining .a2 .a1, epoch := 3}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem fencePendingWakeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (clearAnswered (pendingOnAnswer merge)) .dispatch
      (.drain (.fence 0 .a1)) (fencePendingWake merge) :=
  .drain _ rfl (.fence _ _ 0 returnedIssue .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private abbrev retryAddr : NativeDrain.Addr := (.start, 4)
private def retryStamp : OpaqueModeDrain.Effect := ⟨4, .start, .a2, 2⟩

private def priorAuthorized (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := fencePendingWake merge
  let rows := s.native.drain.rows 0
  let nextRows := { rows with startCancellation := put rows.startCancellation 4 (some 3) }
  { s with native := { s.native with drain := s.native.drain.setRows 0 nextRows } }

private theorem authorizeAfterWake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fencePendingWake merge) .dispatch (.drain (.authorizeStartCancellation 0 4))
      (priorAuthorized merge) := by
  let s := fencePendingWake merge
  have available : (s.native.drain.ledger s.fleet 0).process ≠ .crashed := by
    change OpaqueModeDrain.Process.running ≠ .crashed
    decide
  exact .drain s rfl (.authorizeStartCancellation _ _ 0 4 retryStamp retryTicket
    ⟨available, .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, (by intro h; cases h)⟩, rfl⟩
    ⟨rfl, rfl, rfl⟩ rfl rfl rfl) (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def priorCancelled (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := priorAuthorized merge
  let drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose retryAddr .cancelled)
  { s with fleet := NativeDrain.retireStart s.fleet 4 retryTicket, native := { s.native with drain } }

private theorem cancelAfterWake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (priorAuthorized merge) .daemon (.drain (.cancelStart 0 4))
      (priorCancelled merge) := by
  let s := priorAuthorized merge
  have available : (s.native.drain.ledger s.fleet 0).process ≠ .crashed := by
    change OpaqueModeDrain.Process.running ≠ .crashed
    decide
  exact .drain s rfl (.cancelStart _ _ 0 4 retryStamp retryTicket
    ⟨available, .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, (by intro h; cases h)⟩, rfl⟩
    rfl ⟨rfl, rfl, rfl⟩ rfl rfl) (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

/-- A wake can leave a real unsent replacement. A later fence and authorized
cancellation settle that ticket while preserving the exact open answer
duty at its original clock, on the same run and slot. -/
theorem cancelPendingStartAfterWakeControl (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (switchWake merge true) .daemon (.fleet (.start key 4)) (pendingOnAnswer merge) ∧
    RuleRunner.Step Original (pendingOnAnswer merge) .daemon (.fleet (label (.wakePersonWait 0)))
      (clearAnswered (pendingOnAnswer merge)) ∧
    (clearAnswered (pendingOnAnswer merge)).fleet.pending 4 retryTicket ∧
    RuleRunner.Step Original (clearAnswered (pendingOnAnswer merge)) .dispatch
      (.drain (.fence 0 .a1)) (fencePendingWake merge) ∧
    RuleRunner.Step Original (fencePendingWake merge) .dispatch (.drain (.authorizeStartCancellation 0 4))
      (priorAuthorized merge) ∧
    RuleRunner.Step Original (priorAuthorized merge) .daemon (.drain (.cancelStart 0 4))
      (priorCancelled merge) ∧
    (priorCancelled merge).fleet.results 4 = some (.obsolete ((priorAuthorized merge).fleet.now)) ∧
    NativeDutyDrain.source (priorCancelled merge).fleet (.work 7) = some answerDebt ∧
    DutyOpen (priorCancelled merge) key (.work 7) ∧
    ((priorCancelled merge).native.drain.ledger (priorCancelled merge).fleet 0).phase = .draining .a2 .a1 ∧
    (fleet (priorCancelled merge)).occupied = (fleet (fencedWait merge)).occupied := by
  exact ⟨queuePendingOnAnswer merge, wakeUnsent merge, ⟨rfl, rfl, rfl⟩, fencePendingWakeStep merge,
    authorizeAfterWake merge, cancelAfterWake merge, rfl, rfl, ⟨_, rfl, rfl, rfl⟩, rfl, rfl⟩

#print axioms cancelPendingStartAfterWakeControl

private def beforeSend (merge : OpaqueMerge.State) (awake : Bool) : RuleRunner.State :=
  if awake then clearAnswered (pendingOnAnswer merge) else pendingOnAnswer merge

private def sentOnAnswer (merge : OpaqueMerge.State) (awake : Bool) : RuleRunner.State :=
  let s := beforeSend merge awake
  let w := world s
  wakeCaptured s (.send 4) { s.fleet with
    sent := put s.fleet.sent 4 (some ())
    fleet := { fleet s with engine := { (fleet s).engine with world := { w with
      daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 4 (some key) } } } } }

private theorem sendsPendingAnswer (merge : OpaqueMerge.State) (awake : Bool) :
    RuleRunner.Step Original (beforeSend merge awake) .daemon (.fleet (.send 4)) (sentOnAnswer merge awake) := by
  let s := beforeSend merge awake
  let t := sentOnAnswer merge awake
  have layout : s.modeIssue = none := by cases awake <;> rfl
  have gap : s.gap = none := by cases awake <;> rfl
  have stamp : (s.native.drain.rows 0).effects (.start, 4) = some retryStamp := by cases awake <;> rfl
  have attempt : (world s).daemon.attempts 4 = some nextAttempt := by cases awake <;> rfl
  have issue : (world s).dispatch.issues 0 = some returnedIssue := by cases awake <;> rfl
  have pending : s.fleet.pending 4 retryTicket := by cases awake <;> exact ⟨rfl, rfl, rfl⟩
  have quiet : s.native.pendingInput = none := by cases awake <;> rfl
  have configured : s.native.limits = some {} := by cases awake <;> rfl
  have actual : TimedFleet.Step s.fleet .daemon (.send 4) t.fleet :=
    .send _ _ retryTicket _ pending (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 4 nextAttempt returnedIssue attempt rfl issue rfl) rfl) trivial ⟨0, by cases awake <;> rfl⟩)
  have permit : Original.permitsNativeFleet s (.send 4) t.fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    refine ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial, fun row known => ?_⟩
    have same := Option.some.inj (attempt.symm.trans known)
    subst row
    exact ⟨Or.inl ⟨returnedIssue, issue, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero _ _ _ rfl⟩
  refine .fleet s (.native actual) (by intro i h; rw [layout] at h; cases h)
    gap (Or.inl rfl) (Or.inl rfl) permit ?_
  unfold RuleRunner.Rules.permitsDrainFleet
  rw [configured]
  refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    change (if id = 4 then
      match (world s).daemon.attempts 4, (s.native.drain.rows i).effects (.start, 4) with
      | some row, some effect =>
        if row.key.issue = i ∧ t.fleet.sent 4 = some () then some {effect with kind := .executionGrant} else none
      | _, _ => none
      else none) = some effect at queued
    by_cases exactId : id = 4
    · subst id
      rw [ite_eq_left rfl, attempt] at queued
      by_cases exactIssue : i = 0
      · subst i
        rw [stamp] at queued
        have same : (⟨4, .executionGrant, .a2, 2⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj queued
        subst effect
        exact ⟨rfl, (by cases awake <;> rfl), returnedIssue, issue,
          by cases awake <;> exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · cases old : (s.native.drain.rows i).effects (.start, 4)
        · rw [old] at queued
          cases queued
        · rw [old] at queued
          simp [nextAttempt, key, Ne.symm exactIssue] at queued
    · rw [ite_eq_right exactId] at queued
      cases queued
  · rintro i ⟨kind, id⟩ written
    cases kind <;> try cases written
    by_cases exactId : id = 4
    · subst id
      change (decide (4 = 4 ∧ t.fleet.sent 4 = some ()) &&
        ((world s).daemon.attempts 4).any (fun a => decide
          (a.key.issue = i ∧ (world t).daemon.runtimeOutbox 4 = some a.key))) = true at written
      rw [attempt] at written
      have exactIssue : i = 0 :=
        (of_decide_eq_true (Bool.and_eq_true_iff.mp written).2).1.symm
      subst i
      refine ⟨?_, fun absent => by rw [stamp] at absent; cases absent⟩
      intro effect found
      have same := Option.some.inj (stamp.symm.trans found)
      subst effect
      exact ⟨returnedIssue, issue, Or.inl (by cases awake <;> exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩),
        by cases awake <;> rfl, by cases awake <;> rfl, rfl⟩
    · simp [NativeDrain.captureCommit, Ne.symm exactId] at written

private theorem wakeAlreadySent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sentOnAnswer merge false) .daemon (.fleet (label (.wakePersonWait 0)))
      (clearAnswered (sentOnAnswer merge false)) :=
  nativeClearAnswer _ rfl rfl rfl rfl rfl rfl rfl rfl
    ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩ ⟨returnedIssue, rfl, rfl, rfl, rfl, rfl⟩

private def readyAfterWake (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := clearAnswered (sentOnAnswer merge false)
  { s with native := s.native.ingest s.fleet.now (.ready 4) }

private def connectedAfterWake (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := readyAfterWake merge
  let w := world s
  let next := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 4 (some {nextAttempt with phase := .running})
    architectAuthority := put w.daemon.architectAuthority key (some 4) } }
  let f := NativeTiming.acceptReady s.fleet 4 retryTicket next
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected 4) f with pendingInput := none } }

private theorem connectsAfterWake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (readyAfterWake merge) .daemon (.acceptReady 4) (connectedAfterWake merge) := by
  let s := readyAfterWake merge
  let f := (connectedAfterWake merge).fleet
  have guard : Original.permitsDrainFleet s (.connected 4) f := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ queued
      cases kind <;> cases queued
    · rintro i ⟨kind, id⟩ written
      cases kind <;> try cases written
      by_cases exactId : id = 4
      · subst id
        have flag := (Bool.and_eq_true_iff.mp written).1
        change decide (0 = i) = true at flag
        have exactIssue := (of_decide_eq_true flag).symm
        subst i
        refine ⟨?_, fun absent => by cases absent⟩
        intro effect stored
        have exactStamp : (⟨4, .executionGrant, .a2, 2⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj stored
        subst effect
        exact ⟨returnedIssue, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
      · simp [NativeDrain.captureCommit, Ne.symm exactId] at written
  exact .acceptReady s 4 retryTicket _ rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨returnedIssue, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (by change 0 < 1; decide) (.receiveRunning _ 4 nextAttempt returnedIssue rfl rfl rfl rfl rfl)
    (by intro i h; cases h) guard

private def elapsedAfterWake (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sentOnAnswer merge true
  wakeCaptured s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem advancesAfterWake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (sentOnAnswer merge true) .daemon (.fleet .tick) (elapsedAfterWake merge) := by
  have drain : Original.permitsDrainFleet (sentOnAnswer merge true) .tick (elapsedAfterWake merge).fleet :=
    blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
  exact .fleet _ (.native (.tick _)) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def timedOutAfterWake (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := elapsedAfterWake merge
  wakeCaptured s (.timeout 4) { s.fleet with
    fleet := s.fleet.afterFailure 4 retryTicket .firstTurnTimedOut
    results := put s.fleet.results 4 (some (.timedOut s.fleet.now)) }

private theorem timesOutAfterWake (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (elapsedAfterWake merge) .daemon (.fleet (.timeout 4)) (timedOutAfterWake merge) := by
  have drain : Original.permitsDrainFleet (elapsedAfterWake merge) (.timeout 4) (timedOutAfterWake merge).fleet :=
    blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
  have noSaved : ¬ (elapsedAfterWake merge).protectedReady 4 := by
    rintro ⟨_, impossible, _⟩
    cases impossible
  exact .fleet _ (.native (.timeout _ 4 retryTicket ⟨rfl, rfl, rfl⟩ (by change 1 ≤ 1; decide)))
    (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, rfl, noSaved⟩ drain

/-- Both send orderings take real wake, launch and settlement events.
The sent ticket stays unresolved through wake and connects; the unsent one
can wake first, send, and make an ordinary first-turn timeout without
removing the answer duty or changing its original clock. -/
theorem wakeTicketSettlementControls (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (pendingOnAnswer merge) .daemon (.fleet (.send 4)) (sentOnAnswer merge false) ∧
    RuleRunner.Step Original (sentOnAnswer merge false) .daemon (.fleet (label (.wakePersonWait 0)))
      (clearAnswered (sentOnAnswer merge false)) ∧
    (clearAnswered (sentOnAnswer merge false)).fleet.sent 4 = some () ∧
    (clearAnswered (sentOnAnswer merge false)).fleet.pending 4 retryTicket ∧
    RuleRunner.Step Original (clearAnswered (sentOnAnswer merge false)) .daemon
      (.ingress (.ready 4)) (readyAfterWake merge) ∧
    RuleRunner.Step Original (readyAfterWake merge) .daemon (.acceptReady 4) (connectedAfterWake merge) ∧
    (world (connectedAfterWake merge)).currentArchitect key 4 ∧
    RuleRunner.Step Original (pendingOnAnswer merge) .daemon (.fleet (label (.wakePersonWait 0)))
      (clearAnswered (pendingOnAnswer merge)) ∧
    (clearAnswered (pendingOnAnswer merge)).fleet.sent 4 = none ∧
    (clearAnswered (pendingOnAnswer merge)).fleet.pending 4 retryTicket ∧
    RuleRunner.Step Original (clearAnswered (pendingOnAnswer merge)) .daemon (.fleet (.send 4)) (sentOnAnswer merge true) ∧
    RuleRunner.Step Original (sentOnAnswer merge true) .daemon (.fleet .tick) (elapsedAfterWake merge) ∧
    RuleRunner.Step Original (elapsedAfterWake merge) .daemon (.fleet (.timeout 4)) (timedOutAfterWake merge) ∧
    (fleet (timedOutAfterWake merge)).engine.failures 4 = some .firstTurnTimedOut ∧
    NativeDutyDrain.source (timedOutAfterWake merge).fleet (.work 7) = some answerDebt := by
  exact ⟨sendsPendingAnswer merge false, wakeAlreadySent merge, rfl, ⟨rfl, rfl, rfl⟩, .ingress _ _ rfl,
    connectsAfterWake merge, ⟨rfl, rfl⟩, wakeUnsent merge, rfl, ⟨rfl, rfl, rfl⟩,
    sendsPendingAnswer merge true, advancesAfterWake merge, timesOutAfterWake merge, rfl, rfl⟩

#print axioms wakeTicketSettlementControls

private def liveBeforeFence (merge : OpaqueMerge.State) (deferred : Bool) : RuleRunner.State :=
  if deferred then declared merge else committed merge

private def liveFenced (merge : OpaqueMerge.State) (deferred : Bool := false) : RuleRunner.State :=
  let s := liveBeforeFence merge deferred
  let f := NativeDrain.reflect s.fleet 0 root .a2 1
  { s with fleet := f, native := { s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem liveFences (merge : OpaqueMerge.State) (deferred : Bool := false) :
    RuleRunner.Step Original (liveBeforeFence merge deferred) .dispatch (.drain (.fence 0 .a1))
      (liveFenced merge deferred) := by
  cases deferred <;>
    exact .drain _ rfl (.fence _ _ 0 root .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
      (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def liveSettled (merge : OpaqueMerge.State) (deferred : Bool := false) : RuleRunner.State :=
  markComplete (markComplete (markComplete (markComplete (liveFenced merge deferred) aGrant) aStart) aExecution) aAsk

private theorem blankNativeDrainFrame (d : NativeDrain.State) (f t : TimedFleet.State)
    (e : TimedFleet.Event) (queues : ∀ i addr, NativeDrain.captureQueue d f t e i addr = none)
    (commits : ∀ i addr, NativeDrain.captureCommit f t e i addr = false) :
    d.afterFleet f e t = d := by
  exact NativeDrain.afterFleetUnchanged (fun i a => ⟨queues i a, commits i a⟩)

private theorem ordinaryUpdateKeepsDrain (s : RuleRunner.State) (e : V6.Event) (w : World)
    (config : s.native.limits = some {}) (queues : ∀ i addr,
      NativeDrain.captureQueue s.native.drain s.fleet (update s e w).fleet (label e) i addr = none)
    (commits : ∀ i addr, NativeDrain.captureCommit s.fleet (update s e w).fleet (label e) i addr = false) :
    (update s e w).native.drain = s.native.drain := by
  change (if s.native.limits.isSome then s.native.drain.afterFleet s.fleet (label e) (update s e w).fleet
    else s.native.drain) = s.native.drain
  rw [config]
  exact blankNativeDrainFrame _ _ _ _ queues commits

private theorem declaredDrainStable (merge : OpaqueMerge.State) :
    (declared merge).native.drain = (committed merge).native.drain :=
  ordinaryUpdateKeepsDrain _ _ _ rfl
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)

private theorem acceptedDrainStable (merge : OpaqueMerge.State) :
    (accepted merge).native.drain = (declared merge).native.drain :=
  ordinaryUpdateKeepsDrain _ _ _ rfl
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)

private theorem departedDrainStable (merge : OpaqueMerge.State) :
    (departedWait merge).native.drain = (accepted merge).native.drain :=
  ordinaryUpdateKeepsDrain _ _ _ rfl
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)

private theorem twoFencesSameDrain (merge : OpaqueMerge.State) (deferred : Bool) :
    (liveFenced merge deferred).native.drain = (fencedWait merge).native.drain := by
  have before : (liveBeforeFence merge deferred).native.drain = (declared merge).native.drain := by
    cases deferred
    · exact (declaredDrainStable merge).symm
    · rfl
  have after : (departedWait merge).native.drain = (declared merge).native.drain :=
    (departedDrainStable merge).trans (acceptedDrainStable merge)
  have emptyLive : (liveBeforeFence merge deferred).native.drain.committedWorkers = [] := by
    rw [before]
    rfl
  have emptyWait : (answeredWait merge).native.drain.committedWorkers = [] := by
    change (departedWait merge).native.drain.committedWorkers = []
    rw [after]
    rfl
  simp only [liveFenced, fencedWait, NativeDrain.State.freezeWorkersWhenEmpty _ _ _ _ emptyLive,
    NativeDrain.State.freezeWorkersWhenEmpty _ _ _ _ emptyWait]
  exact congrArg (fun d => d.setControl 0 {phase := .draining .a2 .a1, epoch := 1}) (before.trans after.symm)

private def completeRow (d : NativeDrain.State) (addr : NativeDrain.Addr) : NativeDrain.State :=
  d.setRows 0 ((d.rows 0).dispose addr .completed)

private theorem completionProjection (s : RuleRunner.State) (addr : NativeDrain.Addr) :
    (markComplete s addr).native.drain = completeRow s.native.drain addr := rfl

private theorem sameLedgerOldLive (merge : OpaqueMerge.State) (deferred : Bool) :
    (liveSettled merge deferred).native.drain = (settled merge).native.drain := by
  simp only [liveSettled, settled, completionProjection, twoFencesSameDrain]

private theorem settlesLive (merge : OpaqueMerge.State) (deferred : Bool := false) :
    RuleRunner.Path Original (liveFenced merge deferred) (liveSettled merge deferred) := by
  let f := liveFenced merge deferred
  let g := markComplete f aGrant
  let h := markComplete g aStart
  let i := markComplete h aExecution
  have a : RuleRunner.Step Original f .dispatch (.drain (.complete 0 aGrant)) g := by
    cases deferred <;> exact comp _ aGrant ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl rfl
      (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have b : RuleRunner.Step Original g .dispatch (.drain (.complete 0 aStart)) h := by
    cases deferred <;> exact comp _ aStart ⟨3, .start, .a2, 0⟩ rfl rfl rfl
      (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
      (by intro _; exact ⟨rfl, _, _, .running, rfl, rfl, rfl, rfl, by decide, rfl⟩)
  have c : RuleRunner.Step Original h .dispatch (.drain (.complete 0 aExecution)) i := by
    cases deferred <;> exact comp _ aExecution ⟨3, .executionGrant, .a2, 0⟩ rfl rfl rfl
      (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have d : RuleRunner.Step Original i .dispatch (.drain (.complete 0 aAsk)) (liveSettled merge deferred) := by
    cases deferred <;> exact comp _ aAsk ⟨5, .personAsk, .a2, 0⟩ rfl rfl rfl
      (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  exact .next (.next (.next (.next .initial a) b) c) d

private theorem coveredLiveEffects (merge : OpaqueMerge.State) (deferred : Bool) :
    ((liveSettled merge deferred).native.drain.ledger (liveSettled merge deferred).fleet 0).covered := by
  have preserved : (liveSettled merge deferred).native.drain.rows 0 = (withCarry merge).native.drain.rows 0 := by
    rw [sameLedgerOldLive]
    rfl
  change ∀ a e, ((liveSettled merge deferred).native.drain.rows 0).effects a = some e →
    ∃ d, ((liveSettled merge deferred).native.drain.rows 0).dispositions a = some d
  rw [preserved]
  exact ordinaryWakeCoverage merge

private theorem coveredLiveWaits (merge : OpaqueMerge.State) (deferred : Bool) :
    (liveSettled merge deferred).native.dutyDrain.covered (liveSettled merge deferred).fleet 0 .a2 0 := by
  cases deferred <;>
    exact ⟨(by intro duty _ found; rw [NativeDutyDrain.State.frozenCut rfl] at found; cases duty <;> cases found),
      (by intro _ _ found; cases found)⟩

private theorem liveNoGrant (merge : OpaqueMerge.State) (deferred : Bool) (id : Nat) :
    ¬ NativeDrain.HeldPendingGrant (liveSettled merge deferred).fleet 0 id := by
  cases deferred <;> rintro ⟨res, held, exactId, _, _, _, pending, _⟩
  all_goals
    change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
    have same : res = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := by simpa using held
    subst res
    change 3 = id at exactId
    subst id
    cases pending

private def oldA1Row : Issue := {root with modeEpoch := 1, stepless := false}

private def liveLegacy (merge : OpaqueMerge.State) (deferred : Bool := false) : RuleRunner.State :=
  let s := liveSettled merge deferred
  let reflected := NativeDrain.reflect s.fleet 0 {root with modeEpoch := 1} .a1 1
  let drain := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0
    {phase := .active .a1, epoch := 1}
  { s with
    fleet := reflected
    native := { s.native with drain, dutyDrain :=
      Original.afterNativeDutyDrain s 0 reflected (.finishSwitch 0 1 .a1) } }

private theorem liveSwitch (merge : OpaqueMerge.State) (deferred : Bool := false) :
    RuleRunner.Step Original (liveSettled merge deferred) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (liveLegacy merge deferred) := by
  cases deferred <;>
    exact .drain _ rfl (.finishSwitch _ _ 0 {root with modeEpoch := 1} .a2 .a1 1 rfl (by intro h; cases h)
      rfl rfl rfl (NativeDrain.State.coveredAtSwitchOfNoneHeld _ _ _ 1
        (coveredLiveEffects merge _) (liveNoGrant merge _)))
      (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
      (Or.inr (Or.inr (coveredLiveWaits merge _)))

private def legacyAuthored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := liveLegacy merge
  let w := world s
  update s (.authorAsk 6 3) { w with agents := { w.agents with
    personAskIntents := put w.agents.personAskIntents 6 (some asked) } }

private def staleWaitWriter : Rules := { authorsWaitAfterFence := true }

private theorem legacyAuthors (merge : OpaqueMerge.State) :
    RuleRunner.Step staleWaitWriter (liveLegacy merge) .agent (.fleet (label (.authorAsk 6 3))) (legacyAuthored merge) := by
  let s := liveLegacy merge
  let t := legacyAuthored merge
  have held : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  refine lift (.authorAsk _ 6 0 3 asked oldA1Row rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..))
    rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, asked, rfl, ⟨oldA1Row, rfl, rfl, Or.inl rfl⟩, held, ⟨rfl, rfl⟩, Or.inr rfl⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (6 = id ∧ (world s).agents.personAskIntents id = none) &&
      ((world t).agents.personAskIntents id).any (fun a => decide (a.key.issue = i)) then
      (world s).dispatch.issues i |>.map (fun x => ⟨id, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases exactId : id = 6
    · subst id
      by_cases exactIssue : i = 0
      · subst i
        have stamp : (⟨6, .personAsk, .a1, 1⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, oldA1Row, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · have stored : (world t).agents.personAskIntents 6 = some asked := rfl
        rw [stored] at captured
        simp [asked, key, Ne.symm exactIssue] at captured
    · simp [Ne.symm exactId] at captured
  · rintro _ ⟨kind, _⟩ written
    cases kind <;> cases written

private def legacyDeclared (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := liveLegacy merge
  let w := world s
  update s (.declarePersonWait 0 5 3) { w with agents := { w.agents with
    personWaitIntents := put w.agents.personWaitIntents 0 (some 5) } }

private theorem legacyDeclares (merge : OpaqueMerge.State) :
    RuleRunner.Step staleWaitWriter (liveLegacy merge) .agent (.fleet (label (.declarePersonWait 0 5 3)))
      (legacyDeclared merge) := by
  refine lift (.declarePersonWait _ 5 0 3 asked oldA1Row rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..))
    rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, asked, rfl, rfl, ⟨oldA1Row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ⟨rfl, rfl⟩, Or.inr rfl⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem noLegacyWriter (merge : OpaqueMerge.State) (scope : EscalationKey) (attempt : SessionId)
    (held : (fleet (liveLegacy merge)).hasAdmittedSlot scope) :
    ¬ Original.permitsWaitWriter (liveLegacy merge) scope attempt := by
  obtain ⟨res, occupied, belongs, _⟩ := held
  change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at occupied
  have same : res = ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ := by simpa using occupied
  subst res
  change key = scope at belongs
  subst scope
  rintro (⟨owns, _⟩ | fault)
  · obtain ⟨_, _, _, _, phase, _⟩ := owns
    cases phase
  · cases fault

private theorem writerGuardForEitherRoute {s t : RuleRunner.State} {e : TimedFleet.Event}
    (configured : s.native.limits = some {})
    (move : RuleRunner.Step Original s .agent (.fleet e) t ∨ RuleRunner.Step Original s .agent (.gap (.fleet e)) t) :
    ∃ f, Original.permitsNativeFleet s e f := by
  rcases move with fleetMove | gapMove
  · cases fleetMove <;> exact ⟨_, by assumption⟩
  · cases gapMove
    expose_names
    unfold RuleRunner.Rules.permitsNativeGap at native
    rw [configured] at native
    exact ⟨_, native⟩

/-- The same boot-reachable cut exercises both stale writes. Original
rejects each on either route. The selected fault retains the former
write; a genuinely stamped native reader can still perform both actions. -/
theorem guardedStaleArchitectWaitWrites (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (liveLegacy merge) ∧
    (world (liveLegacy merge)).currentArchitect key 3 ∧
    (((liveLegacy merge).native.drain.rows 0).effects (.start, 3)) = some ⟨3, .start, .a2, 0⟩ ∧
    ((liveLegacy merge).native.drain.ledger (liveLegacy merge).fleet 0).phase = .active .a1 ∧
    RuleRunner.Step staleWaitWriter (liveLegacy merge) .agent (.fleet (label (.authorAsk 6 3))) (legacyAuthored merge) ∧
    RuleRunner.Step staleWaitWriter (liveLegacy merge) .agent (.fleet (label (.declarePersonWait 0 5 3)))
      (legacyDeclared merge) ∧
    RuleRunner.Step Original (running merge) .agent (.fleet (label (.authorAsk 5 3))) (authored merge) ∧
    RuleRunner.Step Original (committed merge) .agent (.fleet (label (.declarePersonWait 0 5 3))) (declared merge) ∧
    (∀ t, ¬ (RuleRunner.Step Original (liveLegacy merge) .agent (.fleet (label (.authorAsk 6 3))) t ∨
      RuleRunner.Step Original (liveLegacy merge) .agent (.gap (.fleet (label (.authorAsk 6 3)))) t)) ∧
    (∀ t, ¬ (RuleRunner.Step Original (liveLegacy merge) .agent (.fleet (label (.declarePersonWait 0 5 3))) t ∨
      RuleRunner.Step Original (liveLegacy merge) .agent (.gap (.fleet (label (.declarePersonWait 0 5 3)))) t)) := by
  have boot := ((runningFromBoot merge).next (authoredStep merge)).next (committedStep merge)
  have common := boot.next (liveFences merge)
  have extend {s t} (p : RuleRunner.Path Original s t)
      (lead : RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) t := by
    induction p with
    | initial => exact lead
    | next _ step prev => exact .next prev step
  refine ⟨(extend (settlesLive merge) common).next (liveSwitch merge), ⟨rfl, rfl⟩, rfl, rfl,
    legacyAuthors merge, legacyDeclares merge, authoredStep merge, declaredStep merge, ?_, ?_⟩
  · intro t move
    obtain ⟨_, _, payload, _, _, held, _, writer⟩ := writerGuardForEitherRoute rfl move
    exact noLegacyWriter merge payload.key 3 held writer
  · intro t move
    obtain ⟨_, _, payload, _, _, _, held, _, writer⟩ := writerGuardForEitherRoute rfl move
    exact noLegacyWriter merge payload.key 3 held writer

#print axioms guardedStaleArchitectWaitWrites

private def acceptedInLegacy (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := liveLegacy merge true
  let w := world s
  update s (.acceptPersonWait 0) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 (some 5) } }

private theorem legacyAcceptsPriorIntent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (liveLegacy merge true) .daemon (.fleet (label (.acceptPersonWait 0)))
      (acceptedInLegacy merge) := by
  refine lift (.acceptPersonWait _ 0 5 rfl rfl) rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, 5, asked, rfl, rfl, rfl, rfl, ⟨oldA1Row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)

private def answeredInLegacy (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := acceptedInLegacy merge
  let f := NativeDuties.recordAnswer s.fleet 5 7 asked
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.answer 5) key 7
    choice := s.native.captureChoice s.fleet f } }

private theorem legacyReceivesExactAnswer (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (acceptedInLegacy merge) .dispatch (.duties (.answer 5 7))
      (answeredInLegacy merge) :=
  .duties _ trivial (.answer _ _ _ 5 7 asked rfl rfl ⟨rfl, rfl⟩) (by intro i h; cases h)

/-- The native turn declares the exact wait before the fence. No
registration exists at the switch. The daemon accepts the unchanged
intent on the same slot, and only then does Dispatch record the answer. -/
theorem deferredLegacyWaitControl (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (committed merge) ∧
    (committed merge).nativeActiveReader key 3 ∧
    RuleRunner.Step Original (committed merge) .agent (.fleet (label (.declarePersonWait 0 5 3))) (declared merge) ∧
    RuleRunner.Step Original (declared merge) .dispatch (.drain (.fence 0 .a1)) (liveFenced merge true) ∧
    RuleRunner.Path Original (liveFenced merge true) (liveSettled merge true) ∧
    RuleRunner.Step Original (liveSettled merge true) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (liveLegacy merge true) ∧
    (world (liveLegacy merge true)).daemon.personWaits 0 = none ∧
    (world (liveLegacy merge true)).agents.personWaitIntents 0 = some 5 ∧
    RuleRunner.Step Original (liveLegacy merge true) .daemon (.fleet (label (.acceptPersonWait 0)))
      (acceptedInLegacy merge) ∧
    RuleRunner.Step Original (acceptedInLegacy merge) .dispatch (.duties (.answer 5 7))
      (answeredInLegacy merge) ∧
    CurrentWait (answeredInLegacy merge) key 5 ∧
    (∀ other, other ≠ 5 → ¬ CurrentWait (answeredInLegacy merge) key other) ∧
    (fleet (answeredInLegacy merge)).occupied = (fleet (committed merge)).occupied ∧
    (answeredInLegacy merge).native.duties.sources 7 = some (.answer 5, key) ∧
    NativeDutyDrain.source (answeredInLegacy merge).fleet (.work 7) = some answerDebt := by
  refine ⟨((runningFromBoot merge).next (authoredStep merge)).next (committedStep merge),
    ⟨⟨root, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩, declaredStep merge, liveFences merge true,
    settlesLive merge true, liveSwitch merge true, rfl, rfl, legacyAcceptsPriorIntent merge,
    legacyReceivesExactAnswer merge, ⟨asked, rfl, rfl, rfl, rfl, rfl, oldA1Row, rfl, rfl, Or.inl rfl⟩,
    ?_, rfl, rfl, rfl⟩
  rintro other wrong ⟨_, _, _, _, known, _, _⟩
  exact wrong (Option.some.inj known).symm

#print axioms deferredLegacyWaitControl

private def silenceBasis : CloseBasis := { oldA1Row.closeBasis with issueRevision := 2 }
private def silenceRow : Issue := { oldA1Row with closeBasis := silenceBasis }
private def silenceSubject : CheckSubject := ⟨0, 2⟩

private def legacyBasisCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := liveLegacy merge
  let w := world s
  update s (.basisRecorded 0) { w with dispatch := { w.dispatch with
    issues := put w.dispatch.issues 0 (some silenceRow) } }

private theorem legacyBasisStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (liveLegacy merge) .dispatch (.fleet (label (.basisRecorded 0)))
      (legacyBasisCut merge) := by
  let s := liveLegacy merge
  let t := legacyBasisCut merge
  refine lift (.recordBasis _ 0 oldA1Row silenceBasis rfl rfl) rfl trivial trivial trivial trivial rfl rfl ?_ ?_
  · refine ⟨trivial, fun before after old new => ?_⟩
    have beforeEq : oldA1Row = before := Option.some.inj old
    have afterEq : silenceRow = after := Option.some.inj new
    subst before
    subst after
    exact ⟨rfl, rfl⟩
  refine ⟨?_, ?_, ?_⟩
  · intro i row found
    by_cases same : i = 0
    · subst i
      have sameRow : oldA1Row = row := Option.some.inj found
      subst row
      exact ⟨silenceRow, rfl, rfl, rfl⟩
    · refine ⟨row, ?_, rfl, rfl⟩
      change put (world s).dispatch.issues 0 (some silenceRow) i = some row
      rw [put, ite_eq_right same]
      exact found
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro _ ⟨kind, _⟩ committed
    cases kind <;> cases committed

private def legacyChecked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyBasisCut merge
  let f := NativeDuties.recordCheck s.fleet key silenceRow silenceSubject (some .holds) 7
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.check silenceSubject) key 7
    choice := s.native.captureChoice s.fleet f } }

private theorem legacyCheckStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyBasisCut merge) .dispatch
      (.duties (.check key silenceSubject (some .holds) 7)) (legacyChecked merge) :=
  .duties _ trivial (.check _ _ _ key silenceSubject (some .holds) 7 silenceRow rfl rfl rfl
    (by intro impossible; cases impossible) ⟨rfl, rfl⟩) (by intro i h; cases h)

private def legacyDueCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := legacyChecked merge
  wakeCaptured s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem legacyDueStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (legacyChecked merge) .daemon (.fleet .tick) (legacyDueCut merge) := by
  have drain : Original.permitsDrainFleet (legacyChecked merge) .tick (legacyDueCut merge).fleet :=
    blankCapture (fun _ => rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
      (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
  exact .fleet _ (.native (.tick _)) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

/-- A real native attempt remains current by run key after the covered
switch to A1. A Dispatch check creates an open, due obligation there, but
the old native attempt does not satisfy the native silence trigger. -/
theorem staleLegacySilenceControl (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (legacyDueCut merge) ∧
    (world (legacyDueCut merge)).currentArchitect key 3 ∧
    DutyOpen (legacyDueCut merge) key (.work 7) ∧
    (world (legacyDueCut merge)).dispatch.obligations 7 = some ⟨key, 0, 1⟩ ∧
    1 ≤ (timed (legacyDueCut merge)).now ∧ ¬ NativeSilentArchitect (legacyDueCut merge) key 3 := by
  have base := (guardedStaleArchitectWaitWrites merge).1
  refine ⟨((base.next (legacyBasisStep merge)).next (legacyCheckStep merge)).next (legacyDueStep merge),
    ⟨rfl, rfl⟩, ⟨_, rfl, rfl, rfl⟩, rfl, (by change 1 ≤ 1; decide), ?_⟩
  rintro ⟨_, ⟨_, _, _, _, impossible, _⟩, _⟩
  cases impossible

#print axioms staleLegacySilenceControl

section DeferredAbortControl

private def laterAsk : PersonAsk := ⟨key, 6, .workDecision 7⟩
private abbrev laterAddress : NativeDrain.Addr := (.personAsk, 6)

private def laterAuthored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := accepted merge
  let w := world s
  update s (.authorAsk 6 3) { w with agents := { w.agents with
    personAskIntents := put w.agents.personAskIntents 6 (some laterAsk) } }

private theorem laterAuthorStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (accepted merge) .agent (.fleet (label (.authorAsk 6 3))) (laterAuthored merge) := by
  let s := accepted merge
  let t := laterAuthored merge
  refine lift (.authorAsk _ 6 0 3 laterAsk root rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..))
    rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, laterAsk, rfl, ⟨root, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨root, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (6 = id ∧ (world s).agents.personAskIntents id = none) &&
      ((world t).agents.personAskIntents id).any (fun a => decide (a.key.issue = i)) then
      (world s).dispatch.issues i |>.map (fun x => ⟨id, .personAsk, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases exactId : id = 6
    · subst id
      by_cases exactIssue : i = 0
      · subst i
        have stamp : (⟨6, .personAsk, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, root, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · have stored : (world t).agents.personAskIntents 6 = some laterAsk := rfl
        rw [stored] at captured
        simp [laterAsk, key, Ne.symm exactIssue] at captured
    · simp [Ne.symm exactId] at captured
  · rintro _ ⟨kind, _⟩ written
    cases kind <;> cases written

private def laterCommitted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := laterAuthored merge
  let w := world s
  update s (.commitAsk 6) { w with dispatch := { w.dispatch with
    personAsks := put w.dispatch.personAsks 6 (some laterAsk) } }

private theorem laterCommitStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (laterAuthored merge) .dispatch (.fleet (label (.commitAsk 6))) (laterCommitted merge) := by
  let s := laterAuthored merge
  let t := laterCommitted merge
  refine lift (.commitAsk _ 6 laterAsk root rfl rfl rfl rfl) rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, trivial⟩ ?_
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ written
    cases kind <;> try cases written
    change (decide (6 = id ∧ (world s).dispatch.personAsks id = none) &&
      ((world t).dispatch.personAsks id).any (fun a => decide (a.key.issue = i))) = true at written
    have exactId := (of_decide_eq_true (Bool.and_eq_true_iff.mp written).1).1
    subst id
    have exactIssue : i = 0 := (of_decide_eq_true (Bool.and_eq_true_iff.mp written).2).symm
    subst i
    refine ⟨?_, fun impossible => by cases impossible⟩
    intro effect stamp
    have same : (⟨6, .personAsk, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj stamp
    subst effect
    exact ⟨root, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩

private def laterDeclared (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := laterCommitted merge
  let w := world s
  update s (.declarePersonWait 0 6 3) { w with agents := { w.agents with
    personWaitIntents := put w.agents.personWaitIntents 0 (some 6) } }

private theorem laterDeclareStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (laterCommitted merge) .agent (.fleet (label (.declarePersonWait 0 6 3)))
      (laterDeclared merge) := by
  refine lift (.declarePersonWait _ 6 0 3 laterAsk root rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..))
    rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, laterAsk, rfl, rfl, ⟨root, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨root, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private def laterDeparted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := laterDeclared merge
  let w := world s
  update s (.attemptEnded 3) { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .ended⟩) } }

private theorem laterDepartureStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (laterDeclared merge) .daemon (.fleet (label (.attemptEnded 3))) (laterDeparted merge) := by
  refine lift (.endAttempt _ 3 ⟨key, .architect, .running⟩ rfl (by decide)) rfl trivial ⟨_, rfl, rfl⟩
    trivial trivial rfl rfl ⟨trivial, trivial⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private def oldAnsweredWithLaterIntent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := laterDeparted merge
  let f := NativeDuties.recordAnswer s.fleet 5 7 asked
  { s with fleet := f, native := { s.native with
    duties := s.native.duties.markSource (.answer 5) key 7
    choice := s.native.captureChoice s.fleet f } }

private theorem oldAnswerWithLaterIntentStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (laterDeparted merge) .dispatch (.duties (.answer 5 7)) (oldAnsweredWithLaterIntent merge) :=
  .duties _ trivial (.answer _ _ _ 5 7 asked rfl rfl ⟨rfl, rfl⟩) (by intro _ h; cases h)

private def deferredTicketQueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := oldAnsweredWithLaterIntent merge
  let w := world s
  wakeCaptured s (.start key 4) { s.fleet with
    starts := put s.fleet.starts 4 (some retryTicket)
    fleet := { fleet s with engine := { (fleet s).engine with world := { w with
      daemon := { w.daemon with attempts := put w.daemon.attempts 4 (some nextAttempt) } } } } }

private theorem deferredTicketQueueStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (oldAnsweredWithLaterIntent merge) .daemon (.fleet (.start key 4))
      (deferredTicketQueued merge) := by
  let s := oldAnsweredWithLaterIntent merge
  let t := deferredTicketQueued merge
  have admitted : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have notUnanswered : ¬ (world s).openPersonWait key := by
    rintro ⟨id, _, register, _, _, missing⟩
    have idEq : 5 = id := Option.some.inj register
    subst id
    cases missing
  have actual : TimedFleet.Step s.fleet .daemon (.start key 4) t.fleet :=
    .start _ _ _ (fleet t) (.engine _ _ _ _ (.retryArchitect _ key 4 root 0 rfl rfl
      (Or.inl rfl) (List.mem_cons_self ..) rfl notUnanswered (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, admitted⟩)
      (Nat.le_refl 0) (noAttemptBeforePending merge) rfl rfl
  refine .fleet s (.native actual) (by intro i missing; cases missing) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero Original _ _ rfl,
      Or.inl ⟨root, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ known => by cases known⟩ ?_
  refine ⟨fun _ x stored => ⟨x, stored, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (4 = id ∧ key.issue = i ∧ s.fleet.starts id = none) &&
      (t.fleet.starts id).any (fun ticket => decide (ticket.key = key)) then
      (world s).dispatch.issues i |>.map (fun x => ⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩)
      else none) = some effect at captured
    by_cases same : id = 4
    · subst id
      by_cases scope : i = 0
      · subst i
        have found : (⟨4, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, root, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · simp [key, Ne.symm scope] at captured
    · simp [Ne.symm same] at captured
  · rintro _ ⟨kind, _⟩ written
    cases kind <;> cases written

private def wakeWithDeferredIntent (merge : OpaqueMerge.State) := clearAnswered (deferredTicketQueued merge)

private theorem wakeWithDeferredIntentStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (deferredTicketQueued merge) .daemon (.fleet (label (.wakePersonWait 0)))
      (wakeWithDeferredIntent merge) := by
  refine lift (.wakePersonWait _ 0 5 rfl rfl) rfl trivial
    ⟨5, asked, root, rfl, rfl, rfl, rfl, rfl, Or.inl rfl⟩ trivial trivial rfl rfl ?_ ?_
  · exact ⟨trivial, 5, asked, rfl, rfl, rfl, rfl,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, Or.inl ⟨root, rfl, rfl, rfl, rfl, rfl⟩⟩
  · exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private def deferredWakeFenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := wakeWithDeferredIntent merge
  let f := NativeDrain.reflect s.fleet 0 root .a2 1
  { s with fleet := f, native := { s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem deferredWakeFenceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (wakeWithDeferredIntent merge) .dispatch (.drain (.fence 0 .a1)) (deferredWakeFenced merge) :=
  .drain _ rfl (.fence _ _ 0 root .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def deferredCancelAuthorized (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := deferredWakeFenced merge
  let rows := s.native.drain.rows 0
  { s with native := { s.native with
    drain := s.native.drain.setRows 0 { rows with startCancellation := put rows.startCancellation 4 (some 1) } } }

private theorem deferredCancelAuthorizationStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (deferredWakeFenced merge) .dispatch (.drain (.authorizeStartCancellation 0 4))
      (deferredCancelAuthorized merge) :=
  .drain _ rfl (.authorizeStartCancellation _ _ 0 4 ⟨4, .start, .a2, 0⟩ retryTicket
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, (by intro h; cases h)⟩, rfl⟩
    ⟨rfl, rfl, rfl⟩ rfl rfl rfl) (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def deferredTicketEnded (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := deferredCancelAuthorized merge
  let drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose retryAddr .cancelled)
  { s with fleet := NativeDrain.retireStart s.fleet 4 retryTicket, native := { s.native with drain } }

private theorem deferredCancelStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (deferredCancelAuthorized merge) .daemon (.drain (.cancelStart 0 4))
      (deferredTicketEnded merge) :=
  .drain _ rfl (.cancelStart _ _ 0 4 ⟨4, .start, .a2, 0⟩ retryTicket
    ⟨(by intro h; cases h), .a2, .a1, rfl⟩ ⟨⟨rfl, rfl, rfl, (by intro h; cases h)⟩, rfl⟩
    rfl ⟨rfl, rfl, rfl⟩ rfl rfl) (by intro i h; cases h) (Or.inr (Or.inl rfl)) trivial

private def laterAcceptedInDrain (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := deferredTicketEnded merge
  let w := world s
  update s (.acceptPersonWait 0) { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 (some 6) } }

private theorem laterAcceptStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (deferredTicketEnded merge) .daemon (.fleet (label (.acceptPersonWait 0)))
      (laterAcceptedInDrain merge) := by
  refine lift (.acceptPersonWait _ 0 6 rfl rfl) rfl trivial trivial trivial trivial rfl rfl
    ⟨trivial, 6, laterAsk, rfl, rfl, rfl, rfl, ⟨{root with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩⟩ ?_
  exact blankCapture (fun _ => rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl) (fun _ ⟨k, _⟩ => by cases k <;> rfl)

private theorem deferredPrefixFromBoot (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (deferredCancelAuthorized merge) := by
  let a := ((((runningFromBoot merge).next (authoredStep merge)).next (committedStep merge)).next
    (declaredStep merge)).next (acceptedStep merge)
  let b := (((a.next (laterAuthorStep merge)).next (laterCommitStep merge)).next
    (laterDeclareStep merge)).next (laterDepartureStep merge)
  exact ((((b.next (oldAnswerWithLaterIntentStep merge)).next (deferredTicketQueueStep merge)).next
    (wakeWithDeferredIntentStep merge)).next (deferredWakeFenceStep merge)).next (deferredCancelAuthorizationStep merge)

/-- The newer ask is not registered when the woken ticket ends. The daemon
can then accept it in the active drain, without answering the newer ask or
handling the original answer duty. -/
theorem deferredWaitCanBeAcceptedAfterWakeTicketEnds (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (deferredCancelAuthorized merge) ∧
      RuleRunner.Step Original (deferredCancelAuthorized merge) .daemon (.drain (.cancelStart 0 4))
        (deferredTicketEnded merge) ∧
      (deferredTicketEnded merge).fleet.results 4 = some (.obsolete 0) ∧
      (world (deferredTicketEnded merge)).daemon.personWaits 0 = none ∧
      RuleRunner.Step Original (deferredTicketEnded merge) .daemon (.fleet (label (.acceptPersonWait 0)))
        (laterAcceptedInDrain merge) ∧
      RegisteredWait (laterAcceptedInDrain merge) key 6 ∧
      (world (laterAcceptedInDrain merge)).dispatch.personAnswers 6 = none ∧
      DutyOpen (laterAcceptedInDrain merge) key (.work 7) := by
  exact ⟨deferredPrefixFromBoot merge, deferredCancelStep merge, rfl, rfl, laterAcceptStep merge,
    ⟨laterAsk, rfl, rfl, rfl, rfl, {root with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩,
    rfl, ⟨⟨key, 0, 1⟩, rfl, rfl, rfl⟩⟩

#print axioms deferredWaitCanBeAcceptedAfterWakeTicketEnds

private def deferredOrdinaryCovered (merge : OpaqueMerge.State) : RuleRunner.State :=
  markComplete (markComplete (markComplete (markComplete (markComplete (laterAcceptedInDrain merge)
    aGrant) aStart) aExecution) aAsk) laterAddress

private theorem deferredOrdinaryEdges (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (laterAcceptedInDrain merge) (deferredOrdinaryCovered merge) := by
  let s := laterAcceptedInDrain merge
  let a := markComplete s aGrant
  let b := markComplete a aStart
  let c := markComplete b aExecution
  let d := markComplete c aAsk
  have first := comp s aGrant ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have launch := comp a aStart ⟨3, .start, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
    (by intro _; exact ⟨rfl, _, _, .ended, rfl, rfl, rfl, rfl, by decide, rfl⟩)
  have execution := comp b aExecution ⟨3, .executionGrant, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have oldAsk := comp c aAsk ⟨5, .personAsk, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have newAsk := comp d laterAddress ⟨6, .personAsk, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  exact .next (.next (.next (.next (.next .initial first) launch) execution) oldAsk) newAsk

private def deferredCarry (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := deferredOrdinaryCovered merge
  { s with native := { s.native with dutyDrain := s.native.dutyDrain.record 0 0 (.work 7) intent } }

private theorem deferredAnswerAtFence (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (wakeWithDeferredIntent merge).fleet 0 (.work 7) = some answerDebt :=
  NativeDutyDrain.eligibleOfSource rfl rfl ⟨root, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩

private theorem deferredAnswerAtCarry (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (deferredOrdinaryCovered merge).fleet 0 (.work 7) = some answerDebt :=
  NativeDutyDrain.eligibleOfSource rfl rfl ⟨{root with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩

private theorem deferredCarryStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (deferredOrdinaryCovered merge) .dispatch (.dutyDrain 0 0 (.work 7) intent)
      (deferredCarry merge) := by
  have frozen : (deferredOrdinaryCovered merge).native.dutyDrain.snapshots (0, 0, .work 7) = some answerDebt := by
    change (NativeDutyDrain.eligible (wakeWithDeferredIntent merge).fleet 0 (.work 7)).orElse (fun _ => none) = _
    rw [deferredAnswerAtFence]
    rfl
  exact .dutyDrain _ _ _ _ _ ⟨rfl, (by intro h; cases h), rfl, rfl, .a1, rfl, Or.inl ⟨rfl,
    .carry answerDebt answerDebt ((NativeDutyDrain.State.frozenCut rfl).trans frozen)
    (deferredAnswerAtCarry merge) ⟨rfl, rfl, rfl, fun _ h => h⟩⟩⟩

private theorem onlyDeferredAddress (merge : OpaqueMerge.State) (a : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (stored : ((deferredCarry merge).native.drain.rows 0).effects a = some effect) :
    a ∈ [aGrant, aStart, aExecution, aAsk, laterAddress, retryAddr] := by
  obtain ⟨kind, id⟩ := a
  cases kind <;> try cases stored
  case admissionGrant gen =>
    cases gen <;> rcases id with _ | _ | _ | _ | _ | _ | _ | id <;>
      first | decide | cases stored
  case start =>
    rcases id with _ | _ | _ | _ | _ | _ | _ | id <;> first | decide | cases stored
  case executionGrant =>
    rcases id with _ | _ | _ | _ | _ | _ | _ | id <;> first | decide | cases stored
  case personAsk =>
    rcases id with _ | _ | _ | _ | _ | _ | _ | id <;> first | decide | cases stored

private theorem deferredEffectsCovered (merge : OpaqueMerge.State) :
    (deferredCarry merge).native.drain.coveredAtSwitch (deferredCarry merge).fleet 0 2 := by
  apply (deferredCarry merge).native.drain.coveredAtSwitchOfNoneHeld (workers := by intro _ impossible; cases impossible)
  · intro addr effect found
    have member := onlyDeferredAddress merge addr effect found
    simp only [List.mem_cons, List.not_mem_nil, or_false] at member
    rcases member with rfl | rfl | rfl | rfl | rfl | rfl
    · exact ⟨.completed, rfl⟩
    · exact ⟨.completed, rfl⟩
    · exact ⟨.completed, rfl⟩
    · exact ⟨.completed, rfl⟩
    · exact ⟨.completed, rfl⟩
    · exact ⟨.cancelled, rfl⟩
  · intro id
    rintro ⟨res, held, exactId, _, _, _, pending, _⟩
    change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
    have same := List.mem_singleton.mp held
    subst res
    change 3 = id at exactId
    subst id
    cases pending

private theorem deferredCarryKeepsFleet (merge : OpaqueMerge.State) :
    (deferredCarry merge).fleet = (deferredOrdinaryCovered merge).fleet :=
  writeDutyDrainKeepsFleet _ _

private theorem deferredProposal (merge : OpaqueMerge.State) :
    (deferredCarry merge).native.dutyDrain.proposals (0, 0, .work 7) = some intent := rfl

private theorem deferredNoFinal (merge : OpaqueMerge.State) :
    (deferredCarry merge).native.dutyDrain.dispositions (0, 0, .work 7) = none := rfl

private theorem deferredNotDecided (merge : OpaqueMerge.State) :
    (world (deferredCarry merge)).dispatch.decided 7 = none := rfl

private theorem deferredNotInvalidated (merge : OpaqueMerge.State) :
    ¬ ∃ after, (world (deferredCarry merge)).dispatch.issues 0 = some after ∧
      (key ≠ after.key 0 ∨ after.closed = some key ∨ ∃ stop, after.stopped = some stop ∧ stop.stopped = key) := by
  rintro ⟨after, stored, invalid⟩
  have same : ({root with modeEpoch := 1} : Issue) = after := Option.some.inj stored
  subst after
  rcases invalid with bad | bad | ⟨_, bad, _⟩
  · exact bad rfl
  · cases bad
  · cases bad

section
attribute [local irreducible] deferredCarry deferredOrdinaryCovered

private theorem deferredResolvedAnswer (merge : OpaqueMerge.State) :
    (deferredCarry merge).native.dutyDrain.resolve (deferredCarry merge).fleet 0 0 (.work 7) = some intent := by
  have eligible : NativeDutyDrain.eligible (deferredCarry merge).fleet 0 (.work 7) = some answerDebt := by
    rw [deferredCarryKeepsFleet]
    exact deferredAnswerAtCarry merge
  exact resolvesWorkCarry _ _ (deferredNoFinal merge) (deferredProposal merge) (deferredNotDecided merge)
    (deferredNotInvalidated merge) eligible

end

private theorem deferredFrozenSource (merge : OpaqueMerge.State) (duty : NativeDuties.Duty)
    (debt : NativeDutyDrain.Debt)
    (stored : (deferredCarry merge).native.dutyDrain.cut (deferredCarry merge).fleet 0 .a2 0 duty = some debt) :
    NativeDutyDrain.eligible (wakeWithDeferredIntent merge).fleet 0 duty = some debt := by
  have notGrowing : (deferredCarry merge).native.dutyDrain.growingCuts (0, 0) = none := rfl
  rw [NativeDutyDrain.State.frozenCut notGrowing] at stored
  change (NativeDutyDrain.eligible (wakeWithDeferredIntent merge).fleet 0 duty).orElse (fun _ => none) = _ at stored
  simpa using stored

private theorem deferredCutSupport (merge : OpaqueMerge.State) (duty : NativeDuties.Duty)
    (debt : NativeDutyDrain.Debt)
    (stored : (deferredCarry merge).native.dutyDrain.cut (deferredCarry merge).fleet 0 .a2 0 duty = some debt) :
    duty = .work 7 := by
  have source := (NativeDutyDrain.eligibleSource (deferredFrozenSource merge duty debt stored)).1
  cases duty with
  | work id =>
    by_cases exactId : id = 7
    · subst id
      rfl
    · change ((put (fun _ => none) 7 (some (⟨key, 0, 1⟩ : OwedRecord)) id).map _) = some debt at source
      simp [put, exactId] at source
  | refusal id => cases source
  | parent id => cases source

private theorem deferredDutyCovered (merge : OpaqueMerge.State) :
    (deferredCarry merge).native.dutyDrain.covered (deferredCarry merge).fleet 0 .a2 0 := by
  have ready : ((deferredCarry merge).native.dutyDrain.resolve (deferredCarry merge).fleet 0 0 (.work 7)).isSome := by
    rw [deferredResolvedAnswer]
    rfl
  constructor
  · intro duty debt stored
    obtain rfl := deferredCutSupport merge duty debt stored
    exact ready
  · intro duty record known
    by_cases same : duty = .work 7
    · subst duty
      exact ready
    · have different : ((0, 0, duty) : NativeDutyDrain.Address) ≠ (0, 0, .work 7) :=
        fun bad => same (congrArg (fun a : NativeDutyDrain.Address => a.2.2) bad)
      change put (fun _ => none) (0, 0, NativeDuties.Duty.work 7) (some intent) (0, 0, duty) =
        some record at known
      simp [put, different] at known

private def deferredAborted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := deferredCarry merge
  let f := NativeDrain.reflect s.fleet 0 {root with modeEpoch := 1} .a2 2
  let d := (s.native.drain.handoverGrants s.fleet 0 .a2 2).setControl 0 { phase := .active .a2, epoch := 2 }
  { s with
    fleet := f
    native := { s.native with
      drain := d
      dutyDrain := Original.afterNativeDutyDrain s 0 f (.abortSwitch 0 1) } }

private theorem deferredAbortStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (deferredCarry merge) .dispatch (.drain (.abortSwitch 0 1)) (deferredAborted merge) :=
  .drain _ rfl (.abortSwitch _ _ 0 {root with modeEpoch := 1} .a2 .a1 1 rfl (by intro h; cases h)
    rfl rfl rfl (deferredEffectsCovered merge)) (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (deferredDutyCovered merge)))

/-- After a real post-wake ticket cancellation, Dispatch aborts its drain
with the original open answer and exact slot intact. The later unanswered
registration was accepted between the ticket result and the abort. -/
theorem abortCanReturnToDeferredUnansweredWait (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (deferredCancelAuthorized merge) ∧
      RuleRunner.Step Original (deferredCancelAuthorized merge) .daemon (.drain (.cancelStart 0 4))
        (deferredTicketEnded merge) ∧
      (world (deferredTicketEnded merge)).daemon.personWaits 0 = none ∧
      (world (deferredTicketEnded merge)).agents.personWaitIntents 0 = some 6 ∧
      (world (deferredTicketEnded merge)).dispatch.personAsks 6 = some laterAsk ∧
      RuleRunner.Step Original (deferredTicketEnded merge) .daemon (.fleet (label (.acceptPersonWait 0)))
        (laterAcceptedInDrain merge) ∧
      RuleRunner.Path Original (laterAcceptedInDrain merge) (deferredCarry merge) ∧
      RuleRunner.Step Original (deferredCarry merge) .dispatch (.drain (.abortSwitch 0 1)) (deferredAborted merge) ∧
      RegisteredWait (deferredAborted merge) key 6 ∧
      (world (deferredAborted merge)).dispatch.personAnswers 6 = none ∧
      (fleet (deferredAborted merge)).occupied = (fleet (deferredTicketEnded merge)).occupied ∧
      CutoverRunAt (deferredAborted merge) key 2 ⟨3, key, ⟨1, 0⟩, .needsGrant⟩ ∧
      ((deferredAborted merge).native.drain.ledger (timed (deferredAborted merge)) 0).phase = .active .a2 ∧
      ((deferredAborted merge).native.drain.ledger (timed (deferredAborted merge)) 0).epoch = 2 ∧
      DutyOpen (deferredAborted merge) key (.work 7) ∧
      (world (deferredAborted merge)).dispatch.obligations 7 = some ⟨key, 0, 1⟩ ∧
      (deferredAborted merge).native.duties.sources 7 = some (.answer 5, key) ∧
      ¬ ArchitectOwed (deferredAborted merge) key ∧
      (∀ id, ¬ (world (deferredAborted merge)).currentArchitect key id) := by
  refine ⟨deferredPrefixFromBoot merge, deferredCancelStep merge, rfl, rfl, rfl, laterAcceptStep merge,
    (deferredOrdinaryEdges merge).next (deferredCarryStep merge), deferredAbortStep merge,
    ⟨laterAsk, rfl, rfl, rfl, rfl, {root with modeEpoch := 2}, rfl, rfl, Or.inl rfl⟩,
    rfl, rfl, ⟨⟨{root with modeEpoch := 2}, rfl, rfl, rfl⟩, List.mem_cons_self .., rfl⟩, rfl, rfl,
    ⟨_, rfl, rfl, rfl⟩, rfl, rfl, ?_, ?_⟩
  · rintro ⟨⟨_, _, _, _, _, _, _, noWait, _⟩, _, _⟩
    exact noWait ⟨6, laterAsk, rfl, rfl, rfl, rfl⟩
  · rintro id ⟨_, running⟩
    by_cases replacement : id = 4
    · subst id; cases running
    · by_cases original : id = 3
      · subst id; cases running
      · change put (put (put (put (put ((fun _ => none) : Nat → Option Attempt)
          3 (some ⟨key, .architect, .pending⟩)) 3 (some ⟨key, .architect, .running⟩))
          3 (some ⟨key, .architect, .ended⟩)) 4 (some ⟨key, .architect, .pending⟩))
          4 (some ⟨key, .architect, .ended⟩) id = some ⟨key, .architect, .running⟩ at running
        simp [put, replacement, original] at running

#print axioms abortCanReturnToDeferredUnansweredWait

end DeferredAbortControl

section WorkingCarryControl

private def workingReaderCut (merge : OpaqueMerge.State) := dutyDepartureState merge 10
private def workingReaderRow : Issue := { root with closeBasis := {
  issueRevision := 2, results := put (fun _ => none) ⟨0, 2⟩ (some .holds) } }
private def workingReaderDebt : NativeDutyDrain.Debt := ⟨key, 0, 1, none⟩
private def workingReaderCarry : NativeDutyDrain.Disposition := ⟨workingReaderDebt, .carry⟩

private def workingReaderFenced (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workingReaderCut merge
  let f := NativeDrain.reflect s.fleet 0 workingReaderRow .a2 1
  { s with fleet := f, native := { s.native with
    drain := (s.native.drain.freezeWorkers s.fleet 0 1).setControl 0 {phase := .draining .a2 .a1, epoch := 1}
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem workingReaderFenceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workingReaderCut merge) .dispatch (.drain (.fence 0 .a1)) (workingReaderFenced merge) :=
  .drain _ rfl (.fence _ _ 0 workingReaderRow .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h))) trivial

private def workingReaderReceipts (merge : OpaqueMerge.State) :=
  markComplete (markComplete (markComplete (workingReaderFenced merge) aGrant) aStart) aExecution

private theorem workingReaderOrdinaryEdges (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (workingReaderFenced merge) (workingReaderReceipts merge) := by
  let s := workingReaderFenced merge
  let a := markComplete s aGrant
  let b := markComplete a aStart
  have grant := comp s aGrant ⟨3, .admissionGrant 0, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  have start := comp a aStart ⟨3, .start, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
    (by intro _; exact ⟨rfl, _, _, .running, rfl, rfl, rfl, rfl, by decide, rfl⟩)
  have execution := comp b aExecution ⟨3, .executionGrant, .a2, 0⟩ rfl rfl rfl
    (by intro h; cases h) ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl (by change 0 < 1; decide)
  exact .next (.next (.next .initial grant) start) execution

private def workingReaderProposed (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workingReaderReceipts merge
  { s with native := { s.native with
    dutyDrain := s.native.dutyDrain.record 0 0 (.work 4) workingReaderCarry } }

private theorem workingReaderDebtAtFence (merge : OpaqueMerge.State) :
    NativeDutyDrain.eligible (workingReaderCut merge).fleet 0 (.work 4) = some workingReaderDebt :=
  NativeDutyDrain.eligibleOfSource rfl rfl ⟨workingReaderRow, rfl, rfl, Or.inl rfl⟩ ⟨_, rfl, rfl, rfl⟩

private theorem workingReaderProposalStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workingReaderReceipts merge) .dispatch (.dutyDrain 0 0 (.work 4) workingReaderCarry)
      (workingReaderProposed merge) := by
  have snapshot : (workingReaderReceipts merge).native.dutyDrain.snapshots (0, 0, .work 4) = some workingReaderDebt := by
    change (NativeDutyDrain.eligible (workingReaderCut merge).fleet 0 (.work 4)).orElse (fun _ => none) = _
    rw [workingReaderDebtAtFence]
    rfl
  have eligible : NativeDutyDrain.eligible (workingReaderReceipts merge).fleet 0 (.work 4) = some workingReaderDebt :=
    NativeDutyDrain.eligibleOfSource rfl rfl ⟨{workingReaderRow with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩
      ⟨_, rfl, rfl, rfl⟩
  exact .dutyDrain _ _ _ _ _ ⟨rfl, (by intro h; cases h), rfl, rfl, .a1, rfl, Or.inl ⟨rfl,
    .carry workingReaderDebt workingReaderDebt ((NativeDutyDrain.State.frozenCut rfl).trans snapshot)
    eligible ⟨rfl, rfl, rfl, fun _ h => h⟩⟩⟩

private theorem workingReaderAddresses (merge : OpaqueMerge.State) (a : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (stored : ((workingReaderProposed merge).native.drain.rows 0).effects a = some effect) :
    a = aGrant ∨ a = aStart ∨ a = aExecution := by
  obtain ⟨kind, id⟩ := a
  cases kind <;> try cases stored
  case admissionGrant gen =>
    cases gen <;> rcases id with _ | _ | _ | _ | id <;> first | exact Or.inl rfl | cases stored
  case start =>
    rcases id with _ | _ | _ | _ | id <;> first | exact Or.inr (Or.inl rfl) | cases stored
  case executionGrant =>
    rcases id with _ | _ | _ | _ | id <;> first | exact Or.inr (Or.inr rfl) | cases stored

private theorem workingReaderOrdinaryCoverage (merge : OpaqueMerge.State) :
    (workingReaderProposed merge).native.drain.coveredAtSwitch (workingReaderProposed merge).fleet 0 1 := by
  apply (workingReaderProposed merge).native.drain.coveredAtSwitchOfNoneHeld (workers := by intro _ impossible; cases impossible)
  · intro addr effect found
    rcases workingReaderAddresses merge addr effect found with rfl | rfl | rfl <;> exact ⟨.completed, rfl⟩
  · intro id
    rintro ⟨res, held, exactId, _, _, _, pending, _⟩
    change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at held
    have same := List.mem_singleton.mp held
    subst res
    change 3 = id at exactId
    subst id
    cases pending

private theorem workingReaderResolved (merge : OpaqueMerge.State) :
    let s := workingReaderProposed merge
    s.native.dutyDrain.resolve s.fleet 0 0 (.work 4) = some workingReaderCarry := by
  let s := workingReaderProposed merge
  have eligible : NativeDutyDrain.eligible s.fleet 0 (.work 4) = some workingReaderDebt :=
    NativeDutyDrain.eligibleOfSource rfl rfl ⟨{workingReaderRow with modeEpoch := 1}, rfl, rfl, Or.inl rfl⟩
      ⟨_, rfl, rfl, rfl⟩
  refine NativeDutyDrain.State.resolveCarry rfl rfl ?_ ?_ eligible
  · intro handled
    exact handled (show (world s).dispatch.decided 4 = none from rfl)
  · rintro (⟨after, found, terminal⟩ | impossible)
    · have same : ({workingReaderRow with modeEpoch := 1} : Issue) = after := Option.some.inj found
      subst after
      rcases terminal with dead | dead | ⟨_, dead, _⟩
      · exact dead rfl
      · cases dead
      · cases dead
    · exact impossible

private theorem workingReaderTypedCoverage (merge : OpaqueMerge.State) :
    (workingReaderProposed merge).native.dutyDrain.covered (workingReaderProposed merge).fleet 0 .a2 0 := by
  have ready : ((workingReaderProposed merge).native.dutyDrain.resolve (workingReaderProposed merge).fleet 0 0 (.work 4)).isSome := by
    rw [workingReaderResolved]
    rfl
  constructor
  · intro duty debt stored
    have frozen : (workingReaderProposed merge).native.dutyDrain.growingCuts (0, 0) = none := rfl
    rw [NativeDutyDrain.State.frozenCut frozen] at stored
    have chosen : NativeDutyDrain.eligible (workingReaderCut merge).fleet 0 duty = some debt := by
      change (NativeDutyDrain.eligible (workingReaderCut merge).fleet 0 duty).orElse (fun _ => none) = _ at stored
      simpa using stored
    have source := (NativeDutyDrain.eligibleSource chosen).1
    cases duty with
    | work id =>
      by_cases same : id = 4
      · subst id
        exact ready
      · change ((put (fun _ => none) 4 (some (⟨key, 0, 1⟩ : OwedRecord)) id).map _) = some debt at source
        simp [put, same] at source
    | parent id => cases source
    | refusal id => cases source
  · intro duty record found
    by_cases same : duty = .work 4
    · subst duty
      exact ready
    · have distinct : ((0, 0, duty) : NativeDutyDrain.Address) ≠ (0, 0, .work 4) :=
        fun bad => same (congrArg (fun a : NativeDutyDrain.Address => a.2.2) bad)
      change put (fun _ => none) (0, 0, NativeDuties.Duty.work 4) (some workingReaderCarry) (0, 0, duty) =
        some record at found
      simp [put, distinct] at found

private def workingReaderLegacy (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workingReaderProposed merge
  let next := NativeDrain.reflect s.fleet 0 {workingReaderRow with modeEpoch := 1} .a1 1
  let drain := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 { phase := .active .a1, epoch := 1 }
  { s with
    fleet := next
    native := { s.native with
      drain
      dutyDrain := Original.afterNativeDutyDrain s 0 next (.finishSwitch 0 1 .a1) } }

private theorem workingReaderFinishStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workingReaderProposed merge) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (workingReaderLegacy merge) :=
  .drain _ rfl (.finishSwitch _ _ 0 {workingReaderRow with modeEpoch := 1} .a2 .a1 1 rfl (by intro h; cases h)
    rfl rfl rfl (workingReaderOrdinaryCoverage merge)) (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (workingReaderTypedCoverage merge)))

/-- A booted native reader owes an unread duty at an active cut. The real
subsequent fence and finish install that same open duty under A1 while
the reader row and the admitted reservation remain. -/
theorem activeWorkingReaderCanHandOffOpenDuty (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (workingReaderCut merge) ∧
      Working (workingReaderCut merge) key ∧ (world (workingReaderCut merge)).currentArchitect key 3 ∧
      (workingReaderCut merge).native.duties.reads (.work 4, 3) = none ∧
      DutyOpen (workingReaderCut merge) key (.work 4) ∧
      RuleRunner.nativeDeciderOwns (workingReaderCut merge).native.drain (timed (workingReaderCut merge)) key ∧
      RuleRunner.Step Original (workingReaderCut merge) .dispatch (.drain (.fence 0 .a1)) (workingReaderFenced merge) ∧
      (world (workingReaderFenced merge)).daemon.attempts = (world (workingReaderCut merge)).daemon.attempts ∧
      RuleRunner.Path Original (workingReaderFenced merge) (workingReaderReceipts merge) ∧
      RuleRunner.Step Original (workingReaderReceipts merge) .dispatch (.dutyDrain 0 0 (.work 4) workingReaderCarry)
        (workingReaderProposed merge) ∧
      (world (workingReaderProposed merge)).daemon.attempts = (world (workingReaderCut merge)).daemon.attempts ∧
      RuleRunner.Step Original (workingReaderProposed merge) .dispatch (.drain (.finishSwitch 0 1 .a1))
        (workingReaderLegacy merge) ∧
      (world (workingReaderLegacy merge)).daemon.attempts = (world (workingReaderCut merge)).daemon.attempts ∧
      DutyOpen (workingReaderLegacy merge) key (.work 4) ∧
      (fleet (workingReaderLegacy merge)).occupied = (fleet (workingReaderCut merge)).occupied ∧
      (workingReaderLegacy merge).native.dutyDrain.dispositions (0, 0, .work 4) = some workingReaderCarry ∧
      (workingReaderLegacy merge).native.dutyDrain.successors (0, 0, .work 4) = some ⟨workingReaderDebt, .a1, 1⟩ := by
  have bootPath (n : Nat) (bound : n ≤ 10) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n previous => exact .next (previous (by omega)) (dutyDeparturePrefixEdge merge n (by omega)).1
  refine ⟨bootPath 10 (by decide), Or.inl ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    ⟨rfl, rfl⟩, rfl, ⟨_, rfl, rfl, rfl⟩, ⟨workingReaderRow, rfl, rfl, rfl, rfl, rfl⟩,
    workingReaderFenceStep merge, rfl, workingReaderOrdinaryEdges merge, workingReaderProposalStep merge, rfl,
    workingReaderFinishStep merge, rfl, ⟨_, rfl, rfl, rfl⟩, rfl, ?_, ?_⟩
  · change (Option.none : Option NativeDutyDrain.Disposition).orElse (fun _ =>
      (workingReaderProposed merge).native.dutyDrain.resolve (workingReaderProposed merge).fleet 0 0 (.work 4)) = _
    rw [workingReaderResolved]
    rfl
  · change ((workingReaderProposed merge).native.dutyDrain.resolve (workingReaderProposed merge).fleet 0 0 (.work 4)).bind _ = _
    rw [workingReaderResolved]
    rfl

theorem activeWorkingReaderHasNoPresentModeExit {rules : Rules} (r : Runner rules) (n : Nat)
    (merge : OpaqueMerge.State) (matchesCut : r.state n = workingReaderCut merge) :
    ¬ (CutoverOwed r n key ∨ LegacyDeciderOwns r n key) := by
  rintro (⟨row, old, target, _, _, _, _, _, draining, _⟩ | ⟨row, _, stored, _, _, _, _, legacy, _⟩)
  · unfold IssueDrainPhase at draining
    rw [matchesCut] at draining
    have native : ((workingReaderCut merge).native.drain.ledger (timed (workingReaderCut merge)) 0).phase = .active .a2 := rfl
    cases native.symm.trans draining
  · rw [matchesCut] at legacy
    have native : ((workingReaderCut merge).native.drain.ledger (timed (workingReaderCut merge)) 0).phase = .active .a2 := rfl
    cases native.symm.trans legacy

#print axioms activeWorkingReaderCanHandOffOpenDuty
#print axioms activeWorkingReaderHasNoPresentModeExit

end WorkingCarryControl

end
end Engine.V7.Contracts.Proofs.R9
