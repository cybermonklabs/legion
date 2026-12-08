20261130141611_observed_step_role, of dispatch://INFRA-4333, adds `issues.observed_step_role`, the role of the step an issue at `step`, or held from it, stands at as each write records it, filled from those issues' plan rows, and touches none of the six, so the block holds over it.
A rollback past it runs the header's way back using the [rollback order](README.md#rollback-order), which drops the column and deletes its version row.
Stop every daemon: `issues` holds every project's rows, and a daemon of this release still running would fail every write of an issue after the drop.
