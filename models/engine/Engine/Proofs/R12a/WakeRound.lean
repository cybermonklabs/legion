import Engine.Proofs.R12a.WakeRetry

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner FairContinuation

private def policy (bad : Bool) : Rules := (answeredProfile bad).rules

private def ticket (s : RuleRunner.State) : StartClock := ⟨key, .architect, s.fleet.now + s.fleet.startLimit⟩

private def queuedFleet (s : RuleRunner.State) (id : SessionId) : TimedFleet.State :=
  let f := s.fleet.fleet
  let w := world s
  let next := { w with daemon := { w.daemon with attempts := put w.daemon.attempts id (some ⟨key, .architect, .pending⟩) } }
  { s.fleet with
    fleet := { f with engine := { f.engine with world := next } }
    starts := put s.fleet.starts id (some (ticket s)) }

private def queued (s : RuleRunner.State) (id : SessionId) : RuleRunner.State :=
  let next := queuedFleet s id
  { s with fleet := next, native := s.native.captureFleet s.fleet (.start key id) next }

private theorem queuePermit (s : RuleRunner.State) (id : SessionId)
    (root : (world s).dispatch.issues 0 = some row) (fresh : s.fleet.starts id = none)
    (stampFresh : (s.native.drain.rows 0).effects (.start, id) = none)
    (active : (s.native.drain.ledger s.fleet 0).activeAt row ⟨id, .start, .a2, 0⟩) :
    s.native.drain.permitsFleet s.fleet (.start key id) (queuedFleet s id) .original := by
  refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, other⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (id = other ∧ 0 = i ∧ s.fleet.starts other = none) &&
      ((queuedFleet s id).starts other).any (fun t => decide (t.key = key)) then
      ((world s).dispatch.issues i).map (fun x =>
        (⟨other, .start, NativeDrain.issueMode x, x.modeEpoch⟩ : OpaqueModeDrain.Effect)) else none) = _ at captured
    by_cases same : id = other
    · subst other
      by_cases atRoot : i = 0
      · subst i
        simp [queuedFleet, put, fresh, root, NativeDrain.issueMode, row] at captured
        subst effect
        exact ⟨rfl, stampFresh, row, root, active⟩
      · simp [Ne.symm atRoot] at captured
    · simp [same] at captured
  · rintro i ⟨kind, other⟩ impossible
    cases kind <;> cases impossible

private theorem normal {s : RuleRunner.State} (bad : Bool) (empty : s.native.pendingInput = none) :
    (policy bad).allowsNormal s.native := by simp [Rules.allowsNormal, empty]

private theorem priority {s : RuleRunner.State} (bad : Bool) (empty : s.native.pendingInput = none)
    (event : RuleRunner.Event) : NativeUrgency.permits (policy bad) s event := by
  have allowed := normal bad empty
  cases bad <;> exact Or.inr (Or.inl allowed)

private theorem queueEdge (s : RuleRunner.State) (bad : Bool) (id : SessionId)
    (unattached : s.modeIssue = none) (untracked : s.gap = none)
    (configured : s.native.limits = some {}) (empty : s.native.pendingInput = none)
    (root : (world s).dispatch.issues 0 = some row) (daemonSlot : 0 ∈ (world s).daemon.slots)
    (gate : s.fleet.fleet.engineGate (.retryArchitect key id))
    (noWait : ¬ (world s).openPersonWait key) (noLive : ¬ LiveOrReplacing (world s) key)
    (due : ((s.fleet.fleet.engine.retries key).getD {}).nextAt ≤ s.fleet.now)
    (attempt : (world s).daemon.attempts id = none) (fresh : s.fleet.starts id = none)
    (noResult : s.fleet.results id = none) (unclaimed : (world s).workerIdUnclaimed id)
    (stampFresh : (s.native.drain.rows 0).effects (.start, id) = none)
    (stamp : (s.native.drain.ledger s.fleet 0).activeAt row ⟨id, .start, .a2, 0⟩) :
    ComposedStep (policy bad) s sentGrantReceipt .daemon (.fleet (.start key id)) none (queued s id) sentGrantReceipt := by
  let t := queuedFleet s id
  have inner : Engine.V7.Step s.fleet.fleet.engine .daemon (.retryArchitect key id) t.fleet.engine :=
    .retryArchitect _ _ _ row s.fleet.now root rfl (Or.inl rfl) daemonSlot attempt noWait due
  have move : TimedFleet.Step s.fleet .daemon (.start key id) t :=
    .start _ _ _ _ (.engine _ _ _ _ inner trivial gate) due noLive fresh noResult
  have drain : (policy bad).permitsDrainFleet s (.start key id) t := by
    rw [Rules.permitsDrainFleet, configured, show (policy bad).mode = .original by cases bad <;> rfl]
    exact queuePermit s id root fresh stampFresh stamp
  have permit : (policy bad).permitsNativeFleet s (.start key id) t := by
    rw [Rules.permitsNativeFleet, configured]
    have owns : nativeDeciderOwns s.native.drain s.fleet key :=
      ⟨row, root, rfl, rfl, stamp.2.1, stamp.2.2.1⟩
    cases bad <;> exact ⟨normal _ empty, trivial, Rules.permitsEpochZero _ _ key rfl, Or.inl owns, unclaimed⟩
  exact ⟨.fleet s (.native move) (fun _ attached => by rw [unattached] at attached; cases attached)
    untracked trivial (Or.inl (by cases bad <;> rfl)) permit drain, rfl, priority bad empty _⟩

private def expired (s : RuleRunner.State) (id : SessionId) (t : StartClock) : RuleRunner.State :=
  let f := NativeTiming.expireQueue s.fleet id t
  { s with fleet := f, native := {
    s.native with duties := s.native.duties.captureFailedWorker s.fleet f .queueExpiry id } }

private theorem expireEdge (s : RuleRunner.State) (bad : Bool) (id : SessionId) (t : StartClock)
    (empty : s.native.pendingInput = none) (release : s.fleet.fleet.startsOpen)
    (pending : s.fleet.pending id t) (unsent : s.fleet.sent id = none)
    (outside : s.native.releasePending id = none ∧ ¬ s.native.releaseDebt.issued id)
    (current : s.fleet.current t.key) (due : t.dueAt ≤ s.fleet.now) :
    ComposedStep (policy bad) s sentGrantReceipt .daemon (.queueExpired id) none (expired s id t) sentGrantReceipt :=
  ⟨.expireQueue s id t (normal bad empty) release pending unsent outside current due, rfl, priority bad empty _⟩


private def wakeLabel : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait 0)))

private def repeatedWake (s : RuleRunner.State) : RuleRunner.State :=
  { s with native := s.native.captureFleet s.fleet wakeLabel s.fleet }

private theorem wakeEdge (s : RuleRunner.State)
    (unattached : s.modeIssue = none) (untracked : s.gap = none) (configured : s.native.limits = some {})
    (empty : s.native.pendingInput = none) (stored : (world s).daemon.personWaits 0 = some 3)
    (recorded : (world s).dispatch.personAnswers 3 = some ())
    (ready : s.fleet.wakeReady 0) (wakePermit : (policy true).permitsWake s 0) :
    ComposedStep (policy true) s sentGrantReceipt .daemon (.fleet wakeLabel) none (repeatedWake s) sentGrantReceipt := by
  let w := world s
  let cleared := { w with daemon := { w.daemon with personWaits := put w.daemon.personWaits 0 none } }
  let f := s.fleet.fleet
  let after := { f with engine := { f.engine with world := cleared } }
  have actual : TimedFleet.Step s.fleet .daemon wakeLabel (s.fleet.afterBase (.engine (.engine (.wakePersonWait 0))) after :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.wakePersonWait _ 0 3 stored recorded) rfl)
      trivial trivial) trivial ready
  have capture : (policy true).permitsDrainFleet s wakeLabel s.fleet := by
    rw [Rules.permitsDrainFleet, configured]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ absent
      cases kind <;> cases absent
    · rintro _ ⟨kind, _⟩ absent
      cases kind <;> cases absent
  have native : (policy true).permitsNativeFleet s wakeLabel s.fleet := by
    rw [Rules.permitsNativeFleet, configured]
    exact ⟨normal true empty, wakePermit⟩
  exact ⟨.fleet s (.dropsWake _ _ 0 rfl actual) (fun _ attached => by rw [unattached] at attached; cases attached)
    untracked trivial (Or.inl rfl) native capture, rfl, priority true empty _⟩

#print axioms wakeEdge
#print axioms queueEdge
#print axioms expireEdge

private def advance (s : RuleRunner.State) : RuleRunner.State :=
  StopContinuation.clockSample s (s.fleet.now + 1)

private def gapWait (bad : Bool) (s : RuleRunner.State) : RuleRunner.State :=
  if bad then repeatedWake s else s

private def retryId (n : Nat) : SessionId := 4 + n

private def finishRound (bad : Bool) (s : RuleRunner.State) (id : SessionId) : RuleRunner.State :=
  gapWait bad (advance (expired (advance (queued s id)) id (ticket s)))

private def rest (merge : OpaqueMerge.State) (bad : Bool) : Nat → RuleRunner.State
  | 0 => (wakeRetryPrefix merge bad).state 18
  | n + 1 => finishRound bad (rest merge bad n) (retryId n)

private def endedArchitect : Attempt := ⟨key, .architect, .ended⟩
private def pendingArchitect : Attempt := ⟨key, .architect, .pending⟩

private theorem nextAttempts (s : RuleRunner.State) (bad : Bool) (id : SessionId) :
    (world (finishRound bad s id)).daemon.attempts = put (put (world s).daemon.attempts id
      (some pendingArchitect)) id (some endedArchitect) := by cases bad <;> rfl

private theorem keepsRole {a : Attempt} (ends : a = endedArchitect) : a.role ≠ .worker := by
  subst a
  decide

private theorem restAttempts (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (id : SessionId) :
    (world (rest merge bad n)).daemon.attempts id =
      if 3 ≤ id ∧ id < retryId n then some endedArchitect else none := by
  induction n with
  | zero =>
    by_cases old : id = 3
    · subst id; cases bad <;> rfl
    · have absent : ¬ (3 ≤ id ∧ id < retryId 0) := by unfold retryId; omega
      rw [ite_eq_right absent]
      cases bad <;> change put (put (put (fun _ => none) 3 _) 3 _) 3 _ id = none
      all_goals simp [put, old]
  | succ n prior =>
    change (world (finishRound bad (rest merge bad n) (retryId n))).daemon.attempts id = _
    rw [nextAttempts]
    by_cases new : id = retryId n
    · subst id
      have inRange : 3 ≤ retryId n ∧ retryId n < retryId (n + 1) := by unfold retryId; omega
      simp [put, inRange]
    · have same : (3 ≤ id ∧ id < retryId (n + 1)) ↔ (3 ≤ id ∧ id < retryId n) := by unfold retryId at *; omega
      simp only [put, new, ite_false, same, prior]

private theorem restNoLive (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    ¬ LiveOrReplacing (world (rest merge bad n)) key := by
  rintro ⟨id, a, found, _, _, live⟩
  rw [restAttempts] at found
  split at found
  · cases Option.some.inj found
    rcases live with impossible | impossible <;> cases impossible
  · cases found

private theorem restNoRunning (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (id : SessionId) (a : Attempt) :
    (world (rest merge bad n)).daemon.attempts id = some a → a.phase ≠ .running := by
  rw [restAttempts]
  split
  · intro found; cases Option.some.inj found; decide
  · intro found; cases found

private theorem restFresh (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (world (rest merge bad n)).daemon.attempts (retryId n) = none := by simp [restAttempts]

#print axioms restAttempts
#print axioms restNoLive
#print axioms restNoRunning
#print axioms restFresh

private def fixedWorld (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with attempts := fun _ => none } }

private def fixedNative (s : RuleRunner.State) : RuleRunner.NativeState :=
  { s.native with
    drain := { s.native.drain with rows := fun _ => {} }
    choice := {}
    spent := fun _ => 0 }

private theorem nextWorld (s : RuleRunner.State) (bad : Bool) (id : SessionId) :
    fixedWorld (finishRound bad s id) = fixedWorld s := by cases bad <;> rfl

private theorem expiryKeepsDuties (s : RuleRunner.State) (id : SessionId) :
    (expired (advance (queued s id)) id (ticket s)).native.duties = (queued s id).native.duties := by
  have found : (advance (queued s id)).fleet.starts id = some (ticket s) := by
    change put s.fleet.starts id (some (ticket s)) id = _
    simp [put]
  simp [expired, NativeDuties.State.captureFailedWorker, NativeDuties.failedWorker, found, ticket]

set_option linter.unusedSimpArgs false in
private theorem nextNative (s : RuleRunner.State) (bad : Bool) (id : SessionId) :
    fixedNative (finishRound bad s id) = fixedNative s := by
  cases bad <;>
    cases configured : s.native.limits <;>
    simp [fixedNative, finishRound, gapWait, advance, StopContinuation.clockSample, repeatedWake, wakeLabel,
      expired, queued, queuedFleet, NativeState.captureFleet, NativeState.afterFleet,
      NativeDrain.State.afterFleet, NativeDuties.State.captureFleet, NativeDuties.State.captureFailedWorker,
      NativeDuties.failedWorker, NativeState.captureWorkerEnd, configured, put, ticket]

private theorem restWorld (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    fixedWorld (rest merge bad n) = fixedWorld ((wakeRetryPrefix merge bad).state 18) := by
  induction n with
  | zero => rfl
  | succ n prior => exact (nextWorld _ _ _).trans prior

private theorem restNative (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    fixedNative (rest merge bad n) = fixedNative ((wakeRetryPrefix merge bad).state 18) := by
  induction n with
  | zero => rfl
  | succ n prior => exact (nextNative _ _ _).trans prior

private theorem nextClock (s : RuleRunner.State) (bad : Bool) (id : SessionId) :
    (finishRound bad s id).fleet.now = s.fleet.now + 2 := by cases bad <;> rfl

private theorem restClock (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (rest merge bad n).fleet.now = 2 * n := by
  induction n with
  | zero => cases bad <;> rfl
  | succ n prior =>
    change (finishRound bad (rest merge bad n) (retryId n)).fleet.now = _
    rw [nextClock, prior]
    omega

private theorem backoffReady (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (((rest merge bad n).fleet.fleet.engine.retries key).getD {}).nextAt ≤ (rest merge bad n).fleet.now := by
  cases n with
  | zero => cases bad <;> (change 0 ≤ 0; decide)
  | succ n =>
    let s := rest merge bad n
    have retry :
        (finishRound bad s (retryId n)).fleet.fleet.engine.retries key =
          some (((s.fleet.fleet.engine.retries key).getD {}).failed (s.fleet.now + 1) s.fleet.backoffCap) := by
      cases bad <;> change put _ key (some _) key = _ <;> simp [put]
    change (((finishRound bad s (retryId n)).fleet.fleet.engine.retries key).getD {}).nextAt ≤ _
    rw [retry, nextClock]
    have one : s.fleet.backoffCap = 1 := by
      dsimp only [s]
      induction n with
      | zero => cases bad <;> rfl
      | succ k prior => cases bad <;> exact prior
    simp only [Option.getD_some, Retry.failed, one]
    have bound := Nat.min_le_left 1 (((s.fleet.fleet.engine.retries key).getD {}).consecutive + 1)
    omega

#print axioms restWorld
#print axioms restNative
#print axioms restClock
#print axioms backoffReady

private theorem futureStarts (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (future : retryId n ≤ id) :
    (rest merge bad n).fleet.starts id = none := by
  induction n with
  | zero =>
    have different : id ≠ 3 := by unfold retryId at future; omega
    cases bad <;> change put (fun _ => none) 3 _ id = none
    all_goals simp [put, different]
  | succ n prior =>
    have different : id ≠ retryId n := by unfold retryId at *; omega
    have later : retryId n ≤ id := by unfold retryId at *; omega
    cases bad <;>
      change put (rest merge _ n).fleet.starts (retryId n) _ id = none
    all_goals simpa only [put, ite_eq_right different] using prior later

private theorem futureResults (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (future : retryId n ≤ id) :
    (rest merge bad n).fleet.results id = none := by
  induction n with
  | zero =>
    have different : id ≠ 3 := by unfold retryId at future; omega
    cases bad <;> change put (fun _ => none) 3 _ id = none
    all_goals simp [put, different]
  | succ n prior =>
    have different : id ≠ retryId n := by unfold retryId at *; omega
    have later : retryId n ≤ id := by unfold retryId at *; omega
    cases bad <;>
      change put (rest merge _ n).fleet.results (retryId n) _ id = none
    all_goals simpa only [put, ite_eq_right different] using prior later

private theorem nextStamp (s : RuleRunner.State) (bad : Bool) (id other : SessionId)
    (different : id ≠ other) (configured : s.native.limits = some {}) :
    ((finishRound bad s id).native.drain.rows 0).effects (.start, other) =
      (s.native.drain.rows 0).effects (.start, other) := by
  have left : NativeDrain.captureQueue s.native.drain s.fleet (queuedFleet s id) (.start key id)
      0 (.start, other) = none := by simp [NativeDrain.captureQueue, different]
  have quiet (f : TimedFleet.State) :
      ∀ a, NativeDrain.captureQueue (queued s id).native.drain f f wakeLabel 0 a = none ∧
        NativeDrain.captureCommit f f wakeLabel 0 a = false := by
    rintro ⟨kind, tag⟩
    cases kind <;> exact ⟨rfl, rfl⟩
  have launch :
      ((queued s id).native.drain.rows 0).effects (.start, other) =
        (s.native.drain.rows 0).effects (.start, other) := by
    simp [queued, NativeState.captureFleet, configured, NativeDrain.State.afterFleet, left]
  cases bad
  · exact launch
  · let post := advance (expired (advance (queued s id)) id (ticket s))
    have postConfig : post.native.limits = some {} := configured
    have unchanged : (post.native.drain.afterFleet post.fleet wakeLabel post.fleet).rows 0 =
        post.native.drain.rows 0 := by
      apply NativeDrain.afterFleet_other
      exact quiet post.fleet
    change ((repeatedWake post).native.drain.rows 0).effects (.start, other) = _
    simpa [repeatedWake, NativeState.captureFleet, postConfig, unchanged] using launch

private theorem futureStamp (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (future : retryId n ≤ id) :
    ((rest merge bad n).native.drain.rows 0).effects (.start, id) = none := by
  induction n with
  | zero =>
    have different : id ≠ 3 := by unfold retryId at future; omega
    cases bad <;>
      simpa [rest, wakeRetryPrefix, Nat.reduceLT, answeredPrefix, NativeDrain.State.afterFleet, put, different,
        NativeDrain.captureQueue, NativeDrain.captureCommit] using (show (none : Option OpaqueModeDrain.Effect) = none from rfl)
  | succ n prior =>
    have different : retryId n ≠ id := by unfold retryId at *; omega
    have later : retryId n ≤ id := by unfold retryId at *; omega
    have configured : (rest merge bad n).native.limits = some {} := by
      have := congrArg RuleRunner.NativeState.limits (restNative merge bad n)
      cases bad <;> exact this
    change ((finishRound bad (rest merge bad n) (retryId n)).native.drain.rows 0).effects (.start, id) = none
    exact (nextStamp _ _ _ _ different configured).trans (prior later)

#print axioms futureStarts
#print axioms futureResults
#print axioms futureStamp

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape
