**Outcome:** An import now updates each component's row in place, instead of deleting it and adding it again, so the row itself says when the component was made and last changed.

**Why:** Three pieces of Dispatch's database outlived their use (INFRA-10507). `component_facts` held the times of a component beside its row, because each import deleted every component and added it again. `architecture_sources.enabled` was true on every row, and nothing could turn it off. No project has a spec source: nothing reads the saved ones.

**Change:**
- **Components:** `components` has three more columns, `made_at`, `changed_at` and `digest`. An import changes the row of a component, deletes only a component that left the repository, and changes or deletes only the dependencies that differ.
- **Two builds at a time:** triggers carry each change of the three values between `components` and `component_facts` in both directions, so a server of an earlier release can go on importing. A component that it deletes and adds again keeps its times.
- **Architecture sources:** nothing reads, writes or returns `enabled`, in the program or in the database's functions and triggers. Every source of a project is imported. The column stays, with its default `true`, for the servers of earlier releases.
- **Spec sources:** the routes under `/api/v1` and `/api/v2`, the command `dispatch spec-source` and the `dispatch config` setting `spec-sources/<owner>/<repo>` are gone. The command says that no project has a spec source, and names `dispatch architecture-source`.

No table and no column is dropped here.

**Proven by:** `TestComponentTimesMoveBetweenTheBuildsThatImportAndRemoveThem` in `packages/envoy/cmd/dispatch/twobuild_component_times_test.go`. It runs real servers on one PostgreSQL database: this build beside v106.0.1, and this build beside the rollback floor, v102.0.0. The older server serves while the three migrations run. Then both servers import and remove components in turn, and each must read the times that the other one wrote. An import of an unchanged repository moves no time.

The ended routes were asked on running servers: all six answer `410`, beside v102.0.0 and beside v105.0.0, and the real `dispatch spec-source` of both builds was run against servers of both builds (run `20270102T072357Z-dc6a75eae9c6-be9d`).

**Not proven:** The wider set below ran at `0c94ccfd6352`, before the last merge of `main`, and not again at this head.

## Contract change census

| Contract | Producers and readers | What each needs |
| --- | --- | --- |
| `components.made_at`, `changed_at`, `digest` (new) | Written by the importer. Read by the component nodes of `refs/graph.go`. | Migrations `20270101181959` and `20270101182001` add the columns and copy the values. |
| `component_facts` | An earlier release writes it in its importer and its source removal, and reads it in the component nodes of `refs`. This release names it in no statement. | Nothing: four triggers keep it equal to `components` while an earlier release can run. The table goes in a later release. |
| `architecture_sources.enabled` | An earlier release writes `true` and filters its imports, its marks and its claims by it. This release does none of these. | Nothing: the column stays, with its default `true`. |
| `enabled` in the function `architecture_source_settings_saved()` and the trigger `architecture_source_legacy_push` | The database runs both for the saves and the push marks of an earlier release, and the function also for the saves of this one. | Migration `20270102031000` writes both again without `enabled`. The column is true on every row, so both act as before. |
| `enabled` in the answers of the architecture-source routes | Typed by `ArchitectureSourceSchema`. `dispatch config get architecture-sources` and `dispatch config list` print the server's rows as they are, so they showed it, and still do against an older server. No page shows it. The client's own check of a saved source does not ask for it. | Nothing. |
| `enabled` in `settings.architecture_source.updated` | New events leave it out, and stored events keep it. | `ArchitectureSourceUpdatedEventPayloadSchema` now has it as optional. |
| The six `spec-sources` routes | `dispatch spec-source` and `dispatch config` were the callers. No page calls them. | An installed older client gets `410 API_V1_ENDED` or `410 API_ROUTE_ENDED`. |
| `dispatch spec-source`, and the setting `spec-sources/<owner>/<repo>` | Agents, through the Oh My Pi, Claude Code and Codex plugins. | The command exits 2 and prints the `dispatch architecture-source` call. The setting answers `Unknown setting`. |
| `settings.spec_source.updated` | No code appends it now. The event log holds the old ones. | Its type, schema and display text stay. |

Searches, at this head:
- `git grep -i` for `component_facts`, `spec_sources`, `spec-sources`, `SpecSource` and `spec-source` over the whole repository. What is left is the class lists and tests of the two tables that stay, merged migrations, the records of retired routes and of older file moves, the stored event, changelog entries, and a script of the skill scenarios with a name of its own, `fetch-spec-sources`.
- GitHub code search for `component_facts`, `spec_sources`, `spec-sources` and `architecture_sources` in the `theorem-labs` organization. It found no program that reads them from Dispatch.

Order of the rollout: none is needed. Servers of this release and of the one before can run at the same time, and a rollback is an image rollback.

## Verification

Each run is on the build cluster at a pushed commit. The head is `1fbad249024749ad075fe91aec50e690400b1666`.

| What ran | Head | Result |
| --- | --- | --- |
| The tests of the packages that the change touches, `go_vet_linux` and Gazelle: 70 targets | `9f09d47a2d30`: the head differs in one line of `table_statements.txt`, the lock of one down file and a comment of a test that is gone | 300 of 301 tests passed, run `20270102T093242Z-9f09d47a2d30-5507`. In `store_test_shard_8` every test passed, but `TestTheReleaseBeforeWritesAfterEachFileOfTheStamps` took 85 s and its cap is 60 s: it applies 370 migrations one by one, 3 of them this change's |
| The store tests, among them each down file and the test that reads `table_statements.txt` | `1fbad2490247` | 52 of 52 passed, run `20270102T101214Z-1fbad2490247-1c63`. `store_test_shard_8` is among them |
| The two-build test and the older-schema test, beside v106.0.1 and v102.0.0 | `1fbad2490247` | 4 of 4 targets passed, run `20270102T102552Z-1fbad2490247-b118` |
| The test of the stored event payloads, with `repo` lost from a stored architecture source | `96215151509b`, a control | failed, as it must: run `20270102T105615Z-96215151509b-cf87` reports the lost member `source` in each of the three recordings |
| The tests of the request limits, `api/tests/requests`, where this change edits four test files | `1fbad2490247` | 4 of 4 targets passed, run `20270102T110554Z-1fbad2490247-38a9` |
| The wider set, 137 targets with the command, delivery, web and client tests | `0c94ccfd6352`, the head before | 346 of 359 tests passed, run `20270102T065154Z-0c94ccfd6352-146b`. Of the 13 that failed, `ci` passed five there. Six passed on a newer `main` (run `20270102T073212Z-a1432ef19382-8eb4`). The last two are `issues_test_shard_2`, by a fault of `main` that #22652 repairs, and `open_head_states_test`, which #22879 splits. Both are in this head |
| The generators, type checks, Biome, and `go vet` with each tag | `7359e4be59ae` | passed, run `20270102T045100Z-7359e4be59ae-06af` |

The last merge of `main` changed no line of this change: its `git diff` against `main` is the same before and after.

The two-build test is `bazel test //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test //packages/envoy/cmd/dispatch:dispatch_twobuild_same_test //packages/envoy/cmd/dispatch:dispatch_previous_schema_test //packages/envoy/internal/githubtest:githubtest_test`, with v106.0.1 as the previous release. Its negative control is run `20270102T052237Z-0931c6f68200-c37d`, without the triggers that carry the values between the two tables: each build misses the other's times there.

Checks: `dispatch results --issue INFRA-10507`, at `1fbad249024749ad075fe91aec50e690400b1666`
