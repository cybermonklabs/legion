## For the reviewer

**Outcome:** A Go test target in `cybermonklabs/legion` can opt into target-owned PostgreSQL 18, PostgreSQL 16, PgBouncer, SeaweedFS and embedded NATS servers from checksum-pinned archives and helpers, while every existing target keeps its rule, tags, environment, job services and routes unchanged.

**Why:** Four Envoy Go suites need target-owned services before they can become cacheable Bazel targets, and the service support previously lived only in the held repair of INFRA-8065 #7470 mixed with target moves (INFRA-8844).

**Change:**
- Add checksum-pinned PostgreSQL 18 (with `vector`, `btree_gin`, `pgcrypto`, `pg_stat_statements` and PGDG `pg_textsearch` 1.5.1), PostgreSQL 16, PgBouncer and SeaweedFS archives, `rules_itest` server rules, health checks and the `services` attribute in the Go and shell test macros, defaulting to empty.
- Add no selector code: `main`'s configured Bazel plans (`tools/bazelci/cmd/bazel-shards` over `.github/ci/configurations.json`, #8936) already leave a `manual` target out unless a configuration names it, so an opted-in target's generated `_inner` and `_run` run only through its `service_test`.
- Add runfiles binary paths (`BROKER_TEST_POSTGRES` for cipher `storetest`, `TESTS3_WEED` and service endpoints for `tests3`) while keeping existing host `pg_config`/`PATH` and container routes intact when unset.
- Add embedded NATS start options, `StartUnbound`, `StartAnnouncing`, `TEST_TMPDIR` store placement and startup timing in Envoy `testnats`, and opt-in embedded pool and NKey entries (`InProcessURL`, `InProcessJetStream`, `StartNkeyAuthorizedInProcess`, `StartNkeyAuthorizedUsersInProcess`) in daemon `testnats` alongside the unchanged legacy pool and container APIs.
- Record server, initdb and template startup timing in `TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl` when configured, with server identity redacted to host:port or socket:port.

**Proven by:** control runs on scratch commits above the head (control commit `85efe811` on `legion/INFRA-8844.controls`, rebuilt on this head with the earlier proof's diff plus the boolean read-back of `pg_textsearch.compress_segments`; faults on `legion/INFRA-8844.control-*` and `legion/INFRA-8844.no-move-*`): grade Job `infra-8844-support-sg9wh` under linux-sandbox for the server rules, own servers and isolation (with a new fault that drops `-c pg_textsearch.compress_segments=off`); the issue pod for the timing cases and the in-process NATS cases; agent-infra `bazel-read` run 48931942185 for the container-start fault at this head; one builds Job for `c-no-move`'s fault 4; this pull request's CI run 48930481436 for the callers it admits; and, for the callers `.github/ci/pull-request-held-back.json` holds back, agent-infra `bazel-read` run 48935237323 and the root's fallback `ci.yaml` run 48935248525 at this head.

**Size:** 62 files changed, +3181/−265

## Verification

**Threads:** 0 resolved, 0 unresolved.

**Thermo:** `simplify-settled-diff` once at a99d60a6849936ad33757649b6155a04f01deb01: applied → new head 44d3ca8d5e8e44b53a6c8d4200e18331c401ed4d (comment and documentation corrections in 13 files, no behavior change); defects reported: none.

**Checks:**
- Check c-no-move (before_merge): pass at f781114f0570d07ddbcf537b7ca17a824ae1cd22, recorded by implementer. 809 test labels at the base and 809 at the head, with no label added or removed and no…
- Check c-pg-support (before_merge): pass at f781114f0570d07ddbcf537b7ca17a824ae1cd22, recorded by implementer. Baseline BEP: //bazel/go:defs_test (its 16 shards), //bazel/postgres:server_test and…
- Check c-own-servers (before_merge): pass at f781114f0570d07ddbcf537b7ca17a824ae1cd22, recorded by implementer. All seven targets executed, PASSED, not served (neither cachedLocally nor cachedRemotely),…
- Check c-timing (before_merge): pass at f781114f0570d07ddbcf537b7ca17a824ae1cd22, recorded by implementer. Each of the four positive invocations executed (BEP: neither cachedLocally nor cachedRemotely)…
- Check c-nats-support (before_merge): pass at f781114f0570d07ddbcf537b7ca17a824ae1cd22, recorded by implementer. Read (1): the daemon testnats_test result was executed (BEP: neither cachedLocally nor…
- Check c-isolation (before_merge): pass at f781114f0570d07ddbcf537b7ca17a824ae1cd22, recorded by implementer. Baseline BEP: all four isolation targets executed under linux-sandbox and PASSED, not served.…
- Check c-callers (before_merge): pending at f781114f0570d07ddbcf537b7ca17a824ae1cd22. The container-start fault control passed at this head (agent-infra `bazel-read` run 48931942185). This pull request's run 48930481436 passed every caller it admits; the claim-model `bazel-read` run 48935237323 passed. In the fallback run 48935248525, 100 of 106 held-back callers passed; 4 fail and 1 did not run, each exactly as in main's run 48922842187 at the base's parent, and `worker_image` runs only in a merge group. The architect decides how the check reads them (dispatch://INFRA-8844/comment/4500438b-66e3-43e1-bd53-553ba4c86c98).
- Check c-arch-docs (before_merge): pass at f781114f0570d07ddbcf537b7ca17a824ae1cd22, recorded by implementer. At the head: 1 touched note (release-engineering.md), 12 added files in 5 new directories…
- Check c-prod-support (after_merge): not yet run

### Held-back callers

A label no longer places work on `main` (`CONTRIBUTING.md`), so this pull request carries no `lane:` label; the 14 it carried before the merge of `main` were taken off. `c-callers` and the first read of `c-nats-support` read each caller of a changed helper at this head: 285 test targets depend on the 12 changed Go packages. 75 are in work this pull request's run admits and 99 run in the envoy-go native legs, which it also admits; 106, in 25 configurations, and `internal/dispatch/docs`'s race-docs legs 1 and 2 are held back; 2 run in no CI job on `main` (`//.github/ci/jobs:envoy-go_steps`, `//.github/scripts:check_go_work_sum`) and are counted as passed nowhere. Under the root's grant, the one held-back target a `bazel-read.yaml` job can set up, `//packages/envoy/internal/dispatch/api:api_claim_model_test`, runs there (run 48935237323), and every other held-back target runs in the root's fallback, one `workflow_dispatch` of `ci.yaml` on this branch at this head (run 48935248525). The list, its derivation and each held-back target's reason: dispatch://INFRA-8844/artifact/heldback-callers-f781114f-md.

### Retired tests (INFRA-8636 R1, kind 3 — test tooling self-tests)

None of the targets or cases below merges on `legion/INFRA-8844`; none is counted as a pass. They run only in the control runs, on scratch commits above the head (`legion/INFRA-8844.controls`, `.controls-reader` and `.control-<fault>`), whose results are recorded on the issue.

- **Bazel macro suite** (kind 3, test tooling): `//bazel/go:defs_test` and `bazel/go/defs_test.bzl` (16 Starlark unit tests: `empty_urls_test`, `accepts_an_empty_url_test`, `drops_inherited_urls_test`, `refuses_services_test`, `refuses_a_url_test`, `refuses_an_inherited_url_test`, `refuses_a_nats_url_test`, `waiting_part_of_an_owning_base_test`, `moved_part_of_a_waiting_base_test`, `part_inherits_its_bases_services_test`, `no_service_part_inherits_none_test`, `no_service_part_naming_services_is_refused_test`, `owner_tags_test`, `retained_tags_test`, `refuses_job_services_test`, `accepts_job_services_test`).
- **PostgreSQL server proof targets** (kind 3, test tooling): `//bazel/postgres:server_test` (with `_inner`/`_run`), `//bazel/postgres:part_test` (with `_inner`/`_run`), `tools/testservices/server_test.go` (`TestTheServerAcceptsBeforeTheTestStarts`, `TestTheTimingLinesNameBothServerEndpoints`, `TestTheURLNamesTheAssignedPort`, `TestTheServerHasItsExtensions`, `TestTheServerHasTheJobServicesSettings`, `TestThePgStatServerPreloadsPgStatStatements`), and `//bazel/postgres:server_stop_test` (`bazel/postgres/server_stop.test.sh` and `bazel/postgres/testdata/server-stop/*`).
- **Readiness and timing helper self-tests** (kind 3, test tooling): `//tools/testservices/seaweedready:seaweedready_test` (`tools/testservices/seaweedready/main_test.go`: `TestFirstPassingSeaweedCheckRecordsOneStart`) and `//packages/envoy/testservicetiming:testservicetiming_test` (`packages/envoy/testservicetiming/testservicetiming_test.go`: `TestServersStartedAtOnceEachAppendTheirWholePairs`, `TestAnAppendThatFailsIsReturned`, `TestProcessServerIdentityIsOptionalOnBothParts`).
- **Selector proof case** (kind 3, test tooling): the manual-test exclusion case added to `bazel/bazel-select.test.sh` and the 6 postgres fixture labels added to `bazel/testdata/select/tests.txt`. `main` has since deleted `bazel/bazel-select.sh`, `bazel/bazel-select.test.sh` and `bazel/testdata/select/` (#8936, the cut-over to configured Bazel plans), so this case and its fixture labels have no file to come back to; the selection that replaced them, `tools/bazelci/cmd/bazel-shards` over `.github/ci/configurations.json`, already leaves a manual target out unless a configuration names it.
- **Database and S3 helper self-test cases from repair `610276b9`** (kind 3, test tooling): `packages/daemon/internal/testpg/testdb/template_test.go` (`TestATemplateWritesItsTimingLineOnce`), `packages/envoy/internal/cipher/store/storetest/storetest_test.go` (`TestATemplateWritesItsTimingLineOnce`, `TestATemplateOnAnOwnServerNamesItsSocketEndpoint`), `packages/envoy/internal/cipher/store/storetest/ownserver_test.go` (`TestOwnServerRunsThePinnedPostgres`), `packages/envoy/internal/dispatch/store/storetest/storetest_test.go` (`TestATemplateWritesItsTimingLineOnce`), `packages/envoy/internal/dispatch/store/storetest/server_template_children_test.go` (added timing assertions in `TestTwoProcessesThatStartTogetherMakeOneTemplate` and `TestACloneAfterItsHoldIsLostRemakesASweptTemplate`), `packages/envoy/internal/testpg/testdb/testdb_test.go` (`TestEndpointNamesOnlyTheServer`), `packages/envoy/internal/tests3/one_collection_test.go` (`TestTwoServersStartedAtOnceTakeDifferentPorts`).
- **NATS helper self-test cases from repair `610276b9`** (kind 3, test tooling): daemon `packages/daemon/internal/testnats/nats_test.go` cases (`TestABurstLeftInFlightDoesNotReachTheNextTest`, `TestACheckWhoseEveryReadFailsLeavesNoEarlierTestsName`, `TestAConnectionTheFixtureDidNotOpenFailsTheNextTakeAtOnce`, `TestADurableOfAnEarlierTestDoesNotReachTheNextTest`, `TestAFailedReadAfterTheCloseKeepsTheRecord`, `TestAFixtureClientLeftOpenFailsTheCheckNamingIt`, `TestASecondTakeByTheSameTestFailsAtOnce`, `TestAStreamLeftOutsideTheFixtureIsGoneAtTheNextTake`, `TestATestLeavesTheServerEmpty`, `TestCreateStreamRefusesAStreamThatIsNotEmpty`, `TestEachTestGetsTheServerEmpty`, `TestRetryStreamStoreFailureRetriesOnlyTheStoreFailure`, `TestTheCheckClosesTheFixtureClientsItReported`, `TestTheCheckRefusesToArmWhenItCannotSeeItsOwnClient`, `TestTheFixtureNamesItsClientAfterTheTest`, `TestThisTestBinaryLinksNoTestcontainers`), `packages/envoy/internal/testnats/announce_test.go` (`TestEveryInfoCarriesTheAnnouncedVersion`), `packages/envoy/internal/testnats/memory_test.go` (`TestTheMemoryStoreHonorsTheTestTmpdir`), `packages/envoy/internal/testnats/nats_test.go` (`TestStartConfigAwaitsTheSeedItNames`, `TestStartConfigFailsAtOnceWhenItsServerRefusesTheSeed`, `TestTheMonitorKeepsTheConfiguredHost`), and `packages/envoy/internal/testnats/testenv_test.go` (`TestAStartWritesItsTimingLine`, `TestTheStoreIsUnderTheTestTmpdir`).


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









