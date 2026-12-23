import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def authoredAddresses (s t : TimedFleet.State) (e : TimedFleet.Event) (i : Nat) : List NativeDrain.Addr :=
  match e with
  | .start _ id | .worker _ id => [(.start, id)]
  | .send id => [(.executionGrant, id)]
  | .base (.admission (.reserve id)) =>
    ((NativeDrain.world s).dispatch.issues i).toList.map fun x => (.admissionGrant x.modeEpoch, id)
  | .base (.engine (.engine (.reportAuthored id))) => [(.reportAcceptance, id)]
  | .base (.engine (.engine (.workDecided id))) => [(.workDecision, id)]
  | .base (.terminal (.submit id)) => [(.terminalRequest, id)]
  | .base (.engine (.engine (.authorAsk id _))) => [(.personAsk, id)]
  | .base (.engine (.engine (.waitDeclared _))) =>
    ((NativeDrain.world t).agents.waitRequests i).toList.map fun w => (.wait w.deadline, w.id)
  | _ => []

private theorem recordedGuard {o : Option OpaqueModeDrain.Effect} {effect : OpaqueModeDrain.Effect}
    {ok : Bool} (wrote : (if ok then o else none) = some effect) : ok = true := by
  cases ok with
  | false => cases wrote
  | true => rfl

private theorem anyWitness {α : Type} {f : α → Bool} {o : Option α} (found : o.any f = true) :
    ∃ x, o = some x ∧ f x = true := by
  cases o with
  | none => cases found
  | some x => exact ⟨x, rfl, found⟩

private theorem startSupport {d : NativeDrain.State} {s t : TimedFleet.State} {key id i addr effect}
    (wrote : NativeDrain.captureQueue d s t (.start key id) i addr = some effect) : addr = (.start, id) := by
  obtain ⟨kind, number⟩ := addr
  cases kind <;> try cases wrote
  change (if decide (id = number ∧ key.issue = i ∧ s.starts number = none) &&
    (t.starts number).any (fun ticket => decide (ticket.key = key)) then _ else none) = some effect at wrote
  have same := (of_decide_eq_true (Bool.and_eq_true_iff.mp (recordedGuard wrote)).1).1
  subst number
  rfl

private theorem workerSupport {d : NativeDrain.State} {s t : TimedFleet.State} {key id i addr effect}
    (wrote : NativeDrain.captureQueue d s t (.worker key id) i addr = some effect) : addr = (.start, id) := by
  obtain ⟨kind, number⟩ := addr
  cases kind <;> try cases wrote
  change (if decide (id = number ∧ key.issue = i ∧ s.starts number = none) &&
    (t.starts number).any (fun ticket => decide (ticket.key = key)) then _ else none) = some effect at wrote
  have same := (of_decide_eq_true (Bool.and_eq_true_iff.mp (recordedGuard wrote)).1).1
  subst number
  rfl

private theorem reserveSupport {d : NativeDrain.State} {s t : TimedFleet.State} {id i addr effect}
    (wrote : NativeDrain.captureQueue d s t (.base (.admission (.reserve id))) i addr = some effect) :
    addr ∈ authoredAddresses s t (.base (.admission (.reserve id))) i := by
  obtain ⟨kind, number⟩ := addr
  cases kind <;> try cases wrote
  rename_i generation
  change (if decide (id = number ∧ s.fleet.grants number = none) &&
    (t.fleet.grants number).any (fun res => decide (res.key.issue = i)) &&
    ((NativeDrain.world s).dispatch.issues i).any (fun x => decide (x.modeEpoch = generation))
    then _ else none) = some effect at wrote
  have ⟨request, mode⟩ := Bool.and_eq_true_iff.mp (recordedGuard wrote)
  have same : id = number := (of_decide_eq_true (Bool.and_eq_true_iff.mp request).1).1
  obtain ⟨x, found, gen⟩ := anyWitness mode
  have eq : x.modeEpoch = generation := of_decide_eq_true gen
  subst generation
  subst number
  simp [authoredAddresses, found]

private theorem waitSupport {d : NativeDrain.State} {s t : TimedFleet.State} {issue i addr effect}
    (wrote : NativeDrain.captureQueue d s t (.base (.engine (.engine (.waitDeclared issue)))) i addr = some effect) :
    addr ∈ authoredAddresses s t (.base (.engine (.engine (.waitDeclared issue)))) i := by
  obtain ⟨kind, number⟩ := addr
  cases kind <;> try cases wrote
  rename_i deadline
  change (if decide (issue = i ∧ (NativeDrain.world s).agents.waitRequests i ≠
      (NativeDrain.world t).agents.waitRequests i) &&
    ((NativeDrain.world t).agents.waitRequests i).any (fun w => decide (w.id = number ∧
      w.key.issue = i ∧ w.deadline = deadline)) then _ else none) = some effect at wrote
  obtain ⟨w, known, exactWait⟩ := anyWitness (Bool.and_eq_true_iff.mp (recordedGuard wrote)).2
  obtain ⟨sameId, _, sameDeadline⟩ := of_decide_eq_true exactWait
  subst number
  subst deadline
  simp [authoredAddresses, known]

/-- A fleet edge writes at finitely many concrete addresses, including the
actual generation or deadline, not an unbounded set of possible indices. -/
theorem nativeQueueFinite (d : NativeDrain.State) (s t : TimedFleet.State) (e : TimedFleet.Event) (i : Nat) :
    ∃ addresses : List NativeDrain.Addr, ∀ addr effect,
      NativeDrain.captureQueue d s t e i addr = some effect → addr ∈ addresses := by
  refine ⟨authoredAddresses s t e i, ?_⟩
  intro address effect wrote
  cases e <;> try (obtain ⟨kind, number⟩ := address; cases kind <;> cases wrote)
  case start => exact List.mem_singleton.mpr (startSupport wrote)
  case worker => exact List.mem_singleton.mpr (workerSupport wrote)
  case send id =>
    obtain ⟨kind, number⟩ := address
    cases kind <;> try cases wrote
    by_cases same : number = id
    · subst number
      exact List.mem_singleton.mpr rfl
    · change (if number = id then _ else none) = some effect at wrote
      simp [same] at wrote
  case base e =>
    cases e <;> try (obtain ⟨kind, number⟩ := address; cases kind <;> cases wrote)
    case admission action =>
      cases action <;> try (obtain ⟨kind, number⟩ := address; cases kind <;> cases wrote)
      exact reserveSupport wrote
    case terminal action =>
      cases action <;> try (obtain ⟨kind, number⟩ := address; cases kind <;> cases wrote)
      rename_i id
      obtain ⟨kind, number⟩ := address
      cases kind <;> try cases wrote
      change (if decide (id = number ∧ s.fleet.finalRequests number = none) &&
        (t.fleet.finalRequests number).any (fun r => decide (r.key.issue = i)) then _ else none) = some effect at wrote
      have same := (of_decide_eq_true (Bool.and_eq_true_iff.mp (recordedGuard wrote)).1).1
      subst number
      exact List.mem_singleton.mpr rfl
    case engine action =>
      cases action <;> try (obtain ⟨kind, number⟩ := address; cases kind <;> cases wrote)
      rename_i event
      cases event <;> try (obtain ⟨kind, number⟩ := address; cases kind <;> cases wrote)
      case reportAuthored id =>
        obtain ⟨kind, number⟩ := address
        cases kind <;> try cases wrote
        change (if decide (id = number ∧ (NativeDrain.world s).agents.reports number = none) &&
          ((NativeDrain.world t).agents.reports number).any (fun r => decide (r.key.issue = i))
          then _ else none) = some effect at wrote
        have same := (of_decide_eq_true (Bool.and_eq_true_iff.mp (recordedGuard wrote)).1).1
        subst number
        exact List.mem_singleton.mpr rfl
      case workDecided id =>
        obtain ⟨kind, number⟩ := address
        cases kind <;> try cases wrote
        change (if decide (id = number ∧ (NativeDrain.world s).agents.decisions number = none) &&
          ((NativeDrain.world t).agents.decisions number).any (fun r => decide (r.key.issue = i))
          then _ else none) = some effect at wrote
        have same := (of_decide_eq_true (Bool.and_eq_true_iff.mp (recordedGuard wrote)).1).1
        subst number
        exact List.mem_singleton.mpr rfl
      case authorAsk id attempt =>
        obtain ⟨kind, number⟩ := address
        cases kind <;> try cases wrote
        change (if decide (id = number ∧ (NativeDrain.world s).agents.personAskIntents number = none) &&
          ((NativeDrain.world t).agents.personAskIntents number).any (fun r => decide (r.key.issue = i))
          then _ else none) = some effect at wrote
        have same := (of_decide_eq_true (Bool.and_eq_true_iff.mp (recordedGuard wrote)).1).1
        subst number
        exact List.mem_singleton.mpr rfl
      case waitDeclared => exact waitSupport wrote

#print axioms nativeQueueFinite

def FiniteQueue (s : NativeDrain.State) (issue : IssueId) : Prop :=
  ∃ support : List NativeDrain.Addr, ∀ addr effect, (s.rows issue).effects addr = some effect → addr ∈ support

private theorem capturedQueueFinite (s : NativeDrain.State) (f t : TimedFleet.State) (event : TimedFleet.Event)
    (issue : IssueId) (before : FiniteQueue s issue) : FiniteQueue (s.afterFleet f event t) issue := by
  obtain ⟨old, oldIncluded⟩ := before
  obtain ⟨new, newIncluded⟩ := nativeQueueFinite s f t event issue
  refine ⟨old ++ new, fun a e found => List.mem_append.mpr ?_⟩
  change (NativeDrain.captureQueue s f t event issue a).orElse (fun _ => (s.rows issue).effects a) = some e at found
  cases wrote : NativeDrain.captureQueue s f t event issue a with
  | none =>
    rw [wrote] at found
    exact Or.inl (oldIncluded a e found)
  | some _ => exact Or.inr (newIncluded a _ wrote)

private theorem handoverQueueFinite (s : NativeDrain.State) (f : TimedFleet.State) (owner issue : IssueId)
    (mode : OpaqueModeDrain.Mode) (epoch : Nat) (before : FiniteQueue s issue) :
    FiniteQueue (s.handoverGrants f owner mode epoch) issue := by
  classical
  by_cases same : issue = owner
  · subst issue
    obtain ⟨old, oldIncluded⟩ := before
    let new : List NativeDrain.Addr := f.fleet.occupied.map (fun res => (.admissionGrant epoch, res.id))
    refine ⟨old ++ new, fun addr effect found => List.mem_append.mpr ?_⟩
    obtain ⟨kind, id⟩ := addr
    by_cases installs : kind = .admissionGrant epoch ∧ s.canHandoverGrant f owner epoch id
    · rcases installs with ⟨rfl, valid⟩
      obtain ⟨r, held, identity, _⟩ := valid.1
      exact Or.inr (List.mem_map.mpr ⟨r, held, congrArg (fun key => (OpaqueModeDrain.Kind.admissionGrant epoch, key)) identity⟩)
    · exact Or.inl (oldIncluded _ _ (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, installs] using found))
  · obtain ⟨old, oldIncluded⟩ := before
    exact ⟨old, fun addr effect found => oldIncluded addr effect
        (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same] using found)⟩

private theorem setRowsQueueFinite (s : NativeDrain.State) (owner issue : IssueId) (row : NativeDrain.Rows)
    (same : row.effects = (s.rows owner).effects) (before : FiniteQueue s issue) :
    FiniteQueue (s.setRows owner row) issue := by
  obtain ⟨support, includes⟩ := before
  refine ⟨support, fun addr e found => ?_⟩
  by_cases owns : issue = owner
  · subst issue
    exact includes addr e (by simpa [NativeDrain.State.setRows, same] using found)
  · exact includes addr e (by simpa [NativeDrain.State.setRows, owns] using found)

private theorem nativeDrainQueueFinite {s t : NativeDrain.State} {f g p e} (move : NativeDrain.Step s f p e t g)
    (issue : IssueId) (before : FiniteQueue s issue) : FiniteQueue t issue := by
  cases move <;> first
  | exact before
  | exact capturedQueueFinite _ _ _ _ _ before
  | exact setRowsQueueFinite _ _ _ _ rfl before
  | exact handoverQueueFinite _ _ _ _ _ _ before

private theorem followAttachedQueueFinite (s : NativeDrain.State) (owner issue : IssueId)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (before : FiniteQueue s issue) :
    FiniteQueue (s.followAttached owner next event) issue := by
  unfold NativeDrain.State.followAttached
  split <;> exact before

private theorem attachedQueueFinite (s : RuleRunner.NativeState) (f : TimedFleet.State) (owner issue : IssueId)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (before : FiniteQueue s.drain issue) :
    FiniteQueue (s.afterAttachedMode f owner next event).drain issue := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · apply followAttachedQueueFinite
    cases event <;> try exact before
    case finishSwitch => exact handoverQueueFinite _ _ _ _ _ _ before
    case abortSwitch =>
      unfold NativeDrain.State.switchAttachedGrants
      cases next.phase <;> first | exact before | exact handoverQueueFinite _ _ _ _ _ _ before
  · exact before

private theorem uncapturedQueueFinite {s t : RuleRunner.State} {p event} (move : RuleRunner.Step Original s p event t)
    (uncaptured : event.capturedFleet = none) (issue : IssueId) (before : FiniteQueue s.native.drain issue) :
    FiniteQueue t.native.drain issue := by
  cases move <;> try exact before
  case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
    cases (show some _ = (none : Option TimedFleet.Event) from uncaptured)
  case mode => exact attachedQueueFinite _ _ _ _ _ _ before
  case drain => exact nativeDrainQueueFinite (by assumption) issue before
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _›
    case native => cases (show some _ = (none : Option TimedFleet.Event) from uncaptured)
    all_goals
      expose_names
      cases configured : s.native.limits with
      | none => simpa only [RuleRunner.NativeState.captureGap, configured] using before
      | some _ => simpa only [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, configured] using before
  case ingress => cases ‹RuleRunner.Ingress› <;> exact before
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact before

theorem bootedFiniteNativeQueue (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) : FiniteQueue (r.state n).native.drain issue := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
    exact ⟨[], fun _ _ impossible => by cases impossible⟩
  | succ k before =>
    cases sender : r.senderEvent k with
    | some action => rwa [((r.senderMoveAt k action).mp sender).2.1]
    | none =>
      have valid := r.valid k
      rw [sender] at valid
      have step : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      cases taken : (r.event k).capturedFleet with
      | none => exact uncapturedQueueFinite step taken issue before
      | some e =>
        have enabled : (r.state k).native.limits.isSome = true := by rw [r.configurationIsImmutable, configured]; rfl
        rw [(step.captureEdge enabled taken).2.1]
        exact capturedQueueFinite _ _ _ _ _ before

#print axioms bootedFiniteNativeQueue


end Engine.V7.Contracts.Proofs.Outbox
