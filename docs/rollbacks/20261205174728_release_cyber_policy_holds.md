20261205174728_release_cyber_policy_holds, of dispatch://LINUX-2309, clears `claims.held_for` on every row and takes the outbox key `decided` off each supervise row, and touches none of the six, so the block holds over it and leaves the column standing, which the release before names in each read and write of a claim.
Its way back changes no row, since the release before reads each claim it held for `cyber_policy` as one failed under `provider_error` and holds none, and reads a start with no `decided` as one nobody decided; it deletes the version row alone, so the roll-forward runs the migration again over a `held_for` and a `decided` that release wrote meanwhile.
Stop every daemon using this database before you run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`:

```sql
begin;
delete from schema_version where version = 20261205174728;
commit;
```

A rollback of a store that the release that clears the cyber-policy holds (dispatch://LINUX-2309) migrated, one that recorded `20261205174728_release_cyber_policy_holds`, runs the way back in the header of `20261205174728_release_cyber_policy_holds.up.sql` ([`docs/rollbacks/20261205174728_release_cyber_policy_holds.md`](20261205174728_release_cyber_policy_holds.md)), the last paragraph of that header, before the line of [`20261205154717_claim_starting_since`](20261205154717_claim_starting_since.md)'s, with every daemon of the database stopped, since it stands above `20261205154717_claim_starting_since` and every migration below: it changes no row and deletes that version's row alone.
