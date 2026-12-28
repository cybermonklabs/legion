**Outcome:** a correct change to the server no longer has to edit a hand-written list in a test, such as one row for each new constraint, route, event type or client method.

**Why:** the owner was asked about 24 more checks that only read our own code or compare lists, and [answered "Delete all 24"](dispatch://INFRA-6722/ask/84dc49cc-2004-42b0-b063-952d85c0a10a). None of them is known to have stopped a fault that would have harmed anybody (INFRA-7178).

**Change:**
- **18 tests go whole,** with the files and helpers that only they read. Ten read only our own text or lists. Six read a migrated database, and two call our code, but each of the eight compares what it finds with a list or a rule of ours.
- **Seven tests lose only their list or their reading of our code.** Every case of theirs that runs the product stays, some under a new name.
- **`required-cases-check.sh` goes.** The ten `api` targets that it served start the check for skipped database tests themselves.
- **`packages/envoy/AGENTS.md` asks a reviewer three more questions:** about a number taken from the sequence of `events`, about a child or partition of `events` or a change of how its sequence counts, and about a write route outside the route table.
- **The server behaves as before.** Its code loses three lists, one field and the method `Token.Name`, which only deleted tests and rules read. The rest is comments.
- **`eventidtest.Analyze` goes,** with its rules on event numbers. `Walk` stays for the guard on projections. 80 cases that test how it walks SQL moved to it, with the same SQL. A new case holds the text and the offset that `Walk` gives for a statement, which a deleted test held.
- **The 53 lists of allowed sleeps (`go_sleeps.txt`) go.** Nothing reads them since #15219 switched the rule off.
- **What named a code rule in the server goes,** left out of #15053 to keep that one small: comments in 71 files that are no tests, among them 77 `//envoyboundary:allow` lines, and three packages that only the rules read (`contracts/topicprefix` with its part of the generator, `graphcensus/projected` and `graphstore/writers`). No statement of the server changes there.
- **Leftovers of the deleted code rules go:** the Bazel macros `step_test` and `tool_step_test`, which nothing calls, `pmdoc/schema/editor-node-names.json`, which only its generator still read, and 75 lines on the lock-wait rule in `cmd/dispatch/doc.go`.
- **One guard comes back in a better place:** `storetest.HoldCheckRows` fails where a test gives it no rows.

**Proven by:**
- **`ci`** at this head, once it is green.
- **All 463 `small` tests of the packages that this change edits,** on the build cluster, at an earlier merge of this branch with `main` 02bf4f59.
- **The 268 larger tests that this change reaches,** on the build cluster, at the earlier head `5d299746`. 260 pass in three groups. Seven more ran out of their time there, beside about 90 others on one machine, and pass alone.
- **One of the 268 is red, and `main` is the cause:** `//bazel/go:check_go_work_sum`. #15265 left twelve lines over in two `go.sum` files. #15359 deletes them, and with them gone the test passes on this change too.
- **Since `5d299746`:** the reviewer's corrections (event numbers, the lock-wait text, one unused file of `pmdoc`), for which the generator's three tests and `nogo_patches_test` pass; and `main` e3b8a761 with #15053's head.
- With a planted fault, each of these fails: the checks of real grants (`natsgrant`), the byte counter's inventory test, the test of the 15 sentences, `HoldCheckRows`, the offset that `Walk` gives, and the lexer's four Unicode cases.
- The old and the new `Walk` give the same answer for all 1,055 migration files that `main` had at `110e9862`.

<details><summary>The runs</summary>

- The three groups: `20261228T153427Z-971406c3570d-c2ed` (92 of 96), `20261228T153429Z-971406c3570d-11ab` (84 of 85), `20261228T153435Z-971406c3570d-f9c6` (84 of 87).
- Alone: `20261228T155430Z-971406c3570d-8cd0` (two of `docs`), `20261228T160320Z-971406c3570d-5bc3` (one of `api`, two of `store`, one of `telemetry`), `20261228T162412Z-971406c3570d-72e1` (`api_test_shard_6`).
- `check_go_work_sum` with the repair: `20261228T155623Z-53226a0070c1-94e9`.
- The corrections: `20261228T160541Z-f309e7ce6d64-0fc5`. The 463 small tests: `20261228T163131Z-f309e7ce6d64-17cb`.

</details>

**Not proven:**
- **What we lose is not measured.** Two kinds of mistake give no error now: an open page that misses an update, and a write that runs twice. The new questions for reviewers are about these.
- **One demand on the product gets weaker.** `api/no_reach_test.go` asked that each read answers below 400, except 49 listed ones. Now it asks that at least 82 percent of the reads answer a row, and names those that do not. That is at least 243 of 296 reads; 247 answer in the run on the build cluster. One read whose sample data breaks can go unseen.
- **A new standard package passes unseen:** if `pmdoc` newly reaches a package of Go's standard library that nobody counts, no test says so any more.
- **One test has a shorter limit:** `TestTheCheckRowsAgreeWithTheirGoCode` runs in `store_test` with the usual 60 seconds, where the test that it replaces had a row with 1,800. It took 17 seconds in a crowded group on the build cluster.

**This is the third of three pull requests** that delete our own rules and list tests. #15219 is on `main`; this one is stacked on #15053 and merges after it. Until then GitHub shows the changes of both: `git diff 5d74ab89 f5d1bcc3` shows this one alone, 250 files.

## Whole tests that go

| Test | What it compared |
| --- | --- |
| `TestEveryCheckConstraintHasAKind`, `TestEveryEnumerationCheckMatchesItsGoSet` | the database's constraints with a list of 357 |
| `TestEverySQLObjectThatReadsVersionTextIsAnAccessorFunctionOrPinned` | the text of database functions with copies |
| `TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault`, `TestOnlyTheEventsIDDefaultDrawsFromItsSequence` | the text of migrations and the catalog with a rule |
| `TestEveryTriggerThatTakesThePriorityMembersLockExclusiveHasAFlagTwin` | the names of triggers |
| `TestNoMigrationDeletesANodeOrATuple` | the text of migrations with a rule |
| `TestEveryEventTypeIsSortedForTheKeywordFill` | event types with a list |
| `TestEveryWriteToolNamesItsRoutes` | the table of write tools with a copy |
| `TestEditorNodeAndMarkNamesMatchTheGoLists`, `TestEveryCoreNodeAndMarkAttributeTheEditorDeclaresIsTyped` | the editor's names with the server's lists |
| `TestTheReferencePageListsEveryColumn`, `TestTheReferencePageCheckFindsAColumnThePageLacks` | the columns of the event store with a page |
| `TestNoReaderBypassesTheSettingsTable`, `TestTheGuardSeparatesTestSupportFromItsProductionImporters` | our code with a rule on reading settings |
| `TestOnlyStartupDeliveryBuildsOrWiresTheCIRepairStep` | our code with one file name |
| `TestThePackageHandsOutNoRawHandle` | the public names of `envoybus` with a list |
| `TestCountedStdClosureCrossesExcludedPackages` | a list of left-out packages that goes here |

## Tests that lose only a part

| Test | What goes | What stays |
| --- | --- | --- |
| `TestEveryPredicateCheckAgreesWithItsGoCode`, now `TestTheCheckRowsAgreeWithTheirGoCode` | the list of constraints | all 20 sets of sample rows, written to the database |
| `TestEveryContentAlphabetIsListed`, now `TestEachBlockAdmitsItsContentAlphabet` | the demand that each type has a row | the table and each call of `AdmitsChild` |
| `TestEachRuleOfWhatARewriteKeepsHasItsOwnSentence`, now `TestEachRuleARewriteKeepsHasItsOwnSentenceAndAnUnknownRuleHasNone` | the reading of `preserve.go` | the sentence of each of the 15 rules, read from the kinds of text, and the unknown rule |
| `TestAKeyedWriteNeverRunsUnkeyed` of `routes`, now `TestTheGitHubProxyRefusesAWrite` | the list of seven write routes | the request to the proxy |
| `TestDispatchMintsOnlyItsTokenSet` | the list of client methods | each case that checks a token |
| `TestEarlyFamilyExports` | the list of functions that build a grant | each check of a real grant |
| `TestSourceInventoryRefusesExecutableDeclarationsOnlyExemptions`, now `TestSourceInventoryFindsFunctionBodies` | the left-out packages | its inputs |

`api/text_read_inventory_test.go` and `pmdoc/counted_std_test.go` lose their lists of exemptions; the measured counts stay.

## What stays, though it was on the first list

`architecture-check`, `internal/measurebounds/census`, `TestNoReaderRegistersGoldmarksTableASTTransformer`, and `eventidtest` with `api/projection_sql_guard_test.go`. [The brief](dispatch://INFRA-7178/comment/b12a1187-2d7e-45b2-8073-cda1219c9bf5) says why.

**36 lists in the server's code have no reader any more.** [INFRA-7308 deletes them](dispatch://INFRA-7308/comment/77016692-a476-4504-ad96-add6c2648cb9), since that would add eleven packages here.

Checks: `dispatch results --issue INFRA-7178`, check `c-no-list-tests`

