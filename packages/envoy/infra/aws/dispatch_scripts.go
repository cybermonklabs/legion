package aws

// The scripts Dispatch's containers run, byte for byte as the deployment the component was cut from
// runs them, but for the restore's last psql: a change to any of them changes a task definition and
// reruns what it starts.

// restoreScript is the restore container's command: it fetches the dump RESTORE_S3_URI names, refuses while any other client is connected, replaces the database with the dump in one transaction, and then marks every issue's backlink count for counting again, since the restore loads every table's rows before it makes the triggers that mark a count; a dump from before the count's migrations holds no such function, and a server that migrates it fills its counts.
const restoreScript = `: "${RESTORE_S3_URI:?RESTORE_S3_URI must be set by the operator}"
apk add --no-cache aws-cli
dump_path=/tmp/dispatch.restore
aws s3 cp "$RESTORE_S3_URI" "$dump_path"
set -euo pipefail
live_connections="$(psql "$DATABASE_URL" --no-align --tuples-only --set=ON_ERROR_STOP=1 --command="
SELECT count(*)
FROM pg_stat_activity
WHERE datname = current_database()
  AND pid <> pg_backend_pid()
  AND (backend_type = 'client backend' OR (backend_type IS NULL AND usename IS NOT NULL))
  AND usename IS DISTINCT FROM 'rdsadmin'
")"
if [ "$live_connections" != 0 ]; then
  echo "refusing: Dispatch database has $live_connections live client connection(s)" >&2
  exit 1
fi
toc_path=/tmp/dispatch.toc
list_path=/tmp/dispatch.list
pg_restore --list "$dump_path" > "$toc_path"
if ! grep -q ' TABLE DATA public issues ' "$toc_path"; then
  echo "refusing restore: the dump has no issues table (unmigrated or wrong database?)" >&2
  exit 1
fi
grep -vE '^[0-9]+; [0-9]+ [0-9]+ (EXTENSION - vector|COMMENT - EXTENSION vector)( |$)' "$toc_path" > "$list_path"
pg_restore --no-owner --single-transaction --use-list="$list_path" --file=- "$dump_path" \
  | psql "$DATABASE_URL" --quiet --set=ON_ERROR_STOP=1 \
      --command='BEGIN' --command='DROP OWNED BY CURRENT_USER' --file=-
psql "$DATABASE_URL" --quiet --set=ON_ERROR_STOP=1 --command="DO 'BEGIN IF to_regprocedure(''public.issue_backlink_mark_every_issue(text)'') IS NOT NULL THEN PERFORM public.issue_backlink_mark_every_issue(''restore''); END IF; END'"
echo "restored the dump's $(grep -c ' TABLE DATA ' "$list_path") tables"
`

// backupDumpScript is the backup's dump container's command: pg_dump into the shared volume, refusing an empty dump or one with no issues table.
const backupDumpScript = `set -eu
dump_path="$DISPATCH_BACKUP_DUMP_DIR/dispatch.dump"
toc_path="$DISPATCH_BACKUP_DUMP_DIR/dispatch.toc"
pg_dump --format=custom --file="$dump_path" "$DATABASE_URL"
bytes="$(stat -c %s "$dump_path")"
if [ "$bytes" -eq 0 ]; then
  echo "refusing to upload an empty dump" >&2
  exit 1
fi
pg_restore --list "$dump_path" > "$toc_path"
if ! grep -q ' TABLE DATA public issues ' "$toc_path"; then
  echo "refusing to upload a dump with no issues table (unmigrated or wrong database?)" >&2
  exit 1
fi
echo "dumped $bytes bytes"
`

// backupUploadScript is the backup's upload container's command, run once the dump exited 0: it uploads the dump and publishes its size.
const backupUploadScript = `set -eu
dump_path="$DISPATCH_BACKUP_DUMP_DIR/dispatch.dump"
bytes="$(stat -c %s "$dump_path")"
if [ "$bytes" -eq 0 ]; then
  echo "refusing to upload an empty dump" >&2
  exit 1
fi
key="$DISPATCH_BACKUP_PREFIX/dispatch_$(date -u +%Y-%m-%dT%H:%M:%S).dump"
aws s3 cp "$dump_path" "s3://$DISPATCH_BACKUP_BUCKET/$key"
aws cloudwatch put-metric-data --namespace "$DISPATCH_BACKUP_METRIC_NAMESPACE" --metric-name DumpBytes --unit Bytes --value "$bytes" --dimensions "Environment=$DISPATCH_ENV"
echo "uploaded s3://$DISPATCH_BACKUP_BUCKET/$key ($bytes bytes)"
`

// brokerCallerTokenLoop is the broker-caller container's command: it mints the ServiceAccount token Dispatch presents to the secrets broker, every REFRESH_SECONDS, and logs brokerCallerWrittenLine for each one written.
const brokerCallerTokenLoop = `set -u
umask 077
trap 'exit 0' TERM INT
url="$EKS_CLUSTER_ENDPOINT/api/v1/namespaces/$TOKEN_NAMESPACE/serviceaccounts/$TOKEN_SERVICE_ACCOUNT/token"
body=$(printf '{"apiVersion":"authentication.k8s.io/v1","kind":"TokenRequest","spec":{"audiences":["%s"],"expirationSeconds":%s}}' "$TOKEN_AUDIENCE" "$TOKEN_SECONDS")
work=
while :; do
  pause=$RETRY_SECONDS
  if [ ! -d "$work" ] && ! work=$(mktemp -d); then
    echo "dispatch-broker-caller: mktemp -d failed; retrying in $pause s"
  elif ! printf '%s' "$EKS_CLUSTER_CA_DATA" | base64 -d > "$work/ca.crt"; then
    echo "dispatch-broker-caller: the cluster CA did not decode; retrying in $pause s"
  elif ! chmod 0755 "$TOKEN_DIR"; then
    echo "dispatch-broker-caller: chmod $TOKEN_DIR failed; retrying in $pause s"
  elif ! aws eks get-token --cluster-name "$EKS_CLUSTER_NAME" --output json > "$work/eks.json"; then
    echo "dispatch-broker-caller: aws eks get-token failed; retrying in $pause s"
  elif ! jq -er '.status.token | select(type == "string" and length > 0) | "Authorization: Bearer " + .' \
      "$work/eks.json" > "$work/auth"; then
    echo "dispatch-broker-caller: aws eks get-token returned no token; retrying in $pause s"
  elif ! status=$(curl -sS --max-time 20 --cacert "$work/ca.crt" -H @"$work/auth" \
      -H 'Content-Type: application/json' --data "$body" -o "$work/response" -w '%{http_code}' "$url"); then
    echo "dispatch-broker-caller: the TokenRequest did not complete; retrying in $pause s"
  elif [ "$status" != 201 ]; then
    echo "dispatch-broker-caller: the TokenRequest answered HTTP $status; retrying in $pause s"
  elif ! jq -er '.status.token | select(type == "string" and length > 0)' "$work/response" \
      > "$TOKEN_DIR/.token.tmp"; then
    echo "dispatch-broker-caller: the TokenRequest returned no token; retrying in $pause s"
  elif ! chmod 0644 "$TOKEN_DIR/.token.tmp" || ! mv -f "$TOKEN_DIR/.token.tmp" "$TOKEN_DIR/token"; then
    echo "dispatch-broker-caller: could not replace $TOKEN_DIR/token; retrying in $pause s"
  else
    echo "dispatch-broker-caller: token written"
    pause=$REFRESH_SECONDS
  fi
  if [ -d "$work" ]; then rm -f "$work/eks.json" "$work/auth" "$work/response"; fi
  rm -f "$TOKEN_DIR/.token.tmp"
  sleep "$pause" &
  wait $!
done
`

// dispatchConfigBootstrap is Dispatch's start command: it writes the envoy.json DISPATCH_LEGION_ENVOY_CONFIG holds, then runs the server.
const dispatchConfigBootstrap = `set -eu; mkdir -p /home/envoy/.config/legion; printf '%s\n' "$DISPATCH_LEGION_ENVOY_CONFIG" > /home/envoy/.config/legion/envoy.json; exec /usr/local/bin/envoy-dispatch`
