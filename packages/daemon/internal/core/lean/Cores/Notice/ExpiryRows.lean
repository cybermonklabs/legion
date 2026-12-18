import Cores.Notice.Cases

/-!
# Envoy's dead letter: the table cases of LEGION's rule of 2026-12-18 04:39Z

A daemon's kept copy that no session takes goes back to the daemon as a dead letter (#10289's
`keep_for`), which the daemon gives the core as `expired`. The core sends a notice on from its
recipient on that dead letter, by the existing rules, and at its own bound, Envoy's keep plus its
longest expiry lag, only where no dead letter comes. Each theorem below is one row of the Go core's
table, checked by `decide` over the copy, under the keep of 10 ms and the lag of 5 ms of `Cases`:

- `dead_letter_in_time`: the dead letter at 12, before the bound at 15: the controller then, and the
  bound changes nothing.
- `dead_letter_by_existing_rules`: a dead letter moves a notice on by the existing rules: an upgrade
  notice onto its issue with one alert, and a plain one into the outage item where the controller
  does not take it.
- `envoy_down_bound`: no dead letter: the bound at 15, not the keep at 10.
- `late_dead_letter_no_change`: a dead letter after the bound's move, and a second dead letter,
  change nothing.
- `taken_before_expiry`: a session of the recipient takes the publish before Envoy's expiry: the
  notice ends, with no publish to the controller and no outage write.
-/

namespace Notice.ExpiryRows

open Notice Notice.Cases

/-- Notice 1 raised to role 1, whose session runs, and kept by Envoy (`held`) at 1. -/
def kept : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1]

/-- Each notice the core holds after `es`, with where it waits. -/
def waiting (es : List Event) : List (Id × Target) :=
  (after es).notices.map fun x => (x.id, x.target)

/-- Envoy drops the kept copy and its dead letter comes at 12, before the bound at 15. The core sends
the notice to the controller then (attempt 2); the bound at 15 changes nothing; the controller's
keep runs from 12, so the outage item takes the notice at 22 where no controller session took it. -/
theorem dead_letter_in_time :
    lastEffects (kept ++ [.expired 1 12]) = [.escalate 1 2] ∧
    waiting (kept ++ [.expired 1 12]) = [(1, .controller)] ∧
    lastEffects (kept ++ [.expired 1 12, .tick 15]) = [] ∧
    lastEffects (kept ++ [.expired 1 12, .tick 21]) = [] ∧
    lastEffects (kept ++ [.expired 1 12, .tick 22]) = [.outage 1] := by
  decide

/--
info: 'Notice.ExpiryRows.dead_letter_in_time' does not depend on any axioms
-/
#guard_msgs in #print axioms dead_letter_in_time

/-- A dead letter moves a notice on by the existing rules: an upgrade notice is written on its issue
with one alert, and never sent to the controller; a plain notice whose controller does not take it
goes into the outage item. -/
theorem dead_letter_by_existing_rules :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .upgrade 0, .result 1 1 .held 1, .expired 1 12] =
      [.issue 1, .alert 1] ∧
    waiting [ctlUp, role1 up, .raise 1 r1 .upgrade 0, .result 1 1 .held 1, .expired 1 12] = [] ∧
    lastEffects [role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 12] = [.outage 1] ∧
    waiting [role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 12] = [] := by
  decide

/--
info: 'Notice.ExpiryRows.dead_letter_by_existing_rules' does not depend on any axioms
-/
#guard_msgs in #print axioms dead_letter_by_existing_rules

/-- Envoy down: no dead letter comes. The keep's end at 10 moves nothing; the bound at 15, the keep
plus Envoy's longest expiry lag, sends the notice to the controller. -/
theorem envoy_down_bound :
    lastEffects (kept ++ [.tick 10]) = [] ∧
    lastEffects (kept ++ [.tick 14]) = [] ∧
    waiting (kept ++ [.tick 14]) = [(1, r1)] ∧
    lastEffects (kept ++ [.tick 15]) = [.escalate 1 2] ∧
    waiting (kept ++ [.tick 15]) = [(1, .controller)] := by
  decide

/--
info: 'Notice.ExpiryRows.envoy_down_bound' does not depend on any axioms
-/
#guard_msgs in #print axioms envoy_down_bound

/-- A dead letter that arrives after the bound's move (at 18, the bound at 15), and a second dead
letter (at 13, after one at 12), change nothing: no effect, and the notice waits at the controller
as before. -/
theorem late_dead_letter_no_change :
    lastEffects (kept ++ [.tick 15, .expired 1 18]) = [] ∧
    (after (kept ++ [.tick 15, .expired 1 18])).notices = (after (kept ++ [.tick 15])).notices ∧
    lastEffects (kept ++ [.expired 1 12, .expired 1 13]) = [] ∧
    (after (kept ++ [.expired 1 12, .expired 1 13])).notices =
      (after (kept ++ [.expired 1 12])).notices := by
  decide

/--
info: 'Notice.ExpiryRows.late_dead_letter_no_change' does not depend on any axioms
-/
#guard_msgs in #print axioms late_dead_letter_no_change

/-- A session of the recipient takes the publish at 5, before Envoy's expiry (`reached`): the notice
ends with no effect, and no event of the run publishes it to the controller or writes it into the
outage item, the bound at 15 included. -/
theorem taken_before_expiry :
    lastEffects (kept ++ [.result 1 1 .reached 5]) = [] ∧
    waiting (kept ++ [.result 1 1 .reached 5]) = [] ∧
    lastEffects (kept ++ [.result 1 1 .reached 5, .tick 15]) = [] ∧
    ∀ i ∈ List.range 6, ∀ f ∈ effectsAt step l (kept ++ [.result 1 1 .reached 5, .tick 15]) i,
      f.escalates 1 = false ∧ f ≠ .outage 1 := by
  decide

/--
info: 'Notice.ExpiryRows.taken_before_expiry' depends on axioms: [propext]
-/
#guard_msgs in #print axioms taken_before_expiry

end Notice.ExpiryRows
