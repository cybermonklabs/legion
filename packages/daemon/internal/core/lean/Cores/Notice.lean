import Cores.Notice.State
import Cores.Notice.Step
import Cores.Notice.Spec
import Cores.Notice.Cases
import Cores.Notice.Faults.F1UnheldWaits
import Cores.Notice.Faults.F2Fence
import Cores.Notice.Faults.F3ComingWaits
import Cores.Notice.Faults.F4EndedDropped
import Cores.Notice.Faults.F5LingerDropped
import Cores.Notice.Faults.F6UnroutableDropped
import Cores.Notice.Faults.F7ModeDropped
import Cores.Notice.Faults.F8DeniedDropped
import Cores.Notice.Faults.F9RefusedDropped
import Cores.Notice.Faults.F10CopiesSpent
import Cores.Notice.Faults.F11ListenerTook
import Cores.Notice.Faults.F12TableTellsLater
import Cores.Notice.Faults.C1NoControllerWaits
import Cores.Notice.Faults.C2ControllerWaits
import Cores.Notice.Faults.C3NoControllerDropped
import Cores.Notice.Faults.R1ReleasedDropped
import Cores.Notice.Faults.R2KeptOnIssue
import Cores.Notice.Faults.R3ConflictDropped
import Cores.Notice.Faults.U1UpgradeToController
import Cores.Notice.Faults.ObligationControllerPoint

/-!
# The notice core's model, its statements and its planted faults

`lake build Cores.Notice` builds every module of the notice core (INFRA-6532 R14, as LEGION aligned
it on 2026-12-17 22:36Z; INFRA-3570 R42, spec v107): its state, events and effects
(`Cores.Notice.State`), its step (`Cores.Notice.Step`), the statements of its guarantees
(`Cores.Notice.Spec`), its cases for the Go core's table test (`Cores.Notice.Cases`), and its planted
faults: nineteen of today's behaviours on daemon-cutover `8ddf85a2` (F1 to F12, C1 to C3, R1 to R3,
U1 of `notices-read.md`), and one design LEGION decided against, the obligation table's notice row
(`ObligationControllerPoint`). It imports nothing of the other cores' copies.
-/
