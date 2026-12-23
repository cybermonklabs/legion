import Engine.NativeDrain

namespace Engine.V7.Contracts.Proofs.R9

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

/-- The native queue writer has finite address support on every fleet edge.
The cover lists actual keys and generations from the edge's payload/state,
not every natural number or every possible deadline. -/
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

end Engine.V7.Contracts.Proofs.R9
