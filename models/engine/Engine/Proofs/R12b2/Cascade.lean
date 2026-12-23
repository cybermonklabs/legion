import Engine.NativeDrainControls
import Engine.Proofs.R12b2.Violations
import Engine.Proofs.R12b2.ClockPolicy

namespace Engine.V7.Proofs.R12b2.Cascade

open Engine.V6 Contracts Contracts.FairContinuation
open RuleRunner (grantLaunchState grantLaunchStep grantLaunchOwner grantLaunchEvent)
open Contracts.Proofs.R12b2 (appendNative)

private def childKey : EscalationKey := ⟨0, 0⟩
private def rootKey : EscalationKey := ⟨1, 0⟩
private def child : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def related : Issue := { child with row := child.row.edit .in_progress false }
private def rootRow : V3.IssueRow := ⟨.todo, true, ⟨1, 0⟩⟩
private def rootTodo : Issue := { row := rootRow }
private def root : Issue := { rootTodo with row := rootRow.edit .in_progress false }
private def pending : Attempt := ⟨childKey, .architect, .pending⟩
private def ticket : TimedFleet.StartClock := ⟨childKey, .architect, 1⟩
private def stopping : TerminalRequest := .stop rootKey (.person 0) 0 3
private def parentStop : StopReceipt := ⟨rootKey, .person 0, 1⟩
private def childStop : StopReceipt := ⟨childKey, .person 0, 1⟩
private def startStamp : OpaqueModeDrain.Effect := ⟨3, .executionGrant, .a2, 0⟩
private def stopStamp : OpaqueModeDrain.Effect := ⟨4, .terminalRequest, .a2, 0⟩

private def createLabel : TimedFleet.Event := .base (.engine (.engine (.create 1)))
private def moveLabel : TimedFleet.Event := .base (.admission .external)
private def linkLabel : TimedFleet.Event := .base (.engine (.engine (.reparented 0)))
private def submitLabel : TimedFleet.Event := .base (.terminal (.submit 4))
private def answerLabel : TimedFleet.Event := .base (.terminal (.answer 4))

private def withWorld (s : TimedFleet.State) (w : World) : TimedFleet.State :=
  { s with fleet := { s.fleet with engine := { s.fleet.engine with world := w } } }

private def captured (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def buffer (s : RuleRunner.State) (e : RuleRunner.Ingress) : RuleRunner.State :=
  { s with native := s.native.ingest s.fleet.now e }

private def ready (merge : OpaqueMerge.State) : RuleRunner.State := buffer (grantLaunchState merge 6) (.ready 3)

private def runs (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 3 (some { pending with phase := .running })
    architectAuthority := put w.daemon.architectAuthority childKey (some 3) } }

private def running (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := ready merge
  let t := NativeTiming.acceptReady s.fleet 3 ticket (runs s)
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 3) t with pendingInput := none } }

private theorem intakeReady (rules : Rules) (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (grantLaunchState merge 6) .daemon (.ingress (.ready 3)) (ready merge) :=
  .ingress _ _ rfl

private theorem takeReady (rules : Rules) (merge : OpaqueMerge.State) :
    RuleRunner.Step rules (ready merge) .daemon (.acceptReady 3) (running merge) := by
  let s := ready merge
  let t := (running merge).fleet
  have guard : rules.permitsDrainFleet s (.connected 3) t := by
    change s.native.drain.permitsFleet s.fleet (.connected 3) t rules.mode
    refine ⟨fun _ x occurs => ⟨x, occurs, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro i ⟨kind, id⟩ consumed
      cases kind <;> try cases consumed
      have atId : id = 3 := by
        by_cases found : id = 3
        · exact found
        · simp [NativeDrain.captureCommit, Ne.symm found] at consumed
      subst id
      have atIssue : i = 0 := by
        change decide ((0 : IssueId) = i ∧ some { pending with phase := .running } =
          some { pending with phase := .running }) = true at consumed
        simpa [eq_comm] using consumed
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have exact : startStamp = effect := Option.some.inj found
      subst effect
      exact ⟨child, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, rfl⟩
  exact .acceptReady s 3 ticket (runs s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨child, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (Nat.lt_succ_self 0) (.receiveRunning _ 3 pending child rfl rfl rfl rfl rfl)
    (by intro i h; cases h) guard

private def created (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := running merge
  let w := world s
  captured s createLabel (withWorld s.fleet { w with dispatch := w.dispatch.createIssue 1 none rootRow })

private def working (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := created merge
  let w := world s
  captured s moveLabel (withWorld s.fleet { w with dispatch := {
    w.dispatch with issues := put w.dispatch.issues 1 (some root) } })

private def linked (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := working merge
  let w := world s
  captured s linkLabel (withWorld s.fleet { w with dispatch := {
    w.dispatch with
    parents := put w.dispatch.parents 0 (some 1)
    issues := put w.dispatch.issues 0 (some related) } })

private def submitted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := linked merge
  let f := s.fleet
  captured s submitLabel { f with fleet := { f.fleet with finalRequests := put f.fleet.finalRequests 4 (some stopping) } }

private def onlyParent : Rules := { fleet := .stopsParentOnly }
private def lateFeed : Rules := { fleet := .delaysStopIntake }
private noncomputable def answered (miss : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := submitted merge
  let w := world s
  let next := w.stopFamily rootKey root (.person 0)
  let committed := if miss then { next with dispatch := { next.dispatch with
    issues := put w.dispatch.issues 1 (next.dispatch.issues 1) } } else next
  let f := withWorld s.fleet committed
  captured s answerLabel { f with fleet := { f.fleet with finalReplies := put f.fleet.finalReplies 4 (some .committed) } }

private theorem noNewMode {before : Table IssueId Issue} {id : IssueId} {x y : Issue}
    (found : before id = some x) (epoch : y.modeEpoch = x.modeEpoch) (stepless : y.stepless = x.stepless) :
    ∀ i k, before i = some k → ∃ v, put before id (some y) i = some v ∧ v.modeEpoch = k.modeEpoch ∧
      v.stepless = k.stepless := by
  intro i k prior
  by_cases same : i = id
  · subst i
    have exact := Option.some.inj (found.symm.trans prior)
    subst k
    exact ⟨y, by simp [put], epoch, stepless⟩
  · exact ⟨k, by simpa [put, same] using prior, rfl, rfl⟩

private theorem createStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (running merge) .dispatch (.fleet createLabel) (created merge) := by
  let s := running merge
  let t := (created merge).fleet
  have step : TimedFleet.Step s.fleet .dispatch createLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 1 none rootRow rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s createLabel t := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases same : i = 1
      · subst i; cases found
      · refine ⟨x, ?_, rfl, rfl⟩
        change put (world s).dispatch.issues 1 (some rootTodo) i = some x
        rw [put, ite_eq_right same]
        exact found
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native step) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem moveStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (created merge) .dispatch (.fleet moveLabel) (working merge) := by
  let s := created merge
  let t := (working merge).fleet
  have drain : Original.permitsDrainFleet s moveLabel t := by
    refine ⟨noNewMode (id := 1) (x := rootTodo) (y := root) rfl rfl rfl, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .admission s (.observed (.directWorking _ 1 rootTodo 0 rfl rfl rfl))
    (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem linkStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (working merge) .dispatch (.fleet linkLabel) (linked merge) := by
  let s := working merge
  let t := (linked merge).fleet
  have step : TimedFleet.Step s.fleet .dispatch linkLabel t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reparent _ 0 1 child root 0 rfl rfl (by decide) rfl) rfl)
      trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s linkLabel t := by
    refine ⟨noNewMode (id := 0) (x := child) (y := related) rfl rfl rfl, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native step) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem submitStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (linked merge) .agent (.fleet submitLabel) (submitted merge) := by
  let s := linked merge
  let t := (submitted merge).fleet
  have authorized : stopping.submittable (world s) := ⟨root, rfl, rfl, rfl, rfl, (by intro a h; cases h)⟩
  have step : TimedFleet.Step s.fleet .agent submitLabel t :=
    .base s.fleet .agent (.terminal (.submit 4)) _
      (.terminal s.fleet.fleet .agent (.submit 4) _
        (.submit s.fleet.fleet.terminal 4 stopping rfl authorized) trivial) trivial trivial
  have drain : Original.permitsDrainFleet s submitLabel t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect found
      cases kind <;> try cases found
      change (if decide (4 = id ∧ (fleet s).finalRequests id = none) &&
          (t.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) then _ else none) = some effect at found
      by_cases atId : id = 4
      · subst id
        by_cases atIssue : i = 1
        · subst i
          have exact : stopStamp = effect := Option.some.inj found
          subst effect
          exact ⟨rfl, rfl, root, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · change (if decide ((1 : IssueId) = i) then _ else none) = some effect at found
          simp [Ne.symm atIssue] at found
      · simp [Ne.symm atId] at found
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native step) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem stopWrite (merge : OpaqueMerge.State) :
    TimedFleet.Step (submitted merge).fleet .dispatch answerLabel (answered false merge).fleet := by
  let s := submitted merge
  have step : TerminalCommit stopping (world s) ((world s).stopFamily rootKey root (.person 0)) :=
    .stop _ rootKey (.person 0) 0 3 root rfl rfl (Or.inl rfl) rfl rfl (by intro a h; cases h)
  exact .base s.fleet .dispatch (.terminal (.answer 4)) _
    (.terminal s.fleet.fleet .dispatch (.answer 4) _
      (.accept s.fleet.fleet.terminal 4 stopping _ rfl rfl step) trivial) trivial trivial

private theorem answerDrain (merge : OpaqueMerge.State) (miss : Bool) :
    Original.permitsDrainFleet (submitted merge) answerLabel (answered miss merge).fleet := by
  let s := submitted merge
  let t := (answered miss merge).fleet
  refine ⟨?_, ?_, ?_⟩
  · intro i x found
    have casesAt : i = 0 ∨ i = 1 := by
      by_cases zero : i = 0
      · exact Or.inl zero
      by_cases one : i = 1
      · exact Or.inr one
      change put (put (put (put (put (fun _ : IssueId => none) 0 (some _)) 0 (some child)) 1 (some rootTodo))
        1 (some root)) 0 (some related) i = some x at found
      simp [put, zero, one] at found
    rcases casesAt with rfl | rfl
    · have exact : related = x := Option.some.inj found
      subst x
      cases miss
      · exact ⟨related.withStop childKey (.person 0), rfl, rfl, rfl⟩
      · exact ⟨related, rfl, rfl, rfl⟩
    · have exact : root = x := Option.some.inj found
      subst x
      cases miss <;> exact ⟨root.withStop rootKey (.person 0), rfl, rfl, rfl⟩
  · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
  · rintro i ⟨kind, id⟩ committed
    cases kind <;> try cases committed
    have atId : id = 4 := by
      by_cases same : id = 4
      · exact same
      · simp [NativeDrain.captureCommit, answerLabel, Ne.symm same] at committed
    subst id
    have atIssue : i = 1 := by
      change decide ((1 : IssueId) = i) = true at committed
      simpa [eq_comm] using committed
    subst i
    refine ⟨?_, fun _ => rfl⟩
    intro effect found
    have exact : stopStamp = effect := Option.some.inj found
    subst effect
    exact ⟨root, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
      rfl, rfl, trivial⟩

private theorem originalAnswer (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (submitted merge) .dispatch (.fleet answerLabel) (answered false merge) :=
  .fleet _ (.native (stopWrite merge)) (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩
    (answerDrain merge false)

private theorem parentOnlyAnswer (merge : OpaqueMerge.State) :
    RuleRunner.Step onlyParent (submitted merge) .dispatch (.fleet answerLabel) (answered true merge) :=
  .fleet _ (.stopsParentOnly _ _ 4 rootKey (.person 0) 0 3 rfl rfl rfl (stopWrite merge) rfl)
    (by intro i h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ (answerDrain merge true)

private theorem launch (merge : OpaqueMerge.State) (n : Nat) (within : n ≤ 6) :
    RuleRunner.Path Original (grantLaunchState merge 0) (grantLaunchState merge n) := by
  induction n with
  | zero => exact .initial
  | succ n ih => exact .next (ih (by omega)) (grantLaunchStep merge n (by omega))

def architectReadyState (merge : OpaqueMerge.State) : RuleRunner.State := running merge

theorem architectReadyFromBoot (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (grantLaunchState merge 0) (architectReadyState merge) :=
  .next (.next (launch merge 6 (by decide)) (intakeReady Original merge)) (takeReady Original merge)

#print axioms architectReadyFromBoot

private def architectLaunchPrefix (merge : OpaqueMerge.State) : Prefix Original 6 :=
  ⟨grantLaunchState merge, fun _ => {}, grantLaunchOwner, grantLaunchEvent, fun _ => none, by
    intro n early
    refine ⟨grantLaunchStep merge n early, rfl, ?_⟩
    rcases n with _ | _ | _ | _ | _ | _ | n <;> first | exact Or.inr (Or.inl trivial) | omega⟩

def architectReadyPrefix (merge : OpaqueMerge.State) : Prefix Original 8 :=
  let inbound := appendNative (architectLaunchPrefix merge) .daemon (.ingress (.ready 3)) (ready merge)
    (intakeReady Original merge) (Or.inr (Or.inl trivial))
  appendNative inbound .daemon (.acceptReady 3) (architectReadyState merge) (takeReady Original merge)
    (Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩))

#print axioms architectReadyPrefix

private theorem reachesStop (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (grantLaunchState merge 0) (submitted merge) :=
  .next (.next (.next (.next (.next (.next (launch merge 6 (by decide)) (intakeReady Original merge))
    (takeReady Original merge)) (createStep merge)) (moveStep merge)) (linkStep merge)) (submitStep merge)

/-- A real child runtime turn precedes the parent stop. The parent-only fault
leaves the child's live row untouched while committing the same parent stop. -/
theorem bootedCascadeFork (merge : OpaqueMerge.State) :
    ∃ before good bad : RuleRunner.State,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .dispatch (.fleet answerLabel) good ∧
      RuleRunner.Step onlyParent before .dispatch (.fleet answerLabel) bad ∧
      (world before).dispatch.parents 0 = some 1 ∧
      (world before).dispatch.issues 0 = some related ∧
      (world before).daemon.attempts 3 = some ⟨childKey, .architect, .running⟩ ∧
      ((world good).dispatch.issues 1).map Issue.stopped = some (some parentStop) ∧
      ((world bad).dispatch.issues 1).map Issue.stopped = some (some parentStop) ∧
      (world good).dispatch.issues 0 = some (related.withStop childKey (.person 0)) ∧
      (world bad).dispatch.issues 0 = some related ∧
      (world bad).daemon.attempts 3 = some ⟨childKey, .architect, .running⟩ := by
  exact ⟨submitted merge, _, _, reachesStop merge, originalAnswer merge, parentOnlyAnswer merge,
    rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

private noncomputable def stoppedChildFrame (merge : OpaqueMerge.State) : RuleRunner.State :=
  buffer (answered false merge) (.stopFeed childStop)

private noncomputable def retiredChild (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := stoppedChildFrame merge
  { s with fleet := NativeTiming.applyStop s.fleet childStop, native := { s.native with pendingInput := none } }

private def ticked (s : RuleRunner.State) : RuleRunner.State :=
  captured s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem tickWithLateStop {s : RuleRunner.State}
    (configured : s.native.limits = some {}) (gap : s.gap = none) (unattached : s.modeIssue = none)
    (waiting : s.native.pendingInput = some (.stopFeed childStop)) :
    RuleRunner.Step lateFeed s .daemon (.fleet .tick) (ticked s) := by
  have native : lateFeed.permitsNativeFleet s .tick (ticked s).fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, waiting, lateFeed]
  have drain : lateFeed.permitsDrainFleet s .tick (ticked s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
  exact .fleet _ (.native (.tick _)) (by intro i h; rw [unattached] at h; cases h) gap
    trivial (Or.inl rfl) native drain

/-- Both sides ingest the exact child stop produced by the parent commit.
The original handles that receipt at the current sample. The delay fault
takes two real clock steps while the still-live child has that same feed buffered. -/
theorem cascadeFeedCanMissRetirementBound (merge : OpaqueMerge.State) :
    ∃ before stopped arrived ended late later : RuleRunner.State, ∃ probe : CascadeProbe,
      RuleRunner.Path Original (grantLaunchState merge 0) before ∧
      RuleRunner.Step Original before .dispatch (.fleet answerLabel) stopped ∧
      (world before).dispatch.parents probe.child = some probe.stop.stopped.issue ∧
      (world before).dispatch.issues probe.child = some probe.row ∧
      (world before).daemon.attempts probe.attempt = some ⟨probe.row.key probe.child, .architect, .running⟩ ∧
      ((world stopped).dispatch.issues probe.child).map Issue.stopped = some (some probe.childStop) ∧
      RuleRunner.Step Original stopped .daemon (.ingress (.stopFeed probe.childStop)) arrived ∧
      RuleRunner.Step lateFeed stopped .daemon (.ingress (.stopFeed probe.childStop)) arrived ∧
      RuleRunner.Step Original arrived .daemon (.applyStop probe.childStop) ended ∧
      RuleRunner.Step lateFeed arrived .daemon (.fleet .tick) late ∧
      RuleRunner.Step lateFeed late .daemon (.fleet .tick) later ∧
      (world ended).daemon.attempts probe.attempt = some ⟨probe.row.key probe.child, .architect, .ended⟩ ∧
      (world late).daemon.attempts probe.attempt = some ⟨probe.row.key probe.child, .architect, .running⟩ ∧
      later.fleet.now = stopped.fleet.now + 2 := by
  refine ⟨submitted merge, answered false merge, stoppedChildFrame merge, retiredChild merge,
    ticked (stoppedChildFrame merge), ticked (ticked (stoppedChildFrame merge)), ⟨parentStop, 0, related, 3⟩,
    reachesStop merge, originalAnswer merge, rfl, rfl, rfl, rfl, .ingress _ _ rfl, .ingress _ _ rfl,
    .applyStop _ _ rfl, tickWithLateStop rfl rfl rfl rfl, tickWithLateStop rfl rfl rfl rfl, rfl, rfl, rfl⟩

private def cascadeProbe : CascadeProbe := ⟨parentStop, 0, related, 3⟩

/-- The finite prefix fixes exactly the row-25 disagreement; retirement in
the original is witnessed by its actual child-feed application sample. -/
theorem parentOnlyForkRefutesCascade (merge : OpaqueMerge.State) (good : Runner Original)
    (bad : Runner onlyParent) (ib : InputTrace) {n m : Nat}
    (atGood : good.state n = submitted merge) (atBad : bad.state n = submitted merge)
    (goodOwner : good.owner n = .dispatch) (badOwner : bad.owner n = .dispatch)
    (wroteGood : good.state (n + 1) = answered false merge)
    (wroteBad : bad.state (n + 1) = answered true merge)
    (retired : good.state m = retiredChild merge) (later : n < m) :
    let w := cascadeProbe
    NewStop good n w.stop ∧ NewStop bad n w.stop ∧
      (world (good.state (n + 1))).dispatch.issues w.child =
        some (w.row.withStop (w.row.key w.child) w.stop.actor) ∧
      (world (bad.state (n + 1))).dispatch.issues w.child = some w.row ∧
      (world (bad.state (n + 1))).daemon.attempts w.attempt = some ⟨w.row.key w.child, .architect, .running⟩ ∧
      (∃ k > n, (world (good.state k)).daemon.attempts w.attempt = some ⟨w.row.key w.child, .architect, .ended⟩) ∧
      ¬ (singleOwnership bad ∧ r9B bad (project bad ib) ∧ ParentStop bad ∧ Retirement bad (project bad ib)) := by
  have goodStop : NewStop good n parentStop := by
    unfold NewStop
    rw [atGood, wroteGood]
    exact ⟨goodOwner, root, root.withStop rootKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have badStop : NewStop bad n parentStop := by
    unfold NewStop
    rw [atBad, wroteBad]
    exact ⟨badOwner, root, root.withStop rootKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have missed : (world (bad.state (n + 1))).dispatch.issues cascadeProbe.child = some cascadeProbe.row := by
    rw [wroteBad]
    rfl
  refine ⟨goodStop, badStop, ?_, missed, ?_, ⟨m, later, ?_⟩, ?_⟩
  · rw [wroteGood]; rfl
  · rw [wroteBad]; rfl
  · rw [retired]; rfl
  · exact untouchedChildRefutesCascade (w := cascadeProbe) (by decide)
      (by rw [atBad]; rfl) (by rw [atBad]; rfl) (by decide) badStop rfl missed

#print axioms parentOnlyForkRefutesCascade

#print axioms cascadeFeedCanMissRetirementBound

#print axioms bootedCascadeFork

end Engine.V7.Proofs.R12b2.Cascade
