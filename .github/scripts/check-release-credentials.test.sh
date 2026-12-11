#!/usr/bin/env bash
# Tests for `check-release-credentials.sh`: a job of the three release workflows, the Dispatch grant
# backfill or the image candidate promoter that holds a
# credential runs no dependency code, uses only allow-listed actions, restores no cache and holds
# the deploy key only in the env of a step that runs the one push command (a release's push-tag);
# a job that runs dependency code holds no credential, packages: write among them, and ends in the
# no-credential tripwire; every checkout persists no credential, and a checkout comes before the
# step that runs release-push.sh;
# a step's local composite actions are read once each per walk, and one outside the checkout is
# refused, never read;
# release_publish stays in its concurrency group; a job condition downstream of a skippable job
# calls `always()` and tests the result of every job whose outputs it reads; and a job of the
# workflow_run promoter checks out nothing and admits only another branch's run of this repository
# from a dispatch. The check is a tripwire over named patterns (the commands,
# actions and paths its lists hold), not a proof that no other code runs, and these cases exercise
# those patterns, on each side of each line.
#
# Each case builds a miniature repository under a temporary directory, with the real script and
# the shell_commands.py and workflow_conditions.py modules it imports symlinked into it and the five
# workflows written green, and mutates one file.
# The shell-context rows are SemanticCase data: each gives the raw parser's, dependency
# classification's, deploy-key permission's and the before-checkout rule's own expected result.
# The rows run first through those real functions in process (the check's definitions loaded,
# never its workflow loop; one structured record names each failing row and reader), then through
# the miniature repositories.
#
# Run from anywhere: .github/scripts/check-release-credentials.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-release-credentials.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name>: a tree with the script and its two modules linked in and the five green workflows
# written. Echoes its root.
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
LISTENER=.github/workflows/release-envoy-listener.yaml
INFRA=.github/workflows/release-envoy-infra.yaml
CANDIDATE=.github/workflows/image-candidate.yaml
BACKFILL=.github/workflows/dispatch-grant-backfill.yaml

# write_green <workflows dir>: the five workflows in a shape every rule passes, not a copy of the
# real files. release.yaml: a build job (install, setup-bun, a `go build` behind `&&`,
# install-changie, `release-push.sh fold-notes`, upload, tripwire) with an `if:` of its own, two
# credentialed publish jobs (setup-node, `npm publish` of the handed tarball, the tag push and a
# GitHub release) whose `if:` calls `always()` and tests the result of the build whose outputs it
# reads, a plain job that checks out and runs no dependency code, and a reusable-workflow call
# with no steps and no `if:`. pi_legion_publish needing pi_envoy_publish and testing its result is a generic rule-5
# shape, a chain of skippable jobs, which the if-two-needs-one-result and if-steps-less-job cases
# below mutate; the real release.yaml publishes every package from one job. The listener: a docker
# build job (contents: read, a build-push to an OCI archive, upload, tripwire), a docker_push job
# on main (`packages: write`, download, login, skopeo) and release_publish in its concurrency
# group, with `docker buildx imagetools create`. Infra: a build job (install-pulumi, `pulumi
# package get-schema`, tripwire) and a publish job. The notes names job reads the term list from
# the `release` Environment and scans the notes without running dependency code. The backfill: a
# render job (contents: read, setup-go, `go run`, upload, tripwire) and an upload job
# (`contents: write`, a sparse checkout, download, `gh release download` and `release-push.sh
# add-asset`) whose `if:` calls `always()` and tests render's result.
# The promoter: one workflow_run job holding `packages: write` that checks out nothing, whose
# `if:` admits only another branch's run of this repository from a dispatch,
# and that downloads that run's archive, logs in, and pushes it with skopeo and imagetools.
write_green() {
  local dir=$1
  cat > "$dir/release.yaml" <<'YAML'
name: Release Packages
on:
  push:
    branches: [main]
permissions: {}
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
        run: .github/scripts/release-push.sh fold-notes 1.2.3 "$RUNNER_TEMP/notes" packages/pi-envoy pi-envoy-v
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
      - name: Push tag
        env:
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
          TAG: ${{ steps.handed.outputs.tag }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"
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
      - name: Push tag
        env:
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
          TAG: ${{ steps.handed.outputs.tag }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"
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
  worker_image:
    needs: [pi_legion_publish]
    uses: ./.github/workflows/worker-image.yaml
    permissions:
      contents: read
      packages: write
      id-token: write
      attestations: write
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
YAML
  cat > "$dir/release-envoy-listener.yaml" <<'YAML'
name: Release Envoy Listener
on:
  push:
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
    if: needs.ref.outputs.main == 'true'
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
    concurrency:
      group: release-envoy-listener
      cancel-in-progress: false
      queue: max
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
      - name: Tag release
        env:
          TAG: legion-envoy-v1.0.0
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
        run: |
          git tag "$TAG"
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"
YAML
  cat > "$dir/release-envoy-infra.yaml" <<'YAML'
name: Release envoy-infra
on:
  push:
    branches: [main]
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
      - name: Tag release
        env:
          TAG: envoy-infra-v1.0.0
          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"
      - uses: actions/attest-build-provenance@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          subject-path: assets/*.tar.gz
      - name: Create GitHub release
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" release "$TAG" "envoy-infra v1" assets/*.tar.gz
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
  cat > "$dir/image-candidate.yaml" <<'YAML'
name: Image Candidate
on:
  workflow_run:
    workflows: [Release Envoy Listener]
    types: [completed]
permissions: {}
jobs:
  listener:
    if: >-
      github.event.workflow_run.name == 'Release Envoy Listener' &&
      github.event.workflow_run.conclusion == 'success' &&
      github.event.workflow_run.head_repository.full_name == github.repository &&
      github.event.workflow_run.head_branch != github.event.repository.default_branch &&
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
      - name: Push the candidate
        env:
          HEAD_SHA: ${{ github.event.workflow_run.head_sha }}
        run: |
          skopeo copy --all --preserve-digests "oci-archive:$RUNNER_TEMP/oci/envoy.oci.tar" "docker://ghcr.io/cybermonklabs/legion/envoy@$DIGEST"
          docker buildx imagetools create --tag "ghcr.io/cybermonklabs/legion/envoy:$HEAD_SHA" "ghcr.io/cybermonklabs/legion/envoy@$DIGEST"
YAML
}

add_publish_step() {
  mutate "$1/$RELEASE" $'      - name: Publish to npm\n' "$2"$'      - name: Publish to npm\n' 1
}

# add_push_tag_step <root> <name> <run lines>: add_publish_step of a step that holds the deploy key,
# whose `run:` is the given lines (each indented ten spaces, newline-ended) and then the push-tag
# call that allows the key there, so the check's verdict rests on the lines alone.
add_push_tag_step() {
  add_publish_step "$1" "      - name: $2"$'\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: |\n'"$3"$'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"\n'
}

echo "case: the five workflows in a shape every rule passes"
root=$(fixture green)
run_check "$root"
check "exits 0" "$(is "$status" 0)"
check "says what it covered" \
  "$(contains "$out" 'check-release-credentials: 7 credentialed job(s) and 4 build job(s) across 5 workflows keep credentials out of jobs that run dependency code')"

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

# Rule 6, on each side of its line: the same step before and after its job's checkout, at each of
# the three paths that name the one script (the checkout's own path behind $GITHUB_WORKSPACE, the
# only form of it that is no dependency code, and two that are no scripts/ path), and twice in one
# job. The script it runs is in the checkout, so before it the step exits 127, which is what left
# every legion release's "## Worker image" section unwritten.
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

# Rule 6 reads each step before the checkout by the commands its run: executes: a release-push.sh
# an echo prints is no call, one after a substitution and a separator is, and a run: the
# tokeniser cannot read to its end may hold one, so it is refused.
echo "case: before the checkout, a printed release-push.sh is no call, and one after a substitution and a separator is"
root=$(fixture release-push-printed-before-checkout)
mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA"$'\n' $'      - name: Say what comes next\n        run: echo "release-push.sh tagged pi-envoy-v"\n'"      - uses: actions/checkout@$SHA"$'\n' 2
run_check "$root"
check "a printed call: exits 0" "$(is "$status" 0)"
root=$(fixture release-push-resumed-before-checkout)
mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA"$'\n' $'      - name: Read the tag\n        run: echo "$(date)"; release-push.sh tagged pi-envoy-v\n'"      - uses: actions/checkout@$SHA"$'\n' 2
run_check "$root"
check "a call after a substitution and a separator: exits 1" "$(is "$status" 1)"
check "names the step at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Read the tag$'): job 'pi_envoy_publish' step 'Read the tag' runs .github/scripts/release-push.sh, but no actions/checkout")"
root=$(fixture unread-before-checkout)
mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA"$'\n' $'      - name: Leave a quote open\n        run: echo "never closed\n'"      - uses: actions/checkout@$SHA"$'\n' 2
run_check "$root"
check "a run: it cannot read to its end: exits 1" "$(is "$status" 1)"
check "refused as a step that may run the script before the checkout" \
  "$(contains "$out" "job 'pi_envoy_publish' step 'Leave a quote open'.*\\[unterminated\\].*before any actions/checkout")"

echo "case: the deploy key as a checkout's ssh-key"
root=$(fixture ssh-key)
mutate "$root/$RELEASE" $'          persist-credentials: false\n' $'          persist-credentials: false\n          ssh-key: ${{ secrets.DEPLOY_KEY }}\n' 2
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the site at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" 'ssh-key:'): job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'actions/checkout@$SHA' with.ssh-key; the deploy key may appear only as 'DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}' in the env of a step whose run calls release-push.sh push-tag\$")"

echo "case: the deploy key in a job-level env"
root=$(fixture job-env-key)
mutate "$root/$RELEASE" $'    cache-mode: none\n' $'    cache-mode: none\n    env:\n      DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the site" "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at env.DEPLOY_KEY;")"

echo "case: the deploy key in the env of a step that runs release-push.sh release"
root=$(fixture release-step-key)
add_publish_step "$root" $'      - name: Create GitHub release\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: .github/scripts/release-push.sh release "$TAG" "Pi Envoy v1" "tarball/$FILE"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step" "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Create GitHub release' env.DEPLOY_KEY;")"

echo "case: the deploy key under another env key of a push-tag step"
root=$(fixture other-env-key)
mutate "$root/$RELEASE" $'          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' $'          OTHER_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG:' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the key" "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Push tag' env.OTHER_KEY;")"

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
# The token of a job that runs bun install pushes to every package the repository may write, so it
# may hold packages: write no more than any other write scope: only a push job that runs no
# dependency code holds it.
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
mutate "$root/$RELEASE" $'permissions: {}\n' $'permissions:\n  contents: write\n'
mutate "$root/$RELEASE" $'    permissions:\n      contents: read\n' '' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the inherited scope at the workflow's permissions line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^permissions:$'): job 'pi_envoy_build' runs dependency code (.*), but holds 'contents: write' through the workflow's permissions, having none of its own")"

echo "case: a build job with no permissions block in a workflow with none"
root=$(fixture build-no-permissions-anywhere)
mutate "$root/$RELEASE" $'permissions: {}\n' ''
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

echo "case: release_publish with cancel-in-progress: true"
root=$(fixture cancel-true)
mutate "$root/$LISTENER" $'      cancel-in-progress: false\n' $'      cancel-in-progress: true\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the concurrency at its line" \
  "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^    concurrency:$'): job 'release_publish' must run in concurrency group 'release-envoy-listener' with 'cancel-in-progress: false', the boolean, and 'queue: max' (found concurrency: {\"group\": \"release-envoy-listener\", \"cancel-in-progress\": true, \"queue\": \"max\"})")"

echo "case: release_publish without queue: max"
root=$(fixture no-queue)
mutate "$root/$LISTENER" $'      queue: max\n' ''
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the concurrency at its line" \
  "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^    concurrency:$'): job 'release_publish' must run in concurrency group 'release-envoy-listener' with 'cancel-in-progress: false', the boolean, and 'queue: max' (found concurrency: {\"group\": \"release-envoy-listener\", \"cancel-in-progress\": false})")"

echo "case: release_publish with queue: single"
root=$(fixture queue-single)
mutate "$root/$LISTENER" $'      queue: max\n' $'      queue: single\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names what it found" "$(contains "$out" "job 'release_publish' must run in concurrency group .*(found concurrency: {\"group\": \"release-envoy-listener\", \"cancel-in-progress\": false, \"queue\": \"single\"})")"

echo "case: release_publish without concurrency"
root=$(fixture no-concurrency)
mutate "$root/$LISTENER" $'    concurrency:\n      group: release-envoy-listener\n      cancel-in-progress: false\n      queue: max\n' ''
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at its line" \
  "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^  release_publish:$'): job 'release_publish' must run in concurrency group .*(found concurrency: null)")"

echo "case: release_publish in another group"
root=$(fixture other-group)
mutate "$root/$LISTENER" $'      group: release-envoy-listener\n' $'      group: release-${{ github.ref }}\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the group" "$(contains "$out" "job 'release_publish' must run in concurrency group 'release-envoy-listener'.*(found concurrency: {\"group\": \"release-\${{ github.ref }}\"")"

echo "case: no release_publish"
root=$(fixture no-release-publish)
mutate "$root/$LISTENER" $'  release_publish:\n' $'  publish:\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the missing job" "$(contains "$out" "^::error::$LISTENER:$(line_of "$root/$LISTENER" '^jobs:$'): no job 'release_publish'")"

candidate_branch=$'      github.event.workflow_run.head_branch != github.event.repository.default_branch &&\n'
candidate_events=$'      github.event.workflow_run.event == \'workflow_dispatch\'\n'
candidate_event_message="job 'listener' runs on workflow_run, so its if: must hold 'github.event.workflow_run.event == 'workflow_dispatch'' as a conjunct of its top level: only a dispatch's run builds the branch head its tag names (a pull request's run builds the merge ref), and no other event's run is a candidate"
candidate_one_expression_message="job 'listener' runs on workflow_run, but its if: has template text that is not exactly one complete \${{ }} expression with no text outside it"

echo "case: the promoter, which holds packages: write, runs bun"
# The control that this check reads the promoter at all: a dependency command in its job is caught
# here or nowhere.
root=$(fixture candidate-bun)
mutate "$root/$CANDIDATE" $'      - name: Push the candidate\n' $'      - name: Install\n        run: bun install\n      - name: Push the candidate\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step at its line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^      - name: Install$'): job 'listener' holds a credential, but step 'Install' runs 'bun'; dependency code runs only in a job that holds none")"

echo "case: the promoter checks out the run's head"
root=$(fixture candidate-checkout)
mutate "$root/$CANDIDATE" $'    steps:\n' $'    steps:\n      - uses: actions/checkout@'"$SHA"$'\n        with:\n          ref: ${{ github.event.workflow_run.head_sha }}\n          persist-credentials: false\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the checkout at its line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^      - uses: actions/checkout@'): job 'listener' step 'actions/checkout@$SHA' checks out a tree, but a job of a workflow_run workflow checks out nothing: the run it pushes from is data, and no code of it runs where the job's credentials are")"

echo "case: the promoter's if: admits the default branch"
root=$(fixture candidate-default-branch)
mutate "$root/$CANDIDATE" "$candidate_branch" ''
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the term it lacks at the if: line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^    if: >-$'): job 'listener' runs on workflow_run, so its if: must hold 'github.event.workflow_run.head_branch != github.event.repository.default_branch' as a conjunct of its top level: a run of the default branch publishes through its own release, never as a candidate")"

echo "case: the promoter's if: admits a pull request's run, which builds the merge ref and not the head its tag names"
root=$(fixture candidate-pull-request)
mutate "$root/$CANDIDATE" "$candidate_events" $'      (github.event.workflow_run.event == \'pull_request\' || github.event.workflow_run.event == \'workflow_dispatch\')\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the event term it lacks at the if: line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^    if: >-$'): $candidate_event_message")"

echo "case: the promoter's if: admits a merge group's run"
root=$(fixture candidate-merge-group)
mutate "$root/$CANDIDATE" "$candidate_events" $'      (github.event.workflow_run.event == \'workflow_dispatch\' || github.event.workflow_run.event == \'merge_group\')\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the event term it lacks" "$(contains "$out" "$candidate_event_message")"

echo "case: the promoter's if: joins a term with || at its top level"
root=$(fixture candidate-top-level-or)
mutate "$root/$CANDIDATE" "$candidate_events" "${candidate_events%$'\n'}"$' ||\n      github.event_name == \'workflow_run\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the ||" \
  "$(contains "$out" "job 'listener' runs on workflow_run, but its if: joins terms with || at its top level, so either side admits a run alone")"

echo "case: the promoter's if: with its terms in another order, in an expression"
root=$(fixture candidate-reordered)
mutate "$root/$CANDIDATE" "$candidate_branch" ''
mutate "$root/$CANDIDATE" "$candidate_events" $'      github.event.workflow_run.event == \'workflow_dispatch\' &&\n'"${candidate_branch%' &&'$'\n'}"$' }}\n'
mutate "$root/$CANDIDATE" $'    if: >-\n' $'    if: >-\n      ${{\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the promoter's if: combines separate template expressions instead of one condition"
root=$(fixture candidate-split-expressions)
mutate "$root/$CANDIDATE" $'    if: >-\n' $'    if: >-\n      ${{ true }} && ${{\n'
mutate "$root/$CANDIDATE" "$candidate_events" "${candidate_events%$'\n'}"$' }}\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the one-expression requirement at the if: line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^    if: >-$'): $candidate_one_expression_message")"
check "reports the refusal without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"

# An if: holding a ${{ is one expression only where one ${{ }} spans it from its first raw
# character to its last: GitHub formats the expression into anything outside it, and the string
# it makes is true whatever the expression says. The check reads the raw scalar as YAML gives it.
echo "case: the promoter's if: as one expression in a block scalar that keeps its trailing newline"
root=$(fixture candidate-block-newline)
mutate "$root/$CANDIDATE" $'    if: >-\n' $'    if: |\n      ${{\n'
mutate "$root/$CANDIDATE" "$candidate_events" "$candidate_events"$'      }}\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the one-expression requirement at the if: line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^    if: |$'): $candidate_one_expression_message")"
check "reports the refusal without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: the same block scalar stripping its trailing newline"
root=$(fixture candidate-block-stripped)
mutate "$root/$CANDIDATE" $'    if: >-\n' $'    if: |-\n      ${{\n'
mutate "$root/$CANDIDATE" "$candidate_events" "$candidate_events"$'      }}\n'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

# quoted_candidate_if <root> <open> <close>: the promoter's if: as one double-quoted YAML scalar,
# <open> before its terms and <close> after them, its lines folded into spaces.
quoted_candidate_if() {
  mutate "$1/$CANDIDATE" $'    if: >-\n' "    if: \"$2"$'\n'
  mutate "$1/$CANDIDATE" "$candidate_events" "${candidate_events%$'\n'} $3\""$'\n'
}

echo "case: the promoter's if: as one double-quoted expression"
root=$(fixture candidate-double-quoted)
quoted_candidate_if "$root" "\${{" '}}'
run_check "$root"
check "exits 0" "$(is "$status" 0)"

echo "case: the promoter's if: as one double-quoted expression with a space before its \${{"
root=$(fixture candidate-space-before)
quoted_candidate_if "$root" " \${{" '}}'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the one-expression requirement at the if: line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^    if: "'): $candidate_one_expression_message")"

echo "case: the promoter's if: as one double-quoted expression with a space after its }}"
root=$(fixture candidate-space-after)
quoted_candidate_if "$root" "\${{" '}} '
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the one-expression requirement at the if: line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^    if: "'): $candidate_one_expression_message")"

# GitHub finds a template in an if: before it reads any quote, so a quoted ${{ opens one in a
# condition written whole: the whole becomes a string, true whatever it says, or no expression.
echo "case: the promoter's if:, written whole, compares a quoted \${{"
root=$(fixture candidate-quoted-open)
mutate "$root/$CANDIDATE" "$candidate_events" $'      \'${{\' != \'\' &&\n'"$candidate_events"
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the one-expression requirement at the if: line" \
  "$(contains "$out" "^::error::$CANDIDATE:$(line_of "$root/$CANDIDATE" '^    if: >-$'): $candidate_one_expression_message")"
check "reports the refusal without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: the promoter's if:, written whole, compares a quoted }}"
root=$(fixture candidate-quoted-close)
mutate "$root/$CANDIDATE" "$candidate_events" $'      \'}}\' != \'\' &&\n'"$candidate_events"
run_check "$root"
check "exits 0: with no \${{ in it, GitHub reads the whole as one expression and the }} as quoted text" \
  "$(is "$status" 0)"

echo "case: the promoter's if: as one expression compares a quoted \${{"
root=$(fixture candidate-expression-quoted-open)
mutate "$root/$CANDIDATE" $'    if: >-\n' $'    if: >-\n      ${{\n'
mutate "$root/$CANDIDATE" "$candidate_events" $'      \'${{\' != \'\' &&\n'"${candidate_events%$'\n'}"$' }}\n'
run_check "$root"
check "exits 0: inside the one expression, the quoted \${{ is literal text" "$(is "$status" 0)"

envoy_if=$'    if: always() && needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
legion_if=$'    if: always() && needs.pi_legion_build.result == \'success\' && needs.pi_legion_build.outputs.skip != \'true\' && (needs.pi_envoy_publish.result == \'success\' || needs.pi_envoy_publish.result == \'skipped\')\n'

echo "case: a publish job's if: reads the build's outputs behind an implicit success() (the bug's shape)"
root=$(fixture if-implicit-success)
mutate "$root/$RELEASE" "$envoy_if" $'    if: needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the missing always() and the skippable ancestor at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_envoy_build.outputs.skip'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own; GitHub's implicit success() is then false whenever any job upstream was skipped, whatever this if: says, so the if: must call always() and test needs.<job>.result for each job it reads")"
check "reports that one problem only" "$(contains "$out" '^1 release credential problem(s)$')"

echo "case: a publish job's if: calls success() explicitly"
root=$(fixture if-explicit-success)
mutate "$root/$RELEASE" "$envoy_if" $'    if: success() && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the explicit success() is the implicit one: names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: success()'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: a publish job's if: tests the build's result, without always()"
root=$(fixture if-result-no-always)
mutate "$root/$RELEASE" "$envoy_if" $'    if: needs.pi_envoy_build.result == \'success\' && needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the result test decides nothing behind the implicit success(): names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_envoy_build.result'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: a publish job's if: tests the build's result only, reading no outputs"
root=$(fixture if-result-only)
mutate "$root/$RELEASE" "$envoy_if" $'    if: needs.pi_envoy_build.result == \'success\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_envoy_build.result'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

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
mutate "$root/$RELEASE" $'    needs: [pi_legion_publish]\n    uses: ./.github/workflows/worker-image.yaml\n' $'    needs: [pi_legion_publish]\n    if: needs.pi_legion_publish.outputs.version != \'\'\n    uses: ./.github/workflows/worker-image.yaml\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job and every skippable ancestor, at any distance, at the if's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: needs.pi_legion_publish.outputs.version'): job 'worker_image' has an if: that calls no always(), but jobs 'pi_envoy_build', 'pi_envoy_publish', 'pi_legion_publish' upstream of it through needs carry an if: of their own")"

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
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: true$'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

echo "case: a folded if: >- carrying the bug (the production shape)"
root=$(fixture if-folded)
mutate "$root/$RELEASE" "$envoy_if" $'    if: >-\n      needs.pi_envoy_build.result == \'success\' &&\n      needs.pi_envoy_build.outputs.skip != \'true\'\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job at the if: >- line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^    if: >-$'): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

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
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" "^    if: \"'always()' == "): job 'pi_envoy_publish' has an if: that calls no always(), but job 'pi_envoy_build' upstream of it through needs carries an if: of its own")"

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
# A bare, ./ or ../ path names whatever file sits there once a working-directory, the step's or
# the job's default, or a cd earlier in the run has moved the shell; a path behind
# $GITHUB_WORKSPACE, in either spelling, is the checkout's own wherever the shell stands.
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

# The two cd steps are written out whole: in a ${var/pattern/replacement}, Bash 5.2 reads an "&"
# in the replacement as the matched text.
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

# Python 3.12's realpath recurses once per link, so a long chain raises RecursionError.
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
# The runner removes a `..` as text before the kernel follows links (.NET's Path.GetFullPath), so
# `hop/../evil` is `evil`.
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

# The `..` removes the loop as text, so the step runs `evil`'s target outside the checkout.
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
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" 'PRIVATE_NAME_TERMS:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.PRIVATE_NAME_TERMS; a build job holds no secret but GITHUB_TOKEN")"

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
mutate "$root/$RELEASE" $'permissions: {}\n' $'permissions: {}\nenv:\n  DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the workflow's env for the build job at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^  DEPLOY_KEY:'): job 'pi_envoy_build' runs dependency code (.*), but its text names secrets.DEPLOY_KEY; a build job holds no secret but GITHUB_TOKEN")"
check "names the workflow's env for a credentialed job at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^  DEPLOY_KEY:'): job 'pi_envoy_publish' names secrets.DEPLOY_KEY at the workflow's env.DEPLOY_KEY; the deploy key may appear only as 'DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}' in the env of a step whose run calls release-push.sh push-tag\$")"
check "names the workflow's env for the other credentialed job too" \
  "$(contains "$out" "job 'pi_legion_publish' names secrets.DEPLOY_KEY at the workflow's env.DEPLOY_KEY;")"
check "the plain job, credentialed through the workflow's env, must set cache-mode: none" \
  "$(contains "$out" "job 'changes' holds a credential, so it must set 'cache-mode: none'")"

echo "case: a workflow-level defaults.run.shell that is an interpreter"
root=$(fixture workflow-shell-python)
mutate "$root/$RELEASE" $'permissions: {}\n' $'permissions: {}\ndefaults:\n  run:\n    shell: python\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
for step in 'Check the hand-over' 'Publish to npm' 'Push tag' 'Create GitHub release'; do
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
for step in 'Check the hand-over' 'Publish to npm' 'Push tag' 'Create GitHub release'; do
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
  "$(contains "$out" "job 'pi_legion_publish' names secrets.DEPLOY_KEY at step 'Push tag' env.deploy_key;")"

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
mutate "$root/$RELEASE" $'permissions: {}\n' $'permissions: {}\ndefaults:\n  run:\n    shell: python\n'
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
add_publish_step "$root" $'      - name: Install behind a comment\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: |\n          # keep the toolchain pinned \\\n          bun install --frozen-lockfile\n          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"\n      - name: Install behind an escaped backslash\n        run: |\n          printf \'x\' \\\\\n          bun install\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command under a comment's trailing backslash" "$(contains "$out" "step 'Install behind a comment' runs 'bun'")"
check "names the command under an escaped backslash" "$(contains "$out" "step 'Install behind an escaped backslash' runs 'bun'")"

echo "case: a comment after a separator, ending in a backslash, continues nothing"
root=$(fixture separator-comment)
add_publish_step "$root" $'      - name: Push tag behind a comment\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: |\n          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG" ;# keep the toolchain pinned \\\n          bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command under the comment's trailing backslash" "$(contains "$out" "step 'Push tag behind a comment' runs 'bun'")"

echo "case: a quote carries across newlines, so a # opening its second line is no comment"
root=$(fixture quoted-newline)
add_push_tag_step "$root" 'Install after a quoted note' $'          notes=\'Release notes:\n          # keep the toolchain pinned\' ; bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command after the closing quote" "$(contains "$out" "step 'Install after a quoted note' runs 'bun'")"

echo "case: an escaped space before a #, or a continuation gluing a # to a word, makes no comment"
root=$(fixture escaped-hash)
add_push_tag_step "$root" 'Escaped space' $'          echo a\\ #; bun install --frozen-lockfile\n'
add_push_tag_step "$root" 'Glued hash' $'          echo a\\\n          #;bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command after an escaped space and a #" "$(contains "$out" "step 'Escaped space' runs 'bun'")"
check "names the command after a glued #" "$(contains "$out" "step 'Glued hash' runs 'bun'")"

echo "case: an odd run of backslashes before a newline continues the command"
root=$(fixture odd-backslashes)
add_push_tag_step "$root" 'Three backslashes' $'          printf \'x\' \\\\\\\n            bun\n'
run_check "$root"
check "exits 0: the bun on the next line is printf's argument" "$(is "$status" 0)"

echo "case: a # inside a word, in \${#x} or in a string that resumes behind \$(…) is no comment"
root=$(fixture hash-in-word)
add_push_tag_step "$root" 'Resumed string' $'          echo "$(date) # not a comment"; bun install --frozen-lockfile\n'
add_push_tag_step "$root" 'Length expansion' $'          echo ${#x}; bun install --frozen-lockfile\n'
add_push_tag_step "$root" 'Hash mid-word' $'          echo a#b; bun install --frozen-lockfile\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command after a string that resumes behind \$(…)" "$(contains "$out" "step 'Resumed string' runs 'bun'")"
check "names the command after \${#x}" "$(contains "$out" "step 'Length expansion' runs 'bun'")"
check "names the command after a#b" "$(contains "$out" "step 'Hash mid-word' runs 'bun'")"

echo "case: a command name or a separator inside a string is text"
root=$(fixture quoted-text)
add_push_tag_step "$root" 'Quoted bun' $'          echo "bun install"\n'
add_push_tag_step "$root" 'Quoted separator' $'          echo "a; bun install"\n'
run_check "$root"
check "exits 0: bun inside a string runs nothing" "$(is "$status" 0)"

echo "case: a command substitution, by \$(…) or backticks, is a command of its own"
root=$(fixture substitution)
add_push_tag_step "$root" 'Dollar paren' $'          x=$(bun install)\n'
add_push_tag_step "$root" 'Backticks' $'          y=`bun install`\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command inside \$(…)" "$(contains "$out" "step 'Dollar paren' runs 'bun'")"
check "names the command inside backticks" "$(contains "$out" "step 'Backticks' runs 'bun'")"

# A substitution's close resumes the command it stands in, so the words after it are that
# command's arguments: an echo's here, which run nothing. The commands a substitution, a nested or
# a process substitution holds, and one after a separator, still run.
echo "case: words after a substitution stay the arguments of the command it is part of"
root=$(fixture resumed-arguments)
add_push_tag_step "$root" 'Resumed after a substitution' $'          echo "$(date)" bun install\n'
add_push_tag_step "$root" 'Resumed inside a word' $'          echo "$(date)go" list\n'
run_check "$root"
check "exits 0: bun and go there are echo's arguments" "$(is "$status" 0)"
check "names neither step" "$(is "$(contains "$out" "step 'Resumed")" false)"

echo "case: a nested substitution, a process substitution and a command after a separator still run"
root=$(fixture substitution-forms)
add_push_tag_step "$root" 'Nested substitution' $'          echo "$(echo "$(bun install)")"\n'
add_push_tag_step "$root" 'Process substitution' $'          diff <(bun pm ls) /dev/null\n'
add_push_tag_step "$root" 'After a separator' $'          echo "$(date)"; bun install\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command a nested substitution runs" "$(contains "$out" "step 'Nested substitution' runs 'bun'")"
check "names the command a process substitution runs" "$(contains "$out" "step 'Process substitution' runs 'bun'")"
check "names the command after the separator" "$(contains "$out" "step 'After a separator' runs 'bun'")"

echo "case: a push-tag that follows a substitution as an echo's argument allows no deploy key"
root=$(fixture push-tag-resumed)
mutate "$root/$RELEASE" $'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"\n' $'          echo "$(date)" "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "refuses the deploy key in that step" \
  "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Push tag' env.DEPLOY_KEY")"

# The whole run: is read at once, so a quote that spans lines is data, and a command after its
# close runs; a quoted here-document is data whose quotes leave nothing open after it, and an
# unquoted one's substitutions run.
echo "case: a quote across lines is data, and a command after its close runs"
root=$(fixture cross-line-printed)
add_push_tag_step "$root" 'Printed across lines' $'          echo "first line\n          bun install"\n'
run_check "$root"
check "exits 0: bun inside the quote runs nothing" "$(is "$status" 0)"
root=$(fixture cross-line-run)
add_push_tag_step "$root" 'Run after the close' $'          echo "first line\n          second line"; bun install\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the command after the quote's close" "$(contains "$out" "step 'Run after the close' runs 'bun'")"

echo "case: a quoted here-document is data, its apostrophe hides no command after it, and an unquoted one's substitution runs"
root=$(fixture heredoc-apostrophe)
add_push_tag_step "$root" 'After a quoted here-document' $'          cat <<\'EOF2\'\n          it\'s data\n          EOF2\n          go build ./...\n'
run_check "$root"
check "the go build after it: exits 1" "$(is "$status" 1)"
check "names go" "$(contains "$out" "step 'After a quoted here-document' runs 'go'")"
root=$(fixture heredoc-quoted)
add_push_tag_step "$root" 'Quoted here-document' $'          cat <<\'EOF\'\n          $(bun install)\n          EOF\n'
run_check "$root"
check "a substitution in a quoted body: exits 0" "$(is "$status" 0)"
root=$(fixture heredoc-unquoted)
add_push_tag_step "$root" 'Unquoted here-document' $'          cat <<EOF\n          $(bun install)\n          EOF\n'
run_check "$root"
check "a substitution in an unquoted body: exits 1" "$(is "$status" 1)"
check "names bun" "$(contains "$out" "step 'Unquoted here-document' runs 'bun'")"

# Exercise the real workflow decisions, not a second token reader. Each row names every reader's
# own expected result: the raw reader raises its typed refusal, and dependency classification,
# deploy-key permission and the before-checkout rule each keep their own policy. A refusal is
# dependency code, grants no deploy-key permission and is refused before the checkout; supported
# data stays harmless, and nested executable code is still dependency code.
echo "case: shell contexts reach all three credential decisions"
rows_status=0
rows_out=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - "$work/shell-contexts" "$check_script" <<'PY'
# SemanticCase rows: credential policy
# Each row gives every reader's own expected result. raw is commands_of, which raises a typed
# refusal (None asks only that it reads without one). dependency is dependency_code: the commands
# it names as dependency code, by name, or its typed refusal. deploy_key is deploy_key_allowed for
# a step that holds the key and runs the script, followed by the push unless the script holds it.
# checkout is rule 6 for the script in a step before any checkout: nothing, a release-push.sh
# call, or its typed refusal. These scripts are only classified; no fixture executes one.
import json
import re
import sys
from dataclasses import dataclass
from pathlib import Path

KINDS = ("unterminated", "stdin", "dynamic", "unsupported")
PUSH = '"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"'
CALLS = "release-push.sh before the checkout"


@dataclass(frozen=True)
class Refuses:
    kind: str


@dataclass(frozen=True)
class Runs:
    """The dependency commands dependency_code names; none for a step that runs none."""
    names: tuple = ()


@dataclass(frozen=True)
class Records:
    records: tuple


@dataclass(frozen=True)
class SemanticCase:
    label: str
    script: str
    raw: object
    dependency: object
    deploy_key: bool
    checkout: object
    push: bool = True


def dependency(label, script, *names):
    return SemanticCase(label, script, None, Runs(names or ("bun",)), True, None)


def data(label, script, checkout=None):
    return SemanticCase(label, script, None, Runs(), True, checkout)


def refusal(label, script, kind):
    assert kind in KINDS, kind
    return SemanticCase(label, script, Refuses(kind), Refuses(kind), False, Refuses(kind))


def holds_push(label, script, deploy_key, dependency=Runs(), checkout=CALLS):
    """A script that holds the push itself: the deploy-key reader reads it as written."""
    raw = dependency if isinstance(dependency, Refuses) else None
    return SemanticCase(label, script, raw, dependency, deploy_key, checkout, push=False)


rows = [
    dependency("ansi-quote", "printf $'x\\'y\\n'\nbun install\necho it\\'s"),
    dependency("ansi-executable", "$'\\x62\\x75\\x6e' install"),
    data("ansi-data", "printf $'one\\ttwo\\n'"),
    dependency("case", 'v="$(case $m in a) bun install ;; b|c) bun pm ls ;; esac)"'),
    data("case-data", "case bun in bun|install) echo ok ;; *) echo other ;; esac"),
    dependency("parameter", 'echo "$(echo ${x%)*}; bun install)"'),
    dependency("parameter-substitution", 'echo "${x:-$(bun install)}"'),
    dependency("legacy", "echo `bun install`"),
    data("literal-legacy", r"echo \`bun install\`"),
    refusal("nested-legacy", r"echo `echo \`bun install\``", "unsupported"),
    refusal("quoted-nested-legacy", r'echo `echo "\`bun install\`"`', "unsupported"),
    dependency("shift", "n=$((1 << 2)); (( n = n >> 1 )); bun install"),
    data("quoted-arithmetic", 'echo "$((1 << 2))" "${#parents[@]}"'),
    dependency("arithmetic-substitution", "n=$((1 + $(bun install; printf 2)))"),
    dependency("arithmetic-for", "for ((i=0; i<2; i++)); do bun install; done"),
    dependency("arithmetic-heredoc", "((n=1<<2)); cat <<'EOF'\nit's data\nEOF\nbun install"),
    data("array-data", 'args=(bun install); args+=(more); echo "${args[@]}"'),
    data("array-argument", 'paths=(one two); "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" handed "${paths[@]}"',
         checkout=CALLS),
    dependency("array-substitution", 'args=("$(bun install)"); echo "${args[@]}"'),
    refusal("array-command", 'args=(bun install); "${args[@]}"', "dynamic"),
    refusal("array-append", 'args=(bun); args+=(install); "${args[@]}"', "dynamic"),
    refusal("scalar-command", "cmd='bun install'; $cmd", "dynamic"),
    refusal("scalar-quoted", 'cmd="bun install"; "$cmd"', "dynamic"),
    refusal("scalar-append", "cmd=bun; cmd+=' install'; $cmd", "dynamic"),
    refusal("variable-eval", "script='bun install'; eval \"$script\"", "dynamic"),
    refusal("variable-c", "script='bun install'; bash -c \"$script\"", "dynamic"),
    refusal("substitution-eval", 'eval "$(echo bun install)"', "dynamic"),
    refusal("actions-script", "bash -c '${{ inputs.script }}'", "dynamic"),
    dependency("literal-dollar", "bash -c 'bun install \"$1\"' ignored package"),
    dependency("literal-prefix", 'bash -c "bun install $pkg"'),
    refusal("source-process", "source <(echo 'bun install')", "dynamic"),
    refusal("dot-process", ". <(echo 'bun install')", "dynamic"),
    refusal("shell-process", "bash <(echo 'bun install')", "dynamic"),
    refusal("generated-file", "printf '%s\\n' 'bun install' > \"$dir/script\"; bash \"$dir/script\"", "dynamic"),
    data("command-log", "printf '%s\\n' 'bun install' > \"$dir/command\""),
    refusal("open-quote", 'echo "unclosed', "unterminated"),
    refusal("env-split", "env -S 'bash -c true'", "unsupported"),
    refusal("extended-case", "case x in @(x|y)) bun install ;; esac", "unsupported"),
]
# Each script below reads with no refusal, runs bun as dependency code, and leaves the push after it
# its key permission: a case closed at the end of the run or of a script handed to bash -c, sh -c
# or eval, a case after then, else or do, in a group, in a quoted substitution or before a
# redirection, and a `-c` script after `--` or after options.
# These scripts are classified as data, never executed by this fixture.
for name, script in (
    ("EOF case keeps its final esac", "case x in x) bun install ;; esac"),
    ("EOF bash", "bash -c 'case x in x) bun install ;; esac'"),
    ("EOF sh", "sh -c 'case x in x) bun install ;; esac'"),
    ("EOF eval", "eval 'case x in x) bun install ;; esac'"),
    ("then case", "if true; then case x in x) bun install ;; esac; fi"),
    ("else case", "if false; then :; else case x in x) bun install ;; esac; fi"),
    ("do case", "for value in x; do case x in x) bun install ;; esac; done"),
    ("group case", "{ case x in x) bun install ;; esac; }"),
    ("quoted case", 'echo "$(if true; then case x in x) bun install ;; esac; fi)"'),
    ("redirect case", "case x in x) bun install ;; esac>result"),
    ("c terminator", "bash -c -- 'bun install'"),
    ("c option operand", "bash -c -o pipefail 'bun install'"),
    ("c combined", "bash -ec -o pipefail -- 'bun install'"),
):
    rows.append(dependency(name, script))
for name, script in (
    ("generated script identity survives a literal path alias",
     "file=script.sh; printf '%s\\n' 'bun install' > \"$file\"; bash script.sh"),
    ("generated input alias", "file=script.sh; printf '%s\\n' 'bun install' > script.sh; bash \"$file\""),
    ("subshell file effects", "(printf '%s\\n' 'bun install' > script.sh); bash script.sh"),
    ("substitution file effects", "x=$(printf '%s\\n' 'bun install' > script.sh); bash script.sh"),
    ("process file effects", "cat <(printf '%s\\n' 'bun install' > script.sh); bash script.sh"),
    ("heredoc file effects", "cat <<EOF\n$(printf '%s\\n' 'bun install' > script.sh)\nEOF\nbash script.sh"),
    ("interpreter file effects", "bash -c \"printf '%s\\\\n' 'bun install' > script.sh\"; bash script.sh"),
    ("eval file effects", "eval \"printf '%s\\\\n' 'bun install' > script.sh\"; bash script.sh"),
    ("runtime scalar", "cmd=$(printf '%s' 'bun install'); $cmd"),
    ("runtime quoted", 'cmd=$(printf %s bun); "$cmd" install'),
    ("runtime declaration", "declare cmd=$(printf %s bun); $cmd install"),
    ("runtime local", "local cmd=$(printf %s bun); $cmd install"),
    ("runtime export", "export cmd=$(printf %s bun); $cmd install"),
    ("runtime readonly", "readonly cmd=$(printf %s bun); $cmd install"),
    ("runtime typeset", "typeset cmd=$(printf %s bun); $cmd install"),
    ("runtime array", 'args=("$(printf %s bun)"); "${args[@]}" install'),
    ("runtime array append", 'args=(b); args+=("$(printf %s un)"); "${args[@]}" install'),
    ("runtime scalar append", "cmd=b; cmd+=$(printf %s un); $cmd install"),
    ("for command", "for cmd in 'bun install'; do $cmd; done"),
    ("for runtime", "for cmd in \"$(printf %s bun)\"; do $cmd install; done"),
    ("adjacent parameters", "cmd='bun install'; suffix=; $cmd$suffix"),
    ("braced adjacent parameters", "cmd='bun install'; suffix=; ${cmd}${suffix}"),
    ("subshell output target", "(printf '%s\\n' 'bun install') > script.sh; bash script.sh"),
    ("case output target", "case x in x) printf '%s\\n' 'bun install' ;; esac>script.sh; bash script.sh"),
    ("runtime alias", "cmd=$(printf '%s' 'bun install'); alias=$cmd; $alias"),
    ("runtime adjacent alias", "cmd=$(printf %s bun); suffix=; alias=$cmd$suffix; $alias install"),
    ("multiword alias", "cmd='bun install'; alias=$cmd; $alias"),
    ("runtime origin reassigned", "cmd=$(printf '%s' 'bun install'); alias=$cmd; cmd=echo; $alias"),
    ("multiword origin reassigned", "cmd='bun install'; alias=$cmd; cmd=echo; $alias"),
):
    rows.append(refusal(name, script, "dynamic"))
rows += [
    refusal("unclosed case in substitution", 'echo "$(case x in x) bun install)"', "unterminated"),
    refusal("unclosed case in backticks", "echo `case x in x) bun install`", "unterminated"),
]
for flags in ("-c --", "-c -o", "-c -o pipefail", "-c --rcfile", "-co pipefail"):
    rows.append(refusal("missing c operand " + flags, "bash " + flags, "unsupported"))
for name, script in (
    ("EOF data", "case bun in bun|install) echo ok ;; esac"),
    ("same-line data", 'echo "$(if true; then case bun in bun|install) echo ok ;; esac; fi)"'),
    ("unused runtime", 'cmd=$(printf %s bun); echo "$cmd"'),
    ("unused for", 'for cmd in "bun install"; do echo "$cmd"; done'),
    ("child binding scope", 'tool=bun; (tool="bun install"); "$tool" install'),
    ("literal one-word alias", 'tool=bun; "$tool" install'),
    ("literal path alias", 'tool=/usr/bin/bun; "$tool" install'),
    ("parameter path alias", 'directory="$RUNNER_TEMP/tools"; tool="$directory/bin/tool"; "$tool" --version'),
    ("parameter one-word alias", 'tool=bun; alias=$tool; "$alias" install'),
    ("opaque head", '"$unbound" install'),
    ("opaque wrapper", "xargs bun install"),
):
    rows.append(data(name, script))
# Indexed writes are data, not command heads. Only their executable substitutions run.
rows += [
    data("indexed literal", "args[index]=value"),
    data("indexed literal append", "args[index]+=value"),
    data("indexed tracked", "declare -A args=(); index=$(printf key); args[$index]=value"),
    data("indexed tracked append", "declare -A args=(); index=$(printf key); args[$index]=one; args[$index]+=two"),
    data("indexed CodeQL constructor", "declare -A extracted=(); module=$(printf module); extracted[$module]=1"),
    data("indexed declaration", "declare args[0]=value"),
    data("indexed runtime data", 'declare -A args=(); args[run]=$(printf "%s" "bun install"); printf "%s" "${args[@]}"'),
    data("indexed one-word alias", 'declare -A args=(); args[run]=bun; "${args[@]}" install'),
    dependency("indexed index substitution", "declare -A args=(); args[$(bun install; printf key)]=value"),
    dependency("indexed append index substitution", "declare -A args=(); args[$(bun install; printf key)]+=value"),
    dependency("indexed value substitution", "declare -A args=(); index=key; args[$index]=$(bun install)"),
    dependency("indexed append value substitution", "declare -A args=(); index=key; args[$index]+=$(bun install)"),
    dependency("indexed before command", "index=0; args[$index]=value bun install"),
    refusal("indexed literal command", 'declare -A args=(); args[run]="bun install"; "${args[@]}"', "dynamic"),
    refusal("indexed append command", 'declare -A args=(); args[run]=bun; args[run]+=" install"; "${args[@]}"', "dynamic"),
    refusal("indexed runtime command", 'declare -A args=(); args[run]=$(printf %s bun); "${args[@]}" install', "dynamic"),
    refusal("indexed declaration command", 'declare -a args=(); declare args[0]="bun install"; "${args[@]}"', "dynamic"),
    refusal("indexed command alias", 'declare -A args=(); args[run]="bun install"; alias="${args[@]}"; $alias', "dynamic"),
    refusal("indexed named element command", 'declare -A args=(); args[run]=$(printf %s bun); "${args[run]}" install', "dynamic"),
    refusal("indexed numeric element command", 'declare -a args=(); args[0]=$(printf %s bun); "${args[0]}" install', "dynamic"),
]
# Frozen CodeQL run block, classified only. Its real go command remains dependency code.
codeql = """extract="$CODEQL_EXTRACTOR_GO_ROOT/tools/$CODEQL_PLATFORM/go-extractor"
works=$(git ls-files -- '*go.work')
if [ -z "$works" ]; then
  echo "::error::git ls-files found no go.work, so this step would extract no Go"
  exit 1
fi
declare -A extracted=()
left_out=()
for work in $works; do
  dir=$(dirname "$work")
  uses=$(cd "$dir" && go work edit -json | jq -r '.Use[].DiskPath')
  patterns=()
  for use in $uses; do
    module=$(realpath "$dir/$use")
    rel=$(realpath --relative-to="$dir" "$module")
    case $rel in
      .. | ../*) left_out+=("$module") ;;
      *)
        if [ -z "${extracted[$module]:-}" ]; then
          if [ "$rel" = . ]; then patterns+=(./...); else patterns+=("./$rel/..."); fi
          extracted[$module]=1
        fi
        ;;
    esac
  done
  if [ "${#patterns[@]}" -gt 0 ]; then
    (cd "$dir" && "$extract" -mod=readonly "${patterns[@]}")
  fi
done
for module in "${left_out[@]}"; do
  if [ -z "${extracted[$module]:-}" ]; then
    echo "::error::no go.work whose directory holds $module uses it, so no run extracted it"
    exit 1
  fi
done
"""
rows.append(dependency("indexed CodeQL literal parse-only", codeql, "go"))
wrappers = ("", "env -i ", "env -u NAME ", "env --unset=NAME ", "env -uNAME ",
            "env --ignore-environment -- A=one ", "exec -cl -a name ", "exec env -i ",
            "/usr/bin/env ", "command -p -- ", "nohup -- ", "sudo -n -u user -g group -- ",
            "time -p -- ", "timeout -s TERM -k 2 10 ", "timeout --signal=TERM --kill-after=2 10 ",
            "timeout -sTERM -k2 10 ", "nice ", "nice -n 3 ", "nice --adjustment=3 ")
wrappers += tuple("/usr/bin/" + wrapper for wrapper in wrappers if wrapper and not wrapper.startswith("/"))
for index, wrapper in enumerate(wrappers):
    for shell in ("bash", "/bin/bash"):
        label = f"wrapped-{index}-{shell.replace('/', '-')}"
        rows += [refusal(label, wrapper + shell, "stdin"),
                 refusal(label + "-heredoc", wrapper + shell + " <<'EOF'\nbun install\nEOF", "stdin"),
                 refusal(label + "-s", wrapper + shell + " -s -- arg", "stdin"),
                 # sudo stays dependency code beside the command it runs.
                 dependency(label + "-c", wrapper + shell + " -c 'bun install'",
                            *(("sudo", "bun") if "sudo" in wrapper else ("bun",))),
                 refusal(label + "-dynamic", wrapper + shell + ' -c "$script"', "dynamic")]
for shell in ("bash", "sh", "dash", "zsh", "/bin/sh", "/usr/bin/zsh"):
    rows += [data(shell + "-query", shell + " --version"),
             data(shell + "-help", shell + " --help"),
             refusal(shell + "-e", shell + " -e", "stdin"),
             data(shell + "-file", shell + " -e ordinary.sh")]
for flags in ("--rcfile /dev/null", "--init-file file", "-o pipefail", "+o pipefail",
              "-O extglob", "+O extglob", "-eo pipefail", "--noprofile --norc"):
    rows += [refusal(flags, "bash " + flags, "stdin"),
             data(flags + "-file", "bash " + flags + " ordinary.sh")]
# Bash takes an rc or init file as the next word and refuses the `=` spelling as an invalid option.
for flags in ("--rcfile=/dev/null", "--init-file=file"):
    rows += [refusal(flags, "bash " + flags, "unsupported"),
             refusal(flags + "-file", "bash " + flags + " ordinary.sh", "unsupported")]
# env's options end at its first assignment, so a `--` after one is the program: no dependency head.
rows.append(data("env double dash after an assignment", "env A=one -- bun install"))
# Comments stay comments in case and array contexts: the dependency reader sees the arm's real
# command head, and a comment's apostrophe or parenthesis opens nothing.
rows += [
    dependency("comments stay comments in case and array contexts", "case $m in\n# (legacy)\na) bun install ;;\nesac"),
    dependency("comment between arms", "case b in\na) echo one ;;\n  # (b) is next\nb) bun install ;;\nesac"),
    dependency("trailing arm comment", "case b in\na) echo one ;; # (x)\nb) bun install ;;\nesac"),
    dependency("apostrophe comment in case", "case $m in\n  # it's a comment\n  a) bun install ;;\nesac"),
    dependency("comment in a quoted substitution case", 'v="$(case $m in\n# (c)\na) bun install ;; esac)"'),
    data("commented array literal", 'args=(one # (two) it\'s\nbun install)\necho "${args[@]}"'),
    dependency("hash forms that are no comment", 'echo "${#a[@]}" $# ${x#p} $((16#ff)) a#b \\#c "#d"; bun install'),
    dependency("bracket hash pattern", "case '#' in [#]) bun install ;; esac"),
]
# The deploy key's restricted permission forms: a push in a case arm, in a quoted substitution,
# behind `bash -c` with `--` or an option, run as the script of `bash` or `bash -e`, or after an
# indexed write of data keeps its key permission; a push behind `command` or `sudo`, through xargs,
# from a stored command or a generated script, after a stored command in an array, or with an rc or
# init-file option gets none.
rows += [
    holds_push("credential policy keeps its restricted permission forms: EOF push", "case x in x) " + PUSH + " ;; esac", True),
    holds_push("then push", "if true; then case x in x) " + PUSH + " ;; esac; fi", True),
    holds_push("quoted push", 'echo "$(if true; then case x in x) ' + PUSH + ' ;; esac; fi)"', True),
    holds_push("c terminator push", "bash -c -- '" + PUSH + "'", True),
    holds_push("c option push", "bash -c -o pipefail '" + PUSH + "'", True),
    holds_push("new wrapper push", "command bash -c -- '" + PUSH + "'", False),
    holds_push("privileged push", "sudo bash -c -- '" + PUSH + "'", False, Runs(("sudo",))),
    # The opaque wrapper is deliberately outside command-head dependency and checkout recognition.
    holds_push("opaque wrapper push", "xargs " + PUSH, False, checkout=None),
    holds_push("generated push", "file=script.sh; printf '%s\\n' '" + PUSH + "' > \"$file\"; bash script.sh", False,
               Refuses("dynamic"), Refuses("dynamic")),
    holds_push("stored push", "cmd=$(printf '%s' '" + PUSH + "'); $cmd", False, Refuses("dynamic"), Refuses("dynamic")),
    holds_push("indexed data before push", 'declare -A args=(); index=$(printf key); args[$index]=value; ' + PUSH, True),
    holds_push("indexed stored command before push",
               'declare -A args=(); args[run]=$(printf %s command); "${args[@]}"; ' + PUSH, False,
               Refuses("dynamic"), Refuses("dynamic")),
    # Credential rc options do not gain permission, separated or with =.
    # Bash refuses the `=` spellings outright, so the reader refuses them as unsupported.
    holds_push("credential rc options do not gain permission", "bash --rcfile=/dev/null " + PUSH, False,
               Refuses("unsupported"), Refuses("unsupported")),
    holds_push("init-file with =", "bash --init-file=/dev/null " + PUSH, False, Refuses("unsupported"), Refuses("unsupported")),
    holds_push("separated rcfile", "bash --rcfile /dev/null " + PUSH, False),
    holds_push("separated init-file", "bash --init-file /dev/null " + PUSH, False),
    holds_push("rcfile with = before -c", "bash --rcfile=/dev/null -c '" + PUSH + "'", False,
               Refuses("unsupported"), Refuses("unsupported")),
    holds_push("init-file with = behind env", "env bash --init-file=/dev/null " + PUSH, False,
               Refuses("unsupported"), Refuses("unsupported")),
    holds_push("plain bash push", "bash " + PUSH, True),
    holds_push("bash -e push", "bash -e " + PUSH, True),
]

# Readers.
# The definitions of the real check, not its workflow-main loop: each reader below is the real
# consumer. commands_of raises; the three policy readers return a value, and any exception one of
# them raises fails its row, even one of the expected kind.
check_script = Path(sys.argv[2])
source = check_script.read_text().split("<<'PY'\n", 1)[1].rsplit("\nPY", 1)[0]
policy = {"__name__": "credential_policy_rows"}
exec(compile(source.split("\nfor path in WORKFLOWS:", 1)[0], str(check_script), "exec"), policy)
from shell_commands import Unclassified, commands_of  # noqa: E402
Mapping = policy["Mapping"]


@dataclass(frozen=True)
class Raised:
    type: str
    kind: object
    text: str


@dataclass(frozen=True)
class Unexpected:
    value: object


@dataclass(frozen=True)
class Failure:
    label: str
    script: str
    reader: str
    expected: object
    actual: object


def render(failure):
    return json.dumps({"label": failure.label, "script": failure.script, "reader": failure.reader,
                       "expected": repr(failure.expected), "actual": repr(failure.actual)})


def evaluate(cases, readers):
    """Every (row, reader) result that differs from the row's own expectation for that reader."""
    failures = []
    for case in cases:
        for name, raises, read in readers:
            expected = getattr(case, name)
            try:
                actual = read(case)
            except Exception as exc:  # noqa: BLE001 - every exception is that row's typed result
                actual = Raised(type(exc).__name__, getattr(exc, "kind", None), str(exc))
                if raises and isinstance(exc, Unclassified) and expected == Refuses(exc.kind):
                    continue
                failures.append(Failure(case.label, case.script, name, expected, actual))
                continue
            if expected is None and name == "raw" and isinstance(actual, Records):
                continue
            if actual != expected:
                failures.append(Failure(case.label, case.script, name, expected, actual))
    return failures


def step_of(run):
    step = Mapping(name="Shell context", run=run)
    step.lines = {}
    return step


def raw_reader(case):
    return Records(tuple((command.role, tuple(command.words)) for command in commands_of(case.script)))


def dependency_reader(case):
    found = policy["dependency_code"](step_of(case.script), policy["NO_SCOPE"], policy["NO_SCOPE"], set())
    if found is None:
        return Runs()
    if refused := re.fullmatch(r"has an unclassified run: \(\[([a-z]+)\] .*\)", found, re.S):
        return Refuses(refused[1])
    if found.startswith("runs "):
        return Runs(tuple(re.findall(r"'([^']+)'", found)))
    return Unexpected(found)


def deploy_key_reader(case):
    run = case.script + "\n" + PUSH if case.push else case.script
    return policy["deploy_key_allowed"]([{"run": run}], ("steps", 0, "env", "DEPLOY_KEY"), "${{ secrets.DEPLOY_KEY }}")


def checkout_reader(case):
    policy["problems"].clear()
    step = step_of(case.script)
    job = Mapping(steps=[step], permissions={})
    job.lines = {}
    workflow = Mapping()
    workflow.lines = {}
    policy["check_job"](Path("fixture.yaml"), "before", job, 1, [step], workflow)
    found = [p for p in policy["problems"] if "before any actions/checkout" in p or "but no actions/checkout before" in p]
    if not found:
        return None
    if len(found) == 1:
        if refused := re.search(r"\(\[([a-z]+)\] ", found[0]):
            return Refuses(refused[1])
        if "but no actions/checkout before" in found[0]:
            return CALLS
    return Unexpected(tuple(found))


READERS = (("raw", True, raw_reader), ("dependency", False, dependency_reader),
           ("deploy_key", False, deploy_key_reader), ("checkout", False, checkout_reader))

# Each inventory reader reports its own failure: an injected error fails only its own row and
# reader, and the next row is still read. Raising and annotation readers have different failure
# contracts: a policy reader that raises fails its row even with the expected kind.
def broken_raw(case):
    if case.label == "self-test refusal":
        raise RuntimeError("injected")
    return raw_reader(case)


def raising_dependency(case):
    raise Unclassified("stdin", "injected")


probe = [refusal("self-test refusal", "bash", "stdin"), dependency("self-test runs", "bun install")]
got = [(f.label, f.reader, f.actual.type, f.actual.kind)
       for f in evaluate(probe, (("raw", True, broken_raw), ("dependency", False, raising_dependency),
                                 ("deploy_key", False, deploy_key_reader)))]
want = [("self-test refusal", "raw", "RuntimeError", None),
        ("self-test refusal", "dependency", "Unclassified", "stdin"),
        ("self-test runs", "dependency", "Unclassified", "stdin")]
failed = got != want
if failed:
    print(f"each inventory reader reports its own failure; raising and annotation readers have different "
          f"failure contracts: expected {want!r}, actual {got!r}")
failures = evaluate(rows, READERS)
for failure in failures:
    print(render(failure))
print(f"read {len(rows)} rows with {len(READERS)} readers each: {len(failures)} failed")


def spec(value):
    if isinstance(value, Refuses):
        return "refused:" + value.kind
    if isinstance(value, Runs):
        return "runs:" + ", ".join(f"'{name}'" for name in value.names) if value.names else "none"
    return {None: "none", CALLS: "release-push", True: "allowed", False: "denied"}[value]


# The same rows, for the miniature workflows below.
with open(sys.argv[1], "w") as output:
    for index, case in enumerate(rows):
        fields = (f"{index}-{case.label.replace('/', '-')}", case.script, "push" if case.push else "held",
                  spec(case.dependency), spec(case.deploy_key), spec(case.checkout))
        output.write("".join(field + "\0" for field in fields))
sys.exit(int(failed or bool(failures)))
PY
) || rows_status=$?
check "every row matches each credential reader's own expectation in process" "$(is "$rows_status" 0)"
if [ "$rows_status" -ne 0 ]; then printf '%s\n' "$rows_out"; fi

# add_key_step <root> <name> <run lines>: a publish step that holds the deploy key and runs the
# lines as written.
add_key_step() {
  add_publish_step "$1" "      - name: $2"$'\n        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n          TAG: ${{ steps.handed.outputs.tag }}\n        run: |\n'"$3"
}
while IFS= read -r -d '' name && IFS= read -r -d '' script && IFS= read -r -d '' push &&
  IFS= read -r -d '' dependency && IFS= read -r -d '' deploy && IFS= read -r -d '' checkout; do
  root=$(fixture "context-$name")
  indented=
  while IFS= read -r line; do indented+="          $line"$'\n'; done <<<"$script"
  if [ "$push" = push ]; then
    add_push_tag_step "$root" 'Shell context' "$indented"
  else
    add_key_step "$root" 'Shell context' "$indented"
  fi
  run_check "$root"
  expected=1
  [ "$dependency" = none ] && [ "$deploy" = allowed ] && expected=0
  check "$name: credential verdict" "$(is "$status" "$expected")"
  case $dependency in
    none)
      check "$name: no dependency code" "$(is "$(has "$out" "holds a credential, but step 'Shell context'")" false)" ;;
    refused:*)
      check "$name: dependency refusal names step and kind" \
        "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Shell context'.*\\[${dependency#refused:}\\]")" ;;
    runs:*)
      check "$name: dependency code names its step and commands" \
        "$(has "$out" "job 'pi_envoy_publish' holds a credential, but step 'Shell context' runs ${dependency#runs:};")" ;;
  esac
  key_named=$(has "$out" "names secrets.DEPLOY_KEY at step 'Shell context' env.DEPLOY_KEY")
  check "$name: deploy-key permission $deploy" "$(is "$key_named" "$([ "$deploy" = denied ] && echo true || echo false)")"
  [ "$checkout" = none ] && continue
  # The same script before checkout must not become a successful empty script reading.
  root=$(fixture "before-context-$name")
  mutate "$root/$RELEASE" "      - uses: actions/checkout@$SHA" \
    $'      - name: Shell before checkout\n        run: |\n'"$indented""      - uses: actions/checkout@$SHA" 1
  run_check "$root"
  check "$name: before-checkout verdict" "$(is "$status" 1)"
  if [ "$checkout" = release-push ]; then
    check "$name: before-checkout call" \
      "$(has "$out" "job 'pi_envoy_build' step 'Shell before checkout' runs .github/scripts/release-push.sh, but no actions/checkout")"
  else
    check "$name: before-checkout source and kind" \
      "$(contains "$out" "job 'pi_envoy_build' step 'Shell before checkout'.*\\[${checkout#refused:}\\].*before any actions/checkout")"
  fi
done < "$work/shell-contexts"

echo "case: resolving wrappers never expands deploy-key permission"
for wrapper in 'sudo ' 'command ' 'nohup ' 'timeout 10 ' 'nice ' 'env -i ' '/usr/bin/env '; do
  root=$(fixture "push-wrapper-${wrapper//[^a-z]/}")
  mutate "$root/$RELEASE" '          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"' \
    "          $wrapper"'"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"' 1
  run_check "$root"
  check "$wrapper grants no key permission" \
    "$(contains "$out" "names secrets.DEPLOY_KEY at step 'Push tag' env.DEPLOY_KEY")"
done
for wrapper in 'env ' 'exec ' 'time ' 'bash ' 'sh -e '; do
  root=$(fixture "push-transparent-${wrapper//[^a-z]/}")
  mutate "$root/$RELEASE" '          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"' \
    "          $wrapper"'"$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"' 1
  run_check "$root"
  check "$wrapper retains its direct deploy-key permission" "$(is "$status" 0)"
done

echo "case: a run: the tokeniser cannot read to its end is refused, never read as running nothing"
root=$(fixture unread-run)
add_push_tag_step "$root" 'Open quote' $'          echo "never closed\n'

run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the step as dependency code a credentialed job cannot run" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Open quote'.*\\[unterminated\\]")"
check "and allows its deploy key nothing" \
  "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Open quote' env.DEPLOY_KEY")"
root=$(fixture stdin-shell)
add_push_tag_step "$root" 'Piped to a shell' $'          echo bun install | sh\n'
run_check "$root"
check "a shell that reads its script from its standard input: exits 1" "$(is "$status" 1)"
check "names the step as dependency code a credentialed job cannot run" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Piped to a shell'.*\\[stdin\\]")"

echo "case: a redirection's target is not a command; the same path in command position is"
root=$(fixture redirect-target)
add_push_tag_step "$root" 'Write a file' $'          echo x > out/x.txt\n'
run_check "$root"
check "exits 0: out/x.txt behind > is a target" "$(is "$status" 0)"
root=$(fixture redirect-command)
add_push_tag_step "$root" 'Run the file' $'          out/x.txt\n'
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

echo "case: release-push.sh fold-notes in a credentialed job"
root=$(fixture publish-fold-notes)
add_publish_step "$root" $'      - name: Render notes\n        run: .github/scripts/release-push.sh fold-notes 1.2.3 "$RUNNER_TEMP/n" packages/pi-envoy pi-envoy-v\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the job, the step and release-push.sh fold-notes at the step's line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^      - name: Render notes$'): job 'pi_envoy_publish' holds a credential, but step 'Render notes' runs '.github/scripts/release-push.sh fold-notes' (it runs changie); dependency code runs only in a job that holds none$")"

echo "case: release-push.sh fold-notes with no path, behind bash, in a credentialed job"
root=$(fixture publish-bare-fold-notes)
add_publish_step "$root" $'      - name: Render notes\n        run: bash release-push.sh fold-notes "$RUNNER_TEMP/n"\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names release-push.sh fold-notes" "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Render notes' runs 'release-push.sh fold-notes' (it runs changie);")"

echo "case: release-push.sh fold-notes alone makes a job a build job"
root=$(fixture plain-fold-notes)
mutate "$root/$RELEASE" $'      - run: echo hello\n' $'      - run: .github/scripts/release-push.sh fold-notes 1.2.3 "$RUNNER_TEMP/n" packages/pi-envoy pi-envoy-v\n'
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "the plain job, running changie through fold-notes alone, must end in the tripwire" \
  "$(contains "$out" "job 'changes' runs dependency code (step 2 runs '.github/scripts/release-push.sh fold-notes' (it runs changie)), so its last step must be the tripwire 'run: .github/scripts/release-push.sh no-credential'$")"

echo "case: release-push.sh through ./ in a credentialed job is no longer the checkout's own"
# A bare or ./ path names whatever file a working-directory or a `cd` left there, so only the path
# behind $GITHUB_WORKSPACE is the checkout's release-push.sh.
root=$(fixture publish-push-tag-dot-slash)
mutate "$root/$RELEASE" $'          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" push-tag "$TAG"\n' $'          ./.github/scripts/release-push.sh push-tag "$TAG"\n' 1
run_check "$root"
check "exits 1" "$(is "$status" 1)"
check "names the ./ path as dependency code in the credentialed job" \
  "$(contains "$out" "job 'pi_envoy_publish' holds a credential, but step 'Push tag' runs './.github/scripts/release-push.sh'")"
check "and refuses the deploy key in a step that no longer runs the checkout's push" \
  "$(contains "$out" "job 'pi_envoy_publish' names secrets.DEPLOY_KEY at step 'Push tag' env.DEPLOY_KEY")"

echo "case: the deploy key in a build job's render step"
root=$(fixture build-render-deploy-key)
mutate "$root/$RELEASE" $'        run: .github/scripts/release-push.sh fold-notes ' $'        env:\n          DEPLOY_KEY: ${{ secrets.DEPLOY_KEY }}\n        run: .github/scripts/release-push.sh fold-notes '
run_check "$root"
check "exits 1" "$(is "$status" 1)"
# shellcheck disable=SC2016 # the `${{ … }}` is the workflow's own text, matched literally
check "names the key in a job that runs dependency code, at its line" \
  "$(contains "$out" "^::error::$RELEASE:$(line_of "$root/$RELEASE" '^          DEPLOY_KEY: \${{ secrets.DEPLOY_KEY }}$'): job 'pi_envoy_build' runs dependency code (step './.github/actions/setup-bun' uses './.github/actions/setup-bun'), but its text names secrets.DEPLOY_KEY; a build job holds no secret but GITHUB_TOKEN$")"
check "names the key outside a step that pushes" \
  "$(contains "$out" ": job 'pi_envoy_build' names secrets.DEPLOY_KEY at step 'Render the changelog entries' env.DEPLOY_KEY; ")"

summary "check-release-credentials.sh"
