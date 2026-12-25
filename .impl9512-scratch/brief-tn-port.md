# Brief: port testnats' hub-image cluster test off the deleted `.github/ci-images.yaml` (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` for the rules (comments, pod limits, report), with these differences: your workspace is `/legion/scratch/tmp/impl9512/ws-tn`, a jj workspace at `legion/INFRA-9512`'s head e3fd5a1c (no uncommitted WIP from other workers); write only there; no jj or git writes (your caller commits the workspace as one commit).

## The defect
`packages/envoy/internal/testnats/BUILD.bazel`'s `testnats_test` lists `data = [..., "//:.github/ci-images.yaml"]  # keep`, and `image_cluster_live_test.go` (`TestThreeHubImageServersFormOneJetStreamCluster`, INFRA-8633's hub-image cluster) reads `../../../../.github/ci-images.yaml` to find HubImage's row and its nats-server version. main deleted `.github/ci-images.yaml` in #11787 (`git show ad0ac473f8 --stat`), so on this branch both testnats targets fail to load: `no such target '//:.github/ci-images.yaml'`.

## Goal (INFRA-8633's architect's instructions; follow main's current form, not a local one)
- `TestThreeHubImageServersFormOneJetStreamCluster` reads HubImage's version and digest from `bazel/images` (the `ci_nats_2_15_4_alpine` row: its `oci.pull` in `bazel/images/images.MODULE.bazel`, exported by `bazel/images/BUILD.bazel`, and its tag in `bazel/images/tags.bzl`'s `IMAGE_TAGS`), and checks HubImage against that row as it checked the CI images row.
- The target's data names that file (`//bazel/images:images.MODULE.bazel`, or what main's other tests name) in place of `//:.github/ci-images.yaml`.
- The cluster (`StartImageCluster`, `image_cluster.go`, and any caller in `fanouttest/cluster.go`) starts from the declared loader where main's Docker rules require it, as main's other Docker tests do: read how main starts its Docker tests (`bazel/images/tags.bzl`'s docstring, `docker_refusal`, the `images` attribute of `go_test` in `bazel/go/defs.bzl`, and a main test that starts a nats image, e.g. `git grep -n 'ci_nats_2_15_4' origin/main`), and do the same.
- If `testnats.HubImage` or any other code still reads the deleted file anywhere (`git grep -n 'ci-images' -- packages/envoy`), fix that in the same change.
- Run Gazelle? No: no Bazel in the pod; write BUILD edits by hand in Gazelle's form, and list them; your caller runs Gazelle.

## Checks
- `go -C /legion/scratch/tmp/impl9512/ws-tn/packages/envoy vet -tags natslive -p 2 ./internal/testnats/... ./internal/fanout/fanouttest/` clean; `gofmt -l` on your files empty.
- The remote route: make a git worktree under `$TMPDIR` at e3fd5a1c8fa47e02c37f1f9727147e3d23377c09, copy your files in, commit there, push only `HEAD:refs/heads/scratch/INFRA-9512-tn` (30-minute timeout; the leak check takes 4-7 minutes), then run `"$LEGION_REMOTE_TEST" --ref <sha> --bazel //packages/envoy/internal/testnats:testnats_test --bazel //packages/envoy/internal/testnats:testnats_natslive_test --test-arg '-test.run=^TestThreeHubImageServersFormOneJetStreamCluster$'` (keep the whole log): both targets must load, and the test must pass (not skip). Report the PASSED lines and the test's own `--- PASS` line.
- A negative control is not required for this port (it changes where a test reads a fixed fact); show instead that a wrong digest in the image row makes the test fail (a scratch-only edit, reversed).

Report path: `/legion/scratch/tmp/impl9512/report-tn-port.md`: files changed, BUILD edits for Gazelle, the remote run lines, anything left.
