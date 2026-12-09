#!/usr/bin/env bash
# Tests for `check-ci-images.sh`: one red case per rule it enforces, under the mode that owns
# that refusal, one per ground of its exception list, and the repository's own tree in the
# package mode, which is the one mode a case of it is left for.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script, the path model its sweep walks the tree with (workflow_paths.py) and the reference
# grammar it reads a reference with (ci_images.py), into it, so the code under test is the code
# CI runs, not a copy that can drift: the script resolves its root from its own path
# (`cd "$(dirname "$0")/../.."`), which the symlink puts at the fixture root.
# It copies the shared build/probe helper (browser-image.sh) and the keyed base fetch
# (edited-migrations-base.sh, fetch-depth-if-shallow.sh) instead, since cases edit, delete or
# commit them. A fixture holds every file CI's reach names, because the check fails on a reach
# file that is gone.
#
# NO CASE REACHES THE NETWORK. Every case but one reads the package through
# CI_IMAGES_MANIFEST_HEAD: when that variable is set, the check runs the command it names once
# per try of each row's read and reads what the command prints — the HTTP status code of the
# manifest HEAD, and after it the recipe label the check names (its second argument) of the
# image at that digest, where the stand-in answers for one, or else a line naming the transport
# error that try ended in. Most cases set it to `head.sh` below, which answers 200 for every
# digest but the ones MISSING names, 404 for those, and the label LABELS pairs with a digest;
# the mode case and the transport cases set it to `spy.sh`, which logs each digest it is asked
# about and answers each try of a digest from a list where SPY_ANSWERS gives one. The proxy case
# leaves the variable unset, so the check reads through urllib as it does in CI, behind an
# https_proxy naming `proxy.py` below on 127.0.0.1, which answers for ghcr.io itself and
# forwards nothing.
# So the two checks that read ghcr.io are driven by a case, and nothing is pulled.
# The keyed base cases use file:// clones; helper cases use stand-in docker commands.
# Lifecycle cases stage a tiny fixture with the real browser-inputs executable.
# Outside Bazel, BROWSER_INPUTS names that compiled executable by absolute path.
#
# EVERY CASE NAMES ITS MODE. The check takes one mode: `tree` runs the checks that read the
# files of the tree, and `package` runs the two that read ghcr.io. Each case runs under the
# mode that owns its refusal, and one case holds each mode to its own half — the tree mode runs
# the stand-in for the network never, and the package mode passes a tree the tree mode refuses.
#
# Run from anywhere: .github/scripts/check-ci-images.test.sh
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-ci-images.sh"
if [[ ${BROWSER_INPUTS:-} != /* ]] || [ ! -f "${BROWSER_INPUTS:-}" ] || [ ! -x "${BROWSER_INPUTS:-}" ]; then
  echo 'check-ci-images.test.sh: set BROWSER_INPUTS to the absolute path of the compiled browser-inputs executable' >&2
  exit 1
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# The no-base case sets the no-base fact itself.
unset CI_COMPARISON_KIND

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# colon is the colon of a path:line that the check under test prints. It is built at run
# time so that this file's text holds no path followed by a colon and a line number, which
# ci_citations.py refuses wherever it stands under .github.
colon=':'

# The digests the fixtures use. Made up: nothing pulls them, and what each case reads is the row
# they match.
NATS=sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
BUN=sha256:1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
BUN_SLIM=sha256:2c3d4e5f607182932c3d4e5f607182932c3d4e5f607182932c3d4e5f60718293
GOLANG=sha256:3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
GOLANG_NEXT=sha256:5f60718293a4b5c65f60718293a4b5c65f60718293a4b5c65f60718293a4b5c6
UNKNOWN=sha256:9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a3021
BROWSER=sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
PGVECTOR_TEXTSEARCH=sha256:718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8718293a4b5c6d7e8
PGVECTOR_DOCKERFILE=.github/pgvector-textsearch/pgvector-textsearch.Dockerfile
BUILT_WORKFLOW=.github/workflows/browser-image.yaml
PGVECTOR_WORKFLOW=.github/workflows/ci-image-build.yaml
PGVECTOR_LABEL=legion.pgvector-textsearch-image.source-sha256
BROWSER_LABEL=legion.browser-image.source-sha256
REGISTRY=ghcr.io/cybermonklabs/legion/ci

# The stand-in for the package's reads: the package holds every digest but the ones MISSING
# names, and the image at a digest LABELS pairs a sha256 with carries that sha256 in the label
# the check asks for, which is what rule 10 holds a built row's build recipe to. LABELS is
# `<digest>:<label>=<sha256>`, space separated, or `<digest>=<sha256>` for the browser image's
# label. `<digest>:<label>:<platform>=<sha256>` answers for just one platform. A digest and
# label it does not name is answered with the status alone, which is an
# answer for the manifest and not for a label, and which rule 10 refuses for a `built` row
# rather than passing it over — so every case below whose package holds a built row names that
# row's label.
head_script="$work/head.sh"
cat > "$head_script" <<'SH'
#!/usr/bin/env bash
status=200
case " ${MISSING:-} " in
  *" $1 "*) status=404 ;;
esac
label=
for pair in ${LABELS:-}; do
  case "$pair" in
    "$1:${2-}"=*) label=" ${pair#*=}" ;;
    "$1:${2-}:${3-}"=*) label=" ${pair#*=}" ;;
    "$1="*) if [ "${2-}" = legion.browser-image.source-sha256 ]; then label=" ${pair#*=}"; fi ;;
  esac
done
echo "$status$label"
SH
chmod +x "$head_script"

# The spy the mode case and the transport cases drive the check with. It writes each digest it
# was asked about to $SPY_LOG, which is how a case counts the reads the check made: the check
# reads ghcr.io through this seam alone, so a run that leaves the log empty made no network
# read. It answers 200, unless $SPY_ANSWERS holds a file named for the digest: then the digest's
# Nth try gets that file's Nth line, and every try after its last line gets the last line. A
# line is what the seam reads: an HTTP status code, or the name of a transport error.
spy_script="$work/spy.sh"
cat > "$spy_script" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "${SPY_LOG:?}"
answers="${SPY_ANSWERS:-}/$1"
if [ -z "${SPY_ANSWERS:-}" ] || [ ! -f "$answers" ]; then
  echo 200
  exit 0
fi
try=$(grep -cxF -- "$1" "$SPY_LOG")
line=$(sed -n "${try}p" "$answers")
echo "${line:-$(sed -n '$p' "$answers")}"
SH
chmod +x "$spy_script"

# fixture <name>: a tree that passes — the rows, the pins, and every file of CI's reach, each
# naming a digest the rows hold. Echoes the fixture root. Each case names its own tree: two
# cases sharing a name would share a tree, so a repeated name is refused here rather than
# surfacing as the `ln -s` below failing.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/.github/docker" \
    "$root/.github/pgvector-textsearch" \
    "$root/packages/envoy/docker" "$root/packages/envoy/infra/host/heldportwrapper" \
    "$root/packages/daemon/docker" "$root/packages/daemon/internal/testnats" \
    "$root/packages/daemon/internal/ompsessions" \
    "$root/packages/envoy/internal/testnats" "$root/packages/envoy/internal/testpg" \
    "$root/packages/envoy/internal/tests3" "$root/packages/envoy-client/test" \
    "$root/scripts/e2e/lib" "$root/packages/dispatch/e2e" \
    "$root/packages/pi-legion/scripts/skill-scenarios" "$root/packages/envoy/deploy/scripts" \
    "$root/tools/quality/internal/tools"
  ln -s "$check_script" "$root/.github/scripts/check-ci-images.sh"
  ln -s "$script_dir/workflow_paths.py" "$root/.github/scripts/workflow_paths.py"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  cp "$script_dir/browser-image.sh" "$root/.github/scripts/browser-image.sh"
  cp "$script_dir/edited-migrations-base.sh" "$root/.github/scripts/edited-migrations-base.sh"
  cp "$script_dir/fetch-depth-if-shallow.sh" "$root/.github/scripts/fetch-depth-if-shallow.sh"
  mkdir -p "$root/tools/bazelci/cmd/browser-inputs" "$root/tools/bazelci/pins"
  printf 'module example.invalid/tools\n\ngo 1.27.3\n' > "$root/tools/go.mod"
  printf 'package main\n' > "$root/tools/bazelci/cmd/browser-inputs/main.go"
  local source
  for source in rows buildargs inventory; do
    printf 'package pins\n' > "$root/tools/bazelci/pins/$source.go"
  done
  printf '{}\n' > "$root/.github/docker/browser-packages.lock.json"
  cat > "$root/.github/ci-tools.yaml" <<'YAML'
pins:
  - name: pgdg-key
    url: https://example.invalid/key.asc
    digest: 0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
  - name: unrelated-tool
    version: old
YAML
  echo "1.3.14" > "$root/.bun-version"
  # Rule 11: the ci configuration's one string of the workflows' `services:` images, and its one
  # string of the settings those servers start with, quoted whole as the real file's is; the
  # fixture's ci.yaml below holds one service, started with one flag.
  printf '%s\n' "test:ci --test_env=LEGION_SERVICE_IMAGES=nats=$REGISTRY@$NATS" \
    'test:ci "--test_env=LEGION_SERVICE_SETTINGS=nats=--jetstream"' > "$root/.bazelrc"
  cat > "$root/.github/ci-images.yaml" <<YAML
registry: $REGISTRY

images:
  - upstream: docker.io/library/nats:2.10
    tag: nats-2.10-0a1b2c3d
    digest: $NATS
  - upstream: docker.io/oven/bun:1.3.14
    tag: bun-1.3.14-1b2c3d4e
    digest: $BUN
  - upstream: docker.io/oven/bun:1.3.14-slim
    tag: bun-1.3.14-slim-2c3d4e5f
    digest: $BUN_SLIM
  - upstream: docker.io/library/golang:1.25.0-alpine
    tag: golang-1.25.0-alpine-3d4e5f60
    digest: $GOLANG
YAML
  cat > "$root/.github/workflows/ci.yaml" <<YAML
name: CI
on: [push]
jobs:
  test:
    runs-on: ubuntu-24.04
    services:
      nats:
        image: $REGISTRY@$NATS
        command: --jetstream
    steps:
      - run: docker pull $REGISTRY@$NATS
YAML
  # The Dockerfile a `built:` row names. Every fixture holds it, because CI's reach names it
  # and the check fails on a reach file that is gone; the row itself is the business of the
  # cases that call browser_row below.
  cat > "$root/.github/docker/browser.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the browser host image
YAML
  # The workflow that builds that Dockerfile. Every fixture holds it too: its text is part of the
  # build recipe rule 10 holds a `built:` row's pinned image to, so a tree without it is a tree
  # that rule cannot hash a row against. Its one step calls the shared helper's probe, as the real
  # workflow does: the helper, copied above, owns the docker run that IMAGE_FROM admits.
  cat > "$root/.github/workflows/browser-image.yaml" <<'YAML'
name: Browser Image
on: [workflow_dispatch]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: bash .github/scripts/browser-image.sh probe
YAML
  cp "$root/$BUILT_WORKFLOW" "$root/$PGVECTOR_WORKFLOW"
  cat > "$root/$PGVECTOR_DOCKERFILE" <<YAML
FROM $REGISTRY@$NATS
RUN echo the pgvector textsearch image
YAML
  cat > "$root/packages/envoy/docker/Dockerfile" <<YAML
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM build
YAML
  cat > "$root/packages/envoy/infra/host/heldportwrapper/Dockerfile" <<'YAML'
ARG BASE
FROM ${BASE} AS base
YAML
  cat > "$root/packages/daemon/docker/worker.Dockerfile" <<YAML
ARG GO_VERSION
FROM $REGISTRY@$BUN_SLIM AS plugin
RUN bun install
YAML
  printf 'go 1.25.0\n\nuse ./tools\n' > "$root/go.work"
  local go_file
  for go_file in packages/daemon/internal/testnats/nats.go \
    packages/daemon/internal/ompsessions/searchpath_test.go \
    packages/envoy/internal/testnats/nats.go packages/envoy/internal/testpg/testpg.go \
    packages/envoy/internal/tests3/seaweedfs.go \
    tools/quality/internal/tools/shellcheck.go tools/quality/internal/tools/sqruff.go; do
    cat > "$root/$go_file" <<YAML
package testimage

const Image = "$REGISTRY@$NATS"
YAML
  done
  cat > "$root/packages/envoy-client/test/nats-server.ts" <<YAML
const NATS_IMAGE = "$REGISTRY@$NATS";
export { NATS_IMAGE };
// The scanner also reads an image literal passed directly to a call.
docker("run", "--rm", "$REGISTRY@$NATS", "-js");
YAML
  cat > "$root/packages/dispatch/e2e/visual-run.sh" <<YAML
#!/bin/sh
docker run --rm --network host --cpus 2 --memory 4g $REGISTRY@$NATS \\
  node node_modules/@playwright/test/cli.js test --project=visual
YAML
  cat > "$root/.github/scripts/dispatch-browser-visual-suite.sh" <<YAML
#!/usr/bin/env bash
export DISPATCH_E2E_PG_IMAGE=$REGISTRY@$NATS
YAML
  # The shape of the real dispatch-browser-target.sh: a leg's `docker run` of the browser image,
  # with its flags and mounts before the reference.
  cat > "$root/.github/scripts/dispatch-browser-target.sh" <<YAML
#!/usr/bin/env bash
docker run --name "\$container" --rm --init --network host --cpus 4 --memory 15g \\
  -v "\$root:\$root" -w "\$PWD" \\
  $REGISTRY@$NATS \\
  "\$@"
YAML
  cat > "$root/packages/pi-legion/scripts/skill-scenarios/rig.sh" <<YAML
#!/usr/bin/env bash
judge_image=$REGISTRY@$NATS
docker run --rm --init "\$judge_image" bash -c 'echo judged'
# The shape IMAGE_FROM covers in the real rig.sh: its NATS server's image, which
# scripts/e2e/lib/nats-image.sh sets.
docker run -d --name rig-nats "\$nats_image" -js >/dev/null
YAML
  cat > "$root/scripts/e2e/stage1-skeleton.sh" <<YAML
#!/usr/bin/env bash
docker run -d --name pg --cpus 2 --memory 2g \\
  -e POSTGRES_DB=legion $REGISTRY@$NATS >/dev/null
YAML
  cat > "$root/packages/envoy/deploy/scripts/compose-2.12.2_test.sh" <<YAML
# shellcheck shell=bash
compose_2_12_image=$REGISTRY@$NATS
container=\$(docker create "\$compose_2_12_image")
YAML
  # The real lib's kind_sandbox_on_kind runs the kind proofs' driver containers on kind_busybox,
  # which the same file assigns.
  cat > "$root/scripts/e2e/lib/kind-sandbox.sh" <<YAML
# shellcheck shell=bash
kind_busybox=$REGISTRY@$NATS
docker run --rm --network kind "\$kind_busybox" true
YAML
  # The shape IMAGE_FROM covers in the real issue-pod-start-kind.sh: its volume removal's image,
  # which scripts/e2e/lib/kind-sandbox.sh sets.
  cat > "$root/scripts/e2e/issue-pod-start-kind.sh" <<YAML
#!/usr/bin/env bash
docker run --rm --cpus 1 --memory 256m "\$kind_busybox" true
YAML
  # The shape of the real tar-pin.sh: each container's image is a variable the same file assigns
  # a literal reference to.
  cat > "$root/scripts/e2e/tar-pin.sh" <<YAML
#!/usr/bin/env bash
alpine_image=$REGISTRY@$NATS
docker run --rm --cpus 1 --memory 1g "\$alpine_image" true
YAML
  echo "$root"
}

# run_check <mode> <root>: runs the script under test against that tree, in that mode, setting
# `out` to its combined output and `status` to its exit code. Not a subshell, so both survive the
# call. MISSING, which the caller may set, names the digests the stand-in package does not hold,
# LABELS the sha256 the image at a digest carries in its source label, and RECIPE_BASE the commit
# of the fixture's own git history that the change is measured against.
run_check() {
  local mode=$1 root=$2
  set +e
  out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" MISSING="${MISSING:-}" LABELS="${LABELS:-}" \
    RECIPE_BASE="${RECIPE_BASE:-}" "$root/.github/scripts/check-ci-images.sh" "$mode" 2>&1)
  status=$?
  set -e
}

# commit_base <root>: makes the fixture a git repository and commits the whole tree as it is on
# main, the base a change is measured against; echoes that commit. The fixture's ci_images.py
# becomes a copy of the real one first, since rule 10 runs the base's own copy of it and a
# symbolic link to a path outside the tree is not a file a commit can carry. The branch is main
# because the keyed base cases' package mode measures against the merge base with main.
commit_base() {
  cp --remove-destination "$script_dir/ci_images.py" "$1/.github/scripts/ci_images.py"
  git -C "$1" init -q --initial-branch=main
  git -C "$1" add -A
  git -C "$1" -c user.name=test -c user.email=test@example.invalid commit -q -m base
  git -C "$1" rev-parse HEAD
}

# run_flaky <root> <digest> <answer>...: runs the package mode against that tree with spy.sh as
# the stand-in, answering the digest's Nth try with the Nth answer and every try after them with
# the last. Sets `out` and `status` as run_check does, and `tries` to how many times the check
# asked the stand-in about the digest.
run_flaky() {
  local root=$1 digest=$2
  shift 2
  rm -rf "$work/answers"
  mkdir "$work/answers"
  printf '%s\n' "$@" > "$work/answers/$digest"
  : > "$work/spy.log"
  set +e
  out=$(CI_IMAGES_MANIFEST_HEAD="$spy_script" SPY_ANSWERS="$work/answers" \
    SPY_LOG="$work/spy.log" "$root/.github/scripts/check-ci-images.sh" package 2>&1)
  status=$?
  set -e
  tries=$(grep -cxF -- "$digest" "$work/spy.log" || true)
}

# golang_next_row <root>: appends the row a Go bump's first commit lands, the next release
# beside the one go.work's go line pins.
golang_next_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/golang:1.26.3-alpine
    tag: golang-1.26.3-alpine-5f607182
    digest: $GOLANG_NEXT
YAML
}

# browser_row <root> [digest]: appends the browser image row. The tag has the Dockerfile
# stem followed by the first eight hex characters of the pinned digest.
browser_row() {
  local digest=${2:-$BROWSER}
  local hex=${digest#sha256:}
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: .github/docker/browser.Dockerfile
    tag: browser-${hex:0:8}
    digest: $digest
YAML
}

# browser_job <root> <digest>: appends a YAML container consumer to exercise image-pin rules.
# Browser targets now run through dispatch-browser-target.sh, whose consumer is also in each fixture.
browser_job() {
  cat >> "$1/.github/workflows/ci.yaml" <<YAML
  browser:
    runs-on: ubuntu-24.04
    container:
      image: $REGISTRY@$2
    steps:
      - run: bun test
YAML
}

# recipe <root> [dockerfile]: hash that image's registered recipe, with the browser's helper
# and offline preparation inputs included only for the browser.
# because a second copy of the rule here would be a hash this test demands and no build ever
# writes; what the cases below prove is that the hash MOVES when any part of the recipe does,
# which is the whole of rule 10. The second argument is the row's Dockerfile,
# .github/docker/browser.Dockerfile where a case gives none: a case naming another file of
# that directory is what proves the hash tells two Dockerfiles of one context apart.
recipe() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts \
    DOCKERFILE="${2:-.github/docker/browser.Dockerfile}" \
    WORKFLOW="$BUILT_WORKFLOW" python3 -c '
import os

from ci_images import BUILD_WORKFLOW, built_image, recipe_sha256

source = os.environ["DOCKERFILE"]
image = built_image(source)
print(recipe_sha256(source, image.workflow if image else BUILD_WORKFLOW))
')
}

echo "case: a tree whose every image is a row of .github/ci-images.yaml"
root=$(fixture green)
run_check tree "$root"
check "the tree mode exits 0" "$(is "$status" 0)"
check "says how many rows it read" "$(contains "$out" 'holds 4 row(s);')"
check "counts the reach" "$(contains "$out" "reference(s) in .* file(s) of CI's reach")"
run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "says what the package holds" "$(contains "$out" 'holds 4 row(s), 4 of them in the package')"

echo "case: each mode runs its own half"
root=$(fixture mode-halves)
cat > "$root/packages/envoy/internal/testpg/testpg.go" <<'YAML'
package testpg

const Image = "docker.io/pgvector/pgvector:pg17"
YAML
spy_log="$work/spy.log"
: > "$spy_log"
set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$spy_script" SPY_LOG="$spy_log" \
  "$root/.github/scripts/check-ci-images.sh" tree 2>&1)
status=$?
set -e
check "the tree mode refuses the reference" "$(is "$status" 1)"
check "naming the registry it found" "$(contains "$out" 'this string names docker.io/pgvector/pgvector')"
check "and reads the package for no row" "$(is "$(wc -l < "$spy_log")" 0)"

set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$spy_script" SPY_LOG="$spy_log" \
  "$root/.github/scripts/check-ci-images.sh" package 2>&1)
status=$?
set -e
check "the package mode passes the same tree" "$(is "$status" 0)"
check "naming that reference nowhere" "$(is "$(contains "$out" 'docker.io/pgvector')" false)"
check "and reads the package once per row" "$(is "$(wc -l < "$spy_log")" 4)"

echo "case: rule 11 — .bazelrc's LEGION_SERVICE_IMAGES and the workflows' services: images"
root=$(fixture service-images-behind)
cat >> "$root/.github/workflows/ci.yaml" <<YAML
  store:
    runs-on: ubuntu-24.04
    services:
      postgres:
        image: $REGISTRY@$NATS
    steps:
      - run: echo a second service
YAML
run_check tree "$root"
check "a services: image the string does not name fails" "$(is "$status" 1)"
check "names the line and the string to write" \
  "$(contains "$out" "^[.]bazelrc:1: LEGION_SERVICE_IMAGES is nats=$REGISTRY@$NATS, and the workflows' \`services:\` images are nats=$REGISTRY@$NATS,postgres=$REGISTRY@$NATS")"

root=$(fixture service-images-missing)
: > "$root/.bazelrc"
run_check tree "$root"
check "a .bazelrc with no such line fails" "$(is "$status" 1)"
check "says what to write" \
  "$(contains "$out" "holds 0 \`test:ci --test_env=LEGION_SERVICE_IMAGES=\` line(s)")"

echo "case: rule 11 — .bazelrc's LEGION_SERVICE_SETTINGS and the settings the workflows start their servers with"
# The settings of the store job settings_fixture adds: its Postgres service's command: words and
# the --shm-size of its options:, and the flags after the image of its port-5433 docker run.
pg_settings='postgres -c fsync=off -c max_connections=1015 --shm-size=1g'
pg_stat_settings='-c shared_preload_libraries=pg_stat_statements -c max_connections=200'
settings="nats=--jetstream;postgres-5433=$pg_stat_settings;postgres=$pg_settings"

# settings_fixture <name>: a fixture whose ci.yaml also starts a Postgres service and, in a step,
# a second Postgres on port 5433, as the real shard job does, and whose .bazelrc names both
# servers' images and every server's settings. Echoes the fixture root.
settings_fixture() {
  local root
  root=$(fixture "$1")
  cat >> "$root/.github/workflows/ci.yaml" <<YAML
  store:
    runs-on: ubuntu-24.04
    services:
      postgres:
        image: $REGISTRY@$NATS
        command: postgres -c fsync=off -c max_connections=1015
        options: >-
          --shm-size=1g
          --health-cmd "pg_isready -h 127.0.0.1 -U postgres"
          --health-interval 10s
    steps:
      - run: |
          docker run -d --name pg-stat-statements -e POSTGRES_PASSWORD=ci -p 5433:5432 $REGISTRY@$NATS -c shared_preload_libraries=pg_stat_statements -c max_connections=200
YAML
  printf '%s\n' "test:ci --test_env=LEGION_SERVICE_IMAGES=nats=$REGISTRY@$NATS,postgres=$REGISTRY@$NATS" \
    "test:ci \"--test_env=LEGION_SERVICE_SETTINGS=$settings\"" > "$root/.bazelrc"
  echo "$root"
}

root=$(settings_fixture service-settings)
run_check tree "$root"
check "a string of each command:, its --shm-size and the port-5433 Postgres's flags passes" \
  "$(is "$status" 0)"

root=$(settings_fixture service-settings-behind)
sed -i 's/max_connections=1015/max_connections=1016/' "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a changed max_connections in a service's command: without the .bazelrc change fails" \
  "$(is "$status" 1)"
check "names the line, the string it holds and the settings the workflows start with" \
  "$(contains "$out" "^[.]bazelrc:2: LEGION_SERVICE_SETTINGS is $settings, and the workflows start their servers with nats=--jetstream;postgres-5433=$pg_stat_settings;postgres=postgres -c fsync=off -c max_connections=1016 --shm-size=1g: ")"
check "names the line to write, the whole flag quoted" \
  "$(contains "$out" "Write \`test:ci \"--test_env=LEGION_SERVICE_SETTINGS=nats=--jetstream;postgres-5433=$pg_stat_settings;postgres=postgres -c fsync=off -c max_connections=1016 --shm-size=1g\"\`[.]$")"
check "and refuses nothing else" "$(contains "$out" '^::error::1 problem(s)')"

root=$(settings_fixture service-settings-unquoted)
sed -i '/LEGION_SERVICE_SETTINGS/s/"//g' "$root/.bazelrc"
run_check tree "$root"
check "an unquoted string fails" "$(is "$status" 1)"
check "read up to its first space, as Bazel reads the line" \
  "$(contains "$out" "LEGION_SERVICE_SETTINGS is nats=--jetstream;postgres-5433=-c, and the workflows")"

root=$(settings_fixture service-settings-opaque)
sed -i 's/command: postgres .*/command: ${{ matrix.model.command }}/' "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a command: this check cannot read fails" "$(is "$status" 1)"
check "names the service and its command:" \
  "$(contains "$out" "the postgres service's \`command:\` is .*, which this check cannot read")"

root=$(fixture service-settings-missing)
sed -i '/LEGION_SERVICE_SETTINGS/d' "$root/.bazelrc"
run_check tree "$root"
check "a .bazelrc with no settings line fails" "$(is "$status" 1)"
check "says what to write" \
  "$(contains "$out" "holds 0 \`test:ci --test_env=LEGION_SERVICE_SETTINGS=\` line(s), .*write \`test:ci \"--test_env=LEGION_SERVICE_SETTINGS=nats=--jetstream\"\`")"
check "and holds the images line to the images alone" "$(is "$(contains "$out" 'LEGION_SERVICE_IMAGES')" false)"

echo "case: rule 1 — a row this check cannot read"
root=$(fixture row-no-tag)
sed -i '/tag: nats-2.10-0a1b2c3d/d' "$root/.github/ci-images.yaml"
run_check tree "$root"
check "a row with no tag fails" "$(is "$status" 1)"
check "says why a tag is needed" "$(contains "$out" 'a package version nothing names')"
check "names the row" "$(contains "$out" 'the row for docker.io/library/nats:2.10 has no tag')"

root=$(fixture row-empty-tag)
sed -i 's/tag: nats-2.10-0a1b2c3d/tag: ""/' "$root/.github/ci-images.yaml"
run_check tree "$root"
check "an empty tag fails too" "$(is "$status" 1)"
check "names the row" "$(contains "$out" 'has no tag')"

root=$(fixture row-bad-digest)
sed -i "s|digest: $NATS|digest: sha256:notadigest|" "$root/.github/ci-images.yaml"
run_check tree "$root"
check "a digest that is not 64 hex characters fails" "$(is "$status" 1)"
check "says what to run" "$(contains "$out" 'crane digest docker.io/library/nats:2.10')"

echo "case: rule 2 — two rows naming one digest, or one tag"
root=$(fixture duplicate-digest)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/nats:2.11
    tag: nats-2.11-0a1b2c3d
    digest: $NATS
YAML
run_check tree "$root"
check "a second row on one digest fails" "$(is "$status" 1)"
check "says why one digest is one row" "$(contains "$out" 'one digest names one row')"

root=$(fixture duplicate-tag)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/nats:2.11
    tag: nats-2.10-0a1b2c3d
    digest: $UNKNOWN
YAML
run_check tree "$root"
check "a second row on one tag fails" "$(is "$status" 1)"
check "says the copy would move the tag" "$(contains "$out" 'would move the tag off the first')"

echo "case: rule 2 — a tag that is not the one its row's upstream and digest give it"
# The whole string is read. The eight characters at its end are what makes a shared tag
# impossible: without them the nats row's tag is the tag every digest that image ever has can
# take, and a later copy moves it off the digest this tree's consumers pin.
root=$(fixture tag-without-digest)
sed -i 's/tag: nats-2.10-0a1b2c3d/tag: nats-2.10/' "$root/.github/ci-images.yaml"
run_check tree "$root"
check "a tag without those characters fails" "$(is "$status" 1)"
check "names the tag it read" "$(contains "$out" 'tag nats-2.10 is not nats-2.10-0a1b2c3d')"
check "and the tag the row should carry" "$(contains "$out" 'Name this row nats-2.10-0a1b2c3d')"

root=$(fixture tag-suffix-alone)
sed -i 's/tag: nats-2.10-0a1b2c3d/tag: anything-0a1b2c3d/' "$root/.github/ci-images.yaml"
run_check tree "$root"
check "a tag that ends with them and names another image fails" "$(is "$status" 1)"
check "naming the whole tag the rule gives it" \
  "$(contains "$out" 'tag anything-0a1b2c3d is not nats-2.10-0a1b2c3d')"

root=$(fixture tag-without-digest-untagged-upstream)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/ubuntu@$UNKNOWN
    tag: ubuntu
    digest: $UNKNOWN
YAML
run_check tree "$root"
check "a row whose upstream names no tag fails the same way" "$(is "$status" 1)"
check "and is named the digest alone" "$(contains "$out" 'Name this row ubuntu-9f8e7d6c')"

echo "case: a row this repository builds, and the job that runs in it"
# A built row carries the Dockerfile it is built from where a copied row carries its upstream.
# Nothing copies it: its main-only publisher pushes it, but the package holds it
# like any other row, so the package mode reads it like any other row.
root=$(fixture built-row)
browser_row "$root"
browser_job "$root" "$BROWSER"
run_check tree "$root"
check "the tree mode exits 0" "$(is "$status" 0)"
check "counts the built row with the rest" "$(contains "$out" 'holds 5 row(s);')"
LABELS="$BROWSER=$(recipe "$root")" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and reports it held like the others" \
  "$(contains "$out" 'holds 5 row(s), 5 of them in the package')"

echo "case: rules 8 and 10 — the pgvector-textsearch recipe and its own label"
root=$(fixture pgvector-textsearch)
browser_row "$root"
outputs=$(cd "$root" && python3 .github/scripts/ci_images.py "$PGVECTOR_DOCKERFILE" "${PGVECTOR_DOCKERFILE%/*}")
check "the first push has no pgvector-textsearch row" "$(contains "$outputs" '^digest=$')"
check "the workflow selects the requested Dockerfile's image key" "$(contains "$outputs" '^image-key=pgvector-textsearch$')"
check "the workflow reads the selected Dockerfile's label" "$(contains "$outputs" "^label=$PGVECTOR_LABEL$")"
check "pgvector-textsearch builds on amd64 and arm64" "$(contains "$outputs" '^platforms=\["linux/amd64", "linux/arm64"\]$')"
browser_outputs=$(cd "$root" && python3 .github/scripts/ci_images.py .github/docker/browser.Dockerfile .github/docker)
check "the browser still builds on amd64 alone" "$(contains "$browser_outputs" '^platforms=\["linux/amd64"\]$')"
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: ./$PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-718293a4
    digest: $PGVECTOR_TEXTSEARCH
YAML
run_check tree "$root"
check "rule 8 accepts both Dockerfiles" "$(is "$status" 0)"
published=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
outputs=$(cd "$root" && python3 .github/scripts/ci_images.py "$PGVECTOR_DOCKERFILE" "${PGVECTOR_DOCKERFILE%/*}")
check "the workflow reads the row regardless of a leading ./" "$(contains "$outputs" "^digest=$PGVECTOR_TEXTSEARCH$")"
check "the workflow computes its own recipe hash" "$(contains "$outputs" "^source=$published$")"
labels="$BROWSER:$BROWSER_LABEL=$(recipe "$root")"
LABELS="$labels $PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL=$published $PGVECTOR_TEXTSEARCH:$BROWSER_LABEL=wrong" \
  run_check package "$root"
check "rule 10 reads each Dockerfile's own recipe label" "$(is "$status" 0)"
check "both built rows were compared" "$(contains "$out" '2 built row(s) at the build recipe this tree holds')"
LABELS="$labels $PGVECTOR_TEXTSEARCH:$BROWSER_LABEL=$published" run_check package "$root"
check "the browser label alone cannot satisfy rule 10 for pgvector-textsearch" "$(is "$status" 1)"
check "the refusal names the missing label" "$(contains "$out" "no $PGVECTOR_LABEL label")"

printf '\n# changed pgvector publisher\n' >> "$root/$PGVECTOR_WORKFLOW"
edited=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
check "the pgvector workflow changes its recipe" "$(is "$(is "$published" "$edited")" false)"
check "the pgvector workflow leaves the browser recipe unchanged" \
  "$(is "$(recipe "$root")" "${labels#*=}")"
LABELS="$labels $PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL=$published" run_check package "$root"
check "the stale pgvector recipe is refused" "$(is "$status" 1)"
check "the refusal names the pgvector workflow and recipe hash" \
  "$(contains "$out" "$PGVECTOR_WORKFLOW and its registered inputs hash to sha256 $edited")"
LABELS="$labels $PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL=$edited" run_check package "$root"
check "updating that image's label restores admission without changing the browser" "$(is "$status" 0)"

echo "case: a PostgreSQL recipe edit can retain only its unchanged base pin"
root=$(fixture pgvector-recipe-edited)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: $PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-718293a4
    digest: $PGVECTOR_TEXTSEARCH
YAML
published=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
base=$(commit_base "$root")
amd64="$PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL:linux/amd64"
arm64="$PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL:linux/arm64"
stale=${UNKNOWN#sha256:}
RECIPE_BASE=$base LABELS="$amd64=$stale $arm64=$stale" run_check package "$root"
check "an unchanged PostgreSQL recipe cannot keep a stale pin" "$(is "$status" 1)"
printf '\n# offline input preparation\n' >> "$root/$PGVECTOR_WORKFLOW"
edited=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
RECIPE_BASE=$base LABELS="$amd64=$published $arm64=$published" run_check package "$root"
check "a PostgreSQL recipe edit can keep its unchanged base pin" "$(is "$status" 0)"
RECIPE_BASE=$base LABELS="$amd64=$published" run_check package "$root"
check "an unreadable PostgreSQL arm64 child is still refused" "$(is "$status" 1)"
RECIPE_BASE=$base LABELS="$arm64=$published" run_check package "$root"
check "an unreadable PostgreSQL amd64 child is still refused" "$(is "$status" 1)"
RECIPE_BASE=$base run_check package "$root"
check "a PostgreSQL image with no readable label is still refused" "$(is "$status" 1)"
LABELS="$amd64=$published $arm64=$published" run_check package "$root"
check "a stale PostgreSQL pin still fails without a base" "$(is "$status" 1)"
RECIPE_BASE=0123456789abcdef0123456789abcdef01234567 \
  LABELS="$amd64=$published $arm64=$published" run_check package "$root"
check "a stale PostgreSQL pin still fails with an unreadable base" "$(is "$status" 1)"
RECIPE_BASE=$base LABELS="$amd64=$edited $arm64=$edited" run_check package "$root"
check "the current PostgreSQL recipe on both platforms is admitted" "$(is "$status" 0)"
sed -i "s/$PGVECTOR_TEXTSEARCH/$UNKNOWN/" "$root/.github/ci-images.yaml"
RECIPE_BASE=$base LABELS="$UNKNOWN:$PGVECTOR_LABEL=$published" run_check package "$root"
check "a replacement PostgreSQL digest with an older recipe is still refused" "$(is "$status" 1)"
sed -i 's/tag: pgvector-textsearch-718293a4/tag: pgvector-textsearch-9f8e7d6c/' \
  "$root/.github/ci-images.yaml"
RECIPE_BASE=$base \
  LABELS="$UNKNOWN:$PGVECTOR_LABEL:linux/amd64=$published $UNKNOWN:$PGVECTOR_LABEL:linux/arm64=$published" \
  run_check package "$root"
check "a replacement PostgreSQL digest fails even with readable labels on both platforms" "$(is "$status" 1)"

echo "case: a PostgreSQL recipe edit requires one valid base pin"
for pin in absent invalid duplicate; do
  root=$(fixture "pgvector-recipe-$pin-base-pin")
  cp "$root/.github/ci-images.yaml" "$work/pgvector-$pin-inventory.yaml"
  if [ "$pin" != absent ]; then
    digest=$PGVECTOR_TEXTSEARCH
    if [ "$pin" = invalid ]; then digest=sha256:notadigest; fi
    cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: $PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-718293a4
    digest: $digest
YAML
  fi
  if [ "$pin" = duplicate ]; then
    cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: ./$PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-9f8e7d6c
    digest: $UNKNOWN
YAML
  fi
  published=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
  base=$(commit_base "$root")
  cp "$work/pgvector-$pin-inventory.yaml" "$root/.github/ci-images.yaml"
  cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: $PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-718293a4
    digest: $PGVECTOR_TEXTSEARCH
YAML
  echo 'RUN echo the edited PostgreSQL recipe' >> "$root/$PGVECTOR_DOCKERFILE"
  RECIPE_BASE=$base \
    LABELS="$PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL:linux/amd64=$published $PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL:linux/arm64=$published" \
    run_check package "$root"
  check "PostgreSQL refuses a stale pin when the base pin is $pin" "$(is "$status" 1)"
done

echo "case: rule 8 — a built row naming a Dockerfile the build workflow does not build"
# .github/workflows/ci-image-build.yaml builds the Dockerfiles ci_images.py's BUILT_IMAGES
# registers. A row built from another file is a row nothing pushes, so no image of the package
# was pushed from it and rule 10 below refuses it over the network — the case after this one is
# that refusal — while the tree alone says the same, so the tree mode is where it is said on
# every change.
root=$(fixture built-other-dockerfile)
cp "$root/.github/docker/browser.Dockerfile" "$root/.github/docker/other.Dockerfile"
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: .github/docker/other.Dockerfile
    tag: other-60718293
    digest: $BROWSER
YAML
browser_job "$root" "$BROWSER"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the file the row gives and the files that workflow builds" \
  "$(contains "$out" 'this row is built from .github/docker/other.Dockerfile, and .github/scripts/ci_images.py.s BUILT_IMAGES registers no build for it')"
check "and names both registered Dockerfiles" \
  "$(contains "$out" '.github/docker/browser.Dockerfile, .github/pgvector-textsearch/pgvector-textsearch.Dockerfile')"

echo "case: rule 10 — two Dockerfiles of one directory are two recipes"
# What rule 8 says rule 10 does, done. The two files share a context directory, so the files
# hashed are the same files and the workflow is the same workflow: the Dockerfile's own path is
# what tells the two recipes apart, folded into the hash by .github/scripts/ci_images.py's
# recipe_sha256. Without it this row would carry the very sha256 the published browser image's
# label holds. The package mode refuses the row before it hashes, because BUILT_IMAGES
# registers no label for that file; the hash check is what keeps a later registration of it
# from passing on the browser image's sha256.
root=$(fixture built-two-dockerfiles)
cp "$root/.github/docker/browser.Dockerfile" "$root/.github/docker/other.Dockerfile"
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: .github/docker/other.Dockerfile
    tag: other-60718293
    digest: $BROWSER
YAML
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
other=$(recipe "$root" .github/docker/other.Dockerfile)
check "the two Dockerfiles of one directory hash to two recipes" \
  "$(is "$(is "$published" "$other")" false)"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"

echo "case: rule 10 — a built row whose image was built from the recipe this tree holds"
# The build labels the image with its recipe hash. The pinned digest names the image
# the publisher puts in the package. The package check reads the label at that digest.
root=$(fixture built-label-matches)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
LABELS="$BROWSER=$published" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and counts the built row it compared" "$(contains "$out" '1 built row(s) at the build recipe this tree holds')"

echo "case: every preparation input changes the browser recipe"
for input in .github/docker/browser-packages.lock.json tools/go.mod \
  tools/bazelci/cmd/browser-inputs/main.go tools/bazelci/pins/rows.go \
  tools/bazelci/pins/buildargs.go tools/bazelci/pins/inventory.go .github/ci-tools.yaml; do
  root=$(fixture "recipe-preparation-${input//\//-}")
  before=$(recipe "$root")
  pg_before=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
  if [ "$input" = .github/ci-tools.yaml ]; then
    sed -i 's|https://example.invalid/key.asc|https://example.invalid/rotated.asc|' "$root/$input"
  else
    printf '\n' >> "$root/$input"
  fi
  after=$(recipe "$root")
  check "$input changes identity ($before -> $after)" "$(is "$(is "$before" "$after")" false)"
  pg_after=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
  if [ "$input" = .github/docker/browser-packages.lock.json ]; then
    check "the browser lock leaves the PostgreSQL recipe unchanged" "$(is "$pg_before" "$pg_after")"
  else
    check "$input changes the PostgreSQL preparation identity" "$(is "$(is "$pg_before" "$pg_after")" false)"
  fi
done

root=$(fixture recipe-preparation-add-rename)
before=$(recipe "$root")
printf 'package pins\n' > "$root/tools/bazelci/pins/extra.go"
added=$(recipe "$root")
check "a newly compiled preparation source changes identity" "$(is "$(is "$before" "$added")" false)"
mv "$root/tools/bazelci/pins/extra.go" "$root/tools/bazelci/pins/renamed.go"
check "renaming a preparation source changes identity" "$(is "$(is "$added" "$(recipe "$root")")" false)"

root=$(fixture recipe-unrelated-files)
browser_row "$root"
before=$(recipe "$root")
printf 'unrelated\n' > "$root/README.md"
printf 'package pins\n' > "$root/tools/bazelci/pins/rows_test.go"
sed -i 's/version: old/version: new/' "$root/.github/ci-tools.yaml"
sed -i "s/$BROWSER/$UNKNOWN/" "$root/.github/ci-images.yaml"
check "unrelated files, tests, tool rows and the output pin leave identity unchanged" "$(is "$(recipe "$root")" "$before")"

echo "case: an unchanged preparation recipe extracts every historical input"
root=$(fixture recipe-preparation-base)
browser_row "$root"
base=$(commit_base "$root")
stale=8888888888888888888888888888888888888888888888888888888888888888
RECIPE_BASE=$base LABELS="$BROWSER=$stale" run_check package "$root"
check "the stale pin is refused" "$(is "$status" 1)"
check "all preparation paths were extracted under the base's own hash rule" "$(contains "$out" "This change leaves the recipe as $base holds it")"
printf '\n' >> "$root/tools/bazelci/pins/rows.go"
RECIPE_BASE=$base LABELS="$BROWSER=$stale" run_check package "$root"
check "a preparation edit can retain the unchanged base pin" "$(is "$status" 0)"
sed -i "s/$BROWSER/$UNKNOWN/" "$root/.github/ci-images.yaml"
RECIPE_BASE=$base LABELS="$UNKNOWN=$stale" run_check package "$root"
check "a preparation edit cannot replace the base pin" "$(is "$status" 1)"

root=$(fixture recipe-preparation-missing)
browser_row "$root"
rm "$root/tools/go.mod"
LABELS="$BROWSER=$stale" run_check package "$root"
check "a missing preparation input fails closed" "$(is "$status" 1)"
check "the refusal names that input" "$(contains "$out" 'build recipe could not be hashed: .*tools/go.mod')"

echo "case: rule 10 — a built index must carry the recipe on both platforms"
root=$(fixture built-index)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: $PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-718293a4
    digest: $PGVECTOR_TEXTSEARCH
YAML
published=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
amd64="$PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL:linux/amd64"
arm64="$PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL:linux/arm64"
LABELS="$amd64=$published $arm64=$published" run_check package "$root"
check "passes when both platforms carry the recipe" "$(is "$status" 0)"
LABELS="$amd64=$published" run_check package "$root"
check "refuses a missing arm64 child" "$(is "$status" 1)"
check "names the missing arm64 read" "$(contains "$out" "no $PGVECTOR_LABEL label after it for linux/arm64")"
LABELS="$amd64=$published $arm64=${UNKNOWN#sha256:}" run_check package "$root"
check "refuses an old arm64 child even when amd64 matches" "$(is "$status" 1)"
check "names the stale arm64 label" "$(contains "$out" "carries sha256 ${UNKNOWN#sha256:} in its $PGVECTOR_LABEL label for linux/arm64")"

echo "case: rule 10 — a built row whose image was built from another Dockerfile"
# The package still holds the old image after this edit. Rule 10 checks that the pin
# and recipe agree, including when the row's digest and tag are valid.
root=$(fixture built-label-stale)
browser_row "$root"
browser_job "$root" "$BROWSER"
# This is the label the old image carries.
published=$(recipe "$root")
echo 'RUN echo a layer the published image does not carry' \
  >> "$root/.github/docker/browser.Dockerfile"
edited=$(recipe "$root")
check "the edit moved the recipe's hash" "$(is "$(is "$published" "$edited")" false)"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the sha256 this tree's recipe hashes to" "$(contains "$out" "$edited")"
check "and the sha256 the published image carries" \
  "$(contains "$out" "the image at that digest carries sha256 $published in its legion.browser-image.source-sha256 label")"
# The tree mode reads the same edited Dockerfile and passes: the label is on the published
# image, so no read of this tree can tell the two apart, which is why rule 10 is the package
# mode's.
run_check tree "$root"
check "and the tree mode passes the same tree" "$(is "$status" 0)"

echo "case: rule 10 — recipe ahead of the pin, and this change edits it"
# Only main publishes the image. A declared base reaches the package target through CI_BASE_SHA,
# then its keyed fetch passes that commit's merge base with main as RECIPE_BASE. A recipe edit can
# retain that base pin.
root=$(fixture built-label-recipe-edited)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
base=$(commit_base "$root")
echo 'RUN echo the edit this change makes' >> "$root/.github/docker/browser.Dockerfile"
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and counts the built row behind the recipe this change edits" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"
# A label that differs is admitted, never a read that gave none: an image with no label at the
# pinned digest was built from no recipe at all.
RECIPE_BASE=$base run_check package "$root"
check "and a read that gave no label is refused all the same" "$(is "$status" 1)"

echo "case: rule 10 — base and current rows use equivalent Dockerfile paths"
for dotted in base current; do
  root=$(fixture "built-label-path-equivalent-$dotted")
  browser_row "$root"
  browser_job "$root" "$BROWSER"
  if [ "$dotted" = base ]; then
    sed -i 's|built: .github/docker/browser.Dockerfile|built: ./.github/docker/browser.Dockerfile|' \
      "$root/.github/ci-images.yaml"
  fi
  published=$(recipe "$root")
  base=$(commit_base "$root")
  if [ "$dotted" = base ]; then
    sed -i 's|built: ./.github/docker/browser.Dockerfile|built: .github/docker/browser.Dockerfile|' \
      "$root/.github/ci-images.yaml"
  else
    sed -i 's|built: .github/docker/browser.Dockerfile|built: ./.github/docker/browser.Dockerfile|' \
      "$root/.github/ci-images.yaml"
  fi
  echo 'RUN echo the edited recipe' >> "$root/.github/docker/browser.Dockerfile"
  RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
  check "accepts the unchanged valid pin with ./ on the $dotted row" "$(is "$status" 0)"
done

echo "case: rule 10 — a base row for another Dockerfile is not the browser base pin"
root=$(fixture built-label-base-other-dockerfile)
browser_row "$root"
browser_job "$root" "$BROWSER"
cp "$root/.github/docker/browser.Dockerfile" "$root/.github/docker/other.Dockerfile"
published=$(recipe "$root")
sed -i 's|built: .github/docker/browser.Dockerfile|built: .github/docker/other.Dockerfile|' \
  "$root/.github/ci-images.yaml"
base=$(commit_base "$root")
sed -i 's|built: .github/docker/other.Dockerfile|built: .github/docker/browser.Dockerfile|' \
  "$root/.github/ci-images.yaml"
echo 'RUN echo the edited recipe' >> "$root/.github/docker/browser.Dockerfile"
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "refuses to retain another Dockerfile's pin" "$(is "$status" 1)"

echo "case: rule 10 — an edited recipe has no existing base pin to retain"
root=$(fixture built-label-recipe-no-base-pin)
published=$(recipe "$root")
base=$(commit_base "$root")
browser_row "$root"
echo 'RUN echo the recipe edit' >> "$root/.github/docker/browser.Dockerfile"
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "refuses the stale pin" "$(is "$status" 1)"
check "names the base whose inventory it read" "$(contains "$out" "$base")"

echo "case: rule 10 — an edited recipe cannot roll back to an older image"
root=$(fixture built-label-recipe-rollback)
older=sha256:17a35d9c2155340217a35d9c2155340217a35d9c2155340217a35d9c21553402
older_recipe=$(recipe "$root")
cp "$root/.github/ci-images.yaml" "$work/browser-rollback-rows.yaml"
echo 'RUN echo the base recipe' >> "$root/.github/docker/browser.Dockerfile"
browser_row "$root"
base=$(commit_base "$root")
cp "$work/browser-rollback-rows.yaml" "$root/.github/ci-images.yaml"
browser_row "$root" "$older"
echo 'RUN echo the recipe edit' >> "$root/.github/docker/browser.Dockerfile"
RECIPE_BASE=$base LABELS="$older=$older_recipe" run_check package "$root"
check "refuses the rollback" "$(is "$status" 1)"
check "names the base pin that the recipe edit can retain" "$(contains "$out" "$BROWSER")"

echo "case: rule 10 — recipe ahead of the pin, and this change leaves it as its base holds it"
# The base already has the edited recipe. This check must refuse the old pin.
root=$(fixture built-label-recipe-unchanged)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
echo 'RUN echo an edit main merged and nothing pinned' >> "$root/.github/docker/browser.Dockerfile"
base=$(commit_base "$root")
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "and names the base it compared" "$(contains "$out" "$base")"

echo "case: rule 10 — recipe ahead of the pin, and the base names a commit this checkout lacks"
# A base that cannot be read is refused by name, never taken for a change that edits the recipe.
root=$(fixture built-label-recipe-unread-base)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
commit_base "$root" > /dev/null
echo 'RUN echo an edit' >> "$root/.github/docker/browser.Dockerfile"
missing_commit=0123456789abcdef0123456789abcdef01234567
RECIPE_BASE=$missing_commit LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the base it could not read" "$(contains "$out" "$missing_commit")"

echo "case: rule 10 — recipe ahead of the pin, and the base holds no such recipe"
# The change that adds the Dockerfile, or the build workflow, adds the recipe: it edits it.
root=$(fixture built-label-recipe-new)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
mv "$root/.github/workflows/browser-image.yaml" "$work/browser-image-new.yaml"
base=$(commit_base "$root")
mv "$work/browser-image-new.yaml" "$root/.github/workflows/browser-image.yaml"
echo 'RUN echo the recipe this change adds' >> "$root/.github/docker/browser.Dockerfile"
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and counts the built row behind the recipe this change adds" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"

echo "case: rule 10 — the hash rule changes, and the recipe's files do not"
# A change to .github/scripts/ci_images.py that moves recipe_sha256's output edits the recipe as
# surely as an edit of the Dockerfile: the pinned image's label was written under the old rule.
# The base is hashed with the base's own copy of the rule, so the two hashes differ and the pin
# behind is admitted; hashed with this tree's rule, the same files gave the same hash.
root=$(fixture built-label-rule-changed)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
base=$(commit_base "$root")
cat >> "$root/.github/scripts/ci_images.py" <<'PY'


_RULE_BEFORE = recipe_sha256


def recipe_sha256(dockerfile: str, workflow: str, *rest, **named) -> str:
    """A new rule: the old hash, folded again with a version."""
    before = _RULE_BEFORE(dockerfile, workflow, *rest, **named)
    return hashlib.sha256(f"v2\0{before}".encode()).hexdigest()
PY
check "the new rule moved this tree's hash" "$(is "$(is "$published" "$(recipe "$root")")" false)"
check "and the recipe's files are the base's" \
  "$(is "$(git -C "$root" status --porcelain -- .github/docker .github/workflows/browser-image.yaml)" "")"
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and counts the built row behind the recipe this change edits" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"

echo "case: the native package path fetches its declared immutable base in the actual checkout"
# The base is a commit of main, so its merge base with main is the base itself.
root=$(fixture package-keyed-base)
browser_row "$root"
published=$(recipe "$root")
base=$(commit_base "$root")
echo 'RUN echo the changed candidate' >> "$root/.github/docker/browser.Dockerfile"
git -C "$root" add -A
git -C "$root" -c user.name=test -c user.email=test@example.invalid commit -q -m head
# Match GitHub's ability to serve a reachable base by immutable SHA.
git -C "$root" config uploadpack.allowReachableSHA1InWant true
checkout="$work/package-keyed-checkout"
git clone -q --depth=1 "file://$root" "$checkout"
check "the shallow checkout initially lacks the base object" \
  "$(git -C "$checkout" cat-file -e "$base^{commit}" 2>/dev/null && echo false || echo true)"
set +e
out=$(CI_BASE_SHA="$base" RECIPE_BASE=not-the-declared-base GITHUB_EVENT_NAME=unread-event \
  CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$BROWSER=$published" \
  "$checkout/.github/scripts/check-ci-images.sh" package 2>&1)
status=$?
set -e
check "the actual package entrypoint admits the retained base pin" "$(is "$status" 0)"
check "and hashes the fetched recipe under its own rule" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"
check "the base object is available at the executed working path" \
  "$(git -C "$checkout" cat-file -e "$base^{commit}" && echo true || echo false)"

# branch_commit <root> <branch> <message>: starts <branch> at the fixture's HEAD, commits the whole
# tree on it, and echoes that commit.
branch_commit() {
  git -C "$1" checkout -q -b "$2"
  git -C "$1" add -A
  git -C "$1" -c user.name=test -c user.email=test@example.invalid commit -q -m "$3"
  git -C "$1" rev-parse HEAD
}

# run_keyed <root> <CI_BASE_SHA> <label>: runs the package mode as its target does in CI, in a
# checkout one commit deep of the fixture's HEAD, as actions/checkout leaves a run's tree, with
# CI_BASE_SHA set and the browser row's image labelled <label>. Sets `out` and `status` as
# run_check does.
run_keyed() {
  local checkout
  checkout="$work/$(basename "$1")-checkout"
  # Match GitHub's ability to serve a reachable commit by its sha.
  git -C "$1" config uploadpack.allowReachableSHA1InWant true
  git clone -q --depth=1 "file://$1" "$checkout"
  set +e
  out=$(CI_BASE_SHA="$2" CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$BROWSER=$3" \
    "$checkout/.github/scripts/check-ci-images.sh" package 2>&1)
  status=$?
  set -e
}

echo "case: rule 10 — a pull request stacked on a branch whose stack edits the recipe keeps main's pin"
# The change that reaches main is the whole stack, so rule 10 measures against the merge base of
# the run's base with main. Main holds the recipe the pinned image is labelled with; the stack's
# branch edits the recipe and keeps that pin; the pull request on that branch edits nothing of
# the recipe. The run checks out the pull request's commit on the branch, as it would GitHub's
# merge commit, whose first parent, the branch's head, is the run's base: that head already holds
# the edited recipe, and the commit of main under it does not.
root=$(fixture package-stacked-recipe-edited)
browser_row "$root"
published=$(recipe "$root")
main_commit=$(commit_base "$root")
echo 'RUN echo the recipe edit the stack makes' >> "$root/.github/docker/browser.Dockerfile"
stack=$(branch_commit "$root" stack 'the stack edits the recipe')
echo 'the pull request edits no file of the recipe' > "$root/pull-request.txt"
branch_commit "$root" pull-request 'the pull request' > /dev/null
run_keyed "$root" "$stack" "$published"
check "the package mode exits 0" "$(is "$status" 0)"
check "and counts the built row behind the recipe the stack edits" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"
check "and measures against the commit of main under the stack" \
  "$(contains "$out" "$main_commit, the merge base of CI_BASE_SHA $stack with main ")"

echo "control: rule 10 — a pull request stacked on a branch whose stack leaves the recipe as main holds it"
# Main's own window: main holds an edited recipe and still pins the image labelled with the
# recipe before it. Neither the stack's branch nor the pull request on it edits the recipe, so
# the commit of main under the stack holds the recipe this tree holds, and the pin is refused.
root=$(fixture package-stacked-recipe-unchanged)
browser_row "$root"
published=$(recipe "$root")
echo 'RUN echo an edit main merged and nothing pinned' >> "$root/.github/docker/browser.Dockerfile"
commit_base "$root" > /dev/null
echo 'the stack edits no file of the recipe' > "$root/stack.txt"
stack=$(branch_commit "$root" stack 'the stack')
echo 'the pull request edits no file of the recipe' > "$root/pull-request.txt"
branch_commit "$root" pull-request 'the pull request' > /dev/null
run_keyed "$root" "$stack" "$published"
check "fails" "$(is "$status" 1)"
check "and says the change leaves the recipe as its base holds it" \
  "$(contains "$out" 'This change leaves the recipe as [0-9a-f]* holds it')"

echo "case: the actual package entrypoint cannot fetch a base"
root=$(fixture package-no-base)
browser_row "$root"
published=$(recipe "$root")
cat > "$root/.github/scripts/edited-migrations-base.sh" <<'SH'
#!/usr/bin/env bash
echo "::error::the stand-in base script could not fetch a base" >&2
exit 2
SH
set +e
out=$(CI_BASE_SHA=0123456789abcdef0123456789abcdef01234567 \
  CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$BROWSER=$published" \
  "$root/.github/scripts/check-ci-images.sh" package 2>&1)
status=$?
set -e
check "a current label still passes" "$(is "$status" 0)"
check "the package check compared that label" \
  "$(contains "$out" '1 built row(s) at the build recipe this tree holds')"
echo 'RUN echo a recipe edit without a readable base' >> "$root/.github/docker/browser.Dockerfile"
set +e
out=$(CI_BASE_SHA=0123456789abcdef0123456789abcdef01234567 \
  CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$BROWSER=$published" \
  "$root/.github/scripts/check-ci-images.sh" package 2>&1)
status=$?
set -e
check "a stale label cannot use the failed fetch" "$(is "$status" 1)"

echo "case: the no-base fact of a local plan runs no base helper and takes no RECIPE_BASE from the caller"
# The stand-in helper logs each run and fails; with the fact it must not run. An ambient RECIPE_BASE
# that would admit the stale pin below (the control shows it does) is not read.
root=$(fixture package-no-base-fact)
browser_row "$root"
published=$(recipe "$root")
base=$(commit_base "$root")
cat > "$root/.github/scripts/edited-migrations-base.sh" <<'SH'
#!/usr/bin/env bash
echo ran >> "$HELPER_LOG"
exit 2
SH
: > "$work/helper.log"
# run_no_base_fact <variable>=<value>...: the package mode with the fact, the stand-in for the
# package, an ambient RECIPE_BASE naming the fixture's base, and the variables given.
run_no_base_fact() {
  set +e
  out=$(env HELPER_LOG="$work/helper.log" RECIPE_BASE="$base" CI_IMAGES_MANIFEST_HEAD="$head_script" \
    LABELS="$BROWSER=$published" "$@" "$root/.github/scripts/check-ci-images.sh" package 2>&1)
  status=$?
  set -e
}
run_no_base_fact CI_COMPARISON_KIND=none
check "a current label passes" "$(is "$status" 0)"
check "the package check compared that label" \
  "$(contains "$out" '1 built row(s) at the build recipe this tree holds')"
for refused in "CI_COMPARISON_KIND=commit" "CI_COMPARISON_KIND=" "CI_COMPARISON_KIND=none CI_BASE_SHA=$base"; do
  read -r -a variables <<<"$refused"
  run_no_base_fact "${variables[@]}"
  check "$refused: it fails" "$(is "$status" 1)"
  check "$refused: it reads no package" "$(is "$(contains "$out" 'built row(s) at the build recipe')" false)"
done
echo 'RUN echo the edit this change makes' >> "$root/.github/docker/browser.Dockerfile"
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "control: that RECIPE_BASE admits the pin behind the edited recipe" "$(is "$status" 0)"
run_no_base_fact CI_COMPARISON_KIND=none
check "with the fact the pin behind the recipe is refused" "$(is "$status" 1)"
check "the base helper never ran" "$(is "$(cat "$work/helper.log")" '')"

echo "case: the shared helper moves the recipe and is extracted with the base"
root=$(fixture built-helper-edited)
browser_row "$root"
published=$(recipe "$root")
base=$(commit_base "$root")
echo '# changed build/probe helper' >> "$root/.github/scripts/browser-image.sh"
check "helper bytes move the recipe label" "$(is "$(is "$published" "$(recipe "$root")")" false)"
LABELS="$BROWSER=$published" run_check package "$root"
check "without a base the stale label fails" "$(is "$status" 1)"
RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "with that base the unchanged base pin qualifies" "$(is "$status" 0)"
check "and the extracted base helper was readable" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"

echo "case: rule 10 — a built row whose image was built by another build workflow"
# The half a hash of the Dockerfile alone left uncovered, and the reason this rule hashes the
# recipe: the workflow's own `labels:`, `outputs:`, `platforms:`, `provenance:`, build-args and
# action pin decide the bytes that get pushed, so a change to the build step with the
# Dockerfile untouched is a change the published image does not carry. Whatever selects the
# build for it, a build that read the one file's hash would find it unchanged and push nothing.
root=$(fixture built-label-workflow-moved)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
echo '      - run: echo a build input the published image was not built with' \
  >> "$root/$BUILT_WORKFLOW"
edited=$(recipe "$root")
check "the workflow edit moved the recipe's hash" "$(is "$(is "$published" "$edited")" false)"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the sha256 this tree's recipe hashes to" "$(contains "$out" "$edited")"

echo "case: rule 10 — a built row whose context directory grew a file"
# The other half: the build context is the directory, not the Dockerfile, so a file added
# beside it is a file the next `COPY` can take into the image. Nothing in this tree reads it
# yet, and the hash moves all the same, because what the build receives has changed.
root=$(fixture built-label-context-grew)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
echo 'the entrypoint a later COPY takes' > "$root/.github/docker/entrypoint.sh"
check "the new context file moved the recipe's hash" \
  "$(is "$(is "$published" "$(recipe "$root")")" false)"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the sha256 this tree's recipe hashes to" "$(contains "$out" "$(recipe "$root")")"

echo "case: rule 10 — a tree holding no build workflow"
# The workflow is a recipe input. A missing input is named, rather than causing a traceback.
root=$(fixture built-workflow-missing)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
rm "$root/$BUILT_WORKFLOW"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the workflow that is gone" \
  "$(contains "$out" '.github/workflows/browser-image.yaml')"
check "without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: rule 10 — a tree holding no shared build/probe helper"
root=$(fixture built-helper-missing)
browser_row "$root"
published=$(recipe "$root")
rm "$root/.github/scripts/browser-image.sh"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails and names the helper" \
  "$(is "$status:$(contains "$out" '.github/scripts/browser-image.sh')" 1:true)"
check "without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: rule 10 — a stand-in that answers for the manifest and not for the label"
# CI_IMAGES_MANIFEST_HEAD stands in for the whole of the package read, so a stand-in that
# prints a status and no label has answered half of it. Rule 10 refuses the row rather than
# passing it over: a rule a seam can turn off, with nothing but a count to say it went quiet,
# is a rule nothing holds. LABELS names no digest here, which is that stand-in.
root=$(fixture built-label-unanswered)
browser_row "$root"
browser_job "$root" "$BROWSER"
run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the stand-in and what it left out" \
  "$(contains "$out" "the CI_IMAGES_MANIFEST_HEAD stand-in .* printed a status and no legion.browser-image.source-sha256 label after it")"
check "and says how to answer for the label" \
  "$(contains "$out" "Have it print that label after the status, or unset CI_IMAGES_MANIFEST_HEAD")"
check "and names the sha256 this tree's recipe hashes to" "$(contains "$out" "$(recipe "$root")")"

echo "case: a row carrying both upstream: and built:"
root=$(fixture row-both-kinds)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/ubuntu@$UNKNOWN
    built: .github/docker/browser.Dockerfile
    tag: browser-60718293
    digest: $BROWSER
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says a row is one kind or the other" \
  "$(contains "$out" 'this row carries both .upstream:. and .built:., and a row is one or the other')"
check "and why both cannot stand" \
  "$(contains "$out" 'two different things about where its bytes came from')"

echo "case: a row carrying neither upstream: nor built:"
root=$(fixture row-neither-kind)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - tag: browser-60718293
    digest: $BROWSER
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names both keys" "$(contains "$out" 'this row carries neither .upstream:. nor .built:.')"
check "and says what each of them is" \
  "$(contains "$out" 'the Dockerfile this repository builds the image from')"

echo "case: a built row whose tag is not its Dockerfile's name and the digest"
root=$(fixture built-tag-wrong)
browser_row "$root"
sed -i 's/tag: browser-60718293/tag: browser-image/' "$root/.github/ci-images.yaml"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the tag the rule gives it" \
  "$(contains "$out" "tag browser-image is not browser-60718293, the tag this row's Dockerfile and digest give it")"
check "and what to name the row" "$(contains "$out" 'Name this row browser-60718293')"

echo "case: a built row whose Dockerfile this tree does not hold"
root=$(fixture built-file-missing)
browser_row "$root"
sed -i 's|built: .github/docker/browser.Dockerfile|built: .github/docker/gone.Dockerfile|' \
  "$root/.github/ci-images.yaml"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the path it looked for" \
  "$(contains "$out" 'this row is built from .github/docker/gone.Dockerfile')"
check "and says nothing builds the row" "$(contains "$out" 'so nothing builds the row')"

echo "case: rule 3 — a version pinned elsewhere that no row carries"
root=$(fixture bun-drift)
sed -i 's|upstream: docker.io/oven/bun:1.3.14|upstream: docker.io/oven/bun:1.4.2|' \
  "$root/.github/ci-images.yaml"
run_check tree "$root"
check "a tree whose every bun row moved off the pin fails" "$(is "$status" 1)"
check "names the pin" "$(contains "$out" '.bun-version locks 1.3.14')"
check "and the row it wants" "$(contains "$out" 'no row copies oven/bun:1.3.14')"
check "and the order of a bump" "$(contains "$out" 'Raising Bun is two commits')"

root=$(fixture golang-drift)
sed -i 's|^go 1.25.0$|go 1.26.3|' "$root/go.work"
run_check tree "$root"
check "a tree whose golang row is not the pinned release fails" "$(is "$status" 1)"
check "names the pin" "$(contains "$out" 'the version go.work pins, go 1.26.3')"
check "and what to write" "$(contains "$out" 'golang:1.26.3-alpine')"

root=$(fixture golang-no-go-line)
printf 'use ./tools\n' > "$root/go.work"
run_check tree "$root"
check "a go.work with no go line fails" "$(is "$status" 1)"
check "names the line it lacks" "$(contains "$out" 'go.work declares no `go <version>` line')"

# The first commit of a bump: the next version's row lands, and is copied, while the pin and
# every FROM still name the version before it. An extra row is admitted for that reason.
root=$(fixture next-version-rows)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/oven/bun:1.4.2-slim
    tag: bun-1.4.2-slim-4e5f6071
    digest: sha256:4e5f60718293a4b54e5f60718293a4b54e5f60718293a4b54e5f60718293a4b5
YAML
golang_next_row "$root"
run_check tree "$root"
check "a row for the next Bun and Go, beside the pinned rows, passes" "$(is "$status" 0)"

echo "case: rule 4 — a reference on another registry"
root=$(fixture other-registry)
cat > "$root/packages/envoy/internal/testpg/testpg.go" <<YAML
package testpg

const Image = "docker.io/pgvector/pgvector@$NATS"
YAML
run_check tree "$root"
check "a docker.io reference fails" "$(is "$status" 1)"
check "names the registry it found" "$(contains "$out" 'this string names docker.io/pgvector/pgvector')"
check "and the one package" "$(contains "$out" "a copy in $REGISTRY")"

echo "case: rule 5 — a reference that is not pinned by digest"
root=$(fixture tag-not-digest)
sed -i "s|image: $REGISTRY@$NATS|image: $REGISTRY:nats-2.10-0a1b2c3d|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a tagged reference fails" "$(is "$status" 1)"
check "says a tag can move" "$(contains "$out" 'a name the registry can move')"
check "names the service and its line" "$(contains "$out" "ci.yaml${colon}8: the nats service")"

echo "case: rule 6 — a reference whose digest no row holds"
root=$(fixture digest-unknown)
sed -i "s|$NATS|$UNKNOWN|" "$root/packages/envoy-client/test/nats-server.ts"
run_check tree "$root"
check "a digest outside the file fails" "$(is "$status" 1)"
check "names the file to add it to" "$(contains "$out" 'names a digest no row of .github/ci-images.yaml holds')"
check "and the line to edit" "$(contains "$out" "nats-server.ts${colon}1:")"

# A job's container is read from the parsed YAML, like a service's image, and rule 6 reads its
# digest against the rows whatever kind of row holds it.
root=$(fixture container-digest-unknown)
browser_job "$root" "$UNKNOWN"
run_check tree "$root"
check "a container on a digest outside the file fails" "$(is "$status" 1)"
check "names the container it read" \
  "$(contains "$out" "this job's container image names a digest no row of .github/ci-images.yaml holds")"

echo "case: rule 7 — a reference on a golang row at another version than go.work's go line"
# A bump's first commit lands the next Go's row beside the pinned one, and rule 3 admits it. A
# FROM moved onto that row before the go line would build its stage with a Go no module builds
# with, so every reference is read against that line.
root=$(fixture golang-from-off-the-go-line)
golang_next_row "$root"
sed -i "s|$GOLANG|$GOLANG_NEXT|" "$root/packages/envoy/docker/Dockerfile"
run_check tree "$root"
check "a FROM on the other golang row fails" "$(is "$status" 1)"
check "names the row and the Go it copies" \
  "$(contains "$out" 'the row for docker.io/library/golang:1.26.3-alpine on line .*, which copies Go 1.26.3-alpine')"
check "and the go line it disagrees with" "$(contains "$out" 'go.work pins go 1.25.0')"
check "and the line of the FROM" "$(contains "$out" "packages/envoy/docker/Dockerfile${colon}1:")"

root=$(fixture golang-from-moved-with-the-go-line)
golang_next_row "$root"
sed -i "s|$GOLANG|$GOLANG_NEXT|" "$root/packages/envoy/docker/Dockerfile"
sed -i 's|^go 1.25.0$|go 1.26.3|' "$root/go.work"
run_check tree "$root"
check "the go line and the FROM moved together passes" "$(is "$status" 0)"

# The same rows, with Docker Hub's implicit `library/` left out of the golang upstreams:
# docker.io/golang:1.25.0-alpine and docker.io/library/golang:1.25.0-alpine are one image. Rule
# 3 and rule 7 read a repository of one path element under `library/`, so both rules read the
# two spellings alike. Reading the row's text instead would lose the pinned row to rule 3 and
# hide the FROM below from rule 7.
root=$(fixture golang-short-spelling)
sed -i 's|upstream: docker.io/library/golang:|upstream: docker.io/golang:|' \
  "$root/.github/ci-images.yaml"
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/golang:1.26.3-alpine
    tag: golang-1.26.3-alpine-5f607182
    digest: $GOLANG_NEXT
YAML
sed -i "s|$GOLANG|$GOLANG_NEXT|" "$root/packages/envoy/docker/Dockerfile"
run_check tree "$root"
check "a FROM on the short-spelled other golang row fails" "$(is "$status" 1)"
check "names that row and the Go it copies" \
  "$(contains "$out" 'the row for docker.io/golang:1.26.3-alpine on line .*, which copies Go 1.26.3-alpine')"
check "and rule 3 reads the pinned row under its short spelling" \
  "$(is "$(contains "$out" 'no row copies library/golang')" false)"

echo "case: rule 9 — a row the package does not hold"
root=$(fixture not-published)
MISSING=$GOLANG run_check package "$root"
check "a row ghcr.io answers 404 for fails" "$(is "$status" 1)"
check "names the row and the status" "$(contains "$out" 'is not in the package: a manifest HEAD answered 404')"

root=$(fixture published)
MISSING=$UNKNOWN run_check package "$root"
check "a 404 on a digest no row holds changes nothing" "$(is "$status" 0)"

echo "case: a matrix flag can select one literal service image or no service"
for variant in pinned unpinned opaque; do
  root=$(fixture "conditional-service-$variant")
  case "$variant" in
    pinned) expr="\${{ matrix.model.postgres && '$REGISTRY@$NATS' || '' }}" ;;
    unpinned) expr="\${{ matrix.model.postgres && '$REGISTRY@$UNKNOWN' || '' }}" ;;
    opaque) expr="\${{ matrix.model.postgres && matrix.model.image || '' }}" ;;
  esac
  sed -i "s~image: $REGISTRY@$NATS~image: ${expr//&/\\&}~" "$root/.github/workflows/ci.yaml"
  run_check tree "$root"
  case "$variant" in
    pinned) check "the pinned literal passes" "$(is "$status" 0)" ;;
    unpinned)
      check "an unlisted digest fails" "$(is "$status" 1)"
      check "the service literal is checked against the image rows" \
        "$(contains "$out" "the nats service's image names a digest no row of .github/ci-images.yaml holds")"
      ;;
    opaque)
      check "any other expression fails" "$(is "$status" 1)"
      check "it names the unreadable service image" "$(contains "$out" "the nats service's image is .*which this check cannot read")"
      ;;
  esac
done

echo "case: rule 9 — a read that ends in a transport error is tried again"
# A timeout, a refused or reset connection, an HTTP 429 or a 5xx says ghcr.io did not answer
# that try, not what the package holds. The check tries such a read again, up to three tries,
# and a row whose every try ended that way is refused as a row it could not read, never as one
# the package lacks. A 404 is the package's answer, and is refused at the first try.
root=$(fixture transport)
run_flaky "$root" "$GOLANG" 'TimeoutError: The read operation timed out' 200
check "a timeout and then 200 passes" "$(is "$status" 0)"
check "at the second try" "$(is "$tries" 2)"
check "with the row in the package" "$(contains "$out" 'holds 4 row(s), 4 of them in the package')"

run_flaky "$root" "$GOLANG" 503 200
check "an HTTP 503 and then 200 passes" "$(is "$status" 0)"
check "at the second try" "$(is "$tries" 2)"

run_flaky "$root" "$GOLANG" 'TimeoutError: The read operation timed out'
check "a timeout at every try is refused" "$(is "$status" 1)"
check "after three tries and no more" "$(is "$tries" 3)"
check "naming the transport error and the tries" \
  "$(contains "$out" "(golang-1.25.0-alpine-3d4e5f60) could not be read: a manifest HEAD ended in a transport error at each of its 3 tries (TimeoutError: The read operation timed out)")"
check "and never as a row the package lacks" "$(is "$(contains "$out" 'is not in the package')" false)"

run_flaky "$root" "$GOLANG" 404
check "a 404 is refused" "$(is "$status" 1)"
check "at the first try" "$(is "$tries" 1)"
check "as a row the package lacks" "$(contains "$out" 'is not in the package: a manifest HEAD answered 404')"

echo "case: rule 9 — every try of a read behind an HTTPS proxy goes through a TLS tunnel"
# urllib's proxy handler rewrites the request object it is handed, so a try that reused the
# object of an earlier try would reach the proxy as a plain request, its bearer token in
# cleartext, and anyone on that path could answer 200 for the package. This case leaves
# CI_IMAGES_MANIFEST_HEAD unset and sets https_proxy to proxy.py, which answers a CONNECT to
# ghcr.io:443 with TLS under a certificate this case's own CA signs, the one CA SSL_CERT_FILE
# lets the check trust. Inside the tunnel it gives out a token, answers 200 for every manifest
# but the golang row's, and closes that one unanswered, so that HEAD is tried three times.
root=$(fixture proxy)
tls="$work/tls"
mkdir "$tls"
cat > "$tls/openssl.cnf" <<'CNF'
[req]
distinguished_name = name
prompt = no
[name]
CN = check-ci-images.test.sh
[ca]
basicConstraints = critical, CA:TRUE
keyUsage = critical, keyCertSign
subjectKeyIdentifier = hash
[ghcr]
basicConstraints = critical, CA:FALSE
keyUsage = critical, digitalSignature
extendedKeyUsage = serverAuth
subjectAltName = DNS:ghcr.io
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid
CNF
# openssl writes a line of dashes to stderr on success, so its stderr reaches the log only when
# it fails.
openssl req -x509 -config "$tls/openssl.cnf" -extensions ca -newkey ec \
  -pkeyopt ec_paramgen_curve:prime256v1 -noenc -days 1 -subj '/CN=check-ci-images.test.sh CA' \
  -keyout "$tls/ca.key" -out "$tls/ca.pem" 2> "$tls/openssl.err" \
  || { cat "$tls/openssl.err" >&2; exit 1; }
openssl req -x509 -config "$tls/openssl.cnf" -extensions ghcr -newkey ec \
  -pkeyopt ec_paramgen_curve:prime256v1 -noenc -days 1 -subj /CN=ghcr.io \
  -CA "$tls/ca.pem" -CAkey "$tls/ca.key" -keyout "$tls/ghcr.key" -out "$tls/ghcr.pem" \
  2> "$tls/openssl.err" || { cat "$tls/openssl.err" >&2; exit 1; }
# proxy.py <check> <ca> <cert> <key> <log> <dropped digest>: runs the check's package mode
# with that proxy on an ephemeral port of 127.0.0.1, prints what the check printed and exits
# with its status. The proxy lives in this process, so it ends with the run. It appends to the
# log each line it reads in the clear, and each request line it reads inside a TLS tunnel after
# `tls `.
cat > "$work/proxy.py" <<'PY'
import os
import socket
import ssl
import subprocess
import sys
import threading

check, ca, cert, key, log_path, dropped = sys.argv[1:]
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(cert, key)
server = socket.create_server(("127.0.0.1", 0))
written = threading.Lock()


def log(line):
    with written, open(log_path, "a") as out:
        out.write(line + "\n")


def request_line(stream):
    line = stream.readline().decode("latin-1").rstrip("\r\n")
    while stream.readline() not in (b"\r\n", b"\n", b""):
        pass
    return line


def serve(conn):
    conn.settimeout(10)
    with conn:
        first = request_line(conn.makefile("rb"))
        log(first)
        if not first.startswith("CONNECT "):
            return
        conn.sendall(b"HTTP/1.1 200 Connection established\r\n\r\n")
        if first.split()[1] != "ghcr.io:443":
            # A tunnel to anything but ghcr.io's TLS port carries its request in the clear.
            log(request_line(conn.makefile("rb")))
            return
        with context.wrap_socket(conn, server_side=True) as tls:
            inner = request_line(tls.makefile("rb"))
            log(f"tls {inner}")
            if inner.startswith("GET /token"):
                body = b'{"token":"fixture-token"}'
                head = f"HTTP/1.1 200 OK\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n"
                tls.sendall(head.encode() + body)
            elif dropped not in inner:
                tls.sendall(b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            # A close_notify, so the check reads the end of the answer rather than a cut TLS stream.
            try:
                tls.unwrap()
            except OSError:
                pass


def accept():
    while True:
        conn, _ = server.accept()
        threading.Thread(target=serve, args=(conn,), daemon=True).start()


threading.Thread(target=accept, daemon=True).start()
proxy = f"http://127.0.0.1:{server.getsockname()[1]}"
env = {
    name: value
    for name, value in os.environ.items()
    if not name.lower().endswith("_proxy")
    and name not in ("CI_IMAGES_MANIFEST_HEAD", "SSL_CERT_DIR")
}
env.update(https_proxy=proxy, HTTPS_PROXY=proxy, SSL_CERT_FILE=ca)
done = subprocess.run([check, "package"], env=env, capture_output=True, text=True, check=False)
sys.stdout.write(done.stdout + done.stderr)
sys.exit(done.returncode)
PY
proxy_log="$work/proxy.log"
set +e
out=$(python3 "$work/proxy.py" "$root/.github/scripts/check-ci-images.sh" "$tls/ca.pem" \
  "$tls/ghcr.pem" "$tls/ghcr.key" "$proxy_log" "$GOLANG" 2>&1)
status=$?
set -e
proxied=$(cat "$proxy_log")
check "a HEAD whose every try ghcr.io leaves unanswered is refused" "$(is "$status" 1)"
check "naming the transport error and the tries" \
  "$(contains "$out" "(golang-1.25.0-alpine-3d4e5f60) could not be read: a manifest HEAD ended in a transport error at each of its 3 tries (RemoteDisconnected: Remote end closed connection without response)")"
check "the token was read inside a TLS tunnel" "$(contains "$proxied" '^tls GET /token?')"
check "each of the three tries of that HEAD was read inside a TLS tunnel" \
  "$(is "$(grep -c "^tls HEAD .*$GOLANG" "$proxy_log" || true)" 3)"
# The property and not the whole line: the HTTP version a CONNECT names is the client's own.
check "every line the proxy read in the clear is a CONNECT to ghcr.io:443" \
  "$(is "$(grep -vc -e '^tls ' -e '^CONNECT ghcr\.io:443 ' "$proxy_log" || true)" 0)"
check "no plain HEAD or GET reached the proxy" \
  "$(is "$(contains "$proxied" '^\(HEAD\|GET\) ')" false)"
check "and no line names port 80" "$(is "$(contains "$proxied" ':80\([ /]\|$\)')" false)"

echo "case: a docker command whose image this check cannot read"
root=$(fixture opaque-docker)
cat > "$root/scripts/e2e/stage1-skeleton.sh" <<'YAML'
#!/usr/bin/env bash
docker run -d --name pg "$PG_IMAGE" >/dev/null
YAML
run_check tree "$root"
check "a variable from nowhere fails" "$(is "$status" 1)"
check "says what to do with it" "$(contains "$out" 'add the variable that holds it to IMAGE_FROM')"

echo "case: an IMAGE_FROM entry no docker command uses"
# The real issue-pod-start-kind.sh runs its volume removal on kind_busybox, which IMAGE_FROM
# admits; a script that no longer runs it leaves that entry admitting nothing.
root=$(fixture image-from-stale)
printf '#!/usr/bin/env bash\n' > "$root/scripts/e2e/issue-pod-start-kind.sh"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the file and the variable" \
  "$(contains "$out" "scripts/e2e/issue-pod-start-kind.sh${colon}1: IMAGE_FROM names kind_busybox here")"
check "says what to delete" "$(contains "$out" 'Delete the entry')"

echo "case: a FROM that is neither a stage nor an ARG"
root=$(fixture from-undeclared)
cat > "$root/packages/envoy/docker/Dockerfile" <<'YAML'
FROM ${NOT_AN_ARG} AS build
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the ARG it wanted" "$(contains "$out" 'does not declare as an ARG')"

echo "case: a FROM on an ARG whose default is a third-party image"
# A Dockerfile may name its base image through an ARG. Docker builds FROM that ARG's default
# value when no --build-arg overrides it, so the default is the image the build fetches and is a
# reference like any other. This is the shape the FROM lines had before this change
# (`ARG BUN_VERSION=1.4.4` with `FROM oven/bun:${BUN_VERSION}`), so it is the shape a return to a
# third-party registry takes.
root=$(fixture from-arg-default)
cat > "$root/packages/envoy/docker/Dockerfile" <<'YAML'
ARG BASE_IMAGE=docker.io/library/debian:trixie-slim
FROM ${BASE_IMAGE} AS build
YAML
run_check tree "$root"
check "a third-party default fails" "$(is "$status" 1)"
check "names the image the build fetches" "$(contains "$out" 'docker.io/library/debian:trixie-slim')"

echo "case: a file of the \`no CI job runs it\` ground, moved into CI's reach"
# A file with no CI job may name mirror.gcr.io. The same line in stage1-skeleton.sh,
# which the test job runs, is refused.
root=$(fixture mirror-in-reach-script)
cat > "$root/scripts/e2e/stage1-skeleton.sh" <<'YAML'
#!/usr/bin/env bash
docker run -d --name pg mirror.gcr.io/library/postgres:16 >/dev/null
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says a CI job runs it" "$(contains "$out" 'a CI job runs this file and it names mirror.gcr.io')"
check "and names the line" "$(contains "$out" "stage1-skeleton.sh${colon}2:")"

echo "case: a file of the \`it fetches nothing\` ground, moved into CI's reach"
# packages/envoy/scripts/dev-postgres.test.sh may name mirror.gcr.io, because the job that runs
# it installs a fake docker on PATH. The same shape in a workflow of the reach is refused: there
# the docker is the runner's.
root=$(fixture mirror-in-reach-workflow)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - run: docker run --rm mirror.gcr.io/library/postgres:16 pg_isready
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says a CI job runs it" "$(contains "$out" 'a CI job runs this file and it names mirror.gcr.io')"

echo "case: a new file naming mirror.gcr.io that is in neither list"
root=$(fixture mirror-new-file)
mkdir -p "$root/docs"
printf 'Start it with mirror.gcr.io/library/redis:7.\n' > "$root/docs/caching.md"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the file and the line" "$(contains "$out" 'docs/caching.md:1:')"
check "says it is in neither list" "$(contains "$out" "in neither CI's reach nor the exception list")"
check "and names both grounds" "$(contains "$out" 'no CI job runs it')"

echo "case: an exception the tree outgrew"
# An exception for controller-sweep-kind.sh is stale if the file no longer names mirror.gcr.io.
root=$(fixture exception-stale)
printf '#!/usr/bin/env bash\n' > "$root/scripts/e2e/controller-sweep-kind.sh"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the file" "$(contains "$out" "scripts/e2e/controller-sweep-kind.sh${colon}1:")"
check "says what to delete" "$(contains "$out" 'Delete its line from EXCEPTIONS')"

echo "case: a file of CI's reach that is gone"
root=$(fixture reach-missing)
rm "$root/packages/envoy/internal/tests3/seaweedfs.go"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says the list names it" "$(contains "$out" "CI's reach names this file, and it is gone")"

echo "case: a composite action of .github/actions, which the second glob reads"
root=$(fixture action-other-registry)
mkdir -p "$root/.github/actions/start-nats"
cat > "$root/.github/actions/start-nats/action.yml" <<'YAML'
name: Start NATS
description: Start the NATS server the tests use.
runs:
  using: composite
  steps:
    - shell: bash
      run: docker run -d --name nats docker.io/library/nats:2.10
YAML
run_check tree "$root"
check "a third-party image in an action's run: script fails" "$(is "$status" 1)"
check "names the action file, its line and the registry" \
  "$(contains "$out" "start-nats/action.yml${colon}7: the image this docker command fetches names docker.io/library/nats")"

echo "case: a workflow spelled .yml, which neither glob reads"
root=$(fixture workflow-yml)
cp "$root/.github/workflows/ci.yaml" "$root/.github/workflows/extra.yml"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says to rename it" "$(contains "$out" 'Rename it, or widen the two globs')"

echo "case: .github/ci-images.yaml itself"
root=$(fixture file-missing)
rm "$root/.github/ci-images.yaml"
run_check tree "$root"
check "a missing file fails" "$(is "$status" 1)"
check "says what it is for" "$(contains "$out" 'the one place that says which image a digest is')"

root=$(fixture registry-moved)
sed -i "s|^registry: .*|registry: ghcr.io/cybermonklabs/legion/other|" "$root/.github/ci-images.yaml"
run_check tree "$root"
check "another registry in the file itself fails" "$(is "$status" 1)"
check "names the one every consumer reads" "$(contains "$out" "every consumer names $REGISTRY")"

root=$(fixture file-unparsable)
printf 'images: [\n' > "$root/.github/ci-images.yaml"
run_check tree "$root"
check "a file that is not YAML fails" "$(is "$status" 1)"
check "names the file, without a traceback" "$(contains "$out" 'is not valid YAML')"
check "no traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: a call that names no mode, and one that names both"
set +e
out=$("$check_script" 2>&1)
status=$?
set -e
check "no mode fails" "$(is "$status" 1)"
check "naming the tree mode" "$(contains "$out" 'this check takes one mode: .tree. reads the files of this tree')"
check "and the package mode" "$(contains "$out" '.package. reads ghcr.io/cybermonklabs/legion/ci')"

set +e
out=$("$check_script" tree package 2>&1)
status=$?
set -e
check "both modes in one call fails" "$(is "$status" 1)"
check "naming them" "$(contains "$out" 'this check takes one mode')"

# The package mode alone. The lint configuration's //.github/scripts:check_ci_images_tree runs
# `check-ci-images.sh tree` over this repository, so a tree-mode case here would run that same
# check a second time in the same CI run. The package mode runs in a CI run too: an arm64 shard
# runs //.github/scripts:check_ci_images_package, which reads ghcr.io itself. This case runs
# that mode over this tree's rows against a stand-in for the registry instead
# (CI_IMAGES_MANIFEST_HEAD and LABELS below), so the mode's own reading of the rows is held in
# every run of this suite, which reaches no registry.
echo "case: the repository's own tree, in the package mode"

# This tree's own `built` rows carry the digests of images this repository published, and
# rule 10 holds each image's label to the recipe this tree holds. The rows are read out of
# .github/ci-images.yaml rather than written here, so a row that moves takes this case with
# it, and the label the stand-in answers with is the hash the build stamps into what it
# pushes: each row passes here for the reason it passes in CI.
repository=$(cd "$script_dir/../.." && pwd)
built_labels=$(cd "$repository" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3 -c '
from pathlib import Path

import yaml
from ci_images import BUILT, built_image, recipe_sha256, row_kind

for row in yaml.safe_load(Path(".github/ci-images.yaml").read_text())["images"]:
    kind, source = row_kind(row)
    if kind == BUILT:
        image = built_image(source)
        digest = row["digest"]
        print(f"{digest}:{image.label}={recipe_sha256(source, image.workflow)}")
')
built_count=$(wc -w <<<"$built_labels")
set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$built_labels" \
  "$check_script" package 2>&1)
status=$?
set -e
check "the real tree passes the package mode, with every row held" "$(is "$status" 0)"
check "says so" "$(contains "$out" "holds .* row(s), .* of them in the package")"
check "and compared every built row" \
  "$(contains "$out" "$built_count built row(s) at the build recipe this tree holds")"

# These cases check the helper's error, state and cleanup paths with a stand-in docker. They
# run no real build or probe: the Docker build and loaded-image probe of //:browser_image run
# only where Docker does.
echo "case: a native candidate build removes its builder after the probe"
root=$(fixture candidate-build-probe)
# The helper reads the BuildKit pin from the build workflow's one Buildx setup step.
cat > "$root/.github/workflows/browser-image.yaml" <<YAML
name: Browser Image
on: [workflow_call]
jobs:
  build:
    steps:
      - uses: docker/setup-buildx-action@fixture
        with:
          driver-opts: |
            provenance-add-gha=false
            image=$REGISTRY@$NATS
YAML
cp "$root/.github/workflows/browser-image.yaml" "$root/$PGVECTOR_WORKFLOW"
mkdir -p "$work/candidate-archives"
printf 'original archive' > "$work/candidate-archives/a.deb"
printf 'the PGDG key' > "$work/candidate-key.asc"
archive_sha=$(sha256sum "$work/candidate-archives/a.deb" | cut -d' ' -f1)
archive_size=$(wc -c < "$work/candidate-archives/a.deb")
key_sha=$(sha256sum "$work/candidate-key.asc" | cut -d' ' -f1)
cat > "$root/.github/docker/browser-packages.lock.json" <<JSON
{
  "architecture": "amd64",
  "packages": [
    {
      "name": "fixture",
      "version": "1",
      "architecture": "amd64",
      "filename": "a.deb",
      "size": $archive_size,
      "sha256": "$archive_sha",
      "urls": ["https://example.invalid/a.deb"]
    }
  ]
}
JSON
cat > "$root/.github/ci-tools.yaml" <<YAML
pins:
  - name: pgdg-key
    url: https://example.invalid/key.asc
    digest: $key_sha
YAML
mkdir -p "$work/candidate-bin"
cat > "$work/candidate-bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$1 ${2:-}" in
  'buildx create')
    [ ! -e "$DOCKER_STATE/builder" ]
    touch "$DOCKER_STATE/builder" "$DOCKER_STATE/created" ;;
  'buildx build')
    [ -f "$DOCKER_STATE/builder" ]
    context=
    dockerfile=
    while [ "$#" -gt 0 ]; do
      case "$1" in
        --file) dockerfile=$2; shift 2 ;;
        --build-context)
          context=${2#*=}
          shift 2 ;;
        *) shift ;;
      esac
    done
    if [ "$dockerfile" = .github/docker/browser.Dockerfile ]; then
      [ "$context" = "$TEST_TMPDIR/browser-inputs" ]
      [ -d "$context/debs" ]
      [ -f "$context/manifest.sha256" ]
      archive_sha=$(sha256sum "$BROWSER_DEB_ARCHIVES_ROOT/a.deb" | cut -d' ' -f1)
      printf '%s  debs/0-%s.deb\n' "$archive_sha" "$archive_sha" | cmp - "$context/manifest.sha256"
      (cd "$context" && sha256sum --check --strict manifest.sha256)
      cmp "$BROWSER_DEB_ARCHIVES_ROOT/a.deb" "$context/debs/0-$archive_sha.deb"
      cmp "$BROWSER_PGDG_KEY" "$context/apt.postgresql.org.asc"
      touch "$DOCKER_STATE/staged"
    elif [ "$dockerfile" = .github/pgvector-textsearch/pgvector-textsearch.Dockerfile ]; then
      [ "$context" = "$TEST_TMPDIR/pgvector-textsearch-inputs" ]
      [ ! -s "$context/manifest.sha256" ]
      archive_sha=$(sha256sum "$BROWSER_DEB_ARCHIVES_ROOT/a.deb" | cut -d' ' -f1)
      printf '%s  build-debs/0-%s.deb\n' "$archive_sha" "$archive_sha" | cmp - "$context/build-manifest.sha256"
      (cd "$context" && sha256sum --check --strict build-manifest.sha256)
      cmp "$BROWSER_DEB_ARCHIVES_ROOT/a.deb" "$context/build-debs/0-$archive_sha.deb"
      cmp "$BROWSER_PGDG_KEY" "$context/apt.postgresql.org.asc"
      touch "$DOCKER_STATE/staged"
    fi
    [ "$BUILD_STATUS" = 0 ] || exit "$BUILD_STATUS"
    touch "$DOCKER_STATE/loaded" ;;
  'run --rm')
    [ -f "$DOCKER_STATE/loaded" ]
    touch "$DOCKER_STATE/probing"
    [ "$PROBE_STATUS" = 0 ] || exit "$PROBE_STATUS"
    touch "$DOCKER_STATE/probed" ;;
  'buildx rm')
    [ -f "$DOCKER_STATE/builder" ]
    rm "$DOCKER_STATE/builder"
    touch "$DOCKER_STATE/removed"
    if [ -f "$DOCKER_STATE/probed" ]; then
      touch "$DOCKER_STATE/removed-after-probe"
    fi ;;
  *) echo "unexpected Docker command: $*" >&2; exit 29 ;;
esac
SH
chmod +x "$work/candidate-bin/docker"
# run_candidate <state> <env assignments and command...>: records the real helper's exit status.
run_candidate() {
  local state=$1
  shift
  mkdir -p "$state"
  set +e
  out=$(env -u TEST_TMPDIR PATH="$work/candidate-bin:$PATH" DOCKER_STATE="$state" \
    TEST_SRCDIR="$work" BROWSER_INPUTS="$BROWSER_INPUTS" \
    BROWSER_DEB_ARCHIVES_ROOT="$work/candidate-archives" BROWSER_PGDG_KEY="$work/candidate-key.asc" \
    BROWSER_CANDIDATE=browser-candidate:fixture BUILD_STATUS=0 PROBE_STATUS=0 "$@" 2>&1)
  status=$?
  set -e
}
state="$work/candidate-success"
run_candidate "$state" TEST_TMPDIR="$root" \
  bash "$root/.github/scripts/browser-image.sh" --file .github/docker/browser.Dockerfile
check "the candidate build and probe succeed" "$(is "$status" 0)"
check "the build stages its pinned inputs before Docker" "$([ -f "$state/staged" ] && echo true || echo false)"
check "the built image reaches the successful probe" \
  "$([ -f "$state/loaded" ] && [ -f "$state/probed" ] && echo true || echo false)"
check "the successful probe's builder is removed" \
  "$([ -f "$state/removed-after-probe" ] && [ ! -e "$state/builder" ] && echo true || echo false)"

echo "case: a failed candidate build prevents the probe"
state="$work/candidate-build-failed"
run_candidate "$state" TEST_TMPDIR="$root" BUILD_STATUS=19 \
  bash "$root/.github/scripts/browser-image.sh" --file .github/docker/browser.Dockerfile
check "the exact build failure is retained" "$(is "$status" 19)"
check "no unloaded image is probed" "$([ ! -e "$state/probing" ] && echo true || echo false)"
check "the failed build's builder is removed" \
  "$([ -f "$state/removed" ] && [ ! -e "$state/builder" ] && echo true || echo false)"

echo "case: a failed loaded-image probe fails the native target"
state="$work/candidate-probe-failed"
run_candidate "$state" TEST_TMPDIR="$root" PROBE_STATUS=23 \
  bash "$root/.github/scripts/browser-image.sh" --file .github/docker/browser.Dockerfile
check "the exact probe failure is retained" "$(is "$status" 23)"
check "the loaded image reached the failed probe" \
  "$([ -f "$state/probing" ] && [ ! -e "$state/probed" ] && echo true || echo false)"
check "the failed probe's builder is removed" \
  "$([ -f "$state/removed" ] && [ ! -e "$state/builder" ] && echo true || echo false)"

echo "case: main probes its already loaded export without a second build"
state="$work/candidate-main-probe"
mkdir -p "$state"
touch "$state/loaded"
run_candidate "$state" bash "$root/.github/scripts/browser-image.sh" probe
check "runs with the given candidate and no Bazel test directory" "$(is "$status" 0)"
check "the already loaded image is probed" "$([ -f "$state/probed" ] && echo true || echo false)"
check "and starts no builder or build" "$([ ! -e "$state/created" ] && echo true || echo false)"

# PostgreSQL's startup checks run inside its build. Its successful candidate must not be
# passed to the browser-only runtime probe, and a failed build must still fail the target.
for platform in linux/amd64 linux/arm64; do
  architecture=${platform#linux/}
  filename="compiler_1%3a1_$architecture.deb"
  cp "$work/candidate-archives/a.deb" "$work/candidate-archives/$filename"
  cat > "$root/.github/pgvector-textsearch/packages-$architecture.lock.json" <<JSON
{
  "architecture": "$architecture",
  "packages": [],
  "build_packages": [{
    "name": "compiler",
    "version": "1:1",
    "architecture": "$architecture",
    "filename": "$filename",
    "size": $archive_size,
    "sha256": "$archive_sha",
    "urls": ["https://example.invalid/compiler.deb"]
  }]
}
JSON
  echo "case: a $platform PostgreSQL candidate completes without a browser probe"
  state="$work/postgres-success-${platform#*/}"
  run_candidate "$state" TEST_TMPDIR="$root" PROBE_STATUS=23 \
    bash "$root/.github/scripts/browser-image.sh" --file "$PGVECTOR_DOCKERFILE" --platform "$platform"
  check "the PostgreSQL candidate succeeds" "$(is "$status" 0)"
  check "the PostgreSQL build receives verified compiler inputs at Apt-safe paths" \
    "$([ -f "$state/staged" ] && echo true || echo false)"
  check "the build completed without the browser probe" \
    "$([ -f "$state/loaded" ] && [ ! -e "$state/probing" ] && echo true || echo false)"
  check "the PostgreSQL candidate's builder is removed" \
    "$([ -f "$state/removed" ] && [ ! -e "$state/builder" ] && echo true || echo false)"

  echo "case: a failed $platform PostgreSQL build fails its candidate"
  state="$work/postgres-failed-${platform#*/}"
  run_candidate "$state" TEST_TMPDIR="$root" BUILD_STATUS=19 \
    bash "$root/.github/scripts/browser-image.sh" --file "$PGVECTOR_DOCKERFILE" --platform "$platform"
  check "the exact PostgreSQL build failure is retained" "$(is "$status" 19)"
  check "the failed PostgreSQL build is not loaded or probed" \
    "$([ ! -e "$state/loaded" ] && [ ! -e "$state/probing" ] && echo true || echo false)"
  check "the failed PostgreSQL candidate's builder is removed" \
    "$([ -f "$state/removed" ] && [ ! -e "$state/builder" ] && echo true || echo false)"
done

echo "case: the base's older hash rule does not require the new shared helper"
root=$(fixture built-old-rule-without-helper)
browser_row "$root"
commit_base "$root" > /dev/null
old_recipe=8888888888888888888888888888888888888888888888888888888888888888
cat > "$root/.github/scripts/ci_images.py" <<PY
def recipe_sha256(dockerfile, workflow):
    return "$old_recipe"
PY
rm "$root/.github/scripts/browser-image.sh"
git -C "$root" add -A
git -C "$root" -c user.name=test -c user.email=test@example.invalid commit -q -m old-rule
base=$(git -C "$root" rev-parse HEAD)
cp "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
cp "$script_dir/browser-image.sh" "$root/.github/scripts/browser-image.sh"
RECIPE_BASE=$base LABELS="$BROWSER=$old_recipe" run_check package "$root"
check "the old base rule runs without a helper it never read" "$(is "$status" 0)"
check "and permits only its retained pin behind the new recipe" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"

summary "check-ci-images.sh"
