# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

CI chooses its tests from the Bazel graph alone; no other list of targets exists.
The `targets` job of `.github/workflows/ci.yaml` runs `.github/scripts/ci-targets/targets.py`, which selects the tests bazel-diff finds the change reaches on a pull request and in a merge group, and every test on a schedule or a dispatch of `main`.
A test's tags give its class: `browser`, then `x86_64`, and arm64 for a test with neither; the job `test-<class>` runs the class's tests, spread over its legs.
A pull request leaves out the tests tagged `slow` (a hold the times table records) or `merge-group-placement`.
What a test needs beyond `bazel test --config=ci` is an attribute of its target: `race = "on"`, a Go build tag (`gotags`, or `go_tagged_test`), a `deadline`, and the variables it reads in `env_inherit`, as the top of `.bazelrc` says.
The envoy-go legs and the document service's race legs still run natively, in the jobs `envoy-go-legs` and `envoy-go-race-docs`; no run selects a Bazel target tagged `native-envoy-go`, every test of which one of those jobs runs.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
the target `//:gazelle_test` fails on drift, and the `targets` job runs `bazel/test-inventory.sh`.
Every test target declares its non-source reads in `data` (a Bun target copies its declared files into `$TEST_TMPDIR` before running, so an undeclared read fails);
targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
For a Bun or shell test that invokes the host Go tool, use `go_srcs` (`bazel/go/srcs.bzl`) for its repository sources.
Include its overlay sources and `//:go_work` in the test's `data` too.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`packages/daemon/internal/prompts/roles/pod.md`).
