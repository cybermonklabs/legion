# A vacuum keeps the rows that an older snapshot may read

A test that checks what a `VACUUM` left behind cannot expect it to have removed every dead row.
PostgreSQL keeps a dead row while a snapshot in the same database may still read it, and a snapshot reaches back to the oldest transaction that runs anywhere on the server.
The tests of a shard share a server, so a transaction of another test's database is often that old, and an automatic `ANALYZE` in the test's own database takes a snapshot at any time.
Autovacuum turned off on the test's table does not prevent this.

So read the report of a second `VACUUM (VERBOSE)` by both of its counts:

- Dead item identifiers that the second vacuum made by removing dead rows itself say only that a snapshot held those rows during the first one.

- Dead item identifiers beyond those were there before it: the first vacuum removed the rows and skipped the indexes.

`vacuumReport` in `packages/envoy/internal/dispatch/store/baseline_runner_test.go` reads it this way.
