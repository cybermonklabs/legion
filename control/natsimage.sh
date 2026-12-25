#!/usr/bin/env bash
# Row 113's harness for the daemon's grant tests run by go test outside Bazel, as a person runs them:
# the tests //packages/daemon/internal/daemon:daemon_nats_grant_servers_test runs (test_parts.bzl's
# _NATS_GRANT_SERVERS), with LEGION_TEST_NATS_IMAGE_HELPER naming the NATS image helper built from
# the same checkout, and no variable naming a release's nats-server binary, so the helper takes the
# route it takes when nothing names one.
# `build` compiles the helper and the test binary before the runs, outside the forcing, so the
# forcing's window holds the test; `run` runs the tests.
# Nothing here may print the name of the variable the head's refusal names: summarize.sh finds that
# refusal by the name in the run log.
# Usage: natsimage.sh build <checkout> | natsimage.sh run <checkout>
set -euo pipefail

usage="usage: natsimage.sh build <checkout> | natsimage.sh run <checkout>"
[ $# = 2 ] || { echo "$usage" >&2; exit 2; }
step=$1
root=$(cd "$2" && pwd)
commit=$(git -C "$root" rev-parse HEAD)
bin=${RUNNER_TEMP:?}/row113-natsimage/$commit
parts=$root/packages/daemon/internal/daemon/test_parts.bzl

# The target's -test.run, as bazel/go/defs.bzl's anchored() writes it from the list.
tests=$(sed -n '/^_NATS_GRANT_SERVERS = \[$/,/^\]$/s/^ *"\(Test[A-Za-z0-9_]*\)",$/\1/p' "$parts" | paste -sd'|' -)
[ -n "$tests" ] || { echo "natsimage.sh: $parts holds no _NATS_GRANT_SERVERS list" >&2; exit 2; }
filter="^($tests)\$"

case "$step" in
  build)
    mkdir -p "$bin"
    printf 'natsimage: %s at %s\n' "$(go version)" "$commit"
    go -C "$root/packages/envoy" build -o "$bin/natsimage" ./internal/testnats/cmd/natsimage
    go -C "$root/packages/daemon" test -c -o "$bin/daemon.test" ./internal/daemon
    printf 'natsimage: built %s and %s\n' "$bin/natsimage" "$bin/daemon.test"
    ;;
  run)
    [ -x "$bin/natsimage" ] || { echo "natsimage.sh: $bin holds no helper; the build step makes it" >&2; exit 2; }
    while IFS= read -r name; do
      unset "$name"
    done < <(compgen -e | grep -E '^TESTNATS_SERVER_' || true)
    printf 'natsimage: %s variables name a release'"'"'s nats-server binary; DOCKER_HOST=%s\n' \
      "$(compgen -e | grep -c -E '^TESTNATS_SERVER_' || true)" "${DOCKER_HOST:-unset}"
    printf 'natsimage: go test -count=1 -v -run %s ./internal/daemon in %s, helper %s\n' "$filter" "$root/packages/daemon" "$bin/natsimage"
    cd "$root/packages/daemon"
    exec env -u TEST_SRCDIR -u RUNFILES_DIR -u LEGION_TEST_IMAGE_HELPER_ABSENT \
      LEGION_TEST_NATS_IMAGE_HELPER="$bin/natsimage" go test -count=1 -v -run "$filter" ./internal/daemon
    ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
