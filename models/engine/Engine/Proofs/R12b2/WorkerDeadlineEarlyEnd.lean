import Engine.Proofs.R12b2.RetainedHistory
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.Proofs.R12b2.WorkInputs
import Engine.Proofs.R12b2.WorkerDeadlineStatement
import Engine.Proofs.R12b2.WorkerMeter
import Engine.Proofs.R12a.AttemptIdentity

namespace Engine.V7.Proofs.R12b2.WorkerDeadlineEarlyEnd

open Engine.V6 Contracts TimedFleet FairContinuation RetainedHistory
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def ask : PersonAsk := ⟨key, 4, .workDecision 9⟩
private def stamp : OpaqueModeDrain.Effect := ⟨30, .personAsk, .a2, 0⟩
private def author : TimedFleet.Event := .base (.engine (.engine (.authorAsk 30 3)))
private def commit : TimedFleet.Event := .base (.engine (.engine (.commitAsk 30)))
private def declare : TimedFleet.Event := .base (.engine (.engine (.declarePersonWait 0 30 3)))
private def accept : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait 0)))
private def naturalEnd : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 7)))

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { s.fleet.fleet with engine := { s.fleet.fleet.engine with world := w } } }

private def meter (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := (configuredWorkerPrefix merge).state 16
  capture s .tick { s.fleet with now := s.fleet.now + 1 }

private theorem meterStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original ((configuredWorkerPrefix merge).state 16) .daemon (.fleet .tick) (meter merge) := by
  let s := (configuredWorkerPrefix merge).state 16
  let t := (meter merge).fleet
  have drain : Original.permitsDrainFleet s .tick t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  exact .fleet s (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def workerEnds (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := meter merge
  capture s naturalEnd (NativeWorker.endAttempt s.fleet 7 key)

private theorem ends (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (meter merge) .daemon (.fleet naturalEnd) (workerEnds merge) := by
  let s := meter merge
  let t := (workerEnds merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon naturalEnd t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.endAttempt _ 7 ⟨key, .worker, .running⟩ rfl (by decide)) rfl) trivial trivial) trivial
      ⟨⟨key, .worker, .running⟩, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s naturalEnd t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def authorCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerEnds merge
  let w := world s
  capture s author (withWorld s { w with agents := { w.agents with
    personAskIntents := put w.agents.personAskIntents 30 (some ask) } })

private theorem authors (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerEnds merge) .agent (.fleet author) (authorCut merge) := by
  let s := workerEnds merge
  let t := (authorCut merge).fleet
  have actual : TimedFleet.Step s.fleet .agent author t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorAsk _ 30 0 3 ask row rfl rfl rfl rfl ⟨rfl, rfl⟩
        (show 0 ∈ [0] from List.mem_cons_self ..)) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s author t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect written
      cases kind <;> try cases written
      change (if decide (30 = id ∧ (none : Option PersonAsk) = none) &&
          (put (fun _ => none) 30 (some ask) id).any (fun a => decide (a.key.issue = i))
        then _ else none) = some effect at written
      by_cases atId : id = 30
      · subst id
        by_cases root : i = 0
        · subst i
          have same : stamp = effect := Option.some.inj written
          subst effect
          exact ⟨rfl, rfl, row, rfl, (by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩
        · have notHere : (put (fun _ => none) 30 (some ask) 30).any
              (fun a => decide (a.key.issue = i)) = false := by
            change decide ((0 : IssueId) = i) = false
            exact decide_eq_false (Ne.symm root)
          rw [notHere] at written
          cases written
      · have apart : decide (30 = id ∧ (none : Option PersonAsk) = none) = false :=
          decide_eq_false (fun h => atId h.1.symm)
        rw [apart] at written
        cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, ⟨ask, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      ⟨rfl, rfl⟩, Or.inl ⟨⟨_, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩⟩ drain

private def commitCut (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authorCut merge
  let w := world s
  capture s commit (withWorld s { w with dispatch := { w.dispatch with
    personAsks := put w.dispatch.personAsks 30 (some ask) } })

private theorem commits (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (authorCut merge) .dispatch (.fleet commit) (commitCut merge) := by
  let s := authorCut merge
  let t := (commitCut merge).fleet
  have actual : TimedFleet.Step s.fleet .dispatch commit t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.commitAsk _ 30 ask row rfl rfl rfl rfl) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s commit t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro i ⟨kind, id⟩ written
      cases kind <;> try cases written
      change (decide (30 = id) && decide ((none : Option PersonAsk) = none) &&
        (put (fun _ => none) 30 (some ask) id).any (fun a => decide (a.key.issue = i))) = true at written
      have same : id = 30 := by
        by_cases atId : id = 30
        · exact atId
        · have apart : (30 : Nat) ≠ id := Ne.symm atId
          rw [decide_eq_false apart] at written
          cases written
      subst id
      have root : i = 0 := by
        change decide ((0 : IssueId) = i) = true at written
        exact (of_decide_eq_true written).symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro saved hit
      have eq : stamp = saved := Option.some.inj hit
      subst saved
      exact ⟨row, rfl, Or.inl ⟨(by decide : OpaqueModeDrain.Process.running ≠ .crashed), rfl, rfl, rfl, rfl⟩,
        rfl, rfl, trivial⟩
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def declared (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := commitCut merge
  let w := world s
  capture s declare (withWorld s { w with agents := { w.agents with
    personWaitIntents := put w.agents.personWaitIntents 0 (some 30) } })

private theorem declares (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (commitCut merge) .agent (.fleet declare) (declared merge) := by
  let s := commitCut merge
  let t := (declared merge).fleet
  have actual : TimedFleet.Step s.fleet .agent declare t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.declarePersonWait _ 30 0 3 ask row rfl rfl rfl rfl ⟨rfl, rfl⟩
        (show 0 ∈ [0] from List.mem_cons_self ..)) rfl)
        trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s declare t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, ⟨ask, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ⟨rfl, rfl⟩,
      Or.inl ⟨⟨_, rfl, rfl, rfl, rfl, rfl⟩, rfl⟩⟩⟩ drain

private def waiting (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := declared merge
  let w := world s
  capture s accept (withWorld s { w with daemon := { w.daemon with
    personWaits := put w.daemon.personWaits 0 (some 30) } })

private theorem accepts (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (declared merge) .daemon (.fleet accept) (waiting merge) := by
  let s := declared merge
  let t := (waiting merge).fleet
  have actual : TimedFleet.Step s.fleet .daemon accept t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.acceptPersonWait _ 0 30 rfl rfl) rfl)
      trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet s accept t := by
    refine ⟨fun _ x h => ⟨x, h, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  exact .fleet s (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, ⟨30, ask, rfl, rfl, rfl, rfl, ⟨row, rfl, rfl, Or.inl rfl⟩,
      ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩⟩⟩ drain

/-- The due marker and exact source have not yet been emitted when the
worker ends. An independent unanswered person wait can then keep the same
live issue and admitted architect without opening another choice. -/
def earlyEndWaitPrefix (merge : OpaqueMerge.State) : Prefix Original 22 :=
  let p16 := configuredWorkerPrefix merge
  let p17 := appendNative p16 .daemon (.fleet .tick) (meter merge) (meterStep merge) (Or.inr (Or.inl trivial))
  let p18 := appendNative p17 .daemon (.fleet naturalEnd) (workerEnds merge) (ends merge) (Or.inr (Or.inl trivial))
  let p19 := appendNative p18 .agent (.fleet author) (authorCut merge) (authors merge) (Or.inr (Or.inl trivial))
  let p20 := appendNative p19 .dispatch (.fleet commit) (commitCut merge) (commits merge) (Or.inr (Or.inl trivial))
  let p21 := appendNative p20 .agent (.fleet declare) (declared merge) (declares merge) (Or.inr (Or.inl trivial))
  appendNative p21 .daemon (.fleet accept) (waiting merge) (accepts merge) (Or.inr (Or.inl trivial))

theorem earlyEndWaitObservations (merge : OpaqueMerge.State) :
    let p := earlyEndWaitPrefix merge
    (world (p.state 17)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
    (world (p.state 17)).daemon.clocks 7 = some 0 ∧
    limits.worker 0 ≤ (p.state 17).fleet.now ∧
    (p.state 17).native.spent 7 < limits.workerBudget 0 ∧
    (p.state 18).native.workers.exhausted 7 = none ∧
    (p.state 22).native.workers.due (7, 0) = none ∧
    (world (p.state 22)).openPersonWait key :=
  ⟨rfl, rfl, Nat.le_refl 1, (by decide : 1 < 4), rfl, rfl, ⟨30, ask, rfl, rfl, rfl, rfl⟩⟩

private def receipted (merge : OpaqueMerge.State) : Prefix Original 25 :=
  WorkStop.appendReceipt .original (earlyEndWaitPrefix merge) (.grant 3) (.grant (.committed ⟨0, 2⟩))
    (by intro id h; cases h) (by intro h; cases h) rfl rfl rfl rfl rfl

private def view (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := receipted merge
  let s := p.state 25
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 25⟩

private def architect : Attempt := ⟨key, .architect, .running⟩
private def worker : Attempt := ⟨key, .worker, .ended⟩

private theorem attempts (merge : OpaqueMerge.State) (n id : Nat) :
    (world (view merge n).state).daemon.attempts id =
      if id = 3 then some architect else if id = 7 then some worker else none := by
  by_cases three : id = 3
  · subst id; rfl
  by_cases seven : id = 7
  · subst id; rfl
  let a := put (put (fun _ => none) 3 (some { architect with phase := .pending })) 3 (some architect)
  let w := put (put a 7 (some { worker with phase := .pending })) 7 (some { worker with phase := .running })
  change put w 7 (some worker) id = _
  simp [put, w, a, three, seven]

private theorem noLiveWorker (merge : OpaqueMerge.State) (n id : Nat) (k : EscalationKey)
    (running : (world (view merge n).state).daemon.attempts id = some ⟨k, .worker, .running⟩) : False := by
  rw [attempts] at running
  split at running
  · cases running
  · split at running <;> cases running

private theorem soleIssue (merge : OpaqueMerge.State) (n i : Nat) (x : Issue)
    (found : (world (view merge n).state).dispatch.issues i = some x) : i = 0 ∧ x = row := by
  by_cases root : i = 0
  · subst i; exact ⟨rfl, (Option.some.inj found).symm⟩
  change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row) i =
    some x at found
  simp [put, root] at found

private theorem noOpenWork (merge : OpaqueMerge.State) (n id : Nat) (d : OwedRecord)
    (found : (world (view merge n).state).dispatch.obligations id = some d)
    (undecided : (world (view merge n).state).dispatch.decided id = none) : False := by
  by_cases nine : id = 9
  · subst id; cases undecided
  change put (fun _ => none) 9 (some (⟨key, 0, 1⟩ : OwedRecord)) id = some d at found
  simp [put, nine] at found

private theorem dialogueClosed (merge : OpaqueMerge.State) (n : Nat) : FleetDialogueClosed (view merge n).state.fleet := by
  constructor
  · intro _ _ _
    rfl
  · intro id asked found blank
    by_cases hit : id = 30
    · subst id; cases blank
    · change put (fun _ => none) 30 (some ask) id = some asked at found
      simp [put, hit] at found

private theorem attemptOffers (merge : OpaqueMerge.State) (n : Nat) : NativeAttemptOffersClosed Original (view merge n).state := by
  let s := (view merge n).state
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_⟩
  · intro id _ pending
    have found := pending.2.2
    rw [attempts] at found
    split at found
    · cases congrArg Attempt.phase (Option.some.inj found)
    · split at found
      · cases congrArg Attempt.phase (Option.some.inj found)
      · cases found
  · intro _ _ move
    cases move; expose_names
    exact noOpenWork merge n _ _ recorded openAct
  · intro id _ _ move
    cases move; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
    exact noLiveWorker merge n id _ running
  · intro id _ move
    cases move; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
    exact noLiveWorker merge n id _ running
  · intro _ _ _ move
    cases move; expose_names
    exact noOpenWork merge n _ _ duty openDuty
  · intro id _ move
    cases move; expose_names
    have same : attempt.key = key := by
      rw [attempts] at found
      split at found
      · cases found; rfl
      · split at found
        · cases found; rfl
        · cases found
    obtain ⟨_, actualRow⟩ := soleIssue merge n _ _ current
    cases actualRow
    rcases older with oldRun | oldMode
    · rw [same] at oldRun
      cases oldRun
    · obtain ⟨_, _, _, _, _, _, _, _, _, epoch⟩ := oldMode
      rw [same] at epoch
      change _ < 0 at epoch
      omega
  · intro id _ _ _ move
    cases move; cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; expose_names
    exact noLiveWorker merge n id _ running

private theorem noChoice (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (view merge n).state.native.choice.candidate k since := by
  let s := declared merge
  let t := waiting merge
  change ¬ (s.native.choice.capture s.fleet t.fleet).candidate k since
  rintro (⟨_, idle⟩ | ⟨⟨idle, _⟩, _⟩) <;>
    obtain ⟨x, found, same, _⟩ := idle.1
  all_goals
    obtain ⟨issue, rfl⟩ := soleIssue merge n k.issue x found
    have keyEq : k = key := same.trans (by rcases k; cases issue; rfl)
    subst k
    exact idle.2.2.1 30 ask rfl rfl rfl

private theorem noDrain (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (view merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  unfold NativeDrain.State.ledger
  have noControl : (view merge n).state.native.drain.control i = none := rfl
  rw [noControl]
  generalize (NativeDrain.world (view merge n).state.fleet).dispatch.issues i = current
  cases current <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private def slot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private theorem tables (merge : OpaqueMerge.State) (n : Nat) :
    NoQueuedNativeWork (view merge n).state True (True, True) := by
  let s := (view merge n).state
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, noChoice merge n, fun i => (noDrain merge n i).1, ?_⟩
  · constructor
    case noWorkOffer =>
      intro duty offer
      cases duty with
      | deliver id => obtain ⟨_, _, authored, _⟩ := offer; cases authored
      | commit id d =>
        obtain ⟨_, _, _, recorded, _, _, _, _, blank, _⟩ := offer
        exact noOpenWork merge n _ _ recorded blank
    case noCandidate =>
      intro i x _ offer
      obtain ⟨rfl, _⟩ := soleIssue merge n i x offer.1.1
      exact offer.2.2 slot (List.mem_cons_self ..) rfl
    case noOverdue => intro _ _ found; cases found
    case pendingSettled => intro _ _ found; cases found
    case noFailedChild =>
      intro k _ _ parent
      have noParent : (world s).dispatch.parents k.child.issue = none := by
        change put (fun _ => none) 0 none k.child.issue = none; simp [put]
      cases noParent.symm.trans parent.1
    case noRelease =>
      intro res present
      have same : res = slot := List.eq_of_mem_singleton present
      subst res
      rintro (⟨why, refusal⟩ | ⟨x, found, invalid⟩)
      · cases refusal
      · obtain ⟨_, rfl⟩ := soleIssue merge n 0 x found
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
      · change put (fun _ => none) 3 (some slot) id = some req at sent
        simp [put, same] at sent
    case workSettled =>
      intro id req sent blank
      by_cases same : id = 11
      · subst id; cases blank
      · change put (fun _ => none) 11 (some WorkCommit.queuedDuty) id = some req at sent
        simp [put, same] at sent
    case terminalSettled => intro _ _ sent; cases sent
    all_goals first | trivial | (intros; rfl)
  all_goals first | (intros; rfl) | (intro h; cases h)

private theorem noLaunch (merge : OpaqueMerge.State) (n : Nat) {event next}
    (move : RuleRunner.Step Original (view merge n).state .daemon (.fleet event) next)
    (launch : FleetLaunch event) : False := by
  let s := (view merge n).state
  obtain actual | rfl | ⟨_, rfl⟩ := bareFleetProjection rfl rfl
    (fun edge => Or.inl (Audit.originalStep edge)) move
  · generalize next.fleet = t at actual
    cases event <;> try exact (show False from launch)
    case start k id =>
      cases actual; expose_names
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›; expose_names
      obtain ⟨root, actualRow⟩ := soleIssue merge n _ _ found
      cases actualRow
      have same : k = key := current.trans (by rcases k; cases root; rfl)
      subst k
      exact unique ⟨3, architect, rfl, rfl, rfl, Or.inl rfl⟩
    case worker k id =>
      cases actual
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›; expose_names
      obtain ⟨root, _⟩ := soleIssue merge n _ _ found
      rw [root] at committed
      have same : request = WorkCommit.workKey := by
        by_cases hit : request = WorkCommit.workKey
        · exact hit
        · change put (fun _ => none) WorkCommit.workKey (some WorkCommit.workRequest) request =
            some _ at committed
          simp [put, hit] at committed
      subst request
      have atSeven : id = 7 := by cases committed; exact attemptId.symm
      rw [atSeven] at fresh
      cases fresh
  · exact launch
  · exact launch

private theorem tick (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep Original (view merge n).state (view merge n).sender
      .daemon (.fleet .tick) none (view merge (n + 1)).state (view merge (n + 1)).sender := by
  let s := (view merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have drain : Original.permitsDrainFleet s .tick f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  have edge : RuleRunner.Step Original s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet _ (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain
  rw [show s.native.captureFleet s.fleet .tick f = s.native from
    clockNativeFrame s _ rfl rfl (noLiveWorker merge n)] at edge
  exact ⟨edge, rfl, Or.inr (Or.inl trivial)⟩

private theorem noDuty (merge : OpaqueMerge.State) (n : Nat) (duty : NativeDuties.Duty) (id : Nat) :
    ¬ DutyOffer Original (view merge n) duty id := by
  rintro ⟨⟨_, _, _, delivered, _⟩, _⟩
  obtain ⟨_, _, _, openDuty, _, _, _, _, _, _⟩ := delivered.deliveryExactly
  cases duty with
  | work owed => obtain ⟨d, found, _, blank⟩ := openDuty; exact noOpenWork merge n owed d found blank
  | refusal _ => obtain ⟨_, found, _, _⟩ := openDuty; cases found
  | parent _ => obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := openDuty; cases found

private theorem settledWait (merge : OpaqueMerge.State) : SettledCuts Original (view merge) := by
  refine ⟨tick merge, (fun n => Nat.lt_succ_self _), ?_, ?_, ?_, noDuty merge, ?_⟩
  · intro n _ _ need
    exact noNeededNativeWithOfferFrame ⟨Or.inl rfl, rfl, rfl⟩ _ (tables merge n) (attemptOffers merge n)
      (dialogueClosed merge n) (fun edge => Or.inl (Audit.originalStep edge)) (noLaunch merge n) (fun _ => rfl) need _
  · intro n _ need
    refine noScopedHandlerOutsideDrain _ (fun i => (noDrain merge n i).2) (by intro _ _ h; cases h) ?_ need
    intro id _ h
    obtain ⟨d, _, found, _⟩ := h.1
    exact noOpenWork merge n id d found h.2.2.1
  · intro n _ _ _
    apply noSenderAfterSettlingNonWorkRequests
    · intro req
      change put (put (fun _ => none) (.grant 3) (some ())) (.grant 3) none req = none
      simp [put]
    · intro req nonWork sent blank
      cases req with
      | grant id =>
        by_cases hit : id = 3
        · subst id; cases blank
        · exact sent (by change put (fun _ => none) 3 (some slot) id = none; simp [put, hit])
      | terminal _ => exact sent rfl
      | parent _ => exact sent rfl
      | work id => exact nonWork id rfl
  · intro _ _ paused; cases paused

private def grant : RuleRunner.RequestRef := .grant 3
private def event (n : Nat) : RuleRunner.Event :=
  if n < 16 then WorkTail.workEvent .heartbeat false n else
    match n with
    | 17 => .fleet naturalEnd
    | 18 => .fleet author
    | 19 => .fleet commit
    | 20 => .fleet declare
    | 21 => .fleet accept
    | 22 => .sender (.offer grant)
    | 23 => .sender (.arrive grant)
    | 24 => .sender (.receive grant)
    | _ => .fleet .tick

private def owner (n : Nat) : Part :=
  if n < 16 then WorkTail.workOwner .heartbeat n else
    match n with
    | 18 | 20 => .agent
    | 19 | 22 => .dispatch
    | _ => .daemon

private def senderEvent : Nat → Option RuleRunner.SenderAction
  | 22 => some (.offer grant)
  | 23 => some (.arrive grant)
  | 24 => some (.receive grant)
  | _ => none

private def arrivals (n : Nat) : Option Input :=
  if n < 16 then (WorkTail.workScript .heartbeat).at n else
    match n with
    | 18 => some (.agent author)
    | 20 => some (.agent declare)
    | 23 => some (.senderAccepted grant)
    | _ => none

private def script : InputTrace := sampleScript arrivals (fun _ => true) limits

local macro "split_wait_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem fitted {merge : OpaqueMerge.State} (r : Runner Original)
    (states : ∀ n ≤ 25, r.state n = (receipted merge).state n)
    (events : ∀ n, r.event n = event n) (owners : ∀ n, r.owner n = owner n)
    (senders : ∀ n, r.senderEvent n = senderEvent n) : CausalInputs r script := by
  have config : (r.state 0).native.limits = some limits := by rw [states 0 (by decide)]; rfl
  have started : StartSent r 5 3 key := by
    unfold StartSent Seen; rw [events, states 6 (by decide)]
    exact ⟨rfl, rfl, rfl⟩
  have workerStarted : StartSent r 13 7 key := by
    unfold StartSent Seen; rw [events, states 14 (by decide)]
    exact ⟨rfl, rfl, rfl⟩
  have reply : RuleRunner.DurableReply (r.state 4) grant ≠ none := by
    rw [states 4 (by decide)]; intro h; cases h
  refine ⟨⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, config⟩, ?_, ?_, ?_⟩
  · constructor
    · intro n entry found; rw [events] at found
      split_wait_sample n <;> cases found <;> rfl
    · intro n entry typed found; rw [events]
      split_wait_sample n <;> cases found <;> first | rfl | cases typed
  · intro n id; rw [events]
    split_wait_sample n <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n stop; rw [events]
    split_wait_sample n <;> constructor <;> intro h <;> cases h
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_wait_sample n <;> cases seen <;>
      first | exact ⟨6, by decide, rfl⟩ | exact ⟨14, by decide, rfl⟩
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_wait_sample n <;> cases seen
  · intro n ep seen; unfold Seen at seen; rw [events] at seen
    split_wait_sample n <;> cases seen
  · intro n ep; rw [events]
    split_wait_sample n <;> constructor <;> intro h <;> cases h
  · intro n id lost; rw [events] at lost
    split_wait_sample n <;> cases lost
  · intro n disconnected; rw [events] at disconnected
    split_wait_sample n <;> cases disconnected
  · intro n e sent who label; rw [senders] at sent; rw [owners] at who; rw [events] at label
    split_wait_sample n <;> try cases sent <;> try cases who <;> cases label <;> rfl
  · intro n req arrival; rw [senders] at arrival
    split_wait_sample n <;> cases arrival <;> rfl
  · intro n req lost; rw [senders] at lost; split_wait_sample n <;> cases lost
  · intro n req silent; rw [senders] at silent; split_wait_sample n <;> cases silent
  · intro n e controller _; rw [owners] at controller; split_wait_sample n <;> cases controller
  · intro n e dispatch seen command; unfold Seen at seen; rw [owners] at dispatch; rw [events] at seen
    split_wait_sample n <;> try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound; rw [events] at inbound
    split_wait_sample n <;> cases inbound <;>
      first | exact ⟨5, by decide, _, started⟩ | exact ⟨13, by decide, _, workerStarted⟩
  · intro n stop inbound; rw [events] at inbound; split_wait_sample n <;> cases inbound
  · intro n req arrived; split_wait_sample n <;> cases arrived
    exact ⟨4, by decide, reply⟩

private structure Witness (merge : OpaqueMerge.State) where
  run : Runner Original
  boot : Boots run
  inputs : CausalInputs run script
  fair : Temporal run
  states : ∀ n ≤ 25, run.state n = (receipted merge).state n
  events : ∀ n, run.event n = event n
  owners : ∀ n, run.owner n = owner n
  tail : ∀ n, run.state (25 + n) = (view merge n).state

private theorem witness (merge : OpaqueMerge.State) : Nonempty (Witness merge) := by
  let p := receipted merge
  have frame : p.ReleaseCarry := by
    intro n early _ active _
    split_wait_sample n <;> first | omega | cases active
  obtain ⟨r, _, fair, _, _, _, states, cut, tail, final⟩ := joinSettledPair p p
    (settledWait merge) (settledWait merge) ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ frame frame
  have labels (n : Nat) : r.event n = event n ∧ r.owner n = owner n ∧ r.senderEvent n = senderEvent n := by
    by_cases early : n < 25
    · have before := cut n early
      have localLabels : p.event n = event n ∧ p.owner n = owner n ∧ p.senderEvent n = senderEvent n := by
        split_wait_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
      exact ⟨before.1.trans localLabels.1, before.2.2.1.trans localLabels.2.1,
        before.2.2.2.2.1.trans localLabels.2.2⟩
    · have idx : n = 25 + (n - 25) := by omega
      have quiet : event n = .fleet .tick ∧ owner n = .daemon ∧ senderEvent n = none := by
        split_wait_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2]
      have after := tail (n - 25)
      simpa only [← idx] using And.intro after.1 (And.intro after.2.2.1 after.2.2.2.2.1)
  have boot : Boots r := by
    unfold Boots; rw [(states 0 (by decide)).1]
    exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h),
      (states 0 (by decide)).2.2.1.trans rfl, rfl⟩
  exact ⟨⟨r, boot, fitted r (fun n le => (states n le).1) (fun n => (labels n).1)
    (fun n => (labels n).2.1) (fun n => (labels n).2.2),
    fair, fun n le => (states n le).1, fun n => (labels n).1, fun n => (labels n).2.1, fun n => (final n).1⟩⟩

private theorem Witness.atState {merge : OpaqueMerge.State} (w : Witness merge)
    (n : Nat) (late : 25 ≤ n) : w.run.state n = (view merge (n - 25)).state := by
  have idx : 25 + (n - 25) = n := by omega
  simpa only [idx] using w.tail (n - 25)

private theorem noFuture {merge : OpaqueMerge.State} (w : Witness merge) (n : Nat) (late : 17 ≤ n) :
    (world (w.run.state n)).daemon.clocks 7 = some 0 ∧
    (world (w.run.state n)).dispatch.issues 0 = some row ∧
    (w.run.state n).native.workers.exhausted 7 = none := by
  by_cases early : n < 25
  · rw [w.states n (Nat.le_of_lt early)]
    split_wait_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
  · rw [w.atState n (by omega)]
    exact ⟨rfl, rfl, rfl⟩

private theorem noSourceEver {merge : OpaqueMerge.State} (w : Witness merge) (n owed : Nat) :
    (project w.run script).sourceCommit n ≠ some (.session 7 0, key, owed) := by
  classical
  have fallback (source : Option (SourceId × EscalationKey × Nat)) :
      source = (if h : ∃ x : SourceId × EscalationKey × Nat, ∃ report,
        x.1 = .report report ∧ ActualReport w.run n report x.2.1 x.2.2
        then some (Classical.choose h) else none) → source ≠ some (.session 7 0, key, owed) := by
    rintro rfl selected
    split at selected
    · rename_i existsReport
      obtain ⟨report, names, _⟩ := Classical.choose_spec existsReport
      have first := congrArg Prod.fst (Option.some.inj selected)
      rw [first] at names
      cases names
    · cases selected
  apply fallback
  simp only [project, w.events]
  split_wait_sample n <;> rfl

/-- Unlike the prior-source trace, this worker has never opened the exact
window's duty. Its ordinary departure below budget leaves no future arm. -/
private theorem Witness.refutesSourceTiming {merge : OpaqueMerge.State} (w : Witness merge) :
    ¬ RevisedWorkerDeadline w.run (project w.run script) := by
  intro revised
  have atDue := w.states 17 (by decide)
  have live : (world (w.run.state 17)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by rw [atDue]; rfl
  have clock : (world (w.run.state 17)).daemon.clocks 7 = some 0 := by rw [atDue]; rfl
  have due : 0 + (project w.run script).workerLimit key.issue ≤ (timed (w.run.state 17)).now := by
    change 0 + w.run.limits.worker 0 ≤ (timed (w.run.state 17)).now
    unfold Runner.limits
    rw [w.states 0 (by decide), atDue]
    exact Nat.le_refl 1
  obtain ⟨m, late, activity | replaced | exhausted⟩ | ⟨m, owed, source, _⟩ :=
    revised.1 17 7 key 0 live clock due
  · exact activity.1 ((noFuture w m late).1.trans (noFuture w (m + 1) (by omega)).1.symm)
  · obtain ⟨x, found, changed⟩ := replaced
    change (world (w.run.state m)).dispatch.issues 0 = some x at found
    have eq : row = x := Option.some.inj ((noFuture w m late).2.1.symm.trans found)
    subst x
    rcases changed with closed | ⟨stop, stored, _⟩ | newer
    · cases closed
    · cases stored
    · exact newer rfl
  · obtain ⟨_, _, written, _, _⟩ := exhausted
    rw [(noFuture w (m + 1) (by omega)).2.2] at written
    cases written
  · exact noSourceEver w m owed source

theorem earlyEndRefutesRevisedWorkerDeadline (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r script ∧ Temporal r ∧
      ¬ RevisedWorkerDeadline r (project r script) := by
  obtain ⟨w⟩ := witness merge
  exact ⟨w.run, w.boot, w.inputs, w.fair, w.refutesSourceTiming⟩

private theorem ordinaryAt17 {merge : OpaqueMerge.State} (w : Witness merge) :
    OrdinaryWorkerEnd w.run (project w.run script) 17 7 key 0 := by
  have before := w.states 17 (by decide)
  have after := w.states 18 (by decide)
  refine ⟨(by rw [w.events]; rfl), (by rw [w.owners]; rfl),
    (by rw [before]; rfl), (by rw [after]; rfl), (by rw [before]; rfl),
    (by rw [before, after]; rfl), ?_⟩
  change (w.run.state 17).native.spent 7 < w.run.limits.workerBudget 0
  unfold Runner.limits
  rw [w.states 0 (by decide), before]
  exact (by decide : 1 < 4)

private theorem runningWindow {merge : OpaqueMerge.State} (w : Witness merge) (n id : Nat) (k : EscalationKey)
    (live : (world (w.run.state n)).daemon.attempts id = some ⟨k, .worker, .running⟩) :
    id = 7 ∧ k = key ∧ n ≤ 17 ∧ (world (w.run.state n)).daemon.clocks 7 = some 0 ∧
      (w.run.state n).native.spent 7 ≤ 1 := by
  have early : n ≤ 25 := by
    by_cases bound : n ≤ 25
    · exact bound
    · rw [w.atState n (by omega)] at live
      exact (noLiveWorker merge (n - 25) id k live).elim
  obtain ⟨phase, retained⟩ := Contracts.Proofs.R12a.originalAttemptIdentity w.run early live
  have atTail : w.run.state 25 = (view merge 0).state := w.tail 0
  rw [atTail, attempts] at retained
  have who : id = 7 ∧ k = key := by
    split at retained
    · cases retained
    · split at retained
      · exact ⟨by assumption, (congrArg Attempt.key (Option.some.inj retained)).symm⟩
      · cases retained
  obtain ⟨rfl, rfl⟩ := who
  refine ⟨rfl, rfl, ?_⟩
  rw [w.states n early] at live ⊢
  split_wait_sample n <;> first | omega |
    exact ⟨(by decide), rfl, Nat.le_refl 1⟩ |
    exact ⟨(by decide), rfl, (by decide : 0 ≤ 1)⟩ |
    cases live

private theorem Witness.meetsCombined {merge : OpaqueMerge.State} (w : Witness merge) :
    CombinedWorkerDeadline w.run (project w.run script) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id k since live clock _
    obtain ⟨rfl, rfl, later, known, _⟩ := runningWindow w n id k live
    have same : since = 0 := Option.some.inj (clock.symm.trans known)
    subst since
    exact Or.inl ⟨17, later, Or.inr (Or.inr (Or.inr (ordinaryAt17 w)))⟩
  · intro n id k live spend
    obtain ⟨rfl, rfl, _, _, bound⟩ := runningWindow w n id k live
    have cap : w.run.limits.workerBudget 0 = 4 := by
      unfold Runner.limits
      rw [w.states 0 (by decide)]; rfl
    change w.run.limits.workerBudget 0 ≤ (w.run.state n).native.spent 7 at spend
    rw [cap] at spend
    omega
  · intro n id _ _
    exact ⟨workerSpentNondecreasing w.run n id, originalWorkerStillWorkingNoActivity w.run script n id⟩

/-- The same fair run refutes both the original and the source-only wording,
but meets the combined wording through its actual ordinary end. -/
theorem earlyEndMeetsCombinedWorkerDeadline (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r script ∧ Temporal r ∧
      ¬ WorkerDeadline r (project r script) ∧ ¬ RevisedWorkerDeadline r (project r script) ∧
      CombinedWorkerDeadline r (project r script) := by
  obtain ⟨w⟩ := witness merge
  exact ⟨w.run, w.boot, w.inputs, w.fair, fun old => w.refutesSourceTiming (originalTimingImpliesSourceTiming old),
    w.refutesSourceTiming, w.meetsCombined⟩

#print axioms earlyEndMeetsCombinedWorkerDeadline

#print axioms earlyEndRefutesRevisedWorkerDeadline

#print axioms settledWait

#print axioms attemptOffers
#print axioms dialogueClosed

#print axioms earlyEndWaitPrefix
#print axioms earlyEndWaitObservations

end Engine.V7.Proofs.R12b2.WorkerDeadlineEarlyEnd
