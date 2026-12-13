## For the reviewer

**Outcome:** A Go test target in `cybermonklabs/legion` can opt into target-owned PostgreSQL 18, PostgreSQL 16, PgBouncer, SeaweedFS and embedded NATS servers from checksum-pinned archives and helpers, while every existing target keeps its rule, tags, environment, job services and routes unchanged.

**Why:** Four Envoy Go suites need target-owned services before they can become cacheable Bazel targets, and the service support previously lived only in the held repair of INFRA-8065 #7470 mixed with target moves (INFRA-8844).

**Change:**
- Add checksum-pinned PostgreSQL 18 (with `vector`, `btree_gin`, `pgcrypto`, `pg_stat_statements` and PGDG `pg_textsearch` 1.5.1), PostgreSQL 16, PgBouncer and SeaweedFS archives, `rules_itest` server rules, health checks and the `services` attribute in the Go and shell test macros, defaulting to empty; a Go target that also names `main`'s declared `tools` runs them inside its own services.
- Add no selector code: `main`'s configured Bazel plans (`tools/bazelci/cmd/bazel-shards` over `.github/ci/configurations.json`, #8936) already leave a `manual` target out unless a configuration names it, so an opted-in target's generated `_inner` and `_run` run only through its `service_test`.
- Add runfiles binary paths (`BROKER_TEST_POSTGRES` for cipher `storetest`, `TESTS3_WEED` and service endpoints for `tests3`) while keeping existing host `pg_config`/`PATH` and container routes intact when unset.
- Add embedded NATS start options, `StartUnbound`, `StartAnnouncing`, `TEST_TMPDIR` store placement and startup timing in Envoy `testnats`, and opt-in embedded pool and NKey entries (`InProcessURL`, `InProcessJetStream`, `StartNkeyAuthorizedInProcess`, `StartNkeyAuthorizedUsersInProcess`) in daemon `testnats` alongside the unchanged legacy pool and container APIs.
- Record server, initdb and template startup timing in `TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl` when configured, with server identity redacted to host:port or socket:port.

**Proven by:** At head `874f74a636945043411580690784773e7b3778ff`, cluster Job runs through the approved remote build runner. `go_srcs` analyzes over a services-only target, a target with both `services` and `tools = ["go"]`, and a part of it that names tools; it lists the test's source. A combined target passed with its own SeaweedFS and its declared `go`, with and without `GO_CPU_DIR`; its part passed. Removing `tools` failed at the declared-tool assertion. Queries show `external` kept on a service target that leaves the sandbox, dropped by `cacheable = True`, and kept on a shell harness with services. At the merge commit `bb67310b`, Gazelle wrote nothing and the aggregate check passed. Commands and logs are recorded on INFRA-8844.

**Not proven:** The tester is collecting the before-merge evidence at product head `55f1c7e86a4327b8e1134cca23d55b4087b49130`; the earlier smoke runs are not passes for those checks. The smoke ran under processwrapper, so it proves no network isolation. Some services-only repeats failed during service startup or Bazel sandbox setup and are not counted. The replacement worker-image and container-control runs require the architect's binding of their exact inputs before dispatch.

**Size:** 62 files changed, 3232 insertions(+), 286 deletions(-)

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Thermo:** `simplify-settled-diff` once at a99d60a6849936ad33757649b6155a04f01deb01: applied → new head 44d3ca8d5e8e44b53a6c8d4200e18331c401ed4d (comment and documentation corrections in 13 files, no behavior change); defects reported: none.

**Checks:** The eight before-merge checks are `c-no-move`, `c-pg-support`, `c-own-servers`, `c-timing`, `c-nats-support`, `c-isolation`, `c-callers` and `c-arch-docs`. Their results at `55f1c7e86a4327b8e1134cca23d55b4087b49130` are the tester's to record under the current Verification document. `c-prod-support` remains after-merge work. The pull request's own CI run `49135066803` at this head succeeded; its required checks are green.

### Held-back callers

The caller query at `55f1c7e8` finds 302 targets, five more than the 297-target census at `bb67310b`. Verification v19 places the listed held-back callers in the merge train's group run; they are required there, not counted as passed here. One new held-back caller, `//packages/envoy/listenerwire:listenerwire_test` in `envoy-go-build`, still needs that placement; Verification v20 proposes it. This pull request carries no `lane:` label. The granted worker-image and container-control runs remain bound to their recorded exact inputs.

### Retired tests (INFRA-8636 R1, kind 3 — test tooling self-tests)

None of the targets or cases below merges on `legion/INFRA-8844`; none is counted as a pass. The proof targets and helper cases run only on scratch commits above the head (`legion/INFRA-8844.controls`, `.controls-reader` and `.control-<fault>`), whose results are recorded on the issue. The retired selector, CPU-row and coverage-list cases are not part of those control runs.

- **Bazel macro suite** (kind 3, test tooling): `//bazel/go:defs_test` and `bazel/go/defs_test.bzl` (16 Starlark unit tests: `empty_urls_test`, `accepts_an_empty_url_test`, `drops_inherited_urls_test`, `refuses_services_test`, `refuses_a_url_test`, `refuses_an_inherited_url_test`, `refuses_a_nats_url_test`, `waiting_part_of_an_owning_base_test`, `moved_part_of_a_waiting_base_test`, `part_inherits_its_bases_services_test`, `no_service_part_inherits_none_test`, `no_service_part_naming_services_is_refused_test`, `owner_tags_test`, `retained_tags_test`, `refuses_job_services_test`, `accepts_job_services_test`).
- **PostgreSQL server proof targets** (kind 3, test tooling): `//bazel/postgres:server_test` (with `_inner`/`_run`), `//bazel/postgres:part_test` (with `_inner`/`_run`), `tools/testservices/server_test.go` (`TestTheServerAcceptsBeforeTheTestStarts`, `TestTheTimingLinesNameBothServerEndpoints`, `TestTheURLNamesTheAssignedPort`, `TestTheServerHasTheJobServicesSettings`, `TestThePgStatServerPreloadsPgStatStatements`), and `//bazel/postgres:server_stop_test` (`bazel/postgres/server_stop.test.sh` and `bazel/postgres/testdata/server-stop/*`).
- **Readiness and timing helper self-tests** (kind 3, test tooling): `//tools/testservices/seaweedready:seaweedready_test` (`tools/testservices/seaweedready/main_test.go`: `TestFirstPassingSeaweedCheckRecordsOneStart`) and `//packages/envoy/testservicetiming:testservicetiming_test` (`packages/envoy/testservicetiming/testservicetiming_test.go`: `TestServersStartedAtOnceEachAppendTheirWholePairs`, `TestAnAppendThatFailsIsReturned`, `TestProcessServerIdentityIsOptionalOnBothParts`).
- **Selector proof cases** (kind 3, test tooling): the three service-wrapper cases added to `bazel/bazel-select.test.sh`: `the leg verb leaves a whole unit's manual tests out: a go_test with services runs as its service_test`; `bazel/affected.sh prints the reached tests not tagged manual: a go_test with services and its part as their service_tests`; and `the bazel-test action's conversion turns a go_test with services' test.log into its tests' events`. Their fixtures are `bazel/testdata/select/manual.txt`, the six PostgreSQL labels added to `bazel/testdata/select/tests.txt`, `bazel/testdata/select/wrapped.{bazel-diff,query,reached}.txt`, and `bazel/testdata/wrapped/part_test.{fail,skip}.txt`. `main` deleted the old affected/select scripts, selector test and select fixtures in #8936. The replacement configured-plan selector already leaves a manual target out unless a configuration names it; these retired cases and their wrapped fixtures are not restored.
- **CPU-row service-wrapper case** (kind 3, test tooling): `//.github/scripts:go_cpu_test`, `.github/scripts/go-cpu.test.sh`, case W15, `under a go_test with services, the row is the Go binary's, which <name>_run runs through the wrapper, and holds none of the server's CPU` (10 checks). This case tests the CPU-accounting wrapper, not a product service. The existing target and its other cases remain as on `main`; W15 is retired.
- **Coverage-list service-wrapper cases** (kind 3, test tooling): `//bazel:coverage_list_test`, `bazel/coverage-list.test.sh`: `real service wrappers hold their executable's tests under the logical outer label`; `real service-test BEP records and the graph agree`; `wrapper resolution reads links, not target suffixes; tags and race stay in the key`; `repeated service-test shards retain the BEP tag/race mode without exposing inners`; and `manual inners do not conceal an outer target missing from every unit`. These check the coverage-list tool's wrapper accounting, using `bazel/testdata/coverage-list/services/`. The target, its existing cases and `coverage-list.py` remain as on `main`; these five repair cases and their fixtures are retired.
- **Database and S3 helper self-test cases from repair `610276b9`** (kind 3, test tooling): `packages/daemon/internal/testpg/testdb/template_test.go` (`TestATemplateWritesItsTimingLineOnce`), `packages/envoy/internal/cipher/store/storetest/storetest_test.go` (`TestATemplateWritesItsTimingLineOnce`, `TestATemplateOnAnOwnServerNamesItsSocketEndpoint`), `packages/envoy/internal/cipher/store/storetest/ownserver_test.go` (`TestOwnServerRunsThePinnedPostgres`), `packages/envoy/internal/dispatch/store/storetest/storetest_test.go` (`TestATemplateWritesItsTimingLineOnce`), `packages/envoy/internal/dispatch/store/storetest/server_template_children_test.go` (added timing assertions in `TestTwoProcessesThatStartTogetherMakeOneTemplate` and `TestACloneAfterItsHoldIsLostRemakesASweptTemplate`), `packages/envoy/internal/testpg/testdb/testdb_test.go` (`TestEndpointNamesOnlyTheServer`), `packages/envoy/internal/tests3/one_collection_test.go` (`TestTwoServersStartedAtOnceTakeDifferentPorts`).
- **NATS helper self-test cases from repair `610276b9`** (kind 3, test tooling): `packages/daemon/internal/testnats/inprocess_test.go` (`TestEveryStartRunsInTheProcess`), daemon `packages/daemon/internal/testnats/nats_test.go` cases (`TestABurstLeftInFlightDoesNotReachTheNextTest`, `TestACheckWhoseEveryReadFailsLeavesNoEarlierTestsName`, `TestAConnectionTheFixtureDidNotOpenFailsTheNextTakeAtOnce`, `TestADurableOfAnEarlierTestDoesNotReachTheNextTest`, `TestAFailedReadAfterTheCloseKeepsTheRecord`, `TestAFixtureClientLeftOpenFailsTheCheckNamingIt`, `TestASecondTakeByTheSameTestFailsAtOnce`, `TestAStreamLeftOutsideTheFixtureIsGoneAtTheNextTake`, `TestATestLeavesTheServerEmpty`, `TestCreateStreamRefusesAStreamThatIsNotEmpty`, `TestEachTestGetsTheServerEmpty`, `TestRetryStreamStoreFailureRetriesOnlyTheStoreFailure`, `TestTheCheckClosesTheFixtureClientsItReported`, `TestTheCheckRefusesToArmWhenItCannotSeeItsOwnClient`, `TestTheFixtureNamesItsClientAfterTheTest`, `TestThisTestBinaryLinksNoTestcontainers`), `packages/envoy/internal/testnats/announce_test.go` (`TestEveryInfoCarriesTheAnnouncedVersion`), `packages/envoy/internal/testnats/memory_test.go` (`TestTheMemoryStoreHonorsTheTestTmpdir`), `packages/envoy/internal/testnats/nats_test.go` (`TestStartConfigAwaitsTheSeedItNames`, `TestStartConfigFailsAtOnceWhenItsServerRefusesTheSeed`, `TestTheMonitorKeepsTheConfiguredHost`), and `packages/envoy/internal/testnats/testenv_test.go` (`TestAStartWritesItsTimingLine`, `TestTheStoreIsUnderTheTestTmpdir`).


### Retired rule kinds

Every row is INFRA-8636 R1 kind 3 (test tooling). These are retired, not passed.

| Target | Bazel kind |
|---|---|
| `//bazel/go:defs_test` | `test_suite` |
| `//bazel/go:defs_test_test_0` | `empty_urls_test` |
| `//bazel/go:defs_test_test_1` | `accepts_an_empty_url_test` |
| `//bazel/go:defs_test_test_10` | `no_service_part_inherits_none_test` |
| `//bazel/go:defs_test_test_11` | `no_service_part_naming_services_is_refused_test` |
| `//bazel/go:defs_test_test_12` | `owner_tags_test` |
| `//bazel/go:defs_test_test_13` | `retained_tags_test` |
| `//bazel/go:defs_test_test_14` | `refuses_job_services_test` |
| `//bazel/go:defs_test_test_15` | `accepts_job_services_test` |
| `//bazel/go:defs_test_test_2` | `drops_inherited_urls_test` |
| `//bazel/go:defs_test_test_3` | `refuses_services_test` |
| `//bazel/go:defs_test_test_4` | `refuses_a_url_test` |
| `//bazel/go:defs_test_test_5` | `refuses_an_inherited_url_test` |
| `//bazel/go:defs_test_test_6` | `refuses_a_nats_url_test` |
| `//bazel/go:defs_test_test_7` | `waiting_part_of_an_owning_base_test` |
| `//bazel/go:defs_test_test_8` | `moved_part_of_a_waiting_base_test` |
| `//bazel/go:defs_test_test_9` | `part_inherits_its_bases_services_test` |
| `//bazel/postgres:part_test` | `service_test` |
| `//bazel/postgres:part_test_inner` | `go_test` |
| `//bazel/postgres:part_test_run` | `sh_test` |
| `//bazel/postgres:server_stop_test` | `sh_test` |
| `//bazel/postgres:server_test` | `service_test` |
| `//bazel/postgres:server_test_inner` | `go_test` |
| `//bazel/postgres:server_test_run` | `sh_test` |
| `//packages/envoy/testservicetiming:testservicetiming_test` | `go_test` |
| `//tools/testservices/seaweedready:seaweedready_test` | `go_test` |

### Retained hunks in existing test files (`c-no-move` read 7)

No test function or assertion present on `main` is deleted, renamed, skipped or weakened. Only these three existing test files differ from `main` (`bazel/bazel-select.test.sh`, which an earlier head changed, is gone from `main` since #8936, and the head takes that deletion):
- `packages/envoy/internal/cipher/store/storetest/main_test.go`: record `initdb` preparation timing via `testservicetiming.Preparation` in `makePristineData`.
- `packages/envoy/internal/cipher/store/storetest/ownserver_test.go`: support `BROKER_TEST_POSTGRES` runfiles lookup in `serverPrograms` (keeping host `pg_config`/`PATH` lookup unchanged when unset) and record own-server process timing via `testservicetiming.Process`.
- `packages/envoy/internal/tests3/one_collection_test.go`: update two literal script-cut strings (`http://$master_http$1` and `weed shell -master="$master" `) to match parameterized master variables in `one-collection.sh`.

**Fast-follow:** none

**Chain:** not stacked.

Dispatch: INFRA-8844













