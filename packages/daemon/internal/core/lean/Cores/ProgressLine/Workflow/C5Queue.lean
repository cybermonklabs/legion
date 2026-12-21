import Cores.Workflow.Stepping
import Cores.ProgressLine.StubMirror

namespace ProgressLine
open _root_.Workflow

/-!
# The order of the queue of held starts, and the copy's insert into it

`doc.go:108-109` keeps the held starts as a queue: "AgentWaiters, by (Since, Task, Episode): the issue's agent waiters
in the record's FIFO order (StepWaitSince, task)". The rules read that order. An `AgentAvailable` starts "eligible
core-owned waiters ... in Since/task order", and "an earlier eligible legacy or core waiter sharing either the logical
agent or claim agent blocks it" (`doc.go:385-387`). A start found busy waits "from the Since of a wait of no episode
the engine kept for that task, place and Generation, which keeps its place in the queue and leaves, and from t where
none is" (`doc.go:399-400`).

`WaitersKeepOrder` states the order over a step function: given held starts in that order, the step leaves its held
starts in that order, so a new held start stands at the place its stored Since, task and episode give it. Which Since
it stores is `AwaitAgentHoldsStart`'s (`C5Answers.lean`): the kept wait's, else the event's time. The starting passes
(`StartPointRule`, `AgentAvailableRule`, `C5Points.lean`) read the queue from first to last, so they start in
Since/task order. `C5Starts.lean` proves it of the copy (`waiters_keep_order`) through the three writes of
`AgentWaiters`: a removal (`WaitersOrdered.sublist`), the failed input written in place (`WaitersOrdered.set_keys`)
and `waitAgent`'s insert (`put_waitersOrdered`, from `put_pairwise` for any sorted `put`).
-/

namespace Workflow

/-- `doc.go:108-109`: held start `a` stands before `b` in the queue, by (Since, Task, Episode). -/
def WaitsBefore (a b : AgentWaiter) : Prop :=
  a.since < b.since ∨ a.since = b.since ∧ (a.task < b.task ∨ a.task = b.task ∧ a.episode < b.episode)

instance (a b : AgentWaiter) : Decidable (WaitsBefore a b) := by unfold WaitsBefore; infer_instance

/-- Held starts in the queue's order: each stands before every later one. -/
def WaitersOrdered (ws : List AgentWaiter) : Prop := ws.Pairwise WaitsBefore

instance (ws : List AgentWaiter) : Decidable (WaitersOrdered ws) := by unfold WaitersOrdered; infer_instance

/-- The order of the queue of held starts (`doc.go:108-109`, `385-387` and `399-400`), over a step function: given
held starts in order by (Since, Task, Episode), the step leaves its held starts in that order. -/
def WaitersKeepOrder (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), WaitersOrdered s.agentWaiters → WaitersOrdered (stepFn s e).1.agentWaiters

/-! ## The order -/

theorem WaitsBefore.trans {a b c : AgentWaiter} (h1 : WaitsBefore a b) (h2 : WaitsBefore b c) : WaitsBefore a c := by sorry

/-- Two held starts with one Since, task and episode stand alike in the queue. -/
theorem WaitsBefore.congr {a a' b b' : AgentWaiter}
    (ha : a'.since = a.since ∧ a'.task = a.task ∧ a'.episode = a.episode)
    (hb : b'.since = b.since ∧ b'.task = b.task ∧ b'.episode = b.episode) (h : WaitsBefore a b) :
    WaitsBefore a' b' := by sorry

theorem WaitersOrdered.sublist {l l' : List AgentWaiter} (hs : l'.Sublist l) (h : WaitersOrdered l) :
    WaitersOrdered l' := by sorry

/-- A held start written in place, keeping its Since, task and episode, keeps the queue's order. -/
theorem WaitersOrdered.set_keys {l : List AgentWaiter} {j : Nat} {w x : AgentWaiter} (h : WaitersOrdered l)
    (hj : l[j]? = some w) (hk : x.since = w.since ∧ x.task = w.task ∧ x.episode = w.episode) :
    WaitersOrdered (l.set j x) := by sorry

/-! ## The copy's binary search and `put` on a sorted list -/

namespace Queue

variable {α : Type} {β : Type} [Inhabited α]

/-- The body of the loop of `Workflow.binarySearchFunc`, as its `do` block writes it. -/
def body (x : List α) (v : β) (cmp : α → β → Ordering) (_ : α) (s : Nat × Nat) :
    Id (ForInStep (Nat × Nat)) :=
  if (!decide (s.fst < s.snd)) = true then pure (ForInStep.done (s.fst, s.snd))
  else
    if (cmp (x.getD ((s.fst + s.snd) / 2) default) v == Ordering.lt) = true then
      pure (ForInStep.yield ((s.fst + s.snd) / 2 + 1, s.snd))
    else pure (ForInStep.yield (s.fst, (s.fst + s.snd) / 2))

theorem unfold (x : List α) (v : β) (cmp : α → β → Ordering) :
    Workflow.binarySearchFunc x v cmp =
      ((Id.run (forIn x (0, x.length) (body x v cmp))).1,
        decide ((Id.run (forIn x (0, x.length) (body x v cmp))).1 < x.length) &&
          cmp (x.getD (Id.run (forIn x (0, x.length) (body x v cmp))).1 default) v == Ordering.eq) := by sorry

/-- The loop's invariant: below `i` the list is below the target, from `j` it is not. -/
def Inv (x : List α) (v : β) (cmp : α → β → Ordering) (s : Nat × Nat) : Prop :=
  s.1 ≤ s.2 ∧ s.2 ≤ x.length ∧ (∀ q, q < s.1 → cmp (x.getD q default) v = .lt) ∧
    (∀ q, s.2 ≤ q → q < x.length → cmp (x.getD q default) v ≠ .lt)

theorem loop (x : List α) (v : β) (cmp : α → β → Ordering)
    (hmono : ∀ q r, q ≤ r → r < x.length → cmp (x.getD r default) v = .lt →
      cmp (x.getD q default) v = .lt) :
    ∀ (ys : List α) (s : Nat × Nat), Inv x v cmp s → s.2 - s.1 ≤ ys.length →
      Inv x v cmp (Id.run (forIn ys s (body x v cmp))) ∧
        (Id.run (forIn ys s (body x v cmp))).1 = (Id.run (forIn ys s (body x v cmp))).2 := by sorry

/-- On a list ordered for the target, the search ends at the first place not below it, and finds the target exactly
when that place holds it. -/
theorem spec (x : List α) (v : β) (cmp : α → β → Ordering)
    (hmono : ∀ q r, q ≤ r → r < x.length → cmp (x.getD r default) v = .lt →
      cmp (x.getD q default) v = .lt) :
    (Workflow.binarySearchFunc x v cmp).1 ≤ x.length ∧
      (∀ q, q < (Workflow.binarySearchFunc x v cmp).1 → cmp (x.getD q default) v = .lt) ∧
      (∀ q, (Workflow.binarySearchFunc x v cmp).1 ≤ q → q < x.length →
        cmp (x.getD q default) v ≠ .lt) ∧
      (Workflow.binarySearchFunc x v cmp).2 =
        (decide ((Workflow.binarySearchFunc x v cmp).1 < x.length) &&
          cmp (x.getD (Workflow.binarySearchFunc x v cmp).1 default) v == Ordering.eq) := by sorry

end Queue

/-- The copy's `put` keeps a list sorted by `R`, where `cmp` answers `.lt` exactly for `R`, `R` is transitive, a
place neither below nor equal to `v` stands after it, and an equal place stands as `v` does. -/
theorem put_pairwise {α : Type} [Inhabited α] {R : α → α → Prop} {cmp : α → α → Ordering}
    (hlt : ∀ a b, cmp a b = .lt ↔ R a b) (htrans : ∀ a b c, R a b → R b c → R a c)
    (hgt : ∀ a b, cmp a b ≠ .lt → cmp a b ≠ .eq → R b a)
    (heq : ∀ a b, cmp a b = .eq → ∀ c, (R c a → R c b) ∧ (R a c → R b c))
    {l : List α} (hl : l.Pairwise R) (v : α) : (put l v cmp).Pairwise R := by sorry

/-! ## `waitAgent`'s insert -/

theorem string_compare_lt (a b : String) : compare a b = .lt ↔ a < b := by sorry

theorem string_compare_gt (a b : String) : compare a b = .gt ↔ b < a := by sorry

/-- `waitAgent`'s insert (`Step.lean`, `put` with the queue's comparator) keeps the queue in order. -/
theorem put_waitersOrdered {l : List AgentWaiter} (hl : WaitersOrdered l) (v : AgentWaiter) :
    WaitersOrdered (put l v fun a b =>
      (compare a.since b.since).then <| (compare a.task b.task).then (compare a.episode b.episode)) := by sorry

/-! ## The axioms check -/


end Workflow

end ProgressLine
