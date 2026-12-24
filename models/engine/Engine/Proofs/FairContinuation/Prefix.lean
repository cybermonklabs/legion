import Engine.Contracts

namespace Engine.V7.Contracts.FairContinuation

open Engine.V6
open RuleRunner (SenderAction SenderState)

/-- Samples strictly below `cut` have edges; the sample at `cut` supplies
the exact initial engine and transport states of the continuation. -/
structure Prefix (rules : Rules) (cut : Nat) where
  state : Nat → RuleRunner.State
  sender : Nat → SenderState
  owner : Nat → Part
  event : Nat → RuleRunner.Event
  senderEvent : Nat → Option SenderAction
  valid : ∀ n < cut, ComposedStep rules (state n) (sender n) (owner n) (event n)
    (senderEvent n) (state (n + 1)) (sender (n + 1))

variable {rules : Rules} {cut : Nat}

/-- `ReleaseOperatorService` includes old obligations from before the join.
Every such release was already served in the prefix or is still awaiting
its matching end at the cut. An old completion that reopens starts can
violate this condition before any scheduler is run. -/
def Prefix.ReleaseCarry (p : Prefix rules cut) : Prop :=
  ∀ n < cut, ∀ episode, (fleet (p.state n)).release = .active episode →
    (p.state n).native.releaseEnds episode = none →
    (∃ m ≥ n, m < cut ∧ (fleet (p.state m)).release = .active episode ∧
      p.event m = .releaseEndInput episode) ∨
    ((fleet (p.state cut)).release = .active episode ∧ (p.state cut).native.releaseEnds episode = none)

private def joinAt {α : Type} (cut : Nat) (p q : Nat → α) (n : Nat) : α :=
  if n < cut then p n else q (n - cut)

@[simp] private theorem joinAt_add {α : Type} (cut : Nat) (p q : Nat → α) (n : Nat) :
    joinAt cut p q (cut + n) = q n := by
  simp [joinAt, Nat.not_lt.mpr (Nat.le_add_right ..)]

private theorem joinAt_before {α : Type} {cut n : Nat} {p q : Nat → α}
    (early : n ≤ cut) (agrees : q 0 = p cut) : joinAt cut p q n = p n := by
  by_cases strict : n < cut
  · simp [joinAt, strict]
  · have same : n = cut := by omega
    subst n
    simpa [joinAt] using agrees

def Prefix.join (p : Prefix rules cut) (tail : Runner rules)
    (uniform : tail.originalUntil = 0) (state : tail.state 0 = p.state cut)
    (sender : tail.sender 0 = p.sender cut) : Runner rules where
  state := joinAt cut p.state tail.state
  sender := joinAt cut p.sender tail.sender
  owner := joinAt cut p.owner tail.owner
  event := joinAt cut p.event tail.event
  senderEvent := joinAt cut p.senderEvent tail.senderEvent
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    by_cases early : n < cut
    · have next : n + 1 ≤ cut := by omega
      rw [joinAt_before (Nat.le_of_lt early) state, joinAt_before (Nat.le_of_lt early) sender,
        joinAt_before next state, joinAt_before next sender]
      simpa only [joinAt, early, ite_true] using p.valid n early
    · let k := n - cut
      have here : cut + k = n := by dsimp [k]; omega
      rw [← here]
      simpa only [Nat.add_assoc, joinAt_add, uniform, Nat.not_lt_zero, ite_false] using tail.valid k

@[simp] theorem Prefix.joinStateAtTail (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    (n : Nat) : (p.join tail uniform state sender).state (cut + n) = tail.state n :=
  joinAt_add ..

@[simp] theorem Prefix.joinSenderAtTail (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    (n : Nat) : (p.join tail uniform state sender).sender (cut + n) = tail.sender n :=
  joinAt_add ..

@[simp] theorem Prefix.joinOwnerAtTail (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    (n : Nat) : (p.join tail uniform state sender).owner (cut + n) = tail.owner n :=
  joinAt_add ..

@[simp] theorem Prefix.joinEventAtTail (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    (n : Nat) : (p.join tail uniform state sender).event (cut + n) = tail.event n :=
  joinAt_add ..

@[simp] theorem Prefix.joinSenderEventAtTail (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    (n : Nat) : (p.join tail uniform state sender).senderEvent (cut + n) = tail.senderEvent n :=
  joinAt_add ..

theorem Prefix.joinBefore (p : Prefix rules cut) (tail : Runner rules) (uniform state sender) :
    (∀ n ≤ cut, (p.join tail uniform state sender).state n = p.state n ∧
      (p.join tail uniform state sender).sender n = p.sender n) ∧
    (∀ n < cut, (p.join tail uniform state sender).owner n = p.owner n ∧
      (p.join tail uniform state sender).event n = p.event n ∧
      (p.join tail uniform state sender).senderEvent n = p.senderEvent n) := by
  refine ⟨fun n early => ⟨joinAt_before early state, joinAt_before early sender⟩, ?_⟩
  intro n early
  simp [Prefix.join, joinAt, early]

private theorem Prefix.attachmentFixed (p : Prefix rules cut) (n : Nat) (within : n ≤ cut) :
    (p.state n).modeIssue = (p.state 0).modeIssue := by
  induction n with
  | zero => rfl
  | succ n before =>
    have step := p.valid n (by omega)
    have same : (p.state (n + 1)).modeIssue = (p.state n).modeIssue := by
      cases tag : p.senderEvent n with
      | none => rw [tag] at step; exact step.1.preservesModeAttachment.1
      | some tag' =>
        rw [tag] at step
        exact congrArg RuleRunner.State.modeIssue step.2.1.1
    exact same.trans (before (by omega))

private theorem liftRecurring (cut : Nat) (offered taken : Nat → Prop)
    (fair : ∀ first, (∀ k ≥ first, ∃ m ≥ k, offered (cut + m)) → ∃ m ≥ first, taken (cut + m)) :
    ∀ first, (∀ k ≥ first, ∃ m ≥ k, offered m) → ∃ m ≥ first, taken m := by
  intro first recurrent
  obtain ⟨m, later, selected⟩ := fair first (fun k atLeast => by
    obtain ⟨m, after, offer⟩ := recurrent (cut + k) (by omega)
    exact ⟨m - cut, by omega, by rwa [Nat.add_comm, Nat.sub_add_cancel (by omega)]⟩)
  exact ⟨cut + m, by omega, selected⟩

private theorem joinServicesAt (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    {part : Part} {label : RuleRunner.State → RuleRunner.Event → Prop} (fair : ServicesAt tail part label) :
    ServicesAt (p.join tail uniform state sender) part label := by
  let r := p.join tail uniform state sender
  apply liftRecurring cut
    (fun m => ∃ event next, label (r.state m) event ∧ RuleRunner.Step (r.policy m) (r.state m) part event next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) event)
    (fun m => r.owner m = part ∧ label (r.state m) (r.event m))
  intro n recurring
  obtain ⟨m, later, owned, selected⟩ := fair n (fun k after => by
    obtain ⟨m, past, offer⟩ := recurring k after
    refine ⟨m, past, ?_⟩
    simpa [r, Runner.policy, Prefix.join, uniform, joinAt_add] using offer)
  exact ⟨m, later, by simpa [r] using owned, by simpa [r] using selected⟩

private theorem joinSenderService (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    {part : Part} {action : SenderAction} (fair : SenderService tail part action) :
    SenderService (p.join tail uniform state sender) part action := by
  let r := p.join tail uniform state sender
  apply liftRecurring cut
    (fun m => ∃ next, RuleRunner.SenderStep (r.state m) (r.sender m) part action next ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.sender action))
    (fun m => r.owner m = part ∧ r.senderEvent m = some action)
  intro n recurring
  obtain ⟨m, later, owned, selected⟩ := fair n (fun k after => by
    obtain ⟨m, past, offer⟩ := recurring k after
    refine ⟨m, past, ?_⟩
    simpa [r, Runner.policy, Prefix.join, uniform, joinAt_add] using offer)
  exact ⟨m, later, by simpa [r] using owned, by simpa [r] using selected⟩

private theorem joinDutyService (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    {duty : NativeDuties.Duty} {attempt : SessionId} (fair : DutyService tail duty attempt) :
    DutyService (p.join tail uniform state sender) duty attempt := by
  let r := p.join tail uniform state sender
  apply liftRecurring cut (fun m => DutyDeliveryEnabled r m duty attempt)
    (fun m => r.owner m = .daemon ∧ r.event m = .dutyInput duty attempt ∧ DutyDeliveryEnabled r m duty attempt)
  intro n recurring
  have enabled (m : Nat) : DutyDeliveryEnabled r (cut + m) duty attempt ↔ DutyDeliveryEnabled tail m duty attempt := by
    simp [DutyDeliveryEnabled, r, Runner.policy, Prefix.join, uniform, joinAt_add]
  obtain ⟨m, later, owned, selected, offer⟩ := fair n (fun k after => by
    obtain ⟨m, past, offered⟩ := recurring k after
    exact ⟨m, past, (enabled m).mp offered⟩)
  exact ⟨m, later, by simpa [r] using owned, by simpa [r] using selected, (enabled m).mpr offer⟩

/-- Event-only recurring fairness lifts across a finite prefix. The operator
premise differs because it can be triggered before the cut; exactly those
outstanding releases must be carried across the join. -/
theorem Prefix.temporalJoin (p : Prefix rules cut) (tail : Runner rules) (uniform state sender)
    (carry : p.ReleaseCarry) (fair : Temporal tail) : Temporal (p.join tail uniform state sender) := by
  rcases fair with ⟨daemon, dispatch, envoy, clock, releases⟩
  let r := p.join tail uniform state sender
  have beforeCut := p.joinBefore tail uniform state sender
  have liftNative {part label} (fair : Services tail part label) : Services r part label :=
    joinServicesAt p tail uniform state sender (label := fun _ => label) fair
  have liftSender {part action} (fair : SenderService tail part action) : SenderService r part action :=
    joinSenderService p tail uniform state sender fair
  have liftDuty {duty attempt} (fair : DutyService tail duty attempt) : DutyService r duty attempt :=
    joinDutyService p tail uniform state sender fair
  have attachment : (r.state 0).modeIssue = (tail.state 0).modeIssue := by
    rw [(beforeCut.1 0 (Nat.zero_le _)).1, state, p.attachmentFixed cut (Nat.le_refl _)]
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rcases daemon with ⟨handler, start, obsolete, retry, retrySender, expiry, due, exhausted, silent,
      work, refusal, enqueue, parent, cancel, retire, ready, staleReady, carriedWorkerNudge⟩
    exact ⟨fun e h => liftNative (handler e h), fun key => liftNative (start key),
      fun id => liftNative (obsolete id), fun id => liftNative (retry id), fun id => liftSender (retrySender id),
      fun id => liftNative (expiry id), fun id since => liftNative (due id since), fun id => liftNative (exhausted id),
      fun id attempt => liftNative (silent id attempt), fun id attempt => liftDuty (work id attempt),
      fun id attempt => liftDuty (refusal id attempt), fun duty => liftNative (enqueue duty),
      fun key attempt => liftDuty (parent key attempt), fun issue attempt => liftNative (cancel issue attempt),
      fun attempt => liftNative (retire attempt), fun attempt => liftNative (ready attempt),
      fun attempt => liftNative (staleReady attempt), fun attempt owed => liftNative (carriedWorkerNudge attempt owed)⟩
  · rcases dispatch with ⟨handler, ask, session, worker, finalize, publish, boot, attached, choice, cancel,
      conclude, dispositions, reject⟩
    rcases dispositions with ⟨nativeDisposition, attachedDisposition, dutyDisposition, preTicketCancellation⟩
    refine ⟨fun e h => liftNative (handler e h), fun id => liftNative (ask id),
      fun id sequence => liftNative (session id sequence), fun id since => liftNative (worker id since),
      fun key outcome => liftNative (finalize key outcome), fun key outcome => liftNative (publish key outcome),
      fun issue => liftNative (boot issue), ?_, fun key => liftNative (choice key),
      fun issue attempt => liftNative (cancel issue attempt), ?_, ⟨?_, ?_, ?_, ?_⟩, ?_⟩
    · intro issue fixed
      exact liftNative (attached issue (attachment.symm.trans fixed))
    · intro issue epoch
      apply liftNative
      change ((p.join tail uniform state sender).state 0).modeIssue = (tail.state 0).modeIssue at attachment
      simpa only [attachment] using conclude issue epoch
    · intro issue epoch address source
      exact joinServicesAt p tail uniform state sender (nativeDisposition issue epoch address source)
    · intro issue epoch source
      exact joinServicesAt p tail uniform state sender (attachedDisposition issue epoch source)
    · intro issue epoch duty
      exact joinServicesAt p tail uniform state sender (dutyDisposition issue epoch duty)
    · intro issue attempt source
      exact joinServicesAt p tail uniform state sender (preTicketCancellation issue attempt source)
    · intro obligation decision
      exact joinServicesAt p tail uniform state sender (reject obligation decision)
  · rcases envoy with ⟨receive, publish, reconnect, send⟩
    exact ⟨fun id => liftNative (receive id), fun id => liftNative (publish id), liftNative reconnect,
      fun req => ⟨liftSender (send req).1, liftSender (send req).2.1, liftSender (send req).2.2⟩⟩
  · intro n deadline
    obtain ⟨m, later, elapsed⟩ := clock n deadline
    exact ⟨cut + m, by omega, by simpa [r] using elapsed⟩
  · intro n episode active pending
    have tailRelease {k : Nat} (first : n ≤ cut + k)
        (active : (fleet (tail.state k)).release = .active episode)
        (pending : (tail.state k).native.releaseEnds episode = none) :
        ∃ m ≥ n, (fleet (r.state m)).release = .active episode ∧ r.event m = .releaseEndInput episode := by
      obtain ⟨m, later, stillActive, selected⟩ := releases k episode active pending
      exact ⟨cut + m, by omega, by simpa [r] using stillActive, by simpa [r] using selected⟩
    by_cases early : n < cut
    · have atN := (beforeCut.1 n (Nat.le_of_lt early)).1
      rw [atN] at active pending
      rcases carry n early episode active pending with completed | outstanding
      · obtain ⟨m, later, before, active, selected⟩ := completed
        rw [← (beforeCut.1 m (Nat.le_of_lt before)).1] at active
        rw [← (beforeCut.2 m before).2.1] at selected
        exact ⟨m, later, active, selected⟩
      · exact tailRelease (k := 0) (by omega)
          (by simpa only [state] using outstanding.1) (by simpa only [state] using outstanding.2)
    · have atN : n = cut + (n - cut) := by omega
      rw [atN] at active pending
      exact tailRelease (k := n - cut) (by omega) (by simpa [r] using active) (by simpa [r] using pending)

#print axioms Prefix.ReleaseCarry
#print axioms Prefix.join
#print axioms Prefix.joinBefore
#print axioms Prefix.temporalJoin

end Engine.V7.Contracts.FairContinuation
