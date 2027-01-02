**Outcome:** The eleven tables of the old delivery record leave Dispatch's database, with the functions and triggers that only they needed.

**Why:** Since #21562, no server sends a statement to one of them (INFRA-10519).

**Change:**

- **Three migrations.** The first drops ten tables and the triggers and functions of the record, those of #17696 included. The second drops `delivery_pull_requests`, whose key to `issues` needs a lock on that busy table. An issue or a deploy can still be deleted between the two. The third drops a trigger on `projects` that has nothing left to do.
- **A roll waits for no lock for long.** The first migration takes each lock at once or none. The second waits half a second at most for `issues`, and then takes the other table without a wait. The third waits half a second at most for `projects`. Where another transaction holds a lock, the runner tries again.
- **The steps of the key fill for these tables end.** Their rows in `key_fills` stay and get both times, so the fill can count as done.
- **The live frames of a Legion view lose `seq` and `changed_at`,** which said nothing since #20302. The server still takes a `resume` with a `seq`, because a page of an older release sends one.
- **An install needs the release with #21562 on every server first,** and no server can go back behind that release afterwards. The changelog fragment says so, and how to keep the rows.

**Proven by:** the runs under "Verification".

**Not proven:** @@NOT@@

## Verification

- **The migrations.** @@STORE@@ `TestAnIssueIsDeletedBetweenTheTwoDropsOfTheDeliveryRecord` runs the two files one after the other, and deletes an issue and a deploy between them. `TestNothingInTheSchemaNamesTheDeliveryRecord` reads each table, function, trigger, view and policy of the migrated schema. `TestThisChangesMigrationsTakeNoAccessExclusiveLockOnAHeldRelation` runs each file behind a holder of each relation that it locks.
- **A control.** On a copy of the schema, the delete of an issue after the first file works, and its pull request stays without an issue. With the triggers of `delivery_pull_requests` left in place, the same delete fails: `function delivery_change_log(…) does not exist`. So the first file has to take them, and not the second.
- **Two builds.** @@TWO@@
- **An open page through the release.** @@PAGE@@
- **The other tests.** @@TESTS@@

Checks: `dispatch results --issue INFRA-10519`, at the head `@@HEAD@@`.

## Contract change census

| Contract | Who uses it | What changes for them |
|---|---|---|
| the eleven tables | no server since #21562, and no program of `theorem-labs/agent-infra` (theorem-labs/agent-infra#28124 takes out the last two names there) | gone. A server of a release before #21562 fails without them, so the rollback floor rises to the release that carries #21562. |
| the channel `dispatch_delivery_settings` | nobody listens since #21562 | its trigger goes with the table |
| `seq` and `changed_at` in the snapshot and the delta of a Legion view | `packages/dispatch` (`web/src/api/live-socket.ts`) and `e2e/delivery-live-probe.ts` | gone there too. An older page only sends `seq` back, and the server takes it and does not read it. |
| `HeadRepo` in `pull_request_items.own_inputs` | nobody. The release with #21562 selects it, and no claim uses it | no longer stored. Rows that hold it keep it, and the comparison of two reads leaves it out. |
| `key_fills` | the key fill, and the architect before the release | the rows of these tables have both times |
| the values `deployed-event`, `stored-attribution` and `production-deploys` of the label `step` of `envoy_dispatch_background_*` | the operator. A code search of `theorem-labs` finds none of them | gone. #21562 left all three at zero. |

**Left as it is, on purpose:**

- `delivery_changes_ref` moves to `indexesOfDroppedTables` in `store/retired_indexes.go`, the list for an index whose table a later migration drops: `store.RetireIndexes` then deletes its row in `index_build_declarations`.
- The second migration waits half a second, and not one second as the plan says: the rule for locks allows no more for a busy table.
- `TestAMovedMergeEndsBesideAWriteOfItsIssueAndTheWaiter` still lets its two writes meet only by chance. In one attempt, a third transaction held the lock that comes first. The test's control, which locks the credited issue before the read, then passed in place of ending in a deadlock, so the new form proved less than the old one.
- The plan's optional points stay out: the one value left in `attributionColumns`, `keepRouteDeployPointer` beside `keepDeployPointer`, the place of `githubLabel`, and `refuseHeadWrites` in two more tests.

**Order of the rollout.** Each server of production and staging runs a release that carries #21562. Then this release goes out. The migrations run once, before the new server starts.
