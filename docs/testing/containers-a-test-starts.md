# Containers a test starts

Every container a test or a proof script starts carries a CPU limit and a memory limit sized to its work, and is removed when the test stops, except kind's node containers (`scripts/e2e/docs/overview.md` says why) and the Pulumi containers of `packages/envoy/infra/host/live_test.go`, whose released `Listener` component has no CPU or memory inputs.
Tests and the live proofs run on shared dev boxes as well as on CI runners, and an unlimited server can take every core and all the memory of a host that other work shares.

Under Bazel a Go test starts no container for a PostgreSQL, PgBouncer or SeaweedFS server.
The server comes from an archive the build checks by its sha256:
an `itest_service` the target's `go_test` names in `services` (`bazel/go/defs.bzl`: `//bazel/postgres:server`, `//bazel/seaweedfs:server`), or a program the test starts itself from its runfiles, whose runfiles path the target's `env` names (`$(rlocationpath ...)`), as `internal/ompsessions`' PostgreSQL 16 and PgBouncer, the broker `storetest`'s `ownServer`, `internal/launcher`'s `TestPGDisk` and `internal/tests3`'s SeaweedFS do.
Such a program missing from the runfiles, as under a plain `go test`, skips the test outside CI and fails it on GitHub Actions, naming it.
Envoy's `testpg.URL` starts a container only for a run outside Bazel that is given no server.
A job keeps a service only for an annotated real client: a measured waiting PostgreSQL Go target, a non-Go test, or a `go_binary` executed by a step of that job with the service's URL in that step's environment.
A non-Go test target inherits only the job URL variables its sources read, preserving its other inherited variables.
Browser-owned servers and the approved image-subject tests in `bazel/go/services-r10-exceptions.txt` keep their image routes and pulls.
These images are not the source of a target-owned server.
An action that names `seaweedfs` uses its assigned `TESTS3_ENDPOINT` in `tests3.Start`, instead of starting another weed process.
The file store's real S3 test writes through the file-store client and reads the same object independently from an assigned endpoint, using `files.Key`.
Without a target endpoint, `tests3.Start` keeps its existing pinned-binary process route.
The independent assigned-endpoint read applies only to the target-service route.
`internal/tests3:tests3_test` still starts its own servers to test their process lifecycle and negative controls.

For a parser fixture of the SeaweedFS timing producer, build the readiness command and run the existing service launcher through its capture driver:

```bash
# WEED names weed independently checked against MODULE.bazel's pinned release archive.
# READY names the built readiness executable; CAPTURE is a short, empty directory owned by this run.
go -C "$WORKSPACE/tools" build -o "$READY" ./testservices/seaweedready
bash "$WORKSPACE/bazel/seaweedfs/capture-readiness.sh" --weed "$WEED" --ready "$READY" --out "$CAPTURE"
```

The capture needs Bash, Go and the two supplied executables; its thin shell entry point runs `packages/envoy/internal/tests3/cmd/capturereadiness` with `go run` and starts no container.
The Go helper reads the port flags from `bazel/seaweedfs/BUILD.bazel`, holds non-listening loopback sockets with the existing `testport.Reserve` API and its `SO_REUSEADDR` contract, runs the real `weed_server.sh`, then invokes the real `seaweedready` until it passes or the service's 120 s readiness bound ends.
It kills and waits for only its own child PIDs, keeping the reservations until the server exits.
Use a short capture path so `$CAPTURE/s/seaweedfs-filer.sock` and `seaweedfs-s3.sock` fit the Unix socket limit.
The output retains `tmp/seaweedfs.started` (the actual PID and preparation/exec boundaries), the result markers, `out/services-start.jsonl`, launcher/server/readiness logs, source snapshots of the capture helper and producers, and `provenance.json`, including after startup or measurement fails.
The provenance records the commands with path variables, actual source and executable SHA-256 hashes, the host OS and architecture in Go's naming, and the source archive URL and checksum pin; it claims no clean-source commit.
Retain the caller's independent archive SHA-256 check and comparison of its weed member with the supplied executable beside that provenance; the driver does not claim to rehash an archive it was not given.
Keep private checkout/cache paths out of published provenance by using variables, not absolute paths.
These captured times are parser fixtures only, never the deciding CI pilot measurements.
The readiness transition test runs the real launcher's handoff/reset with `true` as its short-lived exec target and an actual loopback HTTP listener; the capture above supplies the separate proof with pinned weed.

## Reading target shutdown

After the existing `test` job completes, download its `bazel-bep-test-test-1` artifact into `PROOF_LOGDIR` and check that invocation's test log and both PostgreSQL logs together:

```bash
bash bazel/postgres/server_stop.test.sh "$PROOF_LOGDIR/testlogs/bazel/postgres/server_test/test.log" \
  "$PROOF_LOGDIR/testlogs/bazel/postgres/server_test/test.outputs"/postgres-*.log
```

The reader matches each server by its assigned port and postmaster PID.
It requires accepting/healthy output before the real test, passing test execution, completed PostgreSQL shutdown in each matched server log, and that server's final svcinit user/system-time row.
In pinned `rules_itest` 0.0.61, svcinit writes that table only after `mustStopAllForExit` has waited for `StopAll` and obtained the completed process states.
A SIGTERM/wait line alone is not completion, and a forced kill does not qualify.
The expected bad-password authentication refusal in the plain server's log is not a lifecycle failure.

With no arguments, the same script replays a byte-for-byte real two-server capture and copies with shutdown evidence, completion evidence, or both removed separately for each server.
Each negative control must fail and name that server.
`//bazel/postgres:server_stop_test` runs this replay in the existing test job.
Replay checks the reader, not the current target's lifecycle: repeat the explicit CLI on the fresh artifact, then remove shutdown/completion evidence from a copy and require failure again.
The fixture's `provenance.json` records its command, immutable source and original file hashes.

## Container limits and cleanup

The rules below are for the containers tests still start.

- In Go, set `Resources.NanoCPUs` and `Resources.Memory` in the container's host configuration:
  through `testcontainers.WithHostConfigModifier` for a `Run`, or as the request's
  `HostConfigModifier` for a `GenericContainer` (`packages/envoy/internal/testpg/testpg.go` is one).
  `WithHostConfigModifier` replaces any modifier an earlier option set, so a test that needs a host
  configuration of its own sets the limits in that same modifier.

- A test binary that starts itself again as a helper process links no testcontainers-go.
  That library's package init reads every process on the machine, which cost 7.6 to 11.5 s and 600 to 910 MB of allocation at each start of `internal/daemon`'s test binary on a box that ran 13,000 to 20,000 processes, and the binary pays it at each of its starts.
  Such a test drives its container through the docker CLI, with `--cpus` and `--memory` on the command that starts it.
  `TestThisTestBinaryLinksNoTestcontainers` in the daemon's `cmd/legion`, `internal/daemon` and `internal/testnats` calls `internal/testbinary`'s `LinksNoTestcontainers`, which fails when the library is linked again;
  `.github/scripts/testcontainers_links.py` holds every command and every self-starting test binary of both modules to the same rule in CI and names the import chain.
  A developer container on the host's Docker socket reads that socket as its own machine, whose 127.0.0.1 is the container's:
  set `TESTCONTAINERS_HOST_OVERRIDE` to the host as the container reaches it (the bridge gateway, `host.docker.internal`).
  The fixture dials its ports there and publishes them on every interface of the host, as testcontainers-go does for the envoy module's tests under the same variable.

- In a script, `docker run` takes `--cpus` and `--memory` before the image.
  A Postgres whose data directory is a `tmpfs` mount counts that data against its memory limit.
  `scripts/e2e/docs/overview.md` lists each proof's container limits.

- Remove a container with its anonymous volumes: `docker rm -f -v`, since the Postgres images
  declare a `VOLUME` that a plain `docker rm -f` leaves on the host.

## Reading the service pilot

`tools/servicespilot` reads retained GitHub jobs responses and their `bazel-bep-*` artifacts.
It uses the shared `tools/bazelci/bep.ReadFile` parser, not the collector's manifest/compact-log validators: older snapshots have neither companion file.
The retry, shard, remote-cache and local-cache parser regressions reuse the original files and capture commands under `tools/bazelci/testdata/bazel`.
The captures under `tools/servicespilot/testdata/captured` are parser fixtures, not deciding startup measurements.
The captured build-only forced-order result is likewise parser input; its no-service tag and repeated second result in the regression are explicitly synthetic.
Their headers and provenance distinguish real event/field subsets from synthetic copied, carried or planted-fault cases.

Use the two retained before-move runs and only the publication's authorized `pull_request` run and job-only re-runs for the deciding record.
Before using a measurement, verify its run metadata's `event`, workflow path, pull request, head and run attempt against that publication.
The reader does not add a run-validation mode or make that authorization decision.
The before-move runs supply the suites' Before work paths, not owned-service rounds.

From the checkout root:

```bash
bash bazel/services-inventory.sh --members > "$MEMBERS"
go -C tools run ./servicespilot \
  --runs 47611661015 47597200822 "$MEASUREMENT_RUN@1" "$MEASUREMENT_RUN@2" \
  --members "$MEMBERS" --kept "$KEPT" --exceptions "$EXCEPTIONS" \
  --workflows "$WORKFLOWS" --dir "$SNAPSHOTS" --out "$RECORD"
```

The path variables are absolute paths owned by the caller; `go -C tools` otherwise resolves relative arguments from `tools/`.
`WORKFLOWS` holds the workflow files for the measured publication.
`MEMBERS` is the inventory's tab-separated label/classes list, `KEPT` the waiting Postgres target/service/bar lines, and `EXCEPTIONS` the approved image-subject lines with their content hashes.
The default kept, exceptions and workflow paths are relative to the checkout root.
The command writes `RECORD`, conventionally `services-pilot.md`.

Retain each snapshot before the next job-only re-run.
For example, read `--runs "$MEASUREMENT_RUN@1"` into `SNAPSHOTS` before starting attempt 2, then retain attempt 2 and read both together.
The downloader saves a snapshot under `<dir>/<run>@<attempt>/`; an existing `jobs.json` reuses it without downloading again.
GitHub overwrites a rerun job's artifact, so a later download cannot recover the earlier execution.
Keep the original jobs responses and artifacts, not just the generated report.

For each owned-service action, configuration and shard, at least two distinct original `(run_id, run_attempt)` pairs are required before either a move or a wait receives a bar.
The resolved original job supplies this pair after the invocation and all attempt timestamps have been matched to its time window.
Two jobs, invocations or Bazel retries in one original run attempt still supply one round.
A copied invocation counts once by UUID, and a carried job keeps its actual earlier pair regardless of the snapshot alias.
Missing job identity supplies no qualifying round.
Every distinct executed Bazel attempt remains in the duration/start samples and medians, including failed attempts before a passing retry.
The report lists original qualifying round identities beside counts, separately from snapshot aliases and Bazel attempt counts.
No-service proof keeps its separate two-result minimum in configurations selected with `no-test-services`; historical untagged configurations remain diagnostic.
An untagged startup line or service wrapper still contradicts that claim.
Approved image-subject exceptions and no-service actions do not enter the Postgres-client ranking.

Exit 0 means the command wrote a diagnostic record and its kept file agrees, not that every member is measured.
Exit 1 means refused measurements or malformed exceptions prevented a record, or kept disagreement followed a written record.
Exit 2 means a usage error.
Inspect the deciding record separately: no required target/configuration/shard may remain `not measured`.
An owned-only negative control must leave in-bar Postgres members `not measured` with `suite <suite>: no work path before the move`, while an over-half-limit member with two owned rounds still waits with its exact half-limit bar.
A second negative control with two Bazel attempts from only one original owned round must leave both members `not measured`, even the over-limit one.
Neither control is a reason to change durations, thresholds or the kept-file agreement rule.
