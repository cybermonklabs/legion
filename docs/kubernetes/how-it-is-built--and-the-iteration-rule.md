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
Each versioned release first reserves its Git tag at the run's exact `GITHUB_SHA`.
Only isolated `release-push.sh reserve-tag` and `push-pin` steps hold the release Environment's `DEPLOY_KEY`; npm, image and GitHub release publication retain their own credentials.
Reservation reads the exact remote tag back and refuses another source without moving the tag.
The GitHub release helper requires that tag's direct ref to exist and its own peeled commit to match the run.
The NATS image artifact is downloaded under `runner.temp`, so its outer artifact cannot replace the checkout helper that receives `DEPLOY_KEY`.
The credential guard accepts only a complete checkout-anchored keyed helper command with one literal tag or an expansion of a supported release-version variable.
It resolves the full shell from the step, then job defaults, then workflow defaults, then the supported Ubuntu runner default.
Authored shells are limited to literal `bash`; shell templates, wrappers, expressions and job containers are refused.
Keyed steps refuse every authored `working-directory` at step, job-default or workflow-default scope; ordinary build directories remain supported.
It overlays workflow, job and step environment mappings and refuses names outside its closed set of release data variables and the canonical step-local `DEPLOY_KEY` binding.
Release-data bindings cannot read secrets, `github.token` or an unresolved `github` context.
It scans job text and inherited workflow environment separately for unresolved secret access, so copying or serializing the entire `secrets` context cannot bypass the deploy-key restriction.
YAML keys retain their scalar string spelling; duplicate, merged, compound or typed keys and recursive aliases are refused before they can hide policy input.
Every reusable-workflow call forwards only literal named secrets; implicit inheritance is refused, and the deploy key reaches only the authorized publisher calls under its own name.
The Bazel check receives every authored workflow and local action manifest that its policy reader can inspect.
This is a check of the static authored workflow boundary, not a sandbox against earlier trusted steps or actions changing the runner.

The final build tripwire, `release-push.sh no-credential`, runs under Bash 3.2 or newer before the helper initializes modern Bash features.
It checks Git configuration names, SSH directory entries and the presence of all five Git, SSH, deploy-key and OIDC credential variables, including empty-but-set variables.
Failed configuration reads or directory enumeration refuse the build rather than pass as an empty result.
It prints fixed diagnostic categories and variable presence, never configuration names, origins, SSH filenames, link targets, command stderr or credential values.
An untouched-runner check uses the runner's actual home, Git configuration and environment:

```sh
/bin/bash .github/scripts/release-push.sh no-credential
NO_CREDENTIAL_BASH=/bin/bash /bin/bash .github/scripts/release-push.test.sh no-credential
```

The second command isolates only synthetic cases and executes the whole helper with the selected interpreter.
It runs no archive or changelog fixtures and needs only Bash, Git and standard Unix tools.

The AWS provider's `verify` job ends with `verify-aws-provider.sh`, not a separate schema step and terminal tripwire.
The wrapper accepts only `--work-dir`, `--source-archive` and `--archive` data and runs the fixed provider `build.sh verify` path.
It captures the complete helper source and its own continuation before the verifier runs, then evaluates that source's `no-credential` path in subshells under the same Bash interpreter and process environment.
The final guard starts no new interpreter and reads no provider-writable helper or startup file.
The workflow checker admits only that exact terminal invocation in the AWS `verify` job, without a condition, error tolerance, custom shell or environment names outside `GOPROXY`, `NAME` and `VERSION`.
Every other dependency-running job still ends with the exact `release-push.sh no-credential` command.

On a disposable Darwin runner the wrapper reads the real system Git configuration and removes only a single exact `credential.helper=osxkeychain` binding.
An absent binding is allowed; unexpected values and failed reads or writes fail preparation.
This removes the helper binding, not Keychain contents or every possible Keychain capability.
The wrapper disables and boots out only `gui/<current UID>/com.openssh.ssh-agent` and requires both commands to succeed.
It requires a nonempty inherited `SSH_AUTH_SOCK` and retains its original value privately.
Before clearing the binding, it requires `/usr/bin/ssh-add -l` with that binding to exit 2 and `launchctl print` not to report a loaded service.
The socket pathname can remain after the service closes its endpoint; the wrapper neither waits for its disappearance nor treats its presence alone as a live agent.
Exit 1 means the agent answered without identities, not that it was removed.
The wrapper neither parses `launchctl print` output nor deletes sockets, kills processes or boots out domains.
Only after that proof does it unset the stale socket variable.
Linux makes no Git or service mutations.
After verification the complete guard and original-endpoint proof run again without cleanup, so introduced credentials or a resurrected endpoint fail.
A verifier error remains the result when the final checks pass.

The focused native fixture copies the checked-in wrapper and full helper into a temporary tree with a marker at the fixed provider `build.sh` path:

```sh
/bin/bash .github/scripts/verify-aws-provider.test.sh native
```

Run it on each native Darwin architecture with the runner's Bash 3.2, actual HOME, effective Git configuration and inherited environment.
It uses actual Git, noninteractive sudo, launchctl and `/usr/bin/ssh-add`; it does not isolate configuration discovery or stub preparation.
The marker asserts `SSH_AUTH_SOCK` is unset and returns success without running downloaded code.
This result is prepared-runner preparation and guard evidence only, not an untouched-runner pass, a release or a schema comparison.
Keep the original failed untouched-runner log separate from any prepared-runner success.

The synthetic provider fixture exercises the actual wrapper and whole helper with isolated HOME and Git configuration, known OS-program stand-ins and a fixed marker provider:

```sh
/bin/bash .github/scripts/verify-aws-provider.test.sh synthetic
bash .github/scripts/check-release-credentials.test.sh provider-boundary
```

The first command needs Python 3, Git and standard Unix tools in addition to the selected Bash.
Its synthetic SSH contact program replaces only the known `/usr/bin/ssh-add` backend path in the fixture copy; the native copy is unchanged.
The second command needs modern Bash, Python 3 with PyYAML and standard Unix tools.
Neither command downloads test inputs.

For a test image, [run the release workflow on your ref](../deployment.md).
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
Retry only the newest push-triggered production release with `gh run rerun <run-id> --failed`.
`release-ordered.yaml` keeps a separate queue for version assignment, versioned artifacts and publication for each release family.
After acquiring its queue slot, a release rejects sources outside `main` and sources older than a reserved tag in its own family.
Each planner compares inputs with the last published release, so an admitted run includes changes from skipped or cancelled predecessors.

The build has no prerequisites outside this repository.
After the first push there is one human action:
if the `legion-worker` GHCR package came out private, an anonymous `docker pull` fails until its visibility is set to public
— a package-settings action on GitHub with no API.
