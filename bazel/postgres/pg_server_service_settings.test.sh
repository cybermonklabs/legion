#!/usr/bin/env bash
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh
. bazel/sh/test-lib.sh

# shellcheck source=bazel/postgres/service_image_test_lib.sh
. bazel/postgres/service_image_test_lib.sh

if [ "$#" -ne 8 ]; then
  check "expected server binary, archive binary, server declaration, service script, amd64 and arm64 layouts, wrapper and server script" false
  summary "PostgreSQL server and sidecar settings"
fi
server=${TEST_SRCDIR:?}/$1
archive=$TEST_SRCDIR/$2
declaration=$TEST_SRCDIR/$3
service_script=$4
layouts=("$TEST_SRCDIR/$5" "$TEST_SRCDIR/$6")
wrapper=$7
server_script=$8
samples=${archive%/*}/../share
work=$(mktemp -d "${TEST_TMPDIR:?}/service-settings.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
declare -a declared_args
if ! read_server_declaration "$declaration" "$work/declared.argv" declared_args; then
  check "//bazel/postgres:server declares a plain cluster" false
  summary "PostgreSQL server and sidecar settings"
fi
CAPTURE_ENV=$(type -P env)
CAPTURE_CAT=$(type -P cat)
declare -f record_initdb >"$work/initdb-function"
export CAPTURE_ENV CAPTURE_CAT

mkdir -p "$work/bin" "$work/share/timezone"
cat >"$work/bin/postgres" <<'SH'
#!/usr/bin/env bash
printf '%s\0' "$@" >"$SETTINGS_TEST_OUT/postgres.argv"
env -0 >"$SETTINGS_TEST_OUT/postgres.env"
while [ "$#" -gt 1 ]; do
  if [ "$1" = -D ]; then
    mkdir -p "$SETTINGS_TEST_OUT/conf"
    realpath -m -- "$2" >"$SETTINGS_TEST_OUT/postgres.data"
    for file in postgresql.conf postgresql.auto.conf; do
      [ ! -f "$2/$file" ] || cp -- "$2/$file" "$SETTINGS_TEST_OUT/conf/$file"
    done
    for file in pg_hba.conf pg_ident.conf; do
      if ! cmp -s "$2/$file" "$SETTINGS_TEST_OUT/$file.init"; then
        printf '%s\n' "$file" >>"$SETTINGS_TEST_OUT/auth.changed"
      fi
    done
  fi
  shift
done
SH
cat >"$work/bin/initdb" <<'SH'
#!/usr/bin/env bash
. "$SETTINGS_TEST_INITDB"
argv=("$@")
while [ "$#" -gt 1 ]; do
  if [ "$1" = -D ]; then
    mkdir -p -- "$2"
    record_initdb "$SETTINGS_TEST_OUT" "$2" "$SETTINGS_TEST_SAMPLES" "$CAPTURE_CAT" "${argv[@]}" || exit 1
    for file in pg_hba.conf pg_ident.conf; do
      cp -- "$2/$file" "$SETTINGS_TEST_OUT/$file.init"
    done
    exit 0
  fi
  shift
done
exit 1
SH
cat >"$work/bin/stat" <<'SH'
#!/usr/bin/env bash
case $* in
  "-f -c %T -- $SETTINGS_TEST_SHM") echo tmpfs ;;
  "-f -c %T -- "*) echo ext2/ext3 ;;
  "-f -c %a * %S -- $SETTINGS_TEST_SHM") echo "$SETTINGS_TEST_FREE * 1048576" ;;
  *) echo "stat: the settings test's stat does not take: $*" >&2; exit 2 ;;
esac
SH
cat >"$work/bin/setpriv" <<'SH'
#!/usr/bin/env bash
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
shift
exec "$@"
SH
printf '#!/usr/bin/env bash\n' >"$work/bin/locale"
chmod +x "$work/bin/postgres" "$work/bin/initdb" "$work/bin/stat" "$work/bin/setpriv" "$work/bin/locale"
touch "$work/share/timezone/UTC"
for locale in en_US.utf8 en_US.UTF8 en_US.UTF-8 C.utf8 C.UTF8 C.UTF-8; do
  mkdir -p "$work/locales/$locale/LC_MESSAGES"
  for category in LC_ADDRESS LC_COLLATE LC_CTYPE LC_IDENTIFICATION LC_MEASUREMENT LC_MESSAGES/SYS_LC_MESSAGES \
    LC_MONETARY LC_NAME LC_NUMERIC LC_PAPER LC_TELEPHONE LC_TIME; do
    touch "$work/locales/$locale/$category"
  done
done

blank_line='^[[:space:]]*(#.*)?$'
conf_line="^[[:space:]]*([A-Za-z_][A-Za-z0-9_.]*)[[:space:]]*=?[[:space:]]*('([^']*)'|([^[:space:]#']+))[[:space:]]*(#.*)?\$"
conf_settings() {
  local file=$1 to=$2 line
  while IFS= read -r line || [ -n "$line" ]; do
    [[ ! $line =~ $blank_line ]] || continue
    if [[ ! $line =~ $conf_line ]] || [[ ${BASH_REMATCH[1],,} == include* ]]; then
      printf '%s\n' "$file holds the line ${line@Q}, which this test does not read"
      return 1
    fi
    printf '%s=%s\0' "${BASH_REMATCH[1]}" "${BASH_REMATCH[3]}${BASH_REMATCH[4]}" >>"$to"
  done <"$file"
}

read_env() {
  local -n _env=$1
  local entry
  _env=()
  while IFS= read -r -d '' entry; do
    _env[${entry%%=*}]=${entry#*=}
  done <"$2"
}

client_env() {
  local -n _env=$1
  local key
  for key in PGDATESTYLE PGCLIENTENCODING; do
    [ -z "${_env[$key]+set}" ] || printf 'postgres %s=%s\0' "$key" "${_env[$key]}"
  done >>"$2"
}

env_locale() {
  local -n _env=$1
  local key
  if [ -n "${_env[LC_ALL]-}" ]; then
    printf '%s\n' "${_env[LC_ALL]}"
    return 0
  fi
  for key in "${!_env[@]}"; do
    if [[ $key == LC_* && -n ${_env[$key]} ]]; then
      echo "$2 sets $key, which this test does not read"
      return 1
    fi
  done
  [ -z "${_env[LANG]-}" ] || printf '%s\n' "${_env[LANG]}"
}

locale_encoding() {
  case ${1,,} in
    *.utf8 | *.utf-8) echo UTF8 ;;
    *)
      echo "$2 takes the locale ${1@Q}, whose encoding this test does not read"
      return 1 ;;
  esac
}

server_settings() {
  local script=$2 out=$3 branch=$4 to=$3/server.settings init=$3/server.init data='' free taken where file
  local -a wrapper_args=("${@:5}")
  local -a argv command=()
  local -A env=()
  case $branch in
    memory) free=1048576 taken='using memory: ' where='in memory' ;;
    disk) free=0 taken="using the test's directory: " where='on disk' ;;
  esac
  mkdir -p "$out/tmp" "$out/shm"
  rm -f -- "$work/pg_server.sh"
  cp -- "$script" "$work/pg_server.sh"
  chmod 755 "$work/pg_server.sh"
  env -u TEST_UNDECLARED_OUTPUTS_DIR -u PG_SHM_MEDIUM_MIB PATH="$work/bin:$PATH" PORT=5432 POSTGRES=bin/postgres \
    LOCALE_CTYPE=locales/C.utf8/LC_CTYPE RUNFILES_DIR="$work" PG_SERVER=pg_server.sh PG_SHM="$out/shm" PG_SHM_MIB=512 \
    TEST_SIZE=small TEST_TMPDIR="$out/tmp" PG_SNAPSHOT_ARCHIVE='' INIT_SQL='' SETTINGS_TEST_OUT="$out" \
    SETTINGS_TEST_INITDB="$work/initdb-function" SETTINGS_TEST_SAMPLES="$samples" \
    SETTINGS_TEST_SHM="$out/shm" SETTINGS_TEST_FREE="$free" bash "$1" "${wrapper_args[@]}" </dev/null >"$out/startup.log" 2>&1 || true
  if ! grep -qF "PostgreSQL: $taken" "$out/startup.log"; then
    echo "$1 did not keep the data $where, as this test asked it; its output:"
    cat -- "$out/startup.log"
    return 1
  fi
  if [ ! -f "$out/postgres.argv" ]; then
    echo "$script did not start PostgreSQL with the data $where; its output:"
    cat -- "$out/startup.log"
    return 1
  fi
  if [ ! -s "$out/postgres.data" ]; then
    echo "$script started postgres without -D for the data $where"
    return 1
  fi
  local expected_dir=$out/tmp actual_dir
  [ "$branch" != memory ] || expected_dir=$out/shm
  actual_dir=$(<"$out/postgres.data")
  if [[ $actual_dir != "$(realpath -m -- "$expected_dir")/"* ]]; then
    echo "$script passes postgres -D $actual_dir, outside the requested $expected_dir for the data $where"
    return 1
  fi
  if [ -f "$out/initdb.again" ]; then
    echo "$script runs initdb more than once, which this test does not read"
    return 1
  fi
  : >"$to"
  : >"$init"
  if [ -f "$out/initdb.argv" ]; then
    init_settings "$script" "$out" "$to" "$init" || return 1
  fi
  read_env env "$out/postgres.env"
  client_env env "$init"
  [ -z "${env[TZ]+set}" ] || printf 'postgres TZ=%s\0' "${env[TZ]}" >>"$init"
  mapfile -d '' -t argv <"$out/postgres.argv"
  set -- "${argv[@]}"
  while [ "$#" -gt 0 ]; do
    case $1 in
      -D | -p | -c)
        if [ "$#" -lt 2 ]; then
          printf '%s\n' "$script gives postgres ${1@Q} with no value"
          return 1
        fi
        case $1 in
          -D)
            if [ -n "$data" ]; then
              printf '%s\n' "$script gives postgres -D twice, which this test does not read"
              return 1
            fi
            data=$2 ;;
          -c) command+=("$2") ;;
        esac
        shift ;;
      -c?*) command+=("${1#-c}") ;;
      --?*=*) command+=("${1#--}") ;;
      *)
        printf '%s\n' "$script gives postgres the argument ${1@Q}, which this test does not read"
        return 1 ;;
    esac
    shift
  done
  for file in postgresql.conf postgresql.auto.conf; do
    if [ -z "$data" ] || [ ! -f "$out/conf/$file" ]; then
      echo "$script starts postgres on the data directory '${data}', which holds no $file this test can read"
      return 1
    fi
    conf_settings "$out/conf/$file" "$to" || return 1
  done
  if [ -f "$out/auth.changed" ]; then
    printf '%s changed the authentication files from initdb %s:\n' "$script" "$where"
    cat -- "$out/auth.changed"
    return 1
  fi
  [ "${#command[@]}" -eq 0 ] || printf '%s\0' "${command[@]}" >>"$to"
}

init_settings() {
  local script=$1 out=$2 to=$3 init=$4 locale='' encoding='' user='' auth_local=trust auth_host=trust
  local -a argv
  local -A env
  mapfile -d '' -t argv <"$out/initdb.argv"
  set -- "${argv[@]}"
  while [ "$#" -gt 0 ]; do
    case $1 in
      -D | -U | -c | --set | -E)
        if [ "$#" -lt 2 ]; then
          printf '%s\n' "$script gives initdb ${1@Q} with no value"
          return 1
        fi
        case $1 in
          -U) user=$2 ;;
          -E) encoding=$2 ;;
          -c | --set) printf '%s\0' "$2" >>"$to" ;;
        esac
        shift ;;
      --username=*) user=${1#--username=} ;;
      --encoding=*) encoding=${1#--encoding=} ;;
      --set=*) printf '%s\0' "${1#--set=}" >>"$to" ;;
      -c?*) printf '%s\0' "${1#-c}" >>"$to" ;;
      --locale=*) locale=${1#--locale=} ;;
      --auth-local=*) auth_local=${1#--auth-local=} ;;
      --auth-host=*) auth_host=${1#--auth-host=} ;;
      --pwfile=* | --no-sync | --no-instructions) ;;
      *)
        printf '%s\n' "$script gives initdb the argument ${1@Q}, which this test does not read"
        return 1 ;;
    esac
    shift
  done
  read_env env "$out/initdb.env"
  if [ -z "$locale" ]; then
    locale=$(env_locale env "$script's initdb environment") || { printf '%s\n' "$locale"; return 1; }
  fi
  if [ -z "$encoding" ] && [ -n "$locale" ]; then
    encoding=$(locale_encoding "$locale" "$script's initdb") || { printf '%s\n' "$encoding"; return 1; }
  fi
  [ -z "${env[TZ]+set}" ] || printf 'initdb TZ=%s\0' "${env[TZ]}" >>"$init"
  [ -z "$locale" ] || printf 'initdb locale=%s\0' "$locale" >>"$init"
  [ -z "$encoding" ] || printf 'initdb encoding=%s\0' "$encoding" >>"$init"
  [ -z "$user" ] || printf 'initdb user=%s\0' "$user" >>"$init"
  printf 'initdb auth-local=%s\0initdb auth-host=%s\0' "$auth_local" "$auth_host" >>"$init"
}

service_settings() {
  local script=$1 layout=$2 out=$3 to=$3/service.settings init=$3/service.init trace=$3/image file size appended binary
  local -a command
  local -A env init_values
  sidecar_command "$script" "$out" command || return 1
  binary=$(run_sidecar --check-samples "$layout" "$trace" "$samples" "${command[@]}" 2>&1) || { printf '%s\n' "$binary"; return 1; }
  if [ ! -s "$trace/initdb.argv" ] || [ -e "$trace/initdb.again" ]; then
    echo "the service image did not run initdb exactly once on a fresh data directory"
    return 1
  fi
  : >"$to"
  : >"$init"
  init_settings "the service image" "$trace" "$to" "$init" || return 1
  read_env init_values "$init"
  file=$trace/data/pg_hba.conf
  size=$(wc -c <"$samples/pg_hba.conf.sample") || return 1
  if ! cmp -s -n "$size" "$samples/pg_hba.conf.sample" "$file"; then
    echo "the service image changed the pg_hba.conf that initdb wrote"
    return 1
  fi
  appended=$(tail -c "+$((size + 1))" "$file" | awk 'NF && $1 !~ /^#/ { $1 = $1; print }') || return 1
  if [ "$appended" != "host all all all ${init_values[initdb auth-host]}" ]; then
    printf '%s\n' "the service image appended ${appended@Q} to pg_hba.conf; expected a host rule with initdb's ${init_values[initdb auth-host]}"
    return 1
  fi
  if ! cmp -s "$samples/pg_ident.conf.sample" "$trace/data/pg_ident.conf"; then
    echo "the service image changed the pg_ident.conf that initdb wrote"
    return 1
  fi
  read_env env "$trace/postgres.env"
  if [ "${env[PGDATA]-}" != "$trace/data" ]; then
    echo "the service image runs postgres with PGDATA=${env[PGDATA]-unset} after initializing $trace/data"
    return 1
  fi
  client_env env "$init"
  [ -z "${env[TZ]+set}" ] || printf 'postgres TZ=%s\0' "${env[TZ]}" >>"$init"
  for file in postgresql.conf postgresql.auto.conf; do
    if [ ! -f "$trace/data/$file" ]; then
      echo "the service image starts postgres without $file"
      return 1
    fi
    conf_settings "$trace/data/$file" "$to" || return 1
  done
  postgres_options "$trace/postgres.argv" "the service image" "$to" || return 1
}

read_settings() {
  local -n _into=$1
  local file=$2 init=$3 label=$4 setting name
  while IFS= read -r -d '' setting; do
    if [[ ! $setting =~ ^[A-Za-z_][A-Za-z0-9_.-]*= ]]; then
      printf '%s\n' "$label gives postgres the setting ${setting@Q}, which is no <name>=<value>"
      return 1
    fi
    name=${setting%%=*}
    name=${name//-/_}
    _into[${name,,}]=${setting#*=}
  done <"$file"
  while IFS= read -r -d '' setting; do
    _into[${setting%%=*}]=${setting#*=}
  done <"$init"
}

same() {
  local name=$1
  local -n _one=$2 _other=$3
  [ "${_one[$name]+set}" = "${_other[$name]+set}" ] && [ "${_one[$name]-}" = "${_other[$name]-}" ]
}

differs() {
  local name=$1 label=$2 verb=$3 other=$4
  local -n _ours=$5 _theirs=$6
  ! same "$name" "$5" "$6" || return 1
  local ours=${_ours[$name]-nothing} theirs=${_theirs[$name]-nothing}
  [[ $ours != *$'\n'* ]] || ours=${ours@Q}
  [[ $theirs != *$'\n'* ]] || theirs=${theirs@Q}
  printf '%s\n' "$name: $label $verb $ours, and $other $verb $theirs"
}

compare() {
  local wrapper_file=$1 server_file=$2 service_file=$3 image=$4 out=$5 branch name verb other="the service image" differ=0 key
  local -A memory=() disk=() service=()
  mkdir -p "$out" || return 1
  service_settings "$service_file" "$image" "$out" || return 1
  key=$(cat -- "$wrapper_file" "$server_file" <(printf '%s\0' "${@:6}") | sha256sum) || return 1
  key=$work/servers/${key%% *}
  for branch in memory disk; do
    if [ -f "$key/$branch/server.init" ]; then
      mkdir -p "$out/$branch" && cp -- "$key/$branch/server.settings" "$key/$branch/server.init" "$out/$branch/" || return 1
      continue
    fi
    server_settings "$wrapper_file" "$server_file" "$out/$branch" "$branch" "${@:6}" || return 1
    mkdir -p "$key/$branch" && cp -- "$out/$branch/server.settings" "$out/$branch/server.init" "$key/$branch/" || return 1
  done
  read_settings memory "$out/memory/server.settings" "$out/memory/server.init" "$server_file" || return 1
  read_settings disk "$out/disk/server.settings" "$out/disk/server.init" "$server_file" || return 1
  read_settings service "$out/service.settings" "$out/service.init" "$other" || return 1
  printf '%s\n' "${!memory[@]}" "${!disk[@]}" "${!service[@]}" | LC_ALL=C sort -u >"$out/names"
  while IFS= read -r name; do
    [ -n "$name" ] && [ -z "${not_compared[$name]+set}" ] || continue
    case $name in
      initdb\ * | postgres\ *) verb=gives ;;
      *) verb=sets ;;
    esac
    if same "$name" memory disk; then
      differs "$name" "$server_file" "$verb" "$other" memory service && differ=1
    else
      differs "$name" "$server_file, its data in memory," "$verb" "$other" memory service && differ=1
      differs "$name" "$server_file, its data on disk," "$verb" "$other" disk service && differ=1
    fi
  done <"$out/names"
  return "$differ"
}

verdict() {
  agree=true
  said=$(compare "$@") || agree=false
}

server_fixture() {
  local file=$1
  shift
  { echo '#!/usr/bin/env bash'; printf '%s\n' "$@"; } >"$file"
}

init='export TZ=UTC; "$RUNFILES_DIR/bin/initdb" -D "$TEST_TMPDIR/pg" -U postgres -E UTF8 --locale=en_US.utf8 --auth-local=trust --auth-host=scram-sha-256'
launch='exec "$RUNFILES_DIR/$POSTGRES" -D "$TEST_TMPDIR/pg" -p "$PORT" -c pg_textsearch.compress_segments=off'
both='-c max_connections=10 -c shared_preload_libraries=pg_textsearch'

service_fixture() {
  local file=$1
  shift
  printf '%s\n' '#!/usr/bin/env bash' "settings=($*)" 'line=postgres' \
    'for setting in "${settings[@]}"; do line+=" -c $setting"; done' 'echo "$line"' >"$file"
}

for platform in "${!layouts[@]}"; do
  layout=${layouts[$platform]}
  output=$work/platform-$platform
  verdict "$wrapper" "$server_script" "$service_script" "$layout" "$output" "${declared_args[@]}"
  [ -z "$said" ] || printf '%s\n' "$said"
  samples_match=false
  if [ -f "$output/image/samples.checked" ] && [ -f "$output/image/samples.located" ]; then
    samples_match=true
  fi
  check "$layout's PostgreSQL configuration samples match the server archive" "$samples_match"
  check "$layout starts PostgreSQL with the settings of //bazel/postgres:server in memory and on disk" "$agree"
  left_out=true
  if [ ! -s "$output/names" ]; then
    echo "  the settings of the two servers were not read, so which ones they set is unknown"
    left_out=false
  else
    for name in "${!not_compared[@]}"; do
      printf '  not compared: %s (%s)\n' "$name" "${not_compared[$name]}"
      grep -qxF -- "$name" "$output/names" || { echo "  $name: neither server sets it"; left_out=false; }
    done
  fi
  check "and each setting the test leaves out is one that a server sets" "$left_out"
done

image=$work/fixture
fixture_sidecar "$image" "$server" "$samples" 'exec "$@"' LANG=en_US.utf8 TZ=UTC
server_fixture "$work/server.sh" "$init" "$launch -c listen_addresses=127.0.0.1 --MAX-CONNECTIONS=10 -cshared_preload_libraries=pg_textsearch \"\$@\""
service_fixture "$work/service.sh" max_connections=10 shared_preload_libraries=pg_textsearch
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$image" "$work/spellings"
check "a setting agrees whatever the option form, case or dashes of its name" "$agree"

for sample_case in changed linked missing hba elsewhere; do
  mkdir -p "$work/$sample_case-sample/opt/pg/share"
done
cat -- "$samples/postgresql.conf.sample" >"$work/changed-sample/opt/pg/share/postgresql.conf.sample"
printf '\nstatement_timeout = 1s\n' >>"$work/changed-sample/opt/pg/share/postgresql.conf.sample"
cp -- "$samples/postgresql.conf.sample" "$work/linked-sample/opt/pg/share/canonical.conf"
ln -s canonical.conf "$work/linked-sample/opt/pg/share/postgresql.conf.sample"
: >"$work/missing-sample/opt/pg/share/.wh.postgresql.conf.sample"
: >"$work/hba-sample/opt/pg/share/.wh.pg_hba.conf.sample"
mkdir -p "$work/elsewhere-sample/opt/other/bin"
cp -- "$BASH" "$work/elsewhere-sample/opt/other/bin/initdb"
chmod 755 "$work/elsewhere-sample/opt/other/bin/initdb"
fixture_config "$work/elsewhere.json" PATH=/opt/other/bin:/opt/pg/bin:/usr/bin LANG=en_US.utf8 TZ=UTC

fixture_layout "$work/changed-sample-image" "${image}-tree.json" "${image}-tree" "$work/changed-sample"
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/changed-sample-image" "$work/changed-sample-result"
check "an image layer that changes postgresql.conf.sample fails" "$(is "$agree" false)"
check "and names the image sample that differs" "$(contains "$said" "image sample /opt/pg/share/postgresql\\.conf\\.sample differs byte for byte")"

fixture_layout "$work/linked-sample-image" "${image}-tree.json" "${image}-tree" "$work/linked-sample"
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/linked-sample-image" "$work/linked-sample-result"
check "an image whose postgresql.conf.sample links to identical bytes agrees" "$agree"

fixture_layout "$work/missing-sample-image" "${image}-tree.json" "${image}-tree" "$work/missing-sample"
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/missing-sample-image" "$work/missing-sample-result"
check "an image without postgresql.conf.sample fails" "$(is "$agree" false)"
check "and names the missing sample" "$(contains "$said" 'the image holds no postgresql\.conf\.sample$')"

fixture_layout "$work/hba-sample-image" "${image}-tree.json" "${image}-tree" "$work/hba-sample"
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/hba-sample-image" "$work/hba-sample-result"
check "an image without pg_hba.conf.sample where its initdb reads it fails, as initdb does" "$(is "$agree" false)"
check "and names the sample and where initdb reads it" "$(contains "$said" 'the image holds no pg_hba\.conf\.sample at /opt/pg/share/pg_hba\.conf\.sample, where its initdb /opt/pg/bin/initdb reads it$')"

fixture_layout "$work/elsewhere-sample-image" "$work/elsewhere.json" "${image}-tree" "$work/elsewhere-sample"
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/elsewhere-sample-image" "$work/elsewhere-sample-result"
check "an image whose PATH finds an initdb apart from its postgres fails, as that initdb reads other samples" "$(is "$agree" false)"
check "and names both programs" "$(contains "$said" 'runs initdb from /opt/other/bin/initdb, .* and postgres from /opt/pg/bin/postgres')"

mkdir -p "$work/linked-initdb/opt/pg/bin" "$work/away-initdb/opt/pg/bin" "$work/away-initdb/opt/other/bin"
cp -- "$BASH" "$work/linked-initdb/opt/pg/bin/initdb-18"
ln -s initdb-18 "$work/linked-initdb/opt/pg/bin/initdb"
cp -- "$BASH" "$work/away-initdb/opt/other/bin/initdb"
ln -s ../../other/bin/initdb "$work/away-initdb/opt/pg/bin/initdb"
chmod 755 "$work/linked-initdb/opt/pg/bin/initdb-18" "$work/away-initdb/opt/other/bin/initdb"

fixture_layout "$work/linked-initdb-image" "${image}-tree.json" "${image}-tree" "$work/linked-initdb"
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/linked-initdb-image" "$work/linked-initdb-result"
check "an image whose initdb links to a program beside its postgres agrees, as initdb finds its samples through the link" "$agree"

fixture_layout "$work/away-initdb-image" "${image}-tree.json" "${image}-tree" "$work/away-initdb"
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/away-initdb-image" "$work/away-initdb-result"
check "an image whose initdb links to a program in another directory fails, as that initdb reads other samples" "$(is "$agree" false)"
check "and names where the link leads" "$(contains "$said" 'runs initdb from /opt/other/bin/initdb, .* and postgres from /opt/pg/bin/postgres')"

service_fixture "$work/fewer.sh" max_connections=7 shared_preload_libraries=pg_textsearch
verdict "$wrapper" "$work/server.sh" "$work/fewer.sh" "$image" "$work/fewer"
check "a service list with another max_connections differs" "$(is "$agree" false)"
check "and the difference names max_connections" "$(contains "$said" '^max_connections: .* sets 10, and .* sets 7$')"

fixture_sidecar "$work/preload-image" "$server" "$samples" 'exec "$@" -c shared_preload_libraries=pg_stat_statements' LANG=en_US.utf8 TZ=UTC
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/preload-image" "$work/preload"
check "a service entrypoint that changes the preload differs" "$(is "$agree" false)"
check "and the difference names the image's preload" "$(contains "$said" '^shared_preload_libraries: .* sets pg_textsearch, and .* sets pg_stat_statements$')"

service_fixture "$work/timeout.sh" max_connections=10 shared_preload_libraries=pg_textsearch statement_timeout=1s
verdict "$wrapper" "$work/server.sh" "$work/timeout.sh" "$image" "$work/timeout"
check "a setting only the service list sets differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^statement_timeout: .* sets nothing, and .* sets 1s$')"

service_fixture "$work/capitals.sh" MAX_CONNECTIONS=10 shared_preload_libraries=pg_textsearch
verdict "$wrapper" "$work/server.sh" "$work/capitals.sh" "$image" "$work/capitals"
check "a MAX_CONNECTIONS in capitals fails, as legion-remote-test reads no max_connections from it" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'holds no max_connections=<digits> that legion-remote-test reads')"

service_fixture "$work/doubled.sh" max_connections=10 shared_preload_libraries=pg_textsearch max_connections=10
verdict "$wrapper" "$work/server.sh" "$work/doubled.sh" "$image" "$work/doubled"
check "a service list that names a setting twice fails" "$(is "$agree" false)"
check "and says which" "$(contains "$said" 'names max_connections twice')"

sed -E 's/-c max_wal_size=128MB/& -c work_mem=32MB/' "$wrapper" >"$work/wrapper-memory.sh"
verdict "$work/wrapper-memory.sh" "$work/server.sh" "$work/service.sh" "$image" "$work/wrapper-memory"
check "a setting pg_server_in_memory.sh adds where it keeps the data in memory differs" "$(is "$agree" false)"
check "and the difference names it and where the data is" "$(contains "$said" '^work_mem: .*, its data in memory, sets 32MB, and .* sets nothing$')"

sed -E 's/^  exec "\$launcher" "\$@"$/  exec "$launcher" -c work_mem=32MB "$@"/' "$wrapper" >"$work/wrapper-disk.sh"
verdict "$work/wrapper-disk.sh" "$work/server.sh" "$work/service.sh" "$image" "$work/wrapper-disk"
check "a setting pg_server_in_memory.sh adds where it keeps the data on disk differs" "$(is "$agree" false)"
check "and the difference names it and where the data is" "$(contains "$said" '^work_mem: .*, its data on disk, sets 32MB, and .* sets nothing$')"

sed -E 's/^  take_memory$/  reason=disk/' "$wrapper" >"$work/wrapper-no-memory.sh"
verdict "$work/wrapper-no-memory.sh" "$work/server.sh" "$work/service.sh" "$image" "$work/wrapper-no-memory"
check "a control: a pg_server_in_memory.sh that never keeps the data in memory fails, as the test then reads one of its two ways" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'did not keep the data in memory')"

sed -E 's|export TEST_TMPDIR=\$memory |export TEST_TMPDIR="$SETTINGS_TEST_OUT/tmp" |' "$wrapper" >"$work/memory-on-disk.sh"
verdict "$work/memory-on-disk.sh" "$work/server.sh" "$work/service.sh" "$image" "$work/memory-on-disk"
check "a wrapper that logs memory but sends postgres to disk fails" "$(is "$agree" false)"
check "and names the data directory argument" "$(contains "$said" 'passes postgres -D .* outside the requested .* for the data in memory$')"

sed -E 's|^  exec "\$launcher" "\$@"$|  export TEST_TMPDIR="$PG_SHM"\n  exec "$launcher" "$@"|' "$wrapper" >"$work/disk-in-memory.sh"
verdict "$work/disk-in-memory.sh" "$work/server.sh" "$work/service.sh" "$image" "$work/disk-in-memory"
check "a wrapper that logs disk but sends postgres to memory fails" "$(is "$agree" false)"
check "and names the data directory argument" "$(contains "$said" 'passes postgres -D .* outside the requested .* for the data on disk$')"

server_fixture "$work/set.sh" 'set -- --jit=off "$@"' "$init" "$launch $both \"\$@\""
verdict "$wrapper" "$work/set.sh" "$work/service.sh" "$image" "$work/set"
check "a setting the server script adds to its arguments before the launch differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^jit: .* sets off, and .* sets nothing$')"

server_fixture "$work/newline.sh" "$init" "$launch -c \"\$(printf 'max_connections=10\\nshared_preload_libraries=pg_textsearch')\""
verdict "$wrapper" "$work/newline.sh" "$work/service.sh" "$image" "$work/newline"
check "a value that holds a line break is one setting, not two, so it differs" "$(is "$agree" false)"
expected_newline="max_connections: $work/newline.sh sets \$'10\\nshared_preload_libraries=pg_textsearch', and the service image sets 10"
check "and the difference prints the entire value with the line break escaped" "$(is "$(grep -xF -- "$expected_newline" <<<"$said")" "$expected_newline")"

server_fixture "$work/initdb.sh" "$init -c work_mem=1MB" "$launch $both"
verdict "$wrapper" "$work/initdb.sh" "$work/service.sh" "$image" "$work/initdb"
check "a setting the server's initdb writes to its configuration differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^work_mem: .* sets 1MB, and .* sets nothing$')"

server_fixture "$work/default.sh" "$init" 'sed -i "s/^#statement_timeout = 0.*/statement_timeout = 1s/" "$TEST_TMPDIR/pg/postgresql.conf"' "$launch $both"
verdict "$wrapper" "$work/default.sh" "$work/service.sh" "$image" "$work/default"
check "a server that activates a commented default in postgresql.conf differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^statement_timeout: .* sets 1s, and .* sets nothing$')"

server_fixture "$work/auto.sh" "$init" "printf \"statement_timeout = '1s'  # quoted\\n\" >>\"\$TEST_TMPDIR/pg/postgresql.auto.conf\"" "$launch $both"
verdict "$wrapper" "$work/auto.sh" "$work/service.sh" "$image" "$work/auto"
check "a quoted setting the server script writes to postgresql.auto.conf differs" "$(is "$agree" false)"
check "and the difference names it with its value" "$(contains "$said" '^statement_timeout: .* sets 1s, and .* sets nothing$')"

server_fixture "$work/outranked.sh" "$init" "printf 'max_connections = 7\\n' >>\"\$TEST_TMPDIR/pg/postgresql.conf\"" "$launch $both"
verdict "$wrapper" "$work/outranked.sh" "$work/service.sh" "$image" "$work/outranked"
check "a command-line setting outranks the one postgresql.conf holds, as in PostgreSQL" "$agree"

server_fixture "$work/include.sh" "$init" "printf 'include = other.conf\\n' >>\"\$TEST_TMPDIR/pg/postgresql.conf\"" "$launch $both"
verdict "$wrapper" "$work/include.sh" "$work/service.sh" "$image" "$work/include"
check "a line of postgresql.conf the test does not read fails" "$(is "$agree" false)"
check "and says which" "$(contains "$said" "holds the line 'include = other.conf'")"

server_fixture "$work/lc-time.sh" "$init --lc-time=C" "$launch $both"
verdict "$wrapper" "$work/lc-time.sh" "$work/service.sh" "$image" "$work/lc-time"
check "an initdb argument the test does not read fails" "$(is "$agree" false)"
check "and says which" "$(contains "$said" "gives initdb the argument '--lc-time=C'")"

server_fixture "$work/latin1.sh" "${init/-E UTF8/-E LATIN1}" "$launch $both"
verdict "$wrapper" "$work/latin1.sh" "$work/service.sh" "$image" "$work/latin1"
check "an initdb encoding other than the service image's differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^initdb encoding: .* gives LATIN1, and the service image gives UTF8$')"

server_fixture "$work/trust.sh" "${init/--auth-host=scram-sha-256/--auth-host=trust}" "$launch $both"
verdict "$wrapper" "$work/trust.sh" "$work/service.sh" "$image" "$work/trust"
check "an initdb host authentication other than the service's differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^initdb auth-host: .* gives trust, and the service image gives scram-sha-256$')"

server_fixture "$work/pg-hba.sh" "$init" "printf 'host all all 127.0.0.1/32 reject\\n' >\"\$TEST_TMPDIR/pg/pg_hba.conf\"" "$launch $both"
verdict "$wrapper" "$work/pg-hba.sh" "$work/service.sh" "$image" "$work/pg-hba"
check "a server script that changes pg_hba.conf after initdb differs" "$(is "$agree" false)"
check "and names the changed file" "$(contains "$said" '^pg_hba.conf$')"

server_fixture "$work/user.sh" "${init/-U postgres/-U legion}" "$launch $both"
verdict "$wrapper" "$work/user.sh" "$work/service.sh" "$image" "$work/user"
check "an initdb superuser other than the service's differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^initdb user: .* gives legion, and the service image gives postgres$')"

sed -E 's/^export TZ=UTC$/export TZ=Asia\/Tokyo/' "$server_script" >"$work/tokyo.sh"
verdict "$wrapper" "$work/tokyo.sh" "$work/service.sh" "$image" "$work/tokyo"
check "a TZ in which pg_server.sh runs initdb other than the service image's differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^initdb TZ: .* gives Asia/Tokyo, and the service image gives UTC$')"

server_fixture "$work/locale.sh" "${init/--locale=en_US.utf8/--locale=C.utf8}" "$launch $both"
verdict "$wrapper" "$work/locale.sh" "$work/service.sh" "$image" "$work/locale"
check "an initdb locale other than the service image's differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^initdb locale: .* gives C.utf8, and the service image gives en_US.utf8$')"

server_fixture "$work/datestyle.sh" "$init" 'export PGDATESTYLE=German' "$launch $both"
verdict "$wrapper" "$work/datestyle.sh" "$work/service.sh" "$image" "$work/datestyle"
check "a PGDATESTYLE the server script gives postgres differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^postgres PGDATESTYLE: .* gives German, and the service image gives nothing$')"

fixture_sidecar "$work/no-tz-image" "$server" "$samples" 'exec "$@"' LANG=en_US.utf8
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/no-tz-image" "$work/no-tz"
check "a service image that sets no TZ, whose initdb takes the zone of its /etc/localtime, differs" "$(is "$agree" false)"
check "and the difference names it" "$(contains "$said" '^initdb TZ: .* gives UTC, and the service image gives nothing$')"

fixture_sidecar "$work/lc-ctype-image" "$server" "$samples" 'exec "$@"' LANG=en_US.utf8 LC_CTYPE=C.utf8 TZ=UTC
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/lc-ctype-image" "$work/lc-ctype"
check "a service image locale variable the test does not read fails" "$(is "$agree" false)"
check "and says which" "$(contains "$said" 'sets LC_CTYPE, which this test does not read')"

fixture_sidecar "$work/empty-locale-image" "$server" "$samples" 'exec "$@"' LANG=en_US.utf8 LC_ALL= LC_CTYPE= TZ=UTC
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/empty-locale-image" "$work/empty-locale"
check "empty locale overrides leave the service image's LANG in effect" "$agree"

fixture_sidecar "$work/bash-syntax-image" "$server" "$samples" $'flags=(-c fsync=off)\nexec "$@"' LANG=en_US.utf8 TZ=UTC
verdict "$wrapper" "$work/server.sh" "$work/service.sh" "$work/bash-syntax-image" "$work/bash-syntax"
check "a /bin/sh entrypoint with bash syntax fails, as a POSIX sh cannot parse it, though the test runs it with bash" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'runs under /bin/sh, and busybox sh -n refuses its syntax')"

server_fixture "$work/twice.sh" "$init" "$init -c work_mem=1MB" "$launch $both"
verdict "$wrapper" "$work/twice.sh" "$work/service.sh" "$image" "$work/twice"
check "a server script that runs initdb twice fails" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'runs initdb more than once')"

server_fixture "$work/no-initdb.sh" "$launch $both"
verdict "$wrapper" "$work/no-initdb.sh" "$work/service.sh" "$image" "$work/no-initdb"
check "a server script that starts postgres on a data directory without postgresql.conf fails" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'holds no postgresql.conf')"

server_fixture "$work/terse.sh" "$init" "$launch $both -c log_error_verbosity=terse"
verdict "$wrapper" "$work/terse.sh" "$work/service.sh" "$image" "$work/terse"
check "a setting the test leaves out, set by the server alone, does not differ" "$agree"

server_fixture "$work/buffers.sh" "$init" "$launch -B 128MB $both"
verdict "$wrapper" "$work/buffers.sh" "$work/service.sh" "$image" "$work/buffers"
check "a postgres argument the test does not read fails" "$(is "$agree" false)"
check "and says which" "$(contains "$said" "the argument '-B'")"

server_fixture "$work/no-launch.sh" 'exit 0'
verdict "$wrapper" "$work/no-launch.sh" "$work/service.sh" "$image" "$work/no-launch"
check "a server script that does not start postgres fails" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'did not start PostgreSQL')"

service_fixture "$work/empty.sh"
verdict "$wrapper" "$work/server.sh" "$work/empty.sh" "$image" "$work/empty"
check "an empty settings=() line fails, as legion-remote-test refuses it" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'holds no max_connections=<digits> that legion-remote-test reads')"

sed -E 's/^settings=\((.*)\)$/settings=(\n  \1\n)/' "$work/service.sh" >"$work/lines.sh"
verdict "$wrapper" "$work/server.sh" "$work/lines.sh" "$image" "$work/lines"
check "a settings=(...) list over several lines fails, as legion-remote-test refuses it" "$(is "$agree" false)"
check "and says so" "$(contains "$said" 'holds 0 lines settings=')"

sed -E 's/^(settings=\(.*\))$/\1\nsettings+=(jit=off)/' "$work/service.sh" >"$work/added.sh"
verdict "$wrapper" "$work/server.sh" "$work/added.sh" "$image" "$work/added"
check "a --command that prints other settings than the settings=(...) line fails" "$(is "$agree" false)"
check "and says so" "$(is "$said" "$work/added.sh --command exited 0 and did not print exactly its settings=(...) line followed by one newline")"

sed -E 's/^(settings=\(.*\))$/\1\ntrap echo EXIT/' "$work/service.sh" >"$work/trailing.sh"
verdict "$wrapper" "$work/server.sh" "$work/trailing.sh" "$image" "$work/trailing"
check "a --command that prints a line after its command line fails" "$(is "$agree" false)"
check "and says so" "$(is "$said" "$work/trailing.sh --command exited 0 and did not print exactly its settings=(...) line followed by one newline")"

sed -E 's/^echo "\$line"$/printf "%s\\0\\n" "$line"/' "$work/service.sh" >"$work/nul.sh"
verdict "$wrapper" "$work/server.sh" "$work/nul.sh" "$image" "$work/nul"
check "a --command that prints a NUL byte fails" "$(is "$agree" false)"
check "and says so" "$(is "$said" "$work/nul.sh --command exited 0 and did not print exactly its settings=(...) line followed by one newline")"

verdict "$wrapper" "$work/server.sh" "$work/unreadable.sh" "$image" "$work/unreadable"
check "a service settings script that cannot be read fails" "$(is "$agree" false)"
check "and names the script it could not read" "$(is "$said" "could not read the settings=(...) line from $work/unreadable.sh")"

summary "//bazel/postgres:server and CI's PostgreSQL sidecars start PostgreSQL with the same settings for what a test sees"
