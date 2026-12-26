package aws

const restoreScript = `: "${RESTORE_S3_URI:?RESTORE_S3_URI must be set by the operator}"
apk add --no-cache aws-cli
dump_path=/tmp/dispatch.restore
aws s3 cp "$RESTORE_S3_URI" "$dump_path"
set -euo pipefail
pg_url_refuse() {
  printf 'refused a Postgres URL: %s (the URL is not printed)\n' "$1" >&2
  return 2
}
pg_url_decode() {
  pg_url_decode_in="$1"
  pg_url_decoded=""
  while [ -n "$pg_url_decode_in" ]; do
    case "$pg_url_decode_in" in
      *%*)
        pg_url_decoded="$pg_url_decoded${pg_url_decode_in%%\%*}"
        pg_url_decode_in="${pg_url_decode_in#*%}"
        pg_url_decode_byte="${pg_url_decode_in%"${pg_url_decode_in#??}"}"
        case "$pg_url_decode_byte" in
          00) return 1 ;;
          [0123456789ABCDEFabcdef][0123456789ABCDEFabcdef]) ;;
          *) return 1 ;;
        esac
        pg_url_decode_byte="$(printf '%b_' "\\0$(printf '%03o' "$((0x$pg_url_decode_byte))")")"
        pg_url_decoded="$pg_url_decoded${pg_url_decode_byte%_}"
        pg_url_decode_in="${pg_url_decode_in#??}"
        ;;
      *) pg_url_decoded="$pg_url_decoded$pg_url_decode_in"; break ;;
    esac
  done
}
pg_url_split_into() {
  case "$1" in
    postgres://* | postgresql://*) ;;
    *) pg_url_refuse "it is not a postgres:// or postgresql:// URL"; return 2 ;;
  esac
  pg_url_scheme="${1%%://*}://"
  pg_url_rest="${1#*://}"
  pg_url_before_query="${pg_url_rest%%\?*}"
  case "$pg_url_before_query" in
    */*) case "${pg_url_before_query#*/}" in
      *@*) pg_url_refuse "an @ sits between the first / and the ?"; return 2 ;;
    esac ;;
  esac
  pg_url_user=""
  pg_url_location="$pg_url_rest"
  pg_url_given=false
  pg_url_password=""
  case "${pg_url_rest%%/*}" in
    *@*)
      pg_url_credentials="${pg_url_rest%%@*}"
      pg_url_location="${pg_url_rest#*@}"
      pg_url_user="$pg_url_credentials@"
      case "$pg_url_credentials" in
        *:*)
          if [ -n "${pg_url_credentials#*:}" ]; then
            pg_url_decode "${pg_url_credentials#*:}" || { pg_url_refuse "its password has an invalid escape"; return 2; }
            pg_url_password="$pg_url_decoded"
            pg_url_user="${pg_url_credentials%%:*}@"
            pg_url_given=true
          fi ;;
      esac ;;
  esac
  case "${pg_url_location%%[/?]*}" in
    *@*) pg_url_refuse "a host holds a raw @"; return 2 ;;
  esac
  pg_url_tail="$pg_url_location"
  while :; do
    case "$pg_url_tail" in
      \[*)
        case "$pg_url_tail" in
          *]*) pg_url_tail="${pg_url_tail#*]}" ;;
          *) pg_url_refuse "a host's [ has no ]"; return 2 ;;
        esac ;;
      *) pg_url_tail="${pg_url_tail#"${pg_url_tail%%[:/?,]*}"}" ;;
    esac
    case "$pg_url_tail" in
      :*) pg_url_tail="${pg_url_tail#:}"; pg_url_tail="${pg_url_tail#"${pg_url_tail%%[/?,]*}"}" ;;
    esac
    case "$pg_url_tail" in
      ,*) pg_url_tail="${pg_url_tail#,}" ;;
      *) break ;;
    esac
  done
  case "$pg_url_tail" in
    "" | /* | \?*) ;;
    *) pg_url_refuse "a host's ] is followed by something other than :, /, ? or ,"; return 2 ;;
  esac
  case "$pg_url_tail" in
    /*) pg_url_tail="${pg_url_tail#"${pg_url_tail%%\?*}"}" ;;
  esac
  pg_url_head="${pg_url_location%"$pg_url_tail"}"
  pg_url_query="${pg_url_tail#\?}"
  pg_url_kept=""
  pg_url_removed=false
  while [ -n "$pg_url_query" ]; do
    pg_url_param="${pg_url_query%%&*}"
    case "$pg_url_query" in
      *\&*) pg_url_query="${pg_url_query#*&}" ;;
      *) pg_url_query="" ;;
    esac
    pg_url_decode "${pg_url_param%%=*}" || { pg_url_refuse "a parameter name has an invalid escape"; return 2; }
    case "$pg_url_decoded" in
      password)
        case "$pg_url_param" in *=*) ;; *) pg_url_refuse "a password parameter has no ="; return 2 ;; esac
        pg_url_decode "${pg_url_param#*=}" || { pg_url_refuse "its query password has an invalid escape"; return 2; }
        pg_url_password="$pg_url_decoded"
        pg_url_given=true
        pg_url_removed=true ;;
      sslpassword)
        case "$pg_url_param" in *=*) ;; *) pg_url_refuse "an sslpassword parameter has no ="; return 2 ;; esac
        if [ -n "${pg_url_param#*=}" ]; then
          pg_url_refuse "sslpassword is not supported"
          return 2
        fi
        pg_url_kept="${pg_url_kept:+$pg_url_kept&}$pg_url_param" ;;
      *) pg_url_kept="${pg_url_kept:+$pg_url_kept&}$pg_url_param" ;;
    esac
  done
  if [ "$pg_url_removed" = true ]; then
    pg_url_tail="${pg_url_kept:+?$pg_url_kept}"
  fi
  pg_url_split_url="$pg_url_scheme$pg_url_user$pg_url_head$pg_url_tail"
}
pg_url_split_into "$DATABASE_URL"
DATABASE_URL="$pg_url_split_url"
if [ "$pg_url_given" = true ]; then
  PGPASSWORD="$pg_url_password"
  export PGPASSWORD
fi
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

const dispatchConfigBootstrap = `set -eu; mkdir -p /home/envoy/.config/legion; printf '%s\n' "$DISPATCH_LEGION_ENVOY_CONFIG" > /home/envoy/.config/legion/envoy.json; exec /usr/local/bin/envoy-dispatch`
