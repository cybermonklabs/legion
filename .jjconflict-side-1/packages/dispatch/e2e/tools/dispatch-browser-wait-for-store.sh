#!/usr/bin/env bash
set -eu
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$GITHUB_WORKSPACE/scripts/e2e/lib/process-tree.sh"

[ "$#" -eq 2 ] || { echo "::error::file-store readiness takes the target's server PID and the store's collections"; exit 1; }
server=$1
collections=$2
case "$server" in '' | *[!0-9]*) echo "::error::invalid file-store PID: $server"; exit 1 ;; esac
endpoint=${DISPATCH_E2E_FILE_STORE_ENDPOINT:?the target must name its file-store endpoint}
bucket=${DISPATCH_E2E_FILE_STORE_BUCKET:?the target must name its lane bucket}
buckets=
case "$collections" in *,*) buckets=${collections#*,} ;; esac
case ",$buckets," in
  *",$bucket,"*) ;;
  *) echo "::error::the store's collections $collections name no bucket $bucket, the lane bucket readiness writes its object into"; exit 1 ;;
esac
owned() {
  [ -n "$(proc_start "$server")" ] && return 0
  echo "::error::the target's file store (PID $server) stopped before readiness"
  cat "$RUNNER_TEMP/weed.log"
  exit 1
}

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
    cat "$RUNNER_TEMP/weed.log"
    exit 1
  fi
  return "$status"
}
deadline=$(( $(date +%s) + 120 ))
port=${endpoint##*:}
until grep -q -E "Start Seaweed S3 API Server .* at http port $port\$" "$RUNNER_TEMP/weed.log"; do
  owned
  [ "$(date +%s)" -lt "$deadline" ] || { echo "::error::the target's file store did not bind its S3 port $port within two minutes"; cat "$RUNNER_TEMP/weed.log"; exit 1; }
  sleep 1
done
until s3 10 "the S3 port's first request" -o /dev/null "$endpoint/"; do
  [ "$(date +%s)" -lt "$deadline" ] || { echo "::error::the file store's S3 port did not answer within two minutes"; cat "$RUNNER_TEMP/weed.log"; exit 1; }
  sleep 1
done
packages/envoy/internal/tests3/one-collection.sh prepare "$collections" "$RUNNER_TEMP/weed.log"
owned
printf 'collections=%s\n' "$collections" > "$RUNNER_TEMP/file-store-prepared"
store="$endpoint/$bucket"
deadline=$(( $(date +%s) + 60 ))
until s3 15 "the readiness object" -X PUT --data-binary ready -o /dev/null -- "$store/readiness"; do
  [ "$(date +%s)" -lt "$deadline" ] || { echo "::error::the file store took no object"; cat "$RUNNER_TEMP/weed.log"; exit 1; }
  sleep 1
done
s3 10 "the readiness object's read" -o "$RUNNER_TEMP/readiness" -- "$store/readiness" && [ "$(cat "$RUNNER_TEMP/readiness")" = ready ] ||
  { echo "::error::the file store did not serve back what it stored"; cat "$RUNNER_TEMP/weed.log"; exit 1; }
s3 10 "the readiness object's delete" -X DELETE -o /dev/null -- "$store/readiness" ||
  { echo "::error::the file store did not delete the readiness object"; cat "$RUNNER_TEMP/weed.log"; exit 1; }
packages/envoy/internal/tests3/one-collection.sh check "$collections" "$RUNNER_TEMP/weed.log"
owned
