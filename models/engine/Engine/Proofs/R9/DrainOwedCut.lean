import Engine.Contracts
import Engine.NativeDrainControls

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

noncomputable section

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def grantCut (merge : OpaqueMerge.State) : RuleRunner.State := RuleRunner.grantLaunchState merge 4

def firstDrainCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let before := grantCut merge
  let f := NativeDrain.reflect before.fleet 0 row .a2 1
  { before with
    fleet := f
    native := { before.native with
      drain := before.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 1 }
      dutyDrain := Original.afterNativeDutyDrain before 0 f (.fence 0 .a1) }
    gap := before.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private theorem fenceStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (grantCut merge) .dispatch (.drain (.fence 0 .a1)) (firstDrainCut merge) :=
  .drain _ rfl (.fence _ _ 0 row .a2 .a1 rfl (by intro h; cases h) rfl rfl rfl (by decide))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))

private theorem notOwnedAtCut (merge : OpaqueMerge.State) :
    ¬ RuleRunner.nativeDeciderOwns (firstDrainCut merge).native.drain (firstDrainCut merge).fleet key := by
  rintro ⟨_, _, _, _, active, _⟩
  cases active

private theorem noGrantCutChoice (merge : OpaqueMerge.State) (since : Nat) :
    ¬ (firstDrainCut merge).native.choice.candidate key since := by
  intro c
  -- Every capture through the grant cut either keeps an earlier marker or
  -- newly owes a choice to a live architect. There is no such attempt yet.
  rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
  · rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
    · rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
      · rcases c with ⟨c, _⟩ | ⟨⟨_, attempt, _, impossible⟩, _, _, _⟩
        · exact c
        · cases impossible
      · cases impossible
    · cases impossible
  · cases impossible

/-- Boot, create, publish eligibility, reserve, grant, and fence. No launch
has yet been attempted; the issue keeps the committed slot on the fence. -/
theorem bootToFirstDrainCut (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (firstDrainCut merge) :=
  .next (.next (.next (.next (.next .initial (RuleRunner.grantLaunchStep merge 0 (by decide)))
    (RuleRunner.grantLaunchStep merge 1 (by decide))) (RuleRunner.grantLaunchStep merge 2 (by decide)))
    (RuleRunner.grantLaunchStep merge 3 (by decide))) (fenceStep merge)

/-- The old classification fails on the actual drain cut, independently of
which legal continuation follows it. A future finish cannot change an arm
whose first prerequisite already fails at the cut itself. -/
theorem firstDrainCutFailsOldClassification (r : Runner Original) (b : Boundary)
    (merge : OpaqueMerge.State) (n : Nat) (cut : r.state n = firstDrainCut merge) :
    ¬ (ExecutableDuty r b n key ∨ LiveRelease r n key ∨
      ∃ ask, RegisteredWait (r.state n) key ask ∧ (world (r.state n)).dispatch.personAnswers ask = none) := by
  intro classified
  have noWait : ∀ ask, ¬ RegisteredWait (firstDrainCut merge) key ask := by
    rintro _ ⟨_, impossible, _⟩
    cases impossible
  rcases classified with executable | release | ⟨ask, wait, _⟩
  · unfold ExecutableDuty at executable
    rcases executable with grant | architect | pending | wait | terminal | work | live | worker | choice
    · unfold PendingGrant at grant
      rw [cut] at grant
      obtain ⟨res, held, _, _, _, unanswered, _⟩ := grant
      change res ∈ ([⟨3, key, ⟨1, 0⟩, .needsGrant⟩] : List Admission.Reservation) at held
      have same : res = (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) := by simpa using held
      subst res
      cases unanswered
    · exact notOwnedAtCut merge (cut ▸ architect.1.2.2)
    · rw [cut] at pending
      obtain ⟨_, _, impossible, _⟩ := pending
      cases impossible
    · obtain ⟨ask, wait, _⟩ := wait
      exact noWait ask (cut ▸ wait)
    · rw [cut] at terminal
      obtain ⟨_, _, impossible, _⟩ := terminal
      cases impossible
    · rw [cut] at work
      obtain ⟨_, _, impossible, _⟩ := work
      cases impossible
    · rw [cut] at live
      obtain ⟨_, ⟨_, impossible⟩, _⟩ := live
      cases impossible
    · obtain ⟨_, owed, _⟩ := worker
      exact notOwnedAtCut merge (cut ▸ owed.2.2.2.1)
    · unfold PendingChoice at choice
      rw [cut] at choice
      obtain ⟨since, candidate, _⟩ := choice
      exact noGrantCutChoice merge since candidate
  · unfold LiveRelease at release
    rw [cut] at release
    obtain ⟨_, _, _, _, _, _, impossible, _⟩ := release
    cases impossible
  · exact noWait ask (cut ▸ wait)

private abbrev admissionEvent (event : Admission.Action) : TimedFleet.Event := .base (.admission event)
private abbrev worldEvent (event : V6.Event) : TimedFleet.Event := .base (.engine (.engine event))
private def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
private def todoParent : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def fencedChild : Issue := { row with modeEpoch := 1 }
private def linkedChild : Issue := { fencedChild with row := fencedChild.row.edit .in_progress false }
private def stoppedChild : Issue := linkedChild.withStop key (.person 0)
private def oldGrant : NativeDrain.Addr := (.admissionGrant 0, 3)
private def oldEffect : OpaqueModeDrain.Effect := ⟨3, .admissionGrant 0, .a2, 0⟩

private def captureBase (s : RuleRunner.State) (event : Fleet.Action) (fleetAfter : Fleet.State) : RuleRunner.State :=
  let t := s.fleet.afterBase event fleetAfter
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base event) t }

private theorem baseWithoutStamp {s : RuleRunner.State} {p e f}
    (step : Fleet.Step (fleet s) p e f) (gap : s.gap = none) (unbound : s.modeIssue = none)
    (regular : TimedFleet.regular e) (guard : s.fleet.baseGuard e)
    (native : Original.permitsNativeFleet s (.base e) (captureBase s e f).fleet)
    (rows : ∀ i x, (world s).dispatch.issues i = some x →
      ∃ y, f.engine.world.dispatch.issues i = some y ∧ y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless)
    (noAuthor : ∀ i a, NativeDrain.captureQueue s.native.drain s.fleet (captureBase s e f).fleet (.base e) i a = none)
    (noCommit : ∀ i a, NativeDrain.captureCommit s.fleet (captureBase s e f).fleet (.base e) i a = false) :
    RuleRunner.Step Original s p (.fleet (.base e)) (captureBase s e f) := by
  have drain : Original.permitsDrainFleet s (.base e) (captureBase s e f).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨?_, ?_, ?_⟩
      · intro i x found
        change ∃ y, (s.fleet.afterBase e f).fleet.engine.world.dispatch.issues i = some y ∧
          y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless
        rw [TimedFleet.afterBaseFleet]
        exact rows i x found
      · intro i a effect wrote
        rw [noAuthor i a] at wrote
        cases wrote
      · intro i a wrote
        rw [noCommit i a] at wrote
        cases wrote
  exact .fleet s (.native (.base _ _ _ f step regular guard))
    (by intro i h; rw [unbound] at h; cases h) gap trivial (Or.inl rfl) native drain

private def parentCreated (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := firstDrainCut merge
  let w := world s
  captureBase s (.engine (.engine (.create 1))) { fleet s with
    engine := { (fleet s).engine with world := { w with dispatch := w.dispatch.createIssue 1 none todoParent.row } } }

private theorem parentCreatedStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (firstDrainCut merge) .dispatch (.fleet (worldEvent (.create 1))) (parentCreated merge) := by
  let s := firstDrainCut merge
  have fresh : (world s).dispatch.issues 1 = none := rfl
  refine baseWithoutStamp (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 1 none todoParent.row fresh rfl)
    rfl) trivial trivial) rfl rfl trivial trivial ⟨trivial, trivial⟩ ?_
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
  intro i existing known
  by_cases same : i = 1
  · subst i
    rw [fresh] at known
    cases known
  · exact ⟨existing, by simpa [Dispatch.createIssue, put, same] using known, rfl, rfl⟩

private def childLinked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parentCreated merge
  let w := world s
  captureBase s (.engine (.engine (.reparented 0))) { fleet s with
    engine := { (fleet s).engine with world := { w with dispatch := { w.dispatch with
      parents := put w.dispatch.parents 0 (some 1)
      issues := put w.dispatch.issues 0 (some linkedChild) } } } }

private theorem childLinkedStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (parentCreated merge) .dispatch (.fleet (worldEvent (.reparented 0))) (childLinked merge) := by
  let s := parentCreated merge
  refine baseWithoutStamp (.engine _ _ _ _ (.engine _ _ _ _
    (.reparent _ 0 1 fencedChild todoParent 0 rfl rfl (by decide) rfl) rfl) trivial trivial)
    rfl rfl trivial trivial ⟨trivial, trivial⟩ ?_
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)
  intro i existing known
  by_cases same : i = 0
  · subst i
    have eq : fencedChild = existing := Option.some.inj known
    subst existing
    exact ⟨linkedChild, rfl, rfl, rfl⟩
  · exact ⟨existing, by simpa [put, same] using known, rfl, rfl⟩

private noncomputable def cascade (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := childLinked merge
  let a := (fleet s).admission
  captureBase s (.admission (.stopWaiting 1)) ((fleet s).applyAdmission { a with
    world := a.world.stopFamily ⟨1, 0⟩ todoParent (.person 0) })

private theorem stopFramesMode (w : World) (k : EscalationKey) (x : Issue)
    (found : w.dispatch.issues k.issue = some x) (actor : StopActor) :
    ∀ i before, w.dispatch.issues i = some before →
      ∃ after, (w.stopFamily k x actor).dispatch.issues i = some after ∧
        after.modeEpoch = before.modeEpoch ∧ after.stepless = before.stepless := by
  intro i before known
  by_cases same : i = k.issue
  · subst i
    have eq := Option.some.inj (known.symm.trans found)
    subst before
    exact ⟨x.withStop k actor, by simp [World.stopFamily, put], rfl, rfl⟩
  · cases affected : w.stopDescendant k.issue i
    · exact ⟨before, by simp [World.stopFamily, put, same, affected, known], rfl, rfl⟩
    · by_cases done : before.row.status = .done
      · exact ⟨before, by simp [World.stopFamily, put, same, affected, known, done], rfl, rfl⟩
      · exact ⟨before.withStop (before.key i) actor,
          w.stopFamilyCommitsDescendant k x before actor i same ((w.stopDescendant_exact _ _).mp affected)
            known done, rfl, rfl⟩

private theorem cascadeStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (childLinked merge) .dispatch (.fleet (admissionEvent (.stopWaiting 1))) (cascade merge) := by
  let s := childLinked merge
  have raw : Fleet.Step (fleet s) .dispatch (.admission (.stopWaiting 1)) _ :=
    .admission _ _ _ _ (.stopWaiting _ 1 todoParent (.person 0) rfl rfl rfl) trivial trivial
  exact baseWithoutStamp raw rfl rfl trivial trivial ⟨trivial, trivial⟩
    (stopFramesMode (world s) ⟨1, 0⟩ todoParent rfl (.person 0))
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)

private theorem stoppedRow (merge : OpaqueMerge.State) :
    (world (cascade merge)).dispatch.issues 0 = some stoppedChild :=
  (world (childLinked merge)).stopFamilyCommitsChild ⟨1, 0⟩ todoParent linkedChild (.person 0) 0
    (by decide) rfl rfl (by decide)

private noncomputable def releaseChild (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := cascade merge
  let a := (fleet s).admission
  captureBase s (.admission (.release 3)) ((fleet s).applyAdmission { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 0) } }
    occupied := a.occupied.filter fun r => r.key.issue != 0 })

private theorem releaseChildStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (cascade merge) .daemon (.fleet (admissionEvent (.release 3))) (releaseChild merge) := by
  let s := cascade merge
  have raw : Fleet.Step (fleet s) .daemon (.admission (.release 3)) _ :=
    .admission _ _ _ _ (.release _ reservation (by change reservation ∈ [reservation]; simp)
      (Or.inr ⟨stoppedChild, stoppedRow merge, Or.inr (Or.inr (Or.inl rfl))⟩)) trivial trivial
  exact baseWithoutStamp raw rfl rfl trivial trivial ⟨trivial, trivial⟩
    (fun _ x h => ⟨x, h, rfl, rfl⟩)
    (fun _ ⟨kind, _⟩ => by cases kind <;> rfl) (fun _ ⟨kind, _⟩ => by cases kind <;> rfl)

private def completeGrant (s : RuleRunner.State) : RuleRunner.State :=
  let drain := s.native.drain.setRows 0 ((s.native.drain.rows 0).dispose oldGrant .completed)
  { s with
    native := { s.native with drain }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private theorem completeGrantStep (s : RuleRunner.State)
    (draining : NativeDrain.InDrain s.native.drain s.fleet 0)
    (openGrant : NativeDrain.Open s.native.drain 0 oldGrant oldEffect)
    (receipt : (s.native.drain.rows 0).receipts oldGrant = some 0)
    (fenceEpoch : (s.native.drain.ledger s.fleet 0).epoch = 1) (bound : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.drain (.complete 0 oldGrant)) (completeGrant s) :=
  .drain _ rfl (.complete _ _ 0 oldGrant oldEffect 0 draining openGrant receipt (fenceEpoch.symm ▸ (by decide : 0 < 1)))
    (by intro i h; rw [bound] at h; cases h) (Or.inr (Or.inl rfl))

private theorem disposedAfterStopStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (releaseChild merge) .dispatch
      (.drain (.complete 0 oldGrant)) (completeGrant (releaseChild merge)) :=
  completeGrantStep _ ⟨(by intro h; cases h), .a2, .a1, rfl⟩
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl rfl rfl

/-- A still-todo parent can stop its child through Dispatch while that
already granted child is draining. The cascade writes the child's exact
stop, then the daemon releases that reservation. Dispatch completes the
child's old grant stamp using the receipt that predates the fence. -/
theorem bootToFencedChildStopRelease (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (childLinked merge) ∧
    CutoverRunAt (childLinked merge) key 1 reservation ∧
    ((childLinked merge).native.drain.ledger (timed (childLinked merge)) 0).phase = .draining .a2 .a1 ∧
    RuleRunner.Step Original (childLinked merge) .dispatch (.fleet (admissionEvent (.stopWaiting 1))) (cascade merge) ∧
    (world (cascade merge)).dispatch.issues 0 = some stoppedChild ∧
    stoppedChild.stopped = some ⟨key, .person 0, 1⟩ ∧
    RuleRunner.Step Original (cascade merge) .daemon (.fleet (admissionEvent (.release 3))) (releaseChild merge) ∧
    (fleet (releaseChild merge)).occupied = [] ∧
    ((releaseChild merge).native.drain.rows 0).receipts oldGrant = some 0 ∧
    RuleRunner.Step Original (releaseChild merge) .dispatch (.drain (.complete 0 oldGrant))
      (completeGrant (releaseChild merge)) ∧
    ((completeGrant (releaseChild merge)).native.drain.rows 0).dispositions oldGrant = some .completed := by
  exact ⟨.next (.next (bootToFirstDrainCut merge) (parentCreatedStep merge)) (childLinkedStep merge),
    ⟨⟨linkedChild, rfl, rfl, rfl⟩, (by change reservation ∈ [reservation]; simp), rfl⟩,
    rfl, cascadeStep merge, stoppedRow merge, rfl, releaseChildStep merge, rfl, rfl,
    disposedAfterStopStep merge, rfl⟩

private theorem initialGrantOnly (merge : OpaqueMerge.State) (addr : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (saved : ((firstDrainCut merge).native.drain.rows 0).effects addr = some effect) :
    addr = oldGrant := by
  obtain ⟨kind, id⟩ := addr
  cases kind <;> try cases saved
  rename_i generation
  by_cases exactId : id = 3
  · subst id
    by_cases exactEpoch : generation = 0
    · subst generation
      rfl
    · change (if decide (0 = generation) then _ else none).orElse (fun _ => none) = some effect at saved
      simp [Ne.symm exactEpoch] at saved
  · change (if decide (3 = id ∧ _) && _ && _ then _ else none).orElse (fun _ => none) = some effect at saved
    simp [Ne.symm exactId] at saved

private theorem initialGrantDisposed (merge : OpaqueMerge.State) (generation : Nat) :
    let s := completeGrant (firstDrainCut merge)
    s.native.drain.coveredAtSwitch s.fleet 0 generation := by
  let s := completeGrant (firstDrainCut merge)
  refine s.native.drain.coveredAtSwitchOfNoneHeld s.fleet 0 generation ?_ ?_
  · intro addr effect saved
    have original : ((firstDrainCut merge).native.drain.rows 0).effects addr = some effect := saved
    rw [initialGrantOnly merge addr effect original]
    exact ⟨.completed, rfl⟩
  · intro id
    rintro ⟨res, held, identified, _, _, _, pending, _⟩
    change res ∈ [reservation] at held
    have exact : res = reservation := by simpa using held
    subst res
    change 3 = id at identified
    subst id
    cases pending

private noncomputable def concludeGrant (s : RuleRunner.State) (abort : Bool) : RuleRunner.State :=
  let generation := if abort then 2 else 1
  let mode := if abort then OpaqueModeDrain.Mode.a2 else .a1
  let drain := (s.native.drain.handoverGrants s.fleet 0 mode generation).setControl 0
    { phase := .active mode, epoch := generation }
  let f := NativeDrain.reflect s.fleet 0 fencedChild mode generation
  let event : NativeDrain.Event := if abort then .abortSwitch 0 1 else .finishSwitch 0 1 .a1
  { s with
    fleet := f
    native := { s.native with drain, dutyDrain := Original.afterNativeDutyDrain s 0 f event }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

private theorem completeBeforeConclusion (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (firstDrainCut merge) .dispatch (.drain (.complete 0 oldGrant))
      (completeGrant (firstDrainCut merge)) :=
  completeGrantStep _ ⟨(by intro h; cases h), .a2, .a1, rfl⟩
    ⟨rfl, rfl, rfl, (by intro h; cases h)⟩ rfl rfl rfl

private theorem noLiveFencedDuties (merge : OpaqueMerge.State) :
    let s := completeGrant (firstDrainCut merge)
    s.native.dutyDrain.covered s.fleet 0 .a2 0 := by
  constructor
  · intro duty _ incoming
    cases duty <;> cases incoming
  · intro _ _ incoming
    cases incoming

private theorem finishGrantStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (completeGrant (firstDrainCut merge)) .dispatch (.drain (.finishSwitch 0 1 .a1))
      (concludeGrant (completeGrant (firstDrainCut merge)) false) :=
  .drain _ rfl (.finishSwitch _ _ 0 fencedChild .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (initialGrantDisposed merge 1))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (noLiveFencedDuties merge)))

private theorem abortGrantStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (completeGrant (firstDrainCut merge)) .dispatch (.drain (.abortSwitch 0 1))
      (concludeGrant (completeGrant (firstDrainCut merge)) true) :=
  .drain _ rfl (.abortSwitch _ _ 0 fencedChild .a2 .a1 1 rfl (by intro h; cases h) rfl rfl rfl
    (initialGrantDisposed merge 2))
    (by intro i h; cases h) (Or.inr (Or.inr (by intro h; cases h)))
    (Or.inr (Or.inr (noLiveFencedDuties merge)))

def readyDrainCut (merge : OpaqueMerge.State) : RuleRunner.State := completeGrant (firstDrainCut merge)

theorem bootToReadyDrainCut (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (readyDrainCut merge) ∧
    (∃ next, RuleRunner.Step Original (readyDrainCut merge) .dispatch (.drain (.finishSwitch 0 1 .a1)) next) ∧
    (∃ next, RuleRunner.Step Original (readyDrainCut merge) .dispatch (.drain (.abortSwitch 0 1)) next) :=
  ⟨(bootToFirstDrainCut merge).next (completeBeforeConclusion merge),
    ⟨_, finishGrantStep merge⟩, ⟨_, abortGrantStep merge⟩⟩

#print axioms readyDrainCut
#print axioms bootToReadyDrainCut

/-- From the same admitted drain, the original Dispatch handlers preserve
the slot on both finish and abort. Finish selects A1 at the fence epoch;
abort selects A2 at the next epoch before any new start is authored. -/
theorem bootToEitherConclusion (merge : OpaqueMerge.State) :
    let finished := concludeGrant (completeGrant (firstDrainCut merge)) false
    let aborted := concludeGrant (completeGrant (firstDrainCut merge)) true
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) finished ∧
    RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) aborted ∧
    CutoverRunAt finished key 1 reservation ∧
    CutoverRunAt aborted key 2 reservation ∧
    (finished.native.drain.ledger finished.fleet 0).phase = .active .a1 ∧
    (aborted.native.drain.ledger aborted.fleet 0).phase = .active .a2 ∧
    RuleRunner.nativeDeciderOwns aborted.native.drain aborted.fleet key := by
  have disposed := (bootToFirstDrainCut merge).next (completeBeforeConclusion merge)
  exact ⟨disposed.next (finishGrantStep merge), disposed.next (abortGrantStep merge),
    ⟨⟨{ fencedChild with stepless := false }, rfl, rfl, rfl⟩, (by change reservation ∈ [reservation]; simp), rfl⟩,
    ⟨⟨{ fencedChild with modeEpoch := 2 }, rfl, rfl, rfl⟩, (by change reservation ∈ [reservation]; simp), rfl⟩,
    rfl, rfl, ⟨{ fencedChild with modeEpoch := 2 }, rfl, rfl, rfl, rfl, rfl⟩⟩

#print axioms bootToEitherConclusion

#print axioms bootToFencedChildStopRelease

#print axioms firstDrainCut
#print axioms bootToFirstDrainCut
#print axioms firstDrainCutFailsOldClassification

end

end Engine.V7.Contracts.Proofs.R9
