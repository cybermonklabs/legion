## Database receipt qualification

The architect's Envoy reply of 2026-12-29 23:35:08 directs one new SQL row at C's pushed head, alongside that head's affected rows.
Before the first message, the row must record the database server's data directory, the filesystem and device containing it from df/findmnt inside the database container, and SHOW fsync / synchronous_commit.
The row itself must fail for tmpfs or fsync off.
The same witness is required for E's database rows.
No deleted-Job environment search is needed.
The file row stands unless the batch after b409 changes file-record persistence; the reviewer determines that from the diff.
The observed earlier file p99 is 15 ms; SQL p99 is 38 ms but its disk placement remains unqualified.
