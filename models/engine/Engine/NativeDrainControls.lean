import Engine.RuleRunner

namespace Engine.V7.RuleRunner

open Engine.V6

private def drainRunner (merge : OpaqueMerge.State) (drain : NativeDrain.State)
    (fleet : TimedFleet.State) (choice : NativeChoice.State := {}) : State :=
  { fleet, merge, mode := OpaqueModeDrain.initial .a2, native := { limits := some {}, drain, choice } }

private def beforeDrain (merge : OpaqueMerge.State) {s t : NativeDrain.State} {f next : TimedFleet.State}
    {p : Part} {e : NativeDrain.Event} (_ : NativeDrain.Step s f p e t next) : State :=
  drainRunner merge s f

private noncomputable def afterDrain (s : State) {next : NativeDrain.State} {t : TimedFleet.State}
    {p : Part} {event : NativeDrain.Event} (issue : IssueId) (_ : NativeDrain.Step s.native.drain s.fleet p event next t) : State :=
  { s with
    fleet := t
    native := { s.native with
      drain := next
      dutyDrain := ({} : Rules).afterNativeDutyDrain s issue t event
      choice := match event with
        | .transfer .. => s.native.captureChoice s.fleet t
        | _ => s.native.choice }
    gap := s.gap.map fun cursor => { cursor with published := if p = .dispatch then cursor.published + 1 else cursor.published } }

private theorem liftDrain (s : State) {next : NativeDrain.State}
    {t : TimedFleet.State} {p : Part} {event : NativeDrain.Event} {issue : IssueId}
    (unattached : s.modeIssue = none) (scope : event.cutoverIssue = some issue)
    (move : NativeDrain.Step s.native.drain s.fleet p event next t)
    (duties : ({} : Rules).permitsNativeDutyDrain s issue event) :
    Step {} s p (.drain event) (afterDrain s issue move) := by
  cases event <;> exact .drain s scope move (by simp [State.keepsMode, unattached])
    (Or.inr (Or.inr (by simp [unattached]))) duties

/-- The first issue is still draining after the second switches. Both use the
same numeric wait address. The second issue's new obligation keeps deadline 42. -/
theorem twoIssueRunnerDrain (merge : OpaqueMerge.State) :
    ∃ first a b c last : State,
      Step {} first .dispatch (.drain (.fence 0 .a1)) a ∧
      Step {} a .dispatch (.drain (.fence 1 .a1)) b ∧
      Step {} b .dispatch (.drain (.transfer 1 (.wait 42, 7) 8)) c ∧
      Step {} c .dispatch (.drain (.finishSwitch 1 1 .a1)) last ∧
      (last.native.drain.ledger last.fleet 0).phase = .draining .a2 .a1 ∧
      (last.native.drain.rows 0).dispositions (.wait 42, 7) = none ∧
      (last.native.drain.rows 1).dispositions (.wait 42, 7) = some (.transferred (some 42)) ∧
      ∃ owed, last.fleet.fleet.engine.world.dispatch.obligations 8 = some owed ∧
        owed.key.issue = 1 ∧ owed.deadline = 42 := by
  obtain ⟨left, right, transfer, finish, phase, _, untouched, moved, obligation⟩ :=
    NativeDrain.twoIssueInterleave
  let first := beforeDrain merge left
  let a := afterDrain first 0 left
  let b := afterDrain a 1 right
  let c := afterDrain b 1 transfer
  have dutyCovered : ({} : Rules).permitsNativeDutyDrain c 1 (.finishSwitch 1 1 .a1) := by
    refine Or.inr (Or.inr ⟨?_, by intro _ _ missing; cases missing⟩)
    intro duty d present
    cases duty with
    | work id =>
      by_cases same : id = 8
      · subst id
        have inherited : c.native.dutyDrain.cut c.fleet 1 .a2 0 (.work 8) = none :=
          NativeDutyDrain.State.inheritedExcluded (prior := (.wait 42, 7)) rfl rfl rfl
        change c.native.dutyDrain.cut c.fleet 1 .a2 0 (.work 8) = some d at present
        rw [inherited] at present
        cases present
      · have noneThere : NativeDutyDrain.source c.fleet (.work id) = none := by
          change ((put (fun _ => none) 8 (some _)) id).map _ = none
          simp [put, same]
        change ((NativeDutyDrain.eligible c.fleet 1 (.work id)).filter _) = some d at present
        simp [NativeDutyDrain.eligible, noneThere] at present
    | refusal id => cases present
    | parent id => cases present
  exact ⟨_, _, _, _, _, liftDrain first rfl rfl left trivial, liftDrain a rfl rfl right trivial,
    liftDrain b rfl rfl transfer trivial, liftDrain c rfl rfl finish dutyCovered,
    phase, untouched, moved, _, obligation, rfl, rfl⟩

/-- Authorization alone does not end the attempt. The daemon's actual apply
edge terminates it without touching the other issue's running session. -/
theorem pendingRunnerCancellation (merge : OpaqueMerge.State) :
    ∃ first fenced authorized ended : State,
      Step {} first .dispatch (.drain (.fence 0 .a1)) fenced ∧
      Step {} fenced .dispatch (.drain (.authorizeStartCancellation 0 7)) authorized ∧
      Step {} authorized .daemon (.drain (.cancelStart 0 7)) ended ∧
      (∃ ticket, authorized.fleet.pending 7 ticket ∧ ticket.key.issue = 0 ∧
        ended.fleet.fleet.engine.world.daemon.attempts 7 = some ⟨ticket.key, ticket.role, .ended⟩) ∧
      ended.fleet.fleet.engine.world.daemon.attempts 8 = some ⟨⟨1, 0⟩, .architect, .running⟩ := by
  obtain ⟨fence, authorize, cancel, _, _, _, untouched⟩ := NativeDrain.pendingStartCancellationWitness
  obtain ⟨_, _, _, _, ⟨ticket, pending, issue, _, retired⟩, _, _⟩ := cancel.cancelledStartExactly
  let first := beforeDrain merge fence
  let fenced := afterDrain first 0 fence
  let authorized := afterDrain fenced 0 authorize
  exact ⟨_, _, _, _, liftDrain first rfl rfl fence trivial, liftDrain fenced rfl rfl authorize trivial,
    liftDrain authorized rfl rfl cancel trivial, ⟨ticket, pending, issue, retired⟩, untouched⟩

section GrantAddress

open TimedFleet Fleet.AdmissionFixture

private def grantBoot : TimedFleet.State := { fleet := empty }
private def grantCreated : TimedFleet.State := { fleet := created }
private def grantEligible : TimedFleet.State := { fleet := eligible }
private def grantReserved : TimedFleet.State := { fleet := reserved }
private def grantCommitted : TimedFleet.State := { fleet := granted }
private def grantKey : EscalationKey := ⟨0, 0⟩
private def grantIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def grantAttempt : Attempt := ⟨grantKey, .architect, .pending⟩
private def grantTicket : StartClock := ⟨grantKey, .architect, 1⟩
private def grantPending : TimedFleet.State :=
  { grantCommitted with
    fleet := { granted with engine := { granted.engine with world := {
      granted.engine.world with daemon := { granted.engine.world.daemon with
        attempts := put granted.engine.world.daemon.attempts 3 (some grantAttempt) } } } }
    starts := put grantCommitted.starts 3 (some grantTicket) }

private theorem sameIdStart : TimedFleet.Step grantCommitted .daemon (.start grantKey 3) grantPending := by
  obtain ⟨_, reservation, held, exactKey, _, _, _, noWait, committed⟩ := grantWanted
  have admitted : granted.hasAdmittedSlot grantKey := ⟨reservation, held, exactKey, committed⟩
  have noLive : ¬ LiveOrReplacing granted.engine.world grantKey := by
    rintro ⟨_, _, found, _⟩
    cases found
  exact .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ grantKey 3 grantIssue 0 rfl rfl
    (Or.inl rfl) (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, admitted⟩)
    (Nat.le_refl 0) noLive rfl rfl

private def grantSent : TimedFleet.State :=
  { grantPending with
    fleet := { grantPending.fleet with engine := { grantPending.fleet.engine with world := {
      grantPending.fleet.engine.world with daemon := { grantPending.fleet.engine.world.daemon with
        runtimeOutbox := put grantPending.fleet.engine.world.daemon.runtimeOutbox 3 (some grantKey) } } } }
    sent := put grantPending.sent 3 (some ()) }

private theorem sameIdSend : TimedFleet.Step grantPending .daemon (.send 3) grantSent :=
  .send _ _ grantTicket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
    (.sendStart _ 3 grantAttempt grantIssue rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)

private def reserveEdge : TimedFleet.Event := .base (.admission (.reserve 3))
private def grantEdge : TimedFleet.Event := .base (.admission (.reply 3))
private def createdDrain : NativeDrain.State :=
  ({} : NativeDrain.State).afterFleet grantBoot (.base (.engine (.engine (.create 0)))) grantCreated
private def eligibleDrain : NativeDrain.State :=
  createdDrain.afterFleet grantCreated (.base (.admission (.eligibility 0))) grantEligible
private def reservedDrain : NativeDrain.State := eligibleDrain.afterFleet grantEligible reserveEdge grantReserved
private def grantedDrain : NativeDrain.State := reservedDrain.afterFleet grantReserved grantEdge grantCommitted
private def beforeSameIdSend : NativeDrain.State :=
  grantedDrain.afterFleet grantCommitted (.start grantKey 3) grantPending

/-- The ordinary send must be able to queue the first-turn effect at the
number that Dispatch already consumed as an admission grant. -/
private theorem sameIdAddressIsFresh :
    (beforeSameIdSend.rows 0).effects (.executionGrant, 3) = none := rfl

private theorem sendCapture : beforeSameIdSend.permitsFleet grantPending (.send 3) grantSent .original := by
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    by_cases sameAttempt : id = 3
    · subst id
      by_cases sameIssue : i = 0
      · subst i
        have exact := Option.some.inj queued
        subst effect
        exact ⟨rfl, sameIdAddressIsFresh, grantIssue, rfl, by
          exact ⟨by decide, rfl, rfl, rfl, rfl⟩⟩
      · cases row : (beforeSameIdSend.rows i).effects (.start, 3) with
        | none =>
          simp [NativeDrain.captureQueue, NativeDrain.world, grantPending, put, row] at queued
        | some intent =>
          simp [NativeDrain.captureQueue, NativeDrain.world, grantPending, put, row, grantAttempt,
            grantKey, Ne.symm sameIssue] at queued
    · simp [NativeDrain.captureQueue, sameAttempt] at queued
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have exactId : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, Ne.symm same] at recorded
    subst id
    have exactIssue : i = 0 := by
      change decide (0 = i ∧ some grantKey = some grantKey) = true at recorded
      simpa [eq_comm] using recorded
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have exact := Option.some.inj found
    subst effect
    exact ⟨grantIssue, rfl, Or.inl ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩

private def nextCaptured (s : State) (e : TimedFleet.Event) (t : TimedFleet.State) : State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private theorem liftCapture {s : State} {p e t}
    (edge : TimedFleet.Step s.fleet p e t) (free : s.gap = none)
    (unattached : s.modeIssue = none) (permits : Rules.permitsFleetEvent {} s e)
    (sample : Rules.permitsNativeFleet {} s e t) (drain : Rules.permitsDrainFleet {} s e t) :
    Step {} s p (.fleet e) (nextCaptured s e t) :=
  .fleet s (.native edge) (by intro i h; rw [unattached] at h; cases h) free permits (.inl rfl) sample drain

private theorem reserveCapture : eligibleDrain.permitsFleet grantEligible reserveEdge grantReserved .original := by
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    rename_i generation
    change (if decide (3 = id ∧ grantEligible.fleet.grants id = none) &&
        (grantReserved.fleet.grants id).any (fun r => decide (r.key.issue = i)) &&
        ((NativeDrain.world grantEligible).dispatch.issues i).any (fun x => decide (x.modeEpoch = generation)) then
      (NativeDrain.world grantEligible |>.dispatch.issues i).map
        (fun x => (⟨id, .admissionGrant generation, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect))
      else none) = some effect at queued
    by_cases atId : id = 3
    · subst id
      by_cases atIssue : i = 0
      · subst i
        by_cases initial : generation = 0
        · subst generation
          have exact := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, _, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩⟩
        · change (if decide (0 = generation) then _ else none) = some effect at queued
          simp [Ne.symm initial] at queued
      · change (if decide (0 = i) && _ then _ else none) = some effect at queued
        simp [Ne.symm atIssue] at queued
    · simp [Ne.symm atId] at queued
  · rintro i ⟨kind, id⟩ received
    cases kind <;> cases received

private theorem replyCapture : reservedDrain.permitsFleet grantReserved grantEdge grantCommitted .original := by
  refine ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases same : i = 0
    · subst i
      have exact : _ = x := Option.some.inj found
      subst x
      exact ⟨grantIssue, rfl, rfl, rfl⟩
    · change (if i = 0 then _ else none) = some x at found
      simp [same] at found
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ received
    cases kind <;> try cases received
    rename_i generation
    by_cases atId : id = 3
    · subst id
      have atIssue : i = 0 := by
        change (decide (0 = i) && _) = true at received
        exact (of_decide_eq_true (Bool.and_eq_true_iff.mp received).1).symm
      subst i
      have initial : generation = 0 := by
        change decide (0 = generation) = true at received
        exact (of_decide_eq_true received).symm
      subst generation
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have exact := Option.some.inj found
      subst effect
      exact ⟨_, rfl, Or.inl ⟨by decide, rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · simp [NativeDrain.captureCommit, grantEdge, Ne.symm atId] at received

private theorem intentCapture : grantedDrain.permitsFleet grantCommitted (.start grantKey 3) grantPending .original := by
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    change (if decide (3 = id ∧ grantKey.issue = i ∧ grantCommitted.starts id = none) &&
        (grantPending.starts id).any (fun ticket => decide (ticket.key = grantKey)) then
      (NativeDrain.world grantCommitted |>.dispatch.issues i).map
        (fun x => ⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩) else none) = some effect at queued
    by_cases atId : id = 3
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exact := Option.some.inj queued
        subst effect
        exact ⟨rfl, rfl, grantIssue, rfl, ⟨by decide, rfl, rfl, rfl, rfl⟩⟩
      · simp [grantKey, Ne.symm atIssue] at queued
    · simp [Ne.symm atId] at queued
  · rintro i ⟨kind, id⟩ received
    cases kind <;> cases received

def grantLaunchVerdict : EligibilityVerdict :=
  { issue := 0, eligibility := ⟨⟨1, 0⟩, true⟩, source := .other, ordinal := 1 }

/-- The configured launch prefix, from empty boot through the first send.
The final snapshot is at index 6. -/
def grantLaunchState (merge : OpaqueMerge.State) (n : Nat) : State :=
  let boot := drainRunner merge {} grantBoot
  let created := nextCaptured boot (.base (.engine (.engine (.create 0)))) grantCreated
  let verdict := grantLaunchVerdict
  let eligible : State := { created with
    fleet := grantEligible
    native := { created.native.captureFleet created.fleet verdict.event grantEligible with
      blockers := fun i => if i = verdict.issue then verdict.nextBlockers created else created.native.blockers i
      lastVerdict := put created.native.lastVerdict 0 (some 1) } }
  let reserved := nextCaptured eligible reserveEdge grantReserved
  let granted := nextCaptured reserved grantEdge grantCommitted
  let pending := nextCaptured granted (.start grantKey 3) grantPending
  match n with
  | 0 => boot
  | 1 => created
  | 2 => eligible
  | 3 => reserved
  | 4 => granted
  | 5 => pending
  | _ => nextCaptured pending (.send 3) grantSent

def grantLaunchOwner (n : Nat) : Part :=
  match n with
  | 0 | 1 | 3 => .dispatch
  | _ => .daemon

def grantLaunchEvent (n : Nat) : Event :=
  match n with
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility grantLaunchVerdict
  | 2 => .fleet reserveEdge
  | 3 => .fleet grantEdge
  | 4 => .fleet (.start grantKey 3)
  | _ => .fleet (.send 3)

theorem grantLaunchStep (merge : OpaqueMerge.State) (n : Nat) (within : n < 6) :
    Step {} (grantLaunchState merge n) (grantLaunchOwner n) (grantLaunchEvent n)
      (grantLaunchState merge (n + 1)) := by
  let boot := grantLaunchState merge 0
  let created := grantLaunchState merge 1
  let verdict := grantLaunchVerdict
  let eligible := grantLaunchState merge 2
  let reserved := grantLaunchState merge 3
  let granted := grantLaunchState merge 4
  let pending := grantLaunchState merge 5
  have create : TimedFleet.Step grantBoot .dispatch (.base (.engine (.engine (.create 0)))) grantCreated :=
    .base _ _ _ _ createStep trivial trivial
  have announce : TimedFleet.Step grantCreated .dispatch (.base (.admission (.eligibility 0))) grantEligible :=
    .base _ _ _ _ eligibilityStep trivial trivial
  have reserve : TimedFleet.Step grantEligible .daemon reserveEdge grantReserved :=
    .base _ _ _ _ reserveStep trivial trivial
  have grant : TimedFleet.Step grantReserved .dispatch grantEdge grantCommitted :=
    .base _ _ _ _ grantStep trivial trivial
  have createAllowed : Rules.permitsDrainFleet {} boot (.base (.engine (.engine (.create 0)))) grantCreated := by
    refine ⟨fun _ x found => ?_, ?_, ?_⟩
    · cases found
    · rintro _ ⟨kind, _⟩ _ h
      cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h
      cases kind <;> cases h
  have announceAllowed : Rules.permitsDrainFleet {} created (.base (.admission (.eligibility 0))) grantEligible := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ h
      cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h
      cases kind <;> cases h
  have p1 := liftCapture (s := boot) create rfl rfl trivial ⟨trivial, trivial⟩ createAllowed
  have authored : verdict.authorized created := by
    refine ⟨rfl, ?_, _, rfl, rfl, trivial⟩
    change true = true ↔ ∀ b ∈ ([] : List IssueId), _
    simp
  have p2 : Step {} created .dispatch (.eligibility verdict) eligible :=
    .eligibility _ _ authored (.native announce) rfl (Or.inl ⟨id, rfl⟩)
      (by intro _ impossible; cases impossible) announceAllowed
  have p3 := liftCapture (s := eligible) reserve rfl rfl trivial ⟨trivial, trivial⟩ reserveCapture
  have p4 := liftCapture (s := reserved) grant rfl rfl trivial ⟨trivial, trivial⟩ replyCapture
  have p5 := liftCapture (s := granted) sameIdStart rfl rfl trivial
    ⟨trivial, trivial, Rules.permitsEpochZero {} _ _ rfl,
      Or.inl ⟨grantIssue, rfl, rfl, rfl, rfl, rfl⟩⟩ intentCapture
  have sending : Rules.permitsNativeFleet {} pending (.send 3) grantSent := by
    refine ⟨trivial, trivial, ?_⟩
    intro a known
    have exactAttempt : grantAttempt = a := Option.some.inj known
    subst a
    exact ⟨Or.inl ⟨grantIssue, rfl, rfl, Or.inl rfl⟩, Rules.permitsEpochZero {} _ _ rfl⟩
  have p6 := liftCapture (s := pending) sameIdSend rfl rfl (Or.inl rfl) sending sendCapture
  rcases n with _ | _ | _ | _ | _ | _ | n
  · exact p1
  · exact p2
  · exact p3
  · exact p4
  · exact p5
  · exact p6
  · omega

private theorem grantPrefix (merge : OpaqueMerge.State) :
    ∃ pending : State, Path {} (drainRunner merge {} grantBoot) pending ∧
      pending.fleet = grantPending ∧ pending.native.drain = beforeSameIdSend ∧
      pending.native.limits = some {} ∧ pending.native.pendingInput = none ∧
      pending.modeIssue = none ∧ pending.gap = none := by
  refine ⟨grantLaunchState merge 5, ?_, rfl, rfl, rfl, rfl, rfl, rfl⟩
  exact .next (.next (.next (.next (.next .initial
    (grantLaunchStep merge 0 (by decide))) (grantLaunchStep merge 1 (by decide)))
    (grantLaunchStep merge 2 (by decide))) (grantLaunchStep merge 3 (by decide)))
    (grantLaunchStep merge 4 (by decide))

#print axioms grantLaunchStep

/-- Reservation 3 was acknowledged by Dispatch; session 3 is still free to
send. The ordinary daemon step writes the outbox and the first-turn queue
row, without changing the admission receipt. -/
theorem sameNumericGrantAndAttempt (merge : OpaqueMerge.State) :
    ∃ before sent : State,
      Path {} (drainRunner merge {} grantBoot) before ∧
      before.native.limits.isSome = true ∧
      before.fleet.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
      (before.native.drain.rows 0).receipts (.admissionGrant 0, 3) = some 0 ∧
      before.fleet.pending 3 grantTicket ∧ before.fleet.sent 3 = none ∧
      Step {} before .daemon (.fleet (.send 3)) sent ∧
      sent.fleet.fleet.engine.world.daemon.runtimeOutbox 3 = some grantKey ∧
      (sent.native.drain.rows 0).effects (.executionGrant, 3) = some ⟨3, .executionGrant, .a2, 0⟩ ∧
      (sent.native.drain.rows 0).receipts (.admissionGrant 0, 3) = some 0 := by
  obtain ⟨before, earlier, fleet, drain, config, buffered, unattached, free⟩ := grantPrefix merge
  have attempt : TimedFleet.Step before.fleet .daemon (.send 3) grantSent := by rw [fleet]; exact sameIdSend
  have allowed : Rules.permitsDrainFleet {} before (.send 3) grantSent := by
    simpa [Rules.permitsDrainFleet, config, fleet, drain] using sendCapture
  have sample : Rules.permitsNativeFleet {} before (.send 3) grantSent := by
    simp only [Rules.permitsNativeFleet, config, Rules.allowsNormal, buffered]
    refine ⟨trivial, trivial, ?_⟩
    intro a known
    rw [fleet] at known
    have exactAttempt : grantAttempt = a := Option.some.inj known
    subst a
    exact ⟨Or.inl ⟨grantIssue, by rw [fleet]; rfl, rfl, Or.inl rfl⟩, Rules.permitsEpochZero {} _ _ rfl⟩
  have send := liftCapture attempt free unattached (.inl rfl) sample allowed
  refine ⟨before, _, earlier, by rw [config] <;> rfl, by rw [fleet] <;> rfl,
    by rw [drain] <;> rfl, ?_, by rw [fleet] <;> rfl, send, rfl, ?_, ?_⟩
  · rw [fleet]
    exact ⟨rfl, rfl, rfl⟩
  all_goals
    simp only [nextCaptured, NativeState.captureFleet, NativeState.afterFleet, config,
      fleet, drain, Option.isSome_some, ite_true] <;> rfl

private theorem queueOwner {s t : OpaqueModeDrain.State} {p effect}
    (step : OpaqueModeDrain.Step .original s p (.queue effect) t) : p = effect.kind.producer := by
  cases step
  rfl

private theorem commitOwner {s t : OpaqueModeDrain.State} {p effect}
    (step : OpaqueModeDrain.Step .original s p (.commit effect) t) : p = effect.kind.consumer := by
  cases step
  rfl

theorem admissionGrantOwners {s t : OpaqueModeDrain.State} (id epoch : Nat) (mode : OpaqueModeDrain.Mode) :
    ¬ OpaqueModeDrain.Step .original s .dispatch (.queue ⟨id, .admissionGrant epoch, mode, epoch⟩) t ∧
    ¬ OpaqueModeDrain.Step .original s .daemon (.commit ⟨id, .admissionGrant epoch, mode, epoch⟩) t := by
  exact ⟨fun step => (by decide : Part.dispatch ≠ .daemon) (queueOwner step),
    fun step => (by decide : Part.daemon ≠ .dispatch) (commitOwner step)⟩

#print axioms sameNumericGrantAndAttempt
#print axioms admissionGrantOwners

private def handoverIssue : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def handoverReservation : Admission.Reservation := ⟨3, grantKey, handoverIssue.row.basis, .needsGrant⟩

private def handoverBefore (merge : OpaqueMerge.State) : State :=
  let s := grantLaunchState merge 3
  let f := s.fleet.fleet
  let w := f.engine.world
  let d := { w.dispatch with
    issues := put w.dispatch.issues 1 (some handoverIssue)
    rank := put w.dispatch.rank 1 (some 0) }
  { s with fleet := { s.fleet with fleet := { f with
    engine := { f.engine with world := { w with dispatch := d } }
    eligibility := put f.eligibility 1 (some ⟨handoverIssue.row.basis, true⟩) } } }

private noncomputable def handoverFenced (merge : OpaqueMerge.State) : State :=
  let s := handoverBefore merge
  let f := NativeDrain.reflect s.fleet 0 handoverIssue .a2 1
  { s with
    fleet := f
    native := { s.native with
      drain := s.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private noncomputable def handoverSwitched (merge : OpaqueMerge.State) : State :=
  let s := handoverFenced merge
  let ledger := s.native.drain.handoverGrants s.fleet 0 .a1 1
  let f := NativeDrain.reflect s.fleet 0 { handoverIssue with modeEpoch := 1 } .a1 1
  { s with
    fleet := f
    native := { s.native with
      drain := ledger.setControl 0 { phase := .active .a1, epoch := 1 }
      dutyDrain := ({} : Rules).afterNativeDutyDrain s 0 f (.finishSwitch 0 1 .a1) } }

private theorem heldGrantExactly (merge : OpaqueMerge.State) (id : Nat)
    (held : NativeDrain.HeldPendingGrant (handoverFenced merge).fleet 0 id) : id = 3 := by
  obtain ⟨row, rows, exact, _⟩ := held
  change row ∈ [handoverReservation] at rows
  obtain rfl := List.mem_singleton.mp rows
  exact exact.symm

private theorem handoverEligible (merge : OpaqueMerge.State) :
    let s := handoverFenced merge
    s.native.drain.canHandoverGrant s.fleet 0 1 3 := by
  have held : NativeDrain.HeldPendingGrant (handoverFenced merge).fleet 0 3 :=
    ⟨handoverReservation, List.mem_cons_self .., rfl, rfl, rfl, rfl, rfl, _, rfl, rfl, Or.inl rfl⟩
  exact ⟨held, (by intro impossible; cases impossible), rfl, rfl, rfl⟩

private theorem handoverCovers (merge : OpaqueMerge.State) :
    let s := handoverFenced merge
    s.native.drain.coveredAtSwitch s.fleet 0 1 := by
  let s := handoverFenced merge
  refine ⟨?_, ?_⟩
  · intro id held
    rw [heldGrantExactly merge id held]
    exact handoverEligible merge
  · rintro ⟨kind, id⟩ effect saved
    have unique : (kind, id) = (.admissionGrant 0, 3) := by
      cases kind <;> try cases saved
      rename_i generation
      by_cases matching : id = 3 ∧ generation = 0
      · obtain ⟨rfl, rfl⟩ := matching
        rfl
      · let address : NativeDrain.Addr := (.admissionGrant generation, id)
        have empty : NativeDrain.captureQueue eligibleDrain grantEligible grantReserved reserveEdge 0 address = none := by
          change (if decide (3 = id ∧ grantEligible.fleet.grants id = none) &&
              (grantReserved.fleet.grants id).any (fun r => decide (r.key.issue = 0)) &&
              ((NativeDrain.world grantEligible).dispatch.issues 0).any (fun x => decide (x.modeEpoch = generation))
            then _ else none) = none
          by_cases same : id = 3
          · subst id
            have other : generation ≠ 0 := fun equal => matching ⟨rfl, equal⟩
            change (if decide (0 = generation) then _ else none) = none
            simp [Ne.symm other]
          · simp [Ne.symm same]
        change (NativeDrain.captureQueue eligibleDrain grantEligible grantReserved reserveEdge 0 address).orElse
          (fun _ => none) = some effect at saved
        rw [empty] at saved
        cases saved
    exact Or.inr ⟨3, unique, handoverEligible merge⟩

private theorem handoverFences (merge : OpaqueMerge.State) :
    Step {} (handoverBefore merge) .dispatch (.drain (.fence 0 .a1)) (handoverFenced merge) :=
  .drain (handoverBefore merge) rfl (.fence _ _ 0 handoverIssue .a2 .a1 rfl
    (show OpaqueModeDrain.Process.running ≠ .crashed by decide) rfl rfl rfl (by decide))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h)))

private theorem handoverSwitches (merge : OpaqueMerge.State) :
    Step {} (handoverFenced merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (handoverSwitched merge) :=
  .drain (handoverFenced merge) rfl (.finishSwitch _ _ 0 { handoverIssue with modeEpoch := 1 } .a2 .a1 1
    rfl (by intro h; cases h) rfl rfl rfl (handoverCovers merge))
    (by intro _ h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (show ({} : Rules).permitsNativeDutyDrain (handoverFenced merge) 0 (.finishSwitch 0 1 .a1) from
      Or.inr (Or.inr (by
        constructor
        · intro duty _ absent
          cases duty <;> cases absent
        · intro _ _ absent
          cases absent)))

private noncomputable def handoverReplied (merge : OpaqueMerge.State) : State :=
  let s := handoverSwitched merge
  let a := s.fleet.fleet.admission
  let result := a.answer handoverReservation
  let f := s.fleet.fleet.applyAdmission { a with world := result.2, replies := put a.replies 3 (some result.1) }
  nextCaptured s grantEdge (s.fleet.afterBase (.admission (.reply 3)) f)

private theorem handoverReplies (merge : OpaqueMerge.State) :
    Step {} (handoverSwitched merge) .dispatch (.fleet grantEdge) (handoverReplied merge) := by
  let s := handoverSwitched merge
  let t := (handoverReplied merge).fleet
  have actual : TimedFleet.Step s.fleet .dispatch grantEdge t :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ _ handoverReservation rfl rfl rfl) trivial trivial) trivial trivial
  let fenced := handoverFenced merge
  have newStamp : (s.native.drain.rows 0).effects (.admissionGrant 1, 3) =
      some ⟨3, .admissionGrant 1, .a1, 1⟩ :=
    (fenced.native.drain.handoverGrantExactly .a1 (handoverEligible merge)).1
  have capture : ({} : Rules).permitsDrainFleet s grantEdge t := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases same : i = 0
      · subst i
        have equal : _ = x := Option.some.inj found
        subst x
        exact ⟨{ grantIssue with modeEpoch := 1, stepless := false }, rfl, rfl, rfl⟩
      · exact ⟨x, by
          change put ((NativeDrain.world s.fleet).dispatch.issues) 0 _ i = some x
          simpa [put, same] using found, rfl, rfl⟩
    · rintro i ⟨kind, id⟩ effect impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ done
      cases kind <;> try cases done
      rename_i generation
      by_cases h : id = 3
      · subst id
        have scope : i = 0 := by
          change (decide (0 = i) && _) = true at done
          exact (of_decide_eq_true (Bool.and_eq_true_iff.mp done).1).symm
        subst i
        have current : generation = 1 := by
          change decide (1 = generation) = true at done
          exact (of_decide_eq_true done).symm
        subst generation
        refine ⟨?_, fun empty => by rw [newStamp] at empty; cases empty⟩
        intro effect saved
        have equiv := Option.some.inj (newStamp.symm.trans saved)
        subst effect
        have noReceipt := fenced.native.drain.handoverGrantKeepsReceipts fenced.fleet 0 0 .a1 1
        have noDisposition :
            (s.native.drain.rows 0).dispositions (.admissionGrant 1, 3) = none := by
          change ((fenced.native.drain.handoverGrants fenced.fleet 0 .a1 1).rows 0).dispositions
            (.admissionGrant 1, 3) = none
          have old : fenced.native.drain.oldGrantAddr fenced.fleet 0 3 =
              ((.admissionGrant 0, 3) : NativeDrain.Addr) := rfl
          simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, old] <;> rfl
        exact ⟨_, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩,
          (congrFun noReceipt _).trans rfl, noDisposition, trivial⟩
      · simp [NativeDrain.captureCommit, grantEdge, Ne.symm h] at done
  exact liftCapture actual rfl rfl trivial ⟨trivial, trivial⟩ capture

private def retireBeforeRegrant (s : Admission.State) : Admission.State :=
  { s with
    occupied := s.occupied.filter (fun r => r.id != 3)
    world := { s.world with daemon := { s.world.daemon with slots := s.world.daemon.slots.filter (· != 0) } } }

/-- The positive branch replies on the new generation with the same slot.
In the retire-before-regrant control, the queued, higher-ranked competitor
actually reserves the slot that the positive branch never frees. -/
theorem grantHandoverKeepsCapacity (merge : OpaqueMerge.State) :
    let before := handoverBefore merge
    let fenced := handoverFenced merge
    let switched := handoverSwitched merge
    let replied := handoverReplied merge
    Step {} before .dispatch (.drain (.fence 0 .a1)) fenced ∧
    Step {} fenced .dispatch (.drain (.finishSwitch 0 1 .a1)) switched ∧
    switched.fleet.fleet.occupied = before.fleet.fleet.occupied ∧
    switched.fleet.fleet.engine.world.daemon.slots = [0] ∧
    (switched.native.drain.rows 0).dispositions (.admissionGrant 0, 3) = some (.grantHandedOver 1) ∧
    (switched.native.drain.rows 0).effects (.admissionGrant 1, 3) = some ⟨3, .admissionGrant 1, .a1, 1⟩ ∧
    Step {} switched .dispatch (.fleet grantEdge) replied ∧
    replied.fleet.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
    NativeDrain.captureCommit switched.fleet replied.fleet grantEdge 0 (.admissionGrant 0, 3) = false ∧
    (replied.native.drain.rows 0).receipts (.admissionGrant 0, 3) = none ∧
    (replied.native.drain.rows 0).receipts (.admissionGrant 1, 3) = some 1 ∧
    (∀ t, ¬ Admission.Step switched.fleet.fleet.admission .daemon (.reserve 4) t) ∧
    ∃ t, Admission.Step (retireBeforeRegrant switched.fleet.fleet.admission) .daemon (.reserve 4) t ∧
      t.world.daemon.slots = [1] := by
  let fenced := handoverFenced merge
  let switched := handoverSwitched merge
  let gap := retireBeforeRegrant switched.fleet.fleet.admission
  have hand := fenced.native.drain.handoverGrantExactly .a1 (handoverEligible merge)
  refine ⟨handoverFences merge, handoverSwitches merge, rfl, rfl, hand.2.1, hand.1,
    handoverReplies merge, rfl, rfl, ?_, ?_, ?_, ?_⟩
  · change ((switched.native.drain.rows 0).receipts (.admissionGrant 0, 3)) = none
    exact (congrFun (fenced.native.drain.handoverGrantKeepsReceipts fenced.fleet 0 0 .a1 1) _).trans rfl
  · let s := handoverSwitched merge
    change ((s.native.drain.rows 0).effects (.admissionGrant 1, 3)).map OpaqueModeDrain.Effect.epoch = _
    exact congrArg (Option.map OpaqueModeDrain.Effect.epoch) hand.1
  · intro t move
    cases move
    have full : 1 < 1 := by assumption
    omega
  · have candidate : gap.candidate 1 handoverIssue .needsGrant := by
      refine ⟨⟨rfl, rfl, rfl⟩, rfl, ?_⟩
      intro _ h
      cases h
    have first : ∀ j x route, gap.candidate j x route → gap.precedesOrTies 1 .needsGrant j route := by
      intro j x route offered
      by_cases same : j = 1
      · subst j
        have issueEq : handoverIssue = x := Option.some.inj offered.1.1
        subst x
        cases route with
        | needsGrant => exact gap.precedesSelf 1 .needsGrant
        | alreadyWorking =>
          have invalid := offered.2.1
          simp [Admission.Issue.route, handoverIssue, Issue.active] at invalid
      · change (match (some 0 : Option Nat), (put (fun _ => none) 1 (some 0)) j with
          | some rank, some other => _
          | some _, none => True
          | none, some _ => False
          | none, none => _)
        simp [put, same]
    exact ⟨_, .reserve gap 1 4 handoverIssue .needsGrant candidate (by change 0 < 1; decide) rfl first, rfl⟩

private def a1Working : Issue := {
  row := ⟨.in_progress, true, ⟨2, 0⟩⟩
  stepless := false
  modeEpoch := 1 }

private noncomputable def a1StartWritten (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (handoverReplied merge).fleet
  let w := s.fleet.engine.world
  { s with
    fleet := { s.fleet with engine := { s.fleet.engine with world := { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts 3 (some grantAttempt) } } } }
    starts := put s.starts 3 (some grantTicket) }

private theorem a1TimedAuthoring (merge : OpaqueMerge.State) :
    TimedFleet.Step (handoverReplied merge).fleet .daemon (.start grantKey 3) (a1StartWritten merge) := by
  let s := (handoverReplied merge).fleet
  have admitted : s.fleet.hasAdmittedSlot grantKey :=
    ⟨handoverReservation, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
  have noLive : ¬ LiveOrReplacing s.fleet.engine.world grantKey := by
    rintro ⟨_, _, found, _⟩
    cases found
  have noWait : ¬ s.fleet.engine.world.openPersonWait grantKey := by
    rintro ⟨_, _, found, _⟩
    cases found
  exact .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ grantKey 3 a1Working 0 rfl rfl
    (Or.inl rfl) (List.mem_cons_self ..) rfl noWait (Nat.le_refl 0)) trivial ⟨⟨0, rfl⟩, admitted⟩)
    (Nat.le_refl 0) noLive rfl rfl

private theorem a1AuthoringCapture (merge : OpaqueMerge.State) :
    ({} : Rules).permitsDrainFleet (handoverReplied merge) (.start grantKey 3) (a1StartWritten merge) := by
  let s := handoverReplied merge
  let t := a1StartWritten merge
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    change (if decide (3 = id ∧ grantKey.issue = i ∧ s.fleet.starts id = none) &&
        (t.starts id).any (fun ticket => decide (ticket.key = grantKey)) then
      (NativeDrain.world s.fleet |>.dispatch.issues i).map
        (fun x => ⟨id, .start, NativeDrain.issueMode x, x.modeEpoch⟩) else none) = some effect at queued
    by_cases atId : id = 3
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exact := Option.some.inj queued
        subst effect
        refine ⟨rfl, ?_, a1Working, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
        let fenced := handoverFenced merge
        let passed := fenced.native.drain.handoverGrants fenced.fleet 0 .a1 1
        change (passed.rows 0).effects (.start, 3) = none
        simp [passed, NativeDrain.State.handoverGrants, NativeDrain.State.setRows] <;> rfl
      · simp [grantKey, Ne.symm atIssue] at queued
    · simp [Ne.symm atId] at queued
  · rintro i ⟨kind, id⟩ received
    cases kind <;> cases received

/-- Finishing the real switch leaves an active issue and a valid grant, but
the native decider no longer owns its start. -/
theorem nativeAuthoringRejectsA1 (merge : OpaqueMerge.State) (t : State) :
    ¬ Step {} (handoverReplied merge) .daemon (.fleet (.start grantKey 3)) t := by
  intro impossible
  have wrongMode : ¬ nativeDeciderOwns (handoverReplied merge).native.drain (handoverReplied merge).fleet grantKey := by
    rintro ⟨row, found, _, stepless, _⟩
    have exactRow : a1Working = row := Option.some.inj found
    subst row
    cases stepless
  cases impossible <;>
    (obtain ⟨next, guard⟩ : ∃ next, ({} : Rules).permitsNativeFleet (handoverReplied merge)
        (.start grantKey 3) next := ⟨_, by assumption⟩
     rcases guard.2.2.2 with owner | fault
     · exact wrongMode owner
     · cases fault)

/-- The old authoring rule creates an actual pending ticket after A2 hands the
same held reservation to A1; the send guard is too late to prevent this write. -/
theorem oldAuthoringWritesA1Ticket (merge : OpaqueMerge.State) :
    let s := handoverReplied merge
    ∃ t, Step {} (handoverBefore merge) .dispatch (.drain (.fence 0 .a1)) (handoverFenced merge) ∧
      Step {} (handoverFenced merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) (handoverSwitched merge) ∧
      Step {} (handoverSwitched merge) .dispatch (.fleet grantEdge) s ∧
      Step { authorsForeignStart := true } s .daemon (.fleet (.start grantKey 3)) t ∧
      s.fleet.fleet.hasAdmittedSlot grantKey ∧
      (NativeDrain.world s.fleet).dispatch.issues 0 = some a1Working ∧
      t.fleet.pending 3 grantTicket := by
  exact ⟨_, handoverFences merge, handoverSwitches merge, handoverReplies merge,
    .fleet (handoverReplied merge) (.native (a1TimedAuthoring merge)) (by intro i impossible; cases impossible)
      rfl trivial (Or.inl rfl) ⟨trivial, trivial, Rules.permitsEpochZero _ _ _ rfl, Or.inr rfl⟩
      (a1AuthoringCapture merge),
    ⟨handoverReservation, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩, rfl, rfl, rfl, rfl⟩

#print axioms nativeAuthoringRejectsA1
#print axioms oldAuthoringWritesA1Ticket
#print axioms grantHandoverKeepsCapacity

end GrantAddress

namespace AttachedControl

private def baseIssue : Issue := { row := ⟨.in_progress, true, ⟨0, 0⟩⟩ }
private def baseFleet : TimedFleet.State :=
  { fleet := { engine := { world := { dispatch := {
    issues := put (fun _ => none) 0 (some baseIssue) } } } } }
private def base (merge : OpaqueMerge.State) : State :=
  { attachMode baseFleet merge 0 (OpaqueModeDrain.initial .a2) with native := { limits := some {} } }

private noncomputable def mirror (s : State) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) : State :=
  { s with
    fleet := reflectMode s.fleet 0 mode
    mode
    native := { s.native.afterAttachedMode s.fleet 0 mode event with
      dutyDrain := ({} : Rules).afterAttachedDutyDrain s 0 event }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private noncomputable def fenced (merge : OpaqueMerge.State) : State :=
  mirror (base merge) ((base merge).mode.fence .a2 .a1) (.fence .a1)
private noncomputable def crashed (merge : OpaqueMerge.State) : State :=
  mirror (fenced merge) { (fenced merge).mode with process := .crashed } .crash
private noncomputable def booted (merge : OpaqueMerge.State) : State :=
  mirror (crashed merge) { (crashed merge).mode with process := .recovered } .boot
private noncomputable def finished (merge : OpaqueMerge.State) : State :=
  mirror (booted merge) { (booted merge).mode with phase := .active .a1 } (.finishSwitch 1 .a1)

private theorem fenceStep (merge : OpaqueMerge.State) :
    Step {} (base merge) .dispatch (.mode (.fence .a1)) (fenced merge) :=
  .mode (base merge) (.fence (base merge).mode .a2 .a1 (by intro h; cases h) rfl (by decide))
    rfl ⟨_, rfl, rfl, rfl⟩
    ⟨⟨.a2, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem crashStep (merge : OpaqueMerge.State) :
    Step {} (fenced merge) .dispatch (.mode .crash) (crashed merge) :=
  .mode (fenced merge) (.crash (fenced merge).mode (by intro h; cases h))
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem bootStep (merge : OpaqueMerge.State) :
    Step {} (crashed merge) .dispatch (.mode .boot) (booted merge) :=
  .mode _ (.boot _ rfl) rfl ⟨_, rfl, rfl, rfl⟩ ⟨trivial, fun _ => ⟨rfl, rfl, rfl⟩⟩

private theorem finishStep (merge : OpaqueMerge.State) :
    Step {} (booted merge) .dispatch (.mode (.finishSwitch 1 .a1)) (finished merge) := by
  have opaqueCovered : (booted merge).mode.covered := by
    intro _ _ absent
    cases absent
  have nativeCovered : ((booted merge).native.drain.ledger (booted merge).fleet 0).covered := by
    intro _ _ absent
    cases absent
  have noGrant : ∀ id, ¬ NativeDrain.HeldPendingGrant (booted merge).fleet 0 id := by
    rintro _ ⟨_, impossible, _⟩
    cases impossible
  have ready := (booted merge).native.drain.coveredAtSwitchOfNoneHeld _ _ 1 nativeCovered noGrant
  exact .mode (booted merge)
    (.finishSwitch (booted merge).mode .a2 .a1 1 (by intro h; cases h) rfl rfl (Or.inl opaqueCovered)) rfl
    ⟨_, rfl, rfl, rfl⟩ ⟨Or.inl ready, fun _ => ⟨rfl, rfl, rfl⟩⟩
    (Or.inr (Or.inr (by
      constructor
      · intro duty _ absent
        cases duty <;> cases absent
      · intro _ _ absent
        cases absent)))

/-- A checked attached issue can fence, crash, recover, and finish coherently.
The old native-only finish in the middle really can write an active phase:
it is the composed route guard, not the absence of a native move, that refuses it. -/
theorem attachedCutoverHasOnePhaseWriter (merge : OpaqueMerge.State) :
    ∃ initial before down recovered final : State, ∃ ungatedFleet : TimedFleet.State, ∃ ungatedLedger,
      Step {} initial .dispatch (.mode (.fence .a1)) before ∧
      NativeDrain.Step before.native.drain before.fleet .dispatch (.finishSwitch 0 1 .a1)
        ungatedLedger ungatedFleet ∧ before.keepsMode ungatedFleet ∧
      (∀ after, ¬ Step {} before .dispatch (.drain (.finishSwitch 0 1 .a1)) after) ∧
      Step {} before .dispatch (.mode .crash) down ∧
      Step {} down .dispatch (.mode .boot) recovered ∧
      recovered.attachedControlAgrees 0 ∧
      Step {} recovered .dispatch (.mode (.finishSwitch 1 .a1)) final ∧
      final.attachedControlAgrees 0 := by
  let s := fenced merge
  let row := { baseIssue with stepless := false, modeEpoch := 1 }
  have covered : (s.native.drain.ledger s.fleet 0).covered := by
    intro _ _ absent
    cases absent
  let ungatedFleet := NativeDrain.reflect s.fleet 0 row .a1 1
  let ungatedLedger := (s.native.drain.handoverGrants s.fleet 0 .a1 1).setControl 0 { phase := .active .a1, epoch := 1 }
  have native : NativeDrain.Step s.native.drain s.fleet .dispatch (.finishSwitch 0 1 .a1)
      ungatedLedger ungatedFleet :=
    .finishSwitch s.native.drain s.fleet 0 row .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
      (s.native.drain.coveredAtSwitchOfNoneHeld _ _ _ covered (by rintro _ ⟨_, impossible, _⟩; cases impossible))
  have frame : s.keepsMode ungatedFleet := by
    intro i attached
    have same : i = 0 := (Option.some.inj attached).symm
    subst i
    exact ⟨row, rfl, rfl, rfl⟩
  refine ⟨base merge, s, crashed merge, booted merge, finished merge, ungatedFleet, ungatedLedger,
    fenceStep merge, native, frame, ?_, crashStep merge, bootStep merge, ⟨rfl, rfl, rfl⟩,
    finishStep merge, ⟨rfl, rfl, rfl⟩⟩
  intro after illicit
  exact Step.configuredNativeControlUnattached illicit (show s.native.limits = some {} from rfl) rfl rfl rfl

#print axioms attachedCutoverHasOnePhaseWriter

end AttachedControl

namespace AttachedClockControl

private def boot (merge : OpaqueMerge.State) : State :=
  { fleet := { fleet := Fleet.AdmissionFixture.empty }
    merge, mode := OpaqueModeDrain.initial .a2, modeIssue := some 0, native := { limits := some {} } }

private def ticked (s : State) : State :=
  let fleet := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet, native := s.native.captureFleet s.fleet .tick fleet }

private theorem missingClockGuard (merge : OpaqueMerge.State) (event : Event) (clock : event.isFleetTick = true) :
    (boot merge).keepsModeAt event (ticked (boot merge)).fleet := by
  intro i attached
  simp only [clock, ite_true]
  exact Or.inr ⟨rfl, rfl⟩

private theorem clockDrain (merge : OpaqueMerge.State) :
    Rules.permitsDrainFleet {} (boot merge) .tick (ticked (boot merge)).fleet :=
  NativeDrain.permitsBlank .tick (fun _ x found => ⟨x, found, rfl, rfl⟩)

private theorem ticksBeforeCreation (merge : OpaqueMerge.State) :
    Step {} (boot merge) .daemon (.fleet .tick) (ticked (boot merge)) :=
  .fleet _ (.native (.tick _)) (missingClockGuard merge _ rfl) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ (clockDrain merge)

private def tracked (merge : OpaqueMerge.State) : State :=
  { boot merge with gap := some (TimedFleet.GapControls.initial (boot merge).fleet).cursor }

private theorem trackedTicksBeforeCreation (merge : OpaqueMerge.State) :
    Step {} (tracked merge) .daemon (.gap (.fleet .tick)) (ticked (tracked merge)) :=
  .gap (tracked merge) (cursor := (TimedFleet.GapControls.initial (boot merge).fleet).cursor)
    rfl (.native _ (.tick _) (Or.inr rfl) (Or.inl trivial))
    (missingClockGuard merge _ rfl) (Or.inl rfl) ⟨trivial, trivial⟩ (clockDrain merge)

private def createEdge : TimedFleet.Event := .base (.engine (.engine (.create 0)))

private def created (merge : OpaqueMerge.State) : State :=
  let s := ticked (boot merge)
  let fleet := { s.fleet with fleet := Fleet.AdmissionFixture.created }
  { s with fleet, native := s.native.captureFleet s.fleet createEdge fleet }

private theorem createsWithMode (merge : OpaqueMerge.State) :
    Step {} (ticked (boot merge)) .dispatch (.fleet createEdge) (created merge) := by
  let s := ticked (boot merge)
  have actual : TimedFleet.Step s.fleet .dispatch createEdge (created merge).fleet :=
    .base _ _ _ _ Fleet.AdmissionFixture.createStep trivial trivial
  refine .fleet _ (.native actual) ?_ rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ ⟨?_, ?_, ?_⟩
  · intro i attached
    have same : (0 : IssueId) = i := Option.some.inj attached
    subst i
    exact ⟨_, rfl, rfl, rfl⟩
  · intro _ _ missing
    cases missing
  · rintro _ ⟨kind, _⟩ _ impossible
    cases kind <;> cases impossible
  · rintro _ ⟨kind, _⟩ impossible
    cases kind <;> cases impossible

private noncomputable def fenced (merge : OpaqueMerge.State) : State :=
  let s := created merge
  let mode := s.mode.fence .a2 .a1
  { s with
    fleet := reflectMode s.fleet 0 mode
    mode
    native := { s.native.afterAttachedMode s.fleet 0 mode (.fence .a1) with
      dutyDrain := ({} : Rules).afterAttachedDutyDrain s 0 (.fence .a1) } }

private theorem fencesAfterCreation (merge : OpaqueMerge.State) :
    Step {} (created merge) .dispatch (.mode (.fence .a1)) (fenced merge) :=
  .mode (created merge) (.fence _ .a2 .a1 (by intro missing; cases missing) rfl (by decide))
    rfl ⟨_, rfl, rfl, rfl⟩ ⟨⟨.a2, rfl⟩, fun _ => ⟨rfl, rfl, rfl⟩⟩

/-- With the old strict guard the very same clock result was refused. The
clock now advances on both routes before a real creation and attached fence. -/
theorem absentAttachmentClockControl (merge : OpaqueMerge.State) :
    let s := boot merge
    let t := ticked s
    let g := tracked merge
    let u := ticked g
    ¬ s.keepsMode t.fleet ∧ ¬ g.keepsMode u.fleet ∧
    Step {} s .daemon (.fleet .tick) t ∧ Step {} g .daemon (.gap (.fleet .tick)) u ∧
    t.fleet.now = s.fleet.now + 1 ∧ u.fleet.now = g.fleet.now + 1 ∧ u.gap = g.gap ∧
    t.modeIssue = s.modeIssue ∧ t.mode = s.mode ∧ t.native.drain = s.native.drain ∧
    t.fleet.fleet.engine.world.dispatch.issues 0 = none ∧
    Step {} t .dispatch (.fleet createEdge) (created merge) ∧
    observeMode (created merge).fleet 0 (created merge).mode ∧
    Step {} (created merge) .dispatch (.mode (.fence .a1)) (fenced merge) ∧
    (fenced merge).native.drain.control 0 = some ⟨.draining .a2 .a1, 1, .running⟩ := by
  dsimp only
  have old : ¬ (boot merge).keepsMode (ticked (boot merge)).fleet := by
    intro strict
    obtain ⟨_, missing, _, _⟩ := strict 0 rfl
    cases missing
  have oldTracked : ¬ (tracked merge).keepsMode (ticked (tracked merge)).fleet := by
    intro strict
    obtain ⟨_, missing, _, _⟩ := strict 0 rfl
    cases missing
  refine ⟨old, oldTracked, ticksBeforeCreation merge, trackedTicksBeforeCreation merge, rfl, rfl, rfl,
    rfl, rfl, ?_, rfl, createsWithMode merge, ⟨_, rfl, rfl, rfl⟩, fencesAfterCreation merge, rfl⟩
  change ({} : NativeDrain.State).afterFleet _ .tick _ = {}
  exact NativeDrain.captureBlank .tick

#print axioms absentAttachmentClockControl

end AttachedClockControl

end Engine.V7.RuleRunner
