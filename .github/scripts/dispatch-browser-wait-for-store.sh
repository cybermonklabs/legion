#!/usr/bin/env bash
# Readiness for the S3-compatible server owned by one browser shard target.
# dispatch-browser-shard-suite.sh starts it and passes its PID and the store's collections,
# one-collection.sh's list: the server's -filer.collection and every bucket the run writes into,
# among them the lane bucket this writes its readiness object into, which one-collection.sh's
# prepare makes. $RUNNER_TEMP is that target's private runtime directory, including its weed.log.
# The caller bounds this whole preparation at 180 s as well as the request bounds below.
#
# It holds every request and every wait to a bound. Every request goes through s3 below,
# under curl's --max-time, and one the store
# took and did not answer within it fails the step at once, by name; a store that is still
# starting refuses the connection at once instead, which the waits try again a second later. Each
# wait counts seconds, not tries, since a try can take its whole bound, and ends the step by name
# once its deadline passes.
#
# Run from the repository root:
#   .github/scripts/dispatch-browser-wait-for-store.sh <server pid> <collections>
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -eu
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$GITHUB_WORKSPACE/scripts/e2e/lib/process-tree.sh"

[ "$#" -eq 2 ] || { { printf '%s' "file-store readiness takes the target's server PID and the store's collections" | ci_log_command error || exit "$?"; }; exit 1; }
server=$1
collections=$2
case "$server" in '' | *[!0-9]*) { printf '%s' "invalid file-store PID: $server" | ci_log_command error || exit "$?"; }; exit 1 ;; esac
endpoint=${DISPATCH_E2E_FILE_STORE_ENDPOINT:?the target must name its file-store endpoint}
bucket=${DISPATCH_E2E_FILE_STORE_BUCKET:?the target must name its lane bucket}
# The list's first entry is the filer's own collection and no bucket; prepare makes the rest.
buckets=
case "$collections" in *,*) buckets=${collections#*,} ;; esac
case ",$buckets," in
  *",$bucket,"*) ;;
  *) { printf '%s' "the store's collections $collections name no bucket $bucket, the lane bucket readiness writes its object into" | ci_log_command error || exit "$?"; }; exit 1 ;;
esac
owned() {
  [ -n "$(proc_start "$server")" ] && return 0
  { printf '%s' "the target's file store (PID $server) stopped before readiness" | ci_log_command error || exit "$?"; }
  cat "$RUNNER_TEMP/weed.log"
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
    { printf '%s' "the file store took the connection for $what and did not answer within $seconds s" | ci_log_command error || exit "$?"; }
    cat "$RUNNER_TEMP/weed.log"
    exit 1
  fi
  return "$status"
}
# The S3 port's wait ends when the store answers; its 2 minutes decide only a store that never
# does. They are the slowest store start read in CI, 66.2 s from the master's start to the S3
# port's opening, plus 15 per cent, rounded up to the next whole minute, and match
# packages/envoy/internal/tests3/seaweedfs.go's portDeadline, the Go tests' bound for the same
# start.
deadline=$(( $(date +%s) + 120 ))
# No request goes to the port until the target's own store has bound it: SeaweedFS 3.97 logs this
# line only once its S3 listener is bound, and ends with "S3 API Server listener on ... error" when
# another process holds the port (weed/command/s3.go, startS3Server). Without this, a store that
# another target or run left on the port would answer, and prepare would change that store.
port=${endpoint##*:}
until grep -q -E "Start Seaweed S3 API Server .* at http port $port\$" "$RUNNER_TEMP/weed.log"; do
  owned
  [ "$(date +%s)" -lt "$deadline" ] || { { printf '%s' "the target's file store did not bind its S3 port $port within two minutes" | ci_log_command error || exit "$?"; }; cat "$RUNNER_TEMP/weed.log"; exit 1; }
  sleep 1
done
until s3 10 "the S3 port's first request" -o /dev/null "$endpoint/"; do
  [ "$(date +%s)" -lt "$deadline" ] || { { printf '%s' "the file store's S3 port did not answer within two minutes" | ci_log_command error || exit "$?"; }; cat "$RUNNER_TEMP/weed.log"; exit 1; }
  sleep 1
done
packages/envoy/internal/tests3/one-collection.sh prepare "$collections" "$RUNNER_TEMP/weed.log"
owned
printf 'collections=%s\n' "$collections" > "$RUNNER_TEMP/file-store-prepared"
store="$endpoint/$bucket"
deadline=$(( $(date +%s) + 60 ))
until s3 15 "the readiness object" -X PUT --data-binary ready -o /dev/null -- "$store/readiness"; do
  [ "$(date +%s)" -lt "$deadline" ] || { { printf '%s' 'the file store took no object' | ci_log_command error || exit "$?"; }; cat "$RUNNER_TEMP/weed.log"; exit 1; }
  sleep 1
done
# Read into a file, not a command substitution, whose subshell would keep s3's exit from
# ending the step.
s3 10 "the readiness object's read" -o "$RUNNER_TEMP/readiness" -- "$store/readiness" && [ "$(cat "$RUNNER_TEMP/readiness")" = ready ] ||
  { { printf '%s' 'the file store did not serve back what it stored' | ci_log_command error || exit "$?"; }; cat "$RUNNER_TEMP/weed.log"; exit 1; }
s3 10 "the readiness object's delete" -X DELETE -o /dev/null -- "$store/readiness" ||
  { { printf '%s' 'the file store did not delete the readiness object' | ci_log_command error || exit "$?"; }; cat "$RUNNER_TEMP/weed.log"; exit 1; }
packages/envoy/internal/tests3/one-collection.sh check "$collections" "$RUNNER_TEMP/weed.log"
owned
