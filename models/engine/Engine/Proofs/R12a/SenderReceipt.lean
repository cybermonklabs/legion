import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 RuleRunner

def replyOffered (before : SenderState) (req : RequestRef) : SenderState :=
  { before with offered := put before.offered req (some ()) }

def replyArrived (before : SenderState) (req : RequestRef) : SenderState :=
  { replyOffered before req with arrived := put before.arrived req (some ()) }

def replySettled (before : SenderState) (req : RequestRef) (reply : ReplyPayload) : SenderState :=
  let taken := replyArrived before req
  { taken with
    reply := put taken.reply req (some reply)
    offered := put taken.offered req none
    arrived := put taken.arrived req none
    expired := put taken.expired req none }

/-- The three real transport edges preserve the fleet sample, including
its clock and selected cutoff. The caller supplies the corresponding
raw arrival in the input script at the middle edge. -/
theorem settleNativeReplyEdges (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (req : RequestRef) (reply : ReplyPayload) (unbuffered : s.native.pendingInput = none)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
    (durable : DurableReply s req = some reply) (fresh : before.reply req = none)
    (notOffered : before.offered req = none) (notArrived : before.arrived req = none) :
    ComposedStep rules s before .dispatch (.sender (.offer req)) (some (.offer req)) s (replyOffered before req) ∧
      ComposedStep rules s (replyOffered before req) (SenderOwner req) (.sender (.arrive req)) (some (.arrive req))
        s (replyArrived before req) ∧
      ComposedStep rules s (replyArrived before req) (SenderOwner req) (.sender (.receive req)) (some (.receive req))
        s (replySettled before req reply) := by
  let offered := replyOffered before req
  let arrived := replyArrived before req
  have existsReply : DurableReply s req ≠ none := by intro missing; rw [durable] at missing; cases missing
  have offer : SenderStep s before .dispatch (.offer req) offered :=
    .offer _ _ nonWork recorded existsReply fresh notOffered
  have emitted : offered.offered req = some () := by simp [offered, replyOffered, put]
  have arrival : SenderStep s offered (SenderOwner req) (.arrive req) arrived :=
    .arrive _ _ nonWork emitted notArrived fresh
  have seen : arrived.arrived req = some () := by simp [arrived, replyArrived, put]
  have receipt := SenderStep.receive (s := s) arrived req reply nonWork recorded durable fresh emitted seen
  have urgent (action : SenderAction) : NativeUrgency.permits rules s (.sender action) := by
    unfold NativeUrgency.permits
    split <;> exact Or.inr (Or.inl (by simp [Rules.allowsNormal, unbuffered]))
  have composedReceive : ComposedStep rules s arrived (SenderOwner req) (.sender (.receive req))
      (some (.receive req)) s (replySettled before req reply) := by
    exact ⟨rfl, ⟨rfl, receipt⟩, urgent _⟩
  exact ⟨⟨rfl, ⟨rfl, offer⟩, urgent _⟩, ⟨rfl, ⟨rfl, arrival⟩, urgent _⟩, composedReceive⟩

theorem settleNativeReply (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (req : RequestRef) (reply : ReplyPayload) (unbuffered : s.native.pendingInput = none)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
    (durable : DurableReply s req = some reply) (fresh : before.reply req = none)
    (notOffered : before.offered req = none) (notArrived : before.arrived req = none) :
    ∃ offered arrived settled : SenderState,
      ComposedStep rules s before .dispatch (.sender (.offer req)) (some (.offer req)) s offered ∧
      ComposedStep rules s offered (SenderOwner req) (.sender (.arrive req)) (some (.arrive req)) s arrived ∧
      ComposedStep rules s arrived (SenderOwner req) (.sender (.receive req)) (some (.receive req)) s settled ∧
      settled.reply req = some reply ∧ settled.offered req = none ∧ settled.arrived req = none := by
  obtain ⟨offer, arrive, receive⟩ :=
    settleNativeReplyEdges rules s before req reply unbuffered nonWork recorded durable fresh notOffered notArrived
  exact ⟨_, _, _, offer, arrive, receive, by simp [replySettled, put]⟩

#print axioms replyOffered
#print axioms replyArrived
#print axioms replySettled
#print axioms settleNativeReplyEdges

#print axioms settleNativeReply

def grantAndStop (grant : ReplyPayload) : Nat → SenderState
  | 0 => {}
  | 1 => replyOffered {} (.grant 3)
  | 2 => replyArrived {} (.grant 3)
  | 3 => replySettled {} (.grant 3) grant
  | 4 => replyOffered (replySettled {} (.grant 3) grant) (.terminal 2)
  | 5 => replyArrived (replySettled {} (.grant 3) grant) (.terminal 2)
  | _ => replySettled (replySettled {} (.grant 3) grant) (.terminal 2) (.terminal .committed)

def grantAndStopTag : Nat → Option SenderAction
  | 0 => some (.offer (.grant 3))
  | 1 => some (.arrive (.grant 3))
  | 2 => some (.receive (.grant 3))
  | 3 => some (.offer (.terminal 2))
  | 4 => some (.arrive (.terminal 2))
  | 5 => some (.receive (.terminal 2))
  | _ => none

def grantAndStopOwner (n : Nat) : Part :=
  match grantAndStopTag n with
  | some (.offer _) => .dispatch
  | some (.arrive req) | some (.receive req) => SenderOwner req
  | _ => .daemon

def grantAndStopEvent (n : Nat) : RuleRunner.Event := (grantAndStopTag n).elim (.fleet .tick) .sender

theorem grantAndStopEdges (rules : Rules) (s : RuleRunner.State) (grant : ReplyPayload)
    (clear : s.native.pendingInput = none)
    (grantRecorded : RequestRecorded s (.grant 3)) (terminalRecorded : RequestRecorded s (.terminal 2))
    (grantDurable : DurableReply s (.grant 3) = some grant)
    (terminalDurable : DurableReply s (.terminal 2) = some (.terminal .committed))
    (n : Nat) (within : n < 6) :
    ComposedStep rules s (grantAndStop grant n) (grantAndStopOwner n) (grantAndStopEvent n)
      (grantAndStopTag n) s (grantAndStop grant (n + 1)) := by
  obtain ⟨offerGrant, arriveGrant, takeGrant⟩ :=
    settleNativeReplyEdges rules s {} (.grant 3) grant clear
      (by intro _ impossible; cases impossible) grantRecorded grantDurable rfl rfl rfl
  obtain ⟨offerStop, arriveStop, takeStop⟩ :=
    settleNativeReplyEdges rules s (replySettled {} (.grant 3) grant) (.terminal 2) (.terminal .committed) clear
      (by intro _ impossible; cases impossible) terminalRecorded terminalDurable rfl rfl rfl
  rcases n with _ | _ | _ | _ | _ | _ | n
  · exact offerGrant
  · exact arriveGrant
  · exact takeGrant
  · exact offerStop
  · exact arriveStop
  · exact takeStop
  · omega

theorem grantAndStopClear (grant : ReplyPayload) (req : RequestRef) :
    (grantAndStop grant 6).offered req = none ∧
    (grantAndStop grant 6).arrived req = none ∧ (grantAndStop grant 6).expired req = none := by
  by_cases stop : req = .terminal 2 <;> by_cases grantReq : req = .grant 3 <;>
    simp [grantAndStop, replySettled, replyArrived, replyOffered, put, stop, grantReq]

#print axioms grantAndStopEdges
#print axioms grantAndStopClear

def settleOne (before : SenderState) (req : RequestRef) (reply : ReplyPayload) : Nat → SenderState
  | 0 => before
  | 1 => replyOffered before req
  | 2 => replyArrived before req
  | _ => replySettled before req reply

def settleOneTag (req : RequestRef) : Nat → Option SenderAction
  | 0 => some (.offer req)
  | 1 => some (.arrive req)
  | 2 => some (.receive req)
  | _ => none

def settleOnePart (req : RequestRef) (n : Nat) : Part := if n = 0 then .dispatch else SenderOwner req

def settleOneEvent (req : RequestRef) (n : Nat) : RuleRunner.Event :=
  (settleOneTag req n).elim (.fleet .tick) .sender

theorem settleOneEdge (rules : Rules) (s : RuleRunner.State) (before : SenderState)
    (req : RequestRef) (reply : ReplyPayload) (unbuffered : s.native.pendingInput = none)
    (nonWork : ∀ id, req ≠ .work id) (recorded : RequestRecorded s req)
    (durable : DurableReply s req = some reply) (fresh : before.reply req = none)
    (notOffered : before.offered req = none) (notArrived : before.arrived req = none)
    (n : Nat) (beforeEnd : n < 3) :
    ComposedStep rules s (settleOne before req reply n) (settleOnePart req n) (settleOneEvent req n)
      (settleOneTag req n) s (settleOne before req reply (n + 1)) := by
  obtain ⟨offer, arrive, receive⟩ :=
    settleNativeReplyEdges rules s before req reply unbuffered nonWork recorded durable fresh notOffered notArrived
  rcases n with _ | _ | _ | n
  · exact offer
  · exact arrive
  · exact receive
  · omega

#print axioms settleOneEdge

end Engine.V7.Contracts.Proofs.R12a
