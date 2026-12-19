# How it is built — and the iteration rule

The image is `//packages/daemon/image:image`, an `oci_image` rules_oci composes from declared, digest-pinned layers: the Debian base and package set, the downloaded tools, the Go binaries, the Bun installs and plugin packs, GNU tar built from source, and the files this repository writes (`packages/daemon/image/BUILD.bazel` lists each layer).
Every download it reads is held to a SHA-256 its pin names, and the build reads no network beyond those downloads.
`.github/workflows/worker-image.yaml` publishes it on the GitHub-hosted runner, in four jobs:
`targets` derives the image's repository;
`build` runs Bazel with the release's stamp (`packages/daemon/image/status/status-release.sh`), runs `//packages/daemon/image:probes_test` and `:tar_control_test` on the image it built, and hands the image over as an OCI archive with its digest, holding no write scope and no remote-cache input on any ref;
`push` runs no code of the checkout and pushes that archive with `skopeo`, as the digest the build wrote;
and `attest` attests it.
The image is pushed with the workflow's own `GITHUB_TOKEN`: no third-party builder, no project variable, no extra credential.
It runs (1) from `release.yaml` on every `main` run (its push paths include every file the image builds from):
a build-only call beside the `publish` job, linking the plugin pair `legion_build` decided, then an attest-only call after `publish`;
and (2) by `gh workflow run worker-image.yaml --ref <ref>`, which builds that ref's head, pushes its `sha-` tag and attests it when no tag exists, or keeps the image an existing tag names and attests nothing, including on `main`.
`e2e.yaml`'s `head-worker-image` job makes that dispatch on the e2e run's branch before each kind proof that reads its own head's image.
Builds of one commit share one concurrency group, and no run cancels a build that has started.
`.github/ci-notes/ci-job-worker-image.md`, "Why the build is grouped by commit and never cancelled", says when a newer run replaces one that waits.
`ci.yaml` does not call this workflow.
CI builds the image through its tests, which push and attest nothing: `:probes_test`, `:release_marker_refusal_test`, `:tar_control_test` and `:postinst_parity_test` start the image or its base on the test Docker (`requires-docker`, tagged `merge-group-placement`, so no pull request run starts them), and `//packages/daemon/image/tar:tar_build_test`, `:tar_checks_test`, `:musl_version_test`, `//packages/daemon/image/apt:pgdg_set_test` and `//tools/notices-lock:notices_lock_check_test` check its parts with no container.
Each is an ordinary Bazel test, so the remote cache serves its result to a run whose change leaves its inputs alone, and a change to any input of the image reaches each test that reads it.
What a pod executes is part of the image's behaviour
— the command a Sandbox pod runs, the launch probes `legion probe-image` runs in the image's final probe and in the Go daemon's probe Sandbox, and every package they import
— so a change to any of it reaches the image's tests in its merge group, and a change that breaks the image fails that merge group rather than merging and publishing nothing.
The image compiles its Go binaries with the SDK `go.work` selects, so a change that moves it rebuilds them in the same run.
No pull request or merge group run calls `worker-image.yaml`, so none holds the `packages: write`, `id-token` or `attestations` scopes its jobs declare (`.github/ci-notes/ci-job-worker-image.md`, "Why the workflow declares these permissions").

**The image is published only by this workflow, on the GitHub-hosted runner.**
Build it nowhere else but CI and a `builds` Job: its cold build runs about 13 minutes on 4 CPUs, far past what a workstation or an issue pod should give it.
The final probe asserts that the completed filesystem contains no Chrome payload, Chrome archive or downloaded browser cache (`packages/daemon/image/probes/90-browser-free.py`).
That root-only check scans ELF contents for the pinned browser's `ChromeMain` symbol, including renamed binaries, and rejects browser resources, Chrome-containing ZIP archives and download-cache directories.
The shell launcher is allowed; matching a filename alone is not the ELF check.
The scan streams ELF reads over the finite image tree and fails the probe on a detected payload or an unexpected read error.
No layer downloads Chrome, and the package set never holds Debian's `chromium` package.
A failed probe fails the build job, so the workflow publishes no such image.
Iterate on a branch by dispatching the build there (trigger 2, `gh workflow run worker-image.yaml --ref <branch>`), not by pushing to a pull request, whose run starts no container test of the image;
check the workflow statically (actionlint, with the command in `.github/ci-notes/README.md`, which runs the actionlint, the shellcheck and the severity that CI runs), and run each layer's own test by name in a `builds` Job.
Test the `chromium` launcher without building the image with `packages/daemon/docker/chromium/smoke.sh`: it runs the launcher from source in its own user, mount and PID namespace, with a private `/opt` and `/legion` under `TMPDIR`, and downloads the pinned archive twice.
It needs Linux user and mount namespaces, `unshare`, `mount`, `curl`, `unzip`, `flock`, `setsid`, Chrome's shared libraries and a set `TMPDIR`; inside the namespace it runs as root, so it does not prove a launch as the built image's uid 1000.
A branch's dispatch builds and pushes the `sha-` tag of the branch's head only where no tag exists, and that build's attestation names the branch, so the verify command in [Pin by digest, never by tag](pin-by-digest-never-by-tag.md#pin-by-digest-never-by-tag) refuses it:
pin a deployment only to a digest a run on `main` built.
A second dispatch at the same head keeps the tagged image and attests nothing, even when its only attestation names a branch.
Pulling and running the published image locally is fine.
Read a failed build's log before you run it again.
A dispatched or `release.yaml` build that failed for a cause outside the change, such as a lost runner (`docs/testing.md`, "A CI job that failed with no log at all") or a download that failed, is re-run once with `gh run rerun <run-id> --failed`;
a failure the change caused needs a fix and a new build.
A merge group's run is never re-run: ci-ok fails a re-run attempt of a merge-group run, and the queue tests the change again only in a new group.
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
