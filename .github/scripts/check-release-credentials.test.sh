#!/usr/bin/env bash
# Tests for the credential boundary in the release workflows and Dispatch grant backfill:
# a job that holds a credential runs no dependency code, uses only allow-listed actions,
# restores no cache and holds the deploy key only in a step that runs release-push.sh push-pin;
# a job that runs dependency code holds no credential, packages: write among them, and ends in the
# no-credential tripwire; every checkout persists no credential, and a checkout comes before the
# step that runs release-push.sh;
# a step's local composite actions are read once each per walk, and one outside the checkout is
# refused, never read;
# Main pushes alone use the production queue and pass the event SHA to the signers.
# A downstream job condition calls `always()` and tests the result of every job whose outputs it reads.
# The test image publisher checks out nothing and admits only a manual release build
# on another ref of this repository. The check is a tripwire over named patterns (the commands,
# actions and paths its lists hold), not a proof that no other code runs, and these cases exercise
# those patterns, on each side of each line.
#
# Each case builds a miniature repository under a temporary directory, with the real script and
# the shell_commands.py and workflow_conditions.py modules it imports symlinked into it and the
# workflows written green, and mutates one file.
#
# Run from anywhere: .github/scripts/check-release-credentials.test.sh
# CI runs it as //.github/scripts:check_release_credentials_test, in a test leg of ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-release-credentials.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

# fixture <name>: a tree with the checker, its modules, and the green workflows.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows"
  ln -s "$check_script" "$root/.github/scripts/check-release-credentials.sh"
  ln -s "$script_dir/shell_commands.py" "$root/.github/scripts/shell_commands.py"
  ln -s "$script_dir/workflow_conditions.py" "$root/.github/scripts/workflow_conditions.py"
  write_green "$root/.github/workflows"
  printf 'jobs: {}\n' > "$root/.github/workflows/dispatch-ci-inputs.yaml"
  echo "$root"
}

run_check() {
  local root=$1
  set +e
  out=$(cd "$root" && "./.github/scripts/check-release-credentials.sh" 2>&1 | tr -d '\000')
  status=$?
  set -e
}

# mutate <file> <old> <new> [nth]: replaces the nth (default: the only) literal occurrence of <old>
# with <new>. A fixture without that occurrence fails the run, so a case cannot pass by mutating
# nothing.
mutate() {
  python3 - "$1" "$2" "$3" "${4:-0}" <<'PY'
import sys

path, old, new, nth = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
text = open(path).read()
count = text.count(old)
if nth == 0 and count != 1:
    sys.exit(f"{path}: expected exactly one occurrence of {old!r}, found {count}")
if nth > count:
    sys.exit(f"{path}: expected at least {nth} occurrence(s) of {old!r}, found {count}")
start = -1
for _ in range(max(nth, 1)):
    start = text.index(old, start + 1)
open(path, "w").write(text[:start] + new + text[start + len(old):])
PY
}

line_of() {
  grep -n -m1 -- "$2" "$1" | cut -d: -f1
}

SHA=3d3c42e5aac5ba805825da76410c181273ba90b1
RELEASE=.github/workflows/release.yaml
ORDERED=.github/workflows/release-ordered.yaml
LISTENER=.github/workflows/release-envoy-listener.yaml
INFRA=.github/workflows/release-envoy-infra.yaml
BACKFILL=.github/workflows/dispatch-grant-backfill.yaml

# write_green <workflows dir>: release-ordered.yaml exercises a build job (install, setup-bun, a `go build` behind `&&`,
# install-changie, release-plan.sh, upload, tripwire) with an `if:` of its own, two
# credentialed publish jobs (setup-node, `npm publish` of the handed tarball, the tag push and a
# GitHub release) whose `if:` calls `always()` and tests the result of the build whose outputs it
# reads, a plain job that checks out and runs no dependency code, and push-only reusable workflow
# calls. pi_legion_publish needing pi_envoy_publish and testing its result is a generic rule-5
# shape, a chain of skippable jobs, which the if-two-needs-one-result and if-steps-less-job cases
# below mutate. The listener: a docker
# build job (contents: read, a build-push to an OCI archive, upload, tripwire), a docker_push job
# on main (`packages: write`, download, login, skopeo) and release_publish with
# `docker buildx imagetools create`. Infra: a build job (install-pulumi, `pulumi
# package get-schema`, tripwire) and a publish job. The notes names job reads the term list from
# the `release` Environment and scans the notes without running dependency code. The backfill: a
# render job (contents: read, setup-go, `go run`, upload, tripwire) and an upload job
# (`contents: write`, a sparse checkout, download, `gh release download` and `release-push.sh
# add-asset`) whose `if:` calls `always()` and tests render's result.
# The test image publisher consumes only archives from a successful manual release build.
write_green() {
  local dir=$1
  cat > "$dir/release.yaml" <<'YAML'
name: Release Packages
run-name: ${{ github.event_name == 'workflow_dispatch' && format('Release Packages [{0}] {1} (test)', inputs.publish_test_images || 'none', inputs.request_id || '-') || '' }}
on:
  push:
    branches: [main]
  workflow_dispatch:
    inputs:
      request_id:
        type: string
      publish_test_images:
        type: choice
        options: [none, worker, listener, all]
        default: none
permissions: {}
jobs:
  envoy_image_build:
    if: github.event_name == 'push' || github.ref != 'refs/heads/main'
    runs-on: ubuntu-24.04
    permissions: &build_permissions
      contents: read
    steps: &build_steps
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - uses: docker/build-push-action@3d3c42e5aac5ba805825da76410c181273ba90b1
      - run: .github/scripts/release-push.sh no-credential
  merge_window_docker:
    if: github.event_name == 'push'
    runs-on: ubuntu-24.04
    permissions: *build_permissions
    steps: *build_steps
  intake_receiver_docker:
    if: github.event_name == 'push'
    runs-on: ubuntu-24.04
    permissions: *build_permissions
    steps: *build_steps
  nats_hub_build:
    if: github.event_name == 'push'
    runs-on: ubuntu-24.04
    permissions: *build_permissions
    steps: *build_steps
  loadtest_image_build:
    if: github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main'
    runs-on: ubuntu-24.04
    permissions: *build_permissions
    steps: *build_steps
  worker_source:
    runs-on: ubuntu-24.04
    permissions: *build_permissions
    steps: *build_steps
  release:
    needs: worker_source
    if: always() && !cancelled() && needs.worker_source.result == 'success' && needs.worker_source.outputs.source != ''
    uses: ./.github/workflows/release-ordered.yaml
    cache-mode: write
    permissions:
      actions: read
      contents: write
      packages: write
      id-token: write
      attestations: write
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
    with:
      family: worker
      worker_source: ${{ needs.worker_source.outputs.source }}
  envoy_release:
    needs: [envoy_image_build, merge_window_docker, intake_receiver_docker]
    if: >-
      always() && !cancelled() && github.event_name == 'push' &&
      needs.envoy_image_build.result == 'success' && needs.merge_window_docker.result == 'success' &&
      needs.intake_receiver_docker.result == 'success'
    uses: ./.github/workflows/release-ordered.yaml
    cache-mode: write
    permissions:
      actions: read
      contents: write
      packages: write
      id-token: write
      attestations: write
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
    with:
      family: listener
  infra_release:
    if: github.event_name == 'push'
    uses: ./.github/workflows/release-ordered.yaml
    cache-mode: write
    permissions:
      actions: read
      contents: write
      packages: write
      id-token: write
      attestations: write
    with:
      family: infra
  nats_publish:
    needs: nats_hub_build
    if: always() && !cancelled() && github.event_name == 'push' && needs.nats_hub_build.result == 'success'
    uses: ./.github/workflows/release-envoy-infra.yaml
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
    with:
      nats_digest: ${{ needs.nats_hub_build.outputs.digest }}
YAML
  cat > "$dir/release-ordered.yaml" <<'YAML'
name: Order package releases
on:
  workflow_call:
    inputs:
      worker_source:
        type: string
      family:
        type: string
        required: true
    secrets:
      PRIVATE_NAME_TERMS:
        required: false
      DEPLOY_KEY:
        required: false
permissions: {}
concurrency:
  group: ${{ github.event_name == 'push' && format('release-production-{0}-{1}', inputs.family, inputs.worker_source) || format('release-test-{0}-{1}', github.run_id, inputs.family) }}
  cancel-in-progress: false
  queue: max
jobs:
  pi_envoy_build:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    if: github.ref == 'refs/heads/main'
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: ./.github/actions/setup-bun
      - name: Install dependencies
        run: bun install --frozen-lockfile
      - name: Build the daemon
        run: cd packages/daemon && go build ./cmd/legion
      - uses: ./.github/actions/install-changie
      - name: Render the changelog entries
        run: .github/scripts/release-plan.sh pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/notes" -- packages/pi-envoy
      - uses: actions/upload-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: pi-envoy-tarball
          path: packages/pi-envoy/*.tgz
      - name: Check this job holds no credential (tripwire)
        run: .github/scripts/release-push.sh no-credential
  pi_envoy_publish:
    needs: pi_envoy_build
    if: always() && needs.pi_envoy_build.result == 'success' && needs.pi_envoy_build.outputs.skip != 'true'
    runs-on: ubuntu-24.04
    permissions:
      contents: write
      id-token: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: actions/setup-node@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          node-version: "24"
          registry-url: "https://registry.npmjs.org"
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: pi-envoy-tarball
          path: tarball
      - name: Check the hand-over
        id: handed
        env:
          VERSION: ${{ needs.pi_envoy_build.outputs.version }}
        run: |
          stem="sjawhar-pi-envoy-$VERSION"
          tag=$("$GITHUB_WORKSPACE/.github/scripts/release-push.sh" handed pi-envoy-v "$VERSION" tarball "$stem.tgz")
          { echo "tag=$tag"; echo "stem=$stem"; } >> "$GITHUB_OUTPUT"
      - name: Publish to npm
        env:
          STEM: ${{ steps.handed.outputs.stem }}
        run: npm publish "tarball/$STEM.tgz" --access public --provenance
      - name: Advance pin
        env:
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
          TAG: ${{ steps.handed.outputs.tag }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"
      - name: Create GitHub release
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
          TAG: ${{ steps.handed.outputs.tag }}
          STEM: ${{ steps.handed.outputs.stem }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" release "$TAG" "Pi Envoy v1" "tarball/$STEM.tgz"
  pi_legion_publish:
    needs: [pi_legion_build, pi_envoy_build, pi_envoy_publish]
    # pi_legion_build names no job of this fixture: the checker ignores a dangling needs name on
    # purpose (GitHub refuses such a workflow at parse).
    if: always() && needs.pi_legion_build.result == 'success' && needs.pi_legion_build.outputs.skip != 'true' && (needs.pi_envoy_publish.result == 'success' || needs.pi_envoy_publish.result == 'skipped')
    runs-on: ubuntu-24.04
    permissions:
      contents: write
      id-token: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: actions/setup-node@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          node-version: "24"
          registry-url: "https://registry.npmjs.org"
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: pi-legion-tarball
          path: tarball
      - name: Check the hand-over
        id: handed
        env:
          VERSION: ${{ needs.pi_legion_build.outputs.version }}
        run: |
          stem="sjawhar-pi-legion-$VERSION"
          tag=$("$GITHUB_WORKSPACE/.github/scripts/release-push.sh" handed pi-legion-v "$VERSION" tarball "$stem.tgz")
          { echo "tag=$tag"; echo "stem=$stem"; } >> "$GITHUB_OUTPUT"
      - name: Publish to npm
        env:
          STEM: ${{ steps.handed.outputs.stem }}
        run: npm publish "tarball/$STEM.tgz" --access public --provenance
      - name: Advance pin
        env:
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
          TAG: ${{ steps.handed.outputs.tag }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"
      - name: Create GitHub release
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
          TAG: ${{ steps.handed.outputs.tag }}
          STEM: ${{ steps.handed.outputs.stem }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" release "$TAG" "Pi Legion v1" "tarball/$STEM.tgz"
  changes:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - run: echo hello
  plan_legion:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    concurrency:
      group: ${{ github.event_name == 'push' && 'release-production' || format('release-plan-{0}', github.run_id) }}
      cancel-in-progress: false
      queue: max
    steps:
      - run: echo prepare
  publish:
    needs: [pi_legion_publish]
    if: always() && github.event_name == 'push' && inputs.family == 'worker' && needs.pi_legion_publish.result == 'success'
    concurrency: {group: release-production, cancel-in-progress: false, queue: max}
    uses: ./.github/workflows/worker-image.yaml
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
  notes_names:
    runs-on: ubuntu-24.04
    environment:
      name: release
      deployment: false
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          sparse-checkout: .github
          persist-credentials: false
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: pi-envoy-notes
          path: ${{ runner.temp }}/notes
      - name: Check the entries name nothing private
        env:
          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/check-private-names.sh" "$RUNNER_TEMP/notes/release-notes.md"
  envoy_publish:
    if: github.event_name == 'push' && inputs.family == 'listener'
    concurrency: {group: release-production, cancel-in-progress: false, queue: max}
    uses: ./.github/workflows/release-envoy-listener.yaml
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
    permissions:
      actions: read
      contents: write
      packages: write
      id-token: write
      attestations: write
  infra_publish:
    if: github.event_name == 'push' && inputs.family == 'infra'
    concurrency: {group: release-production, cancel-in-progress: false, queue: max}
    uses: ./.github/workflows/release-envoy-infra.yaml
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
  worker_image:
    if: github.event_name == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - uses: docker/build-push-action@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          outputs: type=oci,dest=worker.oci.tar
      - run: .github/scripts/release-push.sh no-credential
YAML
  cat > "$dir/release-envoy-listener.yaml" <<'YAML'
name: Release Envoy Listener
on:
  workflow_call:
    secrets:
      PRIVATE_NAME_TERMS:
        required: true
      DEPLOY_KEY:
        required: true
  workflow_run:
    workflows: [Release Packages]
    types: [completed]
    branches-ignore: [main]
permissions: {}
jobs:
  ref:
    runs-on: ubuntu-24.04
    permissions: {}
    outputs:
      main: ${{ steps.ref.outputs.main }}
    steps:
      - id: ref
        run: echo "main=true" >> "$GITHUB_OUTPUT"
  docker:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - uses: docker/setup-qemu-action@3d3c42e5aac5ba805825da76410c181273ba90b1
      - uses: docker/build-push-action@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          context: .
          outputs: type=oci,dest=${{ runner.temp }}/envoy.oci.tar
      - uses: actions/upload-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: envoy-image-oci
          path: ${{ runner.temp }}/envoy.oci.tar
      - name: Check this job holds no credential (tripwire)
        run: .github/scripts/release-push.sh no-credential
  docker_push:
    needs: [docker, ref]
    if: github.event_name == 'push' && needs.ref.outputs.main == 'true'
    runs-on: ubuntu-24.04
    permissions:
      actions: read
      packages: write
    cache-mode: none
    steps:
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: envoy-image-oci
          path: ${{ runner.temp }}/oci
      - uses: docker/login-action@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - name: Push the archive by its digest
        run: skopeo copy --all --preserve-digests "oci-archive:$RUNNER_TEMP/oci/envoy.oci.tar" "docker://ghcr.io/cybermonklabs/legion/envoy@$DIGEST"
  release_publish:
    needs: docker_push
    if: always() && github.event_name == 'push' && needs.docker_push.result == 'success'
    runs-on: ubuntu-24.04
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
      actions: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: docker/login-action@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - name: Advance latest image
        run: docker buildx imagetools create --tag x y
      - name: Advance pin
        env:
          TAG: legion-envoy-v1.0.0
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"
YAML
  cat > "$dir/release-envoy-infra.yaml" <<'YAML'
name: Release envoy-infra
on:
  workflow_call:
permissions: {}
jobs:
  build:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: ./.github/actions/install-pulumi
      - name: Smoke test
        run: pulumi package get-schema "$GITHUB_WORKSPACE/out/linux-amd64/pulumi-resource-envoy-infra"
      - uses: actions/upload-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: envoy-infra-assets
          path: assets/
      - name: Check this job holds no credential (tripwire)
        run: .github/scripts/release-push.sh no-credential
  publish:
    needs: build
    runs-on: ubuntu-24.04
    permissions:
      contents: write
      id-token: write
      attestations: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: envoy-infra-assets
          path: assets
      - name: Advance pin
        env:
          TAG: envoy-infra-v1.0.0
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"
      - uses: actions/attest-build-provenance@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          subject-path: assets/*.tar.gz
      - name: Create GitHub release
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" release "$TAG" "envoy-infra v1" assets/*.tar.gz
YAML
  cat > "$dir/worker-image.yaml" <<'YAML'
name: Sign the worker release
on:
  workflow_call:
    secrets:
      PRIVATE_NAME_TERMS:
        required: true
jobs:
  freshness:
    runs-on: ubuntu-24.04
    cache-mode: none
    permissions:
      contents: read
    outputs:
      tip: ${{ steps.proof.outputs.tip }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          ref: ${{ github.sha }}
          fetch-depth: 0
          persist-credentials: false
      - uses: ./.github/actions/setup-worker-release
      - id: proof
        shell: bash
        run: worker-release proof "$GITHUB_SHA" >> "$GITHUB_OUTPUT"
      - run: .github/scripts/release-push.sh no-credential
  publish:
    needs: freshness
    runs-on: ubuntu-24.04
    permissions:
      attestations: write
      id-token: write
    cache-mode: none
    steps:
      - id: source
        env:
          CHECKED_TIP: ${{ needs.freshness.outputs.tip }}
        run: echo verify
      - uses: actions/attest-build-provenance@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          subject-name: ghcr.io/example/worker
          subject-digest: sha256:1111111111111111111111111111111111111111111111111111111111111111
YAML
  cat > "$dir/dispatch-grant-backfill.yaml" <<'YAML'
name: Backfill the Dispatch grant
on:
  workflow_dispatch:
    inputs:
      first:
        type: string
        required: true
permissions: {}
jobs:
  render:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    outputs:
      count: ${{ steps.list.outputs.count }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          fetch-depth: 0
          persist-credentials: false
      - id: list
        run: echo "count=1" >> "$GITHUB_OUTPUT"
      - uses: actions/setup-go@3d3c42e5aac5ba805825da76410c181273ba90b1
      - name: Render the document
        run: cd packages/envoy && go run ./cmd/dispatch-grant "$RUNNER_TEMP/grants/legion-envoy-v1.0.0/dispatch-grant.json"
      - uses: actions/upload-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: dispatch-grants
          path: ${{ runner.temp }}/grants/
      - name: Check this job holds no credential (tripwire)
        run: .github/scripts/release-push.sh no-credential
  upload:
    needs: render
    if: always() && needs.render.result == 'success' && needs.render.outputs.count != '0'
    runs-on: ubuntu-24.04
    permissions:
      contents: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          sparse-checkout: .github
          persist-credentials: false
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: dispatch-grants
          path: ${{ runner.temp }}/grants
      - name: Put each document on its release
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          gh release download legion-envoy-v1.0.0 --pattern dispatch-grant.json --dir "$RUNNER_TEMP/carried"
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" add-asset legion-envoy-v1.0.0 "$RUNNER_TEMP/grants/legion-envoy-v1.0.0/dispatch-grant.json"
YAML
  cat >> "$dir/release-envoy-listener.yaml" <<'YAML'
  test_intent:
    if: >-
      github.event.workflow_run.path == '.github/workflows/release.yaml' &&
      github.event.workflow_run.conclusion == 'success' &&
      github.event.workflow_run.head_repository.full_name == github.repository &&
      github.event.workflow_run.head_branch != github.event.repository.default_branch &&
      github.event.workflow_run.event == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    permissions:
      actions: read
    steps:
      - run: echo request
  publish_test_images:
    needs: test_intent
    if: >-
      always() && !cancelled() && needs.test_intent.result == 'success' &&
      (needs.test_intent.outputs.selection == 'worker' || needs.test_intent.outputs.selection == 'listener' ||
       needs.test_intent.outputs.selection == 'all')
    runs-on: ubuntu-24.04
    permissions:
      actions: read
      packages: write
    cache-mode: none
    steps:
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          pattern: envoy-image-oci-*
          run-id: ${{ github.event.workflow_run.id }}
          github-token: ${{ github.token }}
          path: ${{ runner.temp }}/oci
      - uses: docker/login-action@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - name: Push the test image
        env:
          HEAD_SHA: ${{ github.event.workflow_run.head_sha }}
        run: |
          skopeo copy --all --preserve-digests "oci-archive:$RUNNER_TEMP/oci/envoy.oci.tar" "docker://ghcr.io/cybermonklabs/legion/envoy@$DIGEST"
          docker buildx imagetools create --tag "ghcr.io/cybermonklabs/legion/envoy:test-$HEAD_SHA" "ghcr.io/cybermonklabs/legion/envoy@$DIGEST"
YAML
}

add_publish_step() {
  mutate "$1/$ORDERED" $'      - name: Publish to npm\n' "$2"$'      - name: Publish to npm\n' 1
}

# add_run_step <root> <name> <run lines>: add_publish_step of a step of the credentialed publish job
# whose `run:` is the given lines (each indented ten spaces, newline-ended), holding no deploy key,
# so the check's verdict rests on the lines alone.
add_run_step() {
  add_publish_step "$1" "      - name: $2"$'\n        run: |\n'"$3"
}

echo "case: production, test image and backfill jobs hold their credential boundaries"
root=$(fixture green)
run_check "$root"
if [ "$status" -ne 0 ]; then printf '%s\n' "$out"; fi
check "exits 0" "$(is "$status" 0)"
check "says what it covered" \
  "$(contains "$out" 'check-release-credentials: 8 credentialed job(s) and 12 build job(s) across 7 workflows keep credentials out of jobs that run dependency code')"

echo "case: the Dispatch archive builder cannot receive a credential"
root=$(fixture dispatch-input-builder-credential)
cp -- "$script_dir/../workflows/dispatch-ci-inputs.yaml" "$root/.github/workflows/"
run_check "$root"
check "accepts the archive workflow with a separate scanner and publisher" "$(is "$status" 0)"
mutate "$root/.github/workflows/dispatch-ci-inputs.yaml" $'permissions:\n  contents: read\n' $'permissions:\n  contents: write\n'
run_check "$root"
check "rejects write scope in Dispatch archive assembly" "$(is "$status" 1)"
check "names the archive builder" "$(contains "$out" "job 'build' holds a credential")"

echo "case: the Dispatch grant backfill keeps its credential out of the job that runs Go"
root=$(fixture backfill-upload-go)
mutate "$root/$BACKFILL" $'      - name: Put each document on its release\n' $'      - name: Render again\n        run: cd packages/envoy && go run ./cmd/dispatch-grant\n      - name: Put each document on its release\n'
run_check "$root"
check "an upload job that runs go: exits 1" "$(is "$status" 1)"
check "names the job, the step and the command at the step's line" \
  "$(contains "$out" "^::error::$BACKFILL:$(line_of "$root/$BACKFILL" '^      - name: Render again$'): job 'upload' holds a credential, but step 'Render again' runs 'go'")"
root=$(fixture backfill-render-write)
mutate "$root/$BACKFILL" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: write\n'
run_check "$root"
check "a render job holding contents: write: exits 1" "$(is "$status" 1)"
check "names the job and the scope at its permissions" \
  "$(contains "$out" "^::error::$BACKFILL:$(line_of "$root/$BACKFILL" '^    permissions:$'): job 'render' runs dependency code (step .*), but holds 'contents: write'")"

echo "case: the notes names job runs bun beside the term list"
root=$(fixture names-job-bun)
mutate "$root/$ORDERED" $'      - name: Check the entries name nothing private\n' $'      - run: bun install --frozen-lockfile\n      - name: Check the entries name nothing private\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job's secret, beside the dependency code" \
  "$(contains "$out" "^::error::$ORDERED:[0-9]*: job 'notes_names' runs dependency code (step 3 runs 'bun'), but its text names secrets.PRIVATE_NAME_TERMS")"
check "and the missing tripwire" \
  "$(contains "$out" "^::error::$ORDERED:[0-9]*: job 'notes_names' runs dependency code (step 3 runs 'bun'), so its last step must be the tripwire")"

echo "case: the notes names job's checkout keeps its credential"
root=$(fixture names-job-persist)
mutate "$root/$ORDERED" $'          sparse-checkout: .github\n          persist-credentials: false\n' $'          sparse-checkout: .github\n          persist-credentials: true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the checkout" "$(contains "$out" "^::error::$ORDERED:[0-9]*: .*persist-credentials")"

echo "case: a names job uses only the allow-listed actions, through its local composite actions too"
third_party=$'      - uses: some-org/any-js-action@3d3c42e5aac5ba805825da76410c181273ba90b1\n'
root=$(fixture names-third-party)
mutate "$root/$ORDERED" $'      - name: Check the entries name nothing private\n' "$third_party"$'      - name: Check the entries name nothing private\n'
run_check "$root"
check "a third-party action beside the term list: exits 1" "$(is "$status" 1)"
check "names the job and the action" \
  "$(contains "$out" "^::error::$ORDERED:[0-9]*: job 'notes_names' holds the deployment's term list (secrets.PRIVATE_NAME_TERMS), but step 'some-org/any-js-action@[0-9a-f]*' uses 'some-org/any-js-action@[0-9a-f]*' which is not on the checker's allow-list")"
root=$(fixture names-composite-third-party)
mkdir -p "$root/.github/actions/wrap"
printf 'name: wrap\nruns:\n  using: composite\n  steps:\n    - uses: some-org/any-js-action@3d3c42e5aac5ba805825da76410c181273ba90b1\n' \
  > "$root/.github/actions/wrap/action.yml"
mutate "$root/$ORDERED" $'      - name: Check the entries name nothing private\n' $'      - uses: ./.github/actions/wrap\n      - name: Check the entries name nothing private\n'
run_check "$root"
check "a local composite action that brings one in: exits 1" "$(is "$status" 1)"
check "names the action it brings in" \
  "$(contains "$out" "uses './.github/actions/wrap', which brings in 'some-org/any-js-action@[0-9a-f]*', which is not on the checker's allow-list")"
root=$(fixture names-composite-allowed)
mkdir -p "$root/.github/actions/wrap"
printf 'name: wrap\nruns:\n  using: composite\n  steps:\n    - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1\n' \
  > "$root/.github/actions/wrap/action.yml"
mutate "$root/$ORDERED" $'      - name: Check the entries name nothing private\n' $'      - uses: ./.github/actions/wrap\n      - name: Check the entries name nothing private\n'
run_check "$root"
check "a local composite action that uses only allow-listed actions passes" "$(is "$status" 0)"

echo "case: a step that starts publishing a build's output waits for the names job that checks it"
gated_fixture() {
  local dir
  dir=$(fixture "$1")
  mutate "$dir/$ORDERED" $'  notes_names:\n    runs-on:' $'  notes_names:\n    needs: pi_envoy_build\n    runs-on:'
  mutate "$dir/$ORDERED" $'  pi_envoy_publish:\n    needs: pi_envoy_build\n' $'  pi_envoy_publish:\n    needs: [pi_envoy_build, notes_names]\n'
  echo "$dir"
}
root=$(gated_fixture names-gate-missing)
add_publish_step "$root" $'      - name: Download the tarball\n        if: needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n        run: echo download\n'
run_check "$root"
check "a step that tests the build's result and not the names job's: exits 1" "$(is "$status" 1)"
check "names the job, the step and the names job at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" "^        if: needs.pi_envoy_build.result == 'success' && needs.pi_envoy_build.outputs"): job 'pi_envoy_publish' step 'Download the tarball' tests needs.pi_envoy_build.result == 'success' but not needs.notes_names.result == 'success'")"
root=$(gated_fixture names-gate-present)
add_publish_step "$root" $'      - name: Download the tarball\n        if: needs.pi_envoy_build.result == \'success\' && needs.notes_names.result == \'success\'\n        run: echo download\n'
run_check "$root"
check "the same step testing the names job's result too: exits 0" "$(is "$status" 0)"
root=$(gated_fixture names-gate-index)
add_publish_step "$root" $'      - name: Download the tarball\n        if: needs.pi_envoy_build.result == \'success\' && needs[\'notes_names\'].result == \'success\'\n        run: echo download\n'
run_check "$root"
check "the names job's result tested by index: exits 0" "$(is "$status" 0)"
root=$(gated_fixture names-gate-disjunction)
add_publish_step "$root" $'      - name: Set up node for any package\n        if: (needs.pi_envoy_build.result == \'success\') || (needs.pi_legion_build.result == \'success\')\n        run: echo node\n'
run_check "$root"
check "an if: that joins packages with ||, no step of one package: exits 0" "$(is "$status" 0)"

echo "case: a credentialed job runs bun install"
root=$(fixture bun-install)
add_publish_step "$root" $'      - name: Install the publish dependencies\n        run: bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the step and the command at the step's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - name: Install the publish dependencies$'): job 'pi_envoy_publish' holds a credential, but step 'Install the publish dependencies' runs 'bun'")"

echo "case: go behind && in a credentialed job"
root=$(fixture go-after-and)
add_publish_step "$root" $'      - name: Build the daemon\n        run: cd packages/daemon && go build ./cmd/legion\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names go" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Build the daemon' runs 'go'")"

echo "case: a built binary under out/ in a credentialed job"
root=$(fixture out-path)
add_publish_step "$root" $'      - name: Smoke test\n        run: out/legion version\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the path" "$(contains "$out" "step 'Smoke test' runs 'out/legion'")"

echo "case: a built binary under \$GITHUB_WORKSPACE/out/ in a credentialed job"
root=$(fixture out-workspace-path)
add_publish_step "$root" $'      - name: Smoke test\n        run: |\n          "$GITHUB_WORKSPACE/out/legion" version\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the path" "$(contains "$out" "step 'Smoke test' runs '.GITHUB_WORKSPACE/out/legion'")"

echo "case: a scripts/ program in a credentialed job"
root=$(fixture scripts-path)
add_publish_step "$root" $'      - name: Notices\n        run: scripts/foo.sh\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the path" "$(contains "$out" "step 'Notices' runs 'scripts/foo.sh'")"

echo "case: a scripts/ program through ../../ in a credentialed job"
root=$(fixture scripts-relative-path)
add_publish_step "$root" $'      - name: Notices\n        run: cd packages/daemon && ../../scripts/foo.sh out\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the path" "$(contains "$out" "step 'Notices' runs '../../scripts/foo.sh'")"

echo "case: bun in a comment-only line and in a trailing comment"
root=$(fixture comment-bun)
add_publish_step "$root" $'      - name: Comments\n        run: |\n          # bun install would be dependency code\n          echo ok # bun install\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: npm install, npm ci and npm exec in a credentialed job (npm view and npm publish stay allowed)"
root=$(fixture npm-dependency-subcommands)
add_publish_step "$root" $'      - name: Install the publish dependencies\n        run: npm ci\n      - name: Install one more\n        run: npm install --no-save left-pad\n      - name: Run a tool\n        run: npm exec -- some-tool\n      - name: Look up the version\n        run: npm view "@sjawhar/pi-envoy@1.0.0" version\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names npm ci" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Install the publish dependencies' runs 'npm ci'")"
check "names npm install" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Install one more' runs 'npm install'")"
check "names npm exec" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Run a tool' runs 'npm exec'")"
check "does not name npm view" "$(is "$(contains "$out" "step 'Look up the version'")" false)"
check "does not name npm publish" "$(is "$(contains "$out" "step 'Publish to npm'")" false)"

echo "case: a scripts/ program run through an interpreter in a credentialed job"
root=$(fixture scripts-via-interpreter)
add_publish_step "$root" $'      - name: Notices\n        run: bash scripts/go-third-party-notices.sh out/NOTICES ./cmd/legion\n      - name: Notices under sh\n        run: sh scripts/foo.sh\n      - name: Source a helper\n        run: source scripts/lib/helpers.sh\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the script behind bash" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Notices' runs 'scripts/go-third-party-notices.sh'")"
check "names the script behind sh" "$(contains "$out" "step 'Notices under sh' runs 'scripts/foo.sh'")"
check "names the sourced script" "$(contains "$out" "step 'Source a helper' runs 'scripts/lib/helpers.sh'")"

echo "case: a step whose shell is an interpreter in a credentialed job"
root=$(fixture shell-python)
add_publish_step "$root" $'      - name: Helper\n        shell: python\n        run: |\n          import subprocess\n          subprocess.run(["bun", "install"], check=True)\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step and its shell" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Helper' .*'python'")"

echo "case: docker build and docker buildx build in a credentialed job"
root=$(fixture docker-build)
add_publish_step "$root" $'      - name: Build image\n        run: docker build .\n      - name: Build image with buildx\n        run: docker buildx build .\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names docker build" "$(contains "$out" "step 'Build image' runs 'docker build'")"
check "names docker buildx build" "$(contains "$out" "step 'Build image with buildx' runs 'docker buildx build'")"

echo "case: a credentialed job sets up Go"
root=$(fixture setup-go)
add_publish_step "$root" "      - uses: actions/setup-go@$SHA"$'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the action as dependency code" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'actions/setup-go@$SHA' uses 'actions/setup-go@$SHA'; dependency code")"

echo "case: a credentialed job uses an action off the allow-list"
root=$(fixture other-action)
add_publish_step "$root" "      - uses: some/other-action@$SHA"$'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the allow-list" \
  "$(contains "$out" "step 'some/other-action@$SHA' uses 'some/other-action@$SHA', which is not on the checker's allow-list for a job that holds a credential; add it there deliberately")"

echo "case: a credentialed job without cache-mode"
root=$(fixture no-cache-mode)
mutate "$root/$ORDERED" $'    cache-mode: none\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^  pi_envoy_publish:$'): job 'pi_envoy_publish' holds a credential, so it must set 'cache-mode: none'")"

echo "case: a credentialed job with cache-mode: read"
root=$(fixture cache-mode-read)
mutate "$root/$ORDERED" $'    cache-mode: none\n' $'    cache-mode: read\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the value" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, so it must set 'cache-mode: none' to restore no cache (found \"read\")")"

echo "case: a checkout without persist-credentials"
root=$(fixture checkout-no-persist)
mutate "$root/$ORDERED" $'          persist-credentials: false\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - uses: actions/checkout@'): job 'pi_envoy_build' step 'actions/checkout@$SHA' must set 'persist-credentials: false', the boolean, so no token is left in the checkout (it is not set)")"

echo "case: a checkout with the string \"false\""
root=$(fixture checkout-persist-string)
mutate "$root/$ORDERED" $'          persist-credentials: false\n' $'          persist-credentials: "false"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the string at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" 'persist-credentials: "false"'): job 'pi_envoy_build' step 'actions/checkout@$SHA' must set 'persist-credentials: false', the boolean.*(found \"false\", a string)")"

echo "case: a checkout with persist-credentials: true"
root=$(fixture checkout-persist-true)
mutate "$root/$ORDERED" $'          persist-credentials: false\n' $'          persist-credentials: true\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the value" "$(contains "$out" "must set 'persist-credentials: false', the boolean.*(found true)")"

# Rule 6, on each side of its line: the same step before and after its job's checkout, at each of
# the three paths that name the one script (the checkout's own path behind $GITHUB_WORKSPACE, the
# only form of it that is no dependency code, and two that are no scripts/ path), and twice in one
# job. The script it runs is in the checkout, so before it the step exits 127, which is what left
# every legion release's "## Worker image" section unwritten.
# shellcheck disable=SC2016 # the step's own shell expands $GITHUB_WORKSPACE, not this one
for cmd in '$GITHUB_WORKSPACE/.github/scripts/release-push.sh' './release-push.sh' 'release-push.sh'; do
  echo "case: a step runs $cmd before its job's checkout"
  root=$(fixture "release-push-before-checkout-$(printf %s "$cmd" | tr -c '[:alnum:]' -)")
  mutate "$root/$ORDERED" "      - uses: actions/checkout@$SHA"$'\n' $'      - name: Read the tag\n        run: '"$cmd"$' tagged pi-envoy-v\n'"      - uses: actions/checkout@$SHA"$'\n' 2
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names the job and the step at its line" \
    "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - name: Read the tag$'): job 'pi_envoy_publish' step 'Read the tag' runs .github/scripts/release-push.sh, but no actions/checkout before it puts the script in the workspace, so the step would exit 127 and the job would carry on\$")"
  check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"
done

echo "case: the same step after its job's checkout"
root=$(fixture release-push-after-checkout)
add_publish_step "$root" $'      - name: Read the tag\n        run: $GITHUB_WORKSPACE/.github/scripts/release-push.sh tagged pi-envoy-v\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: two steps run release-push.sh before their job's checkout"
root=$(fixture two-release-push-before-checkout)
mutate "$root/$ORDERED" "      - uses: actions/checkout@$SHA"$'\n' $'      - name: Read the tag\n        run: ./release-push.sh tagged pi-envoy-v\n      - name: Read the other tag\n        run: release-push.sh tagged pi-legion-v\n'"      - uses: actions/checkout@$SHA"$'\n' 2
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the first step at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - name: Read the tag$'): job 'pi_envoy_publish' step 'Read the tag' runs .github/scripts/release-push.sh, but no actions/checkout")"
check "names the second step at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - name: Read the other tag$'): job 'pi_envoy_publish' step 'Read the other tag' runs .github/scripts/release-push.sh, but no actions/checkout")"
check "reports both" "$(contains "$out" '^2 release credential problem(s)$')"

echo "case: the deploy key as a checkout's ssh-key"
root=$(fixture ssh-key)
mutate "$root/$ORDERED" $'          persist-credentials: false\n' $'          persist-credentials: false\n          ssh-key: ${{ secrets.DEPLOY_KEY }}\n' 2
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the site at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" 'ssh-key:'): job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'actions/checkout@$SHA' with.ssh-key; the deploy key may appear only as 'DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}' in the env of a step whose run calls only the checkout's release-push.sh push-pin\$")"

echo "case: the deploy key in a job-level env"
root=$(fixture job-env-key)
mutate "$root/$ORDERED" $'    cache-mode: none\n' $'    cache-mode: none\n    env:\n      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the site" "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at env.DEPLOY_KEY;")"

echo "case: the deploy key in the env of a step that creates a GitHub release"
root=$(fixture release-step-key)
add_publish_step "$root" $'      - name: Create GitHub release\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: gh release create "$TAG" "tarball/$FILE"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step" "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Create GitHub release' env.DEPLOY_KEY;")"

echo "case: the deploy key under another env key of the pin step"
root=$(fixture other-env-key)
mutate "$root/$ORDERED" $'          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' $'          OTHER_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the key" "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.OTHER_KEY;")"

echo "case: the pin step runs another command while it holds the deployment key"
pin_line=$'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"\n'
root=$(fixture listener-raw-push)
mutate "$root/$LISTENER" "$pin_line" "$pin_line"$'          git push --force "git@github.com:$GITHUB_REPOSITORY.git" "HEAD:refs/heads/some-branch"\n'
run_check "$root"
check "a raw git push beside them: exits 1" "$(is "$status" 1)"
check "names the key in that step, at its line" \
  "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^          DEPLOY_KEY:'): job 'release_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")"
root=$(fixture listener-other-release-push)
mutate "$root/$LISTENER" "$pin_line" "$pin_line"$'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" no-credential\n'
run_check "$root"
check "another release-push.sh command beside them: exits 1, naming the key in that step" \
  "$(is "$status|$(contains "$out" "job 'release_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")" '1|true')"
root=$(fixture listener-echo-other)
mutate "$root/$LISTENER" "$pin_line" "$pin_line"$'          echo "::warning::release pin needs inspection"\n'
run_check "$root"
check "even an echo of a warning: exits 1, naming the key in that step" \
  "$(is "$status|$(contains "$out" "job 'release_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")" '1|true')"
root=$(fixture listener-tag-instead-of-pin)
mutate "$root/$LISTENER" "$pin_line" $'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"\n'
run_check "$root"
check "a retired command in place of push-pin refuses the key" \
  "$(is "$status|$(contains "$out" "job 'release_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")" '1|true')"

echo "case: the deploy key named by index, secrets['DEPLOY_KEY']"
root=$(fixture deploy-key-index-syntax)
mutate "$root/$ORDERED" $'        run: bun install --frozen-lockfile\n' $'        env:\n          KEY: ${{ secrets[\'DEPLOY_KEY\'] }}\n        run: bun install --frozen-lockfile\n' 1
add_publish_step "$root" $'      - name: Create GitHub release\n        env:\n          KEY: ${{ secrets["DEPLOY_KEY"] }}\n        run: .github/scripts/release-push.sh release "$TAG" "Pi Envoy v1" "tarball/$FILE"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the build job's text" "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), but its text names .*DEPLOY_KEY")"
check "names the step of the credentialed job" "$(contains "$out" "job 'pi_envoy_publish' names .*DEPLOY_KEY at step 'Create GitHub release' env.KEY")"

echo "case: a build job holding id-token: write"
root=$(fixture build-id-token)
mutate "$root/$ORDERED" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: read\n      id-token: write\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the scope at the permissions line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    permissions:$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but holds 'id-token: write'")"

echo "case: a build job holding actions: write"
root=$(fixture build-actions-write)
mutate "$root/$ORDERED" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: read\n      actions: write\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the scope at the permissions line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    permissions:$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but holds 'actions: write'")"

echo "case: a build job holding packages: write"
# The token of a job that runs bun install pushes to every package the repository may write, so it
# may hold packages: write no more than any other write scope: only a push job that runs no
# dependency code holds it.
root=$(fixture build-packages-write)
mutate "$root/$ORDERED" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: read\n      packages: write\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the scope at the permissions line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    permissions:$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but holds 'packages: write'")"

echo "case: a build job naming the deploy key"
root=$(fixture build-deploy-key)
mutate "$root/$ORDERED" $'        run: bun install --frozen-lockfile\n' $'        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n        run: bun install --frozen-lockfile\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the text" "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.DEPLOY_KEY")"

echo "case: a build job with no permissions block under a workflow granting contents: write"
root=$(fixture build-inherits-write)
mutate "$root/$ORDERED" $'permissions: {}\n' $'permissions:\n  contents: write\n'
mutate "$root/$ORDERED" $'    permissions:\n      contents: read\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the inherited scope at the workflow's permissions line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^permissions:$'): job 'pi_envoy_build' runs dependency code (.*), but holds 'contents: write' through the workflow's permissions, having none of its own")"

echo "case: a build job with no permissions block in a workflow with none"
root=$(fixture build-no-permissions-anywhere)
mutate "$root/$ORDERED" $'permissions: {}\n' ''
mutate "$root/$ORDERED" $'    permissions:\n      contents: read\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, whose token is whatever the repository grants a job that declares no permissions" \
  "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), but .*permissions")"

tripwire=$'      - name: Check this job holds no credential (tripwire)\n        run: .github/scripts/release-push.sh no-credential\n'

echo "case: a build job whose tripwire is not its last step"
root=$(fixture tripwire-moved)
mutate "$root/$ORDERED" "$tripwire" ''
mutate "$root/$ORDERED" $'      - uses: actions/upload-artifact@' "$tripwire"$'      - uses: actions/upload-artifact@' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the last step at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - uses: actions/upload-artifact@'): job 'pi_envoy_build' runs dependency code (.*), so its last step must be the tripwire 'run: .github/scripts/release-push.sh no-credential'")"

echo "case: a tripwire step with an if"
root=$(fixture tripwire-if)
mutate "$root/$ORDERED" $'        run: .github/scripts/release-push.sh no-credential\n' $'        if: always()\n        run: .github/scripts/release-push.sh no-credential\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the if at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^        if: always()$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must carry no 'if:'")"

echo "case: a build job with no tripwire"
root=$(fixture no-tripwire)
mutate "$root/$ORDERED" "$tripwire" ''
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "wants the tripwire last" "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), so its last step must be the tripwire")"

echo "case: start a production release on CI completion again"
root=$(fixture production-ci-completion)
mutate "$root/$RELEASE" $'  push:\n    branches: [main]\n' \
  $'  push:\n    branches: [main]\n  workflow_run:\n    workflows: [CI]\n    types: [completed]\n    branches: [\'automation/merge-bot/**\', \'gh-readonly-queue/main/**\']\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "forbids CI completion as a production trigger" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^on:$'): producer may only declare these triggers: push, workflow_dispatch$")"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

root=$(fixture production-manual-input)
mutate "$root/$RELEASE" $'      request_id:\n        type: string\n' $'      request_id:\n        type: boolean\n'
run_check "$root"
check "rejects a change to the manual release input" "$(is "$status" 1)"
check "requires the manual request ID to be a string" "$(contains "$out" 'workflow_dispatch must accept the string request_id and opt-in test image selection')"
root=$(fixture test-image-title)
mutate "$root/$RELEASE" "inputs.publish_test_images || 'none'" "inputs.request_id"
run_check "$root"
check "rejects replacing the dispatcher choice with an untrusted request ID" "$(is "$status" 1)"
root=$(fixture automatic-manual-release)
mutate "$root/$RELEASE" 'default: none' 'default: all'
run_check "$root"
check "rejects default test publication" "$(is "$status" 1)"

echo "case: each release family retains its pending runs and uses a separate queue"
queue_diagnostic='concurrency must use the family key for production and manual releases with cancel-in-progress: false and queue: max'
root=$(fixture cancel-true)
mutate "$root/$ORDERED" $'  cancel-in-progress: false\n' $'  cancel-in-progress: true\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "refuses cancellation of production" "$(contains "$out" "$queue_diagnostic")"
for queue in default single; do
  root=$(fixture "queue-$queue")
  replacement=
  if [ "$queue" = single ]; then replacement=$'  queue: single\n'; fi
  mutate "$root/$ORDERED" $'  queue: max\n' "$replacement" 1
  run_check "$root"
  check "rejects the $queue queue" "$(is "$status" 1)"
  check "requires the ordered queue to retain pending releases" "$(contains "$out" "$queue_diagnostic")"
done
for group in production manual; do
  root=$(fixture "queue-shared-$group")
  if [ "$group" = production ]; then
    mutate "$root/$ORDERED" "format('release-production-{0}-{1}', inputs.family, inputs.worker_source)" "format('release-production-{0}', inputs.family)"
  else
    mutate "$root/$ORDERED" "format('release-test-{0}-{1}', github.run_id, inputs.family)" "format('release-test-{0}', github.run_id)"
  fi
  run_check "$root"
  check "rejects sharing the $group queue across families" "$(is "$status" 1)"
  check "requires family in the $group queue key" "$(contains "$out" "$queue_diagnostic")"
done

root=$(fixture queue-split-worker-cutover)
mutate "$root/$ORDERED" "&& 'release-production' ||" "&& 'release-production-worker' ||"
run_check "$root"
check "refuses allowing worker releases to bypass the existing production queue" "$(is "$status" 1)"
check "reports the unsafe worker cutover key" "$(contains "$out" 'worker planning must share the production queue')"

publisher_queue='    concurrency: {group: release-production, cancel-in-progress: false, queue: max}'
for signer in listener infra; do
  root=$(fixture "queue-missing-$signer")
  call="    uses: ./.github/workflows/release-envoy-$signer.yaml"
  mutate "$root/$ORDERED" "$publisher_queue"$'\n'"$call" "$call"
  run_check "$root"
  check "rejects a $signer publisher that can overlap an earlier release" "$(is "$status" 1)"
done

root=$(fixture queue-worker-missing)
mutate "$root/$ORDERED" "$publisher_queue"$'\n    uses: ./.github/workflows/worker-image.yaml' '    uses: ./.github/workflows/worker-image.yaml'
run_check "$root"
check "rejects a worker publisher outside the production queue" "$(is "$status" 1)"

root=$(fixture queue-nested-signer)
mutate "$root/$INFRA" $'  publish:\n' $'  publish:\n'"$publisher_queue"$'\n'
run_check "$root"
check "rejects a signer that waits for its caller's queue" "$(is "$status" 1)"

root=$(fixture queue-nats)
mutate "$root/$RELEASE" $'  nats_publish:\n' $'  nats_publish:\n'"$publisher_queue"$'\n'
run_check "$root"
check "rejects serializing NATS with versioned releases" "$(is "$status" 1)"

root=$(fixture ordered-native-trigger)
mutate "$root/$ORDERED" $'  workflow_call:\n' $'  push:\n    branches: [main]\n  workflow_call:\n'
run_check "$root"
check "rejects a direct push to the ordered workflow" "$(is "$status" 1)"
check "names the reusable-only trigger" "$(contains "$out" "^::error::$ORDERED:[0-9]*: producer may only declare these triggers: workflow_call$")"

echo "case: the caller cannot take the release family queue slot"
root=$(fixture caller-lock)
mutate "$root/$RELEASE" $'permissions: {}\njobs:\n' $'permissions: {}\nconcurrency: release-production\njobs:\n'
run_check "$root"
check "rejects a caller lock" "$(is "$status" 1)"
check "names the lock on the caller" "$(contains "$out" "^::error::$RELEASE:[0-9]*: only release-ordered.yaml may hold the release queue")"

echo "case: the worker image build uses the family queue and has only repository read access"
root=$(fixture worker-image-extra-lock)
mutate "$root/$ORDERED" $'  worker_image:\n' $'  worker_image:\n    concurrency: release-production-worker\n'
run_check "$root"
check "rejects a second lock on the worker image build" "$(is "$status" 1)"
check "names the worker image lock" "$(contains "$out" "job 'worker_image' must not hold a concurrency slot")"

root=$(fixture worker-image-write)
mutate "$root/$ORDERED" $'  worker_image:\n    if: github.event_name == \'workflow_dispatch\'\n    runs-on: ubuntu-24.04\n    permissions:\n      contents: read\n' \
  $'  worker_image:\n    if: github.event_name == \'workflow_dispatch\'\n    runs-on: ubuntu-24.04\n    permissions:\n      contents: read\n      deployments: write\n'
run_check "$root"
check "rejects write permission for the worker image build" "$(is "$status" 1)"
check "names the read-only scope" "$(contains "$out" "job 'worker_image' must grant contents: read only")"

root=$(fixture worker-image-secret)
mutate "$root/$ORDERED" $'  worker_image:\n' $'  worker_image:\n    env:\n      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
run_check "$root"
check "rejects a release secret in the worker image build" "$(is "$status" 1)"
check "names the secret boundary" "$(contains "$out" "job 'worker_image' may hold no secret but GITHUB_TOKEN")"

root=$(fixture worker-image-tripwire)
mutate "$root/$ORDERED" $'      - uses: docker/build-push-action@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          outputs: type=oci,dest=worker.oci.tar\n      - run: .github/scripts/release-push.sh no-credential\n' \
  $'      - run: echo build\n'
run_check "$root"
check "rejects a worker image build without the final tripwire" "$(is "$status" 1)"
check "names the worker image tripwire" "$(contains "$out" "job 'worker_image'.*its last step must be the tripwire")"

for mutation in credential checkout artifact spoof payload unchecked; do
  root=$(fixture "freshness-$mutation")
  signer="$root/.github/workflows/worker-image.yaml"
  case "$mutation" in
    credential) mutate "$signer" 'contents: read' 'contents: write' ;;
    checkout) mutate "$signer" 'ref: ${{ github.sha }}' 'ref: main' ;;
    artifact) mutate "$signer" '      - id: proof' $'      - uses: actions/download-artifact@v7\n      - id: proof' ;;
    spoof) mutate "$signer" 'needs.freshness.outputs.tip' 'fromJSON(inputs.builds).source.outputs.tip' ;;
    payload) mutate "$signer" 'worker-release proof "$GITHUB_SHA"' 'echo "${{ inputs.builds }}"' ;;
    unchecked) mutate "$signer" 'worker-release proof "$GITHUB_SHA"' 'echo "tip=$GITHUB_SHA"' ;;
  esac
  run_check "$root"
  check "rejects a $mutation change to the isolated worker freshness check" "$(is "$status" 1)"
done

echo "case: all moved builds still have only repository read access"
root=$(fixture independent-image-write)
mutate "$root/$RELEASE" $'    permissions: &build_permissions\n      contents: read\n' \
  $'    permissions: &build_permissions\n      contents: read\n      deployments: write\n'
run_check "$root"
check "rejects any write permission in an independent build" "$(is "$status" 1)"
for job in envoy_image_build merge_window_docker intake_receiver_docker nats_hub_build loadtest_image_build worker_source; do
  check "names the read-only scope of $job" "$(contains "$out" "job '$job' must grant contents: read only")"
done

root=$(fixture independent-image-tripwire)
mutate "$root/$RELEASE" $'    steps: *build_steps\n  worker_source:\n' \
  $'    steps:\n      - run: echo build\n  worker_source:\n'
run_check "$root"
check "rejects a moved build without a tripwire even if no step matches a dependency pattern" "$(is "$status" 1)"
check "names the missing tripwire" "$(contains "$out" "job 'loadtest_image_build'.*its last step must be the tripwire")"

root=$(fixture independent-image-secret)
mutate "$root/$RELEASE" $'  nats_hub_build:\n' $'  nats_hub_build:\n    env:\n      TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
run_check "$root"
check "rejects a release secret in the NATS build" "$(is "$status" 1)"
check "names the secret boundary" "$(contains "$out" "job 'nats_hub_build' may hold no secret but GITHUB_TOKEN")"

echo "case: the worker release caller waits only for its source key"

root=$(fixture caller-push-only)
mutate "$root/$RELEASE" '    if: always() && !cancelled() && needs.worker_source' "    if: always() && !cancelled() && github.event_name == 'push' && needs.worker_source"
run_check "$root"
check "rejects a caller that skips manual releases" "$(is "$status" 1)"
check "names the exact caller condition" "$(contains "$out" "job 'release' must use only these conditions")"

root=$(fixture caller-cross-family)
mutate "$root/$RELEASE" '    needs: worker_source' '    needs: [worker_source, envoy_image_build]'
run_check "$root"
check "rejects waiting for an unrelated build before the worker release" "$(is "$status" 1)"
check "names the worker caller's independence" "$(contains "$out" "job 'release' must need worker_source only")"

root=$(fixture listener-caller-failed-image)
mutate "$root/$RELEASE" "needs.intake_receiver_docker.result == 'success'" "needs.intake_receiver_docker.result != 'cancelled'"
run_check "$root"
check "rejects publishing when an Envoy image build failed" "$(is "$status" 1)"
check "requires the Listener caller to test success" "$(contains "$out" "job 'envoy_release' must use only these conditions: .*needs.intake_receiver_docker.result == 'success'")"

root=$(fixture infra-caller-waits-for-nats)
mutate "$root/$RELEASE" $'  infra_release:\n' $'  infra_release:\n    needs: nats_hub_build\n'
run_check "$root"
check "rejects infrastructure publication waiting on the NATS build" "$(is "$status" 1)"
check "names the infrastructure caller's independence" "$(contains "$out" "job 'infra_release' must have no needs")"

root=$(fixture nats-caller-failed-build)
mutate "$root/$RELEASE" " && needs.nats_hub_build.result == 'success'" ''
run_check "$root"
check "rejects sending a failed NATS build to the signer" "$(is "$status" 1)"
check "requires the NATS caller to test success" "$(contains "$out" "job 'nats_publish' must use only these conditions: .*needs.nats_hub_build.result == 'success'")"

root=$(fixture nats-caller-wrong-digest)
mutate "$root/$RELEASE" 'needs.nats_hub_build.outputs.digest' 'needs.nats_hub_build.outputs.unrelated'
run_check "$root"
check "rejects forwarding the wrong output to the signer" "$(is "$status" 1)"
check "names the NATS digest input" "$(contains "$out" "job 'nats_publish' must pass only the nats_hub_build digest")"

root=$(fixture nats-caller-extra-permission)
mutate "$root/$RELEASE" $'    uses: ./.github/workflows/release-envoy-infra.yaml\n    permissions:\n' \
  $'    uses: ./.github/workflows/release-envoy-infra.yaml\n    permissions:\n      actions: read\n'
run_check "$root"
check "rejects unrelated NATS signer permissions" "$(is "$status" 1)"
check "names the direct call with the wrong scope" "$(contains "$out" "job 'nats_publish' must call the signer from its production workflow with only its allowed scopes")"

root=$(fixture caller-wrong-family)
mutate "$root/$RELEASE" 'family: listener' 'family: worker'
run_check "$root"
check "rejects the Envoy release entering the worker queue" "$(is "$status" 1)"
check "requires the Listener family" "$(contains "$out" "job 'envoy_release' must pass family: listener")"

echo "case: the ordered calls carry the shared ceiling and only the secrets each family needs"
root=$(fixture ordered-call-no-actions-read)
mutate "$root/$RELEASE" $'      actions: read\n' '' 1
run_check "$root"
check "rejects a caller that omits artifact read" "$(is "$status" 1)"
check "names the caller with the wrong scope" "$(contains "$out" "job 'release' must call the ordered workflow with only its allowed scopes")"

root=$(fixture ordered-call-read-cache)
mutate "$root/$RELEASE" $'    cache-mode: write\n' $'    cache-mode: read\n' 3
run_check "$root"
check "rejects an infrastructure caller that cannot satisfy nested cache permissions" "$(is "$status" 1)"
check "names the caller with the wrong cache ceiling" "$(contains "$out" "job 'infra_release' must call the ordered workflow with cache-mode: write")"

root=$(fixture ordered-call-inherit)
mutate "$root/$RELEASE" $'    secrets:\n      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n    with:\n      family: worker\n' \
  $'    secrets: inherit\n    with:\n      family: worker\n'
run_check "$root"
check "rejects inherited secrets on the ordered call" "$(is "$status" 1)"
check "names the exact secret contract" "$(contains "$out" "job 'release' must pass exactly the ordered release secrets by name")"

root=$(fixture ordered-infra-secret)
mutate "$root/$RELEASE" $'    with:\n      family: infra\n' $'    secrets: inherit\n    with:\n      family: infra\n'
run_check "$root"
check "rejects passing secrets to the infrastructure family" "$(is "$status" 1)"
check "names the infrastructure caller's secret boundary" "$(contains "$out" "job 'infra_release' must pass no release secrets")"

root=$(fixture ordered-declaration-extra)
mutate "$root/$ORDERED" $'      DEPLOY_KEY:\n        required: false\n' $'      DEPLOY_KEY:\n        required: false\n      UNRELATED:\n        required: false\n'
run_check "$root"
check "rejects an unrelated secret declaration" "$(is "$status" 1)"
check "names the optional ordered release secrets" "$(contains "$out" 'the ordered workflow must declare exactly its named release secrets as optional')"

root=$(fixture ordered-declaration-required-deploy-key)
mutate "$root/$ORDERED" $'      DEPLOY_KEY:\n        required: false\n' $'      DEPLOY_KEY:\n        required: true\n'
run_check "$root"
check "rejects requiring the deploy key for every family" "$(is "$status" 1)"
check "requires optional release secrets" "$(contains "$out" 'the ordered workflow must declare exactly its named release secrets as optional')"

root=$(fixture ordered-declaration-optional-family)
mutate "$root/$ORDERED" $'      family:\n        type: string\n        required: true\n' \
  $'      family:\n        type: string\n        required: false\n'
run_check "$root"
check "rejects a reusable caller with no required family" "$(is "$status" 1)"
check "names the ordered input contract" "$(contains "$out" 'the ordered workflow must accept only its required family and worker source key')"

root=$(fixture ordered-declaration-nats)
mutate "$root/$ORDERED" $'        required: true\n    secrets:\n' \
  $'        required: true\n      nats_digest:\n        type: string\n    secrets:\n'
run_check "$root"
check "rejects passing a NATS digest into an ordered release" "$(is "$status" 1)"
check "the ordered input contract excludes NATS" "$(contains "$out" 'the ordered workflow must accept only its required family and worker source key')"

echo "case: only the release caller can enter the ordered workflow"
root=$(fixture ordered-call-other-caller)
cat > "$root/.github/workflows/development.yaml" <<'YAML'
name: Development
on: workflow_dispatch
jobs:
  release:
    uses: ./.github/workflows/release-ordered.yaml
    permissions:
      actions: read
      contents: write
      packages: write
      id-token: write
      attestations: write
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
YAML
run_check "$root"
check "rejects the ordered call from a second workflow" "$(is "$status" 1)"
check "names the unauthorized caller" "$(contains "$out" "development\\.yaml:[0-9]*: job 'release' must call the ordered workflow only from release.yaml")"

root=$(fixture ordered-extra-edge)
cat >> "$root/$ORDERED" <<'YAML'
  another_publish:
    uses: ./.github/workflows/unrelated.yaml
    secrets: inherit
YAML
run_check "$root"
check "rejects a new reusable call that inherits ordered secrets" "$(is "$status" 1)"
check "names the unauthorized ordered call" "$(contains "$out" "job 'another_publish' is not an allowed reusable call in release-ordered.yaml")"

root=$(fixture ordered-qualified-edge)
mutate "$root/$RELEASE" 'uses: ./.github/workflows/release-ordered.yaml' \
  'uses: example/project/.github/workflows/release-ordered.yaml@main' 1
run_check "$root"
check "rejects a repository-qualified ordered call" "$(is "$status" 1)"
check "names the required local call" "$(contains "$out" "job 'release' must call ./$ORDERED directly")"

echo "case: start the infrastructure publisher on its own"
root=$(fixture infra-push)
mutate "$root/$INFRA" $'  workflow_call:\n' $'  workflow_call:\n  push:\n    branches: [main]\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "refuses a producer that bypasses the group" "$(contains "$out" 'producer may only declare these triggers: workflow_call')"

echo "case: the listener signer accepts a manual trigger"
root=$(fixture listener-dispatch)
mutate "$root/$LISTENER" $'  workflow_run:\n' $'  workflow_dispatch:\n  workflow_run:\n'
run_check "$root"
check "rejects a manually dispatched signer" "$(is "$status" 1)"
check "names the signer trigger restriction" "$(contains "$out" 'producer may only declare these triggers: workflow_call, workflow_run')"

listener_secrets=$'    secrets:\n      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n'
echo "case: the production workflow inherits too many secrets in the Listener call"
root=$(fixture signer-secret)
mutate "$root/$ORDERED" "$listener_secrets" $'    secrets: inherit\n'
run_check "$root"
check "rejects inherited publishing secrets" "$(is "$status" 1)"
check "names the exact secret contract" "$(contains "$out" "job 'envoy_publish' must pass exactly the Listener release secrets by name")"

echo "case: the production workflow does not pass the Listener release secrets"
root=$(fixture signer-missing-secrets)
mutate "$root/$ORDERED" "$listener_secrets" ''
run_check "$root"
check "rejects a caller that does not pass the release secrets" "$(is "$status" 1)"
check "names the exact secret contract" "$(contains "$out" "job 'envoy_publish' must pass exactly the Listener release secrets by name")"

echo "case: the called Listener workflow has no artifact-read allowance"
root=$(fixture listener-no-artifact-read)
mutate "$root/$ORDERED" "$listener_secrets"$'    permissions:\n      actions: read\n' \
  "$listener_secrets"$'    permissions:\n'
run_check "$root"
check "rejects the insufficient Listener caller scope" "$(is "$status" 1)"
check "names the caller with the wrong scope" "$(contains "$out" "job 'envoy_publish' must call the signer from its production workflow with only its allowed scopes")"

echo "case: the worker publisher call adds an unrelated release secret"
root=$(fixture worker-extra-secret)
mutate "$root/$ORDERED" $'      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n  notes_names:' \
  $'      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n  notes_names:'
run_check "$root"
check "rejects an unrelated worker secret" "$(is "$status" 1)"
check "names the exact worker secret contract" "$(contains "$out" "job 'publish' must pass exactly the worker release secrets by name")"

echo "case: another workflow calls the production signer"
root=$(fixture signer-other-caller)
cat > "$root/.github/workflows/development.yaml" <<'YAML'
name: Development
on:
  workflow_dispatch:
jobs:
  sign:
    uses: ./.github/workflows/worker-image.yaml
    permissions:
      attestations: write
      id-token: write
YAML
run_check "$root"
check "rejects a signer call from an unauthorized workflow" "$(is "$status" 1)"
check "names the non-production caller" "$(contains "$out" "development\\.yaml:[0-9][0-9]*: job 'sign' must call the signer")"

root=$(fixture aws-provider-signer)
cat > "$root/.github/workflows/aws-provider.yaml" <<'YAML'
name: AWS provider
on:
  push:
    branches: [main]
jobs:
  publish:
    uses: ./.github/workflows/release-envoy-infra.yaml
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
YAML
run_check "$root"
check "the AWS provider can call the infrastructure signer" "$(is "$status" 0)"
mutate "$root/.github/workflows/aws-provider.yaml" '  publish:' '  another_publish:'
run_check "$root"
check "rejects the infrastructure signer from a different AWS provider job" "$(is "$status" 1)"
check "names the unauthorized signer call" "$(contains "$out" "job 'another_publish' must call the signer")"

echo "case: the test image publisher, which holds packages: write, runs bun"
root=$(fixture test-image-publisher-bun)
mutate "$root/$LISTENER" $'      - name: Push the test image\n' $'      - name: Install\n        run: bun install\n      - name: Push the test image\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step at its line" \
  "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^      - name: Install$'): job 'publish_test_images' holds a credential, but step 'Install' runs 'bun'; dependency code runs only in a job that holds none")"

echo "case: a manually dispatched worker build holds a registry write token"
root=$(fixture test-image-build-token)
mutate "$root/$ORDERED" $'  worker_image:\n    if: github.event_name == \'workflow_dispatch\'\n    runs-on: ubuntu-24.04\n    permissions:\n      contents: read\n' \
  $'  worker_image:\n    if: github.event_name == \'workflow_dispatch\'\n    runs-on: ubuntu-24.04\n    permissions:\n      contents: read\n      packages: write\n'
run_check "$root"
check "rejects write scope in the branch build" "$(is "$status" 1)"
check "names the builder and dependency code" "$(contains "$out" "job 'worker_image' holds a credential")"

envoy_if=$'    if: always() && needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
legion_if=$'    if: always() && needs.pi_legion_build.result == \'success\' && needs.pi_legion_build.outputs.skip != \'true\' && (needs.pi_envoy_publish.result == \'success\' || needs.pi_envoy_publish.result == \'skipped\')\n'

echo "case: a publish job's if: reads the build's outputs behind an implicit success() (the bug's shape)"
root=$(fixture if-implicit-success)
mutate "$root/$ORDERED" "$envoy_if" $'    if: needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the missing always() and the skippable ancestor at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: needs.pi_envoy_build.outputs.skip'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own; GitHub's implicit success() is then false whenever any job upstream was skipped, whatever this if: says, so the if: must call always() and test needs.<job>.result for each job it reads")"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: a publish job's if: calls success() explicitly"
root=$(fixture if-explicit-success)
mutate "$root/$ORDERED" "$envoy_if" $'    if: success() && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the explicit success() is the implicit one: names the job at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: success()'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: a publish job's if: tests the build's result, without always()"
root=$(fixture if-result-no-always)
mutate "$root/$ORDERED" "$envoy_if" $'    if: needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the result test decides nothing behind the implicit success(): names the job at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: needs.pi_envoy_build.result'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: a publish job's if: tests the build's result only, reading no outputs"
root=$(fixture if-result-only)
mutate "$root/$ORDERED" "$envoy_if" $'    if: needs.pi_envoy_build.result == \'success\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: needs.pi_envoy_build.result'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: a publish job's if: calls always() and reads the build's outputs without testing its result"
root=$(fixture if-always-no-result)
mutate "$root/$ORDERED" "$envoy_if" $'    if: always() && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the outputs read and the result not tested at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: always() && needs.pi_envoy_build.outputs'): job 'pi_envoy_publish' calls always() in its if: and reads needs.pi_envoy_build.outputs, but does not test needs.pi_envoy_build.result; always() turns GitHub's own gating off, so a failed or skipped job is read through its empty outputs")"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: an if: over two needs that tests one result and reads the other's outputs (the release note's shape)"
root=$(fixture if-two-needs-one-result)
mutate "$root/$ORDERED" "$legion_if" $'    if: always() && needs.pi_envoy_publish.result == \'success\' && needs.pi_legion_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names only the job whose outputs are read untested, not the one whose result is tested" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: always() && needs.pi_envoy_publish.result'): job 'pi_legion_publish' calls always() in its if: and reads needs.pi_legion_build.outputs, but does not test needs.pi_legion_build.result; always() turns")"

echo "case: a steps-less job's if: reads a skippable job's outputs behind an implicit success()"
root=$(fixture if-steps-less-job)
mutate "$root/$ORDERED" $'    if: always() && github.event_name == \'push\' && inputs.family == \'worker\' && needs.pi_legion_publish.result == \'success\'\n' \
  $'    if: needs.pi_legion_publish.outputs.version != \'\' && github.event_name == \'push\' && inputs.family == \'worker\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job and every skippable ancestor, at any distance, at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: needs.pi_legion_publish.outputs.version'): job 'publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'pi_envoy_publish', 'pi_legion_publish' upstream of it through needs carry an if: of their own")"

echo "case: the build named by index, needs['pi_envoy_build'], behind always()"
root=$(fixture if-index-no-result)
mutate "$root/$ORDERED" "$envoy_if" $'    if: always() && needs[\'pi_envoy_build\'].outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job read by index as by dot" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: always() && needs\['): job 'pi_envoy_publish' calls always() in its if: and reads needs.pi_envoy_build.outputs, but does not test needs.pi_envoy_build.result;")"
root=$(fixture if-index-with-result)
mutate "$root/$ORDERED" "$envoy_if" $'    if: always() && needs[\'pi_envoy_build\'].result == \'success\' && needs[\'pi_envoy_build\'].outputs.skip != \'true\'\n'
run_check "$root"
check "exits 0: the result tested by index is the result read by dot" "$(is "$status" 0)"

echo "case: a boolean if: true"
root=$(fixture if-boolean)
mutate "$root/$ORDERED" "$envoy_if" $'    if: true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "a boolean calls no always(): names the job at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: true$'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: a folded if: >- carrying the bug (the production shape)"
root=$(fixture if-folded)
mutate "$root/$ORDERED" "$envoy_if" $'    if: >-\n      needs.pi_envoy_build.result == \'success\' &&\n      needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at the if: >- line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: >-$'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: Always() and the needs context in another casing"
root=$(fixture if-casing)
mutate "$root/$ORDERED" "$envoy_if" $'    if: Always() && NEEDS.pi_envoy_build.Result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 0: the function and the context are case-insensitive" "$(is "$status" 0)"

echo "case: 'always()' in a string literal is text (a YAML double-quoted scalar, since a plain one cannot start with a quote)"
root=$(fixture if-quoted-always)
mutate "$root/$ORDERED" "$envoy_if" $'    if: "\'always()\' == needs.pi_envoy_build.outputs.skip"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the quoted always() calls nothing: names the job at the if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" "^    if: \"'always()' == "): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: the build's outputs read inside fromJSON(…), behind always()"
root=$(fixture if-fromjson)
mutate "$root/$ORDERED" "$envoy_if" $'    if: always() && fromJSON(needs.pi_envoy_build.outputs.skip) != true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the outputs read inside the call" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: always() && fromJSON('): job 'pi_envoy_publish' calls always() in its if: and reads needs.pi_envoy_build.outputs, but does not test needs.pi_envoy_build.result;")"

echo "case: two jobs needing each other (one needs: a string, one a list), each with an if: reading the other's outputs"
root=$(fixture if-needs-cycle)
cat >> "$root/$ORDERED" <<'YAML'
  cyc_a:
    needs: cyc_b
    if: needs.cyc_b.outputs.x != ''
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - run: echo a
  cyc_b:
    needs: [cyc_a]
    if: needs.cyc_a.outputs.x != ''
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - run: echo b
YAML
run_check "$root"
check "exits 1, the walk having ended" "$(is "$status" 1)"
check "names cyc_a, whose string needs names cyc_b, at its if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: needs.cyc_b.outputs.x'): job 'cyc_a' has an if: that calls no always(), but job 'cyc_b' upstream of it through needs carries an if: of its own")"
check "names cyc_b, whose list needs names cyc_a, at its if's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    if: needs.cyc_a.outputs.x'): job 'cyc_b' has an if: that calls no always(), but job 'cyc_a' upstream of it through needs carries an if: of its own")"
check "reports those two problems only: each job once" "$(contains "$out" '^2 release credential problem(s)$')"

echo "case: a step-level if: reading the build's outputs behind an implicit success()"
root=$(fixture step-if)
add_publish_step "$root" $'      - name: Step-level condition\n        if: needs.pi_envoy_build.outputs.skip != \'true\'\n        run: echo ok\n'
run_check "$root"
check "exits 0: a step's implicit success() is over the job's own earlier steps, not over needs" "$(is "$status" 0)"

echo "case: a missing workflow"
root=$(fixture missing-infra)
rm "$root/$INFRA"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file" "$(contains "$out" "^::error::$INFRA is missing$")"

echo "case: a workflow that cannot be parsed as YAML"
root=$(fixture bad-yaml)
printf 'name: CI\non: [push\n' > "$root/$ORDERED"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file, without a traceback" "$(contains "$out" "^::error::$ORDERED is not valid YAML")"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: a build job holding another secret and the whole secrets context"
root=$(fixture build-other-secrets)
mutate "$root/$ORDERED" $'        run: bun install --frozen-lockfile\n' $'        env:\n          NPM_TOKEN: ${{ secrets.NPM_TOKEN }}\n          ALL: ${{ toJSON(secrets) }}\n          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}\n        run: bun install --frozen-lockfile\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the secret at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" 'NPM_TOKEN:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.NPM_TOKEN; a build job holds no secret but GITHUB_TOKEN")"
check "names the whole secrets context" \
  "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), but its text names \${{ toJSON(secrets) }}; a build job holds no secret but GITHUB_TOKEN")"
check "the same step's secrets.GITHUB_TOKEN, which a build job may hold, is not named" \
  "$(is "$(contains "$out" "names secrets.GITHUB_TOKEN")" false)"

echo "case: check-private-names.sh, run from the checkout, is no dependency code, so a job running it may hold the term list"
terms_env=$'        env:\n          PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
names_step=$'      - name: Check the packed plugin names nothing private\n'"$terms_env"$'        run: $GITHUB_WORKSPACE/.github/scripts/check-private-names.sh packages/claude-envoy/dist packages/claude-envoy/legion\n'
bare_step=$'      - name: Check the packed plugin names nothing private\n'"$terms_env"$'        run: .github/scripts/check-private-names.sh packages/claude-envoy/dist packages/claude-envoy/legion\n'
terms_refused="job 'changes' runs dependency code (.*), but its text names secrets.PRIVATE_NAME_TERMS; a build job holds no secret but GITHUB_TOKEN"
root=$(fixture terms-names-job)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$names_step"
run_check "$root"
check "the check behind \$GITHUB_WORKSPACE, with the list in its step: exits 0" "$(is "$status" 0)"
check "names no problem in that job" "$(is "$(contains "$out" "job 'changes'")" false)"

root=$(fixture terms-names-job-other-script)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$names_step"$'      - name: Check the plugin names\n        run: .github/scripts/check-plugin-names.sh\n'
run_check "$root"
check "another scripts/ path in the same job: exits 1" "$(is "$status" 1)"
check "refuses the list in what is now a build job" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-same-name-elsewhere)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "${names_step/.github\/scripts\/check-private-names.sh/packages\/x\/scripts\/check-private-names.sh}"
run_check "$root"
check "a script of the same name under another scripts/ directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-comment-only)
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - name: Install\n'"$terms_env"$'        run: bun install --frozen-lockfile # .github/scripts/check-private-names.sh\n'
run_check "$root"
check "the path in a comment only: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-argument-only)
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - name: Install\n'"$terms_env"$'        run: ./scripts/build.sh .github/scripts/check-private-names.sh\n'
run_check "$root"
check "the path as another command's argument only: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

echo "case: check-private-names.sh is no dependency code only behind \$GITHUB_WORKSPACE"
# A bare, ./ or ../ path names whatever file sits there once a working-directory, the step's or
# the job's default, or a cd earlier in the run has moved the shell; a path behind
# $GITHUB_WORKSPACE, in either spelling, is the checkout's own wherever the shell stands.
anchored_step=$'      - name: Check the packed plugin names nothing private\n'"$terms_env"$'        run: |\n          "$GITHUB_WORKSPACE/.github/scripts/check-private-names.sh" packages/claude-envoy/dist\n'
root=$(fixture terms-anchored-braces)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "${anchored_step/\$GITHUB_WORKSPACE/\$\{GITHUB_WORKSPACE\}}"
run_check "$root"
check "the path behind \${GITHUB_WORKSPACE}: exits 0" "$(is "$status" 0)"

root=$(fixture terms-anchored-elsewhere)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "${anchored_step/        run:/        working-directory: packages/other
        run:}"
run_check "$root"
check "the anchored path from another working-directory: exits 0" "$(is "$status" 0)"

# The two cd steps are written out whole: in a ${var/pattern/replacement}, Bash 5.2 reads an "&"
# in the replacement as the matched text.
root=$(fixture terms-anchored-after-cd)
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - name: Check after a cd\n'"$terms_env"$'        run: |\n          cd packages/other && "$GITHUB_WORKSPACE/.github/scripts/check-private-names.sh" ../claude-envoy/dist\n'
run_check "$root"
check "the anchored path after a cd in the run: exits 0" "$(is "$status" 0)"
check "names no problem in that job" "$(is "$(contains "$out" "job 'changes'")" false)"

root=$(fixture terms-bare-at-root)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$bare_step"
run_check "$root"
check "the bare path, with no working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-dot-slash-at-root)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "${bare_step/        run: /        run: ./}"
run_check "$root"
check "the ./ path, with no working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-cd-in-step)
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - name: Check after a cd\n'"$terms_env"$'        run: cd packages/other && .github/scripts/check-private-names.sh ../claude-envoy/dist\n'
run_check "$root"
check "a cd and then the bare path, in a step: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"
check "names the step and the script it runs" \
  "$(contains "$out" "step 'Check after a cd' runs '.github/scripts/check-private-names.sh'")"

root=$(fixture terms-step-working-directory)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "${bare_step/        run:/        working-directory: packages/other
        run:}"
run_check "$root"
check "the bare path under the step's working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-job-working-directory)
mutate "$root/$ORDERED" $'  changes:\n    runs-on: ubuntu-24.04\n' $'  changes:\n    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        working-directory: packages/other\n'
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$bare_step"
run_check "$root"
check "the bare path under the job's default working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-parent-path)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "${bare_step/.github\/scripts\/check-private-names.sh/..\/.github\/scripts\/check-private-names.sh}"
run_check "$root"
check "the path behind ../: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

echo "case: a local composite action is read through its steps"
action() {
  mkdir -p "$root/.github/actions/$1"
  # shellcheck disable=SC2016 # the `${{ … }}` is the action's own text, written literally
  printf 'name: %s\nruns:\n  using: composite\n  steps:\n    - name: Scan\n      shell: bash\n      env:\n        PRIVATE_NAME_TERMS: ${{ inputs.terms }}\n      run: |\n        %s\n' \
    "$1" "$2" > "$root/.github/actions/$1/action.yml"
}
uses_step=$'      - uses: ./.github/actions/scan\n        with:\n          terms: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
root=$(fixture terms-action-check)
# shellcheck disable=SC2016 # the step's own shell expands $GITHUB_WORKSPACE, not this one
action scan '"$GITHUB_WORKSPACE/.github/scripts/check-private-names.sh" packages/claude-envoy/dist'
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs the checkout's check-private-names.sh: exits 0" "$(is "$status" 0)"

root=$(fixture terms-action-bun)
action scan 'bun install --frozen-lockfile'
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs bun: exits 1" "$(is "$status" 1)"
check "names the action's step" \
  "$(contains "$out" "job 'changes' runs dependency code (step './.github/actions/scan' uses './.github/actions/scan', whose step 'Scan' runs 'bun'), but its text names secrets.PRIVATE_NAME_TERMS")"

root=$(fixture terms-action-missing)
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action the check cannot read: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-action-bare)
action scan '.github/scripts/check-private-names.sh packages/claude-envoy/dist'
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs the bare path: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-action-cd)
action scan 'cd packages/other && .github/scripts/check-private-names.sh packages/claude-envoy/dist'
mutate "$root/$ORDERED" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs a cd and then the bare path: exits 1" "$(is "$status" 1)"
check "names the action's step and the script it runs" \
  "$(contains "$out" "whose step 'Scan' runs '.github/scripts/check-private-names.sh'")"

echo "case: one walk reads each local composite action once, through a diamond 13 deep and a cycle"
# The verdict is how many times the check opens an action.yml, its work, not a time: a walk that
# read an action once for each path to it would read d13 2^12 times, and a cycle a walk did not end
# would never finish.
# record_reads <root>: a sitecustomize.py in the fixture's .github/scripts, which Python imports at
# its start since the script puts that folder on PYTHONPATH: an audit hook that notes each open of
# a file named action.yml or action.yaml and, at exit, writes each one's path, a line each, to
# <root>/action-reads.
record_reads() {
  cat > "$1/.github/scripts/sitecustomize.py" <<'PY'
import atexit
import os
import sys

out = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "action-reads")
opened = []


def note(event, args):
    if event == "open" and isinstance(args[0], (str, bytes, os.PathLike)):
        path = os.fsdecode(args[0])
        if os.path.basename(path) in ("action.yml", "action.yaml"):
            opened.append(path)


def write():
    with open(out, "w") as file:
        file.writelines(path + "\n" for path in opened)


sys.addaudithook(note)
atexit.register(write)
PY
}
# reads_of <root>: how many opens the hook of record_reads noted, or `none` when the hook wrote no
# file, so a check for 0 cannot pass on a hook that never ran.
reads_of() {
  if [ -f "$1/action-reads" ]; then
    echo $(($(wc -l <"$1/action-reads")))
  else
    echo none
  fi
}
diamond() {
  local dir=$1/.github/actions name next n
  for n in {1..12}; do
    printf -v name 'd%02d' "$n"
    printf -v next 'd%02d' $((n + 1))
    mkdir -p "$dir/$name"
    printf 'name: %s\nruns:\n  using: composite\n  steps:\n    - uses: ./.github/actions/%s\n    - uses: ./.github/actions/%s\n' \
      "$name" "$next" "$next" > "$dir/$name/action.yml"
  done
  mkdir -p "$dir/d13"
  printf 'name: d13\nruns:\n  using: composite\n  steps:\n    - shell: bash\n      run: echo leaf\n    - uses: ./.github/actions/../actions/d01\n' \
    > "$dir/d13/action.yml"
}
root=$(fixture walk-diamond)
diamond "$root"
record_reads "$root"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./.github/actions/d01\n'
run_check "$root"
reads=$(reads_of "$root")
check "a plain job's step: exits 0" "$(is "$status" 0)"
check "one walk reads each of the 13 actions once (read: $reads)" "$(is "$reads" 13)"

root=$(fixture walk-diamond-names)
diamond "$root"
record_reads "$root"
mutate "$root/$ORDERED" $'      - name: Check the entries name nothing private\n' $'      - uses: ./.github/actions/d01\n      - name: Check the entries name nothing private\n'
run_check "$root"
reads=$(reads_of "$root")
check "a names job's step: exits 0" "$(is "$status" 0)"
check "its two walks, for dependency code and for actions, each read each of the 13 once (read: $reads)" \
  "$(is "$reads" 26)"

echo "case: a local action outside the checkout is refused and never read"
mkdir -p "$work/beside-checkout"
printf 'name: outside\nruns:\n  using: composite\n  steps:\n    - shell: bash\n      run: echo outside\n' \
  > "$work/beside-checkout/action.yml"

root=$(fixture outside-dotdot)
record_reads "$root"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./../beside-checkout\n'
run_check "$root"
reads=$(reads_of "$root")
check "./../ in a plain job's step: exits 1" "$(is "$status" 1)"
check "makes the job a build job, naming the folder outside the checkout" \
  "$(contains "$out" "job 'changes' runs dependency code (step './../beside-checkout' uses './../beside-checkout', which is outside the repository's checkout)")"
check "never reads its action.yml (read: $reads)" "$(is "$reads" 0)"

root=$(fixture outside-symlink)
record_reads "$root"
mkdir -p "$root/.github/actions"
ln -s "$work/beside-checkout" "$root/.github/actions/beside"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./.github/actions/beside\n'
run_check "$root"
reads=$(reads_of "$root")
check "a symbolic link in the checkout to a folder outside it: exits 1" "$(is "$status" 1)"
check "names the linked folder as outside the checkout" \
  "$(contains "$out" "uses './.github/actions/beside', which is outside the repository's checkout")"
check "never reads its action.yml (read: $reads)" "$(is "$reads" 0)"

root=$(fixture outside-action-file)
record_reads "$root"
mkdir -p "$root/.github/actions/linked"
ln -s "$work/beside-checkout/action.yml" "$root/.github/actions/linked/action.yml"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./.github/actions/linked\n'
run_check "$root"
reads=$(reads_of "$root")
check "a symbolic link for action.yml to a file outside the checkout: exits 1" "$(is "$status" 1)"
check "names the linked action.yml as outside the checkout" \
  "$(contains "$out" "uses './.github/actions/linked', which has an action.yml outside the repository's checkout")"
check "never reads its action.yml (read: $reads)" "$(is "$reads" 0)"

root=$(fixture outside-names)
record_reads "$root"
mutate "$root/$ORDERED" $'      - name: Check the entries name nothing private\n' $'      - uses: ./../beside-checkout\n      - name: Check the entries name nothing private\n'
run_check "$root"
reads=$(reads_of "$root")
check "./../ in a names job's step: exits 1" "$(is "$status" 1)"
check "the names job's walk refuses it as an action off the allow-list" \
  "$(contains "$out" "which brings in './../beside-checkout (is outside the repository's checkout)', which is not on the checker's allow-list")"
check "neither walk reads its action.yml (read: $reads)" "$(is "$reads" 0)"

echo "case: a symbolic link that loops, or a chain of links too long to follow, is refused as an action with no action.yml, not a crash"
root=$(fixture loop-symlink)
mkdir -p "$root/.github/actions"
ln -s loop "$root/.github/actions/loop"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./.github/actions/loop\n'
run_check "$root"
check "a symbolic link that loops: exits 1" "$(is "$status" 1)"
check "names it as an action with no action.yml" \
  "$(contains "$out" "uses './.github/actions/loop', which has no action.yml in the checkout for this check to read")"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

# Python 3.12's realpath recurses once per link, so a long chain raises RecursionError.
root=$(fixture link-chain)
mkdir -p "$root/.github/actions"
python3 -c '
import os, sys
for i in range(1, 1501):
    os.symlink(f"c{i + 1}", os.path.join(sys.argv[1], f"c{i}"))
' "$root/.github/actions"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./.github/actions/c1\n'
run_check "$root"
check "a chain of 1500 symbolic links: exits 1" "$(is "$status" 1)"
check "names it as an action with no action.yml" \
  "$(contains "$out" "uses './.github/actions/c1', which has no action.yml in the checkout for this check to read")"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

echo "case: a .. after a symbolic link is taken as text, as GitHub's runner takes it, so the check judges the action the step runs"
# The runner removes a `..` as text before the kernel follows links (.NET's Path.GetFullPath), so
# `hop/../evil` is `evil`.
root=$(fixture dotdot-after-link)
record_reads "$root"
mkdir -p "$root/tools/inner" "$root/tools/evil" "$root/.github/actions"
printf 'name: inside\nruns:\n  using: composite\n  steps:\n    - shell: bash\n      run: echo inside\n' \
  > "$root/tools/evil/action.yml"
ln -s ../../tools/inner "$root/.github/actions/hop"
ln -s "$work/beside-checkout" "$root/.github/actions/evil"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./.github/actions/hop/../evil\n'
run_check "$root"
reads=$(reads_of "$root")
check "a .. after a link into the checkout, and a link outside it: exits 1" "$(is "$status" 1)"
check "names the folder the step runs as outside the checkout" \
  "$(contains "$out" "uses './.github/actions/hop/../evil', which is outside the repository's checkout")"
check "never reads an action.yml (read: $reads)" "$(is "$reads" 0)"

# The `..` removes the loop as text, so the step runs `evil`'s target outside the checkout.
root=$(fixture loop-dotdot-outside)
record_reads "$root"
mkdir -p "$root/.github/actions"
ln -s loop "$root/.github/actions/loop"
ln -s "$work/beside-checkout" "$root/.github/actions/evil"
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: ./.github/actions/loop/../evil\n'
run_check "$root"
reads=$(reads_of "$root")
check "a looping link followed by .. and a link outside the checkout: exits 1" "$(is "$status" 1)"
check "names the folder the step runs as outside the checkout" \
  "$(contains "$out" "uses './.github/actions/loop/../evil', which is outside the repository's checkout")"
check "never reads an action.yml (read: $reads)" "$(is "$reads" 0)"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

echo "case: a uses: path holding a NUL byte is refused as an action with no action.yml, not a crash"
root=$(fixture nul-uses)
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - uses: "./.github/actions/x\\0y"\n'
run_check "$root"
check "a uses: path holding a NUL byte: exits 1" "$(is "$status" 1)"
check "names it as an action with no action.yml" \
  "$(contains "$out" "which has no action.yml in the checkout for this check to read")"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

echo "case: the term list in a build job's verify-build step is refused, as any secret but GITHUB_TOKEN is"
root=$(fixture terms-in-build-job)
mutate "$root/$ORDERED" $'        run: bun install --frozen-lockfile\n' \
  $'        run: bun install --frozen-lockfile\n      - name: Build, check and pack the plugin\n'"$terms_env"$'        run: bun run verify-build "$RUNNER_TEMP/plugin.tar"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the list at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^          PRIVATE_NAME_TERMS:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.PRIVATE_NAME_TERMS; a build job holds no secret but GITHUB_TOKEN")"

echo "case: docker run in a credentialed job (docker buildx imagetools, docker login and docker buildx version stay allowed)"
root=$(fixture docker-run)
add_publish_step "$root" $'      - name: Smoke the image\n        run: docker run alpine sh\n      - name: Inspect the image\n        run: docker buildx imagetools inspect x && docker login ghcr.io && docker buildx version\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names docker run" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Smoke the image' runs 'docker run'")"
check "does not name the inspect step" "$(is "$(contains "$out" "step 'Inspect the image'")" false)"

echo "case: a checkout written Actions/Checkout, without persist-credentials"
root=$(fixture checkout-casing)
mutate "$root/$ORDERED" "      - uses: actions/checkout@$SHA"$'\n        with:\n          fetch-depth: 0\n          persist-credentials: false\n' "      - uses: Actions/Checkout@$SHA"$'\n        with:\n          fetch-depth: 0\n' 1
mutate "$root/$ORDERED" "      - uses: actions/checkout@$SHA"$'\n' "      - uses: Actions/Checkout@$SHA"$'\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the build job's checkout at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - uses: Actions/Checkout@'): job 'pi_envoy_build' step 'Actions/Checkout@$SHA' must set 'persist-credentials: false', the boolean, so no token is left in the checkout (it is not set)")"
check "the credentialed job's Actions/Checkout, with persist-credentials: false, is on the allow-list" \
  "$(is "$(contains "$out" "not on the checker's allow-list")" false)"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: the deploy key in the workflow-level env"
root=$(fixture workflow-env-key)
mutate "$root/$ORDERED" $'permissions: {}\n' $'permissions: {}\nenv:\n  DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the workflow's env for the build job at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^  DEPLOY_KEY:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.DEPLOY_KEY; a build job holds no secret but GITHUB_TOKEN")"
check "names the workflow's env for a credentialed job at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^  DEPLOY_KEY:'): job 'pi_envoy_publish' names secrets.DEPLOY_KEY at the workflow's env.DEPLOY_KEY; the deploy key may appear only as 'DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}' in the env of a step whose run calls only the checkout's release-push.sh push-pin\$")"
check "names the workflow's env for the other credentialed job too" \
  "$(contains "$out" "job 'pi_legion_publish' names secrets.DEPLOY_KEY at the workflow's env.DEPLOY_KEY;")"
check "the plain job, credentialed through the workflow's env, must set cache-mode: none" \
  "$(contains "$out" "job 'changes' holds a credential, so it must set 'cache-mode: none'")"

echo "case: a workflow-level defaults.run.shell that is an interpreter"
root=$(fixture workflow-shell-python)
mutate "$root/$ORDERED" $'permissions: {}\n' $'permissions: {}\ndefaults:\n  run:\n    shell: python\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
for step in 'Check the hand-over' 'Publish to npm' 'Advance pin' 'Create GitHub release'; do
  check "names the credentialed job's run step '$step' under the workflow's shell" \
    "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step '$step' runs its body under shell 'python', not bash or sh; dependency code runs only in a job that holds none")"
done
check "does not name a step with no run" "$(is "$(contains "$out" "step 'actions/checkout@$SHA' runs its body")" false)"

echo "case: a job-level defaults.run.shell that is an interpreter"
root=$(fixture job-shell-pwsh)
mutate "$root/$ORDERED" $'    cache-mode: none\n' $'    cache-mode: none\n    defaults:\n      run:\n        shell: pwsh\n' 1
add_publish_step "$root" $'      - name: Under bash\n        shell: bash\n        run: echo ok\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
for step in 'Check the hand-over' 'Publish to npm' 'Advance pin' 'Create GitHub release'; do
  check "names pi_envoy_publish's run step '$step' under the job's shell" \
    "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step '$step' runs its body under shell 'pwsh', not bash or sh")"
done
check "a step's own shell: bash wins over the job's" "$(is "$(contains "$out" "step 'Under bash'")" false)"
check "does not name pi_legion_publish, whose shell is bash" "$(is "$(contains "$out" "job 'pi_legion_publish'")" false)"

echo "case: the deploy key in lower case, secrets.deploy_key"
root=$(fixture deploy-key-lower-case)
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - env:\n          KEY: ${{ secrets.deploy_key }}\n        run: echo hello\n'
mutate "$root/$ORDERED" $'          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' $'          DEPLOY_KEY: ${{ Secrets.deploy_key }}\n          TAG:' 1
mutate "$root/$ORDERED" $'          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' $'          deploy_key: ${{ secrets.DEPLOY_KEY }}\n          TAG:'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the plain job is credentialed: names the site at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" 'secrets.deploy_key }}$'): job 'changes' names secrets.DEPLOY_KEY at step 2 env.KEY; the deploy key may appear only as")"
check "the plain job is credentialed: wants cache-mode: none" \
  "$(contains "$out" "job 'changes' holds a credential, so it must set 'cache-mode: none' to restore no cache (it is not set)")"
check "the value form in another casing, under DEPLOY_KEY of a push step, is allowed" \
  "$(is "$(contains "$out" "job 'pi_envoy_publish'")" false)"
check "the env key deploy_key is not DEPLOY_KEY, which release-push.sh reads" \
  "$(contains "$out" "job 'pi_legion_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.deploy_key;")"

echo "case: npm publish without a tarball right after it in a credentialed job"
root=$(fixture npm-publish-directory)
add_publish_step "$root" $'      - name: Publish the directory\n        run: npm publish --access public --provenance\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the directory publish and why" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Publish the directory' runs 'npm publish' without a tarball right after it (the tarball must be the word after \`publish\`; a directory publish runs the package's prepack); dependency code runs only in a job that holds none")"
check "does not name the publish of the handed tarball" "$(is "$(contains "$out" "step 'Publish to npm'")" false)"

echo "case: a tripwire step with continue-on-error"
root=$(fixture tripwire-continue-on-error)
mutate "$root/$ORDERED" $'        run: .github/scripts/release-push.sh no-credential\n' $'        continue-on-error: true\n        run: .github/scripts/release-push.sh no-credential\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the key at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^        continue-on-error: true$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must carry no 'continue-on-error:'")"

echo "case: a script behind an interpreter's -o or +O option, commands behind eval, and docker's long forms, in a credentialed job"
root=$(fixture option-flags-eval-docker-long-forms)
add_publish_step "$root" $'      - name: Behind -o\n        run: bash -o pipefail scripts/x.sh\n      - name: Behind +O\n        run: bash +O extglob scripts/y.sh\n      - name: Eval quoted\n        run: eval "bun install"\n      - name: Eval bare\n        run: eval bun install\n      - name: Docker long forms\n        run: |\n          docker container run alpine sh\n          docker image build .\n          docker buildx bake\n          docker container exec x sh\n          docker image ls\n          docker container ls\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the script behind -o pipefail" "$(contains "$out" "step 'Behind -o' runs 'scripts/x.sh'")"
check "names the script behind +O extglob" "$(contains "$out" "step 'Behind +O' runs 'scripts/y.sh'")"
check "names bun behind a quoted eval" "$(contains "$out" "step 'Eval quoted' runs 'bun'")"
check "names bun behind a bare eval" "$(contains "$out" "step 'Eval bare' runs 'bun'")"
check "names docker's long forms as written, and not its listings" \
  "$(contains "$out" "step 'Docker long forms' runs 'docker container run', 'docker image build', 'docker buildx bake', 'docker container exec'; dependency code")"

echo "case: a build job with continue-on-error"
root=$(fixture build-continue-on-error)
mutate "$root/$ORDERED" $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n' $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n    continue-on-error: true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job's key at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    continue-on-error: true$'): job 'pi_envoy_build' runs dependency code (.*), so it must carry no 'continue-on-error:' (a true or an expression there reports a failed tripwire as success to the jobs that need it)")"
check "does not name the tripwire step, which carries none" "$(is "$(contains "$out" "tripwire step must carry no")" false)"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: a build job whose defaults.run.shell is cat {0}, which prints the tripwire instead of running it"
root=$(fixture build-shell-cat)
mutate "$root/$ORDERED" $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n' $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        shell: \'cat {0}\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the tripwire's shell at the job's shell line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" "^        shell: 'cat {0}'$"): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must run under bash or sh (found 'cat'), which is what runs .github/scripts/release-push.sh no-credential")"
check "reports that one problem only: the build job's other steps may run under anything" \
  "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: a workflow-level defaults.run.shell that is an interpreter reaches the build job's tripwire"
root=$(fixture workflow-shell-python-tripwire)
mutate "$root/$ORDERED" $'permissions: {}\n' $'permissions: {}\ndefaults:\n  run:\n    shell: python\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the tripwire's shell at the workflow's shell line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^    shell: python$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must run under bash or sh (found 'python'), which is what runs .github/scripts/release-push.sh no-credential")"
check "names a credentialed job's step under the same shell" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Publish to npm' runs its body under shell 'python', not bash or sh")"

echo "case: a tripwire step with its own shell: python"
root=$(fixture tripwire-shell-python)
mutate "$root/$ORDERED" $'        run: .github/scripts/release-push.sh no-credential\n' $'        shell: python\n        run: .github/scripts/release-push.sh no-credential\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the tripwire's shell at the step's shell line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^        shell: python$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must run under bash or sh (found 'python')")"

echo "case: a tripwire step whose own shell is a bash template under a job default of pwsh"
root=$(fixture tripwire-shell-template)
mutate "$root/$ORDERED" $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n' $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        shell: pwsh\n'
mutate "$root/$ORDERED" $'        run: .github/scripts/release-push.sh no-credential\n' $'        shell: bash -e {0}\n        run: .github/scripts/release-push.sh no-credential\n'
run_check "$root"
check "exits 0: the step's bash wins over the job's pwsh" "$(is "$status" 0)"

echo "case: npm publish with a .tgz behind a flag in a credentialed job"
root=$(fixture npm-publish-tgz-behind-flag)
add_publish_step "$root" $'      - name: Publish under a tag\n        run: npm publish --tag x.tgz\n      - name: Publish with an otp\n        run: npm publish --otp 1.tgz\n      - name: Publish under a one-word tag\n        run: npm publish --tag=x.tgz\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
for step in 'Publish under a tag' 'Publish with an otp' 'Publish under a one-word tag'; do
  check "names '$step' as a publish without a tarball right after it" \
    "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step '$step' runs 'npm publish' without a tarball right after it (the tarball must be the word after \`publish\`; a directory publish runs the package's prepack)")"
done
check "does not name the publish of the handed tarball, right after publish" "$(is "$(contains "$out" "step 'Publish to npm'")" false)"

echo "case: docker's global options before its subcommand in a credentialed job"
root=$(fixture docker-global-options)
add_publish_step "$root" $'      - name: Global config\n        run: docker --config /tmp/c run alpine\n      - name: Global host\n        run: docker -H tcp://x:2375 run alpine\n      - name: Global log level\n        run: docker --log-level debug container run alpine\n      - name: Global one-word and boolean\n        run: |\n          docker --config=/tmp/c run alpine\n          docker -D build .\n      - name: Global config before imagetools\n        run: docker --config /tmp/c buildx imagetools create --tag x y\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names docker run behind --config" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Global config' runs 'docker run'")"
check "names docker run behind -H" "$(contains "$out" "step 'Global host' runs 'docker run'")"
check "names docker container run behind --log-level" "$(contains "$out" "step 'Global log level' runs 'docker container run'")"
check "names docker run behind --config=value and docker build behind -D" \
  "$(contains "$out" "step 'Global one-word and boolean' runs 'docker run', 'docker build'")"
check "does not name imagetools behind --config" "$(is "$(contains "$out" "step 'Global config before imagetools'")" false)"

echo "case: a backslash-continued command is one command, not one per line"
root=$(fixture backslash-continuation)
add_publish_step "$root" $'      - name: Hand over a long list\n        run: |\n          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" handed pi-envoy-v "$VERSION" tarball \\\n            scripts/not-a-command.tgz \\\n            out/not-a-command-either.tgz\n      - name: Install across lines\n        run: |\n          bun \\\n            install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "does not read a continued argument line as a command" "$(is "$(contains "$out" "step 'Hand over a long list'")" false)"
check "still names the command a continuation starts" "$(contains "$out" "step 'Install across lines' runs 'bun'")"

echo "case: a backslash ending a comment, or an escaped backslash, continues nothing"
root=$(fixture comment-backslash)
add_publish_step "$root" $'      - name: Install behind a comment\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: |\n          # keep the toolchain pinned \\\n          bun install --frozen-lockfile\n          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"\n      - name: Install behind an escaped backslash\n        run: |\n          printf \'x\' \\\\\n          bun install\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command under a comment's trailing backslash" "$(contains "$out" "step 'Install behind a comment' runs 'bun'")"
check "names the command under an escaped backslash" "$(contains "$out" "step 'Install behind an escaped backslash' runs 'bun'")"

echo "case: a comment after a separator, ending in a backslash, continues nothing"
root=$(fixture separator-comment)
add_publish_step "$root" $'      - name: Advance pin behind a comment\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: |\n          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG" ;# keep the toolchain pinned \\\n          bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command under the comment's trailing backslash" "$(contains "$out" "step 'Advance pin behind a comment' runs 'bun'")"

echo "case: a quote carries across newlines, so a # opening its second line is no comment"
root=$(fixture quoted-newline)
add_run_step "$root" 'Install after a quoted note' $'          notes=\'Release notes:\n          # keep the toolchain pinned\' ; bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command after the closing quote" "$(contains "$out" "step 'Install after a quoted note' runs 'bun'")"

echo "case: an escaped space before a #, or a continuation gluing a # to a word, makes no comment"
root=$(fixture escaped-hash)
add_run_step "$root" 'Escaped space' $'          echo a\\ #; bun install --frozen-lockfile\n'
add_run_step "$root" 'Glued hash' $'          echo a\\\n          #;bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command after an escaped space and a #" "$(contains "$out" "step 'Escaped space' runs 'bun'")"
check "names the command after a glued #" "$(contains "$out" "step 'Glued hash' runs 'bun'")"

echo "case: an odd run of backslashes before a newline continues the command"
root=$(fixture odd-backslashes)
add_run_step "$root" 'Three backslashes' $'          printf \'x\' \\\\\\\n            bun\n'
run_check "$root"
check "exits 0: the bun on the next line is printf's argument" "$(is "$status" 0)"

echo "case: a # inside a word, in \${#x} or in a string that resumes behind \$(…) is no comment"
root=$(fixture hash-in-word)
add_run_step "$root" 'Resumed string' $'          echo "$(date) # not a comment"; bun install --frozen-lockfile\n'
add_run_step "$root" 'Length expansion' $'          echo ${#x}; bun install --frozen-lockfile\n'
add_run_step "$root" 'Hash mid-word' $'          echo a#b; bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command after a string that resumes behind \$(…)" "$(contains "$out" "step 'Resumed string' runs 'bun'")"
check "names the command after \${#x}" "$(contains "$out" "step 'Length expansion' runs 'bun'")"
check "names the command after a#b" "$(contains "$out" "step 'Hash mid-word' runs 'bun'")"

echo "case: a command name or a separator inside a string is text"
root=$(fixture quoted-text)
add_run_step "$root" 'Quoted bun' $'          echo "bun install"\n'
add_run_step "$root" 'Quoted separator' $'          echo "a; bun install"\n'
run_check "$root"
check "exits 0: bun inside a string runs nothing" "$(is "$status" 0)"

echo "case: a command substitution, by \$(…) or backticks, is a command of its own"
root=$(fixture substitution)
add_run_step "$root" 'Dollar paren' $'          x=$(bun install)\n'
add_run_step "$root" 'Backticks' $'          y=`bun install`\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command inside \$(…)" "$(contains "$out" "step 'Dollar paren' runs 'bun'")"
check "names the command inside backticks" "$(contains "$out" "step 'Backticks' runs 'bun'")"

echo "case: a redirection's target is not a command; the same path in command position is"
root=$(fixture redirect-target)
add_run_step "$root" 'Write a file' $'          echo x > out/x.txt\n'
run_check "$root"
check "exits 0: out/x.txt behind > is a target" "$(is "$status" 0)"
root=$(fixture redirect-command)
add_run_step "$root" 'Run the file' $'          out/x.txt\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the path in command position" "$(contains "$out" "step 'Run the file' runs 'out/x.txt'")"

echo "case: changie in a credentialed job"
root=$(fixture publish-changie)
add_publish_step "$root" $'      - name: Check changie\n        run: changie --version\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the step and changie at the step's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - name: Check changie$'): job 'pi_envoy_publish' holds a credential, but step 'Check changie' runs 'changie'; dependency code runs only in a job that holds none$")"
check "and, the job now running dependency code, that it holds contents: write" \
  "$(contains "$out" "job 'pi_envoy_publish' runs dependency code (step 'Check changie' runs 'changie'), but holds 'contents: write'$")"

echo "case: changie in a build job"
root=$(fixture build-changie)
mutate "$root/$ORDERED" $'      - name: Render the changelog entries\n' $'      - name: Check changie\n        run: changie --version\n      - name: Render the changelog entries\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the release planner in a credentialed job"
root=$(fixture publish-plan-notes)
add_publish_step "$root" $'      - name: Render notes\n        run: |\n          "$GITHUB_WORKSPACE/.github/scripts/release-plan.sh" pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/n" -- packages/pi-envoy\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the step and the planner at the step's line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^      - name: Render notes$'): job 'pi_envoy_publish' holds a credential, but step 'Render notes' runs '.*release-plan.sh' (it runs changie); dependency code runs only in a job that holds none$")"

echo "case: the planner with no path, behind bash, in a credentialed job"
root=$(fixture publish-bare-plan)
add_publish_step "$root" $'      - name: Render notes\n        run: bash release-plan.sh pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/n"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the planner" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Render notes' runs 'release-plan.sh' (it runs changie);")"

echo "case: the planner alone makes a job a build job"
root=$(fixture plain-plan)
mutate "$root/$ORDERED" $'      - run: echo hello\n' $'      - run: .github/scripts/release-plan.sh pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/n"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the plain job running the planner must end in the tripwire" \
  "$(contains "$out" "job 'changes' runs dependency code (step 2 runs '.github/scripts/release-plan.sh' (it runs changie)), so its last step must be the tripwire 'run: .github/scripts/release-push.sh no-credential'$")"

echo "case: release-push.sh through ./ in a credentialed job is no longer the checkout's own"
# A bare or ./ path names whatever file a working-directory or a `cd` left there, so only the path
# behind $GITHUB_WORKSPACE is the checkout's release-push.sh.
root=$(fixture publish-push-pin-dot-slash)
mutate "$root/$ORDERED" $'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"\n' $'          ./.github/scripts/release-push.sh push-pin "$TAG"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the ./ path as dependency code in the credentialed job" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Advance pin' runs './.github/scripts/release-push.sh'")"
check "and refuses the deploy key in a step that no longer runs the checkout's push" \
  "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY")"

echo "case: the deploy key in a build job's render step"
root=$(fixture build-render-deploy-key)
mutate "$root/$ORDERED" $'        run: .github/scripts/release-plan.sh ' $'        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n        run: .github/scripts/release-plan.sh '
run_check "$root"
check "exits 1" "$(is "$status" 1)"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text, matched literally
check "names the key in a job that runs dependency code, at its line" \
  "$(contains "$out" "^::error::$ORDERED:$(line_of "$root/$ORDERED" '^          DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but its text names secrets.DEPLOY_KEY; a build job holds no secret but GITHUB_TOKEN$")"
check "names the key outside a step that pushes" \
  "$(contains "$out" ": job 'pi_envoy_build' names secrets.DEPLOY_KEY at step 'Render the changelog entries' env.DEPLOY_KEY; ")"

echo "case: the test image publisher takes only a successful manual build from this repository"
for missing in path conclusion head_repository head_branch event; do
  root=$(fixture "test-image-no-$missing")
  guard=$(grep -F "github.event.workflow_run.$missing" "$root/$LISTENER")
  if [[ $guard == *' &&' ]]; then
    mutate "$root/$LISTENER" "$guard"$'\n' ''
  else
    mutate "$root/$LISTENER" "$guard" '      true'
  fi
  run_check "$root"
  check "rejects a missing $missing guard" "$(is "$status" 1)"
  check "names the missing $missing guard" "$(contains "$out" "top-level condition lacks github.event.workflow_run.$missing")"
done
root=$(fixture test-image-alternative-event)
mutate "$root/$LISTENER" "github.event.workflow_run.event == 'workflow_dispatch'" "github.event.workflow_run.event == 'workflow_dispatch' || true"
run_check "$root"
check "rejects a top-level alternative" "$(contains "$out" 'must use a conjunction')"

root=$(fixture test-image-no-intent)
mutate "$root/$LISTENER" "needs.test_intent.outputs.selection == 'worker'" "true"
run_check "$root"
check "rejects publishing a successful measurement-only build" "$(is "$status" 1)"
root=$(fixture test-image-checkout)
mutate "$root/$LISTENER" $'      - name: Push the test image\n' $'      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          persist-credentials: false\n      - name: Push the test image\n'
run_check "$root"
check "rejects even a checkout with no stored credential" "$(is "$status" 1)"
check "names the checkout in the test image publisher" "$(contains "$out" "job 'publish_test_images' may not check out a tree")"

root=$(fixture test-image-release-scope)
mutate "$root/$LISTENER" $'      actions: read\n      packages: write\n    cache-mode: none\n    steps:\n      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          pattern: envoy-image-oci-*\n' \
  $'      actions: read\n      packages: write\n      contents: write\n    cache-mode: none\n    steps:\n      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          pattern: envoy-image-oci-*\n'
run_check "$root"
check "rejects Git release permission in the test image publisher" "$(is "$status" 1)"
check "names the excess scope" "$(contains "$out" "job 'publish_test_images' must hold registry write and artifact read only")"

root=$(fixture test-image-calls-signer)
mutate "$root/$ORDERED" $'  envoy_publish:\n    if: github.event_name == \'push\' && inputs.family == \'listener\'\n' \
  $'  envoy_publish:\n    if: github.event_name == \'push\' && inputs.family == \'listener\' || github.event_name == \'workflow_dispatch\'\n'
run_check "$root"
check "rejects branch dispatch calling production publication" "$(is "$status" 1)"
check "names the unguarded signer call" "$(contains "$out" "job 'envoy_publish' must use a conjunction for its event condition")"

for family in worker listener infra; do
  root=$(fixture "signer-no-family-$family")
  mutate "$root/$ORDERED" " && inputs.family == '$family'" ''
  run_check "$root"
  check "rejects a $family signer without a family gate" "$(is "$status" 1)"
  check "names the missing $family gate" "$(contains "$out" "top-level condition lacks inputs.family == '$family'")"
done

summary "check-release-credentials.sh"
