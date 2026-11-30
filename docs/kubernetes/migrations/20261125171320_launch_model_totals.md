20261125171320_launch_model_totals adds the table `claim_launches` and the column `step_starts.start_totals`, and touches none of the six, so the block holds over it.
A rollback past it runs the way back of [its own section](../rollback/rolling-back-the-release-that-counts-each-steps-models.md), which drops both and deletes its version row.

A rollback of a store that the release that counts each step's models migrated runs [its way back](../rollback/rolling-back-the-release-that-counts-each-steps-models.md), which deletes the row of 20261125171320.
That way back, the way back of [`20261127204213_design_gate_verdict`](20261127204213_design_gate_verdict.md) and the way back of [`20261129140936_pull_request_conflict_notice`](20261129140936_pull_request_conflict_notice.md) change no row in common, so a rollback that runs more than one of them runs them in any order.
This one changes the `step_record` rows of `outbox`, `step_starts` and `claim_launches`; the design gate verdict's changes `design_gates` alone; the conflict notice's changes the `role_message` rows of `outbox` that carry `conflict`, and `pull_requests`; and none deletes a version row but its own.
