import Cores.Daemon.WorkflowDelivery
import Cores.Daemon.WorkflowProofs
import Cores.Delivery.Witnesses

namespace Daemon.WorkflowDeliveryWitness

open Daemon.WorkflowWitness

abbrev Route := Limits → Delivery.Limits → WorkflowDeliveryState →
  WorkflowDeliveryEvent → WorkflowDeliveryState × List WorkflowDeliveryEffect

def WellBound (s : WorkflowDeliveryState) (b : WorkflowDeliveryNotice) : Prop :=
  b.ref.kind = Workflow.ObligationNotice ∧
  s.notices.countP (fun n => n.notice == b.notice) = 1 ∧
  s.notices.countP (fun n => n.ref == b.ref) = 1 ∧
  s.notices.any (fun n => n == b) = true ∧
  s.workflow.table.entries.countP (fun x => x.id == b.ref) = 1

def NoticeCarryRequired (route : Route) : Prop :=
  ∀ l dl s e b, WellBound s b →
    (find? b.ref (route l dl s e).1.workflow.table.entries).isNone = true →
    e.part = partDelivery ∧ e.delivery.kind = Delivery.EventNoticeShown ∧
    e.delivery.noticeShown.notice = b.notice ∧
    (∃ n ∈ s.delivery.notices, n.id = b.notice ∧ n.phase ≠ Delivery.NoticeWaiting ∧
      n.attempt.n = e.delivery.noticeShown.attempt ∧
      n.attempt.recipient = e.delivery.noticeShown.agent ∧
      n.attempt.launch = e.delivery.noticeShown.launch) ∧
    ((route l dl s e).2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == b.notice) = true

def initial : WorkflowDeliveryState :=
  { workflow := stopping,
    delivery := { (default : Delivery.State) with
      sessions := [{ (default : Delivery.Session) with
        agent := "L-1/architect", known := true, up := true, launch := 1,
        facts := { (default : Delivery.Facts) with launch := 1, ready := true, recipient := true } }] },
    notices := [] }

def runEvent (s : WorkflowDeliveryState) (e : WorkflowDeliveryEvent) : WorkflowDeliveryState :=
  (stepWorkflowDelivery defaultLimits Delivery.Witness.defaults s e).1

def stoppedResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults initial
    (workflowDeliveryWorkflowEvent stopped)

def afterStop : WorkflowDeliveryState := stoppedResult.1

def binding : WorkflowDeliveryNotice := afterStop.notices.headD default

def publication : Delivery.Effect :=
  ((stoppedResult.2.find? fun f => f.part == partDelivery && f.delivery.kind == Delivery.EffectPublish).map
    (·.delivery)).getD default

def published : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with kind := Delivery.EventPublished, «at» := 201,
    published := ⟨publication.id, Delivery.PublishAccepted⟩ }

def shown (id : String) (attempt : Int64) : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with kind := Delivery.EventNoticeShown, «at» := 204,
    noticeShown := ⟨"L-1/architect", 1, id, attempt⟩ }

def held (s : WorkflowDeliveryState) : Bool := (find? binding.ref s.workflow.table.entries).isSome

def afterPublish : WorkflowDeliveryState := runEvent afterStop published

def failedPublish : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with kind := Delivery.EventPublished, «at» := 201,
    published := ⟨publication.id, Delivery.PublishFailed⟩ }

def afterFailedPublish : WorkflowDeliveryState := runEvent afterStop failedPublish

def retry : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with kind := Delivery.EventTick, «at» := 30201 }

def retryResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterFailedPublish retry

def afterWrongAttempt : WorkflowDeliveryState := runEvent afterPublish (shown binding.notice 2)

def ownResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterWrongAttempt
    (shown binding.notice 1)

def rawCarry : WorkflowDeliveryEvent := workflowDeliveryWorkflowEvent
  (workflowTableEvent (noticeCarriedEvent 201 binding.ref))

def otherReady : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with kind := Delivery.EventNoticeReady, «at» := 203,
    noticeReady := { notice := "another-notice", to := "L-1/architect", issue := "L-8",
                     cause := "other", telling := true } }

def afterOtherReady : WorkflowDeliveryState := runEvent afterPublish otherReady

def otherShown : WorkflowDeliveryEvent := shown "another-notice" 1

def otherResult : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  stepWorkflowDelivery defaultLimits Delivery.Witness.defaults afterOtherReady otherShown

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem stop_publish_wrong_attempt_and_matching_carry :
    afterStop.notices.length = 1 ∧
    binding.ref.kind = Workflow.ObligationNotice ∧
    publication.kind = Delivery.EffectPublish ∧
    publication.publish.notice = binding.notice ∧
    publication.publish.attempt = 1 ∧
    held afterStop = true ∧
    held afterPublish = true ∧
    held afterWrongAttempt = true ∧
    (ownResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == binding.notice) = true ∧
    held ownResult.1 = false ∧ ownResult.1.notices = [] := by
  decide +kernel

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem another_notice_carry_keeps_stop :
    binding.notice ≠ "another-notice" ∧ held afterOtherReady = true ∧
    (otherResult.2.any fun f => f.part == partDelivery &&
      f.delivery.kind == Delivery.EffectNoticeCarried &&
      f.delivery.noticeCarried.notice == "another-notice") = true ∧
    held otherResult.1 = true := by
  decide +kernel

#print axioms another_notice_carry_keeps_stop

#print axioms stop_publish_wrong_attempt_and_matching_carry

end Daemon.WorkflowDeliveryWitness
