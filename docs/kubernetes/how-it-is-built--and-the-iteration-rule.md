# How it is built — and the iteration rule

`.github/workflows/worker-image.yaml` builds on the GitHub-hosted runner with `docker/setup-buildx-action` and `docker/build-push-action` (the pair `release-envoy-listener.yaml` uses).
Its layer cache is the GitHub Actions cache under the image's own scope (`cache-from: type=gha,scope=worker-image`).
Only a build on `main` writes it, only the final image's layers (`cache-to: type=gha,mode=min,scope=worker-image,ignore-error=true`);
a merge group's or a branch's build reads what main wrote and writes none, and GitHub never lets a `main` run restore a branch's entries, so no build off `main` can put a layer into the attested release build (`.github/ci-notes/ci-job-worker-image.md`, "Why only main writes the layer cache").
The image is pushed with the workflow's own `GITHUB_TOKEN`: no third-party builder, no project variable, no extra credential.
It runs (1) from `release.yaml` on every `main` run (its push paths include every file the image builds from):
a build-only call beside the `publish` job, linking the plugin pair `legion_build` decided, then an attest-only call after `publish`;
(2) from the `worker-image` job of `ci.yaml` on the first attempt of a merge group whose change reaches that job's Bazel targets (its `worker_image` output): the image target `//packages/daemon:worker_image`, whose data hold every file the build reads, and the job's step files, `//.github/ci/jobs:worker-image_steps`
— building and probing the group's commit, and pushing and attesting nothing
— and (3) by `gh workflow run worker-image.yaml --ref <ref>`, which builds that ref's head, pushes its `sha-` tag and attests it when no tag exists, or keeps the image an existing tag names and attests nothing, including on `main`.
`e2e.yaml`'s `head-worker-image` job makes that dispatch on the e2e run's branch before each kind proof that reads its own head's image.
No pull request run builds the image (`.github/ci-notes/ci-job-worker-image.md`, "Why the job runs on merge groups only").
Builds of one commit share one concurrency group, and no run cancels a build that has started.
`.github/ci-notes/ci-job-worker-image.md`, "Why the build is grouped by commit and never cancelled", says when a newer run replaces one that waits.
The files the image builds from are every context source `worker.Dockerfile` copies:
the root manifest, lockfile, patches and each root workspace's `package.json` (the frozen install);
the packages it copies whole — the Dockerfile (`packages/daemon/docker/**`), the two plugins and what they bundle (`packages/pi-envoy/**`, `packages/pi-legion/**`, `packages/pi-shared/**`, `packages/envoy-client/**`, `packages/contracts/**`), the skills (`skills/**`) and the prepack that stages them (`scripts/pi-plugin-prepack.sh`);
the OMP pin (`.omp-pin`); the Go module the image compiles `legion` from (`packages/daemon/**`, but for its `_test.go` files and every `testdata` directory, which the `.dockerignore` drops) and its build inputs;
the context's `.dockerignore`; and the workflows (`worker-image.yaml`, and `ci.yaml`, which calls it on a merge group).
What a pod executes is part of the image's behaviour
— the command a Sandbox pod runs, the launch probes `legion probe-image` runs in the image's final step and in the Go daemon's probe Sandbox, and every package they import
— so a change to any of it builds the image in its merge group, and a change that breaks the image fails that merge group rather than merging and publishing nothing.
The Go build inputs are `go.work`, `go.work.sum`, and `packages/envoy` (copied whole for the `agent-secrets` binary the image also builds), plus `tools/go.mod`, `tools/go.sum`, `tools/moves/cmd` and `tools/moves/internal` for `legion-carry`.
The context and the image target's data leave out tools' `_test.go` files, every `testdata` directory, and the test-only packages `tools/moves/internal/testrepo` and `tools/moves/internal/splittest`.
The image compiles these binaries at `go.work`'s Go version, so a change that moves it past the build stage's Go fails its merge group rather than the next image build.
`.github/scripts/check-image-trigger-paths.sh` (the lint job of `ci.yaml`) parses the Dockerfile and fails when trigger (1)'s push paths or the data of trigger (2)'s image target miss a file it reads, so these lists cannot drift from it.
It does not hold trigger (2) to the other direction, a file the build does not read (one the `.dockerignore` drops, or one no `COPY` names):
it reads the `worker-image` job as one that does more than build an image, passes that direction over for it, and prints that it did.
The image target's data name `packages/daemon`, `packages/envoy` and `packages/pi-legion` by their `context_tree` aggregates, and `packages/contracts` and each `tools/moves` package `legion-carry` builds from by its `context_files` filegroup, which leave out the Go test files and the `testdata` directories the `.dockerignore` drops, so a change to only those builds no image.
Those aggregates still hold the other files the `.dockerignore` drops there, so a merge group that touches only one of them (under `packages/envoy/infra/`, or a changelog fragment) builds the image too: a run that costs runner time and misses no test.
Trigger (2) selects by the change from main's commit under the merge group (the merge base that `ci.yaml`'s base step finds with `.github/scripts/edited-migrations-base.sh`) to the group's head, which holds the queued pull request's whole change and those of any entries ahead of it, so a pull request whose last push touched none of those files still gets the build.
The `worker-image` job of `ci.yaml` grants the called workflow every scope it declares, `packages: write` among them, since GitHub refuses a caller that grants less, and a merge group's build pushes nothing with it.
The `attest` job's `id-token` and `attestations` scopes reach a merge group's run only if a change drops that job's `if:`, and its attestation then names the queue's branch (`refs/heads/gh-readonly-queue/main/…`), which the verify command in [Pin by digest, never by tag](pin-by-digest-never-by-tag.md#pin-by-digest-never-by-tag) refuses (`.github/ci-notes/ci-job-worker-image.md`, "Why the workflow declares these permissions").

The hosted build retries selected downloads without changing their integrity checks.
If a required download still fails after its retries, the build fails.

**The image is built only by this workflow, on the GitHub-hosted runner.**
Never build it on a workstation — no `docker build`, `docker buildx`, or `docker compose build`:
an unrelated buildx job took the devbox host to load 646 on 2026-09-12 and the Legion daemon with it (the CI runner is not a workstation).
Iterate on a branch by dispatching the build there (trigger 3, `gh workflow run worker-image.yaml --ref <branch>`), not by pushing to a pull request, whose run builds no image;
check the Dockerfile and workflow statically (`hadolint`, and actionlint with the command in `.github/ci-notes/README.md`, which runs the actionlint, the shellcheck and the severity that CI runs) and run `bun test` for the TypeScript.
A branch's dispatch builds and pushes the `sha-` tag of the branch's head only where no tag exists, and that build's attestation names the branch, so the verify command in [Pin by digest, never by tag](pin-by-digest-never-by-tag.md#pin-by-digest-never-by-tag) refuses it:
pin a deployment only to a digest a run on `main` built.
A second dispatch at the same head keeps the tagged image and attests nothing, even when its only attestation names a branch.
Pulling and running the published image locally is fine.
Read a failed build's log before you run it again.
A dispatched or `release.yaml` build that failed for a cause outside the change, such as a lost runner (`docs/testing.md`, "A CI job that failed with no log at all") or a download that still failed after its retries, is re-run once with `gh run rerun <run-id> --failed`;
a failure the change caused needs a fix and a new build.
A merge group's build is never re-run: a re-run attempt of a merge-group run skips this job (`github.run_attempt == '1'`), and the queue tests the change again only in a new group, which builds the image again (`.github/ci-notes/ci.md`, "Why a re-run attempt of a merge-group run is refused in a step").
In a `release.yaml` run, `--failed` keeps the build jobs' recorded outputs, and a failed `publish` reruns whole, each step safe to repeat:
npm reuses a published version, the tag step accepts its own tag, the push to `main` pushes nothing once `main` holds that version, and the release step reuses a published release.
A whole-run rerun of `release.yaml`, or a `workflow_dispatch` of it while main's tip still carries a `legion-v` tag, re-executes `legion_build`, which reads that tag and decides the same version (`release-push.sh version` releases again a tag that names the run's commit;
the job holds only `contents: read` and no secret, so its rerun writes nothing), and `publish` releases that tag again, each step safe to repeat:
the image is not rebuilt where the first attempt's `worker_image_attest` attested it, since the build keeps that image under the commit's `sha-` tag, which carries that same version as its label;
`worker_image_release` tags that same digest with the `<legion version>` tag again, and the release body's "Worker image" names it.
Where the first attempt attested no image, as when its `publish` failed before both plugins were on npm, no release named that image: the rerun builds the image again, moves the `sha-` tag to it, and names the new build.
`release-envoy-listener.yaml` needs no re-run when its `release_publish` finds, at "Confirm the version", that another run took the tag first:
it publishes nothing and, when its commit still needs a release and no later run on main still running holds it, starts a new run on main itself by `workflow_dispatch`, which decides the version again and re-stamps the binaries.
That dispatched run is a concurrency group of its own, so no newer push to main replaces it while it waits; of the pushes waiting in the workflow's own per-ref group only the newest builds, and it holds the replaced commit's change.

The build has no prerequisites outside this repository.
After the first push there is one human action:
if the `legion-worker` GHCR package came out private, an anonymous `docker pull` fails until its visibility is set to public
— a package-settings action on GitHub with no API.
