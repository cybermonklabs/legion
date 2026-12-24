import Engine.Proofs.R12b2.SilenceFair

namespace Engine.V7.Proofs.R12b2.ArchitectSilence

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def old : Attempt := ⟨key, .architect, .ended⟩
private def pending : Attempt := ⟨key, .architect, .pending⟩
private def ticket : StartClock := ⟨key, .architect, 4⟩
private def stamp : OpaqueModeDrain.Effect := ⟨8, .start, .a2, 0⟩
private def executeStamp : OpaqueModeDrain.Effect := ⟨8, .executionGrant, .a2, 0⟩
private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def afterBackoff (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := (silenceReceiptedPrefix false merge).state 17
  capture s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem backoffStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original ((silenceReceiptedPrefix false merge).state 17) .daemon (.fleet .tick) (afterBackoff merge) := by
  let s := (silenceReceiptedPrefix false merge).state 17
  have drain : Original.permitsDrainFleet s .tick (afterBackoff merge).fleet := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet s (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem onlyEnded (merge : OpaqueMerge.State) :
    ¬ LiveOrReplacing (world (afterBackoff merge)) key := by
  rintro ⟨id, a, found, _, _, live⟩
  by_cases hit : id = 3
  · subst id
    have eq : old = a := Option.some.inj found
    subst a
    rcases live with h | h <;> cases h
  · change put (put (put (fun _ => none) 3 (some pending)) 3 (some { pending with phase := .running }))
      3 (some old) id = some a at found
    simp [put, hit] at found

private def restarted (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := afterBackoff merge
  let f := NativeTiming.mapDaemon s.fleet fun d => { d with attempts := put d.attempts 8 (some pending) }
  capture s (.start key 8) { f with starts := put f.starts 8 (some ticket) }

private theorem acceptsFreshRestart (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (afterBackoff merge) .daemon (.fleet (.start key 8)) (restarted merge) := by
  let s := afterBackoff merge
  let t := (restarted merge).fleet
  have held : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have noWait : ¬ (world s).openPersonWait key := by rintro ⟨_, _, missing, _⟩; cases missing
  have actual : TimedFleet.Step s.fleet .daemon (.start key 8) t :=
    .start _ _ _ _ (.engine _ _ _ _ (.retryArchitect _ _ 8 row 3 rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) rfl noWait (Nat.le_refl 3)) trivial ⟨⟨0, rfl⟩, held⟩)
      (Nat.le_refl 3) (onlyEnded merge) rfl rfl
  have drain : Original.permitsDrainFleet s (.start key 8) t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      change (if decide (8 = id ∧ key.issue = i ∧ s.fleet.starts id = none) &&
        (t.starts id).any (fun started => decide (started.key = key)) then _ else none) = some effect at queued
      by_cases hit : id = 8
      · subst id
        by_cases root : i = 0
        · subst i
          have eq : stamp = effect := Option.some.inj queued
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · have impossible : decide (8 = 8 ∧ key.issue = i ∧ s.fleet.starts 8 = none) = false :=
            decide_eq_false (fun h => root h.2.1.symm)
          rw [impossible] at queued; cases queued
      · simp [Ne.symm hit] at queued
    · rintro _ ⟨kind, _⟩ consumed; cases kind <;> cases consumed
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero Original _ _ rfl,
      Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩, fun _ _ _ known => by cases known⟩ drain

private def resent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := restarted merge
  let f := NativeTiming.mapDaemon s.fleet fun d => { d with runtimeOutbox := put d.runtimeOutbox 8 (some key) }
  capture s (.send 8) { f with sent := put f.sent 8 (some ()) }

private theorem sendsReplacement (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (restarted merge) .daemon (.fleet (.send 8)) (resent merge) := by
  let s := restarted merge
  let t := (resent merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon (.send 8) t :=
    .send s.fleet 8 ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 8 pending row rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have native : Original.permitsNativeFleet s (.send 8) t := by
    refine ⟨trivial, trivial, ?_⟩
    intro a found
    have eq : pending = a := Option.some.inj found
    subst a
    exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero Original _ _ rfl⟩
  have drain : Original.permitsDrainFleet s (.send 8) t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect authored
      cases kind <;> try cases authored
      by_cases atId : id = 8
      · subst id
        by_cases root : i = 0
        · subst i
          have eq : executeStamp = effect := Option.some.inj authored
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · simp [NativeDrain.captureQueue] at authored
          have accepted : (NativeDrain.world s.fleet).daemon.attempts 8 = some pending := rfl
          rw [accepted] at authored
          generalize (s.native.drain.rows i).effects (.start, 8) = found at authored
          cases found with
          | none => cases authored
          | some e =>
            change (if (0 : IssueId) = i ∧ t.sent 8 = some () then some { e with kind := .executionGrant }
              else none) = some effect at authored
            simp [Ne.symm root] at authored
      · simp [NativeDrain.captureQueue, atId] at authored
    · rintro i ⟨kind, id⟩ committed
      cases kind <;> try cases committed
      have hit : id = 8 := by
        by_cases same : id = 8
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at committed
      subst id
      have root : i = 0 := by
        change decide ((0 : IssueId) = i ∧ some key = some key) = true at committed
        simpa [eq_comm] using committed
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have eq : stamp = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, rfl⟩
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl (Or.inl rfl) (Or.inl rfl) native drain

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := resent merge
  { s with native := s.native.ingest s.fleet.now (.ready 8) }

private def receives (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 8 (some { pending with phase := .running })
    architectAuthority := put w.daemon.architectAuthority key (some 8) } }

private def nowReady (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let t := NativeTiming.acceptReady s.fleet 8 ticket (receives s)
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 8) t with pendingInput := none } }

private theorem acceptsReplacementReady (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (buffered merge) .daemon (.acceptReady 8) (nowReady merge) := by
  let s := buffered merge
  let t := (nowReady merge).fleet
  have drain : Original.permitsDrainFleet s (.connected 8) t := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro i ⟨kind, id⟩ consumed
      cases kind <;> try cases consumed
      have hit : id = 8 := by
        by_cases same : id = 8
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at consumed
      subst id
      have root : i = 0 := by
        change decide ((0 : IssueId) = i ∧ some { pending with phase := .running } =
          some { pending with phase := .running }) = true at consumed
        simpa [eq_comm] using consumed
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have eq : executeStamp = effect := Option.some.inj found
      subst effect
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, rfl⟩
  exact .acceptReady s 8 ticket (receives s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (Nat.lt_succ_self 3) (.receiveRunning _ 8 pending row rfl rfl rfl rfl rfl)
    (by intro _ h; cases h) drain

/-- The unchanged runner reaches a live replacement via the same native
start, send, and execution-grant receipt used for the first architect. -/
def silenceReplacementReadyPrefix (merge : OpaqueMerge.State) : Prefix Original 22 :=
  let p17 := silenceReceiptedPrefix false merge
  let p18 := appendNative p17 .daemon (.fleet .tick) (afterBackoff merge) (backoffStep merge) (Or.inr (Or.inl trivial))
  let p19 := appendNative p18 .daemon (.fleet (.start key 8)) (restarted merge) (acceptsFreshRestart merge) (Or.inr (Or.inl trivial))
  let p20 := appendNative p19 .daemon (.fleet (.send 8)) (resent merge) (sendsReplacement merge) (Or.inr (Or.inl trivial))
  let p21 := appendNative p20 .daemon (.ingress (.ready 8)) (buffered merge) (.ingress _ _ rfl) (Or.inr (Or.inl trivial))
  appendNative p21 .daemon (.acceptReady 8) (nowReady merge) (acceptsReplacementReady merge)
    (Or.inr (Or.inr ⟨.ready 8, rfl, Or.inl rfl⟩))

theorem silentReplacementIsCurrent (merge : OpaqueMerge.State) :
    (world ((silenceReplacementReadyPrefix merge).state 22)).currentArchitect key 8 := ⟨rfl, rfl⟩

def replacementStop : WorkStop.StopCommand := ⟨.architect 0, 8⟩

private theorem submitReplacementStop (merge : OpaqueMerge.State) :
    WorkStop.CanSubmit ((silenceReplacementReadyPrefix merge).state 22) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private theorem answerReplacementStop (merge : OpaqueMerge.State) :
    WorkStop.CanAnswer (WorkStop.submitted ((silenceReplacementReadyPrefix merge).state 22) replacementStop)
      (cmd := replacementStop) :=
  ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩⟩

private noncomputable def replacementRetiredPrefix (merge : OpaqueMerge.State) : Prefix Original 26 :=
  WorkStop.appendStopFor .original (silenceReplacementReadyPrefix merge) replacementStop
    (submitReplacementStop merge) (answerReplacementStop merge)
    ⟨rfl, fun _ _ => silentReplacementIsCurrent merge⟩ ⟨rfl, fun _ _ => ⟨rfl, rfl⟩⟩

noncomputable def silenceOriginalSettledPrefix (merge : OpaqueMerge.State) : Prefix Original 30 :=
  let p := replacementRetiredPrefix merge
  let released := WorkStop.appendSlotRelease .original p
    ⟨rfl, rfl, rfl, rfl, List.mem_cons_self .., ⟨_, rfl, rfl⟩⟩
  WorkStop.appendReceipt .original released (.terminal 21) (.terminal .committed)
    (by intro id h; cases h) (by intro h; cases h) rfl rfl rfl rfl rfl

/-- The exact command is not a person stop that the mutant could accept.
The outgoing restart produced attempt 8 only in the unchanged arm. -/
theorem mutantRejectsReplacementStop (merge : OpaqueMerge.State) (n : Nat) :
    ¬ (WorkStop.request replacementStop).submittable (world (mutantView merge n).state) := by
  rintro ⟨_, _, _, _, _, authority⟩
  have missing : (none : Option Attempt) = some ⟨key, .architect, .running⟩ := (authority 0 rfl).2
  cases missing

noncomputable def originalView (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := silenceOriginalSettledPrefix merge
  let s := p.state 30
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 30⟩

private theorem allEnded (merge : OpaqueMerge.State) (n id : Nat) (a : Attempt)
    (found : (world (originalView merge n).state).daemon.attempts id = some a) : a.phase = .ended := by
  by_cases three : id = 3
  · subst id; cases found; rfl
  by_cases eight : id = 8
  · subst id; cases found; rfl
  let one := put (put (put (fun _ => none) 3 (some pending)) 3 (some { pending with phase := .running }))
    3 (some old)
  let both := put (put one 8 (some pending)) 8 (some { pending with phase := .running })
  have blank : both id = none := by simp [both, one, put, three, eight]
  change (both id).map (fun a => if NativeTiming.retires (WorkStop.stop replacementStop) a then
    { a with phase := .ended } else a) = some a at found
  rw [blank] at found
  cases found

private theorem stoppedRoot (merge : OpaqueMerge.State) (n i : Nat) :
    (world (originalView merge n).state).dispatch.issues i =
      put (fun _ => none) 0 (some (row.withStop key (.architect 0))) i := by
  let s := WorkStop.submitted (nowReady merge) replacementStop
  change (world (WorkStop.stopped s (cmd := replacementStop))).dispatch.issues i = _
  exact WorkStop.stoppedIssues s (fun j away => by
    change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row) j = none
    simp [put, away]) i replacementStop

private theorem noChoiceAfterStop (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (originalView merge n).state.native.choice.candidate k since := by
  let before := (replacementRetiredPrefix merge).state 26
  let after := WorkStop.freed before
  change ¬ (before.native.choice.capture before.fleet after.fleet).candidate k since
  rintro (⟨_, idle⟩ | ⟨⟨idle, _⟩, _⟩)
  all_goals obtain ⟨_, member, _⟩ := idle.2.1; cases member

private theorem noDrainAfterStop (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (originalView merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  unfold NativeDrain.State.ledger
  have noControl : (originalView merge n).state.native.drain.control i = none := rfl
  rw [noControl]
  generalize (NativeDrain.world (originalView merge n).state.fleet).dispatch.issues i = current
  cases current <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem originalTables (merge : OpaqueMerge.State) (n : Nat) : NoQueuedNativeWork (originalView merge n).state := by
  let s := (originalView merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, noChoiceAfterStop merge n, fun i => (noDrainAfterStop merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => exact allEnded merge n
    case noWorkOffer =>
      intro duty ready
      cases duty with
      | deliver id => obtain ⟨_, _, authored, _⟩ := ready; cases authored
      | commit id d => obtain ⟨_, _, _, _, _, _, authored, _⟩ := ready; cases authored
    case noCandidate =>
      intro i x route candidate
      have found : (world s).dispatch.issues i = some x := candidate.1.1
      change (world (originalView merge n).state).dispatch.issues i = some x at found
      rw [stoppedRoot] at found
      unfold put at found
      split at found <;> cases found
      have allowed := candidate.2.1
      cases route <;> simp [Admission.Issue.route, Issue.active, row, Issue.withStop, V3.IssueRow.edit] at allowed
    case noFailedChild =>
      intro k _ _ parent
      have blank : (world s).dispatch.parents k.child.issue = none := by
        change put (fun _ => none) 0 none k.child.issue = none; simp [put]
      cases blank.symm.trans parent.1
    case noOverdue => intro k since absent; cases absent
    case pendingSettled => intro k d absent; cases absent
    case noRelease => intro _ held; cases held
    case grantsSettled =>
      intro id req sent blank
      by_cases hit : id = 3
      · subst id; cases blank
      · change put (fun _ => none) 3 (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation))
          id = some req at sent
        simp [put, hit] at sent
    case workSettled => intro id req sent; cases sent
    case terminalSettled =>
      intro id req sent blank
      by_cases hit : id = 21
      · subst id; cases blank
      · change put (fun _ => none) 21 (some (WorkStop.request replacementStop)) id = some req at sent
        simp [put, hit] at sent
    all_goals first | (unfold EmptyDialogue; intro _; rfl) | (intros; rfl)
  all_goals first | (intros; rfl) | (intro h; cases h)

private theorem originalClock (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep Original (originalView merge n).state (originalView merge n).sender
      .daemon (.fleet .tick) none (originalView merge (n + 1)).state (originalView merge (n + 1)).sender := by
  let s := (originalView merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have drain : Original.permitsDrainFleet s .tick f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have step : RuleRunner.Step Original s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet _ (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain
  have frame : s.native.captureFleet s.fleet .tick f = s.native :=
    clockNativeFrame s _ rfl rfl (fun id _ running => by cases allEnded merge n id _ running)
  rw [frame] at step
  exact ⟨step, rfl, Or.inr (Or.inl trivial)⟩

theorem silentOriginalTail (merge : OpaqueMerge.State) : SettledCuts Original (originalView merge) := by
  refine ⟨originalClock merge, (fun n => Nat.lt_succ_self _), ?_, ?_, ?_, ?_, ?_⟩
  · intro n _ _ need
    exact noNeededNativeStep _ (originalTables merge n) (noLaunchWithNoSlot rfl) (fun _ => rfl) need _
  · intro n _ needed
    exact noScopedHandlerOutsideDrain _ (fun i => (noDrainAfterStop merge n i).2) (by intro _ _ h; cases h)
      (noRejectionWithoutDecision _ (fun _ => rfl)) needed
  · intro n _ _ _
    apply noSenderAfterSettlingRequests
    · intro req
      change put (put (put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none)
        (.terminal 21) (some ())) (.terminal 21) none req = none
      by_cases g : req = .grant 3 <;> by_cases t : req = .terminal 21 <;> simp [put, g, t]
    · intro req sent blank
      cases req with
      | grant id =>
        by_cases hit : id = 3
        · subst id; cases blank
        · exact sent (by
            change put (fun _ => none) 3 (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none
            simp [put, hit])
      | terminal id =>
        by_cases hit : id = 21
        · subst id; cases blank
        · exact sent (by
            change put (fun _ => none) 21 (some (WorkStop.request replacementStop)) id = none
            simp [put, hit])
      | work id => exact sent rfl
      | parent k => exact sent rfl
  · intro n k id
    exact noOfferingWithoutArchitect _ (fun _ id reader => by cases allEnded merge n id _ reader.2) _ k id
  · intro _ _ active; cases active

#print axioms silentOriginalTail

#print axioms silenceOriginalSettledPrefix
#print axioms mutantRejectsReplacementStop

#print axioms silenceReplacementReadyPrefix
#print axioms silentReplacementIsCurrent

end Engine.V7.Proofs.R12b2.ArchitectSilence
