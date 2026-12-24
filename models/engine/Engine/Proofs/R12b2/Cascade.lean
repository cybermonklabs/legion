import Engine.NativeDrainControls
import Engine.Proofs.R12b2.Violations
import Engine.Proofs.R12b2.ClockPolicy
import Engine.Proofs.R12b2.WorkStop
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.Proofs.Ownership.Cascades
import Engine.Proofs.Ownership.Authority
import Engine.Proofs.R12a.StopArrival
import Engine.Proofs.R12b2.R9BOriginal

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

private def submittedPrefix (merge : OpaqueMerge.State) : Prefix Original 12 :=
  let p8 := architectReadyPrefix merge
  let p9 := appendNative p8 .dispatch (.fleet createLabel) (created merge)
    (createStep merge) (Or.inr (Or.inl trivial))
  let p10 := appendNative p9 .dispatch (.fleet moveLabel) (working merge)
    (moveStep merge) (Or.inr (Or.inl trivial))
  let p11 := appendNative p10 .dispatch (.fleet linkLabel) (linked merge)
    (linkStep merge) (Or.inr (Or.inl trivial))
  appendNative p11 .agent (.fleet submitLabel) (submitted merge)
    (submitStep merge) (Or.inr (Or.inl trivial))

noncomputable def originalCascadePrefix (merge : OpaqueMerge.State) : Prefix Original 15 :=
  let p13 := appendNative (submittedPrefix merge) .dispatch (.fleet answerLabel) (answered false merge)
    (originalAnswer merge) (Or.inr (Or.inl trivial))
  let p14 := appendNative p13 .daemon (.ingress (.stopFeed childStop)) (stoppedChildFrame merge)
    (.ingress _ _ rfl) (Or.inr (Or.inl trivial))
  appendNative p14 .daemon (.applyStop childStop) (retiredChild merge)
    (.applyStop _ _ rfl) (Or.inr (Or.inr ⟨.stopFeed childStop, rfl, rfl⟩))

#print axioms originalCascadePrefix

private inductive CascadeFault where
  | parentOnly | late

private def CascadeFault.rules : CascadeFault → Rules
  | .parentOnly => onlyParent
  | .late => lateFeed

private theorem carryFleet (fault : CascadeFault) {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t)
    (native : ∀ f, Original.permitsNativeFleet s e f → fault.rules.permitsNativeFleet s e f) :
    RuleRunner.Step fault.rules s p (.fleet e) t := by
  cases fault <;> cases move with
  | fleet actual mode gap permits parent needed drain =>
    exact .fleet _ (.native (TimedFleet.Audit.originalStep actual)) mode gap permits parent (native _ needed) drain
  | admission actual mode gap permits parent needed drain =>
    exact .admission _ actual mode gap permits parent (native _ needed) drain
  | parent actual mode gap permits needed drain =>
    exact .parent _ actual mode gap permits (native _ needed) drain
  | dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

private theorem carryEligibility (fault : CascadeFault) {s t : RuleRunner.State} {p verdict}
    (move : RuleRunner.Step Original s p (.eligibility verdict) t) :
    RuleRunner.Step fault.rules s p (.eligibility verdict) t := by
  cases fault <;> cases move <;> expose_names
  all_goals
    exact .eligibility _ _ authorized (.native (TimedFleet.Audit.originalStep publish)) payload applied keepsMode drain

private theorem cascadeLaunch (fault : CascadeFault) (merge : OpaqueMerge.State) (n : Nat) (early : n < 6) :
    RuleRunner.Step fault.rules (grantLaunchState merge n) (grantLaunchOwner n) (grantLaunchEvent n)
      (grantLaunchState merge (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | n
  · exact carryFleet fault (grantLaunchStep merge 0 (by decide)) (fun _ h => by cases fault <;> exact h)
  · exact carryEligibility fault (grantLaunchStep merge 1 (by decide))
  · exact carryFleet fault (grantLaunchStep merge 2 (by decide)) (fun _ h => by cases fault <;> exact h)
  · exact carryFleet fault (grantLaunchStep merge 3 (by decide)) (fun _ h => by cases fault <;> exact h)
  · exact carryFleet fault (grantLaunchStep merge 4 (by decide)) (fun _ h => by cases fault <;> exact h)
  · exact carryFleet fault (grantLaunchStep merge 5 (by decide)) (fun _ h => by
      have current attempt found := h.2.2 attempt found
      have installed (attempt : Attempt)
          (found : (world (grantLaunchState merge 5)).daemon.attempts 3 = some attempt) :
          (grantLaunchState merge 5).fleet.current attempt.key := by
        rcases (current attempt found).1 with row | impossible
        · exact row
        · cases impossible.1
      cases fault <;> exact ⟨trivial, trivial, fun attempt found =>
        ⟨Or.inl (installed attempt found), (current attempt found).2⟩⟩)
  · omega

private def faultLaunchPrefix (fault : CascadeFault) (merge : OpaqueMerge.State) : Prefix fault.rules 6 where
  state := grantLaunchState merge
  sender := fun _ => {}
  owner := grantLaunchOwner
  event := grantLaunchEvent
  senderEvent := fun _ => none
  valid n early := by
    refine ⟨cascadeLaunch fault merge n early, rfl, ?_⟩
    rcases n with _ | _ | _ | _ | _ | _ | n <;>
      cases fault <;> first | exact Or.inr (Or.inl trivial) | omega

private def faultSubmittedPrefix (fault : CascadeFault) (merge : OpaqueMerge.State) : Prefix fault.rules 12 :=
  let p7 := appendNative (faultLaunchPrefix fault merge) .daemon (.ingress (.ready 3)) (ready merge)
    (intakeReady fault.rules merge) (by cases fault <;> exact Or.inr (Or.inl trivial))
  let p8 := appendNative p7 .daemon (.acceptReady 3) (running merge) (takeReady fault.rules merge)
    (by cases fault <;> exact Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩))
  let p9 := appendNative p8 .dispatch (.fleet createLabel) (created merge)
    (carryFleet fault (createStep merge) (fun _ h => by cases fault <;> exact h))
    (by cases fault <;> exact Or.inr (Or.inl trivial))
  let p10 := appendNative p9 .dispatch (.fleet moveLabel) (working merge)
    (carryFleet fault (moveStep merge) (fun _ h => by cases fault <;> exact h))
    (by cases fault <;> exact Or.inr (Or.inl trivial))
  let p11 := appendNative p10 .dispatch (.fleet linkLabel) (linked merge)
    (carryFleet fault (linkStep merge) (fun _ h => by cases fault <;> exact h))
    (by cases fault <;> exact Or.inr (Or.inl trivial))
  appendNative p11 .agent (.fleet submitLabel) (submitted merge)
    (carryFleet fault (submitStep merge) (fun _ h => by cases fault <;> exact h))
    (by cases fault <;> exact Or.inr (Or.inl trivial))

noncomputable def parentOnlyPrefix (merge : OpaqueMerge.State) : Prefix onlyParent 13 :=
  appendNative (faultSubmittedPrefix .parentOnly merge) .dispatch (.fleet answerLabel) (answered true merge)
    (parentOnlyAnswer merge) (Or.inr (Or.inl trivial))

private noncomputable def lateBufferedPrefix (merge : OpaqueMerge.State) : Prefix lateFeed 14 :=
  let p13 := appendNative (faultSubmittedPrefix .late merge) .dispatch (.fleet answerLabel) (answered false merge)
    (carryFleet .late (originalAnswer merge) (fun _ h => h)) (Or.inr (Or.inl trivial))
  appendNative p13 .daemon (.ingress (.stopFeed childStop)) (stoppedChildFrame merge)
    (.ingress _ _ rfl) (Or.inr (Or.inl trivial))

/-- Both arms consume the same child feed. In this arm the two actual ticks
cross the retirement deadline before the pending feed is serviced. -/
noncomputable def delayedCascadePrefix (merge : OpaqueMerge.State) : Prefix lateFeed 17 :=
  let late := ticked (stoppedChildFrame merge)
  let later := ticked late
  let p15 := appendNative (lateBufferedPrefix merge) .daemon (.fleet .tick) late
    (tickWithLateStop rfl rfl rfl rfl) (Or.inr (Or.inl rfl))
  let p16 := appendNative p15 .daemon (.fleet .tick) later
    (tickWithLateStop rfl rfl rfl rfl) (Or.inr (Or.inl rfl))
  appendNative p16 .daemon (.applyStop childStop)
    { later with fleet := NativeTiming.applyStop later.fleet childStop,
                 native := { later.native with pendingInput := none } }
    (.applyStop _ _ rfl) (Or.inr (Or.inr ⟨.stopFeed childStop, rfl, rfl⟩))

#print axioms parentOnlyPrefix
#print axioms delayedCascadePrefix

private theorem tickNormally (s : RuleRunner.State) (configured : s.native.limits = some {})
    (gap : s.gap = none) (unattached : s.modeIssue = none) (empty : s.native.pendingInput = none) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (ticked s) := by
  have native : Original.permitsNativeFleet s .tick (ticked s).fleet := by
    simp [RuleRunner.Rules.permitsNativeFleet, RuleRunner.Rules.allowsNormal, configured, empty]
  have scope : Original.permitsDrainFleet s .tick (ticked s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native (.tick _)) (by intro i h; rw [unattached] at h; cases h) gap
    trivial (Or.inl rfl) native scope

noncomputable def timelyCascadeSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 24 :=
  let s := retiredChild merge
  let p16 := appendNative (originalCascadePrefix merge) .daemon (.fleet .tick) (ticked s)
    (tickNormally s rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  let p17 := appendNative p16 .daemon (.fleet .tick) (ticked (ticked s))
    (tickNormally (ticked s) rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  WorkStop.appendExit .original p17 4
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

noncomputable def delayedCascadeSettledPrefix (merge : OpaqueMerge.State) : Prefix lateFeed 24 :=
  WorkStop.appendExit .delaysStopIntake (delayedCascadePrefix merge) 4
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

#print axioms timelyCascadeSettledPrefix
#print axioms delayedCascadeSettledPrefix

private def delayRules (fault : Bool) : Rules := if fault then lateFeed else Original

private noncomputable def delayPrefix (fault : Bool) (merge : OpaqueMerge.State) : Prefix (delayRules fault) 24 :=
  match fault with
  | false => timelyCascadeSettledPrefix merge
  | true => delayedCascadeSettledPrefix merge

private noncomputable def delayTail (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := delayPrefix fault merge
  let s := p.state 24
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 24⟩

private theorem delayAttempts (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) :
    (world (delayTail fault merge n).state).daemon.attempts id =
      put (fun _ => none) 3 (some { pending with phase := .ended }) id := by
  by_cases same : id = 3
  · subst id
    cases fault <;> rfl
  · let active := put (put (fun _ => none) 3 (some pending)) 3 (some { pending with phase := .running })
    have absent : active id = none := by simp [active, put, same]
    cases fault <;>
      change (active id).map (fun a => if NativeTiming.retires childStop a then { a with phase := .ended } else a) = _ <;>
      rw [absent] <;> simp [put, same]

private theorem delayEnded (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) (a : Attempt)
    (found : (world (delayTail fault merge n).state).daemon.attempts id = some a) : a.phase = .ended := by
  rw [delayAttempts] at found
  unfold put at found
  split at found <;> cases found <;> rfl

private theorem delayPhase (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    let l := (delayTail fault merge n).state.native.drain.ledger (delayTail fault merge n).state.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  have control : (delayTail fault merge n).state.native.drain.control i = none := by cases fault <;> rfl
  unfold NativeDrain.State.ledger
  rw [control]
  generalize (NativeDrain.world (delayTail fault merge n).state.fleet).dispatch.issues i = row
  cases row <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private noncomputable def retiredAtCut (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  if fault then (delayedCascadePrefix merge).state 17 else ticked (ticked (retiredChild merge))

private theorem delayNoChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (delayTail fault merge n).state.native.choice.candidate k since := by
  let before := retiredAtCut fault merge
  let after := WorkStop.freed before
  have capture : (delayTail fault merge n).state.native.choice = before.native.choice.capture before.fleet after.fleet := by
    cases fault <;> rfl
  have empty : after.fleet.fleet.occupied = [] := by cases fault <;> rfl
  have noIdle : ¬ NativeChoice.idleScope after.fleet k := by
    rintro ⟨_, ⟨_, held, _⟩, _⟩
    rw [empty] at held
    cases held
  rw [capture]
  rintro (⟨_, idle⟩ | ⟨ready, _⟩)
  · exact noIdle idle
  · exact noIdle ready.1

private theorem delayNoCandidate (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) (x : Issue)
    (route : Admission.Route) : ¬ (fleet (delayTail fault merge n).state).admission.candidate i x route := by
  rintro ⟨⟨found, _, _⟩, status, _⟩
  have same : (world (delayTail fault merge n).state).dispatch.issues =
      ((world (submitted merge)).stopFamily rootKey root (.person 0)).dispatch.issues := by
    cases fault <;> rfl
  change (world (delayTail fault merge n).state).dispatch.issues i = some x at found
  rw [same] at found
  by_cases childAt : i = 0
  · subst i
    have row : x = related.withStop childKey (.person 0) := (Option.some.inj found).symm
    subst x
    cases route
    · cases status
    · rcases status with h | h | h | h <;> cases h
  · by_cases parentAt : i = 1
    · subst i
      have row : x = root.withStop rootKey (.person 0) := (Option.some.inj found).symm
      subst x
      cases route
      · cases status
      · rcases status with h | h | h | h <;> cases h
    · have absent : (world (submitted merge)).dispatch.issues i = none := by
        change put (put (put (put (put (fun _ => none) 0 (some ({ row := rootRow } : Issue)))
          0 (some child)) 1 (some rootTodo)) 1 (some root)) 0 (some related) i = none
        simp [put, childAt, parentAt]
      simp [World.stopFamily, rootKey, put, parentAt, absent] at found

private theorem delayFleetIdle (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    Contracts.Proofs.R12b2.NoQueuedNativeWork (delayTail fault merge n).state := by
  let s := (delayTail fault merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, delayNoChoice fault merge n, fun i => (delayPhase fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => exact delayEnded fault merge n
    case noWorkOffer =>
      exact Contracts.Proofs.R12b2.noWorkReadyWithoutSources _ (by intro i; cases fault <;> rfl)
        (by intro i; cases fault <;> rfl)
    case noCandidate => exact delayNoCandidate fault merge n
    case noOverdue => intro k since absent; cases fault <;> cases absent
    case pendingSettled => intro k duty absent; cases fault <;> cases absent
    case noFailedChild => intro k retry absent; cases fault <;> cases absent
    case noRelease => intro res held; cases fault <;> cases held
    case grantsSettled =>
      intro id res sent blank
      by_cases hit : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 3 (some (⟨3, childKey, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id =
            some res at sent <;> simp [put, hit] at sent
    case workSettled => intro id req sent; cases fault <;> cases sent
    case terminalSettled =>
      intro id req sent blank
      by_cases hit : id = 4
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 4 (some stopping) id = some req at sent <;> simp [put, hit] at sent
    all_goals cases fault <;> intros <;> rfl
  all_goals cases fault <;> first | (intros; rfl) | (intro h; cases h)

private theorem delayClock (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep (delayRules fault) (delayTail fault merge n).state (delayTail fault merge n).sender
      .daemon (.fleet .tick) none (delayTail fault merge (n + 1)).state (delayTail fault merge (n + 1)).sender := by
  let s := (delayTail fault merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have configured : s.native.limits = some {} := by cases fault <;> rfl
  have empty : s.native.pendingInput = none := by cases fault <;> rfl
  have ordinary : (delayRules fault).allowsNormal s.native := by
    unfold RuleRunner.Rules.allowsNormal
    rw [empty]
    trivial
  have drain : (delayRules fault).permitsDrainFleet s .tick f := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have native : (delayRules fault).permitsNativeFleet s .tick f := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨ordinary, trivial⟩
  have parent : (delayRules fault).parent = .original := by cases fault <;> rfl
  have edge : RuleRunner.Step (delayRules fault) s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet s (.native (.tick _)) (by intro i h; cases fault <;> cases h)
      (delayFleetIdle fault merge n).noGap trivial (Or.inl parent) native drain
  rw [clockNativeFrame s _ configured (by cases fault <;> rfl)
    (fun id _ h => by cases delayEnded fault merge n id _ h)] at edge
  exact ⟨edge, rfl, by cases fault <;> exact Or.inr (Or.inl ordinary)⟩

private theorem delaySettled (fault : Bool) (merge : OpaqueMerge.State) :
    Contracts.Proofs.R12b2.SettledCuts (delayRules fault) (delayTail fault merge) := by
  refine ⟨delayClock fault merge, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, ?_, ?_⟩
  · intro n part selects need
    let frame := delayFleetIdle fault merge n
    have profile : Contracts.Proofs.R12b2.SettledProfile (delayRules fault) := by
      cases fault
      · exact ⟨Or.inl rfl, rfl, rfl⟩
      · exact ⟨Or.inr (Or.inr (Or.inr (Or.inl rfl))), rfl, rfl⟩
    have empty : (fleet (delayTail fault merge n).state).occupied = [] := by cases fault <;> rfl
    exact Contracts.Proofs.R12b2.noNeededNativeWithProfile profile _ frame
      (Contracts.Proofs.R12b2.noSettledLaunchWithNoSlot profile frame.toNoQueuedFleetWork empty)
      (by intro id; cases fault <;> rfl) need _
  · intro n selects need
    exact Contracts.Proofs.R12b2.noScopedHandlerOutsideDrain _
      (fun i => (delayPhase fault merge n i).2) (by intro _ _ h; cases fault <;> cases h)
      (Contracts.Proofs.R12b2.noRejectionWithoutDecision _ (by intro i; cases fault <;> rfl)) need
  · intro n part action _
    apply Contracts.Proofs.R12b2.noSenderAfterSettlingRequests
    · intro req
      by_cases terminal : req = .terminal 4
      · subst req; cases fault <;> rfl
      by_cases grant : req = .grant 3
      · subst req; cases fault <;> rfl
      cases fault <;>
        change put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
          (.terminal 4) (some ())) (.terminal 4) none req = none <;> simp [put, terminal, grant]
    · intro req recorded blank
      cases req with
      | work id | parent id => cases fault <;> exact recorded rfl
      | grant id =>
        by_cases hit : id = 3
        · subst id; cases fault <;> cases blank
        · cases fault <;> apply recorded <;>
            change put (fun _ => none) 3 (some (⟨3, childKey, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none <;>
            simp [put, hit]
      | terminal id =>
        by_cases hit : id = 4
        · subst id; cases fault <;> cases blank
        · cases fault <;> apply recorded <;>
            change put (fun _ => none) 4 (some stopping) id = none <;> simp [put, hit]
  · intro n duty attempt
    apply Contracts.Proofs.R12b2.noOfferingWithoutArchitect
    intro k id current
    cases delayEnded fault merge n id _ current.2
  · intro n ep h
    cases fault <;> cases h

private theorem carryDelayPrefix (fault : Bool) (merge : OpaqueMerge.State) :
    (delayPrefix fault merge).ReleaseCarry := by
  intro n before ep active _
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases fault <;> first | omega | cases active


private def delayEvent (fault : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 6 then grantLaunchEvent n else
  match n with
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet createLabel
  | 9 => .fleet moveLabel
  | 10 => .fleet linkLabel
  | 11 => .fleet submitLabel
  | 12 => .fleet answerLabel
  | 13 => .ingress (.stopFeed childStop)
  | 14 => if fault then .fleet .tick else .applyStop childStop
  | 16 => if fault then .applyStop childStop else .fleet .tick
  | 17 => .fleet WorkStop.release
  | 18 => .sender (.offer (.grant 3))
  | 19 => .sender (.arrive (.grant 3))
  | 20 => .sender (.receive (.grant 3))
  | 21 => .sender (.offer (.terminal 4))
  | 22 => .sender (.arrive (.terminal 4))
  | 23 => .sender (.receive (.terminal 4))
  | _ => .fleet .tick

private def delayOwner : Nat → Part
  | 0 | 1 | 3 | 8 | 9 | 10 | 12 | 18 | 21 => .dispatch
  | 11 | 22 | 23 => .agent
  | _ => .daemon

private def delaySender : Nat → Option RuleRunner.SenderAction
  | 18 => some (.offer (.grant 3))
  | 19 => some (.arrive (.grant 3))
  | 20 => some (.receive (.grant 3))
  | 21 => some (.offer (.terminal 4))
  | 22 => some (.arrive (.terminal 4))
  | 23 => some (.receive (.terminal 4))
  | _ => none

private def delayEntries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.dispatch createLabel)
  | 10 => some (.dispatch linkLabel)
  | 11 => some (.agent submitLabel)
  | 13 => some (.stopFeed childStop)
  | 19 => some (.senderAccepted (.grant 3))
  | 22 => some (.senderAccepted (.terminal 4))
  | _ => none

private def delayScript : InputTrace := sampleScript delayEntries (fun _ => true) {}

local macro "split_cascade_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem delayPrefixLabels (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < 24) :
    (delayPrefix fault merge).event n = delayEvent fault n ∧
    (delayPrefix fault merge).owner n = delayOwner n ∧
    (delayPrefix fault merge).senderEvent n = delaySender n := by
  split_cascade_sample n <;> cases fault <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem delayCausal {rules : Rules} (r : Runner rules) (fault : Bool)
    (events : ∀ n, r.event n = delayEvent fault n)
    (owners : ∀ n, r.owner n = delayOwner n)
    (senders : ∀ n, r.senderEvent n = delaySender n)
    (configured : (r.state 0).native.limits = some {})
    (started : StartSent r 5 3 childKey) (stopped : NewStop r 12 childStop)
    (grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none)
    (terminal : RuleRunner.DurableReply (r.state 13) (.terminal 4) ≠ none) :
    CausalInputs r delayScript := by
  have native : NativeInputsFit r delayScript := by
    constructor
    · intro n entry found
      rw [events] at found
      split_cascade_sample n <;> cases fault <;> cases found <;> rfl
    · intro n entry typed found
      rw [events]
      split_cascade_sample n <;> cases fault <;> cases found <;> first | rfl | cases typed
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, configured⟩, ?_, ?_, ?_⟩
  · intro n id
    rw [events]
    split_cascade_sample n <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n stop
    rw [events]
    split_cascade_sample n <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_cascade_sample n <;> cases fault <;> cases seen <;> exact ⟨6, by decide, rfl⟩
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_cascade_sample n <;> cases fault <;> cases seen
  · intro n ep seen
    unfold Seen at seen
    rw [events] at seen
    split_cascade_sample n <;> cases fault <;> cases seen
  · intro n ep
    rw [events]
    split_cascade_sample n <;> cases fault <;> constructor <;> intro h <;> cases h
  · intro n id lost
    rw [events] at lost
    split_cascade_sample n <;> cases fault <;> cases lost
  · intro n disconnected
    rw [events] at disconnected
    split_cascade_sample n <;> cases fault <;> cases disconnected
  · intro n e sender owner label
    rw [senders] at sender
    rw [owners] at owner
    rw [events] at label
    split_cascade_sample n <;> cases fault <;> try cases sender <;> try cases owner <;> cases label <;> rfl
  · intro n req arrival
    rw [senders] at arrival
    split_cascade_sample n <;> cases arrival <;> rfl
  · intro n req lost
    rw [senders] at lost
    split_cascade_sample n <;> cases lost
  · intro n req silent
    rw [senders] at silent
    split_cascade_sample n <;> cases silent
  · intro n e controller _
    rw [owners] at controller
    split_cascade_sample n <;> cases controller
  · intro n e dispatch seen command
    unfold Seen at seen
    rw [owners] at dispatch
    rw [events] at seen
    split_cascade_sample n <;> cases fault <;> try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound
    rw [events] at inbound
    split_cascade_sample n <;> cases fault <;> cases inbound <;> exact ⟨5, by decide, _, started⟩
  · intro n stop inbound
    rw [events] at inbound
    split_cascade_sample n <;> cases fault <;> cases inbound <;> exact ⟨12, by decide, stopped⟩
  · intro n req arrived
    split_cascade_sample n <;> cases arrived <;>
      first | exact ⟨4, by decide, grant⟩ | exact ⟨13, by decide, terminal⟩

private theorem delayBootAndInputs {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 24, r.state n = (delayPrefix fault merge).state n)
    (sender : r.sender 0 = {}) (events : ∀ n, r.event n = delayEvent fault n)
    (owners : ∀ n, r.owner n = delayOwner n) (transport : ∀ n, r.senderEvent n = delaySender n) :
    Boots r ∧ CausalInputs r delayScript := by
  have boot : Boots r := by
    unfold Boots
    rw [states 0 (by decide)]
    cases fault <;>
      exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), sender, rfl⟩
  have config : (r.state 0).native.limits = some {} := by rw [states 0 (by decide)]; cases fault <;> rfl
  have started : StartSent r 5 3 childKey := by
    unfold StartSent Seen
    rw [events, states 6 (by decide)]
    cases fault <;> exact ⟨rfl, rfl, rfl⟩
  have childEnd : NewStop r 12 childStop := by
    unfold NewStop
    rw [owners, states 12 (by decide), states 13 (by decide)]
    cases fault <;> exact ⟨rfl, related, related.withStop childKey (.person 0),
      rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none := by
    rw [states 4 (by decide)]
    cases fault <;> intro h <;> cases h
  have terminal : RuleRunner.DurableReply (r.state 13) (.terminal 4) ≠ none := by
    rw [states 13 (by decide)]
    cases fault <;> intro h <;> cases h
  exact ⟨boot, delayCausal r fault events owners transport config started childEnd grant terminal⟩

structure DelayPair (merge : OpaqueMerge.State) where
  good : Runner Original
  bad : Runner lateFeed
  goodBoot : Boots good
  badBoot : Boots bad
  goodInputs : CausalInputs good delayScript
  badInputs : CausalInputs bad delayScript
  fixed : bad.originalUntil = 0
  goodFair : Temporal good
  badFair : Temporal bad
  states : ∀ n ≤ 24, good.state n = (timelyCascadeSettledPrefix merge).state n ∧
    bad.state n = (delayedCascadeSettledPrefix merge).state n ∧
    good.sender n = (timelyCascadeSettledPrefix merge).sender n ∧
    bad.sender n = (delayedCascadeSettledPrefix merge).sender n
  labels : ∀ n, good.event n = delayEvent false n ∧ bad.event n = delayEvent true n ∧
    good.owner n = delayOwner n ∧ bad.owner n = delayOwner n ∧
    good.senderEvent n = delaySender n ∧ bad.senderEvent n = delaySender n

/-- The same scheduler extends both exact histories after the real stop
feeds and transport receipts. The input time and causal source match. -/
theorem delayedCascadeTemporalPair (merge : OpaqueMerge.State) : Nonempty (DelayPair merge) := by
  obtain ⟨a, b, fa, fb, _, fixed, states, before, after, _⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair (delayPrefix false merge) (delayPrefix true merge)
      (delaySettled false merge) (delaySettled true merge) ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
      (carryDelayPrefix false merge) (carryDelayPrefix true merge)
  have labels (n : Nat) : a.event n = delayEvent false n ∧ b.event n = delayEvent true n ∧
      a.owner n = delayOwner n ∧ b.owner n = delayOwner n ∧
      a.senderEvent n = delaySender n ∧ b.senderEvent n = delaySender n := by
    by_cases early : n < 24
    · obtain ⟨ae, ao, as⟩ := delayPrefixLabels false merge n early
      obtain ⟨be, bo, bs⟩ := delayPrefixLabels true merge n early
      obtain ⟨al, bl, ap, bp, ad, bd⟩ := before n early
      exact ⟨al.trans ae, bl.trans be, ap.trans ao, bp.trans bo, ad.trans as, bd.trans bs⟩
    · have idx : n = 24 + (n - 24) := by omega
      have quiet : delayEvent false n = .fleet .tick ∧ delayEvent true n = .fleet .tick ∧
          delayOwner n = .daemon ∧ delaySender n = none := by
        split_cascade_sample n <;> first | omega | exact ⟨rfl, rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2.1, quiet.2.2.2]
      simpa only [← idx] using after (n - 24)
  obtain ⟨bootA, inputA⟩ := delayBootAndInputs a false merge (fun n h => (states n h).1)
    (states 0 (by decide)).2.2.1 (fun n => (labels n).1)
    (fun n => (labels n).2.2.1) (fun n => (labels n).2.2.2.2.1)
  obtain ⟨bootB, inputB⟩ := delayBootAndInputs b true merge (fun n h => (states n h).2.1)
    (states 0 (by decide)).2.2.2 (fun n => (labels n).2.1)
    (fun n => (labels n).2.2.2.1) (fun n => (labels n).2.2.2.2.2)
  exact ⟨⟨a, b, bootA, bootB, inputA, inputB, fixed, fa, fb, states, labels⟩⟩

#print axioms delayedCascadeTemporalPair

private def cascadeProbe : CascadeProbe := ⟨parentStop, 0, related, 3⟩

private theorem cascadeClockMonotone {rules : Rules} (r : Runner rules) (m k : Nat) (after : m ≤ k) :
    (timed (r.state m)).now ≤ (timed (r.state k)).now := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction offset with
  | zero => exact Nat.le_refl _
  | succ i ih => exact Nat.le_trans ih (composedClockMonotone (r.valid (m + i)))

private theorem exactChildFeed {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 24, r.state n = (delayPrefix fault merge).state n)
    (owner : r.owner 12 = .dispatch) (intake : r.event 13 = .ingress (.stopFeed childStop)) :
    NewStop r 12 parentStop ∧ StopFeedWithinBound r (project r delayScript) 12 childStop 13 := by
  have rootEnd : NewStop r 12 parentStop := by
    unfold NewStop
    rw [owner, states 12 (by decide), states 13 (by decide)]
    cases fault <;> exact ⟨rfl, root, root.withStop rootKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have childEnd : NewStop r 12 childStop := by
    unfold NewStop
    rw [owner, states 12 (by decide), states 13 (by decide)]
    cases fault <;> exact ⟨rfl, related, related.withStop childKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  refine ⟨rootEnd, childEnd, by decide, intake, intake, ?_, Nat.le_add_right _ _⟩
  change r.limits.stopFeed 0 ≤ r.limits.stop 0
  unfold Runner.limits
  rw [states 0 (by decide)]
  cases fault <;> exact Nat.le_refl 1

private theorem delaySharedStates (merge : OpaqueMerge.State) (n : Nat) (early : n ≤ 12) :
    (delayPrefix false merge).state n = (delayPrefix true merge).state n ∧
      (delayPrefix false merge).sender n = (delayPrefix true merge).sender n := by
  have peel (fault : Bool) :
      (delayPrefix fault merge).state n =
        (if fault then (faultSubmittedPrefix .late merge).state n else (submittedPrefix merge).state n) ∧
      (delayPrefix fault merge).sender n =
        (if fault then (faultSubmittedPrefix .late merge).sender n else (submittedPrefix merge).sender n) := by
    have atCut : n ≤ 17 := by omega
    cases fault
    · simp only [delayPrefix, Bool.false_eq_true, ite_false]
      constructor
      · unfold timelyCascadeSettledPrefix
        refine (WorkStop.appendExitFrame _ _ _ _ _ _ atCut).1.trans ?_
        unfold originalCascadePrefix
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 16 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 15 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 14 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 13 from by omega)).trans ?_
        exact Contracts.Proofs.R12b2.appendNativeState (submittedPrefix merge) _ _ early
      · unfold timelyCascadeSettledPrefix
        refine (WorkStop.appendExitFrame _ _ _ _ _ _ atCut).2.trans ?_
        unfold originalCascadePrefix
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 16 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 15 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 14 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 13 from by omega)).trans ?_
        exact Contracts.Proofs.R12b2.appendNativeSender (submittedPrefix merge) _ _ early
    · simp only [delayPrefix, ite_true]
      constructor
      · unfold delayedCascadeSettledPrefix
        refine (WorkStop.appendExitFrame _ _ _ _ _ _ atCut).1.trans ?_
        unfold delayedCascadePrefix lateBufferedPrefix
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 16 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 15 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 14 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeState _ _ _ (show n ≤ 13 from by omega)).trans ?_
        exact Contracts.Proofs.R12b2.appendNativeState (faultSubmittedPrefix .late merge) _ _ early
      · unfold delayedCascadeSettledPrefix
        refine (WorkStop.appendExitFrame _ _ _ _ _ _ atCut).2.trans ?_
        unfold delayedCascadePrefix lateBufferedPrefix
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 16 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 15 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 14 from by omega)).trans ?_
        refine (Contracts.Proofs.R12b2.appendNativeSender _ _ _ (show n ≤ 13 from by omega)).trans ?_
        exact Contracts.Proofs.R12b2.appendNativeSender (faultSubmittedPrefix .late merge) _ _ early
  have shared : (submittedPrefix merge).state n = (faultSubmittedPrefix .late merge).state n ∧
      (submittedPrefix merge).sender n = (faultSubmittedPrefix .late merge).sender n := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
      first | omega | exact ⟨rfl, rfl⟩
  exact ⟨(peel false).1.trans (shared.1.trans (peel true).1.symm),
    (peel false).2.trans (shared.2.trans (peel true).2.symm)⟩

/-- Matching arrivals and full fairness do not rescue the delayed stop
handler: at sample 16 the committed stop is past its local bound. -/
theorem exactDelayedCascade (merge : OpaqueMerge.State) : r12_25_timelyCascadeRetirement lateFeed := by
  have original : CertifiedOriginal Temporal (fun r b => ParentStop r ∧ Retirement r b) := by
    intro r i _ causal _
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact ⟨Ownership.parentStop r, Contracts.Proofs.R12a.originalRetirement r configured (project r i)⟩
  obtain ⟨pair⟩ := delayedCascadeTemporalPair merge
  let a := pair.good
  let b := pair.bad
  have goodFeeds := exactChildFeed a false merge (fun n h => (pair.states n h).1)
    (pair.labels 12).2.2.1 (pair.labels 13).1
  have badFeeds := exactChildFeed b true merge (fun n h => (pair.states n h).2.1)
    (pair.labels 12).2.2.2.1 (pair.labels 13).2.1
  have active : (world (b.state 13)).daemon.attempts 3 = some { pending with phase := .running } := by
    rw [(pair.states 13 (by decide)).2.1]; rfl
  have miss (m : Nat) (after : 12 < m)
      (bounded : (timed (b.state m)).now ≤ (timed (b.state 13)).now + (project b delayScript).stopLimit 0) :
      (world (b.state m)).daemon.attempts 3 ≠ some { pending with phase := .ended } := by
    have before : m < 16 := by
      by_cases early : m < 16
      · exact early
      · have past := cascadeClockMonotone b 16 m (by omega)
        have exceeds : (timed (b.state 13)).now + (project b delayScript).stopLimit 0 < (timed (b.state 16)).now := by
          change (timed (b.state 13)).now + b.limits.stop 0 < (timed (b.state 16)).now
          unfold Runner.limits
          rw [(pair.states 0 (by decide)).2.1]
          rw [(pair.states 13 (by decide)).2.1, (pair.states 16 (by decide)).2.1]
          exact Nat.lt_succ_self 1
        omega
    have spot : m = 13 ∨ m = 14 ∨ m = 15 := by omega
    rcases spot with rfl | rfl | rfl
    all_goals rw [(pair.states _ (by decide)).2.1]; intro h; cases h
  have noRetirement : ¬ (ParentStop b ∧ Retirement b (project b delayScript)) := by
    intro h
    obtain ⟨m, after, inTime, ended⟩ := h.2.2 12 childStop 13 3 { pending with phase := .running }
      badFeeds.2 active rfl (by decide) (by intro no; cases no)
    exact miss m after inTime ended
  refine ⟨?_, original, a, b, delayScript, delayScript, 12, (cascadeProbe, 13),
    pair.goodBoot, pair.badBoot, pair.goodInputs, pair.badInputs, pair.fixed,
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl),
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩,
    ?_, ?_, pair.goodFair, pair.badFair, ?_, ?_, ?_, ?_, ?_, noRetirement⟩
  · unfold SingleFault
    refine Or.inl ⟨by decide, ?_⟩
    intro q member
    simp only [List.mem_cons, List.not_mem_nil, or_false] at member
    rcases member with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
      exact fun differs => differs rfl
  · intro n early
    have same := pair.states n (by omega)
    have paired := delaySharedStates merge n early
    exact ⟨same.1.trans (paired.1.trans same.2.1.symm), same.2.2.1.trans (paired.2.trans same.2.2.2.symm)⟩
  · intro n early
    have labels := pair.labels n
    refine ⟨labels.2.2.1.trans labels.2.2.2.1.symm, ?_, labels.2.2.2.2.1.trans labels.2.2.2.2.2.symm⟩
    split_cascade_sample n <;> first | omega | exact labels.1.trans labels.2.1.symm
  · change (world (a.state 12)).dispatch.parents 0 = some 1 ∧
      (world (a.state 12)).dispatch.issues 0 = some related ∧
      (world (a.state 12)).daemon.attempts 3 = some { pending with phase := .running }
    rw [(pair.states 12 (by decide)).1]; exact ⟨rfl, rfl, rfl⟩
  · change (world (b.state 12)).dispatch.parents 0 = some 1 ∧
      (world (b.state 12)).dispatch.issues 0 = some related ∧
      (world (b.state 12)).daemon.attempts 3 = some { pending with phase := .running }
    rw [(pair.states 12 (by decide)).2.1]; exact ⟨rfl, rfl, rfl⟩
  · exact ⟨goodFeeds.1, goodFeeds.2, 15, by decide,
      by
        change (timed (a.state 15)).now ≤ (timed (a.state 13)).now + a.limits.stop 0
        unfold Runner.limits
        rw [(pair.states 0 (by decide)).1, (pair.states 15 (by decide)).1, (pair.states 13 (by decide)).1]
        exact Nat.zero_le _,
      by rw [(pair.states 15 (by decide)).1]; rfl⟩
  · exact ⟨badFeeds.1, badFeeds.2, active, miss⟩
  · exact original a delayScript pair.goodBoot pair.goodInputs pair.goodFair

#print axioms exactDelayedCascade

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

private def laterChildCommand : TerminalRequest := .stop childKey (.person 0) 0 3

private noncomputable def parentArm13 (merge : OpaqueMerge.State) : Prefix Original 13 :=
  appendNative (submittedPrefix merge) .dispatch (.fleet answerLabel) (answered false merge)
    (originalAnswer merge) (Or.inr (Or.inl trivial))

private noncomputable def parentOriginalBeforeChild (merge : OpaqueMerge.State) : Prefix Original 14 :=
  let s := (parentArm13 merge).state 13
  appendNative (parentArm13 merge) .daemon (.fleet .tick) (ticked s)
    (tickNormally s rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

private noncomputable def parentFaultBeforeChild (merge : OpaqueMerge.State) : Prefix onlyParent 14 :=
  let s := (parentOnlyPrefix merge).state 13
  appendNative (parentOnlyPrefix merge) .daemon (.fleet .tick) (ticked s)
    (carryFleet .parentOnly (tickNormally s rfl rfl rfl rfl) (fun _ h => h)) (Or.inr (Or.inl trivial))

/-- The fallback command carries the same child key, sender and payload on
both arms. It arrives after the parent-stop observation; the unchanged
runner already recorded the stop of that key and cannot enqueue it. -/
theorem sameOldChildCommandOnlyMutantCanSubmit (merge : OpaqueMerge.State) :
    let good := (parentOriginalBeforeChild merge).state 14
    let bad := (parentFaultBeforeChild merge).state 14
    ¬ laterChildCommand.submittable (world good) ∧
    TerminalStep (fleet bad).terminal .agent (.submit 21) (fleet (WorkStop.submitted bad)).terminal ∧
    (fleet (WorkStop.submitted bad)).finalRequests 21 = some laterChildCommand := by
  refine ⟨?_, .submit _ 21 laterChildCommand rfl ?_, rfl⟩
  · rintro ⟨x, found, current, _⟩
    have row : related.withStop childKey (.person 0) = x := Option.some.inj found
    subst x
    cases current
  · exact ⟨related, rfl, rfl, rfl, rfl, by intro _ impossible; cases impossible⟩

private theorem laterChildSubmit (merge : OpaqueMerge.State) :
    let s := (parentFaultBeforeChild merge).state 14
    RuleRunner.Step onlyParent s .agent (.fleet WorkStop.submit) (WorkStop.submitted s) := by
  let s := (parentFaultBeforeChild merge).state 14
  let t := (WorkStop.submitted s).fleet
  have actual : TimedFleet.Step s.fleet .agent WorkStop.submit t :=
    .base _ _ _ _ (.terminal _ _ _ _ (sameOldChildCommandOnlyMutantCanSubmit merge).2.1 trivial) trivial trivial
  have scope : onlyParent.permitsDrainFleet s WorkStop.submit t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect found
      cases kind <;> try cases found
      change (if decide (21 = id ∧ (fleet s).finalRequests id = none) &&
          (t.fleet.finalRequests id).any (fun req => decide (req.key.issue = i)) then _ else none) = some effect at found
      by_cases atId : id = 21
      · subst id
        by_cases atIssue : i = 0
        · subst i
          have stamp : (⟨21, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
          subst effect
          exact ⟨rfl, rfl, related, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · change (if decide ((0 : IssueId) = i) then _ else none) = some effect at found
          simp [Ne.symm atIssue] at found
      · simp [Ne.symm atId] at found
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ scope

private noncomputable def laterChildStopped (s : RuleRunner.State) : RuleRunner.State :=
  let w := (world s).stopFamily childKey related (.person 0)
  let f := withWorld s.fleet w
  captured s WorkStop.answer { f with fleet := { f.fleet with finalReplies := put f.fleet.finalReplies 21 (some .committed) } }

private theorem laterChildAnswer (merge : OpaqueMerge.State) :
    let s := WorkStop.submitted ((parentFaultBeforeChild merge).state 14)
    RuleRunner.Step onlyParent s .dispatch (.fleet WorkStop.answer) (laterChildStopped s) := by
  let s := WorkStop.submitted ((parentFaultBeforeChild merge).state 14)
  let t := (laterChildStopped s).fleet
  have commit : TerminalCommit laterChildCommand (world s) ((world s).stopFamily childKey related (.person 0)) :=
    .stop _ childKey (.person 0) 0 3 related rfl rfl (Or.inl rfl) rfl rfl (by intro a h; cases h)
  have actual : TimedFleet.Step s.fleet .dispatch WorkStop.answer t :=
    .base _ _ _ _ (.terminal _ _ _ _ (.accept s.fleet.fleet.terminal 21 laterChildCommand _ rfl rfl commit)
      trivial) trivial trivial
  have scope : onlyParent.permitsDrainFleet s WorkStop.answer t := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases same : i = 0
      · subst i
        have row : related = x := Option.some.inj found
        subst x
        exact ⟨related.withStop childKey (.person 0), rfl, rfl, rfl⟩
      · change (world s).dispatch.issues i = some x at found
        change ∃ y, ((world s).stopFamily childKey related (.person 0)).dispatch.issues i = some y ∧
          y.modeEpoch = x.modeEpoch ∧ y.stepless = x.stepless
        have other : i ≠ childKey.issue := same
        simp only [World.stopFamily, put, ite_eq_right other]
        rw [found]
        by_cases goes : (world s).stopDescendant childKey.issue i = true
        · by_cases closed : x.row.status = .done
          · exact ⟨x, by rw [ite_eq_left goes]; exact congrArg some (ite_eq_left closed), rfl, rfl⟩
          · exact ⟨x.withStop (x.key i) (.person 0),
              by rw [ite_eq_left goes]; exact congrArg some (ite_eq_right closed), rfl, rfl⟩
        · exact ⟨x, ite_eq_right goes, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> try cases committed
      have hit : id = 21 := by
        by_cases same : id = 21
        · exact same
        · simp [NativeDrain.captureCommit, WorkStop.answer, Ne.symm same] at committed
      subst id
      have hit : i = 0 := by
        change decide ((0 : IssueId) = i) = true at committed
        exact (of_decide_eq_true committed).symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have stamp : (⟨21, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨related, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, trivial⟩
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ scope

noncomputable def parentOnlyChildCommandPrefix (merge : OpaqueMerge.State) : Prefix onlyParent 16 :=
  let p14 := parentFaultBeforeChild merge
  let sent := WorkStop.submitted (p14.state 14)
  let p15 := appendNative p14 .agent (.fleet WorkStop.submit) sent (laterChildSubmit merge) (Or.inr (Or.inl trivial))
  appendNative p15 .dispatch (.fleet WorkStop.answer) (laterChildStopped sent)
    (laterChildAnswer merge) (Or.inr (Or.inl trivial))

private noncomputable def parentOriginalChildCommandPrefix (merge : OpaqueMerge.State) : Prefix Original 16 :=
  let p14 := parentOriginalBeforeChild merge
  let s := p14.state 14
  let p15 := appendNative p14 .daemon (.fleet .tick) (ticked s)
    (tickNormally s rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  appendNative p15 .daemon (.fleet .tick) (ticked (ticked s))
    (tickNormally (ticked s) rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

private def childBuffered (s : RuleRunner.State) : RuleRunner.State := buffer s (.stopFeed childStop)

private def childRetired (s : RuleRunner.State) : RuleRunner.State :=
  let f := childBuffered s
  { f with fleet := NativeTiming.applyStop f.fleet childStop, native := { f.native with pendingInput := none } }

private noncomputable def originalParentRetired (merge : OpaqueMerge.State) : Prefix Original 18 :=
  let p16 := parentOriginalChildCommandPrefix merge
  let s := p16.state 16
  let p17 := appendNative p16 .daemon (.ingress (.stopFeed childStop)) (childBuffered s)
    (.ingress _ _ rfl) (Or.inr (Or.inl trivial))
  appendNative p17 .daemon (.applyStop childStop) (childRetired s)
    (.applyStop _ _ rfl) (Or.inr (Or.inr ⟨.stopFeed childStop, rfl, rfl⟩))

private noncomputable def faultParentRetired (merge : OpaqueMerge.State) : Prefix onlyParent 18 :=
  let p16 := parentOnlyChildCommandPrefix merge
  let s := p16.state 16
  let p17 := appendNative p16 .daemon (.ingress (.stopFeed childStop)) (childBuffered s)
    (.ingress _ _ rfl) (Or.inr (Or.inl trivial))
  appendNative p17 .daemon (.applyStop childStop) (childRetired s)
    (.applyStop _ _ rfl) (Or.inr (Or.inr ⟨.stopFeed childStop, rfl, rfl⟩))

/-- The original's later arrival uses the stale key, and the tick leaves its
request slot empty. Both arms then apply the same child stop feed, whose
cause is the parent's stop in the original and the fallback in the mutant. -/
theorem parentOnlySameFallbackFeed (merge : OpaqueMerge.State) :
    let good := originalParentRetired merge
    let bad := faultParentRetired merge
    ¬ laterChildCommand.submittable (world (good.state 14)) ∧ (fleet (good.state 15)).finalRequests 21 = none ∧
      (fleet (bad.state 15)).finalRequests 21 = some laterChildCommand ∧
      good.event 16 = .ingress (.stopFeed childStop) ∧ bad.event 16 = .ingress (.stopFeed childStop) ∧
      (world (good.state 18)).daemon.attempts 3 = some { pending with phase := .ended } ∧
      (world (bad.state 18)).daemon.attempts 3 = some { pending with phase := .ended } :=
  ⟨(sameOldChildCommandOnlyMutantCanSubmit merge).1, rfl, rfl, rfl, rfl, rfl, rfl⟩

private noncomputable def originalParentCommonReceipts (merge : OpaqueMerge.State) : Prefix Original 25 :=
  WorkStop.appendExit .original (originalParentRetired merge) 4
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

private noncomputable def faultParentCommonReceipts (merge : OpaqueMerge.State) : Prefix onlyParent 25 :=
  WorkStop.appendExit .stopsParentOnly (faultParentRetired merge) 4
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
    ⟨(by intro h; cases h), rfl, (by intro h; cases h), rfl⟩ rfl

noncomputable def originalParentSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 28 :=
  let p25 := originalParentCommonReceipts merge
  let s := p25.state 25
  let p26 := appendNative p25 .daemon (.fleet .tick) (ticked s)
    (tickNormally s rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  let p27 := appendNative p26 .daemon (.fleet .tick) (ticked (ticked s))
    (tickNormally (ticked s) rfl rfl rfl rfl) (Or.inr (Or.inl trivial))
  appendNative p27 .daemon (.fleet .tick) (ticked (ticked (ticked s)))
    (tickNormally (ticked (ticked s)) rfl rfl rfl rfl) (Or.inr (Or.inl trivial))

noncomputable def faultParentSettledPrefix (merge : OpaqueMerge.State) : Prefix onlyParent 28 :=
  WorkStop.appendReceipt .stopsParentOnly (faultParentCommonReceipts merge) (.terminal 21) (.terminal .committed)
    (by intro id h; cases h) (by intro h; cases h) rfl rfl rfl rfl rfl

#print axioms originalParentSettledPrefix
#print axioms faultParentSettledPrefix

private def parentCaseRules (fault : Bool) : Rules := if fault then onlyParent else Original

private noncomputable def settledParent (fault : Bool) (merge : OpaqueMerge.State) :
    Prefix (parentCaseRules fault) 28 :=
  match fault with
  | false => originalParentSettledPrefix merge
  | true => faultParentSettledPrefix merge

private noncomputable def parentTail (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := settledParent fault merge
  let s := p.state 28
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 28⟩

private theorem parentAttempts (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) :
    (world (parentTail fault merge n).state).daemon.attempts id =
      put (fun _ => none) 3 (some { pending with phase := .ended }) id := by
  by_cases hit : id = 3
  · subst id; cases fault <;> rfl
  · let running := put (put (fun _ => none) 3 (some pending)) 3 (some { pending with phase := .running })
    have absent : running id = none := by simp [running, put, hit]
    cases fault <;>
      change (running id).map (fun a => if NativeTiming.retires childStop a then { a with phase := .ended } else a) = _ <;>
      rw [absent] <;> simp [put, hit]

private theorem parentEnded (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) (a : Attempt)
    (found : (world (parentTail fault merge n).state).daemon.attempts id = some a) : a.phase = .ended := by
  rw [parentAttempts] at found
  unfold put at found
  split at found <;> cases found <;> rfl

private theorem parentMode (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (parentTail fault merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  have absent : (parentTail fault merge n).state.native.drain.control i = none := by cases fault <;> rfl
  unfold NativeDrain.State.ledger
  rw [absent]
  generalize (NativeDrain.world (parentTail fault merge n).state.fleet).dispatch.issues i = row
  cases row <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem parentIssues (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    (world (parentTail fault merge n).state).dispatch.issues i =
      put (put (fun _ => none) 0 (some (related.withStop childKey (.person 0))))
        1 (some (root.withStop rootKey (.person 0))) i := by
  by_cases childAt : i = 0
  · subst i; cases fault <;> rfl
  · by_cases parentAt : i = 1
    · subst i; cases fault <;> rfl
    · let w := world (submitted merge)
      have absent : w.dispatch.issues i = none := by
        change put (put (put (put (put (fun _ => none) 0 (some ({ row := rootRow } : Issue)))
          0 (some child)) 1 (some rootTodo)) 1 (some root)) 0 (some related) i = none
        simp [put, childAt, parentAt]
      have good : ((world (submitted merge)).stopFamily rootKey root (.person 0)).dispatch.issues i = none := by
        change (w.stopFamily rootKey root (.person 0)).dispatch.issues i = none
        simp [World.stopFamily, rootKey, put, parentAt, absent]
      have badBefore : (world (answered true merge)).dispatch.issues i = none := by
        change put w.dispatch.issues 1 ((w.stopFamily rootKey root (.person 0)).dispatch.issues 1) i = none
        simp [put, parentAt, absent]
      cases fault
      · change (w.stopFamily rootKey root (.person 0)).dispatch.issues i = _
        rw [good]
        simp [put, childAt, parentAt]
      · change ((world (answered true merge)).stopFamily childKey related (.person 0)).dispatch.issues i = _
        simp [World.stopFamily, childKey, put, childAt, parentAt, badBefore]

private theorem parentNoChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (parentTail fault merge n).state.native.choice.candidate k since := by
  let before := if fault then (faultParentRetired merge).state 18 else (originalParentRetired merge).state 18
  let after := WorkStop.freed before
  have capture : (parentTail fault merge n).state.native.choice = before.native.choice.capture before.fleet after.fleet := by
    cases fault <;> rfl
  have noSlot : after.fleet.fleet.occupied = [] := by cases fault <;> rfl
  have noIdle : ¬ NativeChoice.idleScope after.fleet k := by
    rintro ⟨_, ⟨_, held, _⟩, _⟩
    rw [noSlot] at held
    cases held
  rw [capture]
  rintro (⟨_, idle⟩ | ⟨ready, _⟩)
  · exact noIdle idle
  · exact noIdle ready.1

private theorem parentFleetIdle (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    Contracts.Proofs.R12b2.NoQueuedNativeWork (parentTail fault merge n).state := by
  let s := (parentTail fault merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, parentNoChoice fault merge n, fun i => (parentMode fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => exact parentEnded fault merge n
    case noWorkOffer =>
      exact Contracts.Proofs.R12b2.noWorkReadyWithoutSources _ (by intro i; cases fault <;> rfl)
        (by intro i; cases fault <;> rfl)
    case noCandidate =>
      intro i x route offer
      have found : (world s).dispatch.issues i = some x := offer.1.1
      rw [parentIssues] at found
      unfold put at found
      have inactive (y : Issue) (k : EscalationKey) : ¬ Admission.Issue.route (y.withStop k (.person 0)) route := by
        cases route
        · intro h; cases h
        · rintro (h | h | h | h) <;> cases h
      split at found
      · cases found
        exact inactive root rootKey offer.2.1
      · split at found
        · cases found
          exact inactive related childKey offer.2.1
        · cases found
    case noOverdue => intro k since absent; cases fault <;> cases absent
    case pendingSettled => intro k duty absent; cases fault <;> cases absent
    case noFailedChild => intro k retry absent; cases fault <;> cases absent
    case noRelease => intro res held; cases fault <;> cases held
    case grantsSettled =>
      intro id res sent blank
      by_cases hit : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 3 (some (⟨3, childKey, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id =
            some res at sent <;> simp [put, hit] at sent
    case workSettled => intro id req sent; cases fault <;> cases sent
    case terminalSettled =>
      intro id req sent blank
      by_cases first : id = 4
      · subst id; cases fault <;> cases blank
      · by_cases second : id = 21
        · subst id
          cases fault
          · cases sent
          · cases blank
        · cases fault
          · change put (fun _ => none) 4 (some stopping) id = some req at sent
            simp [put, first] at sent
          · change put (put (fun _ => none) 4 (some stopping)) 21 (some laterChildCommand) id = some req at sent
            simp [put, first, second] at sent
    all_goals cases fault <;> intros <;> rfl
  all_goals cases fault <;> first | (intros; rfl) | (intro h; cases h)

private theorem parentTick (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep (parentCaseRules fault) (parentTail fault merge n).state (parentTail fault merge n).sender
      .daemon (.fleet .tick) none (parentTail fault merge (n + 1)).state (parentTail fault merge (n + 1)).sender := by
  let s := (parentTail fault merge n).state
  have configured : s.native.limits = some {} := by cases fault <;> rfl
  have empty : s.native.pendingInput = none := by cases fault <;> rfl
  have move := tickNormally s configured (parentFleetIdle fault merge n).noGap (by cases fault <;> rfl) empty
  have step : RuleRunner.Step (parentCaseRules fault) s .daemon (.fleet .tick) (ticked s) := by
    cases fault
    · exact move
    · exact carryFleet .parentOnly move (fun f _ => by
        unfold RuleRunner.Rules.permitsNativeFleet
        rw [configured]
        exact ⟨by unfold RuleRunner.Rules.allowsNormal; rw [empty]; trivial, trivial⟩)
  have nativeFrame : (ticked s).native = s.native :=
    clockNativeFrame s _ configured (by cases fault <;> rfl)
      (fun id _ h => by cases parentEnded fault merge n id _ h)
  have next : ticked s = (parentTail fault merge (n + 1)).state := by
    change { s with fleet := (ticked s).fleet, native := (ticked s).native } = _
    rw [nativeFrame]
    rfl
  exact ⟨next ▸ step, rfl, by cases fault <;> exact Or.inr (Or.inl trivial)⟩

private theorem parentTransportSettled (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    (∀ req, (parentTail fault merge n).sender.offered req = none) ∧
    ∀ req, RuleRunner.RequestRecorded (parentTail fault merge n).state req →
      (parentTail fault merge n).sender.reply req ≠ none := by
  constructor
  · intro req
    by_cases grant : req = .grant 3
    · subst req; cases fault <;> rfl
    by_cases rootReply : req = .terminal 4
    · subst req; cases fault <;> rfl
    by_cases childReply : req = .terminal 21
    · subst req; cases fault <;> rfl
    cases fault
    · change put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
        (.terminal 4) (some ())) (.terminal 4) none req = none
      simp [put, grant, rootReply]
    · change put (put (put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
        (.terminal 4) (some ())) (.terminal 4) none) (.terminal 21) (some ())) (.terminal 21) none req = none
      simp [put, grant, rootReply, childReply]
  · intro req stored blank
    cases req with
    | work id | parent id => cases fault <;> exact stored rfl
    | grant id =>
      by_cases hit : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;> apply stored <;>
          change put (fun _ => none) 3 (some (⟨3, childKey, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none <;>
          simp [put, hit]
    | terminal id =>
      by_cases first : id = 4
      · subst id; cases fault <;> cases blank
      · by_cases second : id = 21
        · subst id
          cases fault
          · exact stored rfl
          · cases blank
        · cases fault <;> apply stored
          · change put (fun _ => none) 4 (some stopping) id = none
            simp [put, first]
          · change put (put (fun _ => none) 4 (some stopping)) 21 (some laterChildCommand) id = none
            simp [put, first, second]

private theorem parentSettled (fault : Bool) (merge : OpaqueMerge.State) :
    Contracts.Proofs.R12b2.SettledCuts (parentCaseRules fault) (parentTail fault merge) := by
  refine ⟨parentTick fault merge, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, ?_, ?_⟩
  · intro n part selects need
    let frame := parentFleetIdle fault merge n
    have profile : Contracts.Proofs.R12b2.SettledProfile (parentCaseRules fault) := by
      cases fault
      · exact ⟨Or.inl rfl, rfl, rfl⟩
      · exact ⟨Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inr (Or.inl rfl)))))), rfl, rfl⟩
    have empty : (fleet (parentTail fault merge n).state).occupied = [] := by cases fault <;> rfl
    exact Contracts.Proofs.R12b2.noNeededNativeWithProfile profile _ frame
      (Contracts.Proofs.R12b2.noSettledLaunchWithNoSlot profile frame.toNoQueuedFleetWork empty)
      (by intro id; cases fault <;> rfl) need _
  · intro n selects need
    exact Contracts.Proofs.R12b2.noScopedHandlerOutsideDrain _
      (fun i => (parentMode fault merge n i).2) (by intro _ _ h; cases fault <;> cases h)
      (Contracts.Proofs.R12b2.noRejectionWithoutDecision _ (by intro i; cases fault <;> rfl)) need
  · intro n part action _
    exact Contracts.Proofs.R12b2.noSenderAfterSettlingRequests _ _ (parentTransportSettled fault merge n).1
      (parentTransportSettled fault merge n).2
  · intro n duty attempt
    apply Contracts.Proofs.R12b2.noOfferingWithoutArchitect
    intro k id current
    cases parentEnded fault merge n id _ current.2
  · intro n ep h
    cases fault <;> cases h

#print axioms parentSettled

private def parentEvent (fault : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 13 then delayEvent false n else
  match n with
  | 14 => if fault then .fleet WorkStop.submit else .fleet .tick
  | 15 => if fault then .fleet WorkStop.answer else .fleet .tick
  | 16 => .ingress (.stopFeed childStop)
  | 17 => .applyStop childStop
  | 18 => .fleet WorkStop.release
  | 19 => .sender (.offer (.grant 3))
  | 20 => .sender (.arrive (.grant 3))
  | 21 => .sender (.receive (.grant 3))
  | 22 => .sender (.offer (.terminal 4))
  | 23 => .sender (.arrive (.terminal 4))
  | 24 => .sender (.receive (.terminal 4))
  | 25 => if fault then .sender (.offer (.terminal 21)) else .fleet .tick
  | 26 => if fault then .sender (.arrive (.terminal 21)) else .fleet .tick
  | 27 => if fault then .sender (.receive (.terminal 21)) else .fleet .tick
  | _ => .fleet .tick

private def parentOwner (fault : Bool) (n : Nat) : Part :=
  if n < 13 then delayOwner n else
  match n with
  | 14 | 26 | 27 => if fault then .agent else .daemon
  | 15 | 25 => if fault then .dispatch else .daemon
  | 19 | 22 => .dispatch
  | 23 | 24 => .agent
  | _ => .daemon

private def parentSender (fault : Bool) : Nat → Option RuleRunner.SenderAction
  | 19 => some (.offer (.grant 3))
  | 20 => some (.arrive (.grant 3))
  | 21 => some (.receive (.grant 3))
  | 22 => some (.offer (.terminal 4))
  | 23 => some (.arrive (.terminal 4))
  | 24 => some (.receive (.terminal 4))
  | 25 => if fault then some (.offer (.terminal 21)) else none
  | 26 => if fault then some (.arrive (.terminal 21)) else none
  | 27 => if fault then some (.receive (.terminal 21)) else none
  | _ => none

private def parentEntries (n : Nat) : Option Input :=
  if n < 13 then delayEntries n else
  match n with
  | 14 => some (.agent WorkStop.submit)
  | 16 => some (.stopFeed childStop)
  | 20 => some (.senderAccepted (.grant 3))
  | 23 => some (.senderAccepted (.terminal 4))
  | 26 => some (.senderAccepted (.terminal 21))
  | _ => none

private def parentTakes (fault : Bool) (n : Nat) : Bool := fault || n != 26
private def parentScript (fault : Bool) : InputTrace := sampleScript parentEntries (parentTakes fault) {}

local macro "split_parent_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem parentMandatory (fault : Bool) (n : Nat) (entry : Input)
    (listed : parentEntries n = some entry) (mandatory : ¬ ResponseInput entry) : parentTakes fault n = true := by
  split_parent_sample n <;> cases fault <;> first | rfl | (cases listed; exact (mandatory trivial).elim)

private theorem parentPrefixLabels (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < 28) :
    (settledParent fault merge).event n = parentEvent fault n ∧
    (settledParent fault merge).owner n = parentOwner fault n ∧
    (settledParent fault merge).senderEvent n = parentSender fault n := by
  split_parent_sample n <;> cases fault <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem parentCausal {rules : Rules} (r : Runner rules) (fault : Bool)
    (events : ∀ n, r.event n = parentEvent fault n) (owners : ∀ n, r.owner n = parentOwner fault n)
    (senders : ∀ n, r.senderEvent n = parentSender fault n) (configured : (r.state 0).native.limits = some {})
    (started : StartSent r 5 3 childKey) (stopped : NewStop r (if fault then 15 else 12) childStop)
    (grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none)
    (terminal : RuleRunner.DurableReply (r.state 13) (.terminal 4) ≠ none)
    (childReply : fault = true → RuleRunner.DurableReply (r.state 16) (.terminal 21) ≠ none) :
    CausalInputs r (parentScript fault) := by
  have native : NativeInputsFit r (parentScript fault) := by
    constructor
    · intro n entry found
      rw [events] at found
      split_parent_sample n <;> cases fault <;> cases found <;> rfl
    · intro n entry typed found
      rw [events]
      split_parent_sample n <;> cases fault <;> cases found <;> first | rfl | cases typed
  refine ⟨⟨native, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (parentMandatory fault), sampleScriptListed, sampleScriptOrdered, configured⟩, ?_, ?_, ?_⟩
  · intro n id
    rw [events]
    split_parent_sample n <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n receipt
    rw [events]
    split_parent_sample n <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_parent_sample n <;> cases fault <;> cases seen <;> exact ⟨6, by decide, rfl⟩
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_parent_sample n <;> cases fault <;> cases seen
  · intro n ep seen
    unfold Seen at seen
    rw [events] at seen
    split_parent_sample n <;> cases fault <;> cases seen
  · intro n ep
    rw [events]
    split_parent_sample n <;> cases fault <;> constructor <;> intro h <;> cases h
  · intro n id lost
    rw [events] at lost
    split_parent_sample n <;> cases fault <;> cases lost
  · intro n disconnected
    rw [events] at disconnected
    split_parent_sample n <;> cases fault <;> cases disconnected
  · intro n e sender owner label
    rw [senders] at sender
    rw [owners] at owner
    rw [events] at label
    split_parent_sample n <;> cases fault <;> try cases sender <;> try cases owner <;> cases label <;> rfl
  · intro n req arrival
    rw [senders] at arrival
    split_parent_sample n <;> cases fault <;> cases arrival <;> rfl
  · intro n req lost
    rw [senders] at lost
    split_parent_sample n <;> cases fault <;> cases lost
  · intro n req silent
    rw [senders] at silent
    split_parent_sample n <;> cases fault <;> cases silent
  · intro n e controller _
    rw [owners] at controller
    split_parent_sample n <;> cases fault <;> cases controller
  · intro n e dispatch seen command
    unfold Seen at seen
    rw [owners] at dispatch
    rw [events] at seen
    split_parent_sample n <;> cases fault <;> try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound
    rw [events] at inbound
    split_parent_sample n <;> cases fault <;> cases inbound <;> exact ⟨5, by decide, _, started⟩
  · intro n receipt inbound
    rw [events] at inbound
    split_parent_sample n <;> cases fault <;> cases inbound <;> exact ⟨_, by decide, stopped⟩
  · intro n req arrived
    split_parent_sample n <;> cases fault <;> cases arrived <;>
      first | exact ⟨4, by decide, grant⟩ | exact ⟨13, by decide, terminal⟩ | exact ⟨16, by decide, childReply rfl⟩

private theorem parentBootAndInputs {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 28, r.state n = (settledParent fault merge).state n)
    (sender : r.sender 0 = {}) (events : ∀ n, r.event n = parentEvent fault n)
    (owners : ∀ n, r.owner n = parentOwner fault n)
    (transport : ∀ n, r.senderEvent n = parentSender fault n) :
    Boots r ∧ CausalInputs r (parentScript fault) := by
  have boot : Boots r := by
    unfold Boots
    rw [states 0 (by decide)]
    cases fault <;>
      exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), sender, rfl⟩
  have limits : (r.state 0).native.limits = some {} := by rw [states 0 (by decide)]; cases fault <;> rfl
  have started : StartSent r 5 3 childKey := by
    unfold StartSent Seen
    rw [events, states 6 (by decide)]
    cases fault <;> exact ⟨rfl, rfl, rfl⟩
  have childEnd : NewStop r (if fault then 15 else 12) childStop := by
    cases fault
    · change NewStop r 12 childStop
      unfold NewStop
      rw [owners, states 12 (by decide), states 13 (by decide)]
      exact ⟨rfl, related, related.withStop childKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
    · change NewStop r 15 childStop
      unfold NewStop
      rw [owners, states 15 (by decide), states 16 (by decide)]
      exact ⟨rfl, related, related.withStop childKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have grant : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none := by
    rw [states 4 (by decide)]
    cases fault <;> intro h <;> cases h
  have terminal : RuleRunner.DurableReply (r.state 13) (.terminal 4) ≠ none := by
    rw [states 13 (by decide)]
    cases fault <;> intro h <;> cases h
  have childReply (selected : fault = true) : RuleRunner.DurableReply (r.state 16) (.terminal 21) ≠ none := by
    subst fault
    rw [states 16 (by decide)]
    intro h; cases h
  exact ⟨boot, parentCausal r fault events owners transport limits started childEnd grant terminal childReply⟩

private theorem parentCarry (fault : Bool) (merge : OpaqueMerge.State) : (settledParent fault merge).ReleaseCarry := by
  intro n before ep active _
  split_parent_sample n <;> cases fault <;> first | omega | cases active

private theorem parentMatchedArrivals (good : Runner Original) (bad : Runner onlyParent)
    (unoffered : ∀ n ≤ 26, RuleRunner.DurableReply (good.state n) (.terminal 21) = none) :
    MatchedArrivals (parentScript false) (parentScript true) 12 true ∧
    CausalArrivals good bad (parentScript false) (parentScript true) := by
  have same (n : Nat) (other : n ≠ 26) : (parentScript false).at n = (parentScript true).at n := by
    simp [parentScript, parentTakes, other]
  have blank : (parentScript false).at 26 = none := rfl
  have accepted : (parentScript true).at 26 = some (.senderAccepted (.terminal 21)) := rfl
  refine ⟨?_, ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩⟩
  · apply sampleScriptMatches
    · intro n early
      have other : n ≠ 26 := by omega
      simp [parentTakes, other]
    · intro n e listed mandatory
      exact parentMandatory false n e listed mandatory
  · intro n id atN _
    by_cases hit : n = 26
    · subst n; rw [blank] at atN; cases atN
    · exact (same n hit).symm
  · intro n id atN _
    by_cases hit : n = 26
    · subst n; rw [accepted] at atN; cases atN
    · exact same n hit
  · intro n req atN _
    by_cases hit : n = 26
    · subst n; rw [blank] at atN; cases atN
    · exact (same n hit).symm
  · intro n req atN hasReply
    by_cases hit : n = 26
    · subst n
      rw [accepted] at atN
      cases atN
      obtain ⟨m, earlier, reply⟩ := hasReply
      exact (reply (unoffered m earlier)).elim
    · exact same n hit
  · intro n receipt atN _
    by_cases hit : n = 26
    · subst n; rw [blank] at atN; cases atN
    · exact (same n hit).symm
  · intro n receipt atN _
    by_cases hit : n = 26
    · subst n; rw [accepted] at atN; cases atN
    · exact same n hit
  · intro n d id atN _
    by_cases hit : n = 26
    · subst n; rw [blank] at atN; cases atN
    · exact (same n hit).symm
  · intro n d id atN _
    by_cases hit : n = 26
    · subst n; rw [accepted] at atN; cases atN
    · exact same n hit

structure ParentCascadePair (merge : OpaqueMerge.State) where
  good : Runner Original
  bad : Runner onlyParent
  goodBoot : Boots good
  badBoot : Boots bad
  goodInputs : CausalInputs good (parentScript false)
  badInputs : CausalInputs bad (parentScript true)
  fixed : bad.originalUntil = 0
  goodFair : Temporal good
  badFair : Temporal bad
  matchedScripts : MatchedArrivals (parentScript false) (parentScript true) 12 true
  causalMatches : CausalArrivals good bad (parentScript false) (parentScript true)
  states : ∀ n ≤ 28, good.state n = (originalParentSettledPrefix merge).state n ∧
    bad.state n = (faultParentSettledPrefix merge).state n ∧
    good.sender n = (originalParentSettledPrefix merge).sender n ∧
    bad.sender n = (faultParentSettledPrefix merge).sender n
  labels : ∀ n, good.event n = parentEvent false n ∧ bad.event n = parentEvent true n ∧
    good.owner n = parentOwner false n ∧ bad.owner n = parentOwner true n ∧
    good.senderEvent n = parentSender false n ∧ bad.senderEvent n = parentSender true n

theorem matchedParentOnlyCascade (merge : OpaqueMerge.State) : Nonempty (ParentCascadePair merge) := by
  obtain ⟨a, b, fa, fb, _, fixed, states, before, after, _⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair (settledParent false merge) (settledParent true merge)
      (parentSettled false merge) (parentSettled true merge) ⟨rfl, rfl⟩ ⟨rfl, rfl⟩
      (parentCarry false merge) (parentCarry true merge)
  have labels (n : Nat) : a.event n = parentEvent false n ∧ b.event n = parentEvent true n ∧
      a.owner n = parentOwner false n ∧ b.owner n = parentOwner true n ∧
      a.senderEvent n = parentSender false n ∧ b.senderEvent n = parentSender true n := by
    by_cases early : n < 28
    · obtain ⟨ae, ao, as⟩ := parentPrefixLabels false merge n early
      obtain ⟨be, bo, bs⟩ := parentPrefixLabels true merge n early
      obtain ⟨al, bl, ap, bp, ad, bd⟩ := before n early
      exact ⟨al.trans ae, bl.trans be, ap.trans ao, bp.trans bo, ad.trans as, bd.trans bs⟩
    · have idx : n = 28 + (n - 28) := by omega
      have quiet : parentEvent false n = .fleet .tick ∧ parentEvent true n = .fleet .tick ∧
          parentOwner false n = .daemon ∧ parentOwner true n = .daemon ∧
          parentSender false n = none ∧ parentSender true n = none := by
        split_parent_sample n <;> first | omega | exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2.1, quiet.2.2.2.1, quiet.2.2.2.2.1, quiet.2.2.2.2.2]
      simpa only [← idx] using after (n - 28)
  obtain ⟨bootA, fitA⟩ := parentBootAndInputs a false merge (fun n h => (states n h).1)
    (states 0 (by decide)).2.2.1 (fun n => (labels n).1)
    (fun n => (labels n).2.2.1) (fun n => (labels n).2.2.2.2.1)
  obtain ⟨bootB, fitB⟩ := parentBootAndInputs b true merge (fun n h => (states n h).2.1)
    (states 0 (by decide)).2.2.2 (fun n => (labels n).2.1)
    (fun n => (labels n).2.2.2.1) (fun n => (labels n).2.2.2.2.2)
  have unoffered (n : Nat) (early : n ≤ 26) : RuleRunner.DurableReply (a.state n) (.terminal 21) = none := by
    rw [(states n (by omega)).1]
    split_parent_sample n <;> first | rfl | omega
  obtain ⟨agrees, causal⟩ := parentMatchedArrivals a b unoffered
  exact ⟨⟨a, b, bootA, bootB, fitA, fitB, fixed, fa, fb, agrees, causal, states, labels⟩⟩

private def KeepsCut {a b : Rules} {left right : Nat}
    (p : Prefix a left) (q : Prefix b right) (cut : Nat) : Prop :=
  ∀ n ≤ cut, p.state n = q.state n ∧ p.sender n = q.sender n

private theorem KeepsCut.trans {a b c : Rules} {na nb nc cut : Nat}
    {p : Prefix a na} {q : Prefix b nb} {s : Prefix c nc}
    (one : KeepsCut p q cut) (two : KeepsCut q s cut) : KeepsCut p s cut := by
  intro n early
  exact ⟨(one n early).1.trans (two n early).1, (one n early).2.trans (two n early).2⟩

private theorem KeepsCut.append {rules other : Rules} {cut size length : Nat}
    {p : Prefix rules size} {target : Prefix other length} {part label next}
    {move : RuleRunner.Step rules (p.state size) part label next}
    {allowed : RuleRunner.NativeUrgency.permits rules (p.state size) label}
    (bound : cut ≤ size) (prior : KeepsCut p target cut) :
    KeepsCut (appendNative p part label next move allowed) target cut :=
  KeepsCut.trans (fun _ h =>
    ⟨Contracts.Proofs.R12b2.appendNativeState p move allowed (Nat.le_trans h bound),
     Contracts.Proofs.R12b2.appendNativeSender p move allowed (Nat.le_trans h bound)⟩) prior

private theorem KeepsCut.exit {profile : TimedFleet.Audit.Variant} {other : Rules} {cut size length : Nat}
    {p : Prefix { fleet := profile } size} {target : Prefix other length} {id}
    {ready : WorkStop.CanFree (p.state size)}
    {transport : WorkStop.StoppedTransport id (WorkStop.freed (p.state size))}
    {unsent : p.sender size = {}}
    (bound : cut ≤ size) (prior : KeepsCut p target cut) :
    KeepsCut (WorkStop.appendExit profile p id ready transport unsent) target cut :=
  KeepsCut.trans (fun _ h => WorkStop.appendExitFrame profile p id ready transport unsent (Nat.le_trans h bound)) prior

private theorem KeepsCut.receipt {profile : TimedFleet.Audit.Variant} {other : Rules} {cut size length : Nat}
    {p : Prefix { fleet := profile } size} {target : Prefix other length} {req reply}
    {nonWork : ∀ id, req ≠ .work id} {recorded : RuleRunner.RequestRecorded (p.state size) req}
    {durable : RuleRunner.DurableReply (p.state size) req = some reply}
    {empty : (p.state size).native.pendingInput = none}
    {fresh : (p.sender size).reply req = none} {quiet : (p.sender size).offered req = none}
    {unseen : (p.sender size).arrived req = none}
    (bound : cut ≤ size) (prior : KeepsCut p target cut) :
    KeepsCut (WorkStop.appendReceipt profile p req reply nonWork recorded durable empty fresh quiet unseen) target cut :=
  KeepsCut.trans (fun _ h =>
    WorkStop.appendReceiptFrame profile p req reply nonWork recorded durable empty fresh quiet unseen (Nat.le_trans h bound)) prior

private theorem parentGoodSharedCut (merge : OpaqueMerge.State) :
    KeepsCut (originalParentSettledPrefix merge) (submittedPrefix merge) 12 := by
  unfold originalParentSettledPrefix originalParentCommonReceipts originalParentRetired
    parentOriginalChildCommandPrefix parentOriginalBeforeChild parentArm13
  iterate 3 refine KeepsCut.append (by decide) ?_
  refine KeepsCut.exit (by decide) ?_
  iterate 6 refine KeepsCut.append (by decide) ?_
  exact fun _ _ => ⟨rfl, rfl⟩

private theorem parentBadSharedCut (merge : OpaqueMerge.State) :
    KeepsCut (faultParentSettledPrefix merge) (faultSubmittedPrefix .parentOnly merge) 12 := by
  unfold faultParentSettledPrefix faultParentCommonReceipts faultParentRetired
    parentOnlyChildCommandPrefix parentFaultBeforeChild parentOnlyPrefix
  refine KeepsCut.receipt (by decide) ?_
  refine KeepsCut.exit (by decide) ?_
  iterate 6 refine KeepsCut.append (by decide) ?_
  exact fun _ _ => ⟨rfl, rfl⟩

private theorem parentSubmittedShared (merge : OpaqueMerge.State) :
    KeepsCut (submittedPrefix merge) (faultSubmittedPrefix .parentOnly merge) 12 := by
  intro n early
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | omega | exact ⟨rfl, rfl⟩

/-- The histories share their state, sender state and labels before the
parent commits. The later fallback is outside the selected observation. -/
theorem ParentCascadePair.controlFrame {merge : OpaqueMerge.State} (pair : ParentCascadePair merge) :
    (∀ n ≤ 12, pair.good.state n = pair.bad.state n ∧ pair.good.sender n = pair.bad.sender n) ∧
    (∀ n < 12, pair.good.owner n = pair.bad.owner n ∧ pair.good.event n = pair.bad.event n ∧
      pair.good.senderEvent n = pair.bad.senderEvent n) := by
  constructor
  · intro n early
    obtain ⟨ga, ba, gs, bs⟩ := pair.states n (by omega)
    obtain ⟨a, sa⟩ := parentGoodSharedCut merge n early
    obtain ⟨b, sb⟩ := parentBadSharedCut merge n early
    obtain ⟨ab, sources⟩ := parentSubmittedShared merge n early
    exact ⟨ga.trans (a.trans (ab.trans (ba.trans b).symm)),
      gs.trans (sa.trans (sources.trans (bs.trans sb).symm))⟩
  · intro n early
    obtain ⟨a, b, pa, pb, sa, sb⟩ := pair.labels n
    have sameEvents : parentEvent false n = parentEvent true n := by
      unfold parentEvent
      rw [ite_eq_left (show n < 13 from by omega), ite_eq_left (show n < 13 from by omega)]
    have sameOwners : parentOwner false n = parentOwner true n := by
      unfold parentOwner
      rw [ite_eq_left (show n < 13 from by omega), ite_eq_left (show n < 13 from by omega)]
    have sameSenders : parentSender false n = parentSender true n := by
      rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
    exact ⟨pa.trans (sameOwners.trans pb.symm), a.trans (sameEvents.trans b.symm),
      sa.trans (sameSenders.trans sb.symm)⟩

#print axioms ParentCascadePair.controlFrame

#print axioms matchedParentOnlyCascade

/-- The out-of-band child stop comes after the violating sample, so later
retirement in the mutant cannot make the earlier cascade conforming. -/
theorem matchedParentOnlyViolation (merge : OpaqueMerge.State) :
    ∃ pair : ParentCascadePair merge,
      NewStop pair.good 12 parentStop ∧ NewStop pair.bad 12 parentStop ∧
      (world (pair.good.state 13)).dispatch.issues 0 = some (related.withStop childKey (.person 0)) ∧
      (world (pair.bad.state 13)).dispatch.issues 0 = some related ∧
      (world (pair.bad.state 13)).daemon.attempts 3 = some { pending with phase := .running } ∧
      (world (pair.good.state 18)).daemon.attempts 3 = some { pending with phase := .ended } ∧
      (parentScript false).at 14 = some (.agent WorkStop.submit) ∧
      (parentScript true).at 14 = some (.agent WorkStop.submit) ∧
      ¬ laterChildCommand.submittable (world (pair.good.state 14)) ∧
      (fleet (pair.good.state 15)).finalRequests 21 = none ∧
      (fleet (pair.bad.state 15)).finalRequests 21 = some laterChildCommand ∧
      ¬ (singleOwnership pair.bad ∧ r9B pair.bad (project pair.bad (parentScript true)) ∧
        ParentStop pair.bad ∧ Retirement pair.bad (project pair.bad (parentScript true))) := by
  obtain ⟨pair⟩ := matchedParentOnlyCascade merge
  have goodStop : NewStop pair.good 12 parentStop := by
    unfold NewStop
    rw [(pair.labels 12).2.2.1, (pair.states 12 (by decide)).1, (pair.states 13 (by decide)).1]
    exact ⟨rfl, root, root.withStop rootKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have badStop : NewStop pair.bad 12 parentStop := by
    unfold NewStop
    rw [(pair.labels 12).2.2.2.1, (pair.states 12 (by decide)).2.1, (pair.states 13 (by decide)).2.1]
    exact ⟨rfl, root, root.withStop rootKey (.person 0), rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have missed : (world (pair.bad.state 13)).dispatch.issues 0 = some related := by
    rw [(pair.states 13 (by decide)).2.1]; rfl
  refine ⟨pair, goodStop, badStop, ?_, missed, ?_, ?_, rfl, rfl, ?_, ?_, ?_, ?_⟩
  · rw [(pair.states 13 (by decide)).1]; rfl
  · rw [(pair.states 13 (by decide)).2.1]; rfl
  · rw [(pair.states 18 (by decide)).1]; rfl
  · rw [(pair.states 14 (by decide)).1]
    exact (sameOldChildCommandOnlyMutantCanSubmit merge).1
  · rw [(pair.states 15 (by decide)).1]; rfl
  · rw [(pair.states 15 (by decide)).2.1]; rfl
  · exact untouchedChildRefutesCascade (w := cascadeProbe) (by decide)
      (by rw [(pair.states 12 (by decide)).2.1]; rfl)
      (by rw [(pair.states 12 (by decide)).2.1]; rfl) (by decide) badStop rfl missed

private theorem originalCascadeScenario :
    CertifiedOriginal Temporal (fun r b => singleOwnership r ∧ r9B r b ∧ ParentStop r ∧ Retirement r b) := by
  intro r input boot fit fair
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := fit.1
  exact ⟨Ownership.singleOwner r, Contracts.Proofs.R12b2.originalR9B r input boot fit fair,
    Ownership.parentStop r, Contracts.Proofs.R12a.originalRetirement r configured (project r input)⟩

theorem exactParentOnly (merge : OpaqueMerge.State) : r12_25_parentLeavesChild := by
  obtain ⟨pair, goodStop, badStop, goodChild, badChild, badRunning, goodEnded, _, _, _, _, _, fails⟩ :=
    matchedParentOnlyViolation merge
  obtain ⟨states, edges⟩ := pair.controlFrame
  refine ⟨Contracts.Proofs.R12b2.fleetOnlyFault (by decide), originalCascadeScenario,
    pair.good, pair.bad, parentScript false, parentScript true, 12, cascadeProbe, pair.goodBoot, pair.badBoot,
    pair.goodInputs, pair.badInputs, pair.fixed, pair.matchedScripts, pair.causalMatches, states, edges,
    pair.goodFair, pair.badFair, ?_, ?_, ⟨goodStop, goodChild, 18, by decide, goodEnded⟩,
    ⟨badStop, badChild, badRunning⟩,
    originalCascadeScenario pair.good _ pair.goodBoot pair.goodInputs pair.goodFair, fails⟩
  · change (0 : IssueId) ≠ 1 ∧ (world (pair.good.state 12)).dispatch.parents 0 = some 1 ∧
      (world (pair.good.state 12)).dispatch.issues 0 = some related ∧ related.row.status ≠ .done ∧
      (world (pair.good.state 12)).daemon.attempts 3 = some ⟨childKey, .architect, .running⟩
    rw [(pair.states 12 (by decide)).1]
    exact ⟨by decide, rfl, rfl, by decide, rfl⟩
  · change (0 : IssueId) ≠ 1 ∧ (world (pair.bad.state 12)).dispatch.parents 0 = some 1 ∧
      (world (pair.bad.state 12)).dispatch.issues 0 = some related ∧ related.row.status ≠ .done ∧
      (world (pair.bad.state 12)).daemon.attempts 3 = some ⟨childKey, .architect, .running⟩
    rw [(pair.states 12 (by decide)).2.1]
    exact ⟨by decide, rfl, rfl, by decide, rfl⟩

#print axioms originalCascadeScenario
#print axioms exactParentOnly

#print axioms matchedParentOnlyViolation

#print axioms parentOnlySameFallbackFeed

#print axioms parentOnlyChildCommandPrefix

#print axioms sameOldChildCommandOnlyMutantCanSubmit

#print axioms parentOnlyForkRefutesCascade

#print axioms cascadeFeedCanMissRetirementBound

#print axioms bootedCascadeFork

end Engine.V7.Proofs.R12b2.Cascade
