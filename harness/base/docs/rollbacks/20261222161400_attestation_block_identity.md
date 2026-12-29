# Roll back attestation block identities

Deploy the Dispatch server before the Legion daemon.
Do not require the Dispatch verification check for a project until its daemon and Dispatch both use task block identities and the plans of gated runs have been published with those identities.
An existing plan and its verdicts can still have no block identities.
Registering a later identified plan makes unnamed verdicts ineligible rather than assigning them to a task by its slug.

Use [the daemon ways-back procedure](../kubernetes/the-ways-back-a-rollback-runs.md) to print and run the way back of `20261222161400_attestation_block_identity`.
Stop every daemon sharing the database before it runs.
Keep the check out of the required set while a daemon without block identities is serving.

**Every daemon sharing the database moves together.**
Several projects' daemons can share one database ([Daemon-launched controller](../kubernetes/daemon-launched-controller.md#daemon-launched-controller), step 3), and `task_attestations` is one table for all of them.
The migration widens its primary key with both block identities, and the previous release's attestation write names the old key in its `on conflict`, so a daemon of the previous release on a migrated database fails every attestation write.
An image-only rollback is therefore not enough: stop every daemon of the database, run the way back, and only then start the previous release.

The way back keeps local verdicts of the current tasks, discards superseded verdicts before restoring the slug-only key, drops the recorded run and block identities, and removes the migration's version row.
It removes queued identity-bearing attestation publications and strips `block_id` from queued plan tasks so the previous daemon can decode them.
It does not remove Dispatch's stored history.

The next upgrade reapplies the migration.
The migration gives an existing verdict the step record of the one run of its attester's place and entry, in the verdict's generation or an earlier one.
A verdict with no such run, or with several, gets no guessed run: it stays local and is not published, and a newly recorded verdict captures its own run.
Register the plan again at a later version to publish its block identities if the daemon has not yet written them.
