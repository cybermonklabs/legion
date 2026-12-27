# How it is built — and the iteration rule

`release.yaml` starts on pushes to `main`.
Worker, Listener, and NATS builds start independently.
The worker build imports BuildKit cache from the digest of the previous published worker when it can resolve that image.
It puts the new cache metadata in the image archive, which the build exports without registry credentials.
The publishable worker build stages third-party notice sources from Bazel's repository cache.
When a bundled tool changes its notice bytes, update the source digest in `bazel/images/worker_notice_sources.bzl`.
The protected job in `worker-image.yaml` runs after Pi Envoy and Pi Legion publication and any required Claude Envoy content scan.
For a new worker image, it verifies the local archive's digest and attests that digest before tagging.
Claude Envoy or Codex Envoy publication failures do not stop the worker.
It publishes the immutable commit tag before the Legion archives.
The stable version tag becomes available after the regular GitHub Release contains its complete archive set and image digest.
The next worker publisher repairs a missing stable tag from that completed release without rebuilding the image.

For a test image, [run the release workflow on your ref](../deployment.md) with `-f publish_test_images=worker`.
The publisher records the `test-<full commit SHA>` tag and its digest without a production attestation.
The worker planner compares the source with the last public Legion release.
It follows the Dockerfile's repository copies and bind mounts through the effective `.dockerignore`.
It also includes the release and notice inputs outside the Docker context.
If a worker input changes without a package version bump, the planner assigns a patch version.
The production worker build skips when the planner finds no release.
The Dockerfile probes the image before the final browser payload scan.
Both must pass before the workflow publishes the image.
The image's `dev.legion.omp-version` label names the installed Oh My Pi build.
The `dev.legion.daemon-api-floor` and `dev.legion.daemon-api-version` labels come from the compiled daemon's `version --contract-range` output.
The Go build inputs are `go.work`, `go.work.sum`, and `packages/envoy` (copied whole for the `agent-secrets` binary the image also builds), plus `tools/go.mod`, `tools/go.sum`, `tools/moves/cmd` and `tools/moves/internal` for `legion-carry`.
The build context leaves out tools' `_test.go` files, every `testdata` directory, and the test-only packages `tools/moves/internal/testrepo` and `tools/moves/internal/splittest`.
The image compiles these binaries at `go.work`'s Go version.
Only the release and image workflows declare write scopes to publish or attest the image.

The hosted build retries selected downloads without changing their integrity checks.
If a required download still fails after its retries, the build fails.

Build the worker image on a GitHub-hosted runner, not on a workstation.
After every copy, setup step and tool probe, the final runtime stage asserts that the completed filesystem contains no Chrome payload, Chrome archive or downloaded browser cache.
That root-only check scans ELF contents for the pinned browser's `ChromeMain` symbol, including renamed binaries, and rejects browser resources, Chrome-containing ZIP archives and download-cache directories.
The shell launcher is allowed; matching a filename alone is not the ELF check.
The scan streams ELF reads over the finite image tree and fails the build on a detected payload or an unexpected read error.
It inspects the merged root filesystem, not bytes hidden in deleted lower layers;
the Dockerfile therefore downloads Chrome in no stage and never installs Debian's `chromium` package.
The image returns to uid 1000 afterward.
A failed assertion fails the build, so the workflow publishes no such image.
Check the Dockerfile with `hadolint` and the workflow with `actionlint`.
Run `bun test` for the TypeScript.
Test the `chromium` launcher without building the image with `packages/daemon/docker/chromium/smoke.sh`:
it runs the launcher from source in its own user, mount and PID namespace, with a private `/opt` and `/legion` under `TMPDIR`, and downloads the pinned archive twice.
It needs Linux user and mount namespaces, `unshare`, `mount`, `curl`, `unzip`, `flock`, `setsid`, Chrome's shared libraries and a set `TMPDIR`;
inside the namespace it runs as root, so it does not prove a launch as the built image's uid 1000.
Pin deployments only to an attested digest from `main`.
Read a failed build's log before you retry it.
Fetch `main` and run `bash .github/scripts/release-retry.sh <run-id>` for the failed push at its tip.
The worker queue key is the last first-parent change to worker inputs, daemon release notes or paths that determine the plugin versions.
Unrelated pushes share that queue, so a pending build can finish and the next run can skip it.
Different worker revisions can build at the same time.
The planner reads versions under `release-production` and releases the queue before the image and archives build.
The publisher takes the same queue and checks the latest input change and reserved versions again.
It writes nothing for a superseded worker.
The Listener and infrastructure hold their own build queues and enter `release-production` only to publish.
NATS publishes its commit tag independently.
Each publisher rechecks its source against `main` and its family's reserved tags after entering the production queue.
Each planner compares inputs with the last published release, so an admitted run includes changes from skipped or cancelled predecessors.

The build has no prerequisites outside this repository.
After the first push there is one human action:
if the `legion-worker` GHCR package came out private, an anonymous `docker pull` fails until its visibility is set to public
— a package-settings action on GitHub with no API.
