import Cores.Daemon.Workflow
import Cores.Delivery.Step

namespace Daemon

structure WorkflowDeliveryNotice where
  notice : String
  ref : ID
  deriving DecidableEq, Repr, Inhabited

structure WorkflowDeliveryPublish where
  effect : Core.EffectID
  notice : String
  deriving DecidableEq, Repr, Inhabited

structure WorkflowDeliveryState where
  workflow : WorkflowState
  delivery : Delivery.State
  notices : List WorkflowDeliveryNotice
  publishes : List WorkflowDeliveryPublish := []
  deriving DecidableEq, Repr, Inhabited

def partDelivery : Part := "delivery"
def partRoute : Part := "route"
def refuseExternalNoticeCarried : String := "refuse_external_notice_carried"
def refuseDeliveryEvent : String := "refuse_delivery_event"

structure WorkflowDeliveryRefusal where
  kind : String
  ref : ID
  event : Delivery.EventKind
  deriving DecidableEq, Repr, Inhabited

structure WorkflowDeliveryEvent where
  part : Part
  workflow : WorkflowEvent
  delivery : Delivery.Event
  deriving DecidableEq, Repr, Inhabited

def workflowDeliveryWorkflowEvent (e : WorkflowEvent) : WorkflowDeliveryEvent :=
  { part := e.part, workflow := e, delivery := default }

def workflowDeliveryDeliveryEvent (e : Delivery.Event) : WorkflowDeliveryEvent :=
  { part := partDelivery, workflow := default, delivery := e }

structure WorkflowDeliveryEffect where
  part : Part
  workflow : WorkflowEffect
  delivery : Delivery.Effect
  route : WorkflowDeliveryRefusal := default
  deriving DecidableEq, Repr, Inhabited

structure WorkflowDeliveryRouting where
  s : WorkflowDeliveryState
  effects : List WorkflowDeliveryEffect

/-- `allowsDelivery`: lifecycle and retry facts, and results or receipts only for this route's own
notices and publishes: a `turn_ended` only of the launch whose turn showed one of its notices, since
that turn's end carries the notice. -/
def allowsWorkflowDelivery (s : WorkflowDeliveryState) (e : Delivery.Event) : Bool :=
  if e.kind == Delivery.EventFacts || e.kind == Delivery.EventUp || e.kind == Delivery.EventDown ||
     e.kind == Delivery.EventTick || e.kind == Delivery.EventRestart then true
  else if e.kind == Delivery.EventNoticeShown then s.notices.any (fun n => n.notice == e.noticeShown.notice)
  else if e.kind == Delivery.EventTurnEnded then
    s.delivery.notices.any fun n =>
      n.attempt.shown && n.attempt.recipient == e.turn.agent && n.attempt.launch == e.turn.launch &&
        s.notices.any fun b => b.notice == n.id
  else if e.kind == Delivery.EventBegin then s.publishes.any (fun p => p.effect == e.effect)
  else if e.kind == Delivery.EventPublished then s.publishes.any (fun p => p.effect == e.published.effect)
  else false

def workflowDeliveryTable (l : Limits) (at_ : Core.Time) (ref : ID)
    (r : WorkflowDeliveryRouting) : WorkflowDeliveryRouting :=
  let (s, effects) := stepWorkflow l r.s.workflow (workflowTableEvent (noticeCarriedEvent at_ ref))
  { s := { r.s with workflow := s },
    effects := r.effects ++ effects.map (fun f =>
      { part := f.part, workflow := f, delivery := default }) }

def workflowDeliveryCarried (l : Limits) (at_ : Core.Time)
    (r : WorkflowDeliveryRouting) (f : Delivery.Effect) : WorkflowDeliveryRouting :=
  let r := { r with effects := r.effects ++ [{ part := partDelivery, workflow := default, delivery := f }] }
  let r := if f.kind == Delivery.EffectPublish &&
      r.s.notices.any (fun n => n.notice == f.publish.notice) then
    { r with s := { r.s with publishes := r.s.publishes ++ [{ effect := f.id, notice := f.publish.notice }] } }
    else r
  if f.kind != Delivery.EffectNoticeCarried then r
  else match r.s.notices.find? (fun n => n.notice == f.noticeCarried.notice) with
    | none => r
    | some n =>
      if !(r.s.workflow.table.entries.any (fun entry => entry.id == n.ref)) then r
      else
        let r := workflowDeliveryTable l at_ n.ref r
        if r.s.workflow.table.entries.any (fun entry => entry.id == n.ref) then r
        else
          let notices := Delivery.removeFirst (fun n => n.notice == f.noticeCarried.notice) r.s.notices
          { r with s := { r.s with notices := notices } }

def workflowDeliveryDeliver (l : Limits) (dl : Delivery.Limits)
    (r : WorkflowDeliveryRouting) (e : Delivery.Event) : WorkflowDeliveryRouting :=
  let (s, effects) := Delivery.step dl r.s.delivery e
  let r := effects.foldl (workflowDeliveryCarried l e.«at») { r with s := { r.s with delivery := s } }
  { r with s := { r.s with publishes := r.s.publishes.filter fun p =>
    r.s.delivery.pending.any (fun pending => pending.id == p.effect && pending.kind == Delivery.EffectPublish) } }

def workflowDeliveryStop (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time)
    (r : WorkflowDeliveryRouting) (f : WorkflowEffect) : WorkflowDeliveryRouting :=
  let r := { r with effects := r.effects ++ [{ part := f.part, workflow := f, delivery := default }] }
  if f.part != partWorkflow || f.workflow.kind != Workflow.EffectStop then r
  else
    let stop := f.workflow
    let ref : ID := { kind := Workflow.ObligationNotice,
                      subject := Core.workflowNoticeSubject f.issue stop.notice.task, episode := stop.id }
    if !(r.s.workflow.table.entries.any (fun entry => entry.id == ref)) then r
    else
      let id := "workflow-stop:" ++ toString f.issue.toUTF8.size ++ ":" ++ f.issue ++ ":" ++ toString stop.id
      if r.s.notices.any (fun n => n.notice == id) then r
      else
        let s := { r.s with notices := r.s.notices ++ [{ notice := id, ref := ref }] }
        let ready : Delivery.NoticeReady := { notice := id, to := stop.notice.to, issue := f.issue,
                                               cause := stop.notice.kind, telling := true }
        let event : Delivery.Event := { (default : Delivery.Event) with
          kind := Delivery.EventNoticeReady, «at» := at_, noticeReady := ready }
        workflowDeliveryDeliver l dl { r with s := s } event

def stepWorkflowDelivery (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  let r : WorkflowDeliveryRouting := { s := s, effects := [] }
  let r :=
    if e.part = partWorkflow ∨ e.part = partTable then
      if e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried" then
        let refusal : WorkflowDeliveryRefusal :=
          { (default : WorkflowDeliveryRefusal) with kind := refuseExternalNoticeCarried, ref := e.workflow.table.ref }
        { r with effects := [{ part := partRoute, workflow := default, delivery := default, route := refusal }] }
      else
        let (s, effects) := stepWorkflow l r.s.workflow e.workflow
        let at_ := if e.workflow.part = partTable then e.workflow.table.at_ else e.workflow.workflow.«at»
        effects.foldl (workflowDeliveryStop l dl at_) { r with s := { r.s with workflow := s } }
    else if e.part = partDelivery then
      if allowsWorkflowDelivery s e.delivery then workflowDeliveryDeliver l dl r e.delivery
      else
        let refusal : WorkflowDeliveryRefusal :=
          { (default : WorkflowDeliveryRefusal) with kind := refuseDeliveryEvent, event := e.delivery.kind }
        { r with effects := [{ part := partRoute, workflow := default, delivery := default, route := refusal }] }
    else r
  (r.s, r.effects)

end Daemon
