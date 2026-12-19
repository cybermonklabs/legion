#!/usr/bin/env bash
# Drives the worker image's status commands (packages/daemon/image/status) as Bazel runs a status
# command: from the root of a scratch checkout of this test's own that holds copies of them, and of
# the scripts they run, at their repository paths.
#   status-ci.sh, in a tree that is no git checkout, prints the image's five keys with CI's values
#   (40 zeros; v1: and the contract entries' ids in id order, its test rows and a name of no entry's
#   form left out; two empty plugin versions; the label ci), then BUILD_HOST ci and BUILD_USER ci,
#   the same run from another directory and run under another host name and user; v1: alone in a
#   tree of no entry; and in a tree with no packages/daemon/internal/api it fails and prints no key.
#   status-ci-ordered.sh, in a clone whose main added an entry before an entry of an earlier id,
#   prints bazel/go/contract-order-status.sh's lines (the merge order) and then the five image
#   lines (the id order), each line once; outside a git checkout, where contract-order-status.sh
#   fails, it fails and prints no key.
#   status-release.sh, in that clone, prints bazel/image/status-release.sh's STABLE_LEGION_COMMIT
#   line first, then STABLE_IMAGE_REVISION equal to it, the merge order, the plugin versions and the
#   version label from the environment, the versions empty where unset; with IMAGE_VERSION_LABEL
#   unset or empty it fails naming it and prints no key.
set -euo pipefail
shopt -s inherit_errexit

readonly status_dir=packages/daemon/image/status
readonly sources=("$status_dir/status-ci.sh" "$status_dir/status-ci-ordered.sh" "$status_dir/status-release.sh"
  bazel/go/contract-order-status.sh bazel/image/status-release.sh scripts/daemon-contract-order.sh)
readonly here=$PWD
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/status.XXXXXX")
readonly work
trap 'rm -rf -- "$work"' EXIT
failures=0

# git reads no configuration of the machine or the user while this test builds its fixtures and
# while the scripts run, and looks for no repository above the scratch directory.
readonly git_env=(GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null "GIT_CEILING_DIRECTORIES=$work")
export "${git_env[@]}"
export GIT_AUTHOR_NAME='Status test' GIT_AUTHOR_EMAIL=status-test@example.invalid
export GIT_COMMITTER_NAME='Status test' GIT_COMMITTER_EMAIL=status-test@example.invalid

readonly api=packages/daemon/internal/api
readonly A=20261101000000 B=20261102000000 C=20261103000000
readonly zeros=0000000000000000000000000000000000000000

# scripts <root>: copies of the status commands and the scripts they run, at their paths in root.
scripts() {
  local path
  for path in "${sources[@]}"; do
    mkdir -p "$1/$(dirname "$path")"
    cp "$here/$path" "$1/$path"
  done
}

# entries <root> <name>...: a file of each name in root's packages/daemon/internal/api.
entries() {
  local root=$1 name
  shift
  mkdir -p "$root/$api"
  for name in "$@"; do
    printf 'package api\n' > "$root/$api/$name"
  done
}

# run <directory> <script> [<name>=<value>...]: the script from <directory>, with no environment but
# PATH, TMPDIR, git's isolation and the given variables.
run() {
  local directory=$1 script=$2
  shift 2
  status=0
  out=$(cd "$directory" && env -i PATH="$PATH" TMPDIR="$work" "${git_env[@]}" "$@" bash "$script" 2> "$work/stderr") ||
    status=$?
  err=$(cat "$work/stderr")
}

pass() { echo "ok: $1"; }
fail() {
  echo "FAIL: $1: exit $status; stdout:"
  printf '%s\n' "$out" | sed 's/^/  | /'
  echo "  stderr: $err"
  failures=$((failures + 1))
}

# expect <name> <line>...: the run exited 0 and printed exactly these lines.
expect() {
  local name=$1
  shift
  if [[ $status == 0 && $out == "$(printf '%s\n' "$@")" ]]; then pass "$name"; else fail "$name"; fi
}

# refused <name> <text>: the run failed, printed no key and named <text> on stderr.
refused() {
  if [[ $status != 0 && -z $out && $err == *"$2"* ]]; then pass "$1"; else fail "$1"; fi
}

readonly image_ci=("STABLE_IMAGE_REVISION $zeros" "STABLE_IMAGE_CONTRACT_ORDER v1:$A,$B,$C"
  'STABLE_PI_LEGION_VERSION ' 'STABLE_PI_ENVOY_VERSION ' 'STABLE_IMAGE_VERSION_LABEL ci')

tree=$work/tree
scripts "$tree"
entries "$tree" contracts.go "contract_${B}_bravo.go" "contract_${B}_bravo_test.go" "contract_${A}_alpha.go" \
  "contract_${C}_charlie-delta.go" contract_20261101_short.go
run "$tree" "$status_dir/status-ci.sh"
expect "the CI status prints the five image keys with CI's values, the entries in id order, then a fixed host and user" \
  "${image_ci[@]}" 'BUILD_HOST ci' 'BUILD_USER ci'

run / "$tree/$status_dir/status-ci.sh"
expect "the CI status run from another directory prints the same lines" "${image_ci[@]}" 'BUILD_HOST ci' 'BUILD_USER ci'

# Stand-ins that answer as a machine of another name, run by another user, would.
stubs=$work/stubs
mkdir -p "$stubs"
for program in hostname uname whoami id logname; do
  printf '#!/bin/sh\necho someone-elsewhere\n' > "$stubs/$program"
  chmod +x "$stubs/$program"
done
run "$tree" "$status_dir/status-ci.sh" PATH="$stubs:$PATH" HOSTNAME=elsewhere.example.invalid USER=someone-else \
  LOGNAME=someone-else
expect "the CI status run under another host name and user still prints ci for both" \
  "${image_ci[@]}" 'BUILD_HOST ci' 'BUILD_USER ci'

empty=$work/empty
scripts "$empty"
entries "$empty" contracts.go
run "$empty" "$status_dir/status-ci.sh"
expect "the CI status of a tree of no entry prints v1: alone" "STABLE_IMAGE_REVISION $zeros" 'STABLE_IMAGE_CONTRACT_ORDER v1:' \
  'STABLE_PI_LEGION_VERSION ' 'STABLE_PI_ENVOY_VERSION ' 'STABLE_IMAGE_VERSION_LABEL ci' 'BUILD_HOST ci' 'BUILD_USER ci'

bare=$work/bare
scripts "$bare"
run "$bare" "$status_dir/status-ci.sh"
refused "the CI status of a tree with no packages/daemon/internal/api fails and prints no key" "holds no $api"

# A clone whose main adds entry B, then entry A, whose id is earlier: the merge order is B, A, and
# the id order A, B.
origin=$work/origin
git init -q -b main "$origin"
entries "$origin" contracts.go
git -C "$origin" add . && git -C "$origin" commit -q -m 'the package'
entries "$origin" "contract_${B}_bravo.go"
git -C "$origin" add . && git -C "$origin" commit -q -m 'entry B'
entries "$origin" "contract_${A}_alpha.go"
git -C "$origin" add . && git -C "$origin" commit -q -m 'entry A'
clone=$work/clone
git clone -q --no-local "$origin" "$clone"
scripts "$clone"
head=$(git -C "$clone" rev-parse HEAD)

run "$clone" "$status_dir/status-ci-ordered.sh"
expect "the ordered CI status prints contract-order-status.sh's lines, then the five image lines, each line once" \
  "STABLE_DAEMON_CONTRACT_ORDER v1:$B,$A" 'BUILD_HOST ci' 'BUILD_USER ci' "STABLE_IMAGE_REVISION $zeros" \
  "STABLE_IMAGE_CONTRACT_ORDER v1:$A,$B" 'STABLE_PI_LEGION_VERSION ' 'STABLE_PI_ENVOY_VERSION ' 'STABLE_IMAGE_VERSION_LABEL ci'

run "$tree" "$status_dir/status-ci-ordered.sh"
refused "the ordered CI status outside a git checkout, where contract-order-status.sh fails, fails and prints no key" \
  "not in a git checkout"

run "$clone" "$status_dir/status-release.sh" IMAGE_VERSION_LABEL=1.2.3 PI_LEGION_VERSION=0.40.1 PI_ENVOY_VERSION=0.41.2
expect "the release status prints STABLE_LEGION_COMMIT first, the same commit as the image's revision, the merge order and the release's values" \
  "STABLE_LEGION_COMMIT $head" "STABLE_IMAGE_REVISION $head" "STABLE_IMAGE_CONTRACT_ORDER v1:$B,$A" \
  'STABLE_PI_LEGION_VERSION 0.40.1' 'STABLE_PI_ENVOY_VERSION 0.41.2' 'STABLE_IMAGE_VERSION_LABEL 1.2.3'

run "$clone" "$status_dir/status-release.sh" IMAGE_VERSION_LABEL=sha-0123456
expect "the release status of a release that resolved no plugin pair prints both versions empty" \
  "STABLE_LEGION_COMMIT $head" "STABLE_IMAGE_REVISION $head" "STABLE_IMAGE_CONTRACT_ORDER v1:$B,$A" \
  'STABLE_PI_LEGION_VERSION ' 'STABLE_PI_ENVOY_VERSION ' 'STABLE_IMAGE_VERSION_LABEL sha-0123456'

run "$clone" "$status_dir/status-release.sh" PI_LEGION_VERSION=0.40.1 PI_ENVOY_VERSION=0.41.2
refused "the release status with IMAGE_VERSION_LABEL unset fails, naming it, and prints no key" "IMAGE_VERSION_LABEL is unset"

run "$clone" "$status_dir/status-release.sh" IMAGE_VERSION_LABEL=
refused "the release status with IMAGE_VERSION_LABEL empty fails, naming it, and prints no key" "IMAGE_VERSION_LABEL is unset or empty"

[ "$failures" = 0 ] || { echo "status.test.sh: $failures case(s) failed"; exit 1; }
echo "status.test.sh: every case passed"
