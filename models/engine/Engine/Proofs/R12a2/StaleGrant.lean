import Engine.NativeDrainControls
import Engine.Proofs.R12a2.Effects
import Engine.Proofs.R12a2.Capacity

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet RuleRunner

private def staleRules : Rules := { admission := .ignoresGrantRevision }
private def grantKey : EscalationKey := ⟨0, 0⟩
private def beforeRow : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def parentRow : Issue := { row := ⟨.todo, false, ⟨1, 0⟩⟩ }
private def afterRow : Issue := { beforeRow with row := beforeRow.row.edit .todo false }
private def request : Admission.Reservation := ⟨3, grantKey, beforeRow.row.basis, .needsGrant⟩
private def newVerdict : EligibilityVerdict :=
  { issue := 0, eligibility := ⟨afterRow.row.basis, true⟩, source := .other, ordinal := 2 }
private def createEvent : TimedFleet.Event := .base (.engine (.engine (.create 1)))
private def reparentEvent : TimedFleet.Event := .base (.engine (.engine (.reparented 0)))
private def answerEvent : TimedFleet.Event := .base (.admission (.reply 3))

private def withDispatch (s : TimedFleet.State) (d : Dispatch) : TimedFleet.State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with
    world := { s.fleet.engine.world with dispatch := d } } } }

private def capture (s : RuleRunner.State) (event : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet event t }

private def reserved (merge : OpaqueMerge.State) := grantLaunchState merge 3
private def created (merge : OpaqueMerge.State) :=
  let s := reserved merge
  capture s createEvent (withDispatch s.fleet ((world s).dispatch.createIssue 1 none parentRow.row))
private def moved (merge : OpaqueMerge.State) :=
  let s := created merge
  let d := (world s).dispatch
  capture s reparentEvent (withDispatch s.fleet { d with
    parents := put d.parents 0 (some 1), issues := put d.issues 0 (some afterRow) })
private def applied (merge : OpaqueMerge.State) :=
  let s := moved merge
  let f := { s.fleet.fleet with eligibility := put s.fleet.fleet.eligibility 0 (some newVerdict.eligibility) }
  { s.fleet with fleet := f }
private def fork (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := moved merge
  let t := applied merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet newVerdict.event t with
    blockers := fun i => if i = newVerdict.issue then newVerdict.nextBlockers s else s.native.blockers i
    lastVerdict := put s.native.lastVerdict 0 (some 2) } }

private theorem uncommitted {s : RuleRunner.State} {event : TimedFleet.Event} {t : TimedFleet.State}
    (modes : ∀ i x, (world s).dispatch.issues i = some x →
      ∃ y, (NativeDrain.world t).dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless)
    (queue : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet t event i a = none)
    (receipt : ∀ i a, NativeDrain.captureCommit s.fleet t event i a = false) :
    s.native.drain.permitsFleet s.fleet event t .original := by
  refine ⟨modes, ?_, ?_⟩
  · intro i a effect captured
    rw [queue] at captured
    cases captured
  · intro i a captured
    rw [receipt] at captured
    cases captured

private theorem liftUnattached {rules : Rules} {s : RuleRunner.State} {p event t}
    (move : Audit.MoveWith rules.fleet s.fleet p event t)
    (mode : s.modeIssue = none) (gap : s.gap = none) (allowed : rules.permitsFleetEvent s event)
    (parent : rules.parent.keeps event) (schedule : rules.permitsNativeFleet s event t)
    (drain : rules.permitsDrainFleet s event t) :
    RuleRunner.Step rules s p (.fleet event) (capture s event t) :=
  .fleet _ move (by intro i h; rw [mode] at h; cases h) gap allowed parent schedule drain

private theorem createParent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reserved merge) .dispatch (.fleet createEvent) (created merge) := by
  have createdTimed : TimedFleet.Step (reserved merge).fleet .dispatch createEvent (created merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 1 none parentRow.row rfl rfl) rfl)
      trivial trivial) trivial trivial
  apply liftUnattached (.native createdTimed) rfl rfl trivial (.inl rfl) ⟨trivial, trivial⟩
  apply uncommitted
  · intro i x found
    by_cases atParent : i = 1
    · subst i
      cases found
    · refine ⟨x, ?_, rfl, rfl⟩
      change put (world (reserved merge)).dispatch.issues 1 (some parentRow) i = some x
      simpa [put, atParent] using found
  · rintro _ ⟨kind, _⟩
    cases kind <;> rfl
  · rintro _ ⟨kind, _⟩
    cases kind <;> rfl

private theorem reparent (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (created merge) .dispatch (.fleet reparentEvent) (moved merge) := by
  have move : TimedFleet.Step (created merge).fleet .dispatch reparentEvent (moved merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.reparent _ 0 1 beforeRow parentRow 0 rfl rfl (by decide) rfl) rfl) trivial trivial) trivial trivial
  apply liftUnattached (.native move) rfl rfl trivial (.inl rfl) ⟨trivial, trivial⟩
  apply uncommitted
  · intro i x found
    by_cases atIssue : i = 0
    · subst i
      have same : beforeRow = x := Option.some.inj found
      subst x
      exact ⟨afterRow, rfl, rfl, rfl⟩
    · refine ⟨x, ?_, rfl, rfl⟩
      change put (world (created merge)).dispatch.issues 0 (some afterRow) i = some x
      simpa [put, atIssue] using found
  · rintro _ ⟨kind, _⟩
    cases kind <;> rfl
  · rintro _ ⟨kind, _⟩
    cases kind <;> rfl

private theorem publish (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (moved merge) .dispatch (.eligibility newVerdict) (fork merge) := by
  let s := moved merge
  let t := applied merge
  have raw : newVerdict.authorized s := by
    refine ⟨rfl, ?_, afterRow, rfl, rfl, trivial⟩
    change true = true ↔ ∀ b ∈ ([] : List IssueId), _
    simp
  have move : TimedFleet.Step s.fleet .dispatch newVerdict.event t :=
    .base _ _ _ _ (.admission _ _ _ _ (.eligibility _ 0 afterRow true rfl) trivial trivial) trivial trivial
  refine .eligibility _ _ raw (.native move) rfl (.inl ⟨id, rfl⟩) (by intro _ impossible; cases impossible) ?_
  change s.native.drain.permitsFleet s.fleet newVerdict.event t .original
  apply uncommitted (s := s) (event := newVerdict.event) (t := t)
    (fun _ x found => ⟨x, found, rfl, rfl⟩)
  · rintro _ ⟨kind, _⟩
    cases kind <;> rfl
  · rintro _ ⟨kind, _⟩
    cases kind <;> rfl

private def answerAs (s : TimedFleet.State) (res : Admission.Reservation) : TimedFleet.State :=
  { s with fleet := { s.fleet with
    engine := { s.fleet.engine with world := (s.fleet.admission.answer res).2 }
    grantReplies := put s.fleet.grantReplies 3 (some (s.fleet.admission.answer res).1) } }

private theorem replyDrain (merge : OpaqueMerge.State) (bad : Bool) :
    (fork merge).native.drain.permitsFleet (fork merge).fleet
      answerEvent (answerAs (fork merge).fleet (if bad then { request with basis := afterRow.row.basis } else request))
      .original := by
  let s := fork merge
  refine ⟨?_, ?_, ?_⟩
  · intro i x found
    cases bad
    · exact ⟨x, found, rfl, rfl⟩
    · by_cases atIssue : i = 0
      · subst i
        have same : afterRow = x := Option.some.inj found
        subst x
        exact ⟨{ afterRow with row := afterRow.row.edit .in_progress false }, rfl, rfl, rfl⟩
      · refine ⟨x, ?_, rfl, rfl⟩
        change put (world s).dispatch.issues 0
          (some { afterRow with row := afterRow.row.edit .in_progress false }) i = some x
        rw [put, ite_eq_right atIssue]
        exact found
  · rintro _ ⟨kind, _⟩ _ captured
    cases kind <;> cases captured
  · rintro i ⟨kind, id⟩ recorded
    cases kind <;> try cases recorded
    have number : id = 3 := by
      by_cases same : id = 3
      · exact same
      · simp [NativeDrain.captureCommit, answerEvent, Ne.symm same] at recorded
    subst id
    cases bad
    · cases recorded
    · expose_names
      change (decide (0 = i) &&
        ((world s).dispatch.issues i).any (fun x => decide (x.modeEpoch = generation))) = true at recorded
      simp only [Bool.and_eq_true] at recorded
      have issue : i = 0 := (of_decide_eq_true recorded.1).symm
      subst i
      have epoch : generation = 0 := (of_decide_eq_true (show decide (0 = generation) = true from recorded.2)).symm
      subst generation
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have same : (⟨3, .admissionGrant 0, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨afterRow, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩

private def refusedAt (merge : OpaqueMerge.State) :=
  let s := fork merge
  capture s answerEvent (answerAs s.fleet request)

private def staleCommittedAt (merge : OpaqueMerge.State) :=
  let s := fork merge
  capture s answerEvent (answerAs s.fleet { request with basis := afterRow.row.basis })

private theorem exactReplyFork (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fork merge) .dispatch (.fleet answerEvent) (refusedAt merge) ∧
    RuleRunner.Step staleRules (fork merge) .dispatch (.fleet answerEvent) (staleCommittedAt merge) := by
  let cut := fork merge
  have good : TimedFleet.Step cut.fleet .dispatch answerEvent (answerAs cut.fleet request) :=
    .base _ _ _ _ (.admission _ _ _ _ (.answer _ 3 request rfl rfl rfl) trivial trivial) trivial trivial
  have bad : AdmissionControls.MoveWith staleRules.admission cut.fleet .dispatch answerEvent
      (answerAs cut.fleet { request with basis := afterRow.row.basis }) :=
    .ignoresGrantRevision _ 3 request afterRow rfl rfl rfl rfl rfl (by decide)
  exact ⟨liftUnattached (.native good) rfl rfl trivial (.inl rfl) ⟨trivial, trivial⟩ (replyDrain merge false),
    .admission _ bad (by intro _ impossible; cases impossible) rfl trivial (.inl rfl) ⟨trivial, trivial⟩
      (replyDrain merge true)⟩

/-- A configured prefix reserves revision 1, reparents the issue, and publishes
an eligible verdict at revision 2. Only the stale-revision mutant commits the
request for revision 1, recording the mode-stamped grant receipt. -/
theorem configuredStaleGrantFork (merge : OpaqueMerge.State) :
    ∃ cut good bad : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) cut ∧
      cut.native.limits = some {} ∧ cut.native.lastVerdict 0 = some 2 ∧
      (fleet cut).grants 3 = some request ∧ (fleet cut).grantReplies 3 = none ∧
      (world cut).dispatch.issues 0 = some afterRow ∧ request.basis ≠ afterRow.row.basis ∧
      RuleRunner.Step Original cut .dispatch (.fleet answerEvent) good ∧
      RuleRunner.Step staleRules cut .dispatch (.fleet answerEvent) bad ∧
      (fleet good).grantReplies 3 = some (.refused .staleRevisionOrStatus) ∧
      (fleet bad).grantReplies 3 = some (.committed ⟨0, 3⟩) := by
  refine ⟨fork merge, refusedAt merge, staleCommittedAt merge, ?_, rfl, rfl, rfl, rfl, rfl, by decide,
    (exactReplyFork merge).1, (exactReplyFork merge).2, rfl, rfl⟩
  exact .next (.next (.next (.next (.next (.next .initial
    (grantLaunchStep merge 0 (by decide))) (grantLaunchStep merge 1 (by decide)))
    (grantLaunchStep merge 2 (by decide))) (createParent merge)) (reparent merge)) (publish merge)

private def staleReleaseEvent : TimedFleet.Event := .base (.admission (.release 3))

private def releasedRefusedFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (refusedAt merge).fleet
  let w := s.fleet.engine.world
  { s with fleet := { s.fleet with
    engine := { s.fleet.engine with world := { w with daemon := { w.daemon with slots := [] } } }
    occupied := [] } }

private def releasedRefused (merge : OpaqueMerge.State) : RuleRunner.State :=
  capture (refusedAt merge) staleReleaseEvent (releasedRefusedFleet merge)

private theorem releaseRefusedSlot (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (refusedAt merge) .daemon (.fleet staleReleaseEvent) (releasedRefused merge) := by
  let s := refusedAt merge
  let t := releasedRefusedFleet merge
  have release : TimedFleet.Step s.fleet .daemon staleReleaseEvent t :=
    .base _ _ _ _ (.admission _ _ _ _
      (.release _ request (List.mem_cons_self ..) (.inl ⟨.staleRevisionOrStatus, rfl⟩))
      trivial trivial) trivial trivial
  exact liftUnattached (.native release) rfl rfl trivial (.inl rfl) ⟨trivial, trivial⟩
    (uncommitted (fun _ x found => ⟨x, found, rfl, rfl⟩)
      (by rintro _ ⟨kind, _⟩; cases kind <;> rfl)
      (by rintro _ ⟨kind, _⟩; cases kind <;> rfl))

/-- Refusal does not activate the issue. This actual daemon release restores
capacity without manufacturing either an activation or a stop. -/
theorem configuredStaleRefusalReleasesSlot (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (fork merge) .dispatch (.fleet answerEvent) (refusedAt merge) ∧
    RuleRunner.Step Original (refusedAt merge) .daemon (.fleet staleReleaseEvent) (releasedRefused merge) ∧
    (fleet (releasedRefused merge)).occupied = [] ∧
    (world (releasedRefused merge)).dispatch.issues 0 = some afterRow := by
  exact ⟨(exactReplyFork merge).1, releaseRefusedSlot merge, rfl, rfl⟩

#print axioms configuredStaleRefusalReleasesSlot

private def retryRequest : Admission.Reservation := ⟨4, grantKey, afterRow.row.basis, .needsGrant⟩

private def retried (merge : OpaqueMerge.State) :=
  reserveSample (releasedRefused merge) retryRequest

private theorem reserveRetry (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (releasedRefused merge) .daemon
      (.fleet (.base (.admission (.reserve 4)))) (retried merge) := by
  let s := releasedRefused merge
  have candidate : s.fleet.fleet.admission.candidate 0 afterRow .needsGrant :=
    ⟨⟨rfl, rfl, rfl⟩, rfl, fun _ held => by cases held⟩
  have rank : ∀ j y other, s.fleet.fleet.admission.candidate j y other →
      s.fleet.fleet.admission.precedesOrTies 0 .needsGrant j other := by
    intro j y other competing
    by_cases same : j = 0
    · subst j
      have eq : afterRow = y := Option.some.inj competing.1.1
      subst y
      cases other
      case alreadyWorking => rcases competing.2.1 with h | h | h | h <;> cases h
      case needsGrant => exact s.fleet.fleet.admission.precedesSelf 0 .needsGrant
    · have impossible := competing.1.2.2
      change put (put (fun _ : IssueId => none) 0 (some ⟨beforeRow.row.basis, true⟩))
        0 (some newVerdict.eligibility) j = _ at impossible
      simp [put, same] at impossible
  have move : TimedFleet.Step s.fleet .daemon (.base (.admission (.reserve 4))) (retried merge).fleet :=
    .base _ _ _ _ (.admission _ _ _ _
      (.reserve _ 0 4 afterRow .needsGrant candidate (Nat.zero_lt_succ 0) rfl rank)
      trivial ⟨0, rfl⟩) trivial trivial
  exact liftUnattached (.native move) rfl rfl trivial (.inl rfl) ⟨trivial, trivial⟩
    (authoredReservation rfl rfl rfl rfl rfl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩)

private def resumed (merge : OpaqueMerge.State) := answerSample (retried merge) retryRequest

theorem configuredStaleRefusalReadmits (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (releasedRefused merge) .daemon
      (.fleet (.base (.admission (.reserve 4)))) (retried merge) ∧
    RuleRunner.Step Original (retried merge) .dispatch (.fleet (grantAnswerEvent retryRequest)) (resumed merge) ∧
    (fleet (resumed merge)).grantReplies 4 = some (.committed ⟨0, 3⟩) := by
  have h : ToldGrant (retried merge) retryRequest afterRow :=
    ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl,
      ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl⟩
  have reply := configuredGrantAnswer (rules := Original) (grant := ⟨0, 3⟩)
    (nextRow := afterRow.row.edit .in_progress false) h rfl rfl rfl
  exact ⟨reserveRetry merge, reply.1, reply.2.1⟩

#print axioms configuredStaleRefusalReadmits

private def stalePolicy (bad : Bool) : Rules := if bad then staleRules else Original

private def activeRow : Issue := { afterRow with row := afterRow.row.edit .in_progress false }

private def staleActive (merge : OpaqueMerge.State) (bad : Bool) :=
  if bad then staleCommittedAt merge else resumed merge

private def staleStopRequested (merge : OpaqueMerge.State) (bad : Bool) :=
  StopCleanup.submitted (staleActive merge bad)

private noncomputable def staleStopped (merge : OpaqueMerge.State) (bad : Bool) :=
  StopCleanup.stopped (staleStopRequested merge bad) activeRow

private def staleHeld (bad : Bool) :=
  if bad then request else retryRequest

private noncomputable def staleFreed (merge : OpaqueMerge.State) (bad : Bool) :=
  freeContention (staleStopped merge bad) (staleHeld bad)

theorem configuredStaleGrantStopsBoth (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (stalePolicy bad) (staleActive merge bad) .agent (.fleet StopCleanup.submit)
      (staleStopRequested merge bad) ∧
    RuleRunner.Step (stalePolicy bad) (staleStopRequested merge bad) .dispatch (.fleet StopCleanup.answer)
      (staleStopped merge bad) ∧
    RuleRunner.Step (stalePolicy bad) (staleStopped merge bad) .daemon
      (.fleet (.base (.admission (.release (staleHeld bad).id)))) (staleFreed merge bad) ∧
    (fleet (staleFreed merge bad)).occupied = [] := by
  have submit : RuleRunner.Step (stalePolicy bad) (staleActive merge bad) .agent (.fleet StopCleanup.submit)
      (staleStopRequested merge bad) := by
    apply StopCleanup.submitStop (x := activeRow)
    · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
    · cases bad <;> exact ⟨activeRow, rfl, rfl, rfl, rfl, by intro _ impossible; cases impossible⟩
    · cases bad <;> rfl
    · rfl
    · cases bad <;> rfl
    · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    · cases bad <;> rfl
  have answer : RuleRunner.Step (stalePolicy bad) (staleStopRequested merge bad) .dispatch (.fleet StopCleanup.answer)
      (staleStopped merge bad) := by
    apply StopCleanup.commitStop
    · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
    · cases bad <;> rfl
    · rfl
    · exact .inl rfl
    · rfl
    · rfl
    · cases bad <;> rfl
    · cases bad <;> rfl
    · cases bad <;> rfl
    · cases bad <;> exact ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩
    · cases bad <;> rfl
    · cases bad <;> rfl
  have released : RuleRunner.Step (stalePolicy bad) (staleStopped merge bad) .daemon
      (.fleet (.base (.admission (.release (staleHeld bad).id)))) (staleFreed merge bad) := by
    apply releaseContentionEdge (x := activeRow.withStop grantKey (.person 0))
      (keepsRelease := by cases bad <;> decide)
    · cases bad <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
    · cases bad <;> exact List.mem_cons_self ..
    · cases bad <;> rfl
    · cases bad <;> decide
  exact ⟨submit, answer, released, by cases bad <;> rfl⟩

#print axioms configuredStaleGrantStopsBoth

private theorem transportStaleNative (s : RuleRunner.State) (t : TimedFleet.State) (e : Fleet.Action) :
    Original.permitsNativeFleet s (.base e) t → staleRules.permitsNativeFleet s (.base e) t := by
  cases configured : s.native.limits with
  | none => simp [Rules.permitsNativeFleet, configured, staleRules]
  | some limits =>
    simp only [Rules.permitsNativeFleet, configured]
    cases e <;> exact id

private theorem transportStaleFleet {s t : RuleRunner.State} {p} {e : Fleet.Action}
    (edge : RuleRunner.Step Original s p (.fleet (.base e)) t) :
    RuleRunner.Step staleRules s p (.fleet (.base e)) t := by
  cases edge with
  | fleet actual mode gap permits parent schedule drain =>
    exact .fleet _ actual mode gap permits parent (transportStaleNative _ _ _ schedule) drain
  | admission actual mode gap permits parent schedule drain =>
    cases actual with
    | native raw => exact .admission _ (.native raw) mode gap permits parent (transportStaleNative _ _ _ schedule) drain
    | observed raw => exact .admission _ (.observed raw) mode gap permits parent (transportStaleNative _ _ _ schedule) drain
    | _ => contradiction
  | parent actual mode gap permits schedule drain =>
    exact .parent _ actual mode gap permits (transportStaleNative _ _ _ schedule) drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem transportStaleVerdict {s t : RuleRunner.State} {v : EligibilityVerdict}
    (edge : RuleRunner.Step Original s .dispatch (.eligibility v) t) :
    RuleRunner.Step staleRules s .dispatch (.eligibility v) t := by
  cases edge
  expose_names
  have lawful : ¬ Original.losesVerdict v := by
    cases h : v.source <;> simp [Rules.losesVerdict, h]
  have kept : ¬ staleRules.losesVerdict v := by
    cases h : v.source <;> simp [Rules.losesVerdict, staleRules, h]
  have stable := (applied.resolve_right (fun wrong => lawful wrong.1)).2
  exact .eligibility _ _ (by assumption) (by assumption) (by assumption)
    (.inl ⟨kept, stable⟩) (by assumption) (by assumption)

private def staleSharedState (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => grantLaunchState merge 0
  | 1 => grantLaunchState merge 1
  | 2 => grantLaunchState merge 2
  | 3 => reserved merge
  | 4 => created merge
  | 5 => moved merge
  | _ => fork merge

private def staleSharedEvent : Nat → RuleRunner.Event
  | 0 => grantLaunchEvent 0
  | 1 => grantLaunchEvent 1
  | 2 => grantLaunchEvent 2
  | 3 => .fleet createEvent
  | 4 => .fleet reparentEvent
  | _ => .eligibility newVerdict

private def staleSharedOwner : Nat → Part
  | 2 => .daemon
  | _ => .dispatch

private theorem staleSharesPrefix (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 6) :
    RuleRunner.Step (stalePolicy bad) (staleSharedState merge n) (staleSharedOwner n)
      (staleSharedEvent n) (staleSharedState merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | n
  · cases bad
    · exact grantLaunchStep merge 0 (by decide)
    · exact transportStaleFleet (grantLaunchStep merge 0 (by decide))
  · cases bad
    · exact grantLaunchStep merge 1 (by decide)
    · exact transportStaleVerdict (grantLaunchStep merge 1 (by decide))
  · cases bad
    · exact grantLaunchStep merge 2 (by decide)
    · exact transportStaleFleet (grantLaunchStep merge 2 (by decide))
  · cases bad
    · exact createParent merge
    · exact transportStaleFleet (createParent merge)
  · cases bad
    · exact reparent merge
    · exact transportStaleFleet (reparent merge)
  · cases bad
    · exact publish merge
    · exact transportStaleVerdict (publish merge)
  · omega

private noncomputable def staleArmSample (merge : OpaqueMerge.State) (bad : Bool) : Nat → RuleRunner.State
  | 0 => fork merge
  | 1 => if bad then staleCommittedAt merge else refusedAt merge
  | 2 => if bad then staleCommittedAt merge else releasedRefused merge
  | 3 => if bad then staleCommittedAt merge else retried merge
  | 4 => staleActive merge bad
  | 5 => staleStopRequested merge bad
  | 6 => staleStopped merge bad
  | _ => staleFreed merge bad

private def staleArmEvent (bad : Bool) : Nat → RuleRunner.Event
  | 0 => .fleet answerEvent
  | 1 => .fleet (if bad then releaseSample else staleReleaseEvent)
  | 2 => .fleet (if bad then releaseSample else .base (.admission (.reserve 4)))
  | 3 => .fleet (if bad then releaseSample else grantAnswerEvent retryRequest)
  | 4 => .fleet StopCleanup.submit
  | 5 => .fleet StopCleanup.answer
  | _ => .fleet (.base (.admission (.release (staleHeld bad).id)))

private def staleArmOwner (bad : Bool) : Nat → Part
  | 0 | 5 => .dispatch
  | 3 => if bad then .daemon else .dispatch
  | 4 => .agent
  | _ => .daemon

private theorem staleArmFollows (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (before : n < 7) :
    RuleRunner.Step (stalePolicy bad) (staleArmSample merge bad n) (staleArmOwner bad n)
      (staleArmEvent bad n) (staleArmSample merge bad (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | n
  · cases bad
    · exact (exactReplyFork merge).1
    · exact (exactReplyFork merge).2
  · cases bad
    · exact releaseRefusedSlot merge
    · exact releaseSampleStep rfl rfl rfl rfl
  · cases bad
    · exact reserveRetry merge
    · exact releaseSampleStep rfl rfl rfl rfl
  · cases bad
    · exact (configuredStaleRefusalReadmits merge).2.1
    · exact releaseSampleStep rfl rfl rfl rfl
  · exact (configuredStaleGrantStopsBoth merge bad).1
  · exact (configuredStaleGrantStopsBoth merge bad).2.1
  · exact (configuredStaleGrantStopsBoth merge bad).2.2.1
  · omega

/-- The counterexample is the exact durable commit of the obsolete
reservation, not a refusal or a missing handler opportunity. -/
theorem staleCommitRefutesGrantProgress {rules : Rules} (merge : OpaqueMerge.State)
    (r : Runner rules) (b : Boundary) (n : Nat)
    (before : r.state n = fork merge) (after : r.state (n + 1) = staleCommittedAt merge) :
    ¬ GrantProgress r b := by
  intro progress
  have unanswered : (fleet (r.state n)).grantReplies 3 = none := by rw [before]; rfl
  have committed : (fleet (r.state (n + 1))).grantReplies 3 = some (.committed ⟨0, 3⟩) := by
    rw [after]
    rfl
  obtain ⟨res, row, recorded, _, _, _, _, basis, _, verdict, _⟩ := progress.2.2.2 n 3 _ unanswered committed
  rw [before] at recorded
  have sameRes : request = res := Option.some.inj recorded
  subst res
  have observed := verdict.1
  rw [before] at observed
  have sameRow : afterRow = row := Option.some.inj observed
  subst row
  have currentRevision : request.basis.revision = afterRow.row.basis.revision := congrArg V3.Basis.revision basis
  cases currentRevision

#print axioms staleCommitRefutesGrantProgress

private def staleFirstPayload (bad : Bool) : ReplyPayload :=
  .grant (if bad then .committed ⟨0, 3⟩ else .refused .staleRevisionOrStatus)

private def staleFreshPayload : ReplyPayload := .grant (.committed ⟨0, 3⟩)
private def staleStopPayload : ReplyPayload := .terminal .committed
private def staleFirstMail (bad : Bool) := CloseMail.received {} (.grant 3) (staleFirstPayload bad)
private def staleBothMail (bad : Bool) :=
  if bad then staleFirstMail bad else CloseMail.received (staleFirstMail bad) (.grant 4) staleFreshPayload
private def staleFinalMail (bad : Bool) := CloseMail.received (staleBothMail bad) (.terminal 8) staleStopPayload

private abbrev StaleExchange (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (req : RequestRef) (reply : ReplyPayload) : Prop :=
  ComposedStep rules s before .dispatch (.sender (.offer req)) (some (.offer req)) s
    (CloseMail.offered before req) ∧
  ComposedStep rules s (CloseMail.offered before req) (SenderOwner req) (.sender (.arrive req))
    (some (.arrive req)) s (CloseMail.arrived before req) ∧
  ComposedStep rules s (CloseMail.arrived before req) (SenderOwner req) (.sender (.receive req))
    (some (.receive req)) s (CloseMail.received before req reply)

private theorem staleFirstExchange (merge : OpaqueMerge.State) (bad : Bool) :
    StaleExchange (stalePolicy bad) (staleFreed merge bad) {} (.grant 3) (staleFirstPayload bad) := by
  apply CloseMail.exchange (by intro _ impossible; cases impossible)
  · cases bad <;> intro impossible <;> cases impossible
  · cases bad <;> rfl
  · exact ⟨rfl, rfl, rfl⟩
  · cases bad <;> rfl

private theorem staleFreshExchange (merge : OpaqueMerge.State) :
    StaleExchange Original (staleFreed merge false) (staleFirstMail false) (.grant 4) staleFreshPayload := by
  exact CloseMail.exchange (by intro _ impossible; cases impossible)
    (by intro impossible; cases impossible) rfl ⟨rfl, rfl, rfl⟩ rfl

private theorem staleStopExchange (merge : OpaqueMerge.State) (bad : Bool) :
    StaleExchange (stalePolicy bad) (staleFreed merge bad) (staleBothMail bad) (.terminal 8) staleStopPayload := by
  apply CloseMail.exchange (by intro _ impossible; cases impossible)
  · cases bad <;> intro impossible <;> cases impossible
  · cases bad <;> rfl
  · cases bad <;> exact ⟨rfl, rfl, rfl⟩
  · cases bad <;> rfl

private noncomputable def staleTape (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :=
  if n < 6 then staleSharedState merge n else staleArmSample merge bad (n - 6)

private def staleWire (bad : Bool) : Nat → Option SenderAction
  | 13 => some (.offer (.grant 3))
  | 14 => some (.arrive (.grant 3))
  | 15 => some (.receive (.grant 3))
  | 16 => if bad then none else some (.offer (.grant 4))
  | 17 => if bad then none else some (.arrive (.grant 4))
  | 18 => if bad then none else some (.receive (.grant 4))
  | 19 => some (.offer (.terminal 8))
  | 20 => some (.arrive (.terminal 8))
  | 21 => some (.receive (.terminal 8))
  | _ => none

private def staleSender (bad : Bool) (n : Nat) : SenderState :=
  if n ≤ 13 then {} else
  match n with
  | 14 => CloseMail.offered {} (.grant 3)
  | 15 => CloseMail.arrived {} (.grant 3)
  | 16 => staleFirstMail bad
  | 17 => if bad then staleFirstMail bad else CloseMail.offered (staleFirstMail bad) (.grant 4)
  | 18 => if bad then staleFirstMail bad else CloseMail.arrived (staleFirstMail bad) (.grant 4)
  | 19 => staleBothMail bad
  | 20 => CloseMail.offered (staleBothMail bad) (.terminal 8)
  | 21 => CloseMail.arrived (staleBothMail bad) (.terminal 8)
  | _ => staleFinalMail bad

private def staleTapeOwner (bad : Bool) (n : Nat) : Part :=
  if n < 6 then staleSharedOwner n else if n < 13 then staleArmOwner bad (n - 6) else
  match n with
  | 13 | 19 => .dispatch
  | 16 => if bad then .daemon else .dispatch
  | 20 | 21 => .agent
  | _ => .daemon

private def staleTapeEvent (bad : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 6 then staleSharedEvent n else if n < 13 then staleArmEvent bad (n - 6) else
  ((staleWire bad n).map RuleRunner.Event.sender).getD (.fleet releaseSample)

local macro "stale_indices " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | tail)

private theorem staleTapePhysical (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (earlier : n < 13) :
    RuleRunner.Step (stalePolicy bad) (staleTape merge bad n) (staleTapeOwner bad n)
      (staleTapeEvent bad n) (staleTape merge bad (n + 1)) := by
  by_cases shared : n < 6
  · have atShared (j : Nat) (before : j ≤ 6) :
        staleTape merge bad j = staleSharedState merge j := by
      by_cases early : j < 6
      · simp only [staleTape, early, ite_true]
      · have : j = 6 := by omega
        subst j
        rfl
    rw [atShared n (by omega), atShared (n + 1) (by omega)]
    simp only [staleTapeOwner, staleTapeEvent, shared, ite_true]
    exact staleSharesPrefix merge bad n shared
  · have next : ¬ n + 1 < 6 := by omega
    have sample : n + 1 - 6 = n - 6 + 1 := by omega
    simp only [staleTape, staleTapeOwner, staleTapeEvent, shared, earlier, next, sample, ite_true, ite_false]
    exact staleArmFollows merge bad (n - 6) (by omega)

private theorem staleTapeFollows (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (inside : n < 22) :
    ComposedStep (stalePolicy bad) (staleTape merge bad n) (staleSender bad n) (staleTapeOwner bad n)
      (staleTapeEvent bad n) (staleWire bad n) (staleTape merge bad (n + 1)) (staleSender bad (n + 1)) := by
  by_cases early : n < 13
  · have wire : staleWire bad n = none := by stale_indices n <;> first | rfl | omega
    have quiet : (staleTape merge bad n).native.pendingInput = none := by
      stale_indices n <;> first | omega | (cases bad <;> rfl)
    simp only [staleSender, show n ≤ 13 by omega, show n + 1 ≤ 13 by omega, wire, ite_true]
    exact CloseMail.normalLocalStep (staleTapePhysical merge bad n early) (by simp [Rules.allowsNormal, quiet])
  have later : n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 ∨ n = 20 ∨ n = 21 := by omega
  rcases later with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact (staleFirstExchange merge bad).1
  · exact (staleFirstExchange merge bad).2.1
  · exact (staleFirstExchange merge bad).2.2
  · cases bad
    · exact (staleFreshExchange merge).1
    · exact CloseMail.normalLocalStep (releaseSampleStep rfl rfl rfl rfl) trivial
  · cases bad
    · exact (staleFreshExchange merge).2.1
    · exact CloseMail.normalLocalStep (releaseSampleStep rfl rfl rfl rfl) trivial
  · cases bad
    · exact (staleFreshExchange merge).2.2
    · exact CloseMail.normalLocalStep (releaseSampleStep rfl rfl rfl rfl) trivial
  · exact (staleStopExchange merge bad).1
  · exact (staleStopExchange merge bad).2.1
  · exact (staleStopExchange merge bad).2.2

private noncomputable def stalePrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (stalePolicy bad) 22 where
  state := staleTape merge bad
  sender := staleSender bad
  owner := staleTapeOwner bad
  event := staleTapeEvent bad
  senderEvent := staleWire bad
  valid := staleTapeFollows merge bad

#print axioms stalePrefix

private theorem staleNoOtherIssue (merge : OpaqueMerge.State) (bad : Bool) {i : IssueId}
    (notRoot : i ≠ 0) (notParent : i ≠ 1) :
    (world (staleStopRequested merge bad)).dispatch.issues i = none := by
  cases bad <;>
    change put (put (put (put (fun _ : IssueId => none) 0 (some beforeRow)) 1 (some parentRow))
      0 (some afterRow)) 0 (some activeRow) i = none <;>
    simp [put, notRoot, notParent]

private theorem staleParentUnmanaged (merge : OpaqueMerge.State) (bad : Bool) :
    (world (staleFreed merge bad)).dispatch.issues 1 = some parentRow := by
  let w := world (staleStopRequested merge bad)
  have parent : w.dispatch.parents 1 = none := by cases bad <;> rfl
  have untouched : ¬ w.stopDescendant 0 1 := by
    intro h
    cases (w.stopDescendant_exact 0 1).mp h with
    | child edge => rw [parent] at edge; cases edge
    | through edge _ => rw [parent] at edge; cases edge
  have known : w.dispatch.issues 1 = some parentRow := by cases bad <;> rfl
  change (w.stopFamily grantKey activeRow (.person 0)).dispatch.issues 1 = some parentRow
  simp [World.stopFamily, grantKey, put, untouched, known]

private theorem staleNoCandidate (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) (x : Issue)
    (route : Admission.Route) : ¬ (fleet (staleFreed merge bad)).admission.candidate i x route := by
  rintro ⟨⟨seen, managed, _⟩, candidate, _⟩
  change (world (staleFreed merge bad)).dispatch.issues i = some x at seen
  by_cases root : i = 0
  · subst i
    have stopped : (world (staleFreed merge bad)).dispatch.issues 0 = some (activeRow.withStop grantKey (.person 0)) :=
      by cases bad <;> rfl
    have same := Option.some.inj (stopped.symm.trans seen)
    subst x
    cases route
    · cases candidate
    · rcases candidate with h | h | h | h <;> cases h
  · by_cases parent : i = 1
    · subst i
      have same := Option.some.inj ((staleParentUnmanaged merge bad).symm.trans seen)
      subst x
      cases managed
    · have missing := staleNoOtherIssue merge bad root parent
      let w := world (staleStopRequested merge bad)
      change w.dispatch.issues i = none at missing
      change (w.stopFamily grantKey activeRow (.person 0)).dispatch.issues i = some x at seen
      by_cases child : w.stopDescendant 0 i <;>
        simp [World.stopFamily, put, grantKey, root, child, missing] at seen

private theorem staleSettled (merge : OpaqueMerge.State) (bad : Bool) :
    SettledTail.Settled (staleFreed merge bad) (staleFinalMail bad) := by
  refine {
    unattached := ?_, ungapped := ?_, untracked := ?_, unbuffered := ?_, unqueued := ?_
    noReleaseActor := ?_, ready := ⟨0, ?_⟩, attemptsEnded := ?_
    noCandidates := staleNoCandidate merge bad
    noSlots := (configuredStaleGrantStopsBoth merge bad).2.2.2
    noEligibleAge := ?_, noRetry := (by intro; cases bad <;> exact .inl rfl), noPersonWait := ?_
    noAskIntent := ?_, noReport := ?_, noWorkChoice := ?_, noWorkRequests := ?_
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_
    noWorkerFailure := ?_, noWorkerDue := ?_, finalizationRecorded := ?_, finalizationPublished := ?_
    noSavedReady := (by intro; cases bad <;> rfl)
    drainControlEmpty := (by intro; cases bad <;> rfl)
    noWorkerCancellation := (by intro; cases bad <;> rfl)
    grantAnswered := ?_, terminalAnswered := ?_,
    mailReceived := ?_, mailNotOffered := ?_, mailNotExpired := ?_ }
  all_goals try (cases bad <;> rfl)
  all_goals try (intro k; cases bad <;> rfl)
  all_goals try (intro k since; cases bad <;> rfl)
  · intro _ _ found; cases bad <;> cases found
  · intro _ _ found; cases bad <;> cases found
  · intro _ _ found; cases bad <;> cases found
  · intro id res asked _ unanswered
    by_cases first : id = 3
    · subst id; cases bad <;> cases unanswered
    by_cases fresh : id = 4
    · subst id
      cases bad
      · cases unanswered
      · cases asked
    · cases bad
      · change put (put (fun _ : Nat => none) 3 (some request)) 4 (some retryRequest) id = some res at asked
        simp [put, first, fresh] at asked
      · change put (fun _ : Nat => none) 3 (some request) id = some res at asked
        simp [put, first] at asked
  · intro id req asked unanswered
    by_cases stop : id = 8
    · subst id; cases bad <;> cases unanswered
    · cases bad <;>
        change put (fun _ : Nat => none) 8 (some StopCleanup.request) id = some req at asked <;>
        simp [put, stop] at asked
  · intro req durable
    cases req with
    | parent key => exact (durable (by cases bad <;> rfl)).elim
    | work id => exact (durable (by cases bad <;> rfl)).elim
    | grant id =>
      by_cases first : id = 3
      · subst id; cases bad <;> intro impossible <;> cases impossible
      by_cases fresh : id = 4
      · subst id
        cases bad
        · intro impossible; cases impossible
        · exact (durable rfl).elim
      · cases bad
        · change (put (put (fun _ : Nat => none) 3 (some (.refused .staleRevisionOrStatus : Admission.Reply)))
            4 (some (.committed ⟨0, 3⟩)) id).map _ ≠ none at durable
          exact (durable (by simp [put, first, fresh])).elim
        · change (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 3⟩ : Admission.Reply)) id).map _ ≠ none at durable
          exact (durable (by simp [put, first])).elim
    | terminal id =>
      by_cases stop : id = 8
      · subst id; cases bad <;> intro impossible <;> cases impossible
      · cases bad <;>
          change (put (fun _ : Nat => none) 8 (some (.committed : TerminalReply)) id).map _ ≠ none at durable <;>
          exact (durable (by simp [put, stop])).elim
  · cases bad
    · exact CloseMail.receivedClearsOffers
        (CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)))
    · exact CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl))
  · cases bad
    · exact CloseMail.receivedClearsExpirations
        (CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl)))
    · exact CloseMail.receivedClearsExpirations (CloseMail.receivedClearsExpirations (fun _ => rfl))

private noncomputable def staleTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (stalePolicy bad) := by
  cases bad
  · exact SettledTail.quietRun (staleSettled merge false) .original
  · exact SettledTail.quietRun (staleSettled merge true) .staleGrant

private theorem staleJoinInitial (merge : OpaqueMerge.State) (bad : Bool) :
    (staleTail merge bad).originalUntil = 0 ∧
    (staleTail merge bad).state 0 = (stalePrefix merge bad).state 22 ∧
    (staleTail merge bad).sender 0 = (stalePrefix merge bad).sender 22 := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

private noncomputable def staleRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (stalePolicy bad) :=
  let init := staleJoinInitial merge bad
  (stalePrefix merge bad).join (staleTail merge bad) init.1 init.2.1 init.2.2

private theorem staleCarry (merge : OpaqueMerge.State) (bad : Bool) :
    (stalePrefix merge bad).ReleaseCarry := by
  intro n before episode active _
  stale_indices n <;> first | omega | (cases bad <;> cases active)

theorem staleArmsTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (staleRun merge bad) := by
  let init := staleJoinInitial merge bad
  have fair : Temporal (staleTail merge bad) := by
    cases bad
    · exact SettledTail.quietRunTemporal (staleSettled merge false) .original
    · exact SettledTail.quietRunTemporal (staleSettled merge true) .staleGrant
  exact (stalePrefix merge bad).temporalJoin (staleTail merge bad) init.1 init.2.1 init.2.2
    (staleCarry merge bad) fair

#print axioms staleArmsTemporal

private theorem staleBefore (merge : OpaqueMerge.State) (bad : Bool) :
    (∀ n ≤ 22, (staleRun merge bad).state n = staleTape merge bad n ∧
      (staleRun merge bad).sender n = staleSender bad n) ∧
    (∀ n < 22, (staleRun merge bad).owner n = staleTapeOwner bad n ∧
      (staleRun merge bad).event n = staleTapeEvent bad n ∧
      (staleRun merge bad).senderEvent n = staleWire bad n) :=
  let init := staleJoinInitial merge bad
  (stalePrefix merge bad).joinBefore (staleTail merge bad) init.1 init.2.1 init.2.2

private theorem staleAfter (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (later : 22 ≤ n) :
    (staleRun merge bad).owner n = .daemon ∧ (staleRun merge bad).event n = .fleet .tick ∧
      (staleRun merge bad).senderEvent n = none := by
  let p := stalePrefix merge bad
  let t := staleTail merge bad
  let init := staleJoinInitial merge bad
  let j := n - 22
  have index : n = 22 + j := by dsimp [j]; omega
  rw [index]
  exact ⟨(p.joinOwnerAtTail t init.1 init.2.1 init.2.2 j).trans (by cases bad <;> rfl),
    (p.joinEventAtTail t init.1 init.2.1 init.2.2 j).trans (by cases bad <;> rfl),
    (p.joinSenderEventAtTail t init.1 init.2.1 init.2.2 j).trans (by cases bad <;> rfl)⟩

@[local simp] private theorem staleOwnerAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (staleRun merge bad).owner n = if n < 22 then staleTapeOwner bad n else .daemon := by
  split
  · exact ((staleBefore merge bad).2 n (by assumption)).1
  · exact (staleAfter merge bad n (by omega)).1

@[local simp] private theorem staleEventAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (staleRun merge bad).event n = if n < 22 then staleTapeEvent bad n else .fleet .tick := by
  split
  · exact ((staleBefore merge bad).2 n (by assumption)).2.1
  · exact (staleAfter merge bad n (by omega)).2.1

@[local simp] private theorem staleWireAt (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (staleRun merge bad).senderEvent n = if n < 22 then staleWire bad n else none := by
  split
  · exact ((staleBefore merge bad).2 n (by assumption)).2.2
  · exact (staleAfter merge bad n (by omega)).2.2

private def staleScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 3 => some (.dispatch createEvent)
  | 4 => some (.dispatch reparentEvent)
  | 5 => some (.eligibility newVerdict)
  | 10 => some (.agent StopCleanup.submit)
  | 14 => some (.senderAccepted (.grant 3))
  | 17 => some (.senderAccepted (.grant 4))
  | 20 => some (.senderAccepted (.terminal 8))
  | _ => none

private def staleAccept (bad : Bool) (n : Nat) : Bool := !bad || decide (n ≠ 17)
private def staleInputs (bad : Bool) : InputTrace := FairContinuation.sampleScript staleScript (staleAccept bad) {}

private theorem staleMandatory (bad : Bool) (n : Nat) (entry : Input)
    (registered : staleScript n = some entry) (mandatory : ¬ ResponseInput entry) :
    staleAccept bad n = true := by
  by_cases extra : n = 17
  · subst n
    have same : Input.senderAccepted (.grant 4) = entry := Option.some.inj registered
    subst entry
    exact (mandatory trivial).elim
  · simp [staleAccept, extra]

@[local simp] private theorem staleInputAt (bad : Bool) (n : Nat) :
    (staleInputs bad).at n = if staleAccept bad n then staleScript n else none := by
  simp [staleInputs]

attribute [local simp] staleScript staleAccept staleTapeOwner staleTapeEvent staleWire staleArmOwner staleArmEvent
attribute [local simp] staleSharedOwner staleSharedEvent createEvent reparentEvent staleReleaseEvent answerEvent
attribute [local simp] grantAnswerEvent releaseSample StopCleanup.submit StopCleanup.answer
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand Seen Nat.add_assoc RuleRunner.EligibilityVerdict.event

@[local simp] private theorem staleCreateLabel : grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[local simp] private theorem staleVerdictLabel : grantLaunchEvent 1 = .eligibility grantLaunchVerdict := rfl
@[local simp] private theorem staleReserveLabel : grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[local simp] private theorem stalePast (n : Nat) : ¬ n + 22 < 22 := by omega

local macro "stale_samples " n:Lean.Parser.Tactic.elimTarget "," b:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| stale_indices $n <;> cases $b <;> simp (disch := omega))

private structure InputSample (label : RuleRunner.Event) (owner : Part)
    (wire : Option SenderAction) (input : Option Input) : Prop where
  native : ∀ entry, nativeInputAt label = some entry → input = some entry
  reverseNative : ∀ entry, entry.isNativeIntake → input = some entry → nativeInputAt label = some entry
  ready : ∀ id, input = some (.ready id) ↔ label = .ingress (.ready id)
  stop : ∀ receipt, input = some (.stopFeed receipt) ↔ label = .ingress (.stopFeed receipt)
  noConnected : ∀ id, timedEvent label ≠ some (.connected id)
  noAnswer : ∀ ask, timedEvent label ≠ some (.base (.engine (.engine (.answerAsk ask))))
  noBegin : ∀ ep, timedEvent label ≠ some (.beginRelease ep)
  endRelease : ∀ ep, input = some (.releaseEnd ep) ↔ label = .releaseEndInput ep
  noLoss : ∀ id, label ≠ .request (.lose id)
  noDisconnect : label ≠ .gap .disconnect
  agent : ∀ e, wire = none → owner = .agent → timedEvent label = some e → input = some (.agent e)
  arrive : ∀ req, wire = some (.arrive req) → input = some (.senderAccepted req)
  noReplyLoss : ∀ req, wire ≠ some (.lose req)
  noSilence : ∀ req, wire ≠ some (.silence req)
  controller : ∀ e, owner = .controller → timedEvent label = some e → input = some (.controller e)
  dispatch : ∀ e, owner = .dispatch → timedEvent label = some e → DispatchCommand e → input = some (.dispatch e)

private abbrev TapeInput (bad : Bool) (n : Nat) :=
  InputSample (staleTapeEvent bad n) (staleTapeOwner bad n) (staleWire bad n) ((staleInputs bad).at n)

local macro "prove_stale_samples " n:Lean.Parser.Tactic.elimTarget "," b:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| stale_indices $n <;> first | omega |
    (cases $b <;> constructor <;> simp <;>
      (intros; simp_all) <;> (intro same; cases same; contradiction)))

private theorem staleFirstInputs (bad : Bool) (n : Nat) (within : n < 7) : TapeInput bad n := by
  prove_stale_samples n, bad

private theorem staleStopInputs (bad : Bool) (n : Nat) (lower : 7 ≤ n) (upper : n < 13) : TapeInput bad n := by
  prove_stale_samples n, bad

private theorem staleMailboxInputs (bad : Bool) (n : Nat) (lower : 13 ≤ n) (upper : n < 22) : TapeInput bad n := by
  prove_stale_samples n, bad

private theorem staleInputSample (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    InputSample ((staleRun merge bad).event n) ((staleRun merge bad).owner n)
      ((staleRun merge bad).senderEvent n) ((staleInputs bad).at n) := by
  by_cases early : n < 22
  · simp only [staleEventAt, staleOwnerAt, staleWireAt, early, ite_true]
    by_cases boot : n < 7
    · exact staleFirstInputs bad n boot
    by_cases stop : n < 13
    · exact staleStopInputs bad n (by omega) stop
    · exact staleMailboxInputs bad n (by omega) early
  · have noInput : (staleInputs bad).at n = none := by
      stale_indices n <;> first | omega | (cases bad <;> rfl)
    simp only [staleEventAt, staleOwnerAt, staleWireAt, early, ite_false, noInput]
    constructor <;> simp

private theorem staleFits (merge : OpaqueMerge.State) (bad : Bool) :
    FitsInputs (staleRun merge bad) (staleInputs bad) := by
  let sample := staleInputSample merge bad
  refine ⟨⟨fun n => (sample n).native, fun n => (sample n).reverseNative⟩,
    fun n => (sample n).ready, fun n => (sample n).stop,
    fun n id h => ((sample n).noConnected id h).elim,
    fun n ask h => ((sample n).noAnswer ask h).elim,
    fun n ep h => ((sample n).noBegin ep h).elim,
    fun n => (sample n).endRelease, fun n id h => ((sample n).noLoss id h).elim,
    fun n h => ((sample n).noDisconnect h).elim,
    fun n => (sample n).agent, fun n => (sample n).arrive,
    fun n req h => ((sample n).noReplyLoss req h).elim, fun n req h => ((sample n).noSilence req h).elim,
    fun n => (sample n).controller, fun n => (sample n).dispatch,
    FairContinuation.sampleScriptDelivers (staleMandatory bad), FairContinuation.sampleScriptListed,
    FairContinuation.sampleScriptOrdered, ?_⟩
  rw [((staleBefore merge bad).1 0 (by decide)).1]
  cases bad <;> rfl

theorem staleArmsCausal (merge : OpaqueMerge.State) (bad : Bool) :
    CausalInputs (staleRun merge bad) (staleInputs bad) := by
  refine ⟨staleFits merge bad, ?_, ?_, ?_⟩
  · intro n id; stale_samples n, bad
  · intro n stop; stale_samples n, bad
  · intro n req; stale_samples n, bad
    all_goals
      intro seen
      subst req
      refine ⟨_, Nat.le_refl _, ?_⟩
      intro impossible
      cases impossible

private theorem staleArrivals (merge : OpaqueMerge.State) :
    CausalArrivals (staleRun merge false) (staleRun merge true) (staleInputs false) (staleInputs true) := by
  have common {n : Nat} (other : n ≠ 17) : (staleInputs false).at n = (staleInputs true).at n := by simp [other]
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id seen _
    by_cases extra : n = 17
    · subst n; cases seen
    · exact (common extra).symm
  · intro n id seen _
    by_cases extra : n = 17
    · subst n; cases seen
    · exact common extra
  · intro n req seen cause
    by_cases extra : n = 17
    · subst n
      have fixed : RequestRef.grant 4 = req := Input.senderAccepted.inj (Option.some.inj seen)
      subst req
      obtain ⟨m, before, durable⟩ := cause
      rw [((staleBefore merge true).1 m (by omega)).1] at durable
      stale_indices m <;> first | omega | exact (durable rfl).elim
    · exact (common extra).symm
  · intro n req seen _
    by_cases extra : n = 17
    · subst n; cases seen
    · exact common extra
  · intro n item seen _
    by_cases extra : n = 17
    · subst n; cases seen
    · exact (common extra).symm
  · intro n item seen _
    by_cases extra : n = 17
    · subst n; cases seen
    · exact common extra
  · intro n duty attempt seen _
    by_cases extra : n = 17
    · subst n; cases seen
    · exact (common extra).symm
  · intro n duty attempt seen _
    by_cases extra : n = 17
    · subst n; cases seen
    · exact common extra

private theorem staleMatches : MatchedArrivals (staleInputs false) (staleInputs true) 6 false := by
  apply FairContinuation.sampleScriptMatches
  · intro n early
    have other : n ≠ 17 := by omega
    simp [staleAccept, other]
  · intro n entry registered mandatory
    rw [staleMandatory false n entry registered mandatory, staleMandatory true n entry registered mandatory]

private theorem staleArmsBoot (merge : OpaqueMerge.State) (bad : Bool) : Boots (staleRun merge bad) := by
  have first := (staleBefore merge bad).1 0 (by decide)
  unfold Boots
  dsimp only
  rw [first.1, first.2]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ impossible; cases impossible),
    (by intro _ impossible; cases impossible), rfl, rfl⟩

private theorem staleSamePrefix (merge : OpaqueMerge.State) :
    (∀ n ≤ 6, (staleRun merge false).state n = (staleRun merge true).state n ∧
      (staleRun merge false).sender n = (staleRun merge true).sender n) ∧
    (∀ n < 6, (staleRun merge false).owner n = (staleRun merge true).owner n ∧
      (staleRun merge false).event n = (staleRun merge true).event n ∧
      (staleRun merge false).senderEvent n = (staleRun merge true).senderEvent n) := by
  constructor
  · intro n early
    obtain ⟨g, gm⟩ := (staleBefore merge false).1 n (by omega)
    obtain ⟨b, bm⟩ := (staleBefore merge true).1 n (by omega)
    rw [g, gm, b, bm]
    have quiet : n ≤ 13 := by omega
    simp only [staleSender, quiet, ite_true, and_true]
    by_cases shared : n < 6
    · simp only [staleTape, shared, ite_true]
    · have cut : n = 6 := by omega
      subst n
      rfl
  · intro n early
    obtain ⟨g, ge, gm⟩ := (staleBefore merge false).2 n (by omega)
    obtain ⟨b, be, bm⟩ := (staleBefore merge true).2 n (by omega)
    rw [g, ge, gm, b, be, bm]
    simp only [staleTapeOwner, staleTapeEvent, early, ite_true, true_and]
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega

private theorem staleFault : SingleFault staleRules := by
  unfold SingleFault
  right
  refine ⟨fun impossible => impossible rfl, ?_⟩
  right
  refine ⟨fun impossible => impossible rfl, ?_⟩
  right
  refine ⟨fun impossible => impossible rfl, ?_⟩
  left
  refine ⟨by decide, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with h | h | h | h | h | h | h | h | h | h | h | h <;>
    subst property <;> exact fun impossible => impossible rfl

theorem staleGrantOfOriginal (original : CertifiedOriginal Temporal GrantProgress) : r12_09_staleGrant staleRules := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := staleRun merge false
  let bad := staleRun merge true
  let i := staleInputs false
  let j := staleInputs true
  have goodBoot := staleArmsBoot merge false
  have badBoot := staleArmsBoot merge true
  have goodCausal := staleArmsCausal merge false
  have badCausal := staleArmsCausal merge true
  have goodFair := staleArmsTemporal merge false
  have badFair := staleArmsTemporal merge true
  obtain ⟨states, events⟩ := staleSamePrefix merge
  have gc : good.state 6 = fork merge := ((staleBefore merge false).1 6 (by decide)).1
  have bc : bad.state 6 = fork merge := ((staleBefore merge true).1 6 (by decide)).1
  have ga : good.state 7 = refusedAt merge := ((staleBefore merge false).1 7 (by decide)).1
  have ba : bad.state 7 = staleCommittedAt merge := ((staleBefore merge true).1 7 (by decide)).1
  have trigger {rules : Rules} (r : Runner rules) (atCut : r.state 6 = fork merge) :
      (fleet (r.state 6)).grants request.id = some request ∧
      (fleet (r.state 6)).grantReplies request.id = none ∧ request.route = .needsGrant ∧
      ∃ x, (world (r.state 6)).dispatch.issues request.key.issue = some x ∧ request.basis ≠ x.row.basis := by
    rw [atCut]
    exact ⟨rfl, rfl, rfl, afterRow, rfl, by decide⟩
  refine ⟨staleFault, original, good, bad, i, j, 6, request, goodBoot, badBoot, goodCausal, badCausal, rfl,
    staleMatches, staleArrivals merge, states, events, goodFair, badFair, trigger good gc, trigger bad bc,
    ⟨?_, .staleRevisionOrStatus, ?_⟩, ⟨?_, ⟨0, 3⟩, ?_⟩,
    original good i goodBoot goodCausal goodFair, staleCommitRefutesGrantProgress merge bad (project bad j) 6 bc ba⟩
  · exact congrArg timedEvent ((staleBefore merge false).2 6 (by decide)).2.1
  · rw [ga]; rfl
  · exact congrArg timedEvent ((staleBefore merge true).2 6 (by decide)).2.1
  · rw [ba]; rfl

#print axioms staleArmsCausal
#print axioms staleGrantOfOriginal

#print axioms configuredStaleGrantFork

end Engine.V7.Contracts.Proofs.R12a2
