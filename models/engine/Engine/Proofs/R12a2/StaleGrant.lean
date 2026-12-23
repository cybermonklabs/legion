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
      · exact False.elim (by cases competing.2.1)
      · exact s.fleet.fleet.admission.precedesSelf 0 .needsGrant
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

#print axioms configuredStaleGrantFork

end Engine.V7.Contracts.Proofs.R12a2
