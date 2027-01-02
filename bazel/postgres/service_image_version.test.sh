#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh
. bazel/sh/test-lib.sh
# shellcheck source=bazel/postgres/service_image_test_lib.sh
. bazel/postgres/service_image_test_lib.sh

if [ "$#" -ne 6 ]; then
  check "expected server binary, archive binary, server declaration, service script, and amd64 and arm64 layouts" false
  summary "PostgreSQL sidecar image version and settings"
fi
server=${TEST_SRCDIR:?}/$1
archive=$TEST_SRCDIR/$2
declaration=$TEST_SRCDIR/$3
service_script=$4
layouts=("$TEST_SRCDIR/$5" "$TEST_SRCDIR/$6")
samples=${archive%/*}/../share
work=$(mktemp -d "${TEST_TMPDIR:?}/service-image-version.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

declare -a declared_args sidecar
if ! read_server_declaration "$declaration" "$work/declared.argv" declared_args; then
  check "//bazel/postgres:server declares a plain cluster" false
  summary "PostgreSQL sidecar image version and settings"
fi
if ! sidecar_command "$service_script" "$work" sidecar; then
  check "the PostgreSQL sidecar command is readable and agrees with its settings" false
  summary "PostgreSQL sidecar image version and settings"
fi

version() {
  local file=$1 matches
  local -a versions
  if ! matches=$(LC_ALL=C grep -aoE 'postgres \(PostgreSQL\) [0-9]+(\.[0-9]+)+' "$file" | LC_ALL=C sort -u); then
    if [ -n "$matches" ] || [ ! -r "$file" ]; then
      echo "could not read PostgreSQL version strings from $file"
      return 1
    fi
  fi
  versions=()
  if [ -n "$matches" ]; then mapfile -t versions <<<"$matches"; fi
  if [ "${#versions[@]}" -ne 1 ]; then
    echo "$file holds ${#versions[@]} version strings 'postgres (PostgreSQL) <version>', expected one"
    return 1
  fi
  printf '%s\n' "${versions[0]##* }"
}

capture_options() {
  local -n settings=$1
  local argv=$2 label=$3 out=$4 option name
  : >"$out"
  postgres_options "$argv" "$label" "$out" || return 1
  while IFS= read -r -d '' option; do
    name=${option%%=*}
    name=${name//-/_}
    name=${name,,}
    if [[ $name == log_checkpoints || -z ${not_compared[$name]+set} ]]; then
      settings[$name]=${option#*=}
    fi
  done <"$out"
}

check_sidecar_settings() {
  local out=$1 name differ=0
  local -A expected=() actual=()
  printf '%s\0' "${@:2}" >"$out/expected.argv"
  capture_options expected "$out/expected.argv" "legion-remote-test" "$out/expected.settings" || return 1
  capture_options actual "$out/postgres.argv" "the service image" "$out/actual.settings" || return 1
  for name in "${!expected[@]}" "${!actual[@]}"; do
    if [[ ${expected[$name]+set}:${expected[$name]-} != "${actual[$name]+set}:${actual[$name]-}" ]]; then
      printf '%s\n' "$name: the launcher passes ${expected[$name]-nothing}, and the image starts PostgreSQL with ${actual[$name]-nothing}"
      differ=1
    fi
    unset 'expected[$name]' 'actual[$name]'
  done
  return "$differ"
}

compare() {
  local declared_server=$1 layout=$2 out=$3 binary server_version image_version
  local -a command=("${@:4}")
  binary=$(run_sidecar "$layout" "$out" "$samples" "${command[@]}" 2>&1) || { printf '%s\n' "$binary"; return 1; }
  server_version=$(version "$declared_server") || { printf '%s\n' "$server_version"; return 1; }
  image_version=$(version "$binary") || { printf '%s\n' "$image_version"; return 1; }
  echo "//bazel/postgres:server runs PostgreSQL $server_version, and the service image's entrypoint runs ${binary#"$out/root"}, PostgreSQL $image_version"
  [ "$server_version" = "$image_version" ] || return 1
  if [ ! -s "$out/initdb.argv" ] || [ -e "$out/initdb.again" ]; then
    echo "the service image did not run initdb exactly once on a fresh data directory"
    return 1
  fi
  check_sidecar_settings "$out" "${command[@]}"
}

verdict() {
  agree=true
  said=$(compare "$@") || agree=false
}

for platform in "${!layouts[@]}"; do
  layout=${layouts[$platform]}
  verdict "$server" "$layout" "$work/platform-$platform" "${sidecar[@]}"
  printf '%s\n' "$said"
  check "$layout runs the declared PostgreSQL version with the expected sidecar settings" "$agree"
done

planted=$work/planted
fixture_sidecar "$work/fixture" "$server" "$samples" 'exec "$@"' LANG=en_US.utf8 TZ=UTC
base=$work/fixture-tree
mkdir -p "$planted/older/opt/old/bin" "$planted/gone/opt/pg/bin" "$planted/link/opt/pg/bin" \
  "$planted/parent-file/opt/pg" "$planted/parent-link/opt/pg" "$planted/unrunnable/opt/pg/bin" "$planted/owner/opt/pg/bin" \
  "$planted/fake/opt/pg/bin"
current=$(version "$server")
"${LEGION_TEST_PYTHON:-python3}" - "$server" "$current" "$planted" <<'PY'
from pathlib import Path
import sys

server, version, planted = sys.argv[1:]
planted = Path(planted)
data = Path(server).read_bytes()
marker = b'postgres (PostgreSQL) ' + version.encode()
alternatives = {
    'older/opt/old/bin/postgres': data.replace(marker, b'postgres (PostgreSQL) 1.0'),
    'none': data.replace(marker, b'unrecognized version'),
    'two': data + b'\x00postgres (PostgreSQL) 1.0\x00',
    'fake/opt/pg/bin/postgres': b'x\x00' + marker + b'\x00',
}
for name, binary in alternatives.items():
    file = planted / name
    file.write_bytes(binary)
    file.chmod(0o755)
PY
: >"$planted/gone/opt/pg/bin/.wh.postgres"
ln -s /opt/old/bin/postgres "$planted/link/opt/pg/bin/postgres"
ln -s /opt/not-present "$planted/parent-link/opt/pg/bin"
: >"$planted/parent-file/opt/pg/bin"
cp -- "$server" "$planted/unrunnable/opt/pg/bin/postgres"
chmod 644 "$planted/unrunnable/opt/pg/bin/postgres"
cp -- "$server" "$planted/owner/opt/pg/bin/postgres"
chmod 744 "$planted/owner/opt/pg/bin/postgres"
fixture_config "$planted/older-first.json" PATH=/opt/old/bin:/opt/pg/bin:/usr/bin
fixture_config "$planted/server-first.json" PATH=/opt/pg/bin:/opt/old/bin:/usr/bin
fixture_config "$planted/no-path.json"
fixture_config "$planted/no-postgres.json" PATH=/usr/bin

init='if [ ! -s "$PGDATA/PG_VERSION" ]; then initdb --username=postgres $POSTGRES_INITDB_ARGS; fi'
fixture_entry "$planted/absolute" '#!/bin/sh' "$init" 'exec /opt/old/bin/postgres "${@:2}"'
fixture_entry "$planted/silent" '#!/bin/sh' 'exit 0'
fixture_entry "$planted/false" '#!/bin/false' "$init" 'exec "$@"'
fixture_entry "$planted/missing-bash" '#!/usr/bin/env bash' "$init" 'exec "$@"'
mkdir -p "$planted/missing-bash/usr/bin"
cp -- "$(type -P env)" "$planted/missing-bash/usr/bin/env"
fixture_entry "$planted/empty" '#!/bin/sh' 'if [ ! -s "$PGDATA/PG_VERSION" ]; then export PATH="/opt/old/bin:$PATH"; fi' "$init" 'exec "$@"'
fixture_entry "$planted/rewrite" '#!/bin/sh' "$init" 'exec "$@" -c fsync=on'
fixture_entry "$planted/checkpoints" '#!/bin/sh' 'if [ ! -s "$PGDATA/PG_VERSION" ]; then set -- "$@" -c log_checkpoints=on; fi' \
  "$init" 'exec "$@"'
fixture_layout "$work/older" "$planted/older-first.json" "$base" "$planted/older"
fixture_layout "$work/deleted" "$planted/server-first.json" "$base" "$planted/older" "$planted/gone"
fixture_layout "$work/linked" "$base.json" "$base" "$planted/link"
fixture_layout "$work/no-path" "$planted/no-path.json" "$base"
fixture_layout "$work/elsewhere" "$planted/no-postgres.json" "$base"
fixture_layout "$work/unrunnable" "$planted/server-first.json" "$base" "$planted/older" "$planted/unrunnable"
fixture_layout "$work/owner" "$planted/server-first.json" "$base" "$planted/older" "$planted/owner"
fixture_layout "$work/absolute" "$planted/server-first.json" "$base" "$planted/older" "$planted/absolute"
fixture_layout "$work/silent" "$base.json" "$base" "$planted/silent"
fixture_layout "$work/no-entry" "$base.json" "$planted/older"
fixture_layout "$work/false" "$base.json" "$base" "$planted/false"
fixture_layout "$work/missing-bash" "$base.json" "$base" "$planted/missing-bash"
fixture_layout "$work/empty" "$planted/server-first.json" "$base" "$planted/older" "$planted/empty"
fixture_layout "$work/rewrite" "$base.json" "$base" "$planted/rewrite"
fixture_layout "$work/checkpoints" "$base.json" "$base" "$planted/checkpoints"
fixture_layout "$work/parent-file" "$base.json" "$base" "$planted/parent-file"
fixture_layout "$work/parent-link" "$base.json" "$base" "$planted/parent-link"
fixture_layout "$work/fake" "$base.json" "$base" "$planted/fake"
fixture_layout "$work/missing" "$base.json" "$base" "$planted/older"
missing_manifest=$(jq -er '.manifests[0].digest | split(":")[1]' "$work/missing/index.json")
missing_layer=$(jq -er '.layers[-1].digest | split(":")[1]' "$work/missing/blobs/sha256/$missing_manifest")
rm -- "$work/missing/blobs/sha256/$missing_layer"

verdict "$server" "$work/fixture" "$work/fixture.out" "${sidecar[@]}"
check "an image whose PATH finds the declared PostgreSQL agrees" "$agree"

reject() {
  local fixture=$1 label=$2 message=$3 declared=${4:-$server}
  verdict "$declared" "$work/$fixture" "$(mktemp -d "$work/probe.XXXXXX")" "${sidecar[@]}"
  check "$label" "$(is "$agree" false)"
  check "and says why" "$(contains "$said" "$message")"
}

reject older "an earlier PostgreSQL in PATH differs" 'runs /opt/old/bin/postgres, PostgreSQL 1\.0$'
reject deleted "a whiteout removes the matching postgres, so an earlier version in PATH runs" 'runs /opt/old/bin/postgres, PostgreSQL 1\.0$'
reject linked "postgres as a link fails" 'as no regular file'
reject no-path "an image that sets no PATH fails" 'sets no usable absolute PATH'
reject elsewhere "a PATH that holds no postgres fails" 'holds an executable postgres$'
reject unrunnable "exec skips a postgres that nobody may run" 'runs /opt/old/bin/postgres, PostgreSQL 1\.0$'
reject owner "the test rejects a postgres only its owner may run" 'with the mode 0744, which this test does not read'
reject absolute "an absolute path selects a different PostgreSQL ahead of PATH" 'runs /opt/old/bin/postgres, PostgreSQL 1\.0$'
reject silent "an entrypoint that never execs a program fails" 'runs no program'
reject no-entry "an entrypoint the image does not hold fails" 'the image does not hold as an executable'
reject false "an entrypoint whose interpreter is /bin/false fails" 'unsupported shebang: .*/bin/false'
reject missing-bash "an entrypoint whose interpreter is absent fails" 'holds an executable bash$'
reject empty "an entrypoint that changes PATH only on a fresh data directory selects the earlier version" 'runs /opt/old/bin/postgres, PostgreSQL 1\.0$'
reject rewrite "an entrypoint that changes fsync during initialization fails" '^fsync: the launcher passes off, and the image starts PostgreSQL with on$'
reject checkpoints "an entrypoint that changes the launcher's checkpoint logging fails" '^log_checkpoints: the launcher passes off, and the image starts PostgreSQL with on$'
reject parent-file "an upper layer file replacing a parent hides the lower postgres" 'holds an executable postgres$'
reject parent-link "an upper layer link replacing a parent hides the lower postgres" 'holds an executable postgres$'
reject fake "a file containing the version string without an ELF header fails" 'is not an ELF executable'
reject missing "an image with an unreadable layer fails" 'could not read image layer sha256:'
reject fixture "a different declared postgres differs from the image's PostgreSQL" 'runs PostgreSQL 1\.0, and' "$planted/older/opt/old/bin/postgres"
reject fixture "a declared postgres with no version string fails" 'holds 0 version strings' "$planted/none"
reject fixture "a declared postgres with two version strings fails" 'holds 2 version strings' "$planted/two"

summary "PostgreSQL sidecar image versions and settings"
