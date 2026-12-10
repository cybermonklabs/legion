20261205154717_claim_starting_since adds `claims.starting_since`, null on every claim it finds.
The column holds when a claim moved into a state of a start under way that has not reached its agent's ready (`queued`, `launch_uncertain`, `launching`, `shim_connected` or `registered`).
The slots reading dates such a claim by it where the claim holds no pending task and no handshake time and no start or wake of that claim is on its way.
It touches none of the six, so the block holds over it, and it writes no outbox kind check.
A rollback to a release before it runs the way back in its own header, the last paragraph of that header, with every daemon of the database stopped.
First follow [the release rollback order](20261207052831_step_runs.md#release-rollback-order), from `20261210084214_legacy_reviewer_runs` through `20261204062900_join_wait`, before older main releases.
Then run next change follows repo, pull requests by repository and number, step commits, the status-write-ids conversion for each project, sign-off wake, release claims, pod resume claim, step suspension, production check of each merge, claim launch failure times and release holds, each only where recorded and absent from the destination release.
It runs this way back before those of 20261204085751_cap_prompt, 20261204000500_stacked_merge_snapshots, 20261204000400_tree_run, 20261204000300_delivery_branch, 20261204000201_waited_starts, 20261204000200_step_wait, 20261204000100_task_held, 20261203110224_claim_session_agent and 20261203085337_phase_step_key.
The way back drops `claims.starting_since` and deletes its version row, so that the roll-forward adds the column again, null on every claim.
The release before names no such column, so it boots with the column in place, but it never clears it, and a time left standing would date a later start of the claim by an earlier one after the roll-forward.
