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

private inductive CycleEdge : RuleRunner.Event → Prop where
  | crash : CycleEdge (.drain (.crash 0))
  | reconnect (mark : Nat) : CycleEdge (.gap (.reconnect mark))
  | tick : CycleEdge (.gap (.fleet .tick))
  | disconnect : CycleEdge (.gap .disconnect)
  | boot : CycleEdge (.drain (.boot 0))

private theorem workerCycleEdge (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (n : Nat) :
    CycleEdge ((workerAlternatingTail merge sender).event n) := by
  let k := n / 5
  obtain ⟨_, crash, _, reconnect, _, tick, _, disconnect, _, boot⟩ := workerAlternatingLabels merge sender k
  have phase : n = 5*k ∨ n = 5*k+1 ∨ n = 5*k+2 ∨ n = 5*k+3 ∨ n = 5*k+4 := by
    dsimp [k]
    omega
  rcases phase with same | same | same | same | same
  · rw [same, crash]; exact .crash
  · obtain ⟨mark, reconnect⟩ := reconnect
    rw [same, reconnect]; exact .reconnect mark
  · rw [same, tick]; exact .tick
  · rw [same, disconnect]; exact .disconnect
  · rw [same, boot]; exact .boot

private abbrev choiceSnapshot (s : RuleRunner.State) :=
  (({ s.fleet with now := 0 } : TimedFleet.State), s.native.choice, s.native.duties,
    s.native.limits, s.native.pendingInput)

private theorem cycleChoiceFrame {s t : RuleRunner.State} {p e}
    (label : CycleEdge e) (step : RuleRunner.Step Original s p e t) :
    choiceSnapshot t = choiceSnapshot s := by
  cases label
  case crash =>
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    rfl
  case boot =>
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    rfl
  case reconnect =>
    cases step
    cases ‹GapControls.Step _ _ _ _ _› <;>
      cases h : s.native.limits <;> rfl
  case disconnect =>
    cases step
    cases ‹GapControls.Step _ _ _ _ _›
    cases h : s.native.limits <;> rfl
  case tick =>
    cases step
    cases ‹GapControls.Step _ _ _ _ _›
    cases ‹TimedFleet.Step _ _ _ _›
    cases h : s.native.limits <;>
      simp only [choiceSnapshot, RuleRunner.NativeState.captureGap, RuleRunner.NativeState.captureFleet,
        RuleRunner.NativeState.afterFleet, NativeDuties.State.captureFleet, NativeChoice.observesFleet,
        GapControls.State.afterFleet, h, Option.isSome, ite_true, ite_false] <;> rfl

private theorem workerChoiceSnapshot (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (n : Nat) :
    choiceSnapshot ((workerAlternatingTail merge sender).state n) = choiceSnapshot (source merge) := by
  induction n with
  | zero => rfl
  | succ n earlier =>
    exact (cycleChoiceFrame (workerCycleEdge merge sender n)
      ((workerAlternatingTail merge sender).valid n).1).trans earlier

private theorem workerChoiceEnabled (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (n : Nat) :
    let s := (workerAlternatingTail merge sender).state n
    ∃ t, RuleRunner.Step Original s .dispatch (.openChoice workerRoot 5) t ∧
      RuleRunner.NativeUrgency.permits Original s (.openChoice workerRoot 5) := by
  let s := (workerAlternatingTail merge sender).state n
  have snapshot := workerChoiceSnapshot merge sender n
  have fleetEq := congrArg Prod.fst snapshot
  have native := congrArg Prod.snd snapshot
  have choice := congrArg Prod.fst native
  have duties := congrArg (fun x => x.2.1) native
  have cfg := (congrArg (fun x => x.2.2.1) native).trans (show (source merge).native.limits = some {} from rfl)
  have quiet := (congrArg (fun x => x.2.2.2) native).trans (show (source merge).native.pendingInput = none from rfl)
  have available : s.native.choice.candidate workerRoot 0 := by
    change s.native.choice = (source merge).native.choice at choice
    rw [choice]
    exact freshChoiceAfterWorkCommit merge
  have idle : NativeChoice.idleScope s.fleet workerRoot := by
    change NativeChoice.idleScope ({ s.fleet with now := 0 } : TimedFleet.State) workerRoot
    rw [fleetEq]
    exact initialChoiceIdle merge
  have fresh : NativeDuties.FreshOwed s.native.duties s.fleet 5 := by
    change NativeDuties.FreshOwed s.native.duties ({ s.fleet with now := 0 } : TimedFleet.State) 5
    change s.native.duties = (source merge).native.duties at duties
    rw [duties, fleetEq]
    exact ⟨rfl, rfl⟩
  have undecided : (world s).dispatch.decided 5 = none :=
    (congrArg (fun f : TimedFleet.State => (NativeDuties.world f).dispatch.decided 5) fleetEq).trans rfl
  exact ⟨_, .openChoice s workerRoot 5 0 {} cfg available idle fresh undecided,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

/-- The first worker tape cannot be mistaken for a fair control. Committing
its work opens a new choice candidate, and every sample of its five-edge
tail enables the same fresh choice without ever taking it. -/
theorem workerJoinedAlternationLacksChoiceService (merge : OpaqueMerge.State) :
    ¬ Temporal (workerJoinedAlternation merge) := by
  let tape := workerAlternatingPrefix merge
  let tail := workerAlternatingTail merge (tape.sender 21)
  let r := workerJoinedAlternation merge
  intro fair
  obtain ⟨_, _, _, _, _, _, _, _, choice, _⟩ := fair.2.1
  have served := choice workerRoot 21 (by
    intro k _
    obtain ⟨t, move, permits⟩ := workerChoiceEnabled merge (tape.sender 21) k
    have same : r.state (21+k) = tail.state k := tape.joinStateAtTail tail rfl rfl rfl k
    refine ⟨21+k, by omega, .openChoice workerRoot 5, t, ⟨5, rfl⟩, ?_, ?_⟩
    · change RuleRunner.Step Original (r.state (21+k)) .dispatch _ t
      rw [same]
      exact move
    · change RuleRunner.NativeUrgency.permits Original (r.state (21+k)) _
      rw [same]
      exact permits)
  obtain ⟨m, late, _, owed, taken⟩ := served
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le late
  have same : r.event (21+k) = tail.event k := tape.joinEventAtTail tail rfl rfl rfl k
  have actual := workerCycleEdge merge (tape.sender 21) k
  rw [← same, taken] at actual
  cases actual

#print axioms workerJoinedAlternationLacksChoiceService

#print axioms freshChoiceAfterWorkCommit

private abbrev releasedWorker (merge : OpaqueMerge.State) := (workerAlternatingPrefix merge).state 20

private def servedChoice (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := releasedWorker merge
  { s with fleet := NativeChoice.openOwed s.fleet workerRoot 5 0 (({} : Limits).choice 0)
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
  { s with native := { s.native with drain := s.native.drain.setControl 0 control }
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
    · exact ⟨cycleCrash _ rfl (by decide), rfl, permitsQuiet rfl⟩
    · exact ⟨cycleBoot _ rfl rfl, rfl, permitsQuiet rfl⟩
    · omega

#print axioms settledWorkerPrefix

private abbrev cycleBase (merge : OpaqueMerge.State) := (settledWorkerPrefix merge).state 25

private def cycleCursor (merge : OpaqueMerge.State) (k p : Nat) : GapControls.Cursor :=
  let s := cycleBase merge
  let c := s.gap.get (by rfl)
  { c with
    connected := decide (p = 2 ∨ p = 3)
    published := c.published + 2*k + (if p = 0 then 0 else 1)
    acknowledged := if p < 2 then c.acknowledged + 2*k else c.published + 2*k + 1
    observed := if k = 0 ∧ p < 2 then c.observed else GapControls.Snapshot.read s.fleet }

private def cycleState (merge : OpaqueMerge.State) (k p : Nat) : RuleRunner.State :=
  let s := cycleBase merge
  { s with fleet := { s.fleet with now := k + (if 3 ≤ p then 1 else 0) }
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
      change put (put (fun _ => none) 3 (some (⟨workerRoot, .architect, .running⟩ : Attempt))) 3
        (some (⟨workerRoot, .architect, .ended⟩ : Attempt)) id = none
      simp [put, same]
    simp [NativeTiming.meters, vacant]

private theorem cycleTickDrain (s : NativeDrain.State) (f t : TimedFleet.State) :
    s.afterFleet f .tick t = s := by
  cases s with
  | mk control rows =>
    change NativeDrain.State.mk control _ = _
    congr 1
    funext i
    simp [NativeDrain.State.afterFleet, NativeDrain.captureQueue, NativeDrain.captureCommit, NativeDrain.authors]

private theorem cycleTickNative (merge : OpaqueMerge.State) (k : Nat) :
    let s := cycleState merge k 2
    let f := { s.fleet with now := s.fleet.now + 1 }
    s.native.captureFleet s.fleet .tick f = s.native := by
  dsimp only
  simp only [RuleRunner.NativeState.captureFleet, RuleRunner.NativeState.afterFleet,
    RuleRunner.NativeState.captureWorkerEndTick, RuleRunner.NativeState.captureReleasePendingTick,
    RuleRunner.NativeState.captureReleaseDebtTick, NativeChoice.observesFleet, Bool.and_false,
    ite_false, cycleMeterStill, cycleTickDrain]
  rfl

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
  dsimp only
  have cfg : (cycleState merge k p).native.limits = some {} := by
    cases p <;> rfl
  rcases repair with rfl | ⟨_, rfl⟩ <;>
    simp only [RuleRunner.NativeState.captureGap, cfg, RuleRunner.NativeState.afterFleet,
      Option.isSome, ite_true, cycleMeterStill] <;>
    cases p <;> rfl

private theorem cycleValid (merge : OpaqueMerge.State) (k p : Nat) (within : p < 5) :
    RuleRunner.Step Original (cycleState merge k p) (cycleOwner p) (cycleEvent merge k p)
      (if p + 1 = 5 then cycleState merge (k+1) 0 else cycleState merge k (p+1)) := by
  rcases p with _ | _ | _ | _ | _ | rest
  · exact cycleCrash _ rfl (by decide)
  · have step := reconnectForCycle (s := cycleState merge k 1) (cursor := cycleCursor merge k 1) rfl rfl rfl
    have native := cycleRepairNative merge k 1 (Or.inr ⟨_, rfl⟩)
    simpa only [cycleEvent, cycleOwner, Nat.reduceAdd, Nat.reduceEqDiff, ite_false,
      repairState, GapControls.State.reconcile, GapControls.State.cursor, native] using step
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
    simpa only [cycleTickNative merge k] using step
  · have step := disconnectForCycle (s := cycleState merge k 3) (cursor := cycleCursor merge k 3) rfl rfl rfl
    have native := cycleRepairNative merge k 3 (Or.inl rfl)
    simpa only [cycleEvent, cycleOwner, Nat.reduceAdd, Nat.reduceEqDiff, ite_false,
      repairState, GapControls.State.cursor, native] using step
  · have step := cycleBoot (cycleState merge k 4) rfl rfl
    -- Both published and acknowledged counters advance by two per round.
    simpa [cycleState, cycleCursor, cycleEvent, cycleOwner, putProcess, Nat.mul_add,
      Nat.add_assoc, NativeDrain.State.ledger, NativeDrain.State.setControl, put] using step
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
        simp [cycleState]
    · have div : (n+1)/5 = n/5 := by omega
      have mod : (n+1)%5 = n%5+1 := by omega
      refine ⟨?_, rfl, ?_⟩
      · simpa [boundary, div, mod] using step
      · apply permitsQuiet
        change (cycleState merge (n/5) (n%5)).native.pendingInput = none
        simp [cycleState]

def settledWorkerRun (merge : OpaqueMerge.State) : Runner Original :=
  (settledWorkerPrefix merge).join (settledWorkerTail merge) rfl rfl rfl

#print axioms settledWorkerTail
#print axioms settledWorkerRun

end Engine.V7.Contracts.Proofs.R9A
