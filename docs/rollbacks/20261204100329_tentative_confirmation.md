20261204100329_tentative_confirmation, of dispatch://INFRA-7662, adds the nullable column `pending_task_deliveries.tentative_confirmed_at`, the `confirmed_at` of a confirmation that rests on held prompts alone, null on every row it finds; it touches none of the six columns the phase entry's block drops, so that block holds over it ([Rolling back the release that marks a tentative confirmation](#rolling-back-the-release-that-marks-a-tentative-confirmation)).

#### Rolling back the release that marks a tentative confirmation

This release's migration `20261204100329_tentative_confirmation.up.sql` adds the nullable column `pending_task_deliveries.tentative_confirmed_at`, null on every row it finds.
The column holds the `confirmed_at` of a pending task's confirmation that rests on held prompts alone, and null for every other delivery.
A confirmation that rests on a send with no answer is not marked: a daemon start or a read after a refused write finds it with no result recorded and waits for that result, as dispatch://INFRA-7658 does.
A daemon of this release reads a marked confirmation as no proof that the task ran after a daemon restart, or after it reads a claim again from the store when the store refused a write of that claim.
It takes the confirmation back and sends the task again under its delivery id.

A daemon of the release before boots with the column in place.
Its read and its write of a pending delivery name each column they touch (the claim store's `claimSelect` and `putDelivery`), so it neither reads nor writes the column.
Its write of a delivery is an upsert of its own columns, which moves `confirmed_at` and leaves `tentative_confirmed_at` as it stood.
This release reads the column as a mark only where it equals `confirmed_at`, so after a roll-forward a value that the release before left beside another confirmation, or beside none, reads as no mark.
Only a confirmation that the release before kept as it stood still reads as the one this release marked, and the roll-forward takes it back, as a restart of this release does.

At the rollback, with every daemon of the database stopped and before the earlier image starts, run the way back in the migration's header (`migrations.WayBack`), the block below, in one `PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1` session ([Reaching the daemon's database by hand](../kubernetes.md#reaching-the-daemons-database-by-hand)).
It drops the column and deletes the migration's version row, so the roll-forward's `Migrate` adds the column again, null on every row, and no mark of this release outlives the rollback.
It deletes no row: under the release before, a confirmation this release marked reads as a confirmation, as every confirmation reads there.
A rollback that does not run it is safe too, by the reading above.

```sql
begin;
alter table pending_task_deliveries drop column if exists tentative_confirmed_at;
delete from schema_version where version = 20261204100329;
commit;
```

The header of `20261204100329_tentative_confirmation.up.sql` carries this same block.
`internal/store`'s `TestATentativeConfirmationsMarkIsReadOnlyBesideTheConfirmationItMarks` holds the mark to the confirmation it marks, through a write of the release before.
