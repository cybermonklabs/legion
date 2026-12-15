import Cores.Delivery.Faults.C5Common

/-!
# Planted fault: the deliver bound swapped wherever no theorem fixed it

The acceptance's `stepWrongBound` (`Cores/Acceptance/Delivery/WrongBound.lean` on
`infra-6532/accept-join`): the copy's step with the bound of every deliver Open swapped, the start
bound for the deliver bound and back, at every event but a `task_ready` or a `notice_ready`. It met
every statement registered before `DeliverOpensBound`. At the first facts of a worker whose task
was ready before the sessions core told of it, and whose session is up before and after them, it
opens the task's obligation under the start bound, which is neither bound the session names.
-/

namespace Delivery.Faults.WrongBound

open Delivery Delivery.Witness Delivery.Faults.C5

def swap (b : Core.Bound) : Core.Bound := if b = Core.DeliverBound then Core.StartBound else Core.DeliverBound

def flip (x : Effect) : Effect :=
  if x.kind = EffectOpen ∧ x.«open».kind = KindDeliver then
    { x with «open» := { x.«open» with workLimit := swap x.«open».workLimit } }
  else x

def trig (e : Event) : Bool := e.kind == EventTaskReady || e.kind == EventNoticeReady

def wrongOf (e : Event) (r : State × List Effect) : State × List Effect :=
  if trig e then r else (r.1, r.2.map flip)

def stepF : StepFn := fun l s e => wrongOf e (step l s e)

/-- A task ready before the sessions core told of its agent, whose session is up. -/
def lateFacts : List Event := [taskReadyOf 1000 "T1" worker, upOf 1000 worker]

def factsEv : Event := factsOf 1500 worker readyFacts

instance (e : Event) (a : String) : Decidable (ChangesSession e a) := by unfold ChangesSession; infer_instance

/-- The body of `DeliverOpensBound` at one state and event. -/
def BoundAt (f : StepFn) (l : Limits) (s : State) (e : Event) : Prop :=
  ∀ x ∈ (f l s e).2, x.kind = EffectOpen → x.«open».kind = KindDeliver →
    ∃ u ∈ s.tasks ++ (f l s e).1.tasks, x.«open».subject = deliverSubject u.agent u.id ∧
      ((x.«open».owner, x.«open».workLimit) = openedBy ((f l s e).1.sessOf u.agent) ∨
        ChangesSession e u.agent ∧ (x.«open».owner, x.«open».workLimit) = openedBy (s.sessOf u.agent))

set_option maxRecDepth 100000 in
theorem refutes : ¬ DeliverOpensBound stepF := by
  intro h
  have hr : ReachBelow stepF defaults (runOf stepF defaults default lateFacts) :=
    reachBelow_runOf _ _ _ _ ReachBelow.init (by decide +kernel)
  have : BoundAt stepF defaults (runOf stepF defaults default lateFacts) factsEv := h _ _ _ hr
  revert this
  unfold BoundAt
  decide +kernel

set_option maxRecDepth 100000 in
/-- The first conjunct keeps `valid` from holding for want of a deliver Open at the event. -/
theorem valid :
    (∃ x ∈ (step defaults (runOf step defaults default lateFacts) factsEv).2,
      x.kind = EffectOpen ∧ x.«open».kind = KindDeliver) ∧
    BoundAt step defaults (runOf step defaults default lateFacts) factsEv := by
  unfold BoundAt
  decide +kernel

/-- info: 'Delivery.Faults.WrongBound.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.WrongBound.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.WrongBound
