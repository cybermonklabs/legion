# Dispatch server (Go)

`cmd/dispatch` builds `envoy-dispatch`, the Dispatch server; the web app has its own guide, `packages/dispatch/AGENTS.md`.
`packages/envoy/ARCHITECTURE.md`, "The Dispatch server", holds what the server holds, where its settings and routes live, and where its state lives.
The [server guides](../../../../docs/site/src/content/docs/dispatch/server/) hold the operator details.
The site's sidebar lists each page of that directory, so a new guide adds only its own page, and no heading or link in `README.md`.
The migration rules are in the comment of `Load` in [`pgmigrate/set.go`](../../internal/pgmigrate/set.go), the [store's README](../../internal/dispatch/store/README.md) and "Invariants" of [`packages/envoy/ARCHITECTURE.md`](../../ARCHITECTURE.md), and every error code the API's error writers render is declared in [`apicode`](../../internal/dispatch/api/apicode), whose package documentation says where a new code and its records go.
The [configuration reference](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) lists the settings.
The [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/) and [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) list the routes.

## Rules

- A route is one route file in package `api` or in the package of its subject below it, whose declaration states its policy; its module's defaults fill each policy field the declaration leaves at its zero value (`packages/envoy/ARCHITECTURE.md`, "The Dispatch server").

- See [The Dispatch server](../../ARCHITECTURE.md#the-dispatch-server) for route and schema changes during rolling releases.

- A deployment can run an older build than `main`, so a pull request whose behaviour needs a deployed server says so in its body.

- A top-level two-build test whose first statement is not `t.Parallel()` goes in a dedicated shard group of both two-build suites, by the rule of `dispatch_build_test` in `packages/envoy/scripts/defs.bzl`; each shard of a suite runs no test while one such test is in no group, and the small `dispatch_twobuild_previous_groups_test` and `dispatch_twobuild_same_groups_test` fail the pull request, as they do when a group names a test that no two-build test file declares.

- Each published `legion-envoy` release N is tested beside the releases that production can run before it.
  After the publish job of `.github/workflows/release-envoy-listener.yaml` has advanced the latest image, it sends the `dispatch-release-pairs` event, three tries within three minutes, and nothing of the release waits for that run.
  The `start` job of `.github/workflows/dispatch-release-pairs.yaml` turns that event into a `workflow_dispatch` run of the workflow, since the build service's identity provider admits a job on `pull_request`, `push` or `workflow_dispatch` alone (`LegionCICondition` in theorem-labs/agent-infra `bootstrap/internal/formalmodels/legionci.go`), and only a `workflow_dispatch` run reaches the jobs that sign in there; `workflow_files_test` fails a build-service job that another event can run.
  Every half hour the `reconcile` job starts a run for each release published from two days to 15 minutes before that has no record, or whose `dispatch-two-builds.json` names a missing pair, and that no run is testing; it starts no run for a release that six runs tested, or for a release whose tree lacks `release-pairs.sh`.
  `gh workflow run dispatch-release-pairs.yaml -f release=<tag>` runs it again, or for a release published before the workflow, and `-f extra='<commit> ...'` adds earlier builds to its list.
  The run takes its list from `.github/scripts/release-pairs.sh window`: each published release from D, the one that `day-old-release.sh` takes for N's commit, up to the release before N; the `PREVIOUS_RELEASE_COMMIT` of N's pins where that is older than D; N's `ROLLBACK_FLOOR_COMMIT`; and N's `EARLIER_PAGE_COMMIT`, a pair of its own.
  One job for each of them runs, at N's commit on the build service, the two-build tests of its set (`release-pairs.sh test`).
  D and the release before N get the full set, with `TWO_BUILDS_PREVIOUS` set to that release's commit: `dispatch_twobuild_previous_test`, `dispatch_twobuild_previous_documents_test`, `dispatch_previous_schema_test` and `dispatch_issue_rls_previous_test`, each whole and with no test argument, so each shard takes the path that the shard wrapper `dispatch-build-test.sh` accepts, and the end-to-end `e2e_cross_build_previous*` and `e2e_multiprocess_two_builds_*` tests of `packages/dispatch` whose data names `dispatch_previous_release`.
  The earlier page's pair runs the end-to-end tests whose data names `dispatch_earlier_page_release`, and a test whose data names both releases, or neither, fails the set.
  The others get the transition set, with `TWO_BUILDS_PREVIOUS` set: each top-level test of `twobuild_step_test.go`, `twobuild_forward_repair_test.go` and `twobuild_migrations_test.go`, each alone and unsharded in `dispatch_twobuild_previous_test` with its `rollback-floor` subtests skipped, and `dispatch_previous_schema_test`; the rollback floor's own job runs the `rollback-floor` subtests of `twobuild_step_test.go` alone.
  So a top-level test of those three files passes alone within its target's deadline, and its declaration is one line, `func TestName(t *testing.T) {`, which is how the script finds it.
  `openBuild`, `cross-build-run.sh` and the two-builds launcher of `multiprocess-run.sh` log `<variable> holds the build of commit <commit>` for each earlier build that a test opens, and the job records those commits from each case's test log as the builds that the case loaded.
  Each job uploads its result as the artifact `pair-<set>-<commit>-<attempt>`; a job that wrote no result leaves one whose conclusion is `missing`.
  The `record` job then checks each pair of the run's list (`release-pairs.sh record`): a pair succeeds only when its result is for N's commit, each case of its set's roster passed, and each case that opens the pair's build loaded that build's commit alone; a pair with no result, or with one that is neither success nor failure, is `missing`.
  It uploads that record as `dispatch-two-builds-<run>-<attempt>.json`, which no later upload replaces, and the `evidence` job, one at a time for each release, merges every record of the release into `dispatch-two-builds.json` (`release-pairs.sh merge`): each pair with the row of the latest run that has a result for it.
  A run again keeps each pair it names (`release-pairs.sh select`); a run with missing pairs starts one for them, as round 1 and then round 2, and after round 2 the chain ends; a run fails when a pair of its list did not succeed.
  agent-infra reads `dispatch-two-builds.json` and the records from the public release itself.
