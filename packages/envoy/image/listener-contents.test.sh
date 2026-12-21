#!/usr/bin/env bash
# packages/envoy/image/listener-contents.test.sh
#
# The listener image this package builds, loaded into the test's Docker under LISTENER_IMAGE,
# against testdata/listener.listing, the listing image-listing.sh printed once of the image
# packages/envoy/docker/Dockerfile built (an amd64 image, built with a scratch commit stamped).
#
#   1. Its listing against the capture, by listing-compare.sh with listener-differences.txt: every
#      difference fails unless a line names it, each named one printed with its reason. A package
#      that moved to another version of itself (a relock's) is allowed with every file the image's
#      own dpkg database gives it, and so is the bundle cacerts writes from ca-certificates when
#      ca-certificates moved; the revision label's value is stamped input. The web app's files,
#      named one by one (their names hash their content), are held as a whole: as many files and
#      directories as the capture's, at its owners and modes.
#   2. Each of the four programs runs in the image: agent-secrets --version, envoy-dispatch
#      routes, envoy-broker's refusal of an unknown subcommand, and envoy-listener's refusal to
#      start with no machine ID.
#   3. The assertion RUNs of packages/envoy/docker/Dockerfile, each by its line:
#      21-27, the Bun the web app is built with is the one .bun-version pins (the bun tool, which
#      //packages/dispatch:web_dist runs); 167-169, the commit the image names is a full sha or
#      nothing (its revision label). Lines 148-155, notices whose license cannot be determined fail
#      the build, are go_notices' (bazel/image/go-notices.sh, //bazel/image:go_notices_test); here
#      the image's notices are the listing's, byte for byte, as case 1 holds.
#
# It prints a PASS: or FAIL: line per property, a NAMED: line per allowed difference, and then
# `listener-contents.test.sh: passed` or `listener-contents.test.sh: failed (<n> of <m>)`.
#
# Usage: packages/envoy/image/listener-contents.test.sh (LISTENER_IMAGE set; the bun tool on PATH)
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
root="$(cd "$here/../../.." && pwd)"
image=${LISTENER_IMAGE:?the tag the listener image is loaded under}
work="$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/listener-contents.XXXXXX")"
trap 'rm -rf -- "$work"' EXIT

passed=0
failed=0
check() { # <property> <true|false> <what was seen>
  if [ "$2" = true ]; then
    passed=$((passed + 1))
    echo "PASS: $1"
  else
    failed=$((failed + 1))
    echo "FAIL: $1 ($3)"
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
holds() { case $1 in *"$2"*) echo true ;; *) echo false ;; esac; }

# run <name> <docker run argument>...: one container of the image, its output and exit status.
run() {
  local name=$1
  shift
  set +e
  docker run --rm --network none "$@" >"$work/$name.out" 2>"$work/$name.err"
  status=$?
  set -e
  out=$(<"$work/$name.out")
  err=$(<"$work/$name.err")
}

echo "case 1: the image's listing against the Dockerfile's"
status=0
bash "$here/image-listing.sh" "$image" >"$work/built.listing" 2>"$work/listing.err" || status=$?
check "image-listing.sh lists the image" "$(is "$status" 0)" "exit $status: $(<"$work/listing.err")"
status=0
bash "$here/listing-compare.sh" "$here/testdata/listener.listing" "$work/built.listing" "$here/listener-differences.txt" "$image" \
  >"$work/compare.out" 2>"$work/compare.err" || status=$?
cat "$work/compare.out"
check "every difference from the Dockerfile's image is one listener-differences.txt names" \
  "$(is "$status" 0)" "exit $status: $(grep -c '^UNNAMED:' "$work/compare.out" || true) unnamed; $(<"$work/compare.err")"
# The web app's files are named differences one by one (their names hash their content), so the
# app as a whole is held here: as many files and directories as the Dockerfile's, each kind at its
# owner and mode.
web_shape() { awk '$1 == "file" && $2 ~ "^/srv/dispatch-web/" { print $3, $4, $5 }' "$1" | sort | uniq -c; }
check "the web app holds as many files and directories as the Dockerfile's, at its owners and modes" \
  "$(is "$(web_shape "$work/built.listing")" "$(web_shape "$here/testdata/listener.listing")")" \
  "this image: $(web_shape "$work/built.listing" | tr '\n' ';'), the Dockerfile's: $(web_shape "$here/testdata/listener.listing" | tr '\n' ';')"

telemetry_path=/usr/local/share/legion/telemetry/redpanda-connect.yaml
source_config=$root/packages/envoy/internal/dispatch/telemetry/reader/redpanda-connect.yaml
digest=$(sha256sum < "$source_config")
check "the image ships the declared Redpanda Connect config as a root-owned 0644 file" \
  "$(is "$(awk -v path="$telemetry_path" '$1 == "file" && $2 == path { print $3, $4, $5, $7 }' "$work/built.listing")" \
    "f 0:0 0644 sha256:${digest%% *}")"

echo "case 2: each program runs in the image"
run agent-secrets --entrypoint agent-secrets "$image" --version
check "agent-secrets --version exits 0 naming itself" \
  "$(is "$status $(holds "$out" "agent-secrets ")" "0 true")" "exit $status, stdout $out, stderr $err"
run dispatch --entrypoint envoy-dispatch "$image" routes
check "envoy-dispatch routes exits 0 and prints the route index" \
  "$(is "$status $([ -n "$out" ] && echo printed)" "0 printed")" "exit $status, stderr $err"
run broker --entrypoint envoy-broker "$image" --help
check "envoy-broker refuses an unknown subcommand, exit 2, naming its subcommands" \
  "$(is "$status $(holds "$err" "the subcommands are")" "2 true")" "exit $status, stderr $err"
run infra --entrypoint envoy-infra "$image" --version
check "envoy-infra --version exits 0 and prints the build version" \
  "$(is "$status $out" "0 0.0.0-dev")" "exit $status, stdout $out, stderr $err"
run listener "$image"
check "envoy-listener, the entrypoint, refuses to start with no machine ID, exit 1" \
  "$(is "$status $(holds "$out$err" "ENVOY_MACHINE_ID is required")" "1 true")" "exit $status, stderr $err"

echo "case 3: the Dockerfile's assertion RUNs"
pinned=$(tr -d '[:space:]' <"$root/.bun-version")
running=$(bun --version)
check "Dockerfile:21-27: the Bun the web app is built with is the one .bun-version pins" \
  "$(is "$running" "$pinned")" "bun --version answers $running, .bun-version pins $pinned"
revision=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image")
check "Dockerfile:167-169: the commit the image names is a full sha or nothing" \
  "$([[ $revision =~ ^([0-9a-f]{40})?$ ]] && echo true || echo false)" "revision label '$revision'"

if [ "$failed" -eq 0 ]; then
  echo "listener-contents.test.sh: passed"
else
  echo "listener-contents.test.sh: failed ($failed of $((passed + failed)))"
  exit 1
fi
