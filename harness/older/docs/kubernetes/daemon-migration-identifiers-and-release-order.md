# Daemon migration identifiers and release order

A migration's version is the leading digits of its file name (`internal/store/migrations`).
The numbered migrations are the sequence the daemon grew up with, 1 to the number its series closed at (`0067_phase_assignment.up.sql`, recorded once in `migrationid`), each taken once;
every migration added since takes the UTC moment its author created it, 14 digits `YYYYMMDDHHMMSS`, so two branches open at the same time cannot both claim one version.
A timestamp sorts after every number, so a fresh database applies the numbered migrations in their old order and the timestamped ones in the order they were written.

`schemaVersion` is the highest version applied, not proof that every version below it is applied:
`Migrate` applies every version `schema_version` lacks, in version order, so a migration that merges below one a database already has still runs there, once.
A deployed database applies new migrations after the migrations it already ran.
The pull-request check requires each new daemon migration to sort above the highest version in the comparison base, so a fresh database applies them in the same order.
If the base gains a stamp above a branch's stamp before the branch merges, read the UTC clock again with `date -u +%Y%m%d%H%M%S` and rename the branch's migration to a stamp above the base's highest version.
A migration that needs another migration's effect is written after that one has merged.

The release that reads the version cast to `bigint` goes out before any release that carries a timestamped migration:
the release before it reads `max(version)` uncast, so a deployment that skips it costs the daemon it replaces one failed state read on each connection that prepared the uncast read, which pgx then drops.

A daemon of a release before migration `0058_catch_up_cursor` that runs on a database a later release has migrated applies Dispatch's events without moving any issue's catch-up cursor (`issues.caught_up_seq`).
Before a later release starts on that database again, every cursor has to be null, or its boot catch-up replays the events the earlier daemon already applied;
the way back of `0058_catch_up_cursor`, the last paragraph of its header, sets them so, and a catch-up from a null cursor replays nothing and sets the cursor to the issue's latest event on Dispatch (the header says why).
