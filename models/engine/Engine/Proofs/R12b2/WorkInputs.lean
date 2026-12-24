import Engine.Proofs.R12b2.WorkTail
import Engine.Proofs.R12b2.WorkerActionOrigin
import Engine.Proofs.R12b2.Heartbeat
import Engine.Proofs.R12b2.Violations

namespace Engine.V7.Proofs.R12b2.WorkTail

open Engine.V6 Contracts TimedFleet FairContinuation

private def key : EscalationKey := ⟨0, 0⟩
private def grantRef : RuleRunner.RequestRef := .grant 3
private def terminalRef : RuleRunner.RequestRef := .terminal 21
private def create : TimedFleet.Event := .base (.engine (.engine (.create 0)))
private def decision : TimedFleet.Event := .base (.engine (.engine (.workDecided 9)))
private def report : TimedFleet.Event := .base (.engine (.engine (.reportAuthored 5)))

private def bootEvent (n : Nat) : RuleRunner.Event :=
  if n < 6 then RuleRunner.grantLaunchEvent n else
  match n with
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .openChoice key 9
  | 9 => .fleet decision
  | 10 => .fleet (.base (.work (.enqueue 11 WorkCommit.queuedDuty)))
  | 11 => .fleet (.base (.work (.answer 11)))
  | 12 => .fleet (.worker key 7)
  | 13 => .fleet (.send 7)
  | 14 => .ingress (.ready 7)
  | _ => .acceptReady 7

private def exitEvent : Nat → RuleRunner.Event
  | 0 => .fleet WorkStop.submit
  | 1 => .fleet WorkStop.answer
  | 2 => .ingress (.stopFeed WorkStop.stop)
  | 3 => .applyStop WorkStop.stop
  | 4 => .fleet WorkStop.release
  | 5 => .sender (.offer grantRef)
  | 6 => .sender (.arrive grantRef)
  | 7 => .sender (.receive grantRef)
  | 8 => .sender (.offer terminalRef)
  | 9 => .sender (.arrive terminalRef)
  | 10 => .sender (.receive terminalRef)
  | _ => .fleet .tick

private def bootOwner : Nat → Part
  | 0 | 1 | 3 | 8 | 11 => .dispatch
  | 9 => .agent
  | _ => .daemon

private def exitOwner : Nat → Part
  | 0 | 9 | 10 => .agent
  | 1 | 5 | 8 => .dispatch
  | _ => .daemon

private def exitSender : Nat → Option RuleRunner.SenderAction
  | 5 => some (.offer grantRef)
  | 6 => some (.arrive grantRef)
  | 7 => some (.receive grantRef)
  | 8 => some (.offer terminalRef)
  | 9 => some (.arrive terminalRef)
  | 10 => some (.receive terminalRef)
  | _ => none

def Case.exitAt : Case → Nat
  | .duplicate => 18
  | .report => 20
  | .heartbeat => 18
  | .retention => 24

private def branchEvent (kind : Case) (fault : Bool) : Nat → RuleRunner.Event
  | 16 => match kind with
    | .duplicate => .ingress (.ready 7)
    | .report => .fleet report
    | .heartbeat => .fleet .tick
    | .retention => .fleet .tick
  | 17 => match kind with
    | .duplicate => if fault then .redeliverReady 7 else .discardReady 7
    | .report => .fleet (.base (.work (.enqueue 12 (.deliver 5))))
    | .heartbeat => .workerClock (.heartbeat 7)
    | .retention => .workerClock (.due 7 0)
  | 18 => match kind with
    | .retention => .workerDueSource (.commit 7 0 10)
    | _ => .fleet (.base (.engine (.engine (.attemptEnded 7))))
  | 19 => match kind with | .retention => .fleet .tick | _ => .fleet (.base (.work (.answer 12)))
  | 20 => .fleet RetainedHistory.nudge
  | 21 => .workerClock (.retain 10 RetainedHistory.retained)
  | 22 => .fleet .tick
  | 23 => if fault then .fleet RetainedHistory.nudge else .fleet .tick
  | _ => .fleet .tick

def workEvent (kind : Case) (fault : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 16 then bootEvent n else if n < kind.exitAt then branchEvent kind fault n else exitEvent (n - kind.exitAt)

def workOwner (kind : Case) (n : Nat) : Part :=
  if n < 16 then bootOwner n else if n < kind.exitAt then
    match kind, n with
    | .report, 16 | .heartbeat, 17 => .agent
    | .report, 19 | .retention, 18 | .retention, 21 => .dispatch
    | _, _ => .daemon
  else exitOwner (n - kind.exitAt)

def workSender (kind : Case) (n : Nat) : Option RuleRunner.SenderAction :=
  if n < kind.exitAt then none else exitSender (n - kind.exitAt)

private def exitEntries : Nat → Option Input
  | 0 => some (.agent WorkStop.submit)
  | 2 => some (.stopFeed WorkStop.stop)
  | 6 => some (.senderAccepted grantRef)
  | 9 => some (.senderAccepted terminalRef)
  | _ => none

private def preExitEntries (kind : Case) : Nat → Option Input
  | 0 => some (.dispatch create)
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 9 => some (.agent decision)
  | 14 => some (.ready 7)
  | 16 => match kind with | .duplicate => some (.ready 7) | .report => some (.agent report) | _ => none
  | _ => none

private def entries (kind : Case) (n : Nat) : Option Input :=
  if n < kind.exitAt then preExitEntries kind n else exitEntries (n - kind.exitAt)

def workScript (kind : Case) : InputTrace := sampleScript (entries kind) (fun _ => true) kind.limits

local macro "split_work_sample " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
      _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | rest)

/-- These labels are read back from the composed steps, not an alternate
model of a worker trace. The index cases also fix the transport receipts. -/
theorem prefixWorkLabels (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) (n : Nat) (early : n < kind.cut) :
    (tracePrefix kind fault merge).event n = workEvent kind fault n ∧
    (tracePrefix kind fault merge).owner n = workOwner kind n ∧
    (tracePrefix kind fault merge).senderEvent n = workSender kind n := by
  split_work_sample n <;> cases kind <;> cases fault <;>
    first | exact ⟨rfl, rfl, rfl⟩ | (simp only [Case.cut] at early; omega)

private theorem workNativeFit {rules : Rules} (r : Runner rules) (kind : Case) (fault : Bool)
    (events : ∀ n, r.event n = workEvent kind fault n) : NativeInputsFit r (workScript kind) := by
  constructor
  · intro n entry found
    rw [events] at found
    split_work_sample n <;> cases kind <;> cases fault <;> cases found <;> rfl
  · intro n entry typed found
    rw [events]
    split_work_sample n <;> cases kind <;> cases fault <;> cases found <;> first | rfl | cases typed

private theorem workScriptFits {rules : Rules} (r : Runner rules) (kind : Case) (fault : Bool)
    (events : ∀ n, r.event n = workEvent kind fault n) (owners : ∀ n, r.owner n = workOwner kind n)
    (senders : ∀ n, r.senderEvent n = workSender kind n)
    (configured : (r.state 0).native.limits = some kind.limits) : FitsInputs r (workScript kind) := by
  refine ⟨workNativeFit r kind fault events, ?_, ?_, ?_, ?_,
    ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    sampleScriptDelivers (fun _ _ _ _ => rfl), sampleScriptListed, sampleScriptOrdered, configured⟩
  · intro n id
    rw [events]
    split_work_sample n <;> cases kind <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n stop
    rw [events]
    split_work_sample n <;> cases kind <;> cases fault <;> constructor <;> intro h <;> cases h <;> rfl
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_work_sample n <;> cases kind <;> cases fault <;> cases seen <;>
      first | exact ⟨6, by decide, rfl⟩ | exact ⟨14, by decide, rfl⟩
  · intro n id seen
    unfold Seen at seen
    rw [events] at seen
    split_work_sample n <;> cases kind <;> cases fault <;> cases seen
  · intro n ep seen
    unfold Seen at seen
    rw [events] at seen
    split_work_sample n <;> cases kind <;> cases fault <;> cases seen
  · intro n ep
    rw [events]
    split_work_sample n <;> cases kind <;> cases fault <;> constructor <;> intro h <;> cases h
  · intro n id lost
    rw [events] at lost
    split_work_sample n <;> cases kind <;> cases fault <;> cases lost
  · intro n disconnected
    rw [events] at disconnected
    split_work_sample n <;> cases kind <;> cases fault <;> cases disconnected
  · intro n e sender owner label
    rw [senders] at sender
    rw [owners] at owner
    rw [events] at label
    split_work_sample n <;> cases kind <;> cases fault <;>
      try cases sender <;> try cases owner <;> cases label <;> rfl
  · intro n req arrival
    rw [senders] at arrival
    split_work_sample n <;> cases kind <;> cases arrival <;> rfl
  · intro n req lost
    rw [senders] at lost
    split_work_sample n <;> cases kind <;> cases lost
  · intro n req silent
    rw [senders] at silent
    split_work_sample n <;> cases kind <;> cases silent
  · intro n e controller _
    rw [owners] at controller
    split_work_sample n <;> cases kind <;> cases controller
  · intro n e dispatch seen command
    unfold Seen at seen
    rw [owners] at dispatch
    rw [events] at seen
    split_work_sample n <;> cases kind <;> cases fault <;>
      try cases dispatch <;> cases seen <;> first | rfl | cases command
private theorem workReadyArrivals {rules : Rules} (r : Runner rules) (kind : Case) (fault : Bool)
    (events : ∀ n, r.event n = workEvent kind fault n)
    (architect : StartSent r 5 3 key) (worker : StartSent r 13 7 key) :
    ∀ n id, r.event n = .ingress (.ready id) → ∃ m < n, ∃ k, StartSent r m id k := by
  intro n id inbound
  rw [events] at inbound
  split_work_sample n <;> cases kind <;> cases fault <;> cases inbound <;>
    first | exact ⟨5, by decide, _, architect⟩ | exact ⟨13, by decide, _, worker⟩

private theorem workStopArrivals {rules : Rules} (r : Runner rules) (kind : Case) (fault : Bool)
    (events : ∀ n, r.event n = workEvent kind fault n) (stopped : NewStop r (kind.exitAt + 1) WorkStop.stop) :
    ∀ n stop, r.event n = .ingress (.stopFeed stop) → ∃ m < n, NewStop r m stop := by
  intro n stop inbound
  rw [events] at inbound
  split_work_sample n <;> cases kind <;> cases fault <;> cases inbound <;>
    exact ⟨_, by decide, stopped⟩

private theorem workReplyArrivals {rules : Rules} (r : Runner rules) (kind : Case)
    (grant : RuleRunner.DurableReply (r.state 4) grantRef ≠ none)
    (terminal : RuleRunner.DurableReply (r.state (kind.exitAt + 2)) terminalRef ≠ none) :
    ∀ n req, (workScript kind).at n = some (.senderAccepted req) →
      ∃ m ≤ n, RuleRunner.DurableReply (r.state m) req ≠ none := by
  intro n req arrived
  split_work_sample n <;> cases kind <;> cases arrived <;>
    first | exact ⟨4, by decide, grant⟩ | exact ⟨_, by decide, terminal⟩

/-- Every ready, stop-feed and sender arrival names the actual earlier production. -/
theorem workInputsFit {rules : Rules} (r : Runner rules) (kind : Case) (fault : Bool)
    (events : ∀ n, r.event n = workEvent kind fault n) (owners : ∀ n, r.owner n = workOwner kind n)
    (senders : ∀ n, r.senderEvent n = workSender kind n)
    (configured : (r.state 0).native.limits = some kind.limits)
    (architect : StartSent r 5 3 key) (worker : StartSent r 13 7 key)
    (stopped : NewStop r (kind.exitAt + 1) WorkStop.stop)
    (grant : RuleRunner.DurableReply (r.state 4) grantRef ≠ none)
    (terminal : RuleRunner.DurableReply (r.state (kind.exitAt + 2)) terminalRef ≠ none) :
    CausalInputs r (workScript kind) :=
  ⟨workScriptFits r kind fault events owners senders configured, workReadyArrivals r kind fault events architect worker,
    workStopArrivals r kind fault events stopped, workReplyArrivals r kind grant terminal⟩

private theorem releaseCarry (kind : Case) (fault : Bool) (merge : OpaqueMerge.State) :
    (tracePrefix kind fault merge).ReleaseCarry := by
  intro n early ep active _
  split_work_sample n <;> cases kind <;> cases fault <;> first | omega | cases active

private theorem checkedBootInputs {rules : Rules} (kind : Case) (fault : Bool) (merge : OpaqueMerge.State)
    (r : Runner rules)
    (states : ∀ n ≤ kind.cut, r.state n = (tracePrefix kind fault merge).state n)
    (initialSender : r.sender 0 = {})
    (events : ∀ n, r.event n = workEvent kind fault n)
    (owners : ∀ n, r.owner n = workOwner kind n)
    (senders : ∀ n, r.senderEvent n = workSender kind n) : Boots r ∧ CausalInputs r (workScript kind) := by
  have atBoot := states 0 (Nat.zero_le _)
  have boot : Boots r := by
    unfold Boots
    rw [atBoot]
    cases kind <;> cases fault <;>
      exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro c h; cases h), (by intro c h; cases h), initialSender, rfl⟩
  have configured : (r.state 0).native.limits = some kind.limits := by rw [atBoot]; cases kind <;> cases fault <;> rfl
  have architect : StartSent r 5 3 key := by
    have sent := states 6 (by cases kind <;> decide)
    unfold StartSent Seen
    rw [events, sent]
    cases kind <;> cases fault <;> exact ⟨rfl, rfl, rfl⟩
  have worker : StartSent r 13 7 key := by
    have sent := states 14 (by cases kind <;> decide)
    unfold StartSent Seen
    rw [events, sent]
    cases kind <;> cases fault <;> exact ⟨rfl, rfl, rfl⟩
  have stopping := states (kind.exitAt + 1) (by cases kind <;> decide)
  have stopped := states (kind.exitAt + 2) (by cases kind <;> decide)
  have committed : NewStop r (kind.exitAt + 1) WorkStop.stop := by
    let root : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
    unfold NewStop
    rw [owners, stopping, stopped]
    cases kind <;> cases fault <;> exact ⟨rfl, root, root.withStop key (.person 0),
      rfl, rfl, rfl, (by intro bad; cases bad), rfl, rfl⟩
  have grant : RuleRunner.DurableReply (r.state 4) grantRef ≠ none := by
    rw [states 4 (by cases kind <;> decide)]
    cases kind <;> cases fault <;> intro h <;> cases h
  have terminal : RuleRunner.DurableReply (r.state (kind.exitAt + 2)) terminalRef ≠ none := by
    rw [stopped]
    cases kind <;> cases fault <;> intro h <;> cases h
  exact ⟨boot, workInputsFit r kind fault events owners senders configured architect worker committed grant terminal⟩

structure WorkPair (kind : Case) (merge : OpaqueMerge.State) where
  good : Runner (kind.rules false)
  bad : Runner (kind.rules true)
  goodBoot : Boots good
  badBoot : Boots bad
  goodInputs : CausalInputs good (workScript kind)
  badInputs : CausalInputs bad (workScript kind)
  fixedFault : bad.originalUntil = 0
  fairGood : Temporal good
  fairBad : Temporal bad
  states : ∀ n ≤ kind.cut,
    good.state n = (tracePrefix kind false merge).state n ∧ bad.state n = (tracePrefix kind true merge).state n ∧
    good.sender n = (tracePrefix kind false merge).sender n ∧ bad.sender n = (tracePrefix kind true merge).sender n
  labels : ∀ n,
    good.event n = workEvent kind false n ∧ bad.event n = workEvent kind true n ∧
    good.owner n = workOwner kind n ∧ bad.owner n = workOwner kind n ∧
    good.senderEvent n = workSender kind n ∧ bad.senderEvent n = workSender kind n

/-- The complete matched work histories share their sampled input script.
After genuine stop, retirement, release and transport receipt, the paired
clock scheduler covers every remaining actual service opportunity. -/
theorem matchedWorkPair (kind : Case) (merge : OpaqueMerge.State) : Nonempty (WorkPair kind merge) := by
  obtain ⟨a, b, fairA, fairB, _, fixed, states, before, after, _⟩ :=
    Contracts.Proofs.R12b2.joinSettledPair (tracePrefix kind false merge) (tracePrefix kind true merge)
      (workSettledTail kind false merge) (workSettledTail kind true merge)
      ⟨rfl, rfl⟩ ⟨rfl, rfl⟩ (releaseCarry kind false merge) (releaseCarry kind true merge)
  have labels (n : Nat) : a.event n = workEvent kind false n ∧ b.event n = workEvent kind true n ∧
      a.owner n = workOwner kind n ∧ b.owner n = workOwner kind n ∧
      a.senderEvent n = workSender kind n ∧ b.senderEvent n = workSender kind n := by
    by_cases early : n < kind.cut
    · obtain ⟨ae, ao, as⟩ := prefixWorkLabels kind false merge n early
      obtain ⟨be, bo, bs⟩ := prefixWorkLabels kind true merge n early
      obtain ⟨al, bl, ap, bp, ad, bd⟩ := before n early
      exact ⟨al.trans ae, bl.trans be, ap.trans ao, bp.trans bo, ad.trans as, bd.trans bs⟩
    · have idx : n = kind.cut + (n - kind.cut) := by omega
      have quiet : workEvent kind false n = .fleet .tick ∧ workEvent kind true n = .fleet .tick ∧
          workOwner kind n = .daemon ∧ workSender kind n = none := by
        split_work_sample n <;> cases kind <;>
          first | exact ⟨rfl, rfl, rfl, rfl⟩ | (simp only [Case.cut] at early; omega)
      rw [quiet.1, quiet.2.1, quiet.2.2.1, quiet.2.2.2]
      simpa only [← idx] using after (n - kind.cut)
  have bootSenderA : a.sender 0 = {} := by
    rw [(states 0 (Nat.zero_le _)).2.2.1]
    cases kind <;> rfl
  have bootSenderB : b.sender 0 = {} := by
    rw [(states 0 (Nat.zero_le _)).2.2.2]
    cases kind <;> rfl
  obtain ⟨bootA, causalA⟩ := checkedBootInputs kind false merge a (fun n le => (states n le).1)
    bootSenderA (fun n => (labels n).1) (fun n => (labels n).2.2.1) (fun n => (labels n).2.2.2.2.1)
  obtain ⟨bootB, causalB⟩ := checkedBootInputs kind true merge b (fun n le => (states n le).2.1)
    bootSenderB (fun n => (labels n).2.1) (fun n => (labels n).2.2.2.1) (fun n => (labels n).2.2.2.2.2)
  exact ⟨⟨a, b, bootA, bootB, causalA, causalB, fixed, fairA, fairB, states, labels⟩⟩

private def dispatchTurn : WorkerTurn := ⟨key, WorkCommit.workKey, WorkCommit.workRequest, 7, 0⟩

def Case.triggerAt : Case → Nat
  | .duplicate => 15
  | .report => 19
  | .heartbeat => 17
  | .retention => 21

private def SharedWorkCut (kind : Case) (merge : OpaqueMerge.State) : Prop :=
  ∀ n ≤ kind.triggerAt,
    (tracePrefix kind false merge).state n = (tracePrefix kind true merge).state n ∧
    (tracePrefix kind false merge).sender n = (tracePrefix kind true merge).sender n

private theorem duplicateSharedCut (merge : OpaqueMerge.State) : SharedWorkCut .duplicate merge := by
  intro n early
  change n ≤ 15 at early
  split_work_sample n <;> first | omega | exact ⟨rfl, rfl⟩

private theorem reportSharedCut (merge : OpaqueMerge.State) : SharedWorkCut .report merge := by
  intro n early
  change n ≤ 19 at early
  split_work_sample n <;> first | omega | exact ⟨rfl, rfl⟩

private theorem heartbeatSharedCut (merge : OpaqueMerge.State) : SharedWorkCut .heartbeat merge :=
  fun _ early => WorkerClockControls.heartbeatSharedCut merge early

private theorem retentionSharedCut (merge : OpaqueMerge.State) : SharedWorkCut .retention merge := by
  intro n early
  have le : n ≤ 23 := Nat.le_trans early (by decide : 21 ≤ 23)
  obtain ⟨a, sa⟩ := RetainedHistory.retentionStateFrame false merge le
  obtain ⟨b, sb⟩ := RetainedHistory.retentionStateFrame true merge le
  exact ⟨a.trans b.symm, sa.trans sb.symm⟩

private theorem earlyWorkLabel (kind : Case) (n : Nat) (early : n < kind.triggerAt) :
    workEvent kind false n = workEvent kind true n := by
  by_cases boot : n < 16
  · simp only [workEvent, ite_eq_left boot]
  · obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_gt boot)
    cases kind <;>
      rcases offset with _ | _ | _ | _ | _ | offset <;>
      first | rfl | (simp only [Case.triggerAt] at early; omega)

/-- Both runs agree before the selected observation and share all inputs. -/
theorem WorkPair.controlFrame {kind : Case} {merge : OpaqueMerge.State} (pair : WorkPair kind merge) (temporal : Bool) :
    MatchedArrivals (workScript kind) (workScript kind) kind.triggerAt temporal ∧
    CausalArrivals pair.good pair.bad (workScript kind) (workScript kind) ∧
    (∀ n ≤ kind.triggerAt, pair.good.state n = pair.bad.state n ∧ pair.good.sender n = pair.bad.sender n) ∧
    (∀ n < kind.triggerAt, pair.good.owner n = pair.bad.owner n ∧ pair.good.event n = pair.bad.event n ∧
      pair.good.senderEvent n = pair.bad.senderEvent n) := by
  refine ⟨sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl),
    ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
       fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩, ?_, ?_⟩
  · intro n early
    have le : n ≤ kind.cut := Nat.le_trans early (by cases kind <;> decide)
    obtain ⟨a, b, sa, sb⟩ := pair.states n le
    have shared : SharedWorkCut kind merge := by
      cases kind
      · exact duplicateSharedCut merge
      · exact reportSharedCut merge
      · exact heartbeatSharedCut merge
      · exact retentionSharedCut merge
    exact ⟨a.trans ((shared n early).1.trans b.symm), sa.trans ((shared n early).2.trans sb.symm)⟩
  · intro n early
    obtain ⟨a, b, pa, pb, sa, sb⟩ := pair.labels n
    exact ⟨pa.trans pb.symm, a.trans ((earlyWorkLabel kind n early).trans b.symm), sa.trans sb.symm⟩

#print axioms WorkPair.controlFrame

/-- The mutant's two observed receipts name the same durable work.
The unchanged runner's receipt theorem supplies global uniqueness. -/
theorem matchedDuplicateReceipts (merge : OpaqueMerge.State) :
    ∃ pair : WorkPair .duplicate merge,
      let g := project pair.good (workScript .duplicate)
      let b := project pair.bad (workScript .duplicate)
      (world (pair.good.state 15)).dispatch.decided 9 ≠ none ∧
      (world (pair.bad.state 15)).dispatch.decided 9 ≠ none ∧
      g.actionOf 0 9 (.worker WorkCommit.workKey) ∧ b.actionOf 0 9 (.worker WorkCommit.workKey) ∧
      g.actionReceipt 15 0 (.worker WorkCommit.workKey) ∧
      (∀ n, g.actionReceipt n 0 (.worker WorkCommit.workKey) → n = 15) ∧
      b.actionReceipt 15 0 (.worker WorkCommit.workKey) ∧
      b.actionReceipt 17 0 (.worker WorkCommit.workKey) ∧ ¬ WorkRecord pair.bad b := by
  obtain ⟨pair⟩ := matchedWorkPair .duplicate merge
  let g := project pair.good (workScript .duplicate)
  let b := project pair.bad (workScript .duplicate)
  have goodAt := (pair.states 15 (by decide)).1
  have goodNext := (pair.states 16 (by decide)).1
  have badAt := (pair.states 15 (by decide)).2.1
  have badNext := (pair.states 16 (by decide)).2.1
  have first : g.actionReceipt 15 0 (.worker WorkCommit.workKey) := by
    change (world (pair.good.state 15)).workerDispatchAt (world (pair.good.state 16)) 0 WorkCommit.workKey
    rw [goodAt, goodNext]
    exact ⟨dispatchTurn, rfl, rfl, rfl⟩
  have real : b.actionReceipt 15 0 (.worker WorkCommit.workKey) := by
    change (world (pair.bad.state 15)).workerDispatchAt (world (pair.bad.state 16)) 0 WorkCommit.workKey
    rw [badAt, badNext]
    exact ⟨dispatchTurn, rfl, rfl, rfl⟩
  have double : b.actionReceipt 17 0 (.worker WorkCommit.workKey) := by
    change (world (pair.bad.state 17)).workerDispatchAt (world (pair.bad.state 18)) 0 WorkCommit.workKey
    rw [(pair.states 17 (by decide)).2.1, (pair.states 18 (by decide)).2.1]
    exact ⟨dispatchTurn, rfl, rfl, rfl⟩
  refine ⟨pair, ?_, ?_, ?_, ?_, first, ?_, real, double,
    Engine.V7.Proofs.R12b2.doubleReceiptRefutesWorkRecord (by decide) real double⟩
  · rw [goodAt]; intro h; cases h
  · rw [badAt]; intro h; cases h
  · refine ⟨15, ⟨0, 3, key, 0, WorkCommit.workKey, WorkCommit.workRequest⟩, ?_, rfl, rfl⟩
    change (world (pair.good.state 15)).agents.decisions 9 = some _
    rw [goodAt]; rfl
  · refine ⟨15, ⟨0, 3, key, 0, WorkCommit.workKey, WorkCommit.workRequest⟩, ?_, rfl, rfl⟩
    change (world (pair.bad.state 15)).agents.decisions 9 = some _
    rw [badAt]; rfl
  · exact fun n h => Engine.V7.Proofs.R12b2.originalWorkerActionOnce pair.good (workScript .duplicate) pair.goodBoot h first

private def lateReport : AuthoredReport := ⟨key, 7, 10, .workReady, 0, WorkCommit.workKey, 5⟩

private def lateTrigger {rules : Rules} (r : Runner rules) : Prop :=
  (world (r.state 19)).agents.reports 5 = some lateReport ∧
  (world (r.state 19)).dispatch.recordedReports 5 = none ∧
  (world (r.state 19)).daemon.attempts 7 = some ⟨key, .worker, .ended⟩ ∧
  (world (r.state 19)).dispatch.acceptedLate 5 ≠ some lateReport

theorem matchedLateReportEffects (merge : OpaqueMerge.State) :
    ∃ pair : WorkPair .report merge, lateTrigger pair.good ∧ lateTrigger pair.bad ∧
      (world (pair.good.state 20)).dispatch.recordedReports 5 = none ∧
      (world (pair.bad.state 20)).dispatch.recordedReports 5 = some lateReport ∧
      ¬ WorkRecord pair.bad (project pair.bad (workScript .report)) := by
  obtain ⟨pair⟩ := matchedWorkPair .report merge
  have good : lateTrigger pair.good := by
    unfold lateTrigger
    rw [(pair.states 19 (by decide)).1]
    exact ⟨rfl, rfl, rfl, by intro h; cases h⟩
  have bad : lateTrigger pair.bad := by
    unfold lateTrigger
    rw [(pair.states 19 (by decide)).2.1]
    exact ⟨rfl, rfl, rfl, by intro h; cases h⟩
  have rejected : (world (pair.good.state 20)).dispatch.recordedReports 5 = none := by
    rw [(pair.states 20 (by decide)).1]; rfl
  have accepted : (world (pair.bad.state 20)).dispatch.recordedReports 5 = some lateReport := by
    rw [(pair.states 20 (by decide)).2.1]; rfl
  exact ⟨pair, good, bad, rejected, accepted,
    Engine.V7.Proofs.R12b2.unapprovedEndedReportRefutesWorkRecord bad.2.1 accepted bad.2.2.1 bad.2.2.2⟩

/-- Both fair runs take the same live worker heartbeat at the same clock
sample. Only the selected fault resets its recorded progress clock. -/
theorem matchedHeartbeatClock (merge : OpaqueMerge.State) :
    ∃ pair : WorkPair .heartbeat merge,
      (world (pair.good.state 17)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      (world (pair.bad.state 17)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
      (project pair.good (workScript .heartbeat)).stillWorking 17 7 ∧
      (project pair.bad (workScript .heartbeat)).stillWorking 17 7 ∧
      (world (pair.good.state 17)).daemon.clocks 7 = some 0 ∧
      (world (pair.bad.state 17)).daemon.clocks 7 = some 0 ∧
      (world (pair.good.state 18)).daemon.clocks 7 = some 0 ∧
      (world (pair.bad.state 18)).daemon.clocks 7 = some 1 ∧
      ¬ Deadlines pair.bad (project pair.bad (workScript .heartbeat)) := by
  obtain ⟨pair⟩ := matchedWorkPair .heartbeat merge
  have running : (world (pair.bad.state 17)).daemon.attempts 7 = some ⟨key, .worker, .running⟩ := by
    rw [(pair.states 17 (by decide)).2.1]; rfl
  have beat : (project pair.bad (workScript .heartbeat)).stillWorking 17 7 := (pair.labels 17).2.1
  have changed : (world (pair.bad.state 18)).daemon.clocks 7 ≠ (world (pair.bad.state 17)).daemon.clocks 7 := by
    rw [(pair.states 18 (by decide)).2.1, (pair.states 17 (by decide)).2.1]
    intro same
    cases same
  exact ⟨pair, (by rw [(pair.states 17 (by decide)).1]; rfl), running,
    (pair.labels 17).1, beat, (by rw [(pair.states 17 (by decide)).1]; rfl),
    (by rw [(pair.states 17 (by decide)).2.1]; rfl), (by rw [(pair.states 18 (by decide)).1]; rfl),
    (by rw [(pair.states 18 (by decide)).2.1]; rfl),
    Engine.V7.Proofs.R12b2.changedHeartbeatRefutesDeadlines running beat changed⟩

#print axioms matchedHeartbeatClock

private theorem retentionFromLabels {rules : Rules} (r : Runner rules) (fault : Bool) (merge : OpaqueMerge.State)
    (states : ∀ n ≤ 35, r.state n = (tracePrefix .retention fault merge).state n)
    (events : ∀ n, r.event n = workEvent .retention fault n) :
    RetainedOn r (project r (workScript .retention)) 21 10 RetainedHistory.owed 3 := by
  have limits : r.limits = RetainedHistory.limits := by
    unfold Runner.limits
    rw [states 0 (by decide)]
    cases fault <;> rfl
  have before := states 21 (by decide)
  have after := states 22 (by decide)
  refine ⟨RetainedHistory.retained, ?_, rfl, rfl, (by decide), ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
  · simp only [project, events 21] <;> rfl
  · rw [before]; cases fault <;> exact ⟨rfl, rfl⟩
  · rw [before]; cases fault <;> rfl
  · rw [before]; cases fault <;> rfl
  · rw [before]; cases fault <;> rfl
  · exact ⟨2, by rw [before]; cases fault <;> rfl⟩
  · refine ⟨18, by decide, 0, ?_⟩
    simp only [project, events 18, states 19 (by decide)]
    cases fault <;> rfl
  · change (r.state 21).native.spent 7 < r.limits.workerBudget 0
    rw [before, limits]
    cases fault <;> exact (show 2 < 4 from by decide)
  · rw [after]; cases fault <;> rfl
  · rw [after]; cases fault <;> rfl
  · rw [before, after]; cases fault <;> rfl

/-- Both runs retain the same worker under the same open deadline.
Only the selected mutant takes a second nudge. -/
theorem matchedRetentionNudge (merge : OpaqueMerge.State) :
    ∃ pair : WorkPair .retention merge,
      RetainedOn pair.good (project pair.good (workScript .retention)) 21 10 RetainedHistory.owed 3 ∧
      RetainedOn pair.bad (project pair.bad (workScript .retention)) 21 10 RetainedHistory.owed 3 ∧
      (∀ m > 21, ¬ Nudged pair.good m 10 ∧ (project pair.good (workScript .retention)).retained m 10 = none) ∧
      Nudged pair.bad 23 10 ∧
      (world (pair.bad.state 23)).dispatch.obligations 10 = some RetainedHistory.owed ∧
      ¬ Deadlines pair.bad (project pair.bad (workScript .retention)) := by
  obtain ⟨pair⟩ := matchedWorkPair .retention merge
  have renudged : Nudged pair.bad 23 10 := by unfold Nudged Seen; rw [(pair.labels 23).2.1]; rfl
  have same : (world (pair.bad.state 23)).dispatch.obligations 10 = some RetainedHistory.owed := by
    rw [(pair.states 23 (by decide)).2.1]; rfl
  refine ⟨pair, retentionFromLabels pair.good false merge (fun n le => (pair.states n le).1)
    (fun n => (pair.labels n).1), retentionFromLabels pair.bad true merge (fun n le => (pair.states n le).2.1)
    (fun n => (pair.labels n).2.1), ?_, renudged, same, ?_⟩
  · intro m later
    unfold Nudged Seen
    simp only [project, (pair.labels m).1]
    split_work_sample m <;> first | omega | exact ⟨(by intro h; cases h), rfl⟩
  · have earlier : Nudged pair.bad 20 10 := by unfold Nudged Seen; rw [(pair.labels 20).2.1]; rfl
    have owed : (world (pair.bad.state 20)).dispatch.obligations 10 = some RetainedHistory.owed := by
      rw [(pair.states 20 (by decide)).2.1]; rfl
    exact Engine.V7.Proofs.R12b2.repeatedNudgeRefutesDeadlines (by decide : 20 < 23) owed same earlier renudged

#print axioms matchedRetentionNudge

#print axioms matchedDuplicateReceipts
#print axioms matchedLateReportEffects
#print axioms matchedWorkPair
#print axioms prefixWorkLabels
#print axioms workInputsFit

private theorem fleetFaultSingle (variant : Audit.Variant) (differs : variant ≠ .original) :
    SingleFault { fleet := variant } := by
  unfold SingleFault
  refine Or.inl ⟨differs, ?_⟩
  intro q member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl <;>
    exact fun same => same rfl

/-- Row 22's selected late-report fault on the fitted pair. The universal
`WorkRecord` certificate is the caller's, from the owning proof lanes. -/
theorem exactLateUnapproved (merge : OpaqueMerge.State)
    (original : CertifiedOriginal Temporal WorkRecord) : r12_22_lateUnapproved := by
  obtain ⟨pair, good, bad, rejected, accepted, fails⟩ := matchedLateReportEffects merge
  obtain ⟨matched, causal, states, labels⟩ := pair.controlFrame false
  exact ⟨fleetFaultSingle _ (by intro h; cases h), original, pair.good, pair.bad,
    workScript .report, workScript .report, 19, (5, lateReport),
    pair.goodBoot, pair.badBoot, pair.goodInputs, pair.badInputs, pair.fixedFault, matched, causal,
    states, labels, pair.fairGood, pair.fairBad, good, bad, rejected, accepted,
    original pair.good _ pair.goodBoot pair.goodInputs pair.fairGood, fails⟩

/-- Row 22's selected duplicate-dispatch fault on the fitted pair: the
original has one receipt for the work, the mutant two. -/
theorem exactDoubleAction (merge : OpaqueMerge.State)
    (original : CertifiedOriginal Temporal WorkRecord) :
    r12_22_doubleAction (Case.duplicate.rules true) := by
  obtain ⟨pair, decidedGood, decidedBad, ofGood, ofBad, first, once, real, double, fails⟩ :=
    matchedDuplicateReceipts merge
  obtain ⟨matched, causal, states, labels⟩ := pair.controlFrame false
  exact ⟨fleetFaultSingle _ (by intro h; cases h), original, pair.good, pair.bad,
    workScript .duplicate, workScript .duplicate, 15, (0, 9, .worker WorkCommit.workKey),
    pair.goodBoot, pair.badBoot, pair.goodInputs, pair.badInputs, pair.fixedFault, matched, causal,
    states, labels, pair.fairGood, pair.fairBad, ⟨decidedGood, ofGood⟩, ⟨decidedBad, ofBad⟩,
    ⟨15, Nat.le_refl _, first, once⟩, ⟨15, Nat.le_refl _, 17, by decide, real, double⟩,
    original pair.good _ pair.goodBoot pair.goodInputs pair.fairGood, fails⟩

#print axioms exactLateUnapproved
#print axioms exactDoubleAction

end Engine.V7.Proofs.R12b2.WorkTail
