20261206142832_held_output_lines adds `held_output_lines`, and touches none of the six, so the phase entry's block holds over it; [Rolling back the release that gates the daemon's output](#rolling-back-the-release-that-gates-the-daemons-output) leaves the table, its sequence, every held line and its version row in place.

## Rolling back the release that gates the daemon's output

The table keeps the original bytes of each line the output parent has committed but not yet written.
Its `seq bigserial primary key` orders the drain, `held_at timestamptz not null` records the append time, and `line bytea not null` keeps every byte, including a NUL and a final line with no newline.
The child's normal store migration creates the table only after its project hold.
The parent's connection opens lazily, runs no migration and returns a missing table as an error for the output gate to retry.
The parent reserves each line's sequence before inserting it and retains that sequence across retries.
An insert whose reply is lost can already have committed, so each retry uses the same sequence with `ON CONFLICT DO NOTHING` and creates no duplicate row.
Each drain read retires the committed line written last in the statement that reads the next line.
It also retires a pending sequence whose output form was already written, first inserting an empty receipt with `ON CONFLICT DO NOTHING` to wait for an unfinished original insert to end.
The parent keeps both IDs until the retirement succeeds.
A crash after an output write but before the next drain read can repeat that emitted committed line after restart; the next line remains stored until written.

No SQL is needed to roll back this migration.
Leave the table, its sequence, its rows and the `schema_version` row for `20261206142832` in place.
The earlier release names none of them in a read or write, so it boots with them standing and does not drain the held output.
Do not drop the table: that would lose lines the parent already committed.
Do not delete the version row: the next roll forward would try to create a table that still exists.

At the roll forward, the child's normal `Migrate` finds the version recorded and leaves the rows untouched.
The next child's first successful privacy read decides their form: whole after public, identifiers alone after closing or private.
The output parent reads them by `seq` and deletes each only after writing it.
The migration's header gives this same way back.
