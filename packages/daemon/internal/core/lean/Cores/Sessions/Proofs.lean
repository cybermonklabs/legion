import Cores.Sessions.Proofs.NoIdlePodStop
import Cores.Sessions.Proofs.C5
import Cores.Sessions.Proofs.Relaunch
import Cores.Sessions.Proofs.Refutations
import Cores.Sessions.Proofs.LineOrder
import Cores.Sessions.Proofs.WaitKeys

/-!
# The sessions core's theorems over the copy's `step`

`c5_waits` and `no_idle_pod_stop` are the statements of `Properties.lean`. Of `relaunch_only_desired`,
the first clause is proved here as `relaunch_started_wanted`. `SlotHoldersJustified` is refuted by
`Refutations.slot_holders_justified_false`.
-/

/-- info: 'Sessions.c5_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.c5_waits

/-- info: 'Sessions.no_idle_pod_stop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.no_idle_pod_stop

/-- info: 'Sessions.relaunch_started_wanted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.relaunch_started_wanted

/--
info: 'Sessions.Refutations.slot_holders_justified_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms Sessions.Refutations.slot_holders_justified_false

/-- info: 'Sessions.Refutations.backlog_start' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.Refutations.backlog_start
