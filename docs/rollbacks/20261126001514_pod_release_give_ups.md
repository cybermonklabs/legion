20261126001514_pod_release_give_ups, of dispatch://INFRA-3589, adds the table `pod_release_give_ups` and touches none of the six, so the block holds over it and leaves the table standing, which the earlier release names in no statement; it carries no way back.

`20261126001514_pod_release_give_ups.up.sql`, of #4194's release (dispatch://INFRA-3589), carries no way back, since a rollback leaves its table in place and the release before names it in no statement (the migration's header).
#4194's release adds one statement that changes no schema version:
it removes `wakeDetail` from queued starts after that daemon stops and before the earlier image starts ([Rolling back idle release](20261120210000_issue_release_committed.md#rolling-back-idle-release)).
