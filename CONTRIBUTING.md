# Contributing to Legion

`README.md` has the commands that build and test the repository.
See [A running Dispatch, listener or broker of your own branch](docs/testing/a-dispatch-of-your-own-branch.md) to try a change against running servers: one command starts them from your checkout.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges, and the title becomes the commit's subject.
  Keep GitHub Actions skip directives such as `[skip ci]` out of the title so the squash commit triggers CI on `main`.
  Merge through a pull request.
  `ci` is the required check for `main`.

- On a pull request, the required `ci` job runs the changed modules' vet checks and each changed Bazel package's small, non-manual tests.
  The comparison base's `.github/scripts/ci-required.py` selects those tests and prints each label it omits because that test fails on `main`.
  A build failure stops that job's remaining tests.
  A test failure does not: the job's other selected tests still run within its time limit.
  For a change in `packages/contracts`, `packages/envoy-client` or `packages/pi-shared`, which both Oh My Pi plugins bundle, it selects each plugin's `bun_test_schemas_at_import` too.
  A change to a `.sh` file of `scripts/e2e` selects `//scripts/e2e/lib:bun_test_start_settings_checkout`, which reads all of them together.
  For a change to `//packages/contracts:api_documents` or a file of it, from which Bazel builds the documents of Dispatch's API, it also selects the tests of other packages that `API_DOCUMENT_READERS` in that script names: each holds the documents to a list, a shape or a server of its own.
  A change to a Go file other than a test in `packages/envoy/internal/dispatch/api` or a directory below it, or to `packages/envoy/go.mod`, also selects `//packages/envoy/cmd/dispatch:openapi_check` and `//packages/envoy/cmd/dispatch:openapi_hooks_check`, which compare the committed documents of Dispatch's API with a fresh render by the server.
  If a route or an operation goes, it also selects the test that `REMOVED_ROUTE_READERS` in that script names, and each small, non-manual test that holds `//packages/contracts:api_documents` or `//packages/contracts:api_generated` itself or through one rule of its own package.
  If no test holds them, or no BUILD or `.bzl` file names one of the two targets, the selection fails.

- A change to a file below `packages/envoy/internal/dispatch/store/migrations` also selects `//packages/envoy/cmd/dispatch:dispatch_previous_schema_test`, which runs the previous release of Dispatch's server on the schema that the migrations make, and `//packages/envoy/internal/dispatch/api/tests/issues:source_guards_test`, which reads the SQL of each migration.
  A change in `packages/daemon/internal/core/agentsession` or a package below it also selects `step_agentsession_test` and `step_agentsession_fixed_seed_test` of `//packages/daemon/internal/core/agentsession/lean`, which compare the Go step with its Lean model.
  A change in `tests/models`, or in `packages/daemon` or a package below it, also selects `//packages/daemon/internal/platform/pg/lockorder:lockorder_test`, which wants a place for each class of advisory lock in the order that the model `lock-order` states.
  A change to a Markdown file directly under `.dispatch/architecture` selects `//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test`, which checks that the notes contain only front matter.
  A change in `packages/contracts`, `packages/envoy/internal/contracts` or `packages/envoy/steprecord`, or in `packages/daemon`, `packages/envoy/dispatchwire` or a package below one of them, also selects `//packages/daemon/internal/dispatch:api_document_test`.
  A change in `packages/envoy/cmd/dispatch`, or in `api`, `routes`, `app` or `platform/routing` of `packages/envoy/internal/dispatch`, or in a package below one of them, also selects `//packages/envoy/internal/dispatch/api/tests/routes:no_database_test`, which holds the routes that Dispatch serves to their lists.

- A change in a Bazel package whose files a type check of another package compiles also selects that check, which compiles them with compiler options of its own, such as a `lib` without the DOM.
  The selector reads `.github/typecheck-readers.json`, which names those checks for each package, from the comparison base, and adds the labels of the pull request's list.
  The merge train runs the medium ones, and `Full CI` runs the ones that are not small when it runs: when a pull request is opened or marked ready for review, or gets the `full-ci` label, and not on a later push.
  `bun scripts/typecheck-readers.ts --write` writes that list from `tsgo --listFilesOnly`, run with the arguments and in the directory of each tsgo call of a `bun_script_test` in a BUILD file, and of each project that the call's config references.
  The script follows a call through the scripts of the nearest `package.json`, as Bun finds it, with their `pre` and `post` scripts, a `cd` to a directory, a `--filter` of a workspace, the `before` script, and the names, lists, dictionaries and `load` aliases of the BUILD file.
  `//scripts:typecheck_readers_test` fails when the list differs, or when the script cannot read how a check may run tsgo, for example through `--cwd`, a value from a `.bzl` file, or a command that only names a script that runs tsgo.
  The script does not see tsgo that a `.sh` or `.ts` file runs, and no check does that today.
  A change to a TypeScript or JavaScript file, a JSON or JSONC file, `bun.lock`, a BUILD file or a `.bzl` file selects that test.
  The selection fails when a check that the pull request's list names is manual or gone in the merge, and when a change renames a check that the selector names too, such as `//scripts/e2e/lib:typecheck`; another rename or a removal passes when the list follows it.
  A change to a `.ts` file directly in `scripts/e2e` selects `//scripts/e2e/lib:typecheck`, which compiles those files.

- The required `ci` job runs all five Biome parts on every pull request.
  Each part checks its share of the tree for lint, format, and assist errors.

- A change in a package of `packages/envoy`, but not in one of `packages/envoy/infra`, also selects `//packages/envoy/checks/dead-code:deadcode_test`, since any program there can call Dispatch's server, and the tests of `//packages/envoy/checks/graph-kinds` and `//packages/envoy/checks/subject-order`.
  A change in a package of that server, under `packages/envoy/cmd/dispatch` or `packages/envoy/internal/dispatch`, also selects `//packages/envoy/checks/dead-code:unused_test`.
  A change to a mutant patch under `packages/envoy`, or to a file that one names, also selects the tests that check that each patch still applies.

- A change to `BUILD` or `BUILD.bazel` also selects `//:gazelle_test`, and so does a change to a path that `GAZELLE_INPUTS` in the comparison base's `.github/scripts/ci-required.py` names, a change to a Go source outside its package's `testdata` directory, or a file added to or deleted from a directory whose file names Gazelle reads for a Go package.
  A changed changelog entry, `.changes/unreleased/<entry>.yaml`, selects `//:changelog_fragments_test` and not its package if the comparison base's `.github/changelog-packages` names the package and the entry is a regular file before and after the change, where it exists.
  Each other changed path still selects its own package.
  A mapped package need not exist yet.
  Once it exists, the selector queries its tests on the base and the merge, even when only the implementation changed.

- The selector also lists `//packages/envoy:edited_migrations` and `//packages/envoy:squawk_migrations` once each on every pull request, even when the changed packages already select them.
  When the step has the `build-service` environment's `BUILD_SERVICE` secret and an OIDC token, it also lists the docs site's checks, `//docs/site:typecheck` and the medium `//docs/site:build`, on every pull request that is not a draft, because they read sources from most of the repository.
  GitHub gives that secret to no pull request from a fork or from Dependabot, so the selector does not list them on each pull request there; a change in `docs/site` still selects that package's small tests, the typecheck among them, and so does a change in a package whose files that typecheck compiles, by `.github/typecheck-readers.json`.
  The build service's cache holds their inputs; without it, building those inputs on the runner would add about nine minutes to each run, so the job leaves the docs site build to the docs workflow on `main`.
  `//docs/site:build` runs on an executor, as the other tests do, so its result is cached: a run whose change and base leave the build's inputs as an earlier run had them reuses that result.
  The merge bot's staging pushes add none of these checks.

- For some changes, the comparison base's `.github/scripts/ci-required.py` also selects related tests in packages the change does not touch.
  It selects the write-fence model, `//packages/envoy/internal/dispatch/legion/fencemodel:formal_model_dispatch_fence`, for changes to its implementation, model or configuration.
  It selects the issue key census part, `//packages/envoy/internal/dispatch/api/tests/issues:issue_key_census_test`, for a change to a Bazel package in `packages/envoy/internal/dispatch/api` other than the test packages below `api/tests/`, to the census package, or to a package that the comparison base's `packages/envoy/internal/dispatch/api/testdata/issue_key_census_inputs.txt` names.
  That part's check fails unless the part ran `TestTheIssueKeyCensusPartsHoldEveryRow` by that name (`REQUIRED_CASES` in `packages/envoy/internal/dispatch/api/tests/parts.bzl`), and the package's medium `issues_test`, which `Full CI` runs, keeps that test as well.
  For a change to a Bazel package in `packages/envoy/internal/dispatch/api` other than the test packages below `api/tests/`, it also selects the twelve parts of each world of the sight walk, `sight_walk_1_test` to `sight_walk_12_test` and `limited_walk_1_test` to `limited_walk_12_test` of `//packages/envoy/internal/dispatch/api/tests/sight`, which check that no route of Dispatch shows a caller what it may not see.
  A change to a guide that `is_guide` in that `ci-required.py` accepts selects `//scripts:bun_test_semantic_line_breaks_guides`.
  A change to `packages/envoy/natsgrant` selects each shard of `//packages/envoy/infra/core:core_test` and of `//packages/envoy/infra/gcp:gcp_test`.
  A change to the root Bazel package or to `bazel/tools` selects `//packages/daemon:worker_omp_pin_test`.
  A change to the sources in `packages/dispatch/web/src` or `packages/proof-editor/src`, or to a root file that `DESIGN_CONFIGS` names, selects the design check, `//scripts:check_biome_design`.
  A change to a file that `DESIGN_CONFIGS` names, at the root or in those sources, or to `bun.lock`, `MODULE.bazel`, `scripts/package.json`, `scripts/check-biome-design.sh` or a `.grit` file in `scripts/biome-design`, selects the check's own test, `//scripts:check_biome_design_test`.
  For a change to a package under `packages/envoy`, where the broker's Go source lives, it also selects `//docs/site:broker_reference_test` and `//docs/site:broker_refusals_test`, which run the broker reference generator, `packages/envoy/cmd/cipher-refgen`, on that source.
  A change to the daemon's store, `packages/daemon/internal/store`, or to its migrations, `packages/daemon/internal/store/migrations`, selects each shard of `//packages/daemon/cmd/legion-store-check:legion-store-check_test`, which refuses a migration that it would apply to a store with data when its `reviewed.json` does not list it with the sha256 of its SQL, as `store.Migrations` gives it, without the lines that begin with `--`.
  When the selector selects a test by name, in the list above or because the test reads a changed file in the graph below, it selects each shard of a test that has them, `<name>_shard_<n>`, that Bazel lists as a small, non-manual test at the tested commit.
  The selection fails if a change that selects one of these tests removes its package, unless `DEMOTION_EXCEPTIONS` names that test, or if Bazel does not list a selected one as a small, non-manual test.
  It also fails if a change to the package of one of them drops that test, or if a change selects the census part and the census package does not exist.
  Bazel need not list a label that `DEMOTION_EXCEPTIONS` names.
  To rename or move one, add the new label beside the old one, then change the selector on `main`, then remove the old label.
  A change of the first part of a split Go test between the names `<name>` and `<name>_shard_1` needs none of these steps: the selector takes either name for the same test.
  `EXACT_TESTS` names the tests that must keep their name.

- A change to `packages/envoy/internal/dispatch/statements`, which says what each kind of node and link is and holds the rules for a second one, selects the tests that give their names to those rules, or that hold a test database to them: `blockwire:blockwire_test`, `graphstore:graphstore_kinds_test`, `store:store_table_classes_test`, `store/storetest:storetest_kinds_test` and `toolspec:toolspec_test`, all below `packages/envoy/internal/dispatch`.
  A change to the generated declaration of a command of `dispatch`, `packages/envoy/internal/dispatch/toolspec/dispatch_tool_<name>_generated.go`, selects `//packages/envoy-client:bun_test_dispatch`, which compares the declarations with the commands that have none.

- The selector takes a package of `dispatch/internal`, the Go module that Dispatch's packages move to, for the package of the same path below `packages/envoy/internal/dispatch`.
  So what these rules say of one place holds for the other, and a package that moves between them takes its tests along in one change.
  A change in `packages/envoy` outside `packages/envoy/infra`, or in `dispatch/internal`, runs the vets of both modules where both exist, since each imports packages of the other.

- On a pull request, the selector also selects each small test of `packages/dispatch`, and each test that `GRAPH_TESTS` or `DISTANT_TESTS` in the comparison base's `.github/scripts/ci-required.py` names, that reads a changed file in Bazel's graph of those tests' inputs at the comparison base, also where the path goes through targets of another repository.
  `GRAPH_TESTS` names `//packages/daemon/cmd/legiond:legiond_test`, which reads the daemon's `go.mod` and `go.sum` and builds the daemon's packages, and the route censuses that `ROUTE_CENSUSES` names.
  An added file counts as a change to each target of its package, a changed, added or deleted `BUILD` file as a change to each target of the package that holds its directory before the change and of the one that holds it after, and a changelog entry as no change.
  A changed `.bzl` file that a package of that graph loads selects every one of these tests, and so does a changed file that Bazel reads outside the packages of the graph: a module file, a Bazel or Go module file, a file that a module file, a module extension or a repository rule names, or a file that a repository rule read, except a Go file that only `@legion_vet_tags` read.
  A repository rule's `.bzl` file can also name a file that only a build action reads, such as `bazel/images/merged-usr-layer.sh` in `bazel/images/debian.bzl`: such a file selects too many tests, never too few.
  `GRAPH_GAPS` gives narrower rows for such files: the release pins in `packages/envoy/scripts/dispatch-build-pins.txt` select only the tests that read `//packages/envoy/scripts:dispatch_previous_release`, the older release that these tests compare with.
  CI, `.github/scripts/train-medium.sh` and `bazel/full-suite.sh` take the newest published `legion-envoy` release whose commit is at least a day older than the tested one, or the release that the pins name where that one is newer (`.github/actions/setup-bazel/day-old-release.sh`).
  A CI job whose search for it fails, and any other run, take the release that the pins name.
  Each test that `DISPATCH_TEST_INPUTS` names for a tree must read that tree in the graph, each test that `GRAPH_FILE_READERS` names for a file must read that file, each test that `GRAPH_TESTS` names and each target that `GRAPH_GAPS` names must be in the graph, and a repository rule must read each file that `GRAPH_GAPS` names.
  Where one does not, the selection prints an error and selects every small test of `packages/dispatch` and each test of `GRAPH_TESTS` and `DISTANT_TESTS`.
  The graph's query takes the tests of `GRAPH_TESTS` and `DISTANT_TESTS` by name from those of their packages that the comparison base holds, so a label or a package that the base lacks leaves its test out of the graph and does not fail the query.

- `.github/workflows/dispatch-graph.yaml` keeps the graph of each commit of `main` under the key of the commit's inputs of the graph and the commit, and then fails where a row does not hold.
  The key holds each path of the tree with its mode, and the content of the Bazel files, the Go module files, the files that the module files, a module extension or a repository rule name, and `ci-required.py`.
  The graph also records the files that repository rules read, and it serves a commit with its key only where those files match; a Go file that only `@legion_vet_tags` read matches where `bazel/go/vet_tag_matrix.py` reads the same build constraint in it.
  A push to `main` whose inputs a kept graph has starts no Bazel, and keeps that graph under its own key.
  The selection restores the graph of its comparison base, or else the newest graph of the base's inputs, or else the newest graph of `main`.
  From a graph of another commit it makes the base's: Bazel reads only the packages of the graph whose `BUILD` file or list of files differs between the two commits, those that load what a repository rule makes of the tree's directories, and those that they bring into the graph.
  Where the two commits differ in `ci-required.py`, in a `.bzl` file that the graph loads or in a file that Bazel reads outside the packages, it asks Bazel for the whole graph, which takes about two minutes.
  It does the same where the kept graph is damaged, or where Bazel's answer fails or lacks a package or a target that it should hold.

- A route census walks every route of Dispatch's server and judges what each takes or answers, so a change to a handler or an answer in another package can turn it red.
  The selector takes a test that `GRAPH_TESTS` names when it is small or medium, the sizes that the required `ci` job runs.
  A change that removes or renames such a test, tags it manual or makes it large fails the selection: first merge a selector that no longer names it.
  So does a label that a change adds to `GRAPH_TESTS` and that names no such test.
  Without such a test, each later selection prints that error and selects every test of the graph.
  The comparison base's selector reads those labels from the tested `ci-required.py` without running it, so `GRAPH_TESTS` stays `{LEGIOND_TEST, *ROUTE_CENSUSES}`, each assigned once as a literal and changed by no other statement.

- `DISTANT_TESTS` names small tests that judge what packages other than their own hold, such as a census of the Go module or the check of a contract, and that a change elsewhere has turned red on `main`.
  A change that reaches one in that graph runs it, with each of its shards, before the merge.
  The required `ci` job does not run every small test that a change reaches, because a package that much of a module imports reaches thousands.
  Each test of the list costs that job up to a second on a change that reaches it, so the list holds at most 30 tests, and each runs for about half a minute at most.
  When a pull request with a green `ci` turns such a test red on `main`, add the test's label with the repair.
  A change that removes or renames one fails the selection: first merge a selector that no longer names it.
  `.github/workflows/dispatch-graph.yaml` fails where the graph of `main` holds no small test at a label of the list.

- `RELATED_TESTS` in the comparison base's `.github/scripts/ci-required.py` names the tests that the selector guards against removal.
  The selector compares each of them that a change selects and, for a change to a `.bzl` file, all of them, without running those that the change does not select.
  A change that removes or renames one that the selector compares fails the check, as a demotion does, also while `KNOWN_FAILURES` lists it: first merge a selector that no longer names it, or get an exception for the exact label in `DEMOTION_EXCEPTIONS` reviewed and merged separately on `main`.

- Remove a label from `KNOWN_FAILURES` with its repair.
  That change's own run still omits the label, because the comparison base's list holds it, so run that test by hand, for example `bazel test <label>`, and give the result in the pull request.
  When one of the checks that the selector adds to every pull request fails on `main`, take it out in a change that only adds its label to `KNOWN_FAILURES` and changes nothing else: for such a change, the selector also reads that list from the tested merge, so the change passes without the check.
  While `KNOWN_FAILURES` lists such a check, a change that removes or renames it, or turns it into a rule that is not a test, fails the check: first merge a selector that no longer adds it to every pull request.

- The selector requires a small, non-manual test at the Gazelle and architecture notes labels when it selects them.
  It also refuses to remove or demote an existing small test at either label when its own package changes.
  An entry in `DEMOTION_EXCEPTIONS` does not exempt either test, and an entry in `KNOWN_FAILURES` omits it from the run without removing this protection.
  To rename one, first add the new test beside the old one and change `GAZELLE_TEST` or `NOTE_CHECK` in `.github/scripts/ci-required.py`.
  For a Gazelle rename, update the failure log reader in `packages/envoy/cmd/merge-bot-check/failed_target_records.go` in that first merge to read the new label as well as the old one.
  Remove the old test in the second merge.

- A pull request from a branch of this repository, other than Dependabot's, runs its whole selection in `ci` alone when its event is not a draft's: its Build and test runs on the build service, so `prepare-packages` and `package-part` skip, and the run waits for one runner.
  Without the build service, as when the `BUILD_SERVICE` secret is gone, `ci` runs all of those tests on its runner.
  To divide them among `package-part` jobs instead, set the repository variable `LEGION_PLAN_PULL_REQUESTS` to `true` and rerun all jobs: a job's `if` cannot read a secret, so only that variable makes `prepare-packages` plan such a pull request.
  A rerun of all jobs then tests the head merged into the target branch's current tip, on the same terms as below; `ci`'s log names the merge.

- On a pull request from a fork or from Dependabot, which gets no build service secret, and on a pull request without the secret while `LEGION_PLAN_PULL_REQUESTS` is `true`, `prepare-packages` divides large selections among `package-part` jobs.
  The plan cannot read Bazel's graph, so when the selector reads the graph of `packages/dispatch` for a change outside that package, the plan adds the parts `graph-layout` and `graph-web`: they take the layout and dashboard end-to-end tests of `packages/dispatch` that the graph selects, and its other selected tests, which would otherwise all run in one job.
  Nearly every change reads that graph, so such a pull request nearly always gets these two parts and waits for three jobs, also when the graph selects none of their tests.
  The required `ci` job checks their results against its own selection of the same merge.
  The first `package-part` job, or `ci` when the plan has no parts, checks the test inventory against the comparison base.
  To repeat a split run, rerun all jobs.
  Results from an earlier attempt cannot complete a later one.
  A rerun of all jobs tests the head merged into the target branch's current tip, unless that merge conflicts or changes `.github/workflows/ci.yaml`, whose first-attempt copy a rerun runs; `prepare-packages` names the merge it tests, and after a `ci.yaml` change it says to push a new head.
  The `ci` job reads earlier test results in the same run.
  Fix a failed test before rerunning on the same inputs.
  If GitHub cancelled the test step or lost its runner, `ci` warns about an incomplete result and still counts any recorded test failures.
  When a rerun tests a newer merge, `ci` reports removed targets and compares the inputs of the remaining failed tests.
  If a completed test step lost its result, or a failed test's inputs cannot be checked, `ci` reports `UNKNOWN`.

- A push to a pull request cancels the first attempt of `ci` on the head it replaced, also when the new head conflicts with the base and GitHub starts no run for it.
  A reopen or a ready for review of the same head starts a new first attempt and cancels the older one.
  A push leaves the first attempt of `Full CI` running, and a later first attempt replaces it only if the larger tests start.
  A rerun and a merge bot staging run are never cancelled this way.
  GitHub does not promise to deliver two pushes in order.
  If a push's cancel arrives after a later push has restored the head it replaced, it cancels that head's new `ci` run, and the head shows only a cancelled `ci`: rerun all jobs.
  If it arrives before the old run starts, or GitHub sends no push event for it, the old run goes on to its end.

- A draft's event (it opens, takes a push or reopens as a draft) starts `prepare-packages`, which first reads whether the pull request is now open and ready at the run's head.
  GitHub can start that run after the run of a "ready for review" of the same head, and a required check counts only the newest run of its workflow at a head.
  The draft's run shares the head's group, so when it starts it cancels the ready run if that run is still going.
  When the read says the pull request is ready at that head, the run plans and `ci` tests the head; when it is a draft, closed or at another head, nothing else runs and no job posts `ci`.
  If `prepare-packages` cannot read the pull request, it fails, and the head gets no `ci` from that run, even when the ready run passed: rerun all jobs.

- A draft that is marked ready runs `ci` on the merge that GitHub stored at its last push or reopening, which can stand on an older `main`.
  If that `main` does not build and no push is due, close the draft and reopen it, read the first parent of `refs/pull/<n>/merge`, and mark it ready once that parent is the `main` you need.

- The separate `Full CI` workflow runs the changed packages' larger tests, and for a changed package of Dispatch's API those of its subject in `packages/envoy/internal/dispatch/api/tests`, without the omissions of the required `ci` job.
  It does not block merging.
  Where it signs in to the build service, it runs the shards of the daemon test (`RUNNER_BOUND` in `.github/scripts/ci-larger-parts.py`) there; elsewhere one GitHub runner cannot finish them, so the job leaves them out and warns that they are not judged.
  After merging, `Main cache` checks the test inventory, builds the affected targets and runs their small tests without these omissions.
  It also runs the affected shards of the daemon test, at most 14 shards to a job.
  Explicit timeouts already in the budget ledger still apply.
  GitHub checks the merge of the pull request and its base, and Bazel compares it with that merge commit's first parent.
  The job takes its helper scripts from that parent too, once it has found the parent in the target branch's history.
  The base that GitHub stores for the pull request can be days older, so the job does not take its helpers from there.
  The job fails if that first parent lacks a helper that the job lists, so merge a new helper before the pull request that lists it.
  Some files come from the merge instead: the selection step runs its script, `.github/scripts/ci-steps/select-affected-targets.sh`, and `.github/scripts/ci-larger-parts.py` from `.worktrees/source`, as the build step runs `ci-package-results.py`, so a pull request tests its own copy.
  A step script in `.github/scripts/ci-steps` stands in for a `run:` block of `ci.yaml` and `main-cache.yaml`, so a change to one selects every target, as a change to those workflows does.
  The job checks out the merge in `.worktrees/source` so the base's Bazel query ignores the second checkout.
  It refuses the run if the base or the merge tracks `.worktrees`.
  GitHub reports merge conflicts and does not start this job until they are resolved.

- Bazel-diff selects the affected targets for `Main cache` and the merge bot.
  It can miss package defaults such as `package(features = ...)` and source-file visibility changes, such as a narrower `exports_files` entry.
  The deployment's full run of `main` checks these cases.
  A change to shared Bazel configuration, or configuration whose inputs cannot be determined, selects all targets.
  Tests that run outside the sandbox must also declare every input they read.
  The merge bot's GitHub tester pushes a group to `automation/merge-bot/<staging>/<n>`, where `ci` compares it with the `main` commit it is built on; the build-service prefix starts no workflow.
  For a push to `main`, the `select` job of `main-cache.yaml` compares the new tip with the latest successful run of that workflow in its first-parent history that has the inventory inputs; a newer push can replace a run that waits.
  If none is found, it checks the inventory against the previous tip and selects all targets.
  It selects all targets too when that run's commit has no `MODULE.bazel` or another Bazel version, or when the changes touch shared Bazel configuration.
  `.github/scripts/main-cache-parts.py` divides the selection by directory.
  The listener and its controls (`control_*`) run in separate jobs, apart from the server and the other command tests.
  Dispatch telemetry shares a job with `claude-envoy`.
  Envoy load tests run with the scenarios that build the listener and Dispatch binaries.
  The Dispatch API and store packages share a job apart from the other Dispatch packages.
  The selector expands `//packages/dispatch:e2e_all` before dividing its tests so the web job does not repeat tests assigned to other jobs.
  The Dispatch layout suite and its shards run with `design`, `envoy-client` and `proof-editor`, apart from the other Dispatch web tests.
  The Dispatch multiprocess suites, their tests and their helpers share a job with `event-jobs`.
  The agent-session tests and `//scripts:e2e_control_runs` run together so Bazel can reuse their validation results.
  The shards of the daemon test run in the jobs `runner-bound-1` to `runner-bound-K`, which test every size of test; the other jobs run only small tests.
  One `main-cache` job builds and tests each nonempty part.
  The run succeeds, and so becomes the next comparison base, only when every part does.
  For a push to `main`, each `main-cache` job publishes the record of its part of the targets as `bazel-bep-<part>`.
  In the `selection` artifact, `parts/` names each part's targets.
  Its `run.env` names the comparison base as `LEGION_BASE_SHA`, the start of the selection as `LEGION_SELECTION_BASE_SHA`, the attempt of `select` that published it as `LEGION_SELECTION_ATTEMPT`, and the parts as `LEGION_PARTS`.
  The comparison base is the newest first-parent commit whose run passed, so a check that compares with the base sees every change since that pass.
  The selection starts at the newest later commit whose run published a complete selection, whatever the run's result.
  It adds every package of that run's parts that did not pass in or after the attempt of its `select` job.
  A run that published no selection tested nothing, so the older run's range covers its commits.
  The run tests every target if that selection has expired, cannot be read or does not match its run's jobs, or if a later run ran parts without a selection that GitHub lists.
  If the inventory check fails on `main`, the parts still run when `select` publishes the selection.
  The failed inventory check keeps the run red, and the next run's inventory check still compares against the newest commit whose inventory check passed, until a commit repairs the findings.

- The GitHub `ci` job builds and tests without restoring a Bazel repository cache; where it can sign in to the build service, Bazel sends the actions that may run remotely there, as `bazel/remote/README.md` says.
  GitHub runs no full suite.
  The deployment's full-suite publisher (agent-infra `cluster-grants/merge-bot-full`) runs `bazel test //...` at every test size with the deployment's build service.
  The newest `main` commit, if it has no run, uses only a slot that no other run waits for; four hours after the last launch of a `main` run that may use cached test results and that created a Job or is still being created, it joins the queue unless a `main` run already waits there.
  When no earlier run of `main` with no cached test results is outstanding, it queues another if none that started in the last 5 days reached a Bazel verdict, unless one started in the last 12 hours or three started in the last 72 hours.
  That run leaves out the targets tagged `ci-excluded`.
  The merge train can ask it to run a group of pull requests at a `refs/train/check/<group>` ref.
  It writes a record of each run to the deployment's private storage.
  It sends an alert to the deployment's Slack alerts for each run of `main` that does not pass, and for each record it cannot store; a group run sends no alert, and the train reads the group's record itself.
  It posts no commit status on GitHub.
  Releases do not wait for these GitHub checks.
  Run a named Go test yourself with the daemon Go build Job.
  Run a Bazel test label yourself with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>`, the deployment's runner that `README.md` names under "Development".
  A `legion-remote-test.sh --bazel` Job does not set `GITHUB_ACTIONS`, and some rows skip, or want another result, where it is not `true`.
  So a target can pass in a Job and fail in `ci`.
  For a few labels, use `test-target.yaml`.
  For many, run the Job on a scratch commit whose `.bazelrc` says `--test_env=CI=true` and `--test_env=GITHUB_ACTIONS=true` in `build:ci-test-env`; push it to a backup ref, and never merge it.
  A row that then fails and names a missing program or kernel feature shows what the Job lacks, not a fault of the change.

- A Go test with `shards` is the suite of everything made from it: its shards `<test>_shard_1` to `<test>_shard_<n>`, each `go_test_part` and `go_tagged_test` of it, and the other targets that run tests which it skips.
  So a pass of `<test>` is a pass of the whole test.
  The suite leaves out a `manual` part, which runs only by its own name: `gcp_hubkind_test` in `packages/envoy/infra/gcp`, and each `on_request_test` under `packages/envoy/internal/dispatch/api/tests`.
  A part is in the suite by its tag `part-of:<test>`.
  `go_test_part` and `go_tagged_test` give it, and another rule takes it from `part_of("<test>")` of `bazel/go/test_pipeline.bzl`.
  To run one test by its name, give the filter to one shard, such as `<test>_shard_1`: with a filter, each shard selects from the whole test binary.
  The suite would start each of its parts for that one test.

- A Go test without `shards` is one target.
  Where its args leave tests to other targets, those run by their own names.

- A copy of a Go test binary that a test starts with a marker, an environment variable or a first argument, gets its role from the package's `TestMain`, which runs that role and no test.
  A copy started with `-test.run=^Name$`, whose named test reads its marker, is not of this kind: without `TestMain` it still runs that one test.
  When the marker is absent, `TestMain` excludes the named child from the ordinary run and the child fails if it runs.

- To locate a `Test…` function in a sharded Go suite, find its one-based line number in `test.outputs/declared-tests.txt` from an unfiltered shard at that commit.
  The one-based shard number is `((line_number - 1) % shards) + 1`, where `shards` is the suite's count in `BUILD.bazel`.
  Each shard receives the full list of `Fuzz…` and `Example…` functions.
  Shard N is the target `<target>_shard_N`, such as `dispatch_test_shard_1`.
  `declared-tests.txt` includes cases the wrapper excludes with `-test.skip`.
  Where a `go_test_part` takes those cases, run them under that part instead.
  For example, the shards of `sandbox_test` skip the cases that `sandbox_postgres_test` runs.
  `bazel query 'tests(//packages/envoy/cmd/dispatch:all)'` lists the shards and the package's other tests, such as `dispatch_memory_test`.
  A case can be in another shard at another commit.
  The shards take the tests by their place in the binary's list, so one test added before a case moves the case to the next shard.
  Two tests that share a fixture of their process, such as a stored copy of `memorySnapshot`, therefore share it only while they fall in the same shard.
  Where a test that makes the fixture itself takes too long, name both in one target of their own, so that the fixture is made once whatever tests come before them.
  To compare a slow or failing test at two commits, compare the unfiltered runs of the shard that contains it at each commit.

- `Full CI` runs when a pull request is opened or marked ready for review, or when the `full-ci` label is added to a pull request that is not a draft, and not on each later push.
  A run of it holds a GitHub-hosted runner for most of an hour, and the organisation runs at most 360 hosted jobs at once, so a run of it on every push leaves the required `ci` check waiting for a runner.
  To get it for a later head, add the `full-ci` label; the run removes the label, so the next add starts another run, and if the label stays (the run's log warns), remove it and add it again.
  On a draft, and when a label other than `full-ci` is added, neither job of `Full CI` runs, even if the pull request has the label.
  On the events above, when the pull request carries the label, a first job removes it, and the run starts no tests when an earlier `Full CI` run of the same merge commit of the head and base is still running or has a result; its log names that run.
  Without the label, the larger tests start at once and wait for one GitHub-hosted runner, not two.

- Every tracked path has a `quality-class` in `.gitattributes`.
  Lint and format checks use Bazel test targets.
  `//:gazelle_test` reads the whole tree to check that its Go build files are current.

- New runnable Bazel tests must be `small` with an effective timeout of `short`, no deadline above 60 seconds, and at most one shard.
  Where the work of a test is what it checks, such as a census at production's scale or a model over many seeded histories, it runs in a target of its own, so that no other test shares its binary's deadline: the shards of `packages/envoy/internal/dispatch/delivery`'s `delivery_test` skip one such test, which runs as `delivery_window_census_test`.
  The inventory check compares `bazel/test-size-exceptions.tsv` and the rule graph with their counterparts at the comparison base.
  An unchanged violation at the comparison base is a warning; an added or increased violation fails.
  Remove or lower exceptions as tests get smaller.
  An unchanged row for a removed target or a Go case that no longer runs warns instead of failing.
  A new Bazel target or Go case cannot inherit a budget from a stale row of the same name.
  When moving an exception, name the removed base row in the fifth column, `from`.
  Only one replacement may use that row.
  The replacement stays within the row's limits and the budget its runnable test had at the base.
  A new test with one shard may instead take one shard of a listed test that keeps its row, runs at the comparison base and in the tree, and drops its `shard_count` in the same change.
  The new test's row names that test in `from` and has its size and timeout and no higher deadline.
  While the source stays above 60 seconds, `bazel/slow-tests.tsv` gives the new test the row `<label>`, `-`, `-`, `moved from <source>`; when the change cuts the source to 60 seconds or less, that row is an ordinary move.
  Each shard that a test's `shard_count` drops goes to at most one new test.
  It refuses increases to the CI limits in `.bazelrc` and to each CI Bazel test command's effective limits.
  Without a command-line pin, `--config=ci` uses `.bazelrc` and other commands use Bazel defaults.
  Test deadlines must fit those limits.
  If committed checker files other than `bazel/check-inventory.sh` change, the comparison base's checker runs on both committed trees concurrently.
  In `Main cache`, whose base can be many merges old, the checker of the commit before the push takes its place.
  Neither replay reads the candidate's checker.
  Before the candidate's checker starts, the comparison saves new findings from the other checker.
  A new finding from either checker fails the check.
  Run `LEGION_BASE_SHA=<commit> bash bazel/check-inventory.sh` to compare with that commit and check changes to the checker.
  Run `bazel/test-inventory.sh` without a base to check the current tree without comparing exceptions.

- The image loaders of a test that names `images` run inside the test's own time limit, and a runner that builds beside them can take most of a minute for the load and the container's start, so `//packages/envoy/internal/testnats:testnats_natslive_test`, which has 60 seconds, carries `exclusive`: Bazel runs it alone, after the builds and the other tests.

- `bazel/tools/test-docker.sh` describes the isolated Docker daemon these targets expect on a test runner.
  The resolver and loopback ports outside the local port range are closed to the test.
  The rules refuse a TCP connection attempt to a closed address with a reset, so the connect fails at once, and other traffic with ICMP port unreachable, which the kernel may rate-limit.
  `test-docker.sh start` inserts each rule at the head of its chain, so each reset rule, which the script lists after the ICMP rule it overrides, lands above that rule.
  The script gives the Docker bridge a fixed MAC address: a bridge without one takes the lowest address of its ports, so a container that starts or stops would change the gateway's address under a running container, whose packets to the gateway, which the rules must refuse, would then be lost until it resolves the address again.

- A change worth a changelog line adds a changie fragment to each package it changes that `.github/changelog-packages` lists, and never edits a `CHANGELOG.md`:
  a release renders the fragments into its notes.
  A change under `dispatch/` adds its fragment to `packages/envoy`, whose release ships Dispatch.
  It takes only those added since the release before, so an edit of a fragment that an earlier release has reaches no notes: say the change in a new fragment.

- A change to the daemon API (`packages/daemon/internal/api`, mirrored in `packages/contracts/src/legion-api.ts`) adds one contract entry and edits no contract number:
  `bash scripts/daemon-contract-entry.sh <slug>` writes `packages/daemon/internal/api/contract_<id>_<slug>.go`, whose id is the UTC second the script ran, and the change writes there the entry's text (what it does to the contract, and why) and every row it adds to a table the daemon serves from.
  Then `go test ./internal/api -update`, run in `packages/daemon`, writes the entry's fixture, `packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json`.
  Run this one command in your checkout, because the daemon Go build Job cannot pass `-update` to the test and writes no file into your checkout.
  Run the tests of `./internal/api` with the Job.
  A build's contract number is 275 plus its count of entries, and an entry's number is 275 plus its place in the order in which `main` merged the entries, an order the release and worker-image builds write into `legion`.
  `legion version --contracts` prints each entry's number in the build it runs from.
  So a pull request, a document or a changelog fragment names a new entry by its id, and the contract check refuses a numbered entry added to `internal/api/version.go`.
  A merged entry and its fixture are never renamed or deleted, and a change of what an entry means, a revert among them, is a new entry.
  An entry that changes a key another entry added must follow that entry: its branch stacks on the other's branch, and where its id is the earlier of the two, the script is run again for a new id.

- Release Packages checks daemon archives, worker images, and distribution images before publication, including commit-tagged test images from manual runs.
  The check compares the selected source with the previous published `legion-v*` release and refuses an image built without that release's history.
  A manual run whose source lacks that release names the newest published release that the source contains in `rollback_target`; the check then compares with that one alone.
  Such a check does not cover the latest release, so do not deploy the worker image of such a run as a daemon.
  Among new migrations, it refuses drops or renames of tables and views, column drops or renames used by the previous build, type changes, constraints that could reject earlier writes, and statements it cannot classify.
  It reports the migration and affected object, earlier query, or unsupported statement.
  The static check reads SQL string literals and Go constant expressions it can resolve within each package.
  It refuses data writes in new migrations because replay applies the migrations before the tests seed their rows.
  It accepts only literal defaults when adding columns because evaluating an expression can change existing state.
  It refuses expression and partial indexes in new migrations because the key or predicate can reject an earlier write.
  For a new non-unique B-tree index on an existing table, replay checks the previous catalog for a byte bound on each key and included column.
  It refuses an index whose combined width can exceed PostgreSQL's B-tree limit or whose column widths the previous catalog cannot bound.
  For tables the previous daemon already has, plain hash indexes may pass because their stored keys have fixed width.
  Replay refuses other non-B-tree access methods on those tables.

- A compiled-in record in `packages/daemon/cmd/migration-rollback-check/accepted.go` accepts only the refusals it lists for the one migration it names, each once,
  printing each with the record's reason, only at its recorded SHA-256 and against the previous releases its audit read.
  Each refusal a record can accept prints its finding on a `record finding:` line: `CREATE TRIGGER <name> ON <table>`, `FOREIGN KEY <table> REFERENCES <table> (<columns>)`, or, for any other refused statement, its syntax kind and the SHA-256 of its exact text, such as `DO sha256:<64 hex>` (`SET` covers `RESET` too).
  A statement's text runs from the byte after the semicolon before it, or from the file's first byte, through its own semicolon, less the spaces, tabs and line breaks at either end, so the first statement holds the file's header comment unless an empty statement comes first.
  For a release of main, whose reserved `legion-v*` tag points at the candidate, a record whose file the candidate lacks fails the check, even when the candidate adds no migration.
  Any other build, such as a test image of a branch that left main before the recorded migration, ignores such a record, since a record applies only to a file at its path with its SHA-256.
  A record must not accept a statement that changes the search path or any role, database or system setting, also through dynamic SQL or a function body, where an ordinary `SET` lasts after the function returns.
  Nor may it accept a statement that adds an inheritance child or a partition, or that changes `pg_catalog`'s operators, casts or types or the functions that implement them.
  Nor may it accept a statement after which a row whose insert leaves a column out fails a constraint of that column, its type, a domain's constraints, `NOT NULL` or a CHECK, as a change of the column's default, type, identity or generated expression, or of a domain, can do, or a column of a domain type with a default the domain refuses.
  The check refuses some of these with no finding a record can list, as the next items say, but it cannot read a `DO` block that does not name `search_path`, a function body, `CREATE EXTENSION`, a write through a view, rule or trigger, what an event trigger does, the constraints of a domain, or such a change of a column that an earlier release has.
  So a record that accepts such a statement states in its reason what the reviewer checked: that the statement does none of the things above, or that each value PostgreSQL then fills in passes the column's constraints, also for a CHECK on an identity or generated column and for a column whose type can be a domain.
  The check of each later release assumes it, and reads a migration that its previous release has only for the functions that it creates, changes or drops.

- The static check accepts a CHECK on a column a new migration adds when the CHECK reads only that column and the migration's text shows it true or unknown for the column's default, the literal cast to the column's type or NULL where there is none, since the previous build's inserts leave the column out.
  It decides comparisons, `IN`, `BETWEEN`, `IS [NOT] NULL`, `AND`, `OR` and `NOT` of that column with literals, for `smallint`, `integer` and `bigint` columns with decimal integer literals within `bigint`, and `text` columns with text literals compared for equality alone, and refuses any other CHECK on an added column, `= NULL`, a number PostgreSQL reads as `numeric` and a comparison of two literals among them.
  It tracks the results each part can give, so an `AND` with a part that is false for the default, an `OR` whose parts are each false or failing, and a `BETWEEN` with a bound the default fails are false for it also where the text cannot decide a part: PostgreSQL then finds the CHECK false or fails, and rejects the row either way.
  An `IN` or `NOT IN` with a value the text cannot decide stays undecided, since PostgreSQL resolves one operator for the whole list from a common type of its values.
  It does not evaluate a CHECK on an identity or generated column, which PostgreSQL fills itself: the statement that adds the column refuses, and a record's audit of the values PostgreSQL fills in can accept it, unless the CHECK reads another column.
  A required identity column needs no default, but a required generated column refuses as one without a non-null default, since its expression can give NULL.

- Each pair the static check decides for a CHECK on an added column has an operator for exactly those types in `pg_catalog`, which PostgreSQL searches first unless the search path names it later, so an operator defined elsewhere is not chosen instead.
  So the check refuses, with no finding a record can list, a statement that sets or resets `search_path`, for its session or for sessions that start later: `SET`, `RESET`, `set_config` on `search_path` or on a setting it cannot read, `ALTER ROLE`, `ALTER DATABASE` or `ALTER SYSTEM` `SET`, and a `DO` block or function body that names `search_path`.
  It refuses the same way a statement that names a system catalog as the target of a write, such as an `UPDATE` of `pg_catalog.pg_db_role_setting` or `pg_settings`, which hold the settings sessions start with, or of `pg_operator`, and a write to a name without a schema that starts with `pg_`, which PostgreSQL finds in `pg_catalog` where a catalog has that name and no temporary table does: write the schema of a table that is not a catalog.
  A function's own `SET search_path` clause applies only while the function runs, and stays a refusal a record can accept.
  The check cannot read the search path a migration's session starts with, from its connection and its role and database defaults, and assumes that it does not name `pg_catalog` after another schema.
  It refuses a CHECK on an added column whose type, written without a schema, has the name of a relation or type that the migration creates without a schema or in `pg_temp`, renames one to, or moves to `pg_temp`, since PostgreSQL searches the session's temporary schema, `pg_temp` or `pg_temp_N`, for types before `pg_catalog`.
  Such a relation is a table, also from `CREATE TABLE AS` or `SELECT INTO`, or from `EXPLAIN` with `ANALYZE` on, a view, a materialized view or a foreign table, and such a type is a composite, enum, range, multirange, base or shell type or a domain; after `IMPORT FOREIGN SCHEMA` into `pg_temp`, whose table names the text does not show, it refuses a CHECK on any column whose type has no schema.
  It also refuses a CHECK on an added column that comes after a refused statement other than a CREATE TRIGGER, earlier in the same migration or, unless that statement is a `SET`, in an earlier new migration in version order: once a record accepts that statement, it can change how PostgreSQL reads the CHECK.
  That refusal replaces the evaluator's refusal of a CHECK it cannot decide, and its finding is the `ALTER TABLE` statement's, so a record can accept it after an audit of the CHECK.
  A CHECK the evaluator decides is false for its default stays refused, with no finding a record can list, whatever comes before it; so does a refusal for what the CHECK reads or for its type.

- The static check refuses, with no finding a record can list, two more kinds of statement that its rule for a CHECK on an added column assumes no new migration has.
  One sets or drops the default, changes the type, adds or drops an identity or changes its sequence options, or sets or drops a generated expression, of a column that a new migration adds with a CHECK, in the same statement or later, since the CHECK was read for how PostgreSQL filled the column when it was added; a `SET GENERATED` alone keeps the sequence, and stays a refusal a record can accept.
  It finds the column by its table and column names, in any schema and also after a rename of either, since a name without a schema resolves by the search path and a table keeps its name when it moves to another schema.
  An `ALTER SEQUENCE` in such a candidate refuses the same way, since PostgreSQL picks an identity column's sequence name, which the text does not show, and a sequence change is the same change as the `ALTER TABLE` form.
  The other creates an inheritance child or a partition, or makes a table one: `CREATE TABLE … INHERITS` or `CREATE TABLE … PARTITION OF`, also inside `CREATE FOREIGN TABLE` or `CREATE SCHEMA`, `ALTER TABLE … INHERIT` or `ALTER FOREIGN TABLE … INHERIT`, and `ALTER TABLE … ATTACH PARTITION`.
  The rule reads the default of the table a column is added to, but PostgreSQL also adds the CHECK to each child of that table, and a child that already has a column of that name keeps its own default.
  No table of the daemon's schema has a child or a partition, so the rule holds while no new migration adds one.
  `ALTER INDEX … ATTACH PARTITION` adds no table, and stays a refusal a record can accept.

- The static check refuses an `ALTER TABLE … ADD COLUMN` whose type it cannot show is free of domain constraints, with the statement's finding, which a record can accept after an audit of the type.
  When PostgreSQL adds a column, it checks the column's default, or NULL, against the column's type, but it checks a domain's `CHECK` and `NOT NULL` constraints only against the rows the table holds, and an empty table holds none: a previous daemon's insert that leaves the column out then fails them.
  A type is free of them when it is an array, a type in `pg_catalog`, a serial type, or a built-in type written without a schema.
  A built-in type's name, written without a schema, holds although a domain of that name in `pg_temp` comes first: when the migration's session ends with `DISCARD ALL`, PostgreSQL drops that domain with each column of its type, so no previous daemon inserts into the column.
  A composite or enum type that the migration creates is not free of them, since a statement the check accepts can run code, such as a domain's `CHECK` or the support function of an index's operator class, that renames the type and creates a domain under its name.
  The rule reads a literal default as PostgreSQL's own casts read it: a cast that a migration creates, such as one from `boolean` to an array of a domain whose function runs on each insert, changes `pg_catalog`'s casts, which no record may accept, and no release has one.
  A statement that refuses for another reason, or whose CHECK takes its finding after a refused statement, names these columns in that refusal, so a record takes the finding once.
  Such a statement counts as a refused statement for a later CHECK on an added column, since a domain's `CHECK` runs when the column is added.
  `ALTER TYPE … ADD`, `DROP` or `ALTER ATTRIBUTE` refuses with its statement's finding, since a previous release can cast a row to the composite type.
  A type change of a column, also of one that a new migration adds, refuses with no finding a record can list, since the new type can refuse the column's default, as a shorter `varchar` does.

- The static check refuses, with no finding a record can list, a column that a new migration adds, or a column it renames, when a PL/pgSQL or SQL function of the schema writes the column's name without a table name where PostgreSQL then reads it differently.
  PostgreSQL analyzes such a function's queries when it runs them, and keeps no analysis past a change of a table that they read, so a new column of a table that a query reads is found there first: a PL/pgSQL parameter or variable of that name becomes ambiguous, an SQL function's parameter gives way to the column, and another table's column of that name becomes ambiguous.
  The rule follows where PostgreSQL can see the table's columns from the name: the `FROM` items of the name's own query level, its `UPDATE` or `DELETE` target, and a `MERGE` target outside a `WHEN NOT MATCHED` arm, by the table's name, through `TABLESAMPLE`, or through a subquery or `WITH` query, or a chain of them, whose result holds `*` or `name.*` of it.
  A `WITH` query of the table's name hides the table, a subquery in `FROM` sees no item beside it unless it is `LATERAL`, a `JOIN`'s `ON` sees the two sides of its join alone, and an `INSERT`'s `SELECT` or `VALUES` and a `MERGE`'s `WHEN NOT MATCHED` arm cannot see the target.
  A name in a query level inside one that sees the table refuses too where no level between has a `FROM` item, or where the name is a PL/pgSQL variable, which a column of a level between would already make ambiguous; elsewhere a `FROM` item of a level between can have a column of that name, which the check does not read, so it refuses with the finding `FUNCTION <function> UNRESOLVED FOR <column>`, which a record can accept after an audit.
  The schema's functions are those that the previous release's migrations create and do not drop, by schema, name and argument types, through `RENAME`, `SET SCHEMA` and a schema's `RENAME` or `DROP ... CASCADE`, as the candidate's migrations then change them; a statement that names a function the check cannot match drops none.
  PostgreSQL commits each migration on its own, so the check reads the schema after each one: a refusal comes in the first migration after which the schema holds both the column and the function.

- To apply that rule, the check reads each table's columns from the migrations' `CREATE TABLE`, `ADD COLUMN`, `DROP COLUMN` and `RENAME` statements, by an identity that the table's `RENAME` and `SET SCHEMA` keep: a column name counts when its table has it after a candidate migration and did not after the previous release's migrations, and the columns of a table that the candidate creates with a `CREATE TABLE` without `IF NOT EXISTS`, under a name that no table of the previous release has, do not count.
  A `CREATE TABLE` starts the rule too: a table that the candidate creates under the name of a table of the previous release, which a `DROP`, `RENAME` or `SET SCHEMA` of that table frees, counts each column that the old table lacked, since a function that reads the name then reads the new table.
  The check does not read the columns of a relation that `CREATE TABLE … AS`, a view, a `DO` block or an extension makes, or the columns that a `LIKE` copies into a `CREATE TABLE` (it reads the column definitions written beside the `LIKE`), so a column that it does not read, moved onto a table's name with its relation, starts no refusal of this rule; only the recordable refusal of the statement that moves it, such as a `SET SCHEMA`, remains, and the audit of its record must cover this.
  A `CREATE TABLE IF NOT EXISTS` of a table that the migrations already create changes nothing; for another table, the check cannot tell whether the table exists, so the table's columns count.
  A `CREATE TEMP TABLE` makes a table in `pg_temp`, which does not replace the table of that name that a function reads; the check reads an `ALTER TABLE` without a schema as a change of the table outside `pg_temp`, although PostgreSQL then changes the temporary table, so a column that it adds refuses.
  A previous release's daemon runs the way back of its own migrations, the last paragraph of each header, with the candidate's columns in place, so the rule also reads each function that a previous migration's way back creates again; PostgreSQL reads a PL/pgSQL body only when it runs, so no way back fails for it.
  Such a refusal has the finding `FUNCTION <function> WAY BACK <migration> FOR <column>`, which a record can accept after an audit, since the candidate cannot change a previous release's way back.
  The check reads only the `CREATE FUNCTION` and `CREATE PROCEDURE` statements of a way back, not its `DO` blocks or its other statements, which PostgreSQL runs too, so a name that one of them writes without a table name refuses nothing.
  A name with a qualifier that can name a parameter or variable, the function's name, a block's or a loop's label or a variable, refuses the same way when the nearest query level with a `FROM` item of that name sees the table through it; a PL/pgSQL assignment is read with the subscripts of its target.
  An SQL-standard body (`BEGIN ATOMIC` or `RETURN`) holds names that PostgreSQL resolved when it created the function.
  The author qualifies the name in the function, by a table alias or the function's name that no relation of the query also has, in a replacement that a record accepts, in the migration that adds the column or an earlier one, or names the column otherwise.
  A function whose body runs `EXECUTE` or a `DO` block, in any form of body, does not parse, or is in another language refuses each new column, with the finding `FUNCTION <function> UNREAD FOR <column>`, which a record can accept after an audit of the body.

- Whenever there are new migrations, the Release Packages check runs the previous daemon's store and record tests on its original PostgreSQL schema and again on that schema after applying the candidate migrations.
  It leaves out two tests that new migrations can fail by design, and its output names each one: `TestMigrateAppliesNothingASecondTime` asserts that no newer migration exists, and `TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase` asserts the exact catalog.
  It refuses new or changed test failures and missing test results.
  On the candidate-migrated schema it does not run a subtest, one level below a test, whose name is `<table>.<column>` for a column that a new migration adds with `CREATE TABLE` or `ALTER TABLE … ADD COLUMN`, unless a subtest of that name ran on the untouched schema.
  A previous test can run a subtest for each column of a table and fail the one for a column it does not know, as 49.0.0's `TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement` does, and such a subtest has no untouched result to compare with.
  The check prints each such name as left out, whether or not a subtest of that name runs, since `go test` reports no subtest that its skip pattern leaves out.
  It reports identical failures on both schemas as uncovered cases.
  It ends its comparison with one line that counts and names those tests, subtests and package outputs, or counts 0, and on GitHub Actions a count above 0 is also a warning annotation of the run.
  A parent test and each of its subtests that fails count one each.
  A failure is identical when the test wrote the same output on both schemas, with the result lines of its subtests in name order.
  For a test that fails on both schemas, the comparison keeps every line the test writes: its result lines, the `t.Log`, `t.Error`, `t.Fatal` and `T.Output` lines that start with four spaces, and all panic or timeout output from its first `panic: ` or `fatal error: ` line on.
  It replaces only each run's own database names and the duration of a result line that `go test -json` frames for that test, when the test's result event holds the same duration.
  It drops the `=== RUN`, `=== PAUSE` and `=== CONT` lines of that test, the replay's own markers, testdb's migrated-template line, and, in the package output, the final `PASS` and `FAIL` lines and the sqlcheck summaries.
  It keeps `=== ATTR` and every other framing line.

- The replay overlays the previous daemon's `testdb.RandomName` so that it appends each database name it draws to a file that the replay creates for each package's test process in that run, and no line that a test writes adds a name.
  Such a name matches the other run's name with the same prefix only as a whole identifier: at the start or end of a line, next to a space, a tab or one of `'(),.;:=/?[]`, or as the whole of a double-quoted identifier.
  Any other difference, such as a port, a time in a line the test writes, or a blank line, refuses.
  The hook fails, and so does the name's draw, when `LEGION_ROLLBACK_DATABASES` names no file.
  testdb draws a migrated template's name, `<prefix>_template_<16 hex>`, through `RandomName` before it prints `testdb: migrated template <prefix>`, so the check prints, for each run, how many names the file holds and how many such lines it read.
  It refuses as UNKNOWN when, for one prefix, the file holds fewer names with that prefix and `_template_` than lines, however many other names it holds.
  It judges each package process's file on its own when that process ends, and only then: the comparison after it merges the packages prints the counts and does not judge them again.
  Tests that use the migrated template can exercise SQL assembled at runtime or stored outside Go source.
  The check reports how many passing tests used that template.

- For a local comparison, run `CGO_ENABLED=1 go run ./packages/daemon/cmd/migration-rollback-check <previous-image-commit> <candidate-commit>` from the repository root.
  Without PostgreSQL that run refuses each new index whose check needs the previous release's catalog (a non-unique B-tree or other non-hash index without a predicate or expression key); add `--static` to list those as left to the replay instead.
  Set `LEGION_TEST_PG_DSN` to an isolated PostgreSQL server and add `--replay` before the commit arguments to run the database tests and check index compatibility locally.

- A pull request runs the same check before it merges, in the `Daemon rollback` workflow (`.github/workflows/daemon-rollback.yaml`), and the required `ci` job fails unless each job its merge needs passed.
  As its last step, after the test reports are uploaded, `ci` waits for a run of that workflow for the same pull request number and head commit.
  It judges that run's newest attempt, and waits again when a re-run of the run starts while it reads the result.
  The `plan` job must pass, along with `static check`, `replay from the published release` and `replay of this merge's tests`.
  `ci` reads those job names and the run's title from the merge's copy of the workflow, the copy that the run uses.
  On any other pull request `ci` waits for nothing.
  The script `.github/scripts/ci-daemon-rollback.py` decides which jobs a merge needs.
  For new migrations, `static check` compares the merge with the newest published release it contains, without PostgreSQL, and leaves each index check that needs the previous release's catalog to `replay from the published release`, which runs the release's replay.
  The same merges run `replay of this merge's tests`, which takes the merge as the release before and one fixture migration that changes nothing a test reads as the next release, as the next release's check will.
  A change to the check itself (`CHECK` in `.github/scripts/ci-daemon-rollback.py`, and the step of `ci` that waits for the run) runs all three jobs.
  A change to test-database template setup with no migration change runs none of them.

- On the candidate-migrated run, the replay overlays the previous daemon's `testrollback.Run`, the chain of ways back that its store tests run, so that it first runs the way back of each candidate migration that the previous release lacks, newest first, as an operator rolls back a database that the candidate migrated.
  Before each such way back, it asks the test's database whether `schema_version` records that migration, so it runs none on a database that the candidate never migrated.
  A way back that keeps its migration's `schema_version` row runs once in a test, because the database still records that migration after it.
  A previous way back that copies a table by its live column list then runs after the candidate's ways back have run.
  A candidate way back that fails, or a previous way back that still fails after the candidate's, fails the test on the candidate-migrated run only, and the check refuses it.
  Under `testrollback.Grouped`, the chain only gathers its blocks into one transaction, so no database answers the question: the question and each candidate way back join the group, and the group fails on a database that the candidate never migrated.
  A test that runs the chain on a database that the candidate migrated runs its later steps on the previous release's schema, as after an operator's rollback.
  Every other previous test runs on the candidate-migrated schema as before.
  A test that reads a way back itself, through `migrations.WayBack` or `migrations.WaysBackAbove`, runs it without the candidate's ways back, since it names no database to ask.
  The replay refuses a previous release whose `testrollback.Run` it does not recognize.

- From the output of each test and each package in that replay, the Release Packages check takes out the unindented records that the store's logger and the tree lock write to standard error: the timestamp layout, level and message that the previous releases use, then only `key=value` fields in slog's text form.
  A quoted value counts only in the exact form that `strconv.Quote` writes, as slog does.
  `go test -json` names for such a record whichever test wrote output last, so for each package the check compares the records of all its tests and of its package output as one collection, in any order.
  A record in an output event that names no package would join no package, so the check refuses it as UNKNOWN.
  Each replay of the previous releases holds such records, so when no replay package holds one on either schema, as after a change of the logger's format, the check says UNKNOWN and refuses.
  A record's key is everything after its timestamp, which must be a valid time, with the run's own database names replaced.
  The check looks for those names in each field's value on its own, and in a quoted value after it undoes slog's quoting, where a line break also ends a name, so a name inside `error="database <name> does not exist"` or `error="relation \"<name>\" does not exist"`, or next to a line break in such a value, is replaced too.
  A key that is on one schema more often than on the other refuses, and the refusal prints each such record in full.
  The tree lock writes `tree lock: retrying transaction` with the fields `operation` and `reason` once for each retry of a transaction (`internal/treelock/stats.go:90` in the previous releases), so the number of these records depends on timing.
  From legion-v42.0.24 the record has a third field, `cause`, the text of the error that ended the attempt.
  It compares these records by text alone, the cause included: a text on one schema only refuses, and the check prints the count of each text on each schema.
  Apart from those records, the replay compares no passing test's output: its oracle is the test's own assertions.
  A logger record that a test prints itself, indented, is compared as a line of that test's output only when the test fails on both schemas.
  In the output of a test that fails on both schemas, it refuses any other unindented line, even one that is the same on both schemas.

- Among the records that the check takes out, the store writes five about a transaction whose commit reply was lost (in `internal/platform/pg/commit.go` of the previous releases), which the check names read-committed, unread, watched-committed, watched-aborted and watched-closed in its receipts and refusals; their text holds the server's transaction ID, the number of commit hooks and the errors of the commit and of the read of its status.
  The check takes out a record with one of these messages only when its fields are exactly those that the previous releases write with that message, in that order, and prints the count of each message on each schema.
  Its `transaction` must be a positive decimal number with no leading zero, as PostgreSQL writes an assigned `xid8` as text, and its `hooks` a decimal count with no leading zero, as slog writes `len(hooks)`; a record with any other value stays among the compared records.
  The goroutine that commits writes nothing when the transaction has no ID; otherwise it writes read-committed when its read of the status says committed, nothing when it says aborted, and unread when it cannot say; after unread it starts one watcher, which writes at most one of watched-committed, watched-aborted and watched-closed (the pool closed), and the test process can exit before it writes.
  So on each schema C, the count of read-committed and watched-committed, is the number of lost replies proved committed, and U, the count of unread less those of watched-committed and watched-aborted, is the number left unresolved.
  The check refuses when U is negative or smaller than the count of watched-closed on either schema, and when no number from C to C + U on one schema is also in that range on the other.
  It does not compare the transaction IDs, the hook counts or the errors in these records.

- When changing Bun or a pinned release tool, update its version and digest together.

- Register `pmdoc_comparison_proxy` after the existing `use_repo_rule` declarations in `MODULE.bazel` to preserve its canonical repository name.
  Bazel 8.9 assigns those names in declaration order.
  Moving it ahead of other declarations can rename unrelated repositories and change the input paths of actions that use them.

- When updating `bazel/tools/alpine-tools.lock.json`, push the proposed lock and run **Publish Alpine tools mirror** on `main` with the proposed commit SHA as `lock_sha`.
  If another change updates the lock on `main` first, combine both lock changes and publish the resulting lock before merging.
  If Alpine has removed a pinned APK, supply an HTTPS `archive_url` for a gzip tar archive with the original APK bytes at `files/<sha256>`.
  The publisher verifies each APK against the lock and tags a manifest that retains every digest.
  Check the mirror with `python3 .github/scripts/alpine-tools-mirror.py check` before merging the lock.

- To rebuild the pinned Dispatch test inputs, run **Publish Dispatch CI input archives** on `main`.
  Leave `publish` off to build and validate the archives without creating a release.
  With `publish` on, the workflow creates a single non-latest prerelease named `dispatch-ci-inputs-<commit>`.
  Set the download prefix in `bazel/dispatch_release_archives.bzl` to `https://github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-<commit>/`, including the trailing slash.
  Use the published asset checksums, not the build artifact names.
  Bazel downloads a matching Linux input and fails the fetch if its SHA-256 checksum does not match.
  An input outside the bundle still builds from source.
  The workflow checks that the archive set matches the pinned Dispatch commits and install variants for Linux AMD64 and ARM64.
  It validates each archive's structure, including its source and install tarballs and Go module ZIPs.

- After a merge of `main` that touched `bun.lock`, take one side whole, and commit what `bun install` writes only when it holds just the lines the change explains, `lockfileVersion` has not moved and no entry names a registry other than npm's (`README.md`, "Development").

- A package that code imports goes in the manifest of the workspace whose directory holds the importing file, and code under `scripts/` takes it from `scripts/package.json`; an inline `bun -e` that imports one runs from that workspace's directory.
  The root `package.json` lists no runtime dependency and pins `@types/bun` to one exact version: Bun's isolated install links into a workspace's `node_modules` only what its own manifest lists.

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
