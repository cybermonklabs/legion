#!/usr/bin/env bash
# Tests for `postgres-service-settings.sh`: the command line every CI Postgres service starts with,
# and the read-back of it from the running server that each such job's "Read the service's
# settings back" step runs. --command prints the line; a server on every setting of its
# container's command line, with a 1 GiB /dev/shm, passes and prints what it read, and says so in a
# notice where that command line's settings are not the script's; a server off any of them fails
# the step, naming the service and every value that is off; a container on the image's default
# command, a read docker cannot make, an empty container id and a wrong call each fail it by name.
#
# Each case runs the real script with a fake `docker` first on PATH, which records every call. It
# answers the script's `docker inspect --format <template> <id>`, whose template prints
# HostConfig.ShmSize and then each word of Config.Cmd, each on a line of its own, as docker does:
# 1073741824 for the container c0ffee (unless FAKE_SHM says otherwise) and docker's default of
# 67108864 for any other, so an inspect of the wrong container fails as it would on a runner; then
# each word of FAKE_CMD, the container's command line, whose default is the script's --command
# line; then the newline docker writes after the template's output. It answers `docker exec <id>
# psql -U postgres -XAt -v ON_ERROR_STOP=1 -c "show <a>" -c "show <b>" ...` with one line per
# `show`: the value FAKE_CMD's `-c <a>=<value>` asks for unless FAKE_PG_VALUES names another, and
# 171MB for shared_memory_size; it refuses a `show` of a setting FAKE_CMD does not name.
# FAKE_DOCKER_FAIL=exec or =inspect makes that call fail, and FAKE_PG_LINES=<n> keeps only the
# first n lines of the exec's answer.
#
# Run from anywhere: .github/scripts/postgres-service-settings.test.sh
# CI runs it in ci.yaml's test job.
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
read -ra words <<<"${FAKE_CMD-}"
case $1 in
  exec)
    [ "${FAKE_DOCKER_FAIL:-}" != exec ] || { echo "Error response from daemon: container $2 is not running" >&2; exit 1; }
    [ "$3 $4 $5 $6 $7 $8" = "psql -U postgres -XAt -v ON_ERROR_STOP=1" ] || { echo "fake docker: unexpected exec: $*" >&2; exit 2; }
    shift 8
    lines=()
    while [ "$#" -gt 0 ]; do
      [ "$1" = -c ] || { echo "fake docker: expected -c, got $1" >&2; exit 2; }
      setting=${2#show }
      found=false
      if [ "$setting" = shared_memory_size ]; then
        value=171MB
        found=true
      fi
      for ((index = 1; index < ${#words[@]}; index++)); do
        if [ "${words[index - 1]}" = -c ] && [ "${words[index]%%=*}" = "$setting" ]; then
          value=${words[index]#*=}
          found=true
        fi
      done
      [ "$found" = true ] || { echo "fake docker: no setting $setting" >&2; exit 2; }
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
    [ "$#" -eq 4 ] && [ "$2 $3" = "--format {{println .HostConfig.ShmSize}}{{range .Config.Cmd}}{{println .}}{{end}}" ] || { echo "fake docker: unexpected inspect: $*" >&2; exit 2; }
    if [ "$4" = c0ffee ]; then echo "${FAKE_SHM:-1073741824}"; else echo 67108864; fi
    [ "${#words[@]}" -eq 0 ] || printf '%s\n' "${words[@]}"
    echo
    ;;
  *) echo "fake docker: unexpected call: $*" >&2; exit 2 ;;
esac
EOF
chmod +x "$work/bin/docker"

# The fake container's command line unless a case names another: the script's own --command line.
command_line=$("$script" --command)

# run [VAR=value ...] -- <arguments>: the script under the fake docker, its output and status in
# $out and $status, and what it asked docker in $calls.
run() {
  local env=()
  while [ "$1" != -- ]; do
    env+=("$1")
    shift
  done
  shift
  : > "$work/docker.log"
  set +e
  out=$(env PATH="$work/bin:$PATH" FAKE_DOCKER_LOG="$work/docker.log" FAKE_CMD="$command_line" "${env[@]}" "$script" "$@" 2>&1)
  status=$?
  set -e
  calls=$(cat "$work/docker.log")
}

all="fsync=off full_page_writes=off synchronous_commit=off max_connections=1010 max_prepared_transactions=10 backtrace_functions=ResourceOwnerEnlarge log_error_verbosity=verbose shm_size=1073741824"
inspect='inspect --format {{println .HostConfig.ShmSize}}{{range .Config.Cmd}}{{println .}}{{end}}'
# A command line without the script's backtrace_functions and log_error_verbosity, as main's
# ci-results.yaml had it before them: a branch's push run starts its service from main's workflow
# and reads it back with the branch's script.
main_line="postgres -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1010 -c max_prepared_transactions=10"

echo "case: --command prints the server's command line"
run -- --command
check "exits 0" "$(is "$status" 0)"
check "prints postgres and one -c per setting, in the read-back's order" \
  "$(is "$out" "postgres -c fsync=off -c full_page_writes=off -c synchronous_commit=off -c max_connections=1010 -c max_prepared_transactions=10 -c backtrace_functions=ResourceOwnerEnlarge -c log_error_verbosity=verbose")"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a server on every setting, with a 1 GiB /dev/shm"
run -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "prints the service, the container, each value as read and the shared memory it costs" \
  "$(is "$out" "postgres: c0ffee: $all (shared_memory_size=171MB)")"
check "reads the command line and the shm size in one docker inspect, and every setting in one docker exec" \
  "$(is "$(grep -c '' <<<"$calls")" 2)"
check "inspects the named container first, for its /dev/shm and its command line" \
  "$(is "${calls%%$'\n'*}" "$inspect c0ffee")"
check "and asks that container's server with show" \
  "$(contains "$calls" '^exec c0ffee psql -U postgres -XAt -v ON_ERROR_STOP=1 -c show fsync .* -c show log_error_verbosity -c show shared_memory_size$')"
check "and gives no notice, the command line being the script's" "$(is "$(contains "$out" '::notice::')" false)"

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

echo "case: a server on the image's default for synchronous_commit"
run FAKE_PG_VALUES=synchronous_commit=on -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the setting, what it read and what it wants" \
  "$(contains "$out" '^::error::the Postgres service postgres reports synchronous_commit=on, not off$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a server off two settings"
run FAKE_PG_VALUES="max_connections=100 max_prepared_transactions=0" -- c0ffee db
check "exits 1" "$(is "$status" 1)"
check "names the first" "$(contains "$out" '^::error::the Postgres service db reports max_connections=100, not 1010$')"
check "names the second" "$(contains "$out" '^::error::the Postgres service db reports max_prepared_transactions=0, not 10$')"
check "and no value that is as asked" "$(is "$(grep -c '::error::' <<<"$out")" 2)"

echo "case: a server on the image's defaults for the two settings that log an error's call"
run FAKE_PG_VALUES="backtrace_functions= log_error_verbosity=default" -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the first, which the server reports empty" \
  "$(contains "$out" '^::error::the Postgres service postgres reports backtrace_functions=, not ResourceOwnerEnlarge$')"
check "names the second" \
  "$(contains "$out" '^::error::the Postgres service postgres reports log_error_verbosity=default, not verbose$')"
check "and no value that is as asked" "$(is "$(grep -c '::error::' <<<"$out")" 2)"

echo "case: a container with docker's default /dev/shm"
run FAKE_SHM=67108864 -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, what it read and what it wants" \
  "$(contains "$out" '^::error::the Postgres service postgres has a /dev/shm of 67108864 bytes, not 1073741824 (--shm-size=1g)$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a container started with other settings than the script's, on a server on each of them"
run FAKE_CMD="$main_line" -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "asks the server for the command line's settings alone, in its order" \
  "$(contains "$calls" '^exec c0ffee psql -U postgres -XAt -v ON_ERROR_STOP=1 -c show fsync -c show full_page_writes -c show synchronous_commit -c show max_connections -c show max_prepared_transactions -c show shared_memory_size$')"
check "prints those settings as read, and no other" \
  "$(contains "$out" '^postgres: c0ffee: fsync=off full_page_writes=off synchronous_commit=off max_connections=1010 max_prepared_transactions=10 shm_size=1073741824 (shared_memory_size=171MB)$')"
check "names the service, both lists and why they can differ in a notice" \
  "$(contains "$out" "^::notice::the Postgres service postgres was started with fsync=off full_page_writes=off synchronous_commit=off max_connections=1010 max_prepared_transactions=10, and this checkout's postgres-service-settings.sh sets ${all% shm_size=*}: a workflow from another ref than this checkout ran this step, such as main's ci-results.yaml, which a branch's push run calls, ")"
check "gives that notice once" "$(is "$(grep -c '::notice::' <<<"$out")" 1)"
check "and refuses nothing" "$(is "$(contains "$out" '::error::')" false)"

echo "case: a container started with other settings than the script's, on a server off one of them"
run FAKE_CMD="$main_line" FAKE_PG_VALUES=max_prepared_transactions=0 -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names that setting, what it read and what the command line asks for" \
  "$(contains "$out" '^::error::the Postgres service postgres reports max_prepared_transactions=0, not 10$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"
check "and gives the notice" "$(is "$(grep -c '::notice::' <<<"$out")" 1)"

echo "case: a container whose command line asks for another value than the script's"
run FAKE_CMD="postgres -c fsync=off -c max_connections=500" -- c0ffee postgres
check "a server on that value exits 0" "$(is "$status" 0)"
check "and prints it as read" \
  "$(contains "$out" '^postgres: c0ffee: fsync=off max_connections=500 shm_size=1073741824 (shared_memory_size=171MB)$')"
run FAKE_CMD="postgres -c fsync=off -c max_connections=500" FAKE_PG_VALUES=max_connections=1010 -- c0ffee postgres
check "a server on the script's value instead exits 1" "$(is "$status" 1)"
check "and is held to the command line's" \
  "$(contains "$out" '^::error::the Postgres service postgres reports max_connections=1010, not 500$')"

echo "case: a container on the image's default command, as a service the runner gave no command: runs"
run FAKE_CMD=postgres -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service and prints the command line it read" \
  "$(contains "$out" "^::error::the Postgres service postgres runs 'postgres', not postgres and a -c <name>=<value> for each of its settings: a service the runner gave no command: runs the image's default, postgres alone, on the server's defaults$")"
check "stops there, asking the server nothing" "$(is "$calls" "$inspect c0ffee")"
check "and printing no read-back line" "$(is "$(contains "$out" '^postgres: c0ffee:')" false)"
run FAKE_CMD="-c fsync=off -c max_connections=1010" -- c0ffee postgres
check "a command line whose first word is not postgres exits 1" "$(is "$status" 1)"
check "and is named" \
  "$(contains "$out" "^::error::the Postgres service postgres runs '-c fsync=off -c max_connections=1010', not postgres and a -c ")"
run FAKE_CMD="postgres -c fsync=off -c" -- c0ffee postgres
check "a -c with no <name>=<value> after it exits 1" "$(is "$status" 1)"
check "and its command line is named" \
  "$(contains "$out" "^::error::the Postgres service postgres runs 'postgres -c fsync=off -c', not postgres and a -c ")"
run FAKE_CMD= -- c0ffee postgres
check "an empty command line exits 1" "$(is "$status" 1)"
check "and is named" "$(contains "$out" "^::error::the Postgres service postgres runs '', not postgres and a -c ")"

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
  "$(contains "$out" '^::error::postgres: the server in c0ffee answered 3 lines for 8 settings')"
check "prints no read-back line" "$(is "$(contains "$out" '^postgres: c0ffee:')" false)"

echo "case: a docker inspect that fails, which reads the command line and the /dev/shm in one call"
run FAKE_DOCKER_FAIL=inspect -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service and the container" \
  "$(contains "$out" '^::error::postgres: docker inspect could not read the command line and the shared memory size of c0ffee$')"
check "stops there, asking the server nothing" "$(is "$calls" "$inspect c0ffee")"
check "and printing no read-back line" "$(is "$(contains "$out" '^postgres: c0ffee:')" false)"

echo "case: an empty container id, a service the job does not declare"
run -- "" postgres_events
check "exits 1" "$(is "$status" 1)"
check "names the service and says why the id is empty" \
  "$(contains "$out" '^::error::postgres_events: the container id is empty')"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a call without two arguments"
run -- c0ffee
check "one argument exits 1" "$(is "$status" 1)"
check "and says how it is called" "$(contains "$out" 'takes --command, or two arguments, the service.s')"
run -- c0ffee postgres extra
check "three arguments exit 1" "$(is "$status" 1)"
run -- --command extra
check "--command with an argument exits 1" "$(is "$status" 1)"
check "and says how it is called" "$(contains "$out" 'takes --command, or two arguments, the service.s')"
check "and asks docker nothing" "$(is "$calls" "")"
run -- c0ffee ""
check "an empty service id exits 1" "$(is "$status" 1)"
check "asks docker nothing" "$(is "$calls" "")"

summary "postgres-service-settings.sh"
