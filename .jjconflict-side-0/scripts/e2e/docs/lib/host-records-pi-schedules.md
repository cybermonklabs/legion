# lib/host-records-pi-schedules.ts

The Oh My Pi applicability and runner table used by the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
Each row names a case, schedule and allowed placements, with an optional Pi-specific runner.
A row without that runner uses the shared schedule on `PiHost`, not a skipped case.

`piSchedules` exports selection rows with host `pi` and no runner functions.
`ownPiSchedules` maps `<case>/<schedule>` to the Pi runner when one is needed.
The shared selector filters placement and the runner uses the same names to dispatch execution.

The table includes Pi message kinds, side questions, shell commands, role/access transitions, journal stalls, receipt measurements and rollback, alongside reusable shared schedules.
Lost-record reconstruction is not selected because Pi records live in the conversation journal.
Claude keeper-specific schedules and operator replay are not selected either.
The two main proof guides list exact applicable schedules and their required inputs; table membership alone is not a pass result.
