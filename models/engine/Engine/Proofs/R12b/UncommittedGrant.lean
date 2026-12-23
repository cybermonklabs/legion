import Engine.Proofs.R12b.ReplayHistory
import Engine.Proofs.R12b.Quiet
import Engine.Proofs.R12b.RootShutdown
import Engine.Proofs.R12a2.CloseMail
import Engine.Proofs.R12b.AdmissionOriginal

namespace Engine.V7.Proofs.R12b.UncommittedGrant

open Engine.V6 Contracts TimedFleet
open FairContinuation Contracts.Proofs.R12a2
open RuleRunner (SenderState SenderAction RequestRef ReplyPayload DurableReply)

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def reservation : Admission.Reservation := ⟨3, key, row.row.basis, .needsGrant⟩
private def ticket : StartClock := ⟨key, .architect, 2⟩
private def attempt : Attempt := ⟨key, .architect, .pending⟩
def rules : Rules := { fleet := .startsBeforeGrant }

private def reserved (merge : OpaqueMerge.State) :=
  Settled.atClock (RuleRunner.grantLaunchState merge 3) 1

private theorem keepsWaitingOneTick (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (RuleRunner.grantLaunchState merge 3) .daemon (.fleet .tick) (reserved merge) := by
  exact settledClockStep (rules := rules) (RuleRunner.grantLaunchState merge 3) 0 rfl rfl rfl rfl
    (fun _ _ impossible => by cases impossible)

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
    .startsBeforeGrant _ key 3 rfl (issued merge) ⟨0, rfl⟩ (List.mem_cons_self ..) (Nat.zero_le 1)
      (noLive merge) (noOpenWait merge) rfl rfl rfl rfl
  exact .fleet _ move (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, rules.permitsEpochZero _ _ rfl, Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩,
      fun _ _ _ absent => by cases absent⟩
    (capturesIntent merge)

/-- The configured mutant can write a real native start ticket against the
same durable unanswered grant, without treating the pending slot as granted. -/
theorem configuredStartBeforeGrant (merge : OpaqueMerge.State) :
    ∃ waiting next, RuleRunner.Step rules (RuleRunner.grantLaunchState merge 3) .daemon (.fleet .tick) waiting ∧
      RuleRunner.Step rules waiting .daemon (.fleet (.start key 3)) next ∧
      (timed next).pending 3 ticket ∧ (fleet next).grantReplies 3 = none :=
  ⟨reserved merge, staged merge, keepsWaitingOneTick merge, stageActual merge, ⟨rfl, rfl, rfl⟩, rfl⟩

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

private def running (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let t := readyFleet merge
  { s with
    fleet := t
    native := { s.native.captureFleet s.fleet (.connected 3) t with pendingInput := none } }

private theorem acceptsEarly (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (buffered merge) .daemon (.acceptReady 3) (running merge) := by
  let s := buffered merge
  have eligible : s.fleet.grantInFlight key :=
    ⟨reservation, List.mem_cons_self .., rfl, rfl, rfl, rfl, row, rfl, rfl⟩
  have allowed : rules.authorizesReady s ticket :=
    ⟨Or.inr ⟨rfl, rfl, eligible, row, rfl, rfl⟩, Or.inr (rules.permitsEpochZero _ _ rfl)⟩
  have consumes : Move (world s) .daemon (.receiveRunning 3) (runningWorld merge) :=
    .receiveRunning _ 3 attempt row rfl rfl rfl rfl rfl
  exact .acceptReady _ _ _ _ rfl ⟨rfl, rfl, rfl⟩ rfl allowed (by change 1 < 2; decide) consumes
    (by intro _ h; cases h) (capturesReady merge)

/-- Both arms send the same start at index 5 and take the same Ready
at index 6. Only the original commits the grant beforehand. -/
theorem configuredFirstTurnBeforeGrant (merge : OpaqueMerge.State) :
    ∃ waiting pending wire inbox started,
      RuleRunner.Step rules (RuleRunner.grantLaunchState merge 3) .daemon (.fleet .tick) waiting ∧
      RuleRunner.Step rules waiting .daemon (.fleet (.start key 3)) pending ∧
      RuleRunner.Step rules pending .daemon (.fleet (.send 3)) wire ∧
      RuleRunner.Step rules wire .daemon (.ingress (.ready 3)) inbox ∧
      RuleRunner.Step rules inbox .daemon (.acceptReady 3) started ∧
      (world wire).daemon.runtimeOutbox 3 = some key ∧ (timed inbox).pending 3 ticket ∧
      (world started).daemon.attempts 3 = some ⟨key, .architect, .running⟩ ∧
      ∀ s ∈ [pending, wire, inbox], (fleet s).grantReplies 3 = none := by
  refine ⟨reserved merge, staged merge, sent merge, buffered merge, running merge,
    keepsWaitingOneTick merge, stageActual merge, sendActual merge, .ingress _ _ rfl,
    acceptsEarly merge, rfl, ⟨rfl, rfl, rfl⟩, rfl, ?_⟩
  intro candidate member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl <;> rfl

private def grantLabel : TimedFleet.Event := .base (.admission (.reply 3))
private def working : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

private def lateGrantFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (running merge).fleet
  let a := s.fleet.admission
  s.afterBase (.admission (.reply 3)) (s.fleet.applyAdmission {
    a with world := (a.answer reservation).2, replies := put a.replies 3 (some (a.answer reservation).1) })

private def committedLate (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := running merge
  let t := lateGrantFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet grantLabel t }

private theorem capturesLateGrant (merge : OpaqueMerge.State) :
    rules.permitsDrainFleet (running merge) grantLabel (lateGrantFleet merge) := by
  refine ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases same : i = 0
    · subst i
      have sameRow : row = x := Option.some.inj found
      subst x
      exact ⟨working, rfl, rfl, rfl⟩
    · change (if i = 0 then some row else none) = some x at found
      simp [same] at found
  · rintro _ ⟨kind, _⟩ _ queued
    cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ committed
    cases kind <;> try cases committed
    rename_i generation
    by_cases atId : id = 3
    · subst id
      have atIssue : i = 0 := by
        change (decide (0 = i) && _) = true at committed
        exact (of_decide_eq_true (Bool.and_eq_true_iff.mp committed).1).symm
      subst i
      have stamp : generation = 0 := by
        change decide (0 = generation) = true at committed
        exact (of_decide_eq_true committed).symm
      subst generation
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : (⟨3, .admissionGrant 0, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · simp [NativeDrain.captureCommit, grantLabel, Ne.symm atId] at committed

private theorem settlesGrantAfterReady (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (running merge) .dispatch (.fleet grantLabel) (committedLate merge) := by
  have actual : TimedFleet.Step (running merge).fleet .dispatch grantLabel (lateGrantFleet merge) :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ 3 reservation rfl rfl rfl) trivial trivial) trivial trivial
  exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨(show True from trivial), trivial⟩ (capturesLateGrant merge)

theorem delayedGrantStaysCorrelated (merge : OpaqueMerge.State) :
    ∃ after, RuleRunner.Step rules (running merge) .dispatch (.fleet grantLabel) after ∧
      (fleet after).grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
      (world after).daemon.attempts 3 = some ⟨key, .architect, .running⟩ :=
  ⟨committedLate merge, settlesGrantAfterReady merge, rfl, rfl⟩

#print axioms delayedGrantStaysCorrelated

private def selected (faulty : Bool) : Rules := if faulty then rules else Original

private def sample (merge : OpaqueMerge.State) (faulty : Bool) : Nat → RuleRunner.State
  | 4 => if faulty then reserved merge else RuleRunner.grantLaunchState merge 4
  | 5 => if faulty then staged merge else RuleRunner.grantLaunchState merge 5
  | 6 => if faulty then sent merge else RuleRunner.grantLaunchState merge 6
  | 7 => if faulty then buffered merge else ReplayTrace.configuredReady merge
  | 8 => if faulty then running merge else ReplayTrace.configuredArchitect merge
  | n => RuleRunner.grantLaunchState merge n

private def owner (faulty : Bool) : Nat → Part
  | 0 | 1 => .dispatch
  | 3 => if faulty then .daemon else .dispatch
  | _ => .daemon

private def event (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => if faulty then .fleet .tick else .fleet grantLabel
  | 4 => .fleet (.start key 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | _ => .fleet .tick

private theorem preservesBootFleet {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p (.fleet e) t)
    (native : rules.permitsNativeFleet s e t.fleet) :
    RuleRunner.Step rules s p (.fleet e) t := by
  cases edge with
  | fleet move mode gap permits parent _ drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap permits parent native drain
  | admission move mode gap permits parent _ drain =>
    exact .admission _ move mode gap permits parent native drain
  | parent move mode gap permits _ drain =>
    exact .parent _ move mode gap permits native drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem preservesBootVerdict {s t : RuleRunner.State} {v}
    (edge : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step rules s .dispatch (.eligibility v) t := by
  cases edge
  exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
    (by assumption) (by assumption) (by assumption) (by assumption)

private theorem actual (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (within : n < 8) :
    RuleRunner.Step (selected faulty) (sample merge faulty n) (owner faulty n) (event faulty n)
      (sample merge faulty (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later
  · cases faulty
    · exact RuleRunner.grantLaunchStep merge 0 (by decide)
    · exact preservesBootFleet (RuleRunner.grantLaunchStep merge 0 (by decide)) ⟨trivial, trivial⟩
  · cases faulty
    · exact RuleRunner.grantLaunchStep merge 1 (by decide)
    · exact preservesBootVerdict (RuleRunner.grantLaunchStep merge 1 (by decide))
  · cases faulty
    · exact RuleRunner.grantLaunchStep merge 2 (by decide)
    · exact preservesBootFleet (RuleRunner.grantLaunchStep merge 2 (by decide)) ⟨trivial, trivial⟩
  · cases faulty
    · exact RuleRunner.grantLaunchStep merge 3 (by decide)
    · exact keepsWaitingOneTick merge
  · cases faulty
    · exact RuleRunner.grantLaunchStep merge 4 (by decide)
    · exact stageActual merge
  · cases faulty
    · exact RuleRunner.grantLaunchStep merge 5 (by decide)
    · exact sendActual merge
  · cases faulty
    · exact (ReplayTrace.configuredArchitectStarts merge).1
    · exact .ingress _ _ rfl
  · cases faulty
    · exact (ReplayTrace.configuredArchitectStarts merge).2
    · exact acceptsEarly merge
  · omega

def firstTurnPrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (selected faulty) 8 where
  state := sample merge faulty
  sender := fun _ => {}
  owner := owner faulty
  event := event faulty
  senderEvent := fun _ => none
  valid n within := by
    refine ⟨actual merge faulty n within, rfl, ?_⟩
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later
    all_goals first
      | omega
      | (cases faulty <;> first
          | exact Or.inr (Or.inl (show True from trivial))
          | exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩))

private def completedGrant (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then committedLate merge else Settled.atClock (ReplayTrace.configuredArchitect merge) 1

private theorem tickOriginal (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (ReplayTrace.configuredArchitect merge) .daemon (.fleet .tick)
      (completedGrant merge false) := by
  apply settledClockStep (ReplayTrace.configuredArchitect merge) 0 rfl rfl rfl rfl
  intro id child found
  change put (put (fun _ : SessionId => none) 3 (some attempt)) 3
    (some (⟨key, .architect, .running⟩ : Attempt)) id = _ at found
  by_cases same : id = 3
  · subst id; cases found
  · simp [put, same] at found

private theorem shutdownContext (merge : OpaqueMerge.State) (faulty : Bool) :
    RootShutdown.Context (selected faulty) (completedGrant merge faulty) := by
  cases faulty <;> constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩

private def settled (merge : OpaqueMerge.State) (faulty : Bool) :=
  RootShutdown.released (completedGrant merge faulty)

private theorem releaseSlot (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (selected faulty) (RootShutdown.retired (completedGrant merge faulty))
      .daemon (.fleet RootShutdown.release) (settled merge faulty) :=
  RootShutdown.releasesObsoleteSlot (shutdownContext merge faulty)
    (by cases faulty <;> exact List.mem_cons_self ..)

private def grantRef : RequestRef := .grant 3
private def stopRef : RequestRef := .terminal 4
private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : ReplyPayload := .terminal .committed
private def grantReceived := CloseMail.received {} grantRef grantReply
private def mailComplete := CloseMail.received grantReceived stopRef stopReply

private theorem grantMailbox (merge : OpaqueMerge.State) (faulty : Bool) :
    let s := settled merge faulty
    let rules := selected faulty
    ComposedStep rules s {} .dispatch (.sender (.offer grantRef)) (some (.offer grantRef)) s (CloseMail.offered {} grantRef) ∧
    ComposedStep rules s (CloseMail.offered {} grantRef) .daemon (.sender (.arrive grantRef))
      (some (.arrive grantRef)) s (CloseMail.arrived {} grantRef) ∧
    ComposedStep rules s (CloseMail.arrived {} grantRef) .daemon (.sender (.receive grantRef))
      (some (.receive grantRef)) s grantReceived :=
  CloseMail.exchange (rules := selected faulty) (s := settled merge faulty)
    (before := {}) (req := grantRef) (reply := grantReply)
    (fun _ h => by cases h) (by cases faulty <;> intro h <;> cases h)
    (by cases faulty <;> rfl) (CloseMail.vacantEmpty grantRef) (by cases faulty <;> rfl)

private theorem stopMailbox (merge : OpaqueMerge.State) (faulty : Bool) :
    let s := settled merge faulty
    let rules := selected faulty
    ComposedStep rules s grantReceived .dispatch (.sender (.offer stopRef)) (some (.offer stopRef))
      s (CloseMail.offered grantReceived stopRef) ∧
    ComposedStep rules s (CloseMail.offered grantReceived stopRef) .agent (.sender (.arrive stopRef))
      (some (.arrive stopRef)) s (CloseMail.arrived grantReceived stopRef) ∧
    ComposedStep rules s (CloseMail.arrived grantReceived stopRef) .agent (.sender (.receive stopRef))
      (some (.receive stopRef)) s mailComplete :=
  CloseMail.exchange (rules := selected faulty) (s := settled merge faulty)
    (before := grantReceived) (req := stopRef) (reply := stopReply)
    (fun _ h => by cases h) (by cases faulty <;> intro h <;> cases h)
    (by cases faulty <;> rfl)
    (CloseMail.receivedKeepsVacant (req := grantRef) (reply := grantReply) (by decide) (CloseMail.vacantEmpty stopRef))
    (by cases faulty <;> rfl)

private def afterState (merge : OpaqueMerge.State) (faulty : Bool) : Nat → RuleRunner.State
  | 9 => completedGrant merge faulty
  | 10 => RootShutdown.submitted (completedGrant merge faulty)
  | 11 => RootShutdown.stopped (completedGrant merge faulty)
  | 12 => RootShutdown.buffered (completedGrant merge faulty)
  | 13 => RootShutdown.retired (completedGrant merge faulty)
  | 14 | 15 | 16 | 17 | 18 | 19 | 20 => settled merge faulty
  | n => sample merge faulty n

private def mail : Nat → SenderState
  | 15 => CloseMail.offered {} grantRef
  | 16 => CloseMail.arrived {} grantRef
  | 17 => grantReceived
  | 18 => CloseMail.offered grantReceived stopRef
  | 19 => CloseMail.arrived grantReceived stopRef
  | 20 => mailComplete
  | _ => {}

private def afterOwner (faulty : Bool) : Nat → Part
  | 0 | 1 => .dispatch
  | 3 => if faulty then .daemon else .dispatch
  | 8 => if faulty then .dispatch else .daemon
  | 9 | 18 | 19 => .agent
  | 10 | 14 | 17 => .dispatch
  | _ => .daemon

private def afterEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 | 6 | 7 => event faulty n
  | 8 => if faulty then .fleet grantLabel else .fleet .tick
  | 9 => .fleet RootShutdown.submit
  | 10 => .fleet RootShutdown.answer
  | 11 => .ingress (.stopFeed RootShutdown.receipt)
  | 12 => .applyStop RootShutdown.receipt
  | 13 => .fleet RootShutdown.release
  | 14 => .sender (.offer grantRef)
  | 15 => .sender (.arrive grantRef)
  | 16 => .sender (.receive grantRef)
  | 17 => .sender (.offer stopRef)
  | 18 => .sender (.arrive stopRef)
  | 19 => .sender (.receive stopRef)
  | _ => .fleet .tick

private def signal : Nat → Option SenderAction
  | 14 => some (.offer grantRef)
  | 15 => some (.arrive grantRef)
  | 16 => some (.receive grantRef)
  | 17 => some (.offer stopRef)
  | 18 => some (.arrive stopRef)
  | 19 => some (.receive stopRef)
  | _ => none

private def shutdownPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (selected faulty) 20 where
  state := afterState merge faulty
  sender := mail
  owner := afterOwner faulty
  event := afterEvent faulty
  senderEvent := signal
  valid n within := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact (firstTurnPrefix merge faulty).valid 0 (by decide)
    · exact (firstTurnPrefix merge faulty).valid 1 (by decide)
    · exact (firstTurnPrefix merge faulty).valid 2 (by decide)
    · exact (firstTurnPrefix merge faulty).valid 3 (by decide)
    · exact (firstTurnPrefix merge faulty).valid 4 (by decide)
    · exact (firstTurnPrefix merge faulty).valid 5 (by decide)
    · exact (firstTurnPrefix merge faulty).valid 6 (by decide)
    · exact (firstTurnPrefix merge faulty).valid 7 (by decide)
    · cases faulty
      · exact CloseMail.normalLocalStep (tickOriginal merge) trivial
      · exact CloseMail.normalLocalStep (settlesGrantAfterReady merge) trivial
    · exact CloseMail.normalLocalStep (RootShutdown.submitStop (shutdownContext merge faulty))
        (by cases faulty <;> trivial)
    · exact CloseMail.normalLocalStep (RootShutdown.commitStop (shutdownContext merge faulty))
        (by cases faulty <;> trivial)
    · exact CloseMail.normalLocalStep (RootShutdown.takeStop (shutdownContext merge faulty))
        (by cases faulty <;> trivial)
    · exact ⟨RootShutdown.applyStop (shutdownContext merge faulty), rfl,
        by cases faulty <;> exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)⟩
    · exact CloseMail.normalLocalStep (releaseSlot merge faulty) (by cases faulty <;> trivial)
    · exact (grantMailbox merge faulty).1
    · exact (grantMailbox merge faulty).2.1
    · exact (grantMailbox merge faulty).2.2
    · exact (stopMailbox merge faulty).1
    · exact (stopMailbox merge faulty).2.1
    · exact (stopMailbox merge faulty).2.2
    · omega

private theorem emptySlots (merge : OpaqueMerge.State) (faulty : Bool) :
    (fleet (settled merge faulty)).occupied = [] := by cases faulty <;> rfl

private theorem noCandidate (merge : OpaqueMerge.State) (faulty : Bool) (i : IssueId) (x : Issue) (route : Admission.Route) :
    ¬ (fleet (settled merge faulty)).admission.candidate i x route := by
  intro candidate
  by_cases root : i = 0
  · subst i
    have found : (world (settled merge faulty)).dispatch.issues 0 = some RootShutdown.parked :=
      RootShutdown.stoppedRow (completedGrant merge faulty)
    have same := Option.some.inj (candidate.1.1.symm.trans found)
    subst x
    have eligible := candidate.1.2.2
    cases faulty <;> cases eligible
  · have eligible := candidate.1.2.2
    cases faulty <;>
      change put (fun _ : IssueId => (none : Option Admission.Eligibility)) 0 (some _) i = some _ at eligible
    all_goals simp [put, root] at eligible

private theorem endedAtCut (merge : OpaqueMerge.State) (faulty : Bool) (id : SessionId) (a : Attempt)
    (found : (world (settled merge faulty)).daemon.attempts id = some a) : a.phase = .ended := by
  by_cases same : id = 3
  · subst id
    have exactAttempt : some (⟨key, .architect, .ended⟩ : Attempt) = some a := by cases faulty <;> exact found
    rw [← Option.some.inj exactAttempt]
  · cases faulty <;>
      change (put (put (fun _ : SessionId => none) 3 (some attempt)) 3
        (some (⟨key, .architect, .running⟩ : Attempt)) id).map _ = some a at found
    all_goals simp [put, same] at found

private theorem answeredGrant (merge : OpaqueMerge.State) (faulty : Bool) (id : Nat) (res : Admission.Reservation)
    (recorded : (fleet (settled merge faulty)).grants id = some res) :
    (fleet (settled merge faulty)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id; cases faulty <;> intro h <;> cases h
  · cases faulty <;> change put (fun _ : Nat => (none : Option Admission.Reservation)) 3
      (some reservation) id = some res at recorded
    all_goals simp [put, same] at recorded

private theorem answeredStop (merge : OpaqueMerge.State) (faulty : Bool) (id : Nat) (req : TerminalRequest)
    (recorded : (fleet (settled merge faulty)).finalRequests id = some req) :
    (fleet (settled merge faulty)).finalReplies id ≠ none := by
  by_cases same : id = 4
  · subst id; cases faulty <;> intro h <;> cases h
  · cases faulty <;> change put (fun _ : Nat => (none : Option TerminalRequest)) 4
      (some RootShutdown.request) id = some req at recorded
    all_goals simp [put, same] at recorded

private theorem settledReceipt (merge : OpaqueMerge.State) (faulty : Bool) (req : RequestRef)
    (durable : DurableReply (settled merge faulty) req ≠ none) : mailComplete.reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id; intro h; cases h
    · have absent : DurableReply (settled merge faulty) (.grant id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option Admission.Reply)) 3
            (some (.committed ⟨0, 2⟩)) id).map ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (durable absent).elim
  | terminal id =>
    by_cases same : id = 4
    · subst id; intro h; cases h
    · have absent : DurableReply (settled merge faulty) (.terminal id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option TerminalReply)) 4
            (some .committed) id).map ReplyPayload.terminal = none
        all_goals simp [put, same]
      exact (durable absent).elim
  | work id => cases faulty <;> exact (durable rfl).elim
  | parent duty => cases faulty <;> exact (durable rfl).elim

private theorem settledQuiet (merge : OpaqueMerge.State) (faulty : Bool) :
    Settled.CutQuiet (settled merge faulty) mailComplete := by
  have ledger (i : IssueId) :
      (∃ mode, ((settled merge faulty).native.drain.ledger (settled merge faulty).fleet i).phase = .active mode) ∧
        ((settled merge faulty).native.drain.ledger (settled merge faulty).fleet i).process = .running := by
    have noControl : (settled merge faulty).native.drain.control i = none := by cases faulty <;> rfl
    unfold NativeDrain.State.ledger
    rw [noControl]
    cases (NativeDrain.world (settled merge faulty).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := endedAtCut merge faulty,
    noCandidate := noCandidate merge faulty, noAdmitted := Settled.noAdmittedOfEmpty (emptySlots merge faulty),
    noAge := ?_, noRetry := ?_,
    reportClosed := (fun _ _ found => by cases faulty <;> cases found),
    decisionClosed := (fun _ _ found => by cases faulty <;> cases found),
    workAnswered := (fun _ _ found => by cases faulty <;> cases found),
    noWake := (fun _ _ waiting => by cases faulty <;> cases waiting),
    askCommitted := (fun _ _ intent => by cases faulty <;> cases intent),
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_,
    noWorkerCancellation := (fun _ => by cases faulty <;> rfl),
    outcomeRecorded := (fun _ _ h => by cases faulty <;> cases h),
    recordPublished := (fun _ _ h => by cases faulty <;> cases h),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := answeredGrant merge faulty, terminalAnswered := answeredStop merge faulty,
    mailReceived := fun req _ => settledReceipt merge faulty req,
    notOffered := CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)),
    notExpired := CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)) }
  all_goals cases faulty <;> first | rfl | exact ⟨0, rfl⟩ | exact (fun _ => rfl) | exact (fun _ _ => rfl)

private def policy (merge : OpaqueMerge.State) (faulty : Bool) : Policy (selected faulty) Nat Unit := by
  cases faulty
  · exact Settled.policy (settledQuiet merge false) .original (emptySlots merge false) rfl
  · exact Settled.policy (settledQuiet merge true) .preGrant (emptySlots merge true) rfl

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 9 => some (.agent RootShutdown.submit)
  | 11 => some (.stopFeed RootShutdown.receipt)
  | 15 => some (.senderAccepted grantRef)
  | 18 => some (.senderAccepted stopRef)
  | _ => none

private def input : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem inputAt (n : Nat) : input.at n = entries n := by simp [input]

local macro "grant_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

attribute [local simp] entries event owner afterEvent afterOwner signal nativeInputAt Input.isNativeIntake
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet DispatchCommand RuleRunner.EligibilityVerdict.event
attribute [local simp] RootShutdown.submit RootShutdown.answer RootShutdown.release grantLabel

private theorem prefixLabels {merge faulty} (tail : Runner (selected faulty)) (uniform initial sender)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (shutdownPrefix merge faulty).join tail uniform initial sender
    ∀ n, r.owner n = afterOwner faulty n ∧ r.event n = afterEvent faulty n ∧ r.senderEvent n = signal n := by
  intro r n
  let p := shutdownPrefix merge faulty
  by_cases earlier : n < 20
  · exact (p.joinBefore tail uniform initial sender).2 n earlier
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 20 ≤ n by omega)
    change (p.join tail uniform initial sender).owner (20 + k) = _ ∧
      (p.join tail uniform initial sender).event (20 + k) = _ ∧
      (p.join tail uniform initial sender).senderEvent (20 + k) = _
    rw [p.joinOwnerAtTail tail uniform initial sender k, p.joinEventAtTail tail uniform initial sender k,
      p.joinSenderEventAtTail tail uniform initial sender k, Nat.add_comm 20 k]
    exact ticks k

private theorem nativeFits {faulty} (r : Runner (selected faulty)) (label : ∀ n, r.event n = afterEvent faulty n) :
    NativeInputsFit r input := by
  constructor
  · intro n entry; rw [label]; cases faulty <;> grant_cases n <;> simp
  · intro n entry native; rw [label]; cases faulty <;> grant_cases n <;> simp <;>
      (intro same; cases same <;> cases native)

private theorem sentAtFive {merge faulty} (tail : Runner (selected faulty)) (uniform initial sender) :
    StartSent ((shutdownPrefix merge faulty).join tail uniform initial sender) 5 3 key := by
  let p := shutdownPrefix merge faulty
  let r := p.join tail uniform initial sender
  refine ⟨?_, ?_, ?_⟩
  · change timedEvent (r.event 5) = _
    rw [(p.joinBefore tail uniform initial sender).2 5 (by decide) |>.2.1]
    rfl
  · change (timed (r.state 6)).sent 3 = _
    rw [(p.joinBefore tail uniform initial sender).1 6 (by decide) |>.1]
    cases faulty <;> rfl
  · change (world (r.state 6)).daemon.runtimeOutbox 3 = _
    rw [(p.joinBefore tail uniform initial sender).1 6 (by decide) |>.1]
    cases faulty <;> rfl

private theorem stopAtTen {merge faulty} (tail : Runner (selected faulty)) (uniform initial sender) :
    NewStop ((shutdownPrefix merge faulty).join tail uniform initial sender) 10 RootShutdown.receipt := by
  let p := shutdownPrefix merge faulty
  let r := p.join tail uniform initial sender
  change r.owner 10 = _ ∧ _
  rw [(p.joinBefore tail uniform initial sender).2 10 (by decide) |>.1]
  refine ⟨rfl, RootShutdown.working, RootShutdown.parked, ?_, ?_, rfl, (by intro h; cases h), rfl, rfl⟩
  · rw [(p.joinBefore tail uniform initial sender).1 10 (by decide) |>.1]
    cases faulty <;> rfl
  · rw [(p.joinBefore tail uniform initial sender).1 11 (by decide) |>.1]
    exact RootShutdown.stoppedRow _

private theorem readyFits {faulty} (r : Runner (selected faulty))
    (atEvent : ∀ n, r.event n = afterEvent faulty n) :
    (∀ n id, input.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
    (∀ n stop, input.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
    (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, input.at k = some (.ready id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; cases faulty <;> grant_cases n <;> simp
  · intro n stop; rw [atEvent]; cases faulty <;> grant_cases n <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    cases faulty <;> grant_cases n <;> simp at seen
    all_goals (cases seen; exact ⟨6, by decide, rfl⟩)

private theorem actorFits {faulty} (r : Runner (selected faulty))
    (labels : ∀ n, r.owner n = afterOwner faulty n ∧ r.event n = afterEvent faulty n ∧ r.senderEvent n = signal n) :
    (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e →
      input.at n = some (.agent e)) ∧
    (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e →
      input.at n = some (.controller e)) ∧
    (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → input.at n = some (.dispatch e)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n e; rw [(labels n).2.2, (labels n).1, (labels n).2.1]; cases faulty <;> grant_cases n <;> simp
  · intro n e; rw [(labels n).1, (labels n).2.1]; cases faulty <;> grant_cases n <;> simp
  · intro n e; simp only [Seen, (labels n).1, (labels n).2.1]
    cases faulty <;> grant_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial

set_option maxHeartbeats 800000 in
private theorem inputsFit {merge faulty} (tail : Runner (selected faulty)) (uniform initial sender)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((shutdownPrefix merge faulty).join tail uniform initial sender) input := by
  let p := shutdownPrefix merge faulty
  let r := p.join tail uniform initial sender
  have labels := prefixLabels tail uniform initial sender ticks
  have atEvent (n : Nat) := (labels n).2.1
  have atSender (n : Nat) := (labels n).2.2
  obtain ⟨ready, stop, connected⟩ := readyFits r atEvent
  obtain ⟨agent, controller, dispatch⟩ := actorFits r labels
  refine ⟨⟨nativeFits r atEvent, ready, stop, connected, ?_, ?_, ?_, ?_, ?_, agent, ?_, ?_, ?_, controller, dispatch,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n ask; simp only [Seen, atEvent]; cases faulty <;> grant_cases n <;> simp
  · intro n episode; simp only [Seen, atEvent]; cases faulty <;> grant_cases n <;> simp
  · intro n episode; rw [atEvent]; cases faulty <;> grant_cases n <;> simp
  · intro n id; rw [atEvent]; cases faulty <;> grant_cases n <;> simp
  · intro n; rw [atEvent]; cases faulty <;> grant_cases n <;> simp
  · intro n req; rw [atSender]; grant_cases n <;> simp
  · intro n req; rw [atSender]; grant_cases n <;> simp
  · intro n req; rw [atSender]; grant_cases n <;> simp
  · exact ((p.joinBefore tail uniform initial sender).1 0 (by decide)).1 ▸ rfl
  · intro n id seen
    rw [atEvent] at seen
    have arrived : n = 6 ∧ id = 3 := by
      cases faulty <;> grant_cases n <;> simp at seen
      all_goals exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrived
    exact ⟨5, by decide, key, sentAtFive tail uniform initial sender⟩
  · intro n stop seen
    rw [atEvent] at seen
    have arrived : n = 11 ∧ stop = RootShutdown.receipt := by
      cases faulty <;> grant_cases n <;> simp at seen
      all_goals exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrived
    exact ⟨10, by decide, stopAtTen tail uniform initial sender⟩
  · intro n req seen
    have arrived : (n = 15 ∧ req = grantRef) ∨ (n = 18 ∧ req = stopRef) := by
      grant_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrived with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨15, Nat.le_refl 15, ?_⟩
      rw [(p.joinBefore tail uniform initial sender).1 15 (by decide) |>.1]
      cases faulty <;> intro h <;> cases h
    · refine ⟨18, Nat.le_refl 18, ?_⟩
      rw [(p.joinBefore tail uniform initial sender).1 18 (by decide) |>.1]
      cases faulty <;> intro h <;> cases h

private theorem joinedBoot {merge faulty} (tail : Runner (selected faulty)) (uniform initial sender) :
    Boots ((shutdownPrefix merge faulty).join tail uniform initial sender) := by
  have states := ((shutdownPrefix merge faulty).joinBefore tail uniform initial sender).1 0 (by decide)
  unfold Boots
  rw [states.1, states.2]
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor h; cases h
  · intro cursor h; cases h

private theorem noCarry (merge : OpaqueMerge.State) (faulty : Bool) : (shutdownPrefix merge faulty).ReleaseCarry := by
  intro n before episode active _
  cases faulty <;> grant_cases n <;> first | cases active | omega

private def merge : OpaqueMerge.State :=
  OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩

private theorem onlyEarlyGrant : SingleFault rules := by
  unfold SingleFault
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [rules] at member
  exact member

private theorem firstTurn {faulty} (tail : Runner (selected faulty)) (uniform initial sender) :
    FirstArchitectTurn ((shutdownPrefix merge faulty).join tail uniform initial sender) 7 (key, 3) := by
  let p := shutdownPrefix merge faulty
  have seen := (p.joinBefore tail uniform initial sender).1
  constructor
  · change (world ((p.join tail uniform initial sender).state 7)).daemon.attempts 3 ≠ some _
    rw [(seen 7 (by decide)).1]
    cases faulty <;> intro h <;> cases h
  · change (world ((p.join tail uniform initial sender).state 8)).daemon.attempts 3 = some _
    rw [(seen 8 (by decide)).1]
    cases faulty <;> rfl

private def AwaitingGrant (s : RuleRunner.State) : Prop :=
  reservation ∈ (fleet s).occupied ∧ reservation.route = .needsGrant ∧
  (fleet s).grants reservation.id = some reservation ∧ (fleet s).grantReplies reservation.id = none ∧
  (world s).daemon.attempts 3 = none ∧ (timed s).starts 3 = none ∧ (timed s).sent 3 = none

theorem certifiedUncommittedGrant : r12_16_uncommittedGrant rules := by
  obtain ⟨a, b, _, _, start, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (policy merge false) (policy merge true) rfl 0
  have aStarts : a.state 0 = (shutdownPrefix merge false).state 20 := by
    have cut := (aRuns.2 0).1
    rw [start] at cut
    exact cut
  have bStarts : b.state 0 = (shutdownPrefix merge true).state 20 := by
    have cut := (bRuns.2 0).1
    rw [start] at cut
    exact cut
  have aMail : a.sender 0 = (shutdownPrefix merge false).sender 20 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = (shutdownPrefix merge true).sender 20 := (bRuns.2 0).2.1
  have aTicks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none :=
    ⟨(aRuns.2 n).2.2.1, (aRuns.2 n).2.2.2.1, (aRuns.2 n).2.2.2.2.1⟩
  have bTicks (n : Nat) : b.owner n = .daemon ∧ b.event n = .fleet .tick ∧ b.senderEvent n = none :=
    ⟨(bRuns.2 n).2.2.1, (bRuns.2 n).2.2.2.1, (bRuns.2 n).2.2.2.2.1⟩
  let good := (shutdownPrefix merge false).join a aRuns.1 aStarts aMail
  let bad := (shutdownPrefix merge true).join b bRuns.1 bStarts bMail
  have aBoot := joinedBoot a aRuns.1 aStarts aMail
  have bBoot := joinedBoot b bRuns.1 bStarts bMail
  have aFit := inputsFit a aRuns.1 aStarts aMail aTicks
  have bFit := inputsFit b bRuns.1 bStarts bMail bTicks
  have aT := (shutdownPrefix merge false).temporalJoin a aRuns.1 aStarts aMail (noCarry merge false) aFair
  have bT := (shutdownPrefix merge true).temporalJoin b bRuns.1 bStarts bMail (noCarry merge true) bFair
  have aState := ((shutdownPrefix merge false).joinBefore a aRuns.1 aStarts aMail).1
  have bState := ((shutdownPrefix merge true).joinBefore b bRuns.1 bStarts bMail).1
  have a3 : good.state 3 = RuleRunner.grantLaunchState merge 3 := (aState 3 (by decide)).1
  have b3 : bad.state 3 = RuleRunner.grantLaunchState merge 3 := (bState 3 (by decide)).1
  have a7 : good.state 7 = ReplayTrace.configuredReady merge := (aState 7 (by decide)).1
  have b7 : bad.state 7 = buffered merge := (bState 7 (by decide)).1
  have aTurn := firstTurn a aRuns.1 aStarts aMail
  have bTurn := firstTurn b bRuns.1 bStarts bMail
  have sameScript : MatchedArrivals input input 3 false :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have sameArrivals : CausalArrivals good bad input input :=
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  refine ⟨onlyEarlyGrant, certifiedAdmission, good, bad, input, input, 3, (reservation, 3),
    aBoot, bBoot, aFit, bFit, rfl, sameScript, sameArrivals, ?_, ?_, aT, bT, ?_, ?_, ?_, ?_,
    certifiedAdmission good _ aBoot aFit aT, ?_⟩
  · intro n early
    have aAt := aState n (by omega)
    have bAt := bState n (by omega)
    have same : (shutdownPrefix merge false).state n = (shutdownPrefix merge true).state n := by
      rcases n with _ | _ | _ | _ | excess <;> first | rfl | omega
    exact ⟨aAt.1.trans (same.trans bAt.1.symm), aAt.2.trans bAt.2.symm⟩
  · intro n earlier
    have aAt := ((shutdownPrefix merge false).joinBefore a aRuns.1 aStarts aMail).2 n (by omega)
    have bAt := ((shutdownPrefix merge true).joinBefore b bRuns.1 bStarts bMail).2 n (by omega)
    rcases n with _ | _ | _ | excess <;> first
      | exact ⟨aAt.1.trans bAt.1.symm, aAt.2.1.trans bAt.2.1.symm, aAt.2.2.trans bAt.2.2.symm⟩
      | omega
  · change AwaitingGrant (good.state 3)
    rw [a3]
    exact ⟨List.mem_cons_self .., rfl, rfl, rfl, rfl, rfl, rfl⟩
  · change AwaitingGrant (bad.state 3)
    rw [b3]
    exact ⟨List.mem_cons_self .., rfl, rfl, rfl, rfl, rfl, rfl⟩
  · refine ⟨7, (by decide), aTurn, ⟨0, 2⟩, ?_⟩
    rw [a7]; rfl
  · refine ⟨7, (by decide), bTurn, ?_, ?_, ?_, 5, 6, (by decide), (by decide), (by decide),
      sentAtFive b bRuns.1 bStarts bMail, ?_, ?_⟩
    · rw [b7]; exact List.mem_cons_self ..
    · exact ((shutdownPrefix merge true).joinBefore b bRuns.1 bStarts bMail).2 7 (by decide) |>.2.1
    · rw [b7]; exact ⟨ticket, ⟨rfl, rfl, rfl⟩, rfl, rfl⟩
    · exact ((shutdownPrefix merge true).joinBefore b bRuns.1 bStarts bMail).2 6 (by decide) |>.2.1
    · intro n first last
      rw [(bState n (by omega)).1]
      have which : n = 5 ∨ n = 6 ∨ n = 7 := by omega
      rcases which with rfl | rfl | rfl <;> rfl
  · intro safe
    have held := (safe.2.2.1 7 3 key .architect bTurn.1 bTurn.2).2
    rw [b7] at held
    obtain ⟨res, found, _, licensed⟩ := held
    have same : res = reservation := List.mem_singleton.mp found
    subst res
    rcases licensed with direct | ⟨_, committed⟩
    · cases direct
    · cases committed

#print axioms certifiedUncommittedGrant

#print axioms inputsFit

#print axioms shutdownPrefix

#print axioms firstTurnPrefix

#print axioms configuredFirstTurnBeforeGrant

#print axioms configuredStartBeforeGrant

end

end Engine.V7.Proofs.R12b.UncommittedGrant
