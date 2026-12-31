#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-release-credentials.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

# With an argument n/K the script still writes every fixture and makes every
# change of the cases below, but runs check-release-credentials.sh only for
# every K-th check run, starting at run n, and makes only the checks that
# follow those runs. Each check is made in exactly one of the K parts; with no
# argument, one part makes them all. Each check run starts Python, loads PyYAML
# and parses every workflow (about 0.1 s), and the cases make hundreds of them
# one after another, so one part that runs them all reads 35-136 s.
part=${1:-1/1}
if ! [[ $part =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
  echo "usage: $0 [n/K], with 1 <= n <= K" >&2
  exit 2
fi
part_n=${BASH_REMATCH[1]} part_k=${BASH_REMATCH[2]}
check_runs=0
part_runs=0
# A check made before the first check run belongs to part 1.
part_owns_run=$((part_n == 1))

eval "lib_$(declare -f check)"
check() {
  if ((part_owns_run)); then lib_check "$@"; fi
}

# contains and line_of feed only check's arguments, so after a run this part
# does not make they answer at once and start no grep: that check is not made.
eval "lib_$(declare -f contains)"
contains() {
  if ((part_owns_run)); then lib_contains "$@"; else echo false; fi
}

# Every fixture is a copy of the green tree, which is written once before the
# first case.
green="$work/.green"

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  cp -a "$green" "$root"
  echo "$root"
}

run_check() {
  local root=$1
  check_runs=$((check_runs + 1))
  if (((check_runs - 1) % part_k != part_n - 1)); then
    part_owns_run=0 out='' status=0
    return 0
  fi
  part_owns_run=1 part_runs=$((part_runs + 1))
  set +e
  out=$(cd "$root" && "./.github/scripts/check-release-credentials.sh" 2>&1 | tr -d '\000')
  status=$?
  set -e
}

# Replaces the one occurrence of $2 in file $1 with $3; with a fourth argument
# n, replaces the n-th occurrence instead, where an occurrence may overlap the
# one before it. Bash string operations, not a program per call: the cases
# make about 260 changes.
mutate() {
  # Byte strings, not characters: about twice as fast, and the same offsets for
  # every operation below.
  local LC_ALL=C
  local path=$1 old=$2 new=$3 nth=${4:-0} text rest count start=-1 i
  # read answers 0 only when it stops at a NUL byte. A bash string holds no NUL,
  # so such a file is refused rather than written back cut short.
  if IFS= read -r -d '' text <"$path"; then
    echo "$path: mutate changes no file that holds a NUL byte" >&2
    return 1
  fi
  if [ -z "$old" ]; then
    echo "$path: mutate needs a text to replace" >&2
    return 1
  fi
  rest=${text//"$old"/}
  count=$(((${#text} - ${#rest}) / ${#old}))
  if ((nth == 0 && count != 1)); then
    printf '%s: expected exactly one occurrence of %q, found %d\n' "$path" "$old" "$count" >&2
    return 1
  fi
  if ((nth > count)); then
    printf '%s: expected at least %d occurrence(s) of %q, found %d\n' "$path" "$nth" "$old" "$count" >&2
    return 1
  fi
  for ((i = 0; i < (nth > 1 ? nth : 1); i++)); do
    rest=${text:start+1}
    rest=${rest%%"$old"*}
    start=$((start + 1 + ${#rest}))
  done
  printf '%s' "${text:0:start}$new${text:start+${#old}}" >"$path"
}

line_of() {
  if ((part_owns_run)); then grep -n -m1 -- "$2" "$1" | cut -d: -f1; else echo 0; fi
}

SHA=3d3c42e5aac5ba805825da76410c181273ba90b1
RELEASE=.github/workflows/release.yaml
WORKER=.github/workflows/worker-image.yaml
LISTENER=.github/workflows/release-envoy-listener.yaml
INFRA=.github/workflows/release-envoy-infra.yaml
PROVIDER=.github/workflows/aws-provider.yaml
BACKFILL=.github/workflows/dispatch-grant-backfill.yaml

write_green() {
  local dir=$1
  cat > "$dir/release.yaml" <<'YAML'
name: Release Packages
on:
  push:
    branches: [main]
  workflow_dispatch:
    inputs:
      source_commit:
        required: true
        type: string
concurrency:
  group: >-
    release-packages-${{ github.event_name == 'push' && ((endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent"')) || endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent\n"')) || endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent\r"')) || endsWith(github.event.head_commit.message, fromJSON('"\nRelease-Lane: urgent\r\n"'))) && 'main-urgent' || 'main') || github.run_id }}
  cancel-in-progress: false
permissions: {}
jobs:
  pi_envoy_build:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.pi_envoy_state == 'reserved'
    needs: plan_and_reserve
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
  publish:
    needs: [plan_and_reserve, legion_build, pi_envoy_build, pi_legion_build, pi_dispatch_build, claude_envoy_build, codex_envoy_build, pi_cipher_build, claude_code_cipher_build, codex_cipher_build, claude_code_dispatch_build, codex_dispatch_build, worker_image, pi_legion_publish]
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.pi_legion_publish.result == 'success'
    uses: ./.github/workflows/worker-image.yaml
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
    secrets:
      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}
    with:
      builds: ${{ toJSON(needs) }}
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
    needs: [plan_and_reserve, envoy_image_build, merge_window_docker, intake_receiver_docker, envoy_archive_build]
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.envoy_image_build.result == 'success' && needs.merge_window_docker.result == 'success' && needs.intake_receiver_docker.result == 'success'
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
    needs: [plan_and_reserve, infra_check, infra_build, nats_hub_build, postgres_fixture_build]
    if: always() && !cancelled() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success'
    uses: ./.github/workflows/release-envoy-infra.yaml
    with:
      postgres_digest: ${{ needs.postgres_fixture_build.result == 'success' && needs.postgres_fixture_build.outputs.digest || '' }}
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
  worker_image_test:
    if: github.event_name == 'workflow_dispatch'
    needs: image_source
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    env:
      RELEASE_SHA: ${{ needs.image_source.outputs.commit }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - uses: docker/build-push-action@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          outputs: type=oci,dest=worker.oci.tar
      - run: .github/scripts/release-push.sh no-credential
  plan_and_reserve:
    if: github.event_name == 'push' && github.ref == 'refs/heads/main'
    uses: ./.github/workflows/dispatch-grant-backfill.yaml
    concurrency:
      group: release-production
      cancel-in-progress: false
      queue: max
    permissions:
      contents: write
    cache-mode: write
  legion_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.legion_state == 'reserved' && fromJSON(needs.plan_and_reserve.outputs.plan).legion_embed_ready
    runs-on: ubuntu-24.04
    permissions: &read_only
      contents: read
    steps: &plain_build
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - run: echo build
      - run: .github/scripts/release-push.sh no-credential
  pi_legion_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.pi_legion_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  pi_dispatch_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.pi_dispatch_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  claude_envoy_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.claude_envoy_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  codex_envoy_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.codex_envoy_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  pi_cipher_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.pi_cipher_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  claude_code_cipher_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.claude_code_cipher_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  codex_cipher_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.codex_cipher_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  claude_code_dispatch_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.claude_code_dispatch_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  codex_dispatch_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.codex_dispatch_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  worker_image:
    needs: [plan_and_reserve, image_source]
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.image_source.result == 'success'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  envoy_image_build:
    needs: [plan_and_reserve, image_source]
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.image_source.result == 'success'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  merge_window_docker:
    needs: [plan_and_reserve, image_source]
    if: always() && ((github.event_name == 'push' && needs.plan_and_reserve.result == 'success') || github.event_name == 'workflow_dispatch') && needs.image_source.result == 'success'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  intake_receiver_docker:
    needs: [plan_and_reserve, image_source]
    if: always() && ((github.event_name == 'push' && needs.plan_and_reserve.result == 'success') || github.event_name == 'workflow_dispatch') && needs.image_source.result == 'success'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  envoy_archive_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.legion_envoy_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  infra_check:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.envoy_infra_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  infra_build:
    needs: plan_and_reserve
    if: always() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.plan_and_reserve.outputs.envoy_infra_state == 'reserved'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  nats_hub_build:
    needs: [plan_and_reserve, image_source]
    if: always() && ((github.event_name == 'push' && needs.plan_and_reserve.result == 'success') || github.event_name == 'workflow_dispatch') && needs.image_source.result == 'success'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  postgres_fixture_build:
    needs: [plan_and_reserve, image_source]
    if: always() && !cancelled() && github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.image_source.result == 'success'
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  loadtest_image_build:
    if: github.event_name == 'workflow_dispatch'
    needs: image_source
    runs-on: ubuntu-24.04
    permissions: *read_only
    steps: *plain_build
  envoy_image_test:
    if: github.event_name == 'workflow_dispatch'
    needs: image_source
    runs-on: ubuntu-24.04
    permissions: *read_only
    env: &selected_image_source
      RELEASE_SHA: ${{ needs.image_source.outputs.commit }}
    steps: *plain_build
  postgres_fixture_test:
    if: github.event_name == 'workflow_dispatch'
    needs: image_source
    runs-on: ubuntu-24.04
    permissions: *read_only
    env: *selected_image_source
    steps: *plain_build
  image_source:
    runs-on: ubuntu-24.04
    permissions: {}
    outputs:
      commit: ${{ steps.source.outputs.commit }}
    steps:
      - id: source
        env:
          SOURCE_COMMIT: ${{ inputs.source_commit }}
        run: printf 'commit=%s\n' "$SOURCE_COMMIT" >> "$GITHUB_OUTPUT"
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
    branches: [main]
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
  publish:
    needs: [docker_push, publish_indexes]
    if: always() && github.event_name == 'push' && needs.docker_push.result == 'success' && needs.publish_indexes.result == 'success' && needs.publish_indexes.outputs.digest != ''
    runs-on: ubuntu-24.04
    concurrency: {group: release-publish-listener, cancel-in-progress: false, queue: max}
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
      - id: source
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" legion-envoy-v --tag "legion-envoy-v$VERSION" >> "$GITHUB_OUTPUT"
      - uses: docker/login-action@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - name: Advance latest image
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'
        run: docker buildx imagetools create --tag x y
      - name: Advance pin
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'
        env:
          TAG: legion-envoy-v1.0.0
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"
  publish_indexes:
    needs: docker_push
    if: always() && github.event_name == 'push' && needs.docker_push.result == 'success'
    runs-on: ubuntu-24.04
    environment: {name: release, deployment: false}
    permissions:
      contents: read
      packages: write
      attestations: write
      id-token: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - id: source
        if: inputs.version != ''
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" legion-envoy-v --tag "legion-envoy-v$VERSION" >> "$GITHUB_OUTPUT"
      - name: Publish the commit index
        if: inputs.version == '' || (steps.source.outcome == 'success' && steps.source.outputs.current == 'true')
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-index.sh" "$IMAGE" amd64.oci.tar arm64.oci.tar >> "$GITHUB_OUTPUT"'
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
    concurrency: {group: release-publish-infra, cancel-in-progress: false, queue: max}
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
      - id: source
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" envoy-infra-v --tag "envoy-infra-v$VERSION" >> "$GITHUB_OUTPUT"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" envoy-infra-aws-v --tag "envoy-infra-aws-v$AWS_VERSION" >> "$GITHUB_OUTPUT"
      - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          name: envoy-infra-assets
          path: assets
      - name: Advance pin
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'
        env:
          TAG: envoy-infra-v1.0.0
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"
      - uses: actions/attest-build-provenance@3d3c42e5aac5ba805825da76410c181273ba90b1
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'
        with:
          subject-path: assets/*.tar.gz
      - name: Create GitHub release
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" release "$TAG" "envoy-infra v1" assets/*.tar.gz
  publish_postgres:
    if: github.event_name == 'push' && github.ref == 'refs/heads/main' && inputs.postgres_digest != ''
    runs-on: ubuntu-24.04
    environment: {name: release, deployment: false}
    cache-mode: none
    permissions:
      contents: read
      packages: write
      attestations: write
      id-token: write
    env:
      POSTGRES_IMAGE: ghcr.io/cybermonklabs/legion/ci
      POSTGRES_DIGEST: ${{ inputs.postgres_digest }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - id: postgres
        if: inputs.postgres_digest != ''
        run: test "$GITHUB_EVENT_NAME" = push
      - name: Push the PostgreSQL fixture image
        if: inputs.postgres_digest != '' && steps.postgres.outcome == 'success' && steps.postgres.outputs.held != 'true'
        run: skopeo copy --all --preserve-digests "$archive" "docker://$POSTGRES_IMAGE:postgres-fixture-sha-$GITHUB_SHA"
      - name: Attest the PostgreSQL fixture
        uses: actions/attest-build-provenance@3d3c42e5aac5ba805825da76410c181273ba90b1
        if: inputs.postgres_digest != '' && steps.postgres.outcome == 'success' && steps.postgres.outputs.signed != 'true'
        with:
          subject-name: ${{ env.POSTGRES_IMAGE }}
          subject-digest: ${{ inputs.postgres_digest }}
YAML
  cat > "$dir/worker-image.yaml" <<'YAML'
name: Sign the worker release
on:
  workflow_call:
    secrets:
      PRIVATE_NAME_TERMS:
        required: true
jobs:
  publish:
    runs-on: ubuntu-24.04
    concurrency: {group: release-publish-worker, cancel-in-progress: false, queue: max}
    permissions:
      contents: write
      attestations: write
      id-token: write
    cache-mode: none
    env:
      PLAN: ${{ fromJSON(inputs.builds).plan_and_reserve.outputs.plan }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - id: source
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" pi-envoy-v --tag "pi-envoy-v$PI_ENVOY"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" pi-legion-v --tag "pi-legion-v$PI_LEGION"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" pi-dispatch-v --tag "pi-dispatch-v$PI_DISPATCH"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" claude-envoy-v --tag "claude-envoy-v$CLAUDE"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" codex-envoy-v --tag "codex-envoy-v$CODEX"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" pi-cipher-v --tag "pi-cipher-v$PI_CIPHER"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" claude-code-cipher-v --tag "claude-code-cipher-v$CLAUDE_CODE_CIPHER"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" codex-cipher-v --tag "codex-cipher-v$CODEX_CIPHER"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" claude-code-dispatch-v --tag "claude-code-dispatch-v$CLAUDE_CODE_DISPATCH"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" codex-dispatch-v --tag "codex-dispatch-v$CODEX_DISPATCH"
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" legion-v --tag "legion-v$LEGION"
          printf 'current=true\npi_envoy=true\npi_legion=true\npi_dispatch=true\nclaude=true\ncodex=true\npi_cipher=true\nclaude_code_cipher=true\ncodex_cipher=true\nclaude_code_dispatch=true\ncodex_dispatch=true\n' >> "$GITHUB_OUTPUT"
      - name: Publish Pi Envoy
        if: steps.source.outcome == 'success' && steps.source.outputs.pi_envoy == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/pi-envoy "$PI_ENVOY" package.tgz'
      - name: Publish Pi Legion
        if: steps.source.outcome == 'success' && steps.source.outputs.pi_legion == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/pi-legion "$PI_LEGION" package.tgz'
      - name: Publish Claude Envoy
        if: steps.source.outcome == 'success' && steps.source.outputs.claude == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/claude-envoy "$CLAUDE" package.tgz'
      - name: Publish Codex Envoy
        if: steps.source.outcome == 'success' && steps.source.outputs.codex == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/codex-envoy "$CODEX" package.tgz'
      - name: Publish Pi Cipher
        if: steps.source.outcome == 'success' && steps.source.outputs.pi_cipher == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/pi-cipher "$PI_CIPHER" package.tgz'
      - name: Publish Claude Code Cipher
        if: steps.source.outcome == 'success' && steps.source.outputs.claude_code_cipher == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/claude-code-cipher "$CLAUDE_CODE_CIPHER" package.tgz'
      - name: Publish Codex Cipher
        if: steps.source.outcome == 'success' && steps.source.outputs.codex_cipher == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/codex-cipher "$CODEX_CIPHER" package.tgz'
      - name: Publish Claude Code Dispatch
        if: steps.source.outcome == 'success' && steps.source.outputs.claude_code_dispatch == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/claude-code-dispatch "$CLAUDE_CODE_DISPATCH" package.tgz'
      - name: Publish Codex Dispatch
        if: steps.source.outcome == 'success' && steps.source.outputs.codex_dispatch == 'true'
        run: '"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/codex-dispatch "$CODEX_DISPATCH" package.tgz'
      - uses: actions/attest-build-provenance@3d3c42e5aac5ba805825da76410c181273ba90b1
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'
        with:
          subject-name: ghcr.io/example/worker
          subject-digest: sha256:1111111111111111111111111111111111111111111111111111111111111111
  publish_worker:
    needs: publish
    if: ${{ !cancelled() && needs.publish.outputs.worker == 'true' }}
    concurrency: {group: release-publish-legion, cancel-in-progress: false, queue: max}
    runs-on: ubuntu-24.04
    environment: {name: release, deployment: false}
    permissions:
      contents: write
      packages: write
      attestations: write
      id-token: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - id: source
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" legion-v --tag "legion-v$LEGION"
          printf 'current=true\n' >> "$GITHUB_OUTPUT"
      - name: Push the worker commit tag
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'
        run: skopeo copy --all --preserve-digests oci:worker "docker://$WORKER_IMAGE:sha-${GITHUB_SHA::12}"
      - id: legion_source
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-current-source.sh" legion-v --tag "legion-v$LEGION"
          printf 'current=true\n' >> "$GITHUB_OUTPUT"
      - name: Publish Legion
        if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true' && steps.legion_source.outputs.current == 'true'
        run: gh release create "legion-v$LEGION"
YAML
  cat > "$dir/dispatch-grant-backfill.yaml" <<'YAML'
name: Backfill the Dispatch grant
on:
  workflow_call:
    outputs:
      plan:
        value: ${{ jobs.reserve_releases.outputs.plan }}
  workflow_dispatch:
    inputs:
      first:
        type: string
        required: true
      request_id:
        type: string
        required: false
        default: ""
concurrency:
  group: ${{ github.event_name == 'workflow_dispatch' && 'dispatch-grant-backfill' || format('dispatch-grant-backfill-release-{0}', github.run_id) }}
  cancel-in-progress: false
permissions: {}
jobs:
  ref:
    if: github.event_name == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    permissions: {}
    outputs:
      main: ${{ steps.ref.outputs.main }}
    steps:
      - id: ref
        run: echo "main=true" >> "$GITHUB_OUTPUT"
  render:
    needs: ref
    if: always() && !cancelled() && github.event_name == 'workflow_dispatch' && needs.ref.result == 'success' && needs.ref.outputs.main == 'true'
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
    needs: [ref, render]
    if: always() && github.event_name == 'workflow_dispatch' && needs.ref.result == 'success' && needs.ref.outputs.main == 'true' && needs.render.result == 'success' && needs.render.outputs.count != '0'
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
  plan_releases:
    if: github.event_name == 'push' && github.ref == 'refs/heads/main'
    cache-mode: read
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - run: .github/scripts/release-plan.sh pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/notes"
      - run: .github/scripts/release-push.sh no-credential
  reserve_releases:
    needs: plan_releases
    if: always() && !cancelled() && needs.plan_releases.result == 'success'
    permissions:
      contents: write
    cache-mode: none
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
          sparse-checkout: .github
      - name: Reserve the tag
        run: |
          reservation=$("$GITHUB_WORKSPACE/.github/scripts/release-create.sh" --reserve "$TAG")
          [ "$reservation" = state=reserved ]
YAML
  cat >> "$dir/release-envoy-listener.yaml" <<'YAML'
  publish_test_images:
    if: >-
      github.event_name == 'workflow_run' &&
      github.event.workflow_run.path == '.github/workflows/release.yaml' &&
      github.event.workflow_run.conclusion == 'success' &&
      github.event.workflow_run.head_repository.full_name == github.repository &&
      github.event.workflow_run.head_branch == 'main' &&
      github.event.workflow_run.event == 'workflow_dispatch'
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
  sign_test_images:
    needs: publish_test_images
    if: >-
      always() && needs.publish_test_images.result == 'success' &&
      github.event_name == 'workflow_run' && github.event.workflow_run.path == '.github/workflows/release.yaml' &&
      github.event.workflow_run.conclusion == 'success' && github.event.workflow_run.head_repository.full_name == github.repository &&
      github.event.workflow_run.head_branch == 'main' && github.event.workflow_run.event == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    permissions:
      attestations: write
      id-token: write
    cache-mode: none
    steps:
      - uses: actions/attest@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          predicate-type: https://github.com/${{ github.repository }}/test-image/v1
YAML
  cat > "$dir/aws-provider.yaml" <<'YAML'
name: AWS provider
on:
  push:
    branches: [main]
    paths:
      - packages/envoy/infra/aws-provider/**
permissions: {}
concurrency:
  group: aws-provider-release
  cancel-in-progress: false
jobs:
  targets:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - run: .github/scripts/release-push.sh aws-provider-decision envoy-infra-aws-v1.2.3-infra8591.1 "$IDENTITY" build.json source.tar.gz >> "$GITHUB_OUTPUT"
      - run: .github/scripts/release-push.sh no-credential
  reserve:
    needs: targets
    if: needs.targets.outputs.action == 'build'
    runs-on: ubuntu-24.04
    permissions:
      contents: write
    cache-mode: none
    concurrency: {group: release-production, cancel-in-progress: false, queue: max}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
          sparse-checkout: .github
      - name: Reserve the tag
        env:
          GH_TOKEN: ${{ github.token }}
          TAG: envoy-infra-aws-v1.2.3-infra8591.1
        run: |
          reservation=$("$GITHUB_WORKSPACE/.github/scripts/release-create.sh" --reserve "$TAG")
          [ "$reservation" = state=reserved ]
  prepare:
    needs: [targets, reserve]
    if: >-
      always() && !cancelled() && needs.targets.result == 'success' &&
      ((needs.targets.outputs.action == 'build' && needs.reserve.result == 'success') ||
      (needs.targets.outputs.action == 'finish' && needs.reserve.result == 'skipped'))
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
      - uses: actions/setup-go@3d3c42e5aac5ba805825da76410c181273ba90b1
      - run: packages/envoy/infra/aws-provider/build.sh prepare --work-dir work --output-dir source
      - run: .github/scripts/release-push.sh no-credential
  publish:
    needs: [targets, prepare]
    if: always() && !cancelled() && needs.targets.result == 'success' && needs.prepare.result == 'success'
    uses: ./.github/workflows/release-envoy-infra.yaml
    permissions:
      contents: write
      packages: write
      attestations: write
      id-token: write
YAML
}

add_publish_step() {
  mutate "$1/$RELEASE" $'      - name: Publish to npm\n' "$2"$'      - name: Publish to npm\n' 1
}

add_run_step() {
  add_publish_step "$1" "      - name: $2"$'\n        run: |\n'"$3"
}

mkdir -p "$green/.github/scripts" "$green/.github/workflows"
ln -s "$check_script" "$green/.github/scripts/check-release-credentials.sh"
ln -s "$script_dir/shell_commands.py" "$green/.github/scripts/shell_commands.py"
ln -s "$script_dir/workflow_conditions.py" "$green/.github/scripts/workflow_conditions.py"
write_green "$green/.github/workflows"
printf 'jobs: {}\n' > "$green/.github/workflows/dispatch-ci-inputs.yaml"

echo "case: production, test image and backfill jobs hold their credential boundaries"
root=$(fixture green)
run_check "$root"
if [ "$status" -ne 0 ]; then printf '%s\n' "$out"; fi
check "exits 0" "$(is "$status" 0)"

refuses() {
  root=$(fixture "$2-${1##*/}")
  mutate "$root/$1" "$3" "$4" "${6:-0}"
  run_check "$root"
  check "$2 in $1: exits 1" "$(is "$status" 1)"
  check "$2 in $1: names the problem" "$(contains "$out" "^::error::$1:[0-9]*: $5")"
}
reserve_line=$'          reservation=$("$GITHUB_WORKSPACE/.github/scripts/release-create.sh" --reserve "$TAG")\n'
for row in "$BACKFILL reserve_releases" "$PROVIDER reserve"; do
  read -r workflow job <<< "$row"
  refuses "$workflow" reservation-go "$reserve_line" "$reserve_line"$'          go version\n' \
    "job '$job' holds a credential, but step 'Reserve the tag' runs 'go'; dependency code"
  refuses "$workflow" reservation-bare-path $'"$GITHUB_WORKSPACE/.github/scripts/release-create.sh"' .github/scripts/release-create.sh \
    "job '$job' holds a credential, but step 'Reserve the tag' runs '.github/scripts/release-create.sh'"
done

refuses "$PROVIDER" provider-dispatch $'on:\n' $'on:\n  workflow_dispatch:\n' \
  "producer may only declare these triggers: push$"
refuses "$PROVIDER" provider-other-branch $'    branches: [main]\n' $'    branches: [main, next]\n' \
  "the provider must start with a native push filter for main and its own paths"

echo "case: the provider's build jobs hold no credential and end in the tripwire"
provider_tripwire=$'      - run: .github/scripts/release-push.sh no-credential\n'
provider_go=$'      - uses: actions/setup-go@'"$SHA"$'\n'
refuses "$PROVIDER" provider-build-write $'      contents: read\n' $'      contents: write\n' \
  "job 'prepare' runs dependency code (.*), but holds 'contents: write'" 2
refuses "$PROVIDER" provider-build-secret "$provider_go" "$provider_go"$'        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n' \
  "job 'prepare' runs dependency code (.*), but its text names secrets.DEPLOY_KEY"
refuses "$PROVIDER" provider-no-tripwire "$provider_tripwire" '' \
  "job 'prepare' runs dependency code (.*), so its last step must be the tripwire" 2
refuses "$PROVIDER" provider-tripwire-if "$provider_tripwire" $'      - if: always()\n        run: .github/scripts/release-push.sh no-credential\n' \
  "job 'targets' runs dependency code (.*), so its tripwire step must carry no 'if:'" 1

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
mutate "$root/$BACKFILL" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: write\n' 1
run_check "$root"
check "a render job holding contents: write: exits 1" "$(is "$status" 1)"
check "names the job and the scope at its permissions" \
  "$(contains "$out" "^::error::$BACKFILL:$(line_of "$root/$BACKFILL" '^    permissions:$'): job 'render' runs dependency code (step .*), but holds 'contents: write'")"

echo "case: the notes names job runs bun beside the term list"
root=$(fixture names-job-bun)
mutate "$root/$RELEASE" $'      - name: Check the entries name nothing private\n' $'      - run: bun install --frozen-lockfile\n      - name: Check the entries name nothing private\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job's secret, beside the dependency code" \
  "$(contains "$out" "^::error::$RELEASE:[0-9]*: job 'notes_names' runs dependency code (step 3 runs 'bun'), but its text names secrets.PRIVATE_NAME_TERMS")"
check "and the missing tripwire" \
  "$(contains "$out" "^::error::$RELEASE:[0-9]*: job 'notes_names' runs dependency code (step 3 runs 'bun'), so its last step must be the tripwire")"

echo "case: the notes names job's checkout keeps its credential"
root=$(fixture names-job-persist)
mutate "$root/$RELEASE" $'          sparse-checkout: .github\n          persist-credentials: false\n' $'          sparse-checkout: .github\n          persist-credentials: true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the checkout" "$(contains "$out" "^::error::$RELEASE:[0-9]*: .*persist-credentials")"

echo "case: a names job uses only the allow-listed actions, through its local composite actions too"
third_party=$'      - uses: some-org/any-js-action@3d3c42e5aac5ba805825da76410c181273ba90b1\n'
root=$(fixture names-third-party)
mutate "$root/$RELEASE" $'      - name: Check the entries name nothing private\n' "$third_party"$'      - name: Check the entries name nothing private\n'
run_check "$root"
check "a third-party action beside the term list: exits 1" "$(is "$status" 1)"
check "names the job and the action" \
  "$(contains "$out" "^::error::$RELEASE:[0-9]*: job 'notes_names' holds the deployment's term list (secrets.PRIVATE_NAME_TERMS), but step 'some-org/any-js-action@[0-9a-f]*' uses 'some-org/any-js-action@[0-9a-f]*' which is not on the checker's allow-list")"
root=$(fixture names-composite-third-party)
mkdir -p "$root/.github/actions/wrap"
printf 'name: wrap\nruns:\n  using: composite\n  steps:\n    - uses: some-org/any-js-action@3d3c42e5aac5ba805825da76410c181273ba90b1\n' \
  > "$root/.github/actions/wrap/action.yml"
mutate "$root/$RELEASE" $'      - name: Check the entries name nothing private\n' $'      - uses: ./.github/actions/wrap\n      - name: Check the entries name nothing private\n'
run_check "$root"
check "a local composite action that brings one in: exits 1" "$(is "$status" 1)"
check "names the action it brings in" \
  "$(contains "$out" "uses './.github/actions/wrap', which brings in 'some-org/any-js-action@[0-9a-f]*', which is not on the checker's allow-list")"
root=$(fixture names-composite-allowed)
mkdir -p "$root/.github/actions/wrap"
printf 'name: wrap\nruns:\n  using: composite\n  steps:\n    - uses: actions/download-artifact@3d3c42e5aac5ba805825da76410c181273ba90b1\n' \
  > "$root/.github/actions/wrap/action.yml"
mutate "$root/$RELEASE" $'      - name: Check the entries name nothing private\n' $'      - uses: ./.github/actions/wrap\n      - name: Check the entries name nothing private\n'
run_check "$root"
check "a local composite action that uses only allow-listed actions passes" "$(is "$status" 0)"

echo "case: a step that starts publishing a build's output waits for the names job that checks it"
gated_fixture() {
  local dir
  dir=$(fixture "$1")
  mutate "$dir/$RELEASE" $'  notes_names:\n    runs-on:' $'  notes_names:\n    needs: pi_envoy_build\n    runs-on:'
  mutate "$dir/$RELEASE" $'  pi_envoy_publish:\n    needs: pi_envoy_build\n' $'  pi_envoy_publish:\n    needs: [pi_envoy_build, notes_names]\n'
  echo "$dir"
}
root=$(gated_fixture names-gate-missing)
add_publish_step "$root" $'      - name: Download the tarball\n        if: needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n        run: echo download\n'
run_check "$root"
check "a step that tests the build's result and not the names job's: exits 1" "$(is "$status" 1)"
check "names the job, the step and the names job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" "^        if: needs.pi_envoy_build.result == 'success' && needs.pi_envoy_build.outputs"): job 'pi_envoy_publish' step 'Download the tarball' tests needs.pi_envoy_build.result == 'success' but not needs.notes_names.result == 'success'")"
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
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Install the publish dependencies$'): job 'pi_envoy_publish' holds a credential, but step 'Install the publish dependencies' runs 'bun'")"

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
mutate "$root/$RELEASE" $'    cache-mode: none\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^  pi_envoy_publish:$'): job 'pi_envoy_publish' holds a credential, so it must set 'cache-mode: none'")"

echo "case: a credentialed job with cache-mode: read"
root=$(fixture cache-mode-read)
mutate "$root/$RELEASE" $'    cache-mode: none\n' $'    cache-mode: read\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the value" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, so it must set 'cache-mode: none' to restore no cache (found \"read\")")"

echo "case: a checkout without persist-credentials"
root=$(fixture checkout-no-persist)
mutate "$root/$RELEASE" $'          persist-credentials: false\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - uses: actions/checkout@'): job 'pi_envoy_build' step 'actions/checkout@$SHA' must set 'persist-credentials: false', the boolean, so no token is left in the checkout (it is not set)")"

echo "case: a checkout with the string \"false\""
root=$(fixture checkout-persist-string)
mutate "$root/$RELEASE" $'          persist-credentials: false\n' $'          persist-credentials: "false"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the string at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" 'persist-credentials: "false"'): job 'pi_envoy_build' step 'actions/checkout@$SHA' must set 'persist-credentials: false', the boolean.*(found \"false\", a string)")"

echo "case: a checkout with persist-credentials: true"
root=$(fixture checkout-persist-true)
mutate "$root/$RELEASE" $'          persist-credentials: false\n' $'          persist-credentials: true\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the value" "$(contains "$out" "must set 'persist-credentials: false', the boolean.*(found true)")"

# shellcheck disable=SC2016 # the step's own shell expands $GITHUB_WORKSPACE, not this one
for cmd in '$GITHUB_WORKSPACE/.github/scripts/release-push.sh' './release-push.sh' 'release-push.sh'; do
  echo "case: a step runs $cmd before its job's checkout"
  root=$(fixture "release-push-before-checkout-$(printf %s "$cmd" | tr -c '[:alnum:]' -)")
  mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA"$'\n' $'      - name: Read the tag\n        run: '"$cmd"$' tagged pi-envoy-v\n'"      - uses: actions/checkout@$SHA"$'\n' 2
  run_check "$root"
  check "exits 1" "$(is "$status" 1)"
  check "names the job and the step at its line" \
    "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Read the tag$'): job 'pi_envoy_publish' step 'Read the tag' runs .github/scripts/release-push.sh, but no actions/checkout before it puts the script in the workspace, so the step would exit 127 and the job would carry on\$")"
  check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"
done

echo "case: the same step after its job's checkout"
root=$(fixture release-push-after-checkout)
add_publish_step "$root" $'      - name: Read the tag\n        run: $GITHUB_WORKSPACE/.github/scripts/release-push.sh tagged pi-envoy-v\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: two steps run release-push.sh before their job's checkout"
root=$(fixture two-release-push-before-checkout)
mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA"$'\n' $'      - name: Read the tag\n        run: ./release-push.sh tagged pi-envoy-v\n      - name: Read the other tag\n        run: release-push.sh tagged pi-legion-v\n'"      - uses: actions/checkout@$SHA"$'\n' 2
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the first step at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Read the tag$'): job 'pi_envoy_publish' step 'Read the tag' runs .github/scripts/release-push.sh, but no actions/checkout")"
check "names the second step at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Read the other tag$'): job 'pi_envoy_publish' step 'Read the other tag' runs .github/scripts/release-push.sh, but no actions/checkout")"
check "reports both" "$(contains "$out" '^2 release credential problem(s)$')"

echo "case: the deploy key as a checkout's ssh-key"
root=$(fixture ssh-key)
mutate "$root/$RELEASE" $'          persist-credentials: false\n' $'          persist-credentials: false\n          ssh-key: ${{ secrets.DEPLOY_KEY }}\n' 2
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the site at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" 'ssh-key:'): job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'actions/checkout@$SHA' with.ssh-key; the deploy key may appear only as 'DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}' in the env of a step whose run calls only the checkout's release-push.sh push-pin\$")"

echo "case: the deploy key in a job-level env"
root=$(fixture job-env-key)
mutate "$root/$RELEASE" $'    cache-mode: none\n' $'    cache-mode: none\n    env:\n      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n' 1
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
mutate "$root/$RELEASE" $'          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' $'          OTHER_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' 1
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
  "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^          DEPLOY_KEY:'): job 'publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")"
root=$(fixture listener-other-release-push)
mutate "$root/$LISTENER" "$pin_line" "$pin_line"$'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" no-credential\n'
run_check "$root"
check "another release-push.sh command beside them: exits 1, naming the key in that step" \
  "$(is "$status|$(contains "$out" "job 'publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")" '1|true')"
root=$(fixture listener-echo-other)
mutate "$root/$LISTENER" "$pin_line" "$pin_line"$'          echo "::warning::release pin needs inspection"\n'
run_check "$root"
check "even an echo of a warning: exits 1, naming the key in that step" \
  "$(is "$status|$(contains "$out" "job 'publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")" '1|true')"
root=$(fixture listener-tag-instead-of-pin)
mutate "$root/$LISTENER" "$pin_line" $'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"\n'
run_check "$root"
check "a retired command in place of push-pin refuses the key" \
  "$(is "$status|$(contains "$out" "job 'publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY; ")" '1|true')"

echo "case: the deploy key named by index, secrets['DEPLOY_KEY']"
root=$(fixture deploy-key-index-syntax)
mutate "$root/$RELEASE" $'        run: bun install --frozen-lockfile\n' $'        env:\n          KEY: ${{ secrets[\'DEPLOY_KEY\'] }}\n        run: bun install --frozen-lockfile\n' 1
add_publish_step "$root" $'      - name: Create GitHub release\n        env:\n          KEY: ${{ secrets["DEPLOY_KEY"] }}\n        run: .github/scripts/release-push.sh release "$TAG" "Pi Envoy v1" "tarball/$FILE"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the build job's text" "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), but its text names .*DEPLOY_KEY")"
check "names the step of the credentialed job" "$(contains "$out" "job 'pi_envoy_publish' names .*DEPLOY_KEY at step 'Create GitHub release' env.KEY")"

echo "case: a build job holding id-token: write"
root=$(fixture build-id-token)
mutate "$root/$RELEASE" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: read\n      id-token: write\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the scope at the permissions line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    permissions:$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but holds 'id-token: write'")"

echo "case: a build job holding actions: write"
root=$(fixture build-actions-write)
mutate "$root/$RELEASE" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: read\n      actions: write\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the scope at the permissions line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    permissions:$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but holds 'actions: write'")"

echo "case: a build job holding packages: write"
root=$(fixture build-packages-write)
mutate "$root/$RELEASE" $'    permissions:\n      contents: read\n' $'    permissions:\n      contents: read\n      packages: write\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the scope at the permissions line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    permissions:$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but holds 'packages: write'")"

echo "case: a build job naming the deploy key"
root=$(fixture build-deploy-key)
mutate "$root/$RELEASE" $'        run: bun install --frozen-lockfile\n' $'        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n        run: bun install --frozen-lockfile\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the text" "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.DEPLOY_KEY")"

echo "case: a build job with no permissions block under a workflow granting contents: write"
root=$(fixture build-inherits-write)
mutate "$root/$RELEASE" $'permissions: {}\njobs:\n' $'permissions:\n  contents: write\njobs:\n'
mutate "$root/$RELEASE" $'    permissions:\n      contents: read\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the inherited scope at the workflow's permissions line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^permissions:$'): job 'pi_envoy_build' runs dependency code (.*), but holds 'contents: write' through the workflow's permissions, having none of its own")"

echo "case: a build job with no permissions block in a workflow with none"
root=$(fixture build-no-permissions-anywhere)
mutate "$root/$RELEASE" $'permissions: {}\njobs:\n' $'jobs:\n'
mutate "$root/$RELEASE" $'    permissions:\n      contents: read\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, whose token is whatever the repository grants a job that declares no permissions" \
  "$(contains "$out" "job 'pi_envoy_build' runs dependency code (.*), but .*permissions")"

tripwire=$'      - name: Check this job holds no credential (tripwire)\n        run: .github/scripts/release-push.sh no-credential\n'

echo "case: a build job whose tripwire is not its last step"
root=$(fixture tripwire-moved)
mutate "$root/$RELEASE" "$tripwire" ''
mutate "$root/$RELEASE" $'      - uses: actions/upload-artifact@' "$tripwire"$'      - uses: actions/upload-artifact@' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the last step at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - uses: actions/upload-artifact@'): job 'pi_envoy_build' runs dependency code (.*), so its last step must be the tripwire 'run: .github/scripts/release-push.sh no-credential'")"

echo "case: a tripwire step with an if"
root=$(fixture tripwire-if)
mutate "$root/$RELEASE" $'        run: .github/scripts/release-push.sh no-credential\n' $'        if: always()\n        run: .github/scripts/release-push.sh no-credential\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the if at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^        if: always()$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must carry no 'if:'")"

echo "case: a build job with no tripwire"
root=$(fixture no-tripwire)
mutate "$root/$RELEASE" "$tripwire" ''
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

echo "case: the release call and AWS provider contend in the same max queue"
planning_lock=$'    concurrency:\n      group: release-production\n      cancel-in-progress: false\n      queue: max\n'
planning_lock_rule="job 'plan_and_reserve' must hold release-production"
backfill_lock=$'concurrency:\n  group: ${{ github.event_name == \'workflow_dispatch\' && \'dispatch-grant-backfill\' || format(\'dispatch-grant-backfill-release-{0}\', github.run_id) }}\n  cancel-in-progress: false\n'
provider_lock=$'    concurrency: {group: release-production, cancel-in-progress: false, queue: max}\n'
provider_lock_rule="job 'reserve' must reserve under release-production"
refuses "$RELEASE" planning-lock-missing "$planning_lock" '' "$planning_lock_rule"
refuses "$RELEASE" planning-lock-cancel "$planning_lock" "${planning_lock/false/true}" "$planning_lock_rule"
refuses "$RELEASE" planning-lock-single "$planning_lock" "${planning_lock/max/single}" "$planning_lock_rule"
refuses "$RELEASE" planning-lock-other "$planning_lock" "${planning_lock/release-production/release-other}" "$planning_lock_rule"
refuses "$PROVIDER" provider-lock-missing "$provider_lock" '' "$provider_lock_rule"
refuses "$PROVIDER" provider-lock-other "$provider_lock" "${provider_lock/release-production/release-other}" "$provider_lock_rule"

root=$(fixture production-lock-later)
mutate "$root/$RELEASE" "$planning_lock" ''
mutate "$root/$BACKFILL" $'  reserve_releases:\n' $'  reserve_releases:\n'"$planning_lock"
run_check "$root"
check "a lock acquired only after planning exits 1" "$(is "$status" 1)"
check "names the missing caller lock" "$(contains "$out" "^::error::$RELEASE:[0-9]*: $planning_lock_rule")"
check "rejects the misplaced lock in the reserver" "$(contains "$out" "^::error::$BACKFILL:[0-9]*: job 'reserve_releases' must run outside the shared production lock")"

root=$(fixture provider-lock-later)
mutate "$root/$PROVIDER" "$provider_lock" ''
mutate "$root/$PROVIDER" $'  prepare:\n' $'  prepare:\n'"$provider_lock"
run_check "$root"
check "a provider lock moved past reservation exits 1" "$(is "$status" 1)"
check "names the missing provider lock" "$(contains "$out" "^::error::$PROVIDER:[0-9]*: $provider_lock_rule")"
check "rejects the lock in provider preparation" "$(contains "$out" "^::error::$PROVIDER:[0-9]*: job 'prepare' must run outside the shared production lock")"

refuses "$BACKFILL" recursive-workflow-lock "$backfill_lock" \
  $'concurrency:\n  group: release-production\n  cancel-in-progress: false\n  queue: max\n' \
  "release-production may only be held by the release call and AWS provider reservation jobs"
refuses "$BACKFILL" backfill-release-shares-manual-lock "$backfill_lock" \
  $'concurrency:\n  group: dispatch-grant-backfill\n  cancel-in-progress: false\n' \
  "backfill must keep a single pending dispatch and a distinct group per release run"
refuses "$BACKFILL" recursive-job-lock $'  reserve_releases:\n' $'  reserve_releases:\n'"$planning_lock" \
  "job 'reserve_releases' must run outside the shared production lock"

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

echo "case: the test publisher accepts a build on another ref"
root=$(fixture release-test-branch)
mutate "$root/$LISTENER" $'github.event.workflow_run.head_branch == \'main\' &&\n' $'github.event.workflow_run.head_branch != \'\' &&\n'
run_check "$root"
check "refuses a non-main producer" "$(is "$status" 1)"
check "names the missing main guard" "$(contains "$out" "top-level condition lacks github.event.workflow_run.head_branch == 'main'")"

listener_secrets=$'    secrets:\n      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n'
echo "case: the production workflow inherits too many secrets in the Listener call"
root=$(fixture signer-secret)
mutate "$root/$RELEASE" "$listener_secrets" $'    secrets: inherit\n'
run_check "$root"
check "rejects inherited publishing secrets" "$(is "$status" 1)"
check "names the exact secret contract" "$(contains "$out" "job 'envoy_publish' must pass exactly the Listener release secrets by name")"

echo "case: the production workflow does not pass the Listener release secrets"
root=$(fixture signer-missing-secrets)
mutate "$root/$RELEASE" "$listener_secrets" ''
run_check "$root"
check "rejects a caller that does not pass the release secrets" "$(is "$status" 1)"
check "names the exact secret contract" "$(contains "$out" "job 'envoy_publish' must pass exactly the Listener release secrets by name")"

echo "case: the called Listener workflow has no artifact-read allowance"
root=$(fixture listener-no-artifact-read)
mutate "$root/$RELEASE" "$listener_secrets"$'    permissions:\n      actions: read\n' \
  "$listener_secrets"$'    permissions:\n'
run_check "$root"
check "rejects the insufficient Listener caller scope" "$(is "$status" 1)"
check "names the caller with the wrong scope" "$(contains "$out" "job 'envoy_publish' must call the signer from its production workflow with only its allowed scopes")"

echo "case: the worker publisher call adds an unrelated release secret"
root=$(fixture worker-extra-secret)
mutate "$root/$RELEASE" $'      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n    with:\n      builds:' \
  $'      PRIVATE_NAME_TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n    with:\n      builds:'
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
check "rejects a signer call outside release.yaml" "$(is "$status" 1)"
check "names the non-production caller" "$(contains "$out" "development\\.yaml:[0-9][0-9]*: job 'sign' must call the signer")"

echo "case: the test image publisher, which holds packages: write, runs bun"
root=$(fixture test-image-publisher-bun)
mutate "$root/$LISTENER" $'      - name: Push the test image\n' $'      - name: Install\n        run: bun install\n      - name: Push the test image\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step at its line" \
  "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^      - name: Install$'): job 'publish_test_images' holds a credential, but step 'Install' runs 'bun'; dependency code runs only in a job that holds none")"

echo "case: a manually dispatched worker build holds a registry write token"
root=$(fixture test-image-build-token)
mutate "$root/$RELEASE" $'  worker_image_test:\n    if: github.event_name == \'workflow_dispatch\'\n    needs: image_source\n    runs-on: ubuntu-24.04\n    permissions:\n      contents: read\n' \
  $'  worker_image_test:\n    if: github.event_name == \'workflow_dispatch\'\n    needs: image_source\n    runs-on: ubuntu-24.04\n    permissions:\n      contents: read\n      packages: write\n'
run_check "$root"
check "rejects write scope in the selected-source build" "$(is "$status" 1)"
check "names the builder and dependency code" "$(contains "$out" "job 'worker_image_test' holds a credential")"

envoy_if=$'    if: always() && needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
legion_if=$'    if: always() && needs.pi_legion_build.result == \'success\' && needs.pi_legion_build.outputs.skip != \'true\' && (needs.pi_envoy_publish.result == \'success\' || needs.pi_envoy_publish.result == \'skipped\')\n'

echo "case: a publish job's if: reads the build's outputs behind an implicit success() (the bug's shape)"
root=$(fixture if-implicit-success)
mutate "$root/$RELEASE" "$envoy_if" $'    if: needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the missing always() and the skippable ancestor at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_envoy_build.outputs.skip'): job 'pi_envoy_publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'plan_and_reserve' upstream of it through needs carry an if: of their own; GitHub's implicit success() is then false whenever any job upstream was skipped, whatever this if: says, so the if: must call always() and test needs.<job>.result for each job it reads")"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: a publish job's if: calls success() explicitly"
root=$(fixture if-explicit-success)
mutate "$root/$RELEASE" "$envoy_if" $'    if: success() && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the explicit success() is the implicit one: names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: success()'): job 'pi_envoy_publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'plan_and_reserve' upstream of it through needs carry an if: of their own")"

echo "case: a publish job's if: tests the build's result, without always()"
root=$(fixture if-result-no-always)
mutate "$root/$RELEASE" "$envoy_if" $'    if: needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the result test decides nothing behind the implicit success(): names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_envoy_build.result'): job 'pi_envoy_publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'plan_and_reserve' upstream of it through needs carry an if: of their own")"

echo "case: a publish job's if: tests the build's result only, reading no outputs"
root=$(fixture if-result-only)
mutate "$root/$RELEASE" "$envoy_if" $'    if: needs.pi_envoy_build.result == \'success\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_envoy_build.result'): job 'pi_envoy_publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'plan_and_reserve' upstream of it through needs carry an if: of their own")"

echo "case: a publish job's if: calls always() and reads the build's outputs without testing its result"
root=$(fixture if-always-no-result)
mutate "$root/$RELEASE" "$envoy_if" $'    if: always() && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the outputs read and the result not tested at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: always() && needs.pi_envoy_build.outputs'): job 'pi_envoy_publish' calls always() in its if: and reads needs.pi_envoy_build.outputs, but does not test needs.pi_envoy_build.result; always() turns GitHub's own gating off, so a failed or skipped job is read through its empty outputs")"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: an if: over two needs that tests one result and reads the other's outputs (the release note's shape)"
root=$(fixture if-two-needs-one-result)
mutate "$root/$RELEASE" "$legion_if" $'    if: always() && needs.pi_envoy_publish.result == \'success\' && needs.pi_legion_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names only the job whose outputs are read untested, not the one whose result is tested" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: always() && needs.pi_envoy_publish.result'): job 'pi_legion_publish' calls always() in its if: and reads needs.pi_legion_build.outputs, but does not test needs.pi_legion_build.result; always() turns")"

echo "case: a steps-less job's if: reads a skippable job's outputs behind an implicit success()"
root=$(fixture if-steps-less-job)
mutate "$root/$RELEASE" $'    if: always() && github.event_name == \'push\' && needs.plan_and_reserve.result == \'success\' && needs.pi_legion_publish.result == \'success\'\n' \
  $'    if: needs.pi_legion_publish.outputs.version != \'\' && github.event_name == \'push\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job and every skippable ancestor, at any distance, at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_legion_publish.outputs.version'): job 'publish' has an if: that calls no always(), but jobs .*'pi_envoy_build'.*'pi_envoy_publish'.*'pi_legion_publish'.* upstream of it through needs carry an if: of their own")"

echo "case: the build named by index, needs['pi_envoy_build'], behind always()"
root=$(fixture if-index-no-result)
mutate "$root/$RELEASE" "$envoy_if" $'    if: always() && needs[\'pi_envoy_build\'].outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job read by index as by dot" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: always() && needs\['): job 'pi_envoy_publish' calls always() in its if: and reads needs.pi_envoy_build.outputs, but does not test needs.pi_envoy_build.result;")"
root=$(fixture if-index-with-result)
mutate "$root/$RELEASE" "$envoy_if" $'    if: always() && needs[\'pi_envoy_build\'].result == \'success\' && needs[\'pi_envoy_build\'].outputs.skip != \'true\'\n'
run_check "$root"
check "exits 0: the result tested by index is the result read by dot" "$(is "$status" 0)"

echo "case: a boolean if: true"
root=$(fixture if-boolean)
mutate "$root/$RELEASE" "$envoy_if" $'    if: true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "a boolean calls no always(): names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: true$'): job 'pi_envoy_publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'plan_and_reserve' upstream of it through needs carry an if: of their own")"

echo "case: a folded if: >- carrying the bug (the production shape)"
root=$(fixture if-folded)
mutate "$root/$RELEASE" "$envoy_if" $'    if: >-\n      needs.pi_envoy_build.result == \'success\' &&\n      needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at the if: >- line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: >-$'): job 'pi_envoy_publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'plan_and_reserve' upstream of it through needs carry an if: of their own")"

echo "case: Always() and the needs context in another casing"
root=$(fixture if-casing)
mutate "$root/$RELEASE" "$envoy_if" $'    if: Always() && NEEDS.pi_envoy_build.Result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 0: the function and the context are case-insensitive" "$(is "$status" 0)"

echo "case: 'always()' in a string literal is text (a YAML double-quoted scalar, since a plain one cannot start with a quote)"
root=$(fixture if-quoted-always)
mutate "$root/$RELEASE" "$envoy_if" $'    if: "\'always()\' == needs.pi_envoy_build.outputs.skip"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the quoted always() calls nothing: names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" "^    if: \"'always()' == "): job 'pi_envoy_publish' has an if: that calls no always(), but jobs 'pi_envoy_build', 'plan_and_reserve' upstream of it through needs carry an if: of their own")"

echo "case: the build's outputs read inside fromJSON(…), behind always()"
root=$(fixture if-fromjson)
mutate "$root/$RELEASE" "$envoy_if" $'    if: always() && fromJSON(needs.pi_envoy_build.outputs.skip) != true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the outputs read inside the call" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: always() && fromJSON('): job 'pi_envoy_publish' calls always() in its if: and reads needs.pi_envoy_build.outputs, but does not test needs.pi_envoy_build.result;")"

echo "case: two jobs needing each other (one needs: a string, one a list), each with an if: reading the other's outputs"
root=$(fixture if-needs-cycle)
cat >> "$root/$RELEASE" <<'YAML'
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
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.cyc_b.outputs.x'): job 'cyc_a' has an if: that calls no always(), but job 'cyc_b' upstream of it through needs carries an if: of its own")"
check "names cyc_b, whose list needs names cyc_a, at its if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.cyc_a.outputs.x'): job 'cyc_b' has an if: that calls no always(), but job 'cyc_a' upstream of it through needs carries an if: of its own")"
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
printf 'name: CI\non: [push\n' > "$root/$RELEASE"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the file, without a traceback" "$(contains "$out" "^::error::$RELEASE is not valid YAML")"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: a build job holding another secret and the whole secrets context"
root=$(fixture build-other-secrets)
mutate "$root/$RELEASE" $'        run: bun install --frozen-lockfile\n' $'        env:\n          NPM_TOKEN: ${{ secrets.NPM_TOKEN }}\n          ALL: ${{ toJSON(secrets) }}\n          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}\n        run: bun install --frozen-lockfile\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the secret at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" 'NPM_TOKEN:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.NPM_TOKEN; a build job holds no secret but GITHUB_TOKEN")"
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$names_step"
run_check "$root"
check "the check behind \$GITHUB_WORKSPACE, with the list in its step: exits 0" "$(is "$status" 0)"
check "names no problem in that job" "$(is "$(contains "$out" "job 'changes'")" false)"

root=$(fixture terms-names-job-other-script)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$names_step"$'      - name: Check the plugin names\n        run: .github/scripts/check-plugin-names.sh\n'
run_check "$root"
check "another scripts/ path in the same job: exits 1" "$(is "$status" 1)"
check "refuses the list in what is now a build job" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-same-name-elsewhere)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "${names_step/.github\/scripts\/check-private-names.sh/packages\/x\/scripts\/check-private-names.sh}"
run_check "$root"
check "a script of the same name under another scripts/ directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-comment-only)
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - name: Install\n'"$terms_env"$'        run: bun install --frozen-lockfile # .github/scripts/check-private-names.sh\n'
run_check "$root"
check "the path in a comment only: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-argument-only)
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - name: Install\n'"$terms_env"$'        run: ./scripts/build.sh .github/scripts/check-private-names.sh\n'
run_check "$root"
check "the path as another command's argument only: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

echo "case: check-private-names.sh is no dependency code only behind \$GITHUB_WORKSPACE"
anchored_step=$'      - name: Check the packed plugin names nothing private\n'"$terms_env"$'        run: |\n          "$GITHUB_WORKSPACE/.github/scripts/check-private-names.sh" packages/claude-envoy/dist\n'
root=$(fixture terms-anchored-braces)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "${anchored_step/\$GITHUB_WORKSPACE/\$\{GITHUB_WORKSPACE\}}"
run_check "$root"
check "the path behind \${GITHUB_WORKSPACE}: exits 0" "$(is "$status" 0)"

root=$(fixture terms-anchored-elsewhere)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "${anchored_step/        run:/        working-directory: packages/other
        run:}"
run_check "$root"
check "the anchored path from another working-directory: exits 0" "$(is "$status" 0)"

root=$(fixture terms-anchored-after-cd)
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - name: Check after a cd\n'"$terms_env"$'        run: |\n          cd packages/other && "$GITHUB_WORKSPACE/.github/scripts/check-private-names.sh" ../claude-envoy/dist\n'
run_check "$root"
check "the anchored path after a cd in the run: exits 0" "$(is "$status" 0)"
check "names no problem in that job" "$(is "$(contains "$out" "job 'changes'")" false)"

root=$(fixture terms-bare-at-root)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$bare_step"
run_check "$root"
check "the bare path, with no working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-dot-slash-at-root)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "${bare_step/        run: /        run: ./}"
run_check "$root"
check "the ./ path, with no working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-cd-in-step)
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - name: Check after a cd\n'"$terms_env"$'        run: cd packages/other && .github/scripts/check-private-names.sh ../claude-envoy/dist\n'
run_check "$root"
check "a cd and then the bare path, in a step: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"
check "names the step and the script it runs" \
  "$(contains "$out" "step 'Check after a cd' runs '.github/scripts/check-private-names.sh'")"

root=$(fixture terms-step-working-directory)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "${bare_step/        run:/        working-directory: packages/other
        run:}"
run_check "$root"
check "the bare path under the step's working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-job-working-directory)
mutate "$root/$RELEASE" $'  changes:\n    runs-on: ubuntu-24.04\n' $'  changes:\n    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        working-directory: packages/other\n'
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$bare_step"
run_check "$root"
check "the bare path under the job's default working-directory: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-parent-path)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "${bare_step/.github\/scripts\/check-private-names.sh/..\/.github\/scripts\/check-private-names.sh}"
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs the checkout's check-private-names.sh: exits 0" "$(is "$status" 0)"

root=$(fixture terms-action-bun)
action scan 'bun install --frozen-lockfile'
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs bun: exits 1" "$(is "$status" 1)"
check "names the action's step" \
  "$(contains "$out" "job 'changes' runs dependency code (step './.github/actions/scan' uses './.github/actions/scan', whose step 'Scan' runs 'bun'), but its text names secrets.PRIVATE_NAME_TERMS")"

root=$(fixture terms-action-missing)
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action the check cannot read: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-action-bare)
action scan '.github/scripts/check-private-names.sh packages/claude-envoy/dist'
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs the bare path: exits 1" "$(is "$status" 1)"
check "refuses the list" "$(contains "$out" "$terms_refused")"

root=$(fixture terms-action-cd)
action scan 'cd packages/other && .github/scripts/check-private-names.sh packages/claude-envoy/dist'
mutate "$root/$RELEASE" $'      - run: echo hello\n' "$uses_step"
run_check "$root"
check "an action whose step runs a cd and then the bare path: exits 1" "$(is "$status" 1)"
check "names the action's step and the script it runs" \
  "$(contains "$out" "whose step 'Scan' runs '.github/scripts/check-private-names.sh'")"

echo "case: one walk reads each local composite action once, through a diamond 13 deep and a cycle"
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./.github/actions/d01\n'
run_check "$root"
reads=$(reads_of "$root")
check "a plain job's step: exits 0" "$(is "$status" 0)"
check "one walk reads each of the 13 actions once (read: $reads)" "$(is "$reads" 13)"

root=$(fixture walk-diamond-names)
diamond "$root"
record_reads "$root"
mutate "$root/$RELEASE" $'      - name: Check the entries name nothing private\n' $'      - uses: ./.github/actions/d01\n      - name: Check the entries name nothing private\n'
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./../beside-checkout\n'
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./.github/actions/beside\n'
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./.github/actions/linked\n'
run_check "$root"
reads=$(reads_of "$root")
check "a symbolic link for action.yml to a file outside the checkout: exits 1" "$(is "$status" 1)"
check "names the linked action.yml as outside the checkout" \
  "$(contains "$out" "uses './.github/actions/linked', which has an action.yml outside the repository's checkout")"
check "never reads its action.yml (read: $reads)" "$(is "$reads" 0)"

root=$(fixture outside-names)
record_reads "$root"
mutate "$root/$RELEASE" $'      - name: Check the entries name nothing private\n' $'      - uses: ./../beside-checkout\n      - name: Check the entries name nothing private\n'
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./.github/actions/loop\n'
run_check "$root"
check "a symbolic link that loops: exits 1" "$(is "$status" 1)"
check "names it as an action with no action.yml" \
  "$(contains "$out" "uses './.github/actions/loop', which has no action.yml in the checkout for this check to read")"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

root=$(fixture link-chain)
mkdir -p "$root/.github/actions"
python3 -c '
import os, sys
for i in range(1, 1501):
    os.symlink(f"c{i + 1}", os.path.join(sys.argv[1], f"c{i}"))
' "$root/.github/actions"
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./.github/actions/c1\n'
run_check "$root"
check "a chain of 1500 symbolic links: exits 1" "$(is "$status" 1)"
check "names it as an action with no action.yml" \
  "$(contains "$out" "uses './.github/actions/c1', which has no action.yml in the checkout for this check to read")"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

echo "case: a .. after a symbolic link is taken as text, as GitHub's runner takes it, so the check judges the action the step runs"
root=$(fixture dotdot-after-link)
record_reads "$root"
mkdir -p "$root/tools/inner" "$root/tools/evil" "$root/.github/actions"
printf 'name: inside\nruns:\n  using: composite\n  steps:\n    - shell: bash\n      run: echo inside\n' \
  > "$root/tools/evil/action.yml"
ln -s ../../tools/inner "$root/.github/actions/hop"
ln -s "$work/beside-checkout" "$root/.github/actions/evil"
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./.github/actions/hop/../evil\n'
run_check "$root"
reads=$(reads_of "$root")
check "a .. after a link into the checkout, and a link outside it: exits 1" "$(is "$status" 1)"
check "names the folder the step runs as outside the checkout" \
  "$(contains "$out" "uses './.github/actions/hop/../evil', which is outside the repository's checkout")"
check "never reads an action.yml (read: $reads)" "$(is "$reads" 0)"

root=$(fixture loop-dotdot-outside)
record_reads "$root"
mkdir -p "$root/.github/actions"
ln -s loop "$root/.github/actions/loop"
ln -s "$work/beside-checkout" "$root/.github/actions/evil"
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: ./.github/actions/loop/../evil\n'
run_check "$root"
reads=$(reads_of "$root")
check "a looping link followed by .. and a link outside the checkout: exits 1" "$(is "$status" 1)"
check "names the folder the step runs as outside the checkout" \
  "$(contains "$out" "uses './.github/actions/loop/../evil', which is outside the repository's checkout")"
check "never reads an action.yml (read: $reads)" "$(is "$reads" 0)"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

echo "case: a uses: path holding a NUL byte is refused as an action with no action.yml, not a crash"
root=$(fixture nul-uses)
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - uses: "./.github/actions/x\\0y"\n'
run_check "$root"
check "a uses: path holding a NUL byte: exits 1" "$(is "$status" 1)"
check "names it as an action with no action.yml" \
  "$(contains "$out" "which has no action.yml in the checkout for this check to read")"
check "reports it, not a traceback" "$(is "$(contains "$out" "Traceback")" false)"

echo "case: the term list in a build job's verify-build step is refused, as any secret but GITHUB_TOKEN is"
root=$(fixture terms-in-build-job)
mutate "$root/$RELEASE" $'        run: bun install --frozen-lockfile\n' \
  $'        run: bun install --frozen-lockfile\n      - name: Build, check and pack the plugin\n'"$terms_env"$'        run: bun run verify-build "$RUNNER_TEMP/plugin.tar"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the list at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^          PRIVATE_NAME_TERMS:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.PRIVATE_NAME_TERMS; a build job holds no secret but GITHUB_TOKEN")"

echo "case: docker run in a credentialed job (docker buildx imagetools, docker login and docker buildx version stay allowed)"
root=$(fixture docker-run)
add_publish_step "$root" $'      - name: Smoke the image\n        run: docker run alpine sh\n      - name: Inspect the image\n        run: docker buildx imagetools inspect x && docker login ghcr.io && docker buildx version\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names docker run" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Smoke the image' runs 'docker run'")"
check "does not name the inspect step" "$(is "$(contains "$out" "step 'Inspect the image'")" false)"

echo "case: a checkout written Actions/Checkout, without persist-credentials"
root=$(fixture checkout-casing)
mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA"$'\n        with:\n          fetch-depth: 0\n          persist-credentials: false\n' "      - uses: Actions/Checkout@$SHA"$'\n        with:\n          fetch-depth: 0\n' 1
mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA"$'\n' "      - uses: Actions/Checkout@$SHA"$'\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the build job's checkout at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - uses: Actions/Checkout@'): job 'pi_envoy_build' step 'Actions/Checkout@$SHA' must set 'persist-credentials: false', the boolean, so no token is left in the checkout (it is not set)")"
check "the credentialed job's Actions/Checkout, with persist-credentials: false, is on the allow-list" \
  "$(is "$(contains "$out" "not on the checker's allow-list")" false)"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: the deploy key in the workflow-level env"
root=$(fixture workflow-env-key)
mutate "$root/$RELEASE" $'permissions: {}\njobs:\n' $'permissions: {}\nenv:\n  DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\njobs:\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the workflow's env for the build job at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^  DEPLOY_KEY:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.DEPLOY_KEY; a build job holds no secret but GITHUB_TOKEN")"
check "names the workflow's env for a credentialed job at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^  DEPLOY_KEY:'): job 'pi_envoy_publish' names secrets.DEPLOY_KEY at the workflow's env.DEPLOY_KEY; the deploy key may appear only as 'DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}' in the env of a step whose run calls only the checkout's release-push.sh push-pin\$")"
check "names the workflow's env for the other credentialed job too" \
  "$(contains "$out" "job 'pi_legion_publish' names secrets.DEPLOY_KEY at the workflow's env.DEPLOY_KEY;")"
check "the plain job, credentialed through the workflow's env, must set cache-mode: none" \
  "$(contains "$out" "job 'changes' holds a credential, so it must set 'cache-mode: none'")"

echo "case: a workflow-level defaults.run.shell that is an interpreter"
root=$(fixture workflow-shell-python)
mutate "$root/$RELEASE" $'permissions: {}\njobs:\n' $'permissions: {}\ndefaults:\n  run:\n    shell: python\njobs:\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
for step in 'Check the hand-over' 'Publish to npm' 'Advance pin' 'Create GitHub release'; do
  check "names the credentialed job's run step '$step' under the workflow's shell" \
    "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step '$step' runs its body under shell 'python', not bash or sh; dependency code runs only in a job that holds none")"
done
check "does not name a step with no run" "$(is "$(contains "$out" "step 'actions/checkout@$SHA' runs its body")" false)"

echo "case: a job-level defaults.run.shell that is an interpreter"
root=$(fixture job-shell-pwsh)
mutate "$root/$RELEASE" $'    cache-mode: none\n' $'    cache-mode: none\n    defaults:\n      run:\n        shell: pwsh\n' 1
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
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - env:\n          KEY: ${{ secrets.deploy_key }}\n        run: echo hello\n'
mutate "$root/$RELEASE" $'          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' $'          DEPLOY_KEY: ${{ Secrets.deploy_key }}\n          TAG:' 1
mutate "$root/$RELEASE" $'          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' $'          deploy_key: ${{ secrets.DEPLOY_KEY }}\n          TAG:'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the plain job is credentialed: names the site at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" 'secrets.deploy_key }}$'): job 'changes' names secrets.DEPLOY_KEY at step 2 env.KEY; the deploy key may appear only as")"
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
mutate "$root/$RELEASE" $'        run: .github/scripts/release-push.sh no-credential\n' $'        continue-on-error: true\n        run: .github/scripts/release-push.sh no-credential\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the key at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^        continue-on-error: true$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must carry no 'continue-on-error:'")"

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
mutate "$root/$RELEASE" $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n' $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n    continue-on-error: true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job's key at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    continue-on-error: true$'): job 'pi_envoy_build' runs dependency code (.*), so it must carry no 'continue-on-error:' (a true or an expression there reports a failed tripwire as success to the jobs that need it)")"
check "does not name the tripwire step, which carries none" "$(is "$(contains "$out" "tripwire step must carry no")" false)"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: a build job whose defaults.run.shell is cat {0}, which prints the tripwire instead of running it"
root=$(fixture build-shell-cat)
mutate "$root/$RELEASE" $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n' $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        shell: \'cat {0}\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the tripwire's shell at the job's shell line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" "^        shell: 'cat {0}'$"): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must run under bash or sh (found 'cat'), which is what runs .github/scripts/release-push.sh no-credential")"
check "reports that one problem only: the build job's other steps may run under anything" \
  "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: a workflow-level defaults.run.shell that is an interpreter reaches the build job's tripwire"
root=$(fixture workflow-shell-python-tripwire)
mutate "$root/$RELEASE" $'permissions: {}\njobs:\n' $'permissions: {}\ndefaults:\n  run:\n    shell: python\njobs:\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the tripwire's shell at the workflow's shell line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    shell: python$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must run under bash or sh (found 'python'), which is what runs .github/scripts/release-push.sh no-credential")"
check "names a credentialed job's step under the same shell" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Publish to npm' runs its body under shell 'python', not bash or sh")"

echo "case: a tripwire step with its own shell: python"
root=$(fixture tripwire-shell-python)
mutate "$root/$RELEASE" $'        run: .github/scripts/release-push.sh no-credential\n' $'        shell: python\n        run: .github/scripts/release-push.sh no-credential\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the tripwire's shell at the step's shell line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^        shell: python$'): job 'pi_envoy_build' runs dependency code (.*), so its tripwire step must run under bash or sh (found 'python')")"

echo "case: a tripwire step whose own shell is a bash template under a job default of pwsh"
root=$(fixture tripwire-shell-template)
mutate "$root/$RELEASE" $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n' $'  pi_envoy_build:\n    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        shell: pwsh\n'
mutate "$root/$RELEASE" $'        run: .github/scripts/release-push.sh no-credential\n' $'        shell: bash -e {0}\n        run: .github/scripts/release-push.sh no-credential\n'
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
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Check changie$'): job 'pi_envoy_publish' holds a credential, but step 'Check changie' runs 'changie'; dependency code runs only in a job that holds none$")"
check "and, the job now running dependency code, that it holds contents: write" \
  "$(contains "$out" "job 'pi_envoy_publish' runs dependency code (step 'Check changie' runs 'changie'), but holds 'contents: write'$")"

echo "case: changie in a build job"
root=$(fixture build-changie)
mutate "$root/$RELEASE" $'      - name: Render the changelog entries\n' $'      - name: Check changie\n        run: changie --version\n      - name: Render the changelog entries\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the release planner in a credentialed job"
root=$(fixture publish-plan-notes)
add_publish_step "$root" $'      - name: Render notes\n        run: |\n          "$GITHUB_WORKSPACE/.github/scripts/release-plan.sh" pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/n" -- packages/pi-envoy\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the step and the planner at the step's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Render notes$'): job 'pi_envoy_publish' holds a credential, but step 'Render notes' runs '.*release-plan.sh' (it runs changie); dependency code runs only in a job that holds none$")"

echo "case: the planner with no path, behind bash, in a credentialed job"
root=$(fixture publish-bare-plan)
add_publish_step "$root" $'      - name: Render notes\n        run: bash release-plan.sh pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/n"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the planner" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Render notes' runs 'release-plan.sh' (it runs changie);")"

echo "case: the planner alone makes a job a build job"
root=$(fixture plain-plan)
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - run: .github/scripts/release-plan.sh pi-envoy-v packages/pi-envoy "$RUNNER_TEMP/n"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the plain job running the planner must end in the tripwire" \
  "$(contains "$out" "job 'changes' runs dependency code (step 2 runs '.github/scripts/release-plan.sh' (it runs changie)), so its last step must be the tripwire 'run: .github/scripts/release-push.sh no-credential'$")"

echo "case: release-push.sh through ./ in a credentialed job is no longer the checkout's own"
root=$(fixture publish-push-pin-dot-slash)
mutate "$root/$RELEASE" $'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-pin "$TAG"\n' $'          ./.github/scripts/release-push.sh push-pin "$TAG"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the ./ path as dependency code in the credentialed job" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Advance pin' runs './.github/scripts/release-push.sh'")"
check "and refuses the deploy key in a step that no longer runs the checkout's push" \
  "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Advance pin' env.DEPLOY_KEY")"

echo "case: the deploy key in a build job's render step"
root=$(fixture build-render-deploy-key)
mutate "$root/$RELEASE" $'        run: .github/scripts/release-plan.sh ' $'        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n        run: .github/scripts/release-plan.sh '
run_check "$root"
check "exits 1" "$(is "$status" 1)"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text, matched literally
check "names the key in a job that runs dependency code, at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^          DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but its text names secrets.DEPLOY_KEY; a build job holds no secret but GITHUB_TOKEN$")"
check "names the key outside a step that pushes" \
  "$(contains "$out" ": job 'pi_envoy_build' names secrets.DEPLOY_KEY at step 'Render the changelog entries' env.DEPLOY_KEY; ")"

echo "case: the test image publisher takes only a successful manual build from this repository"
for missing in path conclusion head_repository head_branch event; do
  root=$(fixture "test-image-no-$missing")
  guard=$(grep -F -m1 "github.event.workflow_run.$missing" "$root/$LISTENER")
  if [[ $guard == *' &&' ]]; then
    mutate "$root/$LISTENER" "$guard"$'\n' ''
  else
    mutate "$root/$LISTENER" "$guard" '      true'
  fi
  run_check "$root"
  check "rejects a missing $missing guard" "$(is "$status" 1)"
  check "names the missing $missing guard" "$(contains "$out" "top-level condition lacks github.event.workflow_run.$missing")"
done
root=$(fixture test-image-no-workflow-run-event)
mutate "$root/$LISTENER" $'      github.event_name == \'workflow_run\' &&\n' ''
run_check "$root"
check "rejects a publisher without the workflow_run event guard" "$(is "$status" 1)"
check "names the missing workflow_run event guard" "$(contains "$out" "^::error::$LISTENER:[0-9]*: job 'publish_test_images' top-level condition lacks github.event_name == 'workflow_run'")"

root=$(fixture test-image-alternative-event)
mutate "$root/$LISTENER" "      github.event.workflow_run.event == 'workflow_dispatch'" "      github.event.workflow_run.event == 'workflow_dispatch' || true"
run_check "$root"
check "rejects an alternative event with exit 1" "$(is "$status" 1)"
check "rejects a top-level alternative" "$(contains "$out" 'must use a conjunction')"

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

echo "case: the signer of the test images states their source and nothing else"
signer=$'    permissions:\n      attestations: write\n      id-token: write\n    cache-mode: none\n'
root=$(fixture test-image-signer-scope)
mutate "$root/$LISTENER" "$signer" "${signer/id-token: write/id-token: write$'\n'      packages: write}"
run_check "$root"
check "rejects registry write in the signer" "$(is "$status" 1)"
check "names the signer's excess scope" "$(contains "$out" "job 'sign_test_images' must hold the signing scopes only")"
statement=$'        with:\n          predicate-type: https://github.com/${{ github.repository }}/test-image/v1\n'
planted=0
for provenance in '' $'        with:\n          predicate-type: https://slsa.dev/provenance/v1\n' \
  $'        env:\n          STATEMENT_TYPE: https://slsa.dev/provenance/v1\n        with:\n          predicate-type: ${{ env.STATEMENT_TYPE }}\n'; do
  planted=$((planted + 1))
  root=$(fixture "test-image-signer-provenance-$planted")
  mutate "$root/$LISTENER" "$statement" "$provenance"
  run_check "$root"
  check "rejects a build provenance for a test image" "$(is "$status" 1)"
  check "names the statement the signer may make" "$(contains "$out" "job 'sign_test_images' may only sign a statement of the type")"
done
root=$(fixture test-image-signer-event)
mutate "$root/$LISTENER" "github.event.workflow_run.head_branch == 'main' && github.event.workflow_run.event" "github.event.workflow_run.event"
run_check "$root"
check "rejects a signer without the branch guard" "$(is "$status" 1)"
check "names the signer's missing guard" "$(contains "$out" "job 'sign_test_images' top-level condition lacks github.event.workflow_run.head_branch")"

root=$(fixture test-image-calls-signer)
mutate "$root/$RELEASE" "github.event_name == 'push' && needs.plan_and_reserve.result == 'success' && needs.envoy_image_build.result" \
  "github.event_name == 'push' || github.event_name == 'workflow_dispatch' && needs.plan_and_reserve.result == 'success' && needs.envoy_image_build.result"
run_check "$root"
check "rejects branch dispatch calling production publication" "$(is "$status" 1)"
check "names the unguarded signer call" "$(contains "$out" "job 'envoy_publish' must use a conjunction for its event condition")"

echo "case: only one local release caller can plan and reserve"
for mutation in other duplicate qualified secrets needs inputs trigger; do
  root=$(fixture "planning-caller-$mutation")
  case "$mutation" in
    other) printf 'on: workflow_dispatch\njobs:\n  reserve:\n    uses: ./%s\n' "$BACKFILL" > "$root/.github/workflows/other.yml" ;;
    duplicate) printf '  duplicate:\n    uses: ./%s\n' "$BACKFILL" >> "$root/$RELEASE" ;;
    qualified) mutate "$root/$RELEASE" "uses: ./$BACKFILL" "uses: example/project/$BACKFILL@main" ;;
    secrets) mutate "$root/$RELEASE" $'  plan_and_reserve:\n' $'  plan_and_reserve:\n    secrets: inherit\n' ;;
    needs) mutate "$root/$RELEASE" $'  plan_and_reserve:\n' $'  plan_and_reserve:\n    needs: pi_envoy_build\n' ;;
    inputs) mutate "$root/$RELEASE" $'  plan_and_reserve:\n' $'  plan_and_reserve:\n    with:\n      plan: untrusted\n' ;;
    trigger) mutate "$root/$RELEASE" "github.event_name == 'push' && github.ref == 'refs/heads/main'" "github.event_name == 'workflow_dispatch' && github.ref == 'refs/heads/main'" ;;
  esac
  run_check "$root"
  check "$mutation planning caller refuses" "$(is "$status" 1)"
  check "names the offending planning caller" "$(contains "$out" "workflows/.*:[0-9]*: job 'plan_and_reserve'\\|workflows/.*:[0-9]*: job '.*'.*planning")"
done

echo "case: planning caller grants contents: write alone"
refuses "$RELEASE" planning-caller-actions-read $'    uses: ./'"$BACKFILL"$'\n'"$planning_lock"$'    permissions:\n      contents: write\n' \
  $'    uses: ./'"$BACKFILL"$'\n'"$planning_lock"$'    permissions:\n      contents: write\n      actions: read\n' \
  "job 'plan_and_reserve' must call planning with contents: write only"

echo "case: push runs share one group, urgent push runs a second, neither cancels its running run, and each manual run has a group of its own"
release_group=$'concurrency:\n  group: >-\n    release-packages-${{ github.event_name == \'push\' && ((endsWith(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent"\')) || endsWith(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent\\n"\')) || endsWith(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent\\r"\')) || endsWith(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent\\r\\n"\'))) && \'main-urgent\' || \'main\') || github.run_id }}\n  cancel-in-progress: false\n'
release_rule="release.yaml must hold one fixed group for push runs, a second fixed group for push runs whose commit message ends with the line Release-Lane: urgent"
refuses "$RELEASE" group-missing "$release_group" '' "$release_rule"
refuses "$RELEASE" group-cancels "$release_group" "${release_group/false/true}" "$release_rule"
refuses "$RELEASE" group-cancels-pushes "$release_group" \
  "${release_group%  cancel-in-progress:*}"$'  cancel-in-progress: ${{ github.event_name == \'push\' }}\n' "$release_rule"
refuses "$RELEASE" group-keeps-every-push "$release_group" "$release_group"$'  queue: max\n' "$release_rule"
refuses "$RELEASE" group-push-by-commit "|| 'main') ||" '|| github.sha) ||' "$release_rule"
refuses "$RELEASE" group-urgent-by-commit "&& 'main-urgent' ||" '&& github.sha ||' "$release_rule"
refuses "$RELEASE" group-urgent-shares-main "&& 'main-urgent' ||" "&& 'main' ||" "$release_rule"
refuses "$RELEASE" group-urgent-anywhere-in-message $'endsWith(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent"\'))' \
  $'contains(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent"\'))' "$release_rule"
refuses "$RELEASE" group-urgent-line-start-missed $'fromJSON(\'"\\nRelease-Lane: urgent"\')' "'Release-Lane: urgent'" "$release_rule"
refuses "$RELEASE" group-urgent-final-lf-missed $' || endsWith(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent\\n"\'))' '' "$release_rule"
refuses "$RELEASE" group-urgent-crlf-missed $' || endsWith(github.event.head_commit.message, fromJSON(\'"\\nRelease-Lane: urgent\\r\\n"\'))' '' "$release_rule"
refuses "$RELEASE" group-manual-with-pushes "|| 'main') || github.run_id" "|| 'main') || 'main'" "$release_rule"
refuses "$RELEASE" group-manual-by-ref '|| github.run_id' '|| github.ref' "$release_rule"
refuses "$RELEASE" group-held-by-job $'  image_source:\n' $'  image_source:\n    concurrency: release-packages-main\n' \
  "job 'image_source' must not hold the group of release.yaml's runs"
refuses "$PROVIDER" group-held-by-provider 'group: aws-provider-release' 'group: release-packages-main' \
  "only release.yaml may hold the group of its runs"

echo "case: a group's name is the same in any capitals, as GitHub compares it"
refuses "$PROVIDER" capitals-release-group 'group: aws-provider-release' 'group: Release-Packages-Main' \
  "only release.yaml may hold the group of its runs"
refuses "$RELEASE" capitals-signer-queue $'  image_source:\n' $'  image_source:\n    concurrency: Release-Publish-Worker\n' \
  "job 'image_source' must not hold a signer's queue"
refuses "$RELEASE" capitals-planning-queue $'  image_source:\n' $'  image_source:\n    concurrency: Release-Production\n' \
  "job 'image_source' must run outside the shared production lock"

echo "case: planning runs only for a push to main"
refuses "$RELEASE" planning-any-ref " && github.ref == 'refs/heads/main'" '' \
  "job 'plan_and_reserve' top-level condition lacks github.ref == 'refs/heads/main'"
refuses "$RELEASE" planning-bypass " && github.ref == 'refs/heads/main'" " && github.ref == 'refs/heads/main' || true" \
  "job 'plan_and_reserve' must use a conjunction for its event condition"

echo "case: the release call cannot activate the manual backfill"
dispatch_guard="github.event_name == 'workflow_dispatch'"
refuses "$BACKFILL" call-runs-ref "    if: $dispatch_guard"$'\n' '' \
  "job 'ref' top-level condition lacks $dispatch_guard"
refuses "$BACKFILL" call-runs-render " && $dispatch_guard && needs.ref.result" " && needs.ref.result" \
  "job 'render' top-level condition lacks $dispatch_guard" 1
refuses "$BACKFILL" call-runs-upload " && $dispatch_guard && needs.ref.result" " && needs.ref.result" \
  "job 'upload' top-level condition lacks $dispatch_guard" 2

echo "case: reservation needs the successful planner"
root=$(fixture missing-reserve)
sed -i '/^  reserve_releases:$/,$d' "$root/$BACKFILL"
run_check "$root"
check "missing reservation exits 1" "$(is "$status" 1)"
check "names the missing reservation" "$(contains "$out" "^::error::$BACKFILL:[0-9]*: no job 'reserve_releases'")"
refuses "$BACKFILL" missing-plan-dependency $'    needs: plan_releases\n' '' \
  "job 'reserve_releases' must need plan_releases only"

echo "case: planning is read-only and reservation runs no dependency code"
for mutation in plan-write plan-actions-read plan-secret reserve-secret reserve-dependency dependency extra-job; do
  root=$(fixture "atomic-$mutation")
  job=reserve_releases
  case "$mutation" in
    plan-write)
      job=plan_releases
      mutate "$root/$BACKFILL" 'contents: read' 'contents: write' 2
      ;;
    plan-actions-read)
      job=plan_releases
      mutate "$root/$BACKFILL" $'      contents: read\n' $'      contents: read\n      actions: read\n' 2
      ;;
    plan-secret)
      job=plan_releases
      mutate "$root/$BACKFILL" $'  plan_releases:\n' $'  plan_releases:\n    env:\n      TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n'
      ;;
    reserve-secret) mutate "$root/$BACKFILL" $'  reserve_releases:\n' $'  reserve_releases:\n    env:\n      TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n' ;;
    reserve-dependency) mutate "$root/$BACKFILL" 'needs: plan_releases' 'needs: pi_envoy_build' ;;
    dependency) mutate "$root/$BACKFILL" "$reserve_line" "$reserve_line"$'          bun install\n' ;;
    extra-job)
      job=extra
      printf '  extra:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: echo unexpected\n' >> "$root/$BACKFILL"
      ;;
  esac
  run_check "$root"
  check "$mutation refuses atomic planning" "$(is "$status" 1)"
  check "names the affected atomic job" "$(contains "$out" "^::error::$BACKFILL:[0-9]*: job '$job'")"
done
refuses "$BACKFILL" plan-tripwire-if $'      - run: .github/scripts/release-push.sh no-credential\n' \
  $'      - if: github.run_attempt == \'1\'\n        run: .github/scripts/release-push.sh no-credential\n' \
  "job 'plan_releases' runs dependency code (.*), so its tripwire step must carry no 'if:'"

echo "case: builds stay outside the production lock even when command patterns do not identify a build"
for mutation in lock permission secret tripwire; do
  root=$(fixture "main-build-$mutation")
  case "$mutation" in
    lock) mutate "$root/$RELEASE" $'  worker_image:\n' $'  worker_image:\n    concurrency: release-production\n' ;;
    permission) mutate "$root/$RELEASE" $'    permissions: &read_only\n      contents: read\n' $'    permissions: &read_only\n      contents: read\n      deployments: write\n' ;;
    secret) mutate "$root/$RELEASE" $'  worker_image:\n' $'  worker_image:\n    env:\n      TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n' ;;
    tripwire) mutate "$root/$RELEASE" $'      - run: echo build\n      - run: .github/scripts/release-push.sh no-credential\n' $'      - run: echo build\n' ;;
  esac
  run_check "$root"
  check "$mutation refuses unsafe main build" "$(is "$status" 1)"
  check "names the affected build job" "$(contains "$out" "^::error::$RELEASE:[0-9]*: job '.*build\\|^::error::$RELEASE:[0-9]*: job 'worker_image'")"
done

echo "case: each final signer holds its own queue and gates its public writes"
for workflow in "$WORKER" "$LISTENER" "$INFRA"; do
  case "$workflow" in
    "$WORKER") group=release-publish-worker ;;
    "$LISTENER") group=release-publish-listener ;;
    "$INFRA") group=release-publish-infra ;;
  esac
  for mutation in lock shared cancel queue guard outcome current dependency; do
    root=$(fixture "signer-$mutation-${workflow##*/}")
    case "$mutation" in
      lock) mutate "$root/$workflow" "group: $group" 'group: release-other' 1 ;;
      shared) mutate "$root/$workflow" "group: $group" 'group: release-production' 1 ;;
      cancel) mutate "$root/$workflow" 'cancel-in-progress: false' 'cancel-in-progress: true' 1 ;;
      queue) mutate "$root/$workflow" ', queue: max' '' 1 ;;
      guard) mutate "$root/$workflow" 'release-current-source.sh' 'missing-source.sh' 1 ;;
      outcome) mutate "$root/$workflow" "steps.source.outcome == 'success' && " '' 1 ;;
      current)
        if [ "$workflow" = "$WORKER" ]; then output=pi_envoy; else output=current; fi
        mutate "$root/$workflow" "steps.source.outputs.$output == 'true'" "steps.source.outputs.$output != 'false'" 1
        ;;
      dependency) mutate "$root/$workflow" $'      - id: source\n' $'      - id: source\n        env:\n          TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n' 1 ;;
    esac
    run_check "$root"
    check "$mutation refuses $workflow signer" "$(is "$status" 1)"
    check "names the signer job or write step" "$(contains "$out" "^::error::$workflow:[0-9]*: job 'publish'")"
  done
done

echo "case: one Claude guard protects Codex npm package"
root=$(fixture codex-source-gate)
mutate "$root/$WORKER" "steps.source.outputs.codex == 'true'" "steps.source.outputs.pi_envoy == 'true'" 1
run_check "$root"
check "refuses a Codex write behind another family's guard" "$(is "$status" 1)"
check "names the Codex publication" "$(contains "$out" "^::error::$WORKER:[0-9]*: job 'publish' step 'Publish Codex Envoy'")"

echo "case: one Cipher guard protects a Dispatch npm package"
root=$(fixture dispatch-source-gate)
mutate "$root/$WORKER" "steps.source.outputs.claude_code_dispatch == 'true'" "steps.source.outputs.pi_cipher == 'true'" 1
run_check "$root"
check "refuses a Dispatch write behind another family's guard" "$(is "$status" 1)"
check "names the Dispatch publication" "$(contains "$out" "^::error::$WORKER:[0-9]*: job 'publish' step 'Publish Claude Code Dispatch'")"

echo "case: provider concurrency and credential boundary remain native"
for mutation in concurrency secret scope; do
  root=$(fixture "provider-boundary-$mutation")
  case "$mutation" in
    concurrency) mutate "$root/$PROVIDER" 'group: aws-provider-release' 'group: other' ;;
    secret) mutate "$root/$PROVIDER" $'  reserve:\n' $'  reserve:\n    env:\n      TERMS: ${{ secrets.PRIVATE_NAME_TERMS }}\n' ;;
    scope) mutate "$root/$PROVIDER" $'  reserve:\n' $'  reserve:\n    environment: release\n' ;;
  esac
  run_check "$root"
  check "$mutation refuses provider boundary drift" "$(is "$status" 1)"
  check "names provider concurrency or reservation" "$(contains "$out" "^::error::$PROVIDER:[0-9]*: .*provider\\|^::error::$PROVIDER:[0-9]*: job 'reserve'")"
done

echo "case: commit-only Listener writes retain their empty-version route"
root=$(fixture listener-commit-only-gate)
for occurrence in 1 2; do
  mutate "$root/$LISTENER" "if: steps.source.outcome == 'success' && steps.source.outputs.current == 'true'" \
    "if: inputs.version == '' || (steps.source.outcome == 'success' && steps.source.outputs.current == 'true')" 1
done
run_check "$root"
check "accepts guarded versioned and unversioned commit publication" "$(is "$status" 0)"
mutate "$root/$LISTENER" "steps.source.outcome == 'success' && " '' 1
run_check "$root"
check "refuses the reserved route without a successful guard" "$(is "$status" 1)"
check "names the Listener write" "$(contains "$out" "^::error::$LISTENER:[0-9]*: job 'publish' step 'Advance latest image'")"

echo "case: NATS publication runs before and independently of versioned infrastructure checks"
root=$(fixture infra-nats-before-source)
mutate "$root/$INFRA" $'      - id: source\n' \
  $'      - name: Push the NATS image\n        if: inputs.nats_digest != \'\'\n        run: skopeo copy --all oci:nats "docker://$NATS_IMAGE:nats-hub-sha-$GITHUB_SHA"\n      - uses: actions/attest-build-provenance@3d3c42e5aac5ba805825da76410c181273ba90b1\n        if: inputs.nats_digest != \'\'\n        with:\n          subject-name: ${{ env.NATS_IMAGE }}\n          subject-digest: ${{ inputs.nats_digest }}\n      - id: source\n'
run_check "$root"
check "accepts independent NATS writes before the source guard" "$(is "$status" 0)"
mutate "$root/$INFRA" 'run: skopeo copy --all oci:nats "docker://$NATS_IMAGE:nats-hub-sha-$GITHUB_SHA"' \
  'run: gh release create "envoy-infra-v$VERSION"'
run_check "$root"
check "refuses a versioned write disguised as an early NATS step" "$(is "$status" 1)"
check "names the early public write" "$(contains "$out" "^::error::$INFRA:[0-9]*: job 'publish' step 'Push the NATS image'")"

echo "case: only a planned push can publish and attest the PostgreSQL fixture at its commit tag"
infra_call=$' && needs.plan_and_reserve.result == \'success\'\n    uses: ./.github/workflows/release-envoy-infra.yaml\n'
refuses "$RELEASE" postgres-no-plan "$infra_call" $'\n    uses: ./.github/workflows/release-envoy-infra.yaml\n' \
  "job 'infra_publish' top-level condition lacks needs.plan_and_reserve.result == 'success'"
refuses "$RELEASE" postgres-manual "github.event_name == 'push'$infra_call" "github.event_name == 'workflow_dispatch'$infra_call" \
  "job 'infra_publish' top-level condition lacks github.event_name"
refuses "$RELEASE" postgres-wrong-build 'needs.postgres_fixture_build.outputs.digest' 'needs.nats_hub_build.outputs.digest' \
  "job 'infra_publish' must forward"
refuses "$INFRA" postgres-queued $'  publish_postgres:\n' \
  $'  publish_postgres:\n    concurrency: {group: release-production, cancel-in-progress: false, queue: max}\n' \
  "job 'publish_postgres' must hold no queue"
refuses "$INFRA" postgres-masked '  publish_postgres:' $'  publish_postgres:\n    continue-on-error: true' \
  "job 'publish_postgres' must fail independently"
refuses "$INFRA" postgres-after-infra '  publish_postgres:' $'  publish_postgres:\n    needs: publish' \
  "job 'publish_postgres' must fail independently"
refuses "$INFRA" postgres-writable $'      contents: read\n      packages: write' $'      contents: write\n      packages: write' \
  "job 'publish_postgres' must retain"
refuses "$INFRA" postgres-not-main "github.ref == 'refs/heads/main'" "github.ref != ''" \
  "job 'publish_postgres' top-level condition lacks github.ref"
refuses "$INFRA" postgres-no-digest "inputs.postgres_digest != '' && " '' \
  "job 'publish_postgres' step 'Push the PostgreSQL fixture image'" 1
refuses "$INFRA" postgres-unguarded "steps.postgres.outcome == 'success' && " '' \
  "job 'publish_postgres' step 'Push the PostgreSQL fixture image'" 1
refuses "$INFRA" postgres-tag "postgres-fixture-sha-\$GITHUB_SHA" "postgres-fixture-sha-\$VERSION" \
  "job 'publish_postgres' step 'Push the PostgreSQL fixture image'"
refuses "$INFRA" postgres-destination 'ghcr.io/cybermonklabs/legion/ci' 'ghcr.io/example/other' \
  "job 'publish_postgres' step 'Push the PostgreSQL fixture image'"
refuses "$INFRA" postgres-wrong-digest "POSTGRES_DIGEST: \${{ inputs.postgres_digest }}" "POSTGRES_DIGEST: \${{ inputs.nats_digest }}" \
  "job 'publish_postgres' step 'Push the PostgreSQL fixture image'"
refuses "$INFRA" postgres-wrong-subject "subject-name: \${{ env.POSTGRES_IMAGE }}" "subject-name: \${{ env.NATS_IMAGE }}" \
  "job 'publish_postgres' step 'Attest the PostgreSQL fixture'"
refuses "$INFRA" postgres-wrong-attestation "subject-digest: \${{ inputs.postgres_digest }}" "subject-digest: \${{ inputs.nats_digest }}" \
  "job 'publish_postgres' step 'Attest the PostgreSQL fixture'"

echo "case: a signer's queue belongs to its job 'publish' alone, and release-publish-legion to the worker's publish_worker"
refuses "$PROVIDER" provider-signer-queue 'group: release-production' 'group: release-publish-infra' \
  "job 'reserve' must not hold a signer's queue"
legion_queue='concurrency: {group: release-publish-legion, cancel-in-progress: false, queue: max}'
legion_rule="job 'publish_worker' must hold release-publish-legion with cancel-in-progress: false and queue: max"
refuses "$WORKER" legion-queue-missing $'    '"$legion_queue"$'\n' '' "$legion_rule"
refuses "$WORKER" legion-queue-worker-signer "$legion_queue" "${legion_queue/legion,/worker,}" "$legion_rule"
per_run=$'\'release-publish-legion-${{ github.run_id }}\','
refuses "$WORKER" legion-queue-per-run "$legion_queue" "${legion_queue/release-publish-legion,/$per_run}" "$legion_rule"
refuses "$WORKER" legion-queue-single "$legion_queue" "${legion_queue/, queue: max/}" "$legion_rule"
refuses "$WORKER" legion-queue-cancels "$legion_queue" "${legion_queue/false/true}" "$legion_rule"
refuses "$WORKER" legion-queue-in-publish $'    concurrency: {group: release-publish-worker, cancel-in-progress: false, queue: max}\n' \
  $'    concurrency: {group: release-publish-legion, cancel-in-progress: false, queue: max}\n' \
  "job 'publish' must hold release-publish-worker"
refuses "$LISTENER" legion-queue-elsewhere $'  publish_indexes:\n' $'  publish_indexes:\n    '"$legion_queue"$'\n' \
  "job 'publish_indexes' must not hold a signer's queue"

echo "case: the signer jobs outside the signer's queue write only what their commit or version fixes, behind their own guard"
refuses "$WORKER" worker-unqueued-npm 'run: skopeo copy --all --preserve-digests oci:worker "docker://$WORKER_IMAGE:sha-${GITHUB_SHA::12}"' \
  $'run: \'"$GITHUB_WORKSPACE/.github/scripts/release-publish-npm.sh" @sjawhar/pi-envoy 1.0.0 package.tgz\'' \
  "job 'publish_worker' step 'Push the worker commit tag' moves a shared name"
refuses "$LISTENER" listener-unqueued-latest '"$IMAGE" amd64.oci.tar' '"$IMAGE:latest" amd64.oci.tar' \
  "job 'publish_indexes' step 'Publish the commit index' moves a shared name"
refuses "$WORKER" worker-unqueued-unguarded "steps.source.outcome == 'success' && " '' \
  "job 'publish_worker' step 'Push the worker commit tag' must follow the source guard" 11
refuses "$WORKER" worker-unqueued-family 'release-current-source.sh" legion-v --tag "legion-v$LEGION"' \
  'release-current-source.sh" pi-envoy-v --tag "pi-envoy-v$PI_ENVOY"' \
  "job 'publish_worker' step 'source' must run the checkout's read-only exact-tag guard" 2
refuses "$LISTENER" listener-unqueued-writable $'      contents: read\n      packages: write\n' $'      contents: write\n      packages: write\n' \
  "job 'publish_indexes' must retain the release environment, its exact scopes and no cache"
refuses "$WORKER" worker-unqueued-first $'    needs: publish\n' '' \
  "job 'publish_worker' must need job 'publish'"
refuses "$LISTENER" listener-queued-first 'needs: [docker_push, publish_indexes]' 'needs: docker_push' \
  "job 'publish' must need job 'publish_indexes'"
refuses "$LISTENER" listener-queued-no-digest " && needs.publish_indexes.outputs.digest != ''" '' \
  "job 'publish' must need job 'publish_indexes' and require its success and its digest"
refuses "$WORKER" worker-unqueued-cancelled '!cancelled() && needs.publish.outputs.worker' 'needs.publish.outputs.worker' \
  "job 'publish_worker' must need job 'publish', run after its failed steps"
refuses "$WORKER" worker-unqueued-recheck " && steps.legion_source.outputs.current == 'true'" '' \
  "job 'publish_worker' step 'Publish Legion' must require steps.legion_source.outputs.current"
refuses "$WORKER" worker-unqueued-recheck-id $'      - id: legion_source\n' $'      - name: Check the source again\n' \
  "job 'publish_worker' step 'Check the source again' reads the source guard again and needs an id"
refuses "$LISTENER" listener-unqueued-latest-input \
  $'        run: \'"$GITHUB_WORKSPACE/.github/scripts/release-publish-index.sh" "$IMAGE" amd64.oci.tar arm64.oci.tar >> "$GITHUB_OUTPUT"\'' \
  $'        uses: docker/build-push-action@3d3c42e5aac5ba805825da76410c181273ba90b1\n        with:\n          push: true\n          tags: ghcr.io/example/listener:latest' \
  "job 'publish_indexes' step 'Publish the commit index' moves a shared name"

echo "part $part_n/$part_k made $part_runs of $check_runs check runs"
if ((part_runs == 0)); then lib_check "part $part_n/$part_k makes at least one check run" false; fi
summary "check-release-credentials.sh"
