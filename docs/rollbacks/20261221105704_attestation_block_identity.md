# Roll back attestation block identities

Deploy the Dispatch server before the Legion daemon. Do not require the Dispatch verification check for a project until its daemon and Dispatch both use task block identities and the plans of gated runs have been published with those identities. An existing plan and its verdicts can still have no block identities. Registering a later identified plan makes unnamed verdicts ineligible rather than assigning them to a task by its slug.

Use [the daemon ways-back procedure](../kubernetes/the-ways-back-a-rollback-runs.md) to print and run the way back of `20261221105704_attestation_block_identity`. Stop every daemon sharing the database before it runs. Keep the check out of the required set while a daemon without block identities is serving.

The way back keeps local verdicts of the current tasks, discards superseded verdicts before restoring the slug-only key, drops the recorded run and block identities, and removes the migration's version row. It removes queued identity-bearing attestation publications and strips `block_id` from queued plan tasks so the previous daemon can decode them. It does not remove Dispatch's stored history.

The next upgrade reapplies the migration. A verdict left without a confirmed step record does not get a guessed run on replay; a newly recorded verdict captures its own run. Register the plan again at a later version to publish its block identities if the daemon has not yet written them.
