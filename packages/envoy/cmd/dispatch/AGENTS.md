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
  Its publish job starts `.github/workflows/dispatch-release-pairs.yaml` once the release is published, and nothing of the release waits for that run; `gh workflow run dispatch-release-pairs.yaml -f release=<tag>` runs it again, or for a release published before the workflow, and `-f extra='<commit> ...'` adds earlier builds to its list.
  The run takes its list from `.github/scripts/release-pairs.sh window`: each published release from D, the one that `day-old-release.sh` takes for N's commit, up to the release before N; the `PREVIOUS_RELEASE_COMMIT` of N's pins where that is older than D; and N's `ROLLBACK_FLOOR_COMMIT`.
  One job for each of them runs, at N's commit on the build service, the two-build tests with `TWO_BUILDS_PREVIOUS` set to that release's commit (`release-pairs.sh test`), and skips each `rollback-floor` subtest, since that subtest runs beside the rollback floor and not beside that release.
  D and the release before N get the full set: `dispatch_twobuild_previous_test`, `dispatch_twobuild_previous_documents_test`, `dispatch_previous_schema_test`, `dispatch_issue_rls_previous_test` and the end-to-end `e2e_cross_build_previous*` and `e2e_multiprocess_two_builds_*` tests of `packages/dispatch`.
  The others get the transition set: each top-level test of `twobuild_step_test.go`, `twobuild_forward_repair_test.go` and `twobuild_migrations_test.go`, each alone and unsharded in `dispatch_twobuild_previous_test`, and `dispatch_previous_schema_test`; the rollback floor's own job runs the `rollback-floor` subtests of `twobuild_step_test.go` alone.
  So a top-level test of those three files passes alone within its target's deadline, and its declaration is one line, `func TestName(t *testing.T) {`, which is how the script finds it.
  `openBuild` logs `<variable> holds the build of commit <commit>` for each earlier build that a test opens, and the job records those commits from the test logs as the builds that its tests loaded.
  Each job uploads its result as the artifact `pair-<set>-<commit>-<attempt>`, and the last job builds `dispatch-two-builds.json` from those artifacts over the file that N had: each pair with the set, the conclusion, the commits that its tests loaded and the run's address.
  A pair succeeds only when its tests passed and loaded the build of its own commit alone; a pair with no result is `missing`, and the run starts itself again for the missing pairs, at most twice.
  The run uploads the file first under its own name, `dispatch-two-builds-<run>-<attempt>.json`, then as `dispatch-two-builds.json`, and fails when a pair of its list did not succeed.
