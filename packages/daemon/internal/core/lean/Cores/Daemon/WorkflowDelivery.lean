import Cores.Daemon.Workflow
import Cores.Delivery.Step

namespace Daemon

structure WorkflowDeliveryNotice where
  notice : String
  ref : ID
  deriving DecidableEq, Repr, Inhabited

structure WorkflowDeliveryState where
  workflow : WorkflowState
  delivery : Delivery.State
  notices : List WorkflowDeliveryNotice
  deriving DecidableEq, Repr, Inhabited

def partDelivery : Part := "delivery"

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
  deriving DecidableEq, Repr, Inhabited

private structure WorkflowDeliveryRouting where
  s : WorkflowDeliveryState
  effects : List WorkflowDeliveryEffect

private def workflowDeliveryTable (l : Limits) (at_ : Core.Time) (ref : ID)
    (r : WorkflowDeliveryRouting) : WorkflowDeliveryRouting :=
  let (s, effects) := stepWorkflow l r.s.workflow (workflowTableEvent (noticeCarriedEvent at_ ref))
  { s := { r.s with workflow := s },
    effects := r.effects ++ effects.map (fun f =>
      { part := f.part, workflow := f, delivery := default }) }

private def workflowDeliveryCarried (l : Limits) (at_ : Core.Time)
    (r : WorkflowDeliveryRouting) (f : Delivery.Effect) : WorkflowDeliveryRouting :=
  let r := { r with effects := r.effects ++ [{ part := partDelivery, workflow := default, delivery := f }] }
  if f.kind != Delivery.EffectNoticeCarried then r
  else match r.s.notices.find? (fun n => n.notice == f.noticeCarried.notice) with
    | none => r
    | some n =>
      let s := { r.s with notices := Delivery.removeFirst (fun n => n.notice == f.noticeCarried.notice) r.s.notices }
      workflowDeliveryTable l at_ n.ref { r with s := s }

private def workflowDeliveryDeliver (l : Limits) (dl : Delivery.Limits)
    (r : WorkflowDeliveryRouting) (e : Delivery.Event) : WorkflowDeliveryRouting :=
  let (s, effects) := Delivery.step dl r.s.delivery e
  effects.foldl (workflowDeliveryCarried l e.«at») { r with s := { r.s with delivery := s } }

private def workflowDeliveryStop (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time)
    (r : WorkflowDeliveryRouting) (f : WorkflowEffect) : WorkflowDeliveryRouting :=
  let r := { r with effects := r.effects ++ [{ part := f.part, workflow := f, delivery := default }] }
  if f.part != partWorkflow || f.workflow.kind != Workflow.EffectStop then r
  else
    let stop := f.workflow
    let ref : ID := { kind := Workflow.ObligationNotice, subject := f.issue ++ "/" ++ stop.notice.task,
                      episode := stop.id }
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
      let (s, effects) := stepWorkflow l r.s.workflow e.workflow
      let at_ := if e.workflow.part = partTable then e.workflow.table.at_ else e.workflow.workflow.«at»
      effects.foldl (workflowDeliveryStop l dl at_) { r with s := { r.s with workflow := s } }
    else if e.part = partDelivery then workflowDeliveryDeliver l dl r e.delivery
    else r
  (r.s, r.effects)

end Daemon
