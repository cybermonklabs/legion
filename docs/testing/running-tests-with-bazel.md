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

A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.

Whole-tree source inputs (`//:tree`) omit Git administration, which source scanners do not need.
`REPO.bazel` ignores an ordinary clone's root `.git` directory; root `//:all_files` excludes a linked worktree's root `.git` pointer file.
That exact file exclusion leaves `.gitignore`, `.gitattributes`, and every tracked source file eligible.

The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`skills/legion-worker/references/tools.md`).
