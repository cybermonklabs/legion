# Pin by digest, never by tag

`legion.yaml` `runtime.kubernetes.image` accepts only an image pinned by digest, `<repository>@sha256:<64 hex digits>`: the published `ghcr.io/cybermonklabs/legion-worker` image, or an image derived from it ([Per-deployment toolchains layer on top](per-deployment-toolchains-layer-on-top.md#per-deployment-toolchains-layer-on-top)).
A tag is mutable; the daemon must know exactly what it probed, so a tag reference is refused at startup with `runtime.kubernetes.image must be pinned by digest (@sha256:…)` (`packages/daemon/internal/config/kubernetes.go`).

Where the digest is published:

- the `test-<full commit SHA>` tag from a [manual release workflow run](../deployment.md) on that ref, unless the publisher's summary names a `rollback_target`:
  such an image was checked against an older daemon release only, so do not deploy it as a daemon;

- the body of the `legion-v<version>` GitHub release, under "Worker image", when `release.yaml` released `legion` in the same run, written only after that digest's attestation verifies (`gh release view legion-v<version> --json body -q .body`);

- `docker buildx imagetools inspect ghcr.io/cybermonklabs/legion-worker:<tag>` for the `sha-<12 hex of commit>` production tag, the Legion version tag, or a `test-` tag.

The production worker build exports an image without registry write access.
The publisher in `worker-image.yaml` requires Pi Envoy and Pi Legion publication and any required Claude Envoy content scan before attesting the worker digest and adding the commit tag.
It reuses that tag only when the expected digest and source attestation match.
The same job adds the Legion version tag, attests the Legion archives, and names the image in the release.
It refuses to replace an existing tag with a different digest.

Manual test builds do not add a production attestation.
A registry tag does not establish provenance, even if its name matches a production commit.
The deployment verifies the digest's attestation before accepting a pin.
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

To verify a Legion archive published by this workflow, use the same signer and source checks:

```bash
gh attestation verify <legion-archive.tar.gz> --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/worker-image.yaml@refs/heads/main \
  --source-ref refs/heads/main --source-digest <release-commit> --deny-self-hosted-runners
```

Older Legion archives signed by the top-level publisher use `release.yaml` as their signer instead.
