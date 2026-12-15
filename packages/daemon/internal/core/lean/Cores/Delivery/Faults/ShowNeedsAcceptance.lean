import Cores.Delivery.C5Triggers
import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: a show counts only once Envoy accepted the publish

The rule of the delivery Go before 4b10405e: a turn's show of a notice whose publish Envoy had not
yet answered carried nothing, so the recipient read the notice and its obligation stayed open. The
faulted step drops `notice_carried` when the notice is still publishing. On a notice published to
the worker and shown by its turn before Envoy's answer, it refutes `delivery_show_carries`; the
unchanged copy carries the notice there.
-/

namespace Delivery.Faults.ShowNeedsAcceptance

open Delivery Delivery.Witness Delivery.Faults.C5

def stepF : StepFn := rewrite fun s e r =>
  if e.kind == EventNoticeShown &&
      ((s.notices.find? (·.id == e.noticeShown.notice)).map (·.phase == NoticePublishing)).getD false then
    (r.1, r.2.filter (·.kind != EffectNoticeCarried))
  else r

/-- A notice to the worker, which the step that applies it publishes to the worker's session. -/
def noticeToWorker : Event :=
  { (default : Event) with
    kind := EventNoticeReady, «at» := 2000, noticeReady := ⟨"N1", worker, "LEG-7", "overdue", false⟩ }

/-- The worker's turn shows the notice of the first attempt, before Envoy answers the publish. -/
def shown : Event :=
  { (default : Event) with kind := EventNoticeShown, «at» := 2500, noticeShown := ⟨worker, 1, "N1", 1⟩ }

def published : List Event := upPrefix ++ [noticeToWorker]

/-- `ShowCarries` at one state, event and notice. -/
def ShowClause (f : StepFn) (l : Limits) (s : State) (e : Event) (n : Notice) : Prop :=
  e.kind = EventNoticeShown → s.notices.find? (·.id == e.noticeShown.notice) = some n →
    n.phase ≠ NoticeWaiting → n.attempt.n = e.noticeShown.attempt →
    n.attempt.recipient = e.noticeShown.agent → n.attempt.launch = e.noticeShown.launch →
    ∃ x ∈ (f l s e).2, x.kind = EffectNoticeCarried ∧
      x.noticeCarried.notice = n.id ∧ x.noticeCarried.agent = e.noticeShown.agent ∧
        x.noticeCarried.launch = e.noticeShown.launch

/-- The notice as the published state holds it. -/
def heldNotice (f : StepFn) : Notice := ((runOf f defaults default published).notices.find? (·.id == "N1")).getD default

set_option maxRecDepth 100000 in
theorem refutes : ¬ ShowCarries stepF := by
  intro h
  have : ShowClause stepF defaults (runOf stepF defaults default published) shown (heldNotice stepF) :=
    fun hk => h defaults (runOf stepF defaults default published) shown (reach_runOf _ _ _ _ Reach.init) hk _
  revert this
  unfold ShowClause
  decide +kernel

set_option maxRecDepth 100000 in
/-- The unchanged copy: the notice is still publishing, and its show carries it. -/
theorem valid : (heldNotice step).phase = NoticePublishing ∧
    ShowClause step defaults (runOf step defaults default published) shown (heldNotice step) := by
  unfold ShowClause
  decide +kernel

/-- info: 'Delivery.Faults.ShowNeedsAcceptance.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.ShowNeedsAcceptance.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.ShowNeedsAcceptance
