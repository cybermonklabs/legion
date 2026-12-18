import Cores.Notice.Cases

/-!
# Envoy's dead letter and take receipt: the table cases of LEGION's rule

A daemon's kept copy that no session takes goes back to the daemon as a dead letter (#10289's
`keep_for`), which the daemon gives the core as `expired`, naming the copy's target. The core sends a
notice on from that target on the dead letter, by the existing rules, and at its own bound, Envoy's
keep plus its longest expiry lag, only where no dead letter comes (LEGION, 2026-12-18 04:39Z for the
recipient, 08:25Z for the controller). Envoy's receipt that a session took the notice (`taken`),
sent once the holder's session acknowledged the frame, is the one input that ends it as taken
(LEGION, 2026-12-18 08:25Z; for #10420, 15:35Z and 15:58Z). A publish answered 200 `holder`
(`stored`) holds the notice until that receipt, a dead letter or the bound. Each theorem below is one
row of the Go core's table, checked by `decide` over the copy, under the keep of 10 ms and the lag of
5 ms of `Cases`:

- `dead_letter_in_time`: the recipient's dead letter at 12, before the bound at 15: the controller
  then, and the bound changes nothing.
- `dead_letter_by_existing_rules`: a dead letter moves a notice on by the existing rules: an upgrade
  notice onto its issue with one alert, and a plain one into the outage item where the controller
  does not take it.
- `envoy_down_bound`: no dead letter: the bound at 15, not the keep at 10.
- `late_dead_letter_no_change`: a dead letter of the recipient's copy after the bound's move, and a
  second dead letter, change nothing.
- `taken_before_expiry`: Envoy's receipt that a session of the recipient took the notice, before
  Envoy's expiry: the notice ends, with no publish to the controller and no outage write.
- `holder_receipt_ends`: a publish answered 200 `holder`, then the receipt once the holder's session
  acknowledged it: the notice waits for the receipt, which ends it.
- `holder_dead_letter_escalates`: a publish answered 200 `holder` whose holder lost the role before
  it acknowledged the frame, so the takeover's copy on the kept lane expires: its dead letter sends
  the notice to the controller.
- `republish_keeps_time_left`, `no_publish_without_keep_left`: at the recipient, a republish asks
  Envoy for the keep left, and none goes once that is gone (#10368).
- `controller_republish_keeps_time_left`: the same at the controller (LEGION's rule (2)).
- `controller_dead_letter`: the controller's dead letter writes the notice into the outage item,
  and the bound there does so where no dead letter comes.
- `taken_at_controller`: Envoy's receipt that a controller session took the controller's copy ends
  the notice, so the controller's bound writes no outage.
- `dead_letter_while_awaiting`: a dead letter that comes while the notice's publish has no answer
  changes nothing; the bound moves it once the answer comes.
- `grain_boundary`: under the deployed limits (keep one hour, lag one hour, grain one minute), a
  republish asks for the keep left floored to the minute; with exactly one minute left it publishes
  and asks for one minute; with a millisecond less it publishes nothing, and the notice waits for
  its dead letter or its bound.
-/

namespace Notice.ExpiryRows

open Notice Notice.Cases

/-- Notice 1 raised to role 1, whose session runs, and kept by Envoy (`held`) at 1. -/
def kept : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1]

/-- The same notice sent to the controller on role 1's dead letter at 12, and kept there by Envoy
(`held`) at 13. -/
def atController : List Event := kept ++ [.expired 1 r1 12, .result 1 2 .held 13]

/-- Each notice the core holds after `es`, with where it waits. -/
def waiting (es : List Event) : List (Id × Target) :=
  (after es).notices.map fun x => (x.id, x.target)

/-- Envoy drops role 1's kept copy and its dead letter comes at 12, before the bound at 15. The core
sends the notice to the controller then (attempt 2); the bound at 15 changes nothing. -/
theorem dead_letter_in_time :
    lastEffects (kept ++ [.expired 1 r1 12]) = [.escalate 1 2 10] ∧
    waiting (kept ++ [.expired 1 r1 12]) = [(1, .controller)] ∧
    lastEffects (kept ++ [.expired 1 r1 12, .tick 15]) = [] ∧
    waiting (kept ++ [.expired 1 r1 12, .tick 15]) = [(1, .controller)] := by
  decide

/--
info: 'Notice.ExpiryRows.dead_letter_in_time' does not depend on any axioms
-/
#guard_msgs in #print axioms dead_letter_in_time

/-- A dead letter moves a notice on by the existing rules: an upgrade notice is written on its issue
with one alert, and never sent to the controller; a plain notice whose controller does not take it
goes into the outage item. -/
theorem dead_letter_by_existing_rules :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .upgrade 0, .result 1 1 .held 1, .expired 1 r1 12] =
      [.issue 1, .alert 1] ∧
    waiting [ctlUp, role1 up, .raise 1 r1 .upgrade 0, .result 1 1 .held 1, .expired 1 r1 12] = [] ∧
    lastEffects [role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 r1 12] =
      [.outage 1] ∧
    waiting [role1 up, .raise 1 r1 .plain 0, .result 1 1 .held 1, .expired 1 r1 12] = [] := by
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
    lastEffects (kept ++ [.tick 15]) = [.escalate 1 2 10] ∧
    waiting (kept ++ [.tick 15]) = [(1, .controller)] := by
  decide

/--
info: 'Notice.ExpiryRows.envoy_down_bound' does not depend on any axioms
-/
#guard_msgs in #print axioms envoy_down_bound

/-- A dead letter of role 1's copy that arrives after the bound's move (at 18, the bound at 15), and a
second dead letter (at 13, after one at 12), change nothing: no effect, and the notice waits at the
controller as before. -/
theorem late_dead_letter_no_change :
    lastEffects (kept ++ [.tick 15, .expired 1 r1 18]) = [] ∧
    (after (kept ++ [.tick 15, .expired 1 r1 18])).notices = (after (kept ++ [.tick 15])).notices ∧
    lastEffects (kept ++ [.expired 1 r1 12, .expired 1 r1 13]) = [] ∧
    (after (kept ++ [.expired 1 r1 12, .expired 1 r1 13])).notices =
      (after (kept ++ [.expired 1 r1 12])).notices := by
  decide

/--
info: 'Notice.ExpiryRows.late_dead_letter_no_change' does not depend on any axioms
-/
#guard_msgs in #print axioms late_dead_letter_no_change

/-- Envoy's receipt at 5, before Envoy's expiry, that a later holder of role 1 took the kept copy:
the notice ends with no effect, and no event of the run publishes it to the controller or writes it
into the outage item, the bound at 15 included. -/
theorem taken_before_expiry :
    lastEffects (kept ++ [.taken 1 r1 5]) = [] ∧
    waiting (kept ++ [.taken 1 r1 5]) = [] ∧
    lastEffects (kept ++ [.taken 1 r1 5, .tick 15]) = [] ∧
    ∀ i ∈ List.range 6, ∀ f ∈ effectsAt step l (kept ++ [.taken 1 r1 5, .tick 15]) i,
      f.escalates 1 = false ∧ f ≠ .outage 1 := by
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
session taking it. Its dead letter at 12 sends the notice to the controller (attempt 2), and the
bound at 15 then changes nothing. Where no dead letter comes, the bound at 15 does so. -/
theorem holder_dead_letter_escalates :
    lastEffects (atHolder ++ [.expired 1 r1 12]) = [.escalate 1 2 10] ∧
    waiting (atHolder ++ [.expired 1 r1 12]) = [(1, .controller)] ∧
    lastEffects (atHolder ++ [.expired 1 r1 12, .tick 15]) = [] ∧
    lastEffects (atHolder ++ [.tick 15]) = [.escalate 1 2 10] := by
  decide

/--
info: 'Notice.ExpiryRows.holder_dead_letter_escalates' does not depend on any axioms
-/
#guard_msgs in #print axioms holder_dead_letter_escalates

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
publish at 0 is gone, so the notice waits at role 1 for its bound at 15, where it goes to the
controller; a dead letter before then moves it on as ever. -/
theorem no_publish_without_keep_left :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10] = [] ∧
    waiting [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10] = [(1, r1)] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10, .tick 14] = [] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10, .tick 15] =
      [.escalate 1 2 10] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 10, .expired 1 r1 12] =
      [.escalate 1 2 10] := by
  decide

/--
info: 'Notice.ExpiryRows.no_publish_without_keep_left' does not depend on any axioms
-/
#guard_msgs in #print axioms no_publish_without_keep_left

/-- At the controller, a republish asks Envoy for the keep left there too (LEGION's rule (2)): the
notice goes to the controller at 15, the bound at its recipient, asking for the whole keep, 10; its
publish there fails at 18, and the republish asks for 7, the time left of the keep from 15; with
the failure at 25, no keep left, it publishes nothing and waits for the controller bound at 30,
which writes the outage. -/
theorem controller_republish_keeps_time_left :
    lastEffects (kept ++ [.tick 15]) = [.escalate 1 2 10] ∧
    lastEffects (kept ++ [.tick 15, .result 1 2 .failed 18]) = [.escalate 1 3 7] ∧
    lastEffects (kept ++ [.tick 15, .result 1 2 .failed 25]) = [] ∧
    waiting (kept ++ [.tick 15, .result 1 2 .failed 25]) = [(1, .controller)] ∧
    lastEffects (kept ++ [.tick 15, .result 1 2 .failed 25, .tick 29]) = [] ∧
    lastEffects (kept ++ [.tick 15, .result 1 2 .failed 25, .tick 30]) = [.outage 1] := by
  decide

/--
info: 'Notice.ExpiryRows.controller_republish_keeps_time_left' does not depend on any axioms
-/
#guard_msgs in #print axioms controller_republish_keeps_time_left

/-- At the controller, sent there at 12: Envoy's dead letter of the controller's copy at 25 writes
the notice into the outage item; where none comes, the bound at 27, the publish's time plus the keep
plus the lag, does so, and the keep's end at 22 does not. A dead letter of role 1's copy at the
controller changes nothing. -/
theorem controller_dead_letter :
    lastEffects (atController ++ [.expired 1 .controller 25]) = [.outage 1] ∧
    waiting (atController ++ [.expired 1 .controller 25]) = [] ∧
    lastEffects (atController ++ [.tick 22]) = [] ∧
    lastEffects (atController ++ [.tick 26]) = [] ∧
    lastEffects (atController ++ [.tick 27]) = [.outage 1] ∧
    lastEffects (atController ++ [.expired 1 r1 20]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.controller_dead_letter' does not depend on any axioms
-/
#guard_msgs in #print axioms controller_dead_letter

/-- At the controller: Envoy's receipt at 20 that a controller session took the controller's copy
ends the notice, and the controller's bound at 27 writes no outage. -/
theorem taken_at_controller :
    lastEffects (atController ++ [.taken 1 .controller 20]) = [] ∧
    waiting (atController ++ [.taken 1 .controller 20]) = [] ∧
    lastEffects (atController ++ [.taken 1 .controller 20, .tick 27]) = [] := by
  decide

/--
info: 'Notice.ExpiryRows.taken_at_controller' does not depend on any axioms
-/
#guard_msgs in #print axioms taken_at_controller

/-- A dead letter of role 1's copy at 12 while the publish has no answer changes nothing (#10368: no
move until that publish is answered); once the answer comes at 13, the notice waits for the bound at
15. -/
theorem dead_letter_while_awaiting :
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12] = [] ∧
    waiting [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12] = [(1, r1)] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12, .result 1 1 .held 13] =
      [] ∧
    lastEffects [ctlUp, role1 up, .raise 1 r1 .plain 0, .expired 1 r1 12, .result 1 1 .held 13,
      .tick 15] = [.escalate 1 2 10] := by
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
dead letter at 61 min, or the bound at two hours, sends it to the controller, asking for the whole
hour there. -/
theorem grain_boundary :
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0] = [.deliver 1 1 1 3_600_000] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 1_000] =
      [.deliver 1 1 2 3_540_000] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_000] =
      [.deliver 1 1 2 60_000] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001] = [] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001,
      .expired 1 r1 3_660_000] = [.escalate 1 2 3_600_000] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001,
      .tick 7_199_999] = [] ∧
    lastEffectsD [ctlUp, role1 up, .raise 1 r1 .plain 0, .result 1 1 .failed 3_540_001,
      .tick 7_200_000] = [.escalate 1 2 3_600_000] := by
  decide

/--
info: 'Notice.ExpiryRows.grain_boundary' does not depend on any axioms
-/
#guard_msgs in #print axioms grain_boundary

end Notice.ExpiryRows
