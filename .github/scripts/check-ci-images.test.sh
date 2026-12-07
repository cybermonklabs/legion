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
# NO CASE REACHES THE NETWORK. The check reads the package through CI_IMAGES_MANIFEST_HEAD:
# when that variable is set, it runs the command it names once per row and reads what the
# command prints — the HTTP status code of the manifest HEAD, and after it the
# legion.browser-image.source-sha256 label of the image at that digest, where the stand-in
# answers for one. Every case here sets it to `head.sh` below, which answers 200 for every
# digest but the ones MISSING names, 404 for those, and the label LABELS pairs with a digest.
# So the two checks that read ghcr.io are driven by a case, and nothing is pulled. Rule 12, the
# third read of the package mode, asks GitHub whether main's publisher attested each `built`
# row's image, through CI_IMAGES_ATTESTATION_VERIFY: when that variable is set, the check runs
# the command it names in place of `gh`, with gh's own `attestation verify` arguments. This
# harness exports it as `verify.sh` below, which answers from a state of attestations and logs
# every call it is given, so no case reaches GitHub either: the cases that run the check's
# entry point themselves, and the one over this repository's own tree, inherit it. The keyed
# base case clones and fetches over file://, and the helper cases put a stand-in docker first on
# PATH, so they run no real build, probe or registry read.
#
# EVERY CASE NAMES ITS MODE. The check takes one mode: `tree` runs the checks that read the
# files of the tree, and `package` runs the three that read the network: the two that read
# ghcr.io, and rule 12's read of GitHub's attestations through that verifier. Each case runs
# under the mode that owns its refusal, and one case holds each mode to its own half — the tree
# mode runs the stand-ins for the network never, and the package mode passes a tree the tree
# mode refuses.
#
# Run from anywhere: .github/scripts/check-ci-images.test.sh
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-ci-images.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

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
REGISTRY=ghcr.io/cybermonklabs/legion/ci

# The stand-in for the package's reads: the package holds every digest but the ones MISSING
# names, and the image at a digest LABELS pairs a sha256 with carries that sha256 in its
# legion.browser-image.source-sha256 label, which is what rule 10 holds a built row's build
# recipe to. LABELS is `<digest>=<sha256>`, space separated; a digest it does not name is
# answered with the status alone, which is an answer for the manifest and not for a label, and
# which rule 10 refuses for a `built` row rather than passing it over — so every case below
# whose package holds a built row names that row's label.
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
    "$1="*) label=" ${pair#*=}" ;;
  esac
done
echo "$status$label"
SH
chmod +x "$head_script"

# The spy the mode case drives the check with: it answers 200 for every digest and writes each
# one it was asked about to $SPY_LOG. The check reads ghcr.io through this seam alone, so a run
# that leaves the log empty made no network read.
spy_script="$work/spy.sh"
cat > "$spy_script" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "${SPY_LOG:?}"
echo 200
SH
chmod +x "$spy_script"

# The stand-in for rule 12's verifier, gh attestation verify, which the harness exports as
# CI_IMAGES_ATTESTATION_VERIFY below. It first holds its caller to gh's shape: exactly ten
# arguments, `attestation verify`, a subject in the package and `--repo cybermonklabs/legion`;
# any other call it refuses loudly, with exit 2, so a call of the wrong shape is never read as an
# image with no attestation. $VERIFY_ATTESTED is its state, one
# `<subject>\t<certificate identity>` line per attestation GitHub holds, and every call it is
# given is appended, one line each, to $VERIFY_CALLS. It exits 0 only where the state holds the
# subject asked about with the `--cert-identity` asked for, and the call also asks for
# `--source-ref refs/heads/main` and `--deny-self-hosted-runners`. Otherwise it exits 1 with what
# gh 2.98.0 printed on stderr for that answer
# (dispatch://INFRA-7836/artifact/gh-attestation-fixtures-md): a 404 where GitHub
# holds no attestation of the image, and the issuer line where it holds one whose certificate
# names another workflow or another ref, since gh names no identity there. VERIFY_RATE_LIMITED,
# set, makes it answer gh's 403 of a rate limit instead, whatever the state holds.
verify_script="$work/verify.sh"
cat > "$verify_script" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${VERIFY_CALLS:?VERIFY_CALLS names the file this stand-in logs each call to}"
call=$*
wrong() {
  echo "verify.sh: THIS TEST'S STAND-IN FOR gh attestation verify REFUSES ITS CALL: $1. It takes gh's ten arguments, attestation verify oci://ghcr.io/cybermonklabs/legion/ci@sha256:<64 hex> --repo cybermonklabs/legion and the three flags of the publisher's identity, and it was given: $call" >&2
  exit 2
}
[ $# -eq 10 ] || wrong "it was given $# arguments, not ten"
[ "$1 $2" = "attestation verify" ] || wrong "it starts with $1 $2, not attestation verify"
subject=$3
[[ $subject =~ ^oci://ghcr\.io/cybermonklabs/legion/ci@sha256:[a-f0-9]{64}$ ]] ||
  wrong "its subject $subject is not oci://ghcr.io/cybermonklabs/legion/ci@sha256:<64 hex>"
repo= identity= source_ref= deny=false
shift 3
while [ $# -gt 0 ]; do
  case "$1" in
    --deny-self-hosted-runners) deny=true; shift; continue ;;
    --repo | --cert-identity | --source-ref) [ $# -ge 2 ] || wrong "$1 has no value" ;;
    *) wrong "it reads no argument $1" ;;
  esac
  case "$1" in
    --repo) repo=$2 ;;
    --cert-identity) identity=$2 ;;
    --source-ref) source_ref=$2 ;;
  esac
  shift 2
done
[ "$repo" = cybermonklabs/legion ] || wrong "its --repo is ${repo:-missing}, not cybermonklabs/legion"
state=${VERIFY_ATTESTED:?VERIFY_ATTESTED names the attestations this stand-in holds}
[ -f "$state" ] || wrong "VERIFY_ATTESTED names $state, which is no file"
api="https://api.github.com/repos/cybermonklabs/legion/attestations/${subject#*@}?per_page=30&predicate_type=https%3A%2F%2Fslsa.dev%2Fprovenance%2Fv1"
if [ -n "${VERIFY_RATE_LIMITED:-}" ]; then
  echo "Error: HTTP 403: API rate limit exceeded for installation ID <n>. If you reach out to GitHub Support for help, please include the request ID <id> and timestamp <time>. For more on scraping GitHub and how it may affect your rights, please review our Terms of Service (https://docs.github.com/en/site-policy/github-terms/github-terms-of-service) ($api)" >&2
  exit 1
fi
if grep -qxF -- "$subject"$'\t'"$identity" "$state" && [ "$source_ref" = refs/heads/main ] && $deny; then
  exit 0
fi
if awk -F'\t' -v subject="$subject" '$1 == subject { held = 1 } END { exit !held }' "$state"; then
  printf '\n%s\n' 'Error: verifying with issuer "sigstore.dev"' >&2
else
  printf '\n%s\n' "Error: HTTP 404: Not Found ($api)" >&2
fi
exit 1
SH
chmod +x "$verify_script"

# The identity of the one signer rule 12 accepts: the publisher, on main.
PUBLISHER_IDENTITY=https://github.com/cybermonklabs/legion/.github/workflows/browser-image-publish.yaml@refs/heads/main

# attest <state> <digest> [identity]: adds to that stand-in state an attestation of the
# package's image at that digest, made by that identity, or by main's publisher where none is
# given.
attest() {
  printf '%s\t%s\n' "oci://$REGISTRY@$2" "${3:-$PUBLISHER_IDENTITY}" >> "$1"
}

# main_publisher_call <digest>: the one call rule 12 makes of its verifier for a built row at
# that digest, and the one pin-built makes of gh for the image it pins, written out whole here
# rather than read from .github/scripts/ci_images.py, so a caller that drops, adds or changes an
# argument differs from it.
main_publisher_call() {
  echo "attestation verify oci://ghcr.io/cybermonklabs/legion/ci@$1 --repo cybermonklabs/legion --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/browser-image-publish.yaml@refs/heads/main --source-ref refs/heads/main --deny-self-hosted-runners"
}

# The state every case runs with, but the rule 12 cases, which each write their own: main's
# publisher attested $BROWSER, the digest of the fixtures' built row, so a case of another rule
# that holds that row in the package passes rule 12 and reaches the rule it is about. A case that
# holds another built digest seeds that one too. Each run of the check empties the calls file
# first, so what a case reads there is its own run's calls. The three variables are exported, so
# a case that runs the check's entry point itself, rather than through run_check, reaches this
# stand-in as well.
attested="$work/attested"
: > "$attested"
attest "$attested" "$BROWSER"
verify_calls="$work/verify-calls"
: > "$verify_calls"
export CI_IMAGES_ATTESTATION_VERIFY="$verify_script" VERIFY_ATTESTED="$attested" \
  VERIFY_CALLS="$verify_calls"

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
  echo "1.3.14" > "$root/.bun-version"
  # Rule 11: the ci configuration's one string of the workflows' `services:` images, which the
  # fixture's ci.yaml below holds one of.
  printf 'test:ci --test_env=LEGION_SERVICE_IMAGES=nats=%s@%s\n' "$REGISTRY" "$NATS" > "$root/.bazelrc"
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
# of the fixture's own git history that the change is measured against. The verifier's
# variables reach the check as the caller's environment holds them — VERIFY_ATTESTED, the
# attestations the stand-in holds, VERIFY_RATE_LIMITED, and CI_IMAGES_ATTESTATION_VERIFY itself —
# and the calls file is emptied first, so it holds this run's calls alone.
run_check() {
  local mode=$1 root=$2
  : > "$verify_calls"
  set +e
  out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" MISSING="${MISSING:-}" LABELS="${LABELS:-}" \
    RECIPE_BASE="${RECIPE_BASE:-}" "$root/.github/scripts/check-ci-images.sh" "$mode" 2>&1)
  status=$?
  set -e
}

# row_line <root> <digest>: the line of that tree's .github/ci-images.yaml where the row holding
# that digest starts, which is the line the check names that row by.
row_line() {
  awk -v digest="$2" '/^  - / { start = NR } $1 == "digest:" && $2 == digest { print start }' \
    "$1/.github/ci-images.yaml"
}

# commit_base <root>: makes the fixture a git repository and commits the whole tree as it is, the
# base a change is measured against; echoes that commit. The fixture's ci_images.py becomes a
# copy of the real one first, since rule 10 runs the base's own copy of it and a symbolic link to
# a path outside the tree is not a file a commit can carry.
commit_base() {
  cp --remove-destination "$script_dir/ci_images.py" "$1/.github/scripts/ci_images.py"
  git -C "$1" init -q
  git -C "$1" add -A
  git -C "$1" -c user.name=test -c user.email=test@example.invalid commit -q -m base
  git -C "$1" rev-parse HEAD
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

# recipe <root> [dockerfile]: the sha256 of that tree's build recipe — the Dockerfile's own
# path, every context file, the workflow and the shared build/probe helper — which is what
# the build writes into the image and what rule 10 holds that label to. The rule is
# .github/scripts/ci_images.py's recipe_sha256, the one the check under test reads it with,
# because a second copy of the rule here would be a hash this test demands and no build ever
# writes; what the cases below prove is that the hash MOVES when any part of the recipe does,
# which is the whole of rule 10. The second argument is the row's Dockerfile,
# .github/docker/browser.Dockerfile where a case gives none: a case naming another file of
# that directory is what proves the hash tells two Dockerfiles of one context apart.
recipe() {
  (cd "$1" && PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts \
    DOCKERFILE="${2:-.github/docker/browser.Dockerfile}" python3 -c '
import os

from ci_images import recipe_sha256

print(recipe_sha256(os.environ["DOCKERFILE"], ".github/workflows/browser-image.yaml"))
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
# Nothing copies it — .github/workflows/browser-image-publish.yaml pushes it — but the package holds it
# like any other row, so the package mode reads it like any other row.
root=$(fixture built-row)
browser_row "$root"
browser_job "$root" "$BROWSER"
run_check tree "$root"
check "the tree mode exits 0" "$(is "$status" 0)"
check "counts the built row with the rest" "$(contains "$out" 'holds 5 row(s);')"
# Rule 12 is the package mode's: the tree mode asks GitHub nothing, even about a built row.
check "and asks GitHub for no attestation of it" "$(is "$(wc -l < "$verify_calls")" 0)"
LABELS="$BROWSER=$(recipe "$root")" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and reports it held like the others" \
  "$(contains "$out" 'holds 5 row(s), 5 of them in the package')"

echo "case: rule 8 — a built row naming a Dockerfile the build workflow does not build"
# .github/workflows/browser-image.yaml builds one Dockerfile. A row built from another file is
# a row nothing pushes, so no image of the package was pushed from it and rule 10 below refuses
# it over the network — the case after this one is that refusal — while the tree alone says the
# same, so the tree mode is where it is said on every change.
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
check "names the file the row gives and the one that workflow builds" \
  "$(contains "$out" 'this row is built from .github/docker/other.Dockerfile, and .github/workflows/browser-image.yaml builds .github/docker/browser.Dockerfile and no other file')"
check "and says nothing builds the row" "$(contains "$out" 'so nothing builds this row')"

echo "case: rule 10 — two Dockerfiles of one directory are two recipes"
# What rule 8 says rule 10 does, done. The two files share a context directory, so the files
# hashed are the same files and the workflow is the same workflow: the Dockerfile's own path is
# what tells the two recipes apart, folded into the hash by .github/scripts/ci_images.py's
# recipe_sha256. Without it this row would carry the very sha256 the published browser image's
# label holds, and this mode would pass a row no build ever pushed an image from.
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
check "naming the recipe the row's own Dockerfile gives" \
  "$(contains "$out" "hash to sha256 $other as this tree holds them")"
check "and the sha256 the published image carries" \
  "$(contains "$out" "the image at that digest carries sha256 $published in its legion.browser-image.source-sha256 label")"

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
# then its keyed fetch passes that commit as RECIPE_BASE. A recipe edit can retain that base pin.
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
# Main's publisher attested the older image too, so rule 12 passes it and rule 10 is what
# refuses the rollback: rule 12 runs first, and goes on to rule 10 only for a row it verified.
rollback_attested="$work/built-label-recipe-rollback.attested"
cp "$attested" "$rollback_attested"
attest "$rollback_attested" "$older"
VERIFY_ATTESTED=$rollback_attested RECIPE_BASE=$base LABELS="$older=$older_recipe" \
  run_check package "$root"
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
# The entry point runs here without run_check, so the verifier the harness exports reaches it
# with the default state, which attests $BROWSER.
: > "$verify_calls"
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
check "and asked gh once, as rule 12 asks it" \
  "$(is "$(cat "$verify_calls")" "$(main_publisher_call "$BROWSER")")"

echo "case: the actual package entrypoint cannot fetch a base"
root=$(fixture package-no-base)
browser_row "$root"
published=$(recipe "$root")
cat > "$root/.github/scripts/edited-migrations-base.sh" <<'SH'
#!/usr/bin/env bash
echo "::error::the stand-in base script could not fetch a base" >&2
exit 2
SH
: > "$verify_calls"
set +e
out=$(CI_BASE_SHA=0123456789abcdef0123456789abcdef01234567 \
  CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$BROWSER=$published" \
  "$root/.github/scripts/check-ci-images.sh" package 2>&1)
status=$?
set -e
check "a current label still passes" "$(is "$status" 0)"
check "the package check compared that label" \
  "$(contains "$out" '1 built row(s) at the build recipe this tree holds')"
check "and asked gh once, as rule 12 asks it" \
  "$(is "$(cat "$verify_calls")" "$(main_publisher_call "$BROWSER")")"
echo 'RUN echo a recipe edit without a readable base' >> "$root/.github/docker/browser.Dockerfile"
set +e
out=$(CI_BASE_SHA=0123456789abcdef0123456789abcdef01234567 \
  CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$BROWSER=$published" \
  "$root/.github/scripts/check-ci-images.sh" package 2>&1)
status=$?
set -e
check "a stale label cannot use the failed fetch" "$(is "$status" 1)"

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
  >> "$root/.github/workflows/browser-image.yaml"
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
rm "$root/.github/workflows/browser-image.yaml"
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

echo "case: rule 12 — a built row main's publisher attested"
# Rule 10's label is what whichever build made the image wrote into it, so it says which recipe
# the bytes were built from and not who built them: a pull request's run can push an image whose
# label carries this tree's recipe. The attestation is GitHub's word that main's publisher made
# the image, so rule 12 asks gh for it, once for each built row the package holds, with the
# publisher's identity on main and no self-hosted runner. Each rule 12 case holds its row in the
# package (rule 9) with the tree's recipe in its label (rule 10), and writes its own state of
# attestations, so rule 12 is the one rule that can refuse it.
root=$(fixture attest-main-publisher)
browser_row "$root"
browser_job "$root" "$BROWSER"
state="$work/attest-main-publisher.attested"
attest "$state" "$BROWSER"
VERIFY_ATTESTED=$state LABELS="$BROWSER=$(recipe "$root")" run_check package "$root"
check "the package mode exits 0" "$(is "$status" 0)"
check "and counts the row it verified, at the end of its summary" \
  "$(contains "$out" '0 built row(s) behind the recipe this change edits; 1 built row(s) verified against the main publisher$')"
check "asking gh once, for the publisher's identity on main and no self-hosted runner" \
  "$(is "$(cat "$verify_calls")" "$(main_publisher_call "$BROWSER")")"

echo "case: rule 12 — a built row with no attestation"
# What gh answers for an image nobody attested. One call and no second: the refusal is at once,
# never after a wait or a retry.
root=$(fixture attest-none)
browser_row "$root"
browser_job "$root" "$BROWSER"
state="$work/attest-none.attested"
: > "$state"
VERIFY_ATTESTED=$state LABELS="$BROWSER=$(recipe "$root")" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the row's line, its image and the signer it wanted" \
  "$(contains "$out" "^\.github/ci-images\.yaml${colon}$(row_line "$root" "$BROWSER")${colon} $REGISTRY@$BROWSER (browser-60718293) has no attestation that GitHub verifies as made by $PUBLISHER_IDENTITY, with source ref refs/heads/main, on a GitHub-hosted runner, so nothing says main's publisher built it")"
check "and what gh said" \
  "$(contains "$out" "gh said: Error: HTTP 404: Not Found (https://api.github.com/repos/cybermonklabs/legion/attestations/$BROWSER?per_page=30")"
check "and the tool that pins only an attested image" \
  "$(contains "$out" "Move the row with .github/scripts/mirror-ci-images.sh pin-built .github/docker/browser.Dockerfile, which pins only an image that publisher attested.")"
check "asking gh once, and not again" \
  "$(is "$(cat "$verify_calls")" "$(main_publisher_call "$BROWSER")")"

echo "case: rule 12 — a built row attested from a pull request's run"
# The attestation an image built before only main's publisher signed carries: browser-image.yaml
# signed it on a pull request's merge ref. gh names no identity when it refuses one, so its
# issuer line is all a refusal of the signer says.
root=$(fixture attest-pull-request)
browser_row "$root"
browser_job "$root" "$BROWSER"
state="$work/attest-pull-request.attested"
attest "$state" "$BROWSER" \
  https://github.com/cybermonklabs/legion/.github/workflows/browser-image.yaml@refs/pull/7402/merge
VERIFY_ATTESTED=$state LABELS="$BROWSER=$(recipe "$root")" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the row and the signer it wanted" \
  "$(contains "$out" "^\.github/ci-images\.yaml${colon}$(row_line "$root" "$BROWSER")${colon} $REGISTRY@$BROWSER (browser-60718293) has no attestation that GitHub verifies as made by $PUBLISHER_IDENTITY")"
check "and what gh said" "$(contains "$out" 'gh said: Error: verifying with issuer "sigstore.dev"')"

echo "case: rule 12 — a built row attested by the publisher on another ref"
# The publisher's own workflow, run from a ref that is not main, is not main's publisher.
root=$(fixture attest-other-ref)
browser_row "$root"
browser_job "$root" "$BROWSER"
state="$work/attest-other-ref.attested"
attest "$state" "$BROWSER" \
  https://github.com/cybermonklabs/legion/.github/workflows/browser-image-publish.yaml@refs/heads/other
VERIFY_ATTESTED=$state LABELS="$BROWSER=$(recipe "$root")" run_check package "$root"
check "fails" "$(is "$status" 1)"
check "names the row and the signer it wanted" \
  "$(contains "$out" "^\.github/ci-images\.yaml${colon}$(row_line "$root" "$BROWSER")${colon} $REGISTRY@$BROWSER (browser-60718293) has no attestation that GitHub verifies as made by $PUBLISHER_IDENTITY")"
check "and what gh said" "$(contains "$out" 'gh said: Error: verifying with issuer "sigstore.dev"')"

echo "case: rule 12 — a verifier that cannot start, or a rate limit"
# A read that did not happen says nothing of who built the image, so it is a refusal and never a
# pass: a verifier that is not there, and a GitHub that answers with a rate limit, each refuse a
# row the state attests.
root=$(fixture attest-unread)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
state="$work/attest-unread.attested"
attest "$state" "$BROWSER"
no_verifier="$work/no-verifier-here"
CI_IMAGES_ATTESTATION_VERIFY=$no_verifier VERIFY_ATTESTED=$state LABELS="$BROWSER=$published" \
  run_check package "$root"
check "a verifier that cannot start fails" "$(is "$status" 1)"
check "naming the row, and the verifier that could not start" \
  "$(contains "$out" "^\.github/ci-images\.yaml${colon}$(row_line "$root" "$BROWSER")${colon} $REGISTRY@$BROWSER (browser-60718293) has no attestation .* the verifier $no_verifier could not start (")"
VERIFY_RATE_LIMITED=1 VERIFY_ATTESTED=$state LABELS="$BROWSER=$published" run_check package "$root"
check "a rate limit fails" "$(is "$status" 1)"
check "naming what gh said" "$(contains "$out" 'gh said: Error: HTTP 403: API rate limit exceeded')"
check "asking gh once, with no retry" "$(is "$(cat "$verify_calls")" "$(main_publisher_call "$BROWSER")")"

echo "case: rule 12 — a change that edits the recipe"
# Rule 10 admits the pin behind the recipe on a change that edits it, since only main publishes
# the image of the new recipe. That pin is still an image the package holds and every job pinning
# the row runs, so rule 12 holds it to main's publisher all the same.
root=$(fixture attest-recipe-edited)
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
base=$(commit_base "$root")
echo 'RUN echo the edit this change makes' >> "$root/.github/docker/browser.Dockerfile"
state="$work/attest-recipe-edited.attested"
: > "$state"
VERIFY_ATTESTED=$state RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "an unattested pin behind the recipe fails" "$(is "$status" 1)"
check "naming the row and the signer it wanted" \
  "$(contains "$out" "^\.github/ci-images\.yaml${colon}$(row_line "$root" "$BROWSER")${colon} $REGISTRY@$BROWSER (browser-60718293) has no attestation that GitHub verifies as made by $PUBLISHER_IDENTITY")"
attest "$state" "$BROWSER"
VERIFY_ATTESTED=$state RECIPE_BASE=$base LABELS="$BROWSER=$published" run_check package "$root"
check "the same pin, attested, passes" "$(is "$status" 0)"
check "counted behind the recipe this change edits" \
  "$(contains "$out" '1 built row(s) behind the recipe this change edits')"
check "and verified against the main publisher" \
  "$(contains "$out" '1 built row(s) verified against the main publisher')"

echo "case: rule 12 — every held built row, and no upstream row"
# Two built rows the package holds, one attested and one not, beside the rows it copies and a
# built row it does not hold. Which digests rule 12 must ask about is read out of the fixture's
# own .github/ci-images.yaml, and the digests it asked about out of the calls, and the two sets
# are compared whole: a count would pass a run that asked twice about one row.
root=$(fixture attest-every-held-row)
first=sha256:4b5c6d7e8f90a1b24b5c6d7e8f90a1b24b5c6d7e8f90a1b24b5c6d7e8f90a1b2
second=sha256:c6d7e8f90a1b2c3dc6d7e8f90a1b2c3dc6d7e8f90a1b2c3dc6d7e8f90a1b2c3d
absent=sha256:e8f90a1b2c3d4e5fe8f90a1b2c3d4e5fe8f90a1b2c3d4e5fe8f90a1b2c3d4e5f
browser_row "$root" "$first"
browser_row "$root" "$second"
browser_row "$root" "$absent"
published=$(recipe "$root")
state="$work/attest-every-held-row.attested"
attest "$state" "$first"
VERIFY_ATTESTED=$state MISSING=$absent LABELS="$first=$published $second=$published" \
  run_check package "$root"
row_digests=$(cd "$root" && PYTHONDONTWRITEBYTECODE=1 MISSING=$absent python3 -c '
import os

import yaml

missing = os.environ["MISSING"].split()
for row in yaml.safe_load(open(".github/ci-images.yaml"))["images"]:
    held_built = "built" in row and row["digest"] not in missing
    print("held-built" if held_built else "other", row["digest"])
')
held_built=$(awk '$1 == "held-built" { print $2 }' <<<"$row_digests" | sort -u)
asked=$(awk '{ sub(/^oci:\/\/ghcr\.io\/cybermonklabs\/legion\/ci@/, "", $3); print $3 }' "$verify_calls" | sort -u)
check "the fixture's file holds two built rows the package holds" \
  "$(is "$held_built" "$(printf '%s\n' "$first" "$second" | sort)")"
check "asks gh about every built row the package holds, and no other" "$(is "$asked" "$held_built")"
check "once each" "$(is "$(wc -l < "$verify_calls")" 2)"
asked_other=false
for digest in $(awk '$1 == "other" { print $2 }' <<<"$row_digests"); do
  if grep -qF -- "$digest" "$verify_calls"; then
    asked_other=true
  fi
done
check "nor about a row it copies, or a built row the package lacks" "$(is "$asked_other" false)"
check "refuses the unattested row by its line and digest" \
  "$(contains "$out" "^\.github/ci-images\.yaml${colon}$(row_line "$root" "$second")${colon} $REGISTRY@$second (browser-c6d7e8f9) has no attestation that GitHub verifies as made by $PUBLISHER_IDENTITY")"
check "and not the attested one" \
  "$(is "$(contains "$out" "$REGISTRY@$first ([^)]*) has no attestation")" false)"

echo "case: rule 12 and pin-built ask gh the same question"
# pin-built pins only an image main's publisher attested, and rule 12 refuses a pin of any other:
# the two are one rule only while they ask gh one question. This case links the real
# mirror-ci-images.sh into its fixture and runs its pin-built, with a stand-in crane whose recipe
# tag names a new image that carries the tree's recipe, and with the logging stand-in as gh. Then
# it runs the package mode over the tree pin-built wrote, with that same stand-in as its
# verifier, and holds both calls to each other and to the call main_publisher_call writes out,
# so the case fails if either caller drops or changes an argument.
root=$(fixture attest-same-question)
ln -s "$script_dir/mirror-ci-images.sh" "$root/.github/scripts/mirror-ci-images.sh"
browser_row "$root"
browser_job "$root" "$BROWSER"
published=$(recipe "$root")
pinned=sha256:a4b5c6d7e8f90a1ba4b5c6d7e8f90a1ba4b5c6d7e8f90a1ba4b5c6d7e8f90a1b
state="$work/attest-same-question.attested"
attest "$state" "$pinned"
same_question_bin="$work/attest-same-question-bin"
mkdir -p "$same_question_bin"
ln -s "$verify_script" "$same_question_bin/gh"
# The stand-in crane: CRANE_TAG is the recipe tag main's publisher writes, CRANE_DIGEST the
# image it names, and CRANE_LABEL the recipe that image's config carries in its label. It
# answers pin-built's two reads, `crane digest` of that tag and `crane config` of that image for
# linux/amd64, and refuses any other call.
cat > "$same_question_bin/crane" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
image="${CRANE_TAG:?}"
image="${image%:*}@${CRANE_DIGEST:?}"
case "$*" in
  "digest $CRANE_TAG")
    echo "$CRANE_DIGEST"
    ;;
  "config --platform linux/amd64 $image")
    printf '{"architecture":"amd64","os":"linux","config":{"Labels":{"legion.browser-image.source-sha256":"%s"}}}\n' \
      "${CRANE_LABEL:?}"
    ;;
  *)
    echo "crane: this test's stand-in answers digest $CRANE_TAG and config --platform linux/amd64 $image, not $*" >&2
    exit 1
    ;;
esac
SH
chmod +x "$same_question_bin/crane"
: > "$verify_calls"
set +e
out=$(PATH="$same_question_bin:$PATH" GITHUB_REPOSITORY=cybermonklabs/legion VERIFY_ATTESTED=$state \
  CRANE_TAG="$REGISTRY:browser-recipe-${published:0:12}" CRANE_DIGEST=$pinned CRANE_LABEL=$published \
  "$root/.github/scripts/mirror-ci-images.sh" pin-built .github/docker/browser.Dockerfile 2>&1)
status=$?
set -e
check "pin-built exits 0" "$(is "$status" 0)"
check "and moves the row onto the attested image" \
  "$(contains "$(cat "$root/.github/ci-images.yaml")" "^    digest: $pinned\$")"
set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$pinned=$published" VERIFY_ATTESTED=$state \
  "$root/.github/scripts/check-ci-images.sh" package 2>&1)
status=$?
set -e
check "the package mode passes the row pin-built wrote" "$(is "$status" 0)"
check "pin-built and rule 12 asked gh two questions in all" \
  "$(is "$(grep -c '^attestation verify ' "$verify_calls")" 2)"
check "the same question" "$(is "$(sed -n 1p "$verify_calls")" "$(sed -n 2p "$verify_calls")")"
check "and the one main_publisher_call writes out" \
  "$(is "$(sed -n 1p "$verify_calls")" "$(main_publisher_call "$pinned")")"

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
  "$(contains "$out" "ci.yaml${colon}16: this pull-test-images action's images input")"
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
  "$(contains "$out" "ci.yaml${colon}14: this pull-test-images action's images input .*Write $REGISTRY@<digest>")"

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
# runs //.github/scripts:check_ci_images_package, which reads ghcr.io and GitHub's attestations
# itself. This case runs that mode over this tree's rows against a stand-in for the registry
# instead (CI_IMAGES_MANIFEST_HEAD and LABELS below), and against the stand-in verifier for
# GitHub's attestations, so the mode's own reading of the rows is held in every run of this
# suite, which reaches no registry and no GitHub.
echo "case: the repository's own tree, in the package mode"

# This tree's own `built` row carries the digest of an image this repository published, and
# rule 10 holds that image's label to the recipe this tree holds. The row is read out of
# .github/ci-images.yaml rather than written here, so a row that moves takes this case with
# it, and the label the stand-in answers with is the hash the build stamps into what it
# pushes: the row passes here for the reason it passes in CI. The stand-in's state says main's
# publisher attested that digest, which is what rule 12 asks of it in CI.
repository=$(cd "$script_dir/../.." && pwd)
built_digest=$(cd "$repository" && PYTHONDONTWRITEBYTECODE=1 python3 -c '
import yaml

rows = yaml.safe_load(open(".github/ci-images.yaml"))["images"]
print(next(row["digest"] for row in rows if "built" in row))
')
repository_attested="$work/repository.attested"
attest "$repository_attested" "$built_digest"
: > "$verify_calls"
set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" LABELS="$built_digest=$(recipe "$repository")" \
  VERIFY_ATTESTED="$repository_attested" "$check_script" package 2>&1)
status=$?
set -e
check "the real tree passes the package mode, with every row held" "$(is "$status" 0)"
check "says so" "$(contains "$out" "holds .* row(s), .* of them in the package")"
check "and compared its built row" \
  "$(contains "$out" '1 built row(s) at the build recipe this tree holds')"
check "and verified it against the main publisher" \
  "$(contains "$out" '1 built row(s) verified against the main publisher')"
check "asking gh once, as rule 12 asks it" \
  "$(is "$(cat "$verify_calls")" "$(main_publisher_call "$built_digest")")"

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
    BROWSER_CANDIDATE=browser-candidate:fixture BUILD_STATUS=0 PROBE_STATUS=0 "$@" 2>&1)
  status=$?
  set -e
}
state="$work/candidate-success"
run_candidate "$state" TEST_TMPDIR="$root" \
  bash "$root/.github/scripts/browser-image.sh" --file .github/docker/browser.Dockerfile
check "the candidate build and probe succeed" "$(is "$status" 0)"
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
