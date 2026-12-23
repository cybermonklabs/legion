import Engine.Proofs.R12b.EarlyAnswerHistory
import Engine.Proofs.R12b.AdmissionCertificate
import Engine.Proofs.R12b.RootShutdown
import Engine.Proofs.R12b.Quiet
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Proofs.R12b.PrematureRelease

open Engine.V6 Contracts TimedFleet FairContinuation EarlyAnswerTrace
open Contracts.Proofs.R12a2
open RuleRunner (SenderState SenderAction RequestRef ReplyPayload DurableReply)

noncomputable section

private def merge : OpaqueMerge.State :=
  OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
private def stoppedAt (faulty : Bool) := RootShutdown.stopped (afterWaitFork merge faulty)
private def retired (faulty : Bool) := RootShutdown.retired (afterWaitFork merge faulty)
private def settled (faulty : Bool) :=
  if faulty then Settled.atClock (retired true) 1 else RootShutdown.released (afterWaitFork merge false)

private theorem stopContext (faulty : Bool) : RootShutdown.Context (releaseRule faulty) (afterWaitFork merge faulty) := by
  cases faulty <;> constructor <;> first
    | rfl
    | exact (fun h => by cases h)
    | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩

private theorem originalCleanup : RuleRunner.Step Original (retired false) .daemon
    (.fleet RootShutdown.release) (settled false) :=
  RootShutdown.releasesObsoleteSlot (stopContext false) (List.mem_cons_self ..)

private theorem noLiveWorker (id : Nat) (key : EscalationKey) :
    (world (retired true)).daemon.attempts id ≠ some ⟨key, .worker, .running⟩ := by
  intro found
  by_cases same : id = 3
  · subst id; cases found
  · change (put (fun _ : SessionId => none) 3
      (some (⟨RootShutdown.key, .architect, .running⟩ : Attempt)) id).map _ = some _ at found
    simp [put, same] at found

private theorem mutantClock : RuleRunner.Step prematureRules (retired true) .daemon
    (.fleet .tick) (settled true) :=
  settledClockStep (retired true) 0 rfl rfl rfl rfl noLiveWorker

private def grantRef : RequestRef := .grant 3
private def stopRef : RequestRef := .terminal 4
private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : ReplyPayload := .terminal .committed
private def grantReceived := CloseMail.received {} grantRef grantReply
private def mailComplete := CloseMail.received grantReceived stopRef stopReply

private def grantMailbox (faulty : Bool) :=
  CloseMail.exchange (rules := releaseRule faulty) (s := settled faulty)
    (before := {}) (req := grantRef) (reply := grantReply)
    (fun _ h => by cases h) (by cases faulty <;> intro h <;> cases h)
    (by cases faulty <;> rfl) (CloseMail.vacantEmpty grantRef) (by cases faulty <;> rfl)

private def stopMailbox (faulty : Bool) :=
  CloseMail.exchange (rules := releaseRule faulty) (s := settled faulty)
    (before := grantReceived) (req := stopRef) (reply := stopReply)
    (fun _ h => by cases h) (by cases faulty <;> intro h <;> cases h)
    (by cases faulty <;> rfl)
    (CloseMail.receivedKeepsVacant (req := grantRef) (reply := grantReply) (by decide) (CloseMail.vacantEmpty stopRef))
    (by cases faulty <;> rfl)

private def state (faulty : Bool) : Nat → RuleRunner.State
  | 14 => RootShutdown.submitted (afterWaitFork merge faulty)
  | 15 => stoppedAt faulty
  | 16 => RootShutdown.buffered (afterWaitFork merge faulty)
  | 17 => retired faulty
  | 18 | 19 | 20 | 21 | 22 | 23 | 24 => settled faulty
  | n => releaseSample merge faulty n

private def mail : Nat → SenderState
  | 19 => CloseMail.offered {} grantRef
  | 20 => CloseMail.arrived {} grantRef
  | 21 => grantReceived
  | 22 => CloseMail.offered grantReceived stopRef
  | 23 => CloseMail.arrived grantReceived stopRef
  | 24 => mailComplete
  | _ => {}

private def owner : Nat → Part
  | 13 => .agent
  | 14 | 18 | 21 => .dispatch
  | n => if n < 13 then releaseOwner n else .daemon

private def event (faulty : Bool) : Nat → RuleRunner.Event
  | 13 => .fleet RootShutdown.submit
  | 14 => .fleet RootShutdown.answer
  | 15 => .ingress (.stopFeed RootShutdown.receipt)
  | 16 => .applyStop RootShutdown.receipt
  | 17 => .fleet (if faulty then .tick else RootShutdown.release)
  | 18 => .sender (.offer grantRef)
  | 19 => .sender (.arrive grantRef)
  | 20 => .sender (.receive grantRef)
  | 21 => .sender (.offer stopRef)
  | 22 => .sender (.arrive stopRef)
  | 23 => .sender (.receive stopRef)
  | n => if n < 13 then releaseEvent faulty n else .fleet .tick

private def signal : Nat → Option SenderAction
  | 18 => some (.offer grantRef)
  | 19 => some (.arrive grantRef)
  | 20 => some (.receive grantRef)
  | 21 => some (.offer stopRef)
  | 22 => some (.arrive stopRef)
  | 23 => some (.receive stopRef)
  | _ => none

private def stoppedPrefix (faulty : Bool) : Prefix (releaseRule faulty) 24 where
  state := state faulty
  sender := mail
  owner := owner
  event := event faulty
  senderEvent := signal
  valid n within := by
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    all_goals first
      | exact (registeredReleasePrefix merge faulty).valid _ (by decide)
      | exact (grantMailbox faulty).1 | exact (grantMailbox faulty).2.1 | exact (grantMailbox faulty).2.2
      | exact (stopMailbox faulty).1 | exact (stopMailbox faulty).2.1 | exact (stopMailbox faulty).2.2
      | exact CloseMail.normalLocalStep (RootShutdown.submitStop (stopContext faulty))
          (by cases faulty <;> exact (show True from trivial))
      | exact CloseMail.normalLocalStep (RootShutdown.commitStop (stopContext faulty))
          (by cases faulty <;> exact (show True from trivial))
      | exact CloseMail.normalLocalStep (RootShutdown.takeStop (stopContext faulty))
          (by cases faulty <;> exact (show True from trivial))
      | exact ⟨RootShutdown.applyStop _, rfl, by cases faulty <;> exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)⟩
      | (cases faulty
         · exact CloseMail.normalLocalStep originalCleanup (show True from trivial)
         · exact CloseMail.normalLocalStep mutantClock (show True from trivial))
      | omega

#print axioms stoppedPrefix

end

end Engine.V7.Proofs.R12b.PrematureRelease
