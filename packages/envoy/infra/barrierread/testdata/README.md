# barrierread's fixtures

## stack.json

A Kubernetes `List` holding the hub's ConfigMap, StatefulSet, two ControllerRevisions and three pods in `example-hub`.
Their field shapes come from read-only Kubernetes responses captured on 2026-12-20.
Names, namespaces, label values, times and digests are placeholders.
The test server exposes these objects through the Kubernetes API paths that the production Source uses.
It refuses writes and has no login-service Deployment, ReplicaSet or pod.

The tests replace `AUTH_CONF` with the renderer's output, `DENY_RENDER_OF_AUTH_CONF` with the digest the update revision carries and `DENY_RENDER_OF_EARLIER_RENDER` with the earlier revision's digest.

## github/

These files are stdout (`.out`) or stderr (`.err`) from `gh` 2.98.0 on 2026-12-20.
They preserve the answers that the production Release parses.

| File | `gh api` endpoint |
| --- | --- |
| `compare-identical.out` | `repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...6cece6d2631cdcae657df24b08c873a9acc6e08d` |
| `compare-ahead.out` | `repos/cybermonklabs/legion/compare/17827e45a324d2f1911d2a1dd51b59892bb0456b...6cece6d2631cdcae657df24b08c873a9acc6e08d` |
| `compare-behind.out` | `repos/cybermonklabs/legion/compare/b13e819d57758044a6879fb02979b07cb6a8e333...6cece6d2631cdcae657df24b08c873a9acc6e08d` |
| `compare-diverged.out` | `repos/cybermonklabs/legion/compare/e8e1d26bdf25f82542a018411663ff985f7d6c7d...ec937c83ef1995440ed031ea9538f3d471f21106` |
| `compare-main.out` | `repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...main` |
| `compare-unknown.out`, `compare-unknown.err` | `repos/cybermonklabs/legion/compare/6cece6d2631cdcae657df24b08c873a9acc6e08d...0000000000000000000000000000000000000000`, exit 1 |
| `tag-commit.out` | `repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v9.3.0` |
| `tag-missing.out`, `tag-missing.err` | `repos/cybermonklabs/legion/commits/refs/tags/envoy-infra-v0.0.0-missing`, exit 1 |

Comparisons use `--jq '{status,behind_by}'`; tag reads use `--jq .sha`.
