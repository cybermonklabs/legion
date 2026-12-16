#!/usr/bin/env bash
# The one collection rule and the lane's bucket in an S3-compatible SeaweedFS server, and the
# round trip the rows depend on.
#
# A browser group's target declares its server (//bazel/seaweedfs:server, bazel/go/services.bzl's
# seaweedfs): svcinit starts one for that test alone, on ports it assigned and held,
# health-checks its S3 gateway before the test runs and stops it after, so this script waits for
# nothing and prepares the store the health check already proved.
#
# `--wait <server pid>` is for a caller that started a `weed server` itself and has no health
# check (scripts/e2e/dispatch-github-verified.sh): it then also waits for that server's S3 port,
# refusing to prepare a store another process left on the port, and fails where the server stops.
#
# It holds every request to a bound: each goes through s3 below under curl's --max-time, and one
# the store took and did not answer within it fails the step at once, by name.
#
# Run from the repository root:
#   .github/scripts/dispatch-browser-store-prepare.sh [--wait <server pid>]
set -eu

server=
if [ "${1:-}" = --wait ]; then
  server=${2:?--wait takes the PID of the server the caller started}
  case "$server" in '' | *[!0-9]*) echo "::error::invalid file-store PID: $server"; exit 1 ;; esac
  # shellcheck source=scripts/e2e/lib/process-tree.sh
  source "${GITHUB_WORKSPACE:-.}/scripts/e2e/lib/process-tree.sh"
  shift 2
fi
[ "$#" -eq 0 ] || { echo "::error::usage: dispatch-browser-store-prepare.sh [--wait <server pid>]"; exit 1; }

# An apostrophe inside ${name:?message} opens a quoted string, so these messages hold none.
endpoint=${DISPATCH_E2E_FILE_STORE_ENDPOINT:?the target must name the endpoint of its file store}
bucket=${DISPATCH_E2E_FILE_STORE_BUCKET:?the target must name its lane bucket}
log=${TESTS3_LOG:?the seaweedfs service names the log of the server}
master=${TESTS3_MASTER:?the seaweedfs service names the address of the master}
filer=${TESTS3_FILER:?the seaweedfs service names the address of the filer}

# owned: with --wait, the caller's server is still running; without it, svcinit owns the server
# and its health check and stop, and this is a no-op.
owned() {
  [ -n "$server" ] || return 0
  [ -n "$(proc_start "$server")" ] && return 0
  echo "::error::the file store (PID $server) stopped before its preparation ended"
  cat "$log"
  exit 1
}

# s3 <seconds> <what> <curl argument>...: one request to the store, bounded by seconds.
s3() {
  seconds=$1 what=$2
  shift 2
  owned
  if curl -q -g --proto =http -sf --max-time "$seconds" "$@"; then
    owned
    return 0
  else
    status=$?
  fi
  if [ "$status" = 28 ]; then
    echo "::error::the file store took the connection for $what and did not answer within $seconds s"
    cat "$log"
    exit 1
  fi
  return "$status"
}

# With --wait: no request goes to the port until the caller's own store has bound it. SeaweedFS
# 3.97 logs this line only once its S3 listener is bound, and ends with "S3 API Server listener on
# ... error" when another process holds the port (weed/command/s3.go, startS3Server). Without it, a
# store another run left on the port would answer, and this would prepare that store. The two
# minutes are the shard job's budget rule over the slowest store start read in CI, 66.2 s, and
# match portDeadline in packages/envoy/internal/tests3/seaweedfs.go.
if [ -n "$server" ]; then
  deadline=$(( $(date +%s) + 120 ))
  port=${endpoint##*:}
  until grep -q -E "Start Seaweed S3 API Server .* at http port $port\$" "$log"; do
    owned
    [ "$(date +%s)" -lt "$deadline" ] || { echo "::error::the file store did not bind its S3 port $port within two minutes"; cat "$log"; exit 1; }
    sleep 1
  done
  until s3 10 "the first request to the S3 port" -o /dev/null "$endpoint/"; do
    [ "$(date +%s)" -lt "$deadline" ] || { echo "::error::the S3 port of the file store did not answer within two minutes"; cat "$log"; exit 1; }
    sleep 1
  done
fi

packages/envoy/internal/tests3/one-collection.sh prepare dispatch-e2e-objects "$log" "$master" "$filer"
printf 'collection=dispatch-e2e-objects\nbucket=%s\n' "$bucket" > "$RUNNER_TEMP/file-store-prepared"
store="$endpoint/$bucket"
s3 10 "the bucket" -X PUT -o /dev/null -- "$store" || { echo "::error::the file store made no bucket"; cat "$log"; exit 1; }
deadline=$(( $(date +%s) + 60 ))
until s3 15 "the readiness object" -X PUT --data-binary ready -o /dev/null -- "$store/readiness"; do
  [ "$(date +%s)" -lt "$deadline" ] || { echo "::error::the file store took no object"; cat "$log"; exit 1; }
  sleep 1
done
# Read into a file, not a command substitution, whose subshell would keep s3's exit from
# ending the step.
s3 10 "the readiness object's read" -o "$RUNNER_TEMP/readiness" -- "$store/readiness" && [ "$(cat "$RUNNER_TEMP/readiness")" = ready ] ||
  { echo "::error::the file store did not serve back what it stored"; cat "$log"; exit 1; }
s3 10 "the readiness object's delete" -X DELETE -o /dev/null -- "$store/readiness" ||
  { echo "::error::the file store did not delete the readiness object"; cat "$log"; exit 1; }
packages/envoy/internal/tests3/one-collection.sh check dispatch-e2e-objects "$log" "$master" "$filer"
