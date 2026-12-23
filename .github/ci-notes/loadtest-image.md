# Notes for the loadtest image workflow

The derivations of `.github/workflows/loadtest-image.yaml`, which points into this file. Each
`# why:` line of that workflow names the section below that holds what its step or its job rests
on, in the order the lines stand in the workflow file; a step that is a copy of a step of the
listener release names that workflow's notes instead. In the text here, "this workflow" refers to
`.github/workflows/loadtest-image.yaml`, and "the caller" to
`.github/workflows/release-envoy-listener.yaml`.

## Why a workflow the listener release calls

The loadtest image is a stage of `packages/envoy/docker/Dockerfile`, the listener image's
Dockerfile, so it is built from the commits the listener's images are built from: the caller's job
`loadtest` calls this workflow in every run of the caller once the caller's ref job has passed,
release.yaml's call on main and every `workflow_dispatch` on a branch. On main that ref job admits
only a run whose pinned `release_sha` is the run's own commit, so `github.sha` here is the commit
the caller releases. One dispatch of the caller on a branch therefore builds
the listener's images and this one from one commit, and image-candidate.yaml pushes all of them
from that run once it has ended green (.github/ci-notes/image-candidate.md). The jobs are in a file
of their own, not in the caller, to keep the caller under the 64,000 bytes
`.github/scripts/check-workflow-files.sh` allows a workflow file.

This workflow has no trigger but `workflow_call`, so the caller's triggers are its triggers, and
`.github/scripts/check-image-trigger-paths.sh` reads this workflow's builds against the caller's
triggers. Its jobs run in the caller's run, so the production group of release.yaml, which holds
the caller on main, holds them too, and this workflow declares no group of its own. Its artifacts are the caller run's artifacts,
which is where image-candidate.yaml finds them. The caller's release_publish downloads
`pattern: legion-envoy-*` into the release's assets, so no artifact here starts with that name
(`loadtest-image-digest-<arch>` and `loadtest-image-oci-<arch>`). release_publish does not need the
call, so a failure here publishes no loadtest index and stops no Envoy release.

## Why the workflow level permissions are empty, and the two kinds of job

Every job declares its own permissions (ref, image, loadtest_docker, loadtest_push, loadtest_index,
loadtest_attest), so nothing runs under the workflow-level default, which stays empty, as the
caller's does. A called workflow's jobs get at most what the calling job grants, and GitHub starts
no run whose calling job grants less than the called jobs declare, so the caller's `loadtest` job
grants every scope declared here (rule 8 of `.github/scripts/check-workflow-files.sh`), and each job
here still gets only the scopes it declares.

image and loadtest_docker run scripts of this repository and the Dockerfile's build, so they hold
contents: read alone and end in the tripwire (`release-push.sh no-credential`). loadtest_push,
loadtest_index and loadtest_attest hold the credentials (packages: write, or id-token and
attestations: write) and run no dependency code: skopeo over the archives the legs hand over,
`docker buildx imagetools` over their digests, and one pinned action. None of them restores a cache
(`cache-mode: none`). `.github/scripts/check-release-credentials.sh` reads this file as it reads the
caller, so it refuses a change that undoes this split here too.

## What the image job derives, and why it is a build job

The push, index and attestation jobs name `ghcr.io/<owner>/<repository>/loadtest`, beside the
caller's `envoy` image: the image job takes `.github/scripts/repo-paths.sh envoy_image` and puts
`loadtest` in place of its last path element, since repo-paths.sh has no key of its own for it. So
moving the repository to another owner or name moves this image with the caller's. Those three jobs
hold credentials, and a job holding a credential runs no script of this repository but
release-push.sh (.github/scripts/check-release-credentials.sh), so they read the image job's
output. The image job holds contents: read alone, so it may run one, which makes it a build job,
hence the tripwire last. It assigns the script's answer to a variable before it writes the output,
as the caller's targets job does
(.github/ci-notes/release-envoy-listener.md#what-the-targets-job-reads-and-derives-and-why-it-is-a-build-job).

## The loadtest image, and its smoke test

The loadtest image is the Dispatch load test's own image, which the run's Job in
`dispatch-scratch` runs. The command `cluster.sh run-job`
(`packages/envoy/loadtest/cluster/cluster.sh`) prints that Job, whose container runs
`/usr/local/bin/cluster.sh` from this image in in-cluster mode. The image is the stage named
loadtest of `packages/envoy/docker/Dockerfile`, on the same pinned Debian base as the listener
image, carrying `cluster.sh` and its manifests, `kubectl` and `jq` (each by a pinned version and a
checked sha256, per platform, as the worker image pins its tools), Debian's `postgresql-client`
(the psql the recall check's reference runs with), the static `loadgen` and
`fixturebuckets` the loadgen-build stage builds (cluster.sh's up runs no go in in-cluster mode),
and a non-root user. A stage of the listener Dockerfile, not a file of its own, so it shares that
Dockerfile's Go source stage and the caller's `packages/envoy/**` push path covers it.

`loadtest_docker` builds it one leg per platform, on a runner of the leg's architecture, exactly as
the caller's `docker` job builds Envoy, with the same builder settings: a `load: true` smoke image
in a step of its own, so the smoke step runs the built image before the OCI archive is built, and
the archive build reuses that build's layers from the same builder; then the OCI archive
`loadtest_push` pushes on main
(.github/ci-notes/release-envoy-listener.md#why-the-image-is-built-one-leg-per-platform). The smoke
step, `.github/scripts/check-loadtest-image.sh`, runs `loadgen --help`, `cluster.sh --help`,
`kubectl version --client`, `jq --version` and `psql --version` in the built image. Both help
commands must exit 0 and print the expected text on stdout (`usage: loadgen`,
`cluster.sh run-job`). This checks that
the binaries load and that `cluster.sh` can source `/usr/local/common.sh`. The script is a file of
its own, as the receiver's check is.

## The push, the index and the attestation

On main alone, as the ref job decides
(.github/ci-notes/release.md#why-the-ref-job-and-not-githubref-decides-main), loadtest_push pushes
each leg's archive by its digest, with no tag, loadtest_index joins the two into the
`loadtest:<sha>` index, and loadtest_attest attests that index. Their steps are copies of the
caller's docker_push and image_index steps, since a called workflow cannot read the caller's YAML
anchors, and the caller's notes say why each is so
(.github/ci-notes/release-envoy-listener.md#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main
and .github/ci-notes/release-envoy-listener.md#what-image_index-does-and-why-it-checks-each-digest).
A branch's run skips all three: image-candidate.yaml pushes the branch's archive as
`loadtest:<sha>` once the caller's run has ended green, with no attestation.

## What the attestation names, and how to verify it

The attestation's Sigstore certificate names the workflow file whose job signed, and a job of a
called workflow signs as that file: loadtest_attest signs as this file, at the caller's ref, not as
the caller, as release.yaml's check of the worker image names worker-image.yaml, the workflow
release.yaml calls. So a loadtest digest verifies against this file on main:

```sh
gh attestation verify oci://ghcr.io/cybermonklabs/legion/loadtest@sha256:… --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/loadtest-image.yaml@refs/heads/main \
  --source-ref refs/heads/main --deny-self-hosted-runners
```

and `--source-digest <the commit its tag names>` pins the commit as well. The subject is the
index's digest, which loadtest_index writes and `cluster.sh run-job --image` takes. The listener's
own images are attested by the caller's jobs, whose certificate names the caller
(.github/ci-notes/release-envoy-listener.md#what-the-image-attestation-proves-and-why-attest-stays-in-this-file).
