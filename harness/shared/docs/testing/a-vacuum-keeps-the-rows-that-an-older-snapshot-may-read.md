# A vacuum keeps the rows that an older snapshot may read

A test that checks what a `VACUUM` left behind cannot expect one run to have removed every dead row.
PostgreSQL keeps a dead row while a snapshot in the same database may still read it, and a snapshot reaches back to the oldest transaction that runs anywhere on the server.
The tests of a shard share a server, so a transaction of another test's database is often that old, and an automatic `ANALYZE` in the test's own database takes a snapshot at any time.
Autovacuum turned off on the test's table does not prevent this.

So such a test asks for no dead rows in one of a few tries, each on a new database.
A snapshot that held the rows by chance costs another try, and a vacuum that does not do its work fails each of them.

Such a test makes its table as `stampedTable` in `packages/envoy/internal/dispatch/store/baseline_runner_test.go` does: autovacuum is off, each dead row comes from one change of a B-tree-indexed value, and the changed rows lie on fewer than 2 % of the table's pages.
An autovacuum could remove the rows before the count, and a HOT update leaves no identifier to count.
From 2 % of the pages on, a plain `VACUUM` also cleans the indexes, so the test would pass without the `INDEX_CLEANUP` that it checks.
A case without the vacuum wants every dead row counted, and so shows that the table is right.

It counts the dead rows by a second `VACUUM (VERBOSE)`, as the sum of three figures of its report, since each can be 0 while another is not:

- `dead item identifiers`: rows that this vacuum removed itself, or that were removed before without their index entries.

- `are dead but not yet removable`: rows that a snapshot, or a transaction that has written, still holds.

- `tuples missed: … dead`: rows on a page that another session, such as the checkpointer, had pinned.
  The report leaves this line out when there are none.

`deadRowsOf` in the same file counts this way.
