20261202074000_outbox_kinds_with_the_agent_message, of dispatch://INFRA-204 ([Rolling back below the release that answers for a stopped agent](20261202073000_answer_tool_calls.md#rolling-back-below-the-release-that-answers-for-a-stopped-agent)), adds `agent_message` to `20261202072600_task_copies`'s 41-kind list and writes the 42-kind check last.
It keeps `task_branch`, the three close-wait kinds, `project_controller_publish`, `retro_bound` and the three state kinds, leaves out `merge_holds_changed`, and touches none of the six columns, so the phase-entry block holds over it.
Before rolling back, stop every daemon that uses the database.
Run the ways back in descending version order, for the recorded versions the rollback goes past.
First, where recorded and going past it, run the [way back for `20261203030000_merged_into_issue_base`](20261203030000_merged_into_issue_base.md#rolling-back-the-release-that-records-stacked-merges).
Next, where recorded and going past it, run the way back for `20261202160500_branch_refusals`.
Where recorded, then run the way back for `20261202074000` in its header.
It deletes queued `agent_message` rows, restores `20261202072600`'s check without deleting pending task branches or controller publications, and deletes its own version row.
To go further back, run the ways back for `20261202072700`, `20261202072600`, `20261201223438` and `20261201223437`, in that order for the recorded versions the rollback goes past.
A rollback past `20261201022639` that restores or reruns an older kind list uses the transaction under **Rolling back or recovering controller publication** in [`docs/kubernetes.md`](../kubernetes.md) to delete pending publications, drop their index and delete the version row.
On roll-forward, `20261202074000` restores the 42-kind list after the older lists.
