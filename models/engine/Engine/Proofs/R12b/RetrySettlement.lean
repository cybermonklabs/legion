import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.RootShutdown
import Engine.Proofs.R12a2.CloseMail

namespace Engine.V7.Proofs.R12b.RetryTrace

open Engine.V6 Contracts FairContinuation Contracts.Proofs.R12a2
open RuleRunner (RequestRef ReplyPayload SenderState SenderAction)

private def grantRef : RequestRef := .grant 3
private def stopRef : RequestRef := .terminal 4
private def grantReply : ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : ReplyPayload := .terminal .committed
private def grantReceived := CloseMail.received {} grantRef grantReply
private def received := CloseMail.received grantReceived stopRef stopReply

private def state (s : RuleRunner.State) : Nat → RuleRunner.State
  | 0 => s
  | 1 => RootShutdown.submitted s
  | 2 => RootShutdown.stopped s
  | 3 => RootShutdown.buffered s
  | 4 => RootShutdown.retired s
  | _ => RootShutdown.released s

private def mail : Nat → SenderState
  | 6 => CloseMail.offered {} grantRef
  | 7 => CloseMail.arrived {} grantRef
  | 8 => grantReceived
  | 9 => CloseMail.offered grantReceived stopRef
  | 10 => CloseMail.arrived grantReceived stopRef
  | 11 => received
  | _ => {}

private def owner : Nat → Part
  | 0 | 9 | 10 => .agent
  | 1 | 5 | 8 => .dispatch
  | _ => .daemon

private def event : Nat → RuleRunner.Event
  | 0 => .fleet RootShutdown.submit
  | 1 => .fleet RootShutdown.answer
  | 2 => .ingress (.stopFeed RootShutdown.receipt)
  | 3 => .applyStop RootShutdown.receipt
  | 4 => .fleet RootShutdown.release
  | 5 => .sender (.offer grantRef)
  | 6 => .sender (.arrive grantRef)
  | 7 => .sender (.receive grantRef)
  | 8 => .sender (.offer stopRef)
  | 9 => .sender (.arrive stopRef)
  | 10 => .sender (.receive stopRef)
  | _ => .fleet .tick

private def signal : Nat → Option SenderAction
  | 5 => some (.offer grantRef)
  | 6 => some (.arrive grantRef)
  | 7 => some (.receive grantRef)
  | 8 => some (.offer stopRef)
  | 9 => some (.arrive stopRef)
  | 10 => some (.receive stopRef)
  | _ => none

private structure Shutdown (rules : Rules) (s : RuleRunner.State) : Prop where
  context : RootShutdown.Context rules s
  held : RootShutdown.res ∈ (fleet (RootShutdown.retired s)).occupied
  grant : RuleRunner.DurableReply (RootShutdown.released s) grantRef = some grantReply
  owed : RuleRunner.DurableReply (RootShutdown.released s) stopRef = some stopReply
  grantRecorded : RuleRunner.RequestRecorded (RootShutdown.released s) grantRef
  stopRecorded : RuleRunner.RequestRecorded (RootShutdown.released s) stopRef
  normal : ∀ n < 5, n ≠ 3 → rules.allowsNormal (state s n).native
  consumesStop : RuleRunner.NativeUrgency.permits rules (state s 3) (event 3)

/-- The root shutdown and both ordinary mail receipts leave the typed work
cursor untouched. Both retry comparisons can use this same suffix. -/
private def suffix {rules : Rules} {s : RuleRunner.State} (w : Shutdown rules s) : Prefix rules 11 where
  state := state s
  sender := mail
  owner := owner
  event := event
  senderEvent := signal
  valid n bound := by
    have grant := CloseMail.exchange (before := {}) (req := grantRef) (reply := grantReply)
      (rules := rules) (fun _ h => by cases h) w.grantRecorded w.grant
      (CloseMail.vacantEmpty grantRef) rfl
    have stop := CloseMail.exchange (before := grantReceived) (req := stopRef) (reply := stopReply)
      (rules := rules) (fun _ h => by cases h) w.stopRecorded w.owed
      (CloseMail.receivedKeepsVacant (req := grantRef) (reply := grantReply) (by decide)
        (CloseMail.vacantEmpty stopRef)) rfl
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later
    · exact CloseMail.normalLocalStep (RootShutdown.submitStop w.context) (w.normal 0 (by decide) (by decide))
    · exact CloseMail.normalLocalStep (RootShutdown.commitStop w.context) (w.normal 1 (by decide) (by decide))
    · exact CloseMail.normalLocalStep (RootShutdown.takeStop w.context) (w.normal 2 (by decide) (by decide))
    · exact ⟨RootShutdown.applyStop w.context, rfl, w.consumesStop⟩
    · exact CloseMail.normalLocalStep (RootShutdown.releasesObsoleteSlot w.context w.held)
        (w.normal 4 (by decide) (by decide))
    · exact grant.1
    · exact grant.2.1
    · exact grant.2.2
    · exact stop.1
    · exact stop.2.1
    · exact stop.2.2
    · omega

private theorem ordinarySuffix (merge : OpaqueMerge.State) : Shutdown Original (recovered merge) := by
  constructor
  · constructor <;> first | rfl | exact (fun h => by cases h) | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact List.mem_cons_self ..
  · rfl
  · rfl
  · intro h; cases h
  · intro h; cases h
  · intro n before notApply
    rcases n with _ | _ | _ | _ | _ | later <;> first | exact (show True from trivial) | omega
  · exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

private theorem lostSuffix (merge : OpaqueMerge.State) :
    Shutdown { request := .dropsTimedOutRetry } (lost merge) := by
  constructor
  · constructor <;> first | rfl | exact (fun h => by cases h) | exact ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩
  · exact List.mem_cons_self ..
  · rfl
  · rfl
  · intro h; cases h
  · intro h; cases h
  · intro n before notApply
    rcases n with _ | _ | _ | _ | _ | later <;> first | exact (show True from trivial) | omega
  · exact Or.inr (Or.inr ⟨_, rfl, rfl⟩)

def recoveredShutdown (merge : OpaqueMerge.State) : Prefix Original 11 := suffix (ordinarySuffix merge)

def lostShutdown (merge : OpaqueMerge.State) : Prefix { request := .dropsTimedOutRetry } 11 :=
  suffix (lostSuffix merge)

theorem retryShutdownPreservesReceipts (merge : OpaqueMerge.State) :
    ((recoveredShutdown merge).state 11).request = (recovered merge).request ∧
    ((lostShutdown merge).state 11).request = (lost merge).request ∧
    (recoveredShutdown merge).sender 11 = (lostShutdown merge).sender 11 := ⟨rfl, rfl, rfl⟩

#print axioms recoveredShutdown
#print axioms lostShutdown
#print axioms retryShutdownPreservesReceipts

end Engine.V7.Proofs.R12b.RetryTrace
