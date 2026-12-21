import Cores.Notice.State
import Cores.Notice.Step
import Cores.Notice.Spec
import Cores.Notice.Cases
import Cores.Notice.Carrier
import Cores.Notice.ConflictRows
import Cores.Notice.ExpiryRows
import Cores.Notice.Lemmas
import Cores.Notice.Frame
import Cores.Notice.Track
import Cores.Notice.PerNotice
import Cores.Notice.StepFacts
import Cores.Notice.StepProofs
import Cores.Notice.UpgradeProofs
import Cores.Notice.StepTrack
import Cores.Notice.Escalate
import Cores.Notice.RunProofs
import Cores.Notice.Proofs
import Cores.Notice.OnceProofs
import Cores.Notice.ExpiryProofs
import Cores.Notice.AwaitProofs
import Cores.Notice.KeptProofs
import Cores.Notice.ExactlyOne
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
import Cores.Notice.Faults.StartIneligible
import Cores.Notice.Faults.RaiseTwice
import Cores.Notice.Faults.E1KeepClock
import Cores.Notice.Faults.E2ShortBound
import Cores.Notice.Faults.E3ExpiredTwice
import Cores.Notice.Faults.E4ControllerKeepClock
import Cores.Notice.Faults.T1TakeIgnored
import Cores.Notice.Faults.A1MoveWhileAwaiting
import Cores.Notice.Faults.H1HolderReached
import Cores.Notice.Faults.K1FullKeepRepublish
import Cores.Notice.Faults.G1SubGrainKeep
import Cores.Notice.Faults.C4ControllerCarries
import Cores.Notice.Faults.C5ControllerStarts
import Cores.Notice.Faults.D1DoubleAlert
import Cores.Notice.Faults.K2RunnerKeepAsGiven
import Cores.Notice.Faults.O1CarrierFailureDropped
import Cores.Notice.Wire
import Cores.Notice.Link

/-!
# The notice core's model, its proofs and its planted faults

`Carrier` models failure of the issue write or alert after the notice leaves the core.
Both failures feed one project outage, separately from the notice's Envoy effects.

`lake build Cores.Notice` builds every module of the notice core (INFRA-6532 R14, as LEGION aligned
it on 2026-12-17 22:36Z; INFRA-3570 R42, spec v107; LEGION's rules of 2026-12-18 04:39Z and 08:25Z
on Envoy's dead letter and take receipt, and for #10420 at 15:35Z and 15:58Z on a publish answered
200 `holder`; #10368's rules that a notice awaiting its answer stays put, and that each publish
asks Envoy only for the keep left; and the owner's answer of 2026-12-19,
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39, with LEGION's rulings of 00:49Z and
00:52-00:59Z: a notice its recipient cannot take goes on its issue page with one alert, and no
agent carries it, the controller included):
its state, events and effects (`Cores.Notice.State`), its step (`Cores.Notice.Step`), the statements
of its guarantees (`Cores.Notice.Spec`), their proofs over every step and every run
(`Cores.Notice.Proofs`, resting on `Lemmas`, `Frame`, `Track`, `PerNotice`, `StepFacts`,
`StepProofs`, `UpgradeProofs`, `StepTrack`, `Escalate`, `RunProofs`, `OnceProofs`, `ExpiryProofs`,
`AwaitProofs` and `KeptProofs`), the two-clock cases LEGION kept on 2026-12-18 07:39Z
(`Cores.Notice.ExactlyOne`),
its cases for the Go core's table test (`Cores.Notice.Cases`), the rows of
cybermonklabs/legion#9473's conflict-notice delivery replay as cases (`Cores.Notice.ConflictRows`),
the rows of Envoy's dead letter and take receipt (`Cores.Notice.ExpiryRows`), the byte encoding Go's
`internal/core/notice/leancopy` shares (`Cores.Notice.Wire`) and the exports that Go's comparison
links (`Cores.Notice.Link`), and its planted faults, each refuted by a statement with a control that
the model meets the same instance:
nineteen of today's behaviours on daemon-cutover `8ddf85a2` (F1 to F12, C1 to C3, R1 to R3, U1 of
`notices-read.md`), one design LEGION decided against, the obligation table's notice row
(`ObligationControllerPoint`), two readings the spec forbids, so that every statement is seen to
fail on some step (`StartIneligible` for `no_start_for_ineligible`, `RaiseTwice` for `ids_unique`),
nine against the rules of 2026-12-18: the core's own clock at the keep (`E1KeepClock`), a bound
short of the keep plus Envoy's expiry lag (`E2ShortBound`), a notice addressed to the controller
published to it again at its dead letter or bound (`E3ExpiredTwice`), the controller's bound on the
core's own clock, so a notice addressed to it moves onto its issue page at the keep
(`E4ControllerKeepClock`), a take of a kept copy the core is not told of (`T1TakeIgnored`), a move
while a publish awaits its answer (`A1MoveWhileAwaiting`), a publish answered 200 `holder` read as
taken (`H1HolderReached`), a republish that asks Envoy for the whole keep again
(`K1FullKeepRepublish`, #10368's `core-bound-from-sent`) and a publish that asks for a keep Envoy
cannot take, under one grain or a part of one (`G1SubGrainKeep`), and three against the rules of
2026-12-19: the controller escalation of a notice its recipient cannot take
(`C4ControllerCarries`), a second issue write and alert of a notice (`D1DoubleAlert`), and a runner
that publishes the core's keep as given when it carries the publish out 64 s later
(`K2RunnerKeepAsGiven`). It imports nothing of the other cores' copies.
-/
