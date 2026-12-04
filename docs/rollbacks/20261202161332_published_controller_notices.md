20261202161332_published_controller_notices adds the `published_controller_notices` table for notices the controller reads back.
The phase entry rollback leaves this table in place.
An earlier daemon does not read or write it, so rolling back the release needs no SQL for this migration.
