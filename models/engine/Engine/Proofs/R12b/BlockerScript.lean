import Engine.Proofs.R12b.BlockerFork

namespace Engine.V7.Proofs.R12b.BlockerTrace

open Engine.V6 Contracts TimedFleet FairContinuation
open RuleRunner (DurableReply)

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.dispatch (.base (.engine (.engine (.create 1)))))
  | 2 => nativeInputAt (event false 2)
  | 3 => nativeInputAt (event false 3)
  | 5 => some (.dispatch (.base (.admission (.stopWaiting 0))))
  | 9 => some (.senderAccepted (.grant 3))
  | _ => none

private def takes (faulty : Bool) (n : Nat) : Bool := faulty || n != 9

def input (faulty : Bool) : InputTrace := sampleScript entries (takes faulty) {}

@[simp] private theorem atEntry (faulty : Bool) (n : Nat) :
    (input faulty).at n = if takes faulty n then entries n else none := by simp [input]

private theorem takesRequired (faulty : Bool) (n : Nat) (entry : Input)
    (listed : entries n = some entry) (required : ¬ ResponseInput entry) : takes faulty n = true := by
  by_cases atNine : n = 9
  · subst n
    have exactEntry : .senderAccepted (.grant 3) = entry := Option.some.inj listed
    subst entry
    exact (required trivial).elim
  · cases faulty <;> simp [takes, atNine]

theorem matchedScript : MatchedArrivals (input false) (input true) 3 false := by
  apply sampleScriptMatches
  · intro n earlier
    have h : n ≠ 9 := by omega
    simp [takes, h]
  · intro n entry listed required
    exact (takesRequired false n entry listed required).trans (takesRequired true n entry listed required).symm

local macro "sample_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

attribute [local simp] entries takes event owner signal nativeInputAt Input.isNativeIntake
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet DispatchCommand RuleRunner.EligibilityVerdict.event
attribute [local simp] birth stopLabel refusalEdge askGrant

/-- The optional refusal arrival belongs only to the arm that reserved a
slot. The two authoritatively supplied blocker verdicts are not optional. -/
private theorem onlyResponse (faulty : Bool) (n : Nat) (entry : Input)
    (response : ResponseInput entry) (received : (input faulty).at n = some entry) :
    faulty = true ∧ n = 9 ∧ entry = .senderAccepted (.grant 3) := by
  cases faulty <;> sample_cases n <;> simp at received <;> subst entry
  all_goals first | exact ⟨rfl, rfl, rfl⟩ | exact (show False from response).elim

private theorem exactLabels {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail)
    (labels : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let p := blockerPrefix faulty
    let r := p.join tail uniform initial mail
    ∀ n, r.owner n = owner faulty n ∧ r.event n = event faulty n ∧ r.senderEvent n = signal faulty n := by
  intro p r n
  by_cases early : n < 11
  · exact (p.joinBefore tail uniform initial mail).2 n early
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_lt early)
    change (p.join tail uniform initial mail).owner (11 + k) = owner faulty (11 + k) ∧
      (p.join tail uniform initial mail).event (11 + k) = event faulty (11 + k) ∧
      (p.join tail uniform initial mail).senderEvent (11 + k) = signal faulty (11 + k)
    rw [p.joinOwnerAtTail tail uniform initial mail k, p.joinEventAtTail tail uniform initial mail k,
      p.joinSenderEventAtTail tail uniform initial mail k]
    rw [Nat.add_comm 11 k]
    cases faulty <;> exact labels k

private theorem fitNative {faulty : Bool} (r : Runner (rules faulty))
    (marks : ∀ n, r.event n = event faulty n) : NativeInputsFit r (input faulty) := by
  constructor
  · intro n entry
    rw [marks]
    cases faulty <;> sample_cases n <;> simp
  · intro n entry intake
    rw [marks]
    cases faulty <;> sample_cases n <;> simp <;> (intro h; cases h <;> cases intake)

private theorem fitReady {faulty : Bool} (r : Runner (rules faulty))
    (marks : ∀ n, r.event n = event faulty n) :
    (∀ n id, (input faulty).at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
    (∀ n stop, (input faulty).at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
    (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, (input faulty).at k = some (.ready id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id; rw [marks]; cases faulty <;> sample_cases n <;> simp
  · intro n stop; rw [marks]; cases faulty <;> sample_cases n <;> simp
  · intro n id; simp only [Seen, marks]; cases faulty <;> sample_cases n <;> simp

private theorem fitActor {faulty : Bool} (r : Runner (rules faulty))
    (marks : ∀ n, r.owner n = owner faulty n ∧ r.event n = event faulty n ∧ r.senderEvent n = signal faulty n) :
    (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e → (input faulty).at n = some (.agent e)) ∧
    (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e → (input faulty).at n = some (.controller e)) ∧
    (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → (input faulty).at n = some (.dispatch e)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n e
    rw [(marks n).1, (marks n).2.1, (marks n).2.2]
    cases faulty <;> sample_cases n <;> simp
  · intro n e
    rw [(marks n).1, (marks n).2.1]
    cases faulty <;> sample_cases n <;> simp
  · intro n e
    simp only [Seen, (marks n).1, (marks n).2.1]
    cases faulty <;> sample_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial

theorem prefixCausalInputs {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail)
    (labels : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((blockerPrefix faulty).join tail uniform initial mail) (input faulty) := by
  let p := blockerPrefix faulty
  let r := p.join tail uniform initial mail
  have marks := exactLabels tail uniform initial mail labels
  have takesEdge (n : Nat) := (marks n).2.1
  have senderEdge (n : Nat) := (marks n).2.2
  obtain ⟨ready, stop, connected⟩ := fitReady r takesEdge
  obtain ⟨agent, controller, dispatch⟩ := fitActor r marks
  refine ⟨⟨fitNative r takesEdge, ready, stop, connected, ?_, ?_, ?_, ?_, ?_, agent,
    ?_, ?_, ?_, controller, dispatch, sampleScriptDelivers (takesRequired faulty), sampleScriptListed,
    sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n ask; simp only [Seen, takesEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n episode; simp only [Seen, takesEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n episode; rw [takesEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n id; rw [takesEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n; rw [takesEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n req; rw [senderEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n req; rw [senderEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n req; rw [senderEdge]; cases faulty <;> sample_cases n <;> simp
  · exact ((p.joinBefore tail uniform initial mail).1 0 (by decide)).1 ▸ rfl
  · intro n id; rw [takesEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n stop; rw [takesEdge]; cases faulty <;> sample_cases n <;> simp
  · intro n req arrival
    obtain ⟨arm, rfl, request⟩ := onlyResponse faulty n (.senderAccepted req) trivial arrival
    cases arm
    cases request
    refine ⟨9, Nat.le_refl 9, ?_⟩
    rw [((p.joinBefore tail uniform initial mail).1 9 (by decide)).1]
    intro absent
    cases absent

private theorem originalHasNoGrantOffer (tail : Runner (rules false)) (uniform : tail.originalUntil = 0)
    (initial : tail.state 0 = (blockerPrefix false).state 11)
    (mail : tail.sender 0 = (blockerPrefix false).sender 11) (n : Nat) (early : n ≤ 9) :
    DurableReply (((blockerPrefix false).join tail uniform initial mail).state n) (.grant 3) = none := by
  have before : n ≤ 11 := by omega
  rw [((blockerPrefix false).joinBefore tail uniform initial mail).1 n before |>.1]
  sample_cases n <;> first | rfl | omega

theorem causalScript (goodTail : Runner (rules false)) (badTail : Runner (rules true))
    (goodUniform goodInitial goodMail badUniform badInitial badMail) :
    CausalArrivals ((blockerPrefix false).join goodTail goodUniform goodInitial goodMail)
      ((blockerPrefix true).join badTail badUniform badInitial badMail) (input false) (input true) := by
  have noGood (n : Nat) (entry : Input) (kind : ResponseInput entry) (arrival : (input false).at n = some entry) : False := by
    cases (onlyResponse false n entry kind arrival).1
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · intro n id h _; exact (noGood n (.ready id) trivial h).elim
  · intro n id h _; cases (onlyResponse true n (.ready id) trivial h).2.2
  · intro n req h _; exact (noGood n (.senderAccepted req) trivial h).elim
  · intro n req h causer
    obtain ⟨_, rfl, same⟩ := onlyResponse true n (.senderAccepted req) trivial h
    cases same
    obtain ⟨m, early, durable⟩ := causer
    exact (durable (originalHasNoGrantOffer goodTail goodUniform goodInitial goodMail m early)).elim
  · intro n stop h _; exact (noGood n (.stopFeed stop) trivial h).elim
  · intro n stop h _; cases (onlyResponse true n (.stopFeed stop) trivial h).2.2
  · intro n duty id h _; exact (noGood n (.dutyTaken duty id) trivial h).elim
  · intro n duty id h _; cases (onlyResponse true n (.dutyTaken duty id) trivial h).2.2

#print axioms matchedScript
#print axioms prefixCausalInputs
#print axioms causalScript

end Engine.V7.Proofs.R12b.BlockerTrace
