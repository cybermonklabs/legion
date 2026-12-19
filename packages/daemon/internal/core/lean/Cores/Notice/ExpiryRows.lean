import Cores.Notice.Cases

/-!
# Envoy's dead letter and take receipt: the table cases of LEGION's rule

A daemon's kept copy that no session takes goes back to the daemon as a dead letter (#10289's
`keep_for`), which the daemon gives the core as `expired`, naming the copy's target. The core moves a
notice on from its recipient on the dead letter of the recipient's copy, and at its own bound,
Envoy's keep plus its longest expiry lag, only where no dead letter comes (LEGION, 2026-12-18 04:39Z
for a role, 08:25Z for the controller). A move puts the notice on its issue page as a Dispatch
message with one post in #fleet-alerts (`[.issue n, .alert n]`), and the core holds it no more,
whatever its kind and whoever its recipient, the controller included: no agent carries a notice
(the owner's answer of 2026-12-19, dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39,
with LEGION's rulings of 00:49Z and 00:52-00:59Z). Before that answer a move sent a plain notice
addressed to a role to the controller, and one at the controller, or one the controller did not
take, into the outage item. Envoy's receipt that a session took the notice (`taken`), sent once the
holder's session acknowledged the frame, is the one input that ends it as taken (LEGION, 2026-12-18
08:25Z; for #10420, 15:35Z and 15:58Z). A publish answered 200 `holder` (`stored`) holds the notice
until that receipt, a dead letter or the bound. Each theorem below is one row of the Go core's
table, checked by `decide` over the copy, under the keep of 10 ms and the lag of 5 ms of `Cases`:

- `dead_letter_in_time`: the recipient's dead letter at 12, before the bound at 15: onto the issue
  page with one alert then, and the bound changes nothing.
- `dead_letter_by_existing_rules`: a dead letter moves every notice by the one rule a move has: an
  upgrade notice and a plain one alike onto the issue page with one alert, whether or not the
  controller runs.
- `envoy_down_bound`: no dead letter: the bound at 15, not the keep at 10, moves the notice onto the
  issue page with one alert.
- `late_dead_letter_no_change`: a dead letter of the recipient's copy after the bound's move, and a
  second dead letter, change nothing.
- `taken_before_expiry`: Envoy's receipt that a session of the recipient took the notice, before
  Envoy's expiry: the notice ends, with no publish to the controller, no issue write and no alert.
- `holder_receipt_ends`: a publish answered 200 `holder`, then the receipt once the holder's session
  acknowledged it: the notice waits for the receipt, which ends it.
- `holder_dead_letter_to_issue`: a publish answered 200 `holder` whose holder lost the role before
  it acknowledged the frame, so the takeover's copy on the kept lane expires: its dead letter moves
  the notice onto the issue page with one alert.
- `republish_keeps_time_left`, `no_publish_without_keep_left`: at a role, a republish asks Envoy for
  the keep left, and none goes once that is gone (#10368).
- `controller_republish_keeps_time_left`, `controller_dead_letter`, `taken_at_controller`: the same
  rules for a notice addressed to the controller, its recipient: a republish there asks Envoy for
  the keep left (LEGION's rule (2)), its dead letter or its bound moves it onto the issue page with
  one alert, and Envoy's receipt that a controller session took it ends it. Before the owner's
  answer these rows took a role's notice sent on to the controller; no notice addressed to a role
  goes to the controller now, so they are restated for one addressed to the controller.
- `dead_letter_while_awaiting`: a dead letter that comes while the notice's publish has no answer
  changes nothing; the bound moves it once the answer comes.
- `grain_boundary`: under the deployed limits (keep one hour, lag one hour, grain one minute), a
  republish asks for the keep left floored to the minute; with exactly one minute left it publishes
  and asks for one minute; with a millisecond less it publishes nothing, and the notice waits for
  its dead letter or its bound, which moves it onto the issue page with one alert.
-/

namespace Notice.ExpiryRows

open Notice Notice.Cases

/-- Notice 1 raised to role 1, whose session runs, and kept by Envoy (`held`) at 1. -/
def kept : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1]

/-- Notice 1 raised to the controller, which runs: its recipient. -/
def toCtl : List Event := [ctlUp, .raise 1 .controller .plain 0]

/-- The same notice kept by Envoy (`held`) at 1. Before the owner's answer of 2026-12-19 these rows
took a notice raised to role 1 and sent to the controller on role 1's dead letter; no move goes to
the controller now, so they take a notice addressed to it, under the keep of 10 ms and the lag of
5 ms from its raise at 0. -/
def atController : List Event := toCtl ++ [.result 1 1 .held 1]

/-- Each notice the core holds after `es`, with where it waits. -/
def waiting (es : List Event) : List (Id × Target) :=
  (after es).notices.map fun x => (x.id, x.target)

/-- Envoy drops role 1's kept copy and its dead letter comes at 12, before the bound at 15. The core
moves the notice onto its issue page with one alert then, and holds it no more; the bound at 15
changes nothing. Before the owner's answer of 2026-12-19 the dead letter sent it to the controller
(attempt 2). -/
theorem dead_letter_in_time :
    lastEffects (kept ++ [.expired 1 r1 12]) = [.issue 1, .alert 1] ∧
    waiting (kept ++ [.expired 1 r1 12]) = [] ∧
    lastEffects (kept ++ [.expired 1 r1 12, .tick 15]) = [] ∧
    waiting (kept ++ [.expired 1 r1 12, .tick 15]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.dead_letter_in_time' does not depend on any axioms
-/
#guard_msgs in #print axioms dead_letter_in_time

/-- A dead letter moves every notice on by the one rule a move has: onto its issue page with one
alert, the core holding nothing. An upgrade notice and a plain one alike, and a plain one whether or
not the controller runs, since no agent carries a notice (the owner's answer of 2026-12-19). Before
that answer only the upgrade notice went this way: a plain one went to the controller, or into the
outage item where the controller did not take it. -/
theorem dead_letter_by_existing_rules :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .upgrade 0, .result 1 1 .held 1, .expired 1 r1 12] =
      [.issue 1, .alert 1] ∧
    waiting [ctlUp, role1 up, .raise 1 r1 .upgrade 0, .result 1 1 .held 1, .expired 1 r1 12] = [] ∧
    lastEffects (kept ++ [.expired 1 r1 12]) = [.issue 1, .alert 1] ∧
    lastEffects [role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 r1 12] =
      [.issue 1, .alert 1] ∧
    waiting [role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 r1 12] = [] := by
  decide

/--
info: 'Notice.ExpiryRows.dead_letter_by_existing_rules' does not depend on any axioms
-/
#guard_msgs in #print axioms dead_letter_by_existing_rules

/-- Envoy down: no dead letter comes. The keep's end at 10 moves nothing; the bound at 15, the keep
plus Envoy's longest expiry lag, moves the notice onto its issue page with one alert, and the core
holds it no more. Before the owner's answer of 2026-12-19 the bound sent it to the controller. -/
theorem envoy_down_bound :
    lastEffects (kept ++ [.tick 10]) = [] ∧
    lastEffects (kept ++ [.tick 14]) = [] ∧
    waiting (kept ++ [.tick 14]) = [(1, r1)] ∧
    lastEffects (kept ++ [.tick 15]) = [.issue 1, .alert 1] ∧
    waiting (kept ++ [.tick 15]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.envoy_down_bound' does not depend on any axioms
-/
#guard_msgs in #print axioms envoy_down_bound

/-- A dead letter of role 1's copy that arrives after the bound's move (at 18, the bound at 15), and a
second dead letter (at 13, after one at 12), change nothing: no effect, so no second issue write
and no second alert, and the core holds nothing, as before. Before the owner's answer of 2026-12-19
the notice waited at the controller here. -/
theorem late_dead_letter_no_change :
    lastEffects (kept ++ [.tick 15, .expired 1 r1 18]) = [] ∧
    (after (kept ++ [.tick 15, .expired 1 r1 18])).notices = (after (kept ++ [.tick 15])).notices ∧
    waiting (kept ++ [.tick 15, .expired 1 r1 18]) = [] ∧
    lastEffects (kept ++ [.expired 1 r1 12, .expired 1 r1 13]) = [] ∧
    (after (kept ++ [.expired 1 r1 12, .expired 1 r1 13])).notices =
      (after (kept ++ [.expired 1 r1 12])).notices ∧
    waiting (kept ++ [.expired 1 r1 12, .expired 1 r1 13]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.late_dead_letter_no_change' does not depend on any axioms
-/
#guard_msgs in #print axioms late_dead_letter_no_change

/-- Envoy's receipt at 5, before Envoy's expiry, that a later holder of role 1 took the kept copy:
the notice ends with no effect, and no event of the run publishes it to the controller, writes it on
its issue or alerts, the bound at 15 included. -/
theorem taken_before_expiry :
    lastEffects (kept ++ [.taken 1 r1 5]) = [] ∧
    waiting (kept ++ [.taken 1 r1 5]) = [] ∧
    lastEffects (kept ++ [.taken 1 r1 5, .tick 15]) = [] ∧
    ∀ i ∈ List.range 6, ∀ f ∈ effectsAt step l (kept ++ [.taken 1 r1 5, .tick 15]) i,
      f.escalates 1 = false ∧ f ≠ .issue 1 ∧ f ≠ .alert 1 := by
  decide

/--
info: 'Notice.ExpiryRows.taken_before_expiry' depends on axioms: [propext]
-/
#guard_msgs in #print axioms taken_before_expiry

/-- Notice 1 raised to role 1, whose session runs, and stored by the stream on the holder's agent
subject at 1 (200 `holder`): its receipt owed. -/
def atHolder : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .stored 1]

/-- A publish answered 200 `holder` (LEGION for #10420, 2026-12-18 15:35Z and 15:58Z): the notice
waits at role 1, its receipt owed; the receipt at 5, once the holder's session acknowledged the
frame, ends it with no effect, and the bound at 15 then writes nothing. -/
theorem holder_receipt_ends :
    lastEffects atHolder = [] ∧
    waiting atHolder = [(1, r1)] ∧
    lastEffects (atHolder ++ [.tick 14]) = [] ∧
    lastEffects (atHolder ++ [.taken 1 r1 5]) = [] ∧
    waiting (atHolder ++ [.taken 1 r1 5]) = [] ∧
    lastEffects (atHolder ++ [.taken 1 r1 5, .tick 15]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.holder_receipt_ends' does not depend on any axioms
-/
#guard_msgs in #print axioms holder_receipt_ends

/-- A publish answered 200 `holder` whose holder lost the role before its session acknowledged the
frame: Envoy's takeover copied the frame onto role 1's kept lane, and that copy expired with no
session taking it. Its dead letter at 12 moves the notice onto its issue page with one alert, the
core holding it no more, and the bound at 15 then changes nothing. Where no dead letter comes, the
bound at 15 does so. Before the owner's answer of 2026-12-19 both sent it to the controller
(attempt 2). -/
theorem holder_dead_letter_to_issue :
    lastEffects (atHolder ++ [.expired 1 r1 12]) = [.issue 1, .alert 1] ∧
    waiting (atHolder ++ [.expired 1 r1 12]) = [] ∧
    lastEffects (atHolder ++ [.expired 1 r1 12, .tick 15]) = [] ∧
    lastEffects (atHolder ++ [.tick 15]) = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.ExpiryRows.holder_dead_letter_to_issue' does not depend on any axioms
-/
#guard_msgs in #print axioms holder_dead_letter_to_issue

/-- A republish asks Envoy for the keep left, not the whole keep again (#10368): the first publish
at 0 asks for 10, and after failed answers at 1, 4 and 9 each publish asks for what is left, so
every copy Envoy keeps ends by 10, the first publish plus the keep, within the bound at 15. -/
theorem republish_keeps_time_left :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0] = [.deliver 1 1 1 10] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1] =
      [.deliver 1 1 2 9] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1,
      .result 1 2 .failed 4] = [.deliver 1 1 3 6] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1,
      .result 1 2 .failed 4, .result 1 3 .failed 9] = [.deliver 1 1 4 1] := by
  decide

/--
info: 'Notice.ExpiryRows.republish_keeps_time_left' does not depend on any axioms
-/
#guard_msgs in #print axioms republish_keeps_time_left

/-- With no keep left, a failed answer publishes nothing (#10368): at 10, the keep from the first
publish at 0 is gone, so the notice waits at role 1 for its bound at 15, which moves it onto its
issue page with one alert; a dead letter before then moves it the same way. Before the owner's
answer of 2026-12-19 both moves sent it to the controller. -/
theorem no_publish_without_keep_left :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10] = [] ∧
    waiting [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10] = [(1, r1)] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10, .tick 14] = [] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10, .tick 15] =
      [.issue 1, .alert 1] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10, .expired 1 r1 12] =
      [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.ExpiryRows.no_publish_without_keep_left' does not depend on any axioms
-/
#guard_msgs in #print axioms no_publish_without_keep_left

/-- A notice addressed to the controller, its recipient: a republish there asks Envoy for the keep
left too (LEGION's rule (2)), as at a role. The raise at 0 publishes to the controller asking for
the whole keep, 10; that publish fails at 3, and the republish asks for 7, the time left of the keep
from 0. If that publish fails at 10 instead, with no keep left, the core publishes nothing, and the
notice waits at the controller for its bound at 15, which moves it onto its issue page with one
alert. Before the owner's answer of 2026-12-19 this row took a role's notice sent to the controller
at its bound, whose bound at the controller wrote the outage item; a role's notice goes to the
controller no more, so the row is restated for one addressed to the controller, under the same
rules. -/
theorem controller_republish_keeps_time_left :
    lastEffects toCtl = [.escalate 1 1 10] ∧
    lastEffects (toCtl ++ [.result 1 1 .failed 3]) = [.escalate 1 2 7] ∧
    lastEffects (toCtl ++ [.result 1 1 .failed 10]) = [] ∧
    waiting (toCtl ++ [.result 1 1 .failed 10]) = [(1, .controller)] ∧
    lastEffects (toCtl ++ [.result 1 1 .failed 10, .tick 14]) = [] ∧
    lastEffects (toCtl ++ [.result 1 1 .failed 10, .tick 15]) = [.issue 1, .alert 1] ∧
    waiting (toCtl ++ [.result 1 1 .failed 10, .tick 15]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.controller_republish_keeps_time_left' does not depend on any axioms
-/
#guard_msgs in #print axioms controller_republish_keeps_time_left

/-- A notice addressed to the controller, kept there by Envoy at 1: Envoy's dead letter of the
controller's copy at 12 moves it onto its issue page with one alert, and the core holds it no more;
where none comes, the bound at 15, the publish's time plus the keep plus the lag, does so, and the
keep's end at 10 does not. A dead letter of role 1's copy, a target that is not its recipient,
changes nothing. These are a role's rules, at the controller as recipient. Before the owner's answer
of 2026-12-19 this row took a role's notice sent on to the controller, whose dead letter or bound
there wrote the outage item. -/
theorem controller_dead_letter :
    lastEffects (atController ++ [.expired 1 .controller 12]) = [.issue 1, .alert 1] ∧
    waiting (atController ++ [.expired 1 .controller 12]) = [] ∧
    lastEffects (atController ++ [.tick 10]) = [] ∧
    lastEffects (atController ++ [.tick 14]) = [] ∧
    waiting (atController ++ [.tick 14]) = [(1, .controller)] ∧
    lastEffects (atController ++ [.tick 15]) = [.issue 1, .alert 1] ∧
    lastEffects (atController ++ [.expired 1 r1 12]) = [] ∧
    waiting (atController ++ [.expired 1 r1 12]) = [(1, .controller)] := by
  decide

/--
info: 'Notice.ExpiryRows.controller_dead_letter' does not depend on any axioms
-/
#guard_msgs in #print axioms controller_dead_letter

/-- A notice addressed to the controller, kept there by Envoy at 1: Envoy's receipt at 5 that a
controller session took the controller's copy ends the notice, and the bound at 15 then writes
nothing. Before the owner's answer of 2026-12-19 this row took a role's notice sent on to the
controller, whose bound there would have written the outage item. -/
theorem taken_at_controller :
    lastEffects (atController ++ [.taken 1 .controller 5]) = [] ∧
    waiting (atController ++ [.taken 1 .controller 5]) = [] ∧
    lastEffects (atController ++ [.taken 1 .controller 5, .tick 15]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.taken_at_controller' does not depend on any axioms
-/
#guard_msgs in #print axioms taken_at_controller

/-- A dead letter of role 1's copy at 12 while the publish has no answer changes nothing (#10368: no
move until that publish is answered); once the answer comes at 13, the notice waits for the bound at
15, which moves it onto its issue page with one alert (before the owner's answer of 2026-12-19, to
the controller). -/
theorem dead_letter_while_awaiting :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12] = [] ∧
    waiting [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12] = [(1, r1)] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12, .result 1 1 .held 13] =
      [] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12, .result 1 1 .held 13,
      .tick 15] = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.ExpiryRows.dead_letter_while_awaiting' does not depend on any axioms
-/
#guard_msgs in #print axioms dead_letter_while_awaiting

/-- The effects of the last event of `es` under the deployed limits (`Limits.default`: keep and lag
one hour, grain one minute). -/
def lastEffectsD (es : List Event) : List Effect :=
  match es.reverse with
  | [] => []
  | e :: rest => (step Limits.default (runOf step Limits.default State.init rest.reverse) e).2

/-- The boundary of the grain, under the deployed limits. The raise at 0 asks for the whole hour.
After a failed answer at 1 s, the keep left, 59 min 59 s, is floored to 59 min. At 59 min, with
exactly one minute left, the republish asks for one minute. At one millisecond later, with a
millisecond under one minute left, it publishes nothing: the notice waits at role 1, and Envoy's
dead letter at 61 min, or the bound at two hours, moves it onto its issue page with one alert.
Before the owner's answer of 2026-12-19 that move sent it to the controller, asking for the whole
hour there. -/
theorem grain_boundary :
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0] = [.deliver 1 1 1 3_600_000] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1_000] =
      [.deliver 1 1 2 3_540_000] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_000] =
      [.deliver 1 1 2 60_000] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001] = [] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001,
      .expired 1 r1 3_660_000] = [.issue 1, .alert 1] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001,
      .tick 7_199_999] = [] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001,
      .tick 7_200_000] = [.issue 1, .alert 1] := by
  decide

/--
info: 'Notice.ExpiryRows.grain_boundary' does not depend on any axioms
-/
#guard_msgs in #print axioms grain_boundary

end Notice.ExpiryRows
