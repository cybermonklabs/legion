#!/usr/bin/env bash
# Tests for `postgres-service-settings.sh`: the command line every CI Postgres service starts with,
# and the read-back of it from the running server that each such job's "Read the service's
# settings back" step runs. --command prints the line; a server on every setting, with a 1 GiB
# /dev/shm, passes and prints what it read; a server off any of them fails the step, naming the
# service and every value that is off; a step that names its data directory's tmpfs passes on a
# container that mounts one there and keeps the server's data directory on it, and fails, naming
# what docker reported, on one that mounts none or another, and naming the data directory and its
# mount, on one whose data directory is on another mount; a step that names none asks docker
# nothing about tmpfs; a read docker cannot make, an empty container id and a wrong call each fail
# it by name.
#
# The step names the workflow revision that defined the service in its own env:, as
# WORKFLOW_REPOSITORY and WORKFLOW_SHA, and the read-back holds the server to that revision's
# list. A server started on main's list (A), beside a checkout of a branch whose list adds a
# setting (B), passes with A named, leaving the checkout at B, shallow and still without A: a
# revision the checkout lacks is fetched into a scratch repository of the script's own, which it
# deletes. A server off A's list fails with A named. With neither variable set, as the step of a
# workflow file older than them runs it, the read-back holds the server to the checkout's list,
# so a server on B's list passes and one on A's fails; a revision that is the checkout's own
# commit takes the checkout's list and fetches nothing; the checkout of a job that reads history
# reads a revision it holds with no server in reach, and one it lacks through the scratch
# repository, staying whole and without it; a whole clone reads a revision it lacks the same way
# and stays whole; a copy in no git checkout reads its own list when no revision is named. Each
# of these fails by name before
# docker is asked anything: a revision the server does not hold; one whose tree holds no copy of
# the script; one whose copy exits 3 with --command; one whose copy prints with --command a line
# of another shape (a first word other than postgres, a setting name that starts with a digit or
# holds a `;`, a -c without its pair, a word other than -c, two lines, or a carriage return, each
# line break shown in the one line of the ::error::); a malformed or empty sha; a malformed or
# empty repository (no slash, two slashes, a character outside the shape, or a `.` or `..` owner
# or name); either variable set without the other; and a revision named to a copy in no git
# checkout.
#
# Each case runs the script beside this file, or a revision case's copy of it, with a fake
# `docker` first on PATH, which records every call, and with WORKFLOW_REPOSITORY and WORKFLOW_SHA
# unset unless the case sets them. The fake docker answers `docker exec <id> psql -U postgres
# -XAt -v ON_ERROR_STOP=1 -c "show <a>" -c "show <b>" ...` with one line per `show`, the value the
# command line asks for (and for log_error_verbosity, which only B's list asks for, the image's
# default, `default`) unless FAKE_PG_VALUES names another, and `docker inspect --format
# {{.HostConfig.ShmSize}} <id>` with 1073741824 for the container c0ffee (unless FAKE_SHM says
# otherwise) and with docker's default of 67108864 for any other, so an inspect of the wrong
# container fails as it would on a runner. `docker inspect --format {{json .HostConfig.Tmpfs}}
# <id>` answers FAKE_TMPFS, else docker's `null` for a container with no tmpfs mount; `show
# data_directory` answers the image's PGDATA, /var/lib/postgresql/18/docker; and `docker exec <id>
# stat -c %m -- <path>` answers FAKE_MOUNT, else `/`, the container's root, for a path on no mount
# of its own. FAKE_DOCKER_FAIL=exec, =stat or =inspect makes that call fail, and FAKE_PG_LINES=<n>
# keeps only the first n lines of the psql exec's answer.
#
# The revision cases run on real git repositories in the test's scratch directory, with git's
# global and system config left out. A bare repository at server/cybermonklabs/legion stands for
# GitHub, the script's GITHUB_SERVER_URL being file://<scratch>/server: it serves any commit
# reachable from a ref by its sha, and a filtered fetch, as GitHub does. Its main holds commit A,
# whose .github/scripts/postgres-service-settings.sh is the file beside this one verbatim, and
# then B, whose copy of the script adds log_error_verbosity=verbose to the settings array; C, an
# empty commit on A, is on another branch, and each revision whose list the read-back cannot read
# is a commit on A on a branch of its own, its copy of the script deleted or replaced by one that
# exits 3 or prints the line its case names. checkout is a `git clone --depth=1` of main, at B
# and without A or any commit of another branch, as actions/checkout leaves the checkout of a job
# that reads no history; history is that
# clone after .github/scripts/fetch-main-history.sh, the step a job that reads history runs, so
# it holds A too and no file older than B; full is a full clone of main alone, without C, as a
# developer's clone is; and each revision case runs B's copy from one of them. loose holds the
# script beside this file in no git checkout. The test stops before its first revision case when
# a fixture is not so.
#
# Run from anywhere: .github/scripts/postgres-service-settings.test.sh
# CI runs it as //.github/scripts:postgres_service_settings_test, in a test leg of ci.yaml.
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
    if [ "$3" = stat ]; then
      [ "${FAKE_DOCKER_FAIL:-}" != stat ] || { echo "stat: cannot stat '$7': No such file or directory" >&2; exit 1; }
      [ "$#" -eq 7 ] && [ "$4 $5 $6" = "-c %m --" ] || { echo "fake docker: unexpected stat: $*" >&2; exit 2; }
      echo "${FAKE_MOUNT:-/}"
      exit 0
    fi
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
        data_directory) value=/var/lib/postgresql/18/docker ;;
        log_error_verbosity) value=default ;;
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

# The stand-ins for the history step's cleanup: fetch-main-history.sh kills every git and
# git-remote-http process of the runner between its attempts, which on a shared machine would be
# the harness's own. These kill nothing and find no process.
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\nexit 1\n' > "$work/bin/$tool"
  chmod +x "$work/bin/$tool"
done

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

echo "case: a step that names the data directory's tmpfs, on a container that keeps the data directory on it"
run DATA_TMPFS=/var/lib/postgresql 'FAKE_TMPFS={"/var/lib/postgresql":"rw,size=4g"}' FAKE_MOUNT=/var/lib/postgresql -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "prints the tmpfs and the data directory it read after the /dev/shm" \
  "$(is "$(sed 1d <<<"$out")" "postgres: c0ffee: $all data_tmpfs=/var/lib/postgresql data_directory=/var/lib/postgresql/18/docker (shared_memory_size=171MB)")"
check "and inspects that container's tmpfs mounts" \
  "$(contains "$calls" '^inspect --format {{json .HostConfig.Tmpfs}} c0ffee$')"
check "asks the server its data directory in the settings' one exec" \
  "$(contains "$calls" '^exec c0ffee psql .* -c show shared_memory_size -c show data_directory$')"
check "and asks that container the mount of the directory the server named" \
  "$(contains "$calls" '^exec c0ffee stat -c %m -- /var/lib/postgresql/18/docker$')"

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

echo "case: a step that names the data directory's tmpfs, on a container that mounts it with the data directory on another mount"
run DATA_TMPFS=/var/lib/postgresql 'FAKE_TMPFS={"/var/lib/postgresql":"rw,size=4g"}' FAKE_MOUNT=/var/lib/postgresql/18/docker -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the data directory, its mount and the tmpfs" \
  "$(contains "$out" '^::error::the Postgres service postgres keeps its data directory /var/lib/postgresql/18/docker on the mount /var/lib/postgresql/18/docker, not on the tmpfs at /var/lib/postgresql$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"
check "prints no data directory as on the tmpfs" "$(is "$(contains "$out" 'data_tmpfs=')" false)"

echo "case: a docker exec of stat that fails"
run DATA_TMPFS=/var/lib/postgresql 'FAKE_TMPFS={"/var/lib/postgresql":"rw,size=4g"}' FAKE_DOCKER_FAIL=stat -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the container and the data directory" \
  "$(contains "$out" '^::error::postgres: docker exec into c0ffee could not read the mount of the data directory /var/lib/postgresql/18/docker$')"
check "stops there, printing no read-back line" "$(is "$(contains "$out" '^postgres: c0ffee:')" false)"

echo "case: a step that names no tmpfs"
run 'FAKE_TMPFS={"/var/lib/postgresql":"rw,size=4g"}' -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "asks docker about no tmpfs" "$(is "$(contains "$calls" 'HostConfig.Tmpfs')" false)"
check "nor the server its data directory" "$(is "$(contains "$calls" 'show data_directory')" false)"
check "nor that container any mount" "$(is "$(contains "$calls" '^exec c0ffee stat ')" false)"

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
fixture_git -C "$source_repo" add .github/scripts/postgres-service-settings.sh
fixture_git -C "$source_repo" commit -q -m A
rev_a=$(fixture_git -C "$source_repo" rev-parse HEAD)
sed 's/^settings=(\(.*\))$/settings=(\1 log_error_verbosity=verbose)/' "$script" > "$copy_in_source"
want="$("$script" --command) -c log_error_verbosity=verbose"
got=$(bash "$copy_in_source" --command)
[ "$got" = "$want" ] || fixture_broken "B's copy of the script prints '$got' with --command, not" \
  "'$want': adding log_error_verbosity=verbose to its settings array did not take"
fixture_git -C "$source_repo" commit -q -a -m B
rev_b=$(fixture_git -C "$source_repo" rev-parse HEAD)
rev_c=$(fixture_git -C "$source_repo" commit-tree -p "$rev_a" -m C "$rev_a^{tree}")
fixture_git -C "$source_repo" branch other "$rev_c"
# revision <branch> [<body>]: a commit on A, on a branch of its own as C is, whose copy of the
# script is a bash script of that body, or which holds no copy where no body is given; its sha.
self=.github/scripts/postgres-service-settings.sh
revision() {
  fixture_git -C "$source_repo" checkout -q -b "$1" "$rev_a"
  if [ "$#" -eq 2 ]; then
    printf '#!/usr/bin/env bash\n%s\n' "$2" > "$copy_in_source"
  else
    rm "$copy_in_source"
  fi
  fixture_git -C "$source_repo" commit -q -a -m "$1"
  fixture_git -C "$source_repo" rev-parse HEAD
}
rev_no_copy=$(revision no-copy)
rev_exits=$(revision exits 'exit 3')
rev_not_postgres=$(revision not-postgres "echo 'postmaster -c fsync=off'")
rev_digit_name=$(revision digit-name "echo 'postgres -c fsync=off -c 1bad=x'")
rev_punct_name=$(revision punct-name "echo 'postgres -c a;b=x'")
rev_unpaired=$(revision unpaired "echo 'postgres -c fsync=off -c'")
rev_not_c=$(revision not-c "echo 'postgres -c fsync=off -C full_page_writes=off'")
rev_two_lines=$(revision two-lines "echo 'postgres -c fsync=off'; echo 'postgres -c full_page_writes=off'")
rev_carriage=$(revision carriage "printf 'postgres -c\rfsync=off\n'")
unreadable=("$rev_no_copy" "$rev_exits" "$rev_not_postgres" "$rev_digit_name" "$rev_punct_name" "$rev_unpaired"
  "$rev_not_c" "$rev_two_lines" "$rev_carriage")
# The bare clone's HEAD is the source's, so the clones below check out main.
fixture_git -C "$source_repo" checkout -q main
server=$work/server/cybermonklabs/legion
fixture_git clone -q --bare "$source_repo" "$server"
# The server serves any commit reachable from a ref by its sha, and a filtered fetch, as GitHub
# does; a bare repository serves only its tips, and no filter, unless it is told otherwise.
fixture_git -C "$server" config uploadpack.allowReachableSHA1InWant true
fixture_git -C "$server" config uploadpack.allowFilter true
fixture_git clone -q --depth=1 --no-tags --single-branch --branch main "file://$server" "$work/checkout"
fixture_git clone -q --depth=1 --no-tags --single-branch --branch main "file://$server" "$work/history"
# The history step, run in that checkout as a job of ci.yaml that reads history runs it after
# actions/checkout: it leaves the checkout whole, and the files of the older commits out of it.
(cd "$work/history" && PATH="$work/bin:$PATH" "$script_dir/fetch-main-history.sh") > "$work/history.log" 2>&1 ||
  fixture_broken "the history step failed in the history checkout: $(cat "$work/history.log")"
fixture_git clone -q --single-branch --branch main "file://$server" "$work/full"
mkdir -p "$work/loose/.github/scripts"
cp "$script" "$work/loose/.github/scripts/postgres-service-settings.sh"
# The scratch repository the script fetches a revision into is mktemp's, so the runs below give
# it a TMPDIR of its own: what it leaves there is what it did not delete.
scratch_home=$work/scratch-home
mkdir -p "$scratch_home"

# stored <clone> <object id>: true when the clone's own object store holds the object. The history
# step's fetch leaves the files out (--filter=blob:none), which makes that checkout a partial
# clone of the server, where git fetches any object it lacks as it reads it: a read such as
# `git cat-file -e` would answer true for every object the server holds, and fetch it into the
# checkout. The list of the store's objects reads no further than the store. A list git could not
# make answers neither true nor false.
stored() {
  local objects
  objects=$(fixture_git -C "$work/$1" cat-file --batch-all-objects --batch-check='%(objectname)' 2>/dev/null) || {
    echo unreadable
    return
  }
  grep -qxF -- "$2" <<<"$objects" && echo true || echo false
}
# holds <clone> <sha>: true when the clone holds that commit.
holds() { stored "$1" "$2"; }
[ "$(fixture_git -C "$work/checkout" rev-parse HEAD)" = "$rev_b" ] || fixture_broken "checkout is not at B"
[ "$(holds checkout "$rev_a")" = false ] || fixture_broken "checkout holds A, so no case would fetch it"
[ "$(fixture_git -C "$work/checkout" rev-parse --is-shallow-repository)" = true ] || fixture_broken "checkout is not shallow"
[ "$(fixture_git -C "$work/history" rev-parse HEAD)" = "$rev_b" ] || fixture_broken "history is not at B"
[ "$(fixture_git -C "$work/history" rev-parse --is-shallow-repository)" = false ] ||
  fixture_broken "the history step left history shallow"
[ "$(holds history "$rev_a")" = true ] || fixture_broken "history lacks A, which the history step fetches"
[ "$(holds history "$rev_c")" = false ] || fixture_broken "history holds C, so no case would fetch it"
[ "$(fixture_git -C "$work/full" rev-parse --is-shallow-repository)" = false ] || fixture_broken "full is shallow"
[ "$(holds full "$rev_c")" = false ] || fixture_broken "full holds C, so no case would fetch it"
for rev in "${unreadable[@]}"; do
  [ "$(holds checkout "$rev")" = false ] || fixture_broken "checkout holds $rev, so no case would fetch it"
done

# at <checkout|history|full|loose> [VAR=value ...] -- <arguments>: run_script with that
# directory's copy, git kept from the machine's config and from any repository above the scratch
# directory, and the bare repository as the server.
at() {
  local copy="$work/$1/.github/scripts/postgres-service-settings.sh"
  shift
  run_script "$copy" "${isolated[@]}" "GIT_CEILING_DIRECTORIES=$work" \
    "GITHUB_SERVER_URL=file://$work/server" "$@"
}

read_back_a="postgres: c0ffee: $all (shared_memory_size=171MB)"
read_back_b="postgres: c0ffee: ${all% shm_size=*} log_error_verbosity=verbose shm_size=1073741824 (shared_memory_size=171MB)"
listed="postgres: the settings list of cybermonklabs/legion"
defined="the workflow revision that defined the service"

echo "case: a server started on main's list (A), beside a checkout of a branch (B) whose list adds a setting, with A named"
at checkout "TMPDIR=$scratch_home" WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_a" -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "names A's list, beside B, and reads A's five settings back" \
  "$(is "$out" "$listed@$rev_a, $defined, beside the checked-out commit $rev_b"$'\n'"$read_back_a")"
check "asks the server nothing of log_error_verbosity" \
  "$(is "$(contains "$calls" log_error_verbosity)" false)"
check "it reads A through a scratch repository of its own: the checkout still lacks A" \
  "$(is "$(holds checkout "$rev_a")" false)"
check "and deletes that repository: its TMPDIR is empty" "$(is "$(ls -A "$scratch_home")" "")"
check "leaves the checkout at B" "$(is "$(fixture_git -C "$work/checkout" rev-parse HEAD)" "$rev_b")"
check "and shallow, one commit deep" \
  "$(is "$(fixture_git -C "$work/checkout" rev-parse --is-shallow-repository):$(fixture_git -C "$work/checkout" rev-list --count HEAD)" true:1)"
check "and its files as they were" "$(is "$(fixture_git -C "$work/checkout" status --porcelain)" "")"

echo "case: the same checkout, with neither WORKFLOW_REPOSITORY nor WORKFLOW_SHA set, as the step of an older workflow file runs it"
at checkout FAKE_PG_VALUES=log_error_verbosity=verbose -- c0ffee postgres
check "a server on B's list exits 0" "$(is "$status" 0)"
check "names the checkout's list as no revision's, and reads its six settings back" \
  "$(is "$out" "postgres: no workflow revision given, so the settings list of the checked-out commit $rev_b"$'\n'"$read_back_b")"
check "asks docker only for the read-back" "$(is "$(grep -c '' <<<"$calls")" 2)"
at checkout -- c0ffee postgres
check "the server started on A's list exits 1" "$(is "$status" 1)"
check "names the checkout's list" \
  "$(contains "$out" "^postgres: no workflow revision given, so the settings list of the checked-out commit $rev_b\$")"
check "names the setting B adds, as the image leaves it" \
  "$(contains "$out" '^::error::the Postgres service postgres reports log_error_verbosity=default, not verbose$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a server off A's list, with A named"
at checkout FAKE_PG_VALUES=max_connections=100 WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_a" -- \
  c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the setting, what it read and what A's list wants" \
  "$(contains "$out" '^::error::the Postgres service postgres reports max_connections=100, not 1055$')"
check "and refuses nothing else" "$(is "$(grep -c '::error::' <<<"$out")" 1)"

echo "case: a revision that is the checkout's own commit (B), with no server to fetch from"
at checkout GITHUB_SERVER_URL="file://$work/nowhere" FAKE_PG_VALUES=log_error_verbosity=verbose \
  WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_b" -- c0ffee postgres
check "a server on B's list exits 0" "$(is "$status" 0)"
check "names B's list as the checkout's own, and reads its six settings back" \
  "$(is "$out" "$listed@$rev_b, $defined, which is the checked-out commit"$'\n'"$read_back_b")"
at checkout GITHUB_SERVER_URL="file://$work/nowhere" WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_b" -- \
  c0ffee postgres
check "a server without the setting B adds exits 1" "$(is "$status" 1)"
check "naming it" \
  "$(contains "$out" '^::error::the Postgres service postgres reports log_error_verbosity=default, not verbose$')"

echo "case: a whole clone, as a developer's is, with a revision it lacks (C, on A's list) named"
at full "TMPDIR=$scratch_home" WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_c" -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "names C's list, beside B, and reads A's five settings back" \
  "$(is "$out" "$listed@$rev_c, $defined, beside the checked-out commit $rev_b"$'\n'"$read_back_a")"
check "it reads C through a scratch repository of its own: the clone still lacks C" \
  "$(is "$(holds full "$rev_c")" false)"
check "and deletes that repository" "$(is "$(ls -A "$scratch_home")" "")"
check "the clone is still whole: no fetch of this script's makes a clone shallow" \
  "$(is "$(fixture_git -C "$work/full" rev-parse --is-shallow-repository)" false)"
check "and at B" "$(is "$(fixture_git -C "$work/full" rev-parse HEAD)" "$rev_b")"

echo "case: the checkout of a job that reads history, with a revision it holds (A) named and GITHUB_SERVER_URL at no server"
at history GITHUB_SERVER_URL="file://$work/nowhere" WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_a" -- \
  c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "names A's list, beside B, and reads A's five settings back: it reads A from the checkout, whose own origin serves A's file" \
  "$(is "$out" "$listed@$rev_a, $defined, beside the checked-out commit $rev_b"$'\n'"$read_back_a")"
check "and leaves the checkout whole" \
  "$(is "$(fixture_git -C "$work/history" rev-parse --is-shallow-repository)" false)"

echo "case: the same checkout, with a revision it lacks (C) named"
at history "TMPDIR=$scratch_home" WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_c" -- c0ffee postgres
check "exits 0" "$(is "$status" 0)"
check "names C's list, beside B, and reads A's five settings back" \
  "$(is "$out" "$listed@$rev_c, $defined, beside the checked-out commit $rev_b"$'\n'"$read_back_a")"
check "it reads C through a scratch repository of its own: the checkout still lacks C" \
  "$(is "$(holds history "$rev_c")" false)"
check "and deletes that repository" "$(is "$(ls -A "$scratch_home")" "")"
check "and leaves the checkout whole" \
  "$(is "$(fixture_git -C "$work/history" rev-parse --is-shallow-repository)" false)"

echo "case: a revision the server does not hold"
missing=0123456789abcdef0123456789abcdef01234567
at checkout "TMPDIR=$scratch_home" WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$missing" -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the revision and the fetch that failed" \
  "$(contains "$out" "^::error::postgres: git could not fetch the workflow revision cybermonklabs/legion@$missing from file://$work/server/cybermonklabs/legion into a scratch repository of its own\$")"
check "deletes the scratch repository the fetch failed in" "$(is "$(ls -A "$scratch_home")" "")"
check "leaves the checkout shallow and at B" \
  "$(is "$(fixture_git -C "$work/checkout" rev-parse --is-shallow-repository):$(fixture_git -C "$work/checkout" rev-parse HEAD)" "true:$rev_b")"
check "asks docker nothing" "$(is "$calls" "")"

at_revision="the workflow revision cybermonklabs/legion"

echo "case: a revision whose tree holds no copy of the script"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_no_copy" -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the revision and the file git could not read at it" \
  "$(contains "$out" "^::error::postgres: git could not read $self at $at_revision@$rev_no_copy\$")"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a revision whose copy of the script exits 3 with --command"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_exits" -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the revision and the status its copy exited with" \
  "$(contains "$out" "^::error::postgres: $self --command at $at_revision@$rev_exits exited 3, so it gives no settings list\$")"
check "asks docker nothing" "$(is "$calls" "")"

# printed_other <sha> <line>: a run from the checkout with that revision named, whose copy prints
# <line> with --command, and its checks: it exits 1, an ::error:: names the service, the revision
# and the line, and docker is asked nothing.
printed_other() {
  at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$1" -- c0ffee postgres
  check "exits 1" "$(is "$status" 1)"
  check "names the service, the revision and the line its copy printed" \
    "$(contains "$out" "^::error::postgres: $self --command at $at_revision@$1 printed '$2', not postgres and one or more -c <name>=<value>\$")"
  check "asks docker nothing" "$(is "$calls" "")"
}

echo "case: a revision whose copy prints a first word other than postgres with --command"
printed_other "$rev_not_postgres" "postmaster -c fsync=off"

echo "case: a revision whose copy prints a setting name that starts with a digit"
printed_other "$rev_digit_name" "postgres -c fsync=off -c 1bad=x"

echo "case: a revision whose copy prints a setting name that holds a ;"
printed_other "$rev_punct_name" "postgres -c a;b=x"

echo "case: a revision whose copy prints a -c without its pair"
printed_other "$rev_unpaired" "postgres -c fsync=off -c"

echo "case: a revision whose copy prints a word other than -c before a pair"
printed_other "$rev_not_c" "postgres -c fsync=off -C full_page_writes=off"

echo "case: a revision whose copy prints two lines with --command"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_two_lines" -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the revision and both lines its copy printed, the line break shown as \\n, in one line and nothing else" \
  "$(is "$out" "::error::postgres: $self --command at $at_revision@$rev_two_lines printed 'postgres -c fsync=off\\npostgres -c full_page_writes=off', not postgres and one or more -c <name>=<value>")"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a revision whose copy prints a carriage return with --command, which ends a line for the runner too"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_carriage" -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "names the service, the revision and what its copy printed, the carriage return shown as \\r, in one line and nothing else" \
  "$(is "$out" "::error::postgres: $self --command at $at_revision@$rev_carriage printed 'postgres -c\\rfsync=off', not postgres and one or more -c <name>=<value>")"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a malformed sha and an empty repository"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="${rev_a:0:12}" -- c0ffee postgres
check "a short sha exits 1" "$(is "$status" 1)"
check "naming the service, the variable and its value" \
  "$(contains "$out" "^::error::postgres: WORKFLOW_SHA is '${rev_a:0:12}', not a commit's sha")"
check "asks docker nothing" "$(is "$calls" "")"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="${rev_a^^}" -- c0ffee postgres
check "an upper-case sha exits 1" "$(is "$status" 1)"
check "asks docker nothing" "$(is "$calls" "")"
at checkout WORKFLOW_REPOSITORY= WORKFLOW_SHA="$rev_a" -- c0ffee postgres
check "an empty repository exits 1" "$(is "$status" 1)"
check "naming the variable and saying the step's expression evaluated empty" \
  "$(contains "$out" '^::error::postgres: WORKFLOW_REPOSITORY is empty: the ${{ job.workflow_repository }} the read-back step.s env: sets it to evaluated empty$')"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: an empty sha"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA= -- c0ffee postgres
check "exits 1" "$(is "$status" 1)"
check "naming the variable and saying the step's expression evaluated empty" \
  "$(contains "$out" '^::error::postgres: WORKFLOW_SHA is empty: the ${{ job.workflow_sha }} the read-back step.s env: sets it to evaluated empty$')"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: one of the two variables set without the other"
at checkout WORKFLOW_REPOSITORY=cybermonklabs/legion -- c0ffee postgres
check "WORKFLOW_REPOSITORY alone exits 1" "$(is "$status" 1)"
check "naming the service, the variable left unset and the expression it stands for" \
  "$(contains "$out" '^::error::postgres: WORKFLOW_SHA is unset while WORKFLOW_REPOSITORY is set: the read-back step.s env: must set WORKFLOW_SHA to ${{ job.workflow_sha }} beside WORKFLOW_REPOSITORY$')"
check "asks docker nothing" "$(is "$calls" "")"
at checkout WORKFLOW_SHA="$rev_a" -- c0ffee postgres
check "WORKFLOW_SHA alone exits 1" "$(is "$status" 1)"
check "naming the service, the variable left unset and the expression it stands for" \
  "$(contains "$out" '^::error::postgres: WORKFLOW_REPOSITORY is unset while WORKFLOW_SHA is set: the read-back step.s env: must set WORKFLOW_REPOSITORY to ${{ job.workflow_repository }} beside WORKFLOW_SHA$')"
check "asks docker nothing" "$(is "$calls" "")"

echo "case: a repository of another shape than <owner>/<repository>"
for repository in owner a/b/c 'own er/x' 'o$x/y'; do
  at checkout WORKFLOW_REPOSITORY="$repository" WORKFLOW_SHA="$rev_a" -- c0ffee postgres
  check "'$repository' exits 1" "$(is "$status" 1)"
  check "naming the service, the variable and its value" \
    "$(contains "$out" "^::error::postgres: WORKFLOW_REPOSITORY is '$repository', not <owner>/<repository>\$")"
  check "and asks docker nothing" "$(is "$calls" "")"
done

echo "case: a repository whose owner or name is . or .., which the shape lets through"
for repository in ../other owner/.. ./x owner/.; do
  at checkout WORKFLOW_REPOSITORY="$repository" WORKFLOW_SHA="$rev_a" -- c0ffee postgres
  check "'$repository' exits 1" "$(is "$status" 1)"
  check "naming the service, the variable, its value and why it is refused" \
    "$(contains "$out" "^::error::postgres: WORKFLOW_REPOSITORY is '$repository', not <owner>/<repository>: a \`.\` or \`..\` segment names no repository, and the value is put into the fetch URL\$")"
  check "and asks docker nothing" "$(is "$calls" "")"
done

echo "case: a copy in no git checkout"
at loose -- c0ffee postgres
check "exits 0 with no revision named" "$(is "$status" 0)"
check "names its own list and reads it back" \
  "$(is "$out" "postgres: no workflow revision given, so the settings list of this copy of the script, as git reads no checked-out commit at $work/loose/.github/scripts"$'\n'"$read_back_a")"
at loose WORKFLOW_REPOSITORY=cybermonklabs/legion WORKFLOW_SHA="$rev_a" -- c0ffee postgres
check "with a revision named exits 1" "$(is "$status" 1)"
check "naming the service and where git found no checkout" \
  "$(contains "$out" "^::error::postgres: git could not read the checked-out commit at $work/loose/.github/scripts, which")"
check "asks docker nothing" "$(is "$calls" "")"

summary "postgres-service-settings.sh"
