#!/usr/bin/env bash
# The event store's scheduled backup, which the backup job runs on the server's own image. It
# writes one backup, of the database events and of the roles Legion's migrations made, as one tar
# object, and then deletes every backup of the prefix but the newest BACKUP_KEEP.
#
# The BACKUP is the server's: the server writes the object through its backups endpoint, signed
# the way the server's own configuration says, so this job holds no storage credential for it and
# its login holds only the grants a BACKUP needs. The delete is this job's, since ClickHouse
# deletes no object: it asks Cloud Storage's JSON API with the token of the job's own Google
# account.
#
# One object for each backup, not a directory of files, so a delete is one call and a listing of
# the prefix holds one name for each backup. Every backup is full: an incremental rests on its
# base, and a count of backups kept says nothing of which bases they need.
#
# The environment the job sets: CLICKHOUSE_HOST and CLICKHOUSE_PORT, the server's native port;
# CLICKHOUSE_CONFIG, a client file holding the backup login and its password, so neither is an
# argument; BACKUP_URL, the prefix as the server's backups endpoint names it, ending in /;
# STORAGE_API, Cloud Storage's JSON API; TOKEN_URL, where the job reads its account's token;
# BACKUP_BUCKET and BACKUP_PREFIX, the bucket and the prefix of each backup's object name; and
# BACKUP_KEEP, how many backups the prefix keeps.
set -euo pipefail

# Each name is the prefix, the UTC second the backup began and .tar, so names sort in the order
# the backups were taken, and a name of another form is not a backup of this job's.
name="$(date -u +%Y%m%dT%H%M%SZ).tar"
pattern="^${BACKUP_PREFIX//./\\.}[0-9]{8}T[0-9]{6}Z\\.tar\$"

# json prints what query selects from the JSON on its standard input, one value a line.
json() {
  clickhouse local --input-format JSONAsString --structure 'j String' --query "$1"
}

echo "BACKUP of events and system.roles to ${BACKUP_URL}${name}"
clickhouse client --config-file "$CLICKHOUSE_CONFIG" --host "$CLICKHOUSE_HOST" --port "$CLICKHOUSE_PORT" \
  --query "BACKUP DATABASE events, TABLE system.roles TO S3('${BACKUP_URL}${name}')"

token=$(wget -q -O - --header 'Metadata-Flavor: Google' "$TOKEN_URL" |
  json "SELECT JSONExtractString(j, 'access_token') FROM table")
auth="Authorization: Bearer ${token}"
objects="${STORAGE_API}/b/${BACKUP_BUCKET}/o"

# Every backup of the prefix, read a page at a time.
backups=()
page=''
while :; do
  url="${objects}?prefix=${BACKUP_PREFIX//\//%2F}&fields=items(name),nextPageToken"
  if [ -n "$page" ]; then
    url+="&pageToken=${page}"
  fi
  body=$(wget -q -O - --header "$auth" "$url")
  while IFS= read -r object; do
    if [[ $object =~ $pattern ]]; then
      backups+=("$object")
    fi
  done < <(json "SELECT arrayJoin(JSONExtract(j, 'items', 'Array(Tuple(name String))')).1 FROM table" <<<"$body")
  page=$(json "SELECT encodeURLComponent(JSONExtractString(j, 'nextPageToken')) FROM table" <<<"$body")
  if [ -z "$page" ]; then
    break
  fi
done

if [ "${#backups[@]}" -eq 0 ]; then
  echo "the prefix lists no backup, not even ${BACKUP_PREFIX}${name}" >&2
  exit 1
fi
mapfile -t newest_first < <(printf '%s\n' "${backups[@]}" | sort -r)
for object in "${newest_first[@]:BACKUP_KEEP}"; do
  echo "DELETE ${object}: the prefix keeps the newest ${BACKUP_KEEP}"
  wget -q -O /dev/null --method=DELETE --header "$auth" "${objects}/${object//\//%2F}"
done
kept=$(( ${#newest_first[@]} < BACKUP_KEEP ? ${#newest_first[@]} : BACKUP_KEEP ))
echo "kept the newest ${kept} backups of ${BACKUP_PREFIX}"
