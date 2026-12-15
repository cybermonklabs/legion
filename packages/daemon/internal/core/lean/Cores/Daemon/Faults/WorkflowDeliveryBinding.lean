import Cores.Daemon.WorkflowDeliveryReach

namespace Daemon.Faults.WorkflowDeliveryBinding

open Workflow

def auditing : Workflow.State :=
  { (default : Workflow.State) with
    issue := "L-7", tree := "L-1", generation := 3, owner := "L-1/architect",
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "h2" },
    tasks := [{ (default : Task) with
      id := "b", «at» := 1, state := TaskRunning,
      line := [{ (default : LineStep) with phase := StepPhase, role := "auditor", claim := "x" },
               { (default : LineStep) with
                 phase := Implementing, role := Implementer, claim := "i", implements := true }] }],
    runs := [{ (default : Run) with
      task := "b", place := 1, role := "auditor", claim := "x", entry := 1, given := true }] }

def failedReport : Report :=
  { (default : Report) with
    key := "x-fail", claim := "x", role := "auditor", task := "b", generation := 3, serving := 3,
    entry := 1, commit := "h2", verdict := VerdictFail }

def initial : WorkflowDeliveryState :=
  { workflow := ⟨Table.empty, [auditing]⟩, delivery := default, notices := [] }

def stopEvent : WorkflowDeliveryEvent :=
  workflowDeliveryWorkflowEvent (workflowCoreEvent "L-7" (NewReport 200 failedReport))

def outsideReady : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with
    kind := Delivery.EventNoticeReady, «at» := 200,
    noticeReady := { (default : Delivery.NoticeReady) with
      notice := "outside", issue := "L-8", to := "L-8/architect", telling := true } }

def skipStopBinding (l : Limits) (dl : Delivery.Limits) (at_ : Core.Time)
    (r : WorkflowDeliveryRouting) (f : WorkflowEffect) : WorkflowDeliveryRouting :=
  let r := { r with effects := r.effects ++ [{ part := f.part, workflow := f, delivery := default }] }
  if f.part != partWorkflow || f.workflow.kind != EffectStop then r
  else
    let stop := f.workflow
    let ref : ID := ⟨ObligationNotice, Core.workflowNoticeSubject f.issue stop.notice.task, stop.id⟩
    if !(r.s.workflow.table.entries.any (fun entry => entry.id == ref)) then r
    else
      let id := "workflow-stop:" ++ toString f.issue.toUTF8.size ++ ":" ++ f.issue ++ ":" ++ toString stop.id
      if r.s.notices.any (fun n => n.notice == id) then r
      else
        let ready : Delivery.NoticeReady := ⟨id, stop.notice.to, f.issue, stop.notice.kind, true⟩
        let event : Delivery.Event := { (default : Delivery.Event) with
          kind := Delivery.EventNoticeReady, «at» := at_, noticeReady := ready }
        workflowDeliveryDeliver l dl r event

def skipBinding (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  if (e.part = partWorkflow ∨ e.part = partTable) ∧
      ¬ (e.workflow.part = partTable ∧ e.workflow.table.kind = "notice_carried") then
    let (w, effects) := stepWorkflow l s.workflow e.workflow
    let at_ := if e.workflow.part = partTable then e.workflow.table.at_ else e.workflow.workflow.«at»
    let r := effects.foldl (skipStopBinding l dl at_) ⟨{ s with workflow := w }, []⟩
    (r.s, r.effects)
  else stepWorkflowDelivery l dl s e

def acceptOutsideReady (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  if e.part == partDelivery && e.delivery.kind == Delivery.EventNoticeReady then
    let r := workflowDeliveryDeliver l dl ⟨s, []⟩ e.delivery
    (r.s, r.effects)
  else stepWorkflowDelivery l dl s e

def deliveryLimits : Delivery.Limits :=
  { startBound := 900000, deliverBound := 120000, noticeBound := 900000, turnBound := 120000,
    resultBound := 5000, probeInterval := 30000, publishRetry := 30000, promptFailureLimit := 3,
    promptRetireLimit := 2, providerRetryFirst := 30000, providerRetryMax := 600000, stallBounds := [],
    controllerTurnBound := 5400000 }

def skipped := (skipBinding defaultLimits deliveryLimits initial stopEvent).1
def accepted := (acceptOutsideReady defaultLimits deliveryLimits initial outsideReady).1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem skip_binding_case :
    let n := skipped.delivery.notices.headD default
    n ∈ skipped.delivery.notices ∧
      (skipped.notices.any (fun b => b.notice == n.id)) = false ∧
      (stepWorkflowDelivery defaultLimits deliveryLimits initial stopEvent).1.notices ≠ [] ∧
      let good := (stepWorkflowDelivery defaultLimits deliveryLimits initial stopEvent).1
      (good.delivery.notices.any fun n => good.notices.any fun b => b.notice == n.id) = true := by
  decide +kernel

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.skip_binding_case' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skip_binding_case

theorem skip_binding_refutes : ¬ WorkflowDeliveryWitness.StopOnly skipBinding := by
  intro h
  have hfresh : WorkflowDeliveryWitness.StopsFresh defaultLimits initial stopEvent := by
    unfold WorkflowDeliveryWitness.StopsFresh; decide +kernel
  have hr : WorkflowDeliveryWitness.FreshReached skipBinding defaultLimits deliveryLimits skipped :=
    .step stopEvent hfresh (.init rfl rfl rfl (by decide))
  have hi := (h defaultLimits deliveryLimits skipped hr).1
  obtain ⟨hn, hnone, _, _⟩ := skip_binding_case
  have hsome := hi.bound_any _ hn
  rw [hnone] at hsome
  contradiction

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.skip_binding_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms skip_binding_refutes

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem outside_ready_case :
    let n := accepted.delivery.notices.headD default
    n ∈ accepted.delivery.notices ∧
      (accepted.notices.any (fun b => b.notice == n.id)) = false ∧
      (stepWorkflowDelivery defaultLimits deliveryLimits initial outsideReady).1 = initial ∧
      ((stepWorkflowDelivery defaultLimits deliveryLimits initial outsideReady).2.any
        fun f => f.part == partRoute && f.route.kind == refuseDeliveryEvent) = true := by
  decide +kernel

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.outside_ready_case' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms outside_ready_case

theorem outside_ready_refutes : ¬ WorkflowDeliveryWitness.StopOnly acceptOutsideReady := by
  intro h
  have hfresh : WorkflowDeliveryWitness.StopsFresh defaultLimits initial outsideReady := by
    unfold WorkflowDeliveryWitness.StopsFresh; decide +kernel
  have hr : WorkflowDeliveryWitness.FreshReached acceptOutsideReady defaultLimits deliveryLimits accepted :=
    .step outsideReady hfresh (.init rfl rfl rfl (by decide))
  have hi := (h defaultLimits deliveryLimits accepted hr).1
  obtain ⟨hn, hnone, _, _⟩ := outside_ready_case
  have hsome := hi.bound_any _ hn
  rw [hnone] at hsome
  contradiction

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.outside_ready_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms outside_ready_refutes

/-- Does nothing while no binding exists, so it never applies the workflow core's step and never
binds the first stop. -/
def noFirstStop (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  if s.notices = [] then (s, []) else stepWorkflowDelivery l dl s e

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- From the empty state, the failed audit is a routed event whose workflow answer holds a stop
whose notice obligation its table opens; the copy binds that stop, and `noFirstStop` keeps the
state. -/
theorem first_stop_case :
    WorkflowDeliveryWitness.RoutedEvent stopEvent ∧
    (∃ g ∈ (stepWorkflow defaultLimits initial.workflow stopEvent.workflow).2,
      WorkflowDeliveryWitness.isStop g = true ∧
      (find? (WorkflowDeliveryWitness.stopRef g)
        (stepWorkflow defaultLimits initial.workflow stopEvent.workflow).1.table.entries).isSome = true ∧
      (⟨WorkflowDeliveryWitness.stopId g, WorkflowDeliveryWitness.stopRef g⟩ : WorkflowDeliveryNotice) ∈
        (stepWorkflowDelivery defaultLimits deliveryLimits initial stopEvent).1.notices) ∧
    noFirstStop defaultLimits deliveryLimits initial stopEvent = (initial, []) := by
  decide +kernel

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.first_stop_case' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms first_stop_case

theorem no_first_stop_refutes : ¬ WorkflowDeliveryWitness.StopOnly noFirstStop := by
  intro h
  have hfresh : WorkflowDeliveryWitness.StopsFresh defaultLimits initial stopEvent := by
    unfold WorkflowDeliveryWitness.StopsFresh; decide +kernel
  obtain ⟨-, -, -, hstep⟩ := h defaultLimits deliveryLimits initial (.init rfl rfl rfl (by decide))
  obtain ⟨hr, ⟨g, hg, hgs, hT, -⟩, hnf⟩ := first_stop_case
  obtain ⟨-, -, h3⟩ := hstep stopEvent hfresh
  have hm := ((h3 hr).2 g hg hgs hT).1
  rw [hnf] at hm
  simp [initial] at hm

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.no_first_stop_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_first_stop_refutes

/-- Applies the workflow core's step only when its answer holds a stop, and otherwise keeps the
state. -/
def dropStoplessStep (l : Limits) (dl : Delivery.Limits) (s : WorkflowDeliveryState)
    (e : WorkflowDeliveryEvent) : WorkflowDeliveryState × List WorkflowDeliveryEffect :=
  if WorkflowDeliveryWitness.RoutedEvent e ∧
      ((stepWorkflow l s.workflow e.workflow).2.any WorkflowDeliveryWitness.isStop) = false then (s, [])
  else stepWorkflowDelivery l dl s e

def auditorPass : Report := { failedReport with key := "x-pass", verdict := VerdictPass }

def passEvent : WorkflowDeliveryEvent :=
  workflowDeliveryWorkflowEvent (workflowCoreEvent "L-7" (NewReport 200 auditorPass))

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
/-- From the empty state, the auditor's pass is a routed event whose workflow answer holds no stop
and changes the workflow state; the copy takes that state, and `dropStoplessStep` keeps the old one. -/
theorem stopless_case :
    WorkflowDeliveryWitness.RoutedEvent passEvent ∧
    ((stepWorkflow defaultLimits initial.workflow passEvent.workflow).2.any WorkflowDeliveryWitness.isStop) =
      false ∧
    (stepWorkflow defaultLimits initial.workflow passEvent.workflow).1 ≠ initial.workflow ∧
    dropStoplessStep defaultLimits deliveryLimits initial passEvent = (initial, []) ∧
    (stepWorkflowDelivery defaultLimits deliveryLimits initial passEvent).1.workflow ≠ initial.workflow := by
  decide +kernel

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.stopless_case' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms stopless_case

theorem drop_stopless_refutes : ¬ WorkflowDeliveryWitness.StopOnly dropStoplessStep := by
  intro h
  have hfresh : WorkflowDeliveryWitness.StopsFresh defaultLimits initial passEvent := by
    unfold WorkflowDeliveryWitness.StopsFresh; decide +kernel
  obtain ⟨-, -, -, hstep⟩ := h defaultLimits deliveryLimits initial (.init rfl rfl rfl (by decide))
  obtain ⟨hr, -, hne, hd, -⟩ := stopless_case
  obtain ⟨-, -, h3⟩ := hstep passEvent hfresh
  have hw := (h3 hr).1
  rw [hd] at hw
  exact hne hw.symm

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.drop_stopless_refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms drop_stopless_refutes

def orphanBinding : WorkflowDeliveryNotice :=
  { notice := "workflow-stop:3:L-7:1",
    ref := ⟨Workflow.ObligationNotice, Core.workflowNoticeSubject "L-7" "b", 1⟩ }

def orphanState : WorkflowDeliveryState :=
  { workflow := ⟨Table.empty, []⟩,
    delivery := { (default : Delivery.State) with
      notices := [{ (default : Delivery.Notice) with
        id := orphanBinding.notice, issue := "L-7", telling := true, phase := Delivery.NoticeAccepted,
        attempt := ⟨1, "agent", 1, 0, 0⟩ }] },
    notices := [orphanBinding] }

def orphanShown : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with
    kind := Delivery.EventNoticeShown, «at» := 1,
    noticeShown := ⟨"agent", 1, orphanBinding.notice, 1⟩ }

def afterOrphanShown := (stepWorkflowDelivery defaultLimits deliveryLimits orphanState orphanShown).1

def orphanTick : WorkflowDeliveryEvent := workflowDeliveryDeliveryEvent
  { (default : Delivery.Event) with kind := Delivery.EventTick, «at» := 2 }

def afterOrphanTick := (stepWorkflowDelivery defaultLimits deliveryLimits afterOrphanShown orphanTick).1

set_option maxRecDepth 100000 in
set_option maxHeartbeats 0 in
theorem shown_without_entry_leaves_binding :
    afterOrphanShown.delivery.notices = [] ∧ afterOrphanShown.notices = [orphanBinding] ∧
    ((stepWorkflowDelivery defaultLimits deliveryLimits orphanState orphanShown).2.any fun f =>
      f.part == partDelivery && f.delivery.kind == Delivery.EffectNoticeCarried) = true ∧
    afterOrphanTick.notices = [orphanBinding] ∧ afterOrphanTick.delivery.notices = [] := by
  decide +kernel

/--
info: 'Daemon.Faults.WorkflowDeliveryBinding.shown_without_entry_leaves_binding' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms shown_without_entry_leaves_binding

end Daemon.Faults.WorkflowDeliveryBinding
