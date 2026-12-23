import Engine.Proofs.R12b.ReplayLaunch
import Engine.Proofs.R12b.ReplayCut
import Engine.Proofs.FairContinuation.All

noncomputable section

namespace Engine.V7.Proofs.R12b.ReplayTrace

open Engine.V6 Contracts TimedFleet

private def active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def awakeAttempt : Attempt := ⟨key, .architect, .running⟩
private def launchTicket : StartClock := ⟨key, .architect, 1⟩
private def stop : TerminalRequest := .stop key (.person 0) 0 3
private def receipt : StopReceipt := ⟨key, .person 0, 1⟩
private def parked := active.withStop key (.person 0)
private def submitLabel : TimedFleet.Event := .base (.terminal (.submit 4))
private def stopLabel : TimedFleet.Event := .base (.terminal (.answer 4))
private def resumeLabel : TimedFleet.Event := .base (.engine (.engine (.resumed 0)))

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State := {
  (sent merge) with
  native := (sent merge).native.ingest (sent merge).fleet.now (.ready 3) }

private def awakeWorld (merge : OpaqueMerge.State) : World := {
  (world (buffered merge)) with daemon := { (world (buffered merge)).daemon with
    attempts := put (world (buffered merge)).daemon.attempts 3 (some awakeAttempt)
    architectAuthority := put (world (buffered merge)).daemon.architectAuthority key (some 3) } }
private def awakeFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  NativeTiming.acceptReady (buffered merge).fleet 3 launchTicket (awakeWorld merge)
private def awake (merge : OpaqueMerge.State) : RuleRunner.State := {
  (buffered merge) with
  fleet := awakeFleet merge
  native := { (buffered merge).native.captureFleet (buffered merge).fleet (.connected 3) (awakeFleet merge) with
    pendingInput := none } }

private theorem readyConsumesWith (merge : OpaqueMerge.State) (v : GapControls.Variant)
    (cursor : Option GapControls.Cursor) :
    RuleRunner.Step (gapRules v) { buffered merge with gap := cursor } .daemon (.acceptReady 3)
      { awake merge with gap := cursor } := by
  let s := { buffered merge with gap := cursor }
  have ready : (gapRules v).authorizesReady s launchTicket :=
    ⟨Or.inl ⟨active, rfl, rfl, Or.inl rfl⟩, Or.inr ((gapRules v).permitsEpochZero _ _ rfl)⟩
  have fired : Move (world s) .daemon (.receiveRunning 3) (awakeWorld merge) :=
    .receiveRunning _ _ ⟨key, .architect, .pending⟩ active rfl rfl rfl rfl rfl
  have drain : (gapRules v).permitsDrainFleet s (.connected 3) (awakeFleet merge) := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> try cases committed
      by_cases exactId : id = 3
      · subst id
        have exactIssue : i = 0 := by
          change decide (0 = i ∧ some awakeAttempt = some awakeAttempt) = true at committed
          simpa [eq_comm] using committed
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro effect found
        have same : (⟨3, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
        subst effect
        exact ⟨active, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
      · simp [NativeDrain.captureCommit, Ne.symm exactId] at committed
  exact .acceptReady s 3 launchTicket _ rfl ⟨rfl, rfl, rfl⟩ rfl ready (show 0 < 1 by decide) fired
    (by intro _ bound; cases bound) drain

private theorem readyConsumes (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (buffered merge) .daemon (.acceptReady 3) (awake merge) :=
  readyConsumesWith merge v (buffered merge).gap

/-- The same configured launch without a gap cursor. It reaches a real
running architect before any authored work or ask is introduced. -/
def configuredArchitect (merge : OpaqueMerge.State) : RuleRunner.State :=
  { awake merge with gap := none }

def configuredReady (merge : OpaqueMerge.State) : RuleRunner.State :=
  { buffered merge with gap := none }

theorem configuredArchitectStarts (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (RuleRunner.grantLaunchState merge 6) .daemon
      (.ingress (.ready 3)) (configuredReady merge) ∧
    RuleRunner.Step Original (configuredReady merge) .daemon (.acceptReady 3) (configuredArchitect merge) :=
  ⟨.ingress _ (.ready 3) rfl, readyConsumesWith merge .original none⟩

#print axioms configuredArchitectStarts

private def offline (merge : OpaqueMerge.State) :=
  { caughtUp merge with connected := false }
private def detached (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := awake merge
  { s with gap := some (offline merge), native := s.native.captureGap s.fleet .disconnect s.fleet }

private theorem disconnect (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (awake merge) .daemon (.gap .disconnect) (detached merge) := by
  let s := awake merge
  let gap := (caughtUp merge).withFleet s.fleet
  have offlineStep : GapControls.Step v gap .daemon .disconnect { gap with connected := false } :=
    .disconnect _ rfl
  exact RuleRunner.Step.gap (rules := gapRules v) (p := .daemon) (e := .disconnect)
    (t := { gap with connected := false }) (cursor := caughtUp merge) s rfl offlineStep
    (by intro _ bound; cases bound) trivial trivial trivial

private def captured (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State)
    (cursor : GapControls.Cursor) (p : Part) : RuleRunner.State :=
  { s with
    fleet := t
    native := s.native.captureFleet s.fleet e t
    gap := some ((cursor.withFleet s.fleet).afterFleet p t).cursor }

private theorem trackedFleet {s : RuleRunner.State} {t : TimedFleet.State} {cursor p e}
    (v : GapControls.Variant) (online : p ≠ .daemon ∨ cursor.connected = true) (known : s.gap = some cursor)
    (configured : s.native.limits.isSome = true) (unattached : s.modeIssue = none)
    (actual : TimedFleet.Step s.fleet p e t) (guard : (cursor.withFleet s.fleet).actGuard e)
    (native : (gapRules v).permitsNativeFleet s e t) (drain : (gapRules v).permitsDrainFleet s e t) :
    RuleRunner.Step (gapRules v) s p (.gap (.fleet e)) (captured s e t cursor p) := by
  have step : GapControls.Step v (cursor.withFleet s.fleet) p (.fleet e)
      ((cursor.withFleet s.fleet).afterFleet p t) := .native _ actual online (Or.inl guard)
  have mode : s.keepsModeAt (.gap (.fleet e)) t := by
    intro _ h
    rw [unattached] at h
    cases h
  cases hasLimits : s.native.limits with
  | none => simp [hasLimits] at configured
  | some limits =>
    have raw := RuleRunner.Step.gap (rules := gapRules v) s known step mode (Or.inl rfl)
      (by simpa only [RuleRunner.Rules.permitsNativeGap, hasLimits, GapControls.State.afterFleet] using native)
      (by simpa only [RuleRunner.Rules.permitsDrainGap, hasLimits, GapControls.State.afterFleet] using drain)
    simpa only [captured, RuleRunner.NativeState.captureGap, hasLimits, GapControls.State.afterFleet] using raw

private def submittedFleet (merge : OpaqueMerge.State) : TimedFleet.State := {
  (detached merge).fleet with fleet := { (fleet (detached merge)) with
    finalRequests := put (fleet (detached merge)).finalRequests 4 (some stop) } }
private def submitted (merge : OpaqueMerge.State) :=
  captured (detached merge) submitLabel (submittedFleet merge) (offline merge) .agent

private theorem submitWhileOffline (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (detached merge) .agent (.gap (.fleet submitLabel)) (submitted merge) := by
  let s := detached merge
  let f := submittedFleet merge
  have authorized : stop.submittable (world s) := ⟨active, rfl, rfl, rfl, rfl, by intro _ h; cases h⟩
  have submit : TimedFleet.Step s.fleet .agent submitLabel f :=
    .base s.fleet .agent (.terminal (.submit 4)) _
      (.terminal s.fleet.fleet .agent (.submit 4) _
        (.submit s.fleet.fleet.terminal 4 stop rfl authorized) trivial) trivial trivial
  have drain : (gapRules v).permitsDrainFleet s submitLabel f := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> try cases captured
      by_cases exactId : id = 4
      · subst id
        by_cases exactIssue : i = 0
        · subst i
          have same : (⟨4, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
          subst effect
          exact ⟨rfl, rfl, active, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩
        · change (if decide (0 = i) then _ else none) = some effect at captured
          simp [Ne.symm exactIssue] at captured
      · change (if decide (4 = id ∧ _) && _ then _ else none) = some effect at captured
        simp [Ne.symm exactId] at captured
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> cases committed
  exact trackedFleet v (Or.inl (by decide)) rfl rfl rfl submit trivial ⟨trivial, trivial⟩ drain

private def stoppedWorld (merge : OpaqueMerge.State) := (world (submitted merge)).stopFamily key active (.person 0)
private def stoppedFleet (merge : OpaqueMerge.State) : TimedFleet.State := {
  (submitted merge).fleet with fleet := { (fleet (submitted merge)) with
    engine := { (fleet (submitted merge)).engine with world := stoppedWorld merge }
    finalReplies := put (fleet (submitted merge)).finalReplies 4 (some .committed) } }
private def stopped (merge : OpaqueMerge.State) :=
  captured (submitted merge) stopLabel (stoppedFleet merge) (offline merge) .dispatch

private theorem stoppedRows (merge : OpaqueMerge.State) (i : IssueId) (x : Issue)
    (found : (world (submitted merge)).dispatch.issues i = some x) :
    ∃ row, (stoppedWorld merge).dispatch.issues i = some row ∧ row.modeEpoch = x.modeEpoch ∧ row.stepless = x.stepless := by
  by_cases same : i = 0
  · subst i
    have equal : active = x := Option.some.inj found
    subst x
    exact ⟨parked, rfl, rfl, rfl⟩
  · change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some active) i = some x at found
    simp [put, same] at found

private theorem stopWhileOffline (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (submitted merge) .dispatch (.gap (.fleet stopLabel)) (stopped merge) := by
  let s := submitted merge
  let f := stoppedFleet merge
  have accepted : TerminalCommit stop (world s) (stoppedWorld merge) :=
    .stop _ key (.person 0) 0 3 active rfl rfl (Or.inl rfl) rfl rfl (by intro _ h; cases h)
  have dispatch : TimedFleet.Step s.fleet .dispatch stopLabel f :=
    .base s.fleet .dispatch (.terminal (.answer 4)) _
      (.terminal s.fleet.fleet .dispatch (.answer 4) _
        (.accept s.fleet.fleet.terminal 4 stop _ rfl rfl accepted) trivial) trivial trivial
  have drain : (gapRules v).permitsDrainFleet s stopLabel f := by
    refine ⟨stoppedRows merge, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> try cases committed
      by_cases exactId : id = 4
      · subst id
        have exactIssue : i = 0 := by
          change decide (0 = i) = true at committed
          simpa [eq_comm] using committed
        subst i
        refine ⟨?_, fun _ => rfl⟩
        intro effect found
        have same : (⟨4, .terminalRequest, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
        subst effect
        exact ⟨active, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
      · simp [NativeDrain.captureCommit, stopLabel, Ne.symm exactId] at committed
  exact trackedFleet v (Or.inl (by decide)) rfl rfl rfl dispatch trivial ⟨trivial, trivial⟩ drain

private def resumedWorld (merge : OpaqueMerge.State) := (stoppedWorld merge).resume 0 parked
private def resumedFleet (merge : OpaqueMerge.State) : TimedFleet.State := {
  (stopped merge).fleet with fleet := { (fleet (stopped merge)) with
    engine := { (fleet (stopped merge)).engine with world := resumedWorld merge } } }
private def resumeCursor (merge : OpaqueMerge.State) := { offline merge with published := 4 }
def resumed (merge : OpaqueMerge.State) :=
  captured (stopped merge) resumeLabel (resumedFleet merge) (resumeCursor merge) .dispatch

private theorem resumeWhileOffline (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Step (gapRules v) (stopped merge) .dispatch (.gap (.fleet resumeLabel)) (resumed merge) := by
  let s := stopped merge
  let f := resumedFleet merge
  have actual : TimedFleet.Step s.fleet .dispatch resumeLabel f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.resume _ 0 parked (.person 0) rfl rfl rfl) rfl)
      trivial trivial) trivial trivial
  have drain : (gapRules v).permitsDrainFleet s resumeLabel f := by
    refine ⟨?_, ?_, ?_⟩
    · intro i row found
      by_cases same : i = 0
      · subst i
        have equal : parked = row := Option.some.inj found
        subst row
        exact ⟨_, rfl, rfl, rfl⟩
      · refine ⟨row, ?_, rfl, rfl⟩
        change (stoppedWorld merge).dispatch.issues i = some row at found
        change put (stoppedWorld merge).dispatch.issues 0 (some _) i = some row
        simpa only [put, ite_eq_right same] using found
    · rintro i ⟨kind, id⟩ effect captured
      cases kind <;> cases captured
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> cases committed
  exact trackedFleet v (Or.inl (by decide)) rfl rfl rfl actual trivial ⟨trivial, trivial⟩ drain

/-- Same real start, disconnect, authorized stop and resume under both
policies. The old architect is still marked running when the link returns. -/
theorem trackedStopResumePrefix (merge : OpaqueMerge.State) (v : GapControls.Variant) :
    RuleRunner.Path (gapRules v) (boot merge) (resumed merge) ∧
    (world (resumed merge)).daemon.attempts 3 = some awakeAttempt ∧
    (world (resumed merge)).dispatch.issues 0 = some { parked with row := parked.row.edit .todo false } ∧
    (resumed merge).gap = some { resumeCursor merge with published := 5 } ∧
    (resumeCursor merge).observed.issues 0 = some (.in_progress, 0) := by
  have takesReady : RuleRunner.Step (gapRules v) (sent merge) .daemon (.ingress (.ready 3)) (buffered merge) :=
    .ingress _ _ rfl
  exact ⟨.next (.next (.next (.next (.next (.next (trackedLaunchSends merge v) takesReady)
    (readyConsumes merge v)) (disconnect merge v)) (submitWhileOffline merge v)) (stopWhileOffline merge v))
    (resumeWhileOffline merge v), rfl, rfl, rfl, rfl⟩

#print axioms trackedStopResumePrefix

def selectedGap (faulty : Bool) : GapControls.Variant :=
  if faulty then .losesGapSnapshot else .original

def prehistory (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n < 8 then launchState merge n else
  match n with
  | 8 => buffered merge
  | 9 => awake merge
  | 10 => detached merge
  | 11 => submitted merge
  | 12 => stopped merge
  | _ => resumed merge

private def reconnectSource (merge : OpaqueMerge.State) :=
  ({ resumeCursor merge with published := 5 } : GapControls.Cursor).withFleet (resumed merge).fleet

def afterReconnect (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  let s := resumed merge
  let gap := reconnectSource merge
  let next := if faulty then { gap with connected := true, acknowledged := gap.published } else gap.reconcile
  {
    s with
    fleet := next.fleet
    gap := some next.cursor
    native := s.native.captureGap s.fleet (.reconnect 5) next.fleet }

private theorem reconnectEdge (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (gapRules (selectedGap faulty)) (resumed merge) .daemon (.gap (.reconnect 5))
      (afterReconnect merge faulty) := by
  let s := resumed merge
  let gap := reconnectSource merge
  cases faulty with
  | false =>
    have edge : GapControls.Step .original gap .daemon (.reconnect 5) gap.reconcile :=
      .reconnect gap (Or.inl rfl)
    exact .gap s rfl edge (by intro _ h; cases h) trivial trivial trivial
  | true =>
    have edge : GapControls.Step .losesGapSnapshot gap .daemon (.reconnect 5)
        { gap with connected := true, acknowledged := gap.published } :=
      .skipSnapshot gap rfl (Or.inl rfl)
    exact .gap s rfl edge (by intro _ h; cases h) trivial trivial trivial

private def atSample (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) :=
  if n < 14 then prehistory merge n else afterReconnect merge faulty
private def owner (n : Nat) : Part :=
  if n < 7 then launchOwner n else
  match n with
  | 10 => .agent
  | 11 | 12 => .dispatch
  | _ => .daemon
private def event (n : Nat) : RuleRunner.Event :=
  if n < 7 then launchEvent n else
  match n with
  | 7 => .ingress (.ready 3)
  | 8 => .acceptReady 3
  | 9 => .gap .disconnect
  | 10 => .gap (.fleet submitLabel)
  | 11 => .gap (.fleet stopLabel)
  | 12 => .gap (.fleet resumeLabel)
  | _ => .gap (.reconnect 5)

/-- The pair has the same sampled boot, input and decision history through
the disconnect, committed stop and resume. Sample 13 selects reconnect. -/
def stopResumePrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (gapRules (selectedGap faulty)) 14 where
  state := atSample merge faulty
  sender := fun _ => {}
  owner := owner
  event := event
  senderEvent := fun _ => none
  valid n earlier := by
    let v := selectedGap faulty
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
    · exact ⟨launchStep merge v 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchStep merge v 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchStep merge v 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchStep merge v 3 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchStep merge v 4 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchStep merge v 5 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨launchStep merge v 6 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨.ingress _ _ rfl, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨readyConsumes merge v, rfl, Or.inr (Or.inr ⟨.ready 3, rfl, Or.inl rfl⟩)⟩
    · exact ⟨disconnect merge v, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨submitWhileOffline merge v, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨stopWhileOffline merge v, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨resumeWhileOffline merge v, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨reconnectEdge merge faulty, rfl, Or.inr (Or.inl trivial)⟩
    · omega

theorem sameStopHistory (merge : OpaqueMerge.State) (n : Nat) (prior : n ≤ 13) :
    (stopResumePrefix merge false).state n = (stopResumePrefix merge true).state n := by
  change atSample merge false n = atSample merge true n
  simp only [atSample, ite_eq_left (show n < 14 by omega)]

theorem stopResumeCarry (merge : OpaqueMerge.State) (faulty : Bool) :
    (stopResumePrefix merge faulty).ReleaseCarry := by
  intro n earlier episode activeRelease
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | cases activeRelease | omega

#print axioms stopResumePrefix
#print axioms sameStopHistory
#print axioms stopResumeCarry

private def nextKey : EscalationKey := ⟨0, 1⟩
private def fresh := { parked with row := parked.row.edit .todo false }
private def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private def reconnected (merge : OpaqueMerge.State) (faulty : Bool) : GapControls.Cursor :=
  let gap := reconnectSource merge
  if faulty then ({ gap with connected := true, acknowledged := 5 } : GapControls.State).cursor
  else gap.reconcile.cursor

private def retired (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  let s := afterReconnect merge faulty
  { s with fleet := NativeTiming.retireOlder s.fleet 3 awakeAttempt }

private theorem retireOld (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (gapRules (selectedGap faulty)) (afterReconnect merge faulty) .daemon
      (.retireOlder 3) (retired merge faulty) := by
  cases faulty <;> exact .retireOlder _ 3 awakeAttempt fresh rfl rfl (Or.inl (show 0 < 1 by decide)) (by decide)

private def releaseLabel : TimedFleet.Event := .base (.admission (.release 3))
private def releasedFleet (merge : OpaqueMerge.State) (faulty : Bool) : TimedFleet.State :=
  let s := retired merge faulty
  { s.fleet with fleet := { (fleet s) with
    engine := { (fleet s).engine with world := { (world s) with
      daemon := { (world s).daemon with slots := [] } } }
    occupied := [] } }

private def released (merge : OpaqueMerge.State) (faulty : Bool) :=
  captured (retired merge faulty) releaseLabel (releasedFleet merge faulty) (reconnected merge faulty) .daemon

private theorem releaseOld (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (gapRules (selectedGap faulty)) (retired merge faulty) .daemon
      (.gap (.fleet releaseLabel)) (released merge faulty) := by
  let s := retired merge faulty
  let f := releasedFleet merge faulty
  have actual : TimedFleet.Step s.fleet .daemon releaseLabel f := by
    cases faulty <;> exact .base _ _ _ _ (.admission _ _ _ _
      (.release _ reservation (List.mem_cons_self ..) (Or.inr ⟨fresh, rfl, Or.inl (by decide)⟩))
      trivial trivial) trivial trivial
  have drain : (gapRules (selectedGap faulty)).permitsDrainFleet s releaseLabel f := by
    cases faulty <;>
      first | refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals first
      | (rintro _ ⟨kind, id⟩ effect captured; cases kind <;> cases captured)
      | (rintro _ ⟨kind, id⟩ recorded; cases kind <;> cases recorded)
  cases faulty <;> exact trackedFleet _ (Or.inr rfl) rfl rfl rfl actual trivial ⟨trivial, trivial⟩ drain

private def settleLabel : TimedFleet.Event := .base (.admission (.stopWaiting 0))
private def settledFleet (merge : OpaqueMerge.State) (faulty : Bool) : TimedFleet.State :=
  let s := released merge faulty
  { s.fleet with fleet := { (fleet s) with
    engine := { (fleet s).engine with world := (world s).stopFamily nextKey fresh (.person 0) } } }

private def settledGap (merge : OpaqueMerge.State) (faulty : Bool) : GapControls.Cursor :=
  { reconnected merge faulty with published := 6 }
private def parkedAgain (merge : OpaqueMerge.State) (faulty : Bool) :=
  captured (released merge faulty) settleLabel (settledFleet merge faulty) (reconnected merge faulty) .dispatch

private theorem otherIssueMissing (merge : OpaqueMerge.State) (i : IssueId) (different : i ≠ 0) :
    (resumedWorld merge).dispatch.issues i = none := by
  have before : (world (submitted merge)).dispatch.issues i = none := by
    change put (put (fun _ : IssueId => none) 0 (some _)) 0 (some active) i = none
    simp [put, different]
  have noParent : (world (submitted merge)).dispatch.parents i = none := by
    change put (fun _ : IssueId => none) 0 none i = none
    simp [put]
  simp [resumedWorld, stoppedWorld, World.resume, World.stopFamily, World.stopDescendant,
    key, put, different, before, noParent]

private theorem settleAfterRelease (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (gapRules (selectedGap faulty)) (released merge faulty) .dispatch
      (.gap (.fleet settleLabel)) (parkedAgain merge faulty) := by
  let s := released merge faulty
  let f := settledFleet merge faulty
  have actual : TimedFleet.Step s.fleet .dispatch settleLabel f := by
    cases faulty <;> exact .base _ _ _ _ (.admission _ _ _ _
      (.stopWaiting _ 0 fresh (.person 0) rfl rfl rfl) trivial trivial) trivial trivial
  have drain : (gapRules (selectedGap faulty)).permitsDrainFleet s settleLabel f := by
    cases faulty <;> refine ⟨?_, ?_, ?_⟩
    all_goals first
      | (intro i row found
         by_cases same : i = 0
         · subst i
           have exactRow : fresh = row := Option.some.inj found
           subst row
           exact ⟨fresh.withStop nextKey (.person 0), rfl, rfl, rfl⟩
         · change (resumedWorld merge).dispatch.issues i = some row at found
           rw [otherIssueMissing merge i same] at found
           cases found)
      | (rintro _ ⟨kind, id⟩ effect captured; cases kind <;> cases captured)
      | (rintro _ ⟨kind, id⟩ recorded; cases kind <;> cases recorded)
  cases faulty <;> exact trackedFleet _ (Or.inl (by decide)) rfl rfl rfl actual trivial ⟨trivial, trivial⟩ drain

def commonSettlement (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := parkedAgain merge false
  let cursor := ((settledGap merge false).withFleet s.fleet).reconcile.cursor
  { s with gap := some cursor, native := s.native.captureGap s.fleet (.receive 6) s.fleet }

private theorem consumeSettledSnapshot (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (gapRules (selectedGap faulty)) (parkedAgain merge faulty) .daemon
      (.gap (.receive 6)) (commonSettlement merge) := by
  let s := parkedAgain merge faulty
  let cursor := settledGap merge faulty
  let gap := cursor.withFleet s.fleet
  have arrived : GapControls.Step (selectedGap faulty) gap .daemon (.receive 6) gap.reconcile := by
    cases faulty <;> exact .receive gap rfl rfl
  have tracked : s.gap = some cursor := by cases faulty <;> rfl
  have unattached : s.modeIssue = none := by cases faulty <;> rfl
  have mode : s.keepsModeAt (.gap (.receive 6)) gap.reconcile.fleet := by
    intro _ present
    rw [unattached] at present
    cases present
  have edge := RuleRunner.Step.gap (rules := gapRules (selectedGap faulty)) s tracked arrived
    mode trivial (by cases faulty <;> trivial) (by cases faulty <;> trivial)
  cases faulty <;> exact edge

/-- Even after the fault, retiring the obsolete attempt and consuming the
next ordinary publication can bring the two arms back to the same cut. -/
theorem reconnectCanSettle (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Path (gapRules (selectedGap faulty)) (afterReconnect merge faulty) (commonSettlement merge) := by
  exact .next (.next (.next (.next .initial (retireOld merge faulty)) (releaseOld merge faulty))
    (settleAfterRelease merge faulty)) (consumeSettledSnapshot merge faulty)

private def settlingAt (merge : OpaqueMerge.State) (faulty : Bool) : Nat → RuleRunner.State
  | 0 => afterReconnect merge faulty
  | 1 => retired merge faulty
  | 2 => released merge faulty
  | 3 => parkedAgain merge faulty
  | _ => commonSettlement merge
private def settlingOwner : Nat → Part
  | 2 => .dispatch
  | _ => .daemon
private def settlingEvent : Nat → RuleRunner.Event
  | 0 => .retireOlder 3
  | 1 => .gap (.fleet releaseLabel)
  | 2 => .gap (.fleet settleLabel)
  | _ => .gap (.receive 6)

def settlementPrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (gapRules (selectedGap faulty)) 4 where
  state := settlingAt merge faulty
  sender := fun _ => {}
  owner := settlingOwner
  event := settlingEvent
  senderEvent := fun _ => none
  valid n before := by
    have native : RuleRunner.Step (gapRules (selectedGap faulty)) (settlingAt merge faulty n)
        (settlingOwner n) (settlingEvent n) (settlingAt merge faulty (n + 1)) := by
      rcases n with _ | _ | _ | _ | n
      · exact retireOld merge faulty
      · exact releaseOld merge faulty
      · exact settleAfterRelease merge faulty
      · exact consumeSettledSnapshot merge faulty
      · omega
    refine ⟨native, rfl, Or.inr (Or.inl ?_)⟩
    cases faulty <;> rcases n with _ | _ | _ | _ | n <;> trivial

#print axioms settlementPrefix

#print axioms reconnectCanSettle

theorem settledAttemptTable (merge : OpaqueMerge.State) (id : SessionId) :
    (world (commonSettlement merge)).daemon.attempts id =
      if id = 3 then some ⟨key, .architect, .ended⟩ else none := by
  by_cases exactId : id = 3
  · subst id
    rfl
  · change put (put (put (fun _ : SessionId => none) 3 (some _)) 3 (some awakeAttempt)) 3
      (some { awakeAttempt with phase := .ended }) id = _
    simp [put, exactId]

def finalIssue : Issue := fresh.withStop nextKey (.person 0)

theorem settledIssueTable (merge : OpaqueMerge.State) (i : IssueId) :
    (world (commonSettlement merge)).dispatch.issues i =
      if i = 0 then some finalIssue else none := by
  by_cases exactIssue : i = 0
  · subst i
    rfl
  · have notChild : (world (released merge false)).stopDescendant 0 i = false := by
      have noParent : (world (released merge false)).dispatch.parents i = none := by
        change put (fun _ : IssueId => none) 0 none i = none
        simp [put]
      simp [World.stopDescendant, noParent]
    have found : (world (released merge false)).dispatch.issues i = none := otherIssueMissing merge i exactIssue
    change ((world (released merge false)).stopFamily nextKey fresh (.person 0)).dispatch.issues i = _
    simp [World.stopFamily, nextKey, put, exactIssue, notChild, found]

theorem settlementNoLiveAttempt (merge : OpaqueMerge.State) (id : SessionId)
    (attempt : Attempt) (found : (world (commonSettlement merge)).daemon.attempts id = some attempt) :
    attempt.phase = .ended := by
  rw [settledAttemptTable] at found
  split at found
  · exact congrArg Attempt.phase (Option.some.inj found).symm
  · cases found

#print axioms settledAttemptTable
#print axioms settledIssueTable
#print axioms settlementNoLiveAttempt

end Engine.V7.Proofs.R12b.ReplayTrace
