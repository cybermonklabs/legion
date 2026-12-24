import Engine.Proofs.R12a.WakeRetry

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner FairContinuation

private abbrev policy (bad : Bool) : Rules := (answeredProfile bad).rules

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

private theorem queuedControl (s : RuleRunner.State) (id i : Nat) :
    (queued s id).native.drain.control i = s.native.drain.control i := by
  cases h : s.native.limits.isSome <;>
    simp [queued, NativeState.captureFleet, h, NativeDrain.State.afterFleet]

private theorem queuedChoice (s : RuleRunner.State) (id : Nat) :
    (queued s id).native.choice = s.native.choice := by
  simp [queued, NativeState.captureFleet, NativeChoice.observesFleet]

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
        cases captured.2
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
    simp only [Rules.permitsNativeFleet, configured]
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
  have actual : TimedFleet.Step s.fleet .daemon wakeLabel
      (s.fleet.afterBase (.engine (.engine (.wakePersonWait 0))) after) :=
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
    simp only [Rules.permitsNativeFleet, configured, wakeLabel]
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
    · have absent : ¬ (3 ≤ id ∧ id < retryId 0) := by
        rintro ⟨lower, upper⟩
        change id < 4 at upper
        exact old (Nat.le_antisymm (Nat.le_of_lt_succ upper) lower)
      rw [ite_eq_right absent]
      cases bad <;> change put (put (put (fun _ => none) 3 _) 3 _) 3 _ id = none
      all_goals simp [put, old]
  | succ n prior =>
    change (world (finishRound bad (rest merge bad n) (retryId n))).daemon.attempts id = _
    rw [nextAttempts]
    by_cases new : id = retryId n
    · subst id
      have inRange : 3 ≤ retryId n ∧ retryId n < retryId (n + 1) := by
        change 3 ≤ 4 + n ∧ 4 + n < 4 + (n + 1)
        omega
      simp [put, inRange]
    · have same : (3 ≤ id ∧ id < retryId (n + 1)) ↔ (3 ≤ id ∧ id < retryId n) := by
        change (3 ≤ id ∧ id < (4 + n) + 1) ↔ (3 ≤ id ∧ id < 4 + n)
        refine ⟨?_, fun p => ⟨p.1, Nat.lt_succ_of_lt p.2⟩⟩
        intro p
        exact ⟨p.1, Nat.lt_of_le_of_ne (Nat.le_of_lt_succ p.2) new⟩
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
    releaseDebt := { s.native.releaseDebt with issued := fun _ => False }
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
  rfl

set_option linter.unusedSimpArgs false in
private theorem nextNative (s : RuleRunner.State) (bad : Bool) (id : SessionId)
    (cfg : s.native.limits = some {}) (quiet : s.native.pendingRelease = none) :
    fixedNative (finishRound bad s id) = fixedNative s := by
  let prepared : RuleRunner.State := { s with native := { s.native with limits := some {}, pendingRelease := none } }
  have same : prepared = s := by
    unfold prepared
    rw [← cfg, ← quiet] <;> cases s <;> rfl
  rw [← same]
  cases bad <;>
    simp [prepared, fixedNative, finishRound, gapWait, advance, StopContinuation.clockSample, repeatedWake, wakeLabel,
      expired, queued, queuedFleet, NativeState.captureFleet, NativeState.afterFleet,
      NativeDrain.State.afterFleet, NativeDuties.State.captureFleet, NativeDuties.State.captureFailedWorker,
      NativeDuties.failedWorker, NativeState.captureWorkerEnd, put, ticket] <;>
      repeat' first | rfl | constructor

private theorem restWorld (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    fixedWorld (rest merge bad n) = fixedWorld ((wakeRetryPrefix merge bad).state 18) := by
  induction n with
  | zero => rfl
  | succ n prior => exact (nextWorld _ _ _).trans prior

private theorem restNative (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    fixedNative (rest merge bad n) = fixedNative ((wakeRetryPrefix merge bad).state 18) := by
  induction n with
  | zero => rfl
  | succ n prior =>
    have cfg : (rest merge bad n).native.limits = some {} := by
      have same := congrArg NativeState.limits prior
      cases bad <;> exact same
    have quiet : (rest merge bad n).native.pendingRelease = none := by
      have same := congrArg NativeState.pendingRelease prior
      cases bad <;> exact same
    exact (nextNative _ _ _ cfg quiet).trans prior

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
      cases bad <;> change put s.fleet.fleet.engine.retries key (some _) key = _ <;> simp [put] <;> rfl
    change (((finishRound bad s (retryId n)).fleet.fleet.engine.retries key).getD {}).nextAt ≤
      (finishRound bad s (retryId n)).fleet.now
    rw [retry, nextClock]
    have cap (k : Nat) : (rest merge bad k).fleet.backoffCap = 1 := by
      induction k with
      | zero => cases bad <;> rfl
      | succ k prior => cases bad <;> exact prior
    have one : s.fleet.backoffCap = 1 := cap n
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
    have different : id ≠ 3 := by change 4 ≤ id at future; omega
    cases bad <;> change put (fun _ => none) 3 _ id = none
    all_goals simp [put, different]
  | succ n prior =>
    change 4 + (n + 1) ≤ id at future
    have different : id ≠ retryId n := by change id ≠ 4 + n; omega
    have later : retryId n ≤ id := by change 4 + n ≤ id; omega
    cases bad <;>
      change put (rest merge _ n).fleet.starts (retryId n) _ id = none
    all_goals simpa only [put, ite_eq_right different] using prior later

private theorem futureResults (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (future : retryId n ≤ id) :
    (rest merge bad n).fleet.results id = none := by
  induction n with
  | zero =>
    have different : id ≠ 3 := by change 4 ≤ id at future; omega
    cases bad <;> change put (fun _ => none) 3 _ id = none
    all_goals simp [put, different]
  | succ n prior =>
    change 4 + (n + 1) ≤ id at future
    have different : id ≠ retryId n := by change id ≠ 4 + n; omega
    have later : retryId n ≤ id := by change 4 + n ≤ id; omega
    cases bad <;>
      change put (rest merge _ n).fleet.results (retryId n) _ id = none
    all_goals simpa only [put, ite_eq_right different] using prior later

private theorem nextStamp (s : RuleRunner.State) (bad : Bool) (id other : SessionId)
    (different : id ≠ other) (configured : s.native.limits = some {}) :
    ((finishRound bad s id).native.drain.rows 0).effects (.start, other) =
      (s.native.drain.rows 0).effects (.start, other) := by
  have left : NativeDrain.captureQueue s.native.drain s.fleet (queuedFleet s id) (.start key id)
      0 (.start, other) = none := by
    change (if decide (id = other ∧ 0 = (0 : IssueId) ∧ s.fleet.starts other = none) &&
      ((queuedFleet s id).starts other).any (fun t => decide (t.key = key)) then _ else none) = none
    simp [different]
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
    change ((if post.native.limits.isSome then post.native.drain.afterFleet post.fleet wakeLabel post.fleet
      else post.native.drain).rows 0).effects (.start, other) = _
    simp only [postConfig, Option.isSome_some, ite_true, unchanged]
    exact launch

private theorem launchHasNoOtherStamp (m : OpaqueMerge.State) (id : Nat) (other : id ≠ 3) :
    ((grantLaunchState m 5).native.drain.rows 0).effects (.start, id) = none := by
  let before := grantLaunchState m 4
  let after := grantLaunchState m 5
  have missing : NativeDrain.captureQueue before.native.drain before.fleet after.fleet (.start key 3)
      0 (.start, id) = none := by
    change (if decide (3 = id ∧ 0 = (0 : Nat) ∧ before.fleet.starts id = none) &&
      (after.fleet.starts id).any (fun t => decide (t.key = key)) then _ else none) = none
    simp [Ne.symm other]
  change (NativeDrain.captureQueue before.native.drain before.fleet after.fleet (.start key 3) 0 (.start, id)).orElse
    (fun _ => (before.native.drain.rows 0).effects (.start, id)) = none
  rw [missing] <;> rfl

private theorem futureStamp (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (future : retryId n ≤ id) :
    ((rest merge bad n).native.drain.rows 0).effects (.start, id) = none := by
  induction n with
  | zero =>
    have different : id ≠ 3 := by change 4 ≤ id at future; omega
    cases bad <;> exact launchHasNoOtherStamp merge id different
  | succ n prior =>
    change 4 + (n + 1) ≤ id at future
    have different : retryId n ≠ id := by change 4 + n ≠ id; omega
    have later : retryId n ≤ id := by change 4 + n ≤ id; omega
    have configured : (rest merge bad n).native.limits = some {} := by
      have := congrArg RuleRunner.NativeState.limits (restNative merge bad n)
      cases bad <;> exact this
    change ((finishRound bad (rest merge bad n) (retryId n)).native.drain.rows 0).effects (.start, id) = none
    exact (nextStamp _ _ _ _ different configured).trans (prior later)

#print axioms futureStarts
#print axioms futureResults
#print axioms futureStamp

private def fixedFleet (s : RuleRunner.State) : Fleet.State :=
  { s.fleet.fleet with
    engine := { s.fleet.fleet.engine with world := {}, retries := fun _ => none, failures := fun _ => none } }

private theorem restFleet (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    fixedFleet (rest merge bad n) = fixedFleet ((wakeRetryPrefix merge bad).state 18) := by
  induction n with
  | zero => rfl
  | succ n prior => cases bad <;> exact prior

private theorem restLocal (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (rest merge bad n).modeIssue = none ∧ (rest merge bad n).gap = none := by
  induction n with
  | zero => cases bad <;> exact ⟨rfl, rfl⟩
  | succ n prior => cases bad <;> exact prior

private theorem restConfigured (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (rest merge bad n).native.limits = some {} := by
  have same := congrArg RuleRunner.NativeState.limits (restNative merge bad n)
  cases bad <;> exact same

private theorem restEmpty (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (rest merge bad n).native.pendingInput = none := by
  have same := congrArg RuleRunner.NativeState.pendingInput (restNative merge bad n)
  cases bad <;> exact same

private theorem restRoot (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (world (rest merge bad n)).dispatch.issues 0 = some row := by
  have same := congrArg (fun w : World => w.dispatch.issues 0) (restWorld merge bad n)
  cases bad <;> exact same

private theorem restSlots (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (world (rest merge bad n)).daemon.slots = [0] := by
  have same := congrArg (fun w : World => w.daemon.slots) (restWorld merge bad n)
  cases bad <;> exact same

private theorem restAdmitted (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (rest merge bad n).fleet.fleet.release = .ready 0 ∧
      (rest merge bad n).fleet.fleet.hasAdmittedSlot key := by
  have same := restFleet merge bad n
  have release := congrArg Fleet.State.release same
  have occupied := congrArg Fleet.State.occupied same
  have grants := congrArg Fleet.State.grantReplies same
  refine ⟨by cases bad <;> exact release, reservation, ?_, rfl, Or.inr ⟨⟨0, 2⟩, ?_⟩⟩
  · change reservation ∈ (fixedFleet (rest merge bad n)).occupied
    rw [occupied]
    cases bad <;> exact List.mem_cons_self ..
  · cases bad <;> exact congrFun grants 3

private theorem restNoWait (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    ¬ (world (rest merge bad n)).openPersonWait key := by
  change ¬ (fixedWorld (rest merge bad n)).openPersonWait key
  rw [restWorld]
  rintro ⟨id, a, wait, _, _, answer⟩
  cases bad
  · cases wait
  · cases Option.some.inj (show some 3 = some id from wait)
    cases answer

private theorem restUnclaimed (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (id : SessionId) :
    (world (rest merge bad n)).workerIdUnclaimed id := by
  change (fixedWorld (rest merge bad n)).workerIdUnclaimed id
  rw [restWorld]
  intro _ _ _ absent
  cases bad <;> cases absent

private theorem restActive (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (id : SessionId) :
    ((rest merge bad n).native.drain.ledger (rest merge bad n).fleet 0).activeAt row ⟨id, .start, .a2, 0⟩ := by
  let s := rest merge bad n
  have blank : s.native.drain.control 0 = none := by
    have same := congrArg (fun a : RuleRunner.NativeState => a.drain.control 0) (restNative merge bad n)
    cases bad <;> exact same
  have root := restRoot merge bad n
  change (NativeDrain.world s.fleet).dispatch.issues 0 = some row at root
  change (s.native.drain.ledger s.fleet 0).activeAt row _
  simp [NativeDrain.State.ledger, blank, root, NativeDrain.Ledger.activeAt, NativeDrain.issueMode, row]

private theorem restStart (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    ComposedStep (policy bad) (rest merge bad n) sentGrantReceipt .daemon
      (.fleet (.start key (retryId n))) none (queued (rest merge bad n) (retryId n)) sentGrantReceipt := by
  have mode := restLocal merge bad n
  have slots := restSlots merge bad n
  have gate := restAdmitted merge bad n
  refine queueEdge _ bad _ mode.1 mode.2 (restConfigured merge bad n) (restEmpty merge bad n)
    (restRoot merge bad n) ?_ ⟨⟨0, gate.1⟩, gate.2⟩ (restNoWait merge bad n) (restNoLive merge bad n)
    (backoffReady merge bad n) (restFresh merge bad n) (futureStarts merge bad n _ (Nat.le_refl _))
    (futureResults merge bad n _ (Nat.le_refl _)) (restUnclaimed merge bad n _)
    (futureStamp merge bad n _ (Nat.le_refl _)) (restActive merge bad n _)
  rw [slots]
  exact List.mem_cons_self ..

#print axioms restStart

private theorem restNoPendingRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (rest merge bad n).native.pendingRelease = none := by
  have same := congrArg RuleRunner.NativeState.pendingRelease (restNative merge bad n)
  cases bad <;> exact same

private theorem queuedNoWorker (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (a : Attempt)
    (found : (world (queued (rest merge bad n) (retryId n))).daemon.attempts id = some a) : a.role ≠ .worker := by
  change put (world (rest merge bad n)).daemon.attempts (retryId n) (some pendingArchitect) id = some a at found
  by_cases fresh : id = retryId n
  · subst id
    rw [show put (world (rest merge bad n)).daemon.attempts (retryId n)
        (some pendingArchitect) (retryId n) = some pendingArchitect by simp [put]] at found
    cases Option.some.inj found
    decide
  · simp only [put, ite_eq_right fresh, restAttempts] at found
    split at found
    · exact keepsRole (Option.some.inj found).symm
    · cases found

private theorem restTicketLimit (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    (rest merge bad n).fleet.startLimit = 1 := by
  induction n with
  | zero => cases bad <;> rfl
  | succ n prior => cases bad <;> exact prior

private theorem restUnsent (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (id : SessionId) :
    (rest merge bad n).fleet.sent id = (rest merge bad 0).fleet.sent id := by
  induction n with
  | zero => rfl
  | succ n prior => cases bad <;> exact prior

private theorem restTick (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let s := rest merge bad n
    let next := queued s (retryId n)
    ComposedStep (policy bad) next sentGrantReceipt .daemon (.fleet .tick) none (advance next) sentGrantReceipt := by
  dsimp only
  let s := rest merge bad n
  let next := queued s (retryId n)
  have mode := restLocal merge bad n
  have pending : next.native.pendingRelease = none := by
    change (s.native.pendingRelease.bind fun queued =>
      match s.fleet.fleet.release, s.fleet.fleet.release with
      | .ready _, .active _ => none
      | _, _ => some queued) = none
    rw [restNoPendingRelease merge bad n]
    rfl
  exact StopContinuation.unstampedClockTick (policy bad) next next.fleet.now mode.1 mode.2
    (by cases bad <;> rfl) {} (restConfigured merge bad n) (restEmpty merge bad n) pending
    (fun id a found worker _ => queuedNoWorker merge bad n id a found worker) sentGrantReceipt

private theorem restNoArchitectDebt (merge : OpaqueMerge.State) (bad : Bool) (n gap : Nat) :
    ¬ (rest merge bad n).native.releaseDebt.architect gap key := by
  have same := congrArg (fun native : NativeState => native.releaseDebt.architect gap key) (restNative merge bad n)
  intro invalid
  change (rest merge bad n).native.releaseDebt.architect gap key = _ at same
  rw [same] at invalid
  cases bad <;> exact invalid

private theorem queuedIssued (s : RuleRunner.State) (id q : Nat) (configured : s.native.limits = some {}) :
    (queued s id).native.releaseDebt.issued q ↔
      s.native.releaseDebt.issued q ∨ q = id ∧ ∃ gap, s.fleet.fleet.release = .ready gap ∧
        s.native.releaseDebt.architect gap key := by
  let prepared : RuleRunner.State := { s with native := { s.native with limits := some {} } }
  have same : prepared = s := by
    unfold prepared
    rw [← configured] <;> cases s <;> rfl
  rw [← same]
  rfl

private theorem repeatedWakeDebt (s : RuleRunner.State) (cfg : s.native.limits = some {}) :
    (repeatedWake s).native.releaseDebt = s.native.releaseDebt := by
  let prepared : RuleRunner.State := { s with native := { s.native with limits := some {} } }
  have same : prepared = s := by
    unfold prepared
    rw [← cfg] <;> cases s <;> rfl
  rw [← same]
  rfl

private theorem restNoIssued (merge : OpaqueMerge.State) (bad : Bool) (n q : Nat) :
    ¬ (rest merge bad n).native.releaseDebt.issued q := by
  induction n with
  | zero =>
    cases bad <;> rintro (impossible | ⟨_, _, _, impossible⟩) <;> cases impossible
  | succ n previous =>
    intro issued
    have inside : (queued (rest merge bad n) (retryId n)).native.releaseDebt.issued q := by
      cases bad
      · exact issued
      · let after := advance (expired (advance (queued (rest merge true n) (retryId n))) (retryId n)
            (ticket (rest merge true n)))
        change (repeatedWake after).native.releaseDebt.issued q at issued
        rw [repeatedWakeDebt after (restConfigured merge true n)] at issued
        exact issued
    rcases (queuedIssued _ _ _ (restConfigured merge bad n)).1 inside with old | ⟨_, gap, _, owed⟩
    · exact previous old
    · exact restNoArchitectDebt merge bad n gap owed

private theorem restOutside (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let s := rest merge bad n
    let a := advance (queued s (retryId n))
    a.native.releasePending (retryId n) = none ∧ ¬ a.native.releaseDebt.issued (retryId n) := by
  dsimp only
  let s := rest merge bad n
  have natFrame := restNative merge bad n
  have pending : s.native.releasePending (retryId n) = none := by
    have := congrArg (fun native : NativeState => native.releasePending (retryId n)) natFrame
    cases bad <;> exact this
  have cfg := restConfigured merge bad n
  constructor
  · change ((queued s (retryId n)).native.releasePending (retryId n)) = none
    let prepared : RuleRunner.State := { s with native := { s.native with limits := some {} } }
    have same : prepared = s := by
      unfold prepared
      rw [← cfg] <;> cases s <;> rfl
    rw [← same]
    change prepared.native.releasePending (retryId n) = none
    rw [same]
    exact pending
  · change ¬ ((queued s (retryId n)).native.releaseDebt.issued (retryId n))
    intro issued
    rcases (queuedIssued s _ _ cfg).1 issued with old | ⟨_, gap, _, owed⟩
    · exact restNoIssued merge bad n _ old
    · exact restNoArchitectDebt merge bad n gap owed

#print axioms restTick
#print axioms restOutside

private def atDue (s : RuleRunner.State) (id : SessionId) : RuleRunner.State := advance (queued s id)

private def afterExpiry (s : RuleRunner.State) (id : SessionId) : RuleRunner.State := expired (atDue s id) id (ticket s)

private theorem restExpiry (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let s := rest merge bad n
    let id := retryId n
    ComposedStep (policy bad) (atDue s id) sentGrantReceipt .daemon (.queueExpired id) none
      (afterExpiry s id) sentGrantReceipt := by
  dsimp only
  let s := rest merge bad n
  let id := retryId n
  have gate := restAdmitted merge bad n
  refine expireEdge _ bad _ (ticket s) (restEmpty merge bad n) ⟨0, gate.1⟩ ?_ ?_
    (restOutside merge bad n) ⟨row, restRoot merge bad n, rfl, Or.inl rfl⟩ ?_
  · refine ⟨?_, futureResults merge bad n id (Nat.le_refl _), ?_⟩
    · change put s.fleet.starts id (some (ticket s)) id = _
      simp [put]
    · change put (world s).daemon.attempts id (some pendingArchitect) id = _
      simp [put, pendingArchitect, ticket]
  · change s.fleet.sent id = none
    rw [restUnsent]
    have notInitial : id ≠ 3 := by change 4 + n ≠ 3; omega
    cases bad <;> change put (fun _ => none) 3 _ id = none
    all_goals simp [put, notInitial]
  · change s.fleet.now + s.fleet.startLimit ≤ s.fleet.now + 1
    rw [restTicketLimit]
    exact Nat.le_refl _

private theorem afterExpiryNoWorker (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (a : Attempt)
    (found : (world (afterExpiry (rest merge bad n) (retryId n))).daemon.attempts id = some a) : a.role ≠ .worker := by
  change put (world (queued (rest merge bad n) (retryId n))).daemon.attempts (retryId n)
    (some endedArchitect) id = some a at found
  by_cases current : id = retryId n
  · subst id
    exact keepsRole (Option.some.inj (by simpa only [put, ite_true] using found)).symm
  · exact queuedNoWorker merge bad n id a (by simpa only [put, ite_eq_right current] using found)

private theorem restBackoffTick (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let after := afterExpiry (rest merge bad n) (retryId n)
    ComposedStep (policy bad) after sentGrantReceipt .daemon (.fleet .tick) none
      (advance after) sentGrantReceipt := by
  dsimp only
  let s := rest merge bad n
  let after := afterExpiry s (retryId n)
  have mode := restLocal merge bad n
  have pending : after.native.pendingRelease = none := by
    change (s.native.pendingRelease.bind fun queued =>
      match s.fleet.fleet.release, s.fleet.fleet.release with
      | .ready _, .active _ => none
      | _, _ => some queued) = none
    rw [restNoPendingRelease merge bad n]
    rfl
  exact StopContinuation.unstampedClockTick (policy bad) after after.fleet.now mode.1 mode.2
    (by cases bad <;> rfl) {} (restConfigured merge bad n) (restEmpty merge bad n) pending
    (fun id a found worker _ => afterExpiryNoWorker merge bad n id a found worker) sentGrantReceipt

#print axioms restExpiry
#print axioms restBackoffTick

private theorem restWake (merge : OpaqueMerge.State) (n : Nat) :
    let s := rest merge true n
    let after := advance (afterExpiry s (retryId n))
    ComposedStep (policy true) after sentGrantReceipt .daemon (.fleet wakeLabel) none
      (rest merge true (n + 1)) sentGrantReceipt := by
  dsimp only
  let s := rest merge true n
  let after := advance (afterExpiry s (retryId n))
  have initial := restWorld merge true n
  have stored : (world after).daemon.personWaits 0 = some 3 :=
    congrArg (fun w : World => w.daemon.personWaits 0) initial
  have yes : (world after).dispatch.personAnswers 3 = some () :=
    congrArg (fun w : World => w.dispatch.personAnswers 3) initial
  have asked : (world after).dispatch.personAsks 3 = some ask :=
    congrArg (fun w : World => w.dispatch.personAsks 3) initial
  have root : (world after).dispatch.issues 0 = some row := restRoot merge true n
  have native : nativeDeciderOwns after.native.drain after.fleet key := by
    have frame := congrArg (fun a : NativeState => a.drain.control 0) (restNative merge true n)
    have blank : after.native.drain.control 0 = none := (queuedControl s (retryId n) 0).trans frame
    change (NativeDrain.world after.fleet).dispatch.issues 0 = some row at root
    refine ⟨row, root, rfl, rfl, ?_, ?_⟩
    all_goals simp [key, NativeDrain.State.ledger, blank, root, NativeDrain.issueMode, row]
  have localMode := restLocal merge true n
  exact wakeEdge after localMode.1 localMode.2 (restConfigured merge true n) (restEmpty merge true n)
    stored yes ⟨3, ask, row, stored, yes, asked, root, rfl, Or.inl rfl⟩
    ⟨3, ask, stored, asked, yes, rfl, (restAdmitted merge true n).2, Or.inl native⟩

private def width (bad : Bool) : Nat := if bad then 5 else 4

private def roundState (s : RuleRunner.State) (id : SessionId) (phase : Nat) : RuleRunner.State :=
  match phase with
  | 0 => s
  | 1 => queued s id
  | 2 => atDue s id
  | 3 => afterExpiry s id
  | _ => advance (afterExpiry s id)

private def roundEvent (id : SessionId) (phase : Nat) : RuleRunner.Event :=
  match phase with
  | 0 => .fleet (.start key id)
  | 1 | 3 => .fleet .tick
  | 2 => .queueExpired id
  | _ => .fleet wakeLabel

private theorem dueRound (merge : OpaqueMerge.State) (bad : Bool) (n phase : Nat) (early : phase + 1 < width bad) :
    let s := rest merge bad n
    let id := retryId n
    ComposedStep (policy bad) (roundState s id phase) sentGrantReceipt .daemon
      (roundEvent id phase) none (roundState s id (phase + 1)) sentGrantReceipt := by
  rcases phase with _ | _ | _ | _ | phase
  · exact restStart merge bad n
  · exact restTick merge bad n
  · exact restExpiry merge bad n
  · exact restBackoffTick merge bad n
  · cases bad
    · change phase + 1 + 1 + 1 + 1 + 1 < 4 at early
      omega
    · change phase + 1 + 1 + 1 + 1 + 1 < 5 at early
      omega

private theorem endRound (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let s := rest merge bad n
    let id := retryId n
    ComposedStep (policy bad) (roundState s id (width bad - 1)) sentGrantReceipt .daemon
      (roundEvent id (width bad - 1)) none (rest merge bad (n + 1)) sentGrantReceipt := by
  cases bad
  · exact restBackoffTick merge false n
  · exact restWake merge n

private theorem tailStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let w := width bad
    ComposedStep (policy bad)
      (roundState (rest merge bad (n / w)) (retryId (n / w)) (n % w)) sentGrantReceipt .daemon
      (roundEvent (retryId (n / w)) (n % w)) none
      (roundState (rest merge bad ((n + 1) / w)) (retryId ((n + 1) / w)) ((n + 1) % w)) sentGrantReceipt := by
  dsimp only
  by_cases endCycle : n % width bad + 1 = width bad
  · have index : n % width bad = width bad - 1 := by omega
    have next : (n + 1) / width bad = n / width bad + 1 := by cases bad <;> simp [width] at * <;> omega
    have zero : (n + 1) % width bad = 0 := by cases bad <;> simp [width] at * <;> omega
    rw [index, next, zero]
    exact endRound merge bad _
  · have early : n % width bad + 1 < width bad := by cases bad <;> simp [width] at * <;> omega
    have same : (n + 1) / width bad = n / width bad := by cases bad <;> simp [width] at * <;> omega
    have next : (n + 1) % width bad = n % width bad + 1 := by cases bad <;> simp [width] at * <;> omega
    rw [same, next]
    exact dueRound merge bad _ _ early

def wakeRetryTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (policy bad) where
  state n := roundState (rest merge bad (n / width bad)) (retryId (n / width bad)) (n % width bad)
  sender _ := sentGrantReceipt
  owner _ := .daemon
  event n := roundEvent (retryId (n / width bad)) (n % width bad)
  senderEvent _ := none
  valid n := by simpa only [Nat.not_lt_zero, ite_false] using tailStep merge bad n

def wakeRetryRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (policy bad) :=
  (wakeRetryPrefix merge bad).join (wakeRetryTail merge bad) rfl (by cases bad <;> rfl) rfl

#print axioms wakeRetryTail
#print axioms wakeRetryRun

theorem wakeTailWire (merge : OpaqueMerge.State) (bad : Bool) (script : Nat → Option Input)
    (n atSample : Nat) (silent : script atSample = none) (person : Nat → Prop) :
    FiniteInputs.WirePoint script atSample ((wakeRetryTail merge bad).owner n)
      ((wakeRetryTail merge bad).event n) ((wakeRetryTail merge bad).senderEvent n) person := by
  let round := n / width bad
  let phase := n % width bad
  change FiniteInputs.WirePoint script atSample .daemon (roundEvent (retryId round) phase) none person
  rcases phase with _ | _ | _ | _ | _
  all_goals constructor <;> simp [roundEvent, wakeLabel, silent, nativeInputAt,
    timedEvent, RuleRunner.Event.capturedFleet]

#print axioms wakeTailWire

private theorem roundWorld (s : RuleRunner.State) (id phase : Nat) :
    fixedWorld (roundState s id phase) = fixedWorld s := by
  rcases phase with _ | _ | _ | _ | _ <;> rfl

private theorem roundFleet (s : RuleRunner.State) (id phase : Nat) :
    fixedFleet (roundState s id phase) = fixedFleet s := by
  rcases phase with _ | _ | _ | _ | _ <;> rfl

theorem retryTailWorld (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    fixedWorld ((wakeRetryTail merge bad).state n) = fixedWorld ((wakeRetryPrefix merge bad).state 18) :=
  (roundWorld _ _ _).trans (restWorld merge bad _)

theorem retryTailFleet (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    fixedFleet ((wakeRetryTail merge bad).state n) = fixedFleet ((wakeRetryPrefix merge bad).state 18) :=
  (roundFleet _ _ _).trans (restFleet merge bad _)

private theorem roundAttempts (s : RuleRunner.State) (id phase : Nat) :
    (world (roundState s id phase)).daemon.attempts =
      match phase with
      | 0 => (world s).daemon.attempts
      | 1 | 2 => put (world s).daemon.attempts id (some pendingArchitect)
      | _ => put (put (world s).daemon.attempts id (some pendingArchitect)) id (some endedArchitect) := by
  rcases phase with _ | _ | _ | _ | _ <;> rfl

private theorem noRunningInRound (merge : OpaqueMerge.State) (bad : Bool) (round phase id : Nat) (a : Attempt)
    (found : (world (roundState (rest merge bad round) (retryId round) phase)).daemon.attempts id = some a) :
    a.phase ≠ .running := by
  rw [roundAttempts] at found
  have pending (stored : put (world (rest merge bad round)).daemon.attempts (retryId round) (some pendingArchitect) id = some a) :
      a.phase ≠ .running := by
    by_cases fresh : id = retryId round
    · have same : pendingArchitect = a := Option.some.inj (by simpa only [put, fresh, ite_true] using stored)
      subst a
      decide
    · exact restNoRunning merge bad round id a (by simpa only [put, ite_eq_right fresh] using stored)
  have previous (stored : put (put (world (rest merge bad round)).daemon.attempts (retryId round)
      (some pendingArchitect)) (retryId round) (some endedArchitect) id = some a) : a.phase ≠ .running := by
    by_cases fresh : id = retryId round
    · have same : endedArchitect = a := Option.some.inj (by simpa only [put, fresh, ite_true] using stored)
      subst a
      decide
    · exact restNoRunning merge bad round id a (by simpa only [put, ite_eq_right fresh] using stored)
  rcases phase with _ | _ | _ | _ | _
  · exact restNoRunning merge bad round id a found
  · exact pending found
  · exact pending found
  · exact previous found
  · exact previous found

theorem retryTailNoRunning (merge : OpaqueMerge.State) (bad : Bool) (n id : Nat) (a : Attempt)
    (found : (world ((wakeRetryTail merge bad).state n)).daemon.attempts id = some a) : a.phase ≠ .running :=
  noRunningInRound merge bad _ _ id a found

private theorem pastIdEnded (merge : OpaqueMerge.State) (bad : Bool) (round phase id : Nat)
    (old : 3 ≤ id) (before : id < retryId round) :
    (world (roundState (rest merge bad round) (retryId round) phase)).daemon.attempts id = some endedArchitect := by
  rw [roundAttempts]
  have different : id ≠ retryId round := by omega
  have original : (world (rest merge bad round)).daemon.attempts id = some endedArchitect := by
    simp only [restAttempts, old, before, and_self, ite_true]
  rcases phase with _ | _ | _ | _ | _ <;> simp only [put, different, ite_false, original]

theorem retryTailNoRecurringPending (merge : OpaqueMerge.State) (bad : Bool) (id : Nat) :
    ∃ cut, ∀ n ≥ cut, ∀ ticket, ¬ ((wakeRetryTail merge bad).state n).fleet.pending id ticket := by
  refine ⟨width bad * (id + 1), ?_⟩
  intro n late t pending
  have found := pending.2.2
  change (world (roundState (rest merge bad (n / width bad)) (retryId (n / width bad))
    (n % width bad))).daemon.attempts id = some ⟨t.key, t.role, .pending⟩ at found
  have before : id < retryId (n / width bad) := by cases bad <;> simp [width, retryId] at * <;> omega
  by_cases old : 3 ≤ id
  · rw [pastIdEnded merge bad _ _ id old before] at found
    have wrong := congrArg Attempt.phase (Option.some.inj found)
    cases wrong
  · have different : id ≠ retryId (n / width bad) := by omega
    rw [roundAttempts] at found
    have blank : (world (rest merge bad (n / width bad))).daemon.attempts id = none := by
      simp only [restAttempts, old, false_and, ite_false]
    generalize n % width bad = phase at found
    rcases phase with _ | _ | _ | _ | _ <;> simp only [put, different, ite_false, blank] at found <;> cases found

#print axioms retryTailWorld
#print axioms retryTailFleet
#print axioms retryTailNoRunning
#print axioms retryTailNoRecurringPending

theorem retryTailStartExample (merge : OpaqueMerge.State) (bad : Bool) (after : Nat) :
    ∃ n ≥ after, (wakeRetryTail merge bad).owner n = .daemon ∧
      ∃ id, timedEvent ((wakeRetryTail merge bad).event n) = some (.start key id) := by
  refine ⟨width bad * after, by cases bad <;> simp [width] <;> omega, rfl, retryId after, ?_⟩
  change timedEvent (roundEvent (retryId (width bad * after / width bad)) (width bad * after % width bad)) = _
  cases bad <;> simp [width, Nat.mul_comm, roundEvent, timedEvent, RuleRunner.Event.capturedFleet]

theorem retryTailWakeExample (merge : OpaqueMerge.State) (after : Nat) :
    ∃ n ≥ after, (wakeRetryTail merge true).owner n = .daemon ∧
      timedEvent ((wakeRetryTail merge true).event n) = some (.base (.engine (.engine (.wakePersonWait 0)))) := by
  refine ⟨5 * after + 4, by omega, rfl, ?_⟩
  change timedEvent (roundEvent (retryId ((5 * after + 4) / 5)) ((5 * after + 4) % 5)) = _
  rw [show (5 * after + 4) % 5 = 4 by omega]
  rfl

private theorem roundClock (s : RuleRunner.State) (id phase : Nat) :
    s.fleet.now ≤ (roundState s id phase).fleet.now := by
  rcases phase with _ | _ | _ | _ | _
  · exact Nat.le_refl _
  · exact Nat.le_refl _
  · exact Nat.le_succ _
  · exact Nat.le_succ _
  · change s.fleet.now ≤ s.fleet.now + 2
    exact Nat.le_add_right _ _

theorem retryTailClockRuns (merge : OpaqueMerge.State) (bad : Bool) : ClockRuns (wakeRetryTail merge bad) := by
  intro after deadline
  let k := max after deadline
  refine ⟨width bad * k, ?_, ?_⟩
  · have : after ≤ k := Nat.le_max_left _ _
    cases bad <;> simp [width] <;> omega
  · have same : width bad * k / width bad = k := by cases bad <;> simp [width, Nat.mul_comm]
    have enough := roundClock (rest merge bad k) (retryId k) (width bad * k % width bad)
    rw [restClock] at enough
    change deadline ≤ (roundState (rest merge bad (width bad * k / width bad))
      (retryId (width bad * k / width bad)) (width bad * k % width bad)).fleet.now
    rw [same]
    have : deadline ≤ k := Nat.le_max_right _ _
    omega

theorem wakeRunMatching (merge : OpaqueMerge.State) :
    (∀ n ≤ 14, (wakeRetryRun merge false).state n = (wakeRetryRun merge true).state n ∧
      (wakeRetryRun merge false).sender n = (wakeRetryRun merge true).sender n) ∧
    (∀ n < 14, (wakeRetryRun merge false).owner n = (wakeRetryRun merge true).owner n ∧
      (wakeRetryRun merge false).event n = (wakeRetryRun merge true).event n ∧
      (wakeRetryRun merge false).senderEvent n = (wakeRetryRun merge true).senderEvent n) := by
  have good := (wakeRetryPrefix merge false).joinBefore (wakeRetryTail merge false) rfl rfl rfl
  have bad := (wakeRetryPrefix merge true).joinBefore (wakeRetryTail merge true) rfl rfl rfl
  constructor
  · intro n early
    obtain ⟨gs, gw⟩ := good.1 n (by omega)
    obtain ⟨bs, bw⟩ := bad.1 n (by omega)
    unfold wakeRetryRun
    rw [gs, gw, bs, bw]
    exact ⟨wakeRetryPreFork merge n early, rfl⟩
  · intro n early
    obtain ⟨go, ge, gw⟩ := good.2 n (by omega)
    obtain ⟨bo, be, bw⟩ := bad.2 n (by omega)
    unfold wakeRetryRun
    rw [go, ge, gw, bo, be, bw]
    exact ⟨rfl, rfl, rfl⟩

#print axioms retryTailStartExample
#print axioms retryTailWakeExample
#print axioms retryTailClockRuns
#print axioms wakeRunMatching

private structure AnsweredFrame (s : RuleRunner.State) : Prop where
  root : (world s).dispatch.issues 0 = some row
  registration : RegisteredWait s key 3
  untracked : s.gap = none
  inMode : (s.native.drain.ledger s.fleet 0).phase = .active .a2
  owns : nativeDeciderOwns s.native.drain s.fleet key

private theorem answeredTailFrame (merge : OpaqueMerge.State) (n : Nat) :
    AnsweredFrame ((wakeRetryTail merge true).state n) := by
  let s := (wakeRetryTail merge true).state n
  let q := n / width true
  let r := rest merge true q
  let phase := n % width true
  have worldSame := retryTailWorld merge true n
  have root : (world s).dispatch.issues 0 = some row :=
    congrArg (fun w : World => w.dispatch.issues 0) worldSame
  have registered : RegisteredWait s key 3 :=
    ⟨ask, congrArg (fun w : World => w.dispatch.personAsks 3) worldSame, rfl,
      congrArg (fun w : World => w.agents.personAskIntents 3) worldSame,
      congrArg (fun w : World => w.daemon.personWaits 0) worldSame,
      row, root, rfl, Or.inl rfl⟩
  have noGap : s.gap = none := by
    change (roundState r (retryId q) phase).gap = none
    rcases phase with _ | _ | _ | _ | _ <;> exact (restLocal merge true q).2
  have blank : s.native.drain.control 0 = none := by
    have control := congrArg (fun a : NativeState => a.drain.control 0) (restNative merge true q)
    change r.native.drain.control 0 = none at control
    change (roundState r (retryId q) phase).native.drain.control 0 = none
    rcases phase with _ | _ | _ | _ | _ <;>
      first | exact control | exact (queuedControl r (retryId q) 0).trans control
  have active : (s.native.drain.ledger s.fleet 0).activeAt row ⟨0, .start, .a2, 0⟩ := by
    have rootAt : (NativeDrain.world s.fleet).dispatch.issues 0 = some row := root
    simp [NativeDrain.State.ledger, NativeDrain.Ledger.activeAt, NativeDrain.issueMode, blank, rootAt, row]
  exact ⟨root, registered, noGap, active.2.1, row, root, rfl, rfl, active.2.1, active.2.2.1⟩

private theorem answeredRunFrame (merge : OpaqueMerge.State) (n : Nat) (after : 14 ≤ n) :
    AnsweredFrame ((wakeRetryRun merge true).state n) := by
  by_cases prefixEdge : n < 18
  · have sample : n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 := by omega
    rcases sample with rfl | rfl | rfl | rfl <;>
      exact ⟨rfl, ⟨ask, rfl, rfl, rfl, rfl, row, rfl, rfl, Or.inl rfl⟩,
        rfl, rfl, row, rfl, rfl, rfl, rfl, rfl⟩
  · obtain ⟨k, rfl⟩ : ∃ k, n = 18 + k := ⟨n - 18, by omega⟩
    have same : (wakeRetryRun merge true).state (18 + k) = (wakeRetryTail merge true).state k :=
      FairContinuation.Prefix.joinStateAtTail (wakeRetryPrefix merge true) (wakeRetryTail merge true) rfl rfl rfl k
    rw [same]
    exact answeredTailFrame merge k

private theorem noIssueReplaced (merge : OpaqueMerge.State) (n : Nat) (after : 14 ≤ n) :
    ¬ IssueReplaced (wakeRetryRun merge true) n key := by
  rintro ⟨other, found, closed | ⟨stop, recorded, _⟩ | different⟩
  all_goals have same := Option.some.inj ((answeredRunFrame merge n after).root.symm.trans found)
  all_goals subst other
  · cases closed
  · cases recorded
  · exact different rfl

private theorem neverHandoff (merge : OpaqueMerge.State) (n : Nat) (after : 14 ≤ n) :
    ¬ LegacyWakeHandoff (wakeRetryRun merge true) 14 n key 3 := by
  rintro ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, legacy, _⟩
  have active := (answeredRunFrame merge n after).inMode
  cases active.symm.trans legacy

theorem droppedWakeOutcome (merge : OpaqueMerge.State) :
    ∀ n ≥ 14, ¬ IssueReplaced (wakeRetryRun merge true) n key ∧ ¬ WakeOn (wakeRetryRun merge true) n waitProbe := by
  intro n late
  refine ⟨noIssueReplaced merge n late, ?_⟩
  intro seen
  obtain ⟨_, _, _, _, wait, _⟩ := (answeredRunFrame merge (n + 1) (by omega)).registration
  cases wait.symm.trans seen.2.2.1

theorem selectedWakeOutcome (merge : OpaqueMerge.State) :
    ∃ n ≥ 14, WakeOn (wakeRetryRun merge false) n waitProbe :=
  ⟨14, Nat.le_refl _, rfl, rfl, rfl, (answeredForkOutcome merge).2.1⟩

theorem wakeViolation (merge : OpaqueMerge.State) (b : Boundary) : ¬ r9B (wakeRetryRun merge true) b := by
  intro progress
  obtain ⟨wait, _, answered, _⟩ := answeredCut merge true
  have registered : RegisteredWait ((wakeRetryRun merge true).state 14) key 3 := by
    obtain ⟨a, found, same, intended, accepted, _, current⟩ := wait
    exact ⟨a, found, same, intended, accepted, current⟩
  rcases progress.2.2.1 14 key 3 registered answered with responsibility | wake
  · obtain ⟨n, late, left | legacy⟩ := responsibility
    · exact noIssueReplaced merge n late left
    · exact neverHandoff merge n late legacy
  · have available : JointWakeAvailability (wakeRetryRun merge true) 14 key 3 := by
      intro lower early recurring k late
      obtain ⟨m, after, runnable⟩ := recurring k late
      have atLeast : 14 ≤ m := by omega
      have frame := answeredRunFrame merge m atLeast
      refine ⟨m, after, runnable, frame.owns, ?_⟩
      intro cursor impossible
      rw [frame.untracked] at impossible
      cases impossible
    obtain ⟨n, late, took, _⟩ := wake available
    obtain ⟨_, _, _, _, still, _⟩ := (answeredRunFrame merge (n + 1) (by omega)).registration
    cases still.symm.trans took.2.2.2.1

#print axioms droppedWakeOutcome
#print axioms selectedWakeOutcome
#print axioms wakeViolation

theorem retryTailLocal (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    ((wakeRetryTail merge bad).state n).modeIssue = none ∧ ((wakeRetryTail merge bad).state n).gap = none := by
  let q := n / width bad
  let p := n % width bad
  change (roundState (rest merge bad q) (retryId q) p).modeIssue = none ∧
    (roundState (rest merge bad q) (retryId q) p).gap = none
  rcases p with _ | _ | _ | _ | _ <;> exact restLocal merge bad q

theorem retryTailControl (merge : OpaqueMerge.State) (bad : Bool) (n i : Nat) :
    ((wakeRetryTail merge bad).state n).native.drain.control i = none := by
  let q := n / width bad
  let p := n % width bad
  let r := rest merge bad q
  have blank : r.native.drain.control i = none := by
    have same := congrArg (fun a : NativeState => a.drain.control i) (restNative merge bad q)
    cases bad <;> exact same
  change (roundState r (retryId q) p).native.drain.control i = none
  rcases p with _ | _ | _ | _ | _ <;>
    first | exact blank | exact (queuedControl r (retryId q) i).trans blank

private theorem restChoice (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (rest merge bad n).native.choice.candidate k since := by
  induction n with
  | zero =>
    let s := rest merge bad 0
    have noIdle : ¬ NativeChoice.idleScope s.fleet k := by
      rintro ⟨_, ⟨r, inFleet, same, _⟩, _, _, noneOpen⟩
      have exactRes : r = reservation := by cases bad <;> exact List.mem_singleton.mp inFleet
      subst r
      have current : k = key := same.symm
      subst k
      exact noneOpen (.work 7) (by cases bad <;> exact ⟨_, rfl, rfl, rfl⟩)
    cases bad <;> intro candidate
    all_goals
      rcases candidate with ⟨_, held⟩ | ⟨ready, _, _, _⟩
      · exact noIdle held
      · exact noIdle ready.1
  | succ n prior =>
    cases bad
    · change ¬ (queued (rest merge false n) (retryId n)).native.choice.candidate k since
      rw [queuedChoice]
      exact prior
    · let after := roundState (rest merge true n) (retryId n) 4
      change ¬ (repeatedWake after).native.choice.candidate k since
      have configured : after.native.limits = some {} := restConfigured merge true n
      intro choice
      have fromCapture : (after.native.choice.capture after.fleet after.fleet).candidate k since := by
        simpa [repeatedWake, wakeLabel, NativeState.captureFleet, configured, NativeChoice.observesFleet] using choice
      rcases fromCapture with ⟨old, _⟩ | ⟨⟨_, id, active⟩, _, _, _⟩
      · apply prior
        change (queued (rest merge true n) (retryId n)).native.choice.candidate k since at old
        rwa [queuedChoice] at old
      · exact (noRunningInRound merge true n 4 id ⟨k, .architect, .running⟩ active.2) rfl

theorem retryTailNoChoice (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ ((wakeRetryTail merge bad).state n).native.choice.candidate k since := by
  let q := n / width bad
  let p := n % width bad
  change ¬ (roundState (rest merge bad q) (retryId q) p).native.choice.candidate k since
  rcases p with _ | _ | _ | _ | _
  · exact restChoice merge bad q k since
  all_goals
    change ¬ (queued (rest merge bad q) (retryId q)).native.choice.candidate k since
    rw [queuedChoice]
    exact restChoice merge bad q k since

#print axioms retryTailLocal
#print axioms retryTailControl
#print axioms retryTailNoChoice

theorem retryTailQuietFields (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) :
    let s := (wakeRetryTail merge bad).state n
    s.request = none ∧ s.native.savedReady = (fun _ => none) ∧
      s.native.duties.failures = (fun _ => none) ∧ s.native.finalization = {} := by
  have stable (q : Nat) :
      (rest merge bad q).request = none ∧
        (rest merge bad q).native.savedReady = (fun _ => none) ∧
        (rest merge bad q).native.duties.failures = (fun _ => none) ∧
        (rest merge bad q).native.finalization = {} := by
    induction q with
    | zero => cases bad <;> exact ⟨rfl, rfl, rfl, rfl⟩
    | succ q prior =>
      have failed := congrArg (fun native : NativeState => native.duties.failures) (restNative merge bad (q + 1))
      have cleared : (rest merge bad (q + 1)).native.duties.failures = (fun _ => none) := by
        cases bad <;> exact failed
      cases bad <;> exact ⟨prior.1, prior.2.1, cleared, prior.2.2.2⟩
  let q := n / width bad
  let p := n % width bad
  let s := rest merge bad q
  let id := retryId q
  have noFailure := (stable q).2.2.1
  have failedAfter : (afterExpiry s id).native.duties.failures = (fun _ => none) := by
    change (expired (advance (queued s id)) id (ticket s)).native.duties.failures = _
    rw [expiryKeepsDuties]
    change (queued s id).native.duties.failures = _
    have cfg := restConfigured merge bad q
    simpa [queued, NativeState.captureFleet, NativeDuties.State.captureFleet, cfg] using noFailure
  have queuedFailure : (queued s id).native.duties.failures = (fun _ => none) := by
    have cfg := restConfigured merge bad q
    simpa [queued, NativeState.captureFleet, NativeDuties.State.captureFleet, cfg] using noFailure
  change (roundState s id p).request = none ∧ (roundState s id p).native.savedReady = (fun _ => none) ∧
    (roundState s id p).native.duties.failures = (fun _ => none) ∧ (roundState s id p).native.finalization = {}
  rcases p with _ | _ | _ | _ | _
  · exact stable q
  · exact ⟨(stable q).1, (stable q).2.1, queuedFailure, (stable q).2.2.2⟩
  · exact ⟨(stable q).1, (stable q).2.1, queuedFailure, (stable q).2.2.2⟩
  · exact ⟨(stable q).1, (stable q).2.1, failedAfter, (stable q).2.2.2⟩
  · exact ⟨(stable q).1, (stable q).2.1, failedAfter, (stable q).2.2.2⟩

#print axioms retryTailQuietFields

theorem retryTailNoCancellation (m : OpaqueMerge.State) (bad : Bool) (n id : Nat) :
    ((wakeRetryTail m bad).state n).native.drain.workerCancellations id = none := by
  let q := n / width bad
  let p := n % width bad
  let s := rest m bad q
  have blank : s.native.drain.workerCancellations id = none := by
    have same := congrArg (fun a : NativeState => a.drain.workerCancellations id) (restNative m bad q)
    cases bad <;> exact same
  have unchanged : (queued s (retryId q)).native.drain.workerCancellations id = none := by
    have h : s.native.limits.isSome = true := by rw [restConfigured m bad q]; rfl
    simpa [queued, NativeState.captureFleet, NativeDrain.State.afterFleet, h] using blank
  change (roundState s (retryId q) p).native.drain.workerCancellations id = none
  rcases p with _ | _ | _ | _ | _ <;> first | exact blank | exact unchanged

#print axioms retryTailNoCancellation

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape
