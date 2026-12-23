import Engine.Proofs.R9ARecovery.WorkerAvailabilityControl
import Engine.Proofs.R9A.AlternatingTimed

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev workerRoot : EscalationKey := ⟨0, 0⟩
private abbrev workerRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev source (merge : OpaqueMerge.State) := (workerAlternatingTail merge {}).state 0

private theorem initialChoiceIdle (merge : OpaqueMerge.State) : NativeChoice.idleScope (source merge).fleet workerRoot := by
  refine ⟨⟨workerRow, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, ?_, ?_⟩
  · intro _ _ impossible
    cases impossible
  · intro _ _ impossible
    cases impossible
  · intro duty openDuty
    cases duty with
    | work id =>
      obtain ⟨row, found, _, unanswered⟩ := openDuty
      change put (fun _ => none) 4 (some (⟨workerRoot, 0, 1⟩ : OwedRecord)) id = some row at found
      by_cases same : id = 4
      · subst id
        cases unanswered
      · simp [put, same] at found
    | refusal id => obtain ⟨_, found, _, _⟩ := openDuty; cases found
    | parent key => obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := openDuty; cases found

private theorem freshChoiceAfterWorkCommit (merge : OpaqueMerge.State) :
    (source merge).native.choice.candidate workerRoot 0 := by
  refine Or.inr ⟨⟨initialChoiceIdle merge, 3, rfl, rfl⟩, ?_, ?_, rfl⟩
  · intro ready
    exact ready.1.2.2.2.2 (.work 4) ⟨⟨workerRoot, 0, 1⟩, rfl, rfl, rfl⟩
  · intro old prior
    rcases prior with ⟨prior, _⟩ | ⟨ready, _, _, _⟩
    · rcases prior with ⟨prior, _⟩ | ⟨ready, _, _, _⟩
      · exact prior.1 rfl
      · exact ready.1.2.2.2.2 (.work 4) ⟨⟨workerRoot, 0, 1⟩, rfl, rfl, rfl⟩
    · exact ready.1.2.2.2.2 (.work 4) ⟨⟨workerRoot, 0, 1⟩, rfl, rfl, rfl⟩

#print axioms freshChoiceAfterWorkCommit

private abbrev releasedWorker (merge : OpaqueMerge.State) := (workerAlternatingPrefix merge).state 20

private def servedChoice (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := releasedWorker merge
  { s with
    fleet := NativeChoice.openOwed s.fleet workerRoot 5 0 (({} : Limits).choice 0)
    native := { s.native with choice := s.native.choice.openChoice workerRoot 5 } }

private theorem serveChoiceBeforeLeaving (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (releasedWorker merge) .dispatch (.openChoice workerRoot 5) (servedChoice merge) :=
  .openChoice _ workerRoot 5 0 {} rfl (freshChoiceAfterWorkCommit merge) (initialChoiceIdle merge) ⟨rfl, rfl⟩ rfl

private abbrev endAction : Fleet.Action := .engine (.engine (.attemptEnded 3))

private def endFleet (s : RuleRunner.State) : TimedFleet.State :=
  let f := fleet s
  let w := world s
  s.fleet.afterBase endAction { f with engine := { f.engine with world := {
    w with daemon := { w.daemon with attempts := put w.daemon.attempts 3 (some ⟨workerRoot, .architect, .ended⟩) } } } }

private def architectDeparted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := servedChoice merge
  let f := endFleet s
  { s with fleet := f, native := s.native.captureFleet s.fleet (.base endAction) f }

private theorem architectEndsWithoutClearingWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (servedChoice merge) .daemon (.gap (.fleet (.base endAction))) (architectDeparted merge) := by
  let s := servedChoice merge
  let f := endFleet s
  let cursor := s.gap.get (by rfl)
  have core : Move (world s) .daemon (.attemptEnded 3) (NativeDuties.world f) :=
    .endAttempt _ _ ⟨workerRoot, .architect, .running⟩ rfl (by decide)
  have fleetMove : Fleet.Step s.fleet.fleet .daemon endAction f.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ core rfl) trivial trivial
  have timedMove : TimedFleet.Step s.fleet .daemon (.base endAction) f :=
    .base _ _ _ _ fleetMove trivial ⟨_, rfl, rfl⟩
  have guard : Original.permitsDrainFleet s (.base endAction) f := by
    change s.native.drain.permitsFleet s.fleet (.base endAction) f .original
    refine ⟨fun _ row present => ⟨row, present, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .gap s (cursor := cursor) rfl (.native _ timedMove (Or.inr rfl) (Or.inl trivial))
    (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ impossible; cases impossible))
    (Or.inl rfl) ⟨trivial, trivial⟩ guard

private def repairState (s : RuleRunner.State) (event : GapControls.Event) (g : GapControls.State) : RuleRunner.State :=
  { s with fleet := g.fleet, gap := some g.cursor, native := s.native.captureGap s.fleet event g.fleet }

private def putProcess (s : RuleRunner.State) (process : OpaqueModeDrain.Process) : RuleRunner.State :=
  let control := { (s.native.drain.ledger s.fleet 0).toControl with process }
  { s with
    native := { s.native with drain := s.native.drain.setControl 0 control }
    gap := s.gap.map (fun cursor => { cursor with published := cursor.published + 1 }) }

private theorem cycleCrash (s : RuleRunner.State) (unattached : s.modeIssue = none)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed) :
    RuleRunner.Step Original s .dispatch (.drain (.crash 0)) (putProcess s .crashed) :=
  .drain s rfl (.crash _ _ _ live) (by simp [RuleRunner.State.keepsMode, unattached])
    (Or.inr (Or.inr (by simp [unattached])))

private theorem cycleBoot (s : RuleRunner.State) (unattached : s.modeIssue = none)
    (down : (s.native.drain.ledger s.fleet 0).process = .crashed) :
    RuleRunner.Step Original s .dispatch (.drain (.boot 0)) (putProcess s .recovered) :=
  .drain s rfl (.boot _ _ _ down) (by simp [RuleRunner.State.keepsMode, unattached])
    (Or.inr (Or.inr (by simp [unattached])))

private theorem disconnectForCycle {s : RuleRunner.State} {cursor : GapControls.Cursor}
    (found : s.gap = some cursor) (unattached : s.modeIssue = none) (online : cursor.connected = true) :
    RuleRunner.Step Original s .daemon (.gap .disconnect)
      (repairState s .disconnect { cursor.withFleet s.fleet with connected := false }) :=
  .gap s found (.disconnect _ online)
    (RuleRunner.State.keepsModeAtOfKeepsMode (by simp [RuleRunner.State.keepsMode, unattached])) trivial
    (by cases h : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, h])
    (by cases h : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, h])

private abbrev departedOffline (merge : OpaqueMerge.State) :=
  let s := architectDeparted merge
  repairState s .disconnect { (s.gap.get (by rfl)).withFleet s.fleet with connected := false }

private def settledWorkerTapeState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 20 then (workerAlternatingPrefix merge).state n else
  match n with
  | 21 => servedChoice merge
  | 22 => architectDeparted merge
  | 23 => departedOffline merge
  | 24 => putProcess (departedOffline merge) .crashed
  | _ => putProcess (putProcess (departedOffline merge) .crashed) .recovered

private def settledWorkerTapeEvent (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.Event :=
  if n < 20 then (workerAlternatingPrefix merge).event n else
  match n with
  | 20 => .openChoice workerRoot 5
  | 21 => .gap (.fleet (.base endAction))
  | 22 => .gap .disconnect
  | 23 => .drain (.crash 0)
  | _ => .drain (.boot 0)

private def settledWorkerTapeOwner (merge : OpaqueMerge.State) (n : Nat) : Part :=
  if n < 20 then (workerAlternatingPrefix merge).owner n else
  if n = 21 ∨ n = 22 then .daemon else .dispatch

private theorem permitsQuiet {s : RuleRunner.State} {e} (quiet : s.native.pendingInput = none) :
    RuleRunner.NativeUrgency.permits Original s e :=
  Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

/-- Settle the choice opened by the worker's work reply. The architect then
ends normally without answering it. The worker's already committed work row
is unchanged, and there is no live architect to deliver the fresh choice to. -/
def settledWorkerPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 25 where
  state := settledWorkerTapeState merge
  sender := (workerAlternatingPrefix merge).sender
  owner := settledWorkerTapeOwner merge
  event := settledWorkerTapeEvent merge
  senderEvent := (workerAlternatingPrefix merge).senderEvent
  valid n bound := by
    by_cases early : n < 20
    · have current : n ≤ 20 := by omega
      have next : n + 1 ≤ 20 := by omega
      simpa only [settledWorkerTapeState, settledWorkerTapeOwner, settledWorkerTapeEvent,
        current, next, early, ite_true] using (workerAlternatingPrefix merge).valid n (by omega)
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le (show 20 ≤ n by omega)
    rcases d with _ | _ | _ | _ | _ | rest
    · exact ⟨serveChoiceBeforeLeaving merge, rfl, permitsQuiet rfl⟩
    · exact ⟨architectEndsWithoutClearingWorker merge, rfl, permitsQuiet rfl⟩
    · exact ⟨disconnectForCycle rfl rfl rfl, rfl, permitsQuiet rfl⟩
    · exact ⟨cycleCrash _ rfl (show OpaqueModeDrain.Process.running ≠ .crashed by decide), rfl, permitsQuiet rfl⟩
    · exact ⟨cycleBoot _ rfl rfl, rfl, permitsQuiet rfl⟩
    · omega

#print axioms settledWorkerPrefix

private abbrev cycleBase (merge : OpaqueMerge.State) := (settledWorkerPrefix merge).state 25

private def cycleCursorAt (f : TimedFleet.State) (c : GapControls.Cursor) (k p : Nat) : GapControls.Cursor :=
  { c with
    connected := decide (p = 2 ∨ p = 3)
    published := c.published + 2*k + (if p = 0 then 0 else 1)
    acknowledged := if p < 2 then
      match k with | 0 => c.acknowledged | j+1 => c.published + 2*j + 1
      else c.published + 2*k + 1
    observed := if p < 2 then
      if k = 0 then c.observed else GapControls.Snapshot.read f
      else GapControls.Snapshot.read f }

private abbrev cycleCursor (merge : OpaqueMerge.State) (k p : Nat) : GapControls.Cursor :=
  let s := cycleBase merge
  cycleCursorAt s.fleet (s.gap.get (by rfl)) k p

private theorem nextCycleCursor (f : TimedFleet.State) (c : GapControls.Cursor) (k : Nat) :
    { cycleCursorAt f c k 4 with published := (cycleCursorAt f c k 4).published + 1 } =
      cycleCursorAt f c (k+1) 0 := by
  simp [cycleCursorAt, Nat.mul_add, Nat.add_assoc]

private def cycleState (merge : OpaqueMerge.State) (k p : Nat) : RuleRunner.State :=
  let s := cycleBase merge
  { s with
    fleet := { s.fleet with now := k + (if 3 ≤ p then 1 else 0) }
    native := if p = 0 then s.native else (putProcess s .crashed).native
    gap := some (cycleCursor merge k p) }

private def cycleEvent (merge : OpaqueMerge.State) (k : Nat) : Nat → RuleRunner.Event
  | 0 => .drain (.crash 0)
  | 1 => .gap (.reconnect (cycleCursor merge k 1).published)
  | 2 => .gap (.fleet .tick)
  | 3 => .gap .disconnect
  | _ => .drain (.boot 0)

private def cycleOwner : Nat → Part
  | 0 | 4 => .dispatch
  | _ => .daemon

private theorem cycleMeterStill (merge : OpaqueMerge.State) (k p target : Nat) :
    let s := cycleState merge k p
    NativeTiming.meters s.fleet s.native.spent target = s.native.spent := by
  funext id
  by_cases same : id = 3
  · subst id
    unfold NativeTiming.meters
    change _ + 0 = _
    exact Nat.add_zero _
  · have vacant : (world (cycleState merge k p)).daemon.attempts id = none := by
      change put (put (put (fun _ => none) 3 (some (⟨workerRoot, .architect, .pending⟩ : Attempt))) 3
        (some ⟨workerRoot, .architect, .running⟩)) 3 (some ⟨workerRoot, .architect, .ended⟩) id = none
      simp [put, same]
    simp [NativeTiming.meters, vacant]

private theorem cycleTickDrain (s : NativeDrain.State) (f t : TimedFleet.State) :
    s.afterFleet f .tick t = s := by
  apply NativeDrain.afterFleetUnchanged
  rintro _ ⟨kind, _⟩
  cases kind <;> exact ⟨rfl, rfl⟩

private theorem cycleLimits (merge : OpaqueMerge.State) (k p : Nat) :
    (cycleState merge k p).native.limits = some {} := by cases p <;> rfl

private theorem cycleNoPendingRelease (merge : OpaqueMerge.State) (k p : Nat) :
    (cycleState merge k p).native.pendingRelease = none := by cases p <;> rfl

private theorem stableAfterFleet {s : RuleRunner.NativeState} {f t : TimedFleet.State}
    (configured : s.limits.isSome = true) (noRelease : s.pendingRelease = none)
    (meters : NativeTiming.meters f s.spent t.now = s.spent) : s.afterFleet f t = s := by
  cases s
  simp_all [RuleRunner.NativeState.afterFleet]

private theorem tickKeepsNative {s : RuleRunner.NativeState} {f t : TimedFleet.State} {limits : Limits}
    (cfg : s.limits = some limits) (base : s.afterFleet f t = s) :
    s.captureFleet f .tick t = s := by
  unfold RuleRunner.NativeState.captureFleet
  rw [base]
  cases s
  simp_all [RuleRunner.NativeState.captureWorkerEndTick, RuleRunner.NativeState.captureReleasePendingTick,
    RuleRunner.NativeState.captureReleaseDebtTick, NativeChoice.observesFleet,
    cycleTickDrain, NativeDuties.State.captureFleet]

private theorem cycleTickNative (merge : OpaqueMerge.State) (k : Nat) :
    let s := cycleState merge k 2
    let f := { s.fleet with now := s.fleet.now + 1 }
    s.native.captureFleet s.fleet .tick f = s.native :=
  tickKeepsNative (cycleLimits merge k 2)
    (stableAfterFleet (congrArg Option.isSome (cycleLimits merge k 2)) (cycleNoPendingRelease merge k 2)
      (cycleMeterStill merge k 2 _))

private theorem reconnectForCycle {s : RuleRunner.State} {cursor : GapControls.Cursor}
    (found : s.gap = some cursor) (unattached : s.modeIssue = none) (down : cursor.connected = false) :
    RuleRunner.Step Original s .daemon (.gap (.reconnect cursor.published))
      (repairState s (.reconnect cursor.published) (cursor.withFleet s.fleet).reconcile) :=
  .gap s found (.reconnect _ (Or.inl down))
    (RuleRunner.State.keepsModeAtOfKeepsMode (by simp [RuleRunner.State.keepsMode, unattached])) trivial
    (by cases h : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, h])
    (by cases h : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, h])

private theorem cycleRepairNative (merge : OpaqueMerge.State) (k p : Nat) {e}
    (repair : e = .disconnect ∨ ∃ mark, e = .reconnect mark) :
    let s := cycleState merge k p
    s.native.captureGap s.fleet e s.fleet = s.native := by
  let s := cycleState merge k p
  have cfg : s.native.limits = some {} := cycleLimits merge k p
  have base : s.native.afterFleet s.fleet s.fleet = s.native :=
    stableAfterFleet (congrArg Option.isSome cfg) (cycleNoPendingRelease merge k p) (cycleMeterStill merge k p _)
  rcases repair with rfl | ⟨_, rfl⟩ <;>
    change s.native.captureGap s.fleet _ s.fleet = s.native <;>
    simp only [RuleRunner.NativeState.captureGap, cfg] <;> exact base

private theorem overrideDrainProcess (s : NativeDrain.State) (f t : TimedFleet.State)
    (before after : OpaqueModeDrain.Process) :
    let set := s.setControl 0 { (s.ledger f 0).toControl with process := before }
    set.setControl 0 { (set.ledger t 0).toControl with process := after } =
      s.setControl 0 { (s.ledger f 0).toControl with process := after } := by
  let control := (s.ledger f 0).toControl
  let written := { control with process := before }
  have field : ((s.setControl 0 written).ledger t 0).toControl = written := by
    simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]
  change (s.setControl 0 written).setControl 0
    { ((s.setControl 0 written).ledger t 0).toControl with process := after } = _
  rw [field]
  have shadow : put (put s.control 0 (some written)) 0
      (some { control with process := after }) = put s.control 0 (some { control with process := after }) := by
    funext i
    by_cases root : i = 0 <;> simp [put, root]
  exact congrArg (fun rows => { s with control := rows }) shadow

private theorem restoredNativeAfterCrash (s : RuleRunner.State) (f : TimedFleet.State)
    (gap : Option GapControls.Cursor) (stable : (putProcess s .recovered).native.drain = s.native.drain) :
    (putProcess { s with fleet := f, gap, native := (putProcess s .crashed).native } .recovered).native = s.native := by
  let d := (putProcess { s with fleet := f, gap, native := (putProcess s .crashed).native } .recovered).native.drain
  have drain : d = (putProcess s .recovered).native.drain :=
    overrideDrainProcess s.native.drain s.fleet f .crashed .recovered
  change { s.native with drain := d } = s.native
  rw [drain, stable]

private theorem recoveredCycleNative (merge : OpaqueMerge.State) (k : Nat) :
    (putProcess (cycleState merge k 4) .recovered).native = (cycleBase merge).native := by
  let s := cycleBase merge
  let d := putProcess (departedOffline merge) .crashed
  have stable : (putProcess s .recovered).native.drain = s.native.drain :=
    overrideDrainProcess d.native.drain d.fleet s.fleet .recovered .recovered
  exact restoredNativeAfterCrash s (cycleState merge k 4).fleet (cycleState merge k 4).gap stable

private theorem cycleBootUpdate (merge : OpaqueMerge.State) (k : Nat) :
    putProcess (cycleState merge k 4) .recovered = cycleState merge (k+1) 0 := by
  let s := cycleBase merge
  have gap : (putProcess (cycleState merge k 4) .recovered).gap = some (cycleCursor merge (k+1) 0) :=
    congrArg some (nextCycleCursor s.fleet (s.gap.get (by rfl)) k)
  have native := recoveredCycleNative merge k
  rw [show putProcess (cycleState merge k 4) .recovered =
      { s with
        fleet := { s.fleet with now := k+1 }
        gap := (putProcess (cycleState merge k 4) .recovered).gap
        native := (putProcess (cycleState merge k 4) .recovered).native } from rfl, gap, native]
  rfl

private theorem cycleReconnectStep (merge : OpaqueMerge.State) (k : Nat) :
    RuleRunner.Step Original (cycleState merge k 1) .daemon
      (.gap (.reconnect (cycleCursor merge k 1).published)) (cycleState merge k 2) := by
  let s := cycleState merge k 1
  let cursor := cycleCursor merge k 1
  let event := GapControls.Event.reconnect cursor.published
  have step := reconnectForCycle (s := s) (cursor := cursor) rfl rfl rfl
  have native : s.native.captureGap s.fleet event s.fleet = s.native :=
    cycleRepairNative merge k 1 (e := event) (Or.inr ⟨cursor.published, rfl⟩)
  change RuleRunner.Step Original s .daemon (.gap event)
    { s with
      gap := some (cycleCursor merge k 2)
      native := s.native.captureGap s.fleet event s.fleet } at step
  rw [native] at step
  exact step

private theorem cycleValid (merge : OpaqueMerge.State) (k p : Nat) (within : p < 5) :
    RuleRunner.Step Original (cycleState merge k p) (cycleOwner p) (cycleEvent merge k p)
      (if p + 1 = 5 then cycleState merge (k+1) 0 else cycleState merge k (p+1)) := by
  rcases p with _ | _ | _ | _ | _ | rest
  · exact cycleCrash (cycleState merge k 0) rfl
      (show OpaqueModeDrain.Process.recovered ≠ .crashed by decide)
  · exact cycleReconnectStep merge k
  · let s := cycleState merge k 2
    let f := { s.fleet with now := s.fleet.now + 1 }
    have drain : Original.permitsDrainFleet s .tick f := by
      change s.native.drain.permitsFleet s.fleet .tick f .original
      refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro _ ⟨kind, _⟩ _ impossible; cases kind <;> cases impossible
      · rintro _ ⟨kind, _⟩ impossible; cases kind <;> cases impossible
    have step : RuleRunner.Step Original s .daemon (.gap (.fleet .tick))
        { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
      .gap s (cursor := cycleCursor merge k 2) rfl (.native _ (.tick _) (Or.inr rfl) (Or.inl trivial))
        (RuleRunner.State.keepsModeAtOfKeepsMode (by intro _ impossible; cases impossible))
        (Or.inl rfl) ⟨trivial, trivial⟩ drain
    have native : s.native.captureFleet s.fleet .tick f = s.native := cycleTickNative merge k
    rw [native] at step
    exact step
  · have step := disconnectForCycle (s := cycleState merge k 3) (cursor := cycleCursor merge k 3) rfl rfl rfl
    have native := cycleRepairNative merge k 3 (Or.inl rfl)
    change RuleRunner.Step Original (cycleState merge k 3) .daemon (.gap .disconnect)
      { (cycleState merge k 3) with
        gap := some (cycleCursor merge k 4)
        native := (cycleState merge k 3).native.captureGap (cycleState merge k 3).fleet .disconnect (cycleState merge k 3).fleet }
      at step
    rw [native] at step
    exact step
  · have step := cycleBoot (cycleState merge k 4) rfl rfl
    rw [cycleBootUpdate] at step
    exact step
  · omega

def settledWorkerTail (merge : OpaqueMerge.State) : Runner Original where
  state n := cycleState merge (n/5) (n%5)
  owner n := cycleOwner (n%5)
  event n := cycleEvent merge (n/5) (n%5)
  sender _ := (settledWorkerPrefix merge).sender 25
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    have step := cycleValid merge (n/5) (n%5) (Nat.mod_lt _ (by decide))
    by_cases boundary : n%5 + 1 = 5
    · have div : (n+1)/5 = n/5+1 := by omega
      have mod : (n+1)%5 = 0 := by omega
      refine ⟨?_, rfl, ?_⟩
      · simpa [boundary, div, mod] using step
      · apply permitsQuiet
        change (cycleState merge (n/5) (n%5)).native.pendingInput = none
        cases (n%5) <;> rfl
    · have div : (n+1)/5 = n/5 := by omega
      have mod : (n+1)%5 = n%5+1 := by omega
      refine ⟨?_, rfl, ?_⟩
      · simpa [boundary, div, mod] using step
      · apply permitsQuiet
        change (cycleState merge (n/5) (n%5)).native.pendingInput = none
        cases (n%5) <;> rfl

def settledWorkerRun (merge : OpaqueMerge.State) : Runner Original :=
  (settledWorkerPrefix merge).join (settledWorkerTail merge) rfl rfl rfl

#print axioms settledWorkerTail
#print axioms settledWorkerRun

private theorem cyclePhaseRange (n : Nat) :
    n%5 = 0 ∨ n%5 = 1 ∨ n%5 = 2 ∨ n%5 = 3 ∨ n%5 = 4 := by omega

theorem settledWorkerNeverJoint (merge : OpaqueMerge.State) (n : Nat) :
    let s := (settledWorkerTail merge).state n
    ¬ ((∀ cursor, s.gap = some cursor → cursor.connected = true) ∧
      (s.native.drain.ledger s.fleet 0).process ≠ .crashed) := by
  let state := cycleState merge (n/5)
  change ¬ ((∀ cursor, (state (n%5)).gap = some cursor → cursor.connected = true) ∧
    ((state (n%5)).native.drain.ledger (state (n%5)).fleet 0).process ≠ .crashed)
  rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p]
  · exact fun joint => Bool.noConfusion (joint.1 (cycleCursor merge (n/5) 0) rfl)
  · exact fun joint => Bool.noConfusion (joint.1 (cycleCursor merge (n/5) 1) rfl)
  · exact fun joint => joint.2 rfl
  · exact fun joint => joint.2 rfl
  · exact fun joint => Bool.noConfusion (joint.1 (cycleCursor merge (n/5) 4) rfl)

theorem settledWorkerStillOwed (merge : OpaqueMerge.State) (n : Nat) :
    WorkerOwed ((settledWorkerTail merge).state n) workerRoot 4 ∧
    (fleet ((settledWorkerTail merge).state n)).startsOpen := by
  let s := (settledWorkerTail merge).state n
  have authorized : RuleRunner.currentWorkerAuthorization s.native.drain s.fleet workerRoot 4 := by
    let req : V3.RequestKey := ⟨0, 0⟩
    let work : V3.WorkRequest := ⟨0, 4⟩
    let authored : AuthoredDecision := ⟨0, 3, workerRoot, 0, req, work⟩
    refine ⟨req, work, rfl, rfl, rfl, workerRow, 4, authored, rfl, rfl, rfl, rfl, rfl, rfl, rfl, ?_, ?_⟩
    · change ((cycleState merge (n/5) (n%5)).native.drain.rows 0).effects (.workDecision, 4) = _
      cases (n%5) <;> rfl
    · change ((cycleState merge (n/5) (n%5)).native.drain.rows 0).receipts (.workDecision, 4) = _
      cases (n%5) <;> rfl
  have native : RuleRunner.nativeDeciderOwns s.native.drain s.fleet workerRoot := by
    change RuleRunner.nativeDeciderOwns (cycleState merge (n/5) (n%5)).native.drain _ workerRoot
    rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p] <;>
      exact ⟨workerRow, rfl, rfl, rfl, rfl, rfl⟩
  exact ⟨⟨⟨workerRow, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    rfl, native, authorized⟩, ⟨1, rfl⟩⟩

private theorem workerRunStateAtTail (merge : OpaqueMerge.State) (n : Nat) :
    (settledWorkerRun merge).state (25+n) = (settledWorkerTail merge).state n :=
  (settledWorkerPrefix merge).joinStateAtTail (settledWorkerTail merge) rfl rfl rfl n

theorem settledWorkerRunNoJoint (merge : OpaqueMerge.State) (input : InputTrace) :
    ¬ JointLaunchAvailability (settledWorkerRun merge) (project (settledWorkerRun merge) input)
      (.worker workerRoot 4) := by
  intro joint
  have recurring (k : Nat) (_ : 25 ≤ k) :
      ∃ m ≥ k, LaunchRunnable (settledWorkerRun merge) (project (settledWorkerRun merge) input) m
        (.worker workerRoot 4) := by
    refine ⟨25+k, by omega, ?_⟩
    change WorkerOwed ((settledWorkerRun merge).state (25+k)) workerRoot 4 ∧
      (fleet ((settledWorkerRun merge).state (25+k))).startsOpen
    rw [workerRunStateAtTail]
    exact settledWorkerStillOwed merge k
  obtain ⟨m, after, _, online, up⟩ := joint 25 recurring 25 (Nat.le_refl _)
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  rw [workerRunStateAtTail] at online up
  exact settledWorkerNeverJoint merge k ⟨online, up⟩

theorem settledWorkerRunNeverAllocates (merge : OpaqueMerge.State) (n : Nat) (after : 25 ≤ n) :
    WorkerOwed ((settledWorkerRun merge).state n) workerRoot 4 ∧
      ¬ Seen (settledWorkerRun merge) n (.worker workerRoot 4) := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  have tag := (settledWorkerPrefix merge).joinEventAtTail (settledWorkerTail merge) rfl rfl rfl k
  refine ⟨(workerRunStateAtTail merge k).symm ▸ (settledWorkerStillOwed merge k).1, ?_⟩
  unfold Seen settledWorkerRun
  rw [tag]
  change timedEvent (cycleEvent merge (k/5) (k%5)) ≠ some (.worker workerRoot 4)
  rcases cyclePhaseRange k with phase | phase | phase | phase | phase <;> rw [phase] <;> intro impossible <;>
    cases impossible

#print axioms settledWorkerNeverJoint
#print axioms settledWorkerStillOwed
#print axioms settledWorkerRunNoJoint
#print axioms settledWorkerRunNeverAllocates

private inductive WorkerSample : Nat → Part → RuleRunner.Event → Option RuleRunner.SenderAction → Prop where
  | create {n} : WorkerSample n .dispatch (.gap (.fleet (.base (.engine (.engine (.create 0)))))) none
  | eligible {n} verdict : WorkerSample n .dispatch (.eligibility verdict) none
  | reserve {n} : WorkerSample n .daemon (.gap (.fleet (.base (.admission (.reserve 3))))) none
  | grant {n} : WorkerSample n .dispatch (.gap (.fleet (.base (.admission (.reply 3))))) none
  | offer {n} : WorkerSample n .dispatch (.sender (.offer (.grant 3))) (some (.offer (.grant 3)))
  | arrive : WorkerSample 5 .daemon (.sender (.arrive (.grant 3))) (some (.arrive (.grant 3)))
  | receive {n} : WorkerSample n .daemon (.sender (.receive (.grant 3))) (some (.receive (.grant 3)))
  | reconnect {n} mark : WorkerSample n .daemon (.gap (.reconnect mark)) none
  | start {n} : WorkerSample n .daemon (.gap (.fleet (.start workerRoot 3))) none
  | send {n} : WorkerSample n .daemon (.gap (.fleet (.send 3))) none
  | ready : WorkerSample 10 .daemon (.ingress (.ready 3)) none
  | accept : WorkerSample 11 .daemon (.acceptReady 3) none
  | openChoice {n} id : WorkerSample n .dispatch (.openChoice workerRoot id) none
  | readChoice {n} : WorkerSample n .daemon (.dutyInput (.work 4) 3) none
  | decideWork {n} : WorkerSample n .agent (.gap (.fleet (.base (.engine (.engine (.workDecided 4)))))) none
  | enqueue {n} duty : WorkerSample n .daemon (.gap (.fleet (.base (.work (.enqueue 6 duty))))) none
  | workReply {n} : WorkerSample n .dispatch (.gap (.fleet (.base (.work (.answer 6))))) none
  | begin {n} : WorkerSample n .daemon (.gap (.fleet (.beginRelease 1))) none
  | releaseEnd {n} : WorkerSample n .daemon (.releaseEndInput 1) none
  | finish {n} : WorkerSample n .daemon (.gap (.fleet (.finishRelease 1))) none
  | architectEnd {n} : WorkerSample n .daemon (.gap (.fleet (.base endAction))) none
  | disconnect {n} : WorkerSample n .daemon (.gap .disconnect) none
  | crash {n} : WorkerSample n .dispatch (.drain (.crash 0)) none
  | tick {n} : WorkerSample n .daemon (.gap (.fleet .tick)) none
  | boot {n} : WorkerSample n .dispatch (.drain (.boot 0)) none

private theorem workerSample (merge : OpaqueMerge.State) (n : Nat) :
    let r := settledWorkerRun merge
    WorkerSample n (r.owner n) (r.event n) (r.senderEvent n) := by
  let tape := settledWorkerPrefix merge
  let tail := settledWorkerTail merge
  change WorkerSample n ((tape.join tail rfl rfl rfl).owner n)
    ((tape.join tail rfl rfl rfl).event n) ((tape.join tail rfl rfl rfl).senderEvent n)
  by_cases early : n < 25
  · obtain ⟨part, event, sender⟩ := (tape.joinBefore tail rfl rfl rfl).2 n early
    rw [part, event, sender]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
    · exact .create
    · exact .eligible _
    · exact .reserve
    · exact .grant
    · exact .offer
    · exact .arrive
    · exact .receive
    · exact .reconnect _
    · exact .start
    · exact .send
    · exact .ready
    · exact .accept
    · exact .openChoice 4
    · exact .readChoice
    · exact .decideWork
    · exact .enqueue _
    · exact .workReply
    · exact .begin
    · exact .releaseEnd
    · exact .finish
    · exact .openChoice 5
    · exact .architectEnd
    · exact .disconnect
    · exact .crash
    · exact .boot
    · omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt early)
    rw [tape.joinOwnerAtTail tail rfl rfl rfl k, tape.joinEventAtTail tail rfl rfl rfl k,
      tape.joinSenderEventAtTail tail rfl rfl rfl k]
    change WorkerSample (25+k) (cycleOwner (k%5)) (cycleEvent merge (k/5) (k%5)) none
    rcases cyclePhaseRange k with p | p | p | p | p <;> rw [p]
    · exact .crash
    · exact .reconnect _
    · exact .tick
    · exact .disconnect
    · exact .boot

private def workerEntry : RuleRunner.Event → Option Input
  | .gap (.fleet (.base (.engine (.engine (.create i))))) => some (.dispatch (.base (.engine (.engine (.create i)))))
  | .gap (.fleet (.base (.engine (.engine (.workDecided id))))) =>
    some (.agent (.base (.engine (.engine (.workDecided id)))))
  | .ingress (.ready id) => some (.ready id)
  | .gap (.fleet (.beginRelease n)) => some (.releaseBegin n)
  | .releaseEndInput n => some (.releaseEnd n)
  | .gap .disconnect => some .disconnect
  | .sender (.arrive request) => some (.senderAccepted request)
  | other => nativeInputAt other

private structure WorkerInputFacts (n : Nat) (p : Part) (event : RuleRunner.Event)
    (tag : Option RuleRunner.SenderAction) : Prop where
  nativeRead : ∀ i, nativeInputAt event = some i → workerEntry event = some i
  nativeWrite : ∀ i, i.isNativeIntake → workerEntry event = some i → nativeInputAt event = some i
  ready : ∀ id, workerEntry event = some (.ready id) ↔ event = .ingress (.ready id)
  readySample : ∀ id, event = .ingress (.ready id) → n = 10 ∧ id = 3
  noStop : ∀ stop, workerEntry event ≠ some (.stopFeed stop) ∧ event ≠ .ingress (.stopFeed stop)
  connected : ∀ id, timedEvent event = some (.connected id) → n = 11 ∧ id = 3
  noAsk : ∀ ask, timedEvent event ≠ some (.base (.engine (.engine (.answerAsk ask))))
  begin : ∀ id, timedEvent event = some (.beginRelease id) → workerEntry event = some (.releaseBegin id)
  releaseEnd : ∀ id, workerEntry event = some (.releaseEnd id) ↔ event = .releaseEndInput id
  noWireLoss : ∀ id, event ≠ .request (.lose id)
  disconnect : event = .gap .disconnect → workerEntry event = some .disconnect
  agent : ∀ e, tag = none → p = .agent → timedEvent event = some e → workerEntry event = some (.agent e)
  arrival : ∀ req, tag = some (.arrive req) → workerEntry event = some (.senderAccepted req)
  arrivalSample : ∀ req, workerEntry event = some (.senderAccepted req) → n = 5 ∧ req = .grant 3
  noReplyLoss : ∀ req, tag ≠ some (.lose req)
  noSilence : ∀ req, tag ≠ some (.silence req)
  noController : p ≠ .controller
  dispatch : ∀ e, p = .dispatch → timedEvent event = some e → DispatchCommand e → workerEntry event = some (.dispatch e)

private theorem inputFacts {n p event tag} (label : WorkerSample n p event tag) :
    WorkerInputFacts n p event tag := by
  cases label <;> constructor <;>
    simp [workerEntry, nativeInputAt, Input.isNativeIntake, timedEvent, RuleRunner.Event.capturedFleet,
      RuleRunner.EligibilityVerdict.event, DispatchCommand, endAction]
  all_goals intro i native equal; cases equal; cases native

def settledWorkerInputs (merge : OpaqueMerge.State) : InputTrace :=
  FairContinuation.sampleScript (fun n => workerEntry ((settledWorkerRun merge).event n)) (fun _ => true) {}

theorem settledWorkerCausal (merge : OpaqueMerge.State) :
    CausalInputs (settledWorkerRun merge) (settledWorkerInputs merge) := by
  let r := settledWorkerRun merge
  let input := settledWorkerInputs merge
  have entry (n : Nat) : input.at n = workerEntry (r.event n) := by simp [input, settledWorkerInputs, r]
  have fact (n : Nat) := inputFacts (workerSample merge n)
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    FairContinuation.sampleScriptDelivers (by intro _ _ _ _; rfl),
    FairContinuation.sampleScriptListed, FairContinuation.sampleScriptOrdered, rfl⟩, ?_, ?_, ?_⟩
  · intro n i seen; rw [entry]; exact (fact n).nativeRead i seen
  · intro n i native seen; rw [entry] at seen; exact (fact n).nativeWrite i native seen
  · intro n id; rw [entry]; exact (fact n).ready id
  · intro n stop; rw [entry]; exact ⟨fun h => ((fact n).noStop stop).1 h |>.elim,
      fun h => ((fact n).noStop stop).2 h |>.elim⟩
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).connected id seen
    exact ⟨10, by decide, rfl⟩
  · intro n ask seen; exact ((fact n).noAsk ask seen).elim
  · intro n id seen; rw [entry]; exact Or.inl ((fact n).begin id seen)
  · intro n id; rw [entry]; exact (fact n).releaseEnd id
  · intro n id seen; exact ((fact n).noWireLoss id seen).elim
  · intro n seen; rw [entry]; exact (fact n).disconnect seen
  · intro n e tag owner seen; rw [entry]; exact (fact n).agent e tag owner seen
  · intro n req seen; rw [entry]; exact (fact n).arrival req seen
  · intro n req seen; exact ((fact n).noReplyLoss req seen).elim
  · intro n req seen; exact ((fact n).noSilence req seen).elim
  · intro n e owner _; exact ((fact n).noController owner).elim
  · intro n e owner seen command; rw [entry]; exact (fact n).dispatch e owner seen command
  · intro n id seen
    obtain ⟨rfl, rfl⟩ := (fact n).readySample id seen
    exact ⟨9, by decide, workerRoot, rfl, rfl, rfl⟩
  · intro n stop seen; exact ((fact n).noStop stop).2 seen |>.elim
  · intro n req seen
    rw [entry] at seen
    obtain ⟨rfl, rfl⟩ := (fact n).arrivalSample req seen
    exact ⟨5, Nat.le_refl _, by intro impossible; cases impossible⟩

#print axioms settledWorkerCausal

private abbrev TailState (merge : OpaqueMerge.State) (n : Nat) := (settledWorkerTail merge).state n

private theorem tailAttemptEnded (merge : OpaqueMerge.State) (n id : Nat) (a : Attempt)
    (found : (world (TailState merge n)).daemon.attempts id = some a) : a.phase = .ended := by
  change put (put (put (fun _ => none) 3 (some (⟨workerRoot, .architect, .pending⟩ : Attempt))) 3
    (some ⟨workerRoot, .architect, .running⟩)) 3 (some ⟨workerRoot, .architect, .ended⟩) id = some a at found
  by_cases here : id = 3
  · subst id
    have equal := Option.some.inj found
    exact congrArg Attempt.phase equal.symm
  · simp [put, here] at found

private theorem tailNoLive (merge : OpaqueMerge.State) (n id : Nat) {key phase role}
    (alive : phase ≠ .ended) (found : (world (TailState merge n)).daemon.attempts id = some ⟨key, role, phase⟩) : False :=
  alive (tailAttemptEnded merge n id _ found)

private theorem tailNoCurrentReader (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey)
    (reader : (world (TailState merge n)).currentArchitect key id) : False :=
  tailNoLive merge n id (by decide) reader.2

private theorem tailOnlyRoot (merge : OpaqueMerge.State) (n issue : Nat) {row : Issue}
    (found : (world (TailState merge n)).dispatch.issues issue = some row) : issue = 0 := by
  by_cases root : issue = 0
  · exact root
  · change put (put (fun _ => none) 0 _) 0 _ issue = some row at found
    simp [put, root] at found

private theorem tailGap (merge : OpaqueMerge.State) (n : Nat) :
    ∃ cursor, (TailState merge n).gap = some cursor := ⟨_, rfl⟩

private theorem tailConfigured (merge : OpaqueMerge.State) (n : Nat) :
    (TailState merge n).native.limits = some {} := by
  change (cycleState merge (n/5) (n%5)).native.limits = some {}
  rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p] <;> rfl

private theorem tailNoStartEdge (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey)
    {event next} (label : timedEvent event = some (.start key id))
    (move : RuleRunner.Step Original (TailState merge n) .daemon event next) : False := by
  obtain ⟨cursor, tracked⟩ := tailGap merge n
  rcases architectStartRoute label with rfl | rfl
  · cases move <;> cases tracked.symm.trans (by assumption : (TailState merge n).gap = none)
  obtain ⟨online, up, row, found⟩ := trackedArchitectUsesJointWindow tracked (tailConfigured merge n) move
  have root := tailOnlyRoot merge n key.issue found
  exact settledWorkerNeverJoint merge n
    ⟨fun other seen => Option.some.inj (tracked.symm.trans seen) ▸ online, root ▸ up⟩

private theorem tailNoWorkerEdge (merge : OpaqueMerge.State) (n id : Nat) (key : EscalationKey)
    {next} (move : RuleRunner.Step Original (TailState merge n) .daemon (.gap (.fleet (.worker key id))) next) : False := by
  obtain ⟨cursor, tracks⟩ := tailGap merge n
  have cfg := tailConfigured merge n
  obtain ⟨online, up⟩ := trackedWorkerUsesJointWindow tracks cfg move
  have root : key.issue = 0 := by
    cases move
    have native : ∃ t, Original.permitsNativeGap (TailState merge n) (.fleet (.worker key id)) t :=
      ⟨_, by assumption⟩
    obtain ⟨t, permits⟩ := native
    have owned : RuleRunner.nativeDeciderOwns (TailState merge n).native.drain (TailState merge n).fleet key := by
      have full : Original.allowsNormal (TailState merge n).native ∧
          Original.permitsCompetingStart (TailState merge n) ∧
          Original.permitsEpoch (TailState merge n).fleet key ∧
          (RuleRunner.nativeDeciderOwns (TailState merge n).native.drain (TailState merge n).fleet key ∨
            Original.authorsForeignStart = true) ∧
          (RuleRunner.currentWorkerAuthorization (TailState merge n).native.drain (TailState merge n).fleet key id ∨
            Original.fleet = .startsUnrequestedWorker) := by
        simpa only [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, cfg] using permits
      rcases full.2.2.2.1 with owned | fault
      · exact owned
      · cases fault
    obtain ⟨_, found, _⟩ := owned
    exact tailOnlyRoot merge n _ found
  exact settledWorkerNeverJoint merge n
    ⟨fun other seen => Option.some.inj (tracks.symm.trans seen) ▸ online, root ▸ up⟩

private def WorkerServiceTag (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ DispatchHandler e ∨ (∃ id, e = .base (.engine (.engine (.commitAsk id)))) ∨
    ∃ id duty, e = .base (.work (.enqueue id duty))

private theorem workerTimedRoute {label : RuleRunner.Event} {event : TimedFleet.Event}
    (seen : timedEvent label = some event) (handler : WorkerServiceTag event) :
    label = .fleet event ∨ label = .gap (.fleet event) := by
  cases label <;> try contradiction
  case fleet tag => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap tag =>
    cases tag <;> try contradiction
    exact Or.inr (congrArg (fun t => RuleRunner.Event.gap (.fleet t)) (Option.some.inj seen))
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen
    subst event
    simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at handler
  case dutyInput duty id =>
    cases duty <;> try contradiction
    have same := Option.some.inj seen
    subst event
    simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at handler
  case duties e =>
    cases e <;> try contradiction
    all_goals try (cases ‹NativeDuties.Duty› <;> try contradiction)
    all_goals
      have same := Option.some.inj seen
      subst event
      simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at handler
  all_goals
    have same := Option.some.inj seen
    subst event
    simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at handler

private theorem workerTailNoAdmission (merge : OpaqueMerge.State) (n : Nat) {p e t}
    (tag : WorkerServiceTag (.base (.admission e)))
    (move : Admission.Step (fleet (TailState merge n)).admission p e t) : False := by
  cases move <;> simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at tag
  case reserve =>
    have room : (fleet (TailState merge n)).occupied.length < (fleet (TailState merge n)).engine.capacity := by assumption
    exact (Nat.lt_irrefl 1) room
  case answer =>
    expose_names
    have same : id = 3 := by
      apply Classical.byContradiction
      intro different
      change put (fun _ => none) 3 _ id = some r at sent
      simp [put, different] at sent
    subst id
    cases unanswered
  case release =>
    expose_names
    have same : r = (⟨3, workerRoot, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) := List.mem_singleton.mp held
    subst r
    rcases reason with ⟨_, refused⟩ | ⟨row, found, bad⟩
    · cases refused
    · have equal : workerRow = row := Option.some.inj found.symm |>.symm
      subst row
      rcases bad with bad | bad | bad | bad | bad <;> first | exact bad rfl | cases bad

private theorem workerTailNoEngine (merge : OpaqueMerge.State) (n : Nat) {p e t}
    (tag : WorkerServiceTag (.base (.engine e)))
    (move : Engine.V7.Step (fleet (TailState merge n)).engine p e t) : False := by
  cases move <;> simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at tag
  case engine =>
    cases ‹Move _ _ _ _› <;> try solve | simp at tag
    case wakePersonWait => cases (by assumption : (world (TailState merge n)).daemon.personWaits _ = some _)
    case nudgeArchitect => exact tailNoLive merge n _ (phase := .running) (by decide) (by assumption)
    case commitAsk => cases (by assumption : (world (TailState merge n)).agents.personAskIntents _ = some _)
  case overdueChild | reportRepeatedFailure =>
    have parent := ‹ParentDutyKey.current _ _›.1
    have absent (i : Nat) : (world (TailState merge n)).dispatch.parents i = none := by
      change put (fun _ => none) 0 none i = none
      simp [put]
    cases (absent _).symm.trans parent
  case commitDuty | refuseStaleDuty | rearmDuty =>
    cases (by assumption : (fleet (TailState merge n)).engine.pending _ = some _)
  case commitParentChoice | stopForChild =>
    cases (by assumption : (fleet (TailState merge n)).engine.parentChoices _ = some _)
  case cancelParentChoice => cases (by assumption : ((fleet (TailState merge n)).engine.owed _).isSome = true)
  case commitParentEffect => cases (by assumption : (fleet (TailState merge n)).engine.decisions _ = some _)

private theorem tailDecisionOnly (merge : OpaqueMerge.State) (n id : Nat) {decision : AuthoredDecision}
    (found : (world (TailState merge n)).agents.decisions id = some decision) : id = 4 := by
  by_cases equal : id = 4
  · exact equal
  · change put (fun _ => none) 4 _ id = some decision at found
    simp [put, equal] at found

private theorem workerTailNoWork (merge : OpaqueMerge.State) (n : Nat) {p e t}
    (tag : WorkerServiceTag (.base (.work e))) (move : WorkStep (fleet (TailState merge n)).work p e t) : False := by
  cases move <;> simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at tag
  case enqueue =>
    expose_names
    cases duty with
    | deliver report =>
      obtain ⟨_, _, present, _⟩ := ‹(DispatchDuty.deliver report).effect.ready _›
      cases present
    | commit obligation decision =>
      obtain ⟨_, _, _, _, _, _, found, _, unanswered, _⟩ := ‹(DispatchDuty.commit obligation decision).effect.ready _›
      have equal := tailDecisionOnly merge n obligation found
      subst obligation
      cases unanswered
  all_goals
    expose_names
    have same : id = 6 := by
      apply Classical.byContradiction
      intro other
      change put (fun _ => none) 6 _ id = some duty at sent
      simp [put, other] at sent
    subst id
    cases pending

private theorem workerTailNoTimedHandler (merge : OpaqueMerge.State) (n : Nat) {p label event next}
    (move : RuleRunner.Step Original (TailState merge n) p label next) (seen : timedEvent label = some event)
    (tag : WorkerServiceTag event) : False := by
  obtain ⟨cursor, tracked⟩ := tailGap merge n
  rcases workerTimedRoute seen tag with rfl | rfl
  · cases move <;> cases tracked.symm.trans (by assumption : (TailState merge n).gap = none)
  by_cases worker : ∃ key id, event = .worker key id
  · obtain ⟨key, id, rfl⟩ := worker
    have daemon : p = .daemon := by
      cases move
      cases ‹GapControls.Step _ _ _ _ _›
      cases ‹TimedFleet.Step _ _ _ _›
      rfl
    subst p
    exact tailNoWorkerEdge merge n id key move
  have timedMove : TimedFleet.Step (TailState merge n).fleet p event next.fleet := by
    cases move
    case gapDropChildFailureDuty =>
      cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault
    cases ‹GapControls.Step _ _ _ _ _›
    assumption
  generalize next.fleet = after at timedMove
  cases timedMove <;> try solve | simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at tag
  case base =>
    cases ‹Fleet.Step _ _ _ _› <;> try solve | simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at tag
    case admission => exact workerTailNoAdmission merge n tag (by assumption)
    case engine => exact workerTailNoEngine merge n tag (by assumption)
    case work => exact workerTailNoWork merge n tag (by assumption)
    case terminal =>
      cases ‹TerminalStep _ _ _ _› <;> try solve | simp [WorkerServiceTag, DaemonHandler, DispatchHandler] at tag
      all_goals cases (by assumption : (fleet (TailState merge n)).finalRequests _ = some _)
  case worker => exact worker ⟨_, _, rfl⟩
  case send | timeout | retire =>
    have attempt := (‹(TailState merge n).fleet.pending _ _›).2.2
    exact tailNoLive merge n _ (by decide) attempt
  case finishRelease =>
    cases ‹Fleet.Step _ _ _ _›
    cases (by assumption : (fleet (TailState merge n)).release = .active _)

private theorem noRecurringWorkerService (merge : OpaqueMerge.State) {p label}
    (blocked : ∀ n e t, label e → RuleRunner.Step Original (TailState merge n) p e t → False) :
    Services (settledWorkerTail merge) p label := by
  intro n recurring
  obtain ⟨m, _, e, t, selected, taken, _⟩ := recurring n (Nat.le_refl _)
  exact (blocked m e t selected taken).elim

private theorem workerTimedFamily (merge : OpaqueMerge.State) {p label}
    (selects : ∀ e, label e → ∃ event, timedEvent e = some event ∧ WorkerServiceTag event) :
    Services (settledWorkerTail merge) p label := by
  apply noRecurringWorkerService merge
  intro n e next chosen taken
  obtain ⟨event, seen, tag⟩ := selects e chosen
  exact workerTailNoTimedHandler merge n taken seen tag

private theorem tailLedgerOutside (merge : OpaqueMerge.State) (n i : Nat) (other : i ≠ 0) :
    let s := TailState merge n
    (s.native.drain.ledger s.fleet i).process = .running ∧
      ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode := by
  let s := TailState merge n
  have blank : s.native.drain.control i = none := by
    change (cycleState merge (n/5) (n%5)).native.drain.control i = none
    have departed : (departedOffline merge).native.drain.control i = none := rfl
    have keep (s : RuleRunner.State) (process : OpaqueModeDrain.Process) :
        (putProcess s process).native.drain.control i = s.native.drain.control i := by
      simp [putProcess, NativeDrain.State.setControl, put, other]
    change (if n%5 = 0 then (cycleBase merge).native else (putProcess (cycleBase merge) .crashed).native).drain.control i = none
    split
    · change (putProcess (putProcess (departedOffline merge) .crashed) .recovered).native.drain.control i = none
      rw [keep, keep, departed]
    · change (putProcess (putProcess (putProcess (departedOffline merge) .crashed) .recovered) .crashed).native.drain.control i = none
      rw [keep, keep, keep, departed]
  have absent : (world s).dispatch.issues i = none := by
    change put (put (fun _ => none) 0 _) 0 _ i = none
    simp [put, other]
  dsimp only
  change (s.native.drain.ledger s.fleet i).process = .running ∧ _
  unfold NativeDrain.State.ledger
  rw [blank, show (NativeDrain.world s.fleet).dispatch.issues i = none from absent]
  exact ⟨rfl, _, rfl⟩

private theorem tailActivePhase (merge : OpaqueMerge.State) (n i : Nat) :
    let s := TailState merge n
    ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode := by
  by_cases root : i = 0
  · subst i
    change ∃ mode, ((cycleState merge (n/5) (n%5)).native.drain.ledger
      (cycleState merge (n/5) (n%5)).fleet 0).phase = .active mode
    rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p] <;> exact ⟨.a2, rfl⟩
  · exact (tailLedgerOutside merge n i root).2

private theorem tailNoDrain (merge : OpaqueMerge.State) (n i : Nat) :
    ¬ NativeDrain.InDrain (TailState merge n).native.drain (TailState merge n).fleet i := by
  obtain ⟨_, active⟩ := tailActivePhase merge n i
  rintro ⟨_, _, _, draining⟩
  cases active.symm.trans draining

private theorem tailRequestService (merge : OpaqueMerge.State) (p : Part) (event : RequestTransport.Event) :
    Services (settledWorkerTail merge) p (· = .request event) := by
  apply noRecurringWorkerService merge
  intro n label next equal move
  subst label
  cases move
  cases (by assumption : (TailState merge n).request = some _)

private theorem tailNoSavedReady (merge : OpaqueMerge.State) (n id : Nat) :
    (TailState merge n).native.savedReady id = none := by
  change (cycleState merge (n/5) (n%5)).native.savedReady id = none
  rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p] <;> rfl

private theorem tailNilFinalization (merge : OpaqueMerge.State) (n : Nat) :
    (TailState merge n).native.finalization = {} := by
  change (cycleState merge (n/5) (n%5)).native.finalization = {}
  rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p] <;> rfl

private theorem tailNoSessionFailure (merge : OpaqueMerge.State) (n attempt : Nat) :
    (TailState merge n).native.duties.failures attempt = none := by
  change (cycleState merge (n/5) (n%5)).native.duties.failures attempt = none
  rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p] <;> rfl

private theorem tailNoNewChoice (merge : OpaqueMerge.State) (n : Nat) (key : EscalationKey)
    (idle : NativeChoice.idleScope (TailState merge n).fleet key) : False := by
  obtain ⟨row, found, keyed, _⟩ := idle.1
  have root := tailOnlyRoot merge n key.issue found
  have rowAt : (world (TailState merge n)).dispatch.issues 0 = some workerRow := rfl
  change (world (TailState merge n)).dispatch.issues key.issue = some row at found
  rw [root] at found
  have exactRow := Option.some.inj (rowAt.symm.trans found)
  subst row
  have exactKey : key = workerRoot := by rw [keyed, root]; rfl
  subst key
  exact idle.2.2.2.2 (.work 5) ⟨_, rfl, rfl, rfl⟩

private theorem tailReconnect (merge : OpaqueMerge.State) :
    Services (settledWorkerTail merge) .daemon (fun event => ∃ watermark, event = .gap (.reconnect watermark)) := by
  intro n _
  refine ⟨5*n+1, by omega, ?_, ?_⟩
  · change cycleOwner ((5*n+1)%5) = .daemon
    rw [show (5*n+1)%5 = 1 by omega]
    rfl
  · change ∃ watermark, cycleEvent merge ((5*n+1)/5) ((5*n+1)%5) = .gap (.reconnect watermark)
    rw [show (5*n+1)%5 = 1 by omega]
    exact ⟨_, rfl⟩

private theorem tailBootService (merge : OpaqueMerge.State) (issue : Nat) :
    Services (settledWorkerTail merge) .dispatch (· = .drain (.boot issue)) := by
  by_cases root : issue = 0
  · subst issue
    intro n _
    refine ⟨5*n+4, by omega, ?_, ?_⟩
    · change cycleOwner ((5*n+4)%5) = .dispatch
      rw [show (5*n+4)%5 = 4 by omega]
      rfl
    · change cycleEvent merge ((5*n+4)/5) ((5*n+4)%5) = .drain (.boot 0)
      rw [show (5*n+4)%5 = 4 by omega]
      rfl
  · apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    have running := (tailLedgerOutside merge n issue root).1
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    cases running.symm.trans (by assumption : _ = .crashed)

private theorem settledWorkerNativeNeeds (merge : OpaqueMerge.State) {p label}
    (need : FairContinuation.NativeNeed p label) : Services (settledWorkerTail merge) p label := by
  cases need with
  | daemonTimed event authorized =>
    exact workerTimedFamily merge (fun _ seen => ⟨event, seen, Or.inl authorized⟩)
  | dispatchTimed event authorized =>
    exact workerTimedFamily merge (fun _ seen => ⟨event, seen, Or.inr (Or.inl authorized)⟩)
  | start key =>
    exact noRecurringWorkerService merge (by rintro n _ _ ⟨id, seen⟩ move; exact tailNoStartEdge merge n id key seen move)
  | enqueue duty =>
    exact workerTimedFamily merge (by rintro _ ⟨id, seen⟩; exact ⟨_, seen, Or.inr (Or.inr (Or.inr ⟨id, duty, rfl⟩))⟩)
  | endObsolete id =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases ‹GapControls.Step _ _ _ _ _›
    obtain ⟨_, _, _, found, _, phase, _, _⟩ := ‹(GapControls.Cursor.withFleet _ _).olderAttempt _ id›
    exact tailNoLive merge n id (by rw [phase]; decide) found
  | retry id => exact tailRequestService merge .daemon (.retry id)
  | receive id => exact tailRequestService merge .daemon (.receive id)
  | reconnect => exact tailReconnect merge
  | expire id =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    obtain ⟨_, _, pending, _⟩ := move.queueExpiry
    exact tailNoLive merge n id (by decide) pending.2.2
  | workerDue id since =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    exact tailNoLive merge n id (phase := .running) (by decide) (by assumption)
  | workerExhaust id =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    exact tailNoLive merge n id (phase := .running) (by decide) (by assumption)
  | silent owed attempt =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    exact tailNoCurrentReader merge n attempt _ (by assumption)
  | cancel issue attempt =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact tailNoDrain merge n issue (by assumption)
  | retire id =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    case retireOlder =>
      expose_names
      exact live (tailAttemptEnded merge n id _ found)
  | recoverReady id =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases (tailNoSavedReady merge n id).symm.trans (by assumption : _ = some _)
  | retireReady id =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases (tailNoSavedReady merge n id).symm.trans (by assumption : _ = some _)
  | carriedWorkerNudge attempt owed =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    have absent : (TailState merge n).native.drain.workerCancellations attempt = none := by
      change (cycleState merge (n/5) (n%5)).native.drain.workerCancellations attempt = none
      rcases cyclePhaseRange n with p | p | p | p | p <;> rw [p] <;> rfl
    cases move
    expose_names
    obtain ⟨_, recorded, _⟩ := allowed
    cases absent.symm.trans recorded
  | commitAsk id =>
    exact workerTimedFamily merge (fun _ seen => ⟨_, seen, Or.inr (Or.inr (Or.inl ⟨id, rfl⟩))⟩)
  | session attempt seq =>
    apply noRecurringWorkerService merge
    rintro n _ next ⟨owed, rfl⟩ move
    cases move
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases (tailNoSessionFailure merge n attempt).symm.trans (by assumption : _ = some _)
  | workerSource attempt since =>
    apply noRecurringWorkerService merge
    rintro n _ next ⟨owed, rfl⟩ move
    cases move
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact tailNoLive merge n attempt (phase := .running) (by decide) (by assumption)
  | finalized key outcome =>
    apply noRecurringWorkerService merge
    rintro n _ next ⟨owed, rfl⟩ move
    have absent := congrArg (fun s : NativeFinalization.State => s.outcomes key) (tailNilFinalization merge n)
    cases move
    · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases absent.symm.trans (by assumption : _ = some _)
    · simp [RuleRunner.Rules.creditsWrongDelivery] at *
    · contradiction
  | publishFinal key outcome =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    have absent := congrArg (fun s : NativeFinalization.State => s.recorded key) (tailNilFinalization merge n)
    cases move
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    cases absent.symm.trans (by assumption : _ = some _)
  | drainBoot issue => exact tailBootService merge issue
  | attachedBoot =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases (by assumption : (TailState merge n).modeIssue = some _)
  | choice key =>
    apply noRecurringWorkerService merge
    rintro n _ next ⟨owed, rfl⟩ move
    cases move
    exact tailNoNewChoice merge n key (by assumption)
  | authorizeCancel issue attempt =>
    apply noRecurringWorkerService merge
    intro n label next chosen move
    subst label
    cases move
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact tailNoDrain merge n issue (by assumption)
  | publishReply id => exact tailRequestService merge .dispatch (.publish id)

private theorem workerScopedNeeds (merge : OpaqueMerge.State) {selects}
    (need : FairContinuation.ScopedNeed selects) : ServicesAt (settledWorkerTail merge) .dispatch selects := by
  intro n recurring
  obtain ⟨m, _, event, next, selected, move, _⟩ := recurring n (Nat.le_refl _)
  exfalso
  cases need with
  | conclusion i ep =>
    change (∃ target, event = .drain (.finishSwitch i ep target)) ∨ event = .drain (.abortSwitch i ep) ∨
      ((TailState merge m).modeIssue = some i ∧ _) at selected
    obtain ⟨_, active⟩ := tailActivePhase merge m i
    rcases selected with ⟨target, rfl⟩ | rfl | ⟨attached, _⟩
    · cases move
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      cases active.symm.trans (by assumption : _ = .draining _ _)
    · cases move
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      cases active.symm.trans (by assumption : _ = .draining _ _)
    · cases attached
  | nativeDisposition i ep addr source =>
    obtain ⟨⟨_, _, draining⟩, _⟩ := selected
    obtain ⟨_, active⟩ := tailActivePhase merge m i
    cases active.symm.trans draining
  | attachedDisposition i ep source =>
    have attached := selected.1
    cases attached
  | dutyDisposition i ep duty =>
    obtain ⟨record, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    obtain ⟨_, active⟩ := tailActivePhase merge m i
    cases active.symm.trans draining
  | preTicketCancellation i attempt source =>
    obtain ⟨_, _, enabled⟩ := selected
    exact tailNoDrain merge m i enabled.1
  | rejectDecision obligation decision =>
    have guard := selected.1
    have equal := tailDecisionOnly merge m obligation guard.2.1
    subst obligation
    cases guard.2.2.1

private theorem recordedNonworkIsGrant (merge : OpaqueMerge.State) (n : Nat) (req : RuleRunner.RequestRef)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RuleRunner.RequestRecorded (TailState merge n) req) :
    req = .grant 3 := by
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id; rfl
    · change put (fun _ => none) 3 _ id ≠ none at recorded
      exact (recorded (by simp [put, same])).elim
  | work id => exact (nonWork id rfl).elim
  | terminal id => exact (recorded rfl).elim
  | parent id => exact (recorded rfl).elim

private theorem tailSenderServices (merge : OpaqueMerge.State) (p : Part) (action : RuleRunner.SenderAction) :
    SenderService (settledWorkerTail merge) p action := by
  intro n recurring
  obtain ⟨m, _, next, step, _⟩ := recurring n (Nat.le_refl _)
  let sender := (settledWorkerPrefix merge).sender 25
  change RuleRunner.SenderStep (TailState merge m) sender p action next at step
  have blocked (req : RuleRunner.RequestRef) (nonWork : ∀ id, req ≠ .work id)
      (recorded : RuleRunner.RequestRecorded (TailState merge m) req)
      (fresh : sender.reply req = none) : False := by
    have grant := recordedNonworkIsGrant merge m req nonWork recorded
    subst req
    cases fresh
  have notOffered (req : RuleRunner.RequestRef) : sender.offered req = none := by
    change put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none req = none
    by_cases grant : req = .grant 3 <;> simp [put, grant]
  cases step <;> first
  | exact (blocked _ (by assumption) (by assumption) (by assumption)).elim
  | cases (notOffered _).symm.trans (by assumption : _ = some ())

private theorem tailDutyServices (merge : OpaqueMerge.State) (duty : NativeDuties.Duty) (id : Nat) :
    DutyService (settledWorkerTail merge) duty id := by
  intro n recurring
  obtain ⟨m, _, ⟨_, _, _, step, _⟩, _⟩ := recurring n (Nat.le_refl _)
  obtain ⟨_, _, key, _, _, reader, _, _, after, _⟩ := step.deliveryExactly
  have worldAfter := (congrArg NativeDuties.world after).trans
    (NativeDuties.deliver_current (TailState merge m).fleet duty id)
  rw [worldAfter] at reader
  exact (tailNoCurrentReader merge m id key reader).elim

private theorem settledWorkerClock (merge : OpaqueMerge.State) : ClockRuns (settledWorkerTail merge) := by
  intro n due
  refine ⟨5*(n+due), by omega, ?_⟩
  change due ≤ (cycleState merge (5*(n+due)/5) (5*(n+due)%5)).fleet.now
  rw [show 5*(n+due)/5 = n+due by omega, show 5*(n+due)%5 = 0 by omega]
  exact Nat.le_add_left _ _

theorem settledWorkerTailTemporal (merge : OpaqueMerge.State) : Temporal (settledWorkerTail merge) := by
  apply FairContinuation.temporalOfServices (settledWorkerNativeNeeds merge) (workerScopedNeeds merge)
  · intro p action _
    exact tailSenderServices merge p action
  · exact tailDutyServices merge
  · intro n
    rfl
  · exact settledWorkerClock merge
  · intro n ep active _
    cases active

private theorem settledWorkerReleaseCarry (merge : OpaqueMerge.State) : (settledWorkerPrefix merge).ReleaseCarry := by
  intro n within episode active waiting
  have cut : n = 18 ∨ n = 19 := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest
    all_goals first | exact Or.inl rfl | exact Or.inr rfl | omega | cases active
  rcases cut with rfl | rfl
  · cases active
    exact Or.inl ⟨18, Nat.le_refl _, by decide, rfl, rfl⟩
  · cases active
    cases waiting

theorem settledWorkerTemporal (merge : OpaqueMerge.State) : Temporal (settledWorkerRun merge) :=
  (settledWorkerPrefix merge).temporalJoin (settledWorkerTail merge) rfl rfl rfl
    (settledWorkerReleaseCarry merge) (settledWorkerTailTemporal merge)

/-- Separate recurrent Envoy reconnect and drain boot do not supply a joint
window for this committed worker. The tape also services the independent
choice opened by the work reply before the architect actually leaves. -/
theorem fairWorkerAlternationCanLackJointAvailability (merge : OpaqueMerge.State) :
    ∃ (r : Runner Original) (input : InputTrace) (cut : Nat),
      Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      ¬ JointLaunchAvailability r (project r input) (.worker workerRoot 4) ∧
      ∀ n ≥ cut, WorkerOwed (r.state n) workerRoot 4 ∧ ¬ Seen r n (.worker workerRoot 4) := by
  refine ⟨settledWorkerRun merge, settledWorkerInputs merge, 25, ?_, settledWorkerCausal merge,
    settledWorkerTemporal merge, settledWorkerRunNoJoint merge _, settledWorkerRunNeverAllocates merge⟩
  refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor tracked
    exact (Option.some.inj tracked).symm
  · intro cursor impossible
    cases impossible

#print axioms settledWorkerTailTemporal
#print axioms settledWorkerTemporal
#print axioms fairWorkerAlternationCanLackJointAvailability

end Engine.V7.Contracts.Proofs.R9A
