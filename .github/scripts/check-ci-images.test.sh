#!/usr/bin/env bash
# Tests for `check-ci-images.sh`: one red case per rule it enforces, under the mode that owns
# that refusal, one per ground of its exception list, and the repository's own tree in the
# package mode, which is the one mode a case of it is left for. A rule 10 refusal of a built row
# also names its next step, the `mirror-ci-images.sh pin-built` run that moves the row onto what
# the dispatched build pushed. THE ROW STEP below says what the cases of the image build's row
# step test.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script and the reference grammar it reads a reference with (ci_images.py) into it, so the code
# under test is the code CI runs, not a copy that can drift: the script resolves its root from
# its own path (`cd "$(dirname "$0")/../.."`), which the symlink puts at the fixture root.
# A fixture holds every file CI's reach names, because the check fails on a reach file that is
# gone, MODULE.bazel among them, and bazel/images/tags.bzl, whose loaders rule 11 holds to
# MODULE.bazel's oci.pull calls. A fixture is a git repository, because the tree mode sweeps the
# files git tracks for mirror.gcr.io (`git ls-files`): run_check adds every file of the tree to
# its index before the check runs, so a case's edits are read as a change CI checks out.
#
# NO CASE REACHES THE NETWORK. Every package-mode case but one reads the package through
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
#
# EVERY CHECK CASE NAMES ITS MODE. The check takes one mode: `tree` reads the files of the tree,
# and `package` runs the two checks that read ghcr.io. Each check case runs under the
# mode that owns its refusal, and one case holds each mode to its own half — the tree mode runs
# the stand-in for the network never, and the package mode passes a tree the tree mode refuses.
#
# THE ROW STEP. The image-row cases extract the real row and decide bodies, their env mappings,
# the publication record body, and the ref, path, sparse checkout and cone mode of the step that
# stages the run revision's reader from .github/workflows/ci-image-build.yaml; one case makes that
# checkout with git as actions/checkout makes it. They run under /usr/bin/bash -e, GitHub's shell
# for a Linux step that names none, with case-owned command files and a controlled crane on PATH,
# and read GITHUB_OUTPUT as the runner reads it. An import-only historical reader and derivatives
# of a real complete answer, a line the runner would read as another output among them, must be
# refused before GITHUB_OUTPUT receives any bytes. The step reads each image's registration from
# the staged run reader's BUILT_IMAGES, so every registered image is accepted and an answer for
# another one is not, and it holds the platforms to those the build job names a runner for. Other
# cases distinguish staged run-reader code from built-tree data, on a pull request too, exercise
# first publication and recipe reuse, and check named standalone reader errors separately from
# consumer refusals.
#
# Run from anywhere: .github/scripts/check-ci-images.test.sh
# CI runs it as the Bazel test //.github/scripts:check_ci_images_test.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit
# Every git variable the environment sets goes before any git runs, and every git runs with no
# configuration file of the machine or of the user: GIT_DIR would point the sweep at another
# repository, and a Legion pod sets configuration through GIT_CONFIG_COUNT.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-ci-images.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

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
BUILT_WORKFLOW=.github/workflows/ci-image-build.yaml
PGVECTOR_LABEL=legion.pgvector-textsearch-image.source-sha256
BROWSER_LABEL=legion.browser-image.source-sha256
TAR_BUILD=sha256:8293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f9
TAR_BUILD_NEXT=sha256:93a4b5c6d7e8f90a93a4b5c6d7e8f90a93a4b5c6d7e8f90a93a4b5c6d7e8f90a
TAR_DOCKERFILE=.github/tar-build/tar-build.Dockerfile
TAR_LABEL=legion.tar-build-image.source-sha256
REGISTRY=ghcr.io/cybermonklabs/legion/ci
# The same package as a job's services: and container: images name it (check-ci-images.sh's
# RUNNER_REGISTRY): the runner logs in before it pulls from a registry host of exactly ghcr.io.
RUNNER_REGISTRY=ghcr.io:443/cybermonklabs/legion/ci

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
    "$root/.github/actions/pull-test-images" \
    "$root/.github/pgvector-textsearch" "$root/.github/tar-build" "$root/.github/ci-tools" \
    "$root/packages/envoy/docker" "$root/packages/envoy/infra/host/heldportwrapper" \
    "$root/packages/daemon/docker" \
    "$root/packages/envoy/internal/testnats" "$root/packages/envoy/internal/testpg" \
    "$root/packages/envoy/internal/tests3" "$root/packages/envoy-client/test" \
    "$root/packages/envoy/internal/eventstoreimage" \
    "$root/scripts/e2e/lib" "$root/packages/dispatch/e2e" \
    "$root/packages/pi-legion/scripts/skill-scenarios" "$root/packages/envoy/deploy/scripts" \
    "$root/tools/quality/internal/tools" "$root/bazel/images"
  git init -q -b main "$root"
  ln -s "$check_script" "$root/.github/scripts/check-ci-images.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  echo "1.3.14" > "$root/.bun-version"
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
        image: $RUNNER_REGISTRY@$NATS
    steps:
      - uses: ./.github/actions/pull-test-images
      - run: docker pull $REGISTRY@$NATS
YAML
  cat > "$root/.github/actions/pull-test-images/action.yml" <<'YAML'
name: Pull the images tests start
description: Pull the images the tests start.
runs:
  using: composite
  steps:
    - shell: bash
      run: |
        image=$(sed -n "s/^const Image = \"\(.*\)\"$/\1/p" "$file")
        docker pull "$image"
YAML
  # A Dockerfile a `built:` row names. Every fixture holds it, because CI's reach names it
  # and the check fails on a reach file that is gone; the row itself is the business of the
  # cases that call browser_row below.
  cat > "$root/.github/docker/browser.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the browser host image
YAML
  # The workflow that builds that Dockerfile. Every fixture holds it too: its own text is half
  # of the build recipe rule 10 holds a `built:` row's published image to, so a tree without it
  # is a tree that rule cannot hash a row against.
  cat > "$root/$BUILT_WORKFLOW" <<'YAML'
name: Build CI Image
on: [workflow_dispatch]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo the build no fixture runs
YAML
  cat > "$root/$PGVECTOR_DOCKERFILE" <<YAML
FROM $REGISTRY@$NATS
RUN echo the pgvector textsearch image
YAML
  cat > "$root/.github/tar-build/tar-build.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the tar builder packages
YAML
  cat > "$root/.github/ci-tools/ci-tools.Dockerfile" <<YAML
FROM $REGISTRY@$NATS
RUN echo the CI tools
YAML
  cat > "$root/packages/envoy/docker/Dockerfile" <<YAML
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM build
YAML
  # The merge window worker's image: a Go build stage on the golang row and a runtime stage.
  cat > "$root/packages/envoy/docker/merge-window.Dockerfile" <<YAML
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM $REGISTRY@$NATS
YAML
  cat > "$root/packages/envoy/infra/host/heldportwrapper/Dockerfile" <<'YAML'
ARG BASE
FROM ${BASE} AS base
YAML
  cat > "$root/packages/daemon/docker/worker.Dockerfile" <<YAML
ARG GO_VERSION=1.25.0
FROM $REGISTRY@$BUN_SLIM AS plugin
RUN bun install
YAML
  local go_file
  for go_file in packages/envoy/internal/testnats/nats.go packages/envoy/internal/testpg/testpg.go \
    packages/envoy/internal/tests3/seaweedfs.go \
    packages/envoy/internal/eventstoreimage/main.go \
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
  # The shape of the real dispatch-e2e-prepare.sh, which CI's reach names: the host legs'
  # Postgres image, pulled by its literal reference.
  cat > "$root/.github/scripts/dispatch-e2e-prepare.sh" <<YAML
#!/usr/bin/env bash
docker pull $REGISTRY@$NATS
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
  # The role proof starts its own Postgres and runs its driver on the lib's busybox image.
  cat > "$root/scripts/e2e/role-profile-kind.sh" <<YAML
#!/usr/bin/env bash
pg_image=$REGISTRY@$NATS
docker run -d "\$pg_image" postgres
docker run --rm "\$kind_busybox" true
YAML
  # The upgrade proof starts its own Postgres, and pulls and runs the worker image of the commit
  # under test, which IMAGE_FROM covers.
  cat > "$root/scripts/e2e/automatic-upgrade-kind.sh" <<YAML
#!/usr/bin/env bash
pg_image=$REGISTRY@$NATS
docker run -d "\$pg_image" postgres
docker pull --quiet "\$image"
docker run -d --entrypoint sleep "\$image" infinity
YAML
  # The shape of the real tar-pin.sh: each container's image is a variable the same file assigns
  # a literal reference to.
  cat > "$root/scripts/e2e/tar-pin.sh" <<YAML
#!/usr/bin/env bash
alpine_image=$REGISTRY@$NATS
docker run --rm --cpus 1 --memory 1g "\$alpine_image" true
YAML
  # The boot-recovery script pulls nginx_image from its literal default_image source.
  # Like the other reached scripts, it uses a digest this fixture already holds.
  cat > "$root/scripts/e2e/broker-boot-recovery.sh" <<YAML
#!/usr/bin/env bash
default_image=$REGISTRY@$NATS
nginx_image=\$default_image
docker pull -q "\$nginx_image" >/dev/null
YAML
  # MODULE.bazel, which CI's reach names: one oci.pull, at a digest the rows hold, which the
  # loader below loads.
  cat > "$root/MODULE.bazel" <<YAML
module(name = "fixture")

bazel_dep(name = "rules_oci", version = "2.3.5")

oci = use_extension("@rules_oci//oci:extensions.bzl", "oci")

oci.pull(
    name = "ci_nats",
    digest = "$NATS",
    image = "$REGISTRY",
    platforms = ["linux/amd64"],
)
use_repo(oci, "ci_nats_linux_amd64")
YAML
  # The tag that loader loads its image under: the tag of the row the oci.pull's digest names.
  cat > "$root/bazel/images/tags.bzl" <<YAML
IMAGE_TAGS = {
    "//bazel/images:ci_nats": "$REGISTRY:nats-2.10-0a1b2c3d",
}
YAML
  echo "$root"
}

# stage <root>: adds every file of that tree to its index, which is what the tree mode's sweep
# lists. --force, so that no ignore file of the machine can leave a fixture's file out.
stage() { git -C "$1" add --all --force; }

# run_check <mode> <root>: stages that tree and runs the script under test against it, in that
# mode, setting `out` to its combined output and `status` to its exit code. Not a subshell, so
# both survive the call. MISSING, which the caller may set, names the digests the stand-in
# package does not hold, LABELS the sha256 the image at a digest carries in its source label, and
# BASE_STATE the change-base state file base_state wrote, as the package mode's Bazel target
# names @ci_images_base's: a runfiles path below TEST_SRCDIR.
run_check() {
  local mode=$1 root=$2
  stage "$root"
  set +e
  out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" MISSING="${MISSING:-}" LABELS="${LABELS:-}" \
    CI_IMAGES_BASE_STATE="${BASE_STATE:-}" TEST_SRCDIR="$work" \
    "$root/.github/scripts/check-ci-images.sh" "$mode" 2>&1)
  status=$?
  set -e
}

# base_state <name> <state> [root]: writes a change-base repository as @ci_images_base
# (bazel/change_base.bzl) leaves it, under $work/base-<name>: its state file, holding <state>,
# and, from <root>, the .github/ci-images.yaml the base holds. Echoes the state file's path below
# $work, for BASE_STATE.
base_state() {
  local dir="$work/base-$1"
  mkdir -p "$dir/files/.github"
  echo "$2" > "$dir/state"
  if [ -n "${3-}" ]; then
    cp "$3/.github/ci-images.yaml" "$dir/files/.github/ci-images.yaml"
  fi
  echo "base-$1/state"
}

# run_flaky <root> <digest> <answer>...: runs the package mode against that tree with spy.sh as
# the stand-in, answering the digest's Nth try with the Nth answer and every try after them with
# the last. Sets `out` and `status` as run_check does, and `tries` to how many times the check
# asked the stand-in about the digest.
# Like run_check, it stages the tree first, so every run reads the tree a checkout holds.
run_flaky() {
  local root=$1 digest=$2
  shift 2
  stage "$root"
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
# beside the one ARG GO_VERSION pins.
golang_next_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/golang:1.26.3-alpine
    tag: golang-1.26.3-alpine-5f607182
    digest: $GOLANG_NEXT
YAML
}

# browser_row <root>: appends the row for the image this repository builds rather than copies,
# the browser image .github/workflows/ci-image-build.yaml pushes. Its tag is the rule a built
# row's tag follows: the Dockerfile's name without the .Dockerfile suffix, then the first eight
# hex characters of the digest.
browser_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: .github/docker/browser.Dockerfile
    tag: browser-60718293
    digest: $BROWSER
YAML
}

# browser_job <root> <digest>: appends a job that runs in a container at that digest, the shape
# every job that can launch WebKit or Firefox takes.
browser_job() {
  cat >> "$1/.github/workflows/ci.yaml" <<YAML
  browser:
    runs-on: ubuntu-24.04
    container:
      image: $RUNNER_REGISTRY@$2
    steps:
      - run: bun test
YAML
}

# tar_row <root> <digest>: appends the tar-build row at that digest, the one row only main builds.
tar_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: $TAR_DOCKERFILE
    tag: tar-build-${2:7:8}
    digest: $2
YAML
}

# tar_stage <root> <digest> [<checked base> [<copy stage>]]: appends the two tar stages and
# the runtime COPY.
tar_stage() {
  cat >> "$1/packages/daemon/docker/worker.Dockerfile" <<YAML
FROM $REGISTRY@$2 AS tar
RUN echo the tar this image builds
FROM ${3:-tar} AS tar-checked
FROM $REGISTRY@$BUN_SLIM AS runtime
COPY --from=${4:-tar-checked} /out/tar /usr/bin/tar
YAML
}

# recipe <root> [dockerfile]: the sha256 of that tree's build recipe — the
# Dockerfile's own path, every file of the directory it sits in and the build workflow — which is
# what the build stamps into the image it pushes and what rule 10 holds that label to. The rule
# is .github/scripts/ci_images.py's recipe_sha256, the one the check under test reads it with,
# because a second copy of the rule here would be a hash this test demands and no build ever
# writes; what the cases below prove is that the hash MOVES when any part of the recipe does,
# which is the whole of rule 10. The second argument is the row's Dockerfile,
# .github/docker/browser.Dockerfile where a case gives none: a case naming another file of
# that directory is what proves the hash tells two Dockerfiles of one context apart.
recipe() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=".github/scripts${PYTHONPATH:+:$PYTHONPATH}" \
    DOCKERFILE="${2:-.github/docker/browser.Dockerfile}" \
    WORKFLOW="$BUILT_WORKFLOW" python3 -c '
import os

from ci_images import recipe_sha256

print(recipe_sha256(os.environ["DOCKERFILE"], os.environ["WORKFLOW"]))
')
}

echo "case: a tree whose every image is a row of .github/ci-images.yaml"
root=$(fixture green)
run_check tree "$root"
check "the tree mode exits 0" "$(is "$status" 0)"
check "says how many rows it read" "$(contains "$out" 'holds 4 row(s);')"
check "and how many loaders it held to their oci.pull" \
  "$(contains "$out" '1 loader(s) of //bazel/images load the oci.pull of their name')"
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
stage "$root"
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
# Nothing copies it — .github/workflows/ci-image-build.yaml pushes it — but the package holds it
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

printf '\n# changed shared publisher\n' >> "$root/$BUILT_WORKFLOW"
edited=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
LABELS="$labels $PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL=$published" run_check package "$root"
check "a change to the shared workflow invalidates both rows" "$(is "$status" 1)"
check "the refusal hashes the shared workflow for pgvector-textsearch" \
  "$(contains "$out" "$BUILT_WORKFLOW hash to sha256 $edited")"
check "the refusal hashes the shared workflow for browser as well" \
  "$(contains "$out" "$BUILT_WORKFLOW hash to sha256 $(recipe "$root")")"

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
  "$(contains "$out" 'this row is built from .github/docker/other.Dockerfile, and .github/workflows/ci-image-build.yaml builds only the Dockerfiles')"
check "and says nothing builds the row" "$(contains "$out" 'so nothing builds this row')"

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
check "the package mode refuses the row whose Dockerfile has no registered label" \
  "$(contains "$out" "is built from .github/docker/other.Dockerfile, for which .github/scripts/ci_images.py's BUILT_IMAGES registers no label")"

echo "case: rule 10 — a built row whose image was built from the recipe this tree holds"
# The build writes the recipe's own sha256 into the image it pushes — every file of the build
# context directory and the workflow that builds it — as the label this mode reads back out of
# the image the row's digest names. Here the two agree, which is what a merged bump leaves
# behind: the build pushed the edited recipe's image, and a later push moved the row onto that
# digest.
root=$(fixture built-label-matches)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
LABELS="$BROWSER=$published" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and counts the built row it compared" "$(contains "$out" '1 built row(s) at the build recipe this tree holds')"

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
# The hole this rule closes: a one-line edit to the Dockerfile that no build pushed. The row
# still names a digest the package holds, so rule 9 passes and the tag rule passes, and every
# job pinning the row would keep running the image built before the edit.
root=$(fixture built-label-stale)
browser_row "$root"
browser_job "$root" "$BROWSER"
# The label the build wrote when it pushed: the recipe's hash before the edit below.
published=$(recipe "$root")
echo 'RUN echo a layer the published image does not carry' \
  >> "$root/.github/docker/browser.Dockerfile"
edited=$(recipe "$root")
check "the edit moved the recipe's hash" "$(is "$(is "$published" "$edited")" false)"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the recipe and the sha256 this tree holds" \
  "$(contains "$out" "is not the image this tree's build recipe makes: the name .github/docker/browser.Dockerfile, every file of .github/docker and $BUILT_WORKFLOW hash to sha256 $edited")"
check "and the sha256 the published image carries" \
  "$(contains "$out" "the image at that digest carries sha256 $published in its legion.browser-image.source-sha256 label")"
check "and the remedy" \
  "$(contains "$out" "it moves this row and every tracked file pinning its digest or tag")"
check "and the dispatch whose build pushes that image" \
  "$(contains "$out" "Dispatch .github/workflows/image-publish.yaml on this branch (\`gh workflow run image-publish.yaml --ref <branch>\`)")"
check "and the pin-built run that moves the row onto what that build pushed" \
  "$(contains "$out" ".github/scripts/mirror-ci-images.sh pin-built .github/docker/browser.Dockerfile")"
# The tree mode reads the same edited Dockerfile and passes: the label is on the published
# image, so no read of this tree can tell the two apart, which is why rule 10 is the package
# mode's.
run_check tree "$root"
check "and the tree mode passes the same tree" "$(is "$status" 0)"

echo "case: rule 10 — a built row whose image was built by another build workflow"
# The half a hash of the Dockerfile alone left uncovered, and the reason this rule hashes the
# recipe: the workflow's own `labels:`, `outputs:`, `platforms:`, `provenance:`, build-args and
# action pin decide the bytes that get pushed, so a change to the build step with the
# Dockerfile untouched is a change the published image does not carry. The
# `.github/workflows/image-publish.yaml#browser-image` caller runs the whole native job without a
# reached-target gate, but a build that read only the Dockerfile's hash would find it unchanged
# and push nothing.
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
check "names the recipe and the sha256 this tree holds" \
  "$(contains "$out" "is not the image this tree's build recipe makes: the name .github/docker/browser.Dockerfile, every file of .github/docker and $BUILT_WORKFLOW hash to sha256 $edited")"
check "and says a file of the recipe changed with no build behind it" \
  "$(contains "$out" "the two differ when a file of the recipe changed and no build pushed the change")"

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
check "naming the recipe this tree holds" \
  "$(contains "$out" "is not the image this tree's build recipe makes: the name .github/docker/browser.Dockerfile, every file of .github/docker and $BUILT_WORKFLOW hash to sha256 $(recipe "$root")")"

echo "case: rule 10 — a tree holding no build workflow"
# Half the recipe is that workflow's own text, so a tree without it is a tree this rule cannot
# hash a row against. It says so, rather than leaving a traceback where a refusal belongs.
root=$(fixture built-workflow-missing)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
rm "$root/$BUILT_WORKFLOW"
LABELS="$BROWSER=$published" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the workflow that is gone" \
  "$(contains "$out" "this tree holds no $BUILT_WORKFLOW, and that workflow's own text is part of the build recipe")"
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
check "and holds the row to the recipe this tree holds" \
  "$(contains "$out" "is not the image this tree's build recipe makes: the name .github/docker/browser.Dockerfile, every file of .github/docker and $BUILT_WORKFLOW hash to sha256 $(recipe "$root")")"

echo "case: rule 10 — the tar-build row keeps the change base's digest when its recipe moves"
# Only main builds the tar-build image, so a change that moves its recipe, as an edit of the
# shared build workflow does, cannot publish the image that recipe makes. The row keeps the
# digest the change base pins, and rule 10 admits it there whatever recipe the image's label
# carries, until a change of its own moves it onto the digest the push to main printed.
root=$(fixture tar-build-at-base)
tar_row "$root" "$TAR_BUILD"
tar_stage "$root" "$TAR_BUILD"
published=$(recipe "$root" "$TAR_DOCKERFILE")
base=$(base_state tar-build-at-base base "$root")
printf '\n# changed shared publisher\n' >> "$root/$BUILT_WORKFLOW"
check "the edit moved the tar-build recipe" \
  "$(is "$(is "$published" "$(recipe "$root" "$TAR_DOCKERFILE")")" false)"
BASE_STATE=$base LABELS="$TAR_BUILD:$TAR_LABEL=$published" run_check package "$root"
check "the package mode admits the digest the change base pins" "$(is "$status" 0)"
check "and counts it apart from the rows it compared" \
  "$(contains "$out" "0 built row(s) at the build recipe this tree holds and 1 at the digest the change base pins (the change base's .github/ci-images.yaml)")"
check "and the tar stage on it" "$(contains "$out" '1 tar stage(s) of packages/daemon/docker/worker.Dockerfile on the tar-build row')"
BASE_STATE=$base run_check package "$root"
check "whatever label the image carries, none among them" "$(is "$status" 0)"
run_check package "$root"
check "a run that names no change base admits nothing at a base digest" "$(is "$status" 1)"
check "and says it had none" "$(contains "$out" 'no change base, since CI_IMAGES_BASE_STATE is unset')"
check "and that only main builds the image" \
  "$(contains "$out" 'Only a run on refs/heads/main builds this image, so keep the digest the change base pins')"
BASE_STATE=$(base_state tar-build-no-base none) LABELS="$TAR_BUILD:$TAR_LABEL=$published" \
  run_check package "$root"
check "nor does a run whose base is the no-base fact" "$(is "$status" 1)"
check "which it names" "$(contains "$out" 'no change base, since @ci_images_base reads none')"

echo "case: rule 10 — a tar-build digest other than the base's carries this tree's recipe"
root=$(fixture tar-build-moved)
tar_row "$root" "$TAR_BUILD"
tar_stage "$root" "$TAR_BUILD"
base=$(base_state tar-build-moved base "$root")
sed -i "s|$TAR_BUILD|$TAR_BUILD_NEXT|; s|tar-build-${TAR_BUILD:7:8}|tar-build-${TAR_BUILD_NEXT:7:8}|" \
  "$root/.github/ci-images.yaml" "$root/packages/daemon/docker/worker.Dockerfile"
current=$(recipe "$root" "$TAR_DOCKERFILE")
BASE_STATE=$base LABELS="$TAR_BUILD_NEXT:$TAR_LABEL=${UNKNOWN#sha256:}" run_check package "$root"
check "refuses a moved digest whose label carries another recipe" "$(is "$status" 1)"
check "naming the digest the change base pins" \
  "$(contains "$out" "which this rule admits whatever its label (it pins $TAR_BUILD)")"
check "and pin-built on the digest main printed, in a change of its own" \
  "$(contains "$out" "run \`.github/scripts/mirror-ci-images.sh pin-built $TAR_DOCKERFILE <that digest>\` in a change of its own")"
check "and the ref its attestation must name" \
  "$(contains "$out" "signed by $BUILT_WORKFLOW of this repository on a GitHub-hosted runner at refs/heads/main.")"
BASE_STATE=$base LABELS="$TAR_BUILD_NEXT:$TAR_LABEL=$current" run_check package "$root"
check "and passes it once its label carries this tree's recipe" "$(is "$status" 0)"
check "comparing it as any built row" \
  "$(contains "$out" '1 built row(s) at the build recipe this tree holds and 0 at the digest the change base pins')"

echo "case: rule 10 — the base admits no browser or pgvector-textsearch row"
# Those rows' images are built on any ref, so a change that moves their recipe dispatches its
# own build and pins it: a stale pin is refused at the base's digest too.
root=$(fixture browser-at-base)
browser_row "$root"
browser_job "$root" "$BROWSER"
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: $PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-718293a4
    digest: $PGVECTOR_TEXTSEARCH
YAML
browser_published=$(recipe "$root")
pgvector_published=$(recipe "$root" "$PGVECTOR_DOCKERFILE")
base=$(base_state browser-at-base base "$root")
printf '\n# changed shared publisher\n' >> "$root/$BUILT_WORKFLOW"
BASE_STATE=$base LABELS="$BROWSER=$browser_published $PGVECTOR_TEXTSEARCH:$PGVECTOR_LABEL=$pgvector_published" \
  run_check package "$root"
check "fails" "$(is "$status" 1)"
check "refusing the browser row at the base's digest" \
  "$(contains "$out" "$REGISTRY@$BROWSER (browser-60718293) is not the image this tree's build recipe makes")"
check "and the pgvector-textsearch row" \
  "$(contains "$out" "$REGISTRY@$PGVECTOR_TEXTSEARCH (pgvector-textsearch-718293a4) is not the image this tree's build recipe makes")"
check "with the branch dispatch as their remedy" \
  "$(contains "$out" 'Dispatch .github/workflows/image-publish.yaml on this branch')"

echo "case: rule 12 — the worker's tar stage builds on the tar-build row alone"
# Rule 6 accepts a FROM on any row's digest, so the tree mode passes a tar stage on another
# row. The package mode holds that stage to the tar-build row, whose image alone main builds.
root=$(fixture tar-stage-other-row)
tar_row "$root" "$TAR_BUILD"
browser_row "$root"
tar_stage "$root" "$BROWSER"
run_check tree "$root"
check "the tree mode passes the stage" "$(is "$status" 0)"
LABELS="$BROWSER=$(recipe "$root") $TAR_BUILD:$TAR_LABEL=$(recipe "$root" "$TAR_DOCKERFILE")" \
  run_check package "$root"
check "the package mode refuses it" "$(is "$status" 1)"
check "naming the stage, its FROM and the tar-build row's digest" \
  "$(contains "$out" "packages/daemon/docker/worker.Dockerfile:4: the tar compile stage builds FROM $REGISTRY@$BROWSER, and only the digest of the row built from $TAR_DOCKERFILE may feed it (which pins $TAR_BUILD)")"

root=$(fixture tar-stage-no-row)
tar_stage "$root" "$NATS"
run_check package "$root"
check "refuses a tar stage when no tar-build row exists" "$(is "$status" 1)"
check "and says so" "$(contains "$out" "(and .github/ci-images.yaml holds no such row)")"

# The same copy from a stage renamed past the rule: no stage is named tar while the tar-build
# row exists, so the package mode refuses the Dockerfile, whatever image the renamed stage is on.
root=$(fixture tar-stage-renamed)
tar_row "$root" "$TAR_BUILD"
browser_row "$root"
cat >> "$root/packages/daemon/docker/worker.Dockerfile" <<YAML
FROM $REGISTRY@$BROWSER AS tarx
RUN echo the tar this image builds
FROM $REGISTRY@$BUN_SLIM AS runtime
COPY --from=tarx /out/tar /usr/bin/tar
YAML
run_check tree "$root"
check "the tree mode passes the renamed stage" "$(is "$status" 0)"
LABELS="$BROWSER=$(recipe "$root") $TAR_BUILD:$TAR_LABEL=$(recipe "$root" "$TAR_DOCKERFILE")" \
  run_check package "$root"
check "the package mode refuses a worker Dockerfile with no tar stage" "$(is "$status" 1)"
check "naming the tar-build row it must build on" \
  "$(contains "$out" "packages/daemon/docker/worker.Dockerfile:1: this Dockerfile names no stage tar, and .github/ci-images.yaml holds the row built from $TAR_DOCKERFILE ($TAR_BUILD)")"

echo "case: rule 12 — tar-checked cannot take a different base"
root=$(fixture tar-checked-good)
tar_row "$root" "$TAR_BUILD"
tar_stage "$root" "$TAR_BUILD"
LABELS="$TAR_BUILD:$TAR_LABEL=$(recipe "$root" "$TAR_DOCKERFILE")" run_check package "$root"
check "the package mode accepts tar-checked on the pinned compile stage" "$(is "$status" 0)"

root=$(fixture tar-checked-other-row)
tar_row "$root" "$TAR_BUILD"
browser_row "$root"
tar_stage "$root" "$TAR_BUILD" "$REGISTRY@$BROWSER"
run_check tree "$root"
check "the alternate base is an otherwise valid image pin" "$(is "$status" 0)"
LABELS="$BROWSER=$(recipe "$root") $TAR_BUILD:$TAR_LABEL=$(recipe "$root" "$TAR_DOCKERFILE")" \
  run_check package "$root"
check "the package mode refuses an alternate base for tar-checked" "$(is "$status" 1)"
check "the refusal names tar-checked and its actual base" \
  "$(contains "$out" "the tar-checked stage builds FROM $REGISTRY@$BROWSER; it must build FROM tar")"

root=$(fixture tar-checked-renamed)
tar_row "$root" "$TAR_BUILD"
cat >> "$root/packages/daemon/docker/worker.Dockerfile" <<YAML
FROM $REGISTRY@$TAR_BUILD AS tar
FROM tar AS tar-checked-renamed
FROM $REGISTRY@$BUN_SLIM AS runtime
COPY --from=tar-checked-renamed /out/tar /usr/bin/tar
YAML
LABELS="$TAR_BUILD:$TAR_LABEL=$(recipe "$root" "$TAR_DOCKERFILE")" run_check package "$root"
check "the package mode refuses a renamed tar-checked stage" "$(is "$status" 1)"
check "the refusal names the missing stage" "$(contains "$out" 'this Dockerfile names no stage tar-checked')"

root=$(fixture tar-checked-ignored)
tar_row "$root" "$TAR_BUILD"
tar_stage "$root" "$TAR_BUILD" tar tar
LABELS="$TAR_BUILD:$TAR_LABEL=$(recipe "$root" "$TAR_DOCKERFILE")" run_check package "$root"
check "the package mode refuses a runtime copy that bypasses tar-checked" "$(is "$status" 1)"
check "the refusal names the required COPY source" "$(contains "$out" 'runtime must COPY /usr/bin/tar from tar-checked')"

echo "case: the build's prepare step builds the tar-build image on main alone"
# ci_images.py's build_outputs, which .github/workflows/ci-image-build.yaml's prepare job runs,
# refuses the tar-build image on any other ref before the build, so neither a dispatch of
# image-publish.yaml nor one of ci-image-build.yaml pushes or attests it there. A push to main
# reuses the image main built of this recipe, which recipe_tag names, and else the row's image,
# which the build compares with the recipe; a dispatch of main publishes whatever the label says.
root=$(fixture tar-build-outputs)
tar_row "$root" "$TAR_BUILD"
browser_row "$root"
recipe_tag="tar-build-recipe-$(recipe "$root" "$TAR_DOCKERFILE" | cut -c1-12)"
# The stand-in crane answers `crane digest <registry>:<tag>` from TAGS, `<tag>=<digest>` pairs,
# and fails as crane does for a tag the package does not hold; it reaches no network.
mkdir -p "$work/outputs-bin"
cat > "$work/outputs-bin/crane" <<'SH'
#!/usr/bin/env bash
[ "$1" = digest ] || { echo "this test's crane answers digest alone" >&2; exit 2; }
for pair in ${TAGS:-}; do
  if [ "${2##*:}" = "${pair%%=*}" ]; then echo "${pair#*=}"; exit 0; fi
done
echo "Error: fetching manifest $2: MANIFEST_UNKNOWN" >&2
exit 1
SH
chmod +x "$work/outputs-bin/crane"
# build_out <ref> <event> <args>...: runs ci_images.py in this case's tree, as the build's jobs
# do, on that ref and event, setting `out` to what it printed, `err` to its errors and `status`.
build_out() {
  local ref=$1 event=$2
  shift 2
  set +e
  out=$(cd "$root" && PATH="$work/outputs-bin:$PATH" GITHUB_REF=$ref GITHUB_EVENT_NAME=$event \
    python3 .github/scripts/ci_images.py "$@" 2> "$work/build-err")
  status=$?
  set -e
  err=$(< "$work/build-err")
}
build_out refs/heads/feature workflow_dispatch "$TAR_DOCKERFILE" .github/tar-build
check "refuses a branch dispatch" "$(is "$status" 1)"
check "printing no output the build could run on" "$(is "$out" "")"
check "naming main and the run's ref" \
  "$(contains "$err" "is built and attested on refs/heads/main alone, and this run is on refs/heads/feature, so it builds, pushes and attests nothing")"
build_out refs/pull/7/merge pull_request "$TAR_DOCKERFILE" .github/tar-build
check "refuses a pull request's merge ref" "$(is "$status" 1)"
build_out refs/tags/v1 workflow_dispatch "$TAR_DOCKERFILE" .github/tar-build
check "refuses a tag" "$(is "$status" 1)"
build_out refs/heads/main push "$TAR_DOCKERFILE" .github/tar-build
check "a push to main with no image of this recipe reads the row" "$(contains "$out" "^digest=$TAR_BUILD$")"
TAGS="$recipe_tag=$TAR_BUILD_NEXT" build_out refs/heads/main push "$TAR_DOCKERFILE" .github/tar-build
check "and reuses the image main built of this recipe where the package holds one" \
  "$(contains "$out" "^digest=$TAR_BUILD_NEXT$")"
TAGS="$recipe_tag=$TAR_BUILD_NEXT" build_out refs/heads/main workflow_dispatch "$TAR_DOCKERFILE" .github/tar-build
check "a dispatch of main publishes" "$(contains "$out" '^digest=$')"
check "and says so" "$(contains "$err" "a dispatch on refs/heads/main publishes $TAR_DOCKERFILE's image whatever label")"
build_out refs/heads/feature workflow_dispatch .github/docker/browser.Dockerfile .github/docker
check "a branch dispatch still builds the browser image" "$(is "$status" 0)"
check "and reads its row's digest" "$(contains "$out" "^digest=$BROWSER$")"
build_out refs/heads/main push recipe-tag "$TAR_DOCKERFILE" "$TAR_BUILD_NEXT"
check "the image a run on main built takes the recipe tag" "$(is "$out" "$recipe_tag")"
build_out refs/heads/main push recipe-tag "$TAR_DOCKERFILE" "$TAR_BUILD"
check "and the row's own image, which the run reused, takes none" "$(is "$out" "")"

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
sed -i 's|ARG GO_VERSION=1.25.0|ARG GO_VERSION=1.26.3|' \
  "$root/packages/daemon/docker/worker.Dockerfile"
run_check tree "$root"
check "a tree whose golang row is not the pinned release fails" "$(is "$status" 1)"
check "names the pin" "$(contains "$out" 'pins ARG GO_VERSION=1.26.3')"
check "and what to write" "$(contains "$out" 'golang:1.26.3-alpine')"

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

echo "case: rule 4 — a service or container image on the registry host ghcr.io"
# Before it pulls an image whose registry host is exactly ghcr.io, a GitHub-hosted runner logs in
# there with the job's token, a login the public package does not need. A job's services: and
# container: images name the package as ghcr.io:443, which the runner pulls with no login.
root=$(fixture runner-login-service)
sed -i "s|image: $RUNNER_REGISTRY@$NATS|image: $REGISTRY@$NATS|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a service image on ghcr.io fails" "$(is "$status" 1)"
check "names the service, its line and the login" \
  "$(contains "$out" "ci.yaml:8: the nats service's image names $REGISTRY, and before the runner pulls .* logs in")"
check "and what to write" "$(contains "$out" "Write $RUNNER_REGISTRY@<digest>")"

root=$(fixture runner-login-container)
browser_job "$root" "$BUN"
sed -i "s|image: $RUNNER_REGISTRY@$BUN|image: $REGISTRY@$BUN|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a container image on ghcr.io fails" "$(is "$status" 1)"
check "names the container" "$(contains "$out" "this job's container image names $REGISTRY, and before the runner pulls")"
check "and nothing of the service, which names ghcr.io:443" "$(is "$(contains "$out" "the nats service's image")" false)"

# A step's own docker pull logs in nowhere, so the package may be named either way there.
root=$(fixture runner-spelling-in-a-step)
sed -i "s|run: docker pull $REGISTRY@$NATS|run: docker pull $RUNNER_REGISTRY@$NATS|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a step's docker pull naming ghcr.io:443 passes: the runner logs in for no step" "$(is "$status" 0)"
# Under that spelling a step's digest is still the package's: one no row holds passes the tree
# mode (rule 5), and the package mode reads it (rule 9).
root=$(fixture runner-spelling-in-a-step-unknown-digest)
sed -i "s|run: docker pull $REGISTRY@$NATS|run: docker pull $RUNNER_REGISTRY@$UNKNOWN|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "under that spelling a step's digest no row holds passes the tree mode" "$(is "$status" 0)"
MISSING=$UNKNOWN run_check package "$root"
check "and the package mode reads it, under that spelling too" \
  "$(is "$status:$(contains "$out" "names $REGISTRY@$UNKNOWN, which the package does not hold: a manifest HEAD answered 404")" 1:true)"
root=$(fixture other-port-in-a-step)
sed -i "s|run: docker pull $REGISTRY@$NATS|run: docker pull ghcr.io:5000/cybermonklabs/legion/ci@$NATS|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "another port is another registry, and fails" \
  "$(is "$status:$(contains "$out" "names ghcr.io:5000/cybermonklabs/legion/ci, and every image a CI job fetches is a copy in $REGISTRY")" 1:true)"

echo "case: rule 5 — a reference that is not pinned by digest"
root=$(fixture tag-not-digest)
sed -i "s|image: $RUNNER_REGISTRY@$NATS|image: $RUNNER_REGISTRY:nats-2.10-0a1b2c3d|" "$root/.github/workflows/ci.yaml"
run_check tree "$root"
check "a tagged reference fails" "$(is "$status" 1)"
check "says a tag can move" "$(contains "$out" 'a name the registry can move')"
check "names the service and its line" "$(contains "$out" "ci.yaml:8: the nats service")"

root=$(fixture action-images-tag-not-digest)
cat >> "$root/.github/workflows/ci.yaml" <<YAML
      - uses: ./.github/actions/pull-test-images
        with:
          images: |
            $REGISTRY@$NATS
            $REGISTRY:nats-2.10-0a1b2c3d
YAML
run_check tree "$root"
check "a tagged literal in the action's images input fails" "$(is "$status" 1)"
check "names the action input and the unpinned line" \
  "$(contains "$out" "ci.yaml:16: this pull-test-images action's images input")"
check "says a tag can move" "$(contains "$out" 'a name the registry can move')"

root=$(fixture action-images-unreadable)
cat >> "$root/.github/workflows/ci.yaml" <<'YAML'
      - uses: ./.github/actions/pull-test-images
        with:
          images: ${{ vars.TEST_IMAGE }}
YAML
run_check tree "$root"
check "an unreadable image supplied through an expression fails" "$(is "$status" 1)"
check "names the action input and asks for a digest" \
  "$(contains "$out" "ci.yaml:14: this pull-test-images action's images input .*Write $REGISTRY@<digest>")"

echo "case: a reference outside a Dockerfile whose digest no row holds"
# A row's digest moves when its image moves, and the package keeps the digest it left under the
# tag it had, so a branch that pinned the old digest still pulls it. The tree mode holds such a
# reference to the package and to a digest, not to a current row; the package mode reads that the
# package holds it (rule 9).
root=$(fixture digest-unknown)
sed -i "s|$NATS|$UNKNOWN|" "$root/packages/envoy-client/test/nats-server.ts"
run_check tree "$root"
check "a digest outside the file passes" "$(is "$status" 0)"

# The same string on another registry: the scan of a TypeScript source is what reads it.
root=$(fixture source-third-party)
sed -i "1s|$REGISTRY|docker.io/library/nats|" "$root/packages/envoy-client/test/nats-server.ts"
run_check tree "$root"
check "a TypeScript string on another registry fails" "$(is "$status" 1)"
check "names the string and its line" \
  "$(contains "$out" "nats-server.ts:1: this string names docker.io/library/nats")"

# A job's container is read from the parsed YAML, like a service's image, and is held to the
# package and a digest the same way.
root=$(fixture container-digest-unknown)
browser_job "$root" "$UNKNOWN"
run_check tree "$root"
check "a container on a digest outside the file passes" "$(is "$status" 0)"

root=$(fixture container-tag-only)
cat >> "$root/.github/workflows/ci.yaml" <<YAML
  browser:
    runs-on: ubuntu-24.04
    container:
      image: $RUNNER_REGISTRY:browser-60718293
    steps:
      - run: bun test
YAML
run_check tree "$root"
check "a container named by a tag alone fails" "$(is "$status" 1)"
check "names the container it read" \
  "$(contains "$out" "this job's container image is $RUNNER_REGISTRY:browser-60718293, which names tag browser-60718293")"

echo "case: rule 6 — a FROM whose digest no row holds"
# Rule 7 and .github/scripts/check-bun-version.sh read a base image's Go or Bun release from its
# row. A FROM on a digest no row holds says no release, so it would build with one no check read:
# the package still serves the Go 1.27.1 copy whose row #2811 deleted.
root=$(fixture from-digest-unknown)
sed -i "s|$GOLANG|$UNKNOWN|" "$root/packages/envoy/docker/Dockerfile"
run_check tree "$root"
check "a FROM on a digest no row holds fails" "$(is "$status" 1)"
check "says which checks read the row" \
  "$(contains "$out" "this FROM names a digest no row of .github/ci-images.yaml holds")"
check "and the line of the FROM" "$(contains "$out" "packages/envoy/docker/Dockerfile:1:")"

echo "case: the merge window worker's Dockerfile is in CI's reach"
# //packages/envoy:merge_window_image builds it in a test-x86_64 leg of ci.yaml and
# release-envoy-listener.yaml releases it, so its FROM lines are held to the package and a digest
# like every other image a CI job fetches.
root=$(fixture merge-window-tag-only)
sed -i "s|FROM $REGISTRY@$NATS|FROM $REGISTRY:nats-2.10-0a1b2c3d|" \
  "$root/packages/envoy/docker/merge-window.Dockerfile"
run_check tree "$root"
check "a FROM named by a tag alone fails" "$(is "$status" 1)"
check "names the file and the line" \
  "$(contains "$out" "merge-window.Dockerfile:3: this FROM is $REGISTRY:nats-2.10-0a1b2c3d, which names tag")"

echo "case: the CI tools image's Dockerfile is in CI's reach"
# .github/workflows/ci-tools-image.yaml builds it on main and no row names the image it pushes,
# but its FROM is held to a row like every other image a CI job fetches.
root=$(fixture ci-tools-from-unknown)
sed -i "s|FROM $REGISTRY@$NATS|FROM $REGISTRY@$UNKNOWN|" "$root/.github/ci-tools/ci-tools.Dockerfile"
run_check tree "$root"
check "a FROM on a digest no row holds fails" "$(is "$status" 1)"
check "names the file and the line" \
  "$(contains "$out" ".github/ci-tools/ci-tools.Dockerfile:1: this FROM names a digest no row of .github/ci-images.yaml holds")"

echo "case: rule 7 — a FROM on a golang row at another version than ARG GO_VERSION"
# A bump's first commit lands the next Go's row beside the pinned one, and rule 3 admits it. Its
# second moves the ARG and every FROM, and keeps the row they leave. A FROM on either row is read
# against the ARG: one moved before the ARG and one left behind after it both build with a Go the
# worker's toolchain stage never downloads, and one moved with the ARG passes.
for variant in moved-early left-behind moved-together; do
  root=$(fixture "golang-from-$variant")
  golang_next_row "$root"
  case "$variant" in
    moved-early) from=$GOLANG_NEXT arg=1.25.0 copies=1.26.3 ;;
    left-behind) from=$GOLANG arg=1.26.3 copies=1.25.0 ;;
    moved-together) from=$GOLANG_NEXT arg=1.26.3 copies= ;;
  esac
  sed -i "s|$GOLANG|$from|" "$root/packages/envoy/docker/Dockerfile"
  if [ "$variant" = moved-together ]; then
    sed -i "s|$GOLANG|$from|" "$root/packages/envoy/docker/merge-window.Dockerfile"
  fi
  sed -i "s|ARG GO_VERSION=1.25.0|ARG GO_VERSION=$arg|" "$root/packages/daemon/docker/worker.Dockerfile"
  run_check tree "$root"
  if [ -z "$copies" ]; then
    check "$variant: the ARG and every FROM moved together passes" "$(is "$status" 0)"
    continue
  fi
  check "$variant: a FROM on the golang row the ARG does not name fails" "$(is "$status" 1)"
  check "$variant: names the row and the Go it copies" \
    "$(contains "$out" "the row for docker.io/library/golang:$copies-alpine on line .*, which copies Go $copies-alpine")"
  check "$variant: and the ARG it disagrees with" "$(contains "$out" "pins ARG GO_VERSION=$arg")"
  check "$variant: and the line of the FROM" "$(contains "$out" "packages/envoy/docker/Dockerfile:1:")"
done

# Rule 7 reads a FROM alone: a stage builds with its row's Go. A job's container outside a
# Dockerfile builds nothing, so a bump's second commit, which moves the ARG and every FROM and keeps
# the row they leave, leaves such a container on the kept row passing; and the FROM left behind on
# that same row, the control, still fails.
for variant in container-on-kept-row from-on-kept-row; do
  root=$(fixture "golang-$variant")
  golang_next_row "$root"
  sed -i "s|$GOLANG|$GOLANG_NEXT|" "$root/packages/envoy/docker/Dockerfile" \
    "$root/packages/envoy/docker/merge-window.Dockerfile"
  sed -i "s|ARG GO_VERSION=1.25.0|ARG GO_VERSION=1.26.3|" "$root/packages/daemon/docker/worker.Dockerfile"
  if [ "$variant" = container-on-kept-row ]; then
    browser_job "$root" "$GOLANG"
  else
    sed -i "1s|$GOLANG_NEXT|$GOLANG|" "$root/packages/envoy/docker/Dockerfile"
  fi
  run_check tree "$root"
  case "$variant" in
    container-on-kept-row)
      check "a container on the golang row the ARG left passes" "$(is "$status" 0)"
      check "and rule 7 names nothing" "$(is "$(contains "$out" 'which copies Go')" false)"
      ;;
    from-on-kept-row)
      check "a FROM on the golang row the ARG left fails" "$(is "$status" 1)"
      check "naming the row and the ARG" \
        "$(contains "$out" "packages/envoy/docker/Dockerfile:1: .*which copies Go 1.25.0-alpine, and .* pins ARG GO_VERSION=1.26.3")"
      ;;
  esac
done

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

echo "case: rules 4, 6 and 11 — an oci.pull of MODULE.bazel is a reference held to a row"
# rules_oci fetches <image>@<digest>, and a requires-docker test loads what it fetched under its
# loader's tag, which rule 11 holds to the row of the pull's digest. So a pull names a row's
# digest, even where a pin elsewhere in CI's reach keeps that digest (a pin may name a digest no
# current row holds; a pull may not). A row that moves to a new digest leaves a pull that did not
# move on a digest no row holds.
root=$(fixture pull-digest-unknown)
sed -i "s|digest = \"$NATS\"|digest = \"$UNKNOWN\"|" "$root/MODULE.bazel"
run_check tree "$root"
check "a pull on a digest no row holds fails" "$(is "$status" 1)"
check "names the pull and its line" \
  "$(contains "$out" 'MODULE.bazel:7: the oci.pull ci_nats names a digest no row of .github/ci-images.yaml holds')"
check "and leaves the loader's tag alone, having no row to hold it to" \
  "$(is "$(contains "$out" 'tags.bzl')" false)"

root=$(fixture pull-digest-pinned)
sed -i "s|digest = \"$NATS\"|digest = \"$UNKNOWN\"|" "$root/MODULE.bazel"
sed -i "s|$NATS|$UNKNOWN|" "$root/packages/envoy-client/test/nats-server.ts"
run_check tree "$root"
check "a pull on a digest no row holds fails though a pin names it" "$(is "$status" 1)"
check "names the pull and its line" \
  "$(contains "$out" 'MODULE.bazel:7: the oci.pull ci_nats names a digest no row of .github/ci-images.yaml holds')"
check "and leaves the pin itself alone" "$(is "$(contains "$out" 'nats-server.ts')" false)"

root=$(fixture pull-other-registry)
sed -i "s|image = \"$REGISTRY\"|image = \"docker.io/library/nats\"|" "$root/MODULE.bazel"
run_check tree "$root"
check "a pull from another registry fails" "$(is "$status" 1)"
check "names the pull and the registry it found" \
  "$(contains "$out" 'MODULE.bazel:7: the oci.pull ci_nats names docker.io/library/nats')"

echo "case: rule 11 — a loader whose tag is not the tag of its pull's row"
# A requires-docker test starts the loaded image by this tag, and the tag carries the first eight
# hex characters of the digest, so a tag left behind when the pull and its row moved names other
# bytes than the ones the loader loads.
root=$(fixture loader-tag-wrong)
sed -i "s|$REGISTRY:nats-2.10-0a1b2c3d|$REGISTRY:bun-1.3.14-1b2c3d4e|" "$root/bazel/images/tags.bzl"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the entry, its pull and the tag of the pull's row" \
  "$(contains "$out" "bazel/images/tags.bzl:2: //bazel/images:ci_nats is tagged bun-1.3.14-1b2c3d4e, and the oci.pull ci_nats on line 7 of MODULE.bazel fetches $NATS, whose row on line 4 of .github/ci-images.yaml is tagged nats-2.10-0a1b2c3d")"
check "and the value to write" "$(contains "$out" "Write $REGISTRY:nats-2.10-0a1b2c3d")"

root=$(fixture loader-tag-other-repository)
sed -i "s|$REGISTRY:nats-2.10-0a1b2c3d|docker.io/library/nats:nats-2.10-0a1b2c3d|" \
  "$root/bazel/images/tags.bzl"
run_check tree "$root"
check "a tag in another repository fails" "$(is "$status" 1)"
check "names the entry and the repository a loader's tag is in" \
  "$(contains "$out" "bazel/images/tags.bzl:2: //bazel/images:ci_nats is tagged docker.io/library/nats:nats-2.10-0a1b2c3d, and a loader's tag is $REGISTRY:<tag>")"

echo "case: rule 11 — a loader no oci.pull of MODULE.bazel names"
root=$(fixture loader-without-pull)
cat > "$root/bazel/images/tags.bzl" <<YAML
IMAGE_TAGS = {
    "//bazel/images:ci_nats": "$REGISTRY:nats-2.10-0a1b2c3d",
    "//bazel/images:ci_gone": "$REGISTRY:busybox-1.37-9f8e7d6c",
}
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the entry and the oci.pull it wants" \
  "$(contains "$out" 'bazel/images/tags.bzl:3: //bazel/images:ci_gone is tagged here, and MODULE.bazel has no oci.pull named ci_gone')"

echo "case: rule 11 — an oci.pull no loader loads"
# A loader is added with the first test that starts its image, so a pull no IMAGE_TAGS entry
# names is an image no test can start, pinned to a row all the same.
root=$(fixture pull-without-loader)
cat >> "$root/MODULE.bazel" <<YAML

oci.pull(
    name = "ci_bun",
    digest = "$BUN",
    image = "$REGISTRY",
    platforms = ["linux/amd64"],
)
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the pull and the table that has no entry for it" \
  "$(contains "$out" "MODULE.bazel:15: the oci.pull ci_bun has no entry in bazel/images/tags.bzl's IMAGE_TAGS")"

echo "case: rule 11 — a tree holding no bazel/images/tags.bzl"
root=$(fixture loader-tags-missing)
rm "$root/bazel/images/tags.bzl"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the file that is gone" "$(contains "$out" 'bazel/images/tags.bzl:1: this file is gone')"
check "without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"

echo "case: rule 12 — a constant a loader's test holds its tag to, left on another digest"
# testpg starts the image its constant Image names outside Bazel, and under Bazel refuses a loaded
# tag that does not end in the start of Image's digest. Rule 9 lets Image keep any digest the
# package holds, so a loader that moves without it passes rule 11 and fails its test.
# as_pgvector_loader <root>: renames the fixture's loader to the one LOADED_CONSTANTS holds to
# testpg.go's Image.
as_pgvector_loader() {
  sed -i "s|\"ci_nats\"|\"ci_pgvector_textsearch\"|; s|ci_nats_linux_amd64|ci_pgvector_textsearch_linux_amd64|" \
    "$1/MODULE.bazel"
  sed -i "s|:ci_nats\"|:ci_pgvector_textsearch\"|" "$1/bazel/images/tags.bzl"
}
root=$(fixture loaded-constant-kept)
as_pgvector_loader "$root"
sed -i "s|$NATS|$UNKNOWN|" "$root/packages/envoy/internal/testpg/testpg.go"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the constant, its line and the loader's tag" \
  "$(contains "$out" "packages/envoy/internal/testpg/testpg.go:3: Image is $REGISTRY@$UNKNOWN, and //bazel/images:ci_pgvector_textsearch loads its image under $REGISTRY:nats-2.10-0a1b2c3d, whose digest starts with 0a1b2c3d")"
check "and the digest to write" \
  "$(contains "$out" "Write $REGISTRY@$NATS, the digest of the oci.pull ci_pgvector_textsearch")"

root=$(fixture loaded-constant-moved)
as_pgvector_loader "$root"
run_check tree "$root"
check "the constant at its tag's digest passes" "$(is "$status" 0)"
check "and is counted" \
  "$(contains "$out" "1 constant(s) a loader's test holds its tag to name that tag's digest")"

root=$(fixture loaded-constant-gone)
as_pgvector_loader "$root"
printf 'package testpg\n' > "$root/packages/envoy/internal/testpg/testpg.go"
run_check tree "$root"
check "a file with no such constant fails" "$(is "$status" 1)"
check "naming the file and the constant" \
  "$(contains "$out" "packages/envoy/internal/testpg/testpg.go:1: the test of //bazel/images:ci_pgvector_textsearch holds its loaded tag to this file's constant Image, and the file assigns Image no string literal")"

echo "case: rule 9 — a row the package does not hold"
root=$(fixture not-published)
MISSING=$GOLANG run_check package "$root"
check "a row ghcr.io answers 404 for fails" "$(is "$status" 1)"
check "names the row and the status" "$(contains "$out" 'is not in the package: a manifest HEAD answered 404')"
check "and says what copies it" "$(contains "$out" "image-publish.yaml's ci-images job copies a row")"

root=$(fixture published)
MISSING=$UNKNOWN run_check package "$root"
check "a 404 on a digest no row or pin names changes nothing" "$(is "$status" 0)"

echo "case: rule 9 — a pin whose digest the package does not hold"
# A reference outside a Dockerfile may name a digest no row holds, so the package mode reads each
# such digest too. A job that pulls it may run only after the merge, on a schedule or by hand, and
# its own pull would say so too late.
root=$(fixture pin-not-published)
sed -i "s|$NATS|$UNKNOWN|" "$root/packages/envoy-client/test/nats-server.ts"
MISSING=$UNKNOWN run_check package "$root"
check "a pin ghcr.io answers 404 for fails" "$(is "$status" 1)"
check "names the pin, its line and the status" \
  "$(contains "$out" "packages/envoy-client/test/nats-server.ts:1: this string names $REGISTRY@$UNKNOWN, which the package does not hold: a manifest HEAD answered 404")"

root=$(fixture pin-published)
sed -i "s|$NATS|$UNKNOWN|" "$root/packages/envoy-client/test/nats-server.ts"
run_check package "$root"
check "a pin the package holds passes" "$(is "$status" 0)"
check "and is counted" "$(contains "$out" "1 pinned digest(s) no row holds, each of them in the package")"

# Only a 404 says the package lacks a pin's manifest. A refusal says nothing about it, so the pin
# is one the check could not read, never one the package lacks.
root=$(fixture pin-refused)
sed -i "s|$NATS|$UNKNOWN|" "$root/packages/envoy-client/test/nats-server.ts"
run_flaky "$root" "$UNKNOWN" 403
check "a pin ghcr.io refuses with 403 fails" "$(is "$status" 1)"
check "as a pin it could not read" \
  "$(contains "$out" "nats-server.ts:1: this string names $REGISTRY@$UNKNOWN, which could not be read: a manifest HEAD answered 403")"
check "naming the check to run again" "$(contains "$out" "Run //.github/scripts:check_ci_images_package again")"
check "and never as a pin the package lacks" "$(is "$(contains "$out" 'which the package does not hold')" false)"

# The package mode reads the pins of every file of CI's reach. A file it cannot read is a pin it
# did not check, so it says so rather than pass.
root=$(fixture pin-file-gone)
rm "$root/packages/envoy-client/test/nats-server.ts"
run_check package "$root"
check "a reach file that is gone fails the package mode" "$(is "$status" 1)"
check "naming it" "$(contains "$out" "packages/envoy-client/test/nats-server.ts:1: CI's reach names this file, and it is gone")"

root=$(fixture pin-file-not-yaml)
printf 'jobs: [unclosed\n' >> "$root/.github/workflows/ci.yaml"
run_check package "$root"
check "a reach workflow that is not valid YAML fails the package mode too" "$(is "$status" 1)"
check "naming it" "$(contains "$out" ".github/workflows/ci.yaml:1: this file is not valid YAML")"

echo "case: a matrix flag can select one literal service image or no service"
for variant in pinned third-party opaque; do
  root=$(fixture "conditional-service-$variant")
  case "$variant" in
    pinned) expr="\${{ matrix.model.postgres && '$RUNNER_REGISTRY@$NATS' || '' }}" ;;
    third-party) expr="\${{ matrix.model.postgres && 'docker.io/library/nats@$NATS' || '' }}" ;;
    opaque) expr="\${{ matrix.model.postgres && matrix.model.image || '' }}" ;;
  esac
  sed -i "s~image: $RUNNER_REGISTRY@$NATS~image: ${expr//&/\\&}~" "$root/.github/workflows/ci.yaml"
  run_check tree "$root"
  case "$variant" in
    pinned) check "the pinned literal passes" "$(is "$status" 0)" ;;
    third-party)
      check "a literal on another registry fails" "$(is "$status" 1)"
      check "the service literal is checked like any other reference" \
        "$(contains "$out" "the nats service's image names docker.io/library/nats, and every image a CI job fetches is a copy in $REGISTRY")"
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
stage "$root"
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
root=$(fixture image-from-stale)
rm -r "$root/.github/actions/pull-test-images"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "names the variable" "$(contains "$out" 'IMAGE_FROM names image here')"
check "says what to delete" "$(contains "$out" 'Delete the entry')"

echo "case: an expression is only part of the pull input"
# No IMAGE_FROM entry names a step input any more (the two it held were the deleted envoy-smoke
# workflow's), so this case's own workflow holds the input: an expression line beside a literal is
# read line by line, and the expression line is no image this check can read.
root=$(fixture image-from-step-input-part)
cat > "$root/.github/workflows/pull-images.yaml" <<YAML
name: Pull images
on: [workflow_call]
jobs:
  pull:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/pull-test-images
        with:
          images: |
            \${{ steps.base-images.outputs.images }}
            $REGISTRY@$NATS
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "rejects the expression line as an unreadable image" \
  "$(contains "$out" "this pull-test-images action's images input is .*steps\.base-images\.outputs\.images.*cannot read")"
check "and takes the literal line beside it for the row it names" \
  "$(is "$(contains "$out" "$NATS.*cannot read")" false)"

echo "case: a whole pull input that is an expression IMAGE_FROM does not record"
root=$(fixture image-from-step-input-unrecorded)
cat > "$root/.github/workflows/pull-images.yaml" <<'YAML'
name: Pull images
on: [workflow_call]
jobs:
  pull:
    runs-on: ubuntu-24.04
    steps:
      - uses: ./.github/actions/pull-test-images
        with:
          images: ${{ steps.base-images.outputs.images }}
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "rejects the expression as an unreadable image" \
  "$(contains "$out" "this pull-test-images action's images input is .*steps\.base-images\.outputs\.images.*cannot read")"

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

echo "case: FROM scratch, the empty base, which pulls nothing"
# Docker reserves the name scratch for an empty base: a stage FROM it fetches no image, so it is no
# reference. merge-window.Dockerfile starts such a stage, which a build replaces with a named
# context of the stage's name.
root=$(fixture from-scratch)
cat > "$root/packages/envoy/docker/Dockerfile" <<YAML
FROM scratch AS empty
FROM $REGISTRY@$GOLANG AS build
RUN go build ./...
FROM build
YAML
run_check tree "$root"
check "passes" "$(is "$status" 0)"

echo "case: a file of the \`no CI job runs it\` ground, moved into CI's reach"
# A file with no CI job may name mirror.gcr.io. The same line in stage1-skeleton.sh, which
# //scripts:stage1_skeleton_test runs in ci.yaml's test-x86_64 job, is refused.
root=$(fixture mirror-in-reach-script)
cat > "$root/scripts/e2e/stage1-skeleton.sh" <<'YAML'
#!/usr/bin/env bash
docker run -d --name pg mirror.gcr.io/library/postgres:16 >/dev/null
YAML
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says a CI job runs it" "$(contains "$out" 'a CI job runs this file and it names mirror.gcr.io')"
check "and names the line" "$(contains "$out" "stage1-skeleton.sh:2:")"

echo "case: a file of the \`it fetches nothing\` ground, moved into CI's reach"
# packages/envoy/scripts/dev-postgres.test.sh may name mirror.gcr.io, because the test-x86_64 leg
# that runs it (//packages/envoy/scripts:dev_postgres_test) installs a fake docker on PATH. The same
# shape in a workflow of the reach is refused: there the docker is the runner's.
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
check "names the file" "$(contains "$out" "scripts/e2e/controller-sweep-kind.sh:1:")"
check "says what to delete" "$(contains "$out" 'Delete its line from EXCEPTIONS')"

echo "case: a path the tree lists and the sweep cannot read"
# A test of the same CI leg can write and delete files in the checkout while the tree mode runs,
# and a walk of the live filesystem crashed on a temporary file a Lean build deleted under it
# (merge group run 49790643865). The sweep reads the files git tracks, and skips a listed path
# that is no readable regular file. This tree holds each shape: a link to nothing that git does
# not track, which a walk lists and cannot read; a tracked file the checkout deleted; a tracked
# link to nothing; and a tracked link to a directory. The file of the exception list beside them
# that names mirror.gcr.io is still read, which the summary counts.
root=$(fixture sweep-unreadable-paths)
printf '#!/usr/bin/env bash\ndocker run mirror.gcr.io/library/busybox:1.37 true\n' \
  > "$root/scripts/e2e/controller-sweep-kind.sh"
mkdir -p "$root/docs"
printf 'A page the checkout deletes.\n' > "$root/docs/deleted.md"
ln -s missing "$root/docs/tracked-link-to-nothing"
ln -s ../scripts "$root/docs/tracked-link-to-a-directory"
stage "$root"
rm "$root/docs/deleted.md"
ln -s missing "$root/docs/Model.c.o-fd7d7033.export.tmp"
set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" "$root/.github/scripts/check-ci-images.sh" tree 2>&1)
status=$?
set -e
check "the tree mode exits 0" "$(is "$status" 0)"
check "without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"
check "and reads the tracked file of the exception list that names mirror.gcr.io" \
  "$(contains "$out" 'the 1 that name mirror.gcr.io are all in the exception list')"

echo "case: a file of CI's reach that is gone"
root=$(fixture reach-missing)
rm "$root/packages/envoy/internal/tests3/seaweedfs.go"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says the list names it" "$(contains "$out" "CI's reach names this file, and it is gone")"

echo "case: a workflow spelled .yml, which neither pattern reads"
root=$(fixture workflow-yml)
cp "$root/.github/workflows/ci.yaml" "$root/.github/workflows/extra.yml"
run_check tree "$root"
check "fails" "$(is "$status" 1)"
check "says to rename it" "$(contains "$out" 'Rename it, or widen the two patterns')"

echo "case: CI's reach is the workflows and actions git tracks"
# The two patterns read the tracked list, not the live .github: a workflow the checkout deleted is
# no file to read and crashes nothing, and a workflow git does not track is in no reach, as the
# sweep reads no untracked file. Each would name a digest no row holds, were it read.
root=$(fixture reach-tracked-only)
bad="$REGISTRY@sha256:$(printf 'b%.0s' $(seq 64))"
bad_workflow() {
  printf 'on: push\njobs:\n  x:\n    runs-on: ubuntu-24.04\n    container: %s\n    steps:\n      - run: "true"\n' "$bad" \
    > "$root/.github/workflows/$1"
}
bad_workflow deleted.yaml
stage "$root"
rm "$root/.github/workflows/deleted.yaml"
bad_workflow untracked.yaml
set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" "$root/.github/scripts/check-ci-images.sh" tree 2>&1)
status=$?
set -e
check "the tree mode exits 0" "$(is "$status" 0)"
check "without a traceback" "$(is "$(contains "$out" 'Traceback')" false)"
check "and reads no workflow the checkout deleted" "$(is "$(contains "$out" 'workflows/deleted.yaml')" false)"
check "nor one git does not track" "$(is "$(contains "$out" 'workflows/untracked.yaml')" false)"
bad_workflow deleted.yaml
run_check tree "$root"
check "the same workflow, tracked, is read and fails" "$(is "$status" 1)"
check "naming it" "$(contains "$out" '.github/workflows/deleted.yaml')"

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

# ---------------------------------------------------------------- the image build's row step
# THE ROW STEP in this file's header says what these cases run. The workflow under test and the
# two readers a case stages. RUN_READER, the directory under the workspace where the prepare job
# stages the run commit's reader, is read from the workflow's staging step once it is extracted
# below, so a case stages the reader where that step does and the row step must read it there.
image_workflow="$script_dir/../workflows/ci-image-build.yaml"
real_reader="$script_dir/ci_images.py"
old_reader="$script_dir/testdata/ci-image-row/import-only-ci-images.py"
# The registry each run tree names. It is not the built tree's, so an answer that names it was
# read from the wrong tree.
RUN_REGISTRY=ghcr.io/example/legion/ci
# A recommendation to merge main. A refusal of the manifest's own fields, or of a built row's
# digest, makes none: a merge of main mends a built tree older than the run's reader, not a
# field that is wrong.
MERGE_MAIN='[Mm]erge.*\bmain\b'
# The tar-build image's recipe label, and the digest its built row names where a case writes one.
TAR_BUILD_LABEL=legion.tar-build-image.source-sha256
TAR_BUILD=sha256:8293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f98293a4b5c6d7e8f9
# Each registered image: its Dockerfile, its context, its recipe label, its platforms as the
# reader prints them, its image key, and the digest its built row names where a case writes one.
image_rows=$(printf '%s\t%s\t%s\t%s\t%s\t%s\n' \
  .github/docker/browser.Dockerfile .github/docker "$BROWSER_LABEL" '["linux/amd64"]' \
  browser "$BROWSER" \
  "$PGVECTOR_DOCKERFILE" "${PGVECTOR_DOCKERFILE%/*}" "$PGVECTOR_LABEL" \
  '["linux/amd64", "linux/arm64"]' pgvector-textsearch "$PGVECTOR_TEXTSEARCH" \
  .github/tar-build/tar-build.Dockerfile .github/tar-build "$TAR_BUILD_LABEL" '["linux/amd64"]' \
  tar-build "$TAR_BUILD")
image_row="$work/image-row"
steps_dir="$image_row/steps"
records="$image_row/records"
mkdir -p "$steps_dir" "$records" "$image_row/bin" "$image_row/readers" "$image_row/prepare"

cat > "$image_row/workflow_step.py" <<'PY'
"""Extract the real image-workflow steps and bind each case's inputs and outputs.

The context file holds tab-separated context paths and values, with later entries winning.
Expressions use the repository's evaluator and its supported contexts. Every case sets fixture
cancellation to false. The subclass preserves JSON decoding errors for admission.
Command files and rendered scripts belong to each case.
"""

import json
import re
import sys
from pathlib import Path

import workflow_expressions as expressions

# The steps the cases run: the prepare job's row and decide steps, and the publish job's record
# step, which reports the row's digest when decide published nothing.
STEPS = (("prepare", "row"), ("prepare", "decide"), ("publish", "record"))
REFUSED = ("shell", "if", "working-directory", "continue-on-error")
# The step of the prepare job that checks the run revision's reader out beside the built tree:
# its checkout names a path, which the workspace's own checkout does not.
CHECKOUT = "actions/checkout@"
# The status functions GitHub reads in a job's `if:`. One that calls none holds an implied
# success(): the job runs only when every job it needs succeeded, which `admission` applies.
STATUS_FUNCTION = re.compile(r"\b(?:success|always|failure|cancelled)\s*\(", re.IGNORECASE)


class ImageEvaluator(expressions.Evaluator):
    """Reuse the tokenizer and operators with fixture cancellation and JSON decoding."""

    def __init__(self, context):
        fixture = context.get("fixture") or {}
        super().__init__(context, cancelled=fixture.get("cancelled") == "true")

    def call(self, function):
        if function.lower() == "fromjson":
            self.take("(")
            value = self.either()
            self.take(")")
            return json.loads(value)
        return super().call(function)


def default_shell(holder: dict) -> object:
    return ((holder.get("defaults") or {}).get("run") or {}).get("shell")


def extract(workflow: str, steps: str) -> None:
    import yaml
    from workflow_paths import UniqueKeyLoader, events

    document = yaml.load(Path(workflow).read_text(), Loader=UniqueKeyLoader)
    name = Path(workflow).name
    jobs = document["jobs"]
    for job, ident in STEPS:
        where = f"the {ident} step of {name}'s {job} job"
        if default_shell(document) or default_shell(jobs[job]):
            sys.exit(f"{where} runs under a default shell, and this harness runs it under "
                     f"/usr/bin/bash -e, the shell GitHub runs a step that names none under")
        found = [step for step in jobs[job]["steps"] if step.get("id") == ident]
        if len(found) != 1:
            sys.exit(f"{name}'s {job} job holds {len(found)} steps of id {ident}, not one")
        step = found[0]
        for key in REFUSED:
            if key in step:
                sys.exit(f"{where} sets {key}:, and this harness runs a step as GitHub runs one "
                         f"that sets none: under /usr/bin/bash -e, from the workspace, once "
                         f"every step before it has succeeded")
        if not isinstance(step.get("run"), str):
            sys.exit(f"{where} has no run: body")
        Path(steps, f"{job}.{ident}.run").write_text(step["run"])
        env = {key: str(value) for key, value in (step.get("env") or {}).items()}
        Path(steps, f"{job}.{ident}.json").write_text(json.dumps(env))
    outputs = {key: str(value) for key, value in (jobs["prepare"].get("outputs") or {}).items()}
    Path(steps, "prepare.outputs.json").write_text(json.dumps(outputs))
    staging = [
        step for step in jobs["prepare"]["steps"]
        if str(step.get("uses", "")).startswith(CHECKOUT) and "path" in (step.get("with") or {})
    ]
    if len(staging) != 1:
        sys.exit(f"{name}'s prepare job holds {len(staging)} checkouts that name a path, not the "
                 f"one that stages the run revision's reader")
    with_ = staging[0]["with"]
    staged = {key: str(with_.get(key, "")) for key in ("ref", "path")}
    # actions/checkout reads both as text: one pattern on each nonblank line of sparse-checkout,
    # where no pattern checks out every file, and cone mode on where its text, `true` when empty,
    # is TRUE in any letter case.
    staged["sparse-checkout"] = [
        line.strip() for line in str(with_.get("sparse-checkout", "")).split("\n") if line.strip()
    ]
    cone = with_.get("sparse-checkout-cone-mode")
    cone = json.dumps(cone) if isinstance(cone, bool) else str(cone or "")
    staged["sparse-checkout-cone-mode"] = "true" if (cone or "true").upper() == "TRUE" else "false"
    Path(steps, "prepare.stage.json").write_text(json.dumps(staged))
    admission = {
        job: {key: jobs[job][key] for key in ("if", "needs", "strategy") if key in jobs[job]}
        for job in ("build", "publish")
    }
    Path(steps, "admission.json").write_text(json.dumps(admission))
    inputs = (events(document).get("workflow_dispatch") or {}).get("inputs") or {}
    defaults = []
    for key in ("dockerfile", "context"):
        default = (inputs.get(key) or {}).get("default")
        if not isinstance(default, str):
            sys.exit(f"{name}'s workflow_dispatch trigger gives its {key} input no default")
        defaults.append(f"{key}\t{default}\n")
    Path(steps, "dispatch.tsv").write_text("".join(defaults))


def context(case: str) -> dict:
    values = {"steps": {ident: {"outputs": {}} for _, ident in STEPS}}
    for line in Path(case, "context").read_text().splitlines():
        path, _, value = line.partition("\t")
        *parents, key = path.split(".")
        target = values
        for parent in parents:
            target = target.setdefault(parent, {})
        target[key] = value
    return values


def fill(template: str, values: dict) -> str:
    return expressions.text_of(expressions.interpolate(template, ImageEvaluator(values)))


def step(steps: str, name: str, case: str) -> None:
    values = context(case)
    Path(case, f"{name}.sh").write_text(fill(Path(steps, f"{name}.run").read_text(), values))
    env = json.loads(Path(steps, f"{name}.json").read_text())
    Path(case, f"{name}.env").write_text("".join(
        f"{key}={value}\0"
        for key, value in expressions.evaluated_env({"env": env}, ImageEvaluator(values)).items()
    ))


def outputs(file: str, prefix: str) -> None:
    """Each name=value line and each name<<delimiter block of a GITHUB_OUTPUT file, as the Linux
    runner reads them: it splits the file on "\\n" alone, keeping a "\\r" inside the line, passes
    over an empty line, and fails the step on any other line. A value may hold a tab or another
    line separator, as the runner's may: the context holds it escaped (json.dumps), since a
    context line holds no such character, and the step's exit status stands."""
    lines = Path(file).read_bytes().decode().split("\n")
    found = []
    index = 0
    while index < len(lines):
        line = lines[index]
        index += 1
        if not line:
            continue
        equals, heredoc = line.find("="), line.find("<<")
        if equals > 0 and (heredoc < 0 or equals < heredoc):
            key, value = line[:equals], line[equals + 1:]
        elif heredoc > 0 and line[heredoc + 2:]:
            key, delimiter, block = line[:heredoc], line[heredoc + 2:], []
            while index < len(lines) and lines[index] != delimiter:
                block.append(lines[index])
                index += 1
            if index == len(lines):
                sys.exit(f"Matching delimiter not found '{delimiter}'")
            index += 1
            value = "\n".join(block)
        else:
            sys.exit(f"Unable to process file command 'output' successfully. Invalid format '{line}'")
        if "\t" in value or value.splitlines() not in ([], [value]):
            value = json.dumps(value)
        found.append(f"{prefix}{key}\t{value}\n")
    sys.stdout.write("".join(found))


def job_outputs(steps: str, case: str) -> None:
    values = context(case)
    spec = json.loads(Path(steps, "prepare.outputs.json").read_text())
    sys.stdout.write("".join(
        f"needs.prepare.outputs.{key}\t{fill(value, values)}\n" for key, value in spec.items()
    ))


def stage(steps: str, case: str = "") -> None:
    """The staging step's ref and path, filled from the case's context, its cone mode, and one
    line for each of its sparse-checkout patterns; with no case, its path alone, which names no
    context."""
    spec = json.loads(Path(steps, "prepare.stage.json").read_text())
    if not case:
        print(fill(spec["path"], {}))
        return
    values = context(case)
    for key in ("ref", "path"):
        print(f"stage.{key}\t{fill(spec[key], values)}")
    print(f"stage.sparse-checkout-cone-mode\t{spec['sparse-checkout-cone-mode']}")
    for pattern in spec["sparse-checkout"]:
        print(f"stage.sparse-checkout\t{pattern}")


def admission(steps: str, case: str, prepare_result: str) -> None:
    """Evaluate actual job conditions and the actual platform matrix from real prepare outputs.

    No build runs here. For publication admission, a build with an admitted nonempty matrix is
    assigned the successful-build result that publication requires. Otherwise it failed matrix
    expansion or was skipped. The matching-label case exercises that skipped-build transition.
    """
    values = context(case)
    needed = values.setdefault("needs", {})
    needed.setdefault("prepare", {})["result"] = prepare_result
    jobs = json.loads(Path(steps, "admission.json").read_text())

    def admitted(name):
        job = jobs[name]
        wants = expressions.runs(job, ImageEvaluator(values), f"image job {name}")
        dependencies = job.get("needs", [])
        if isinstance(dependencies, str):
            dependencies = [dependencies]
        if not STATUS_FUNCTION.search(str(job.get("if", ""))):
            wants = wants and all(needed[dependency]["result"] == "success" for dependency in dependencies)
        return wants

    build = admitted("build")
    matrix, matrix_error = None, ""
    if build:
        try:
            matrix = expressions.interpolate(
                jobs["build"]["strategy"]["matrix"]["platform"], ImageEvaluator(values)
            )
            if not isinstance(matrix, list) or not matrix:
                matrix_error = "the platform matrix is not a nonempty list"
        except (json.JSONDecodeError, TypeError) as error:
            matrix_error = str(error)
    needed["build"] = {
        "result": ("failure" if matrix_error else "success") if build else "skipped"
    }
    result = {
        "build": expressions.text_of(build),
        "platforms": json.dumps(matrix) if build and not matrix_error else "",
        "matrix-error": matrix_error,
        "publish": expressions.text_of(admitted("publish")),
    }
    for key, value in result.items():
        print(f"admission.{key}\t{value}")


COMMANDS = {
    "extract": extract, "step": step, "outputs": outputs, "job-outputs": job_outputs,
    "stage": stage, "admission": admission,
}
command, *arguments = sys.argv[1:]
try:
    COMMANDS[command](*arguments)
except expressions.Refused as error:
    sys.exit(f"image-row harness cannot evaluate this workflow: {error}")
PY
workflow_step() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 "$image_row/workflow_step.py" "$@"
}
workflow_step extract "$image_workflow" "$steps_dir"
RUN_READER=$(workflow_step stage "$steps_dir")

cat > "$image_row/bin/crane" <<'SH'
#!/usr/bin/env bash
# The stand-in crane of the row-step cases. It appends each call to $CRANE_STATE/crane.calls, and
# answers `crane config --platform <platform> <reference>` with the image config that the file
# $CRANE_STATE/configs pairs with that reference and platform: one line each, of the reference,
# the platform and the config, separated by tabs. Any other call fails, and so does a read of a
# config that file does not hold, as crane fails on a config the registry does not hold.
set -euo pipefail
state=${CRANE_STATE:?CRANE_STATE names the stand-in registry}
printf '%s\n' "$*" >> "$state/crane.calls"
if [ "$#" -ne 4 ] || [ "$1" != config ] || [ "$2" != --platform ]; then
  echo "crane: this test's stand-in reads config --platform <platform> <reference>, not $*" >&2
  exit 1
fi
config=$(awk -F'\t' -v reference="$4" -v platform="$3" \
  '$1 == reference && $2 == platform { config = $3 } END { print config }' "$state/configs")
if [ -z "$config" ]; then
  echo "crane: this test's registry holds no $3 config for $4" >&2
  exit 1
fi
printf '%s\n' "$config"
SH
chmod +x "$image_row/bin/crane"

# place_reader <path> <file>: links <file> in at <path>, the place a step runs a reader from. The
# link the fixture made there is removed first, so nothing is ever written through it into the
# real reader.
place_reader() {
  rm -f "$1"
  ln -s "$2" "$1"
}

# stage_run_reader <root> <reader> <data>: stages <reader> where the prepare job stages the run
# commit's reader, $RUN_READER under the workspace, in a run tree of its own. <data> is `other`,
# a run tree whose registry, rows, build contexts and workflow differ from the built tree's, as a
# pull request's run commit can, or `same`, a copy of the built tree's, as on a direct dispatch,
# whose run commit is the built commit.
stage_run_reader() {
  local staged="$1/$RUN_READER"
  mkdir -p "$staged/.github/scripts" "$staged/.github/workflows"
  place_reader "$staged/.github/scripts/ci_images.py" "$2"
  case "$3" in
    same)
      cp -R "$1/.github/docker" "$1/${PGVECTOR_DOCKERFILE%/*}" "$1/.github/tar-build" \
        "$staged/.github/"
      cp "$1/.github/ci-images.yaml" "$staged/.github/ci-images.yaml"
      cp "$1/$BUILT_WORKFLOW" "$staged/$BUILT_WORKFLOW"
      ;;
    other)
      mkdir -p "$staged/.github/docker" "$staged/${PGVECTOR_DOCKERFILE%/*}" \
        "$staged/.github/tar-build"
      cat > "$staged/.github/ci-images.yaml" <<YAML
registry: $RUN_REGISTRY

images:
  - built: .github/docker/browser.Dockerfile
    tag: browser-9f8e7d6c
    digest: $UNKNOWN
  - built: $PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-5f607182
    digest: $GOLANG_NEXT
  - built: .github/tar-build/tar-build.Dockerfile
    tag: tar-build-3d4e5f60
    digest: $GOLANG
YAML
      echo 'FROM scratch AS the-run-commits-browser-image' \
        > "$staged/.github/docker/browser.Dockerfile"
      echo 'FROM scratch AS the-run-commits-pgvector-textsearch-image' \
        > "$staged/$PGVECTOR_DOCKERFILE"
      echo 'FROM scratch AS the-run-commits-tar-build-image' \
        > "$staged/.github/tar-build/tar-build.Dockerfile"
      cat > "$staged/$BUILT_WORKFLOW" <<'YAML'
name: Build CI Image
on: [workflow_dispatch]
jobs:
  build:
    runs-on: ubuntu-24.04
    steps:
      - run: echo the run commit's build, which no fixture runs
YAML
      ;;
    *)
      echo "  FAIL: stage_run_reader takes same or other, not $3" >&2
      return 1
      ;;
  esac
}

# checkout_run_reader <root> <repository> <case>: makes the staging step's checkout of the git
# <repository> as actions/checkout makes it, from the step's ref, path, sparse-checkout and cone
# mode filled from <case>'s context: a clone that checks nothing out at the step's path under
# <root>, its patterns set with `git sparse-checkout set` in cone mode, or else added to
# info/sparse-checkout under core.sparseCheckout, and then a checkout of the step's ref. Git
# itself decides which files land there.
checkout_run_reader() {
  local staged ref path cone into sparse
  local -a patterns=()
  staged=$(workflow_step stage "$steps_dir" "$3")
  ref=$(awk -F'\t' '$1 == "stage.ref" { print $2 }' <<<"$staged")
  path=$(awk -F'\t' '$1 == "stage.path" { print $2 }' <<<"$staged")
  cone=$(awk -F'\t' '$1 == "stage.sparse-checkout-cone-mode" { print $2 }' <<<"$staged")
  mapfile -t patterns < <(awk -F'\t' '$1 == "stage.sparse-checkout" { print $2 }' <<<"$staged")
  into="$1/$path"
  git clone -q --no-checkout "$2" "$into"
  if [ "${#patterns[@]}" -gt 0 ] && [ "$cone" = true ]; then
    git -C "$into" sparse-checkout set "${patterns[@]}"
  elif [ "${#patterns[@]}" -gt 0 ]; then
    git -C "$into" config core.sparseCheckout true
    sparse="$into/$(git -C "$into" rev-parse --git-path info/sparse-checkout)"
    mkdir -p "${sparse%/*}"
    { echo; printf '%s\n' "${patterns[@]}"; } >> "$sparse"
  fi
  git -C "$into" checkout -q --force "$ref"
}

# run_reader <root> <dockerfile> <context>: runs the tree's reader, .github/scripts/ci_images.py,
# as a program from the tree's root, the working directory the row step runs its staged copy in,
# and prints what it wrote. Sets reader_status, reader_stdout, its standard output alone, and
# reader_out, both of its streams.
run_reader() {
  set +e
  reader_stdout=$(cd "$1" && python3 .github/scripts/ci_images.py "$2" "$3" \
    2> "$image_row/reader.stderr")
  reader_status=$?
  set -e
  reader_out=$(printf '%s\n' "$reader_stdout" && cat "$image_row/reader.stderr")
  printf '    reader| %s\n' "${reader_out//$'\n'/$'\n    reader| '}"
  echo "    reader exited $reader_status"
}

# run_step <dir> <root> <job>.<step id>: runs that step of the workflow as GitHub runs a run:
# step that names no shell: /usr/bin/bash -e over its body, from <root>, the workspace its job
# checked out, with no standard input. Its env and each ${{ }} in its body are filled from
# <dir>/context. GITHUB_REF and GITHUB_EVENT_NAME, which the runner sets for every step, are
# $run_ref and $run_event, a dispatch on main unless the caller names others. Each file the
# runner reads commands from, GITHUB_OUTPUT among them, is a file of <dir>, never one of this
# harness's own job, and PATH starts with the stand-in crane. Sets step_status, adds what the
# step wrote to GITHUB_OUTPUT to the context as the runner reads that file, and prints the step's
# log.
run_step() {
  local dir=$1 root=$2 step=$3
  local -a assigned=()
  workflow_step step "$steps_dir" "$step" "$dir"
  mapfile -d '' -t assigned < "$dir/$step.env"
  : > "$dir/$step.output"
  set +e
  (cd "$root" && env -u SHELLOPTS -u BASHOPTS -u BASH_ENV -u ENV "${assigned[@]}" \
    GITHUB_OUTPUT="$dir/$step.output" \
    GITHUB_ENV="$dir/$step.github-env" GITHUB_PATH="$dir/$step.github-path" \
    GITHUB_STATE="$dir/$step.github-state" GITHUB_STEP_SUMMARY="$dir/$step.summary" \
    GITHUB_WORKSPACE="$root" RUNNER_TEMP="$dir/runner-temp" CRANE_STATE="$dir" \
    GITHUB_REF="${run_ref:-refs/heads/main}" GITHUB_EVENT_NAME="${run_event:-workflow_dispatch}" \
    PATH="$image_row/bin:$PATH" /usr/bin/bash -e "$dir/$step.sh" < /dev/null) \
    > "$dir/$step.log" 2>&1
  step_status=$?
  set -e
  # The runner fails a step whose GITHUB_OUTPUT it cannot read.
  if ! workflow_step outputs "$dir/$step.output" "steps.${step#*.}.outputs." \
    >> "$dir/context" 2>> "$dir/$step.log"; then
    [ "$step_status" -ne 0 ] || step_status=1
  fi
  sed "s/^/    ${step#*.}| /" "$dir/$step.log"
  echo "    ${step#*.} exited $step_status"
}

# run_prepare <case> <root> <dockerfile> <context> [configs]: runs the prepare job's row step on
# those inputs, then its decide step only once row succeeded, as GitHub skips a step with no if:
# after a failed one, and then fills in the job's outputs, which the build and publish jobs read.
# [configs] is the file of image configs the stand-in crane answers (crane_config below). Sets
# prepare_dir, the case's directory, row_status, and decide_status, empty where decide did not
# run.
run_prepare() {
  local prepare_result=failure
  prepare_dir="$image_row/prepare/$1"
  if [ -e "$prepare_dir" ]; then
    echo "  FAIL: the prepare case name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$prepare_dir/runner-temp"
  if [ -n "${5:-}" ]; then
    cp "$5" "$prepare_dir/configs"
  else
    : > "$prepare_dir/configs"
  fi
  : > "$prepare_dir/crane.calls"
  printf '%s\t%s\n' inputs.dockerfile "$3" inputs.context "$4" fixture.cancelled false \
    > "$prepare_dir/context"
  run_step "$prepare_dir" "$2" prepare.row
  row_status=$step_status
  decide_status=
  if [ "$row_status" -eq 0 ]; then
    run_step "$prepare_dir" "$2" prepare.decide
    decide_status=$step_status
  fi
  workflow_step job-outputs "$steps_dir" "$prepare_dir" >> "$prepare_dir/context"
  if [ "$row_status" -eq 0 ] && [ "$decide_status" = 0 ]; then
    prepare_result=success
  fi
  workflow_step admission "$steps_dir" "$prepare_dir" "$prepare_result" \
    >> "$prepare_dir/context"
}

# value <path>: the value the case's context holds at <path>, empty where it holds none: an input,
# a step's output (steps.<id>.outputs.<name>) or the prepare job's (needs.prepare.outputs.<name>).
value() {
  awk -F'\t' -v path="$1" '$1 == path { value = $2 } END { print value }' \
    "$prepare_dir/context"
}

# row_keys: each key the row step wrote to GITHUB_OUTPUT, once for each time it wrote it, sorted.
row_keys() {
  awk -F'\t' 'index($1, "steps.row.outputs.") == 1 { print substr($1, 19) }' \
    "$prepare_dir/context" | LC_ALL=C sort | paste -sd ' ' -
}

# output_bytes: the size of what the row step wrote to GITHUB_OUTPUT.
output_bytes() { wc -c < "$prepare_dir/prepare.row.output"; }

# logs: the log of each step the case ran.
logs() { cat "$prepare_dir"/*.log; }

# names <text> <name>: true where <text> holds <name> as a word of its own, and not inside
# another name, as the label legion.browser-image.source-sha256 holds "source".
names() { contains "$1" "\(^\|[^[:alnum:]_.-]\)$2\([^[:alnum:]_-]\|\$\)"; }

nonzero() { [ "$1" -ne 0 ] && echo true || echo false; }

# row_refused <what> <key>...: the checks a row step that met a bad answer must pass. It fails
# naming each <key>, and it writes no output first, so decide does not run and the job outputs
# no publish decision for the build matrix or the publish job to start from.
row_refused() {
  local what=$1 key log
  shift
  log=$(cat "$prepare_dir/prepare.row.log")
  check "the row step fails on $what" "$(nonzero "$row_status")"
  for key in "$@"; do
    check "naming $key" "$(names "$log" "$key")"
  done
  check "before it writes any output" "$(is "$(output_bytes)" 0)"
  check "so decide does not run" "$(is "$decide_status" '')"
  check "and the job outputs no publish decision" \
    "$(is "$(value needs.prepare.outputs.publish)" '')"
  check "the actual build condition admits no build" "$(is "$(value admission.build)" false)"
  check "so no platform matrix expands" "$(is "$(value admission.platforms)" '')"
  check "and the actual publication condition admits nothing" \
    "$(is "$(value admission.publish)" false)"
}

# reader_refuses <root> <what> <name> <case> [no-merge]: the checks a reader's refusal must
# pass. Run as a program on the browser image, the reader exits non-zero naming <name>, with no
# traceback and no line of its answer; with no-merge, it recommends no merge of main either.
# Run by the row step, as case <case>, the step fails and writes no output, so decide does not
# run.
reader_refuses() {
  run_reader "$1" .github/docker/browser.Dockerfile .github/docker
  check "the reader refuses $2" "$(nonzero "$reader_status")"
  check "naming $3" "$(names "$reader_out" "$3")"
  check "without a traceback" "$(is "$(contains "$reader_out" Traceback)" false)"
  check "and prints no line of its answer" \
    "$(is "$(contains "$reader_stdout" '^[a-z-]*=')" false)"
  if [ "${5:-}" = no-merge ]; then
    check "and recommends no merge of main" \
      "$(is "$(contains "$reader_out" "$MERGE_MAIN")" false)"
  fi
  run_prepare "$4" "$1" .github/docker/browser.Dockerfile .github/docker
  row_refused "the reader's refusal of $2" "$3"
  if [ "${5:-}" = no-merge ]; then
    check "the row step adds no merge-main diagnosis" \
      "$(is "$(contains "$(cat "$prepare_dir/prepare.row.log")" "$MERGE_MAIN")" false)"
  fi
}

# answers_row <label> <platforms> <image key> <digest> <recipe>: the checks a complete answer
# must pass. The row step wrote each of the six keys once: the built tree's registry, <digest>
# (empty for a first push), the Dockerfile's registered label, platforms and image key, and the
# built tree's recipe hash.
answers_row() {
  check "the row step writes each of the six keys once" \
    "$(is "$(row_keys)" "digest image-key label platforms registry source")"
  check "the registry is the built tree's" \
    "$(is "$(value steps.row.outputs.registry)" "$REGISTRY")"
  check "the digest is the built row's" "$(is "$(value steps.row.outputs.digest)" "$4")"
  check "the label is the Dockerfile's registered label" \
    "$(is "$(value steps.row.outputs.label)" "$1")"
  check "the platforms are the Dockerfile's registered platforms" \
    "$(is "$(value steps.row.outputs.platforms)" "$2")"
  check "the image key is the Dockerfile's" "$(is "$(value steps.row.outputs.image-key)" "$3")"
  check "the recipe hash is the built tree's" "$(is "$(value steps.row.outputs.source)" "$5")"
}

# crane_config <file> <reference> <platform> [<label> <value>]: has the stand-in crane answer an
# image config for <reference> on <platform>: one carrying <value> in <label>, or one with no
# labels at all where no label is given.
crane_config() {
  if [ "$#" -eq 5 ]; then
    printf '%s\t%s\t{"config":{"Labels":{"%s":"%s"}}}\n' "$2" "$3" "$4" "$5" >> "$1"
  else
    printf '%s\t%s\t{"config":{}}\n' "$2" "$3" >> "$1"
  fi
}

# derive <name> <key> [value]: writes $records/<name>, the real reader's complete answer in
# $records/complete with one change: <key>'s line left out where no value is given, and else
# that line holding [value].
derive() {
  if [ "$#" -eq 2 ]; then
    awk -v key="$2=" 'index($0, key) != 1' "$records/complete" > "$records/$1"
  else
    awk -v key="$2=" -v value="$3" 'index($0, key) == 1 { $0 = key value } { print }' \
      "$records/complete" > "$records/$1"
  fi
}

# answer_with <root> <record> [platforms] [status]: makes the reader in both places of the tree a
# stand-in that prints <record>, byte for byte, and exits [status], 0 by default, as the captured
# reader exits 0, so the row step meets an answer whose content alone is wrong. Imported, the
# stand-in gives the real reader's BUILT_IMAGES, split_reference and DIGEST, the run revision's
# registrations and grammar the row step checks that answer against; with [platforms], a Python
# tuple, the browser image's registration names those platforms instead, and None keeps it.
answer_with() {
  local stand_in="$image_row/readers/${2##*/}.py"
  cat > "$stand_in" <<PY
import importlib.util
import sys
from pathlib import Path

_spec = importlib.util.spec_from_file_location("real_reader", "$real_reader")
_real = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_real)
split_reference, DIGEST = _real.split_reference, _real.DIGEST
BUILT_IMAGES = dict(_real.BUILT_IMAGES)
_platforms = ${3:-None}
if _platforms is not None:
    _browser = ".github/docker/browser.Dockerfile"
    BUILT_IMAGES[_browser] = BUILT_IMAGES[_browser]._replace(platforms=_platforms)

if __name__ == "__main__":
    sys.stdout.buffer.write(Path("$2").read_bytes())
    sys.exit(${4:-0})
PY
  place_reader "$1/.github/scripts/ci_images.py" "$stand_in"
  place_reader "$1/$RUN_READER/.github/scripts/ci_images.py" "$stand_in"
}

echo "case: the row step meets the captured reader that has no command line"
# The reader of an older commit, run as a program, defines its functions, prints nothing and
# exits 0. Here it is both the built tree's reader and the staged run reader, so the row step
# meets that answer whichever reader it runs.
root=$(fixture image-row-import-only)
browser_row "$root"
place_reader "$root/.github/scripts/ci_images.py" "$old_reader"
stage_run_reader "$root" "$old_reader" other
run_reader "$root" .github/docker/browser.Dockerfile .github/docker
check "the captured reader exits 0" "$(is "$reader_status" 0)"
check "and prints nothing" "$(is "$reader_out" '')"
run_prepare import-only "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "the empty answer" registry digest label platforms image-key source

echo "case: the real reader's complete answer, from which each bad answer below is made"
# Each bad answer is this record with one change, written to a file of its own beside it, and a
# stand-in reader prints that file in both places of the tree.
root=$(fixture image-row-answers)
browser_row "$root"
stage_run_reader "$root" "$real_reader" other
run_reader "$root" .github/docker/browser.Dockerfile .github/docker
printf '%s\n' "$reader_stdout" > "$records/complete"
check "the reader answers" "$(is "$reader_status" 0)"
check "with each of the six keys once" \
  "$(is "$(cut -d= -f1 "$records/complete" | LC_ALL=C sort | paste -sd ' ' -)" \
    "digest image-key label platforms registry source")"

for key in registry digest label platforms image-key source; do
  echo "case: the row step meets an answer with no $key key"
  derive "answer-without-$key" "$key"
  answer_with "$root" "$records/answer-without-$key"
  run_prepare "answer-without-$key" "$root" .github/docker/browser.Dockerfile .github/docker
  row_refused "an answer with no $key key" "$key"
done

# A first push answers digest= on purpose, so the empty values the row step refuses are those
# of the other five keys.
for key in registry label platforms image-key source; do
  echo "case: the row step meets an answer whose $key is empty"
  derive "answer-empty-$key" "$key" ''
  answer_with "$root" "$records/answer-empty-$key"
  run_prepare "answer-empty-$key" "$root" .github/docker/browser.Dockerfile .github/docker
  row_refused "an empty $key" "$key"
done

for key in registry label platforms image-key source; do
  echo "case: the row step meets an answer whose $key is whitespace only"
  derive "answer-whitespace-$key" "$key" '   '
  answer_with "$root" "$records/answer-whitespace-$key"
  run_prepare "answer-whitespace-$key" "$root" .github/docker/browser.Dockerfile .github/docker
  row_refused "a whitespace-only $key" "$key"
done

# Nonblank values still have to satisfy the existing six-key protocol, and the label and image key
# must be the browser image's own: another registered image's are refused too. The registry is a
# repository, so the built tree's own repository with a tag or a digest is no registry. The run
# revision's reader gives its registration and grammar for each, so the refusal blames the answer.
while read -r -u 3 name key invalid; do
  echo "case: the row step meets an answer whose $key is $invalid"
  derive "answer-invalid-$name" "$key" "$invalid"
  answer_with "$root" "$records/answer-invalid-$name"
  run_prepare "answer-invalid-$name" "$root" .github/docker/browser.Dockerfile .github/docker
  row_refused "an invalid $key" "$key"
  check "and does not blame the run revision's reader" \
    "$(is "$(contains "$(cat "$prepare_dir/prepare.row.log")" 'no registration or grammar')" false)"
done 3<<'LIST'
registry registry ghcr.io/INVALID/ci
registry-tag registry ghcr.io/cybermonklabs/legion/ci:latest
registry-digest registry ghcr.io/cybermonklabs/legion/ci@sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
digest digest sha256:notadigest
label label unregistered.recipe-label
another-label label legion.pgvector-textsearch-image.source-sha256
image-key image-key unregistered
another-image-key image-key pgvector-textsearch
source source not-a-recipe-hash
LIST

# Platforms the build matrix cannot expand into legs on the runners the build job names, or that
# are not the browser image's: an empty list, a value that is no JSON, a JSON value that is no
# list, a platform no Dockerfile is registered for, and the pgvector-textsearch image's platforms.
while read -r -u 3 name platforms; do
  echo "case: the row step meets platforms=$platforms"
  derive "answer-platforms-$name" platforms "$platforms"
  answer_with "$root" "$records/answer-platforms-$name"
  run_prepare "answer-platforms-$name" "$root" .github/docker/browser.Dockerfile .github/docker
  row_refused "platforms=$platforms" platforms
done 3<<'LIST'
empty-list []
not-json ["linux/amd64"
not-a-list "linux/amd64"
unregistered ["linux/s390x"]
another-image ["linux/amd64", "linux/arm64"]
LIST

echo "case: a duplicated digest key"
# The real complete answer with a second, empty digest= line after its digest line. That line
# would set the digest output again, to the empty digest of a first push, so a complete answer
# holds each of the six keys once.
awk '{ print } index($0, "digest=") == 1 { print "digest=" }' "$records/complete" \
  > "$records/answer-duplicate-digest"
answer_with "$root" "$records/answer-duplicate-digest"
run_prepare answer-duplicate-digest "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "a duplicated digest key" digest
check "the row log holds no traceback" \
  "$(is "$(contains "$(cat "$prepare_dir/prepare.row.log")" Traceback)" false)"
check "and no merge-main advice" \
  "$(is "$(contains "$(cat "$prepare_dir/prepare.row.log")" "$MERGE_MAIN")" false)"

echo "case: the row step meets an answer whose digest line has no ="
# A bare `digest` in place of its digest= line. Read as a key with no value it would pass as a
# first push's empty digest; the runner fails its read of GITHUB_OUTPUT on such a line.
awk 'index($0, "digest=") == 1 { print "digest"; next } { print }' "$records/complete" \
  > "$records/answer-digest-without-equals"
answer_with "$root" "$records/answer-digest-without-equals"
run_prepare answer-digest-without-equals "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "a digest line with no =" digest

# refuses_added <name> <what> <key> <line>...: the real complete answer with each <line> added
# after it, which the row step must refuse naming <key>.
refuses_added() {
  local name=$1 what=$2 key=$3
  shift 3
  echo "case: the row step meets an answer with $what"
  { cat "$records/complete"; printf '%s\n' "$@"; } > "$records/answer-$name"
  answer_with "$root" "$records/answer-$name"
  run_prepare "answer-$name" "$root" .github/docker/browser.Dockerfile .github/docker
  row_refused "an answer with $what" "$key"
}
# A key the build reads no output of, which would add an output, and a name<<delimiter block,
# which would set the digest a second time.
refuses_added unknown-key "a key the build reads no output of" colour colour=blue
refuses_added heredoc-digest "a heredoc block that sets the digest again" digest \
  'digest<<EOF' "$UNKNOWN" EOF

echo "case: a run revision that registers the browser image for a platform no build runner runs"
# The answer matches that registration, so only the row step's hold on the platforms the build
# job names a runner for, linux/amd64 and linux/arm64, refuses it.
derive answer-registered-s390x platforms '["linux/s390x"]'
answer_with "$root" "$records/answer-registered-s390x" '("linux/s390x",)'
run_prepare answer-registered-s390x "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "platforms no build runner runs" platforms

echo "case: a run revision that registers the browser image with no platforms"
# The answer matches that registration, an empty list as the reader prints it, so only the row
# step's hold on a registration that names a platform refuses it: no build leg would run.
derive answer-registered-no-platforms platforms '[]'
answer_with "$root" "$records/answer-registered-no-platforms" '()'
run_prepare answer-registered-no-platforms "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "a registration with no platforms" platforms

echo "case: the row step meets an answer with a carriage return inside a value"
# The label line holds `\r` and then the source line, and the source line is gone. Split on any
# line separator it would read as six valid keys; the runner splits on "\n" alone and would expose
# a label that is no label and no source.
awk -v cr=$'\r' 'index($0, "label=") == 1 { label = $0; next } index($0, "source=") == 1 { source = $0; next }
  { print } END { print label cr source }' "$records/complete" > "$records/answer-carriage-return"
answer_with "$root" "$records/answer-carriage-return"
run_prepare answer-carriage-return "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "a carriage return inside a value" label source

echo "case: the row step meets a reader that prints a complete answer and then fails"
# The step runs the reader under bash -e, so the reader's own failure ends the step, even after an
# answer the check would pass, and nothing of that answer is written.
answer_with "$root" "$records/complete" None 1
run_prepare reader-fails-after-answer "$root" .github/docker/browser.Dockerfile .github/docker
check "the row step fails with the reader" "$(nonzero "$row_status")"
check "before it writes any output" "$(is "$(output_bytes)" 0)"
check "so decide does not run" "$(is "$decide_status" '')"

echo "case: the row step meets a reader that exits while it is imported"
# Run as a program it prints nothing and exits 0, as the captured reader does; imported, it exits,
# which raises SystemExit rather than an Exception. The row step must still refuse the empty answer.
printf '%s\n' 'import sys' 'sys.exit(0)' > "$image_row/readers/exits-on-import.py"
place_reader "$root/.github/scripts/ci_images.py" "$image_row/readers/exits-on-import.py"
place_reader "$root/$RUN_READER/.github/scripts/ci_images.py" "$image_row/readers/exits-on-import.py"
run_prepare exits-on-import "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "the empty answer of a reader that exits on import" registry digest label platforms \
  image-key source
check "naming the exit as the reason there is no registration" \
  "$(contains "$(cat "$prepare_dir/prepare.row.log")" 'no registration or grammar.*SystemExit')"

echo "case: the row step meets a reader that ends the process while it is imported"
# os._exit raises nothing, so no except clause sees it, and the check's process ends with status
# 0. The check passes only by printing its verdict line last, which this one never prints.
printf '%s\n' 'import os' 'os._exit(0)' > "$image_row/readers/ends-on-import.py"
place_reader "$root/.github/scripts/ci_images.py" "$image_row/readers/ends-on-import.py"
place_reader "$root/$RUN_READER/.github/scripts/ci_images.py" "$image_row/readers/ends-on-import.py"
run_prepare ends-on-import "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "a check that ended without its verdict"
check "naming the missing verdict" \
  "$(contains "$(cat "$prepare_dir/prepare.row.log")" 'ended without its verdict')"

echo "case: the row step meets a built checkout that holds a json.py"
# The step's working directory is the built checkout, which a pull request's head writes. Were the
# check to import from there, a json.py at its root that prints the check's verdict and exits 0
# would pass the captured reader's empty answer; python3 -I keeps that directory off its path.
root=$(fixture image-row-shadowed-module)
browser_row "$root"
place_reader "$root/.github/scripts/ci_images.py" "$old_reader"
stage_run_reader "$root" "$old_reader" other
printf '%s\n' 'import sys' 'print("row-checked")' 'sys.exit(0)' > "$root/json.py"
run_prepare shadowed-module "$root" .github/docker/browser.Dockerfile .github/docker
row_refused "the captured reader's empty answer beside a json.py" registry digest label \
  platforms image-key source

echo "case: the first push of each registered image, from a tree with no built row"
# The row step answers digest=, and decide publishes, which the build matrix and the publish job
# admit: the first push publishes the digest a later push records in a row.
root=$(fixture image-row-first-push)
stage_run_reader "$root" "$real_reader" other
while IFS=$'\t' read -r -u 3 dockerfile build_context label platforms key _; do
  echo "case: the first push of $dockerfile"
  run_prepare "first-push-$key" "$root" "$dockerfile" "$build_context"
  check "the row step succeeds" "$(is "$row_status" 0)"
  answers_row "$label" "$platforms" "$key" '' "$(recipe "$root" "$dockerfile")"
  check "decide succeeds" "$(is "$decide_status" 0)"
  check "and publishes" "$(is "$(value needs.prepare.outputs.publish)" true)"
  check "reading no image for a row that is not there" \
    "$(is "$(cat "$prepare_dir/crane.calls")" '')"
  check "the actual build condition admits first publication" \
    "$(is "$(value admission.build)" true)"
  check "the actual matrix expands into the registered platforms" \
    "$(is "$(value admission.platforms)" "$platforms")"
  check "without a matrix error" "$(is "$(value admission.matrix-error)" '')"
  check "the actual publication condition admits a successful bootstrap build" \
    "$(is "$(value admission.publish)" true)"
  check "and no step recommends a merge of main" \
    "$(is "$(contains "$(logs)" "$MERGE_MAIN")" false)"
done 3<<<"$image_rows"

echo "case: decide skips the build when the pinned image carries this tree's recipe"
# The row's digest names an image whose amd64 config carries the recipe this tree holds, so no
# build runs, and the publish job's record step reports that digest.
root=$(fixture image-row-label-matches)
browser_row "$root"
stage_run_reader "$root" "$real_reader" other
configs="$image_row/label-matches.configs"
crane_config "$configs" "$REGISTRY@$BROWSER" linux/amd64 "$BROWSER_LABEL" "$(recipe "$root")"
run_prepare label-matches "$root" .github/docker/browser.Dockerfile .github/docker "$configs"
check "the row step succeeds" "$(is "$row_status" 0)"
answers_row "$BROWSER_LABEL" '["linux/amd64"]' browser "$BROWSER" "$(recipe "$root")"
check "decide succeeds" "$(is "$decide_status" 0)"
check "decide reads the pinned image's amd64 config" \
  "$(contains "$(cat "$prepare_dir/crane.calls")" "^config --platform linux/amd64 $REGISTRY@$BROWSER\$")"
check "and publishes nothing" "$(is "$(value needs.prepare.outputs.publish)" false)"
check "the actual build condition skips the build" "$(is "$(value admission.build)" false)"
check "and publication admits the existing digest after that skipped build" \
  "$(is "$(value admission.publish)" true)"
# Publication's import remains compatible with the captured reader, which exports BUILT and
# row_tag even though it has no command line.
place_reader "$root/.github/scripts/ci_images.py" "$old_reader"
run_step "$prepare_dir" "$root" publish.record
check "the publish job's record step succeeds with no build" "$(is "$step_status" 0)"
check "reporting the row's digest" "$(is "$(value steps.record.outputs.digest)" "$BROWSER")"
check "and its reference" "$(is "$(value steps.record.outputs.ref)" "$REGISTRY@$BROWSER")"
check "and tags nothing" "$(is "$(contains "$(cat "$prepare_dir/crane.calls")" '^tag ')" false)"

for variant in stale missing; do
  echo "case: decide publishes when the pinned image carries a $variant recipe label"
  # The row's digest names an image built from another recipe, or from one that wrote no label,
  # so decide publishes a new image for this tree's recipe.
  root=$(fixture "image-row-label-$variant")
  browser_row "$root"
  stage_run_reader "$root" "$real_reader" other
  configs="$image_row/label-$variant.configs"
  : > "$configs"
  case "$variant" in
    stale)
      crane_config "$configs" "$REGISTRY@$BROWSER" linux/amd64 "$BROWSER_LABEL" "${UNKNOWN#sha256:}"
      ;;
    missing) crane_config "$configs" "$REGISTRY@$BROWSER" linux/amd64 ;;
  esac
  run_prepare "label-$variant" "$root" .github/docker/browser.Dockerfile .github/docker "$configs"
  check "the row step succeeds" "$(is "$row_status" 0)"
  check "decide succeeds" "$(is "$decide_status" 0)"
  check "decide reads the pinned image's amd64 config" \
    "$(contains "$(cat "$prepare_dir/crane.calls")" "^config --platform linux/amd64 $REGISTRY@$BROWSER\$")"
  check "and publishes" "$(is "$(value needs.prepare.outputs.publish)" true)"
  check "keeping the row's digest for the job's outputs" \
    "$(is "$(value needs.prepare.outputs.digest)" "$BROWSER")"
  check "the actual build condition admits the changed recipe" \
    "$(is "$(value admission.build)" true)"
  check "and publication admits its successful build" "$(is "$(value admission.publish)" true)"
done

echo "case: the row step runs the run commit's reader over the built tree's files"
# The built tree's own reader is the captured one, which answers nothing, and the run tree names
# another registry and another digest and holds other build contexts. Only the staged run
# reader, run over the built tree's files, gives the answer these checks require.
root=$(fixture image-row-two-trees)
browser_row "$root"
built_recipe=$(recipe "$root")
stage_run_reader "$root" "$real_reader" other
check "the run tree's recipe is another recipe" \
  "$(is "$(is "$(recipe "$root/$RUN_READER")" "$built_recipe")" false)"
place_reader "$root/.github/scripts/ci_images.py" "$old_reader"
run_prepare two-trees "$root" .github/docker/browser.Dockerfile .github/docker
check "the row step succeeds" "$(is "$row_status" 0)"
answers_row "$BROWSER_LABEL" '["linux/amd64"]' browser "$BROWSER" "$built_recipe"
check "decide succeeds" "$(is "$decide_status" 0)"

echo "case: on a pull request, the prepare job stages the run commit's reader, not the head's"
# On a pull request the built tree is the head, and github.sha is the merge commit the run tests,
# another commit. The staging step's ref, read from the workflow and filled from this context,
# must name the run commit. The head's reader here is the captured one, which answers nothing,
# so a step that staged the head's reader is refused.
run_sha=1a2b3c4d5e6f70811a2b3c4d5e6f70811a2b3c4d
head_sha=9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c
root=$(fixture image-row-pull-request)
browser_row "$root"
built_recipe=$(recipe "$root")
place_reader "$root/.github/scripts/ci_images.py" "$old_reader"
mkdir -p "$image_row/stage/pull-request"
printf '%s\t%s\n' github.event_name pull_request github.sha "$run_sha" \
  github.event.pull_request.head.sha "$head_sha" > "$image_row/stage/pull-request/context"
staged=$(workflow_step stage "$steps_dir" "$image_row/stage/pull-request") || staged=
staged_ref=$(awk -F'\t' '$1 == "stage.ref" { print $2 }' <<<"$staged")
check "the staging step checks out the run commit" "$(is "$staged_ref" "$run_sha")"
case "$staged_ref" in
  "$run_sha") stage_run_reader "$root" "$real_reader" other ;;
  "$head_sha") stage_run_reader "$root" "$old_reader" other ;;
esac
run_prepare pull-request "$root" .github/docker/browser.Dockerfile .github/docker
check "the row step succeeds" "$(is "$row_status" 0)"
answers_row "$BROWSER_LABEL" '["linux/amd64"]' browser "$BROWSER" "$built_recipe"

echo "case: the staging step checks out the run revision's reader alone"
# The staging step's checkout, made with git as actions/checkout makes it, of a run revision that
# also holds its own manifest, build context, root file and a module beside the reader. Only the
# reader may land at the step's path: the row step reads every other file from the built tree.
# The row step then imports that reader without writing its bytecode there, and prints the answer
# it wrote to its log.
run_tree="$image_row/run-tree"
mkdir -p "$run_tree/.github/scripts" "$run_tree/.github/docker"
cp "$real_reader" "$run_tree/.github/scripts/ci_images.py"
echo '# a module beside the reader' > "$run_tree/.github/scripts/beside.py"
printf 'registry: %s\n\nimages: []\n' "$RUN_REGISTRY" > "$run_tree/.github/ci-images.yaml"
echo 'FROM scratch AS the-run-commits-browser-image' > "$run_tree/.github/docker/browser.Dockerfile"
echo 'the run revision' > "$run_tree/README.md"
git init -q -b main "$run_tree"
git -C "$run_tree" add -A
git -C "$run_tree" -c user.name=harness -c user.email=harness@example.invalid commit -q -m run
mkdir -p "$image_row/stage/checkout"
printf '%s\t%s\n' github.sha "$(git -C "$run_tree" rev-parse HEAD)" \
  > "$image_row/stage/checkout/context"
root=$(fixture image-row-staged-checkout)
browser_row "$root"
built_recipe=$(recipe "$root")
place_reader "$root/.github/scripts/ci_images.py" "$old_reader"
check "the staging step's checkout succeeds" \
  "$(checkout_run_reader "$root" "$run_tree" "$image_row/stage/checkout" \
    > "$image_row/stage/checkout/git.log" 2>&1 && echo true || echo false)"
staged_reader="$root/$RUN_READER/.github/scripts/ci_images.py"
check "and leaves the run revision's reader where the row step runs it" \
  "$(cmp -s "$staged_reader" "$real_reader" && echo true || echo false)"
check "and no other file of the run revision" \
  "$(is "$(cd "$root/$RUN_READER" && find . -path ./.git -prune -o -type f -print)" \
    ./.github/scripts/ci_images.py)"
run_prepare staged-checkout "$root" .github/docker/browser.Dockerfile .github/docker
check "the row step succeeds" "$(is "$row_status" 0)"
answers_row "$BROWSER_LABEL" '["linux/amd64"]' browser "$BROWSER" "$built_recipe"
check "leaving no bytecode beside the staged reader" \
  "$(is "$(find "$root/$RUN_READER" -name __pycache__)" '')"
check "and printing the answer it wrote to its log" \
  "$(contains "$(cat "$prepare_dir/prepare.row.log")" "^source=$built_recipe\$")"

# A built tree that lacks a file the answer is read from. The run tree holds each of them, so a
# step that read the run tree's would answer.
while read -r -u 3 name path; do
  echo "case: a built tree without $path"
  root=$(fixture "image-row-tree-without-$name")
  browser_row "$root"
  stage_run_reader "$root" "$real_reader" other
  rm "$root/$path"
  if [ "$name" = workflow ]; then
    reader_refuses "$root" "a tree without $path" "$path" "tree-without-$name"
    check "the named missing shared workflow gets conditional compatibility advice" \
      "$(contains "$reader_out" "$MERGE_MAIN")"
    check "and that advice reaches the row step" \
      "$(contains "$(cat "$prepare_dir/prepare.row.log")" "$MERGE_MAIN")"
  else
    reader_refuses "$root" "a tree without $path" "$path" "tree-without-$name" no-merge
  fi
done 3<<LIST
workflow $BUILT_WORKFLOW
dockerfile .github/docker/browser.Dockerfile
manifest .github/ci-images.yaml
LIST

# A manifest that is not YAML, not UTF-8, an empty one, or one whose own fields are wrong. They
# are the built tree's own, so the refusal names the file or the field and recommends no merge of
# main.
for name in without-images without-registry registry-malformed registry-empty \
  registry-whitespace registry-null registry-number registry-tag registry-digest not-yaml \
  not-utf8 empty; do
  root=$(fixture "image-row-manifest-$name")
  browser_row "$root"
  stage_run_reader "$root" "$real_reader" other
  manifest="$root/.github/ci-images.yaml"
  case "$name" in
    without-images)
      what="a manifest with no images"
      field=images
      printf 'registry: %s\n' "$REGISTRY" > "$manifest"
      ;;
    without-registry)
      what="a manifest with no registry"
      field=registry
      sed -i '/^registry:/d' "$manifest"
      ;;
    registry-malformed)
      # An upper-case path component, which the reference grammar refuses.
      what="a registry that is no repository"
      field=registry
      sed -i 's|^registry: .*|registry: ghcr.io/CyberMonkLabs/legion/ci|' "$manifest"
      ;;
    registry-empty)
      what="an empty registry"
      field=registry
      sed -i 's|^registry: .*|registry: ""|' "$manifest"
      ;;
    registry-whitespace)
      what="a whitespace-only registry"
      field=registry
      sed -i 's|^registry: .*|registry: "   "|' "$manifest"
      ;;
    registry-null)
      what="a null registry"
      field=registry
      sed -i 's|^registry: .*|registry: null|' "$manifest"
      ;;
    registry-number)
      # YAML reads it as an integer, which is no text for the reference grammar to read.
      what="a registry that is a number"
      field=registry
      sed -i 's|^registry: .*|registry: 1234|' "$manifest"
      ;;
    registry-tag)
      what="a registry with a tag"
      field=registry
      sed -i 's|^registry: .*|registry: ghcr.io/example/legion/ci:latest|' "$manifest"
      ;;
    registry-digest)
      what="a registry with a digest"
      field=registry
      sed -i "s|^registry: .*|registry: ghcr.io/example/legion/ci@$BROWSER|" "$manifest"
      ;;
    not-yaml)
      # The browser row as a merge leaves it when two sides recorded different digests. Each
      # conflict marker is built from pieces here, so that no line of this file starts with one:
      # ci-reads-convert stops a forward merge while a tracked line does.
      what="a manifest that is not YAML"
      field=.github/ci-images.yaml
      printf '%s\n' "registry: $REGISTRY" '' 'images:' \
        '  - built: .github/docker/browser.Dockerfile' "$(printf '<%.0s' {1..7}) HEAD" \
        '    tag: browser-60718293' "    digest: $BROWSER" "$(printf '=%.0s' {1..7})" \
        '    tag: browser-9f8e7d6c' "    digest: $UNKNOWN" "$(printf '>%.0s' {1..7}) other" \
        > "$manifest"
      ;;
    not-utf8)
      # A byte that starts no UTF-8 character, inside a comment that YAML would skip.
      what="a manifest that is not UTF-8"
      field=.github/ci-images.yaml
      printf '# \xff\n' >> "$manifest"
      ;;
    empty)
      what="an empty manifest"
      field=registry
      : > "$manifest"
      ;;
  esac
  echo "case: $what"
  reader_refuses "$root" "$what" "$field" "manifest-$name" no-merge
done

# A built row that is there and whose digest is not: it is no first push, so the reader refuses
# it rather than answer digest=.
for name in missing null empty invalid; do
  echo "case: a built row whose digest is $name"
  root=$(fixture "image-row-digest-$name")
  stage_run_reader "$root" "$real_reader" other
  {
    echo '  - built: .github/docker/browser.Dockerfile'
    echo '    tag: browser-60718293'
    case "$name" in
      null) echo '    digest: null' ;;
      empty) echo '    digest: ""' ;;
      invalid) echo '    digest: sha256:notadigest' ;;
    esac
  } >> "$root/.github/ci-images.yaml"
  reader_refuses "$root" "a built row whose digest is $name" digest "row-digest-$name" no-merge
done

echo "case: a row whose built key is misspelled"
# The browser row with built: written buil: names neither kind of row. The reader refuses it
# rather than read the tree as one with no built row and answer digest=, which would start a
# first publication.
root=$(fixture image-row-without-kind)
browser_row "$root"
stage_run_reader "$root" "$real_reader" other
sed -i 's|- built: .github/docker/browser.Dockerfile|- buil: .github/docker/browser.Dockerfile|' \
  "$root/.github/ci-images.yaml"
reader_refuses "$root" "a row whose built key is misspelled" built row-without-kind no-merge

echo "case: every registered image, each with its built row and that row's recipe published"
root=$(fixture image-row-every-image)
browser_row "$root"
cat >> "$root/.github/ci-images.yaml" <<YAML
  - built: $PGVECTOR_DOCKERFILE
    tag: pgvector-textsearch-718293a4
    digest: $PGVECTOR_TEXTSEARCH
  - built: .github/tar-build/tar-build.Dockerfile
    tag: tar-build-8293a4b5
    digest: $TAR_BUILD
YAML
stage_run_reader "$root" "$real_reader" other
configs="$image_row/every-image.configs"
: > "$configs"
while IFS=$'\t' read -r -u 3 dockerfile _ label _ _ digest; do
  crane_config "$configs" "$REGISTRY@$digest" linux/amd64 "$label" "$(recipe "$root" "$dockerfile")"
done 3<<<"$image_rows"
# A push to main, so the tar-build row is read as main reads it: its recipe tag names no image in
# the stand-in registry, and the row's own digest is the one decide reads.
while IFS=$'\t' read -r -u 3 dockerfile build_context label platforms key digest; do
  echo "case: $dockerfile, with its built row"
  run_event=push run_prepare "every-image-$key" "$root" "$dockerfile" "$build_context" "$configs"
  check "the row step succeeds" "$(is "$row_status" 0)"
  answers_row "$label" "$platforms" "$key" "$digest" "$(recipe "$root" "$dockerfile")"
  check "decide succeeds" "$(is "$decide_status" 0)"
  check "and publishes nothing" "$(is "$(value needs.prepare.outputs.publish)" false)"
  check "the actual build condition skips the matching recipe" \
    "$(is "$(value admission.build)" false)"
  check "and publication admits the existing digest" "$(is "$(value admission.publish)" true)"
done 3<<<"$image_rows"

echo "case: on a branch, the row step refuses the tar-build image"
# tar-build is built and attested on main alone, so the run revision's reader refuses it on a
# branch dispatch before it writes any output, and no build or publication is admitted.
root=$(fixture image-row-tar-build-branch)
stage_run_reader "$root" "$real_reader" other
run_ref=refs/heads/feature run_prepare tar-build-branch "$root" \
  .github/tar-build/tar-build.Dockerfile .github/tar-build
check "the row step fails" "$(is "$row_status" 1)"
check "naming main as the one ref that builds it" \
  "$(contains "$(cat "$prepare_dir/prepare.row.log")" 'is built and attested on refs/heads/main alone')"
check "before it writes any output" "$(is "$(cat "$prepare_dir/prepare.row.output")" '')"
check "so decide does not run" "$(is "$decide_status" '')"
check "and publication admits nothing" "$(is "$(value admission.publish)" false)"

echo "case: a direct dispatch, whose run commit is the built commit"
# One tree: the staged run tree is a copy of the built tree. The answer and the publish decision
# are those of a pull request's two trees over the same built tree, on the dispatch's default
# inputs.
dispatch_dockerfile=$(awk -F'\t' '$1 == "dockerfile" { print $2 }' "$steps_dir/dispatch.tsv")
dispatch_context=$(awk -F'\t' '$1 == "context" { print $2 }' "$steps_dir/dispatch.tsv")
root=$(fixture image-row-dispatch-two-trees)
browser_row "$root"
cp "$image_workflow" "$root/$BUILT_WORKFLOW"
stage_run_reader "$root" "$real_reader" other
run_prepare dispatch-two-trees "$root" "$dispatch_dockerfile" "$dispatch_context"
check "the two-tree row step succeeds on the dispatch's default inputs" "$(is "$row_status" 0)"
check "the two-tree decide step succeeds" "$(is "$decide_status" 0)"
check "naming the built tree's registry" \
  "$(is "$(value steps.row.outputs.registry)" "$REGISTRY")"
two_trees_output="$prepare_dir/prepare.row.output"
two_trees_publish=$(value needs.prepare.outputs.publish)
root=$(fixture image-row-dispatch-one-tree)
browser_row "$root"
cp "$image_workflow" "$root/$BUILT_WORKFLOW"
stage_run_reader "$root" "$real_reader" same
run_prepare dispatch-one-tree "$root" "$dispatch_dockerfile" "$dispatch_context"
check "the one-tree row step succeeds" "$(is "$row_status" 0)"
check "the one-tree decide step succeeds" "$(is "$decide_status" 0)"
check "writing each of the six keys once" \
  "$(is "$(row_keys)" "digest image-key label platforms registry source")"
check "the same answer, byte for byte" \
  "$(cmp -s "$prepare_dir/prepare.row.output" "$two_trees_output" && echo true || echo false)"
check "and the same publish decision" \
  "$(is "$(value needs.prepare.outputs.publish)" "$two_trees_publish")"
check "the actual build condition admits the dispatch's unmatched recipe" \
  "$(is "$(value admission.build)" true)"
check "and publication admits its successful build" "$(is "$(value admission.publish)" true)"

# The package mode alone. The Bazel test //.github/scripts:check_ci_images_tree runs
# `check-ci-images.sh tree` over this repository on every change, so a tree-mode case here would
# run that same check a second time in the same CI run. The package mode runs in a CI run too:
# the Bazel test //.github/scripts:check_ci_images_package runs `check-ci-images.sh package`
# wherever a change reaches its data, and there it reads ghcr.io itself.
# This case runs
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
built_labels=$(cd "$repository" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=".github/scripts${PYTHONPATH:+:$PYTHONPATH}" python3 -c '
from pathlib import Path

import yaml
from ci_images import BUILT, BUILT_WORKFLOW, built_image, recipe_sha256, row_kind

for row in yaml.safe_load(Path(".github/ci-images.yaml").read_text())["images"]:
    kind, source = row_kind(row)
    if kind == BUILT:
        label = built_image(source).label
        digest = row["digest"]
        print(f"{digest}:{label}={recipe_sha256(source, BUILT_WORKFLOW)}")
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

summary "check-ci-images.sh"
