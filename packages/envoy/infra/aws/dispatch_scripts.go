package aws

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
grep -vE '^[0-9]+; [0-9]+ [0-9]+ (EXTENSION - (vector|pg_textsearch)|COMMENT - EXTENSION (vector|pg_textsearch))( |$)' "$toc_path" > "$list_path"
pg_restore --no-owner --single-transaction --use-list="$list_path" --file=- "$dump_path" \
  | psql "$DATABASE_URL" --quiet --set=ON_ERROR_STOP=1 \
      --command='BEGIN' --command='DROP OWNED BY CURRENT_USER' --file=-
echo "restored the dump's $(grep -c ' TABLE DATA ' "$list_path") tables"
`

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
