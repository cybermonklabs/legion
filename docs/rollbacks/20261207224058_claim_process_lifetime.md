20261207224058_claim_process_lifetime adds eight columns to `claims` for process lifetime and queued starts, empty on every claim it finds.
The process-end record contains `process_ended_at`, `process_ended_generation` and `process_ended_incarnation`.
The undo of the turn that end closed contains `process_turn_start`, `process_turn_closed_at` and `process_turn_end_before`.
The queued-start record contains `start_owed_since` and `start_owed_generation`.
The slots reading counts an open turn only while its process has no recorded end, and dates an owed start from its queue time (`record.HolderClaimFacts`).
This migration touches none of the six columns the phase entry's block drops, so that block holds over it.
It writes no outbox kind check.
A rollback past this migration runs its header's way back first.
Where the rollback runs them, next run the ways back of 20261208143936_step_commits, 20261207052802_status_write_ids, 20261206053940_sign_off_wake, 20261203182606_release_suspends_claims, 20261203182604_pod_resume_claim, 20261203131223_step_suspension_and_delivery_agent, 20261207001429_production_check_of_each_merge, 20261205212853_claim_launch_failure_times, 20261205174728_release_cyber_policy_holds and 20261205154717_claim_starting_since, in that order.
Stop every daemon that uses this database before running that transaction.
The transaction drops the eight columns and deletes the version row.
The roll-forward adds the columns again, empty on every claim.
An earlier release can run with these columns present, but cannot clear their facts when a process or start ends.
The generation and incarnation bindings prevent another process from inheriting an old end, but do not replace the way back.
