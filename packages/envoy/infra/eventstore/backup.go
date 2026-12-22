package eventstore

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

// BackupUser is the backup job's login, and BackupProfile its settings profile (BackupUsersXML).
const (
	BackupUser    = "legion_backup"
	BackupProfile = "legion_backup"
)

// BackupFile is the file the backup's settings take in ConfigDir (BackupEndpointXML) and in
// UsersDir (BackupUsersXML).
const BackupFile = "backup.xml"

// BackupEndpoint names the server's backups endpoint, the <s3> entry BackupEndpointXML writes.
const BackupEndpoint = "backups"

// BackupScriptFile is the backup job's script (BackupScript) in ScriptsDir.
const BackupScriptFile = "backup.sh"

// The backup job's environment (BackupScript's header says what each holds).
const (
	BackupHostEnv         = "CLICKHOUSE_HOST"
	BackupPortEnv         = "CLICKHOUSE_PORT"
	BackupClientConfigEnv = "CLICKHOUSE_CONFIG"
	BackupURLEnv          = "BACKUP_URL"
	BackupStorageAPIEnv   = "STORAGE_API"
	BackupTokenURLEnv     = "TOKEN_URL"
	BackupBucketEnv       = "BACKUP_BUCKET"
	BackupPrefixEnv       = "BACKUP_PREFIX"
	BackupKeepEnv         = "BACKUP_KEEP"
)

// BackupObjectPattern is what the name of each backup's object under its prefix matches: the UTC
// second the backup began, then .tar.
const BackupObjectPattern = `[0-9]{8}T[0-9]{6}Z\.tar`

// backupScript is BackupScript's text, in Go source rather than in a file beside it: the images
// that build this package copy its Go files alone.
const backupScript = `#!/usr/bin/env bash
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
# The token reaches wget in a file of this run's own, never as an argument, which every process of
# the pod can read.
private=$(mktemp -d)
trap 'rm -rf "$private"' EXIT
printf 'header = Authorization: Bearer %s\n' "$token" >"$private/wgetrc"
storage() {
  wget -q --config="$private/wgetrc" "$@"
}
objects="${STORAGE_API}/b/${BACKUP_BUCKET}/o"

# Every backup of the prefix, read a page at a time; nothing is deleted until every page is read.
# Each parse is a command substitution, so a parse that fails ends the run rather than skip a page,
# and each page is checked whole before it is read, since ClickHouse reads a field of malformed
# JSON as its default: a page that is not a listing, items of names and a page token, ends the run.
backups=()
page=''
while :; do
  url="${objects}?prefix=${BACKUP_PREFIX//\//%2F}&fields=items(name),nextPageToken"
  if [ -n "$page" ]; then
    url+="&pageToken=${page}"
  fi
  body=$(storage -O - "$url")
  listing=$(json "SELECT isValidJSON(j)
      AND (NOT JSONHas(j, 'items') OR (JSONType(j, 'items') = 'Array'
        AND arrayAll(x -> JSONType(x, 'name') = 'String', JSONExtractArrayRaw(j, 'items'))))
      AND (NOT JSONHas(j, 'nextPageToken') OR JSONType(j, 'nextPageToken') = 'String')
    FROM table" <<<"$body")
  if [ "$listing" != 1 ]; then
    echo "a page of the prefix's listing is not Cloud Storage's listing; nothing is deleted" >&2
    exit 1
  fi
  listed=$(json "SELECT arrayJoin(JSONExtract(j, 'items', 'Array(Tuple(name String))')).1 FROM table" <<<"$body")
  while IFS= read -r object; do
    if [[ $object =~ $pattern ]]; then
      backups+=("$object")
    fi
  done <<<"$listed"
  page=$(json "SELECT encodeURLComponent(JSONExtractString(j, 'nextPageToken')) FROM table" <<<"$body")
  if [ -z "$page" ]; then
    break
  fi
done

if [ "${#backups[@]}" -eq 0 ]; then
  echo "the prefix lists no backup, not even ${BACKUP_PREFIX}${name}" >&2
  exit 1
fi
sorted=$(printf '%s\n' "${backups[@]}" | sort -r)
mapfile -t newest_first <<<"$sorted"
for object in "${newest_first[@]:BACKUP_KEEP}"; do
  echo "DELETE ${object}: the prefix keeps the newest ${BACKUP_KEEP}"
  storage -O /dev/null --method=DELETE "${objects}/${object//\//%2F}"
done
kept=$(( ${#newest_first[@]} < BACKUP_KEEP ? ${#newest_first[@]} : BACKUP_KEEP ))
echo "kept the newest ${kept} backups of ${BACKUP_PREFIX}"
`

// BackupScript is the backup job's script, run by bash on the server's image, whose clickhouse
// binary it calls and whose GNU wget asks the storage API: it backs up the database Database and
// system.roles as one tar object under the prefix, as BackupUser, and then deletes all but the
// newest BACKUP_KEEP objects of the prefix whose names match BackupObjectPattern.
func BackupScript() string {
	return backupScript
}

// backupEndpointXML is ConfigDir's BackupFile.
var backupEndpointXML = template.Must(template.New(BackupFile).Parse(`<!--
  The backups' endpoint: the one storage endpoint a query of this server signs with the server's
  own credential, and only for a login whose profile allows it, which legion_backup's does.
-->
<clickhouse>
    <s3>
        <{{.Name}}>
            <endpoint>{{.URL}}</endpoint>
            {{.Signing}}
        </{{.Name}}>
    </s3>
</clickhouse>
`))

// BackupEndpointXML is the server's ConfigDir/BackupFile: the endpoint url, the backups' prefix as
// the server's S3 client reaches it, ending in /, signed as signing says, the elements of an <s3>
// entry a cloud gives its servers' own credential with, such as Google Cloud's
// <http_client>gcp_oauth</http_client>.
func BackupEndpointXML(url, signing string) string {
	var out bytes.Buffer
	if err := backupEndpointXML.Execute(&out, struct{ Name, URL, Signing string }{BackupEndpoint, escapeXML(url), signing}); err != nil {
		panic(err)
	}
	return out.String()
}

// backupUsersXML is UsersDir's BackupFile.
var backupUsersXML = template.Must(template.New(BackupFile).Parse(`<!--
  The backup job's login. It may back up the database {{.Database}} and the roles Legion's
  migrations made, which a restore needs beside the tables, and write under the backups' prefix
  alone. Its profile lets its queries sign with the server's own credential, which ClickHouse
  refuses a query by default.
-->
<clickhouse>
    <profiles>
        <{{.Profile}}>
            <s3_allow_server_credentials_in_user_queries>1</s3_allow_server_credentials_in_user_queries>
        </{{.Profile}}>
    </profiles>
    <users>
        <{{.User}}>
            <password_sha256_hex>{{.Digest}}</password_sha256_hex>
            <networks>
                <ip>::/0</ip>
            </networks>
            <profile>{{.Profile}}</profile>
            <quota>default</quota>
            <grants>
{{- range .Grants}}
                <query>{{.}}</query>
{{- end}}
            </grants>
        </{{.User}}>
    </users>
</clickhouse>
`))

// BackupGrants are what BackupUser holds: BACKUP of the database Database and of system.roles,
// and WRITE to the S3 URLs under url, the backups' prefix, alone. A full BACKUP to S3 reads
// nothing there.
func BackupGrants(url string) []string {
	return []string{
		"GRANT BACKUP ON " + Database + ".*",
		"GRANT BACKUP ON system.roles",
		fmt.Sprintf("GRANT WRITE ON S3('%s.*')", regexp.QuoteMeta(url)),
	}
}

// BackupUsersXML is the server's UsersDir/BackupFile for password and url, the backups' prefix:
// BackupUser by its password's digest, from any address, holding BackupGrants, and its profile
// BackupProfile, which allows its queries the server's own storage credential.
func BackupUsersXML(password, url string) string {
	grants := BackupGrants(url)
	for i, grant := range grants {
		grants[i] = escapeXML(grant)
	}
	var out bytes.Buffer
	if err := backupUsersXML.Execute(&out, struct {
		Database, Profile, User, Digest string
		Grants                          []string
	}{Database, BackupProfile, BackupUser, PasswordDigest(password), grants}); err != nil {
		panic(err)
	}
	return out.String()
}

// BackupClientXML is the backup job's clickhouse client file, BackupClientConfigEnv's: the login
// BackupUser and password, so neither is an argument of the job's command.
func BackupClientXML(password string) string {
	return "<config>\n    <user>" + BackupUser + "</user>\n    <password>" + escapeXML(password) + "</password>\n</config>\n"
}

// RestoreStatement restores the backup at url, the S3 URL of one backup's object, holding no
// quote, beside what the store holds: the tables Dispatch's migrations made, the roles and the rows
// the reader stored since, if they are there. The backup's rows are added to each table, so the
// statement runs once; a table or a role the store has already is the backup's own, the same
// release's migrations having made both. The README's restore procedure runs it as user default.
func RestoreStatement(url string) string {
	return fmt.Sprintf("RESTORE DATABASE %s, TABLE system.roles FROM S3('%s') SETTINGS allow_non_empty_tables = true", Database, url)
}

func escapeXML(s string) string {
	var escaped strings.Builder
	if err := xml.EscapeText(&escaped, []byte(s)); err != nil {
		panic(err)
	}
	return escaped.String()
}
