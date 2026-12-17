# Pin by digest, never by tag

`legion.yaml` `runtime.kubernetes.image` accepts only an image pinned by digest, `<repository>@sha256:<64 hex digits>`: the published `ghcr.io/cybermonklabs/legion-worker` image, or an image derived from it ([Per-deployment toolchains layer on top](per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top)).
A tag is mutable; the daemon must know exactly what it probed, so a tag reference is refused at startup with `runtime.kubernetes.image must be pinned by digest (@sha256:…)` (`packages/daemon/internal/config/kubernetes.go`).

Where the digest is published:

- the job summary of every run that pushes the image or keeps the one its `sha-` tag already names:
  `release.yaml`'s run on `main` or a dispatched `Worker Image` run (Actions → the run → Summary);
  the test target `//packages/daemon:worker_image` in a merge group's `ci.yaml` run builds and probes the image, pushes nothing and records no digest;

- the body of the `legion-v<version>` GitHub release, under "Worker image", which `release.yaml`'s `worker_image_release` writes once GitHub holds that release published for the run's commit, by this run or an earlier attempt of it, and only after that digest's attestation verifies (`gh release view legion-v<version> --json body -q .body`);

- `docker buildx imagetools inspect ghcr.io/cybermonklabs/legion-worker:<tag>` for a `sha-` or `<legion version>` worker-image tag.

A run that pushes the worker image publishes its `sha-<12 hex of the built commit>` tag.
This includes `release.yaml` runs and dispatched `Worker Image` runs.
Every run with `publish` enabled reads a tag before it builds: a release build reads `<image>:<its legion version>` first and, where the registry holds it, keeps that image; every other run, and a release whose version tag the registry does not hold, reads the commit's tag.
A non-release run that finds the tag reads only its digest, keeps that image and attests nothing: it reads no attestations or labels, even on `main`.
Only a release's own build, and its `worker_image_release`, which points the tag at the image the release names, may move an existing tag; builds of one commit wait in one group, so no dispatch builds beside a release's build and moves the tag after it (`.github/ci-notes/ci-job-worker-image.md`, "Why the build is grouped by commit and never cancelled").
It keeps the image only when `main`'s attestation for that commit verifies under the command below, its `org.opencontainers.image.version` label equals the release's version and its `org.opencontainers.image.revision` label is the commit; otherwise it builds, pushes and moves the commit's tag, which is the only tag a build pushes.
A release's version tag moves only in `worker_image_release`, onto a digest whose attestation that job verified.
With no tag, a run builds, pushes and attests its own image, subject to release.yaml's plugin-pair gate.
Registry and attestation read failures other than not found fail the job instead of causing a rebuild (`.github/ci-notes/ci-job-worker-image.md`, "Why the build keeps the image its commit's tag already names").
A release pushes its image before it attests it.
A non-release run keeps that image even before its attestation exists, so it cannot replace the image in that interval.
A merge group's build and the daily CI build publish no tag.

Only a `main` run adds a `<legion version>` tag, through `release.yaml`'s `worker_image_release` job.
It tags the exact digest that the run's `worker_image` job pushed or kept.
GitHub must hold the release of that version published for the run's commit, which `legion_tag` reads from GitHub after `publish` whatever `publish` ended as; an earlier attempt of the run may have published it.
This is apart from the plugin-pair gate, which decides whether `worker_image_attest` attests a new image at all.
The attest-only call must succeed, or report `skipped` together with the build call's `kept=true`.
When the build call kept an image, both jobs of the attest-only call skip, so the call reports `skipped`.
A failed or cancelled call remains refused even with `kept=true`, as does a skipped call without it.
The digest's attestation must verify against the command's policy below before the version tag is added.
A run from another ref publishes only the `sha-` worker-image tag and changes no release.
The package also currently holds `sha256-<image digest hex>` OCI referrer indexes from earlier proof runs;
each holds an attestation, not a worker image, so inspecting one does not print a worker-image digest.

A tag does not say which run published it.
A dispatched `Worker Image` run of a branch publishes the `sha-` tag of the branch's head too.
A pull request can edit the workflow, whose token can push, to point a `sha-` tag at any digest already in the package.
The digest's GitHub artifact attestation does say.
A dispatched `Worker Image` run attests only the digest it built and pushed with `actions/attest-build-provenance` and stores the attestation with GitHub.
`release.yaml` uses a second call after `publish`, and on `main` attests an image it built only when both plugins that image links are on npm; the call attests nothing when the build call kept an image.
Its Sigstore certificate carries what the run's OIDC token says, which no workflow edit can change:
its identity is the workflow file at the ref it was read from, and its source ref and source digest are the ref and commit the run started on.
A dispatch, also on `main`, that finds the tag keeps it and attests nothing.
The image therefore carries `main`'s attestation only where a run on `main` built it.
If another run pushed a non-release commit's tag first, a later run on `main` keeps it without adding `main`'s attestation.
Agent-infra's legion-pins check refuses a hand pin of that image: pin a release's image, or the image of a later `main` commit whose tag `main`'s own run pushed first.
To accept a digest only when a run on `main` built it from commit `<C>`, the commit its `sha-` tag names:

```bash
gh attestation verify oci://ghcr.io/cybermonklabs/legion-worker@sha256:… --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/worker-image.yaml@refs/heads/main \
  --source-ref refs/heads/main --source-digest <C, all 40 hex digits> \
  --deny-self-hosted-runners
```

This human-facing command states the whole acceptance policy.
The Legion release follower adds `--format json` when it parses the verified certificate fields; that changes output only, not what the command accepts:

- `--cert-identity` matches the identity exactly.
  `--signer-workflow` matches it only as a prefix, so it would also accept a workflow whose path merely starts with `worker-image.yaml`.

- `--source-ref` refuses a run started on another branch that calls `cybermonklabs/legion/.github/workflows/worker-image.yaml@main`:
  that run's identity names `refs/heads/main`, and its source ref names the other branch.

- `--source-digest` refuses an image a run on `main` built from another commit, such as an older `main` image a pull request run pointed `sha-<C>` at.

- `--deny-self-hosted-runners` refuses an otherwise matching attestation from a self-hosted runner.

A pull request run attests nothing.
A pull request that edits the workflow to attest anyway gets `refs/pull/<n>/merge` in both the identity and the source ref, and a run dispatched from another branch gets `refs/heads/<branch>` in both, so the first two policy flags each refuse them.

The attestation is separate from the image's own BuildKit provenance, which the build keeps off (`provenance: false`).
