import Engine.AdmissionReleaseControl
import Engine.Proofs.R12b.BlockerFork

namespace Engine.V7.Proofs.R12b.LostSlot

open Engine.V6 Contracts TimedFleet FairContinuation
open RuleRunner (SenderState SenderAction SenderStep RequestRef ReplyPayload)

noncomputable section

def rules (faulty : Bool) : Rules := if faulty then { admission := .dropsStoppedSlotRelease } else Original

def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def parked := row.withStop key .controller

def reservation : Admission.Reservation := ⟨3, key, row.row.basis, .needsGrant⟩
def stop : StopReceipt := ⟨key, .controller, 1⟩
private def stoppedLabel : TimedFleet.Event := stopLabel 0
private def answerLabel : TimedFleet.Event := refusalEdge reservation.id
private def releaseLabel : TimedFleet.Event := .base (.admission (.release reservation.id))
private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def held := RuleRunner.grantLaunchState merge 3

private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def stopped :=
  let w := (world held).stopFamily key row .controller
  capture held stoppedLabel { held.fleet with fleet := { (fleet held) with
    engine := { (fleet held).engine with world := w } } }

private def refused :=
  capture stopped answerLabel { stopped.fleet with fleet := { (fleet stopped) with
    grantReplies := put (fleet stopped).grantReplies reservation.id (some (.refused .noCurrentEligibility)) } }

private def grantRef : RequestRef := .grant 3
private def refusal : ReplyPayload := .grant (.refused .noCurrentEligibility)
private def offered : SenderState := { offered := put (fun _ => none) grantRef (some ()) }
private def arrived : SenderState := { offered with arrived := put offered.arrived grantRef (some ()) }
def receiver : SenderState := {
  arrived with
  reply := put arrived.reply grantRef (some refusal)
  offered := put arrived.offered grantRef none
  arrived := put arrived.arrived grantRef none
  expired := put arrived.expired grantRef none }

private def freed :=
  let w := { (world refused) with daemon := { (world refused).daemon with
    slots := (world refused).daemon.slots.filter (· != reservation.key.issue) } }
  let f : TimedFleet.State := { refused.fleet with fleet := { (fleet refused) with
    engine := { (fleet refused).engine with world := w }
    occupied := (fleet refused).occupied.filter (fun q => q.key.issue != reservation.key.issue) } }
  capture refused releaseLabel f

def settled (faulty : Bool) : RuleRunner.State := if faulty then Settled.atClock refused 1 else freed

private theorem commonFleet {s t : RuleRunner.State} {p e} (faulty : Bool)
    (actual : RuleRunner.Step Original s p (.fleet e) t)
    (guarded : (rules faulty).permitsNativeFleet s e t.fleet) : RuleRunner.Step (rules faulty) s p (.fleet e) t := by
  cases faulty
  · exact actual
  · cases actual with
    | fleet step mode gap permit parent _ drain =>
      exact .fleet _ (.native (Audit.originalStep step)) mode gap permit parent guarded drain
    | admission step mode gap permit parent _ drain =>
      cases step
      · exact .admission _ (.native (by assumption)) mode gap permit parent guarded drain
      · exact .admission _ (.observed (by assumption)) mode gap permit parent guarded drain
      all_goals contradiction
    | parent step mode gap permit _ drain => exact .parent _ step mode gap permit guarded drain
    | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem commonVerdict (faulty : Bool) :
    RuleRunner.Step (rules faulty) (RuleRunner.grantLaunchState merge 1) .dispatch
      (.eligibility RuleRunner.grantLaunchVerdict) (RuleRunner.grantLaunchState merge 2) := by
  have actual := RuleRunner.grantLaunchStep merge 1 (by decide)
  cases faulty
  · exact actual
  · cases actual
    exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption)))
      (by assumption) (by assumption) (by assumption) (by assumption)

private theorem stopActual (faulty : Bool) : RuleRunner.Step (rules faulty) held .dispatch (.fleet stoppedLabel) stopped := by
  obtain ⟨_, step, _, _, _, _, _, _, _, rfl⟩ :=
    stopWaitingPreservesReservation (rules faulty) held 0 row .controller rfl rfl trivial rfl rfl rfl
  exact step

private theorem refusalActual (faulty : Bool) : RuleRunner.Step (rules faulty) stopped .dispatch (.fleet answerLabel) refused := by
  obtain ⟨_, reason, actual, _, _, _, _, _, _, _, rfl, reply⟩ :=
    answerStoppedReservation (rules faulty) stopped reservation parked rfl rfl rfl rfl rfl rfl rfl rfl
  have same : Admission.Reply.refused .noCurrentEligibility = Admission.Reply.refused reason := congrArg Prod.fst reply
  injection same with exactReason
  subst reason
  exact actual

private theorem notWork (id : Nat) : grantRef ≠ .work id := by
  change RequestRef.grant 3 ≠ .work id
  intro impossible
  cases impossible

private theorem offerActual : SenderStep refused {} .dispatch (.offer grantRef) offered :=
  .offer _ _ notWork (by intro h; cases h) (by intro h; cases h) rfl rfl
private theorem arriveActual : SenderStep refused offered .daemon (.arrive grantRef) arrived :=
  .arrive _ _ notWork rfl rfl rfl
private theorem receiveActual : SenderStep refused arrived .daemon (.receive grantRef) receiver :=
  .receive _ _ refusal notWork (by intro h; cases h) rfl rfl rfl rfl

private theorem releaseActual : RuleRunner.Step Original refused .daemon (.fleet releaseLabel) freed := by
  obtain ⟨_, taken, _, _, _, rfl⟩ := releaseRefusedReservation Original refused reservation
    .noCurrentEligibility (List.mem_cons_self ..) rfl (by decide) rfl rfl rfl
  exact taken

private theorem retainsActual : RuleRunner.Step (rules true) refused .daemon (.fleet .tick) (settled true) := by
  have tick := Settled.nextClock refused (rules true) 0 rfl rfl rfl rfl (fun _ _ absent => by cases absent)
  exact tick

private def samples (faulty : Bool) : Nat → RuleRunner.State
  | 0 => RuleRunner.grantLaunchState merge 0
  | 1 => RuleRunner.grantLaunchState merge 1
  | 2 => RuleRunner.grantLaunchState merge 2
  | 3 => held
  | 4 => stopped
  | 5 | 6 | 7 | 8 => refused
  | _ => settled faulty

def labels (faulty : Bool) : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => .fleet stoppedLabel
  | 4 => .fleet answerLabel
  | 5 => .sender (.offer grantRef)
  | 6 => .sender (.arrive grantRef)
  | 7 => .sender (.receive grantRef)
  | 8 => if faulty then .fleet .tick else .fleet releaseLabel
  | _ => .fleet .tick

def owners : Nat → Part
  | 0 | 1 | 3 | 4 | 5 => .dispatch
  | _ => .daemon

def signal : Nat → Option SenderAction
  | 5 => some (.offer grantRef)
  | 6 => some (.arrive grantRef)
  | 7 => some (.receive grantRef)
  | _ => none

private def mailbox : Nat → SenderState
  | 6 => offered
  | 7 => arrived
  | _ + 8 => receiver
  | _ => {}

private theorem valid (faulty : Bool) (n : Nat) (inside : n < 9) :
    ComposedStep (rules faulty) (samples faulty n) (mailbox n) (owners n) (labels faulty n)
      (signal n) (samples faulty (n + 1)) (mailbox (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · have actual := commonFleet faulty (RuleRunner.grantLaunchStep merge 0 (by decide))
      (by cases faulty <;> exact ⟨trivial, trivial⟩)
    cases faulty <;> exact ⟨actual, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨commonVerdict _, rfl, Or.inr (Or.inl trivial)⟩
  · have actual := commonFleet faulty (RuleRunner.grantLaunchStep merge 2 (by decide))
      (by cases faulty <;> exact ⟨trivial, trivial⟩)
    cases faulty <;> exact ⟨actual, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨stopActual _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨refusalActual _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, offerActual⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, arriveActual⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, receiveActual⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty
    · exact ⟨releaseActual, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨retainsActual, rfl, Or.inr (Or.inl trivial)⟩
  · omega

/-- Identical configured boot, reservation, stop, refusal, and receipt come
before the fork. Only the original then frees that already-refused slot. -/
def stoppedPrefix (faulty : Bool) : Prefix (rules faulty) 9 :=
  ⟨samples faulty, mailbox, owners, labels faulty, signal, valid faulty⟩

private theorem quietCandidate (faulty : Bool) (i : IssueId) (x : Issue) (route : Admission.Route) :
    ¬ (fleet (settled faulty)).admission.candidate i x route := by
  intro found
  by_cases root : i = 0
  · subst i
    have exactRow : (world (settled faulty)).dispatch.issues 0 = some parked := by cases faulty <;> rfl
    have same := Option.some.inj (found.1.1.symm.trans exactRow)
    subst x
    cases route
    · cases found.2.1
    · rcases found.2.1 with h | h | h | h <;> cases h
  · have matching := found.1.2.2
    cases faulty <;>
      change put (fun _ : IssueId => (none : Option Admission.Eligibility)) 0 (some _) i = some _ at matching
    all_goals simp [put, root] at matching

private theorem quietNoAdmitted (faulty : Bool) (k : EscalationKey) :
    ¬ (fleet (settled faulty)).hasAdmittedSlot k := by
  rintro ⟨res, member, _, live⟩
  cases faulty
  · cases member
  · rcases List.mem_cons.mp member with same | empty
    · subst res
      rcases live with working | ⟨_, committed⟩
      · cases working
      · cases committed
    · cases empty

private theorem answerRecorded (faulty : Bool) (id : Nat) (res : Admission.Reservation)
    (h : (fleet (settled faulty)).grants id = some res) : (fleet (settled faulty)).grantReplies id ≠ none := by
  by_cases exactId : id = 3
  · subst id
    cases faulty <;> (intro absent; cases absent)
  · cases faulty <;> change put (fun _ : Nat => (none : Option Admission.Reservation)) 3 (some _) id = some res at h
    all_goals simp [put, exactId] at h

private theorem mailboxComplete (faulty : Bool) (req : RequestRef)
    (h : RuleRunner.DurableReply (settled faulty) req ≠ none) : receiver.reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id; intro absent; cases absent
    · have absent : RuleRunner.DurableReply (settled faulty) (.grant id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option Admission.Reply)) 3 (some _) id).map ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (h absent).elim
  | work id => cases faulty <;> exact (h rfl).elim
  | terminal id => cases faulty <;> exact (h rfl).elim
  | parent id => cases faulty <;> exact (h rfl).elim

theorem stoppedQuiet (faulty : Bool) : Settled.CutQuiet (settled faulty) receiver := by
  have ledger (i : IssueId) :
      (∃ mode, ((settled faulty).native.drain.ledger (settled faulty).fleet i).phase = .active mode) ∧
      ((settled faulty).native.drain.ledger (settled faulty).fleet i).process = .running := by
    have absent : (settled faulty).native.drain.control i = none := by cases faulty <;> rfl
    unfold NativeDrain.State.ledger
    rw [absent]
    cases (NativeDrain.world (settled faulty).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := ?_, noCandidate := quietCandidate faulty,
    noAdmitted := quietNoAdmitted faulty, noAge := ?_, noRetry := ?_,
    noWake := (fun _ _ waiting => by cases faulty <;> cases waiting),
    askCommitted := (fun _ _ intent => by cases faulty <;> cases intent),
    reportClosed := (fun _ _ found => by cases faulty <;> cases found),
    decisionClosed := (fun _ _ found => by cases faulty <;> cases found),
    workAnswered := (fun _ _ found => by cases faulty <;> cases found),
    noParentPending := ?_, noParentOwed := ?_, noParentChoice := ?_, noParentDecision := ?_,
    noFailure := ?_, noWorkerDue := ?_, noSavedReady := ?_,
    noWorkerCancellation := (fun _ => by cases faulty <;> rfl),
    outcomeRecorded := (fun _ _ impossible => by cases faulty <;> cases impossible),
    recordPublished := (fun _ _ impossible => by cases faulty <;> cases impossible),
    ledgerActive := fun i => (ledger i).1, ledgerRunning := fun i => (ledger i).2,
    grantAnswered := answerRecorded faulty, terminalAnswered := ?_,
    mailReceived := fun req _ => mailboxComplete faulty req,
    notOffered := ?_, notExpired := ?_ }
  all_goals cases faulty <;> first
    | rfl
    | exact ⟨0, rfl⟩
    | exact (fun _ => rfl)
    | exact (fun _ _ => rfl)
    | (intro _ _ missing; cases missing)
    | (intro req; by_cases same : req = grantRef <;> simp [receiver, arrived, offered, put, same])

theorem noStoppedReleaseOffer (n : Nat) : Settled.ReleaseQuiet (rules true) (Settled.atClock (settled true) n) := by
  intro res held next allowed
  rcases List.mem_cons.mp held with equal | empty
  · subst res
    exact (RuleRunner.AdmissionReleaseControl.exactStoppedReservationKeepsOnlyMutantSlot
      (Settled.atClock (settled true) n) next rfl rfl 3 reservation parked stop rfl
      (List.mem_cons_self ..) rfl rfl rfl).2.1 allowed
  · cases empty

#print axioms stoppedQuiet
#print axioms noStoppedReleaseOffer

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 3 => some (.dispatch stoppedLabel)
  | 6 => some (.senderAccepted grantRef)
  | _ => none

def input : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem inputAt (n : Nat) : input.at n = entries n := by simp [input]

theorem sameInput : MatchedArrivals input input 3 true :=
  sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)

local macro "stop_samples " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

@[simp] private theorem launchCreateLabel :
    RuleRunner.grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[simp] private theorem launchVerdictLabel :
    RuleRunner.grantLaunchEvent 1 = .eligibility RuleRunner.grantLaunchVerdict := rfl
@[simp] private theorem launchReserveLabel :
    RuleRunner.grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl

attribute [local simp] entries labels owners signal nativeInputAt Input.isNativeIntake grantRef
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet DispatchCommand RuleRunner.EligibilityVerdict.event
attribute [local simp] stoppedLabel answerLabel releaseLabel stopLabel refusalEdge reservation

private theorem exactLabels {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (stoppedPrefix faulty).join tail uniform initial mail
    ∀ n, r.owner n = owners n ∧ r.event n = labels faulty n ∧ r.senderEvent n = signal n := by
  intro r n
  let p := stoppedPrefix faulty
  by_cases before : n < 9
  · exact (p.joinBefore tail uniform initial mail).2 n before
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_lt before)
    rw [p.joinOwnerAtTail tail uniform initial mail k, p.joinEventAtTail tail uniform initial mail k,
      p.joinSenderEventAtTail tail uniform initial mail k]
    rw [Nat.add_comm 9 k]
    exact ticks k

theorem stoppedInputFits {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((stoppedPrefix faulty).join tail uniform initial mail) input := by
  let p := stoppedPrefix faulty
  let r := p.join tail uniform initial mail
  have obs := exactLabels tail uniform initial mail ticks
  have owner (n : Nat) : r.owner n = owners n := (obs n).1
  have native (n : Nat) : r.event n = labels faulty n := (obs n).2.1
  have sender (n : Nat) : r.senderEvent n = signal n := (obs n).2.2
  have states := (p.joinBefore tail uniform initial mail).1
  change CausalInputs r input
  unfold CausalInputs FitsInputs NativeInputsFit
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩, ?_, ?_, ?_⟩
  · intro n x; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n x source; rw [native]; cases faulty <;> stop_samples n <;> simp <;>
      (intro equal; cases equal <;> cases source)
  · intro n id; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n receipt; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n id; simp only [Seen, native]; cases faulty <;> stop_samples n <;> simp
  · intro n ask; simp only [Seen, native]; cases faulty <;> stop_samples n <;> simp
  · intro n episode; simp only [Seen, native]; cases faulty <;> stop_samples n <;> simp
  · intro n episode; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n id; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n e; rw [native, owner, sender]; cases faulty <;> stop_samples n <;> simp
  · intro n req; rw [sender]; stop_samples n <;> simp
  · intro n req; rw [sender]; stop_samples n <;> simp
  · intro n req; rw [sender]; stop_samples n <;> simp
  · intro n e; rw [owner, native]; cases faulty <;> stop_samples n <;> simp
  · intro n e; simp only [Seen, native, owner]; cases faulty <;> stop_samples n <;> simp <;>
      first | (intro equal; cases equal; simp) | trivial
  · exact sampleScriptDelivers (fun _ _ _ _ => rfl)
  · exact sampleScriptListed
  · exact sampleScriptOrdered
  · exact ((states 0 (by decide)).1 ▸ rfl)
  · intro n id; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n receipt; rw [native]; cases faulty <;> stop_samples n <;> simp
  · intro n req
    stop_samples n <;> simp
    intro equal
    subst req
    refine ⟨6, Nat.le_refl _, ?_⟩
    rw [(states 6 (by decide)).1]
    intro absent
    cases absent

theorem stoppedNewStop {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail) :
    NewStop ((stoppedPrefix faulty).join tail uniform initial mail) 3 stop := by
  let p := stoppedPrefix faulty
  have states := (p.joinBefore tail uniform initial mail).1
  have events := (p.joinBefore tail uniform initial mail).2
  refine ⟨(events 3 (by decide)).1.trans rfl, row, parked, ?_, ?_, rfl, (by intro impossible; cases impossible), rfl, rfl⟩
  · rw [(states 3 (by decide)).1]; rfl
  · rw [(states 4 (by decide)).1]; rfl

#print axioms stoppedInputFits
#print axioms stoppedNewStop
#print axioms sameInput

private def policy (faulty : Bool) : Policy (rules faulty) Nat Unit := by
  cases faulty
  · exact Settled.policy (stoppedQuiet false) .original rfl rfl
  · exact Settled.policyWithRelease (stoppedQuiet true) .lostSlot noStoppedReleaseOffer
      (fun _ => Settled.untrackedTransport _ rfl)

private theorem noActiveRelease (faulty : Bool) : (stoppedPrefix faulty).ReleaseCarry := by
  intro n bound episode active _
  cases faulty <;> stop_samples n <;> first | cases active | omega

private theorem boots {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail) :
    Boots ((stoppedPrefix faulty).join tail uniform initial mail) := by
  have before := ((stoppedPrefix faulty).joinBefore tail uniform initial mail).1 0 (by decide)
  unfold Boots
  rw [before.1, before.2]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

theorem trigger {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail) :
    let r := (stoppedPrefix faulty).join tail uniform initial mail
    reservation ∈ (fleet (r.state 3)).occupied ∧ (fleet (r.state 3)).grantReplies reservation.id = none := by
  intro r
  rw [((stoppedPrefix faulty).joinBefore tail uniform initial mail).1 3 (by decide) |>.1]
  exact ⟨List.mem_cons_self .., rfl⟩

private theorem retained (tail : Runner (rules true)) (uniform initial mail)
    (always : ∀ k, (fleet (tail.state k)).occupied = [reservation]) :
    ∀ n ≥ 3, reservation ∈ (fleet (((stoppedPrefix true).join tail uniform initial mail).state n)).occupied := by
  intro n afterStop
  let p := stoppedPrefix true
  by_cases early : n ≤ 9
  · rw [(p.joinBefore tail uniform initial mail).1 n early |>.1]
    stop_samples n <;> first | omega | exact List.mem_cons_self ..
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (show 9 ≤ n by omega)
    rw [p.joinStateAtTail tail uniform initial mail k, always k]
    exact List.mem_cons_self ..

private theorem neverReturns (tail : Runner Original) (uniform initial mail)
    (always : ∀ k, (fleet (tail.state k)).occupied = []) :
    ∀ n ≥ 9, reservation ∉ (fleet (((stoppedPrefix false).join tail uniform initial mail).state n)).occupied := by
  intro n after
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  rw [(stoppedPrefix false).joinStateAtTail tail uniform initial mail k, always k]
  intro absent
  cases absent

/-- Both runs are fair, including the refusal of the still-outstanding
request. The selected run fails only to return the stopped reservation. -/
theorem stoppedSlotMatchedRuns :
    ∃ (good : Runner Original) (bad : Runner (rules true)),
      Boots good ∧ Boots bad ∧ CausalInputs good input ∧ CausalInputs bad input ∧ bad.originalUntil = 0 ∧
      MatchedArrivals input input 3 true ∧ CausalArrivals good bad input input ∧
      (∀ n ≤ 3, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 3, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      Temporal good ∧ Temporal bad ∧
      (reservation ∈ (fleet (good.state 3)).occupied ∧ (fleet (good.state 3)).grantReplies reservation.id = none) ∧
      (reservation ∈ (fleet (bad.state 3)).occupied ∧ (fleet (bad.state 3)).grantReplies reservation.id = none) ∧
      NewStop good 3 stop ∧ NewStop bad 3 stop ∧
      (∀ n ≥ 9, reservation ∉ (fleet (good.state n)).occupied) ∧
      (∀ n ≥ 3, reservation ∈ (fleet (bad.state n)).occupied) := by
  obtain ⟨a, b, _, _, start, ga, ba, aFair, bFair⟩ := Policy.pairedFairRun (policy false) (policy true) rfl 0
  have aAt : a.state 0 = (stoppedPrefix false).state 9 := by
    have initial := (ga.2 0).1
    rw [start] at initial
    exact initial
  have bAt : b.state 0 = (stoppedPrefix true).state 9 := by
    have initial := (ba.2 0).1
    rw [start] at initial
    exact initial
  have aMail : a.sender 0 = (stoppedPrefix false).sender 9 := (ga.2 0).2.1
  have bMail : b.sender 0 = (stoppedPrefix true).sender 9 := (ba.2 0).2.1
  have aTicks (n : Nat) : a.owner n = .daemon ∧ a.event n = .fleet .tick ∧ a.senderEvent n = none := by
    obtain ⟨_, _, owner, event, sender, _⟩ := ga.2 n
    exact ⟨owner, event, sender⟩
  have bTicks (n : Nat) : b.owner n = .daemon ∧ b.event n = .fleet .tick ∧ b.senderEvent n = none := by
    obtain ⟨_, _, owner, event, sender, _⟩ := ba.2 n
    exact ⟨owner, event, sender⟩
  have aSlots (n : Nat) : (fleet (a.state n)).occupied = [] := by rw [(ga.2 n).1]; rfl
  have bSlots (n : Nat) : (fleet (b.state n)).occupied = [reservation] := by rw [(ba.2 n).1]; rfl
  let good := (stoppedPrefix false).join a ga.1 aAt aMail
  let bad := (stoppedPrefix true).join b ba.1 bAt bMail
  refine ⟨good, bad, boots a ga.1 aAt aMail, boots b ba.1 bAt bMail, stoppedInputFits a ga.1 aAt aMail aTicks,
    stoppedInputFits b ba.1 bAt bMail bTicks, rfl, sameInput, ?_, ?_, ?_,
    (stoppedPrefix false).temporalJoin a ga.1 aAt aMail (noActiveRelease false) aFair,
    (stoppedPrefix true).temporalJoin b ba.1 bAt bMail (noActiveRelease true) bFair,
    trigger a ga.1 aAt aMail, trigger b ba.1 bAt bMail, stoppedNewStop a ga.1 aAt aMail,
    stoppedNewStop b ba.1 bAt bMail, neverReturns a ga.1 aAt aMail aSlots, retained b ba.1 bAt bMail bSlots⟩
  · exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
      fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩
  · intro n h
    have first := ((stoppedPrefix false).joinBefore a ga.1 aAt aMail).1 n (by omega)
    have other := ((stoppedPrefix true).joinBefore b ba.1 bAt bMail).1 n (by omega)
    rcases n with _ | _ | _ | _ | excess
    all_goals first | exact ⟨first.1.trans other.1.symm, first.2.trans other.2.symm⟩ | omega
  · intro n h
    have first := ((stoppedPrefix false).joinBefore a ga.1 aAt aMail).2 n (by omega)
    have other := ((stoppedPrefix true).joinBefore b ba.1 bAt bMail).2 n (by omega)
    rcases n with _ | _ | _ | excess
    all_goals first | exact ⟨first.1.trans other.1.symm, first.2.1.trans other.2.1.symm, first.2.2.trans other.2.2.symm⟩ | omega

#print axioms stoppedSlotMatchedRuns

#print axioms stoppedPrefix

end

end Engine.V7.Proofs.R12b.LostSlot
