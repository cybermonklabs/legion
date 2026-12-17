import Cores.Notice.Cases

/-!
# F2: the fence: each later notice to an architect waits behind the oldest unfinished one

Today: a notice to an architect is not published while an older notice to the same architect is
unfinished (`notice_routing.go:315-354`, `outbox.go:3046-3072`), so F1 holds every later notice too.
Prod: 8 rows behind BET-661's for 15 hours (`prod-triage.md:162`, `:214`).

The plant: a notice raised while another notice to its target is held waits unpublished; it is
published, with its keep starting then, once no earlier held notice waits at that target. It breaks
`NoticeReachesSomeone` clause 5: notice 2, raised at 1 behind notice 1, is published at 11 and has
not moved on at 11, its raise's time plus the keep, where the model sends it to the controller then.
-/

namespace Notice.Faults.F2Fence

open Notice Notice.Cases

/-- An earlier notice the core holds waits at `x`'s target. -/
def fenced (s : State) (x : Notice) : Bool :=
  (s.notices.takeWhile (fun y => y.id != x.id)).any fun y => y.target == x.target

def rules : Rules :=
  { Rules.model with
    raise := fun l s x => if fenced s x then (some x, []) else publish l s x
    settle := fun l s x =>
      if x.attempts = 0 then
        if fenced s x then (some x, []) else publish l s { x with sent := s.now }
      else settle l s x }

def step : StepFn := rules.step

def evs : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .raise 2 r1 .plain 1, .tick 10, .tick 11]

/-- From the raise of notice 2 (event 3) to event 5 at 11, the plant takes no act on it; the model
sends it to the controller at event 5. -/
example : effectsAt step l evs 3 = [] ∧ effectsAt step l evs 4 = [.escalate 1 2] ∧
    effectsAt step l evs 5 = [.deliver 2 1 1] ∧ effectsAt Notice.step l evs 5 = [.escalate 2 2] := by
  decide

end Notice.Faults.F2Fence
