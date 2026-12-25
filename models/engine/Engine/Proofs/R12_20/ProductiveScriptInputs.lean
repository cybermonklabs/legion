import Engine.Proofs.R12_20.ProductiveScript

/-! # R12 row 20, `productiveHolder`: every arm fits its causal tape

Each clause of `CausalInputs` is first proved about the label functions of
the trace (`fullOwner`, `fullEvent`, `fullSenderEvent`) and the tape: by a
computation on each of the samples `0`–`43`, and on each of the ten positions
of a symbolic holder cycle. The run enters only through its four label
equations. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet
open Engine.V7.Contracts.FairContinuation

local macro "script_prefix_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | later)

local macro "script_phase_cases " p:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $p with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

/-! ## Prefix and cycle views of the labels and the tape -/

private theorem phaseOf (n : Nat) : n < 44 ∨ ∃ c p, p < 10 ∧ n = 44 + 10 * c + p := by
  by_cases early : n < 44
  · exact Or.inl early
  · exact Or.inr ⟨(n - 44) / 10, (n - 44) % 10, Nat.mod_lt _ (by decide), by omega⟩

private theorem ownerPrefix {faulty : Bool} {n : Nat} (early : n < 44) :
    fullOwner faulty n = prefixOwner faulty n := by
  rw [fullOwner, ite_eq_left early]

private theorem eventPrefix {faulty : Bool} {n : Nat} (early : n < 44) :
    fullEvent faulty n = prefixEvent faulty n := by
  rw [fullEvent, ite_eq_left early]

private theorem senderPrefix {faulty : Bool} {n : Nat} (early : n < 44) :
    fullSenderEvent faulty n = prefixSenderEvent faulty n := by
  rw [fullSenderEvent, ite_eq_left early]

private theorem tapePrefix {faulty : Bool} {n : Nat} (early : n < 44) :
    (productiveTape faulty).at n = if !(faulty && n == 42) then scriptPrefix n else none := by
  rw [productiveTape, atSampleScript, scriptTakes, scriptOnly, ite_eq_left early, scriptEntries, ite_eq_left early]

private theorem ownerTail {faulty : Bool} {c p : Nat} (bound : p < 10) :
    fullOwner faulty (44 + 10 * c + p) = tailOwner p := by
  rw [fullOwner, ite_eq_right (show ¬ 44 + 10 * c + p < 44 by omega),
    show (44 + 10 * c + p - 44) % 10 = p by omega]

private theorem eventTail {faulty : Bool} {c p : Nat} (bound : p < 10) :
    fullEvent faulty (44 + 10 * c + p) = tailEvent faulty c p := by
  rw [fullEvent, ite_eq_right (show ¬ 44 + 10 * c + p < 44 by omega),
    show (44 + 10 * c + p - 44) / 10 = c by omega, show (44 + 10 * c + p - 44) % 10 = p by omega]

private theorem senderTail {faulty : Bool} {c p : Nat} :
    fullSenderEvent faulty (44 + 10 * c + p) = none := by
  rw [fullSenderEvent, ite_eq_right (show ¬ 44 + 10 * c + p < 44 by omega)]

private theorem tapeTail {faulty : Bool} {c p : Nat} (bound : p < 10) :
    (productiveTape faulty).at (44 + 10 * c + p) = if !(faulty && p == 4) then scriptTail c p else none := by
  have late : ¬ 44 + 10 * c + p < 44 := by omega
  have cycle : (44 + 10 * c + p - 44) / 10 = c := by omega
  have phase : (44 + 10 * c + p - 44) % 10 = p := by omega
  rw [productiveTape, atSampleScript, scriptTakes, scriptOnly, ite_eq_right late, scriptEntries, ite_eq_right late,
    cycle, phase]

#print axioms phaseOf
#print axioms ownerPrefix
#print axioms eventPrefix
#print axioms senderPrefix
#print axioms tapePrefix
#print axioms ownerTail
#print axioms eventTail
#print axioms senderTail
#print axioms tapeTail

/-! ## Labels the computations read -/

@[local simp] private theorem nativeOfFleet (e : TimedFleet.Event) : nativeInputAt (.fleet e) = none := rfl
@[local simp] private theorem nativeOfVerdict (v : RuleRunner.EligibilityVerdict) :
    nativeInputAt (.eligibility v) = some (.eligibility v) := rfl
@[local simp] private theorem nativeOfIngress (i : RuleRunner.Ingress) : nativeInputAt (.ingress i) = none := rfl
@[local simp] private theorem nativeOfAccept (id : SessionId) : nativeInputAt (.acceptReady id) = none := rfl
@[local simp] private theorem nativeOfSender (a : RuleRunner.SenderAction) : nativeInputAt (.sender a) = none := rfl
@[local simp] private theorem nativeOfChoice (k : EscalationKey) (o : Nat) :
    nativeInputAt (.openChoice k o) = none := rfl
@[local simp] private theorem nativeOfWork (o : Nat) (a : SessionId) :
    nativeInputAt (.dutyInput (.work o) a) = some (.dutyTaken (.work o) a) := rfl
@[local simp] private theorem nativeOfParent (d : ParentDutyKey) (a : SessionId) :
    nativeInputAt (.dutyInput (.parent d) a) = some (.dutyTaken (.parent d) a) := rfl
@[local simp] private theorem nativeOfDuties (e : NativeDuties.Event) : nativeInputAt (.duties e) = none := rfl

@[local simp] private theorem timedOfFleet (e : TimedFleet.Event) : timedEvent (.fleet e) = some e := rfl
@[local simp] private theorem timedOfVerdict (v : RuleRunner.EligibilityVerdict) :
    timedEvent (.eligibility v) = some v.event := rfl
@[local simp] private theorem timedOfIngress (i : RuleRunner.Ingress) : timedEvent (.ingress i) = none := rfl
@[local simp] private theorem timedOfAccept (id : SessionId) : timedEvent (.acceptReady id) = some (.connected id) :=
  rfl
@[local simp] private theorem timedOfSender (a : RuleRunner.SenderAction) : timedEvent (.sender a) = none := rfl
@[local simp] private theorem timedOfChoice (k : EscalationKey) (o : Nat) : timedEvent (.openChoice k o) = none :=
  rfl
@[local simp] private theorem timedOfWork (o : Nat) (a : SessionId) : timedEvent (.dutyInput (.work o) a) = none :=
  rfl
@[local simp] private theorem timedOfParent (d : ParentDutyKey) (a : SessionId) :
    timedEvent (.dutyInput (.parent d) a) = some (.parentDelivered d a) := rfl
@[local simp] private theorem timedOfSession (a s o : Nat) : timedEvent (.duties (.session a s o)) = none := rfl

#print axioms nativeOfFleet
#print axioms nativeOfVerdict
#print axioms nativeOfIngress
#print axioms nativeOfAccept
#print axioms nativeOfSender
#print axioms nativeOfChoice
#print axioms nativeOfWork
#print axioms nativeOfParent
#print axioms nativeOfDuties
#print axioms timedOfFleet
#print axioms timedOfVerdict
#print axioms timedOfIngress
#print axioms timedOfAccept
#print axioms timedOfSender
#print axioms timedOfChoice
#print axioms timedOfWork
#print axioms timedOfParent
#print axioms timedOfSession

attribute [local simp] scriptPrefix scriptTail prefixEvent prefixOwner prefixSenderEvent tailEvent tailOwner
  createLabel reserveLabel replyLabel declareLabel acceptLabel eligibleLabel askLabel commitAskLabel
  personWaitLabel registerLabel enqueueLabel commitLabel decideLabel requestLabel answerLabel workerLabel
  sendLabel refuseLabel sessionEvent DispatchCommand Input.isNativeIntake RuleRunner.EligibilityVerdict.event

/-! ## The clauses, sample by sample -/

set_option maxHeartbeats 4000000 in
theorem scriptNativeForward (faulty : Bool) (n : Nat) :
    ∀ entry, nativeInputAt (fullEvent faulty n) = some entry → (productiveTape faulty).at n = some entry := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [eventPrefix early, tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [eventTail bound, tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 4000000 in
theorem scriptNativeBackward (faulty : Bool) (n : Nat) :
    ∀ entry, (productiveTape faulty).at n = some entry → entry.isNativeIntake →
      nativeInputAt (fullEvent faulty n) = some entry := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [eventPrefix early, tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [eventTail bound, tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 4000000 in
theorem scriptReady (faulty : Bool) (n : Nat) :
    ∀ id, (productiveTape faulty).at n = some (.ready id) ↔ fullEvent faulty n = .ingress (.ready id) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [eventPrefix early, tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [eventTail bound, tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 4000000 in
theorem scriptConnected (faulty : Bool) (n : Nat) :
    ∀ id, timedEvent (fullEvent faulty n) = some (.connected id) →
      ∃ k ≤ n, (productiveTape faulty).at k = some (.ready id) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [eventPrefix early]
    cases faulty <;> script_prefix_cases n <;> first
      | omega
      | (simp; done)
      | (intro id seen; simp at seen; subst seen; exact ⟨6, by decide, rfl⟩)
      | (intro id seen; simp at seen; subst seen; exact ⟨20, by decide, rfl⟩)
  · rw [eventTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | (simp; done)

set_option maxHeartbeats 4000000 in
theorem scriptReadySent (faulty : Bool) (n : Nat) :
    ∀ id, fullEvent faulty n = .ingress (.ready id) → (n = 6 ∧ id = 3) ∨ (n = 20 ∧ id = 4) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [eventPrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [eventTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 4000000 in
theorem scriptAgent (faulty : Bool) (n : Nat) :
    fullSenderEvent faulty n = none → fullOwner faulty n = .agent →
      ∀ e, timedEvent (fullEvent faulty n) = some e → (productiveTape faulty).at n = some (.agent e) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [senderPrefix early, ownerPrefix early, eventPrefix early, tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [senderTail, ownerTail bound, eventTail bound, tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 4000000 in
theorem scriptArrive (faulty : Bool) (n : Nat) :
    ∀ req, fullSenderEvent faulty n = some (.arrive req) → (productiveTape faulty).at n = some (.senderAccepted req) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [senderPrefix early, tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [senderTail, tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 4000000 in
theorem scriptDispatch (faulty : Bool) (n : Nat) :
    fullOwner faulty n = .dispatch → ∀ e, timedEvent (fullEvent faulty n) = some e → DispatchCommand e →
      (productiveTape faulty).at n = some (.dispatch e) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [ownerPrefix early, eventPrefix early, tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [ownerTail bound, eventTail bound, tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 4000000 in
theorem scriptAccepted (faulty : Bool) (n : Nat) :
    ∀ req, (productiveTape faulty).at n = some (.senderAccepted req) →
      (n = 23 ∧ req = parentGrantRef) ∨ (n = 26 ∧ req = holderGrantRef) ∨
        (n = 42 ∧ req = parentDutyRef ∧ faulty = false) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

set_option maxHeartbeats 6000000 in
/-- The inputs this trace never sees, and the labels it never takes. -/
theorem scriptQuiet (faulty : Bool) (n : Nat) :
    (∀ stop, (productiveTape faulty).at n = some (.stopFeed stop) ↔ fullEvent faulty n = .ingress (.stopFeed stop)) ∧
    (∀ ask, timedEvent (fullEvent faulty n) ≠ some (.base (.engine (.engine (.answerAsk ask))))) ∧
    (∀ e, timedEvent (fullEvent faulty n) ≠ some (.beginRelease e)) ∧
    (∀ e, (productiveTape faulty).at n = some (.releaseEnd e) ↔ fullEvent faulty n = .releaseEndInput e) ∧
    (∀ id, fullEvent faulty n ≠ .request (.lose id)) ∧
    fullEvent faulty n ≠ .gap .disconnect ∧
    (∀ req, fullSenderEvent faulty n ≠ some (.lose req)) ∧
    (∀ req, fullSenderEvent faulty n ≠ some (.silence req)) ∧
    fullOwner faulty n ≠ .controller ∧
    (∀ stop, fullEvent faulty n ≠ .ingress (.stopFeed stop)) := by
  rcases phaseOf n with early | ⟨c, p, bound, rfl⟩
  · rw [ownerPrefix early, eventPrefix early, senderPrefix early, tapePrefix early]
    cases faulty <;> script_prefix_cases n <;> first | omega | simp
  · rw [ownerTail bound, eventTail bound, senderTail, tapeTail bound]
    cases faulty <;> script_phase_cases p <;> first | omega | simp

#print axioms scriptNativeForward
#print axioms scriptNativeBackward
#print axioms scriptReady
#print axioms scriptConnected
#print axioms scriptReadySent
#print axioms scriptAgent
#print axioms scriptArrive
#print axioms scriptDispatch
#print axioms scriptAccepted
#print axioms scriptQuiet

/-! ## The contract theorem -/

set_option maxHeartbeats 2000000 in
theorem productiveCausalInputs {m : OpaqueMerge.State} {faulty : Bool} (r : Runner (rulesOf faulty))
    (states : ∀ n, r.state n = fullState m faulty n) (owners : ∀ n, r.owner n = fullOwner faulty n)
    (events : ∀ n, r.event n = fullEvent faulty n)
    (senders : ∀ n, r.senderEvent n = fullSenderEvent faulty n) :
    CausalInputs r (productiveTape faulty) := by
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (scriptMandatory faulty), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n entry native
    rw [events] at native
    exact scriptNativeForward faulty n entry native
  · intro n entry intake present
    rw [events]
    exact scriptNativeBackward faulty n entry present intake
  · intro n id
    rw [events]
    exact scriptReady faulty n id
  · intro n stop
    obtain ⟨stopExact, _⟩ := scriptQuiet faulty n
    rw [events]
    exact stopExact stop
  · intro n id seen
    change timedEvent (r.event n) = some (.connected id) at seen
    rw [events] at seen
    exact scriptConnected faulty n id seen
  · intro n ask seen
    obtain ⟨_, noAnswer, _⟩ := scriptQuiet faulty n
    change timedEvent (r.event n) = some _ at seen
    rw [events] at seen
    exact (noAnswer ask seen).elim
  · intro n e seen
    obtain ⟨_, _, noBegin, _⟩ := scriptQuiet faulty n
    change timedEvent (r.event n) = some _ at seen
    rw [events] at seen
    exact (noBegin e seen).elim
  · intro n e
    obtain ⟨_, _, _, endExact, _⟩ := scriptQuiet faulty n
    rw [events]
    exact endExact e
  · intro n id lost
    obtain ⟨_, _, _, _, noLose, _⟩ := scriptQuiet faulty n
    rw [events] at lost
    exact (noLose id lost).elim
  · intro n cut
    obtain ⟨_, _, _, _, _, noDisconnect, _⟩ := scriptQuiet faulty n
    rw [events] at cut
    exact (noDisconnect cut).elim
  · intro n e quiet owned seen
    rw [senders] at quiet
    rw [owners] at owned
    rw [events] at seen
    exact scriptAgent faulty n quiet owned e seen
  · intro n req arrived
    rw [senders] at arrived
    exact scriptArrive faulty n req arrived
  · intro n req lost
    obtain ⟨_, _, _, _, _, _, noLost, _⟩ := scriptQuiet faulty n
    rw [senders] at lost
    exact (noLost req lost).elim
  · intro n req silent
    obtain ⟨_, _, _, _, _, _, _, noSilence, _⟩ := scriptQuiet faulty n
    rw [senders] at silent
    exact (noSilence req silent).elim
  · intro n e owned _
    obtain ⟨_, _, _, _, _, _, _, _, noController, _⟩ := scriptQuiet faulty n
    rw [owners] at owned
    exact (noController owned).elim
  · intro n e owned seen command
    change timedEvent (r.event n) = some e at seen
    rw [owners] at owned
    rw [events] at seen
    exact scriptDispatch faulty n owned e seen command
  · rw [states]
    rfl
  · intro n id seen
    rw [events] at seen
    rcases scriptReadySent faulty n id seen with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨5, by decide, parentKey, ⟨?_, ?_, ?_⟩⟩
      · change timedEvent (r.event 5) = some (.send 3)
        rw [events]
        rfl
      · rw [states]
        rfl
      · rw [states]
        rfl
    · refine ⟨19, by decide, holderKey, ⟨?_, ?_, ?_⟩⟩
      · change timedEvent (r.event 19) = some (.send 4)
        rw [events]
        rfl
      · rw [states]
        rfl
      · rw [states]
        rfl
  · intro n stop seen
    obtain ⟨_, _, _, _, _, _, _, _, _, noStop⟩ := scriptQuiet faulty n
    rw [events] at seen
    exact (noStop stop seen).elim
  · intro n req accepted
    rcases scriptAccepted faulty n req accepted with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩ | ⟨rfl, rfl, rfl⟩
    · refine ⟨4, by decide, ?_⟩
      rw [states]
      intro absent
      cases absent
    · refine ⟨12, by decide, ?_⟩
      rw [states]
      intro absent
      cases absent
    · refine ⟨40, by decide, ?_⟩
      rw [states]
      intro absent
      cases absent

#print axioms productiveCausalInputs

end Engine.V7.Proofs.R12_20.Productive
