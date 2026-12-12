# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel test //:gazelle_diff                                         # check every Go package's BUILD.bazel is the one Gazelle writes, and print the diff (always executes)
bazel/affected.sh origin/main HEAD                                 # test targets bazel-diff reaches from base to head (hashes both commits, stores nothing between runs)
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
`ci.yaml`'s `lint` job runs `//:gazelle_diff` through its always-run `//:lint_checks` suite, and runs `bazel/test-inventory.sh` on every non-draft run, failing on drift.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.

A Bun target with `git_index = True`, for tests that ask git which files the checkout tracks, makes that copy a git repository whose index holds each copied file the checkout's index holds.
A link the checkout tracks is that link again in the copy, so the index holds it as the checkout's does, and no file of a linked directory is tracked there; every other declared file keeps the bytes copied from the worktree, not the bytes git added.
`git_index` never goes with `checkout = True`, which runs in the checkout and makes no copy: `bazel/bun/defs.bzl` and `bazel/bun/runner.sh` refuse the pair.
`bash bazel/bun/runner.test.sh` exercises this copy and the conflicting-option refusal on fixture repositories without starting Bazel or installing dependencies.

A test that invokes the host `go` needs a writable Go build cache (`GOCACHE`).
`packages/daemon/internal/textcheck`'s `TestMain` keeps a writable inherited cache.
When an inherited absolute `GOCACHE` cannot be written, it creates an owned cache below `os.TempDir()` (which follows `TMPDIR`) and removes it after the tests.
The package's `no-sandbox` parts keep their warm writable cache.
Unset, relative, or `off` settings remain Go's to handle.

`//packages/daemon/internal/textcheck:textcheck_claims_planted_test` runs the planted claims checks in the sandbox, with `data = []` removing only the base target's broad runtime repository data.
`go_test_part` keeps the complete test sources and dependencies as inputs, along with the package's `all_files` and `//:bazel_pins`.

Whole-tree source inputs (`//:tree`) omit Git administration, which source scanners do not need.
`REPO.bazel` ignores an ordinary clone's root `.git` directory; root `//:all_files` excludes a linked worktree's root `.git` pointer file.
That exact file exclusion leaves `.gitignore`, `.gitattributes`, and every tracked source file eligible.

The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`skills/legion-worker/references/tools.md`).

## Native graph query records

`bazel/bazel_patterns.py` is the shared query boundary for the graph checks.
Its default backend is live; `BAZEL` still names the executable.
To record the requests a check actually makes, set `BAZEL_PATTERNS_BACKEND=record` and `BAZEL_PATTERNS_STAGING` to an absolute directory, then run the check normally.
Each completed request publishes `<staging>/<sha256>/request`, `status`, `stdout`, and, for a native refusal, `stderr`.
The key covers canonical JSON of the tool, ordered arguments and exact input text, not the executable wrapper or temporary query-file path.
Repeating a request still runs it live and refuses changed answer bytes.

`closures()` in `.github/scripts/ci-bazel-jobs.test.sh` requests `--output=graph --nograph:factored --order_output=full` for deterministic native node and edge traversal.
This is Bazel formatting, not postprocessing: recording does not sort, rewrite or normalize stdout bytes.
Complete DOT byte stability, including conditional annotations, still needs A/B proof with pinned Bazel 8.9.0.

The workflow graph's pin check first requests the union of its existing native `rdeps` expressions as an unfactored graph with full ordering and `--graph:node_limit=-1`.
It reads explicit nodes and edges, projects each pin's holders through those native edges, and intersects them with the original test or job universe.
A missing holder, unusable DOT answer or native query refusal takes the existing per-pin and per-job diagnostic paths.
Invalid or missing record/backend inputs still propagate as errors rather than entering that native-refusal fallback.

To replay, unset `BAZEL_PATTERNS_STAGING`, set `BAZEL_PATTERNS_BACKEND=replay` and `BAZEL_PATTERNS_RECORD` to the record directory relative to the check's working directory, then run the same check.
The replay path cannot be absolute or contain `..`.
Replay starts no Bazel or Git process; a missing request or invalid entry is an error, never an empty answer or a native refusal.

Python callers use `query_lines(text, output="label", options=())` for stripped nonempty lines or `query_output(...)` for unstripped text lines.
`rule_attr_options(attrs)` requests only the named rule attributes without source locations; `require_rule_attrs(rule, names)` refuses a missing attribute object while accepting one with an empty native value.
`QueryFailed.stderr` retains raw refusal bytes; `git_ls_files()` returns Git's native quoted inventory as text.
Shell callers use `python3 bazel/bazel_patterns.py query --output=package -- //...` or `python3 bazel/bazel_patterns.py ls-files` for exact raw stdout.
The CLI preserves native refusal stdout, stderr and exit status; backend failures exit 70 and must not enter a native-refusal diagnostic fallback.
Recording accepts Bazel exits 0, 3 and 7; interruption, resource, environment, internal and unknown exits fail recording instead of publishing a refusal.
`bash bazel/bazel-patterns.test.sh` tests these boundaries without starting Bazel; an optional `Boundary.test_<name>` argument selects one case.

`bash bazel/graph-records.sh prepare <checker> <destination> <H>` records only the named checker and its HEAD request.
The checker names and their commands are defined once in `GRAPH_AUDIT_COMMANDS` in `bazel/graph_records.bzl`.
The destination's parent must exist; preparation publishes the destination atomically and refuses to replace an existing directory.
For separate preparations that feed replay, use `<parent>/<checker>` as each destination.
`bash bazel/graph-records.sh prepare-all <parent> <H>` creates the parent if needed and uses the same preparation for each checker, publishing under `<parent>/<checker>`.
Each checker has its own staging directory and publication; a later preparation failure does not remove earlier published checkers.
Both forms require HEAD to equal H and no staged or unstaged tracked changes before each checker.
Semantic findings do not fail preparation, but setup, recording and gate failures exit 4 (incomplete); an unknown checker exits 2 (usage).
After replay, `bash bazel/graph-records.sh verify <H>` checks HEAD and tracked state again.

`bash bazel/graph-records.sh run [--timeout <seconds>] <checker> <invocation-directory> <H> -- <native argv...>` runs one checker that the caller already selected: preparation, the native command, then the final gate.
The caller passes the native command's complete argv, as the existing invocation builder made it; the helper selects no target and adds no Bazel flag.
The invocation directory may already hold the caller's request and native output paths.
The helper creates `<invocation-directory>/records`, prepares `records/<checker>` there, runs the native argv, and then runs `verify <H>`, also after a nonzero native exit.
A directory that already holds `records` is refused with exit 4, so a repeated invocation leaves the earlier evidence as it was.
A failed preparation starts no native command.

Preparation and both gates never see `GRAPH_AUDIT_RECORDS` or `GRAPH_AUDIT_HEAD`, even when the caller sets them.
Only the native command gets them: `GRAPH_AUDIT_RECORDS=<invocation-directory>/records` and `GRAPH_AUDIT_HEAD=H`.
The native command keeps the caller's working directory and every other variable of the caller's environment, and its argv names its own output base.
No deadline, elapsed time or remaining time reaches its argv, its environment, the records or the test configuration.

`prepare.exit`, `native.exit` and `verify.exit` in the invocation directory hold the exit status of each step that finished.
A step that did not start, or that was running when the helper itself got a signal, has no file; a native command that could not start has no `native.exit`, and the final gate still runs.
A step's command that a signal ended while the helper got none keeps its status as Python reports it, the negative signal number, as in `-9`.
These files record what ran; they are no verdict and no cache.
The exit status is the native command's when that is nonzero, so a final gate that is incomplete never hides a native failure.
Otherwise it is 4 when preparation or the final gate is incomplete, and 0 when all three steps passed.
Native BEP, compact logs and test results stay the only record of whether a test failed; the helper writes, merges and reads none of them.

For CI graph unit/legs, `.github/actions/bazel-test` keeps the requested labels in `targets.txt` and copies the invocation builder's successful NUL-delimited arguments into `argv`.
It requests the native `bep.json`, `execution-log.binpb.zst` and `profile.json.gz` in the same `$RUNNER_TEMP/bazel-test/<job>-<unit>-<leg>` directory.
After the helper ends, the action copies each of `prepare.exit`, `native.exit` and `verify.exit` that exists from the sibling `<job>-<unit>-<leg>.graph` directory into `graph/` of the uploaded directory, and exits with the helper's status; the records stay in the `.graph` directory, outside the upload.
The action uploads that directory as `bazel-bep-<job>-<unit>-<leg>` after native success or failure.
Ordinary legs keep their existing arguments and evidence paths.

With `--timeout <seconds>`, the caller's bound for the whole check, the helper execs GNU `timeout -k 1 <seconds>` around all three steps.
Without it the helper adds no timer; in CI the step's `timeout-minutes`, or the job's when the step has none, bounds the check.
Each `graph_audit_test` target sets its own Bazel `timeout` in its `BUILD.bazel`, no shorter than that step or job limit.
Start the helper as the leader of a process group the caller owns, as `bazel/prepush.sh` starts each child.
The exec keeps that process, so GNU timeout's own `setpgid` changes nothing and its signals reach the same group as the caller's `killpg`.
When the bound ends the check, GNU timeout's status (124, or a kill one second later) means incomplete unless the native result files show a failure; a `native.exit` written before it stays.
On SIGTERM, SIGINT or SIGHUP the helper waits for the running step's command, starts no other step, and ends by the same signal.
A caller can run another invocation, in a fresh directory, after any nonzero exit.

The external repository copies raw `<checker>/<request-key>/{request,status,stdout[,stderr]}` files to declared inputs, refuses dot-entries at each copied depth and retains no producer path or symlink.
Each graph replay target selects only its checker's records below the declared repository root marker.
The runner creates a writable `GOCACHE=$TEST_TMPDIR/gocache` for each replay.
The inherited host build cache can be read-only in the sandbox; even `go list -e -find` can then exit successfully while omitting test files after a cache permission error.
Go's native build-cache behavior stays enabled, and module-cache inputs remain inherited.
The runner checks the recorded HEAD against `GRAPH_AUDIT_HEAD` before starting the checker.
Missing records still fail replay; records from another checker cannot supply them.
`bash bazel/graph-records.test.sh` covers preparation, `run` with and without its bound, cancellation and replay, with isolated Git fixtures, a stand-in Bazel and a stand-in native command.
