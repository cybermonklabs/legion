# Contributing to Legion

`README.md` has the commands that build and test the repository.
The `AGENTS.md` at the root and beside most packages holds the rules for working in that part.

## Pull requests and merging

- Write the pull request's title as a conventional commit subject:
  `main` takes squash merges, and the title becomes the commit's subject.
  Merge through a pull request.
  `ci` is the required check for `main`.

- On a pull request, the required `ci` job runs the changed modules' vet checks and each changed Bazel package's small, non-manual tests.
  The comparison base's `.github/scripts/ci-required.py` selects those tests and prints each label it omits because that test fails on `main`.
  For a change in `packages/contracts`, `packages/envoy-client` or `packages/pi-shared`, which both Oh My Pi plugins bundle, it selects each plugin's `bun_test_schemas_at_import` too.
  It also selects the write-fence model, `formal_model_dispatch_fence`, for changes to its implementation, model or configuration.
  A change to a Markdown file directly under `.dispatch/architecture` selects `//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test`, which checks that the notes contain only front matter.
  For a change to a package under `packages/envoy`, where the broker's Go source lives, it also selects `//docs/site:broker_reference_test` and `//docs/site:broker_refusals_test`, which run the broker reference generator, `packages/envoy/cmd/cipher-refgen`, on that source.
  A change in a package of `packages/envoy`, but not in one of `packages/envoy/infra`, also selects `//packages/envoy/checks/dead-code:deadcode_test`, since any program there can call Dispatch's server, and the tests of `//packages/envoy/checks/subject-order`.
  A change in a package of that server, under `packages/envoy/cmd/dispatch` or `packages/envoy/internal/dispatch`, also selects `//packages/envoy/checks/dead-code:unused_test`.
  A change to `BUILD` or `BUILD.bazel` also selects `//:gazelle_test`, and so does a change to a path that `GAZELLE_INPUTS` in the comparison base's `.github/scripts/ci-required.py` names, a change to a Go source outside its package's `testdata` directory, or a file added to or deleted from a directory whose file names Gazelle reads for a Go package.
  The selector also lists `//packages/envoy:edited_migrations` and `//packages/envoy:squawk_migrations` once each on every pull request, even when the changed packages already select them.
  When the step has the `build-service` environment's `BUILD_SERVICE` secret and an OIDC token, it also lists the docs site's checks, `//docs/site:typecheck` and the medium `//docs/site:build`, on every pull request that is not a draft, because they read sources from most of the repository.
  GitHub gives that secret to no pull request from a fork or from Dependabot, so the selector does not list them there; a change in `docs/site` still selects that package's small tests, the typecheck among them.
  The build service's cache holds their inputs; without it, building those inputs on the runner would add about nine minutes to each run, so the job leaves the docs site build to the docs workflow on `main`.
  `//docs/site:build` carries `no-remote`: it runs on the runner, reads its inputs from the cache and stores no result there.
  The merge bot's staging pushes add none of these checks.
  A changed changelog entry, `.changes/unreleased/<entry>.yaml`, selects `//:changelog_fragments_test` and not its package if the comparison base's `.github/changelog-packages` names the package and the entry is a regular file before and after the change, where it exists.
  Each other changed path still selects its own package.
  A mapped package need not exist yet.
  Once it exists, the selector queries its tests on the base and the merge, even when only the implementation changed.

- `RELATED_TESTS` in the comparison base's `.github/scripts/ci-required.py` names the tests that the selector guards against removal: the write-fence model, the two broker checks, and the others it lists.
  The selector compares each of them that a change selects and, for a change to a `.bzl` file, all of them, without running those that the change does not select.
  A change that removes or renames one that the selector compares fails the check, as a demotion does, also while `KNOWN_FAILURES` lists it: first merge a selector that no longer names it, or get an exception for the exact label in `DEMOTION_EXCEPTIONS` reviewed and merged separately on `main`.

- Remove a label from `KNOWN_FAILURES` with its repair.
  That change's own run still omits the label, because the comparison base's list holds it, so run that test by hand, for example `bazel test <label>`, and give the result in the pull request.
  When one of the checks that the selector adds to every pull request fails on `main`, take it out in a change that only adds its label to `KNOWN_FAILURES` and changes nothing else: for such a change, the selector also reads that list from the tested merge, so the change passes without the check.
  While `KNOWN_FAILURES` lists such a check, a change that removes or renames it fails the check: first merge a selector that no longer adds it to every pull request.

- For some large selections, `prepare-packages` divides that work among `package-part` jobs.
  The required `ci` job checks their results against its own selection of the same merge.
  The first `package-part` job, or `ci` when the plan has no parts, checks the test inventory against the comparison base with the base's checker.
  To repeat a split run, rerun all jobs.
  Results from an earlier attempt cannot complete a later one.
  A rerun of all jobs tests the head merged into the target branch's current tip, unless that merge conflicts or changes `.github/workflows/ci.yaml`, whose first-attempt copy a rerun runs; `prepare-packages` names the merge it tests, and after a `ci.yaml` change it says to push a new head.

- A push to a pull request cancels the first attempt of `ci` on the head it replaced, also when the new head conflicts with the base and GitHub starts no run for it.
  A reopen or a ready for review of the same head starts a new first attempt and cancels the older one.
  A push leaves the first attempt of `Full CI` running, and a later first attempt replaces it only if the larger tests start.
  A rerun and a merge bot staging run are never cancelled this way.
  GitHub does not promise to deliver two pushes in order.
  If a push's cancel arrives after a later push has restored the head it replaced, it cancels that head's new `ci` run, and the head shows only a cancelled `ci`: rerun all jobs.
  If it arrives before the old run starts, or GitHub sends no push event for it, the old run goes on to its end.

- A draft that is marked ready runs `ci` on the merge that GitHub stored at its last push or reopening, which can stand on an older `main`.
  If that `main` does not build and no push is due, close the draft and reopen it, read the first parent of `refs/pull/<n>/merge`, and mark it ready once that parent is the `main` you need.

- The separate `Full CI` workflow runs the changed packages' larger tests without the omissions of the required `ci` job.
  It does not block merging.
  It leaves out the shards of the daemon test (`RUNNER_BOUND` in `.github/scripts/ci-larger-parts.py`): one GitHub runner cannot finish them, so the job warns that they are not judged and need the build service.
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
  The full suite checks these cases after each merge.
  A change to shared Bazel configuration, or configuration whose inputs cannot be determined, selects all targets.
  Tests that run outside the sandbox must also declare every input they read.
  The merge bot tests a group by pushing it to `automation/merge-bot/<staging>/<n>`; `ci` runs on that push and compares the group with the `main` commit the group is built on.
  For a push to `main`, the `select` job of `main-cache.yaml` compares the new tip with the latest successful run of that workflow in its first-parent history that has the inventory inputs.
  If none is found, it checks the inventory against the previous tip and selects all targets.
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
  The GitHub `ci` job builds and tests locally on its runner without restoring a Bazel repository cache.
  The build service runs the full suite.
  Releases do not wait for these GitHub checks.
  Run a named Go test yourself with [the daemon Go build Job](scripts/e2e/docs/daemon-go-job.md).
  Run a Bazel test label yourself with `"$LEGION_REMOTE_TEST" --ref <commit> --bazel <label>`, the deployment's runner that `README.md` names under "Development".

- `Full CI` runs when a pull request is opened or marked ready for review, or when the `full-ci` label is added to a pull request that is not a draft, and not on each later push.
  A run of it holds a GitHub-hosted runner for most of an hour, and the organisation runs at most 360 hosted jobs at once, so a run of it on every push leaves the required `ci` check waiting for a runner.
  To get it for a later head, add the `full-ci` label; the run removes the label, so the next add starts another run, and if the label stays (the run's log warns), remove it and add it again.
  A run starts no tests when an earlier `Full CI` run of the same merge commit of the head and base is still running or has a result, and its log names that run.

- Every tracked path has a `quality-class` in `.gitattributes`.
  Lint and format checks use Bazel test targets.
  `//:gazelle_test` reads the whole tree to check that its Go build files are current.

- New runnable Bazel tests must be `small` with an effective timeout of `short`, no deadline above 60 seconds, and at most one shard.
  The inventory check compares `bazel/test-size-exceptions.tsv` and the rule graph with their counterparts at the comparison base.
  An unchanged violation at the comparison base is a warning; an added or increased violation fails.
  Remove or lower exceptions as tests get smaller.
  An unchanged row for a removed target or a Go case that no longer runs warns instead of failing.
  A new Bazel target or Go case cannot inherit a budget from a stale row of the same name.
  When moving an exception, name the removed base row in the fifth column, `from`.
  Only one replacement may use that row.
  The replacement stays within the row's limits and the budget its runnable test had at the base.
  It refuses increases to the CI limits in `.bazelrc` and to each CI Bazel test command's effective limits.
  Without a command-line pin, `--config=ci` uses `.bazelrc` and other commands use Bazel defaults.
  Test deadlines must fit those limits.
  If committed checker files change, the comparison base's checker runs on both committed trees concurrently.
  For comparisons from `2121ea967` that include `face9e6d2`, both replays use the latter commit's verified `bazel/slow_tests.py` for moved shards.
  That rule charges each extra shard to a removed or shortened test.
  Neither replay reads the candidate's checker.
  Before the candidate's checker starts, the comparison saves new findings from the base checker.
  A new finding from either checker fails the check.
  Run `LEGION_BASE_SHA=<commit> bash bazel/check-inventory.sh` to compare with that commit and check changes to the checker.
  Run `bazel/test-inventory.sh` without a base to check the current tree without comparing exceptions.

- A change worth a changelog line adds a changie fragment to each package it changes that `.github/changelog-packages` lists, and never edits a `CHANGELOG.md`:
  a release renders the fragments into its notes.

- A change to the daemon API (`packages/daemon/internal/api`, mirrored in `packages/contracts/src/legion-api.ts`) adds one contract entry and edits no contract number:
  `bash scripts/daemon-contract-entry.sh <slug>` writes `packages/daemon/internal/api/contract_<id>_<slug>.go`, whose id is the UTC second the script ran, and the change writes there the entry's text (what it does to the contract, and why) and every row it adds to a table the daemon serves from.
  Then `go test ./internal/api -update`, run in `packages/daemon`, writes the entry's fixture, `packages/contracts/fixtures/daemon-api/contracts/<id>_<slug>.json`.
  Run this one command in your checkout, because [the daemon Go build Job](scripts/e2e/docs/daemon-go-job.md) cannot pass `-update` to the test and writes no file into your checkout.
  Run the tests of `./internal/api` with the Job.
  A build's contract number is 275 plus its count of entries, and an entry's number is 275 plus its place in the order in which `main` merged the entries, an order the release and worker-image builds write into `legion`.
  `legion version --contracts` prints each entry's number in the build it runs from.
  So a pull request, a document or a changelog fragment names a new entry by its id, and the contract check refuses a numbered entry added to `internal/api/version.go`.
  A merged entry and its fixture are never renamed or deleted, and a change of what an entry means, a revert among them, is a new entry.
  An entry that changes a key another entry added must follow that entry: its branch stacks on the other's branch, and where its id is the earlier of the two, the script is run again for a new id.

- Release Packages checks daemon archives, worker images, and distribution images before publication, including commit-tagged test images from manual runs.
  The check compares the selected source with the previous published `legion-v*` release and refuses an image built without that release's history.
  A manual run whose source lacks that release names the newest published release that the source contains in `rollback_target`; the check then compares with that one alone.
  Among new migrations, it refuses drops or renames of tables and views, column drops or renames used by the previous build, type changes, constraints that could reject earlier writes, and statements it cannot classify.
  It reports the migration and affected object, earlier query, or unsupported statement.
  A compiled-in record in `packages/daemon/cmd/migration-rollback-check/accepted.go` accepts only the trigger and foreign-key refusals it lists for the one migration it names,
  printing each with the record's reason, only at its recorded SHA-256 and against the previous releases its audit read,
  and for a release of main, whose reserved `legion-v*` tag points at the candidate, a record whose file the candidate lacks fails the check, even when the candidate adds no migration.
  Any other build, such as a test image of a branch that left main before the recorded migration, ignores such a record, since a record applies only to a file at its path with its SHA-256.
  The static check reads SQL string literals and Go constant expressions it can resolve within each package.
  It refuses data writes in new migrations because replay applies the migrations before the tests seed their rows.
  It accepts only literal defaults when adding columns because evaluating an expression can change existing state.
  It refuses expression and partial indexes in new migrations because the key or predicate can reject an earlier write.
  For a new non-unique B-tree index on an existing table, replay checks the previous catalog for a byte bound on each key and included column.
  It refuses an index whose combined width can exceed PostgreSQL's B-tree limit or whose column widths the previous catalog cannot bound.
  For tables the previous daemon already has, plain hash indexes may pass because their stored keys have fixed width.
  Replay refuses other non-B-tree access methods on those tables.

- Whenever there are new migrations, the Release Packages check runs the previous daemon's store and record tests on its original PostgreSQL schema and again on that schema after applying the candidate migrations.
  It refuses new or changed test failures and missing test results.
  It reports identical failures on both schemas as uncovered cases.
  A failure is identical when the test wrote the same output on both schemas, with the result lines of its subtests in name order.
  For a test that fails on both schemas, the comparison keeps every line the test writes: its result lines, the `t.Log`, `t.Error`, `t.Fatal` and `T.Output` lines that start with four spaces, and all panic or timeout output from its first `panic: ` or `fatal error: ` line on.
  It replaces only each run's own database names and the duration of a result line that `go test -json` frames for that test, when the test's result event holds the same duration.
  It drops the `=== RUN`, `=== PAUSE` and `=== CONT` lines of that test, the replay's own markers, testdb's migrated-template line, and, in the package output, the final `PASS` and `FAIL` lines and the sqlcheck summaries.
  It keeps `=== ATTR` and every other framing line.
  The replay overlays the previous daemon's `testdb.RandomName` so that it appends each database name it draws to a file that the replay creates for each package's test process in that run, and no line that a test writes adds a name.
  Such a name matches the other run's name with the same prefix only as a whole identifier: at the start or end of a line, next to a space, a tab or one of `'(),.;:=/?[]`, or as the whole of a double-quoted identifier.
  Any other difference, such as a port, a time in a line the test writes, or a blank line, refuses.
  The hook fails, and so does the name's draw, when `LEGION_ROLLBACK_DATABASES` names no file.
  testdb draws a migrated template's name, `<prefix>_template_<16 hex>`, through `RandomName` before it prints `testdb: migrated template <prefix>`, so the check prints, for each run, how many names the file holds and how many such lines it read.
  It refuses as UNKNOWN when, for one prefix, the file holds fewer names with that prefix and `_template_` than lines, however many other names it holds.
  It judges each package process's file on its own when that process ends, and again after it merges the packages.
  Tests that use the migrated template can exercise SQL assembled at runtime or stored outside Go source.
  The check reports how many passing tests used that template.
  For a local comparison, run `CGO_ENABLED=1 go run ./packages/daemon/cmd/migration-rollback-check <previous-image-commit> <candidate-commit>` from the repository root.
  Set `LEGION_TEST_PG_DSN` to an isolated PostgreSQL server and add `--replay` before the commit arguments to run the database tests and check index compatibility locally.

- From the output of each test and each package in that replay, the Release Packages check takes out the unindented records that the store's logger and the tree lock write to standard error: the timestamp layout, level and message that the previous releases use, then only `key=value` fields in slog's text form.
  A quoted value counts only in the exact form that `strconv.Quote` writes, as slog does.
  `go test -json` names for such a record whichever test wrote output last, so for each package the check compares the records of all its tests and of its package output as one collection, in any order.
  A record in an output event that names no package would join no package, so the check refuses it as UNKNOWN.
  A record's key is everything after its timestamp, which must be a valid time, with the run's own database names replaced.
  A key that is on one schema more often than on the other refuses, and the refusal prints each such record in full.
  The tree lock writes `tree lock: retrying transaction` with the fields `operation` and `reason` once for each retry of a transaction (`internal/treelock/stats.go:90` in the previous releases), so the number of these records depends on timing.
  From legion-v42.0.24 the record has a third field, `cause`, the text of the error that ended the attempt.
  It compares these records by text alone, the cause included: a text on one schema only refuses, and the check prints the count of each text on each schema.
  The store writes five records about a transaction whose commit reply was lost (`internal/platform/pg/commit.go:435`, `:442`, `:542`, `:546` and `:549` in the previous releases), and their text holds the server's transaction ID, the number of commit hooks and the errors of the commit and of the read of its status.
  The check takes out a record with one of these messages only when its fields are exactly those of that line, in that order, and prints the count of each message on each schema.
  Its `transaction` must be a positive decimal number with no leading zero, as PostgreSQL writes an assigned `xid8` as text, and its `hooks` a decimal count with no leading zero, as slog writes `len(hooks)`; a record with any other value stays among the compared records.
  The goroutine that commits writes nothing when the transaction has no ID; otherwise it writes `:435` when its read of the status says committed, nothing when it says aborted, and `:442` when it cannot say; after `:442` it starts one watcher, which writes at most one of `:542` (committed), `:546` (aborted) and `:549` (the pool closed), and the test process can exit before it writes.
  So on each schema C, the count of `:435` and `:542`, is the number of lost replies proved committed, and U, the count of `:442` less those of `:542` and `:546`, is the number left unresolved.
  The check refuses when U is negative or smaller than the count of `:549` on either schema, and when no number from C to C + U on one schema is also in that range on the other.
  It does not compare the transaction IDs, the hook counts or the errors in these records.
  Apart from those records, the replay compares no passing test's output: its oracle is the test's own assertions.
  A logger record that a test prints itself, indented, is compared as a line of that test's output only when the test fails on both schemas.
  In the output of a test that fails on both schemas, it refuses any other unindented line, even one that is the same on both schemas.

- A new table may carry triggers and foreign keys, which only the replay can accept; without the replay, the rollback check refuses each one that no compiled-in record lists.
  The replay still judges a trigger or foreign key that a record lists, and prints its refusal of one with the record's reason in place of failing.
  The replay accepts them only when it finds no way for the previous release to reach the new table, within the limits below.
  The previous catalog must have no relation or type, in any schema, with the new table's name or a name that PostgreSQL gives to the table's indexes, array type, sequences, or constraint indexes.
  The previous release's shipped SQL and the previous catalog's functions and rules must not name the new table or run dynamic SQL.
  A foreign key to a table the previous daemon has passes only when that SQL and those functions and rules run no DELETE, TRUNCATE, or MERGE on that table or on a table whose deletes or key updates cascade into it, no TRUNCATE on any table it references, and no UPDATE of a referenced or cascading key.
  A foreign key of the referenced table to itself, or a cycle of foreign keys back to it, counts as a table whose updates cascade into it.
  An older statement that names a table without its schema counts against every table of that name.
  The shipped SQL is what the Go code of each package the previous release's images build sends to PostgreSQL, and the files those packages embed; `_test.go` files are left out, and every build tag counts.
  Those packages are the `package main` packages that the `go build` and `go install` lines of the previous release's Dockerfiles compile, and each package they import through the module or a module its go.mod maps to a local directory; when the check cannot read that set, every `package main` of the module counts.
  When an import of the module matches no package, the scan reads every non-test package.
  A call sends SQL when it is a pgx connection, pool, transaction, or batch method, a `database/sql` call, a method of such a name on a value whose type the check cannot resolve, a function of the source that passes its argument on to one, or an os/exec run of psql, of another SQL client, or of a command wrapper that can run one; a `database/sql` handle that `sql.Open` makes with a constant driver name other than PostgreSQL's sends none.
  A program, or an argument of one, that an environment variable or a field of a decoded message gives is outside the check, and the job log lists it under Not proven; the SQL the release builds around it still counts.
  The scan follows each value a call sends to the constant strings it can be (constants, concatenations, `fmt.Sprintf` with a constant format, joins of lists it reads in order, the branches that assign it, the arguments of each call, and the embedded files `fs.ReadFile` reads), and a value it cannot follow refuses at its file and line.
  A function's result is read with each call's own arguments, up to 12 calls deep; the scan follows values to a fixed point, and after 30 rounds it stops following a value that still grows.
  Such a value refuses each call whose reading reaches it; a list's written elements and an append's room reach it only when its type can hold a list of strings or functions, and every call refuses when a value whose type can hold a function decides which functions a call of a function value reaches.
  A string, or a list of strings, that code builds from itself (such as `x = "a" + x`) stops after four values: in place of the next one, the string refuses where code builds it, and the list counts its elements in no order.
  A loop that builds a string, or a local list of strings, from its own value is unrolled in order over a list literal or a package list the source only reads.
  In such a loop, a `continue`, `break`, `return` or `goto` takes only its branch where the scan can compute the condition exactly (from constants, the element's index, or a field of the element's struct literal that only struct literals set), and either branch otherwise.
  In a function with a `goto`, such a string refuses, and such a list counts its elements in no order.
  A list a loop appends to reads in order only where the scan can place each append before the read and no other append writes into its room; elsewhere its elements count in no order.
  A list that `make` sizes to a list literal's length, and that a range over that literal fills by index, reads in order after the loop when the loop's body has no branch statement and nothing else writes the list.
  The elements of a list or map refuse where code can change it after its literal: a store to an element through any name that holds it, an element's address, a copy, sort or slices call, an append into its room (two appends onto one list with room write each other's elements), a field that code outside the source or a decoding call can set, or code the check cannot see that reaches it.
  A value converted to an interface type, or given to a function value or to code the check cannot see, counts as reachable from that code; a read that can give a zero value (a missing map key, a closed channel, a list's room past its length, a variable or field no assignment sets) counts that zero value.
  A value a function of the exact shape `"'" + strings.ReplaceAll(s, "'", "''") + "'"` quotes reads as a string literal, unless the previous release can leave `standard_conforming_strings` off: a SET, connection string, or pool setting of off, or a list of settings that says a pooled connection can carry it off.
  A value a function of the exact shape ``"E'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"`` writes reads as an escape string literal, whatever `standard_conforming_strings` is.
  The scan leaves out an embedded migration only when the database it migrates records that exact version, and the same checksum or text where its `schema_version` keeps one.
  For `internal/store/migrations`, that database is the store template; for `internal/agentsession/sessionlog/migrations`, it is a harness database that the replay builds from the previous release's sessionlog migrations.
  The scan splits each string a call sends into the statements PostgreSQL would run and refuses each piece it cannot parse; in an embedded file that no call sends, it skips prose and psql meta-commands.
  It counts a table as named only where the parser sees a table reference, not inside a string such as `nextval('name')`; the name check on every relation and type covers that case for the new table's own names.
  A catalog function or rule body that does not parse refuses, and the catalog scan does not read aggregates or the `_RETURN` rules of views.
  The replay also refuses such a foreign key when one of those keys is a generated column, when a BEFORE UPDATE trigger on the referenced table or a cascading table can change one of them (by assigning NEW or OLD, or by running a CALL), or when a view, rule, partition, or inheritance reaches those tables' rows under another name.
  The replay refuses a trigger on a table the previous daemon has, and the check refuses a trigger function unless it is a plain `CREATE FUNCTION ... RETURNS trigger`.
  The job log names each accepted trigger and foreign key with the evidence: what it read, the BEFORE UPDATE triggers it judged harmless, and the catalog writes there that change only other columns.
  A refusal names the statement and the referenced table, then the older write it found, at the previous build's file and line or at the function or rule that runs it, or else the catalog object that reaches the table.

- When changing Bun or a pinned release tool, update its version and digest together.

- To rebuild the pinned Dispatch test inputs, run **Publish Dispatch CI input archives** on `main`.
  Leave `publish` off to build and scan the archives without creating a release.
  With `publish` on, the workflow creates a single non-latest prerelease named `dispatch-ci-inputs-<commit>`.
  Set the download prefix in `bazel/dispatch_release_archives.bzl` to `https://github.com/cybermonklabs/legion/releases/download/dispatch-ci-inputs-<commit>/`, including the trailing slash.
  Use the published asset checksums, not the build artifact names.
  Bazel downloads a matching Linux input and fails the fetch if its SHA-256 checksum does not match.
  An input outside the bundle still builds from source.
  The scan checks named terms in binary and text files, including the public dependencies.
  It applies the hostname and proper-noun heuristics only to this repository's source.

- After a merge of `main` that touched `bun.lock`, take one side whole, and commit what `bun install` writes only when it holds just the lines the change explains, `lockfileVersion` has not moved and no entry names a registry other than npm's (`README.md`, "Development").

- A package that code imports goes in the manifest of the workspace whose directory holds the importing file, and code under `scripts/` takes it from `scripts/package.json`; an inline `bun -e` that imports one runs from that workspace's directory.
  The root `package.json` lists no runtime dependency and pins `@types/bun` to one exact version: Bun's isolated install links into a workspace's `node_modules` only what its own manifest lists.

- Deploys come only from main: a fix a deployment needs merges to `main` and ships in the next release, and no long-lived integration or deployment branch is kept.
