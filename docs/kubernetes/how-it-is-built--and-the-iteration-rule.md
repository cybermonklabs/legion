# How it is built — and the iteration rule

Production builds run in `release.yaml` on pushes to `main`.
The build exports an image archive without registry credentials.
Both worker build workflows stage third-party notice sources from Bazel's repository cache.
When a bundled tool changes its notice bytes, update the source digest in `bazel/images/worker_notice_sources.bzl`.
The protected job in `worker-image.yaml` runs after Pi Envoy and Pi Legion publication and any required Claude Envoy content scan.
For a new worker image, it verifies the local archive's digest and attests that digest before tagging.
Claude Envoy or Codex Envoy publication failures do not stop the worker.
It publishes the commit and Legion version tags from that archive without reading a newly uploaded manifest back from the registry.
It assigns `sha-<first 12 hex of commit>` before adding the Legion version tag and publishing the Legion archives.
Each versioned release first reserves its Git tag at the run's exact `GITHUB_SHA`.
Only isolated `release-push.sh reserve-tag` and `push-pin` steps hold the release Environment's `DEPLOY_KEY`; npm, image and GitHub release publication retain their own credentials.
Reservation reads the exact remote tag back and refuses another source without moving the tag.
The GitHub release helper requires that tag's direct ref to exist and its own peeled commit to match the run.
The NATS image artifact is downloaded under `runner.temp`, so its outer artifact cannot replace the checkout helper that receives `DEPLOY_KEY`.
The credential guard accepts only a complete checkout-anchored keyed helper command with one literal or simply expanded tag argument.
It resolves the full shell from the step, then job defaults, then workflow defaults, then the supported Ubuntu runner default.
Authored shells are limited to literal `bash`; shell templates, wrappers, expressions and job containers are refused.
It overlays workflow, job and step environment mappings and refuses names outside its closed set of release data variables and the canonical step-local `DEPLOY_KEY` binding.
It scans job text and inherited workflow environment separately for unresolved secret access, so copying or serializing the entire `secrets` context cannot bypass the deploy-key restriction.
This is a check of the static authored workflow boundary, not a sandbox against earlier trusted steps or actions changing the runner.

The final build tripwire, `release-push.sh no-credential`, runs under Bash 3.2 or newer before the helper initializes modern Bash features.
It checks Git configuration names, SSH directory entries and the presence of all five Git, SSH, deploy-key and OIDC credential variables, including empty-but-set variables.
Failed configuration reads or directory enumeration refuse the build rather than pass as an empty result.
It prints credential names or presence, never credential values.
Run the native clean check with the runner's actual home, Git configuration and environment before any synthetic fixture:

```sh
/bin/bash .github/scripts/release-push.sh no-credential
NO_CREDENTIAL_BASH=/bin/bash /bin/bash .github/scripts/release-push.test.sh no-credential
```

The second command isolates only synthetic cases and executes the whole helper with the selected interpreter.
It runs no archive or changelog fixtures and needs only Bash, Git and standard Unix tools.

For a test image, [run the release workflow on your ref](../deployment.md).
The publisher records the `test-<full commit SHA>` tag and its digest without a production attestation.
The files the image builds from are every context source `worker.Dockerfile` copies:
the root manifest, lockfile, patches and each root workspace's `package.json` (the frozen install);
the packages it copies whole — the Dockerfile (`packages/daemon/docker/**`), the two plugins and what they bundle (`packages/pi-envoy/**`, `packages/pi-legion/**`, `packages/pi-shared/**`, `packages/envoy-client/**`, `packages/cipher-client/**`, `packages/contracts/**`), the skills (`skills/**`) and the prepack that stages them (`scripts/pi-plugin-prepack.sh`);
the OMP pin (`.omp-pin`); the Go module the image compiles `legion` from (`packages/daemon/**`, but for its `_test.go` files and every `testdata` directory, which the `.dockerignore` drops) and its build inputs;
the context's `.dockerignore`; and the release workflow.
The Dockerfile probes the image before the final browser payload scan.
Both must pass before the workflow publishes the image.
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
Only retry the newest push-triggered production release after the cutover with `gh run rerun <run-id> --failed`.
GitHub reruns use the original workflow and trigger, and an older rerun can replace the newest pending release.
The release concurrency group keeps one running release and one waiter.
A new push replaces the waiter without cancelling the running release.
Versioned packages compare their release inputs and fragments with their last published GitHub release.

The build has no prerequisites outside this repository.
After the first push there is one human action:
if the `legion-worker` GHCR package came out private, an anonymous `docker pull` fails until its visibility is set to public
— a package-settings action on GitHub with no API.
