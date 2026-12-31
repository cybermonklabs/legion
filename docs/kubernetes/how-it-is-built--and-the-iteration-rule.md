# How it is built — and the iteration rule

Production builds run in `release.yaml` on pushes to `main`.
A push run is in one of two concurrency groups, both with `cancel-in-progress: false` and no `queue: max`.
A push whose squash commit message ends with the line `Release-Lane: urgent` runs in `release-packages-main-urgent`, and every other push runs in `release-packages-main`.
So a newer push never stops a run that has started, and in each group one whole run finishes, publication included, before the next one starts.
Only one run waits in each group: GitHub keeps the one that arrived last and cancels the one it replaces before any of its jobs starts.
A waiting run at a newer commit carries the changes of the runs that it replaced, so those need no retry.
It can also be at an older commit, since two pushes can arrive out of order and a rerun keeps its commit.
Then the newer changes are released with the next push, or sooner if you rerun the newest push run with `gh run rerun <run-id>`.
The price is time: the releases of a group go one after another, and a change waits for the whole run under way before its own release starts.
An urgent repair need not wait for it.
The merge bot ends its squash message with the line `Release-Lane: urgent` when the pull request has the label `urgent-release`.
The bot always sends its own message body, so no pull request text reaches the body of a squash it makes; its title is still the pull request title, the first line, which never counts.
Whoever merges by hand writes that line as the last line of the squash message, after any copied pull request text.
Only the last line counts, in any capitals, with or without LF, CR or CRLF after it: the title, a line with more words such as `Release-Lane: urgent only during incidents`, the words inside a sentence, and a marker line that other lines follow, such as one inside a fenced example, do not make a push urgent.
A merger who copies a pull request description as the end of the message copies its last line too, so a description that ends with that exact line takes the urgent lane; the bot never copies one.
An urgent run starts beside the run under way in the other group.
Both groups plan and reserve tags in one queue, `release-production`.
Each signer publishes in a queue of its own, and the worker's `publish_worker` job, which reads the Legion source check again and then publishes the Legion version tag and release, holds `release-publish-legion`, so the runs of both groups publish Legion one at a time.
A publisher that a newer public release supersedes publishes nothing (`release-current-source.sh`), so public versions rise in commit order across both groups.
One case still costs time: when a newer commit reserves its version before an older one plans (an urgent run reserves while an older push waits, or an older run is rerun), the older run plans the higher version.
If that older run publishes first, the newer run publishes nothing, and its changes wait for the next push.
Each manual chosen-commit build is in a group of its own, named by its run id, so it neither waits for a release nor replaces one.
The `plan_and_reserve` job holds `release-production` with `queue: max` and `cancel-in-progress: false` while it calls `dispatch-grant-backfill.yaml` to plan and reserve tags.
The AWS provider's reservation waits in the same queue.
Every later production job requires that workflow to succeed; manual chosen-commit builds are independent of it and of its lock.
The workflow's read-only job allocates the eight automatic-version families together from one checkout.
It freezes their versions, public previous releases, notes and embedded plugin versions before any production build.
The next job reserves each planned tag at the run's exact source commit with its own GitHub token, without dependency setup or a deploy key.
Production builds start after that workflow finishes and run outside the shared lock.
A production build or publisher requires its family's reservation and any new plugin versions it embeds to be reserved.
Skipped plugin plans use their previous public versions.
A superseded plugin has no resolved version and cannot be embedded.
Manual chosen-commit image builds run this workflow from `main` with `source_commit`, without production planning, reservation or the production lock.
They create no production release tag.

GitHub can refuse a new tag when its source's workflow files no longer match `main`.
If tag creation returns 403 and authenticated reads prove that difference, the family is deferred and publishes no package or version image.
The next eligible push includes its unreleased changes.
An unproved 403, a read failure or another reservation failure stops the job.
An existing lightweight or annotated tag at the same source is accepted unchanged; a different source is refused.
Each signer's `publish` job holds a queue of its own (`release-publish-worker`, `release-publish-listener` or `release-publish-infra`) with the same settings, and checks the source before each versioned write it makes.
The worker image's commit and version tags, the Legion release, the Listener's commit indexes and the PostgreSQL fixture are written once per commit or per version, outside the signers' queues.
The worker's `publish_worker` job holds `release-publish-legion` with the same settings: runs of both push groups can reach it at once, and its last Legion source check and the Legion release are separate steps.
The Listener's indexes job and the PostgreSQL fixture job hold no queue.
The worker and Listener jobs among them run the same source check first, and the worker job runs it again just before the Legion version tag.
The check rereads the exact remote tag and refuses a missing or moved tag.
For an automatic-version family, a higher public release or a public release containing this source also stops publication.
The fixed-version AWS provider checks only its exact tag.
Publication never recreates the tag and creates the release without naming a target commit.
An interrupted publication can reuse its same-source reservation without advancing the notes boundary when its run plans again.
A bare reservation at a newer commit does not stop an older rerun; a public release that contains its source does.

Only the Listener's isolated comparison-pin writer receives the deploy key, after release publication.

The build exports an image archive without registry credentials.
The workflow runs its notice preparation action before the selected checkout's release planning scripts.
The versions in the selected `bazel/images/worker_notice_sources.bzl` and `.omp-pin` determine the notice sources.
If the Dockerfile uses the named notice context, the action stages it from the selected checkout with Bazel's repository cache.
For a test image, the action verifies the selected checkout's Bazel pin against the official release if it differs from the workflow's pin.
A self-contained Dockerfile collects its notice sources during its build.
For tools listed in `bazel/images/worker_notice_sources.bzl`, update the notice version and any changed source digests when the Dockerfile pin changes.
The image build rejects a version that differs from the notice sources.
Before publishing the worker image, the protected job in `worker-image.yaml` requires successful publication of each reserved Pi Envoy or Pi Legion release.
If Claude Envoy has a reserved release, its package download must also succeed.
For a new worker image, it verifies the local archive's digest and attests that digest before tagging.
Claude Envoy or Codex Envoy publication failures do not stop the worker.
It publishes the commit and Legion version tags from that archive without reading a newly uploaded manifest back from the registry.
It assigns `sha-<first 12 hex of commit>` before adding the Legion version tag and publishing the Legion archives.

For a test image, [run the release workflow from `main` and pass the source commit](../deployment.md).
The publisher records the `test-<full commit SHA>` tag and its digest without a production attestation.
It signs Dispatch's two images with [a statement of the commit they were built from](../deployment.md).
The files the image builds from are every context source `worker.Dockerfile` copies:
the root manifest, lockfile, patches and each root workspace's `package.json` (the frozen install);
the packages it copies whole — the Dockerfile (`packages/daemon/docker/**`), the three Oh My Pi plugins and what they bundle (`packages/pi-envoy/**`, `packages/pi-legion/**`, `plugins/pi-dispatch/**`, `packages/pi-shared/**`, `packages/envoy-client/**`, `packages/cipher-client/**`, `packages/contracts/**`), the skills (`skills/**`) and the prepack that stages them (`scripts/pi-plugin-prepack.sh`, with `scripts/plugin-skills.ts`, which reads which plugins ship each skill);
the Legion CLI's list and launcher (`.github/legion-cli.json` and `packages/legion-cli/launcher.js`) and the `legion-cli-release` program (`tools/legion-cli-release/`, `tools/go.mod` and `tools/go.sum`), which carries the launchers and installs the commands in the image;
the OMP pin (`.omp-pin`); the Go module the image compiles `legion` from (`packages/daemon/**`, but for its `_test.go` files and every `testdata` directory, which the `.dockerignore` drops) and its build inputs;
the context's `.dockerignore`; and the release workflow.
The Dockerfile probes the image before the final browser payload scan.
Both must pass before the workflow publishes the image.
The Go build inputs are `go.work`, `go.work.sum`, and `packages/envoy` (copied whole for the `agent-secrets` binary the image also builds), plus the whole `tools` module for `legion-carry`.
The build context leaves out tools' `_test.go` files, every `testdata` directory, and the test-only packages `tools/moves/internal/testrepo` and `tools/moves/internal/splittest`.
The image compiles these binaries at `go.work`'s Go version.
A release image does not compile the commands of `.github/legion-cli.json`: it takes the CLI release's platform package, checked against that release's `SHA256SUMS` ([packages/legion-cli/README.md](../../packages/legion-cli/README.md), "The worker image").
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
Only retry the newest push-triggered production release, with `gh run rerun <run-id> --failed`.
GitHub reruns use the original workflow and trigger, so an older rerun can attempt an obsolete release.
A rerun also waits in the release group and replaces the run that waits there, so do not rerun an older run while a newer one waits.
The `release-production` queue and each signer's queue keep up to 100 waiting entries without cancelling a running job; GitHub cancels additional entries.
The read-only source check runs again in each publishing job because GitHub does not guarantee start order.
Bare reservations never stop an in-flight publisher, but a newer public release stops an obsolete versioned publication.
Versioned packages compare their release inputs and fragments with their last public GitHub release.
Bare reservations, drafts and prereleases do not advance that comparison.

The build has no prerequisites outside this repository.
After the first push there is one human action:
if the `legion-worker` GHCR package came out private, an anonymous `docker pull` fails until its visibility is set to public
— a package-settings action on GitHub with no API.
