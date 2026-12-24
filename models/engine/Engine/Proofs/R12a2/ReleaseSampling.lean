import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2.ReleaseSampling

open Engine.V6 RuleRunner

/-- Insert finite waits between sampled edges. Both runners already supply
actual composed steps. This relation changes no opportunity or occurrence. -/
structure Padding {rules : Rules} (base padded : Runner rules) where
  sample : Nat → Nat
  takeAt : Nat → Nat
  first : sample 0 = 0
  order : ∀ i j, i ≤ j → sample i ≤ sample j
  last : ∀ n, n ≤ takeAt (sample n)
  atTake : ∀ n, sample (takeAt n) = n
  state : ∀ n, padded.state n = base.state (sample n)
  sender : ∀ n, padded.sender n = base.sender (sample n)
  policy : ∀ n, padded.policy n = base.policy (sample n)
  owner : ∀ n, padded.owner (takeAt n) = base.owner n
  event : ∀ n, padded.event (takeAt n) = base.event n
  wire : ∀ n, padded.senderEvent (takeAt n) = base.senderEvent n

variable {rules : Rules} {base padded : Runner rules}

private theorem Padding.later (p : Padding base padded) {i j} (after : p.sample i ≤ j) : i ≤ p.takeAt j := by
  by_cases later : i ≤ p.takeAt j
  · exact later
  have strict : p.takeAt j < i := by omega
  have sampleEq : p.sample i = j := by
    have le := p.order _ _ (Nat.le_of_lt strict)
    rw [p.atTake] at le
    exact Nat.le_antisymm after le
  have last := p.last i
  rw [sampleEq] at last
  omega

private theorem Padding.transfer {offered taken : Nat → Prop} {largerOffered largerTaken : Nat → Prop}
    (p : Padding base padded)
    (offer : ∀ k, largerOffered k → offered (p.sample k))
    (take : ∀ k, taken k → largerTaken (p.takeAt k))
    (fair : ∀ n, (∀ k ≥ n, ∃ m ≥ k, offered m) → ∃ m ≥ n, taken m) :
    ∀ n, (∀ k ≥ n, ∃ m ≥ k, largerOffered m) → ∃ m ≥ n, largerTaken m := by
  intro n recurs
  obtain ⟨m, after, seen⟩ := fair (p.sample n) (fun k later => by
    obtain ⟨h, past, openNow⟩ := recurs (p.takeAt k) (p.later later)
    have mapped := p.order _ _ past
    rw [p.atTake] at mapped
    exact ⟨p.sample h, mapped, offer h openNow⟩)
  exact ⟨p.takeAt m, p.later after, take m seen⟩

private theorem Padding.services (p : Padding base padded) {part selects}
    (fair : Services base part selects) : Services padded part selects := by
  apply p.transfer _ _ fair
  · intro n offered
    simpa only [p.state, p.policy] using offered
  · intro n taken
    simpa only [p.owner, p.event] using taken

private theorem Padding.servicesAt (p : Padding base padded) {part selects}
    (fair : ServicesAt base part selects) : ServicesAt padded part selects := by
  apply p.transfer _ _ fair
  · intro n offered
    simpa only [p.state, p.policy] using offered
  · intro n taken
    simpa only [p.owner, p.event, p.state, p.atTake] using taken

private theorem Padding.senderService (p : Padding base padded) {part action}
    (fair : SenderService base part action) : SenderService padded part action := by
  apply p.transfer _ _ fair
  · intro n offered
    simpa only [p.state, p.sender, p.policy] using offered
  · intro n taken
    simpa only [p.owner, p.wire] using taken

private theorem Padding.dutyService (p : Padding base padded) {duty attempt}
    (fair : DutyService base duty attempt) : DutyService padded duty attempt := by
  apply p.transfer _ _ fair
  · intro n offered
    simpa only [DutyDeliveryEnabled, p.state, p.policy] using offered
  · intro n taken
    simpa only [DutyDeliveryEnabled, p.owner, p.event, p.state, p.policy, p.atTake] using taken

theorem Padding.temporal (p : Padding base padded) (fair : Temporal base) : Temporal padded := by
  rcases fair with ⟨daemon, dispatch, envoy, clock, release⟩
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rcases daemon with ⟨handler, start, obsolete, retry, wireRetry, expiry, due, exhausted, silent,
      work, refusal, enqueue, parent, cancel, retire, ready, staleReady, carriedWorkerNudge⟩
    exact ⟨fun e h => p.services (handler e h), fun k => p.services (start k),
      fun id => p.services (obsolete id), fun id => p.services (retry id), fun id => p.senderService (wireRetry id),
      fun id => p.services (expiry id), fun id since => p.services (due id since), fun id => p.services (exhausted id),
      fun id a => p.services (silent id a), fun id a => p.dutyService (work id a),
      fun id a => p.dutyService (refusal id a), fun duty => p.services (enqueue duty),
      fun k a => p.dutyService (parent k a), fun i a => p.services (cancel i a), fun a => p.services (retire a),
      fun a => p.services (ready a), fun a => p.services (staleReady a),
      fun attempt owed => p.services (carriedWorkerNudge attempt owed)⟩
  · rcases dispatch with ⟨handler, ask, session, worker, finalize, publish, boot, attached, choice, cancel,
      conclude, dispositions, reject⟩
    rcases dispositions with ⟨nativeDisposition, attachedDisposition, dutyDisposition, preTicketCancellation⟩
    have attachment : (padded.state 0).modeIssue = (base.state 0).modeIssue := by
      rw [p.state, p.first]
    refine ⟨fun e h => p.services (handler e h), fun id => p.services (ask id),
      fun id seq => p.services (session id seq), fun id since => p.services (worker id since),
      fun k outcome => p.services (finalize k outcome), fun k outcome => p.services (publish k outcome),
      fun issue => p.services (boot issue), ?_, fun k => p.services (choice k), fun i a => p.services (cancel i a),
      ?_, ⟨fun i ep addr source => p.servicesAt (nativeDisposition i ep addr source),
      fun i ep source => p.servicesAt (attachedDisposition i ep source),
      fun i ep duty => p.servicesAt (dutyDisposition i ep duty),
      fun i attempt source => p.servicesAt (preTicketCancellation i attempt source)⟩,
      fun obligation decision => p.servicesAt (reject obligation decision)⟩
    · intro issue fixed
      exact p.services (attached issue (attachment.symm.trans fixed))
    · intro i ep
      apply p.services
      simpa only [attachment] using conclude i ep
  · rcases envoy with ⟨receive, publish, reconnect, wire⟩
    exact ⟨fun id => p.services (receive id), fun id => p.services (publish id), p.services reconnect,
      fun req => ⟨p.senderService (wire req).1, p.senderService (wire req).2.1, p.senderService (wire req).2.2⟩⟩
  · intro n deadline
    obtain ⟨m, after, elapsed⟩ := clock (p.sample n) deadline
    exact ⟨p.takeAt m, p.later after, by simpa only [p.state, p.atTake] using elapsed⟩
  · intro n episode active missing
    rw [p.state] at active missing
    obtain ⟨m, after, still, ended⟩ := release (p.sample n) episode active missing
    exact ⟨p.takeAt m, p.later after, by simpa only [p.state, p.atTake] using still, by rwa [p.event]⟩

#print axioms Padding
#print axioms Padding.temporal

end Engine.V7.Contracts.Proofs.R12a2.ReleaseSampling
