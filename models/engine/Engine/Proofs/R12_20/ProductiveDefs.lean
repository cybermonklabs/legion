import Engine.Proofs.R12b.ParentScript

/-! # R12 row 20, `productiveHolder`: the shared trace

Capacity two. The parent `P` (issue 0, architect 3) waits on a person and on
its child `C` (issue 1), whose admission deadline passes while both slots are
held. The holder `H` (issue 2, architect 4) keeps the other slot. It also
waits on a person, so it is never idle, and it runs a ten-sample cycle
forever:

0. H's architect authors the decision for obligation `owed c`;
1. the daemon enqueues the commit request `transport c`;
2. Dispatch commits the decision (`decided (owed c)` becomes set);
3. the clock advances;
4. the comparison sample: the mutant takes its stuttering child-duty enqueue,
   the Original takes an ignored repeat of its already read parent duty;
5. the daemon launches the committed worker `worker c`;
6. the daemon sends it;
7. the runtime refuses it;
8. Dispatch records the worker failure as obligation `owed (c + 1)`;
9. the daemon delivers that obligation to H's architect.

Sample `38` is the comparison cut. Samples `38`–`43` pay (Original) or omit
(mutant) the child duty. The cycle starts at sample `44`. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet
open Engine.V7.Contracts.Proofs.R12a2

/-! ## Fixed identities -/

def parentKey : EscalationKey := ⟨0, 0⟩
def childKey : EscalationKey := ⟨1, 0⟩
def holderKey : EscalationKey := ⟨2, 0⟩
def todoRow : V3.IssueRow := ⟨.todo, true, ⟨1, 0⟩⟩
def todoIssue : Issue := { row := todoRow }
def activeIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
def parentSlot : Admission.Reservation := ⟨3, parentKey, ⟨1, 0⟩, .needsGrant⟩
def holderSlot : Admission.Reservation := ⟨4, holderKey, ⟨1, 0⟩, .needsGrant⟩
def grantReply : Admission.Reply := .committed ⟨0, 2⟩
def duty : ParentDutyKey := ⟨parentKey, childKey, .childOverdue, 0⟩
def childWait : WaitDeclaration := ⟨7, 3, parentKey, 1, 1⟩
def parentAsk : PersonAsk := ⟨parentKey, 0, .issueProgress⟩
def holderAsk : PersonAsk := ⟨holderKey, 0, .issueProgress⟩
def parentTicket : StartClock := ⟨parentKey, .architect, 1⟩
def holderTicket : StartClock := ⟨holderKey, .architect, 2⟩
def runningParent : Attempt := ⟨parentKey, .architect, .running⟩
def runningHolder : Attempt := ⟨holderKey, .architect, .running⟩
def pendingWorker : Attempt := ⟨holderKey, .worker, .pending⟩
def endedWorker : Attempt := ⟨holderKey, .worker, .ended⟩
def parentDutyEntry : ParentDuty := ⟨1, 2⟩

def verdict (i : IssueId) : RuleRunner.EligibilityVerdict :=
  { issue := i, eligibility := ⟨⟨1, 0⟩, true⟩, source := .other, ordinal := 1 }

def parentGrantRef : RuleRunner.RequestRef := .grant 3
def holderGrantRef : RuleRunner.RequestRef := .grant 4
def parentDutyRef : RuleRunner.RequestRef := .parent duty
def grantPayload : RuleRunner.ReplyPayload := .grant grantReply
def dutyPayload : RuleRunner.ReplyPayload := .parentCommitted parentDutyEntry

/-! ## Cycle identities -/

def owed (c : Nat) : Nat := 20 + c
def transport (c : Nat) : Nat := c
def worker (c : Nat) : SessionId := 10 + c
def request (c : Nat) : V3.RequestKey := ⟨0, c + 1⟩
def work (c : Nat) : V3.WorkRequest := ⟨c + 1, 10 + c⟩
def decision (c : Nat) : AuthoredDecision := ⟨0, 4, holderKey, 0, request c, work c⟩
def sinceOf : Nat → Nat
  | 0 => 1
  | c + 1 => c + 2
def owedRecord (c : Nat) : OwedRecord := ⟨holderKey, sinceOf c, sinceOf c + 1⟩
def workerTicket (c : Nat) : StartClock := ⟨holderKey, .worker, c + 2 + 1⟩
def ticketTurn (c : Nat) : WorkerTurn := ⟨holderKey, request c, work c, worker c, 0⟩
def commitDuty (c : Nat) : DispatchDuty := .commit (owed c) (decision c)

/-! ## Labels -/

def createLabel (i : IssueId) : TimedFleet.Event := .base (.engine (.engine (.create i)))
def reserveLabel (id : Nat) : TimedFleet.Event := .base (.admission (.reserve id))
def replyLabel (id : Nat) : TimedFleet.Event := .base (.admission (.reply id))
def declareLabel : TimedFleet.Event := .base (.engine (.engine (.waitDeclared 0)))
def acceptLabel : TimedFleet.Event := .base (.engine (.engine (.waitAccepted 0)))
def eligibleLabel : TimedFleet.Event := .base (.engine (.eligibleChild childKey))
def askLabel (id : Nat) (attempt : SessionId) : TimedFleet.Event :=
  .base (.engine (.engine (.authorAsk id attempt)))
def commitAskLabel (id : Nat) : TimedFleet.Event := .base (.engine (.engine (.commitAsk id)))
def personWaitLabel (issue id : Nat) (attempt : SessionId) : TimedFleet.Event :=
  .base (.engine (.engine (.declarePersonWait issue id attempt)))
def registerLabel (issue : IssueId) : TimedFleet.Event := .base (.engine (.engine (.acceptPersonWait issue)))
def enqueueLabel : TimedFleet.Event := .base (.engine (.enqueue duty))
def commitLabel : TimedFleet.Event := .base (.engine (.commit duty))
def decideLabel (c : Nat) : TimedFleet.Event := .base (.engine (.engine (.workDecided (owed c))))
def requestLabel (c : Nat) : TimedFleet.Event := .base (.work (.enqueue (transport c) (commitDuty c)))
def answerLabel (c : Nat) : TimedFleet.Event := .base (.work (.answer (transport c)))
def workerLabel (c : Nat) : TimedFleet.Event := .worker holderKey (worker c)
def sendLabel (c : Nat) : TimedFleet.Event := .send (worker c)
def refuseLabel (c : Nat) : TimedFleet.Event := .runtimeRefused (worker c)
def sessionEvent (c : Nat) : NativeDuties.Event := .session (worker c) c (owed (c + 1))

/-! ## Prefix states -/

def capture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := t, native := s.native.captureFleet s.fleet e t }

def withWorld (s : RuleRunner.State) (w : World) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with world := w } } }

def boot (merge : OpaqueMerge.State) : RuleRunner.State :=
  { fleet := { fleet := { engine := { world := {}, capacity := 2 } } }, merge,
    mode := OpaqueModeDrain.initial .a2, native := { limits := some {} } }

def created (s : RuleRunner.State) (i : IssueId) (parent : Option IssueId) : RuleRunner.State :=
  capture s (createLabel i) (withWorld s { (world s) with
    dispatch := (world s).dispatch.createIssue i parent todoRow })

def published (s : RuleRunner.State) (i : IssueId) : RuleRunner.State :=
  let v := verdict i
  let t : TimedFleet.State :=
    { s.fleet with fleet := { (fleet s) with eligibility := put (fleet s).eligibility i (some v.eligibility) } }
  { s with fleet := t, native := { s.native.captureFleet s.fleet v.event t with
    blockers := fun j => if j = v.issue then v.nextBlockers s else s.native.blockers j
    lastVerdict := put s.native.lastVerdict v.issue (some v.ordinal) } }

def reserved (s : RuleRunner.State) (i : IssueId) (slot : Admission.Reservation) : RuleRunner.State :=
  capture s (reserveLabel slot.id) { s.fleet with fleet := { (fleet s) with
    engine := { (fleet s).engine with world := { (world s) with daemon := { (world s).daemon with
      slots := i :: (world s).daemon.slots } } }
    occupied := slot :: (fleet s).occupied
    grants := put (fleet s).grants slot.id (some slot) } }

def granted (s : RuleRunner.State) (slot : Admission.Reservation) : RuleRunner.State :=
  capture s (replyLabel slot.id) { s.fleet with fleet := { (fleet s) with
    engine := { (fleet s).engine with world := ((fleet s).admission.answer slot).2 }
    grantReplies := put (fleet s).grantReplies slot.id (some ((fleet s).admission.answer slot).1) } }

def started (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : RuleRunner.State :=
  capture s (.start key id) { s.fleet with
    fleet := { (fleet s) with engine := { (fleet s).engine with world := { (world s) with
      daemon := { (world s).daemon with
        attempts := put (world s).daemon.attempts id (some ⟨key, .architect, .pending⟩) } } } }
    starts := put s.fleet.starts id (some ⟨key, .architect, s.fleet.now + s.fleet.startLimit⟩) }

def sentTo (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : RuleRunner.State :=
  capture s (.send id) { s.fleet with
    fleet := { (fleet s) with engine := { (fleet s).engine with world := { (world s) with
      daemon := { (world s).daemon with
        runtimeOutbox := put (world s).daemon.runtimeOutbox id (some key) } } } }
    sent := put s.fleet.sent id (some ()) }

def buffered (s : RuleRunner.State) (id : SessionId) : RuleRunner.State :=
  { s with native := s.native.ingest s.fleet.now (.ready id) }

def awakeWorld (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : World :=
  { (world s) with daemon := { (world s).daemon with
    attempts := put (world s).daemon.attempts id (some ⟨key, .architect, .running⟩)
    architectAuthority := put (world s).daemon.architectAuthority key (some id) } }

def awake (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) (ticket : StartClock) :
    RuleRunner.State :=
  let f := NativeTiming.acceptReady s.fleet id ticket (awakeWorld s key id)
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected id) f with pendingInput := none } }

def declared (s : RuleRunner.State) : RuleRunner.State :=
  capture s declareLabel (withWorld s { (world s) with agents := { (world s).agents with
    waitRequests := put (world s).agents.waitRequests 0 (some childWait) } })

def waiting (s : RuleRunner.State) : RuleRunner.State :=
  capture s acceptLabel (withWorld s { (world s) with daemon := { (world s).daemon with
    acceptedWaits := put (world s).daemon.acceptedWaits 0 (some childWait)
    clocks := put (world s).daemon.clocks 3 (some 0) } })

def eligible (s : RuleRunner.State) : RuleRunner.State :=
  capture s eligibleLabel { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    eligibleSince := put (fleet s).engine.eligibleSince childKey (some 0) } } }

def ticked (s : RuleRunner.State) : RuleRunner.State :=
  capture s .tick { s.fleet with now := s.fleet.now + 1 }

def opened (s : RuleRunner.State) : RuleRunner.State :=
  { s with fleet := NativeChoice.openOwed s.fleet holderKey (owed 0) 1 1
           native := { s.native with choice := s.native.choice.openChoice holderKey (owed 0) } }

def readDuty (s : RuleRunner.State) (d : NativeDuties.Duty) (attempt : SessionId) (key : EscalationKey) :
    RuleRunner.State :=
  { s with fleet := NativeDuties.deliver s.fleet d attempt
           native := s.native.captureDutyInput
             { s.native.duties with reads := put s.native.duties.reads (d, attempt) (some key) }
             s.native.finalization d attempt s.fleet.now }

def ignoredDuty (s : RuleRunner.State) (d : NativeDuties.Duty) (attempt : SessionId) : RuleRunner.State :=
  { s with native := s.native.captureDutyInput s.native.duties s.native.finalization d attempt s.fleet.now }

def asked (s : RuleRunner.State) (id : Nat) (attempt : SessionId) (ask : PersonAsk) : RuleRunner.State :=
  capture s (askLabel id attempt) (withWorld s { (world s) with agents := { (world s).agents with
    personAskIntents := put (world s).agents.personAskIntents id (some ask) } })

def askCommitted (s : RuleRunner.State) (id : Nat) (ask : PersonAsk) : RuleRunner.State :=
  capture s (commitAskLabel id) (withWorld s { (world s) with dispatch := { (world s).dispatch with
    personAsks := put (world s).dispatch.personAsks id (some ask) } })

def personDeclared (s : RuleRunner.State) (issue id : Nat) (attempt : SessionId) : RuleRunner.State :=
  capture s (personWaitLabel issue id attempt) (withWorld s { (world s) with agents := { (world s).agents with
    personWaitIntents := put (world s).agents.personWaitIntents issue (some id) } })

def personRegistered (s : RuleRunner.State) (issue id : Nat) : RuleRunner.State :=
  capture s (registerLabel issue) (withWorld s { (world s) with daemon := { (world s).daemon with
    personWaits := put (world s).daemon.personWaits issue (some id) } })

/-- Boot both architects, create the holder before the child, and grant the
holder the second slot. Index `n` of the common prefix. -/
def bootStep (n : Nat) (s : RuleRunner.State) : RuleRunner.State :=
  match n with
  | 0 => created s 0 none
  | 1 => published s 0
  | 2 => reserved s 0 parentSlot
  | 3 => granted s parentSlot
  | 4 => started s parentKey 3
  | 5 => sentTo s parentKey 3
  | 6 => buffered s 3
  | 7 => awake s parentKey 3 parentTicket
  | 8 => created s 2 none
  | 9 => published s 2
  | 10 => reserved s 2 holderSlot
  | 11 => granted s holderSlot
  | 12 => created s 1 (some 0)
  | 13 => published s 1
  | 14 => declared s
  | 15 => waiting s
  | 16 => eligible s
  | 17 => ticked s
  | 18 => started s holderKey 4
  | 19 => sentTo s holderKey 4
  | 20 => buffered s 4
  | 21 => awake s holderKey 4 holderTicket
  | _ => s

def bootPart (m : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => boot m
  | n + 1 => bootStep n (bootPart m n)

/-- The two-admission booted state: both architects run, both grants are
committed, the child is overdue, and no grant reply has reached the sender. -/
def twoAdmitted (m : OpaqueMerge.State) : RuleRunner.State := bootPart m 22

def holderChoice (m : OpaqueMerge.State) : RuleRunner.State := opened (twoAdmitted m)
def holderRead (m : OpaqueMerge.State) : RuleRunner.State := readDuty (holderChoice m) (.work (owed 0)) 4 holderKey
def holderAsked (m : OpaqueMerge.State) : RuleRunner.State := asked (holderRead m) 5 4 holderAsk
def holderAskCommitted (m : OpaqueMerge.State) : RuleRunner.State := askCommitted (holderAsked m) 5 holderAsk
def holderDeclared (m : OpaqueMerge.State) : RuleRunner.State := personDeclared (holderAskCommitted m) 2 5 4
def holderWaiting (m : OpaqueMerge.State) : RuleRunner.State := personRegistered (holderDeclared m) 2 5
def parentAsked (m : OpaqueMerge.State) : RuleRunner.State := asked (holderWaiting m) 2 3 parentAsk
def parentAskCommitted (m : OpaqueMerge.State) : RuleRunner.State := askCommitted (parentAsked m) 2 parentAsk
def parentDeclared (m : OpaqueMerge.State) : RuleRunner.State := personDeclared (parentAskCommitted m) 0 2 3
/-- The comparison cut, sample `38`. -/
def cut (m : OpaqueMerge.State) : RuleRunner.State := personRegistered (parentDeclared m) 0 2

/-! ## The fork, samples `38`–`44` -/

def queuedFleet (s : RuleRunner.State) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    pending := put (fleet s).engine.pending duty (some parentDutyEntry) } } }

def owedFleet (s : RuleRunner.State) : TimedFleet.State :=
  { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    owed := put (fleet s).engine.owed duty (some parentDutyEntry) } } }

def stutter (s : RuleRunner.State) : RuleRunner.State := capture s enqueueLabel s.fleet

def paidQueued (m : OpaqueMerge.State) : RuleRunner.State := capture (cut m) enqueueLabel (queuedFleet (cut m))
def paidOwed (m : OpaqueMerge.State) : RuleRunner.State := capture (paidQueued m) commitLabel (owedFleet (paidQueued m))
def paidRead (m : OpaqueMerge.State) : RuleRunner.State := readDuty (paidOwed m) (.parent duty) 3 parentKey

def omitOne (m : OpaqueMerge.State) : RuleRunner.State := stutter (cut m)
def omitTwo (m : OpaqueMerge.State) : RuleRunner.State := stutter (omitOne m)
def omitRead (m : OpaqueMerge.State) : RuleRunner.State := ignoredDuty (omitTwo m) (.parent duty) 3
def omitFour (m : OpaqueMerge.State) : RuleRunner.State := stutter (omitRead m)
def omitFive (m : OpaqueMerge.State) : RuleRunner.State := stutter (omitFour m)
def omitSix (m : OpaqueMerge.State) : RuleRunner.State := stutter (omitFive m)

/-- `false` is the Original, `true` the mutant that drops the overdue-child duty. -/
def arm : Bool → ParentCapacityControls.Variant
  | false => .original
  | true => .dropsOverdueChildDuty

def rulesOf (faulty : Bool) : Rules := { parent := arm faulty }

def forkState (m : OpaqueMerge.State) (faulty : Bool) (k : Nat) : RuleRunner.State :=
  match faulty, k with
  | _, 0 => cut m
  | false, 1 => paidQueued m
  | false, 2 => paidOwed m
  | false, _ => paidRead m
  | true, 1 => omitOne m
  | true, 2 => omitTwo m
  | true, 3 => omitRead m
  | true, 4 => omitFour m
  | true, 5 => omitFive m
  | true, _ => omitSix m

def forkEnd (m : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State := forkState m faulty 6

/-- Sender state after both grant exchanges. -/
def grantMail : RuleRunner.SenderState :=
  CloseMail.received (CloseMail.received {} parentGrantRef grantPayload) holderGrantRef grantPayload

def tailMail : Bool → RuleRunner.SenderState
  | false => CloseMail.received grantMail parentDutyRef dutyPayload
  | true => grantMail

/-! ## Cycle tables

`fooBase c` is the table at the first sample of cycle `c`; `fooAt c p` adds
the writes of the samples before position `p` of that cycle. Within a cycle,
each sample's write is definitionally the next table. -/

def nowAt (c p : Nat) : Nat := if 4 ≤ p then c + 2 else c + 1

def issuesTable : Table IssueId Issue := fun i =>
  if i = 1 then some todoIssue else if i = 0 ∨ i = 2 then some activeIssue else none

def parentsTable : Table IssueId IssueId := fun i => if i = 1 then some 0 else none

def ordinalsTable : Table IssueId Nat := fun i =>
  if i = 0 then some 0 else if i = 2 then some 1 else if i = 1 then some 2 else none

def personAsksTable : Table Nat PersonAsk := fun id =>
  if id = 2 then some parentAsk else if id = 5 then some holderAsk else none

def obligationsBase (c : Nat) : Table Nat OwedRecord := fun o =>
  if 20 ≤ o ∧ o ≤ 20 + c then some (owedRecord (o - 20)) else none

def obligationsAt (c p : Nat) : Table Nat OwedRecord :=
  if 9 ≤ p then put (obligationsBase c) (owed (c + 1)) (some (owedRecord (c + 1))) else obligationsBase c

def holderWork (w : IssueId → V3.WorkRecord) (c : Nat) : IssueId → V3.WorkRecord :=
  fun i => if i = holderKey.issue then put (w holderKey.issue) (request c) (some (work c)) else w i

def workBase (c : Nat) : IssueId → V3.WorkRecord := fun i r =>
  if i = 2 ∧ r.runEpoch = 0 ∧ 1 ≤ r.report ∧ r.report ≤ c then some (work (r.report - 1)) else none

def workAt (c p : Nat) : IssueId → V3.WorkRecord :=
  if 3 ≤ p then holderWork (workBase c) c else workBase c

def decidedBase (c : Nat) : Table Nat V3.WorkRequest := fun o =>
  if 20 ≤ o ∧ o < 20 + c then some (work (o - 20)) else none

def decidedAt (c p : Nat) : Table Nat V3.WorkRequest :=
  if 3 ≤ p then put (decidedBase c) (owed c) (some (work c)) else decidedBase c

def decisionsBase (c : Nat) : Table Nat AuthoredDecision := fun o =>
  if 20 ≤ o ∧ o < 20 + c then some (decision (o - 20)) else none

def decisionsAt (c p : Nat) : Table Nat AuthoredDecision :=
  if 1 ≤ p then put (decisionsBase c) (owed c) (some (decision c)) else decisionsBase c

def requestsBase (c : Nat) : Table Nat DispatchDuty := fun q =>
  if q < c then some (commitDuty q) else none

def requestsAt (c p : Nat) : Table Nat DispatchDuty :=
  if 2 ≤ p then put (requestsBase c) (transport c) (some (commitDuty c)) else requestsBase c

def repliesBase (c : Nat) : Table Nat WorkReply := fun q => if q < c then some .committed else none

def repliesAt (c p : Nat) : Table Nat WorkReply :=
  if 3 ≤ p then put (repliesBase c) (transport c) (some .committed) else repliesBase c

def priorWorker (c id : Nat) : Prop := 10 ≤ id ∧ id < 10 + c

instance (c id : Nat) : Decidable (priorWorker c id) := inferInstanceAs (Decidable (10 ≤ id ∧ id < 10 + c))

def attemptsBase (c : Nat) : Table SessionId Attempt := fun id =>
  if id = 3 then some runningParent else if id = 4 then some runningHolder
  else if priorWorker c id then some endedWorker else none

def attemptsAt (c p : Nat) : Table SessionId Attempt :=
  if 8 ≤ p then put (put (attemptsBase c) (worker c) (some pendingWorker)) (worker c) (some endedWorker)
  else if 6 ≤ p then put (attemptsBase c) (worker c) (some pendingWorker)
  else attemptsBase c

def ticketsBase (c : Nat) : Table SessionId WorkerTurn := fun id =>
  if priorWorker c id then some (ticketTurn (id - 10)) else none

def ticketsAt (c p : Nat) : Table SessionId WorkerTurn :=
  if 6 ≤ p then put (ticketsBase c) (worker c) (some (ticketTurn c)) else ticketsBase c

def outboxBase (c : Nat) : Table SessionId EscalationKey := fun id =>
  if id = 3 then some parentKey else if id = 4 ∨ priorWorker c id then some holderKey else none

def outboxAt (c p : Nat) : Table SessionId EscalationKey :=
  if 7 ≤ p then put (outboxBase c) (worker c) (some holderKey) else outboxBase c

def failuresBase (c : Nat) : Table SessionId FailureCause := fun id =>
  if priorWorker c id then some .runtimeRefused else none

def failuresAt (c p : Nat) : Table SessionId FailureCause :=
  if 8 ≤ p then put (failuresBase c) (worker c) (some .runtimeRefused) else failuresBase c

def startsBase (c : Nat) : Table SessionId StartClock := fun id =>
  if id = 3 then some parentTicket else if id = 4 then some holderTicket
  else if priorWorker c id then some (workerTicket (id - 10)) else none

def startsAt (c p : Nat) : Table SessionId StartClock :=
  if 6 ≤ p then put (startsBase c) (worker c) (some (workerTicket c)) else startsBase c

def sentBase (c : Nat) : Table SessionId Unit := fun id =>
  if id = 3 ∨ id = 4 ∨ priorWorker c id then some () else none

def sentAt (c p : Nat) : Table SessionId Unit :=
  if 7 ≤ p then put (sentBase c) (worker c) (some ()) else sentBase c

def resultsBase (c : Nat) : Table SessionId StartResult := fun id =>
  if id = 3 then some (.running 0) else if id = 4 then some (.running 1)
  else if priorWorker c id then some (.runtimeRefused (id - 10 + 2)) else none

def resultsAt (c p : Nat) : Table SessionId StartResult :=
  if 8 ≤ p then put (resultsBase c) (worker c) (some (.runtimeRefused (c + 2))) else resultsBase c

def pendingAt : Bool → Table ParentDutyKey ParentDuty
  | false => put (fun _ => none) duty (some parentDutyEntry)
  | true => fun _ => none

def deliveriesAt : Bool → Table (ParentDutyKey × SessionId) Unit
  | false => put (fun _ => none) (duty, 3) (some ())
  | true => fun _ => none

/-- The explicit fleet at position `p` of cycle `c`. -/
def fleetAt (faulty : Bool) (c p : Nat) : TimedFleet.State where
  fleet := {
    engine := {
      world := {
        dispatch := {
          issues := issuesTable
          parents := parentsTable
          obligations := obligationsAt c p
          work := workAt c p
          decided := decidedAt c p
          personAsks := personAsksTable
          creationOrdinals := ordinalsTable
          nextCreationOrdinal := 3 }
        daemon := {
          slots := [2, 0]
          attempts := attemptsAt c p
          acceptedWaits := put (fun _ => none) 0 (some childWait)
          clocks := put (fun _ => none) 3 (some 0)
          runtimeOutbox := outboxAt c p
          workerTickets := ticketsAt c p
          personWaits := fun i => if i = 0 then some 2 else if i = 2 then some 5 else none
          architectAuthority := fun key =>
            if key = parentKey then some 3 else if key = holderKey then some 4 else none }
        agents := {
          decisions := decisionsAt c p
          waitRequests := put (fun _ => none) 0 (some childWait)
          personAskIntents := personAsksTable
          personWaitIntents := fun i => if i = 0 then some 2 else if i = 2 then some 5 else none } }
      pending := pendingAt faulty
      owed := pendingAt faulty
      failures := failuresAt c p
      eligibleSince := put (fun _ => none) childKey (some 0)
      capacity := 2 }
    eligibility := fun i => if i ≤ 2 then some ⟨⟨1, 0⟩, true⟩ else none
    occupied := [holderSlot, parentSlot]
    grants := fun id => if id = 3 then some parentSlot else if id = 4 then some holderSlot else none
    grantReplies := fun id => if id = 3 ∨ id = 4 then some grantReply else none
    workRequests := requestsAt c p
    workReplies := repliesAt c p }
  now := nowAt c p
  startLimit := 1
  backoffCap := 1
  starts := startsAt c p
  sent := sentAt c p
  results := resultsAt c p
  deliveries := deliveriesAt faulty

/-! ## The native facts the cycle maintains

`NativeShape faulty c p n` is the contract between the step proofs and the
service proofs: every tail native state satisfies it. -/

def readsSpec (faulty : Bool) (c : Nat) : Table (NativeDuties.Duty × SessionId) EscalationKey := fun key =>
  match key.1 with
  | .work o => if key.2 = 4 ∧ 20 ≤ o ∧ o ≤ 20 + c then some holderKey else none
  | .parent d => if faulty = false ∧ d = duty ∧ key.2 = 3 then some parentKey else none
  | .refusal _ => none

def failuresSpec (c p : Nat) : Table SessionId NativeDuties.Failure := fun id =>
  if priorWorker c id ∨ (id = worker c ∧ 8 ≤ p) then some ⟨holderKey, id - 10⟩ else none

def consumedSpec (c p : Nat) : Table SessionId Nat := fun id =>
  if priorWorker c id ∨ (id = worker c ∧ 9 ≤ p) then some (owed (id - 10 + 1)) else none

def sourcesSpec (c p : Nat) : Table Nat (NativeDuties.Source × EscalationKey) := fun o =>
  if 21 ≤ o ∧ (o < 21 + c ∨ (o = 21 + c ∧ 9 ≤ p)) then
    some (.session (worker (o - 21)) (o - 21), holderKey) else none

def sequenceSpec (c p : Nat) : Nat := if 8 ≤ p then c + 1 else c

def decisionStamp (j : Nat) : OpaqueModeDrain.Effect := ⟨owed j, .workDecision, .a2, 0⟩
def startStamp (j : Nat) : OpaqueModeDrain.Effect := ⟨worker j, .start, .a2, 0⟩
def grantStamp (j : Nat) : OpaqueModeDrain.Effect := ⟨worker j, .executionGrant, .a2, 0⟩

structure NativeShape (faulty : Bool) (c p : Nat) (n : RuleRunner.NativeState) : Prop where
  limits : n.limits = some {}
  unbuffered : n.pendingInput = none
  unsaved : ∀ id, n.savedReady id = none
  uncontrolled : ∀ i, n.drain.control i = none
  undisposed : ∀ i a, (n.drain.rows i).dispositions a = none
  uncancelled : ∀ attempt, n.drain.workerCancellations attempt = none
  workers : n.workers = {}
  workerSources : n.workerSources = {}
  finalization : n.finalization = {}
  dutyDrain : n.dutyDrain = {}
  releaseEnds : ∀ e, n.releaseEnds e = none
  pendingRelease : n.pendingRelease = none
  reads : n.duties.reads = readsSpec faulty c
  failures : n.duties.failures = failuresSpec c p
  consumed : n.duties.consumedFailures = consumedSpec c p
  sources : n.duties.sources = sourcesSpec c p
  sequence : n.duties.nextSequence = sequenceSpec c p
  decisionEffect : ∀ j, (n.drain.rows 2).effects (.workDecision, owed j) =
    if j < c ∨ (j = c ∧ 1 ≤ p) then some (decisionStamp j) else none
  decisionReceipt : ∀ j, (n.drain.rows 2).receipts (.workDecision, owed j) =
    if j < c ∨ (j = c ∧ 3 ≤ p) then some 0 else none
  startEffect : ∀ j, (n.drain.rows 2).effects (.start, worker j) =
    if j < c ∨ (j = c ∧ 6 ≤ p) then some (startStamp j) else none
  startReceipt : ∀ j, (n.drain.rows 2).receipts (.start, worker j) =
    if j < c ∨ (j = c ∧ 7 ≤ p) then some 0 else none
  grantEffect : ∀ j, (n.drain.rows 2).effects (.executionGrant, worker j) =
    if j < c ∨ (j = c ∧ 7 ≤ p) then some (grantStamp j) else none
  /-- H's architect start stamp, which makes architect 4 the native reader of H's duties. -/
  holderStart : (n.drain.rows 2).effects (.start, 4) = some ⟨4, .start, .a2, 0⟩

/-! ## Cycle native state -/

def sessionDuties (d : NativeDuties.State) (c : Nat) : NativeDuties.State :=
  { d.markSource (.session (worker c) c) holderKey (owed (c + 1)) with
    consumedFailures := put d.consumedFailures (worker c) (some (owed (c + 1))) }

def readWork (d : NativeDuties.State) (c : Nat) : NativeDuties.State :=
  { d with reads := put d.reads (.work (owed (c + 1)), 4) (some holderKey) }

def phaseNative (faulty : Bool) (c p : Nat) (n : RuleRunner.NativeState) : RuleRunner.NativeState :=
  match p with
  | 0 => n.captureFleet (fleetAt faulty c 0) (decideLabel c) (fleetAt faulty c 1)
  | 1 => n.captureFleet (fleetAt faulty c 1) (requestLabel c) (fleetAt faulty c 2)
  | 2 => n.captureFleet (fleetAt faulty c 2) (answerLabel c) (fleetAt faulty c 3)
  | 3 => n.captureFleet (fleetAt faulty c 3) .tick (fleetAt faulty c 4)
  | 4 =>
    match faulty with
    | true => n.captureFleet (fleetAt faulty c 4) enqueueLabel (fleetAt faulty c 4)
    | false => n.captureDutyInput n.duties n.finalization (.parent duty) 3 (fleetAt faulty c 4).now
  | 5 => n.captureFleet (fleetAt faulty c 5) (workerLabel c) (fleetAt faulty c 6)
  | 6 => n.captureFleet (fleetAt faulty c 6) (sendLabel c) (fleetAt faulty c 7)
  | 7 => n.captureFleet (fleetAt faulty c 7) (refuseLabel c) (fleetAt faulty c 8)
  | 8 => { n with
      duties := sessionDuties n.duties c
      choice := n.captureChoice (fleetAt faulty c 8) (fleetAt faulty c 9) }
  | _ => n.captureDutyInput (readWork n.duties c) n.finalization (.work (owed (c + 1))) 4
      (fleetAt faulty c 9).now

def phaseRun (faulty : Bool) (c : Nat) : Nat → RuleRunner.NativeState → RuleRunner.NativeState
  | 0, n => n
  | p + 1, n => phaseNative faulty c p (phaseRun faulty c p n)

def cycleNative (base : RuleRunner.NativeState) (faulty : Bool) : Nat → RuleRunner.NativeState
  | 0 => base
  | c + 1 => phaseRun faulty c 10 (cycleNative base faulty c)

def nativeAt (base : RuleRunner.NativeState) (faulty : Bool) (c p : Nat) : RuleRunner.NativeState :=
  phaseRun faulty c p (cycleNative base faulty c)

def tailState (m : OpaqueMerge.State) (faulty : Bool) (c p : Nat) : RuleRunner.State :=
  { fleet := fleetAt faulty c p, merge := m, mode := OpaqueModeDrain.initial .a2,
    native := nativeAt (forkEnd m faulty).native faulty c p }

def tailOwner (p : Nat) : Part :=
  match p with
  | 0 => .agent
  | 2 | 8 => .dispatch
  | _ => .daemon

def tailEvent (faulty : Bool) (c p : Nat) : RuleRunner.Event :=
  match p with
  | 0 => .fleet (decideLabel c)
  | 1 => .fleet (requestLabel c)
  | 2 => .fleet (answerLabel c)
  | 3 => .fleet .tick
  | 4 => if faulty then .fleet enqueueLabel else .dutyInput (.parent duty) 3
  | 5 => .fleet (workerLabel c)
  | 6 => .fleet (sendLabel c)
  | 7 => .fleet (refuseLabel c)
  | 8 => .duties (sessionEvent c)
  | _ => .dutyInput (.work (owed (c + 1))) 4

/-- Tail sample `n` is position `n % 10` of cycle `n / 10`. -/
def tailAt (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) : RuleRunner.State :=
  tailState m faulty (n / 10) (n % 10)

/-! ## The finite prefix and fork, samples `0`–`44` -/

def prefixState (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 22 then bootPart m n
  else if n ≤ 28 then twoAdmitted m
  else match n with
    | 29 => holderChoice m
    | 30 => holderRead m
    | 31 => holderAsked m
    | 32 => holderAskCommitted m
    | 33 => holderDeclared m
    | 34 => holderWaiting m
    | 35 => parentAsked m
    | 36 => parentAskCommitted m
    | 37 => parentDeclared m
    | _ => forkState m faulty (n - 38)

def prefixSender (faulty : Bool) (n : Nat) : RuleRunner.SenderState :=
  if n ≤ 22 then {}
  else match n with
    | 23 => CloseMail.offered {} parentGrantRef
    | 24 => CloseMail.arrived {} parentGrantRef
    | 25 => CloseMail.received {} parentGrantRef grantPayload
    | 26 => CloseMail.offered (CloseMail.received {} parentGrantRef grantPayload) holderGrantRef
    | 27 => CloseMail.arrived (CloseMail.received {} parentGrantRef grantPayload) holderGrantRef
    | 42 => if faulty then grantMail else CloseMail.offered grantMail parentDutyRef
    | 43 => if faulty then grantMail else CloseMail.arrived grantMail parentDutyRef
    | 44 => tailMail faulty
    | _ => grantMail

def prefixOwner (faulty : Bool) (n : Nat) : Part :=
  match n with
  | 0 | 1 | 3 | 8 | 9 | 11 | 12 | 13 | 22 | 25 | 28 | 31 | 35 => .dispatch
  | 14 | 30 | 32 | 34 | 36 => .agent
  | 39 => if faulty then .daemon else .dispatch
  | 41 => if faulty then .daemon else .dispatch
  | _ => .daemon

def prefixEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  match n with
  | 0 => .fleet (createLabel 0)
  | 1 => .eligibility (verdict 0)
  | 2 => .fleet (reserveLabel 3)
  | 3 => .fleet (replyLabel 3)
  | 4 => .fleet (.start parentKey 3)
  | 5 => .fleet (.send 3)
  | 6 => .ingress (.ready 3)
  | 7 => .acceptReady 3
  | 8 => .fleet (createLabel 2)
  | 9 => .eligibility (verdict 2)
  | 10 => .fleet (reserveLabel 4)
  | 11 => .fleet (replyLabel 4)
  | 12 => .fleet (createLabel 1)
  | 13 => .eligibility (verdict 1)
  | 14 => .fleet declareLabel
  | 15 => .fleet acceptLabel
  | 16 => .fleet eligibleLabel
  | 17 => .fleet .tick
  | 18 => .fleet (.start holderKey 4)
  | 19 => .fleet (.send 4)
  | 20 => .ingress (.ready 4)
  | 21 => .acceptReady 4
  | 22 => .sender (.offer parentGrantRef)
  | 23 => .sender (.arrive parentGrantRef)
  | 24 => .sender (.receive parentGrantRef)
  | 25 => .sender (.offer holderGrantRef)
  | 26 => .sender (.arrive holderGrantRef)
  | 27 => .sender (.receive holderGrantRef)
  | 28 => .openChoice holderKey (owed 0)
  | 29 => .dutyInput (.work (owed 0)) 4
  | 30 => .fleet (askLabel 5 4)
  | 31 => .fleet (commitAskLabel 5)
  | 32 => .fleet (personWaitLabel 2 5 4)
  | 33 => .fleet (registerLabel 2)
  | 34 => .fleet (askLabel 2 3)
  | 35 => .fleet (commitAskLabel 2)
  | 36 => .fleet (personWaitLabel 0 2 3)
  | 37 => .fleet (registerLabel 0)
  | 38 => .fleet enqueueLabel
  | 39 => .fleet (if faulty then enqueueLabel else commitLabel)
  | 40 => .dutyInput (.parent duty) 3
  | 41 => if faulty then .fleet enqueueLabel else .sender (.offer parentDutyRef)
  | 42 => if faulty then .fleet enqueueLabel else .sender (.arrive parentDutyRef)
  | _ => if faulty then .fleet enqueueLabel else .sender (.receive parentDutyRef)

def prefixSenderEvent (faulty : Bool) (n : Nat) : Option RuleRunner.SenderAction :=
  match n with
  | 22 => some (.offer parentGrantRef)
  | 23 => some (.arrive parentGrantRef)
  | 24 => some (.receive parentGrantRef)
  | 25 => some (.offer holderGrantRef)
  | 26 => some (.arrive holderGrantRef)
  | 27 => some (.receive holderGrantRef)
  | 41 => if faulty then none else some (.offer parentDutyRef)
  | 42 => if faulty then none else some (.arrive parentDutyRef)
  | 43 => if faulty then none else some (.receive parentDutyRef)
  | _ => none

/-! ## The whole run: prefix below sample `44`, cycle from sample `44` -/

def fullState (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) : RuleRunner.State :=
  if n < 44 then prefixState m faulty n else tailAt m faulty (n - 44)

def fullSender (faulty : Bool) (n : Nat) : RuleRunner.SenderState :=
  if n < 44 then prefixSender faulty n else tailMail faulty

def fullOwner (faulty : Bool) (n : Nat) : Part :=
  if n < 44 then prefixOwner faulty n else tailOwner ((n - 44) % 10)

def fullEvent (faulty : Bool) (n : Nat) : RuleRunner.Event :=
  if n < 44 then prefixEvent faulty n else tailEvent faulty ((n - 44) / 10) ((n - 44) % 10)

def fullSenderEvent (faulty : Bool) (n : Nat) : Option RuleRunner.SenderAction :=
  if n < 44 then prefixSenderEvent faulty n else none

end Engine.V7.Proofs.R12_20.Productive
