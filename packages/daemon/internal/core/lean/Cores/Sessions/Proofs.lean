import Cores.Sessions.Proofs.NoIdlePodStop
import Cores.Sessions.Proofs.C5
import Cores.Sessions.Proofs.Rank
import Cores.Sessions.Proofs.Witness

/-!
# The sessions core's theorems over the copy's `step`

`c5_waits` and `no_idle_pod_stop` are the statements of `Properties.lean`. Of `relaunch_only_desired`,
the first clause is proved here as `relaunch_started_wanted`. `Witness` is a run whose last state only
the `then` disjunct of `backlogSlotJustified` admits.
-/

/-- info: 'Sessions.c5_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.c5_waits

/-- info: 'Sessions.no_idle_pod_stop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.no_idle_pod_stop

/-- info: 'Sessions.relaunch_started_wanted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.relaunch_started_wanted

/-- info: 'Sessions.Witness.restoring_justified' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.Witness.restoring_justified

/-- info: 'Sessions.Witness.only_then_admits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.Witness.only_then_admits
