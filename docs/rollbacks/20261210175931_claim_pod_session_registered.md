20261210175931_claim_pod_session_registered adds the nullable column `claims.agent_secrets_registered_incarnation` with no default and no backfill, recording the process incarnation whose pod-session registration the secrets broker last took; it touches none of the six columns that the phase entry's block drops, so that block holds over it, and a rollback past it runs [Rolling back the release that records each claim's taken pod-session registration](#rolling-back-the-release-that-records-each-claims-taken-pod-session-registration).

## Rolling back the release that records each claim's taken pod-session registration

This release's migration `20261210175931_claim_pod_session_registered.up.sql` adds `claims.agent_secrets_registered_incarnation`, a nullable `text` column with no default and no backfill.
It holds `supervise.Claim.PodSessionRegistered`, the process incarnation whose pod-session registration the secrets broker last took for the claim, kept independently of enrollment so a restarted daemon can pace ordinary rewrites while still writing a new or unrecorded incarnation's binding write inline.
Every row the migration finds holds `NULL`, so on the first boot after the migration each claim counts by its process state and ready age (`supervise.BindingWrite`) until its first taken write under the new daemon records its incarnation.

An earlier release names each column of `claims` it reads and writes (`claimSelect` and `upsertClaim`), so it neither reads nor writes `agent_secrets_registered_incarnation`: rows it inserts hold `NULL`, and rows it updates leave whatever value the column last held.
If an earlier release runs without the way back below and launches a newer incarnation, any stale value names an older incarnation, which only makes the next write after a roll-forward a binding write.

To leave the store as it stood before this migration during a rollback to an earlier release, stop every daemon using this database and run the way back below with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`, after the way back of any newer recorded migration that the target release does not hold and before older releases' ways back.
It is one transaction, touches only `claims.agent_secrets_registered_incarnation` and this migration's `schema_version` row, and runs again with no error.

```sql
begin;
alter table claims drop column if exists agent_secrets_registered_incarnation;
delete from schema_version where version = 20261210175931;
commit;
```

The header of `20261210175931_claim_pod_session_registered.up.sql` carries this same block.

Dropping the column and deleting the version row lets a roll-forward apply the migration again and restore the nullable column with `NULL` on every existing claim.
What the drop costs is the stored registration markers: after the roll-forward, each claim counts by its process state and ready age until its next taken registration records its incarnation.
