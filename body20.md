**Outcome:** An import of an unchanged repository no longer deletes and rewrites a project's components, and a component's own row now says when it was made and changed.

**Why:** Three pieces of Dispatch's database outlived their use (INFRA-10507). `component_facts` held the times of a component beside its row, because each import deleted every component and added it again. `architecture_sources.enabled` was true on every row, and nothing could turn it off. No project has a spec source: nothing reads the saved ones.

**Change:**
- **Components:** `components` has three more columns, `made_at`, `changed_at` and `digest`. An import changes the row of a component, deletes only a component that left the repository, and changes or deletes only the dependencies that differ.
- **Two builds at a time:** triggers carry each change of the three values between `components` and `component_facts` in both directions, so a server of an earlier release can go on importing. A component that it deletes and adds again keeps its times.
- **Architecture sources:** nothing reads, writes or returns `enabled`, in the program or in the database's functions and triggers. Every source of a project is imported. The column stays, with its default `true`, for the servers of earlier releases.
- **Spec sources:** the routes under `/api/v1` and `/api/v2`, the command `dispatch spec-source` and the `dispatch config` setting `spec-sources/<owner>/<repo>` are gone. The command says that no project has a spec source, and names `dispatch architecture-source`.

No table and no column is dropped here.

**Proven by:** `TestComponentTimesMoveBetweenTheBuildsThatImportAndRemoveThem` in `packages/envoy/cmd/dispatch/twobuild_component_times_test.go`. It runs real servers on one PostgreSQL database: this build beside v102.3.0, and this build beside the rollback floor, v102.0.0. The older server serves while the three migrations run. Then both servers import and remove components in turn, and each must read the times that the other one wrote. An import of an unchanged repository moves no time.

The ended routes were asked on running servers: all six answer `410`, beside v102.0.0 and beside v105.0.0, and the real `dispatch spec-source` of both builds was run against servers of both builds (run `20270102T072357Z-dc6a75eae9c6-be9d`).

**Not proven:** The large run at `0c94ccfd6352` is not green. "Verification" names each target that failed, its cause as far as it is known, and what decides it. Why `caller_reads_3_test` did not reach its own token issuer is not proven: most likely the run was too slow.

## Contract change census

| Contract | Producers and readers | What each needs |
| --- | --- | --- |
| `components.made_at`, `changed_at`, `digest` (new) | Written by the importer. Read by the component nodes of `refs/graph.go`. | Migrations `20270101181959` and `20270101182001` add the columns and copy the values. |
| `component_facts` | An earlier release writes it in its importer and its source removal, and reads it in the component nodes of `refs`. This release names it in no statement. | Nothing: four triggers keep it equal to `components` while an earlier release can run. The table goes in a later release. |
| `architecture_sources.enabled` | An earlier release writes `true` and filters its imports, its marks and its claims by it. This release does none of these. | Nothing: the column stays, with its default `true`. |
| `enabled` in the function `architecture_source_settings_saved()` and the trigger `architecture_source_legacy_push` | The database runs both for the saves and the push marks of an earlier release, and the function also for the saves of this one. | Migration `20270102031000` writes both again without `enabled`. The column is true on every row, so both act as before. |
| `enabled` in the answers of the architecture-source routes | Typed by `ArchitectureSourceSchema`. No command and no page shows it. The client's own check of a saved source does not ask for it. | Nothing. |
| `enabled` in `settings.architecture_source.updated` | New events leave it out, and stored events keep it. | `ArchitectureSourceUpdatedEventPayloadSchema` now has it as optional. |
| The six `spec-sources` routes | `dispatch spec-source` and `dispatch config` were the callers. No page calls them. | An installed older client gets `410 API_V1_ENDED` or `410 API_ROUTE_ENDED`. |
| `dispatch spec-source`, and the setting `spec-sources/<owner>/<repo>` | Agents, through the Oh My Pi, Claude Code and Codex plugins. | The command exits 2 and prints the `dispatch architecture-source` call. The setting answers `Unknown setting`. |
| `settings.spec_source.updated` | No code appends it now. The event log holds the old ones. | Its type, schema and display text stay. |

Searches, at this head:
- `git grep -i` for `component_facts`, `spec_sources`, `spec-sources`, `SpecSource` and `spec-source` over the whole repository. What is left is the class lists and tests of the two tables that stay, merged migrations, the records of retired routes and of older file moves, the stored event, changelog entries, and a script of the skill scenarios with a name of its own, `fetch-spec-sources`.
- GitHub code search for `component_facts`, `spec_sources`, `spec-sources` and `architecture_sources` in the `theorem-labs` organization. It found no program that reads them from Dispatch.

Order of the rollout: none is needed. Servers of this release and of the one before can run at the same time, and a rollback is an image rollback.

## Verification

Each run is on the build cluster at a pushed commit.

| What ran | Head | Result |
| --- | --- | --- |
| `bazel test //:gazelle_test //packages/envoy:go_vet_linux` | `7359e4be59ae` | passed, run `20270102T045743Z-7359e4be59ae-9f4e` |
| The generators of the contracts, the OpenAPI document, the store's SQL functions and the command surface. The TypeScript tests, type checks and Biome. `go vet` without a tag and with `testhooks`, `twobuild` and `multiprocess` | `7359e4be59ae` | no generated file differs, and the rest passed, run `20270102T045100Z-7359e4be59ae-06af` |
| The two-build test and the older-schema test, beside v102.3.0 and v102.0.0 | `7359e4be59ae` | 4 of 4 targets passed, run `20270102T050339Z-7359e4be59ae-f015` |
| The split tests that the change reaches, 123 targets | `7359e4be59ae` | 310 of 311 passed, run `20270102T054427Z-7359e4be59ae-5ba4`. `TestAWorkerAloneDoesTheWorkOfEachLoop` failed, because this change's seed of that test left out `answered_at`. Commit `a4f3a63929e3` adds it |
| The split tests of the changed packages after the merge of `main` `6b8ce1623e3a`, 24 targets | `46b9c59fe0fd` | 139 of 139 passed, run `20270102T062954Z-46b9c59fe0fd-03af` |
| The worker test with that fix, all 16 shards | `c2f3ef3b522c`, the tree of `a4f3a63929e3` | passed, run `20270102T061845Z-c2f3ef3b522c-a8ca` |
| All of these split tests again, with the web, client and contract tests of files that `main` changed too, `go_vet_linux` and Gazelle: 137 targets | `0c94ccfd6352` | 346 of 359 tests passed, 13 failed, run `20270102T065154Z-0c94ccfd6352-146b`. The table below names them |

The 13 targets that failed at `0c94ccfd6352`, under `//packages/envoy`. The tests that passed in both this run and the one at `7359e4be59ae` took 1.3 times as long here (median of 248 targets). "Runs in `ci`" means that the pull request's run at `7359e4be59ae` ran the target, and it passed there.

| Target | What failed | Decided by |
| --- | --- | --- |
| `sight_walk_7_test`, `sight_walk_9_test`, `open_head_states_test`, `delivery_test_shard_12`, `store_generated_sql_test` | ran out of time, no wrong value | runs in `ci` |
| `caller_reads_3_test` | one request was answered `503 OIDC_ISSUER_UNAVAILABLE` in place of `401`: the server did not reach the test's own token issuer | runs in `ci` |
| `issues_test_shard_1`, `rest_test_shard_1`, `rest_test_shard_2`, `dispatch_test_shard_11` | ran out of time, no wrong value | the second run |
| `issues_test_shard_2` | 76 tests ran out of time. `TestMilestoneTasksAreExclusiveAndMustBeInThePlan` was answered `428`: it deletes a block under `/api/v2` without the token of a read. That is `main`'s own fault, which #22652 repairs in this test | the second run, but for that test |
| `access_test_shard_2` | ran out of time. It hangs on `main` since #22322, and #22583 repairs it | the second run |
| `store_test_shard_8` | every test passed, but `TestTheReleaseBeforeWritesAfterEachFileOfTheStamps` took 67.6 s and its cap is 60 s. It applies 370 migrations one by one, and 3 of them are this change's | the second run |

The second run is at `a1432ef19382`, which is `0c94ccfd6352` merged with `main` `5e742942fc2b`, where #22583 and other repairs of tests are. It holds the seven targets that `ci` does not run on a pull request. Six of them passed. In `issues_test_shard_2` only `TestMilestoneTasksAreExclusiveAndMustBeInThePlan` failed, with the same `428`, because that `main` is older than #22652 (run `20270102T073212Z-a1432ef19382-8eb4`).

`ci` does not run `dispatch_multiprocess_test`, which holds the worker test, on a pull request. Its result here is the cluster run's: `bazel test //packages/envoy/cmd/dispatch:dispatch_multiprocess_test`.

The two-build test is `bazel test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test //packages/envoy/cmd/dispatch:dispatch_twobuild_same_test //packages/envoy/cmd/dispatch:dispatch_previous_schema_test //packages/envoy/internal/githubtest:githubtest_test`, with v102.3.0 as the previous release.

Checks: `dispatch results --issue INFRA-10507`, at `0c94ccfd6352eb10d68046882a5d3404baa8cdce`
