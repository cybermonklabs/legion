import Engine.NativeTimingControls
import Engine.Contracts

namespace Engine.V7.Proofs.R12b.UncommittedGrant

open Engine.V6 Contracts TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def reservation : Admission.Reservation := ⟨3, key, row.row.basis, .needsGrant⟩
private def ticket : StartClock := ⟨key, .architect, 1⟩
private def attempt : Attempt := ⟨key, .architect, .pending⟩
def rules : Rules := { fleet := .startsBeforeGrant }

private def reserved (merge : OpaqueMerge.State) := RuleRunner.grantLaunchState merge 3

private def stagedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := reserved merge
  let w := { (world s) with daemon := { (world s).daemon with
    attempts := put (world s).daemon.attempts 3 (some attempt) } }
  { s.fleet with
    starts := put s.fleet.starts 3 (some ticket)
    fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def staged (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reserved merge
  let t := stagedFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet (.start key 3) t }

private theorem issued (merge : OpaqueMerge.State) : (reserved merge).fleet.grantInFlight key :=
  ⟨reservation, List.mem_cons_self .., rfl, rfl, rfl, rfl, row, rfl, rfl⟩

private theorem noLive (merge : OpaqueMerge.State) : ¬ LiveOrReplacing (world (reserved merge)) key := by
  rintro ⟨_, _, prior, _⟩
  cases prior

private theorem noOpenWait (merge : OpaqueMerge.State) : ¬ (world (reserved merge)).openPersonWait key := by
  rintro ⟨_, _, wait, _⟩
  cases wait

private theorem capturesIntent (merge : OpaqueMerge.State) :
    rules.permitsDrainFleet (reserved merge) (.start key 3) (stagedFleet merge) := by
  let s := reserved merge
  let t := stagedFleet merge
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (3 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
      (t.starts id).any (fun current => decide (current.key = key)) then _ else none) = some effect at captured
    by_cases exactId : id = 3
    · subst id
      by_cases exactIssue : i = 0
      · subst i
        have same : (⟨3, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, row, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · simp [Ne.symm exactIssue] at captured
    · simp [Ne.symm exactId] at captured
  · rintro _ ⟨kind, _⟩ wrote
    cases kind <;> cases wrote

private theorem stageActual (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (reserved merge) .daemon (.fleet (.start key 3)) (staged merge) := by
  have move : Audit.MoveWith .startsBeforeGrant (reserved merge).fleet .daemon (.start key 3) (stagedFleet merge) :=
    .startsBeforeGrant _ key 3 rfl (issued merge) ⟨0, rfl⟩ (List.mem_cons_self ..) (Nat.le_refl 0)
      (noLive merge) (noOpenWait merge) rfl rfl rfl rfl
  exact .fleet _ move (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, rules.permitsEpochZero _ _ rfl, Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩⟩
    (capturesIntent merge)

/-- The configured mutant can write a real native start ticket against the
same durable unanswered grant, without treating the pending slot as granted. -/
theorem configuredStartBeforeGrant (merge : OpaqueMerge.State) :
    ∃ next, RuleRunner.Step rules (RuleRunner.grantLaunchState merge 3) .daemon (.fleet (.start key 3)) next ∧
      (timed next).pending 3 ticket ∧ (fleet next).grantReplies 3 = none :=
  ⟨staged merge, stageActual merge, ⟨rfl, rfl, rfl⟩, rfl⟩

private def sentWorld (merge : OpaqueMerge.State) : World :=
  let w := world (staged merge)
  { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 3 (some key) } }

private def sentFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := staged merge
  { s.fleet with
    sent := put s.fleet.sent 3 (some ())
    fleet := { (fleet s) with engine := { (fleet s).engine with world := sentWorld merge } } }

private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := staged merge
  let t := sentFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet (.send 3) t }

private theorem commitStart (merge : OpaqueMerge.State) (i id : Nat)
    (wrote : NativeDrain.captureCommit (staged merge).fleet (sentFleet merge) (.send 3) i (.start, id) = true) :
    i = 0 ∧ id = 3 := by
  by_cases atId : id = 3
  · subst id
    change decide (0 = i ∧ some key = some key) = true at wrote
    exact ⟨by simpa [eq_comm] using wrote, rfl⟩
  · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote

private theorem capturesSend (merge : OpaqueMerge.State) :
    rules.permitsDrainFleet (staged merge) (.send 3) (sentFleet merge) := by
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    by_cases atId : id = 3
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have same : (⟨3, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj queued
        subst effect
        exact ⟨rfl, rfl, row, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
      · have pending : (NativeDrain.world (staged merge).fleet).daemon.attempts 3 = some attempt := rfl
        have wrong : attempt.key.issue ≠ i := Ne.symm atIssue
        simp only [NativeDrain.captureQueue, pending] at queued
        cases old : ((staged merge).native.drain.rows i).effects (.start, 3)
        · rw [old] at queued
          cases queued
        · rw [old] at queued
          simp only [wrong, false_and, ite_false] at queued
          cases queued
    · simp [NativeDrain.captureQueue, atId] at queued
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    obtain ⟨rfl, rfl⟩ := commitStart merge i id wrote
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have same : (⟨3, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
    subst effect
    exact ⟨row, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

private theorem sendActual (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (staged merge) .daemon (.fleet (.send 3)) (sent merge) := by
  have move : TimedFleet.Step (staged merge).fleet .daemon (.send 3) (sentFleet merge) :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 3 attempt row rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have permitted : rules.permitsNativeFleet (staged merge) (.send 3) (sentFleet merge) := by
    refine ⟨trivial, trivial, ?_⟩
    intro a known
    have same : attempt = a := Option.some.inj known
    subst a
    have flying : (staged merge).fleet.grantInFlight key :=
      ⟨reservation, List.mem_cons_self .., rfl, rfl, rfl, rfl, row, rfl, rfl⟩
    exact ⟨Or.inr ⟨rfl, rfl, flying, row, rfl, rfl⟩, rules.permitsEpochZero _ _ rfl⟩
  exact .fleet _ (.native move) (by intro _ h; cases h) rfl (Or.inl rfl) (Or.inl rfl) permitted (capturesSend merge)

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  { s with native := s.native.ingest s.fleet.now (.ready 3) }

private def runningWorld (merge : OpaqueMerge.State) : World :=
  let w := sentWorld merge
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .running⟩)
    architectAuthority := put w.daemon.architectAuthority key (some 3) } }

private def readyFleet (merge : OpaqueMerge.State) :=
  NativeTiming.acceptReady (buffered merge).fleet 3 ticket (runningWorld merge)

private theorem commitReady (merge : OpaqueMerge.State) (i id : Nat)
    (wrote : NativeDrain.captureCommit (buffered merge).fleet (readyFleet merge) (.connected 3) i
      (.executionGrant, id) = true) : i = 0 ∧ id = 3 := by
  by_cases atId : id = 3
  · subst id
    change decide (0 = i ∧ some (⟨key, .architect, .running⟩ : Attempt) =
      some ⟨key, .architect, .running⟩) = true at wrote
    exact ⟨by simpa [eq_comm] using wrote, rfl⟩
  · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote

private theorem capturesReady (merge : OpaqueMerge.State) :
    rules.permitsDrainFleet (buffered merge) (.connected 3) (readyFleet merge) := by
  refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ captured
    cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    obtain ⟨rfl, rfl⟩ := commitReady merge i id wrote
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have same : (⟨3, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
    subst effect
    exact ⟨row, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

/-- The ticket really sends and takes Ready while the grant stays
unanswered at its original address. -/
theorem configuredFirstTurnBeforeGrant (merge : OpaqueMerge.State) :
    ∃ pending wire inbox running,
      RuleRunner.Step rules (RuleRunner.grantLaunchState merge 3) .daemon (.fleet (.start key 3)) pending ∧
      RuleRunner.Step rules pending .daemon (.fleet (.send 3)) wire ∧
      RuleRunner.Step rules wire .daemon (.ingress (.ready 3)) inbox ∧
      RuleRunner.Step rules inbox .daemon (.acceptReady 3) running ∧
      (world wire).daemon.runtimeOutbox 3 = some key ∧ (timed inbox).pending 3 ticket ∧
      (world running).daemon.attempts 3 = some ⟨key, .architect, .running⟩ ∧
      ∀ s ∈ [pending, wire, inbox], (fleet s).grantReplies 3 = none := by
  let s := buffered merge
  let t := readyFleet merge
  let running := { s with
    fleet := t
    native := { s.native.captureFleet s.fleet (.connected 3) t with pendingInput := none } }
  have eligible : s.fleet.grantInFlight key :=
    ⟨reservation, List.mem_cons_self .., rfl, rfl, rfl, rfl, row, rfl, rfl⟩
  have allowed : rules.authorizesReady s ticket :=
    ⟨Or.inr ⟨rfl, rfl, eligible, row, rfl, rfl⟩, Or.inr (rules.permitsEpochZero _ _ rfl)⟩
  have consumes : Move (world s) .daemon (.receiveRunning 3) (runningWorld merge) :=
    .receiveRunning _ 3 attempt row rfl rfl rfl rfl rfl
  refine ⟨staged merge, sent merge, s, running, stageActual merge, sendActual merge, .ingress _ _ rfl,
    .acceptReady _ _ _ _ rfl ⟨rfl, rfl, rfl⟩ rfl allowed (by change 0 < 1; decide) consumes
      (by intro _ h; cases h) (capturesReady merge), rfl, ⟨rfl, rfl, rfl⟩, rfl, ?_⟩
  intro candidate member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl <;> rfl

#print axioms configuredFirstTurnBeforeGrant

#print axioms configuredStartBeforeGrant

end Engine.V7.Proofs.R12b.UncommittedGrant
