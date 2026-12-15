import Cores.Delivery.Faults.WrongBound

/-!
# Planted fault: the first facts and the unblock open nothing

The faulted step drops the deliver Opens of a `facts` event and the obligations they opened: the
rule where a task ready before the sessions core told of its agent, or while the agent was blocked,
was owed only from its next `task_ready` or requeue. On `WrongBound`'s sequence, at the first facts
of the worker whose task `T1` was ready before them, it refutes `delivery_facts_open`; the copy opens
`T1`'s obligation there.
-/

namespace Delivery.Faults.NoFactsOpen

open Delivery Delivery.Witness Delivery.Faults.C5 Delivery.Faults.WrongBound

def isDeliverOpen (x : Effect) : Bool := x.kind == EffectOpen && x.«open».kind == KindDeliver

/-- The obligation `o` was opened by a deliver Open among `fx`. -/
def opened (fx : List Effect) (o : Owed) : Bool :=
  o.kind == KindDeliver &&
    fx.any fun x => isDeliverOpen x && x.«open».subject == o.subject && x.«open».episode == o.episode

/-- A `facts` step opens no notice obligation, so with its deliver Opens dropped it opens no episode. -/
def stepF : StepFn := rewrite fun s e r =>
  if e.kind == EventFacts then
    ({ r.1 with owed := r.1.owed.filter (!opened r.2 ·), lastEpisode := s.lastEpisode },
      r.2.filter (!isDeliverOpen ·))
  else r

/-- The body of `FactsOpens` at one state and event. -/
def FactsAt (f : StepFn) (l : Limits) (s : State) (e : Event) : Prop :=
  e.kind = EventFacts → e.facts.facts.blocked = "" →
    ((s.sessOf e.facts.agent).known = false ∨ (s.sessOf e.facts.agent).facts.blocked ≠ "") →
    ∀ u ∈ s.tasks, u.agent = e.facts.agent → u.withdrawn = "" → u.phase ≠ TaskRunning →
      (∀ o ∈ s.owed, o.kind = KindDeliver →
        o.carrier ≠ deliverSubject u.agent u.id ∧ o.subject ≠ deliverSubject u.agent u.id) →
      ∃ x ∈ (f l s e).2, x.kind = EffectOpen ∧ x.«open».kind = KindDeliver ∧
        x.«open».subject = deliverSubject u.agent u.id

/-- The premises of `FactsAt` hold for a task, so `valid` is not met for want of one. -/
def Premised (s : State) (e : Event) : Prop :=
  e.kind = EventFacts ∧ e.facts.facts.blocked = "" ∧
    ((s.sessOf e.facts.agent).known = false ∨ (s.sessOf e.facts.agent).facts.blocked ≠ "") ∧
    ∃ u ∈ s.tasks, u.agent = e.facts.agent ∧ u.withdrawn = "" ∧ u.phase ≠ TaskRunning ∧
      ∀ o ∈ s.owed, o.kind = KindDeliver →
        o.carrier ≠ deliverSubject u.agent u.id ∧ o.subject ≠ deliverSubject u.agent u.id

set_option maxRecDepth 100000 in
theorem refutes : ¬ FactsOpens stepF := by
  intro h
  have hr : ReachBelow stepF defaults (runOf stepF defaults default lateFacts) :=
    reachBelow_runOf _ _ _ _ ReachBelow.init (by decide +kernel)
  have : FactsAt stepF defaults (runOf stepF defaults default lateFacts) factsEv := h _ _ _ hr
  revert this
  unfold FactsAt
  decide +kernel

set_option maxRecDepth 100000 in
theorem valid : Premised (runOf step defaults default lateFacts) factsEv ∧
    FactsAt step defaults (runOf step defaults default lateFacts) factsEv := by
  unfold Premised FactsAt
  decide +kernel

/-- info: 'Delivery.Faults.NoFactsOpen.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Delivery.Faults.NoFactsOpen.valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms valid

end Delivery.Faults.NoFactsOpen
