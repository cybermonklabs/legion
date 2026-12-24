import Engine.Proofs.R12b2.BudgetInputs
import Engine.Proofs.R12b2.EmptyFleetServices
import Engine.Proofs.R12b2.ModeDutyFrame
import Engine.Proofs.R12b2.WorkerDeadlineStatement
import Engine.Proofs.R12b2.WorkerMeter
import Engine.Proofs.R12a.AttemptIdentity

namespace Engine.V7.Proofs.R12b2.WorkerDeadlineTrace

open Engine.V6 Contracts TimedFleet FairContinuation RetainedHistory
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def architect : Attempt := ⟨key, .architect, .running⟩
private def worker : Attempt := ⟨key, .worker, .ended⟩
def naturalEnd : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 7)))

private def ended (s : RuleRunner.State) : RuleRunner.State :=
  let f := NativeWorker.endAttempt s.fleet 7 key
  { s with fleet := f, native := s.native.captureFleet s.fleet naturalEnd f }

private theorem actualNaturalEnd (merge : OpaqueMerge.State) :
    let s := (retentionDeliveredPrefix merge).state 24
    RuleRunner.Step Original s .daemon (.fleet naturalEnd) (ended s) := by
  let s := (retentionDeliveredPrefix merge).state 24
  let f := (ended s).fleet
  have actual : TimedFleet.Step s.fleet .daemon naturalEnd f :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.endAttempt _ 7 ⟨key, .worker, .running⟩ rfl (by decide)) rfl) trivial trivial) trivial
      ⟨⟨key, .worker, .running⟩, rfl, rfl⟩
  have drain : Original.permitsDrainFleet s naturalEnd f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def endedPrefix (merge : OpaqueMerge.State) : Prefix Original 25 :=
  let p := retentionDeliveredPrefix merge
  appendNative p .daemon (.fleet naturalEnd) (ended (p.state 24)) (actualNaturalEnd merge) (Or.inr (Or.inl trivial))

/-- The earlier worker source has already been committed and delivered. At
this later overdue sample, the same worker finishes below its budget. -/
theorem belowBudgetEndAtDeadline (merge : OpaqueMerge.State) :
    let p := endedPrefix merge
    let before := p.state 24
    let after := p.state 25
    (world before).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
    (world before).daemon.clocks 7 = some 0 ∧
    limits.worker 0 ≤ before.fleet.now ∧ before.native.spent 7 < limits.workerBudget 0 ∧
    p.event 24 = .fleet naturalEnd ∧
    (world after).daemon.attempts 7 = some worker ∧
    (world after).daemon.clocks 7 = some 0 ∧ after.native.workers.exhausted 7 = none ∧
    (world after).dispatch.issues 0 = some row :=
  ⟨rfl, rfl, (by decide : 1 ≤ 3), (by decide : 3 < 4), rfl, rfl, rfl, rfl, rfl⟩

private def afterEndTick (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem endTickStep (merge : OpaqueMerge.State) :
    let s := (endedPrefix merge).state 25
    RuleRunner.Step Original s .daemon (.fleet .tick) (afterEndTick s) := by
  let s := (endedPrefix merge).state 25
  have drain : Original.permitsDrainFleet s .tick (afterEndTick s).fleet := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  exact .fleet _ (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private def paddingTick (merge : OpaqueMerge.State) : Prefix Original 26 :=
  let p := endedPrefix merge
  appendNative p .daemon (.fleet .tick) (afterEndTick (p.state 25)) (endTickStep merge) (Or.inr (Or.inl trivial))

def endReceiptedPrefix (merge : OpaqueMerge.State) : Prefix Original 29 :=
  WorkStop.appendReceipt .original (paddingTick merge) (.grant 3) (.grant (.committed ⟨0, 2⟩))
    (by intro id h; cases h) (by intro h; cases h) rfl rfl rfl rfl rfl

def endView (merge : OpaqueMerge.State) (n : Nat) : Cut :=
  let p := endReceiptedPrefix merge
  let s := p.state 29
  ⟨{ s with fleet := { s.fleet with now := s.fleet.now + n } }, p.sender 29⟩

private theorem atSameFleet (merge : OpaqueMerge.State) (n : Nat) :
    (endView merge n).state.fleet = (BudgetFair.view false merge n).state.fleet := rfl

private theorem attempts (merge : OpaqueMerge.State) (n id : Nat) :
    (world (endView merge n).state).daemon.attempts id =
      if id = 3 then some architect else if id = 7 then some worker else none :=
  BudgetFair.attempts false merge n id

private theorem noLiveWorker (merge : OpaqueMerge.State) (n id : Nat) (k : EscalationKey) :
    (world (endView merge n).state).daemon.attempts id ≠ some ⟨k, .worker, .running⟩ := by
  intro found
  rw [attempts] at found
  split at found
  · cases found
  · split at found <;> cases found

private theorem onlyOpen (merge : OpaqueMerge.State) (n id : Nat) (d : OwedRecord)
    (found : (world (endView merge n).state).dispatch.obligations id = some d)
    (unanswered : (world (endView merge n).state).dispatch.decided id = none) : id = 10 ∧ d = owed := by
  by_cases ten : id = 10
  · subst id; exact ⟨rfl, (Option.some.inj found).symm⟩
  by_cases nine : id = 9
  · subst id; cases unanswered
  change put (put (fun _ => none) 9 (some (⟨key, 0, 1⟩ : OwedRecord))) 10 (some owed) id = some d at found
  simp [put, ten, nine] at found

private theorem closedAttemptOffers (merge : OpaqueMerge.State) (n : Nat) :
    NativeAttemptOffersClosed Original (endView merge n).state := by
  refine ⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_⟩
  · intro id ticket pending
    have hit := pending.2.2
    rw [attempts] at hit
    split at hit
    · cases congrArg Attempt.phase (Option.some.inj hit)
    · split at hit
      · cases congrArg Attempt.phase (Option.some.inj hit)
      · cases hit
  · intro id _ edge
    cases edge; expose_names
    obtain ⟨rfl, _⟩ := onlyOpen merge n _ _ recorded openAct
    cases once
  · intro id _ _ step
    cases step; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
    exact noLiveWorker merge n id _ running
  · intro id _ step
    cases step; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›; expose_names
    exact noLiveWorker merge n id _ running
  · intro _ _ _ step
    cases step; expose_names
    obtain ⟨rfl, rfl⟩ := onlyOpen merge n _ _ duty openDuty
    cases notRetained
  · intro id _ step
    cases step; expose_names
    have sameKey : attempt.key = key := by
      have hit := found
      rw [attempts] at hit
      split at hit
      · cases hit; rfl
      · split at hit
        · cases hit; rfl
        · cases hit
    rw [sameKey] at current
    have sameRow : WorkerDeadlineTrace.row = _ := Option.some.inj current
    cases sameRow
    rcases older with run | mode
    · rw [sameKey] at run
      cases run
    · obtain ⟨_, _, _, _, _, _, _, _, _, epoch⟩ := mode
      rw [sameKey] at epoch
      change _ < 0 at epoch
      omega
  · intro id _ _ _ step
    cases step; cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; expose_names
    exact noLiveWorker merge n id _ running

private theorem noChoiceAfterEnd (merge : OpaqueMerge.State) (n : Nat) (k : EscalationKey) (since : Nat) :
    ¬ (endView merge n).state.native.choice.candidate k since := by
  let before := (retentionDeliveredPrefix merge).state 24
  let after := (endedPrefix merge).state 25
  have eq : (endView merge n).state.native.choice = before.native.choice.capture before.fleet after.fleet := rfl
  rw [eq]
  rintro (⟨_, idle⟩ | ⟨⟨idle, _⟩, _⟩)
  all_goals
    obtain ⟨x, found, current, _⟩ := idle.1
    change put (put (fun _ => none) 0 (some ({ row := ⟨.todo, true, ⟨1, 0⟩⟩ } : Issue))) 0 (some row) k.issue =
      some x at found
    have root : k.issue = 0 := by
      by_cases same : k.issue = 0
      · exact same
      · simp [put, same] at found
    rw [root] at found
    have atRow : row = x := Option.some.inj found
    subst x
    have sameKey : k = key := by rw [current, root]; rfl
    subst k
    exact idle.2.2.2.2 (.work 10) ⟨owed, rfl, rfl, rfl⟩

private theorem noDrainAfterEnd (merge : OpaqueMerge.State) (n i : Nat) :
    let s := (endView merge n).state
    let l := s.native.drain.ledger s.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  dsimp only
  unfold NativeDrain.State.ledger
  have noControl : (endView merge n).state.native.drain.control i = none := rfl
  rw [noControl]
  generalize (NativeDrain.world (endView merge n).state.fleet).dispatch.issues i = current
  cases current <;> exact ⟨(by intro h; cases h), (by intro _ _ h; cases h)⟩

private theorem endTables (merge : OpaqueMerge.State) (n : Nat) :
    NoQueuedNativeWork (endView merge n).state True := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, noChoiceAfterEnd merge n, fun i => (noDrainAfterEnd merge n i).1, ?_⟩
  · rw [atSameFleet]
    exact BudgetFair.quietFleetFrame false merge n
  all_goals first | (intros; rfl) | (intro h; cases h)

private theorem endNoLaunch (merge : OpaqueMerge.State) (n : Nat) {event next}
    (move : RuleRunner.Step Original (endView merge n).state .daemon (.fleet event) next)
    (launch : FleetLaunch event) : False := by
  obtain actual | rfl | ⟨_, rfl⟩ := bareFleetProjection rfl rfl (fun step => Or.inl (Audit.originalStep step)) move
  · rw [atSameFleet] at actual
    exact BudgetFair.noTimedLaunch false merge n actual launch
  · exact launch
  · exact launch

private theorem endClock (merge : OpaqueMerge.State) (n : Nat) :
    ComposedStep Original (endView merge n).state (endView merge n).sender
      .daemon (.fleet .tick) none (endView merge (n + 1)).state (endView merge (n + 1)).sender := by
  let s := (endView merge n).state
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have drain : Original.permitsDrainFleet s .tick f := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ no; cases kind <;> cases no
    · rintro _ ⟨kind, _⟩ no; cases kind <;> cases no
  have step : RuleRunner.Step Original s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet _ (.native (.tick _)) (by intro _ h; cases h) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain
  have frame : s.native.captureFleet s.fleet .tick f = s.native :=
    clockNativeFrame s _ rfl rfl (noLiveWorker merge n)
  rw [frame] at step
  exact ⟨step, rfl, Or.inr (Or.inl trivial)⟩

private theorem endNoDuty (merge : OpaqueMerge.State) (n : Nat) (duty : NativeDuties.Duty) (id : Nat) :
    ¬ DutyOffer Original (endView merge n) duty id := by
  rintro ⟨⟨_, _, _, delivered, _⟩, _⟩
  obtain ⟨_, _, _, openDuty, _, current, fresh, _, rfl, _⟩ := delivered.deliveryExactly
  have saved := current.2
  rw [NativeDuties.deliver_current, attempts] at saved
  have same : id = 3 := by
    split at saved
    · assumption
    · split at saved <;> cases saved
  subst id
  cases duty with
  | work id =>
    obtain ⟨d, found, _, blank⟩ := openDuty
    obtain ⟨rfl, _⟩ := onlyOpen merge n _ _ found blank
    cases fresh.1
  | refusal id =>
    obtain ⟨_, found, _, _⟩ := openDuty
    cases found
  | parent k =>
    obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := openDuty
    cases found

theorem belowBudgetEndTail (merge : OpaqueMerge.State) : SettledCuts Original (endView merge) := by
  refine ⟨endClock merge, (fun n => Nat.lt_succ_self _), ?_, ?_, ?_, endNoDuty merge, ?_⟩
  · intro n _ _ need
    exact noNeededNativeWithAttemptFrame ⟨Or.inl rfl, rfl, rfl⟩ _ (endTables merge n)
      (closedAttemptOffers merge n) (fun step => Or.inl (Audit.originalStep step))
      (endNoLaunch merge n) (fun _ => rfl) need _
  · intro n _ needed
    refine noScopedHandlerOutsideDrain _ (fun i => (noDrainAfterEnd merge n i).2)
      (by intro _ _ h; cases h) ?_ needed
    intro id d h
    obtain ⟨duty, _, found, _⟩ := h.1
    obtain ⟨rfl, _⟩ := onlyOpen merge n id duty found h.2.2.1
    cases h.2.1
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
        · exact sent (by
            change put (fun _ => none) 3
              (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = none
            simp [put, hit])
      | terminal id => exact sent rfl
      | parent k => exact sent rfl
      | work id => exact nonWork id rfl
  · intro _ _ paused; cases paused

local macro "split_end_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem endLabels (merge : OpaqueMerge.State) (n : Nat) (early : n < 29) :
    (endReceiptedPrefix merge).event n = BudgetFair.event false n true ∧
    (endReceiptedPrefix merge).owner n = BudgetFair.owner n ∧
    (endReceiptedPrefix merge).senderEvent n = BudgetFair.senderEvent n := by
  split_end_sample n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem endCarry (merge : OpaqueMerge.State) : (endReceiptedPrefix merge).ReleaseCarry := by
  intro n early _ active _
  split_end_sample n <;> first | omega | cases active

private theorem endBootAndInputs (merge : OpaqueMerge.State) (r : Runner Original)
    (states : ∀ n ≤ 29, r.state n = (endReceiptedPrefix merge).state n)
    (sender : r.sender 0 = {})
    (events : ∀ n, r.event n = BudgetFair.event false n true)
    (owners : ∀ n, r.owner n = BudgetFair.owner n)
    (senders : ∀ n, r.senderEvent n = BudgetFair.senderEvent n) :
    Boots r ∧ CausalInputs r BudgetFair.budgetScript := by
  have boot : Boots r := by
    unfold Boots
    rw [states 0 (by decide)]
    exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), sender, rfl⟩
  have config : (r.state 0).native.limits = some BudgetFair.budgetScript.limits := by
    rw [states 0 (by decide)]; rfl
  have a : StartSent r 5 3 key := by
    unfold StartSent Seen
    rw [events, states 6 (by decide)]
    exact ⟨rfl, rfl, rfl⟩
  have w : StartSent r 13 7 key := by
    unfold StartSent Seen
    rw [events, states 14 (by decide)]
    exact ⟨rfl, rfl, rfl⟩
  have reply : RuleRunner.DurableReply (r.state 4) (.grant 3) ≠ none := by
    rw [states 4 (by decide)]
    intro h; cases h
  exact ⟨boot, BudgetFair.budgetCausalFit r false true events owners senders config a w reply⟩

private structure EndRun (merge : OpaqueMerge.State) where
  run : Runner Original
  boot : Boots run
  inputs : CausalInputs run BudgetFair.budgetScript
  fair : Temporal run
  states : ∀ n ≤ 29, run.state n = (endReceiptedPrefix merge).state n
  events : ∀ n, run.event n = BudgetFair.event false n true
  tail : ∀ n, run.state (29 + n) = (endView merge n).state

private theorem belowBudgetEndRun (merge : OpaqueMerge.State) : Nonempty (EndRun merge) := by
  obtain ⟨a, _, fair, _, _, _, states, before, after, tail⟩ :=
    joinSettledPair (endReceiptedPrefix merge) (endReceiptedPrefix merge)
      (belowBudgetEndTail merge) (belowBudgetEndTail merge) ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ (endCarry merge) (endCarry merge)
  have labels (n : Nat) : a.event n = BudgetFair.event false n true ∧
      a.owner n = BudgetFair.owner n ∧ a.senderEvent n = BudgetFair.senderEvent n := by
    by_cases early : n < 29
    · have localLabels := endLabels merge n early
      have saved := before n early
      exact ⟨saved.1.trans localLabels.1, saved.2.2.1.trans localLabels.2.1,
        saved.2.2.2.2.1.trans localLabels.2.2⟩
    · have idx : n = 29 + (n - 29) := by omega
      have quiet : BudgetFair.event false n true = .fleet .tick ∧ BudgetFair.owner n = .daemon ∧
          BudgetFair.senderEvent n = none := by
        split_end_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2]
      have late := after (n - 29)
      simpa only [← idx] using And.intro late.1 (And.intro late.2.2.1 late.2.2.2.2.1)
  obtain ⟨boot, inputs⟩ := endBootAndInputs merge a (fun n le => (states n le).1)
    ((states 0 (by decide)).2.2.1.trans rfl) (fun n => (labels n).1)
    (fun n => (labels n).2.1) (fun n => (labels n).2.2)
  exact ⟨⟨a, boot, inputs, fair, fun n le => (states n le).1, fun n => (labels n).1, fun n => (tail n).1⟩⟩

private theorem noLateSource {merge : OpaqueMerge.State} (w : EndRun merge) (n : Nat) (late : 24 ≤ n) :
    (project w.run BudgetFair.budgetScript).sourceCommit n = none := by
  have blank (id : Nat) : (world (w.run.state (n + 1))).dispatch.recordedReports id = none := by
    by_cases early : n + 1 < 29
    · rw [w.states (n + 1) (Nat.le_of_lt early)]
      split_end_sample n <;> first | omega | rfl
    · have idx : n + 1 = 29 + (n + 1 - 29) := by omega
      rw [idx, w.tail]; rfl
  have noReport (id : Nat) (k : EscalationKey) (owedId : Nat) : ¬ ActualReport w.run n id k owedId := by
    rintro ⟨_, _, found, _⟩
    rw [blank] at found
    cases found
  have quiet : w.run.event n = .fleet .tick ∨ w.run.event n = .fleet naturalEnd ∨
      ∃ action, w.run.event n = .sender action := by
    rw [w.events]
    split_end_sample n <;> first | omega | exact Or.inl rfl | exact Or.inr (Or.inl rfl) |
      exact Or.inr (Or.inr ⟨_, rfl⟩)
  classical
  rcases quiet with label | label | ⟨_, label⟩ <;> simp only [project, label]
  all_goals
    change (if h : ∃ x : SourceId × EscalationKey × Nat, ∃ report,
      x.1 = .report report ∧ ActualReport w.run n report x.2.1 x.2.2 then some (Classical.choose h) else none) = none
    simp [noReport]

private theorem noFutureDeadlineEffect {merge : OpaqueMerge.State} (w : EndRun merge) (n : Nat) (late : 24 ≤ n) :
    (world (w.run.state n)).daemon.clocks 7 = some 0 ∧
    (world (w.run.state n)).dispatch.issues 0 = some row ∧
    (w.run.state n).native.workers.exhausted 7 = none ∧
    (project w.run BudgetFair.budgetScript).sourceCommit n = none := by
  refine ⟨?_, ?_, ?_, noLateSource w n late⟩
  all_goals
    by_cases early : n < 29
    · rw [w.states n (Nat.le_of_lt early)]
      split_end_sample n <;> first | omega | rfl
    · have idx : n = 29 + (n - 29) := by omega
      rw [idx, w.tail]; rfl

/-- A past source does not satisfy the forward-only deadline clause at
sample 24. The exact worker then ends below budget, so its natural end is
not projected as exhaustion, and the live issue is not replaced. -/
private theorem EndRun.refutesOld {merge : OpaqueMerge.State} (w : EndRun merge) :
    ¬ WorkerDeadline w.run (project w.run BudgetFair.budgetScript) := by
  intro deadline
  have before := w.states 24 (by decide)
  have workerRunning : (world (w.run.state 24)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by
    rw [before]; rfl
  have initialClock : (world (w.run.state 24)).daemon.clocks 7 = some 0 := by
    rw [before]; rfl
  have due : 0 + (project w.run BudgetFair.budgetScript).workerLimit 0 ≤ (timed (w.run.state 24)).now := by
    change 0 + w.run.limits.worker 0 ≤ (timed (w.run.state 24)).now
    unfold Runner.limits
    rw [w.states 0 (by decide), before]
    exact (by decide : 1 ≤ 3)
  obtain ⟨m, later, activity | replaced | exhausted | ⟨id, source, _⟩⟩ :=
    deadline.1 24 7 key 0 workerRunning initialClock due
  · exact activity.1 ((noFutureDeadlineEffect w m later).1.trans
      (noFutureDeadlineEffect w (m + 1) (by omega)).1.symm)
  · obtain ⟨x, found, changed⟩ := replaced
    have known := (noFutureDeadlineEffect w m later).2.1
    change (world (w.run.state m)).dispatch.issues 0 = some x at found
    have eq : row = x := Option.some.inj (known.symm.trans found)
    subst x
    rcases changed with closed | ⟨stop, stored, _⟩ | newer
    · cases closed
    · cases stored
    · exact newer rfl
  · obtain ⟨_, _, written, _, _⟩ := exhausted
    rw [(noFutureDeadlineEffect w (m + 1) (by omega)).2.2.1] at written
    cases written
  · rw [(noFutureDeadlineEffect w m later).2.2.2] at source
    cases source

theorem belowBudgetEndRefutesWorkerDeadline (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r BudgetFair.budgetScript ∧ Temporal r ∧
      ¬ WorkerDeadline r (project r BudgetFair.budgetScript) := by
  obtain ⟨w⟩ := belowBudgetEndRun merge
  exact ⟨w.run, w.boot, w.inputs, w.fair, w.refutesOld⟩

private theorem runningProbe {merge : OpaqueMerge.State} (w : EndRun merge) (n id : Nat) (k : EscalationKey)
    (running : (world (w.run.state n)).daemon.attempts id = some ⟨k, .worker, .running⟩) :
    id = 7 ∧ k = key ∧ (world (w.run.state n)).daemon.clocks 7 = some 0 ∧ (w.run.state n).native.spent 7 ≤ 3 := by
  have early : n ≤ 29 := by
    by_cases le : n ≤ 29
    · exact le
    · have idx : n = 29 + (n - 29) := by omega
      rw [idx, w.tail] at running
      exact (noLiveWorker merge (n - 29) id k running).elim
  obtain ⟨phase, prior⟩ := Contracts.Proofs.R12a.originalAttemptIdentity w.run early running
  have stateAt : w.run.state 29 = (endView merge 0).state := w.tail 0
  rw [stateAt, attempts] at prior
  have who : id = 7 ∧ k = key := by
    split at prior
    · cases prior
    · split at prior
      · exact ⟨by assumption, (congrArg Attempt.key (Option.some.inj prior)).symm⟩
      · cases prior
  obtain ⟨rfl, rfl⟩ := who
  refine ⟨rfl, rfl, ?_⟩
  rw [w.states n early] at running ⊢
  split_end_sample n <;> first | omega |
    exact ⟨rfl, Nat.le_refl 3⟩ |
    exact ⟨rfl, (by decide : 2 ≤ 3)⟩ |
    exact ⟨rfl, (by decide : 1 ≤ 3)⟩ |
    exact ⟨rfl, (by decide : 0 ≤ 3)⟩ |
    cases running

private theorem sameClockSource {merge : OpaqueMerge.State} (w : EndRun merge) :
    (project w.run BudgetFair.budgetScript).sourceCommit 18 = some (.session 7 0, key, 10) ∧
    DutyOpen (w.run.state 19) key (.work 10) := by
  constructor
  · simp only [project, w.events 18, w.states 19 (by decide)] <;> rfl
  · rw [w.states 19 (by decide)]
    exact ⟨owed, rfl, rfl, rfl⟩

private theorem EndRun.meetsRevised {merge : OpaqueMerge.State} (w : EndRun merge) :
    RevisedWorkerDeadline w.run (project w.run BudgetFair.budgetScript) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id k since running clock _
    obtain ⟨rfl, rfl, sameClock, _⟩ := runningProbe w n id k running
    have eq : since = 0 := Option.some.inj (clock.symm.trans sameClock)
    subst since
    exact Or.inr ⟨18, 10, (sameClockSource w).1, (sameClockSource w).2⟩
  · intro n id k running spent
    obtain ⟨rfl, rfl, _, bound⟩ := runningProbe w n id k running
    have cap : (project w.run BudgetFair.budgetScript).workerBudget 0 = 4 := by
      change w.run.limits.workerBudget 0 = 4
      unfold Runner.limits
      rw [w.states 0 (by decide)]
      rfl
    change (project w.run BudgetFair.budgetScript).workerBudget 0 ≤ (w.run.state n).native.spent 7 at spent
    rw [cap] at spent
    omega
  · intro n id _ _
    exact ⟨workerSpentNondecreasing w.run n id, originalWorkerStillWorkingNoActivity w.run BudgetFair.budgetScript n id⟩

/-- The same booted, causal, fair history fails the old statement and
meets all three conjuncts of the proposed WorkerDeadline. -/
theorem belowBudgetEndMeetsRevisedWorkerDeadline (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r BudgetFair.budgetScript ∧ Temporal r ∧
      ¬ WorkerDeadline r (project r BudgetFair.budgetScript) ∧
      RevisedWorkerDeadline r (project r BudgetFair.budgetScript) := by
  obtain ⟨w⟩ := belowBudgetEndRun merge
  exact ⟨w.run, w.boot, w.inputs, w.fair, w.refutesOld, w.meetsRevised⟩

theorem belowBudgetEndMeetsCombinedWorkerDeadline (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ CausalInputs r BudgetFair.budgetScript ∧ Temporal r ∧
      ¬ WorkerDeadline r (project r BudgetFair.budgetScript) ∧
      CombinedWorkerDeadline r (project r BudgetFair.budgetScript) := by
  obtain ⟨r, boot, inputs, fair, old, revised⟩ := belowBudgetEndMeetsRevisedWorkerDeadline merge
  exact ⟨r, boot, inputs, fair, old, sourceTimingImpliesCombined revised⟩

#print axioms belowBudgetEndMeetsCombinedWorkerDeadline

#print axioms belowBudgetEndMeetsRevisedWorkerDeadline

#print axioms belowBudgetEndRefutesWorkerDeadline

#print axioms belowBudgetEndTail

#print axioms belowBudgetEndAtDeadline
#print axioms endReceiptedPrefix

end Engine.V7.Proofs.R12b2.WorkerDeadlineTrace
