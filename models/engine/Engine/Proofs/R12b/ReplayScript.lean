import Engine.Proofs.R12b.ReplayMailbox

noncomputable section

namespace Engine.V7.Proofs.R12b.ReplayTrace

open Engine.V6 Contracts TimedFleet FairContinuation
open RuleRunner (grantLaunchVerdict DurableReply SenderAction)

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility grantLaunchVerdict)
  | 7 => some (.ready 3)
  | 9 => some .disconnect
  | 10 => some (.agent (.base (.terminal (.submit 4))))
  | 12 => some (.dispatch (.base (.engine (.engine (.resumed 0)))))
  | 16 => some (.dispatch (.base (.admission (.stopWaiting 0))))
  | 19 => some (.senderAccepted (.grant 3))
  | 22 => some (.senderAccepted (.terminal 4))
  | _ => none

def input : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem scriptAt (n : Nat) : input.at n = entries n := by
  simp [input]

theorem matchedReplayScript : MatchedArrivals input input 13 true :=
  sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)

private def label : Nat → RuleRunner.Event
  | 0 => .gap (.fleet (.base (.engine (.engine (.create 0)))))
  | 1 => .eligibility grantLaunchVerdict
  | 2 => .gap (.fleet (.base (.admission (.reserve 3))))
  | 3 => .gap (.fleet (.base (.admission (.reply 3))))
  | 4 => .gap (.reconnect 3)
  | 5 => .gap (.fleet (.start key 3))
  | 6 => .gap (.fleet (.send 3))
  | 7 => .ingress (.ready 3)
  | 8 => .acceptReady 3
  | 9 => .gap .disconnect
  | 10 => .gap (.fleet (.base (.terminal (.submit 4))))
  | 11 => .gap (.fleet (.base (.terminal (.answer 4))))
  | 12 => .gap (.fleet (.base (.engine (.engine (.resumed 0)))))
  | 13 => .gap (.reconnect 5)
  | 14 => .retireOlder 3
  | 15 => .gap (.fleet (.base (.admission (.release 3))))
  | 16 => .gap (.fleet (.base (.admission (.stopWaiting 0))))
  | 17 => .gap (.receive 6)
  | 18 => .sender (.offer (.grant 3))
  | 19 => .sender (.arrive (.grant 3))
  | 20 => .sender (.receive (.grant 3))
  | 21 => .sender (.offer (.terminal 4))
  | 22 => .sender (.arrive (.terminal 4))
  | 23 => .sender (.receive (.terminal 4))
  | _ => .gap (.fleet .tick)

private def actor : Nat → Part
  | 0 | 1 | 3 | 11 | 12 | 16 | 18 | 21 => .dispatch
  | 10 | 22 | 23 => .agent
  | _ => .daemon

private def senderLabel : Nat → Option SenderAction
  | 18 => some (.offer (.grant 3))
  | 19 => some (.arrive (.grant 3))
  | 20 => some (.receive (.grant 3))
  | 21 => some (.offer (.terminal 4))
  | 22 => some (.arrive (.terminal 4))
  | 23 => some (.receive (.terminal 4))
  | _ => none

local macro "sample_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

private theorem prefixLabels (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (before : n < 24) :
    let p := reconnectWithReceipts merge faulty
    p.owner n = actor n ∧ p.event n = label n ∧ p.senderEvent n = senderLabel n := by
  sample_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

/-- If the checked policy stops taking new inputs after the finite common
settlement, the joined trace has exactly the shared early inputs. -/
theorem replayRunTakesOnlyScript {faulty : Bool} {merge : OpaqueMerge.State}
    (tail : Runner (gapRules (selectedGap faulty))) (uniform : tail.originalUntil = 0)
    (atCut : tail.state 0 = commonSettlement merge) (mailbox : tail.sender 0 = mailboxSettled)
    (after : ∀ n, tail.owner n = .daemon ∧ tail.event n = .gap (.fleet .tick) ∧ tail.senderEvent n = none) :
    let p := reconnectWithReceipts merge faulty
    let r := p.join tail uniform atCut mailbox
    ∀ n, r.owner n = actor n ∧ r.event n = label n ∧ r.senderEvent n = senderLabel n := by
  intro p r n
  by_cases before : n < 24
  · have fromPrefix := (p.joinBefore tail uniform atCut mailbox).2 n before
    have marks := prefixLabels merge faulty n before
    exact ⟨fromPrefix.1.trans marks.1, fromPrefix.2.1.trans marks.2.1, fromPrefix.2.2.trans marks.2.2⟩
  · obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_lt before)
    change (p.join tail uniform atCut mailbox).owner (24 + d) = actor (24 + d) ∧
      (p.join tail uniform atCut mailbox).event (24 + d) = label (24 + d) ∧
      (p.join tail uniform atCut mailbox).senderEvent (24 + d) = senderLabel (24 + d)
    rw [p.joinOwnerAtTail tail uniform atCut mailbox d, p.joinEventAtTail tail uniform atCut mailbox d,
      p.joinSenderEventAtTail tail uniform atCut mailbox d]
    have normalized : actor (24 + d) = .daemon ∧ label (24 + d) = .gap (.fleet .tick) ∧
        senderLabel (24 + d) = none := by
      rw [Nat.add_comm 24 d]
      exact ⟨rfl, rfl, rfl⟩
    exact ⟨(after d).1.trans normalized.1.symm, (after d).2.1.trans normalized.2.1.symm,
      (after d).2.2.trans normalized.2.2.symm⟩

attribute [local simp] entries label actor senderLabel nativeInputAt Input.isNativeIntake
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet DispatchCommand RuleRunner.EligibilityVerdict.event

set_option maxHeartbeats 1000000 in
/-- Exact scripted arrivals are checked against the sampled labels and
against the causal send and durable authority replies, not just a list. -/
theorem replayCausalInputs {faulty : Bool} {merge : OpaqueMerge.State}
    (tail : Runner (gapRules (selectedGap faulty))) (uniform : tail.originalUntil = 0)
    (atCut : tail.state 0 = commonSettlement merge) (mailbox : tail.sender 0 = mailboxSettled)
    (after : ∀ n, tail.owner n = .daemon ∧ tail.event n = .gap (.fleet .tick) ∧ tail.senderEvent n = none) :
    CausalInputs ((reconnectWithReceipts merge faulty).join tail uniform atCut mailbox) input := by
  let p := reconnectWithReceipts merge faulty
  let r := p.join tail uniform atCut mailbox
  have marks := replayRunTakesOnlyScript tail uniform atCut mailbox after
  have states := (p.joinBefore tail uniform atCut mailbox).1
  have owns (n : Nat) : r.owner n = actor n := (marks n).1
  have takes (n : Nat) : r.event n = label n := (marks n).2.1
  have senderTakes (n : Nat) : r.senderEvent n = senderLabel n := (marks n).2.2
  change CausalInputs r input
  unfold CausalInputs FitsInputs NativeInputsFit
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩,
    ?_, ?_, ?_⟩
  · intro n entry
    rw [takes]
    sample_cases n <;> simp
  · intro n entry intake
    rw [takes]
    sample_cases n <;> simp <;> (intro h; cases h <;> cases intake)
  · intro n id
    rw [takes]
    sample_cases n <;> simp
  · intro n stop
    rw [takes]
    sample_cases n <;> simp
  · intro n id
    simp only [Seen, takes]
    sample_cases n <;> simp
    intro equal
    subst id
    exact ⟨7, by decide, rfl⟩
  · intro n ask
    simp only [Seen, takes]
    sample_cases n <;> simp
  · intro n e
    simp only [Seen, takes]
    sample_cases n <;> simp
  · intro n e
    rw [takes]
    sample_cases n <;> simp
  · intro n id
    rw [takes]
    sample_cases n <;> simp
  · intro n
    rw [takes]
    sample_cases n <;> simp
  · intro n e
    rw [takes, owns, senderTakes]
    sample_cases n <;> simp
  · intro n req
    rw [senderTakes]
    sample_cases n <;> simp
  · intro n req
    rw [senderTakes]
    sample_cases n <;> simp
  · intro n req
    rw [senderTakes]
    sample_cases n <;> simp
  · intro n e
    rw [owns, takes]
    sample_cases n <;> simp
  · intro n e
    simp only [Seen, takes, owns]
    sample_cases n <;> simp <;> first | (intro equal; cases equal; simp) | trivial
  · exact sampleScriptDelivers (fun _ _ _ _ => rfl)
  · exact sampleScriptListed
  · exact sampleScriptOrdered
  · exact ((states 0 (by decide)).1 ▸ rfl)
  · intro n id
    rw [takes]
    sample_cases n <;> simp
    intro same
    subst id
    refine ⟨6, by decide, key, ?_⟩
    change Seen r 6 (.send 3) ∧ (timed (r.state 7)).sent 3 = some () ∧
      (world (r.state 7)).daemon.runtimeOutbox 3 = some key
    have state7 : r.state 7 = p.state 7 := (states 7 (by decide)).1
    exact ⟨(congrArg timedEvent (takes 6)).trans rfl, state7 ▸ rfl, state7 ▸ rfl⟩
  · intro n stop
    rw [takes]
    sample_cases n <;> simp
  · intro n req
    sample_cases n <;> simp
    · intro same
      subst req
      refine ⟨19, by decide, ?_⟩
      have state19 : r.state 19 = p.state 19 := (states 19 (by decide)).1
      rw [state19]
      intro h
      cases h
    · intro same
      subst req
      refine ⟨22, by decide, ?_⟩
      have state22 : r.state 22 = p.state 22 := (states 22 (by decide)).1
      rw [state22]
      intro h
      cases h

def epochProbe : EpochProbe :=
  ⟨⟨key, .person 0, 1⟩, 3, ⟨key, .architect, .running⟩, ⟨0, 1⟩, 9⟩

/-- Prefix composition retains the actual stop and resume event numbers,
including the old still-running attempt at the reconnect sample. -/
theorem replayJoinedCut {faulty : Bool} {merge : OpaqueMerge.State}
    (tail : Runner (gapRules (selectedGap faulty))) (uniform : tail.originalUntil = 0)
    (initial : tail.state 0 = commonSettlement merge) (sender : tail.sender 0 = mailboxSettled) :
    let r := (reconnectWithReceipts merge faulty).join tail uniform initial sender
    AfterStopResume r 13 epochProbe ∧
      (∃ c, (r.state 13).gap = some c ∧ c.connected = false ∧
        ∃ status epoch, c.observed.issues 0 = some (status, epoch) ∧ epoch < 1) ∧
      r.event 13 = .gap (.reconnect 5) := by
  let p := reconnectWithReceipts merge faulty
  let r := p.join tail uniform initial sender
  let active : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
  let parked := active.withStop key (.person 0)
  let ready := { parked with row := parked.row.edit .todo false }
  have states := (p.joinBefore tail uniform initial sender).1
  have events := (p.joinBefore tail uniform initial sender).2
  have priorStop : NewStop r 11 epochProbe.stop := by
    unfold NewStop
    rw [(events 11 (by decide)).1, (states 11 (by decide)).1, (states 12 (by decide)).1]
    exact ⟨rfl, active, parked, rfl, rfl, rfl, (by intro h; cases h), rfl, rfl⟩
  have priorResume : Seen r 12 (.base (.engine (.engine (.resumed 0)))) := by
    change timedEvent (r.event 12) = _
    rw [(events 12 (by decide)).2.1]
    rfl
  have sentStillRunning : (world (r.state 12)).daemon.attempts 3 = some epochProbe.oldAttempt := by
    rw [(states 12 (by decide)).1]
    rfl
  have source : r.state 13 = resumed merge := (states 13 (by decide)).1.trans rfl
  have reconnect : r.event 13 = .gap (.reconnect 5) := (events 13 (by decide)).2.1.trans rfl
  refine ⟨?_, ?_, reconnect⟩
  · refine ⟨rfl, rfl, rfl, (by decide), ?_, rfl, ⟨ready, ?_, rfl⟩,
      11, 12, (by decide), (by decide), priorStop, sentStillRunning, priorResume⟩
    · rw [source]
      rfl
    · rw [source]
      rfl
  · rw [source]
    exact ⟨_, rfl, rfl, .in_progress, 0, rfl, by decide⟩

theorem replayJoinedObservation {faulty : Bool} {merge : OpaqueMerge.State}
    (tail : Runner (gapRules (selectedGap faulty))) (uniform : tail.originalUntil = 0)
    (initial : tail.state 0 = commonSettlement merge) (sender : tail.sender 0 = mailboxSettled) :
    let r := (reconnectWithReceipts merge faulty).join tail uniform initial sender
    ∃ cursor, (r.state 14).gap = some cursor ∧
      (if faulty then cursor.observed.issues 0 ≠ (GapControls.Snapshot.read (timed (r.state 13))).issues 0
       else cursor.observed.issues 0 = (GapControls.Snapshot.read (timed (r.state 13))).issues 0) := by
  let p := reconnectWithReceipts merge faulty
  let r := p.join tail uniform initial sender
  have states := (p.joinBefore tail uniform initial sender).1
  change ∃ cursor, (r.state 14).gap = some cursor ∧
    (if faulty then cursor.observed.issues 0 ≠ (GapControls.Snapshot.read (timed (r.state 13))).issues 0
     else cursor.observed.issues 0 = (GapControls.Snapshot.read (timed (r.state 13))).issues 0)
  rw [(states 14 (by decide)).1, (states 13 (by decide)).1]
  change ∃ c, (afterReconnect merge faulty).gap = some c ∧
    (if faulty then c.observed.issues 0 ≠ (GapControls.Snapshot.read (resumed merge).fleet).issues 0
      else c.observed.issues 0 = (GapControls.Snapshot.read (resumed merge).fleet).issues 0)
  cases faulty
  · exact ⟨_, rfl, rfl⟩
  · exact ⟨_, rfl, by intro h; cases h⟩

#print axioms replayJoinedCut
#print axioms replayJoinedObservation

#print axioms matchedReplayScript
#print axioms replayRunTakesOnlyScript
#print axioms replayCausalInputs

end Engine.V7.Proofs.R12b.ReplayTrace
