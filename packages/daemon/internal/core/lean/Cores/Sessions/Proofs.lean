import Cores.Sessions.Proofs.NoIdlePodStop
import Cores.Sessions.Proofs.C5
import Cores.Sessions.Proofs.Slot
import Cores.Sessions.Proofs.Witness
import Cores.Sessions.Proofs.KeptInv
import Cores.Sessions.Proofs.LineSettle

/-!
# The sessions core's theorems over the copy's `step`

`c5_waits`, `no_idle_pod_stop`, `relaunch_only_desired`, `slot_holders_justified` and
`kept_volume_kept` are the statements of `Properties.lean`; `relaunch_started_wanted` is the first
clause of `relaunch_only_desired`, and `late_admission_returned` and `backlog_starts_nothing` are the
second and third clauses of `slot_holders_justified`. `Witness` is a run whose last state only the
`then` disjunct of `backlogSlotJustified` admits.
-/

/-- info: 'Sessions.c5_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.c5_waits

/-- info: 'Sessions.no_idle_pod_stop' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.no_idle_pod_stop

/-- info: 'Sessions.relaunch_started_wanted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.relaunch_started_wanted

/-- info: 'Sessions.relaunch_only_desired' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.relaunch_only_desired

/-- info: 'Sessions.slot_holders_justified' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.slot_holders_justified

/-- info: 'Sessions.late_admission_returned' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.late_admission_returned

/-- info: 'Sessions.backlog_starts_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.backlog_starts_nothing

/-- info: 'Sessions.kept_volume_kept' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.kept_volume_kept

/-- info: 'Sessions.Witness.restoring_justified' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.Witness.restoring_justified

/-- info: 'Sessions.Witness.only_then_admits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Sessions.Witness.only_then_admits
