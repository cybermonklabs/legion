# Tool fallback carriers

`//.github/ci/jobs:tool_fallback_test` is the x86-64 carrier and `//.github/ci/jobs:tool_fallback_arm_test` the arm64 one; each refuses to start on the other machine.
Each runs the repository's real install actions as a job's steps, through `.github/ci/jobs/steps.sh`, against live releases and a local origin and fault proxy, and reads each result with a Go test of `tools/citoolsproof`.
The steps and readings of each carrier are its script, `.github/ci/jobs/tool-fallback.test.sh` or `.github/ci/jobs/tool-fallback-arm.test.sh`.

## Running a carrier

CI runs the carriers in the shard jobs of the `x86-64` and `arm64` configurations of `.github/ci/configurations.json`.
Elsewhere, `bazel test` the carrier's target on a Linux machine of its architecture with network access and `sudo`.
Both targets are tagged `requires-network`, `exclusive` and `no-sandbox`, because they fetch live releases and change host tools with `sudo`.
The x86-64 carrier also bind-mounts a copy of `/proc/cpuinfo` with no `avx2` for its baseline Bun case, and unmounts it after that case, or in its exit trap where the run fails before then.

When install-jj's step reads `github.token` for mise, ci-composite reads the job token from the file that `CI_COMPOSITE_GITHUB_TOKEN_FILE` names, `/var/tmp/legion-ci/github-token`.
The shard jobs of `.github/workflows/ci.yaml` write the token there before Bazel runs, and it never enters a target's environment or cache key.
Off CI the file is absent and mise reads GitHub's API with no token; under `GITHUB_ACTIONS` an absent token fails the install.

setup-bazel runs with `restore-cache=false`, so neither carrier requests the credentialed remote-cache route.

Each target has Bazel's `long` timeout, each install step ends at 660 seconds, and a refusal that takes 600 seconds or more fails its reading (`tools/citoolsproof/window.go#RefusalLimit`).

## Package-blob precheck

The x86-64 carrier's first step is, from the repository root:

```sh
.github/scripts/tool-fallback-package-blobs.sh
```

It asks the package anonymously for the blob of every `ghcr-mirror` row, and fails on any answer but 200, naming each such row and the answer.
A missing blob fails here because the fallback cases need an available second source.
The copier, `.github/scripts/mirror-ci-tools.sh`, which the changes job of `ci.yaml` runs before the shards, instead leaves a row cold and its run green when the row's upstream asset does not answer, so that unrelated copies can finish.
So a red precheck can follow a green changes job; that job's copier output prints a `cold` line for each row it left cold.

## Reading a red run

Go testing's terminal results in the carrier's `test.log` are the verdict.
Each reading runs one top-level test of `//tools/citoolsproof:citoolsproof_workflow_test` by its exact name, and a name that the binary does not list fails that reading before its test runs.
A step or a reading that fails ends the carrier, except an install step run with `--continue-on-error`, whose refusal a later reading judges.
So the failure of a red run is the last step it ran.

## Where the evidence lands

Under Bazel, a carrier writes its evidence to `$TEST_UNDECLARED_OUTPUTS_DIR/ci-tools-proof`; off Bazel it writes evidence only where `CI_TOOLS_TEST_EVIDENCE_DIR` names a directory.
In that directory:

- `readings/<sequence>-<test>-<case>/<test-or-subtest>/` holds each reading's `reading.json` and the request records, proxy lines and source receipts it read, a failed reading's too;

- `cases.jsonl` holds only the readings that passed;

- `steps/<original-step-directory>/` holds each named step's `log`, `env`, `path` and `output`, and `step-maps.bash` declares the six `STEP_*` maps, so a `STEP_LOGS` path resolves by its directory's basename there;

- the other files are the work files that `.github/scripts/tool-fallback-carrier.sh#carrier_export` names, each where present.

`curl.log` names each request by its host alone; `fault.log` can hold public plain-HTTP paths and queries, and is not reduced to hosts.
No payload body, installed executable, cache, carrier HOME, raw environment or token file is exported, and an evidence file that holds the job token fails the carrier without printing the token.
A failed copy fails an otherwise green carrier, and never replaces an earlier nonzero status.

In CI, `bazel-shards run` keeps test outputs unzipped and bundles failed invocations as well as passed ones, so the 90-day `bazel-results-shard-<entry>-<attempt>` artifact holds:

```text
<configuration>-0000/testlogs/dNNNNNN/test.outputs/ci-tools-proof/…
```

`<configuration>` is `x86-64` or `arm64`.
`dNNNNNN` names no target: find the carrier's directory through that invocation's `manifest.json`, as `docs/testing/which-tests-a-ci-job-ran.md` shows.

## Distribution matrix

`TestRegistryMatrix` runs as an external run of the `manual` target `//tools/citoolsproof:citoolsproof_registry_test`, not as an ordinary `ci.yaml` test.
No configuration of `.github/ci/configurations.json` runs it on either architecture, and `x86-64-build` only builds it, so a green CI run holds no matrix result.
The test requires `CI_TOOLS_PROOF_REGISTRY_BINARY` and `CI_TOOLS_PROOF_REGISTRY_ARCHIVE`, which the `bazel/tools/defs.bzl#distribution` and `bazel/tools/defs.bzl#distribution_archive` tools bind, and holds the executable and the archive each to its own pinned SHA-256.
It downloads no Distribution release and refuses an invalid prerequisite.
Where `CI_TOOLS_TEST_EVIDENCE_DIR` names a directory, its evidence there includes `distribution.json`, which holds the release URL, the archive SHA-256 and the executable SHA-256 as separate fields (`release_url`, `archive_sha256`, `executable_sha256`).
