import Engine.Proofs.R12b.ReplayScript
import Engine.Proofs.R12b.ReplayCoverage

noncomputable section

namespace Engine.V7.Proofs.R12b.ReplayTrace

open Engine.V6 Contracts TimedFleet FairContinuation

private theorem prefixReleaseCarry (merge : OpaqueMerge.State) (faulty : Bool) :
    (reconnectWithReceipts merge faulty).ReleaseCarry := by
  intro n before episode activeRelease
  cases faulty <;> rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | cases activeRelease | omega

private theorem prefixBoots {merge faulty}
    (tail : Runner (gapRules (selectedGap faulty))) (uniform : tail.originalUntil = 0)
    (state : tail.state 0 = commonSettlement merge) (sender : tail.sender 0 = mailboxSettled) :
    Boots ((reconnectWithReceipts merge faulty).join tail uniform state sender) := by
  have atBoot := ((reconnectWithReceipts merge faulty).joinBefore tail uniform state sender).1 0 (by decide)
  unfold Boots
  rw [atBoot.1, atBoot.2]
  refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
  · intro cursor found
    exact (Option.some.inj found).symm
  · intro cursor absent
    cases absent

private theorem prefixBeforeFork (merge : OpaqueMerge.State) (n : Nat) (prior : n ≤ 13) :
    (reconnectWithReceipts merge false).state n = (reconnectWithReceipts merge true).state n ∧
      (reconnectWithReceipts merge false).sender n = (reconnectWithReceipts merge true).sender n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    first | exact ⟨rfl, rfl⟩ | omega

/-- The exact control's two actual executions. This does not add a premise to
the original rule: the remaining certified-original conjunct comes from the
owner's R9B and replay proofs. -/
theorem stopResumeMatchedRuns (merge : OpaqueMerge.State) :
    ∃ (good : Runner Original) (bad : Runner { gap := .losesGapSnapshot }),
      Boots good ∧ Boots bad ∧ CausalInputs good input ∧ CausalInputs bad input ∧
      bad.originalUntil = 0 ∧ MatchedArrivals input input 13 true ∧ CausalArrivals good bad input input ∧
      (∀ m ≤ 13, good.state m = bad.state m ∧ good.sender m = bad.sender m) ∧
      (∀ m < 13, good.owner m = bad.owner m ∧ good.event m = bad.event m ∧ good.senderEvent m = bad.senderEvent m) ∧
      Temporal good ∧ Temporal bad ∧
      (AfterStopResume good 13 epochProbe ∧ ∃ c, (good.state 13).gap = some c ∧ c.connected = false ∧
        ∃ status epoch, c.observed.issues 0 = some (status, epoch) ∧ epoch < 1) ∧
      (AfterStopResume bad 13 epochProbe ∧ ∃ c, (bad.state 13).gap = some c ∧ c.connected = false ∧
        ∃ status epoch, c.observed.issues 0 = some (status, epoch) ∧ epoch < 1) ∧
      (∃ c, good.event 13 = .gap (.reconnect 5) ∧ (good.state 14).gap = some c ∧
        c.observed.issues 0 = (GapControls.Snapshot.read (good.state 13).fleet).issues 0) ∧
      (∃ c, bad.event 13 = .gap (.reconnect 5) ∧ (bad.state 14).gap = some c ∧
        c.observed.issues 0 ≠ (GapControls.Snapshot.read (bad.state 13).fleet).issues 0) ∧
      ¬ replay bad (project bad input) := by
  obtain ⟨goodTail, badTail, states, actions, start, gFollows, bFollows, gFair, bFair⟩ :=
    Policy.pairedFairRun (settledPolicy merge false) (settledPolicy merge true) rfl 0
  have gFirst : goodTail.state 0 = commonSettlement merge := by
    have h := (gFollows.2 0).1
    rw [start] at h
    exact h
  have bFirst : badTail.state 0 = commonSettlement merge := by
    have h := (bFollows.2 0).1
    rw [start] at h
    exact h
  have gSender : goodTail.sender 0 = mailboxSettled := (gFollows.2 0).2.1
  have bSender : badTail.sender 0 = mailboxSettled := (bFollows.2 0).2.1
  have gLabels (n : Nat) : goodTail.owner n = .daemon ∧ goodTail.event n = .gap (.fleet .tick) ∧
      goodTail.senderEvent n = none := by
    obtain ⟨_, _, owner, label, sender, _⟩ := gFollows.2 n
    exact ⟨owner, label, sender⟩
  have bLabels (n : Nat) : badTail.owner n = .daemon ∧ badTail.event n = .gap (.fleet .tick) ∧
      badTail.senderEvent n = none := by
    obtain ⟨_, _, owner, label, sender, _⟩ := bFollows.2 n
    exact ⟨owner, label, sender⟩
  let gPre := reconnectWithReceipts merge false
  let bPre := reconnectWithReceipts merge true
  let good := gPre.join goodTail gFollows.1 gFirst gSender
  let bad := bPre.join badTail bFollows.1 bFirst bSender
  have gBefore := gPre.joinBefore goodTail gFollows.1 gFirst gSender
  have bBefore := bPre.joinBefore badTail bFollows.1 bFirst bSender
  have gScript := replayRunTakesOnlyScript goodTail gFollows.1 gFirst gSender gLabels
  have bScript := replayRunTakesOnlyScript badTail bFollows.1 bFirst bSender bLabels
  obtain ⟨gHistory, gStale, gReconnect⟩ := replayJoinedCut goodTail gFollows.1 gFirst gSender
  obtain ⟨bHistory, bStale, bReconnect⟩ := replayJoinedCut badTail bFollows.1 bFirst bSender
  obtain ⟨gCursor, gKnown, gReads⟩ := replayJoinedObservation goodTail gFollows.1 gFirst gSender
  obtain ⟨bCursor, bKnown, bReads⟩ := replayJoinedObservation badTail bFollows.1 bFirst bSender
  refine ⟨good, bad, prefixBoots goodTail gFollows.1 gFirst gSender, prefixBoots badTail bFollows.1 bFirst bSender,
    replayCausalInputs goodTail gFollows.1 gFirst gSender gLabels,
    replayCausalInputs badTail bFollows.1 bFirst bSender bLabels,
    rfl, matchedReplayScript, ?_, ?_, ?_,
    gPre.temporalJoin goodTail gFollows.1 gFirst gSender (prefixReleaseCarry merge false) gFair,
    bPre.temporalJoin badTail bFollows.1 bFirst bSender (prefixReleaseCarry merge true) bFair,
    ⟨gHistory, gStale⟩, ⟨bHistory, bStale⟩, ⟨gCursor, gReconnect, gKnown, gReads⟩,
    ⟨bCursor, bReconnect, bKnown, bReads⟩, staleReconnectRefutesReplay bReconnect bKnown bReads⟩
  · and_intros <;> intros <;> rfl
  · intro m earlier
    have g := gBefore.1 m (Nat.le_trans earlier (by decide))
    have b := bBefore.1 m (Nat.le_trans earlier (by decide))
    have same := prefixBeforeFork merge m earlier
    exact ⟨g.1.trans (same.1.trans b.1.symm), g.2.trans (same.2.trans b.2.symm)⟩
  · intro m _
    obtain ⟨go, ge, gs⟩ := gScript m
    obtain ⟨bo, be, bs⟩ := bScript m
    exact ⟨go.trans bo.symm, ge.trans be.symm, gs.trans bs.symm⟩

#print axioms stopResumeMatchedRuns

end Engine.V7.Proofs.R12b.ReplayTrace
