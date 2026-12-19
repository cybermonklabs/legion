import Cores.Notice.OnceProofs
import Cores.Notice.ExpiryProofs
import Cores.Notice.AwaitProofs
import Cores.Notice.KeptProofs

/-!
# The notice core's guarantees, proved

Each statement of `Cores.Notice.Spec` holds of the model's `step`: over every `Limits` (every keep
and every Envoy expiry lag, 0 included), every state and every event, or every run from the empty
state. Each theorem rests only on Lean's standard axioms, which the `#guard_msgs` line after it
checks.

- `notice_reaches_someone`: clauses 1 to 5 per step (`StepProofs`), 6 and 7 over every run
  (`RunProofs`), under the executor's answer bound `AnswersWithin R` for 6 and 7.
- `controller_only_when_due`: over every run (`RunProofs`).
- `no_notice_dropped` (`StepProofs`), `upgrade_notice_never_to_controller` (`UpgradeProofs`),
  `no_start_for_ineligible` and `ids_unique` (`Frame`, `Track`).
- `controller_never_carries`: per step (`UpgradeProofs`).
- `moved_on_once`: per step (`UpgradeProofs`) and over every run (`ExpiryProofs`).
- `escalated_at_most_once`: per step and over every run (`OnceProofs`).
- `exactly_one_on_expiry`: over every run, at every recipient, under Envoy's contract
  (`ExpiryProofs`).
- `no_escalation_after_take`: per step and over every run (`ExpiryProofs`).
- `no_move_while_awaiting`: per step (`AwaitProofs`).
- `kept_within_bound` and `keep_in_grains`: per step and over every run, and `runner_keep_within`:
  per step, at every carry-out time (`KeptProofs`).

`RecipientNotAfterMove`, the exactly-one pair with no exception, does not hold of this step:
`Cores.Notice.ExactlyOne.at_once_two_clock` gives the run where R14's at-once move of a published
notice reaches the issue page while Envoy still keeps the recipient's copy, the two-clock case
LEGION kept on 2026-12-18 07:39Z, and `controller_two_clock_case` gives the same move of a notice
addressed to the controller. `exactly_one_at_controller`, the pair at the controller stage of a
notice raised to a role, is gone with that stage (`Cores.Notice.Spec`).
-/

namespace Notice

theorem notice_reaches_someone : NoticeReachesSomeone step :=
  ⟨fun l s e n y hu hy => clause_sent l s e n y hu hy,
   fun l s n t k tm hn hw => clause_published l s n t k tm hn hw,
   fun l s e => step_mayWait l s e,
   fun l s n t k tm hn hw => clause_raise_at_once l s n t k tm hn hw,
   fun l s e n x hx hw => clause_later_at_once l s e n x hx hw,
   fun l evs R i n t k tm j ev hm hans hi hn hij hj hk =>
     clause_recipient_keep l evs R i n t k tm j ev hm hans hi hn hij hj hk,
   fun l evs R k n a kf ek j ev hm hans hesc hk hkj hj hkeep =>
     clause_controller_keep l evs R k n a kf ek j ev hm hans hesc hk hkj hj hkeep⟩

theorem controller_only_when_due : ControllerOnlyWhenDue step :=
  fun l evs i n t k tm m em hm hi hn him hmm hmv hfirst =>
    when_due_recipient l evs i n t k tm m em hm hi hn him hmm hmv hfirst

theorem no_notice_dropped : NoNoticeDropped step := noNoticeDropped

theorem upgrade_notice_never_to_controller : UpgradeNoticeNeverToController step :=
  upgradeNoticeNeverToController

theorem no_start_for_ineligible : NoStartForIneligible step := by
  refine ⟨fun l s e n t hg => ?_, fun l s e n r a kf hg => ?_⟩
  · exact (Holder.startable_iff _).mp (step_effOk l s e _ hg)
  · exact (Holder.takes_iff _).mp (step_effOk l s e _ hg)

theorem ids_unique : IdsUnique step := idsUnique

theorem escalated_at_most_once : EscalatedAtMostOnce step := escalatedAtMostOnce

theorem exactly_one_on_expiry : ExactlyOneOnExpiry step := exactlyOneOnExpiry

theorem no_escalation_after_take : NoEscalationAfterTake step := noEscalationAfterTake

theorem controller_never_carries : ControllerNeverCarries step := controllerNeverCarries

theorem moved_on_once : MovedOnOnce step := movedOnOnce

theorem no_move_while_awaiting : NoMoveWhileAwaiting step := noMoveWhileAwaiting

theorem kept_within_bound : KeptWithinBound step := keptWithinBound

theorem keep_in_grains : KeepInGrains step := keepInGrains

theorem runner_keep_within : RunnerKeepWithin runnerKeep step := runnerKeepWithin

/--
info: 'Notice.notice_reaches_someone' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notice_reaches_someone
/--
info: 'Notice.controller_only_when_due' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms controller_only_when_due
/--
info: 'Notice.no_notice_dropped' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_notice_dropped
/--
info: 'Notice.upgrade_notice_never_to_controller' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms upgrade_notice_never_to_controller
/--
info: 'Notice.no_start_for_ineligible' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms no_start_for_ineligible
/--
info: 'Notice.ids_unique' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms ids_unique
/--
info: 'Notice.escalated_at_most_once' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms escalated_at_most_once
/--
info: 'Notice.exactly_one_on_expiry' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms exactly_one_on_expiry
/--
info: 'Notice.no_escalation_after_take' depends on axioms: [propext, Quot.sound]
-/
#guard_msgs in #print axioms no_escalation_after_take
/--
info: 'Notice.no_move_while_awaiting' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms no_move_while_awaiting
/--
info: 'Notice.kept_within_bound' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms kept_within_bound
/--
info: 'Notice.keep_in_grains' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms keep_in_grains
/--
info: 'Notice.controller_never_carries' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms controller_never_carries
/--
info: 'Notice.moved_on_once' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms moved_on_once
/--
info: 'Notice.runner_keep_within' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms runner_keep_within

end Notice
