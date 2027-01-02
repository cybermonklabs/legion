**Outcome:** Dispatch gets a unique index that keeps each `write_id` of a status write on one event, so the next release can stop writing the table that does this today.

**Why:** `event_write_ids` holds a second copy of each id only to refuse a repeat (INFRA-10507). In production `events` has 7.5 million rows and 18.3 GB, so a background job builds the index after the deploy. Code that relies on the index has to ship one release later.

**Change:**
- A migration declares the unique index `events_write_id` on `events`. Its key is the lower case of `payload->>'write_id'`, where an event has one.
- On a database above 64 MiB, the job `owed index build` builds it while the release serves. It holds back no read and no write.
- A repeated id still gets `409 WRITE_ID_TAKEN`. `event_write_ids` is still written, and it refuses a repeat until the index is valid.

**Proven by:**
- `TestAMarkedStatusWriteWhoseUUIDAnEventCarriesIsRefusedAndWritesNoEvent` has a new case: with no row in `event_write_ids`, the index alone refuses the id, in lower and in upper case. Without the migration it fails: the repeated id answers `200` in place of `409` (`issue_status_write_test.go:469`, cluster run `legion-rt-zpsd7` at `f5f8d7947a19`, which is `f79b90c483ec` without the two migration files). Its other four cases pass there, because `event_write_ids` still refuses the id.
- `TestTwoMarkedStatusWritesOfOneUUIDAtOnceLeaveItOnOneEvent` now runs with the index from the migration, and with the index dropped, as on a database that still owes it.
- No row in production blocks the build: on 2 January 2027 at 03:19Z, 547 events of the types `issue.created`, `issue.updated` and `issue.closed` carried a `write_id`, with 547 different ids. Only the payload of these events has the field (`git grep -n 'json:"write_id' -- packages/envoy/internal/dispatch/model`).

**Not proven:** how long the build takes in production. After the deploy, `select indisvalid from pg_index where indexrelid = to_regclass('public.events_write_id')` tells when it is done.

## Verification

**With the index:** the cluster run `legion-rt-jz9pl` at `f79b90c483ec` passed 67 of 67 tests: `issuestate_test`, `store_test` with its 30 shards, the store's tests of migration files, down files and generated SQL, `squawk_migrations` and `changelog_fragments_test`. The CI job ["Larger package tests / ci"](https://github.com/cybermonklabs/legion/actions/runs/53244129246/job/164886014260) passed `issuestate_test` and `store_test` at the same head.

**At the last head:** the cluster run `legion-rt-x2x4h` at `2c3dc22cf917` passed the targets of `issuestate`, with `issuestate_test` in its two shards. After `f79b90c483ec` came a merge of `main` and two commits. They take two false sentences out of comments of the migration files, correct the line of `event_write_ids` in `table_statements.txt`, and let the two tests build the index from the migration's own file, so that they also pass where a run drops it from each test database.

Checks: this pull request, at `2c3dc22cf917e8677ad1c99f0d60f968f9802305`, records no check of its own. `dispatch results --issue INFRA-10507` holds the issue's checks, which the later pull request of the task `unused-writes` proves.
