import Engine.Proofs.R12b.ReportSettlement

namespace Engine.V7.Proofs.R12b.ReportTrace

open Engine.V6 Contracts TimedFleet FairContinuation

private abbrev rules (faulty : Bool) : Rules := if faulty then orphanReportRules else Original
private def root : EscalationKey := ⟨0, 0⟩
private def grant : RuleRunner.RequestRef := .grant 3
private def terminal : RuleRunner.RequestRef := .terminal 4
private def author : TimedFleet.Event := .base (.engine (.engine (.reportAuthored 7)))

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 8 => some (.agent (.base (.engine (.engine (.authorAsk 2 3)))))
  | 10 => some (.agent (.base (.engine (.engine (.declarePersonWait 0 2 3)))))
  | 11 => some (.personAnswer 2 0)
  | 12 => some (.agent (.base (.engine (.engine (.workDecided 4)))))
  | 16 => some (.wireLoss 5)
  | 22 => some (.ready 9)
  | 24 => some (.agent author)
  | 28 => some (.agent RootShutdown.submit)
  | 30 => some (.stopFeed RootShutdown.receipt)
  | 34 => some (.senderAccepted grant)
  | 37 => some (.senderAccepted terminal)
  | _ => none

def reportInput : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem inputAt (n : Nat) : reportInput.at n = entries n := by simp [reportInput]

private def owner : Nat → Part
  | 0 | 1 | 3 | 9 | 11 | 14 | 15 | 18 | 27 | 29 | 33 | 36 => .dispatch
  | 8 | 10 | 12 | 24 | 28 | 37 | 38 => .agent
  | _ => .daemon

private def event : Nat → RuleRunner.Event
  | 0 => .fleet (.base (.engine (.engine (.create 0))))
  | 1 => .eligibility RuleRunner.grantLaunchVerdict
  | 2 => .fleet (.base (.admission (.reserve 3)))
  | 3 => .fleet (.base (.admission (.reply 3)))
  | 4 => .fleet (.start root 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet (.base (.engine (.engine (.authorAsk 2 3))))
  | 9 => .fleet (.base (.engine (.engine (.commitAsk 2))))
  | 10 => .fleet (.base (.engine (.engine (.declarePersonWait 0 2 3))))
  | 11 => .duties (.answer 2 4)
  | 12 => .fleet (.base (.engine (.engine (.workDecided 4))))
  | 13 => .fleet RetryTrace.enqueueEvent
  | 14 => .fleet (.base (.work (.answer 5)))
  | 15 => .request (.publish 5)
  | 16 => .request (.lose 5)
  | 17 => .request (.retry 5)
  | 18 => .request (.publish 5)
  | 19 => .request (.receive 5)
  | 20 => .fleet (.worker root 9)
  | 21 => .fleet (.send 9)
  | 22 => .ingress (.ready 9)
  | 23 => .acceptReady 9
  | 24 => .fleet author
  | 25 => .fleet (.base (.work (.enqueue 6 (.deliver 7))))
  | 26 => .fleet (.base (.engine (.engine .reboot)))
  | 27 => .fleet (.base (.work (.answer 6)))
  | 28 => .fleet RootShutdown.submit
  | 29 => .fleet RootShutdown.answer
  | 30 => .ingress (.stopFeed RootShutdown.receipt)
  | 31 => .applyStop RootShutdown.receipt
  | 32 => .fleet RootShutdown.release
  | 33 => .sender (.offer grant)
  | 34 => .sender (.arrive grant)
  | 35 => .sender (.receive grant)
  | 36 => .sender (.offer terminal)
  | 37 => .sender (.arrive terminal)
  | 38 => .sender (.receive terminal)
  | _ => .fleet .tick

private def signal : Nat → Option RuleRunner.SenderAction
  | 33 => some (.offer grant)
  | 34 => some (.arrive grant)
  | 35 => some (.receive grant)
  | 36 => some (.offer terminal)
  | 37 => some (.arrive terminal)
  | 38 => some (.receive terminal)
  | _ => none

local macro "report_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

private theorem labels {merge faulty} (tail : Runner (rules faulty)) (uniform start mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (configuredReportShutdown merge faulty).join tail uniform start mail
    ∀ n, r.owner n = owner n ∧ r.event n = event n ∧ r.senderEvent n = signal n := by
  intro r n
  let p := configuredReportShutdown merge faulty
  by_cases earlier : n < 39
  · obtain ⟨pOwner, pEvent, pSignal⟩ := (p.joinBefore tail uniform start mail).2 n earlier
    rw [pOwner, pEvent, pSignal]
    cases faulty <;> report_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 39 ≤ n by omega)
    change (p.join tail uniform start mail).owner (39 + k) = owner (39 + k) ∧
      (p.join tail uniform start mail).event (39 + k) = event (39 + k) ∧
      (p.join tail uniform start mail).senderEvent (39 + k) = signal (39 + k)
    rw [p.joinOwnerAtTail, p.joinEventAtTail, p.joinSenderEventAtTail, Nat.add_comm 39 k]
    exact ticks k

attribute [local simp] entries owner event signal author RetryTrace.enqueueEvent
attribute [local simp] RootShutdown.submit RootShutdown.answer RootShutdown.release RuleRunner.EligibilityVerdict.event
attribute [local simp] nativeInputAt Input.isNativeIntake DispatchCommand timedEvent RuleRunner.Event.capturedFleet
attribute [local simp] NativeDuties.Event.timedEvent

private theorem nativeFits {rules} (r : Runner rules) (atEvent : ∀ n, r.event n = event n) :
    NativeInputsFit r reportInput := by
  constructor
  · intro n e; rw [atEvent]; report_cases n <;> simp
  · intro n e native arrived; rw [atEvent]
    report_cases n <;> simp at arrived ⊢
    all_goals first | (cases arrived; rfl) | (cases arrived; cases native)

private theorem runtimeFits {rules} (r : Runner rules) (atEvent : ∀ n, r.event n = event n) :
    (∀ n id, reportInput.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
    (∀ n stop, reportInput.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
    (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, reportInput.at k = some (.ready id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; report_cases n <;> simp
  · intro n stop; rw [atEvent]; report_cases n <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    report_cases n <;> simp at seen
    · cases seen; exact ⟨6, by decide, rfl⟩
    · cases seen; exact ⟨22, by decide, rfl⟩

set_option maxHeartbeats 800000 in
private theorem actorFits {rules} (r : Runner rules)
    (labels : ∀ n, r.owner n = owner n ∧ r.event n = event n ∧ r.senderEvent n = signal n) :
    (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e →
      reportInput.at n = some (.agent e)) ∧
    (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e → reportInput.at n = some (.controller e)) ∧
    (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → reportInput.at n = some (.dispatch e)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n e; rw [(labels n).2.2, (labels n).1, (labels n).2.1]; report_cases n <;> simp
  · intro n e; rw [(labels n).1, (labels n).2.1]; report_cases n <;> simp
  · intro n e; simp only [Seen, (labels n).1, (labels n).2.1]
    report_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial

#print axioms labels
private theorem sentPair {merge faulty} (tail : Runner (rules faulty)) (uniform start mail) :
    let run := (configuredReportShutdown merge faulty).join tail uniform start mail
    StartSent run 5 3 root ∧ StartSent run 21 9 root := by
  let p := configuredReportShutdown merge faulty
  let r := p.join tail uniform start mail
  have at5 := ((p.joinBefore tail uniform start mail).2 5 (by decide)).2.1
  have at6 := ((p.joinBefore tail uniform start mail).1 6 (by decide)).1
  have at21 := ((p.joinBefore tail uniform start mail).2 21 (by decide)).2.1
  have at22 := ((p.joinBefore tail uniform start mail).1 22 (by decide)).1
  refine ⟨⟨?_, ?_, ?_⟩, ⟨?_, ?_, ?_⟩⟩
  · change timedEvent (r.event 5) = _; rw [at5]; cases faulty <;> rfl
  · change (timed (r.state 6)).sent 3 = _; rw [at6]; cases faulty <;> rfl
  · change (world (r.state 6)).daemon.runtimeOutbox 3 = _; rw [at6]; cases faulty <;> rfl
  · change timedEvent (r.event 21) = _; rw [at21]; cases faulty <;> rfl
  · change (timed (r.state 22)).sent 9 = _; rw [at22]; cases faulty <;> rfl
  · change (world (r.state 22)).daemon.runtimeOutbox 9 = _; rw [at22]; cases faulty <;> rfl

private theorem stopBeforeFeed {merge faulty} (tail : Runner (rules faulty)) (uniform start mail) :
    NewStop ((configuredReportShutdown merge faulty).join tail uniform start mail) 29 RootShutdown.receipt := by
  let p := configuredReportShutdown merge faulty
  let r := p.join tail uniform start mail
  change r.owner 29 = _ ∧ _
  rw [((p.joinBefore tail uniform start mail).2 29 (by decide)).1]
  refine ⟨(by cases faulty <;> rfl), RootShutdown.working, RootShutdown.parked, ?_, ?_, rfl,
    (by intro h; cases h), rfl, rfl⟩
  · rw [((p.joinBefore tail uniform start mail).1 29 (by decide)).1]
    cases faulty <;> rfl
  · rw [((p.joinBefore tail uniform start mail).1 30 (by decide)).1]
    cases faulty <;> exact RootShutdown.stoppedRow (recordedReport merge _)

set_option maxHeartbeats 800000 in
private theorem inputFits {merge faulty} (tail : Runner (rules faulty)) (uniform start mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((configuredReportShutdown merge faulty).join tail uniform start mail) reportInput := by
  let p := configuredReportShutdown merge faulty
  let r := p.join tail uniform start mail
  have allLabels := labels tail uniform start mail ticks
  have atEvent (n : Nat) := (allLabels n).2.1
  have atSender (n : Nat) := (allLabels n).2.2
  obtain ⟨ready, stop, connected⟩ := runtimeFits r atEvent
  obtain ⟨agent, controller, dispatch⟩ := actorFits r allLabels
  refine ⟨⟨nativeFits r atEvent, ready, stop, connected, ?_, ?_, ?_, ?_, ?_, agent, ?_, ?_, ?_,
    controller, dispatch, sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    report_cases n <;> simp at seen
    cases seen
    rw [((p.joinBefore tail uniform start mail).1 11 (by decide)).1]
    cases faulty <;> exact ⟨_, rfl, rfl⟩
  · intro n episode; simp only [Seen, atEvent]; report_cases n <;> simp
  · intro n episode; rw [atEvent]; report_cases n <;> simp
  · intro n id; rw [atEvent]; report_cases n <;> simp
  · intro n; rw [atEvent]; report_cases n <;> simp
  · intro n req; rw [atSender]; report_cases n <;> simp
  · intro n req; rw [atSender]; report_cases n <;> simp
  · intro n req; rw [atSender]; report_cases n <;> simp
  · rw [((p.joinBefore tail uniform start mail).1 0 (by decide)).1]; cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arrival : (n = 6 ∧ id = 3) ∨ (n = 22 ∧ id = 9) := by
      report_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrival with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨5, by decide, root, (sentPair tail uniform start mail).1⟩
    · exact ⟨21, by decide, root, (sentPair tail uniform start mail).2⟩
  · intro n stop seen
    rw [atEvent] at seen
    have arrival : n = 30 ∧ stop = RootShutdown.receipt := by
      report_cases n <;> simp at seen
      exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrival
    exact ⟨29, by decide, stopBeforeFeed tail uniform start mail⟩
  · intro n req seen
    have arrival : (n = 34 ∧ req = grant) ∨ (n = 37 ∧ req = terminal) := by
      report_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrival with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨34, Nat.le_refl _, ?_⟩
      rw [((p.joinBefore tail uniform start mail).1 34 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent
    · refine ⟨37, Nat.le_refl _, ?_⟩
      rw [((p.joinBefore tail uniform start mail).1 37 (by decide)).1]
      cases faulty <;> intro absent <;> cases absent

private theorem startsAtBoot {merge faulty} (tail : Runner (rules faulty)) (uniform start mail) :
    Boots ((configuredReportShutdown merge faulty).join tail uniform start mail) := by
  have state := ((configuredReportShutdown merge faulty).joinBefore tail uniform start mail).1 0 (by decide)
  unfold Boots
  rw [state.1, state.2]
  cases faulty <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩ <;>
    (intro c absent; cases absent <;> rfl)

private theorem noCarry (merge : OpaqueMerge.State) (faulty : Bool) : (configuredReportShutdown merge faulty).ReleaseCarry := by
  intro n before episode active _
  cases faulty <;> report_cases n <;> first | cases active | omega

private theorem onlyReportFault : SingleFault orphanReportRules := by
  unfold SingleFault
  refine Or.inl ⟨by decide, ?_⟩
  intro q member
  simp [orphanReportRules] at member
  exact member

private theorem atOwnClock (s : RuleRunner.State) {offset : Nat} (zero : offset = 0) :
    Settled.atClock s (s.fleet.now + offset) = s := by
  rw [zero, Nat.add_zero]
  cases s
  cases ‹TimedFleet.State›
  rfl

set_option maxHeartbeats 800000 in
theorem sourceObligationOfDurableLife (original : CertifiedOriginal Temporal DurableLife) :
    r12_19_sourceObligation := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let p := configuredReportShutdown merge false
  let q := configuredReportShutdown merge true
  let s := RootShutdown.released (recordedReport merge false)
  let t := RootShutdown.released (recordedReport merge true)
  obtain ⟨a, b, nodes, _, zero, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (reportPolicy merge false) (reportPolicy merge true) rfl 0
  have aStart : a.state 0 = p.state 39 :=
    ((aRuns.2 0).1.trans (atOwnClock s (offset := nodes 0) zero)).trans (configuredReportShutdownEnds merge false).symm
  have bStart : b.state 0 = q.state 39 :=
    ((bRuns.2 0).1.trans (atOwnClock t (offset := nodes 0) zero)).trans (configuredReportShutdownEnds merge true).symm
  have aMail : a.sender 0 = p.sender 39 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = q.sender 39 := (bRuns.2 0).2.1
  have aTicks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none :=
    ⟨(aRuns.2 n).2.2.1, (aRuns.2 n).2.2.2.1, (aRuns.2 n).2.2.2.2.1⟩
  have bTicks (n : Nat) : b.owner n = .daemon ∧ b.event n = .fleet .tick ∧ b.senderEvent n = none :=
    ⟨(bRuns.2 n).2.2.1, (bRuns.2 n).2.2.2.1, (bRuns.2 n).2.2.2.2.1⟩
  let good := p.join a aRuns.1 aStart aMail
  let bad := q.join b bRuns.1 bStart bMail
  have aBoot : Boots good := startsAtBoot a aRuns.1 aStart aMail
  have bBoot : Boots bad := startsAtBoot b bRuns.1 bStart bMail
  have aFit : CausalInputs good reportInput := inputFits a aRuns.1 aStart aMail aTicks
  have bFit : CausalInputs bad reportInput := inputFits b bRuns.1 bStart bMail bTicks
  have aTemporal := p.temporalJoin a aRuns.1 aStart aMail (noCarry merge false) aFair
  have bTemporal := q.temporalJoin b bRuns.1 bStart bMail (noCarry merge true) bFair
  have aBefore := p.joinBefore a aRuns.1 aStart aMail
  have bBefore := q.joinBefore b bRuns.1 bStart bMail
  have matchScript : MatchedArrivals reportInput reportInput 26 true :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have sameArrivals : CausalArrivals good bad reportInput reportInput := by and_intros <;> intros <;> rfl
  have aWake : AtReboot good 26 := by
    unfold AtReboot Seen
    rw [(aBefore.2 26 (by decide)).2.1]
    rfl
  have bWake : AtReboot bad 26 := by
    unfold AtReboot Seen
    rw [(bBefore.2 26 (by decide)).2.1]
    rfl
  have aCommit : Seen good 27 (.base (.work (.answer 6))) := by
    unfold Seen; rw [(aBefore.2 27 (by decide)).2.1]; rfl
  have bCommit : Seen bad 27 (.base (.work (.answer 6))) := by
    unfold Seen; rw [(bBefore.2 27 (by decide)).2.1]; rfl
  have absentBefore : (world (bad.state 27)).dispatch.recordedReports 7 = none := by
    rw [(bBefore.1 27 (by decide)).1]; rfl
  have recorded : (world (bad.state 28)).dispatch.recordedReports 7 = some reportProbe.report := by
    rw [(bBefore.1 28 (by decide)).1]; rfl
  have missing : (world (bad.state 28)).dispatch.obligations reportProbe.report.obligation = none := by
    rw [(bBefore.1 28 (by decide)).1]; rfl
  refine ⟨onlyReportFault, original, good, bad, reportInput, reportInput, 26, reportProbe,
    aBoot, bBoot, aFit, bFit, rfl, matchScript, sameArrivals, ?_, ?_, aTemporal, bTemporal, ?_, ?_, ?_,
    ⟨27, (by decide), bCommit, absentBefore, recorded, missing⟩,
    original good reportInput aBoot aFit aTemporal, ?_⟩
  · intro n earlier
    have aAt := aBefore.1 n (by omega)
    have bAt := bBefore.1 n (by omega)
    report_cases n <;> first | exact ⟨aAt.1.trans bAt.1.symm, aAt.2.trans bAt.2.symm⟩ | omega
  · intro n earlier
    have aAt := aBefore.2 n (by omega)
    have bAt := bBefore.2 n (by omega)
    report_cases n <;> first
      | exact ⟨aAt.1.trans bAt.1.symm, aAt.2.1.trans bAt.2.1.symm, aAt.2.2.trans bAt.2.2.symm⟩
      | omega
  · refine ⟨aWake, ?_⟩
    change (fleet (good.state 26)).workRequests 6 = some (.deliver 7) ∧ _
    rw [(aBefore.1 26 (by decide)).1]
    exact ⟨rfl, rfl, rfl, rfl⟩
  · refine ⟨bWake, ?_⟩
    change (fleet (bad.state 26)).workRequests 6 = some (.deliver 7) ∧ _
    rw [(bBefore.1 26 (by decide)).1]
    exact ⟨rfl, rfl, rfl, rfl⟩
  · refine ⟨27, by decide, aCommit, ?_, ?_⟩
    · change (world (good.state 28)).dispatch.recordedReports 7 = _
      rw [(aBefore.1 28 (by decide)).1]; rfl
    · change ∃ owed, (world (good.state 28)).dispatch.obligations 8 = some owed ∧ owed.key = root
      rw [(aBefore.1 28 (by decide)).1]
      exact ⟨_, rfl, rfl⟩
  · intro safe
    obtain ⟨owed, current, _⟩ := safe.2.2.1 27 7 reportProbe.report absentBefore recorded
    cases missing.symm.trans current

#print axioms sourceObligationOfDurableLife

#print axioms nativeFits
#print axioms runtimeFits
#print axioms actorFits

/-- A configured original witness for decision-intent reachability: the
architect actually authored obligation 4's decision and Dispatch accepted
its exact worker request before the report scenario's continuing tail. -/
theorem reportTraceWitnessesCommittedWorker :
    ∃ r : Runner Original, Boots r ∧ Temporal r ∧ CausalInputs r reportInput ∧
      (world (r.state 15)).dispatch.decided 4 ≠ none ∧
      (project r reportInput).actionOf 0 4 (.worker ⟨0, 1⟩) := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let p := configuredReportShutdown merge false
  let s := RootShutdown.released (recordedReport merge false)
  obtain ⟨a, _, nodes, _, zero, follows, _, fair, _⟩ :=
    Policy.pairedFairRun (reportPolicy merge false) (reportPolicy merge false) rfl 0
  have starts : a.state 0 = p.state 39 :=
    ((follows.2 0).1.trans (atOwnClock s (offset := nodes 0) zero)).trans
      (configuredReportShutdownEnds merge false).symm
  have mail : a.sender 0 = p.sender 39 := (follows.2 0).2.1
  have ticks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none :=
    ⟨(follows.2 n).2.2.1, (follows.2 n).2.2.2.1, (follows.2 n).2.2.2.2.1⟩
  have before := p.joinBefore a follows.1 starts mail
  refine ⟨p.join a follows.1 starts mail, startsAtBoot a follows.1 starts mail,
    p.temporalJoin a follows.1 starts mail (noCarry merge false) fair,
    inputFits a follows.1 starts mail ticks, ?_, ?_⟩
  · rw [(before.1 15 (by decide)).1]; intro absent; cases absent
  · refine ⟨15, ⟨0, 3, root, 0, ⟨0, 1⟩, ⟨1, 9⟩⟩, ?_, rfl, rfl⟩
    rw [(before.1 15 (by decide)).1]; rfl

#print axioms reportTraceWitnessesCommittedWorker

private def insertEnd {α : Type} (original : Nat → α) (internal : α) (n : Nat) : α :=
  if n < 27 then original n else if n = 27 then internal else original (n - 1)

private def endEntries := insertEnd entries none
private def endOwner := insertEnd owner .daemon
private def endEvent := insertEnd event (.fleet (.base (.engine (.engine (.attemptEnded 3)))))
private def endSignal := insertEnd signal none
private def endInput := sampleScript endEntries (fun _ => true) {}

@[local simp] private theorem endInputAt (n : Nat) : endInput.at n = endEntries n := by simp [endInput]

attribute [local simp] insertEnd endEntries endOwner endEvent endSignal

local macro "ended_report_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

set_option maxHeartbeats 800000 in
private theorem endLabels {merge faulty} (tail : Runner (rules faulty)) (uniform start mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (configuredReportAfterEndShutdown merge faulty).join tail uniform start mail
    ∀ n, r.owner n = endOwner n ∧ r.event n = endEvent n ∧ r.senderEvent n = endSignal n := by
  intro r n
  let p := configuredReportAfterEndShutdown merge faulty
  by_cases earlier : n < 40
  · obtain ⟨pOwner, pEvent, pSignal⟩ := (p.joinBefore tail uniform start mail).2 n earlier
    rw [pOwner, pEvent, pSignal]
    cases faulty <;> ended_report_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 40 ≤ n by omega)
    change (p.join tail uniform start mail).owner (40 + k) = endOwner (40 + k) ∧
      (p.join tail uniform start mail).event (40 + k) = endEvent (40 + k) ∧
      (p.join tail uniform start mail).senderEvent (40 + k) = endSignal (40 + k)
    rw [p.joinOwnerAtTail, p.joinEventAtTail, p.joinSenderEventAtTail, Nat.add_comm 40 k]
    have later : ∀ k, endOwner (k + 40) = .daemon ∧ endEvent (k + 40) = .fleet .tick ∧
        endSignal (k + 40) = none := by
      intro k
      simp only [endOwner, endEvent, endSignal, insertEnd, show ¬ k + 40 < 27 by omega,
        show k + 40 ≠ 27 by omega, ite_false, show k + 40 - 1 = k + 39 by omega]
      exact ⟨rfl, rfl, rfl⟩
    obtain ⟨own, event, signal⟩ := later k
    rw [own, event, signal]
    exact ticks k

private theorem afterEndNativeFits {rules} (r : Runner rules) (atEvent : ∀ n, r.event n = endEvent n) :
    NativeInputsFit r endInput := by
  constructor
  · intro n e; rw [atEvent]; ended_report_cases n <;> simp
  · intro n e native arrived; rw [atEvent]
    ended_report_cases n <;> simp at arrived ⊢
    all_goals first | (cases arrived; rfl) | (cases arrived; cases native)

private theorem afterEndRuntimeFits {rules} (r : Runner rules) (atEvent : ∀ n, r.event n = endEvent n) :
    (∀ n id, endInput.at n = some (.ready id) ↔ r.event n = .ingress (.ready id)) ∧
    (∀ n stop, endInput.at n = some (.stopFeed stop) ↔ r.event n = .ingress (.stopFeed stop)) ∧
    (∀ n id, Seen r n (.connected id) → ∃ k ≤ n, endInput.at k = some (.ready id)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n id; rw [atEvent]; ended_report_cases n <;> simp
  · intro n stop; rw [atEvent]; ended_report_cases n <;> simp
  · intro n id seen
    simp only [Seen, atEvent] at seen
    ended_report_cases n <;> simp at seen
    · cases seen; exact ⟨6, by decide, rfl⟩
    · cases seen; exact ⟨22, by decide, rfl⟩

set_option maxHeartbeats 1000000 in
private theorem afterEndActorFits {rules} (r : Runner rules)
    (labels : ∀ n, r.owner n = endOwner n ∧ r.event n = endEvent n ∧ r.senderEvent n = endSignal n) :
    (∀ n e, r.senderEvent n = none → r.owner n = .agent → timedEvent (r.event n) = some e →
      endInput.at n = some (.agent e)) ∧
    (∀ n e, r.owner n = .controller → timedEvent (r.event n) = some e →
      endInput.at n = some (.controller e)) ∧
    (∀ n e, r.owner n = .dispatch → Seen r n e → DispatchCommand e → endInput.at n = some (.dispatch e)) := by
  refine ⟨?_, ?_, ?_⟩
  · intro n e; rw [(labels n).2.2, (labels n).1, (labels n).2.1]; ended_report_cases n <;> simp
  · intro n e; rw [(labels n).1, (labels n).2.1]; ended_report_cases n <;> simp
  · intro n e; simp only [Seen, (labels n).1, (labels n).2.1]
    ended_report_cases n <;> simp <;> first | (intro h; cases h; simp) | trivial

private theorem afterEndStartsSent {merge faulty} (tail : Runner (rules faulty)) (uniform start mail) :
    let r := (configuredReportAfterEndShutdown merge faulty).join tail uniform start mail
    StartSent r 5 3 root ∧ StartSent r 21 9 root := by
  let p := configuredReportAfterEndShutdown merge faulty
  let r := p.join tail uniform start mail
  have before := p.joinBefore tail uniform start mail
  refine ⟨⟨?_, ?_, ?_⟩, ⟨?_, ?_, ?_⟩⟩
  · change timedEvent (r.event 5) = _; rw [(before.2 5 (by decide)).2.1]; cases faulty <;> rfl
  · change (timed (r.state 6)).sent 3 = _; rw [(before.1 6 (by decide)).1]; cases faulty <;> rfl
  · change (world (r.state 6)).daemon.runtimeOutbox 3 = _; rw [(before.1 6 (by decide)).1]; cases faulty <;> rfl
  · change timedEvent (r.event 21) = _; rw [(before.2 21 (by decide)).2.1]; cases faulty <;> rfl
  · change (timed (r.state 22)).sent 9 = _; rw [(before.1 22 (by decide)).1]; cases faulty <;> rfl
  · change (world (r.state 22)).daemon.runtimeOutbox 9 = _; rw [(before.1 22 (by decide)).1]; cases faulty <;> rfl

private theorem afterEndNewStop {merge faulty} (tail : Runner (rules faulty)) (uniform start mail) :
    NewStop ((configuredReportAfterEndShutdown merge faulty).join tail uniform start mail) 30 RootShutdown.receipt := by
  let p := configuredReportAfterEndShutdown merge faulty
  let r := p.join tail uniform start mail
  have before := p.joinBefore tail uniform start mail
  change r.owner 30 = _ ∧ _
  rw [(before.2 30 (by decide)).1]
  refine ⟨(by cases faulty <;> rfl), RootShutdown.working, RootShutdown.parked, ?_, ?_, rfl,
    (by intro h; cases h), rfl, rfl⟩
  · rw [(before.1 30 (by decide)).1]; cases faulty <;> rfl
  · rw [(before.1 31 (by decide)).1]; cases faulty <;> exact RootShutdown.stoppedRow (recordedAfterArchitectEnd merge _)

set_option maxHeartbeats 1400000 in
private theorem afterEndInputFits {merge faulty} (tail : Runner (rules faulty)) (uniform start mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((configuredReportAfterEndShutdown merge faulty).join tail uniform start mail) endInput := by
  let p := configuredReportAfterEndShutdown merge faulty
  let r := p.join tail uniform start mail
  have labels := endLabels tail uniform start mail ticks
  have atEvent (n : Nat) := (labels n).2.1
  have atSender (n : Nat) := (labels n).2.2
  have before := p.joinBefore tail uniform start mail
  obtain ⟨ready, stop, connected⟩ := afterEndRuntimeFits r atEvent
  obtain ⟨agent, controller, dispatch⟩ := afterEndActorFits r labels
  refine ⟨⟨afterEndNativeFits r atEvent, ready, stop, connected, ?_, ?_, ?_, ?_, ?_, agent, ?_, ?_, ?_,
    controller, dispatch, sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, ?_⟩, ?_, ?_, ?_⟩
  · intro n ask seen
    simp only [Seen, atEvent] at seen
    ended_report_cases n <;> simp at seen
    cases seen
    rw [(before.1 11 (by decide)).1]
    cases faulty <;> exact ⟨_, rfl, rfl⟩
  · intro n episode; simp only [Seen, atEvent]; ended_report_cases n <;> simp
  · intro n episode; rw [atEvent]; ended_report_cases n <;> simp
  · intro n id; rw [atEvent]; ended_report_cases n <;> simp
  · intro n; rw [atEvent]; ended_report_cases n <;> simp
  · intro n req; rw [atSender]; ended_report_cases n <;> simp
  · intro n req; rw [atSender]; ended_report_cases n <;> simp
  · intro n req; rw [atSender]; ended_report_cases n <;> simp
  · rw [(before.1 0 (by decide)).1]; cases faulty <;> rfl
  · intro n id seen
    rw [atEvent] at seen
    have arrival : (n = 6 ∧ id = 3) ∨ (n = 22 ∧ id = 9) := by
      ended_report_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrival with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨5, by decide, root, (afterEndStartsSent tail uniform start mail).1⟩
    · exact ⟨21, by decide, root, (afterEndStartsSent tail uniform start mail).2⟩
  · intro n stop seen
    rw [atEvent] at seen
    have arrival : n = 31 ∧ stop = RootShutdown.receipt := by
      ended_report_cases n <;> simp at seen
      exact ⟨rfl, seen.symm⟩
    obtain ⟨rfl, rfl⟩ := arrival
    exact ⟨30, by decide, afterEndNewStop tail uniform start mail⟩
  · intro n req seen
    have arrival : (n = 35 ∧ req = grant) ∨ (n = 38 ∧ req = terminal) := by
      ended_report_cases n <;> simp at seen
      · exact .inl ⟨rfl, seen.symm⟩
      · exact .inr ⟨rfl, seen.symm⟩
    rcases arrival with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · refine ⟨35, Nat.le_refl _, ?_⟩
      rw [(before.1 35 (by decide)).1]; cases faulty <;> intro absent <;> cases absent
    · refine ⟨38, Nat.le_refl _, ?_⟩
      rw [(before.1 38 (by decide)).1]; cases faulty <;> intro absent <;> cases absent

private theorem afterEndStartsAtBoot {merge faulty} (tail : Runner (rules faulty)) (uniform start mail) :
    Boots ((configuredReportAfterEndShutdown merge faulty).join tail uniform start mail) := by
  have state := ((configuredReportAfterEndShutdown merge faulty).joinBefore tail uniform start mail).1 0 (by decide)
  unfold Boots
  rw [state.1, state.2]
  cases faulty <;> refine ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩ <;>
    (intro c absent; cases absent <;> rfl)

private theorem afterEndNoCarry (merge : OpaqueMerge.State) (faulty : Bool) :
    (configuredReportAfterEndShutdown merge faulty).ReleaseCarry := by
  intro n before episode active _
  cases faulty <;> ended_report_cases n <;> first | cases active | omega

#print axioms endLabels
#print axioms afterEndInputFits

set_option maxHeartbeats 1500000 in
/-- The architect actually ends before Dispatch consumes the worker report.
Both arms run from configured boot, fit the same outside script, and join the
same fair suffix schedule after their real stop and receipt settlement. -/
theorem reportAfterArchitectEndOfDurableLife (original : CertifiedOriginal Temporal DurableLife) :
    r12_19_reportAfterArchitectEnd := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let p := configuredReportAfterEndShutdown merge false
  let q := configuredReportAfterEndShutdown merge true
  let s := afterEndFinal merge false
  let t := afterEndFinal merge true
  obtain ⟨a, b, nodes, _, zero, aRuns, bRuns, aFair, bFair⟩ :=
    Policy.pairedFairRun (reportAfterEndPolicy merge false) (reportAfterEndPolicy merge true) rfl 0
  have aStart : a.state 0 = p.state 40 :=
    ((aRuns.2 0).1.trans (atOwnClock s (offset := nodes 0) zero)).trans
      (configuredReportAfterEndShutdownEnds merge false).symm
  have bStart : b.state 0 = q.state 40 :=
    ((bRuns.2 0).1.trans (atOwnClock t (offset := nodes 0) zero)).trans
      (configuredReportAfterEndShutdownEnds merge true).symm
  have aMail : a.sender 0 = p.sender 40 := (aRuns.2 0).2.1
  have bMail : b.sender 0 = q.sender 40 := (bRuns.2 0).2.1
  have aTicks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none :=
    ⟨(aRuns.2 n).2.2.1, (aRuns.2 n).2.2.2.1, (aRuns.2 n).2.2.2.2.1⟩
  have bTicks (n : Nat) : b.owner n = .daemon ∧ b.event n = .fleet .tick ∧ b.senderEvent n = none :=
    ⟨(bRuns.2 n).2.2.1, (bRuns.2 n).2.2.2.1, (bRuns.2 n).2.2.2.2.1⟩
  let good := p.join a aRuns.1 aStart aMail
  let bad := q.join b bRuns.1 bStart bMail
  have aBoot : Boots good := afterEndStartsAtBoot a aRuns.1 aStart aMail
  have bBoot : Boots bad := afterEndStartsAtBoot b bRuns.1 bStart bMail
  have aFit : CausalInputs good endInput := afterEndInputFits a aRuns.1 aStart aMail aTicks
  have bFit : CausalInputs bad endInput := afterEndInputFits b bRuns.1 bStart bMail bTicks
  have aTemporal := p.temporalJoin a aRuns.1 aStart aMail (afterEndNoCarry merge false) aFair
  have bTemporal := q.temporalJoin b bRuns.1 bStart bMail (afterEndNoCarry merge true) bFair
  have aBefore := p.joinBefore a aRuns.1 aStart aMail
  have bBefore := q.joinBefore b bRuns.1 bStart bMail
  have matchScript : MatchedArrivals endInput endInput 28 true :=
    sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)
  have sameArrivals : CausalArrivals good bad endInput endInput := by and_intros <;> intros <;> rfl
  have goodCommit : Seen good 28 (.base (.work (.answer 6))) := by
    unfold Seen; rw [(aBefore.2 28 (by decide)).2.1]; rfl
  have badCommit : Seen bad 28 (.base (.work (.answer 6))) := by
    unfold Seen; rw [(bBefore.2 28 (by decide)).2.1]; rfl
  have absentBefore : (world (bad.state 28)).dispatch.recordedReports 7 = none := by
    rw [(bBefore.1 28 (by decide)).1]; rfl
  have recorded : (world (bad.state 29)).dispatch.recordedReports 7 = some reportProbe.report := by
    rw [(bBefore.1 29 (by decide)).1]; rfl
  have missing : (world (bad.state 29)).dispatch.obligations reportProbe.report.obligation = none := by
    rw [(bBefore.1 29 (by decide)).1]; rfl
  refine ⟨onlyReportFault, original, good, bad, endInput, endInput, 28, reportProbe,
    aBoot, bBoot, aFit, bFit, rfl, matchScript, sameArrivals, ?_, ?_, aTemporal, bTemporal, ?_, ?_, ?_,
    ⟨28, (by decide), badCommit, absentBefore, recorded, missing⟩,
    original good endInput aBoot aFit aTemporal, ?_⟩
  · intro n earlier
    have aAt := aBefore.1 n (by omega)
    have bAt := bBefore.1 n (by omega)
    ended_report_cases n <;> first | exact ⟨aAt.1.trans bAt.1.symm, aAt.2.trans bAt.2.symm⟩ | omega
  · intro n earlier
    have aAt := aBefore.2 n (by omega)
    have bAt := bBefore.2 n (by omega)
    ended_report_cases n <;> first
      | exact ⟨aAt.1.trans bAt.1.symm, aAt.2.1.trans bAt.2.1.symm, aAt.2.2.trans bAt.2.2.symm⟩
      | omega
  · change ¬ LiveOrReplacing (world (good.state 28)) root ∧ _
    have atCut := (aBefore.1 28 (by decide)).1
    exact atCut ▸ queuedAfterArchitectEnd merge
  · change ¬ LiveOrReplacing (world (bad.state 28)) root ∧ _
    have atCut := (bBefore.1 28 (by decide)).1
    exact atCut ▸ queuedAfterArchitectEnd merge
  · refine ⟨28, by decide, goodCommit, ?_, ?_⟩
    · change (world (good.state 29)).dispatch.recordedReports 7 = _
      rw [(aBefore.1 29 (by decide)).1]; rfl
    · change ∃ owed, (world (good.state 29)).dispatch.obligations 8 = some owed ∧ owed.key = root
      rw [(aBefore.1 29 (by decide)).1]
      exact ⟨_, rfl, rfl⟩
  · intro safe
    obtain ⟨owed, current, _⟩ := safe.2.2.1 28 7 reportProbe.report absentBefore recorded
    cases missing.symm.trans current

#print axioms reportAfterArchitectEndOfDurableLife

end Engine.V7.Proofs.R12b.ReportTrace
