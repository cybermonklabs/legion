#!/usr/bin/env bash
# The CI Postgres read-back and the runner-safe encoding of a revision's malformed command.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/postgres-service-settings.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir -p "$work/bin"
cat > "$work/bin/docker" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$FAKE_DOCKER_LOG"
case $1 in
  exec)
    [ "${FAKE_DOCKER_FAIL:-}" != exec ] || { echo "Error response from daemon: container $2 is not running" >&2; exit 1; }
    [ "$3 $4 $5 $6 $7 $8" = "psql -U postgres -XAt -v ON_ERROR_STOP=1" ] || { echo "fake docker: unexpected exec: $*" >&2; exit 2; }
    shift 8
    lines=()
    while [ "$#" -gt 0 ]; do
      [ "$1" = -c ] || { echo "fake docker: expected -c, got $1" >&2; exit 2; }
      setting=${2#show }
      case $setting in
        fsync | full_page_writes | synchronous_commit) value=off ;;
        max_connections) value=1055 ;;
        max_prepared_transactions) value=10 ;;
        pg_textsearch.compress_segments) value=off ;;
        shared_memory_size) value=171MB ;;
        *) echo "fake docker: no setting $setting" >&2; exit 2 ;;
      esac
      for pair in ${FAKE_PG_VALUES:-}; do
        [ "${pair%%=*}" != "$setting" ] || value=${pair#*=}
      done
      lines+=("$value")
      shift 2
    done
    printf '%s\n' "${lines[@]:0:${FAKE_PG_LINES:-${#lines[@]}}}"
    ;;
  inspect)
    [ "${FAKE_DOCKER_FAIL:-}" != inspect ] || { echo "Error: No such object: $4" >&2; exit 1; }
    [ "$#" -eq 4 ] || { echo "fake docker: unexpected inspect: $*" >&2; exit 2; }
    case "$2 $3" in
      "--format {{.HostConfig.ShmSize}}")
        if [ "$4" = c0ffee ]; then echo "${FAKE_SHM:-1073741824}"; else echo 67108864; fi ;;
      "--format {{json .HostConfig.Tmpfs}}") echo "${FAKE_TMPFS:-null}" ;;
      *) echo "fake docker: unexpected inspect: $*" >&2; exit 2 ;;
    esac
    ;;
  *) echo "fake docker: unexpected call: $*" >&2; exit 2 ;;
esac
EOF
chmod +x "$work/bin/docker"

# run_script <script> [VAR=value ...] -- <arguments>: that script under the fake docker, with
# WORKFLOW_REPOSITORY and WORKFLOW_SHA unset unless a VAR=value sets them, its output and status
# in $out and $status, and what it asked docker in $calls.
run_script() {
  local under_test=$1 env=()
  shift
  while [ "$1" != -- ]; do
    env+=("$1")
    shift
  done
  shift
  : > "$work/docker.log"
  set +e
  out=$(env -u WORKFLOW_REPOSITORY -u WORKFLOW_SHA -u DATA_TMPFS PATH="$work/bin:$PATH" FAKE_DOCKER_LOG="$work/docker.log" \
    "${env[@]}" "$under_test" "$@" 2>&1)
  status=$?
  set -e
  calls=$(cat "$work/docker.log")
}

# run [VAR=value ...] -- <arguments>: run_script with the script beside this file.
run() { run_script "$script" "$@"; }

all="fsync=off full_page_writes=off synchronous_commit=off max_connections=1055 max_prepared_transactions=10 pg_textsearch.compress_segments=off shm_size=1073741824"

echo "case: --command prints the server's command line"
run -- --command
check "exits 0" "$(is "$status" 0)"
check "prints postgres and one -c per setting, in the read-back's order" \
  "$(is "$out" "postgres -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1055 -c max_prepared_transactions=10 -c pg_textsearch.compress_segments=off")"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a server on every setting, with a 1 GiB /dev/shm"
run -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "first names the list it holds the server to" \
  "$(contains "$out" '^postgres: no workflow revision given, so the settings list of ')"
check "then prints the service, the container, each value as read and the shared memory it costs" \
  "$(is "$(sed 1d <<<"$out")" "postgres: c0ffee: $all (shared_memory_size=171MB)")"
check "reads every setting in one docker exec, and the shm size in one docker inspect" \
  "$(is "$(grep -c '' <<<"$calls")" 2)"
check "asks the named container with show" \
  "$(contains "$calls" '^exec c0ffee psql -U postgres -XAt -v ON_ERROR_STOP=1 -c show fsync .* -c show max_prepared_transactions -c show pg_textsearch.compress_segments -c show shared_memory_size$')"
check "and inspects that container's /dev/shm" \
  "$(contains "$calls" '^inspect --format {{.HostConfig.ShmSize}} c0ffee$')"

echo "case: a server on the image's default for one setting"
run FAKE_PG_VALUES=fsync=on -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the setting, what it read and what it wants" \
  "$(contains "$out" '^::error::the Postgres service postgres reports fsync=on, not off$')"
check "and prints what it read" "$(contains "$out" '^postgres: c0ffee: fsync=on full_page_writes=off ')"

echo "case: a server on the image's default for full_page_writes"
run FAKE_PG_VALUES=full_page_writes=on -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the setting, what it read and what it wants" \
  "$(contains "$out" '^::error::the Postgres service postgres reports full_page_writes=on, not off$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a server whose command: line leaves out synchronous_commit, so it reports synchronous_commit=on"
run FAKE_PG_VALUES=synchronous_commit=on -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the setting, what it read and what it wants" \
  "$(contains "$out" '^::error::the Postgres service postgres reports synchronous_commit=on, not off$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a server whose command: line leaves out pg_textsearch.compress_segments, so it compresses segments"
run FAKE_PG_VALUES=pg_textsearch.compress_segments=on -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the setting, what it read and what it wants" \
  "$(contains "$out" '^::error::the Postgres service postgres reports pg_textsearch.compress_segments=on, not off$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a server off two settings, as a service with no command: line runs"
run FAKE_PG_VALUES="max_connections=100 max_prepared_transactions=0" -- c0ffee db
check "exits 1" "$(is "$status" 1)"
check "names the first" "$(contains "$out" '^::error::the Postgres service db reports max_connections=100, not 1055$')"
check "names the second" "$(contains "$out" '^::error::the Postgres service db reports max_prepared_transactions=0, not 10$')"
check "and no value that is as asked" "$(is "$(grep -c '::error::' <<<"$out")" 2)"

echo "case: a container with docker's default /dev/shm"
run FAKE_SHM=67108864 -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, what it read and what it wants" \
  "$(contains "$out" '^::error::the Postgres service postgres has a /dev/shm of 67108864 bytes, not 1073741824 (--shm-size=1g)$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a step that names the data directory's tmpfs, on a container that mounts it"
run DATA_TMPFS=/var/lib/postgresql 'FAKE_TMPFS={"/var/lib/postgresql":"rw,size=4g"}' -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "prints the tmpfs it read after the /dev/shm" \
  "$(is "$(sed 1d <<<"$out")" "postgres: c0ffee: $all data_tmpfs=/var/lib/postgresql (shared_memory_size=171MB)")"
check "and inspects that container's tmpfs mounts" \
  "$(contains "$calls" '^inspect --format {{json .HostConfig.Tmpfs}} c0ffee$')"

echo "case: a step that names the data directory's tmpfs, on a container that mounts none"
run DATA_TMPFS=/var/lib/postgresql -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the directory and what docker reported" \
  "$(contains "$out" '^::error::the Postgres service postgres has no tmpfs at /var/lib/postgresql (--tmpfs /var/lib/postgresql); docker reports null$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a step that names the data directory's tmpfs, on a container that mounts another"
run DATA_TMPFS=/var/lib/postgresql 'FAKE_TMPFS={"/tmp":"rw"}' -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names what docker reported" \
  "$(contains "$out" '^::error::the Postgres service postgres has no tmpfs at /var/lib/postgresql (--tmpfs /var/lib/postgresql); docker reports {"/tmp":"rw"}$')"

echo "case: a step that names no tmpfs"
run 'FAKE_TMPFS={"/var/lib/postgresql":"rw,size=4g"}' -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "asks docker about no tmpfs" "$(is "$(contains "$calls" 'HostConfig.Tmpfs')" false)"

echo "case: a docker exec that fails"
run FAKE_DOCKER_FAIL=exec -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service and the container" \
  "$(contains "$out" '^::error::postgres: docker exec into c0ffee could not read the server.s settings$')"
check "stops there, printing no read-back line" "$(is "$(contains "$out" '^postgres: c0ffee:')" false)"

echo "case: an answer with a line missing"
run FAKE_PG_LINES=3 -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "says how many lines it read for how many settings" \
  "$(contains "$out" '^::error::postgres: the server in c0ffee answered 3 lines for 7 settings')"
check "prints no read-back line" "$(is "$(contains "$out" '^postgres: c0ffee:')" false)"

echo "case: a docker inspect that fails"
run FAKE_DOCKER_FAIL=inspect -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service and the container" \
  "$(contains "$out" '^::error::postgres: docker inspect could not read the shared memory size of c0ffee$')"

echo "case: an empty container id, a service the job does not declare"
run -- "" postgres_events
check "exits 1" "$(is "$status" 1)"
check "names the service and says why the id is empty" \
  "$(contains "$out" '^::error::postgres_events: the container id is empty')"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a call with other than two arguments"
run -- c0ffee
check "one argument exits 1" "$(is "$status" 1)"
check "and says how it is called" "$(contains "$out" 'takes --command, or two arguments, the service.s')"
run -- c0ffee postgres extra
check "three arguments exit 1" "$(is "$status" 1)"
check "and say how it is called" "$(contains "$out" 'takes --command, or two arguments, the service.s')"
check "and ask docker nothing" "$(is "$calls" "")"
run -- c0ffee postgres cybermonklabs/legion 0123456789abcdef0123456789abcdef01234567
check "four arguments, the revision as the last two, exit 1" "$(is "$status" 1)"
check "and say how it is called, the revision in WORKFLOW_REPOSITORY and WORKFLOW_SHA" \
  "$(contains "$out" 'takes --command, or two arguments, the service.s .* in WORKFLOW_REPOSITORY and WORKFLOW_SHA, or neither\.')"
check "and ask docker nothing" "$(is "$calls" "")"
run -- c0ffee postgres cybermonklabs/legion 0123456789abcdef0123456789abcdef01234567 extra
check "five arguments exit 1" "$(is "$status" 1)"
check "and say how it is called" "$(contains "$out" 'takes --command, or two arguments, the service.s')"
check "and ask docker nothing" "$(is "$calls" "")"
run -- --command extra
check "--command with an argument exits 1" "$(is "$status" 1)"
check "and says how it is called" "$(contains "$out" 'takes --command, or two arguments, the service.s')"
check "and asks docker nothing" "$(is "$calls" "")"
run -- c0ffee ""
check "an empty service id exits 1" "$(is "$status" 1)"
check "asks docker nothing" "$(is "$calls" "")"

# The revision cases' fixtures. fixture_git is git with the machine's own config left out, as
# the script's runs below have it.
isolated=(GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1)
fixture_git() {
  env "${isolated[@]}" git -c user.name=fixture -c user.email=fixture@example.invalid \
    -c init.defaultBranch=main "$@"
}
# fixture_broken <what>: a fixture that is not what the cases below assume, so none could pass or
# fail for the reason it names.
fixture_broken() {
  echo "FAIL: the fixture: $*"
  exit 1
}

source_repo=$work/source
copy_in_source=$source_repo/.github/scripts/postgres-service-settings.sh
mkdir -p "$source_repo/.github/scripts"
fixture_git init -q "$source_repo"
cp "$script" "$copy_in_source"
ln -s "$script_dir/ci-log-command.sh" "$source_repo/.github/scripts/ci-log-command.sh"
ln -s "$script_dir/ci-log-command" "$source_repo/.github/scripts/ci-log-command"
ln -s "$script_dir/ci-log-guard.sh" "$source_repo/.github/scripts/ci-log-guard.sh"
fixture_git -C "$source_repo" add .github/scripts
fixture_git -C "$source_repo" commit -q -m A
rev_a=$(fixture_git -C "$source_repo" rev-parse HEAD)
self=.github/scripts/postgres-service-settings.sh
revision() {
  fixture_git -C "$source_repo" checkout -q -b "$1" "$rev_a"
  printf '#!/usr/bin/env bash\n%s\n' "$2" > "$copy_in_source"
  fixture_git -C "$source_repo" commit -q -a -m "$1"
  fixture_git -C "$source_repo" rev-parse HEAD
}
rev_two_lines=$(revision two-lines "echo 'postgres -c fsync=off'; echo 'postgres -c full_page_writes=off'")
rev_carriage=$(revision carriage "printf 'postgres -c\rfsync=off\n'")
fixture_git -C "$source_repo" checkout -q main
server=$work/server/cybermonklabs/legion
fixture_git clone -q --bare "$source_repo" "$server"
fixture_git -C "$server" config uploadpack.allowReachableSHA1InWant true
fixture_git -C "$server" config uploadpack.allowFilter true
fixture_git clone -q --depth=1 --no-tags --single-branch --branch main "file://$server" "$work/checkout"
[ "$(fixture_git -C "$work/checkout" rev-parse HEAD)" = "$rev_a" ] || fixture_broken 'checkout is not at A'
[ "$(fixture_git -C "$work/checkout" rev-parse --is-shallow-repository)" = true ] || fixture_broken 'checkout is not shallow'

# The runner splits physical lines before it decodes command data.
check_revision_command() {
  local sha=$1 printed=$2 commands order message value
  : > "$work/docker.log"
  status=0
  env -u WORKFLOW_REPOSITORY -u WORKFLOW_SHA -u DATA_TMPFS \
    PATH="$work/bin:$PATH" FAKE_DOCKER_LOG="$work/docker.log" "${isolated[@]}" \
    "GIT_CEILING_DIRECTORIES=$work" "GITHUB_SERVER_URL=file://$work/server" \
    WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$sha" \
    "$work/checkout/$self" c0ffee postgres > "$work/stdout" 2> "$work/stderr" || status=$?
  check 'exits 1' "$(is "$status" 1)"
  check 'asks docker nothing' "$(is "$(cat "$work/docker.log")" '')"
  commands=$(python3 "$script_dir/ci-log-parse.py" "$work/stdout" "$work/stderr")
  for order in per-stream stderr-first stdout-first stdout-in-block; do
    check "$order: the runner receives exactly one error" \
      "$(is "$(awk -F'\t' -v order="$order" '$1 == order { print $3 }' <<<"$commands")" error)"
  done
  message=$(awk -F'\t' '$1 == "per-stream" && $3 == "error" { print $4 }' <<<"$commands")
  value=${message//\%0D/$'\r'}
  value=${value//\%0A/$'\n'}
  value=${value//\%25/%}
  check 'the decoded diagnostic keeps the revision and its whole malformed command' \
    "$(is "$value" "postgres: $self --command at the workflow revision cybermonklabs/legion@$sha printed '$printed', not postgres and one or more -c <name>=<value>")"
}

echo "case: a revision whose copy prints two lines with --command"
check_revision_command "$rev_two_lines" $'postgres -c fsync=off\npostgres -c full_page_writes=off'

echo "case: a revision whose copy prints a carriage return with --command, which ends a line for the runner too"
check_revision_command "$rev_carriage" $'postgres -c\rfsync=off'

summary "postgres-service-settings.sh"
