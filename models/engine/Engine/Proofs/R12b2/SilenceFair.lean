import Engine.Proofs.R12b2.ArchitectSilence
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame

namespace Engine.V7.Proofs.R12b2.ArchitectSilence

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }

/-- After the read and grant receipt the silent architect remains current.
The clock changes, but no debt or running attempt is discarded by the tail. -/
def mutantView (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := silenceReceiptedPrefix true merge
  let s := p.state 17
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 17⟩

private def liveArchitect : Attempt := ⟨key, .architect, .running⟩
private def slot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private theorem mutantAttempts (merge : OpaqueMerge.State) (n id : Nat) :
    (world (mutantView merge n).state).daemon.attempts id =
      put (fun _ => none) 3 (some liveArchitect) id := by
  change put (put (fun _ => none) 3 (some ({ liveArchitect with phase := .pending } : Attempt)))
    3 (some liveArchitect) id = _
  by_cases here : id = 3 <;> simp [put, here]

private theorem onlyArchitect (merge : OpaqueMerge.State) (n id : Nat) (a : Attempt)
    (found : (world (mutantView merge n).state).daemon.attempts id = some a) : id = 3 ∧ a = liveArchitect := by
  rw [mutantAttempts, put] at found
  split at found
  · exact ⟨by assumption, (Option.some.inj found).symm⟩
  · cases found

private theorem mutantIssue (merge : OpaqueMerge.State) (n i : Nat) (x : Issue)
    (found : (world (mutantView merge n).state).dispatch.issues i = some x) : i = 0 ∧ x = row := by
  by_cases hit : i = 0
  · subst i; exact ⟨rfl, (Option.some.inj found).symm⟩
  change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue)))
    0 (some row) i = some x at found
  simp [put, hit] at found

private theorem soleObligation (merge : OpaqueMerge.State) (n id : Nat) (d : OwedRecord)
    (found : (world (mutantView merge n).state).dispatch.obligations id = some d) : id = 9 ∧ d = owed := by
  change put (fun _ => none) 9 (some owed) id = some d at found
  unfold put at found
  split at found
  · exact ⟨by assumption, (Option.some.inj found).symm⟩
  · cases found

private theorem mutantClock (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep silentRules (mutantView merge n).state (mutantView merge n).sender
      .daemon (.fleet .tick) none (mutantView merge (n + 1)).state (mutantView merge (n + 1)).sender := by
  let s := (mutantView merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have native : silentRules.permitsNativeFleet s .tick f := ⟨trivial, trivial⟩
  have drain : silentRules.permitsDrainFleet s .tick f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have tick : RuleRunner.Step silentRules s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet _ (.native (.tick _)) (by intro i h; cases h) rfl trivial (Or.inl rfl) native drain
  have frame : s.native.captureFleet s.fleet .tick f = s.native :=
    clockNativeFrame s _ rfl rfl (fun _ _ running => by cases (onlyArchitect merge n _ _ running).2)
  rw [frame] at tick
  exact ⟨tick, rfl, Or.inr (Or.inl trivial)⟩

private theorem mutantOffers (merge : OpaqueMerge.State) (n : Nat) :
    NativeAttemptOffersClosed silentRules (mutantView merge n).state := by
  let s := (mutantView merge n).state
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_⟩
  · intro id ticket pending
    have phase := congrArg Attempt.phase (onlyArchitect merge n id _ pending.2.2).2
    cases phase
  · intro id _ nudge
    cases nudge; expose_names
    obtain ⟨rfl, _⟩ := soleObligation merge n _ _ recorded
    cases once
  · intro id _ _ step
    cases step; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
    cases (onlyArchitect merge n id _ running).2
  · intro id _ step
    cases step; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
    cases (onlyArchitect merge n id _ running).2
  · intro _ _ _ step; cases step; exact (by assumption : False)
  · intro id _ step
    cases step; expose_names
    obtain ⟨rfl, rfl⟩ := onlyArchitect merge n id _ found
    obtain ⟨_, rfl⟩ := mutantIssue merge n _ _ current
    rcases older with run | mode
    · cases run
    · obtain ⟨_, _, _, _, _, _, _, _, _, epoch⟩ := mode
      change _ < 0 at epoch
      omega
  · intro id _ _ _ step
    cases step; cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; expose_names
    cases (onlyArchitect merge n id _ running).2

private theorem mutantProjection {s t p event}
    (actual : Audit.MoveWith .dropsSilentReplacement s p event t) : TimedFleet.Step s p event t := by
  cases actual <;> first | assumption | contradiction | cases ‹Audit.CloseEvidenceWith .dropsSilentReplacement _ _›

private theorem mutantNoLaunch (merge : OpaqueMerge.State) (n : Nat) {event next}
    (move : RuleRunner.Step silentRules (mutantView merge n).state .daemon (.fleet event) next)
    (launch : FleetLaunch event) : False := by
  obtain actual | rfl | ⟨_, rfl⟩ := bareFleetProjection rfl rfl (fun edge => Or.inl (mutantProjection edge)) move
  · generalize next.fleet = t at actual
    cases event <;> try exact (show False from launch)
    case start k id =>
      cases actual; expose_names
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›; expose_names
      obtain ⟨root, rfl⟩ := mutantIssue merge n _ _ found
      have same : k = key := current.trans (by rcases k; cases root; rfl)
      subst k
      exact unique ⟨3, liveArchitect, rfl, rfl, rfl, Or.inl rfl⟩
    case worker =>
      cases actual
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›; expose_names
      cases committed
  · exact launch
  · exact launch

private theorem mutantNoDrain (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (mutantView merge n).state
    let ledger := s.native.drain.ledger s.fleet i
    ledger.process ≠ .crashed ∧ ∀ old target, ledger.phase ≠ .draining old target := by
  dsimp only
  unfold NativeDrain.State.ledger
  have blank : (mutantView merge n).state.native.drain.control i = none := rfl
  rw [blank]
  generalize (NativeDrain.world (mutantView merge n).state.fleet).dispatch.issues i = current
  cases current <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem mutantNoChoice (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (mutantView merge n).state.native.choice.candidate k since := by
  rintro (⟨_, idle⟩ | ⟨⟨idle, _⟩, _⟩) <;>
    have root : ∃ x, (world (mutantView merge n).state).dispatch.issues k.issue = some x ∧ k = x.key k.issue :=
      let ⟨x, known, eq, _⟩ := idle.1; ⟨x, known, eq⟩
  all_goals
    obtain ⟨x, found, same⟩ := root
    obtain ⟨hit, rfl⟩ := mutantIssue merge n _ _ found
    have eq : k = key := same.trans (by rcases k; cases hit; rfl)
    subst k
    exact idle.2.2.2.2 (.work 9) ⟨owed, rfl, rfl, rfl⟩

private theorem mutantTables (merge : OpaqueMerge.State) (n : Nat) :
    NoQueuedNativeWork (mutantView merge n).state True := by
  let s := (mutantView merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, mutantNoChoice merge n, fun i => (mutantNoDrain merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => trivial
    case noWorkOffer =>
      intro duty offer
      cases duty with
      | deliver id => obtain ⟨_, _, authored, _⟩ := offer; cases authored
      | commit id d => obtain ⟨_, _, _, _, _, _, authored, _⟩ := offer; cases authored
    case noCandidate =>
      intro i x _ candidate
      obtain ⟨rfl, _⟩ := mutantIssue merge n i x candidate.1.1
      exact candidate.2.2 slot (List.mem_cons_self ..) rfl
    case noOverdue => intro k since absent; cases absent
    case pendingSettled => intro k d absent; cases absent
    case noFailedChild =>
      intro k _ _ parent
      have blank : (world s).dispatch.parents k.child.issue = none := by
        change put (fun _ => none) 0 none k.child.issue = none; simp [put]
      cases blank.symm.trans parent.1
    case noRelease =>
      intro res present
      have same : res = slot := List.eq_of_mem_singleton present
      subst res
      rintro (⟨why, refused⟩ | ⟨x, found, invalid⟩)
      · cases refused
      · obtain ⟨_, rfl⟩ := mutantIssue merge n 0 x found
        rcases invalid with stale | done | backlog | icebox | triage
        · exact stale rfl
        · cases done
        · cases backlog
        · cases icebox
        · cases triage
    case grantsSettled =>
      intro id req sent blank
      by_cases same : id = 3
      · subst id; cases blank
      · change put (fun _ => none) 3 (some slot) id = some req at sent; simp [put, same] at sent
    case workSettled => intro id req sent; cases sent
    case terminalSettled => intro id req sent; cases sent
    all_goals first | (unfold EmptyDialogue; intro _; rfl) | (intros; rfl)
  all_goals first | (intros; rfl) | (intro h; cases h)

private theorem mutantNoDuty (merge : OpaqueMerge.State) (n : Nat) (duty : NativeDuties.Duty) (id : SessionId) :
    ¬ DutyOffer silentRules (mutantView merge n) duty id := by
  rintro ⟨⟨_, _, _, delivered, _⟩, _⟩
  obtain ⟨_, _, _, openDuty, _, current, fresh, _, rfl, _⟩ := delivered.deliveryExactly
  have running := current.2
  rw [NativeDuties.deliver_current] at running
  obtain ⟨rfl, _⟩ := onlyArchitect merge n _ _ running
  cases duty with
  | work id =>
    obtain ⟨d, found, _, _⟩ := openDuty
    obtain ⟨rfl, _⟩ := soleObligation merge n _ _ found
    cases fresh.1
  | refusal id => obtain ⟨_, found, _, _⟩ := openDuty; cases found
  | parent k => obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := openDuty; cases found

theorem silentMutantTail (merge : OpaqueMerge.State) : SettledCuts silentRules (mutantView merge) := by
  refine ⟨mutantClock merge, fun n => Nat.lt_succ_self _, ?_, ?_, ?_, mutantNoDuty merge, ?_⟩
  · intro n part selects need
    have profile : SettledProfile silentRules := by
      refine ⟨?_, rfl, rfl⟩
      repeat first | rfl | exact Or.inl rfl | apply Or.inr
    exact noNeededNativeWithAttemptFrame profile _ (mutantTables merge n) (mutantOffers merge n)
      (fun edge => Or.inl (mutantProjection edge)) (mutantNoLaunch merge n) (fun _ => rfl) need _
  · intro n selects need
    exact noScopedHandlerOutsideDrain _ (fun i => (mutantNoDrain merge n i).2) (by intro _ _ h; cases h)
      (noRejectionWithoutDecision _ (fun _ => rfl)) need
  · intro n part action need
    apply noSenderAfterSettlingRequests
    · intro req
      change put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none req = none
      simp [put]
    · intro req recorded blank
      cases req with
      | grant id =>
        by_cases same : id = 3
        · subst id; cases blank
        · exact recorded (by change put (fun _ => none) 3 (some slot) id = none; simp [put, same])
      | work id => exact recorded rfl
      | terminal id => exact recorded rfl
      | parent k => exact recorded rfl
  · intro n ep active; cases active

#print axioms silentMutantTail

end Engine.V7.Proofs.R12b2.ArchitectSilence
