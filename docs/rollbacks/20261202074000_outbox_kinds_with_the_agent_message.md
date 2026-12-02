20261202074000_outbox_kinds_with_the_agent_message, of dispatch://INFRA-204 ([Rolling back below the release that answers for a stopped agent](20261202073000_answer_tool_calls.md#rolling-back-below-the-release-that-answers-for-a-stopped-agent)), adds `agent_message` to `20261202072600_task_copies`'s 41-kind list and writes the 42-kind check last.
It keeps `task_branch`, the three close-wait kinds, `project_controller_publish`, `retro_bound` and the three state kinds, leaves out `merge_holds_changed`, and touches none of the six columns, so the phase-entry block holds over it.
To roll back this migration, stop every daemon that uses the database and run the way back in its header.
It deletes queued `agent_message` rows, restores `20261202072600`'s check without deleting pending task branches or controller publications, and deletes its own version row.
To go further back, run the ways back for `20261202072600`, `20261201223438` and `20261201223437` in descending version order as needed.
A rollback past `20261201022639` that restores or reruns an older kind list uses the transaction under **Rolling back or recovering controller publication** in [the Kubernetes guide](../kubernetes.md) to delete pending publications, drop their index and delete the version row.
On roll-forward, `20261202074000` restores the 42-kind list after the older lists.
