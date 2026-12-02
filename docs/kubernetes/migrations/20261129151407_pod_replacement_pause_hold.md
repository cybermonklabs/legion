20261129151407_pod_replacement_pause_hold adds the nullable `pod_replacements.pause_hold_id` column and touches none of the six tables in the phase entry block.
A rollback that keeps `pod_replacements` can leave the column and the version row in place (the migration's header).

A rollback of a store that the release with `20261129151407_pod_replacement_pause_hold.up.sql` migrated runs that migration's rollback before dropping `pod_replacements`, while a rollback that keeps the table can keep the nullable column and its version row.
