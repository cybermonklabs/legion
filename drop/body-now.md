**Outcome:** The eleven tables of the old delivery record leave Dispatch's database, with the functions and triggers that only they needed.

**Why:** Since #21562, no server sends a statement to one of them (INFRA-10519).

**Change:**

- **Two migrations delete the tables with their rows.** The first drops ten tables, and the triggers and functions of the record. The second drops `delivery_pull_requests`, whose key to `issues` needs a lock on that busy table. An issue or a deploy can still be deleted between the two.
- **A roll waits for no lock for long.** The first migration takes each lock at once or none. The second waits half a second at most for `issues`, and then takes the other table without a wait. Where another transaction holds a lock, the runner tries again.
- **The steps of the key fill for these tables end.** Their rows in `key_fills` stay and get both times, so the fill can count as done.
- **The live frames of a Legion view lose `seq` and `changed_at`,** which said nothing since #20302. The server still takes a `resume` with a `seq`, because a page of an older release sends one.
- **An install needs the release with #21562 on every server first,** and no server can go back behind that release afterwards. The changelog fragment says so, and how to keep the rows.

**Proven by:** the runs under "Verification".

**Not proven:** Nothing has run yet beside the release that carries #21562, because it has no tag yet. The two-build tests, the pinned builds of `MODULE.bazel` and the release name in the waiver of the migrations follow when it has one. This pull request stays a draft until then. No run shows how long the two migrations wait on production's tables.

## Verification

- **The migrations.** At `2816bf7de149`, on the build cluster with plain `go test`, the 58 tests of the generated row rules pass and so do 379 tests of migrations, locks, retired indexes and table statements (run `20270102T070115Z-2816bf7de149-34ea`). One test fails there, `TestAWriteWhoseCancelIsLostHoldsNoLockOnceItsConnectionCloses`. It touches none of these tables and fails in the same way with plain `go test` at `817d9cc4b582`, an earlier head of #21562. `TestAnIssueIsDeletedBetweenTheTwoDropsOfTheDeliveryRecord` runs the two files one after the other, and deletes an issue and a deploy between them. `TestNothingInTheSchemaNamesTheDeliveryRecord` reads each table, function, trigger, view and policy of the migrated schema. `TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation` runs each file behind a holder of each relation that it locks.
- **A control.** On a copy of the schema, the delete of an issue after the first file works, and its pull request stays without an issue. With the triggers of `delivery_pull_requests` left in place, the same delete fails: `function delivery_change_log(…) does not exist`. So the first file has to take them, and not the second.
- **Two builds.** Not run yet at this head. `dispatch_twobuild_previous_test` and `dispatch_twobuild_previous_documents_test` need the release that carries #21562 as the older build: an older one fails without the tables, as it must.
- **An open page through the release.** `//packages/dispatch:e2e_cross_build_previous` passes at `4adec67d0a1e`, this change on `main` at `399f783af661` joined with #21562 (run `20270102T081144Z-4adec67d0a1e-0659`). A page of the older build stays open on the Legion view of an issue while this build takes over, and it shows the next change of the issue without a reload. Then the builds change places. It runs again at the final head.
- **The other tests.** At `2816bf7de149`, `go build ./...` passes, and so does `go vet` of all of Dispatch with no tag and with the tags `testhooks`, `twobuild` and `testhooks multiprocess`. At `4adec67d0a1e`, the type checks of `packages/contracts` and `packages/dispatch` pass, and so do the 9 tests of `live.test.ts` and the 252 tests of the four web test files that this change edits (run `20270102T081141Z-4adec67d0a1e-5b7e`). In the same tree, the Go tests of `store`, `storetest`, `delivery`, `mergebotstore`, `refs` and the other packages that this change touches ran with plain `go test`: 4,559 pass and 3 fail (run `20270102T081141Z-4adec67d0a1e-b256`). The three are the cancel test named above, `TestTheCIIntakeWritesALineForEachAnswerToItsDurable`, which needs DuckDB, and `TestAProcessCountsCatalogueDeferredFunctionsAndKeepsBothFactsInEvidence`, which needs PostgreSQL 18.7. That run had neither.

Checks: `dispatch results --issue INFRA-10519`, at the head `c254a5cf7d0c994dd14a0b5939f013bd52774511`.

## Contract change census

| Contract | Who uses it | What changes for them |
|---|---|---|
| the eleven tables | no server since #21562, and no program of `theorem-labs/agent-infra` (theorem-labs/agent-infra#28124 takes out the last two names there) | gone. A server of a release before #21562 fails without them, so the rollback floor rises to the release that carries #21562. |
| the channel `dispatch_delivery_settings` | nobody listens since #21562 | its trigger goes with the table |
| `seq` and `changed_at` in the snapshot and the delta of a Legion view | `packages/dispatch` (`web/src/api/live-socket.ts`) and `e2e/delivery-live-probe.ts` | gone there too. An older page only sends `seq` back, and the server takes it and does not read it. |
| `key_fills` | the key fill, and the architect before the release | the rows of these tables have both times |
| the values `deployed-event` and `stored-attribution` of the label `step` of `envoy_dispatch_background_*` | the operator. A code search of `theorem-labs` finds neither value | gone. #21562 left both at zero. |

**Left as it is, on purpose:**

- `delivery_changes_ref` moves to `indexesOfDroppedTables` in `store/retired_indexes.go`, the list for an index whose table a later migration drops: `store.RetireIndexes` then deletes its row in `index_build_declarations`.
- The second migration waits half a second, and not one second as the plan says: the rule for locks allows no more for a busy table.
- `TestAMovedMergeEndsBesideAWriteOfItsIssueAndTheWaiter` still lets its two writes meet only by chance. In one attempt, a third transaction held the lock that comes first. The test's control, which locks the credited issue before the read, then passed in place of ending in a deadlock, so the new form proved less than the old one.
- The plan's optional points stay out: the one value left in `attributionColumns`, `keepRouteDeployPointer` beside `keepDeployPointer`, the place of `githubLabel`, and `refuseHeadWrites` in two more tests.

**Order of the rollout.** Each server of production and staging runs a release that carries #21562. Then this release goes out. The migrations run once, before the new server starts.
