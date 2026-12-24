# barrierread's fixtures

## stack.json

A clustered hub stack as `kubectl get configmap,deployment,replicaset,pod,statefulset,controllerrevision --namespace <ns> --output json` prints it: a `List` of the hub's ConfigMap, StatefulSet, two ControllerRevisions and three pods in `example-hub`, and the auth service's Deployment, two ReplicaSets and two pods in `example-auth`, a namespace of its own.

Each object's field shape was taken on 2026-12-20 from that command, run read-only through a pod's own ServiceAccount against a clustered hub's namespace and an auth service's namespace of a deployment.
The objects were then trimmed to the fields the reads use and the fields beside them that show the shape, and every name, namespace, label value, time and digest in them is a placeholder.

The tests fill three tokens before they decode it:

- `AUTH_CONF`: the auth.conf text the hub's ConfigMap holds, from `infra/core`'s renderer on the test's input;
- `DENY_RENDER_OF_AUTH_CONF`: the deny digest (`core.DenyRenderDigestOf`, which holds each static user's name and nonempty deny set alone) of the render the hub's pods rolled onto, on the update revision's template and the StatefulSet's own;
- `DENY_RENDER_OF_EARLIER_RENDER`: the deny digest of the render before it, on the older revision's template.

## registry/ and github/

The answers the production `Release` parses, copied byte for byte from the captures below.
Each read's argv, stdout, stderr and exit status were kept apart; a file here is that read's stdout (`.out`), or the stderr of a read that failed (`.err`).

### The registry, 2026-12-20T22:03:21Z

`buildx` v0.39.1 (`github.com/docker/buildx v0.39.1 334b63fe2bb0f0e89a8fd067704a0d113f57ec25`), the release's `buildx-v0.39.1.linux-amd64` checked against its `checksums.txt`, run as a standalone binary with `DOCKER_CONFIG` a new empty directory and no login.
ghcr.io answered every read anonymously.

| File | Command (`buildx imagetools inspect ...`) |
| --- | --- |
| `index-raw.out` | `--raw ghcr.io/cybermonklabs/legion/envoy@sha256:ac00a0034882625f315cd1339aa8a5cda6fec901fd9fc1b11a3009dbd60402e4` |
| `index-mediatype.out` | that index `--format '{{json .Manifest.MediaType}}'` |
| `index-platforms.out` | that index `--format '{{range .Manifest.Manifests}}{{.Platform.OS}}/{{.Platform.Architecture}}{{if .Platform.Variant}}/{{.Platform.Variant}}{{end}} {{end}}'` |
| `index-labels-linux-amd64.out`, `index-labels-linux-arm64.out` | that index `--format '{{json (index .Image "<platform>").Config.Labels}}'` |
| `image-raw.out` | `--raw ghcr.io/cybermonklabs/legion/envoy@sha256:bb8a13a0f323ccec7519b68cbcc1961f45d69b5d7c50777cd7df507ed25db21b`, the index's `linux/amd64` manifest |
| `image-mediatype.out` | that image `--format '{{json .Manifest.MediaType}}'` |
| `image-labels.out` | that image `--format '{{json .Image.Config.Labels}}'` |
| `missing-mediatype.out`, `missing-mediatype.err` | `ghcr.io/cybermonklabs/legion/envoy@sha256:0000000000000000000000000000000000000000000000000000000000000000 --format '{{json .Manifest.MediaType}}'`, exit 1 |

The index is `testenvoy.PinnedImage`.
Both platforms and the image name the revision `6cece6d2631cdcae657df24b08c873a9acc6e08d`, `testenvoy.PinnedRevision`.
The SHA-256 of `index-raw.out` is `ac00a0034882625f315cd1339aa8a5cda6fec901fd9fc1b11a3009dbd60402e4`, and of `image-raw.out` `bb8a13a0f323ccec7519b68cbcc1961f45d69b5d7c50777cd7df507ed25db21b`: each answer is the manifest its digest names.

### GitHub, 2026-12-20T22:09:55Z

`gh` 2.98.0, the calls the production `Release` makes:

| File | Command |
| --- | --- |
| `compare-identical.out` | `gh api repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...6cece6d2631cdcae657df24b08c873a9acc6e08d --jq '{status,behind_by}'` |
| `compare-ahead.out` | `.../compare/17827e45a324d2f1911d2a1dd51b59892bb0456b...6cece6d2631cdcae657df24b08c873a9acc6e08d`, the revision against its parent |
| `compare-behind.out` | `.../compare/b13e819d57758044a6879fb02979b07cb6a8e333...6cece6d2631cdcae657df24b08c873a9acc6e08d`, the revision against a later commit of main |
| `compare-diverged.out` | `.../compare/e8e1d26bdf25f82542a018411663ff985f7d6c7d...ec937c83ef1995440ed031ea9538f3d471f21106`, a branch's commit against main's head |
| `compare-main.out` | `.../compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...main` |
| `compare-unknown.out`, `compare-unknown.err` | `.../compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...0000000000000000000000000000000000000000`, exit 1 |
| `tag-commit.out` | `gh api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v9.3.0 --jq .sha` |
| `tag-missing.out`, `tag-missing.err` | `gh api repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v0.0.0-missing --jq .sha`, exit 1 |
