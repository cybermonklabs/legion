# Report: testnats hub-image cluster test ported off `.github/ci-images.yaml` (INFRA-9512, TnPort)

Status: done, in main's form. Both testnats targets load and build on the remote route. `testnats_test`
passes there. `testnats_natslive_test` fails there only because the pod has no Docker: its HubImage
loader's `docker load` finds no container runtime, so the test never starts and there is no `--- PASS`
line. Main agreed to this outcome (CI's pull-request run gives the real pass). The edits are in
`/legion/scratch/tmp/impl9512/ws-tn` and are not committed (no jj or git writes there).
Scratch commit 4a224b8562425371d9aceda58bcc09a98d7c83f6: parent e3fd5a1c, holding the 7 files of ws-tn
copied byte for byte, pushed to `refs/heads/scratch/INFRA-9512-tn` (push exit 0). The scratch worktree is
removed; the commit is still in the shared repository and on the remote branch.

## Files changed (ws-tn)
- `packages/envoy/internal/testnats/image.go`: adds `hubImageEnv` (`LEGION_TEST_NATS_HUB_IMAGE`) and
  `LoadedHubImage(t)`. Where the variable is set, it returns that tag, the one the target loaded
  HubImage's pull under. It refuses a tag that does not end in `-` plus the first 8 hex digits of
  HubImage's digest, as `testpg.ImageFor` does for `LEGION_TEST_PG_IMAGE`. Where the variable is unset,
  it returns HubImage (plain `go test`).
- `packages/envoy/internal/testnats/image_cluster_live_test.go`: the yaml import and
  `.github/ci-images.yaml` are gone. `hubImageRow` now reads `bazel/images/images.MODULE.bazel` and
  `bazel/images/tags.bzl` and checks that:
  - exactly one `oci.pull` has HubImage's digest;
  - that pull's `image` is HubImage's repository (`docker.io/library/nats`);
  - the pull has a tag in `IMAGE_TAGS["//bazel/images:<its name>"]`;
  - that tag ends in the first 8 hex digits of the digest (the rule in the tags.bzl docstring);
  - the tag's release (`2.15.4-alpine`) is HubImage's own tag.
  The nats-server version comes from that tag, and the test compares it with each member's reported
  version, as before. The test starts `LoadedHubImage(t)`, which must be HubImage or that row's tag.
  The test reads the row before anything that needs Docker.
- `packages/envoy/internal/testnats/catchup_cluster_test.go`: the "image" subtest of
  `catchupClusterSources` starts `LoadedHubImage(t)`. It is in the same natslive target, whose Docker can
  no longer pull, so this change is needed. It is outside the brief's named list.
- `packages/envoy/internal/testnats/image_cluster.go`: the `StartImageCluster` doc says that a target
  which loads the image passes the loaded tag (as `LoadedHubImage` gives it), because that Docker cannot
  pull. No code change.
- `packages/envoy/internal/fanout/fanouttest/cluster.go`: the "image" cluster starts
  `testnats.LoadedHubImage(t)`. The `ClusterSetting` doc no longer names CI's old natslive step.
- `packages/envoy/internal/testnats/BUILD.bazel` and `packages/envoy/internal/fanout/fenceproof/BUILD.bazel`:
  see the next section.

`git grep ci-images -- packages/envoy`: after this change, no code reads the file. The remaining hits
are the released CHANGELOG text, mergebot testdata fixtures and a comment in a dispatch migration (all
from main, none of them reads the file).

## BUILD edits for Gazelle (written by hand; the caller runs Gazelle)
- `packages/envoy/internal/testnats/BUILD.bazel`:
  - add `load("//bazel/images:tags.bzl", "IMAGE_TAGS")`;
  - in `testnats_test`'s data (`# keep`), replace `//:.github/ci-images.yaml` with
    `//bazel/images:images.MODULE.bazel` and `//bazel/images:tags.bzl`;
  - remove the dep `@in_gopkg_yaml_v3//:yaml_v3` (no test file imports yaml now);
  - add `_HUB_IMAGE = "//bazel/images:ci_nats_2_15_4_alpine"`;
  - `testnats_natslive_test` (`# keep`) now reads
    `env = {"LEGION_TEST_NATS_HUB_IMAGE": IMAGE_TAGS[_HUB_IMAGE]}`, `images = [_HUB_IMAGE]` and
    `tags = ["requires-docker"]`;
  - remove `no-sandbox`, `requires-network` and `env_inherit = ["TESTCONTAINERS_RYUK_DISABLED"]`.
    `docker_refusal` refuses `no-sandbox` together with `requires-docker`; `test_tags` adds
    requires-network; `image_attributes` sets `TESTCONTAINERS_RYUK_DISABLED=true`. This follows
    `infra/aws:aws_natslive_test` and `internal/smoke:smoke_test`.
- `packages/envoy/internal/fanout/fenceproof/BUILD.bazel` (the only target that sets
  `ENVOY_FANOUT_TEST_CLUSTER=image`, so it is the target of fanouttest's image cluster):
  - same load and `_HUB_IMAGE`;
  - env gains `"LEGION_TEST_NATS_HUB_IMAGE": IMAGE_TAGS[_HUB_IMAGE]`;
  - `images = [_HUB_IMAGE]`, `tags = ["requires-docker"]`;
  - remove `no-sandbox`, `requires-network`, the `env_inherit` and the comment about the deleted
    pull-test-images step.
  This file is outside the brief's named list. I changed it because fanouttest/cluster.go now starts
  the loaded tag, and main's Docker rules require the target to declare the loader.

## Checks
- `gofmt -l internal/testnats/image.go internal/testnats/image_cluster_live_test.go internal/testnats/image_cluster.go internal/testnats/catchup_cluster_test.go internal/fanout/fanouttest/cluster.go`
  (in packages/envoy): no output.
- `go -C /legion/scratch/tmp/impl9512/ws-tn/packages/envoy vet -tags natslive -p 2 ./internal/testnats/... ./internal/fanout/fanouttest/`: no output, exit 0.
- Remote route. I added fenceproof to the brief's command so its BUILD edit is also loaded and built:
  `"$LEGION_REMOTE_TEST" --ref 4a224b8562425371d9aceda58bcc09a98d7c83f6 --bazel //packages/envoy/internal/testnats:testnats_test --bazel //packages/envoy/internal/testnats:testnats_natslive_test --bazel //packages/envoy/internal/fanout/fenceproof:fenceproof_test --test-arg '-test.run=^TestThreeHubImageServersFormOneJetStreamCluster$'`
  Run 20261225T072820Z-4a224b856242-9caf, class build-nosandbox-spot. The whole log is kept at
  `/legion/scratch/tmp/tmp.MBeA4pmOuG/remote-tn.log` (its source is
  gs://theorem-build-io/out/legion/20261225T072820Z-4a224b856242-9caf/pod.log). It has no ERROR line
  and no `no such target`:
  ```
  INFO: Analyzed 3 targets (716 packages loaded, 25032 targets configured).
  [1,213 / 1,569] [Sched] GoLink packages/envoy/internal/testnats/testnats_natslive_test_inner_/testnats_natslive_test_inner; 5s ...
  [1,564 / 1,571] 1 / 3 tests; [Sched] Testing //packages/envoy/internal/testnats:testnats_natslive_test; Downloading external/rules_oci++oci+ci_nats_2_15_4_alpine_linux_amd64/layout/blobs/sha256/c9e9464a...
  ==================== Test output for //packages/envoy/internal/testnats:testnats_natslive_test:
  Neither docker, podman nor nerdctl could be found.
  To use a different container runtime, pass an executable to the 'loader' attribute of oci_tarball.
  ==================== Test output for //packages/envoy/internal/fanout/fenceproof:fenceproof_test:
  Neither docker, podman nor nerdctl could be found.
  INFO: Found 3 test targets...
  INFO: Build completed, 2 tests FAILED, 1572 total actions
  //packages/envoy/internal/testnats:testnats_test                         PASSED in 2.3s
  //packages/envoy/internal/fanout/fenceproof:fenceproof_test              FAILED in 0.1s
  //packages/envoy/internal/testnats:testnats_natslive_test                FAILED in 0.1s
  Executed 3 out of 3 tests: 1 test passes and 2 fail locally.
  LEGION_REMOTE_TEST_EXIT=3
  ```
  So both testnats targets load. The natslive inner compiles, passes nogo and links. The loader for
  `ci_nats_2_15_4_alpine` is fetched. The two requires-docker targets then fail in with-tools.sh, while
  it loads the image, because the pod has no container runtime. No test of theirs started, so there is
  no `--- PASS` line for `TestThreeHubImageServersFormOneJetStreamCluster`.

## Use of the change (pod, `go test` and its compiled binary, no Docker)
- The test as written: `go test -tags natslive -p 2 -parallel 1 -count=1 -v -run '^TestThreeHubImageServersFormOneJetStreamCluster$' ./internal/testnats/`.
  It reads the row and passes `LoadedHubImage`. It then fails with `panic: rootless Docker not found`
  in `StartImageCluster` (image_cluster.go:79, `localDaemon`); the image argument has length 108, which
  is HubImage.
- `LEGION_TEST_NATS_HUB_IMAGE=ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-alpine-fa092d22` (the row's
  tag): passes both checks and reaches `StartImageCluster` with a 59-byte image (that tag), then the
  same Docker panic.
- Wrong inputs:
  - `LEGION_TEST_NATS_HUB_IMAGE=ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-a1289766`:
    `image_cluster_live_test.go:121: LEGION_TEST_NATS_HUB_IMAGE is ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-a1289766, which does not end in -fa092d22, the start of HubImage's digest: the target loads another image than HubImage (docker.io/library/nats:2.15.4-alpine@sha256:fa09…a523)`
  - `LEGION_TEST_NATS_HUB_IMAGE=ghcr.io/cybermonklabs/legion/ci:other-fa092d22`:
    `image_cluster_live_test.go:123: the test starts ghcr.io/cybermonklabs/legion/ci:other-fa092d22, neither HubImage … nor ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-alpine-fa092d22, the tag of its loader //bazel/images:ci_nats_2_15_4_alpine`
- Wrong image row. These were scratch-only: I edited copies of `images.MODULE.bazel` and `tags.bzl` in a
  `mktemp -d` tree and ran the binary from that tree's `packages/envoy/internal/testnats`. The workspace
  files were not touched, and the scratch tree is deleted. Each run fails before Docker, in 0.00s:
  - Digest of the `ci_nats_2_15_4_alpine` pull changed to `…aa524`:
    `image_cluster_live_test.go:120: bazel/images/images.MODULE.bazel holds 0 oci.pull rows whose digest is HubImage's sha256:fa092d225d8f01cf6a2e8dd0cb51f2dc9457a4cabc47996c18eb1c0bd79aa523, want exactly one: []`
  - Pull `image` changed to `ghcr.io/cybermonklabs/legion/ci`:
    `… the bazel/images/images.MODULE.bazel row ci_nats_2_15_4_alpine of HubImage pulls ghcr.io/cybermonklabs/legion/ci, not HubImage's repository docker.io/library/nats`
  - Tag ending changed to `fa092d23`:
    `… ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-alpine-fa092d23 ends in fa092d23, not fa092d22, the start of the pull's digest sha256:fa09…a523`
  - Tag version changed to `nats-2.15.3-alpine-fa092d22`:
    `… HubImage docker.io/library/nats:2.15.4-alpine@sha256:fa09…a523 is tagged "2.15.4-alpine", not 2.15.3-alpine, the release the bazel/images/tags.bzl tag … of its loader //bazel/images:ci_nats_2_15_4_alpine names`

## Departures and open points
- Acceptance asked for the test to pass on the remote route. That is not possible: the pod has no
  Docker. Main agreed to the proof above instead; CI's pull-request legs, which start
  `bazel/tools/test-docker.sh`, give the real pass.
- Two files outside the named list changed: `catchup_cluster_test.go` (its image subtests are in the same
  target) and `fenceproof/BUILD.bazel` (the target of fanouttest's image cluster). The reasons are above.
- Not verified ([INFERENCE]): that the data paths resolve in Bazel's runfiles. The test reads
  `../../../../bazel/images/{images.MODULE.bazel,tags.bzl}` relative to the package directory, the same
  way the old `../../../../.github/ci-images.yaml` with `//:.github/ci-images.yaml` worked. Under Bazel
  the test did not start, so this was not observed.
- Not run: fenceproof's tests, and the catch-up image subtests (both need Docker). Gazelle and
  buildifier were not run (no Bazel in the pod); the BUILD edits are written in Gazelle's form.
- No changelog fragment: `.changes/unreleased/INFRA-8633-fanout-rig-Added-…yaml` already describes
  `StartImageCluster`, and this change only moves where a test reads a fixed fact and which tag it
  starts. `docs/testing/bazel-test-containers.md` lists only examples of image variables, so I did not
  add `LEGION_TEST_NATS_HUB_IMAGE` there.
- Measured times: no new test. Under plain `go test`, the ported test takes 0.00s to its Docker
  failure; its time with Docker is not measured.
