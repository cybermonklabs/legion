# A vacuum keeps the rows that an older snapshot may read

A test that checks what a `VACUUM` left behind cannot expect one run to have removed every dead row.
PostgreSQL keeps a dead row while a snapshot in the same database may still read it, and a snapshot reaches back to the oldest transaction that runs anywhere on the server.
The tests of a shard share a server, so a transaction of another test's database is often that old, and an automatic `ANALYZE` in the test's own database takes a snapshot at any time.
Autovacuum turned off on the test's table does not prevent this.

So such a test asks for no dead rows in one of a few tries, each on a new database.
A snapshot that held the rows by chance costs another try, and a vacuum that does not do its work fails each of them.
This holds only for dead rows whose removal leaves an identifier: the table has an index, and the rows were deleted or an indexed column of theirs was updated.
A vacuum removes any other dead row without one, and the sum below is then 0 although no vacuum ran before.
So such a test also has a case without the vacuum, which wants every dead row counted.

It counts the dead rows by a second `VACUUM (VERBOSE)`, as the sum of three figures of its report, since each can be 0 while another is not:

- `dead item identifiers`: rows that this vacuum removed itself, or that were removed before without their index entries.

- `are dead but not yet removable`: rows that a snapshot, or a transaction that has written, still holds.

- `tuples missed: … dead`: rows on a page that another session, such as the checkpointer, had pinned.
  The report leaves this line out when there are none.

`deadRowsOf` in `packages/envoy/internal/dispatch/store/baseline_runner_test.go` counts this way.
