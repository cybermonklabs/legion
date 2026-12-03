20261203033814_outbox_kinds_after_the_merge_holds rewrites the outbox's kind check after 20261202160500_branch_refusals, keeping `task_branch` and adding `retention_end` without `merge_holds_changed`.
It touches none of the six columns, so the phase entry block holds over it.
The version stays recorded on rollback, as described in [Rolling back the release that stores no tree](../kubernetes.md#rolling-back-the-release-that-stores-no-tree), because that release's first migration is recorded in the guide.
