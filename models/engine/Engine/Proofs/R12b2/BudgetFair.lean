import Engine.Proofs.R12b2.RetainedHistory
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame

namespace Engine.V7.Proofs.R12b2.BudgetFair

open Engine.V6 Contracts TimedFleet FairContinuation RetainedHistory
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def architect : Attempt := ⟨key, .architect, .running⟩
private def worker (fault : Bool) : Attempt := ⟨key, .worker, if fault then .running else .ended⟩
private def variantRules (fault : Bool) : Rules := { fleet := budgetVariant fault }
private def base (fault : Bool) (merge : OpaqueMerge.State) : RuleRunner.State :=
  (budgetReceiptedPrefix fault merge).state 29

/-- Only elapsed time and metered work change after all other handlers have
served the open obligation. The running worker is not declared quiescent. -/
def view (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let s := base fault merge
  let now := s.fleet.now + n
  ⟨{ s with
    fleet := { s.fleet with now := now }
    native := { s.native with spent := NativeTiming.meters s.fleet s.native.spent now } },
    (budgetReceiptedPrefix fault merge).sender 29⟩

theorem attempts (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) :
    (world (view fault merge n).state).daemon.attempts id =
      if id = 3 then some architect else if id = 7 then some (worker fault) else none := by
  by_cases isArch : id = 3
  · subst id; cases fault <;> rfl
  by_cases isWorker : id = 7
  · subst id; cases fault <;> rfl
  let pendingArch : Attempt := { architect with phase := .pending }
  let pendingWork : Attempt := ⟨key, .worker, .pending⟩
  let a := put (put (fun _ => none) 3 (some pendingArch)) 3 (some architect)
  let w := put (put a 7 (some pendingWork)) 7 (some (worker true))
  cases fault
  · change put w 7 (some (worker false)) id = _
    simp [w, a, put, isArch, isWorker]
  · change w id = _
    simp [w, a, put, isArch, isWorker]

private theorem foundRoot (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) (x : Issue)
    (found : (world (view fault merge n).state).dispatch.issues i = some x) : i = 0 ∧ x = row := by
  by_cases same : i = 0
  · subst i
    cases fault <;> exact ⟨rfl, (Option.some.inj found).symm⟩
  · have blank : (world (view fault merge n).state).dispatch.issues i = none := by
      cases fault <;>
        change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row) i = none <;>
        simp [put, same]
    rw [blank] at found
    cases found

private theorem noPending (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) (ticket : StartClock) :
    ¬ (view fault merge n).state.fleet.pending id ticket := by
  intro pending
  have found := pending.2.2
  rw [attempts] at found
  split at found
  · have phase := congrArg Attempt.phase (Option.some.inj found)
    cases phase
  · split at found
    · have phase := congrArg Attempt.phase (Option.some.inj found)
      cases fault <;> cases phase
    · cases found

private theorem liveWorker (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) (k : EscalationKey)
    (running : (world (view fault merge n).state).daemon.attempts id = some ⟨k, .worker, .running⟩) :
    id = 7 ∧ k = key ∧ fault = true := by
  rw [attempts] at running
  split at running
  · cases running
  · split at running
    · rename_i same
      cases fault <;> cases running
      exact ⟨same, rfl, rfl⟩
    · cases running

private theorem onlyOpen (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) (d : OwedRecord)
    (found : (world (view fault merge n).state).dispatch.obligations id = some d)
    (unanswered : (world (view fault merge n).state).dispatch.decided id = none) : id = 10 ∧ d = owed := by
  by_cases ten : id = 10
  · subst id
    cases fault <;> exact ⟨rfl, (Option.some.inj found).symm⟩
  by_cases nine : id = 9
  · subst id; cases fault <;> cases unanswered
  have blank : (world (view fault merge n).state).dispatch.obligations id = none := by
    cases fault <;>
      change put (put (fun _ => none) 9 (some (⟨key, 0, 1⟩ : OwedRecord))) 10 (some owed) id = none <;>
      simp [put, ten, nine]
  rw [blank] at found
  cases found

private theorem attemptOffers (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    NativeAttemptOffersClosed (variantRules fault) (view fault merge n).state := by
  let s := (view fault merge n).state
  refine ⟨⟨noPending fault merge n, ?_⟩, ?_, ?_, ?_, ?_, ?_⟩
  · intro id _ move
    cases move; expose_names
    obtain ⟨rfl, _⟩ := onlyOpen fault merge n _ _ recorded openAct
    cases fault <;> cases once
  · intro id since _ move
    cases move; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
    obtain ⟨rfl, rfl, rfl⟩ := liveWorker fault merge n _ _ running
    have eq : (0 : Nat) = since := Option.some.inj clock
    subst since
    cases fresh
  · intro id _ move
    cases fault
    · cases move; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
      cases (liveWorker false merge n id _ running).2.2
    · cases move; exact (by assumption : False)
  · intro id attempt _ move
    cases move; expose_names
    obtain ⟨rfl, rfl⟩ := onlyOpen fault merge n _ _ duty openDuty
    cases fault <;> cases notRetained
  · intro id _ move
    cases move; expose_names
    obtain ⟨onRoot, rfl⟩ := foundRoot fault merge n _ _ current
    have keyEpoch : attempt.key.epoch = 0 := by
      have saved := found
      rw [attempts] at saved
      split at saved
      · cases saved; rfl
      · split at saved
        · cases saved; rfl
        · cases saved
    rcases older with oldRun | oldMode
    · rw [keyEpoch] at oldRun
      cases oldRun
    · obtain ⟨_, _, _, _, _, _, _, _, _, entitled⟩ := oldMode
      have noEpoch : (s.native.drain.ledger s.fleet attempt.key.issue).epoch = 0 := by
        rw [onRoot]; cases fault <;> rfl
      rw [noEpoch] at entitled
      cases entitled
  · intro id since _ _ move
    cases move; cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; expose_names
    obtain ⟨rfl, rfl, rfl⟩ := liveWorker fault merge n _ _ running
    have seq : since = 0 := by
      by_cases atStart : since = 0
      · exact atStart
      · have blank : s.native.workers.due (7, since) = none := by
          change put (fun _ => none) (7, 0) (some key) (7, since) = none
          simp [put, atStart]
        rw [blank] at emitted
        cases emitted
    subst since
    exact unconsumed 10 rfl

private theorem projectFleet (fault : Bool) {s t p event}
    (actual : Audit.MoveWith (budgetVariant fault) s p event t) : TimedFleet.Step s p event t := by
  cases fault
  · exact Audit.originalStep actual
  · cases actual <;> first | assumption | contradiction | cases ‹Audit.CloseEvidenceWith .ignoresSpentWorkerBudget _ _›

theorem noTimedLaunch (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) {event t}
    (actual : TimedFleet.Step (view fault merge n).state.fleet .daemon event t)
    (launch : FleetLaunch event) : False := by
  let s := (view fault merge n).state
  · cases event <;> try exact (show False from launch)
    case start k id =>
      cases actual; expose_names
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›; expose_names
      obtain ⟨h, sameRow⟩ := foundRoot fault merge n _ _ found
      subst x
      have same : k = key := current.trans (by
        rcases k with ⟨issue, epoch⟩
        cases h
        rfl)
      subst k
      exact unique ⟨3, architect, (by cases fault <;> rfl), rfl, rfl, Or.inl rfl⟩
    case worker k id =>
      cases actual
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›; expose_names
      obtain ⟨hit, _⟩ := foundRoot fault merge n _ _ found
      rw [hit] at committed
      have same : request = WorkCommit.workKey := by
        by_cases atWork : request = WorkCommit.workKey
        · exact atWork
        · have blank : (world s).dispatch.work 0 request = none := by
            cases fault <;>
              change put (fun _ => none) WorkCommit.workKey (some WorkCommit.workRequest) request = none <;>
              simp [put, atWork]
          rw [blank] at committed
          cases committed
      subst request
      have idSeven : id = 7 := by cases fault <;> cases committed <;> exact attemptId.symm
      rw [idSeven] at fresh
      cases fault <;> cases fresh

private theorem noLaunch (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) {event next}
    (move : RuleRunner.Step (variantRules fault) (view fault merge n).state .daemon (.fleet event) next)
    (launch : FleetLaunch event) : False := by
  obtain actual | rfl | ⟨_, rfl⟩ := bareFleetProjection rfl rfl
    (fun edge => Or.inl (projectFleet fault edge)) move
  · exact noTimedLaunch fault merge n actual launch
  · exact launch
  · exact launch

private theorem consecutiveMeters (f : TimedFleet.State) (spent : SessionId → Nat) (n : Nat) :
    NativeTiming.meters { f with now := f.now + n }
      (NativeTiming.meters f spent (f.now + n)) (f.now + n + 1) =
    NativeTiming.meters f spent (f.now + (n + 1)) := by
  funext id
  cases saved : f.fleet.engine.world.daemon.attempts id with
  | none => simp [NativeTiming.meters, saved]
  | some a =>
    obtain ⟨k, role, phase⟩ := a
    have cancel (x y : Nat) : x + y - x = y := by omega
    cases role <;> cases phase <;> simp only [NativeTiming.meters, saved] <;>
      first | rfl | (simp only [cancel]; exact Nat.add_assoc _ _ _)

private theorem clock (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep (variantRules fault) (view fault merge n).state (view fault merge n).sender
      .daemon (.fleet .tick) none (view fault merge (n + 1)).state (view fault merge (n + 1)).sender := by
  let s := (view fault merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have cfg : s.native.limits = some limits := by cases fault <;> rfl
  have normal : (variantRules fault).allowsNormal s.native := by cases fault <;> trivial
  have native : (variantRules fault).permitsNativeFleet s .tick f := by
    unfold RuleRunner.Rules.permitsNativeFleet; rw [cfg]; exact ⟨normal, trivial⟩
  have drain : (variantRules fault).permitsDrainFleet s .tick f := by
    unfold RuleRunner.Rules.permitsDrainFleet; rw [cfg]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have edge : RuleRunner.Step (variantRules fault) s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet s (.native (.tick _)) (by intro i h; cases fault <;> cases h)
      (by cases fault <;> rfl) trivial (Or.inl rfl) native drain
  have frame := clockNativeMeter s (s.fleet.now + 1) cfg (by cases fault <;> rfl)
  let b := base fault merge
  have meter : NativeTiming.meters s.fleet s.native.spent f.now = (view fault merge (n + 1)).state.native.spent :=
    consecutiveMeters b.fleet b.native.spent n
  change s.native.captureFleet s.fleet .tick f = _ at frame
  rw [frame, meter] at edge
  exact ⟨edge, rfl, by cases fault <;> exact Or.inr (Or.inl normal)⟩

private theorem noAuthoredOpen (fault : Bool) (merge : OpaqueMerge.State) (n id : Nat) (d : AuthoredDecision)
    (authored : (world (view fault merge n).state).agents.decisions id = some d)
    (blank : (world (view fault merge n).state).dispatch.decided id = none) : False := by
  by_cases nine : id = 9
  · subst id; cases fault <;> cases blank
  · let decision : AuthoredDecision := ⟨0, 3, key, 0, WorkCommit.workKey, WorkCommit.workRequest⟩
    cases fault <;>
      change put (fun _ => none) 9 (some decision) id = some d at authored <;>
      simp [put, nine] at authored

private theorem noIdleAtNudge (merge : OpaqueMerge.State) (k : EscalationKey) :
    ¬ NativeChoice.idleScope ((retentionCutPrefix merge).state 21).fleet k := by
  intro idle
  obtain ⟨x, found, same, _⟩ := idle.1
  have atRoot := foundRoot false merge 0 k.issue x (show _ from found)
  obtain ⟨onRoot, rfl⟩ := atRoot
  have keyEq : k = key := same.trans (by rcases k; cases onRoot; rfl)
  subst k
  exact idle.2.2.2.2 (.work 10) ⟨owed, rfl, rfl, rfl⟩

private theorem noChoice (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (view fault merge n).state.native.choice.candidate k since := by
  let prior := (retentionCutPrefix merge).state 20
  let nudged := (retentionCutPrefix merge).state 21
  have capture : (view fault merge n).state.native.choice = prior.native.choice.capture prior.fleet nudged.fleet := by
    cases fault <;> rfl
  rw [capture]
  rintro (⟨_, idle⟩ | ⟨⟨idle, _⟩, _⟩) <;> exact noIdleAtNudge merge k idle

private theorem noProcessPause (fault : Bool) (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (view fault merge n).state
    let ledger := s.native.drain.ledger s.fleet i
    ledger.process ≠ .crashed ∧ ∀ old target, ledger.phase ≠ .draining old target := by
  dsimp only
  have blank : (view fault merge n).state.native.drain.control i = none := by cases fault <;> rfl
  unfold NativeDrain.State.ledger
  rw [blank]
  generalize (NativeDrain.world (view fault merge n).state.fleet).dispatch.issues i = current
  cases current <;>
    exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem tables (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    NoQueuedNativeWork (view fault merge n).state True := by
  let s := (view fault merge n).state
  let slot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, noChoice fault merge n,
    fun i => (noProcessPause fault merge n i).1, ?_⟩
  · constructor
    case attemptsEnded => trivial
    case noWorkOffer =>
      intro duty available
      cases duty with
      | deliver id =>
        obtain ⟨_, _, authored, _⟩ := available
        cases fault <;> cases authored
      | commit id decision =>
        obtain ⟨_, _, _, _, _, _, authored, _, blank, _⟩ := available
        exact noAuthoredOpen fault merge n _ _ authored blank
    case noCandidate =>
      intro i x _ offer
      obtain ⟨rfl, _⟩ := foundRoot fault merge n i x offer.1.1
      exact offer.2.2 slot (by cases fault <;> exact List.mem_cons_self ..) rfl
    case noOverdue => intro k since absent; cases fault <;> cases absent
    case pendingSettled => intro k d absent; cases fault <;> cases absent
    case noFailedChild =>
      intro k _ _ parent
      have blank : (world s).dispatch.parents k.child.issue = none := by
        cases fault <;> change put (fun _ => none) 0 none k.child.issue = none <;> simp [put]
      cases blank.symm.trans parent.1
    case noRelease =>
      intro res present
      have same : res = slot := by cases fault <;> exact List.eq_of_mem_singleton present
      subst res
      rintro (⟨why, refusal⟩ | ⟨x, found, invalid⟩)
      · cases fault <;> cases refusal
      · obtain ⟨_, rfl⟩ := foundRoot fault merge n 0 x found
        rcases invalid with stale | done | backlog | icebox | triage
        · exact stale rfl
        · cases done
        · cases backlog
        · cases icebox
        · cases triage
    case grantsSettled =>
      intro id req sent blank
      by_cases same : id = 3
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 3 (some slot) id = some req at sent <;> simp [put, same] at sent
    case workSettled =>
      intro id req sent blank
      by_cases same : id = 11
      · subst id; cases fault <;> cases blank
      · cases fault <;>
          change put (fun _ => none) 11 (some WorkCommit.queuedDuty) id = some req at sent <;> simp [put, same] at sent
    case terminalSettled => intro id r sent; cases fault <;> cases sent
    all_goals first
      | (unfold EmptyDialogue; cases fault <;> intro _ <;> rfl)
      | (cases fault <;> intros <;> rfl)
  all_goals cases fault <;> first | (intros; rfl) | (intro h; cases h)

theorem quietFleetFrame (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) :
    NoQueuedFleetWork (view fault merge n).state.fleet True :=
  (tables fault merge n).toNoQueuedFleetWork

private theorem noDuty (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (duty : NativeDuties.Duty) (id : Nat) :
    ¬ DutyOffer (variantRules fault) (view fault merge n) duty id := by
  rintro ⟨⟨_, _, _, delivered, _⟩, _⟩
  obtain ⟨_, _, _, openDuty, _, current, fresh, _, rfl, _⟩ := delivered.deliveryExactly
  have saved := current.2
  rw [NativeDuties.deliver_current] at saved
  rw [attempts] at saved
  have same : id = 3 := by
    split at saved
    · assumption
    · split at saved
      · cases fault <;> cases saved
      · cases saved
  subst id
  cases duty with
  | work id =>
    obtain ⟨d, found, _, blank⟩ := openDuty
    obtain ⟨rfl, _⟩ := onlyOpen fault merge n _ _ found blank
    have prior := fresh.1
    cases fault <;> cases prior
  | refusal id =>
    obtain ⟨_, found, _, _⟩ := openDuty
    cases fault <;> cases found
  | parent k =>
    obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := openDuty
    cases fault <;> cases found

theorem budgetTail (fault : Bool) (merge : OpaqueMerge.State) :
    SettledCuts (variantRules fault) (view fault merge) := by
  refine ⟨clock fault merge, (fun n => by cases fault <;> exact Nat.lt_succ_self _), ?_, ?_, ?_,
    noDuty fault merge, ?_⟩
  · intro n part selects need
    have profile : SettledProfile (variantRules fault) := by
      cases fault <;> refine ⟨?_, rfl, rfl⟩ <;> repeat first | exact Or.inl rfl | apply Or.inr
    exact noNeededNativeWithAttemptFrame profile _ (tables fault merge n) (attemptOffers fault merge n)
      (fun edge => Or.inl (projectFleet fault edge)) (noLaunch fault merge n)
      (by intro id; cases fault <;> rfl) need _
  · intro n selects need
    exact noScopedHandlerOutsideDrain _
      (fun i => (noProcessPause fault merge n i).2)
      (by intro old target h; cases fault <;> cases h)
      (fun id d h => noAuthoredOpen fault merge n id d h.2.1 h.2.2.1) need
  · intro n part action need
    apply noSenderAfterSettlingNonWorkRequests
    · intro req
      cases fault <;>
        change put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none req = none <;>
        simp [put]
    · intro req nonWork recorded blank
      cases req with
      | work id => exact nonWork id rfl
      | grant id =>
        by_cases atGrant : id = 3
        · subst id; cases fault <;> cases blank
        · exact recorded (by
            cases fault <;> change put (fun _ => none) 3
              (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none <;> simp [put, atGrant])
      | terminal id => exact recorded (by cases fault <;> rfl)
      | parent k => exact recorded (by cases fault <;> rfl)
  · intro n ep
    cases fault <;> intro active <;> cases active

#print axioms budgetTail

#print axioms attemptOffers
#print axioms clock

end Engine.V7.Proofs.R12b2.BudgetFair
