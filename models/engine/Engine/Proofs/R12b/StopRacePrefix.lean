import Engine.NativeAdmissionStopRace
import Engine.Proofs.R12b.SettledCoverage

namespace Engine.V7.Proofs.R12b.StopRace

open Engine.V6 Contracts TimedFleet FairContinuation
open RuleRunner (RequestRef ReplyPayload SenderState SenderStep SenderAction)
open RuleRunner.StopRaceControl (rules raceState raceEvent raceStep reservation stop)

noncomputable section

private def merge : OpaqueMerge.State := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def parent : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def resumed : Issue := { parent with row := ⟨.todo, true, ⟨3, 1⟩⟩, stopped := some stop }
private def current (faulty : Bool) : Issue := if faulty then { resumed with row := resumed.row.edit .in_progress false } else resumed
private def create : TimedFleet.Event := .base (.engine (.engine (.create 1)))
private def reparent : TimedFleet.Event := .base (.engine (.engine (.reparented 0)))
private def release : TimedFleet.Event := .base (.admission (.release reservation.id))
private def ready := raceState merge false 3
private def replied (faulty : Bool) := raceState merge faulty 4
private def reply (faulty : Bool) : Admission.Reply :=
  if faulty then .committed ⟨1, 4⟩ else .refused .staleRevisionOrStatus
private def grantRef : RequestRef := .grant 3

private def installWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }
private def capture (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def created (faulty : Bool) :=
  let s := replied faulty
  let dispatch := (world s).dispatch.createIssue 1 none parent.row
  capture s create (installWorld s { (world s) with dispatch })

private def moved (faulty : Bool) : Issue := { current faulty with row := (current faulty).row.edit (current faulty).row.status false }

private def reparented (faulty : Bool) :=
  let s := created faulty
  let w := { (world s) with dispatch := { (world s).dispatch with
    parents := put (world s).dispatch.parents 0 (some 1)
    issues := put (world s).dispatch.issues 0 (some (moved faulty)) } }
  capture s reparent (installWorld s w)

def settled (faulty : Bool) : RuleRunner.State :=
  let s := reparented faulty
  let a := (fleet s).admission
  let next : Admission.State := { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 0) } }
    occupied := a.occupied.filter (fun res => res.key.issue != 0) }
  capture s release (s.fleet.afterBase (.admission (.release 3)) ((fleet s).applyAdmission next))

private theorem lift (faulty : Bool) {s : RuleRunner.State} {p e f} (actual : TimedFleet.Step s.fleet p e f)
    (mode : s.modeIssue = none) (gap : s.gap = none) (config : s.native.limits = some {})
    (ordinary : (rules faulty).parent.keeps e) (permit : (rules faulty).permitsFleetEvent s e)
    (native : (rules faulty).permitsNativeFleet s e f) (drain : s.native.drain.permitsFleet s.fleet e f .original) :
    RuleRunner.Step (rules faulty) s p (.fleet e) (capture s e f) := by
  have localDrain : (rules faulty).permitsDrainFleet s e f := by
    simp only [RuleRunner.Rules.permitsDrainFleet, config]
    cases faulty <;> exact drain
  exact .fleet s (.native actual) (by intro _ attached; rw [mode] at attached; cases attached) gap permit ordinary native localDrain

private theorem takesCreate (faulty : Bool) : RuleRunner.Step (rules faulty) (replied faulty) .dispatch (.fleet create) (created faulty) := by
  let s := replied faulty
  let t := (created faulty).fleet
  have fresh : (world s).dispatch.issues 1 = none := by cases faulty <;> rfl
  have actual : TimedFleet.Step s.fleet .dispatch create t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.create _ 1 none parent.row fresh rfl) rfl) trivial trivial)
      trivial trivial
  have drain : s.native.drain.permitsFleet s.fleet create t .original := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x found
      by_cases atParent : i = 1
      · subst i
        change (world s).dispatch.issues 1 = some x at found
        rw [fresh] at found
        cases found
      · have unchanged : (NativeDrain.world t).dispatch.issues i = (world s).dispatch.issues i := by
          change put (world s).dispatch.issues 1 (some parent) i = _
          simp [put, atParent]
        exact ⟨x, unchanged.trans found, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  cases faulty <;> exact lift _ actual rfl rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ drain

private theorem takesReparent (faulty : Bool) :
    RuleRunner.Step (rules faulty) (created faulty) .dispatch (.fleet reparent) (reparented faulty) := by
  let s := created faulty
  let t := (reparented faulty).fleet
  have found : (world s).dispatch.issues 0 = some (current faulty) := by cases faulty <;> rfl
  have auth : (0 : Nat) = (current faulty).custody.person := by cases faulty <;> rfl
  have actual : TimedFleet.Step s.fleet .dispatch reparent t :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.reparent _ 0 1 (current faulty) parent 0 found rfl (by decide) auth) rfl) trivial trivial) trivial trivial
  have drain : s.native.drain.permitsFleet s.fleet reparent t .original := by
    refine ⟨?_, ?_, ?_⟩
    · intro i x present
      by_cases root : i = 0
      · subst i
        have equal := Option.some.inj (present.symm.trans found)
        subst x
        exact ⟨moved faulty, rfl, rfl, rfl⟩
      · have unchanged : (NativeDrain.world t).dispatch.issues i = (world s).dispatch.issues i := by
          change put (world s).dispatch.issues 0 (some (moved faulty)) i = _
          simp [put, root]
        exact ⟨x, unchanged.trans present, rfl, rfl⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  cases faulty <;> exact lift _ actual rfl rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ drain

private theorem takesRelease (faulty : Bool) :
    RuleRunner.Step (rules faulty) (reparented faulty) .daemon (.fleet release) (settled faulty) := by
  let s := reparented faulty
  let t := (settled faulty).fleet
  have held : reservation ∈ (fleet s).occupied := by cases faulty <;> exact List.mem_cons_self ..
  have obsolete : (moved faulty).key 0 ≠ reservation.key := by cases faulty <;> decide
  have actual : TimedFleet.Step s.fleet .daemon release t :=
    .base s.fleet .daemon (.admission (.release 3)) t.fleet
      (.admission s.fleet.fleet .daemon (.release 3) _ (.release _ reservation held
        (Or.inr ⟨moved faulty, rfl, Or.inl obsolete⟩)) trivial trivial) trivial trivial
  have drain : s.native.drain.permitsFleet s.fleet release t .original := by
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ written; cases kind <;> cases written
    · rintro _ ⟨kind, _⟩ written; cases kind <;> cases written
  cases faulty <;> exact lift _ actual rfl rfl rfl (Or.inl rfl) trivial ⟨trivial, trivial⟩ drain

private def offered : SenderState := { offered := put (fun _ => none) grantRef (some ()) }
private def arrived : SenderState := { offered with arrived := put offered.arrived grantRef (some ()) }
def settledSender (faulty : Bool) : SenderState := {
  arrived with
  reply := put arrived.reply grantRef (some (.grant (reply faulty)))
  offered := put arrived.offered grantRef none
  arrived := put arrived.arrived grantRef none
  expired := put arrived.expired grantRef none }

private theorem notWork (id : Nat) : grantRef ≠ .work id := by
  change RequestRef.grant 3 ≠ .work id
  intro impossible
  cases impossible
private theorem offerGrant (faulty : Bool) : SenderStep (settled faulty) {} .dispatch (.offer grantRef) offered := by
  cases faulty <;> exact .offer _ _ notWork (by intro h; cases h) (by intro h; cases h) rfl rfl
private theorem arriveGrant (faulty : Bool) : SenderStep (settled faulty) offered .daemon (.arrive grantRef) arrived :=
  .arrive _ _ notWork rfl rfl rfl
private theorem receiveGrant (faulty : Bool) : SenderStep (settled faulty) arrived .daemon (.receive grantRef) (settledSender faulty) := by
  cases faulty <;> exact .receive _ _ (.grant (reply _)) notWork (by intro h; cases h) rfl rfl rfl rfl

private def commonSample : Nat → RuleRunner.State
  | 0 => RuleRunner.grantLaunchState merge 0
  | 1 => RuleRunner.grantLaunchState merge 1
  | 2 => RuleRunner.grantLaunchState merge 2
  | 3 => raceState merge false 0
  | 4 => raceState merge false 1
  | 5 => raceState merge false 2
  | _ => ready

private def divergedSample (faulty : Bool) : Nat → RuleRunner.State
  | 7 => replied faulty
  | 8 => created faulty
  | 9 => reparented faulty
  | _ => settled faulty

private def sample (faulty : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 6 then commonSample n else divergedSample faulty n

def label : Nat → RuleRunner.Event
  | 0 => RuleRunner.grantLaunchEvent 0
  | 1 => RuleRunner.grantLaunchEvent 1
  | 2 => RuleRunner.grantLaunchEvent 2
  | 3 => raceEvent 0
  | 4 => raceEvent 1
  | 5 => raceEvent 2
  | 6 => raceEvent 3
  | 7 => .fleet create
  | 8 => .fleet reparent
  | 9 => .fleet release
  | 10 => .sender (.offer grantRef)
  | 11 => .sender (.arrive grantRef)
  | 12 => .sender (.receive grantRef)
  | _ => .fleet .tick

def owner : Nat → Part
  | 0 | 1 | 3 | 4 | 5 | 6 | 7 | 8 | 10 => .dispatch
  | _ => .daemon

def signal : Nat → Option SenderAction
  | 10 => some (.offer grantRef)
  | 11 => some (.arrive grantRef)
  | 12 => some (.receive grantRef)
  | _ => none

private def sender (faulty : Bool) (n : Nat) : SenderState :=
  if n < 11 then {} else
    match n with
    | 11 => offered
    | 12 => arrived
    | _ => settledSender faulty

private theorem keepsFleet {s t : RuleRunner.State} {p e} (actual : RuleRunner.Step Original s p (.fleet e) t)
    (guard : (rules true).permitsNativeFleet s e t.fleet) : RuleRunner.Step (rules true) s p (.fleet e) t := by
  cases actual with
  | fleet move mode gap permit parent _ drain => exact .fleet _ move mode gap permit parent guard drain
  | admission move mode gap permit parent _ drain =>
    cases move
    · exact .admission _ (.native (by assumption)) mode gap permit parent guard drain
    · exact .admission _ (.observed (by assumption)) mode gap permit parent guard drain
    all_goals contradiction
  | parent move mode gap permit _ drain => exact .parent _ move mode gap permit guard drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem keepsVerdict : RuleRunner.Step (rules true) (RuleRunner.grantLaunchState merge 1) .dispatch
    (.eligibility RuleRunner.grantLaunchVerdict) (RuleRunner.grantLaunchState merge 2) := by
  have actual := RuleRunner.grantLaunchStep merge 1 (by decide)
  cases actual
  exact .eligibility _ _ (by assumption) (by assumption) (by assumption) (by assumption) (by assumption) (by assumption)

private theorem valid (faulty : Bool) (n : Nat) (inside : n < 13) :
    ComposedStep (rules faulty) (sample faulty n) (sender faulty n) (owner n) (label n)
      (signal n) (sample faulty (n + 1)) (sender faulty (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
  · cases faulty
    · exact ⟨RuleRunner.grantLaunchStep merge 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨keepsFleet (RuleRunner.grantLaunchStep merge 0 (by decide)) ⟨trivial, trivial⟩, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty
    · exact ⟨RuleRunner.grantLaunchStep merge 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨keepsVerdict, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty
    · exact ⟨RuleRunner.grantLaunchStep merge 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨keepsFleet (RuleRunner.grantLaunchStep merge 2 (by decide)) ⟨trivial, trivial⟩, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨raceStep merge _ 0 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨raceStep merge _ 1 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨raceStep merge _ 2 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨raceStep merge _ 3 (by decide), rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨takesCreate _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨takesReparent _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨takesRelease _, rfl, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, offerGrant _⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, arriveGrant _⟩, Or.inr (Or.inl trivial)⟩
  · cases faulty <;> exact ⟨rfl, ⟨rfl, receiveGrant _⟩, Or.inr (Or.inl trivial)⟩
  · omega

/-- The arms differ only on the old grant reply. A common create and
reparent invalidates the cached verdict without removing the old grant.
Both arms then release the obsolete slot and receive their exact reply. -/
def racePrefix (faulty : Bool) : Prefix (rules faulty) 13 :=
  ⟨sample faulty, sender faulty, owner, label, signal, valid faulty⟩

private theorem noCandidate (faulty : Bool) (i : IssueId) (x : Issue) (route : Admission.Route) :
    ¬ (fleet (settled faulty)).admission.candidate i x route := by
  intro candidate
  by_cases root : i = 0
  · subst i
    have atRoot : (world (settled faulty)).dispatch.issues 0 = some (moved faulty) := by cases faulty <;> rfl
    have equal := Option.some.inj (candidate.1.1.symm.trans atRoot)
    subst x
    have basis := candidate.1.2.2
    cases faulty <;> cases basis
  · have published := candidate.1.2.2
    cases faulty <;>
      change put (put (fun _ : IssueId => (none : Option Admission.Eligibility)) 0 (some _)) 0 (some _) i =
        some _ at published
    all_goals simp [put, root] at published

private theorem recordedGrant (faulty : Bool) (id : Nat) (res : Admission.Reservation)
    (h : (fleet (settled faulty)).grants id = some res) : (fleet (settled faulty)).grantReplies id ≠ none := by
  by_cases exactId : id = 3
  · subst id; cases faulty <;> (intro absent; cases absent)
  · cases faulty <;> change put (fun _ : Nat => (none : Option Admission.Reservation)) 3 (some _) id = some res at h
    all_goals simp [put, exactId] at h

private theorem exactSender (faulty : Bool) (req : RequestRef)
    (replyExists : RuleRunner.DurableReply (settled faulty) req ≠ none) : (settledSender faulty).reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id; intro absent; cases absent
    · have empty : RuleRunner.DurableReply (settled faulty) (.grant id) = none := by
        cases faulty <;>
          change (put (fun _ : Nat => (none : Option Admission.Reply)) 3 (some _) id).map ReplyPayload.grant = none
        all_goals simp [put, same]
      exact (replyExists empty).elim
  | work id => cases faulty <;> exact (replyExists rfl).elim
  | terminal id => cases faulty <;> exact (replyExists rfl).elim
  | parent id => cases faulty <;> exact (replyExists rfl).elim

theorem emptySlots (faulty : Bool) : (fleet (settled faulty)).occupied = [] := by cases faulty <;> rfl

theorem raceQuiet (faulty : Bool) : Settled.CutQuiet (settled faulty) (settledSender faulty) := by
  have ledger (i : IssueId) :
      (∃ mode, ((settled faulty).native.drain.ledger (settled faulty).fleet i).phase = .active mode) ∧
      ((settled faulty).native.drain.ledger (settled faulty).fleet i).process = .running := by
    have absent : (settled faulty).native.drain.control i = none := by cases faulty <;> rfl
    unfold NativeDrain.State.ledger
    rw [absent]
    cases (NativeDrain.world (settled faulty).fleet).dispatch.issues i <;> exact ⟨⟨_, rfl⟩, rfl⟩
  refine {
    unattached := ?_, ungapped := ?_, unbuffered := ?_, unqueued := ?_,
    ready := ?_, noReleaseActor := ?_, ended := ?_, noCandidate := noCandidate faulty,
    noAdmitted := Settled.noAdmittedOfEmpty (emptySlots faulty), noAge := ?_, noRetry := ?_,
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
    grantAnswered := recordedGrant faulty, terminalAnswered := ?_, mailReceived := fun req _ => exactSender faulty req,
    notOffered := ?_, notExpired := ?_ }
  all_goals cases faulty <;> first
    | rfl
    | exact ⟨0, rfl⟩
    | exact (fun _ => rfl)
    | exact (fun _ _ => rfl)
    | (intro _ _ missing; cases missing)
    | (intro req; by_cases same : req = grantRef <;> simp [settledSender, arrived, offered, put, same])

private def entries : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => nativeInputAt (label 1)
  | 3 => (timedEvent (label 3)).map .dispatch
  | 4 => (timedEvent (label 4)).map .dispatch
  | 5 => nativeInputAt (label 5)
  | 7 => some (.dispatch create)
  | 8 => some (.dispatch reparent)
  | 11 => some (.senderAccepted grantRef)
  | _ => none

def input : InputTrace := sampleScript entries (fun _ => true) {}

@[simp] private theorem inputAt (n : Nat) : input.at n = entries n := by simp [input]

theorem matchingInput : MatchedArrivals input input 6 false :=
  sampleScriptMatches (fun _ _ => rfl) (fun _ _ _ _ => rfl)

local macro "race_samples " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

@[simp] private theorem launchCreateLabel :
    RuleRunner.grantLaunchEvent 0 = .fleet (.base (.engine (.engine (.create 0)))) := rfl
@[simp] private theorem launchVerdictLabel :
    RuleRunner.grantLaunchEvent 1 = .eligibility RuleRunner.grantLaunchVerdict := rfl
@[simp] private theorem launchReserveLabel :
    RuleRunner.grantLaunchEvent 2 = .fleet (.base (.admission (.reserve 3))) := rfl
@[simp] private theorem raceStopLabel : raceEvent 0 = .fleet (.base (.admission (.stopWaiting 0))) := rfl
@[simp] private theorem raceResumeLabel : raceEvent 1 = .fleet (.base (.engine (.engine (.resumed 0)))) := rfl
@[simp] private theorem raceVerdictLabel : raceEvent 2 = .eligibility
    { issue := 0, eligibility := ⟨⟨3, 1⟩, true⟩, source := .other, ordinal := 2 } := rfl
@[simp] private theorem raceReplyLabel : raceEvent 3 = .fleet (.base (.admission (.reply 3))) := rfl

attribute [local simp] entries label owner signal nativeInputAt Input.isNativeIntake grantRef
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet DispatchCommand RuleRunner.EligibilityVerdict.event
attribute [local simp] create reparent release reservation

private theorem joinedLabels {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    let r := (racePrefix faulty).join tail uniform initial mail
    ∀ n, r.owner n = owner n ∧ r.event n = label n ∧ r.senderEvent n = signal n := by
  intro r n
  let p := racePrefix faulty
  by_cases before : n < 13
  · exact (p.joinBefore tail uniform initial mail).2 n before
  · obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le (Nat.le_of_not_lt before)
    rw [p.joinOwnerAtTail tail uniform initial mail k, p.joinEventAtTail tail uniform initial mail k,
      p.joinSenderEventAtTail tail uniform initial mail k]
    rw [Nat.add_comm 13 k]
    exact ticks k

theorem raceInputsFit {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail)
    (ticks : ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none) :
    CausalInputs ((racePrefix faulty).join tail uniform initial mail) input := by
  let p := racePrefix faulty
  let r := p.join tail uniform initial mail
  have obs := joinedLabels tail uniform initial mail ticks
  have owns (n : Nat) : r.owner n = owner n := (obs n).1
  have takes (n : Nat) : r.event n = label n := (obs n).2.1
  have signals (n : Nat) : r.senderEvent n = signal n := (obs n).2.2
  have states := (p.joinBefore tail uniform initial mail).1
  change CausalInputs r input
  unfold CausalInputs FitsInputs NativeInputsFit
  refine ⟨⟨⟨?_, ?_⟩, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩, ?_, ?_, ?_⟩
  · intro n e; rw [takes]; race_samples n <;> simp
  · intro n e intake; rw [takes]; race_samples n <;> simp <;> (intro equal; cases equal <;> cases intake)
  · intro n id; rw [takes]; race_samples n <;> simp
  · intro n receipt; rw [takes]; race_samples n <;> simp
  · intro n id; simp only [Seen, takes]; race_samples n <;> simp
  · intro n ask; simp only [Seen, takes]; race_samples n <;> simp
  · intro n episode; simp only [Seen, takes]; race_samples n <;> simp
  · intro n episode; rw [takes]; race_samples n <;> simp
  · intro n id; rw [takes]; race_samples n <;> simp
  · intro n; rw [takes]; race_samples n <;> simp
  · intro n e; rw [takes, owns, signals]; race_samples n <;> simp
  · intro n req; rw [signals]; race_samples n <;> simp
  · intro n req; rw [signals]; race_samples n <;> simp
  · intro n req; rw [signals]; race_samples n <;> simp
  · intro n e; rw [owns, takes]; race_samples n <;> simp
  · intro n e; simp only [Seen, takes, owns]; race_samples n <;> simp <;>
      first | (intro equal; cases equal; simp) | trivial
  · exact sampleScriptDelivers (fun _ _ _ _ => rfl)
  · exact sampleScriptListed
  · exact sampleScriptOrdered
  · exact ((states 0 (by decide)).1 ▸ rfl)
  · intro n id; rw [takes]; race_samples n <;> simp
  · intro n receipt; rw [takes]; race_samples n <;> simp
  · intro n req
    race_samples n <;> simp
    intro equal
    subst req
    refine ⟨11, Nat.le_refl _, ?_⟩
    rw [(states 11 (by decide)).1]
    cases faulty <;> (intro absent; cases absent)

#print axioms raceQuiet
#print axioms raceInputsFit

private def policy (faulty : Bool) : Policy (rules faulty) Nat Unit := by
  cases faulty
  · exact Settled.policy (raceQuiet false) .original (emptySlots false) rfl
  · exact Settled.policy (raceQuiet true) .stopRace (emptySlots true) rfl

private theorem raceCarry (faulty : Bool) : (racePrefix faulty).ReleaseCarry := by
  intro n inside episode active _
  cases faulty <;> race_samples n <;> first | cases active | omega

private theorem raceBoots {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail) :
    Boots ((racePrefix faulty).join tail uniform initial mail) := by
  have before := ((racePrefix faulty).joinBefore tail uniform initial mail).1 0 (by decide)
  unfold Boots
  rw [before.1, before.2]
  exact ⟨⟨1, 1, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), rfl, rfl⟩

def RaceTrigger {variant : Rules} (r : Runner variant) : Prop :=
  (fleet (r.state 6)).grants reservation.id = some reservation ∧
  (fleet (r.state 6)).grantReplies reservation.id = none ∧ reservation.route = .needsGrant ∧
  ∃ row, (world (r.state 6)).dispatch.issues reservation.key.issue = some row ∧
    ∃ recorded, row.stopped = some recorded ∧ recorded.stopped = reservation.key ∧ row.key reservation.key.issue ≠ reservation.key

private theorem joinedTrigger {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail) :
    RaceTrigger ((racePrefix faulty).join tail uniform initial mail) := by
  unfold RaceTrigger
  rw [((racePrefix faulty).joinBefore tail uniform initial mail).1 6 (by decide) |>.1]
  exact ⟨rfl, rfl, rfl, resumed, rfl, stop, rfl, rfl, by decide⟩

private theorem joinedReply {faulty : Bool} (tail : Runner (rules faulty)) (uniform initial mail) :
    let r := (racePrefix faulty).join tail uniform initial mail
    Seen r 6 (.base (.admission (.reply reservation.id))) ∧ (fleet (r.state 7)).grantReplies reservation.id = some (reply faulty) := by
  intro r
  have act := ((racePrefix faulty).joinBefore tail uniform initial mail).2 6 (by decide)
  have next := ((racePrefix faulty).joinBefore tail uniform initial mail).1 7 (by decide)
  refine ⟨(congrArg timedEvent act.2.1).trans rfl, ?_⟩
  rw [next.1]
  cases faulty <;> rfl

theorem obsoleteGrantRefutesSafety (tail : Runner (rules true)) (uniform initial mail) :
    let r := (racePrefix true).join tail uniform initial mail
    ¬ GrantSafe r (project r input) := by
  intro r lawful
  have old := (joinedTrigger tail uniform initial mail).2.1
  have committed : (fleet (r.state 7)).grantReplies reservation.id = some (.committed ⟨1, 4⟩) :=
    (joinedReply tail uniform initial mail).2
  obtain ⟨res, row, recorded, _, _, _, _, _, key, current, _⟩ := lawful.2 6 reservation.id _ old committed
  have sameRes := Option.some.inj (recorded.symm.trans (joinedTrigger tail uniform initial mail).1)
  subst res
  obtain ⟨actual, found, stop, mark, target, different⟩ := (joinedTrigger tail uniform initial mail).2.2.2
  have equal := Option.some.inj (current.1.symm.trans found)
  subst row
  exact different key.symm

private theorem clockAtOwnTime (s : RuleRunner.State) : Settled.atClock s s.fleet.now = s := by
  cases s
  expose_names
  cases fleet
  rfl

private theorem tailStarts {faulty : Bool} {tail : Runner (rules faulty)} {states : Nat → Nat} {actions : Nat → Unit}
    (start : states 0 = 0) (follows : (policy faulty).Follows tail states actions) :
    tail.state 0 = (racePrefix faulty).state 13 := by
  have view : ((policy faulty).view 0).state = (racePrefix faulty).state 13 := by
    have equal := clockAtOwnTime (settled faulty)
    cases faulty <;> exact equal
  exact (follows.2 0).1.trans ((congrArg (fun n => ((policy faulty).view n).state) start).trans view)

private theorem tailTicks {faulty : Bool} {tail : Runner (rules faulty)} {states : Nat → Nat} {actions : Nat → Unit}
    (follows : (policy faulty).Follows tail states actions) :
    ∀ n, tail.owner n = .daemon ∧ tail.event n = .fleet .tick ∧ tail.senderEvent n = none := by
  intro n
  obtain ⟨_, _, owner, event, sender, _⟩ := follows.2 n
  cases faulty <;> exact ⟨owner, event, sender⟩

private theorem sameRaceStates (n : Nat) (early : n ≤ 6) :
    sample false n = sample true n ∧ sender false n = sender true n := by
  have noMail : n < 11 := by omega
  simp only [sample, sender, ite_eq_left early, ite_eq_left noMail, and_self]

private theorem sharedStates (a : Runner Original) (b : Runner (rules true))
    (aUniform aAt aMail bUniform bAt bMail) :
    let good := (racePrefix false).join a aUniform aAt aMail
    let bad := (racePrefix true).join b bUniform bAt bMail
    ∀ n ≤ 6, good.state n = bad.state n ∧ good.sender n = bad.sender n := by
  intro good bad n early
  have ga := ((racePrefix false).joinBefore a aUniform aAt aMail).1 n (by omega)
  have ba := ((racePrefix true).joinBefore b bUniform bAt bMail).1 n (by omega)
  have same := sameRaceStates n early
  exact ⟨ga.1.trans (same.1.trans ba.1.symm), ga.2.trans (same.2.trans ba.2.symm)⟩

private theorem sharedLabels (a : Runner Original) (b : Runner (rules true))
    (aUniform aAt aMail bUniform bAt bMail) :
    let good := (racePrefix false).join a aUniform aAt aMail
    let bad := (racePrefix true).join b bUniform bAt bMail
    ∀ n < 6, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n := by
  intro good bad n early
  have ga := ((racePrefix false).joinBefore a aUniform aAt aMail).2 n (by omega)
  have ba := ((racePrefix true).joinBefore b bUniform bAt bMail).2 n (by omega)
  exact ⟨ga.1.trans ba.1.symm, ga.2.1.trans ba.2.1.symm, ga.2.2.trans ba.2.2.symm⟩

private theorem raceTailMail {faulty : Bool} {tail : Runner (rules faulty)} {states : Nat → Nat} {actions : Nat → Unit}
    (follows : (policy faulty).Follows tail states actions) : tail.sender 0 = (racePrefix faulty).sender 13 := by
  cases faulty <;> exact (follows.2 0).2.1

private structure RaceTail (faulty : Bool) (r : Runner (rules faulty)) : Prop where
  uniform : r.originalUntil = 0
  atCut : r.state 0 = (racePrefix faulty).state 13
  mailbox : r.sender 0 = (racePrefix faulty).sender 13
  ticks : ∀ n, r.owner n = .daemon ∧ r.event n = .fleet .tick ∧ r.senderEvent n = none
  fair : Temporal r

private theorem followsRaceTail {faulty : Bool} {r : Runner (rules faulty)}
    {states : Nat → Nat} {actions : Nat → Unit} (initial : states 0 = 0)
    (follows : (policy faulty).Follows r states actions) (fair : Temporal r) : RaceTail faulty r :=
  ⟨follows.1, tailStarts (faulty := faulty) initial follows, raceTailMail (faulty := faulty) follows,
    tailTicks (faulty := faulty) follows, fair⟩

private theorem raceTailsFromPolicies
    (good : Policy Original Nat Unit) (bad : Policy (rules true) Nat Unit)
    (same : bad.scheduler = good.scheduler)
    (goodTail : ∀ {a states actions}, states 0 = 0 → good.Follows a states actions → Temporal a → RaceTail false a)
    (badTail : ∀ {b states actions}, states 0 = 0 → bad.Follows b states actions → Temporal b → RaceTail true b) :
    ∃ (a : Runner Original) (b : Runner (rules true)), RaceTail false a ∧ RaceTail true b := by
  obtain ⟨a, b, _, _, start, ga, ba, aFair, bFair⟩ := Policy.pairedFairRun good bad same 0
  exact ⟨a, b, goodTail start ga aFair, badTail start ba bFair⟩

private theorem pairedRaceTails :
    ∃ (a : Runner Original) (b : Runner (rules true)), RaceTail false a ∧ RaceTail true b :=
  raceTailsFromPolicies (policy false) (policy true)
    (Settled.sameClockSchedule (raceQuiet false) (raceQuiet true) .original .stopRace (emptySlots false) (emptySlots true) rfl rfl)
    (fun start follows fair => followsRaceTail (faulty := false) start follows fair)
    (fun start follows fair => followsRaceTail (faulty := true) start follows fair)

/-- Both arms fulfill the same external inputs and clean up the exact
obsolete holding. The mutant's old-ID commitment, not a later release,
refutes admission. -/
theorem stopRaceMatchedRuns :
    ∃ (good : Runner Original) (bad : Runner (rules true)),
      Boots good ∧ Boots bad ∧ CausalInputs good input ∧ CausalInputs bad input ∧ bad.originalUntil = 0 ∧
      MatchedArrivals input input 6 false ∧ CausalArrivals good bad input input ∧
      (∀ n ≤ 6, good.state n = bad.state n ∧ good.sender n = bad.sender n) ∧
      (∀ n < 6, good.owner n = bad.owner n ∧ good.event n = bad.event n ∧ good.senderEvent n = bad.senderEvent n) ∧
      Temporal good ∧ Temporal bad ∧ RaceTrigger good ∧ RaceTrigger bad ∧
      (Seen good 6 (.base (.admission (.reply reservation.id))) ∧
        (fleet (good.state 7)).grantReplies reservation.id = some (.refused .staleRevisionOrStatus)) ∧
      (Seen bad 6 (.base (.admission (.reply reservation.id))) ∧
        (fleet (bad.state 7)).grantReplies reservation.id = some (.committed ⟨1, 4⟩)) ∧ ¬ GrantSafe bad (project bad input) := by
  obtain ⟨a, b, ga, ba⟩ := pairedRaceTails
  let good := (racePrefix false).join a ga.uniform ga.atCut ga.mailbox
  let bad := (racePrefix true).join b ba.uniform ba.atCut ba.mailbox
  refine ⟨good, bad, raceBoots (faulty := false) a ga.uniform ga.atCut ga.mailbox,
    raceBoots (faulty := true) b ba.uniform ba.atCut ba.mailbox,
    raceInputsFit (faulty := false) a ga.uniform ga.atCut ga.mailbox ga.ticks,
    raceInputsFit (faulty := true) b ba.uniform ba.atCut ba.mailbox ba.ticks,
    rfl, matchingInput, ?_, sharedStates a b ga.uniform ga.atCut ga.mailbox ba.uniform ba.atCut ba.mailbox,
    sharedLabels a b ga.uniform ga.atCut ga.mailbox ba.uniform ba.atCut ba.mailbox,
    (racePrefix false).temporalJoin a ga.uniform ga.atCut ga.mailbox (raceCarry false) ga.fair,
    (racePrefix true).temporalJoin b ba.uniform ba.atCut ba.mailbox (raceCarry true) ba.fair,
    joinedTrigger (faulty := false) a ga.uniform ga.atCut ga.mailbox,
    joinedTrigger (faulty := true) b ba.uniform ba.atCut ba.mailbox,
    joinedReply (faulty := false) a ga.uniform ga.atCut ga.mailbox,
    joinedReply (faulty := true) b ba.uniform ba.atCut ba.mailbox,
    obsoleteGrantRefutesSafety b ba.uniform ba.atCut ba.mailbox⟩
  exact ⟨fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ => rfl,
    fun _ _ _ _ => rfl, fun _ _ _ _ => rfl, fun _ _ _ _ _ => rfl, fun _ _ _ _ _ => rfl⟩

#print axioms stopRaceMatchedRuns

#print axioms racePrefix

end

end Engine.V7.Proofs.R12b.StopRace
