import Cores.Notice.RunProofs

/-!
# The notice core's guarantees, proved

Each statement of `Cores.Notice.Spec` holds of the model's `step`: over every `Limits` (every keep,
0 included), every state and every event, or every run from the empty state. Each theorem rests only
on Lean's standard axioms, which the `#guard_msgs` line after it checks.

- `notice_reaches_someone`: clauses 1 to 5 per step (`StepProofs`), 6 and 7 over every run
  (`RunProofs`).
- `controller_only_when_due`: over every run (`RunProofs`).
- `no_notice_dropped` (`StepProofs`), `upgrade_notice_never_to_controller` (`UpgradeProofs`),
  `no_start_for_ineligible` and `ids_unique` (`Frame`, `Track`).
-/

namespace Notice

theorem notice_reaches_someone : NoticeReachesSomeone step :=
  ⟨fun l s e n y hu hy => clause_sent l s e n y hu hy,
   fun l s n t k tm hn hw => clause_published l s n t k tm hn hw,
   fun l s e => step_mayWait l s e,
   fun l s n t k tm hn hw => clause_raise_at_once l s n t k tm hn hw,
   fun l s e n x hx hw => clause_later_at_once l s e n x hx hw,
   fun l evs i n t k tm j ev hm hi hn hij hj hk =>
     clause_recipient_keep l evs i n t k tm j ev hm hi hn hij hj hk,
   fun l evs k n a ek j ev hm hesc hk hkj hj hkeep =>
     clause_controller_keep l evs k n a ek j ev hm hesc hk hkj hj hkeep⟩

theorem controller_only_when_due : ControllerOnlyWhenDue step :=
  ⟨fun l evs i n t k tm m em hm hi hn him hmm hmv hfirst =>
     when_due_recipient l evs i n t k tm m em hm hi hn him hmm hmv hfirst,
   fun l evs i n r tm k a ek m em hm hi hn hik hesc hk hfirst hkm hmm hout hfirst2 =>
     when_due_controller l evs i n r tm k a ek m em hm hi hn hik hesc hk hfirst hkm hmm hout hfirst2⟩

theorem no_notice_dropped : NoNoticeDropped step := noNoticeDropped

theorem upgrade_notice_never_to_controller : UpgradeNoticeNeverToController step :=
  upgradeNoticeNeverToController

theorem no_start_for_ineligible : NoStartForIneligible step := by
  refine ⟨fun l s e n t hg => ?_, fun l s e n r a hg => ?_⟩
  · exact (Holder.startable_iff _).mp (step_effOk l s e _ hg)
  · exact (Holder.takes_iff _).mp (step_effOk l s e _ hg)

theorem ids_unique : IdsUnique step := idsUnique

/--
info: 'Notice.notice_reaches_someone' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms notice_reaches_someone
/--
info: 'Notice.controller_only_when_due' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms controller_only_when_due
/--
info: 'Notice.no_notice_dropped' depends on axioms: [propext, Quot.sound]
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

end Notice
