# Tool fallback carriers

The live-fetch targets remain `//.github/ci/jobs:tool_fallback_test` and `//.github/ci/jobs:tool_fallback_arm_test`.
Their scripts run the real composite actions through `steps.sh` and the existing `ci-composite` program.
Both retain `requires-network`, Bazel's `long` timeout, each install's `--timeout 660`, and the independent 600-second install/refusal bound.
Checker tools come from the native graph, and neither carrier installs Conftest, ORAS or jv through mise.

## Declared programs and discovery

The native graph supplies these programs as data of both carriers:

- `//tools/citoolsproof:citoolsproof_workflow_test`, through `CI_TOOLS_WORKFLOW_TEST`.

- `//tools/citoolsproof/cmd/origin`, through `CI_TOOLS_ORIGIN`.

- `//tools/citoolsproof/cmd/faultproxy`, through `CI_TOOLS_FAULT_PROXY`.

- `//tools/models/cmd/models`, through `CI_TOOLS_MODELS`.

The carriers declare `tools = ["conftest"]` through `harness_test` and `tool_attributes`.
Conftest parses canonical YAML for the driver.
install-jj installs its own mise from the canonical `mise` or `mise-aarch64` row, so the carriers declare no support mise.
All relative program rootpaths resolve from the copied runfiles root before an action changes PATH.
No program is compiled at test runtime.
The independent `CI_COMPOSITE_GITHUB_TOKEN_FILE` grant route for install-jj is unchanged.
Neither a token nor its contents enters a target's environment or key.

Each carrier captures standard `-test.list '^Test'` once.
The small `reading` invocation helper requires an exact discovered top-level name before running `-test.v -test.run '^Name$'`.
It passes the actual case, outcome, process status, start/end marks and captured step log.
Go testing owns assertions, subtests and results.
An unmatched selection fails before execution.
The job tables in `workflow_x86_test.go` and `workflow_arm_readings_test.go` hold each architecture's install cases and the rows its stage does not fetch, not a second scheduler or verdict cache.
An omitted reading supplies no execution evidence.
There is no permanent source-echo test or replacement verb interface.

## Canonical inventory

`TestStagePayload` joins `.github/ci-tools.yaml` to the pin-free actual caller mappings in `testdata/workflow/consumers.json`.
`inventory.jq` retains every tools row and declared single-source entry.
`RequiredTuples` refuses unknown or missing required consumers rather than dropping their rows.
The normalized inventory reads canonical tool rows and single-source declarations, not a root mise lock.
Conftest's callers are the two forms of `install-model-tools`, with and without Java.
ORAS names its copier bootstrap, `.github/scripts/mirror-ci-tools.sh`, and jv its native `MODULE.bazel:ci_tool` binding.
Neither carrier installs ORAS or jv, so both job tables leave their rows unstaged and the stage fetches neither.
The copier's lazy ORAS bootstrap and the native jv gate carry their own proofs.
Source URLs, versions and digests stay solely in the canonical manifest.

Declared support executables stay separate from each tested consumer's caches and installed outputs.
The support Conftest on PATH cannot satisfy `install-model-tools`, which hands `install.sh` only the Conftest that `prepare-conftest.sh` verified.
No retained carrier case needs command-lookup isolation from inherited OCI clients, so the carriers move and hide no client.

## Origin, proxy and cleanup

The carrier starts the declared origin with `-payload`, `-control` and `-log`.
It reads the origin's sole JSON readiness record from an owned stdout pipe and verifies its PID against the launched process.
The exact PID is saved immediately in `RUNNER_TEMP/ci-tools-proof/origin.pid`.
The declared fault proxy starts separately with its bounded port readiness and its own `fault.pid`.
It is the server process itself, so the recorded PID is the process that `steps.sh` signals.
The four proxy variables name the same loopback proxy and both bypass lists are empty.
`TestFaultAssociation` performs the actual 504 fault-host and 502 reserved-host probes and retains the `Probed` mark.
A primary 504 proves refusal, not an alternate transfer.
Installed-source attribution requires the origin's successful GET for that row and install window.
The proxy faults GitHub release hosts and get.helm.sh, not the GHCR store redirect host.

On every exit, `steps.sh` signals only the recorded origin and proxy PIDs whose current command lines still name this job's work directory.
It waits for exactly those owned processes.
The carrier also restores owned host-detection state after a failure.
No process-name scan or generic daemon manager is used.

The workflow binary under the name `curl` remains the stand-in.
It delegates the actual process and preserves its status and streams.
`curl.log` records only request hosts, decisions, durations, statuses and the explicit ladder name.
The direct credential/query/private-path canary case stays live.
The x86 crane install alone retains `CI_TOOLS_PROOF_FULL_LADDER=crane-head`.
Its actual log must contain one measurement name, one to four named records, and a longest named duration within 45–150 seconds inclusive.
Also inspect the remaining shortening decisions and their outcomes.
No synthetic retry-ladder test or standalone ladder validator supplies this evidence.
`TestRetryLadder/stand-in_decision_logs_only_the_request_host` checks only credential, query and private-path non-disclosure.
`TestCurlStandIn/a_faulted_host_is_shortened_and_logged_by_its_host_alone` checks that protection in the actual stand-in process.
The installed readings remain `TestInstalledTool/installed`, `TestSingleSourceInstall/installed` and `TestFinalInstalledTools/installed`; they read real caller outputs rather than constructed installation fixtures.

## Real product cases

Both architectures run model actions with and without Java, public model consumers and concurrent-publication cases.
`TestModelConsumers` runs Conftest's cold, warm and corrupt-cache preparation and the consumer's refusals on both architectures.
The real model consumers use the declared models program, including cold sharing, Java/non-Java overlap, stale/incomplete replacement, contended `flock` acquisition, a cancelled command that ends its installer's process group before it reports, a killed lock holder whose surviving child keeps the waiter blocked, a killed command whose surviving installer does the same, recovery once every lock descriptor has closed, the 300-second acquisition bound, signal cleanup and refusal of a lock path that is not a regular file.
The workflow test reads which processes of a command's session hold the lock's descriptor from `/proc`, and takes `flock` from the runner's `PATH` as the model action does.

The x86 carrier keeps crane, changie, mise/jj, Bun/Bunx, elan, uv, the direct pulumi-docker fetch, Pulumi CLI, Helm, setup-bazel and Oh My Pi.
The arm carrier keeps its supported Bun/Bunx, crane, changie, mise/jj, elan and setup-bazel paths.
Both run install-jj's healthy route before the fault, `healthy-jj`, where real mise installs jj through the row's github: spec from the release, and its outage route under the fault, `head-jj` on x86 and `fallback-jj` on arm64, where the action verifies the ghcr copy.
On both, `TestHealthyJJ` requires the composite log's mise install line for that spec, its `ci_tools_verify` line for the machine's jj row and digest, no copy fallback line, and a pinned, mode 0755 `~/.local/bin/jj` beside the pinned mise.
Setup-bazel retains `restore-cache=false` and exercises its bazelisk, seeded Bazel and bazel-diff rows on both architectures.
It does not request the credentialed remote-cache route.
The baseline Bun case changes only the real host-detection input and executes the selected pinned binary.
It does not assume the two canonical Bun digests differ.
Gitleaks uses the real credential-free `release-push.sh leak-engine` entry and its received-byte checksum refusal.

Only x86 runs the baseline corruption, nowhere and final-state domains.
Cached jj and Bun are changed and checked before their real callers run.
The cached jj refusal also requires the mise install-jj bootstrapped at `~/.local/bin/mise` in that step's window, as the mise row's pinned member, so a mise elsewhere on PATH proves nothing.
Transferred corruption requires positive changed-body evidence for the matching row, source and request window.
The actual failed composite output is captured in the test-side named-step log.
`TestCorruptInstall` requires its source/integrity or member-refusal diagnostic, unchanged bound, untried alternate and required final state.
A failure before received bytes, a local write error or unrelated setup failure is not a corruption pass.
The jj seed spec comes from the canonical row, not a removed worker ARG default.
Bun's refused bun/bunx pair disappears, while jj keeps its distinct verify-before-copy cleanup contract.

Both architectures run Conftest's real-route refusals through `install-model-tools`, each from an empty prerequisite cache, so no verified archive serves it.
They are `conftest-primary`, `conftest-second-source` and `nowhere-conftest` on x86, and `arm-conftest-primary`, `arm-conftest-second-source` and `arm-nowhere-conftest` on arm64, each on its own machine's row and executable.
A primary case needs one corrupted primary body in its window and no copy request.
A copy case needs the fault proxy's own 504 for the held primary and a corrupted copy body.
A nowhere case holds the primary with the fault and sends the copy to a dead address; its actual composite log must name both sources' failures, and the origin serves the row nothing.
Each refuses in `prepare-conftest.sh` before any model install: no archive, executable or staging entry stays in the prerequisite cache, no `model-tools` directory exists, and the step's GITHUB_ENV holds no model assignment.
These downloaded-byte refusals are separate from the corrupt cached archive `TestModelConsumers` refuses.
`TestFinalInstalledTools` reads Conftest from the verified prerequisite of the x86 carrier's last model install, and reads no ORAS or jv object.

## Package-blob precheck

The x86 carrier first runs:

```sh
bash .github/scripts/tool-fallback-package-blobs.sh
```

The script reads every `ghcr-mirror` row and requires HTTP 200 from its blob HEAD request.
It obtains an anonymous pull token without a write credential.
The response must be one JSON object with a non-empty string `token`.
Other responses fail before any blob request.
The bearer reaches only the initial registry request; a store redirect is read without it.
A missing blob fails this precheck because the fallback case needs an available second source.
The copier instead leaves an unavailable-upstream cold row green so unrelated copies can finish.
`ci.yaml` runs that copier in the changes job before the shards.

## Consumer boundaries

The uv, Pulumi CLI and Helm actions support x86-64 only.
Their arm64 rows, and the arm64 pulumi-docker row, belong to native `MODULE.bazel#ci_tool` consumers.
The x86 carrier fetches pulumi-docker directly with `ci_tools_fetch pulumi-docker`; no plugin-install action is required.

Both carriers keep `restore-cache=false` while exercising setup-bazel's bazelisk, Bazel and bazel-diff rows.
The bazel-remote rows belong to native `MODULE.bazel#ci_tool` consumers and setup-bazel's remote-cache read branch in remote-cache jobs, not these fallback runs.

Oh My Pi is a two-source `omp` tools row, with GitHub release and GHCR mirror executions.
Gitleaks is the sole `no_second_source` decline.
Gotestsum has no manifest row or installer action and is not part of either carrier.

## Reading evidence

A source table or successful compilation is not live architecture execution.
The two carriers' terminal events, case observations, step logs and source receipts identify the executed cases.
Compare observations bidirectionally with the canonical required tuples; an unmatched tuple remains unproved even when every selected test passes.
An omitted model or real-caller observation must make that comparison fail.
The complete carrier path includes preparation, installations, observations and cleanup within its existing bounds.
Native cache/outage checks and the generated model Job have separate execution requirements.
Shared-pod syntax, vet and loopback checks supply none of those results.

### Retained records

Under Bazel, `carrier_start` selects `$TEST_UNDECLARED_OUTPUTS_DIR/ci-tools-proof`.
Off Bazel, evidence is optional: only an explicit `CI_TOOLS_TEST_EVIDENCE_DIR` selects an output directory.
Each `reading` invocation gives the existing `procEvidence` writer its own `readings/<sequence>-<test>-<case>/<test-or-subtest>/` directory.
The sequence separates repeated tests and repeated case names.

Readings retain the input `wfMark`, input window, finish mark clocks and offsets, and a `wfCaseRecord` in `reading.json`, plus the request records, proxy lines and source receipts actually read.
These raw receipts survive a failed Go reading too.
The finish mark is retained even when a setup or cleanup reading keeps the previous mark for the following reading.
`cases.jsonl` still contains only passed readings, and an unsuccessful install never gains a fabricated installation observation.
Go testing's terminal results in `test.log` remain the verdict.
The per-reading `curl.log` preserves the stream before either carrier clears it.

Cached-corruption readings retain an unvalidated `cached.changed.json` mutation receipt immediately after changing the bytes.
Only after the producer assertions pass do they write the trusted `cached.json` and its `cached.established.json` receipt.
The refusal reading retains that `x86Cached` JSON before removing `cached.json`; it never reads `cached.changed.json` as an attestation.
Version receipts retain the actual row, case, command and resolved executable, separate raw stdout and stderr, and independent exit, signal and timeout facts before a version assertion.
A command lookup failure retains its error instead of an invented process exit.
Final-state and per-refusal receipts retain the actual `InstalledState` fields and reading errors while the paths still exist.
A lookup that supplies no path is retained as that diagnostic, not as an absent object.
The final-state reader still continues to later tools after an earlier failure.

On success and failure, the exit trap copies only these surviving work files when present:

- `inventory.json`, `rows.json`, `payload/payload.json` metadata, `records.jsonl`, `cases.jsonl`, `receipts.jsonl`, `origin.jsonl`, `fault.log`, `curl.log` and `mark.json`;

- `origin.ready.json`, `origin.pid`, `origin.stderr`, `fault.pid`, `fault.port`, `corrupt`, `single-corrupt` and `cached.json`.

The trap also retains `step-maps.bash`, a declaration dump of all six existing `STEP_*` maps.
Each actual named step's `log`, `env`, `path` and `output` files go under `steps/<original-step-directory>/`.
Resolve a `STEP_LOGS` path by its original directory basename there; the maps keep the actual status, outcome and process clocks.
Missing optional work files supply no evidence.
A selected file that cannot be copied fails an otherwise successful carrier, but cannot replace an existing nonzero exit status.
Evidence failures still run host-detection restoration and the unchanged owned-server cleanup.

No payload bodies, installed executables, model trees, caches, downloads, archives, carrier HOME, raw environment, Docker config, token file or response-header/token temporary files are exported.
Go receipts use the existing canary transforms with the job token read only through its grant-file path.
Exit-time copies reject a literal token occurrence without printing it.
Existing canary checks remain unchanged.
`curl.log` is host-only; `fault.log` can contain public plain-HTTP paths and queries and is not generally host-only sanitized.

The existing `bazel-shards run` sets `--nozip_undeclared_test_outputs` and calls `bep.Bundle` after failed test commands as well as successful ones.
The bundle copies the referenced testlogs directory, including `test.outputs/`.
The existing 90-day `bazel-results-shard-<entry>-<attempt>` artifact therefore retains:

```text
<configuration>-0000/testlogs/dNNNNNN/test.outputs/ci-tools-proof/…
```

The carrier configurations are `x86-64` and `arm64`.
Resolve the carrier label through that invocation's `manifest.json`; `dNNNNNN` is not a stable target name.
There is no inner `$RUNNER_TEMP/bazel-results` export or separate upload action.

## Distribution matrix

`TestRegistryMatrix` runs through the approved external builds route, not as an ordinary `ci.yaml` test.
The native provider in `MODULE.bazel` acquires the pinned Distribution archive and exposes both the verified archive and extracted executable through `tools/citoolsproof/BUILD.bazel`.
The test requires `CI_TOOLS_PROOF_REGISTRY_BINARY`, which `bazel/tools/defs.bzl`'s `distribution` tool binds, and checks its executable digest independently.
It downloads no Distribution release and refuses an invalid prerequisite.
Evidence keeps the release URL, archive digest and executable digest separate.
Distribution owns storage and registry protocol behavior; the loopback front supplies only a dummy token and deliberate faults, not production authentication.
The matrix and its canary scans are distinct from the credentialed CI writer and token-free observer described in [ci.md](ci.md#a-dispatch-only-registry-probe-separates-the-writer-and-observer).
No configuration of `.github/ci/configurations.json` runs it on either architecture; `x86-64-build` only builds `//tools/citoolsproof:citoolsproof_registry_test`.

## Copier harness on Distribution

`//.github/scripts:mirror_ci_tools_test` runs `.github/scripts/mirror-ci-tools.test.sh` against the same Distribution v3.0.0 executable.
The target declares `tools = ["conftest", "distribution", "oras", "oras_archive"]`.
`tool_attributes` binds `CI_TOOLS_PROOF_REGISTRY_BINARY` to `//tools/citoolsproof:distribution_binary` and `CI_TOOLS_ORAS_ARCHIVE` to `@oras_archive//:tarball`, and `with_tools` makes both absolute.
`@oras_archive` is a whole-file `ci_tool` of the host's `oras` or `oras-aarch64` row, as `@conftest_archive` is of Conftest's.
Nothing is downloaded at test time.

Each case starts `//tools/citoolsproof/cmd/mirrororigin` after stopping the previous case's origin.
The origin holds the executable to its pinned digest, serves a store of the case's own, and puts the matrix's loopback front before it.
Distribution owns blob, upload and manifest protocol and storage.
The front keeps only what Distribution cannot be: ghcr-style Bearer challenges and a token service with three dummy credentials, the release host, a store redirect, file-driven faults and upload Location forms, and the request log.
The log names each request's credential class, the status and served-body digest of each blob or asset GET, and whether an upload PUT carried the `_state` Distribution issued.
Setup traffic goes straight to Distribution and never enters that log; the corrupt-store cases rewrite the store's bytes for a digest.

The audited-wrapper cases keep the evidence of ORAS's argv, credentials and call count; their ORAS tarball is no release's and proves no canonical installation.
The canonical bootstrap cases serve the host row's own release archive, held to that row before any case, and leave a row the package lacks so that `prepare_oras` runs:

- the healthy primary and the declared alternate;

- a cold primary outage with no OCI client on a private PATH of owned symlinks;

- a corrupted primary body (C29), with no copy request after the integrity refusal;

- a corrupted copy body with the primary down (C30);

- both sources down with no OCI client (N-oras).

Each canonical case checks its source receipt, request window, final state and the 600-second refusal limit.
The two cases with no OCI client put recording `oras`, `crane`, `regctl` and `skopeo` canaries first on the PATH the run inherits.
They show that the private PATH finds none of them, that no canary recorded a call, and that every inherited PATH entry kept its place, inode, size, modification time and mode, and every OCI client on it its bytes.
No inherited file is moved, and the assertions are the same on both architectures.
Under Bazel, `test.outputs/mirror-ci-tools/<case>/` keeps its request log, output, exit status and seconds.
The held and cold rows that need no upload keep their audited cases, which run without any ORAS.

The `arm64` configuration's `test/test` pattern set requests `//.github/scripts:all`, so the arm64 shard job runs the harness.
No configuration requests it on x86-64; an x86-64 run is an external `bazel test //.github/scripts:mirror_ci_tools_test` on an x86-64 Linux builds Job.

