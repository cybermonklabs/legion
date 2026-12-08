#!/usr/bin/env bash
# Tests for `mirror-ci-images.sh`: it copies the rows in its part that the package does not hold,
# it copies no row the package already holds, it asks for the row's digest and never an upstream
# tag, a run whose package holds every row reads nothing outside that package, it refuses a
# library/golang row — held or being copied — whose image carries another Go than the row's tag
# names, it reads which repository a row names as .github/scripts/ci_images.py does, it copies
# nothing and reads no registry for a row this repository builds rather than copies, it fails
# naming the row when a copy lands at another digest, it splits rows across three parts covering
# every row once and refuses a part outside 1..3 or empty by name, and it bounds the initial
# unretried `crane digest` with `timeout 60` so a hanging registry reads as not held and goes to
# the retried copy.
# NO CASE REACHES THE NETWORK. Every case puts a stand-in `crane` first on PATH, which reads and
# writes a stand-in registry under $CRANE_STATE: `tags` is one `<reference>\t<digest>` line per
# tag `crane digest` can read, `upstreams` is one `<reference>\t<digest>` line per reference a
# copy can read, `configs` is one `<reference>\t<GOLANG_VERSION>` line per reference
# `crane config` can read, `package` is one digest per line, `copied` is one reference per line
# the stand-in copied, and `references` is every reference the stand-in was asked for, in the
# order it was asked, which is what a case reads to say where a run went. The cases before the
# last build a miniature repository under a temporary directory and symlink the real script, and
# the reference grammar it reads a row with (ci_images.py), into it, so the script under test is
# the file CI runs: it resolves its root from its own path (`cd "$(dirname "$0")/../.."`), which
# the symlink puts at the fixture root.
#
# The last case is the ordering ci.yaml's ci-images job keeps: the package mode of
# check-ci-images.sh reads which rows the package holds, so the copy for this change must run
# before it. It runs both scripts over the repository's own .github/ci-images.yaml, against a
# stand-in package that holds every row but one, and drives the gate through its documented
# CI_IMAGES_MANIFEST_HEAD seam.
#
# Run from anywhere: .github/scripts/mirror-ci-images.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
# Every fixture is built inside `root=$(fixture …)`, and bash does not carry errexit into a
# command substitution on its own: without this, a tree that failed to build is used anyway and
# the case reports on whatever is there.
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
mirror_script="$script_dir/mirror-ci-images.sh"
gate_script="$script_dir/check-ci-images.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The digests the fixtures use. Made up: nothing is pulled, and what each case reads is the row
# they match.
NATS=sha256:0a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f60710a1b2c3d4e5f6071
BUN=sha256:1b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f6071821b2c3d4e5f607182
GOLANG=sha256:3d4e5f60718293a43d4e5f60718293a43d4e5f60718293a43d4e5f60718293a4
OTHER=sha256:9f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a30219f8e7d6c5b4a3021
BROWSER=sha256:60718293a4b5c6d760718293a4b5c6d760718293a4b5c6d760718293a4b5c6d7
REGISTRY=ghcr.io/cybermonklabs/legion/ci

# The stand-in crane: `digest` prints what the registry's tag points at, and exits 1 where it
# points at nothing, as crane does for a tag the registry does not hold. `copy` reads the
# upstream's digest and writes it under the tag, so a copy lands where `upstreams` says.
# `config` prints an image config of the shape library/golang's own build writes, carrying the
# Go version `configs` gives that reference. Every reference it is asked for, whichever
# subcommand asks, it appends to `references`: that file is what a case reads to say which
# registries a run went to, and a real crane would reach the network for each line of it.
mkdir -p "$work/bin"
cat > "$work/bin/crane" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
state=${CRANE_STATE:?CRANE_STATE names the stand-in registry}
# planned <subcommand> <reference>: where `plan-<subcommand>` holds a `<reference>\t<step>...`
# line, the n-th ask of that reference takes the n-th step, the last again after them: `serve`
# answers as below, and a file is a tool's captured standard error, printed with exit 1. Each ask
# is counted in `asked-<subcommand>`.
planned() {
  local steps n
  [ -f "$state/plan-$1" ] || return 0
  steps=$(awk -F'\t' -v reference="$2" '$1 == reference { print $2 }' "$state/plan-$1")
  [ -n "$steps" ] || return 0
  printf '%s\n' "$2" >> "$state/asked-$1"
  n=$(grep -cxF -- "$2" "$state/asked-$1")
  read -r -a steps <<<"$steps"
  [ "$n" -le "${#steps[@]}" ] || n=${#steps[@]}
  [ "${steps[n - 1]}" != serve ] || return 0
  cat "${steps[n - 1]}" >&2
  exit 1
}
case "${1:-}" in
  digest)
    printf '%s\n' "$2" >> "$state/references"
    planned digest "$2"
    if [ -f "$state/hang-digest" ] && grep -qxF -- "$2" "$state/hang-digest"; then
      rm -f -- "$state/hang-digest"
      sleep 2
    fi
    awk -F'\t' -v reference="$2" '$1 == reference { digest = $2 } END { if (digest == "") exit 1; print digest }' \
      "$state/tags"
    ;;
  copy)
    printf '%s\n%s\n' "$2" "$3" >> "$state/references"
    planned copy "$2"
    digest=$(awk -F'\t' -v upstream="$2" '$1 == upstream { print $2 }' "$state/upstreams")
    if [ -z "$digest" ]; then
      echo "crane: $2 is in no upstream of this test" >&2
      exit 1
    fi
    printf '%s\t%s\n' "$3" "$digest" >> "$state/tags"
    printf '%s\n' "$digest" >> "$state/package"
    printf '%s\n' "$2" >> "$state/copied"
    ;;
  config)
    # `crane config --platform <platform> <reference>`, the call the script makes. The platform
    # is read here so that a call without it fails this stand-in rather than passing unseen.
    shift
    if [ "${1:-}" != "--platform" ]; then
      echo "crane: this test's stand-in reads config with --platform, not ${1:-nothing}" >&2
      exit 1
    fi
    shift 2
    # The reference comes last, after the platform the branch above read off the front.
    printf '%s\n' "${1:-}" >> "$state/references"
    version=$(awk -F'\t' -v reference="${1:-}" '$1 == reference { print $2 }' "$state/configs")
    if [ -z "$version" ]; then
      echo "crane: ${1:-} is in no config of this test" >&2
      exit 1
    fi
    printf '{"architecture":"amd64","os":"linux","config":{"Env":["PATH=/usr/local/go/bin:/usr/local/bin:/bin","GOLANG_VERSION=%s","GOTOOLCHAIN=local","GOPATH=/go"]}}\n' \
      "$version"
    ;;
  *)
    echo "crane: this test's stand-in reads digest, copy and config, not ${1:-nothing}" >&2
    exit 1
    ;;
esac
SH
chmod +x "$work/bin/crane"

# A stand-in `timeout` placed first on PATH only for the hanging-digest case: it records each
# invocation's duration and command so the case proves `timeout 60 crane digest` was called, and
# shortens a 60 s bound to 1 s so a hanging stand-in crane does not make the test wait a minute.
real_timeout=$(command -v timeout)
mkdir -p "$work/timeout-bin"
cat > "$work/timeout-bin/timeout" <<SH
#!/usr/bin/env bash
set -euo pipefail
if [ "\${1:-}" = --help ]; then exec "$real_timeout" "\$@"; fi
prefix=()
while :; do
  case \${1:-} in
    --verbose) prefix+=("\$1"); shift ;;
    -k) prefix+=("\$1" "\$2"); shift 2 ;;
    *) break ;;
  esac
done
bound=\$1
shift
command=("\$@")
if [ "\${1:-} \${5:-}" = "bash retry-fetch" ]; then command=("\${@:10}"); fi
printf '%s %s %s\n' "\$bound" "\${command[0]:-}" "\${command[1]:-}" >> "\${CRANE_STATE:?}/timeouts"
if [ "\$bound" = "60" ]; then bound=1; fi
exec "$real_timeout" "\${prefix[@]}" "\$bound" "\$@"
SH
chmod +x "$work/timeout-bin/timeout"

# The stand-in for check-ci-images.sh's package reads: 200 for a digest the stand-in package
# holds, 404 for one it does not, and after a 200 the legion.browser-image.source-sha256 label
# `labels` pairs with that digest. The label is not decoration: the gate's rule 10 reads it
# back out of a `built` row's image, and refuses a built row this stand-in answered a status
# alone for, since a status alone answers for the manifest and not for the label.
head_script="$work/head.sh"
cat > "$head_script" <<'SH'
#!/usr/bin/env bash
if ! grep -qxF -- "$1" "${CRANE_STATE:?}/package"; then
  echo 404
  exit 0
fi
label=$(awk -F'\t' -v digest="$1" '$1 == digest { print $2 }' "$CRANE_STATE/labels")
echo "200${label:+ $label}"
SH
chmod +x "$head_script"

# fixture <name>: a tree of two rows, with a stand-in registry that holds the first row's tag and
# not the second's, and that reads each row's digest reference. Echoes the fixture root. Each
# case names its own tree: two cases sharing a name would share a tree, so a repeated name is
# refused here rather than surfacing as the `ln -s` below failing.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/state"
  ln -s "$mirror_script" "$root/.github/scripts/mirror-ci-images.sh"
  ln -s "$script_dir/ci_images.py" "$root/.github/scripts/ci_images.py"
  # The script sources the retry helper from the tree it runs in, and the helper the stop-commands
  # library beside it, so the fixture holds both.
  ln -s "$script_dir/ci-retry.sh" "$root/.github/scripts/ci-retry.sh"
  ln -s "$script_dir/ci-log-guard.sh" "$root/.github/scripts/ci-log-guard.sh"
  cat > "$root/.github/ci-images.yaml" <<YAML
registry: $REGISTRY

images:
  - upstream: docker.io/library/nats:2.10
    tag: nats-2.10-0a1b2c3d
    digest: $NATS
  - upstream: docker.io/oven/bun:1.3.14
    tag: bun-1.3.14-1b2c3d4e
    digest: $BUN
YAML
  printf '%s\t%s\n' "docker.io/library/nats:2.10@$NATS" "$NATS" > "$root/state/upstreams"
  printf '%s\t%s\n' "docker.io/oven/bun:1.3.14@$BUN" "$BUN" >> "$root/state/upstreams"
  printf '%s\t%s\n' "$REGISTRY:nats-2.10-0a1b2c3d" "$NATS" > "$root/state/tags"
  printf '%s\n' "$NATS" > "$root/state/package"
  : > "$root/state/configs"
  : > "$root/state/copied"
  : > "$root/state/references"
  echo "$root"
}

# golang_row <root> <version>: appends a library/golang row to that tree, which the package does
# not hold, with a stand-in registry that reads its digest reference and answers `crane config`
# with an image carrying Go <version>. The row's own upstream tag names 1.27.1, so any other
# <version> is an image whose bytes are another Go than its label claims. The config answers
# alike at the upstream and in the package: `crane copy` keeps the manifest digest, so one
# digest is one set of bytes wherever a run reads it, and a case that holds the row reads the
# second line.
golang_row() {
  local root=$1 version=$2
  cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/library/golang:1.27.1-alpine
    tag: golang-1.27.1-alpine-3d4e5f60
    digest: $GOLANG
YAML
  printf '%s\t%s\n' "docker.io/library/golang:1.27.1-alpine@$GOLANG" "$GOLANG" \
    >> "$root/state/upstreams"
  printf '%s\t%s\n' "docker.io/library/golang:1.27.1-alpine@$GOLANG" "$version" \
    >> "$root/state/configs"
  printf '%s\t%s\n' "$REGISTRY@$GOLANG" "$version" >> "$root/state/configs"
}

# browser_row <root>: appends the row this repository builds rather than copies, the image
# .github/workflows/ci-image-build.yaml pushes. The stand-in registry is given no tag and no
# upstream for it: a run that read either would be a run that reached a registry for a row
# nothing copies.
browser_row() {
  cat >> "$1/.github/ci-images.yaml" <<YAML
  - built: .github/docker/browser.Dockerfile
    tag: browser-60718293
    digest: $BROWSER
YAML
}

# run_mirror <root> [part…]: runs the script under test against that tree with the given
# arguments, with the stand-in crane first on PATH, setting `out` to its combined output and
# `status` to its exit code. Not a subshell, so both survive the call.
run_mirror() {
  local root=$1
  shift
  set +e
  out=$(PATH="$work/bin:$PATH" CRANE_STATE="$root/state" \
    "$root/.github/scripts/mirror-ci-images.sh" "$@" 2>&1)
  status=$?
  set -e
}

echo "case: a row the package does not hold"
root=$(fixture copies-the-missing-row)
run_mirror "$root" 1
check "part 1 exits 0" "$(is "$status" 0)"
check "counts the row it held" \
  "$(contains "$out" '^part 1: 1 row(s) already in the package, 0 copied, 0 built by this repository$')"
run_mirror "$root" 2
check "part 2 exits 0" "$(is "$status" 0)"
check "names the copy" "$(contains "$out" "copy   docker.io/oven/bun:1.3.14@$BUN -> $REGISTRY:bun-1.3.14-1b2c3d4e")"
check "and the digest it landed at" "$(contains "$out" "copied $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"
check "counts the row it copied" \
  "$(contains "$out" '^part 2: 0 row(s) already in the package, 1 copied, 0 built by this repository$')"
check "copied that row alone" "$(is "$(cat "$root/state/copied")" "docker.io/oven/bun:1.3.14@$BUN")"
check "and the package now holds its digest" "$(contains "$(cat "$root/state/package")" "$BUN")"
# An upstream tag floats, so a reference without a digest names other bytes on another day.
check "asked crane for no upstream tag" \
  "$(is "$(contains "$(cat "$root/state/references")" '^docker\.io/[a-z/]*:[^@]*$')" false)"

echo "case: a row the package already holds"
root=$(fixture copies-no-held-row)
printf '%s\t%s\n' "$REGISTRY:bun-1.3.14-1b2c3d4e" "$BUN" >> "$root/state/tags"
printf '%s\n' "$BUN" >> "$root/state/package"
run_mirror "$root" 1
check "part 1 exits 0" "$(is "$status" 0)"
run_mirror "$root" 2
check "part 2 exits 0" "$(is "$status" 0)"
check "holds the second row" "$(contains "$out" "held   $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"
check "copies nothing" "$(is "$(cat "$root/state/copied")" "")"
check "and says so" \
  "$(contains "$out" '^part 2: 1 row(s) already in the package, 0 copied, 0 built by this repository$')"

echo "case: a row this repository builds, beside the rows it copies"
# A built row names the Dockerfile .github/workflows/ci-image-build.yaml builds the image from,
# and that workflow pushes it: this script copies nothing for it and asks no registry about it.
# The rows beside it are copied as they always were, and each part's summary accounts for its rows.
root=$(fixture builds-one-row)
browser_row "$root"
run_mirror "$root" 1
check "part 1 exits 0" "$(is "$status" 0)"
check "part 1 counts its held row" \
  "$(contains "$out" '^part 1: 1 row(s) already in the package, 0 copied, 0 built by this repository$')"
run_mirror "$root" 2
check "part 2 exits 0" "$(is "$status" 0)"
check "copies the row the package lacks" \
  "$(contains "$out" "copied $REGISTRY:bun-1.3.14-1b2c3d4e $BUN")"
run_mirror "$root" 3
check "part 3 exits 0" "$(is "$status" 0)"
check "names the row it builds and the Dockerfile that builds it" \
  "$(contains "$out" "^built  $REGISTRY:browser-60718293 $BROWSER (\.github/docker/browser\.Dockerfile)$")"
check "copies the built row nowhere" \
  "$(is "$(cat "$root/state/copied")" "docker.io/oven/bun:1.3.14@$BUN")"
check "counts its built row" \
  "$(contains "$out" '^part 3: 0 row(s) already in the package, 0 copied, 1 built by this repository$')"
check "and asks crane about it nowhere" \
  "$(is "$(contains "$(cat "$root/state/references")" 'browser')" false)"

echo "case: a run whose package holds every row"
# The common run: the package holds each row, and nothing is copied. Every read it makes is a
# read of the package this repository publishes, the Go check included, which reads the row's
# digest there. A read of Docker Hub in this run would be a third-party fetch in a CI job on a
# run that copies nothing, which is what this package exists to end (sjawhar/legion#2512).
root=$(fixture holds-every-row)
golang_row "$root" 1.27.1
printf '%s\t%s\n' "$REGISTRY:bun-1.3.14-1b2c3d4e" "$BUN" >> "$root/state/tags"
printf '%s\t%s\n' "$REGISTRY:golang-1.27.1-alpine-3d4e5f60" "$GOLANG" >> "$root/state/tags"
printf '%s\n%s\n' "$BUN" "$GOLANG" >> "$root/state/package"
for part in 1 2 3; do
  run_mirror "$root" "$part"
  check "part $part exits 0" "$(is "$status" 0)"
  check "part $part holds its row" \
    "$(contains "$out" "^part $part: 1 row(s) already in the package, 0 copied, 0 built by this repository$")"
done
check "reads the Go of the package's own copy" \
  "$(contains "$out" "go     $REGISTRY@$GOLANG carries Go 1.27.1, the version its upstream tag names")"
check "copies nothing" "$(is "$(cat "$root/state/copied")" "")"
check "asks crane for no docker.io reference" \
  "$(is "$(contains "$(cat "$root/state/references")" '^docker\.io/')" false)"
check "and for no reference outside the package at all" \
  "$(is "$(grep -v "^${REGISTRY}[:@]" "$root/state/references" || true)" "")"

echo "case: a held library/golang row whose image carries another Go than its tag names"
# The row is labelled 1.27.1-alpine and its digest holds a Go 1.26.3 image. Every other gate
# reads that label and never the bytes. library/golang writes its own version into the image
# config, so this run reads it, and the package holds this row already: the read is of the
# package's own copy at the row's digest, which `crane copy` kept, so it is the same bytes the
# upstream holds under that digest.
root=$(fixture golang-config-disagrees)
golang_row "$root" 1.26.3
printf '%s\t%s\n' "$REGISTRY:golang-1.27.1-alpine-3d4e5f60" "$GOLANG" >> "$root/state/tags"
printf '%s\n' "$GOLANG" >> "$root/state/package"
run_mirror "$root" 3
check "fails" "$(is "$status" 1)"
check "names the reference it read and both versions" \
  "$(contains "$out" "$REGISTRY@$GOLANG carries Go 1.26.3, and this row's upstream tag names Go 1.27.1")"
check "says the label and the bytes disagree" "$(contains "$out" "The row's label and its bytes disagree")"
check "says which copy of those bytes it read" \
  "$(contains "$out" "That read named $REGISTRY@$GOLANG, which holds this row's digest")"
check "names the row's whole upstream tag in the remedy" \
  "$(contains "$out" "Write the digest docker.io/library/golang:1.27.1-alpine names now")"
check "read the package for it, and not Docker Hub" \
  "$(is "$(contains "$(cat "$root/state/references")" '^docker\.io/library/golang')" false)"
check "and copies no golang row" \
  "$(is "$(contains "$(cat "$root/state/copied")" "golang")" false)"

echo "case: a library/golang row being copied whose image carries another Go than its tag names"
# The package does not hold this row, so the check reads the upstream the copy below would read,
# and reads it first: bytes whose label is wrong never land in the package.
root=$(fixture golang-copy-disagrees)
golang_row "$root" 1.26.3
run_mirror "$root" 3
check "fails" "$(is "$status" 1)"
check "names the reference it read and both versions" \
  "$(contains "$out" "docker.io/library/golang:1.27.1-alpine@$GOLANG carries Go 1.26.3, and this row's upstream tag names Go 1.27.1")"
check "names the row's whole upstream tag in the remedy" \
  "$(contains "$out" "Write the digest docker.io/library/golang:1.27.1-alpine names now")"
check "and copies no golang row" \
  "$(is "$(contains "$(cat "$root/state/copied")" "golang")" false)"

echo "case: a library/golang row whose image carries the Go its tag names"
root=$(fixture golang-config-agrees)
golang_row "$root" 1.27.1
run_mirror "$root" 3
check "exits 0" "$(is "$status" 0)"
check "names the Go the row's bytes carry" \
  "$(contains "$out" "go     docker.io/library/golang:1.27.1-alpine@$GOLANG carries Go 1.27.1, the version its upstream tag names")"
check "and copies the row" "$(contains "$out" "copied $REGISTRY:golang-1.27.1-alpine-3d4e5f60 $GOLANG")"

echo "case: a library/golang row whose upstream names a host with a port"
root=$(fixture golang-host-with-port)
cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: registry.example.com:5000/library/golang:1.27.1-alpine
    tag: golang-1.27.1-alpine-3d4e5f60
    digest: $GOLANG
YAML
printf '%s\t%s\n' "registry.example.com:5000/library/golang:1.27.1-alpine@$GOLANG" "$GOLANG" \
  >> "$root/state/upstreams"
printf '%s\t%s\n' "registry.example.com:5000/library/golang:1.27.1-alpine@$GOLANG" "1.26.3" \
  >> "$root/state/configs"
run_mirror "$root" 3
check "fails" "$(is "$status" 1)"
check "names the reference it read and both versions" \
  "$(contains "$out" "registry.example.com:5000/library/golang:1.27.1-alpine@$GOLANG carries Go 1.26.3, and this row's upstream tag names Go 1.27.1")"
check "and copies no golang row" \
  "$(is "$(contains "$(cat "$root/state/copied")" "golang")" false)"

echo "case: a copy that lands at another digest"
root=$(fixture copy-lands-elsewhere)
printf '%s\t%s\n' "docker.io/oven/bun:1.3.14@$BUN" "$OTHER" > "$root/state/upstreams"
run_mirror "$root" 2
check "fails" "$(is "$status" 1)"
check "names the row and both digests" \
  "$(contains "$out" "$REGISTRY:bun-1.3.14-1b2c3d4e landed at $OTHER, and the row says $BUN")"
check "names the reference it copied" "$(contains "$out" "This copy read docker.io/oven/bun:1.3.14@$BUN")"
check "and says what to do" "$(contains "$out" 're-run the ci-images job')"

# AN ANSWER NO RETRY CHANGES (dispatch://INFRA-1545, R1). The copy reads its upstream under
# retry_fetch's default pattern, so crane's MANIFEST_UNKNOWN there is one attempt, and a 502 that
# lasts is five and fails. The read-back after the copy follows the run's own write, so it tries
# not found again (cybermonklabs/legion#7157's R1) and stops at once on crane's DENIED. The
# answers are crane's own, captured in .github/scripts/testdata/permanent-answers/; `sleep` is a
# stand-in that returns at once, so the ladder's waits cost nothing.
answers="$script_dir/testdata/permanent-answers"
mkdir -p "$work/sleep-bin"
printf '#!/bin/sh\nexit 0\n' > "$work/sleep-bin/sleep"
chmod +x "$work/sleep-bin/sleep"
run_mirror_slept() {
  local root=$1
  shift
  set +e
  out=$(PATH="$work/bin:$work/sleep-bin:$PATH" CRANE_STATE="$root/state" \
    "$root/.github/scripts/mirror-ci-images.sh" "$@" 2>&1)
  status=$?
  set -e
}
bun_source="docker.io/oven/bun:1.3.14@$BUN"
bun_tag="$REGISTRY:bun-1.3.14-1b2c3d4e"
asked() { grep -cxF -- "$2" "$1" 2> /dev/null || true; }

echo "case: a copy whose upstream answers manifest unknown is one attempt"
root=$(fixture copy-manifest-unknown)
printf '%s\t%s\n' "$bun_source" "$answers/crane-manifest-unknown.permanent.stderr" > "$root/state/plan-copy"
run_mirror_slept "$root" 2
check "fails" "$(is "$status" 1)"
check "after one copy" "$(is "$(asked "$root/state/asked-copy" "$bun_source")" 1)"
check "naming crane's answer" "$(contains "$out" 'with an answer no retry changes (exit 1): Error: .*MANIFEST_UNKNOWN: manifest unknown$')"

echo "case: a copy whose upstream answers 502 every time is five attempts, and fails"
root=$(fixture copy-502)
printf '%s\t%s\n' "$bun_source" "$answers/crane-manifest-502.transient.stderr" > "$root/state/plan-copy"
run_mirror_slept "$root" 2
check "fails" "$(is "$status" 1)"
check "after five copies" "$(is "$(asked "$root/state/asked-copy" "$bun_source")" 5)"
check "with the ladder's ::error:: of exhaustion" "$(contains "$out" "^::error::the copy of $bun_source failed to download after 5 attempts (last exit 1)\$")"

echo "case: a read-back after the copy that answers manifest unknown is tried again"
root=$(fixture readback-unknown)
# The first ask is the unretried read that finds the tag missing, the next two the read-back's.
printf '%s\t%s %s serve\n' "$bun_tag" "$answers/crane-digest-unknown.permanent.stderr" \
  "$answers/crane-digest-unknown.permanent.stderr" > "$root/state/plan-digest"
run_mirror_slept "$root" 2
check "exits 0" "$(is "$status" 0)"
check "after three reads of the tag, the read-back's second passing" "$(is "$(asked "$root/state/asked-digest" "$bun_tag")" 3)"
check "and the copy landed" "$(contains "$out" "copied $bun_tag $BUN")"

echo "case: a read-back after the copy that answers denied is one attempt"
root=$(fixture readback-denied)
printf '%s\t%s %s\n' "$bun_tag" "$answers/crane-digest-unknown.permanent.stderr" \
  "$answers/crane-manifest-badlogin.permanent.stderr" > "$root/state/plan-digest"
run_mirror_slept "$root" 2
check "fails" "$(is "$status" 1)"
check "after two reads of the tag, the read-back's first its last" "$(is "$(asked "$root/state/asked-digest" "$bun_tag")" 2)"
check "naming crane's denial" "$(contains "$out" 'with an answer no retry changes (exit 1): Error: .*DENIED: denied$')"

echo "case: a part outside the range or empty is refused by name"
root=$(fixture bad-parts)
for bad in 0 4 abc; do
  run_mirror "$root" "$bad"
  check "part '$bad' fails" "$(is "$status" 1)"
  check "part '$bad' names the part and range" \
    "$(contains "$out" "^::error file=.github/ci-images.yaml::mirror-ci-images takes a part in 1\.\.3, and this call asked for '$bad'\$")"
done
# A 2-row manifest splits ceil(2/3) = 1 per part, so part 3 has no rows and is refused by name.
run_mirror "$root" 3
check "empty part 3 fails" "$(is "$status" 1)"
check "names part 3 and the range" \
  "$(contains "$out" "^::error file=.github/ci-images.yaml::part '3' of 1\.\.3 has no rows to copy")"
run_mirror "$root"
check "missing part fails" "$(is "$status" 1)"
check "says it takes one argument" \
  "$(contains "$out" "this call gave 0, so it reads nothing and copies nothing")"
check "none of those calls asked crane anything" "$(is "$(cat "$root/state/references")" "")"

echo "case: splitting an eight-row manifest across three parts covers every row once"
# 7 upstream rows and 1 built row (8 rows total): ceil(8 / 3) = 3, so part 1 takes 3 rows,
# part 2 takes 3 rows, and part 3 takes 1 upstream row and 1 built row.
root=$(fixture three-parts-split)
cat > "$root/.github/ci-images.yaml" <<YAML
registry: $REGISTRY

images:
YAML
: > "$root/state/upstreams"
: > "$root/state/tags"
: > "$root/state/package"
: > "$root/state/copied"
: > "$root/state/references"
expected_copied=""
for idx in 1 2 3 4 5 6 7; do
  digest=$(printf 'sha256:%064x' "$idx")
  short="${digest#sha256:}"
  short="${short:0:8}"
  cat >> "$root/.github/ci-images.yaml" <<YAML
  - upstream: docker.io/example/img$idx:1.0
    tag: img$idx-1.0-$short
    digest: $digest
YAML
  printf '%s\t%s\n' "docker.io/example/img$idx:1.0@$digest" "$digest" >> "$root/state/upstreams"
  expected_copied+="${expected_copied:+$'\n'}docker.io/example/img$idx:1.0@$digest"
done
browser_row "$root"

run_mirror "$root" 1
check "part 1 exits 0" "$(is "$status" 0)"
check "part 1 copies its three rows" \
  "$(contains "$out" '^part 1: 0 row(s) already in the package, 3 copied, 0 built by this repository$')"
check "part 1 copied img1..img3 alone" \
  "$(is "$(wc -l < "$root/state/copied" | tr -d ' ')" 3)"

run_mirror "$root" 2
check "part 2 exits 0" "$(is "$status" 0)"
check "part 2 copies its three rows" \
  "$(contains "$out" '^part 2: 0 row(s) already in the package, 3 copied, 0 built by this repository$')"
check "parts 1 and 2 together copied six rows" \
  "$(is "$(wc -l < "$root/state/copied" | tr -d ' ')" 6)"

run_mirror "$root" 3
check "part 3 exits 0" "$(is "$status" 0)"
check "part 3 copies its one upstream row and accounts for its built row" \
  "$(contains "$out" '^part 3: 0 row(s) already in the package, 1 copied, 1 built by this repository$')"
check "the three parts together copied every upstream row once in manifest order" \
  "$(is "$(cat "$root/state/copied")" "$expected_copied")"
check "and asked crane about the built row nowhere" \
  "$(is "$(contains "$(cat "$root/state/references")" 'browser')" false)"

echo "case: a hanging crane digest is bounded by timeout 60 and falls through to the retried copy"
# The package already holds nats, and the stand-in crane sleeps 2 s on its first digest before
# printing it. Under the stand-in timeout (which records the 60 s bound and cuts it to 1 s), the
# unretried digest times out, so the row reads as not held and goes to the retried copy. Without
# `timeout 60`, crane finishes its sleep, prints the held digest, and skips the copy.
root=$(fixture hanging-digest)
: > "$root/state/timeouts"
printf '%s\n' "$REGISTRY:nats-2.10-0a1b2c3d" > "$root/state/hang-digest"
set +e
out=$(PATH="$work/timeout-bin:$work/bin:$PATH" CRANE_STATE="$root/state" \
  "$root/.github/scripts/mirror-ci-images.sh" 1 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "ran crane digest under timeout 60" \
  "$(contains "$(cat "$root/state/timeouts")" '^60 crane digest$')"
check "read the stalled row as not held and copied it" \
  "$(is "$(cat "$root/state/copied")" "docker.io/library/nats:2.10@$NATS")"
check "and counted it as copied" \
  "$(contains "$out" '^part 1: 0 row(s) already in the package, 1 copied, 0 built by this repository$')"

echo "case: the gate's rule 9 before the copy, and after it"
# ci.yaml's ci-images job runs this script and then the gate's package mode, in that order,
# because that mode reads which rows the package holds. Here the stand-in package holds every
# row of .github/ci-images.yaml but the last one this script copies.
state="$work/ordering"
mkdir -p "$state"
: > "$state/copied"
: > "$state/references"
held_back=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$repository/.github/scripts" \
  python3 - "$repository" "$state" <<'PY'
import os
import sys

import yaml

from ci_images import BUILT_WORKFLOW, recipe_sha256

repository, state = sys.argv[1], sys.argv[2]
document = yaml.safe_load(open(f"{repository}/.github/ci-images.yaml"))
registry, rows = document["registry"], document["images"]
# The rows this script copies. A row carrying `built:` names a Dockerfile and no upstream:
# nothing copies it, and the stand-in package holds it from the start, as the real package
# holds it from the push that built it.
copied = [row for row in rows if "built" not in row]
held_back = copied[-1]
with open(f"{state}/upstreams", "w") as upstreams, open(f"{state}/configs", "w") as configs:
    for row in copied:
        # The reference the script reads for this row: its upstream without the digest it may
        # carry, at the row's digest. The copy asks for that string, and the Go check reads the
        # config of that same string.
        source = f"{row['upstream'].partition('@')[0]}@{row['digest']}"
        upstreams.write(f"{source}\t{row['digest']}\n")
        if "/golang:" in row["upstream"]:
            # The Go the row's upstream tag names, which a library/golang image declares as
            # GOLANG_VERSION. These bytes carry the Go their label claims, so the Go check
            # passes over the repository's own rows. One digest is one set of bytes, so the
            # package's copy answers as the upstream does: a held row is read there.
            carried = row["upstream"].partition("@")[0].rpartition(":")[2]
            go = carried.partition("-")[0]
            configs.write(f"{source}\t{go}\n")
            configs.write(f"{registry}@{row['digest']}\t{go}\n")
with open(f"{state}/tags", "w") as tags, open(f"{state}/package", "w") as package:
    for row in rows:
        if row is held_back:
            continue
        # A built row is in the package and under no tag this script writes.
        if "built" not in row:
            tags.write(f"{registry}:{row['tag']}\t{row['digest']}\n")
        package.write(f"{row['digest']}\n")
# The label the image of a `built` row carries: the sha256 of the build recipe that row's
# Dockerfile belongs to — every file of its context directory and the workflow that builds it
# — which that workflow stamps into the image it pushes and the gate's rule 10 reads back out
# of the published image. The stand-in head prints it after the status for that row's digest,
# because a status alone would answer for the manifest and not for the label, and rule 10
# refuses a built row answered that way. recipe_sha256 reads both paths from the repository
# root, which is where every reader of a row runs, so the hash is taken there, and it is the
# gate's own function rather than a second copy of the rule.
os.chdir(repository)
with open(f"{state}/labels", "w") as labels:
    for row in rows:
        if "built" in row:
            recipe = recipe_sha256(row["built"], BUILT_WORKFLOW)
            labels.write(f"{row['digest']}\t{recipe}\n")
print(held_back["tag"])
PY
)

set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" CRANE_STATE="$state" "$gate_script" package 2>&1)
status=$?
set -e
check "the gate fails before the copy" "$(is "$status" 1)"
check "naming the row the package lacks" "$(contains "$out" "($held_back, the copy of")"
check "and the status it answered" "$(contains "$out" 'is not in the package: a manifest HEAD answered 404')"

copied_out=""
for part in 1 2 3; do
  set +e
  out=$(PATH="$work/bin:$PATH" CRANE_STATE="$state" "$mirror_script" "$part" 2>&1)
  status=$?
  set -e
  check "the copy part $part runs" "$(is "$status" 0)"
  copied_out+="$out"$'\n'
done
check "and copies that one row" "$(contains "$copied_out" "copied $REGISTRY:$held_back ")"
set +e
out=$(CI_IMAGES_MANIFEST_HEAD="$head_script" CRANE_STATE="$state" "$gate_script" package 2>&1)
status=$?
set -e
check "the gate passes after the copy" "$(is "$status" 0)"
check "with every row in the package" "$(contains "$out" "holds .* row(s), .* of them in the package")"

summary "mirror-ci-images.sh"
