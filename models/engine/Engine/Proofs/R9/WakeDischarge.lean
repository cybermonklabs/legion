import Engine.Proofs.R9.WakeProgressCore
import Engine.Proofs.R9.WakeCurrentFrame
import Engine.Proofs.R9.WakeAnswerSource
import Engine.Proofs.R9.WaitRetentionFrame
import Engine.Proofs.R9.ExecutableOutboxes
import Engine.Proofs.R9.WakeRegistrationOrigin

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev wakeLabel (issue : IssueId) : TimedFleet.Event :=
  .base (.engine (.engine (.wakePersonWait issue)))

/-- When a particular admitted registration's wake is owed, its first
exit either transfers or replaces this run, or is the actual native wake
of the accepted ask. A later authored intent cannot discharge it. -/
theorem admittedWakeDischarges (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r) (n : Nat) (key : EscalationKey) (ask : Nat)
    (accepted : RegisteredWait (r.state n) key ask)
    (answered : (world (r.state n)).dispatch.personAnswers ask = some ())
    (held : (fleet (r.state n)).hasAdmittedSlot key) :
    WakeResponsibilityEnds r n key ask ∨
      (JointWakeAvailability r n key ask → ∃ m ≥ n, ExactNativeWake r n m key ask) := by
  by_cases exited : WakeResponsibilityEnds r n key ask
  · exact Or.inl exited
  · refine Or.inr fun available => ?_
    rcases jointlyAvailableWakeEndsRegistration r input boot causal daemon n key ask answered held available with
      alreadyExited | ⟨cut, during, absent⟩
    · exact (exited alreadyExited).elim
    obtain ⟨m, later, episode, ended⟩ := firstRegistrationEnd r n cut key ask accepted during absent
    obtain ⟨payload, known, belongs, authored, stored, current⟩ := episode m later (Nat.le_refl _)
    have selected : Seen r m (wakeLabel key.issue) := by
      apply Classical.byContradiction
      intro missed
      have noChange : ¬ IssueReplaced r (m + 1) key :=
        fun replaced => exited ⟨m + 1, Nat.le_trans later (Nat.le_succ m), Or.inl replaced⟩
      obtain ⟨asks, intents, _⟩ := recordedWakeRowsPersist r m (m + 1) (Nat.le_succ m)
      exact ended ⟨payload, asks ask payload known, belongs, intents ask payload authored,
        registrationStaysWithoutWake r m key.issue ask stored missed,
        currentPersistsUnlessReplaced r m key current noChange⟩
    have config : (r.state 0).native.limits = some input.limits := by
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, exactLimit⟩ := causal.1
      exact exactLimit
    have responded := configuredAnswerPersists r n ask input.limits
      (fun t => (r.configurationIsImmutable t).trans config) answered m later
    obtain ⟨res, occupied, exactKey, grant⟩ := held
    have stays (j : Nat) (lo : n ≤ j) (hi : j ≤ m) : res ∈ (fleet (r.state j)).occupied ∧
        (res.route = .alreadyWorking ∨ ∃ reply, (fleet (r.state j)).grantReplies res.id = some (.committed reply)) := by
      obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le lo
      clear lo
      induction k with
      | zero => exact ⟨occupied, grant⟩
      | succ k ih =>
        have lower : n ≤ n + k := Nat.le_add_right ..
        have upper : n + k ≤ m := by omega
        obtain ⟨_, _, _, _, _, active⟩ := episode (n + k) lower upper
        exact currentAdmittedReservationStays r boot (n + k) key res active exactKey (ih upper).1 (ih upper).2
    obtain ⟨owed, firstPayload, record, asks, source, debt, sameRun⟩ :=
      answeredAskHasSource r input boot causal n ask answered
    have askKey : firstPayload.key = key := by
      obtain ⟨initial, found, initialKey, _, _, _⟩ := accepted
      exact (congrArg PersonAsk.key (Option.some.inj (asks.symm.trans found))).trans initialKey
    rw [askKey] at source sameRun
    refine ⟨m, later, exactWakeAtSelected r n m key ask later selected responded res
      ⟨exactKey, fun j lo hi => ⟨episode j lo hi, (stays j lo hi).1⟩⟩
      (stays m later (Nat.le_refl _)).2 owed record sameRun ?_⟩
    intro j lo _
    exact ⟨sourceRecordPersists r n owed (.answer ask, key) source j lo,
      (recordedWakeRowsPersist r n j lo).2.2 owed record debt⟩

/-- In the working set, the durable registered ask either explains a
person wait or supplies the exact answered-wake duty. If admission itself
is still in flight, its actual same-reservation reply explains the cut. -/
theorem workingRegisteredWaitClassifies (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r) (outbox : OutboxProgress r)
    (n : Nat) (key : EscalationKey) (ask : Nat) (working : Working (r.state n) key)
    (waiting : RegisteredWait (r.state n) key ask) :
    ExecutableDuty r (project r input) n key ∨
      ∃ id, RegisteredWait (r.state n) key id ∧ (world (r.state n)).dispatch.personAnswers id = none := by
  cases answer : (world (r.state n)).dispatch.personAnswers ask with
  | none => exact Or.inr ⟨ask, waiting, answer⟩
  | some reply =>
    cases reply
    apply Or.inl
    rcases working with held | ⟨res, member, belongs, route, canonical, pending⟩
    · exact Or.inr (Or.inr (Or.inr (Or.inl
        ⟨ask, waiting, answer, admittedWakeDischarges r input boot causal daemon n key ask waiting answer held⟩)))
    · exact pendingGrantClassifies r (project r input) outbox n key res member belongs route canonical pending

/-- An accepted wait cannot evade wake service through missing slot
provenance: the slot originates at its actual registration and stays on
that still-current run. -/
theorem registeredWakeDischarges (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r) (n : Nat) (key : EscalationKey) (ask : Nat)
    (accepted : RegisteredWait (r.state n) key ask)
    (answered : (world (r.state n)).dispatch.personAnswers ask = some ()) :
    WakeResponsibilityEnds r n key ask ∨
      (JointWakeAvailability r n key ask → ∃ m ≥ n, ExactNativeWake r n m key ask) := by
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, config⟩ := causal.1
    exact config
  exact admittedWakeDischarges r input boot causal daemon n key ask accepted answered
    (registeredWaitHasAdmittedSlot r boot input.limits (fun j => (r.configurationIsImmutable j).trans initial)
      n key ask accepted)

#print axioms registeredWakeDischarges
#print axioms workingRegisteredWaitClassifies
#print axioms admittedWakeDischarges

end Engine.V7.Contracts.Proofs.R9
