import Engine.Proofs.R12b.ParentFork
import Engine.Proofs.R12b.ReplayHistory
import Engine.Proofs.FairContinuation.Prefix
import Engine.Proofs.R12b.SettledClock
import Engine.Proofs.R12b.PulseTail
import Engine.Proofs.R12b.PrefixSplice
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Proofs.R12b.ParentTrace

open Engine.V6 Contracts TimedFleet ReplayTrace

private def parent : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def child : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def childKey : EscalationKey := ⟨1, 0⟩
private def wait : WaitDeclaration := ⟨7, 3, key, 1, 1⟩
private def stamp : OpaqueModeDrain.Effect := ⟨7, .wait 1, .a2, 0⟩
private def verdict : RuleRunner.EligibilityVerdict :=
  { issue := 1, eligibility := ⟨child.row.basis, true⟩, source := .other, ordinal := 1 }

def duty : ParentDutyKey := ⟨key, childKey, .childOverdue, 0, 0⟩
private def rules (v : ParentCapacityControls.Variant) : Rules := { parent := v }
private def createLabel : TimedFleet.Event := .base (.engine (.engine (.create 1)))
private def declareLabel : TimedFleet.Event := .base (.engine (.engine (.waitDeclared 0)))
private def acceptLabel : TimedFleet.Event := .base (.engine (.engine (.waitAccepted 0)))
private def eligibleLabel : TimedFleet.Event := .base (.engine (.eligibleChild childKey))
private def enqueueLabel : TimedFleet.Event := .base (.engine (.enqueue duty))

private def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def created (merge : OpaqueMerge.State) :=
  let s := configuredArchitect merge
  let dispatch := (world s).dispatch.createIssue 1 (some 0) child.row
  capture s createLabel (withWorld s { (world s) with dispatch })

private def publishedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := created merge
  { s.fleet with fleet := { (fleet s) with eligibility := put (fleet s).eligibility 1 (some verdict.eligibility) } }

private def published (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := created merge
  let t := publishedFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet verdict.event t with
    blockers := fun i => if i = verdict.issue then verdict.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict verdict.issue (some verdict.ordinal) } }

private def declared (merge : OpaqueMerge.State) :=
  let s := published merge
  capture s declareLabel (withWorld s { (world s) with agents := { (world s).agents with
    waitRequests := put (world s).agents.waitRequests 0 (some wait) } })

private def waiting (merge : OpaqueMerge.State) :=
  let s := declared merge
  capture s acceptLabel (withWorld s { (world s) with daemon := { (world s).daemon with
    acceptedWaits := put (world s).daemon.acceptedWaits 0 (some wait)
    clocks := put (world s).daemon.clocks 3 (some 0) } })

private def eligible (merge : OpaqueMerge.State) :=
  let s := waiting merge
  capture s eligibleLabel { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    eligibleSince := put (fleet s).engine.eligibleSince childKey (some 0) } } }

def due (merge : OpaqueMerge.State) :=
  let s := eligible merge
  capture s .tick { s.fleet with now := 1 }

private def queued (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := due merge
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    pending := put (fleet s).engine.pending duty (some ⟨1, 2⟩) } } }

private theorem liftNative (v : ParentCapacityControls.Variant) {s : RuleRunner.State} {p e t}
    (move : TimedFleet.Step s.fleet p e t) (unattached : s.modeIssue = none) (ungapped : s.gap = none)
    (ordinary : v.keeps e) (notice : (rules v).permitsFleetEvent s e)
    (native : (rules v).permitsNativeFleet s e t) (drain : (rules v).permitsDrainFleet s e t) :
    RuleRunner.Step (rules v) s p (.fleet e) (capture s e t) :=
  .fleet _ (.native move) (by intro i h; rw [unattached] at h; cases h) ungapped notice
    ordinary native drain

private theorem createChild (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (configuredArchitect merge) .dispatch (.fleet createLabel) (created merge) := by
  let s := configuredArchitect merge
  let t := (created merge).fleet
  have create : TimedFleet.Step s.fleet .dispatch createLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 1 (some 0) child.row rfl rfl) rfl)
      trivial trivial) trivial trivial
  apply liftNative v create rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, createLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨?_, ?_, ?_⟩
  · intro i x found
    by_cases new : i = 1
    · subst i
      cases found
    · have unchanged : (NativeDrain.world t).dispatch.issues i = (world s).dispatch.issues i := by
        change put (world s).dispatch.issues 1 (some child) i = _
        simp [put, new]
      exact ⟨x, unchanged.trans found, rfl, rfl⟩
  · rintro i ⟨kind, id⟩ effect wrote; cases kind <;> cases wrote
  · rintro i ⟨kind, id⟩ wrote; cases kind <;> cases wrote

private theorem publishChild (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (created merge) .dispatch (.eligibility verdict) (published merge) := by
  let s := created merge
  let t := publishedFleet merge
  have authorization : verdict.authorized s := ⟨rfl,
    ⟨(fun _ => by intro _ impossible; cases impossible), (fun _ => rfl)⟩, child, rfl, rfl, trivial⟩
  have actual : TimedFleet.Step s.fleet .dispatch verdict.event t :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 1 child true rfl) trivial trivial) trivial trivial
  have drain : (rules v).permitsDrainFleet s verdict.event t := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect wrote; cases kind <;> cases wrote
    · rintro i ⟨kind, id⟩ wrote; cases kind <;> cases wrote
  exact .eligibility _ _ authorization (.native actual) rfl (Or.inl ⟨(by intro h; cases h), rfl⟩)
    (by intro _ h; cases h) drain

private theorem declareWait (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (published merge) .agent (.fleet declareLabel) (declared merge) := by
  let s := published merge
  let t := (declared merge).fleet
  have actual : TimedFleet.Step s.fleet .agent declareLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.declareWait _ wait ⟨_, rfl, rfl, rfl⟩) rfl)
      trivial trivial) trivial trivial
  apply liftNative v actual rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, declareLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    rename_i deadline
    by_cases hi : i = 0 <;> by_cases hd : id = 7 <;> by_cases ht : deadline = 1
    · subst i; subst id; subst deadline
      have equal : stamp = effect := Option.some.inj captured
      subst effect
      exact ⟨rfl, rfl, parent, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
    all_goals
      change (if (decide (0 = i ∧ (none : Option WaitDeclaration) ≠ put (fun _ => none) 0 (some wait) i) &&
        ((put (fun _ => none) 0 (some wait) i).any
          (fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = deadline))))
        then _ else none) = some effect at captured
      simp [hi, hd, ht, Ne.symm, put, wait, key] at captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

private theorem acceptWait (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (declared merge) .daemon (.fleet acceptLabel) (waiting merge) := by
  let s := declared merge
  let t := (waiting merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon acceptLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.acceptWait _ wait parent 0 rfl rfl rfl
      (by intro h; cases h)) rfl) trivial trivial) trivial trivial
  apply liftNative v actual rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, acceptLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired
    cases kind <;> try cases fired
    rename_i deadline
    by_cases hi : i = 0 <;> by_cases hd : id = 7 <;> by_cases ht : deadline = 1
    · subst i; subst id; subst deadline
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have equal : stamp = effect := Option.some.inj found
      subst effect
      exact ⟨parent, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    all_goals
      change (decide (0 = i ∧ (none : Option WaitDeclaration) ≠ put (fun _ => none) 0 (some wait) i) &&
        ((put (fun _ => none) 0 (some wait) i).any
          (fun w => decide (w.id = id ∧ w.key.issue = i ∧ w.deadline = deadline)))) = true at fired
      simp [hi, hd, ht, Ne.symm, put, wait, key] at fired

private theorem markEligible (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (waiting merge) .daemon (.fleet eligibleLabel) (eligible merge) := by
  have actual : TimedFleet.Step (waiting merge).fleet .daemon eligibleLabel (eligible merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.eligibleChild _ childKey 0 child rfl rfl rfl rfl rfl) trivial trivial)
      trivial trivial
  apply liftNative v actual rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule, eligibleLabel])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

private theorem waitUntilDue (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (eligible merge) .daemon (.fleet .tick) (due merge) := by
  apply liftNative v (.tick (eligible merge).fleet) rfl rfl
    (by cases v <;> simp [ParentCapacityControls.Variant.keeps, ParentCapacityControls.removedRule])
    trivial ⟨trivial, trivial⟩
  refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired

/-- A configured running architect keeps the sole slot, obtains a real
accepted wait on its own child, and carries the child's eligible age to
the admission deadline. No request or duty is seeded. -/
theorem configuredOneSlotParentWait (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Path (rules v) (configuredArchitect merge) (due merge) ∧
      (fleet (due merge)).engine.capacity = 1 ∧ (fleet (due merge)).occupied.length = 1 ∧
      (world (due merge)).daemon.acceptedWaits 0 = some wait ∧ wait.child = duty.child.issue ∧
      NativeTiming.parentDue {} (due merge).fleet duty ∧ (fleet (due merge)).engine.owed duty = none := by
  have unheld : duty.child.issue ∉ (world (due merge)).daemon.slots := by
    change 1 ∉ [0]
    decide
  have dueNow : NativeTiming.parentDue {} (due merge).fleet duty :=
    ⟨⟨rfl, parent, child, rfl, rfl, rfl, rfl, Or.inl rfl, (fun _ => unheld), rfl⟩,
      ⟨⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩,
      Or.inl rfl, 0, rfl, Nat.le_refl 1⟩
  refine ⟨?_, rfl, rfl, rfl, rfl, dueNow, rfl⟩
  exact .next (.next (.next (.next (.next (.next .initial (createChild merge v)) (publishChild merge v))
    (declareWait merge v)) (acceptWait merge v)) (markEligible merge v)) (waitUntilDue merge v)

/-- Exact native fork from the authored one-slot wait rather than from an
initialized overdue child record. -/
private theorem configuredOneSlotParentEdges (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (due merge) .daemon (.fleet enqueueLabel)
      (parentEnqueueState (due merge) duty (queued merge)) ∧
    RuleRunner.Step (rules .dropsOverdueChildDuty) (due merge) .daemon (.fleet enqueueLabel)
      (parentEnqueueState (due merge) duty (due merge).fleet) ∧
    (queued merge).fleet.engine.pending duty ≠ none := by
  have dueNow := (configuredOneSlotParentWait merge .original).2.2.2.2.2.1
  obtain ⟨_, _, _, _, _, _, _, _, unheld, _⟩ := dueNow.1
  have actual : TimedFleet.Step (due merge).fleet .daemon enqueueLabel (queued merge) :=
    .base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ duty 0 1 1 2 rfl dueNow.1 rfl
      (unheld rfl) (Nat.le_refl 1) (Or.inl rfl) rfl) trivial trivial) trivial trivial
  have envelope : NativeTiming.parentEnvelope (due merge).fleet (queued merge) duty {} := by
    intro entry _ found
    have equal : (⟨1, 2⟩ : ParentDuty) = entry := Option.some.inj found
    subst entry
    exact ⟨dueNow, rfl, rfl⟩
  have drain : Original.permitsDrainFleet (due merge) enqueueLabel (queued merge) := by
    refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured; cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ fired; cases kind <;> cases fired
  exact nativeParentEnqueueExact duty rfl rfl rfl rfl {} rfl actual envelope drain

theorem configuredOneSlotParentFork (merge : OpaqueMerge.State) :
    ∃ good bad,
      RuleRunner.Step Original (due merge) .daemon (.fleet enqueueLabel) good ∧
      RuleRunner.Step (rules .dropsOverdueChildDuty) (due merge) .daemon (.fleet enqueueLabel) bad ∧
      (fleet good).engine.pending duty ≠ none ∧ (fleet bad).engine.pending duty = none := by
  obtain ⟨good, bad, pending⟩ := configuredOneSlotParentEdges merge
  exact ⟨_, _, good, bad, pending, rfl⟩

private def commitLabel : TimedFleet.Event := .base (.engine (.commit duty))

private def owedState (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentEnqueueState (due merge) duty (queued merge)
  capture s commitLabel { s.fleet with fleet := { (fleet s) with engine := {
    (fleet s).engine with owed := put (fleet s).engine.owed duty (some ⟨1, 2⟩) } } }

theorem configuredOneSlotParentRecordsDuty (merge : OpaqueMerge.State) :
    ∃ pending owed,
      RuleRunner.Step Original (due merge) .daemon (.fleet enqueueLabel) pending ∧
      RuleRunner.Step Original pending .dispatch (.fleet commitLabel) owed ∧
      (fleet owed).engine.owed duty = some ⟨1, 2⟩ := by
  let s := parentEnqueueState (due merge) duty (queued merge)
  let t := (owedState merge).fleet
  have current : duty.current (world s) :=
    (configuredOneSlotParentWait merge .original).2.2.2.2.2.1.1
  have commit : TimedFleet.Step s.fleet .dispatch commitLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ duty ⟨1, 2⟩ rfl current rfl rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s commitLabel t := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  exact ⟨s, owedState merge, (configuredOneSlotParentEdges merge).1,
    liftNative .original commit rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ drain, rfl⟩

#print axioms configuredOneSlotParentRecordsDuty

private theorem liftBootFleet (v : ParentCapacityControls.Variant) {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t) (kept : v.keeps e) :
    RuleRunner.Step (rules v) s p (.fleet e) t := by
  cases move with
  | fleet native mode gap guard _ allow drain => exact .fleet _ native mode gap guard kept allow drain
  | admission observed mode gap guard _ allow drain => exact .admission _ observed mode gap guard kept allow drain
  | parent native mode gap guard allow drain =>
    cases native with
    | native actual _ => exact .parent _ (.native actual kept) mode gap guard allow drain
    | observed observed => exact .parent _ (.observed observed) mode gap guard allow drain
    | dropsOverdueChildDuty _ _ fault => cases fault
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem liftBootEligibility (v : ParentCapacityControls.Variant)
    {s t : RuleRunner.State} {verdict : RuleRunner.EligibilityVerdict}
    (edge : RuleRunner.Step Original s .dispatch (.eligibility verdict) t) :
    RuleRunner.Step (rules v) s .dispatch (.eligibility verdict) t := by
  cases edge
  exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption)

private theorem liftBootReady (v : ParentCapacityControls.Variant)
    {s t : RuleRunner.State} {id : SessionId}
    (edge : RuleRunner.Step Original s .daemon (.acceptReady id) t) :
    RuleRunner.Step (rules v) s .daemon (.acceptReady id) t := by
  cases edge
  exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) (by assumption)
    (by assumption) (by assumption) (by assumption) (by assumption)

private def bootSample (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 7 => configuredReady merge
  | 8 => configuredArchitect merge
  | 9 => created merge
  | 10 => published merge
  | 11 => declared merge
  | 12 => waiting merge
  | 13 => eligible merge
  | 14 => due merge
  | n => RuleRunner.grantLaunchState merge n

private def bootOwner : Nat → Part
  | 0 | 1 | 3 | 8 | 9 => .dispatch
  | 10 => .agent
  | _ => .daemon

private def bootEvent (n : Nat) : RuleRunner.Event :=
  match n with
  | 0 | 1 | 2 | 3 | 4 | 5 => RuleRunner.grantLaunchEvent n
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet createLabel
  | 9 => .eligibility verdict
  | 10 => .fleet declareLabel
  | 11 => .fleet acceptLabel
  | 12 => .fleet eligibleLabel
  | _ => .fleet .tick

private theorem keepsBootFleet (v : ParentCapacityControls.Variant) (e : TimedFleet.Event)
    (ordinary : ¬ ParentCapacityControls.removedRule e)
    (notFailure : ¬ ParentCapacityControls.childFailureEnqueue e)
    (notRearm : ParentCapacityControls.Variant.dropsRefusedParentRearm.keeps e) :
    v.keeps e := by
  cases v
  · exact Or.inl rfl
  · exact Or.inr ordinary
  · exact notRearm
  · exact Or.inr notFailure

private theorem bootStep (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) (n : Nat)
    (prior : n < 14) :
    RuleRunner.Step (rules v) (bootSample merge n) (bootOwner n) (bootEvent n) (bootSample merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · exact liftBootFleet v (RuleRunner.grantLaunchStep merge 0 (by decide))
      (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial))
  · exact liftBootEligibility v (RuleRunner.grantLaunchStep merge 1 (by decide))
  · exact liftBootFleet v (RuleRunner.grantLaunchStep merge 2 (by decide))
      (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial))
  · exact liftBootFleet v (RuleRunner.grantLaunchStep merge 3 (by decide))
      (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial))
  · exact liftBootFleet v (RuleRunner.grantLaunchStep merge 4 (by decide))
      (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial))
  · exact liftBootFleet v (RuleRunner.grantLaunchStep merge 5 (by decide))
      (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial))
  · exact .ingress _ _ rfl
  · exact liftBootReady v (configuredArchitectStarts merge).2
  · exact createChild merge v
  · exact publishChild merge v
  · exact declareWait merge v
  · exact acceptWait merge v
  · exact markEligible merge v
  · exact waitUntilDue merge v
  · omega

/-- The common one-slot history includes the actual configured boot and the
entire accepted wait; both parent variants reach the identical due cut. -/
def configuredParentDuePrefix (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    FairContinuation.Prefix (rules v) 14 where
  state := bootSample merge
  sender _ := {}
  owner := bootOwner
  event := bootEvent
  senderEvent _ := none
  valid n prior := by
    refine ⟨bootStep merge v n prior, rfl, ?_⟩
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first | exact Or.inr (Or.inl trivial) | exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩) | omega

theorem configuredParentDuePrefixEnds (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    (configuredParentDuePrefix merge v).state 14 = due merge := rfl

/-- The one-slot comparison's trigger at the actual end of the common history. -/
theorem configuredParentCapacityTrigger {rules : Rules} (merge : OpaqueMerge.State)
    (r : Runner rules) (b : Boundary) (index : Nat) (atCut : r.state index = due merge)
    (admissionLimit : b.admissionLimit duty.child.issue = 1) :
    AtCapacity r b index duty ∧
      ∃ w, (world (r.state index)).daemon.acceptedWaits duty.parent.issue = some w ∧
        w.key = duty.parent ∧ w.child = duty.child.issue := by
  unfold AtCapacity
  rw [atCut]
  have native := (configuredOneSlotParentWait merge .original).2.2.2.2.2.1
  refine ⟨⟨rfl, rfl, rfl, ⟨native.1, native.2.1, native.2.2.1, ?_⟩, rfl⟩, wait, rfl, rfl, rfl⟩
  change ∃ t, (fleet (due merge)).engine.eligibleSince duty.child = some t ∧
    t + b.admissionLimit duty.child.issue ≤ (timed (due merge)).now
  rw [admissionLimit]
  exact ⟨0, rfl, Nat.le_refl 1⟩

private def laterDue (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  Settled.atClock (due merge) (1 + n)

private def laterQueued (merge : OpaqueMerge.State) (n : Nat) : TimedFleet.State :=
  let s := laterDue merge n
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    pending := put (fleet s).engine.pending duty (some ⟨1 + n, 1 + n + 1⟩) } } }

private theorem staysDue (merge : OpaqueMerge.State) (n : Nat) :
    NativeTiming.parentDue {} (laterDue merge n).fleet duty := by
  have dueNow := (configuredOneSlotParentWait merge .original).2.2.2.2.2.1
  exact ⟨dueNow.1, dueNow.2.1, Or.inl rfl, 0, rfl, Nat.le_add_right 1 n⟩

/-- Every later clock sample of the retained one-slot fixture can take the
mutated enqueue. Its fleet leaves the exact parent current and unowed. -/
theorem laterMutantEnqueueOmitsDuty (merge : OpaqueMerge.State) (n : Nat) :
    let s := laterDue merge n
    let next := parentEnqueueState s duty s.fleet
    RuleRunner.Step (rules .dropsOverdueChildDuty) s .daemon (.fleet enqueueLabel) next ∧
      duty.current (world next) ∧ (fleet next).engine.pending duty = none ∧
      (fleet next).engine.owed duty = none := by
  let s := laterDue merge n
  have nowDue := staysDue merge n
  obtain ⟨_, _, _, _, _, _, _, _, unheld, _⟩ := nowDue.1
  have actual : TimedFleet.Step s.fleet .daemon enqueueLabel (laterQueued merge n) :=
    .base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ duty 0 (1 + n) 1 (1 + n + 1)
      rfl nowDue.1 rfl (unheld rfl) (Nat.le_add_right 1 n) (Or.inl rfl) rfl) trivial trivial) trivial trivial
  have envelope : NativeTiming.parentEnvelope s.fleet (laterQueued merge n) duty {} := by
    intro entry _ found
    have equal : (⟨1 + n, 1 + n + 1⟩ : ParentDuty) = entry := Option.some.inj found
    subst entry
    exact ⟨nowDue, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s enqueueLabel (laterQueued merge n) := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  have fork := nativeParentEnqueueExact duty rfl rfl rfl rfl {} rfl actual envelope drain
  exact ⟨fork.2.1, nowDue.1, rfl, rfl⟩

private def choiceDebt : OwedRecord := ⟨key, 0, 1⟩

private theorem noOpenDuty (f : TimedFleet.State)
    (work : ∀ id, (NativeDuties.world f).dispatch.obligations id = none)
    (refusal : ∀ id, f.refusalDuties id = none) (parents : ∀ id, f.fleet.engine.owed id = none) :
    ∀ d, ¬ NativeDuties.Open f key d := by
  intro d openDuty
  cases d with
  | work id =>
    obtain ⟨_, found, _⟩ := openDuty
    rw [work id] at found
    cases found
  | refusal id =>
    obtain ⟨_, found, _⟩ := openDuty
    rw [refusal id] at found
    cases found
  | parent id =>
    obtain ⟨_, _, ⟨_, found⟩, _⟩ := openDuty
    rw [parents id] at found
    cases found

private theorem heldAtChoice (merge : OpaqueMerge.State) :
    (fleet (due merge)).hasAdmittedSlot key :=
  ⟨⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩

private theorem idleAtChoice (merge : OpaqueMerge.State) : NativeChoice.idleScope (due merge).fleet key :=
  ⟨⟨parent, rfl, rfl, Or.inl rfl⟩, heldAtChoice merge, (fun _ _ found => by cases found),
    (fun _ _ found => by cases found), noOpenDuty _ (fun _ => rfl) (fun _ => rfl) (fun _ => rfl)⟩

private theorem choiceSeed (merge : OpaqueMerge.State) : (due merge).native.choice.candidate key 0 := by
  refine Or.inl ⟨?_, idleAtChoice merge⟩
  refine Or.inl ⟨?_, idleAtChoice merge⟩
  refine Or.inl ⟨?_, idleAtChoice merge⟩
  refine Or.inl ⟨?_, idleAtChoice merge⟩
  refine Or.inl ⟨?_, idleAtChoice merge⟩
  change (NativeChoice.State.capture (configuredReady merge).native.choice
    (configuredReady merge).fleet (configuredArchitect merge).fleet).candidate key 0
  refine Or.inr ⟨?_, ?_, ?_, rfl⟩
  · have slot : (fleet (configuredArchitect merge)).hasAdmittedSlot key :=
      ⟨⟨3, key, ⟨1, 0⟩, .needsGrant⟩, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩
    exact ⟨⟨⟨parent, rfl, rfl, Or.inl rfl⟩, slot, (fun _ _ found => by cases found),
      (fun _ _ found => by cases found), noOpenDuty _ (fun _ => rfl) (fun _ => rfl) (fun _ => rfl)⟩,
      3, rfl, rfl⟩
  · rintro ⟨_, attempt, _, found⟩
    by_cases atId : attempt = 3
    · subst attempt; cases found
    · change put (fun _ : SessionId => (none : Option Attempt)) 3
        (some ⟨key, .architect, .pending⟩) attempt = some ⟨key, .architect, .running⟩ at found
      simp [put, atId] at found
  · intro old candidate
    change (RuleRunner.grantLaunchState merge 6).native.choice.candidate key old at candidate
    rcases candidate with ⟨candidate, _⟩ | ⟨⟨_, attempt, _, running⟩, _⟩
    · rcases candidate with ⟨candidate, _⟩ | ⟨⟨_, attempt, _, running⟩, _⟩
      · rcases candidate with ⟨candidate, _⟩ | ⟨⟨_, attempt, _, running⟩, _⟩
        · rcases candidate with ⟨empty, _⟩ | ⟨⟨_, attempt, _, running⟩, _⟩
          · exact empty
          · cases running
        · cases running
      · cases running
    · cases running

private def openedChoice (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := due merge
  { s with fleet := NativeChoice.openOwed s.fleet key 8 0 1
           native := { s.native with choice := s.native.choice.openChoice key 8 } }

/-- A child wait does not disable the unrelated native idle offer. The
mutated history can actually service that offer without paying the child duty. -/
theorem oneSlotOpensIdleChoice (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (due merge) .dispatch (.openChoice key 8) (openedChoice merge) ∧
      (world (openedChoice merge)).dispatch.obligations 8 = some choiceDebt ∧
      duty.current (world (openedChoice merge)) ∧ (fleet (openedChoice merge)).engine.owed duty = none := by
  have current := (configuredOneSlotParentWait merge .original).2.2.2.2.2.1.1
  exact ⟨.openChoice _ key 8 0 {} rfl (choiceSeed merge) (idleAtChoice merge) ⟨rfl, rfl⟩ rfl,
    rfl, current, rfl⟩

#print axioms oneSlotOpensIdleChoice

#print axioms laterMutantEnqueueOmitsDuty

#print axioms configuredParentCapacityTrigger

#print axioms configuredParentDuePrefix
#print axioms configuredParentDuePrefixEnds

#print axioms configuredOneSlotParentWait
#print axioms configuredOneSlotParentFork

private def personAsk : PersonAsk := ⟨key, 0, .issueProgress⟩
private def personStamp : OpaqueModeDrain.Effect := ⟨2, .personAsk, .a2, 0⟩
private def authorPersonLabel : TimedFleet.Event := .base (.engine (.engine (.authorAsk 2 3)))
private def commitPersonLabel : TimedFleet.Event := .base (.engine (.engine (.commitAsk 2)))
private def declarePersonLabel : TimedFleet.Event := .base (.engine (.engine (.declarePersonWait 0 2 3)))
private def registerPersonLabel : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait 0)))

private def personAuthored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := due merge
  capture s authorPersonLabel (withWorld s { (world s) with agents := { (world s).agents with
    personAskIntents := put (world s).agents.personAskIntents 2 (some personAsk) } })

private def personCommitted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := personAuthored merge
  capture s commitPersonLabel (withWorld s { (world s) with dispatch := { (world s).dispatch with
    personAsks := put (world s).dispatch.personAsks 2 (some personAsk) } })

private def personDeclared (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := personCommitted merge
  capture s declarePersonLabel (withWorld s { (world s) with agents := { (world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents 0 (some 2) } })

def parentPersonWaiting (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := personDeclared merge
  capture s registerPersonLabel (withWorld s { (world s) with daemon := { (world s).daemon with
    personWaits := put (world s).daemon.personWaits 0 (some 2) } })

private theorem authorPerson (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (due merge) .agent (.fleet authorPersonLabel) (personAuthored merge) := by
  let s := due merge
  let t := (personAuthored merge).fleet
  have edge : TimedFleet.Step s.fleet .agent authorPersonLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ 2 0 3 personAsk parent rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
      trivial trivial) trivial trivial
  apply liftNative v edge rfl rfl
    (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial)) trivial
    ⟨trivial, personAsk, rfl, ⟨parent, rfl, rfl, Or.inl rfl⟩, heldAtChoice merge,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨parent, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    by_cases hi : i = 0 <;> by_cases hd : id = 2
    · subst i; subst id
      have same : personStamp = effect := Option.some.inj queued
      subst effect
      exact ⟨rfl, rfl, parent, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
    all_goals
      change (if (decide (2 = id ∧ (none : Option PersonAsk) = none) &&
        ((put (fun _ => none) 2 (some personAsk) id).any (fun a => decide (a.key.issue = i))))
        then _ else none) = some effect at queued
      simp [hi, hd, Ne.symm, put, personAsk, key] at queued
  · rintro _ ⟨kind, _⟩ fired; cases kind <;> cases fired

private theorem commitPerson (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (personAuthored merge) .dispatch (.fleet commitPersonLabel) (personCommitted merge) := by
  let s := personAuthored merge
  let t := (personCommitted merge).fleet
  have edge : TimedFleet.Step s.fleet .dispatch commitPersonLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.commitAsk _ 2 personAsk parent rfl rfl rfl rfl) rfl) trivial trivial) trivial trivial
  apply liftNative v edge rfl rfl
    (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial)) trivial ⟨trivial, trivial⟩
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ fired
    cases kind <;> try cases fired
    by_cases hi : i = 0 <;> by_cases hd : id = 2
    · subst i; subst id
      refine ⟨?_, fun _ => rfl⟩
      intro effect stored
      have same : personStamp = effect := Option.some.inj stored
      subst effect
      exact ⟨parent, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    all_goals
      change (decide (2 = id ∧ (none : Option PersonAsk) = none) &&
        ((put (fun _ => none) 2 (some personAsk) id).any (fun a => decide (a.key.issue = i)))) = true at fired
      simp [hi, hd, Ne.symm, put, personAsk, key] at fired

private theorem declarePerson (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (personCommitted merge) .agent (.fleet declarePersonLabel) (personDeclared merge) := by
  let s := personCommitted merge
  let t := (personDeclared merge).fleet
  have edge : TimedFleet.Step s.fleet .agent declarePersonLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ 2 0 3 personAsk parent rfl rfl rfl rfl ⟨rfl, rfl⟩ (List.mem_cons_self ..)) rfl)
      trivial trivial) trivial trivial
  apply liftNative v edge rfl rfl
    (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial)) trivial
    ⟨trivial, personAsk, rfl, rfl, ⟨parent, rfl, rfl, Or.inl rfl⟩, heldAtChoice merge,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨parent, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
  · rintro _ ⟨kind, _⟩ fired; cases kind <;> cases fired

private theorem registerPerson (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Step (rules v) (personDeclared merge) .daemon (.fleet registerPersonLabel) (parentPersonWaiting merge) := by
  let s := personDeclared merge
  let t := (parentPersonWaiting merge).fleet
  have edge : TimedFleet.Step s.fleet .daemon registerPersonLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.acceptPersonWait _ 0 2 rfl rfl) rfl) trivial trivial) trivial trivial
  apply liftNative v edge rfl rfl
    (keepsBootFleet v _ (fun h => h) (fun h => h) (Or.inr trivial)) trivial
    ⟨trivial, 2, personAsk, rfl, rfl, rfl, rfl, ⟨parent, rfl, rfl, Or.inl rfl⟩, heldAtChoice merge⟩
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
  · rintro _ ⟨kind, _⟩ fired; cases kind <;> cases fired

/-- An actual, unanswered person wait can coexist with the overdue child
wait. It disables the competing idle-choice offer, not the child duty. -/
theorem parentCanWaitOnPersonWithoutPayingChild (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) :
    RuleRunner.Path (rules v) (due merge) (parentPersonWaiting merge) ∧
    (world (parentPersonWaiting merge)).openPersonWait key ∧
    ¬ NativeChoice.idleScope (parentPersonWaiting merge).fleet key ∧
    NativeTiming.parentDue {} (parentPersonWaiting merge).fleet duty ∧
    (fleet (parentPersonWaiting merge)).engine.owed duty = none := by
  have dueNow := (configuredOneSlotParentWait merge .original).2.2.2.2.2.1
  refine ⟨.next (.next (.next (.next .initial (authorPerson merge v)) (commitPerson merge v))
      (declarePerson merge v)) (registerPerson merge v),
    ⟨2, personAsk, rfl, rfl, rfl, rfl⟩, ?_, dueNow, rfl⟩
  intro idle
  exact idle.2.2.1 2 personAsk rfl rfl rfl

def personWaitClock (merge : OpaqueMerge.State) (n : Nat) :=
  Settled.atClock (parentPersonWaiting merge) (1 + n)

private theorem parentWaitHasNoWorker (merge : OpaqueMerge.State) (id : Nat) (other : EscalationKey) :
    (world (parentPersonWaiting merge)).daemon.attempts id ≠ some ⟨other, .worker, .running⟩ := by
  intro observed
  by_cases same : id = 3
  · subst id; cases observed
  · change put (put (fun _ : Nat => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
      3 (some ⟨key, .architect, .running⟩) id = some _ at observed
    simp [put, same] at observed

theorem personWaitClockStep (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) (n : Nat) :
    RuleRunner.Step (rules v) (personWaitClock merge n) .daemon (.fleet .tick) (personWaitClock merge (n + 1)) :=
  settledClockStep (rules := rules v) (parentPersonWaiting merge) (1 + n)
    rfl rfl rfl rfl (parentWaitHasNoWorker merge)

private def personWaitQueued (merge : OpaqueMerge.State) (n : Nat) : TimedFleet.State :=
  let s := personWaitClock merge n
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    pending := put (fleet s).engine.pending duty (some ⟨1 + n, 1 + n + 1⟩) } } }

theorem personWaitEnqueueFork (merge : OpaqueMerge.State) (n : Nat) :
    let s := personWaitClock merge n
    RuleRunner.Step Original s .daemon (.fleet enqueueLabel)
      (parentEnqueueState s duty (personWaitQueued merge n)) ∧
    RuleRunner.Step (rules .dropsOverdueChildDuty) s .daemon (.fleet enqueueLabel)
      (parentEnqueueState s duty s.fleet) ∧
    duty.current (world s) ∧ (fleet s).engine.owed duty = none := by
  let s := personWaitClock merge n
  have initial := (parentCanWaitOnPersonWithoutPayingChild merge .original).2.2.2.1
  have nowDue : NativeTiming.parentDue {} s.fleet duty :=
    ⟨initial.1, initial.2.1, Or.inl rfl, 0, rfl, Nat.le_add_right 1 n⟩
  obtain ⟨_, _, _, _, _, _, _, _, unheld, _⟩ := nowDue.1
  have actual : TimedFleet.Step s.fleet .daemon enqueueLabel (personWaitQueued merge n) :=
    .base _ _ _ _ (.engine _ _ _ _ (.overdueChild _ duty 0 (1 + n) 1 (1 + n + 1)
      rfl nowDue.1 rfl (unheld rfl) (Nat.le_add_right 1 n) (Or.inl rfl) rfl) trivial trivial) trivial trivial
  have envelope : NativeTiming.parentEnvelope s.fleet (personWaitQueued merge n) duty {} := by
    intro entry _ found
    have equal : (⟨1 + n, 1 + n + 1⟩ : ParentDuty) = entry := Option.some.inj found
    subst entry
    exact ⟨nowDue, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s enqueueLabel (personWaitQueued merge n) := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  obtain ⟨good, bad, _⟩ := nativeParentEnqueueExact duty rfl rfl rfl rfl {} rfl actual envelope drain
  exact ⟨good, bad, nowDue.1, rfl⟩

private theorem personWaitBlocksAllIdle (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) :
    ¬ NativeChoice.idleScope (personWaitClock merge n).fleet k := by
  intro proposed
  obtain ⟨res, member, belongs, _⟩ := proposed.2.1
  change res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] at member
  have only := List.mem_singleton.mp member
  subst res
  have same : key = k := belongs
  subst k
  exact (parentCanWaitOnPersonWithoutPayingChild merge .original).2.2.1 proposed

private theorem captureKeepsBlockedChoice (choice : NativeChoice.State) (f : TimedFleet.State)
    (idle : ∀ k, ¬ NativeChoice.idleScope f k) (empty : ∀ k n, ¬ choice.candidate k n) :
    choice.capture f f = choice := by
  have candidates : (choice.capture f f).candidate = choice.candidate := by
    funext k n
    apply propext
    constructor
    · rintro (⟨_, scope⟩ | ⟨ready, _⟩)
      · exact (idle k scope).elim
      · exact (idle k ready.1).elim
    · intro earlier; exact (empty k n earlier).elim
  have superseded : (choice.capture f f).superseded = choice.superseded := by
    funext k n
    apply propext
    constructor
    · rintro (earlier | ⟨candidate, _⟩)
      · exact earlier
      · exact (empty k n candidate).elim
    · exact Or.inl
  have rebuilt : ({ choice with
      candidate := (choice.capture f f).candidate
      superseded := (choice.capture f f).superseded } : NativeChoice.State) = choice := by
    rw [candidates, superseded]
  exact rebuilt

set_option maxHeartbeats 1000000 in
/-- On the selected fault, the still-owed enqueue label can be handled at
every clock sample. The run does not advance the child duty by taking it. -/
theorem personWaitMutantEnqueueStutters (merge : OpaqueMerge.State) (n : Nat) :
    let s := personWaitClock merge n
    RuleRunner.Step (rules .dropsOverdueChildDuty) s .daemon (.fleet enqueueLabel) s := by
  let s := personWaitClock merge n
  have choice : s.native.choice.capture s.fleet s.fleet = s.native.choice := by
    apply captureKeepsBlockedChoice _ _ (personWaitBlocksAllIdle merge n)
    intro k stamp candidate
    rcases candidate with ⟨_, idle⟩ | ⟨ready, _⟩
    · exact personWaitBlocksAllIdle merge n k idle
    · exact personWaitBlocksAllIdle merge n k ready.1
  have drain : s.native.drain.afterFleet s.fleet enqueueLabel s.fleet = s.native.drain := by
    apply NativeDrain.afterFleetUnchanged
    rintro i ⟨kind, id⟩
    cases kind <;> exact ⟨rfl, rfl⟩
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  have config : s.native.limits = some {} := rfl
  have pending : s.native.pendingRelease = none := rfl
  have observes : NativeChoice.observesFleet enqueueLabel = true := rfl
  have duties : s.native.duties.captureFleet s.fleet s.fleet enqueueLabel = s.native.duties := rfl
  have frame : s.native.captureFleet s.fleet enqueueLabel s.fleet = s.native := by
    simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet, config,
      Option.isSome, ite_true, drain, meter, pending, observes, Bool.and_true, duties, choice]
    generalize s.native = prior at config pending ⊢
    cases prior
    cases config
    cases pending
    rfl
  have step := (personWaitEnqueueFork merge n).2.1
  change RuleRunner.Step _ s .daemon (.fleet enqueueLabel)
    { s with native := s.native.captureFleet s.fleet enqueueLabel s.fleet } at step
  rw [frame] at step
  exact step

#print axioms personWaitMutantEnqueueStutters

private def personWaitingOwed (merge : OpaqueMerge.State) :=
  let s := parentEnqueueState (personWaitClock merge 0) duty (personWaitQueued merge 0)
  capture s commitLabel { s.fleet with fleet := { (fleet s) with engine := {
    (fleet s).engine with owed := put (fleet s).engine.owed duty (some ⟨1, 2⟩) } } }

theorem personWaitingRecordsChildDuty (merge : OpaqueMerge.State) :
    let pending := parentEnqueueState (personWaitClock merge 0) duty (personWaitQueued merge 0)
    RuleRunner.Step Original (personWaitClock merge 0) .daemon (.fleet enqueueLabel) pending ∧
    RuleRunner.Step Original pending .dispatch (.fleet commitLabel) (personWaitingOwed merge) ∧
    (fleet (personWaitingOwed merge)).engine.owed duty = some ⟨1, 2⟩ := by
  let s := parentEnqueueState (personWaitClock merge 0) duty (personWaitQueued merge 0)
  let t := (personWaitingOwed merge).fleet
  have current : duty.current (world s) := (personWaitEnqueueFork merge 0).2.2.1
  have commit : TimedFleet.Step s.fleet .dispatch commitLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.commitDuty _ duty ⟨1, 2⟩ rfl current rfl rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s commitLabel t := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  exact ⟨(personWaitEnqueueFork merge 0).1,
    liftNative .original commit rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ drain, rfl⟩

private abbrev parentInput : NativeDuties.Duty := .parent duty

private def parentIntake (s : RuleRunner.State) : NativeDuties.State :=
  { s.native.duties with reads := put s.native.duties.reads (parentInput, 3) (some key) }

def personWaitingDelivered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := personWaitingOwed merge
  { s with
    fleet := NativeDuties.deliver s.fleet parentInput 3
    native := s.native.captureDutyInput (parentIntake s) s.native.finalization parentInput 3 s.fleet.now }

set_option maxHeartbeats 1200000 in
private theorem personWaitingReadsParent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (personWaitingOwed merge) .daemon (.dutyInput parentInput 3)
      (personWaitingDelivered merge) := by
  let s := personWaitingOwed merge
  have current : duty.current (world s) := (personWaitEnqueueFork merge 0).2.2.1
  have edge : NativeDuties.Step s.native.duties s.fleet s.native.finalization .daemon
      (.delivery parentInput 3) (parentIntake s) (NativeDuties.deliver s.fleet parentInput 3) s.native.finalization :=
    .delivery _ _ _ _ _ key ⟨rfl, current, ⟨⟨1, 2⟩, rfl⟩, rfl, rfl⟩
      ⟨parent, rfl, rfl, Or.inl rfl⟩ ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
  have reader : s.nativeDutyReader key parentInput 3 :=
    Or.inl ⟨⟨parent, rfl, rfl, rfl, rfl, rfl⟩, Or.inl rfl⟩
  exact RuleRunner.Step.dutyInput (rules := Original) s
    (.deliver edge) (by intro _ h; cases h) (s.intakeOfReader _ _ _ reader)

private theorem captureNoNewReader (s : RuleRunner.NativeState) (d : NativeDuties.Duty)
    (id now : Nat) : s.captureDutyInput s.duties s.finalization d id now = s := by
  cases read : s.duties.reads (d, id) <;> simp only [RuleRunner.NativeState.captureDutyInput,
    read, Option.isNone, Option.isSome, Bool.and_true, Bool.and_false, Bool.false_and, Bool.false_eq_true, ite_false]

set_option maxHeartbeats 1000000 in
private theorem personWaitingIgnoresMissingParent (merge : OpaqueMerge.State) :
    RuleRunner.Step (rules .dropsOverdueChildDuty) (personWaitClock merge 0) .daemon (.dutyInput parentInput 3)
      (personWaitClock merge 0) := by
  let bad := personWaitClock merge 0
  have unavailable : ¬ ∃ next t z, NativeDuties.Step bad.native.duties bad.fleet bad.native.finalization
      .daemon (.delivery parentInput 3) next t z := by
    rintro ⟨next, t, z, offered⟩
    obtain ⟨_, _, _, opened, _⟩ := offered.deliveryExactly
    obtain ⟨_, _, ⟨_, impossible⟩, _, _⟩ := opened
    change (none : Option ParentDuty) = some _ at impossible
    cases impossible
  have ignored := RuleRunner.Step.dutyInput (rules := rules .dropsOverdueChildDuty) bad
    (.ignore _ _ _ parentInput 3 unavailable) (by intro _ h; cases h) (bad.unchangedDutyIntake _ _)
  rw [captureNoNewReader] at ignored
  exact ignored

/-- Both arms admit the same outside delivery. The original records its
parent reader, while a real intake without an offered duty has no effect. -/
theorem personWaitingMatchedParentDelivery (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (personWaitingOwed merge) .daemon (.dutyInput parentInput 3)
      (personWaitingDelivered merge) ∧
    RuleRunner.Step (rules .dropsOverdueChildDuty) (personWaitClock merge 0) .daemon (.dutyInput parentInput 3)
      (personWaitClock merge 0) ∧
    (personWaitingDelivered merge).native.duties.reads (parentInput, 3) = some key :=
  ⟨personWaitingReadsParent merge, personWaitingIgnoresMissingParent merge, rfl⟩

#print axioms personWaitingRecordsChildDuty
#print axioms personWaitingDelivered
#print axioms personWaitingMatchedParentDelivery

open FairContinuation Engine.V7.Contracts.Proofs.R12a2

private def personSuffix (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) : Prefix (rules v) 4 where
  state
    | 0 => due merge
    | 1 => personAuthored merge
    | 2 => personCommitted merge
    | 3 => personDeclared merge
    | _ => parentPersonWaiting merge
  sender _ := {}
  owner
    | 0 | 2 => .agent
    | 1 => .dispatch
    | _ => .daemon
  event
    | 0 => .fleet authorPersonLabel
    | 1 => .fleet commitPersonLabel
    | 2 => .fleet declarePersonLabel
    | _ => .fleet registerPersonLabel
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (authorPerson merge v) trivial
    · exact CloseMail.normalLocalStep (commitPerson merge v) trivial
    · exact CloseMail.normalLocalStep (declarePerson merge v) trivial
    · exact CloseMail.normalLocalStep (registerPerson merge v) trivial
    · omega

def parentPersonPrefix (merge : OpaqueMerge.State) (v : ParentCapacityControls.Variant) : Prefix (rules v) 18 :=
  appendPrefix (configuredParentDuePrefix merge v) (personSuffix merge v)
    (configuredParentDuePrefixEnds merge v).symm rfl

private abbrev parentArm (faulty : Bool) : ParentCapacityControls.Variant :=
  if faulty then .dropsOverdueChildDuty else .original

private def afterParentDelivery (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  if faulty then personWaitClock merge 0 else personWaitingDelivered merge

private def paysAndReads (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules (parentArm faulty)) 3 where
  state
    | 0 => personWaitClock merge 0
    | 1 => if faulty then personWaitClock merge 0 else
        parentEnqueueState (personWaitClock merge 0) duty (personWaitQueued merge 0)
    | 2 => if faulty then personWaitClock merge 0 else personWaitingOwed merge
    | _ => afterParentDelivery merge faulty
  sender _ := {}
  owner
    | 1 => if faulty then .daemon else .dispatch
    | _ => .daemon
  event
    | 0 => .fleet enqueueLabel
    | 1 => .fleet (if faulty then enqueueLabel else commitLabel)
    | _ => .dutyInput parentInput 3
  senderEvent _ := none
  valid n before := by
    rcases n with _ | _ | _ | later
    · cases faulty
      · exact CloseMail.normalLocalStep (personWaitingRecordsChildDuty merge).1 trivial
      · exact CloseMail.normalLocalStep (personWaitMutantEnqueueStutters merge 0) trivial
    · cases faulty
      · exact CloseMail.normalLocalStep (personWaitingRecordsChildDuty merge).2.1 trivial
      · exact CloseMail.normalLocalStep (personWaitMutantEnqueueStutters merge 0) trivial
    · cases faulty
      · exact CloseMail.normalLocalStep (personWaitingMatchedParentDelivery merge).1 trivial
      · exact CloseMail.normalLocalStep (personWaitingMatchedParentDelivery merge).2.1 trivial
    · omega

private def parentGrant : RuleRunner.RequestRef := .grant 3
private def parentGrantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def parentReceived := CloseMail.received {} parentGrant parentGrantReply

private def settlesParentGrant (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (rules (parentArm faulty)) 3 where
  state _ := afterParentDelivery merge faulty
  sender
    | 0 => {}
    | 1 => CloseMail.offered {} parentGrant
    | 2 => CloseMail.arrived {} parentGrant
    | _ => parentReceived
  owner
    | 0 => .dispatch
    | _ => .daemon
  event
    | 0 => .sender (.offer parentGrant)
    | 1 => .sender (.arrive parentGrant)
    | _ => .sender (.receive parentGrant)
  senderEvent
    | 0 => some (.offer parentGrant)
    | 1 => some (.arrive parentGrant)
    | _ => some (.receive parentGrant)
  valid n before := by
    have recorded : RuleRunner.RequestRecorded (afterParentDelivery merge faulty) parentGrant := by
      cases faulty <;> intro h <;> cases h
    have durable : RuleRunner.DurableReply (afterParentDelivery merge faulty) parentGrant = some parentGrantReply := by
      cases faulty <;> rfl
    have quiet : (afterParentDelivery merge faulty).native.pendingInput = none := by cases faulty <;> rfl
    obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := rules (parentArm faulty))
      (fun _ h => by cases h) recorded durable (CloseMail.vacantEmpty parentGrant) quiet
    rcases n with _ | _ | _ | later
    · exact offer
    · exact arrive
    · exact receive
    · omega

private def parentDeliveryPrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (rules (parentArm faulty)) 21 :=
  appendPrefix (parentPersonPrefix merge (parentArm faulty)) (paysAndReads merge faulty) rfl rfl

private def parentGrantPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules (parentArm faulty)) 24 :=
  appendPrefix (parentDeliveryPrefix merge faulty) (settlesParentGrant merge faulty)
    (appendPrefixEnd (parentPersonPrefix merge (parentArm faulty)) (paysAndReads merge faulty) rfl rfl).1.symm
    (appendPrefixEnd (parentPersonPrefix merge (parentArm faulty)) (paysAndReads merge faulty) rfl rfl).2.symm

private theorem parentGrantPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (parentGrantPrefix merge faulty).state 24 = afterParentDelivery merge faulty ∧
    (parentGrantPrefix merge faulty).sender 24 = parentReceived :=
  appendPrefixEnd (parentDeliveryPrefix merge faulty) (settlesParentGrant merge faulty) _ _

private def parentReplyRef : RuleRunner.RequestRef := .parent duty
private def parentReply : RuleRunner.ReplyPayload := .parentCommitted ⟨1, 2⟩

def parentTailMail (faulty : Bool) : RuleRunner.SenderState :=
  if faulty then parentReceived else CloseMail.received parentReceived parentReplyRef parentReply

/-- The original consumes its actual parent-duty reply. No reply is
available on the omission arm, which takes local enqueue attempts instead. -/
private def settlesParentReply (merge : OpaqueMerge.State) (faulty : Bool) :
    Prefix (rules (parentArm faulty)) 3 where
  state _ := afterParentDelivery merge faulty
  sender n := if faulty then parentReceived else
    match n with
    | 0 => parentReceived
    | 1 => CloseMail.offered parentReceived parentReplyRef
    | 2 => CloseMail.arrived parentReceived parentReplyRef
    | _ => parentTailMail false
  owner n := if faulty then .daemon else if n = 0 then .dispatch else .daemon
  event n := if faulty then .fleet enqueueLabel else
    match n with
    | 0 => .sender (.offer parentReplyRef)
    | 1 => .sender (.arrive parentReplyRef)
    | _ => .sender (.receive parentReplyRef)
  senderEvent n := if faulty then none else
    match n with
    | 0 => some (.offer parentReplyRef)
    | 1 => some (.arrive parentReplyRef)
    | _ => some (.receive parentReplyRef)
  valid n before := by
    cases faulty
    · have vacant : CloseMail.vacant parentReceived parentReplyRef :=
        CloseMail.receivedKeepsVacant (by intro h; cases h) (CloseMail.vacantEmpty _)
      obtain ⟨offer, arrive, receive⟩ := CloseMail.exchange (rules := Original)
        (s := personWaitingDelivered merge) (reply := parentReply) (fun _ h => by cases h)
        (by intro h; cases h) rfl vacant rfl
      rcases n with _ | _ | _ | later
      · exact offer
      · exact arrive
      · exact receive
      · omega
    · exact CloseMail.normalLocalStep (personWaitMutantEnqueueStutters merge 0) trivial

def parentMatchedPrefix (merge : OpaqueMerge.State) (faulty : Bool) : Prefix (rules (parentArm faulty)) 27 :=
  appendPrefix (parentGrantPrefix merge faulty) (settlesParentReply merge faulty)
    (parentGrantPrefixEnds merge faulty).1.symm (by cases faulty <;> exact (parentGrantPrefixEnds merge _).2.symm)

theorem parentMatchedPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (parentMatchedPrefix merge faulty).state 27 = afterParentDelivery merge faulty ∧
    (parentMatchedPrefix merge faulty).sender 27 = parentTailMail faulty := by
  have atEnd := appendPrefixEnd (parentGrantPrefix merge faulty) (settlesParentReply merge faulty)
    (parentGrantPrefixEnds merge faulty).1.symm (by cases faulty <;> exact (parentGrantPrefixEnds merge _).2.symm)
  cases faulty <;> exact atEnd

#print axioms parentTailMail
#print axioms parentPersonPrefix
#print axioms parentMatchedPrefix
#print axioms parentMatchedPrefixEnds

def parentWaitMutantTail (merge : OpaqueMerge.State) : Runner (rules .dropsOverdueChildDuty) :=
  pulseTail (parentPersonWaiting merge) (parentTailMail true) 1 (.fleet enqueueLabel)
    (fun n => ⟨personWaitMutantEnqueueStutters merge n, rfl, Or.inr (Or.inl trivial)⟩)
    (fun n => ⟨personWaitClockStep merge .dropsOverdueChildDuty n, rfl, Or.inr (Or.inl trivial)⟩)

def parentWaitOriginalTail (merge : OpaqueMerge.State) : Runner Original where
  state n := atClock (personWaitingDelivered merge) (1 + n)
  sender _ := parentTailMail false
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    exact CloseMail.normalLocalStep (settledClockStep (rules := Original) (personWaitingDelivered merge)
      (1 + n) rfl rfl rfl rfl (parentWaitHasNoWorker merge)) trivial

theorem parentMutantTailRetainsUnpaidDuty (merge : OpaqueMerge.State) (n : Nat) :
    duty.current (world ((parentWaitMutantTail merge).state n)) ∧
      (fleet ((parentWaitMutantTail merge).state n)).engine.owed duty = none :=
  (personWaitEnqueueFork merge (n / 2)).2.2

theorem parentOriginalTailRetainsPaidDuty (merge : OpaqueMerge.State) (n : Nat) :
    (fleet ((parentWaitOriginalTail merge).state n)).engine.owed duty = some ⟨1, 2⟩ ∧
      ((parentWaitOriginalTail merge).state n).native.duties.reads (parentInput, 3) = some key :=
  ⟨rfl, rfl⟩

theorem parentMutantTailRecurrentlyAttemptsEnqueue (merge : OpaqueMerge.State) :
    ∀ n, ∃ m ≥ n, (parentWaitMutantTail merge).owner m = .daemon ∧
      (parentWaitMutantTail merge).event m = .fleet enqueueLabel :=
  pulseTailScheduled (parentPersonWaiting merge) (parentTailMail true) 1 (.fleet enqueueLabel)
    (fun k => ⟨personWaitMutantEnqueueStutters merge k, rfl, Or.inr (Or.inl trivial)⟩)
    (fun k => ⟨personWaitClockStep merge .dropsOverdueChildDuty k, rfl, Or.inr (Or.inl trivial)⟩)

#print axioms parentWaitMutantTail
#print axioms parentWaitOriginalTail
#print axioms parentMutantTailRetainsUnpaidDuty
#print axioms parentOriginalTailRetainsPaidDuty
#print axioms parentMutantTailRecurrentlyAttemptsEnqueue

#print axioms personWaitClock
#print axioms personWaitClockStep
#print axioms personWaitEnqueueFork

#print axioms parentPersonWaiting
#print axioms parentCanWaitOnPersonWithoutPayingChild

private def parentTailPoint (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) : RuleRunner.State :=
  atClock (afterParentDelivery merge faulty) (1 + n)

private theorem parentTailSlotKey {merge faulty n k}
    (held : (fleet (parentTailPoint merge faulty n)).hasAdmittedSlot k) : k = key := by
  obtain ⟨res, member, same, _⟩ := held
  have singleton : res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] := by cases faulty <;> exact member
  have only := List.mem_singleton.mp singleton
  subst res
  exact same.symm

private theorem parentTailPersonWait (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (world (parentTailPoint merge faulty n)).openPersonWait key := by
  cases faulty <;> exact ⟨2, personAsk, rfl, rfl, rfl, rfl⟩

theorem parentTailHasNoIdleOffer (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (k : EscalationKey) :
    ¬ NativeChoice.idleScope (parentTailPoint merge faulty n).fleet k := by
  intro idle
  have same := parentTailSlotKey idle.2.1
  subst k
  obtain ⟨id, ask, registered, committed, keyMatches, _⟩ := parentTailPersonWait merge faulty n
  exact idle.2.2.1 id ask registered committed keyMatches

theorem parentTailHasNoSilentReplacement (merge : OpaqueMerge.State) (faulty : Bool) (n id attempt : Nat)
    {t : RuleRunner.State} :
    ¬ RuleRunner.Step (rules (parentArm faulty)) (parentTailPoint merge faulty n) .daemon
      (.replaceSilent id attempt) t := by
  intro move
  cases move
  obtain ⟨_, recorded⟩ : ∃ owed, (world (parentTailPoint merge faulty n)).dispatch.obligations id = some owed :=
    ⟨_, by assumption⟩
  cases faulty <;> cases recorded

theorem parentTailHasNoUnreadDelivery (merge : OpaqueMerge.State) (faulty : Bool) (n attempt : Nat)
    (which : NativeDuties.Duty) {next fleet finalization} :
    ¬ NativeDuties.Step (parentTailPoint merge faulty n).native.duties (parentTailPoint merge faulty n).fleet
      (parentTailPoint merge faulty n).native.finalization .daemon (.delivery which attempt) next fleet finalization := by
  intro offered
  cases offered
  expose_names
  cases which with
  | work id =>
    obtain ⟨owed, found, _⟩ := openDuty
    cases faulty <;> cases found
  | refusal id =>
    obtain ⟨owed, found, _⟩ := openDuty
    cases faulty <;> cases found
  | parent childDuty =>
    obtain ⟨parentKey, _, ⟨entry, found⟩, _, _⟩ := openDuty
    cases faulty
    · have check : put (fun _ => (none : Option ParentDuty)) duty (some ⟨1, 2⟩) childDuty = some entry := found
      have sameDuty : childDuty = duty := by
        by_cases same : childDuty = duty
        · exact same
        · simp [put, same] at check
      subst childDuty
      rw [← parentKey] at reader
      have authority : some 3 = some attempt := reader.1
      have same := Option.some.inj authority
      subst attempt
      have known := (personWaitingMatchedParentDelivery merge).2.2
      have mismatch : some ReplayTrace.key = none := known.symm.trans fresh.1
      cases mismatch
    · cases found

#print axioms parentTailHasNoIdleOffer
#print axioms parentTailHasNoSilentReplacement
#print axioms parentTailHasNoUnreadDelivery

private theorem parentOriginalTailStarts (merge : OpaqueMerge.State) :
    (parentWaitOriginalTail merge).state 0 = (parentMatchedPrefix merge false).state 27 :=
  (parentMatchedPrefixEnds merge false).1.symm

private theorem parentMutantTailStarts (merge : OpaqueMerge.State) :
    (parentWaitMutantTail merge).state 0 = (parentMatchedPrefix merge true).state 27 :=
  (parentMatchedPrefixEnds merge true).1.symm

def parentOriginalRun (merge : OpaqueMerge.State) : Runner Original :=
  (parentMatchedPrefix merge false).join (parentWaitOriginalTail merge) rfl
    (parentOriginalTailStarts merge) (parentMatchedPrefixEnds merge false).2.symm

def parentMutantRun (merge : OpaqueMerge.State) : Runner (rules .dropsOverdueChildDuty) :=
  (parentMatchedPrefix merge true).join (parentWaitMutantTail merge) rfl
    (parentMutantTailStarts merge) (parentMatchedPrefixEnds merge true).2.symm

private theorem originalRunBefore (merge : OpaqueMerge.State) :
    (∀ n ≤ 27, (parentOriginalRun merge).state n = (parentMatchedPrefix merge false).state n ∧
      (parentOriginalRun merge).sender n = (parentMatchedPrefix merge false).sender n) ∧
    ∀ n < 27, (parentOriginalRun merge).owner n = (parentMatchedPrefix merge false).owner n ∧
      (parentOriginalRun merge).event n = (parentMatchedPrefix merge false).event n ∧
      (parentOriginalRun merge).senderEvent n = (parentMatchedPrefix merge false).senderEvent n :=
  (parentMatchedPrefix merge false).joinBefore (parentWaitOriginalTail merge) rfl
    (parentOriginalTailStarts merge) (parentMatchedPrefixEnds merge false).2.symm

private theorem mutantRunBefore (merge : OpaqueMerge.State) :
    (∀ n ≤ 27, (parentMutantRun merge).state n = (parentMatchedPrefix merge true).state n ∧
      (parentMutantRun merge).sender n = (parentMatchedPrefix merge true).sender n) ∧
    ∀ n < 27, (parentMutantRun merge).owner n = (parentMatchedPrefix merge true).owner n ∧
      (parentMutantRun merge).event n = (parentMatchedPrefix merge true).event n ∧
      (parentMutantRun merge).senderEvent n = (parentMatchedPrefix merge true).senderEvent n :=
  (parentMatchedPrefix merge true).joinBefore (parentWaitMutantTail merge) rfl
    (parentMutantTailStarts merge) (parentMatchedPrefixEnds merge true).2.symm

theorem parentPairBoots (merge : OpaqueMerge.State) : Boots (parentOriginalRun merge) ∧ Boots (parentMutantRun merge) := by
  constructor
  · unfold Boots
    rw [((originalRunBefore merge).1 0 (by decide)).1, ((originalRunBefore merge).1 0 (by decide)).2]
    exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩
  · unfold Boots
    rw [((mutantRunBefore merge).1 0 (by decide)).1, ((mutantRunBefore merge).1 0 (by decide)).2]
    exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

private theorem personWaitingDue (merge : OpaqueMerge.State) (b : Boundary)
    (limit : b.admissionLimit duty.child.issue = 1) : ParentDue (personWaitClock merge 0) b duty := by
  have exactDue := (parentCanWaitOnPersonWithoutPayingChild merge .original).2.2.2.1
  refine ⟨exactDue.1, exactDue.2.1, exactDue.2.2.1, ?_⟩
  change ∃ t, (fleet (personWaitClock merge 0)).engine.eligibleSince duty.child = some t ∧
    t + b.admissionLimit duty.child.issue ≤ (timed (personWaitClock merge 0)).now
  rw [limit]
  exact ⟨0, rfl, Nat.le_refl 1⟩

theorem parentPairAtCapacity (merge : OpaqueMerge.State) (input : InputTrace) :
    AtCapacity (parentOriginalRun merge) (project (parentOriginalRun merge) input) 18 duty ∧
    AtCapacity (parentMutantRun merge) (project (parentMutantRun merge) input) 18 duty := by
  constructor
  · have due := personWaitingDue merge (project (parentOriginalRun merge) input) rfl
    unfold AtCapacity
    rw [((originalRunBefore merge).1 18 (by decide)).1]
    exact ⟨rfl, rfl, rfl, due, rfl⟩
  · have due := personWaitingDue merge (project (parentMutantRun merge) input) rfl
    unfold AtCapacity
    rw [((mutantRunBefore merge).1 18 (by decide)).1]
    exact ⟨rfl, rfl, rfl, due, rfl⟩

theorem parentPairDistinguishesDuty (merge : OpaqueMerge.State) :
    (fleet ((parentOriginalRun merge).state 20)).engine.owed duty = some ⟨1, 2⟩ ∧
    ∀ n ≥ 18, duty.current (world ((parentMutantRun merge).state n)) ∧
      (fleet ((parentMutantRun merge).state n)).engine.owed duty = none := by
  constructor
  · rw [((originalRunBefore merge).1 20 (by decide)).1]
    rfl
  · intro n later
    by_cases earlier : n < 27
    · have observed := ((mutantRunBefore merge).1 n (by omega)).1
      rw [observed]
      have cases : n = 18 ∨ n = 19 ∨ n = 20 ∨ n = 21 ∨ n = 22 ∨ n = 23 ∨ n = 24 ∨ n = 25 ∨ n = 26 := by omega
      rcases cases with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
        exact (personWaitEnqueueFork merge 0).2.2
    · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 27 ≤ n by omega)
      unfold parentMutantRun
      rw [(parentMatchedPrefix merge true).joinStateAtTail (parentWaitMutantTail merge) rfl
        (parentMutantTailStarts merge) (parentMatchedPrefixEnds merge true).2.symm k]
      exact parentMutantTailRetainsUnpaidDuty merge k

#print axioms parentOriginalRun
#print axioms parentMutantRun
#print axioms parentPairBoots
#print axioms parentPairAtCapacity
#print axioms parentPairDistinguishesDuty

private theorem onlyCurrentChildDuty {merge faulty n k clock}
    (cause : k.cause = .childOverdue)
    (current : k.current (world (parentTailPoint merge faulty n)))
    (episode : (fleet (parentTailPoint merge faulty n)).engine.firstOrRearmed k clock) :
    k = duty := by
  obtain ⟨link, parentRow, childRow, parentFound, childFound, parentKey, childCurrent, _, _, generation⟩ := current
  have parentLink : put (put (fun _ : IssueId => (none : Option IssueId)) 0 none) 1 (some 0) k.child.issue =
      some k.parent.issue := by cases faulty <;> exact link
  have childId : k.child.issue = 1 := by
    by_cases atId : k.child.issue = 1
    · exact atId
    · simp [put, atId] at parentLink
  have parentId : k.parent.issue = 0 := by
    rw [childId] at parentLink
    exact (Option.some.inj parentLink).symm
  have p : parentRow = parent := by
    rw [parentId] at parentFound
    have found : some parent = some parentRow := by cases faulty <;> exact parentFound
    exact (Option.some.inj found).symm
  have c : childRow = child := by
    rw [childId] at childFound
    have found : some child = some childRow := by cases faulty <;> exact childFound
    exact (Option.some.inj found).symm
  have zero : k.episode = 0 := by
    rcases episode with first | ⟨_, _, _, previous, _⟩
    · exact first
    · cases faulty <;> cases previous
  subst parentRow childRow
  have sameParent : k.parent = key := by rw [← parentKey, parentId]; rfl
  have sameChild : k.child = childKey := by rw [← childCurrent, childId]; rfl
  have gen : k.linkGeneration = 0 := by cases faulty <;> exact generation
  rcases k with ⟨p, c, role, issueEpisode, linkGeneration⟩
  change p = key at sameParent
  change c = childKey at sameChild
  change role = .childOverdue at cause
  change issueEpisode = 0 at zero
  change linkGeneration = 0 at gen
  subst p c role issueEpisode linkGeneration
  rfl

private theorem parentTailAdmittedLive {merge faulty n k}
    (held : (fleet (parentTailPoint merge faulty n)).hasAdmittedSlot k) :
    LiveOrReplacing (world (parentTailPoint merge faulty n)) k := by
  have same := parentTailSlotKey held
  subst k
  cases faulty <;> exact ⟨3, ⟨key, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩

private theorem parentTailNoPending (merge : OpaqueMerge.State) (faulty : Bool) (n id : Nat) (ticket : StartClock) :
    ¬ (parentTailPoint merge faulty n).fleet.pending id ticket := by
  intro pending
  have attempt := pending.2.2
  by_cases rootAttempt : id = 3
  · subst id
    have running : (world (parentTailPoint merge faulty n)).daemon.attempts 3 =
        some ⟨key, .architect, .running⟩ := by cases faulty <;> rfl
    have same := Option.some.inj (running.symm.trans attempt)
    cases congrArg Attempt.phase same
  · cases faulty <;>
      change put (put (fun _ : Nat => (none : Option Attempt)) 3 (some ⟨key, .architect, .pending⟩))
        3 (some ⟨key, .architect, .running⟩) id = some _ at attempt
    all_goals simp [put, rootAttempt] at attempt

private theorem parentTailNoRelease {merge faulty n res} (held : res ∈ (fleet (parentTailPoint merge faulty n)).occupied)
    (reason : (∃ why, (fleet (parentTailPoint merge faulty n)).grantReplies res.id = some (.refused why)) ∨
      ∃ row, (world (parentTailPoint merge faulty n)).dispatch.issues res.key.issue = some row ∧
        (row.key res.key.issue ≠ res.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
          row.row.status = .icebox ∨ row.row.status = .triage)) : False := by
  have known : res ∈ [⟨3, key, ⟨1, 0⟩, .needsGrant⟩] := by cases faulty <;> exact held
  have exactRes := List.mem_singleton.mp known
  subst res
  rcases reason with ⟨why, denied⟩ | ⟨row, found, ended⟩
  · cases faulty <;> cases denied
  · have found' : some parent = some row := by cases faulty <;> exact found
    have same := Option.some.inj found'
    subst row
    rcases ended with stale | done | stopped | suspended | triage
    · exact stale rfl
    · cases done
    · cases stopped
    · cases suspended
    · cases triage

private def parentPulse (faulty : Bool) (event : RuleRunner.Event) : Prop :=
  faulty = true ∧ event = .fleet enqueueLabel

private theorem parentDaemonBase {merge faulty n action next}
    (step : Fleet.Step (fleet (parentTailPoint merge faulty n)) .daemon action next)
    (guard : (parentTailPoint merge faulty n).fleet.baseGuard action)
    (selected : DaemonHandler (.base action) ∨ ∃ id req, action = .work (.enqueue id req)) :
    parentPulse faulty (.fleet (.base action)) := by
  rcases selected with handler | ⟨_, _, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        have free := (by assumption : (fleet (parentTailPoint merge faulty n)).occupied.length <
          (fleet (parentTailPoint merge faulty n)).engine.capacity)
        cases faulty <;> exact (Nat.lt_irrefl 1 free).elim
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact (parentTailNoRelease (by assumption) (by assumption)).elim
    case engine event =>
      cases event <;> try cases handler
      case enqueue pkey =>
        cases step
        cases ‹V7.Step _ _ _ _›
        case overdueChild =>
          expose_names
          have same := onlyCurrentChildDuty (merge := merge) (faulty := faulty) (n := n) cause current episode
          subst pkey
          cases faulty
          · cases new
          · exact ⟨rfl, rfl⟩
        case reportRepeatedFailure =>
          expose_names
          cases faulty <;> cases recorded
      case engine e =>
        cases e <;> try cases handler
        case wakePersonWait issue =>
          obtain ⟨id, ask, row, registration, answer, _⟩ := guard
          cases faulty <;> cases answer
        case nudgeArchitect id =>
          cases step
          cases ‹V7.Step _ _ _ _›
          cases ‹Move _ _ _ _›
          expose_names
          cases faulty <;> cases recorded
  · cases step
    cases ‹WorkStep _ _ _ _›
    expose_names
    cases ‹DispatchDuty› with
    | deliver id => obtain ⟨_, _, found, _⟩ := ready; cases faulty <;> cases found
    | commit id decision => obtain ⟨_, _, _, found, _⟩ := ready; cases faulty <;> cases found

private def parentDaemonTimed : TimedFleet.Event → Prop
  | .start .. => True
  | .base action => DaemonHandler (.base action) ∨ ∃ id req, action = .work (.enqueue id req)
  | event => DaemonHandler event

private theorem parentTimedOffer {merge faulty n e t}
    (move : TimedFleet.Step (parentTailPoint merge faulty n).fleet .daemon e t)
    (selected : parentDaemonTimed e) : parentPulse faulty (.fleet e) := by
  cases move
  case base => exact parentDaemonBase (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    have held := (‹_ ∧ (fleet (parentTailPoint merge faulty n)).hasAdmittedSlot _›).2
    exact (unique (parentTailAdmittedLive held)).elim
  case worker =>
    expose_names
    cases move
    have worker := (‹V7.Step _ _ _ _›).workerIntentStampsTurn
    obtain ⟨_, _, _, _, committed, _, _, _⟩ := worker
    cases faulty <;> cases committed
  case send => exact (parentTailNoPending _ _ _ _ _ (by assumption)).elim
  case timeout => exact (parentTailNoPending _ _ _ _ _ (by assumption)).elim
  case retire => exact (parentTailNoPending _ _ _ _ _ (by assumption)).elim
  case finishRelease =>
    obtain ⟨_, actor⟩ : ∃ who, (parentTailPoint merge faulty n).fleet.releaseActor = some who :=
      ⟨_, by assumption⟩
    cases faulty <;> cases actor
  all_goals cases selected

private theorem parentTimedIsSelected {e : TimedFleet.Event} (h : DaemonHandler e) : parentDaemonTimed e := by
  cases e <;> first | exact h | exact Or.inl h | trivial

private theorem parentOwnsTimedOffer {merge faulty n event t e}
    (move : RuleRunner.Step (rules (parentArm faulty)) (parentTailPoint merge faulty n) .daemon event t)
    (timed : timedEvent event = some e) (selected : parentDaemonTimed e) : parentPulse faulty event := by
  cases move <;> try simp [timedEvent, RuleRunner.Event.capturedFleet] at timed
  case fleet =>
    subst e
    exact parentTimedOffer (Audit.originalStep (by assumption)) selected
  case admission =>
    subst e
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact parentTimedOffer (by assumption) selected
      | contradiction
  case parent =>
    subst e
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact parentTimedOffer (by assumption) selected
      | exact ⟨by cases faulty <;> first | rfl | contradiction, rfl⟩
      | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (parentTailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case dropChildFailureDuty => cases faulty <;> cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case gapDropChildFailureDuty =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (parentTailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case acceptReady => subst e; exact False.elim selected
  case recoverReady => subst e; exact False.elim selected
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try simp at timed
    subst e
    exact False.elim selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at timed
    all_goals try (cases ‹NativeDuties.Duty› <;>
      dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at timed)
    all_goals try contradiction
    all_goals try subst e
    all_goals first | exact False.elim selected |
      exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, _, h⟩; cases h))

#print axioms parentOwnsTimedOffer

#print axioms parentDaemonBase

def parentRun (merge : OpaqueMerge.State) (faulty : Bool) : Runner (rules (parentArm faulty)) :=
  match faulty with
  | false => parentOriginalRun merge
  | true => parentMutantRun merge

theorem parentRunBefore (merge : OpaqueMerge.State) (faulty : Bool) :
    (∀ n ≤ 27, (parentRun merge faulty).state n = (parentMatchedPrefix merge faulty).state n ∧
      (parentRun merge faulty).sender n = (parentMatchedPrefix merge faulty).sender n) ∧
    ∀ n < 27, (parentRun merge faulty).owner n = (parentMatchedPrefix merge faulty).owner n ∧
      (parentRun merge faulty).event n = (parentMatchedPrefix merge faulty).event n ∧
      (parentRun merge faulty).senderEvent n = (parentMatchedPrefix merge faulty).senderEvent n := by
  cases faulty
  · exact originalRunBefore merge
  · exact mutantRunBefore merge

def parentAfterPrefixEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  if faulty && decide (n % 2 = 0) then .fleet enqueueLabel else .fleet .tick

theorem parentRunAfter (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    (parentRun merge faulty).owner (27 + n) = .daemon ∧
    (parentRun merge faulty).event (27 + n) = parentAfterPrefixEvent faulty n ∧
    (parentRun merge faulty).senderEvent (27 + n) = none := by
  cases faulty
  · let p := parentMatchedPrefix merge false
    let t := parentWaitOriginalTail merge
    have start := parentOriginalTailStarts merge
    have mail := (parentMatchedPrefixEnds merge false).2.symm
    exact ⟨(p.joinOwnerAtTail t rfl start mail n).trans rfl,
      (p.joinEventAtTail t rfl start mail n).trans rfl, p.joinSenderEventAtTail t rfl start mail n⟩
  · let p := parentMatchedPrefix merge true
    let t := parentWaitMutantTail merge
    have start := parentMutantTailStarts merge
    have mail := (parentMatchedPrefixEnds merge true).2.symm
    exact ⟨(p.joinOwnerAtTail t rfl start mail n).trans (by change (if n % 2 = 0 then Part.daemon else .daemon) = _; split <;> rfl),
      (p.joinEventAtTail t rfl start mail n).trans (by
        change (if n % 2 = 0 then .fleet enqueueLabel else .fleet .tick) = parentAfterPrefixEvent true n
        by_cases pulse : n % 2 = 0 <;> simp [parentAfterPrefixEvent, pulse]),
      p.joinSenderEventAtTail t rfl start mail n⟩

#print axioms parentRun
#print axioms parentRunBefore
#print axioms parentAfterPrefixEvent
#print axioms parentRunAfter

theorem parentCutRunsMatch (merge : OpaqueMerge.State) :
    (∀ n ≤ 18, (parentOriginalRun merge).state n = (parentMutantRun merge).state n ∧
      (parentOriginalRun merge).sender n = (parentMutantRun merge).sender n) ∧
    ∀ n < 18, (parentOriginalRun merge).owner n = (parentMutantRun merge).owner n ∧
      (parentOriginalRun merge).event n = (parentMutantRun merge).event n ∧
      (parentOriginalRun merge).senderEvent n = (parentMutantRun merge).senderEvent n := by
  constructor
  · intro n before
    have a := (originalRunBefore merge).1 n (by omega)
    have b := (mutantRunBefore merge).1 n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first | exact ⟨a.1.trans b.1.symm, a.2.trans b.2.symm⟩ | omega
  · intro n before
    have a := (originalRunBefore merge).2 n (by omega)
    have b := (mutantRunBefore merge).2 n (by omega)
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later <;>
      first | exact ⟨a.1.trans b.1.symm, a.2.1.trans b.2.1.symm, a.2.2.trans b.2.2.symm⟩ | omega

theorem parentCutAcceptedChild (merge : OpaqueMerge.State) (faulty : Bool) :
    ∃ accepted, (world ((parentRun merge faulty).state 18)).daemon.acceptedWaits duty.parent.issue = some accepted ∧
      accepted.key = duty.parent ∧ accepted.child = duty.child.issue := by
  rw [((parentRunBefore merge faulty).1 18 (by decide)).1]
  cases faulty <;> exact ⟨wait, rfl, rfl, rfl⟩

#print axioms parentCutRunsMatch
#print axioms parentCutAcceptedChild

private theorem onlyParentTailPending {merge faulty n k clock}
    (sent : (fleet (parentTailPoint merge faulty n)).engine.pending k = some clock) :
    faulty = false ∧ k = duty := by
  cases faulty
  · refine ⟨rfl, ?_⟩
    by_cases same : k = duty
    · exact same
    · change put (fun _ => (none : Option ParentDuty)) duty (some ⟨1, 2⟩) k = some clock at sent
      simp [put, same] at sent
  · cases sent

private theorem onlyParentTailOwed {merge faulty n k clock}
    (sent : (fleet (parentTailPoint merge faulty n)).engine.owed k = some clock) :
    faulty = false ∧ k = duty := by
  cases faulty
  · refine ⟨rfl, ?_⟩
    by_cases same : k = duty
    · exact same
    · change put (fun _ => (none : Option ParentDuty)) duty (some ⟨1, 2⟩) k = some clock at sent
      simp [put, same] at sent
  · cases sent

private theorem parentTailGrantAnswered {merge faulty n id res}
    (sent : (fleet (parentTailPoint merge faulty n)).grants id = some res) :
    (fleet (parentTailPoint merge faulty n)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id; cases faulty <;> intro missing <;> cases missing
  · cases faulty <;> change put (fun _ => (none : Option Admission.Reservation)) 3
      (some ⟨3, key, ⟨1, 0⟩, .needsGrant⟩) id = some res at sent
    all_goals simp [put, same] at sent

private theorem parentDispatchBase {merge faulty n action next}
    (step : Fleet.Step (fleet (parentTailPoint merge faulty n)) .dispatch action next)
    (selected : DispatchHandler (.base action) ∨
      ∃ id, action = .engine (.engine (.commitAsk id))) : False := by
  rcases selected with handler | ⟨id, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      cases step
      cases ‹Admission.Step _ _ _ _›
      exact parentTailGrantAnswered (by assumption) (by assumption)
    case work event =>
      cases event <;> try cases handler
      cases step
      cases ‹WorkStep _ _ _ _› <;> expose_names <;> cases faulty <;> cases sent
    case terminal event =>
      cases event <;> try cases handler
      cases step
      cases ‹TerminalStep _ _ _ _› <;> expose_names <;> cases faulty <;> cases sent
    case engine event =>
      cases event <;> try cases handler
      all_goals cases step
      all_goals cases ‹V7.Step _ _ _ _›
      case commitDuty =>
        expose_names
        obtain ⟨rfl, rfl⟩ := onlyParentTailPending sent
        cases fresh
      case refuseStaleDuty =>
        expose_names
        obtain ⟨rfl, rfl⟩ := onlyParentTailPending sent
        exact stale (personWaitEnqueueFork merge n).2.2.1
      case cancelParentChoice =>
        expose_names
        obtain ⟨clock, found⟩ := Option.isSome_iff_exists.mp received
        obtain ⟨rfl, rfl⟩ := onlyParentTailOwed found
        exact stale (personWaitEnqueueFork merge n).2.2.1
      all_goals expose_names
      all_goals first
        | (cases faulty <;> cases refused)
        | (cases faulty <;> cases sent)
        | (cases faulty <;> cases decided)
  · cases step
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    by_cases same : id = 2
    · subst id; cases faulty <;> cases fresh
    · cases faulty <;> change put (fun _ => (none : Option PersonAsk)) 2 (some personAsk) id = some ask at authored
      all_goals simp [put, same] at authored

#print axioms parentDispatchBase

private theorem parentTailActiveLedger (merge : OpaqueMerge.State) (faulty : Bool) (n i : Nat) :
    ∃ mode, ((parentTailPoint merge faulty n).native.drain.ledger
      (parentTailPoint merge faulty n).fleet i).phase = .active mode := by
  let s := parentTailPoint merge faulty n
  change ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨_, rfl⟩

private theorem parentTailNoDrain {merge faulty n i old target}
    (draining : ((parentTailPoint merge faulty n).native.drain.ledger
      (parentTailPoint merge faulty n).fleet i).phase = .draining old target) : False := by
  obtain ⟨mode, active⟩ := parentTailActiveLedger merge faulty n i
  cases active.symm.trans draining

private theorem parentTailScopedQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (e : RuleRunner.Event) :
    ¬ scopedDispatchSelected (parentTailPoint merge faulty n) e := by
  rintro (⟨i, epoch, addr, source, ⟨a, b, phase⟩, _⟩ | ⟨i, epoch, source, attached, _⟩ |
    ⟨i, epoch, dutyId, disp, _, record⟩ | ⟨id, decision, rejected, _⟩ |
    ⟨i, attempt, source, successor, _, cancellation⟩)
  · exact parentTailNoDrain phase
  · cases faulty <;> cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := record
    exact parentTailNoDrain phase
  · obtain ⟨_, _, known, _⟩ := rejected.1
    cases faulty <;> cases known
  · obtain ⟨_, ⟨a, b, phase⟩⟩ := cancellation.1
    exact parentTailNoDrain phase

private theorem parentTailRecordedReply {merge faulty n req}
    (nonWork : ∀ id, req ≠ .work id)
    (recorded : RuleRunner.RequestRecorded (parentTailPoint merge faulty n) req) :
    (parentTailMail faulty).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | grant id =>
    by_cases same : id = 3
    · subst id; cases faulty <;> intro missing <;> cases missing
    · have noRecord : (fleet (parentTailPoint merge faulty n)).grants id = none := by
        cases faulty <;> change put (fun _ => (none : Option Admission.Reservation)) 3 (some _) id = none <;>
          simp [put, same]
      exact (recorded noRecord).elim
  | terminal id => cases faulty <;> exact (recorded rfl).elim
  | parent childDuty =>
    cases faulty
    · by_cases same : childDuty = duty
      · subst childDuty; intro missing; cases missing
      · have noRecord : (fleet (parentTailPoint merge false n)).engine.pending childDuty = none := by
          change put (fun _ => (none : Option ParentDuty)) duty (some ⟨1, 2⟩) childDuty = none
          simp [put, same]
        exact (recorded noRecord).elim
    · exact (recorded rfl).elim

private theorem parentTailSenderQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {p action next} (step : RuleRunner.SenderStep (parentTailPoint merge faulty n) (parentTailMail faulty) p action next) :
    ¬ senderSelected action := by
  intro selected
  cases step <;> try cases selected
  case offer => exact parentTailRecordedReply (by assumption) (by assumption) (by assumption)
  case receive => exact parentTailRecordedReply (by assumption) (by assumption) (by assumption)
  case retry => exact parentTailRecordedReply (by assumption) (by assumption) (by assumption)
  case arrive =>
    expose_names
    have empty : (parentTailMail faulty).offered req = none := by
      by_cases parentId : req = parentReplyRef <;> by_cases grantId : req = parentGrant <;>
        cases faulty <;> simp [parentTailMail, parentReceived, CloseMail.received, put,
          CloseMail.arrived, CloseMail.offered, parentId, grantId]
    cases empty.symm.trans offered

#print axioms parentTailScopedQuiet
#print axioms parentTailSenderQuiet

private theorem parentTailRunningArchitect {merge faulty n id a}
    (found : (world (parentTailPoint merge faulty n)).daemon.attempts id = some a) :
    id = 3 ∧ a = ⟨key, .architect, .running⟩ := by
  by_cases same : id = 3
  · subst id
    cases faulty <;> exact ⟨rfl, (Option.some.inj found).symm⟩
  · cases faulty <;> change put (put (fun _ : Nat => (none : Option Attempt)) 3
      (some ⟨key, .architect, .pending⟩)) 3 (some ⟨key, .architect, .running⟩) id = some a at found
    all_goals simp [put, same] at found

private theorem parentTailNoRetirement {merge faulty n id a row}
    (found : (world (parentTailPoint merge faulty n)).daemon.attempts id = some a)
    (current : (world (parentTailPoint merge faulty n)).dispatch.issues a.key.issue = some row)
    (stale : a.key.epoch < row.row.basis.epoch ∨ (parentTailPoint merge faulty n).staleNativeIncumbent id a) :
    False := by
  obtain ⟨sameId, rfl⟩ := parentTailRunningArchitect found
  subst id
  have sameRow : parent = row := by cases faulty <;> exact Option.some.inj current
  subst row
  rcases stale with older | native
  · exact Nat.lt_irrefl 0 older
  · obtain ⟨_, _, _, ticket, epoch, _, _, _, stamp, below⟩ := native
    have exactEpoch : epoch = 0 := by
      cases faulty <;> exact congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj stamp).symm
    subst epoch
    cases faulty <;> exact Nat.lt_irrefl 0 below

private theorem parentDaemonQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {e next} (step : RuleRunner.Step (rules (parentArm faulty)) (parentTailPoint merge faulty n) .daemon e next)
    (selected : daemonSelected e) : parentPulse faulty e := by
  rcases selected with ⟨timed, label, handler⟩ | ⟨k, id, label⟩ | ⟨id, request, label⟩ | localEvent
  · exact parentOwnsTimedOffer step label (parentTimedIsSelected handler)
  · exact parentOwnsTimedOffer step label trivial
  · exact parentOwnsTimedOffer step label (Or.inr ⟨id, request, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case gap event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (parentTailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases found
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (parentTailPoint merge faulty n).request = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases found
  case queueExpired => cases step; exact (parentTailNoPending _ _ _ _ _ (by assumption)).elim
  case workerClock event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals obtain ⟨id, worker, found⟩ : ∃ id worker,
      (world (parentTailPoint merge faulty n)).daemon.attempts id = some ⟨worker, .worker, .running⟩ := ⟨_, _, by assumption⟩
    all_goals have impossible := (parentTailRunningArchitect found).2
    all_goals cases impossible
  case replaceSilent => exact (parentTailHasNoSilentReplacement merge faulty n _ _ step).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
    exact (parentTailNoDrain (merge := merge) (faulty := faulty) (n := n) phase).elim
  case retireOlder => cases step; exact (parentTailNoRetirement (by assumption) (by assumption) (by assumption)).elim
  case recoverReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (parentTailPoint merge faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case retireReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (parentTailPoint merge faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case applyCarriedWorkerNudge =>
    cases step
    obtain ⟨attempt, owed, stamp, enabled⟩ : ∃ attempt owed stamp,
      (parentTailPoint merge faulty n).carriedWorkerNudgeEnabled attempt owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    cases faulty <;> cases tracked

private def parentDispatchTimed : TimedFleet.Event → Prop
  | .base action => DispatchHandler (.base action) ∨ ∃ id, action = .engine (.engine (.commitAsk id))
  | event => DispatchHandler event

private theorem parentNativeDispatchTimed {merge faulty n event t}
    (edge : TimedFleet.Step (parentTailPoint merge faulty n).fleet .dispatch event t)
    (selected : parentDispatchTimed event) : False := by
  cases edge
  exact parentDispatchBase (by assumption) selected

private theorem parentDispatchTimedOffer {merge faulty n e t event}
    (edge : RuleRunner.Step (rules (parentArm faulty)) (parentTailPoint merge faulty n) .dispatch e t)
    (label : timedEvent e = some event) (selected : parentDispatchTimed event) : False := by
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;> try contradiction
  case fleet =>
    cases label
    exact parentNativeDispatchTimed (Audit.originalStep (by assumption)) selected
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact parentNativeDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | contradiction
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact parentNativeDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, found⟩ : ∃ cursor, (parentTailPoint merge faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases found
  case eligibility =>
    cases label
    exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact selected | exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)

#print axioms parentDaemonQuiet
#print axioms parentDispatchTimedOffer

private theorem parentTailLedgerRunning (merge : OpaqueMerge.State) (faulty : Bool) (n i : Nat) :
    let s := parentTailPoint merge faulty n
    (s.native.drain.ledger s.fleet i).process = .running := by
  let s := parentTailPoint merge faulty n
  change (s.native.drain.ledger s.fleet i).process = .running
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> rfl

private theorem parentDispatchQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {e next} (step : RuleRunner.Step (rules (parentArm faulty)) (parentTailPoint merge faulty n) .dispatch e next)
    (selected : dispatchSelected e) : False := by
  rcases selected with ⟨event, label, handler⟩ | ⟨id, label⟩ | localEvent
  · exact parentDispatchTimedOffer step label (by cases event <;> first | exact handler | exact Or.inl handler)
  · exact parentDispatchTimedOffer step label (Or.inr ⟨id, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    obtain ⟨_, found⟩ : ∃ cursor, (parentTailPoint merge faulty n).request = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases found
  case duties event =>
    cases event <;> try (change False at localEvent; contradiction)
    case session =>
      cases step
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      obtain ⟨attempt, failure, found⟩ : ∃ attempt failure,
        (parentTailPoint merge faulty n).native.duties.failures attempt = some failure := ⟨_, _, by assumption⟩
      cases faulty <;> cases found
    case finalized =>
      cases step
      · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
        cases ‹NativeFinalization.Step _ _ _ _ _ _›
        obtain ⟨_, found⟩ : ∃ result, (parentTailPoint merge faulty n).native.finalization.outcomes _ = some result :=
          ⟨_, by assumption⟩
        cases faulty <;> cases found
      · expose_names
        cases faulty <;> simp [parentArm, rules, RuleRunner.Rules.creditsWrongDelivery] at fault
      · cases faulty <;> contradiction
  case finalization event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    obtain ⟨_, found⟩ : ∃ result, (parentTailPoint merge faulty n).native.finalization.recorded _ = some result :=
      ⟨_, by assumption⟩
    cases faulty <;> cases found
  case workerDueSource event =>
    cases step
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    obtain ⟨attempt, since, due, found⟩ : ∃ attempt since due,
      (parentTailPoint merge faulty n).native.workers.due (attempt, since) = some due := ⟨_, _, _, by assumption⟩
    cases faulty <;> cases found
  case openChoice =>
    cases step
    exact parentTailHasNoIdleOffer merge faulty n _ (by assumption)
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals expose_names
    case boot =>
      have impossible := (parentTailLedgerRunning merge faulty n _).symm.trans down
      cases impossible
    all_goals first
      | exact parentTailNoDrain (merge := merge) (faulty := faulty) (n := n) (by assumption)
      | (obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
         exact parentTailNoDrain (merge := merge) (faulty := faulty) (n := n) phase)

private theorem parentQuietPoint (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    QuietAtExcept (rules (parentArm faulty)) (parentTailPoint merge faulty n) (parentTailMail faulty)
      (parentPulse faulty) := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · intro e next edge selected
    exact parentDaemonQuiet merge faulty n edge selected
  · intro e next edge selected
    exact (parentDispatchQuiet merge faulty n edge selected).elim
  · intro p action next edge
    exact parentTailSenderQuiet merge faulty n edge
  · intro duty attempt next f z
    exact parentTailHasNoUnreadDelivery merge faulty n attempt duty
  · intro e _ _
    exact parentTailScopedQuiet merge faulty n e

private theorem parentTailOriginalTemporal (merge : OpaqueMerge.State) : Temporal (parentWaitOriginalTail merge) := by
  apply temporalFromPulseTail (finish := 0) (pulse := parentPulse false)
  · intro n _
    change QuietAtExcept Original (parentTailPoint merge false n) (parentTailMail false) (parentPulse false)
    exact parentQuietPoint merge false n
  · intro e selected
    cases selected.1
  · intro n deadline
    refine ⟨deadline + n, by omega, ?_⟩
    change deadline ≤ 1 + (deadline + n)
    omega
  · intro n episode active
    cases active
  · rfl

private theorem parentTailMutantTemporal (merge : OpaqueMerge.State) : Temporal (parentWaitMutantTail merge) := by
  apply temporalFromPulseTail (finish := 0) (pulse := parentPulse true)
  · intro n _
    change QuietAtExcept (rules .dropsOverdueChildDuty) (parentTailPoint merge true (n / 2)) (parentTailMail true)
      (parentPulse true)
    exact parentQuietPoint merge true (n / 2)
  · intro e selected
    rw [selected.2]
    exact parentMutantTailRecurrentlyAttemptsEnqueue merge
  · intro n deadline
    refine ⟨2 * (deadline + n), by omega, ?_⟩
    change deadline ≤ 1 + 2 * (deadline + n) / 2
    omega
  · intro n episode active
    cases active
  · rfl

private theorem parentPrefixNoCarry (merge : OpaqueMerge.State) (faulty : Bool) :
    (parentMatchedPrefix merge faulty).ReleaseCarry := by
  intro n before episode active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | later <;>
    first | omega | (cases faulty <;> cases active)

theorem parentPairTemporal (merge : OpaqueMerge.State) :
    Temporal (parentOriginalRun merge) ∧ Temporal (parentMutantRun merge) :=
  ⟨(parentMatchedPrefix merge false).temporalJoin (parentWaitOriginalTail merge) rfl
      (parentOriginalTailStarts merge) (parentMatchedPrefixEnds merge false).2.symm
      (parentPrefixNoCarry merge false) (parentTailOriginalTemporal merge),
    (parentMatchedPrefix merge true).temporalJoin (parentWaitMutantTail merge) rfl
      (parentMutantTailStarts merge) (parentMatchedPrefixEnds merge true).2.symm
      (parentPrefixNoCarry merge true) (parentTailMutantTemporal merge)⟩

#print axioms parentPairTemporal

end Engine.V7.Proofs.R12b.ParentTrace
