import Engine.Proofs.R12b2.BudgetFair
import Engine.Proofs.R12b2.WorkInputs

namespace Engine.V7.Proofs.R12b2.BudgetFair

open Engine.V6 Contracts TimedFleet FairContinuation RetainedHistory
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def rules (fault : Bool) : Rules := { fleet := budgetVariant fault }
private def grant : RuleRunner.RequestRef := .grant 3
def event (fault : Bool) (n : Nat) (ordinaryEnd : Bool := false) : RuleRunner.Event :=
  if n < 23 then WorkTail.workEvent .retention false n else
  match n with
  | 23 => .dutyInput (.work 10) 3
  | 24 => if ordinaryEnd then .fleet (.base (.engine (.engine (.attemptEnded 7)))) else .fleet .tick
  | 25 => if fault || ordinaryEnd then .fleet .tick else .workerClock (.exhaust 7)
  | 26 => .sender (.offer grant)
  | 27 => .sender (.arrive grant)
  | 28 => .sender (.receive grant)
  | _ => .fleet .tick

def owner (n : Nat) : Part :=
  if n < 23 then WorkTail.workOwner .retention n else if n = 26 then .dispatch else .daemon

def senderEvent : Nat → Option RuleRunner.SenderAction
  | 26 => some (.offer grant)
  | 27 => some (.arrive grant)
  | 28 => some (.receive grant)
  | _ => none

private def entries (n : Nat) : Option Input :=
  if n < 23 then (WorkTail.workScript .retention).at n else
  match n with
  | 23 => some (.dutyTaken (.work 10) 3)
  | 27 => some (.senderAccepted grant)
  | _ => none

def budgetScript : InputTrace := sampleScript entries (fun _ => true) limits

local macro "split_budget_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem budgetLabels (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < 29) :
    (budgetReceiptedPrefix fault merge).event n = event fault n ∧
    (budgetReceiptedPrefix fault merge).owner n = owner n ∧
    (budgetReceiptedPrefix fault merge).senderEvent n = senderEvent n := by
  split_budget_sample n <;> cases fault <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

private theorem budgetPrefixCarry (fault : Bool) (merge : OpaqueMerge.State) :
    (budgetReceiptedPrefix fault merge).ReleaseCarry := by
  intro n early ep active _
  split_budget_sample n <;> cases fault <;> first | omega | cases active

private theorem initialTailFrame (fault : Bool) (merge : OpaqueMerge.State) :
    (view fault merge 0).state = (budgetReceiptedPrefix fault merge).state 29 ∧
    (view fault merge 0).sender = (budgetReceiptedPrefix fault merge).sender 29 := by
  let s := (budgetReceiptedPrefix fault merge).state 29
  have meter : NativeTiming.meters s.fleet s.native.spent s.fleet.now = s.native.spent := by
    funext id
    unfold NativeTiming.meters
    split <;> simp
  change { s with native := { s.native with spent := NativeTiming.meters s.fleet s.native.spent s.fleet.now } } = s ∧ _
  rw [meter]
  exact ⟨rfl, rfl⟩

theorem budgetCausalFit {rs : Rules} (r : Runner rs) (fault ordinaryEnd : Bool)
    (events : ∀ n, r.event n = event fault n ordinaryEnd) (owners : ∀ n, r.owner n = owner n)
    (senders : ∀ n, r.senderEvent n = senderEvent n)
    (cfg : (r.state 0).native.limits = some budgetScript.limits)
    (architect : StartSent r 5 3 key) (worker : StartSent r 13 7 key)
    (durable : RuleRunner.DurableReply (r.state 4) grant ≠ none) : CausalInputs r budgetScript := by
  have nativeFit : NativeInputsFit r budgetScript := by
    constructor
    · intro n entry found; rw [events] at found
      split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases found <;> rfl
    · intro n entry typed found; rw [events]
      split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases found <;> first | rfl | cases typed
  refine ⟨⟨nativeFit, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, cfg⟩, ?_, ?_, ?_⟩
  · intro n id; rw [events]
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n stop; rw [events]
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> constructor <;> intro h <;> cases h
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases seen <;>
      first | exact ⟨6, by decide, rfl⟩ | exact ⟨14, by decide, rfl⟩
  · intro n id seen; unfold Seen at seen; rw [events] at seen
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases seen
  · intro n ep seen; unfold Seen at seen; rw [events] at seen
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases seen
  · intro n ep; rw [events]
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> constructor <;> intro h <;> cases h
  · intro n id lost; rw [events] at lost
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases lost
  · intro n disconnected; rw [events] at disconnected
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases disconnected
  · intro n e sent who label; rw [senders] at sent; rw [owners] at who; rw [events] at label
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;>
      try cases sent <;> try cases who <;> cases label <;> rfl
  · intro n req arrival; rw [senders] at arrival
    split_budget_sample n <;> cases arrival <;> rfl
  · intro n req lost; rw [senders] at lost
    split_budget_sample n <;> cases lost
  · intro n req silent; rw [senders] at silent
    split_budget_sample n <;> cases silent
  · intro n e controller _; rw [owners] at controller
    split_budget_sample n <;> cases controller
  · intro n e dispatch seen command; unfold Seen at seen; rw [owners] at dispatch; rw [events] at seen
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;>
      try cases dispatch <;> cases seen <;> first | rfl | cases command
  · intro n id inbound; rw [events] at inbound
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases inbound <;>
      first | exact ⟨5, by decide, _, architect⟩ | exact ⟨13, by decide, _, worker⟩
  · intro n stop inbound; rw [events] at inbound
    split_budget_sample n <;> cases fault <;> cases ordinaryEnd <;> cases inbound
  · intro n req arrived
    split_budget_sample n <;> cases arrived <;> exact ⟨4, by decide, durable⟩

private theorem budgetFits {rs : Rules} (r : Runner rs) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 29, r.state n = (budgetReceiptedPrefix fault merge).state n)
    (initialSender : r.sender 0 = {})
    (events : ∀ n, r.event n = event fault n) (owners : ∀ n, r.owner n = owner n)
    (senders : ∀ n, r.senderEvent n = senderEvent n) : Boots r ∧ CausalInputs r budgetScript := by
  have boot : Boots r := by
    unfold Boots; rw [states 0 (by decide)]
    cases fault <;> exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩,
      (by intro c h; cases h), (by intro c h; cases h), initialSender, rfl⟩
  have cfg : (r.state 0).native.limits = some budgetScript.limits := by
    rw [states 0 (by decide)]; cases fault <;> rfl
  have architect : StartSent r 5 3 key := by
    unfold StartSent Seen; rw [events, states 6 (by decide)]
    cases fault <;> exact ⟨rfl, rfl, rfl⟩
  have worker : StartSent r 13 7 key := by
    unfold StartSent Seen; rw [events, states 14 (by decide)]
    cases fault <;> exact ⟨rfl, rfl, rfl⟩
  have durable : RuleRunner.DurableReply (r.state 4) grant ≠ none := by
    rw [states 4 (by decide)]; cases fault <;> intro h <;> cases h
  exact ⟨boot, budgetCausalFit r fault false events owners senders cfg architect worker durable⟩

private theorem noBudgetOutcomeAt (merge : OpaqueMerge.State) (bad : Runner (rules true))
    (before : ∀ n ≤ 29, bad.state n = (budgetReceiptedPrefix true merge).state n)
    (after : ∀ n, bad.state (29 + n) = (view true merge n).state) (n : Nat) (later : 25 ≤ n) :
    (world (bad.state n)).dispatch.issues 0 = some row ∧
    (world (bad.state n)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
    (bad.state n).native.workers.exhausted 7 = none := by
  by_cases early : n < 29
  · rw [before n (Nat.le_of_lt early)]
    split_budget_sample n <;> first | omega | exact ⟨rfl, rfl, rfl⟩
  · have idx : n = 29 + (n - 29) := by omega
    rw [idx, after]
    exact ⟨rfl, rfl, rfl⟩

private structure BudgetPair (merge : OpaqueMerge.State) where
  good : Runner Original
  bad : Runner (rules true)
  bootGood : Boots good
  bootBad : Boots bad
  fitGood : CausalInputs good budgetScript
  fitBad : CausalInputs bad budgetScript
  fairGood : Temporal good
  fairBad : Temporal bad
  fixedFault : bad.originalUntil = 0
  before : ∀ n ≤ 29, good.state n = (budgetReceiptedPrefix false merge).state n ∧
    bad.state n = (budgetReceiptedPrefix true merge).state n ∧
    good.sender n = (budgetReceiptedPrefix false merge).sender n ∧
    bad.sender n = (budgetReceiptedPrefix true merge).sender n
  labels : ∀ n, good.event n = event false n ∧ bad.event n = event true n ∧
    good.owner n = owner n ∧ bad.owner n = owner n ∧ good.senderEvent n = senderEvent n ∧
    bad.senderEvent n = senderEvent n
  badTail : ∀ n, bad.state (29 + n) = (view true merge n).state

private theorem budgetPair (merge : OpaqueMerge.State) : Nonempty (BudgetPair merge) := by
  obtain ⟨a, b, fairA, fairB, _, fixed, before, prefixLabels, tail, tailStates⟩ :=
    joinSettledPair (budgetReceiptedPrefix false merge) (budgetReceiptedPrefix true merge)
      (budgetTail false merge) (budgetTail true merge) (initialTailFrame false merge) (initialTailFrame true merge)
      (budgetPrefixCarry false merge) (budgetPrefixCarry true merge)
  have labels (n : Nat) : a.event n = event false n ∧ b.event n = event true n ∧
      a.owner n = owner n ∧ b.owner n = owner n ∧ a.senderEvent n = senderEvent n ∧ b.senderEvent n = senderEvent n := by
    by_cases early : n < 29
    · obtain ⟨ae, ao, at_⟩ := budgetLabels false merge n early
      obtain ⟨be, bo, bt⟩ := budgetLabels true merge n early
      obtain ⟨e, f, p, q, g, h⟩ := prefixLabels n early
      exact ⟨e.trans ae, f.trans be, p.trans ao, q.trans bo, g.trans at_, h.trans bt⟩
    · have idx : n = 29 + (n - 29) := by omega
      have quiet : event false n = .fleet .tick ∧ event true n = .fleet .tick ∧
          owner n = .daemon ∧ senderEvent n = none := by
        split_budget_sample n <;> first | omega | exact ⟨rfl, rfl, rfl, rfl⟩
      rw [quiet.1, quiet.2.1, quiet.2.2.1, quiet.2.2.2]
      simpa only [← idx] using tail (n - 29)
  obtain ⟨bootA, fitA⟩ := budgetFits a false merge (fun n le => (before n le).1)
    ((before 0 (by decide)).2.2.1.trans rfl) (fun n => (labels n).1) (fun n => (labels n).2.2.1)
    (fun n => (labels n).2.2.2.2.1)
  obtain ⟨bootB, fitB⟩ := budgetFits b true merge (fun n le => (before n le).2.1)
    ((before 0 (by decide)).2.2.2.trans rfl) (fun n => (labels n).2.1) (fun n => (labels n).2.2.2.1)
    (fun n => (labels n).2.2.2.2.2)
  exact ⟨⟨a, b, bootA, bootB, fitA, fitB, fairA, fairB, fixed, before, labels, fun n => (tailStates n).2⟩⟩

private theorem BudgetPair.badOutcome {merge : OpaqueMerge.State} (pair : BudgetPair merge) (m : Nat) (later : 25 ≤ m) :
      ¬ IssueReplaced pair.bad m key ∧ ¬ (project pair.bad budgetScript).workerExhausted m 7 ∧
      (world (pair.bad.state m)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by
    have badForever (n : Nat) (late : 25 ≤ n) :=
      noBudgetOutcomeAt merge pair.bad (fun i le => (pair.before i le).2.1) pair.badTail n late
    have state := badForever m later
    refine ⟨?_, ?_, state.2.1⟩
    · rintro ⟨x, found, closed | ⟨stop, recorded, same⟩ | changed⟩
      · cases state.1.symm.trans found; cases closed
      · cases state.1.symm.trans found; cases recorded
      · cases state.1.symm.trans found; exact changed rfl
    · intro ⟨_, _, wrote, _, _⟩
      rw [(badForever (m + 1) (by omega)).2.2] at wrote
      cases wrote

/-- Both fair arms see the same budget boundary and handlers. The original
records the autonomous end; the mutant keeps the exact worker indefinitely. -/
theorem matchedSpentBudget (merge : OpaqueMerge.State) :
    ∃ (good : Runner Original) (bad : Runner (rules true)),
      Boots good ∧ Boots bad ∧ CausalInputs good budgetScript ∧ CausalInputs bad budgetScript ∧
      Temporal good ∧ Temporal bad ∧ bad.originalUntil = 0 ∧
      (∀ n ≤ 25, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 25, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      (world (good.state 25)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      (project good budgetScript).workerBudget 0 ≤ (project good budgetScript).workerSpent 25 7 ∧
      (project bad budgetScript).workerBudget 0 ≤ (project bad budgetScript).workerSpent 25 7 ∧
      (project good budgetScript).workerExhausted 25 7 ∧
      (world (good.state 26)).daemon.attempts 7 = some ⟨key, .worker, .ended⟩ ∧
      (∀ m ≥ 25, ¬ IssueReplaced bad m key ∧ ¬ (project bad budgetScript).workerExhausted m 7 ∧
        (world (bad.state m)).daemon.attempts 7 = some ⟨key, .worker, .running⟩) ∧
      ¬ Deadlines bad (project bad budgetScript) := by
  obtain ⟨pair⟩ := budgetPair merge
  have reachedA : (project pair.good budgetScript).workerBudget 0 ≤ (project pair.good budgetScript).workerSpent 25 7 := by
    change pair.good.limits.workerBudget 0 ≤ (pair.good.state 25).native.spent 7
    unfold Runner.limits
    rw [(pair.before 0 (by decide)).1, (pair.before 25 (by decide)).1]
    exact Nat.le_refl 4
  have reachedB : (project pair.bad budgetScript).workerBudget 0 ≤ (project pair.bad budgetScript).workerSpent 25 7 := by
    change pair.bad.limits.workerBudget 0 ≤ (pair.bad.state 25).native.spent 7
    unfold Runner.limits
    rw [(pair.before 0 (by decide)).2.1, (pair.before 25 (by decide)).2.1]
    exact Nat.le_refl 4
  refine ⟨pair.good, pair.bad, pair.bootGood, pair.bootBad, pair.fitGood, pair.fitBad, pair.fairGood, pair.fairBad,
    pair.fixedFault, ?_, ?_, ?_, reachedA, reachedB,
    projectedAutonomousWorkerExhaustion pair.good budgetScript 25 7 (pair.labels 25).1
      (by rw [(pair.before 25 (by decide)).1]; rfl),
    (by rw [(pair.before 26 (by decide)).1]; rfl), pair.badOutcome, ?_⟩
  · intro n early
    obtain ⟨a, b, sa, sb⟩ := pair.before n (by omega)
    obtain ⟨l, sl⟩ := budgetSharedState false merge early
    obtain ⟨r, sr⟩ := budgetSharedState true merge early
    exact ⟨a.trans (l.trans (r.symm.trans b.symm)), sa.trans (sl.trans (sr.symm.trans sb.symm))⟩
  · intro n early
    obtain ⟨e, f, p, q, g, h⟩ := pair.labels n
    refine ⟨p.trans q.symm, ?_, g.trans h.symm⟩
    have same : event false n = event true n := by
      by_cases common : n < 23
      · simp only [event, ite_eq_left common]
      · have last : n = 23 ∨ n = 24 := by omega
        rcases last with rfl | rfl <;> rfl
    exact e.trans (same.trans f.symm)
  · rw [(pair.before 25 (by decide)).1]; rfl
  · intro deadlines
    obtain ⟨m, after, replaced | ⟨ended, _⟩⟩ :=
      deadlines.2.2.2.2.1 25 7 key (pair.badOutcome 25 (by decide)).2.2 reachedB
    · exact (pair.badOutcome m after).1 replaced
    · exact (pair.badOutcome m after).2.1 ended

#print axioms matchedSpentBudget

end Engine.V7.Proofs.R12b2.BudgetFair
