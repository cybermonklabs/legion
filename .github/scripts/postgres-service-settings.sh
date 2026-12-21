#!/usr/bin/env bash
# The settings every CI Postgres service starts with, and their read-back from the running server.
# This file is the source every service's `command:` line is held to.
#
#   .github/scripts/postgres-service-settings.sh --command
#   [WORKFLOW_REPOSITORY=<workflow repository> WORKFLOW_SHA=<workflow sha>] \
#     .github/scripts/postgres-service-settings.sh <container id> <service id>
#
# --command prints the server's command line, the value each Postgres service's `command:` in
# .github/workflows must carry. .github/scripts/check-workflow-files.sh (rule 7) runs this form and
# refuses a Postgres service whose `command:` is any other line; it refuses the lines that differ
# and writes none of them, so a change to a setting edits this file and each Postgres service's
# `command:` with it (the check names each one it refuses). The second form reads each setting
# back from the server in the container and fails unless each is what the command line asks for:
# the line of the workflow revision that defined the service when the step names that revision
# (WORKFLOW_REPOSITORY and WORKFLOW_SHA, which the step sets in its own `env:`), else this copy's.
# Every job with a Postgres service runs it in its step "Read the service's settings back", and
# check-workflow-files.sh refuses a job with no such step for each of its Postgres services, and
# such a step whose `env:` does not set the two.
#
# Why a command line: the runner gives the service's `command:` to `docker create` as the
# arguments after the image (docs.github.com, "Communicating with Docker service containers",
# "Customizing service container entrypoints and commands", since 2026-04-02), so the server
# starts with these settings and no step has to change them. Before that, a step wrote them with
# `alter system`, a reload applied three of them, and max_connections needed a restart of the
# service (0.4 to 3.2 s from the alter to the read-back in eleven jobs of the merge groups of
# 2026-11-25: runs 45708557702, 45711252287, 45712646870 and 45714810875). A setting on the
# server's command line also outranks `alter system`, so nothing a test writes to
# postgresql.auto.conf changes it.
#
# Why the read-back: a `command:` the runner did not pass through would leave the server on the
# image's defaults rather than failing, and the tests would then wait on the disk and run out of
# connections with nothing that names the cause. A setting the server refuses never reaches this
# script: postgres exits, and the job fails in "Initialize containers".
#
# Why the workflow revision: a service's `command:` line is in the workflow file that defines its
# job, and that file need not be at the commit the job checked out: a reusable workflow called at
# another ref (`uses: <owner>/<repo>/.github/workflows/<file>@<ref>`) starts its services on that
# ref's command line while its checkout, and this file in it, is the caller's commit, so a commit
# that changes this list would fail that job against the called ref's server. So each read-back
# step sets, in its own `env:`, WORKFLOW_REPOSITORY to
# `${{ job.workflow_repository }}` and WORKFLOW_SHA to `${{ job.workflow_sha }}`, the repository
# and commit of the workflow file that defines the current job, a reusable workflow's own included
# (docs.github.com, "Contexts reference", "job context"). `github.workflow_sha` and
# GITHUB_WORKFLOW_SHA name the caller's file instead, and no variable the runner sets carries the
# job's. The server is then held to that revision's list: this copy's where the revision is the
# checked-out commit, else the line that revision's own copy of this file prints with --command.
# The script runs that copy with --command alone, which reads nothing but its own list, and the
# job already runs that revision's workflow file. The /dev/shm size stays this copy's own
# constant, since --command prints only the server's settings.
#
# Why variables and not arguments: that same push run runs main's step on the branch's copy of
# this file, and a branch that has not merged main since the variables came holds a copy that
# takes exactly two arguments and exits 1 on more. Such a copy ignores both variables and holds
# the server to its own list, as it did before them. A value in `env:` also reaches the script as
# data rather than as text of the step's shell line (docs.github.com, "Secure use reference", "Use
# an intermediate environment variable"). Neither variable set, as on a step of a workflow file
# older than them, names no revision. One set without the other, or either set but empty, as its
# expression evaluates where the runner has no such value, fails the step: a copy that named no
# revision there would hold main's server to the branch's list with nothing that says so.
#
# What each setting is for:
#
#   fsync, full_page_writes, synchronous_commit = off. Nothing a CI service holds outlives its
#     job, so a crash, the one thing these guard against, would lose nothing a later step reads.
#     PostgreSQL's guide lists all three for such a site
#     (https://www.postgresql.org/docs/current/non-durability.html), and the test Postgres of a
#     devbox (packages/daemon/docker/legion-testpg) and the e2e harness's
#     (packages/dispatch/e2e/harness-postgres.ts) run so. With them on, the tests wait on the
#     disk: the daemon's tests clone each database from a template with `strategy file_copy`
#     (packages/daemon/internal/testpg/testdb/template.go), which forces a checkpoint before and after
#     the copy and another at the drop, and with fsync on each checkpoint waits for the disk.
#     daemon-go-race's command at 2b43effb in one 4-CPU pod with this image beside it
#     (dispatch://INFRA-1075): internal/daemon 586.6 s with them on, 261.7 s and 281.3 s off.
#   max_connections = 1055. The Dispatch lanes need testlimits.FullSizeServerConnections plus the
#     superuser reserve of 3 (1052 + 3 = 1055 at this writing), which
#     .github/scripts/pg-connection-ceiling.sh checks against the server in each such job. That
#     sum bounds what eight Dispatch processes may open; they open far fewer: cmd/dispatch with
#     eight at once peaked at 182 and 184 client backends in one pod (and 109 and 133 with four).
#     The rest is room for a job whose `go test -p` runs several package binaries against one
#     service at once, each with pools of its own; the largest peaks the samplers read in the merge
#     groups of 2026-11-25 were 121 client backends (envoy-go-race-api) and 111 (daemon-go-race).
#     A connection slot costs the server shared memory, not a process: the read-back prints
#     shared_memory_size so the cost of this number is in every job's log.
#   max_prepared_transactions = 10. packages/envoy/internal/dispatch/events'
#     TestAnObservationFindsAnEventWriterThatPreparesDuringItsRead prepares a transaction, and it
#     skips on a server that allows none, which is Postgres's default. One test prepares one
#     transaction at a time, so 10 is room enough.
#   pg_textsearch.compress_segments = off, as production's Cloud SQL database flag sets it.
#     pg_textsearch 1.5.1's compressed posting reader reads a fixed 898 bytes from where a posting
#     block starts, past the segment's end for a block near it, and an index holding such a block
#     refuses every read and vacuum of it with XX000 "Invalid logical page" until REINDEX
#     (timescale/pg_textsearch#584, fixed in 1.6.0). The command line holds a service to this
#     setting whichever image digest a job pins.
#   backtrace_functions = ResourceOwnerEnlarge, log_error_verbosity = verbose. A CI server has
#     crashed with `PANIC:  ERRORDATA_STACK_SIZE exceeded` after `ResourceOwnerEnlarge called
#     after release started`, while a backend aborted a cancelled statement, and its log did not
#     name the fault that raised the crash. With these two, a recurrence logs a backtrace for each
#     error ResourceOwnerEnlarge raises (the panic itself comes from get_error_stack_entry, which
#     the setting does not name), and the SQLSTATE and the source file, line and function of each
#     message. backtrace_functions takes a backtrace only when a function it names raises an
#     error; any other message costs one comparison of its function's name with that name.
#
# The read-back also holds the container's /dev/shm to 1 GiB, the service's `--shm-size=1g`.
# Docker gives a container 64 MiB, and Postgres keeps its dynamic shared memory there (parallel
# query workers' segments, dynamic_shared_memory_type = posix), so a segment that does not fit
# fails its query with "could not resize shared memory segment" rather than slowing it.
# --shm-size is a `docker create` option, not a server setting, so the read-back asks docker.
#
# A step that sets DATA_TMPFS to a directory also holds the container to a tmpfs mounted there,
# the service's `--tmpfs <directory>:...` option, as docker inspect reports HostConfig.Tmpfs. A
# service whose data directory is a tmpfs copies each test database's files in memory, and a
# job that asks for one would otherwise run on the image's volume with nothing that names it. A
# step that sets none asks docker nothing about tmpfs.
#
# The health check in the same `options:` probes every second until the server first answers
# (--health-start-interval 1s, within a --health-start-period of 60 s) and every 10 s after that.
# The runner's "Initialize containers" waits for the first healthy probe, so the probe's interval
# is a wait every job pays: in dispatch-memory job 139546656768 the server took connections 0.95 s
# after `docker start`, but the first probe of a 10 s interval ran at 10 s and the runner read
# "healthy" at 14.7 s. The probe asks over TCP (-h 127.0.0.1): the image's entrypoint first runs
# a server on the Unix socket alone to create the database, then stops it and starts the real
# one, and a probe over the socket can answer from the first.
#
# What it prints: first a line naming the list it holds the server to, `<service id>: the settings
# list of <repository>@<sha>, the workflow revision that defined the service, which is the
# checked-out commit` (or `..., beside the checked-out commit <sha>` for a revision it read from
# git), or with no revision `<service id>: no workflow revision given, so the settings list of the
# checked-out commit <sha>`. Then one line, `<service id>: <container id>: fsync=off ...
# shm_size=1073741824 [data_tmpfs=<directory>] (shared_memory_size=<n>MB)`, the values as the
# server and docker reported them, and before it an ::error:: for each one that differs, naming
# the service, the setting, what it read and what it wants. It reads all of them before it exits
# 1, so one red step names every setting that is off. A read that docker cannot make ends it at
# once with an ::error::
# naming the service and the container. WORKFLOW_REPOSITORY or WORKFLOW_SHA set without the other,
# empty, or of another shape, a checkout whose commit git cannot read, and a revision whose list it
# cannot read (the fetch, the file at that commit, its --command, or a line of another shape) each
# end it before it asks docker anything, with an ::error:: naming the service and the variable or
# the revision. The one for a line of another shape shows a line break in what the copy printed
# as `\n` or `\r`, since the runner reads each line of a step's output on its own and would
# annotate only the line before the break.
#
# Run from anywhere: the checkout is the git repository this file is in, found from the file's own
# path. With no revision (neither variable set) it reads only that checkout's commit, to name it,
# and outside a git checkout it names this copy of the script instead. With one it reads the
# checkout's commit, and it reads the revision's own copy of this file from the checkout wherever
# the checkout holds that commit, as it does in a job that ran .github/scripts/fetch-main-history.sh
# after its checkout. A job whose checkout stays one commit deep, as actions/checkout leaves it
# (a job that reads no history runs no history step), holds its own commit alone: the script then
# fetches that one commit by its sha from
# ${GITHUB_SERVER_URL:-https://github.com}/<repository>, without its files, into a scratch
# repository of its own that it deletes after the read, and reads the file from there. It fetches
# into no checkout and no clone: a fetch with a depth would make a developer's whole clone shallow,
# and one without a depth would pull a whole history into a job that reads one file. The
# checkout's HEAD, refs and files are left as they were, and this repository is public, so the
# job's checkout needs no credential for the fetch. Its test is
# .github/scripts/postgres-service-settings.test.sh, which a test leg of ci.yaml runs.
set -euo pipefail
shopt -s inherit_errexit

# The server's command line, setting by setting, as `show` reports each one. A step that names
# another workflow revision has the server held to that revision's list in its place.
settings=(fsync=off full_page_writes=off synchronous_commit=off max_connections=1055 max_prepared_transactions=10 pg_textsearch.compress_segments=off backtrace_functions=ResourceOwnerEnlarge log_error_verbosity=verbose)
# The service's --shm-size=1g, as docker inspect reports HostConfig.ShmSize.
shm_size=1073741824

usage() {
  echo "::error::postgres-service-settings.sh takes --command, or two arguments, the service's" \
    "container id and its service id: .github/scripts/postgres-service-settings.sh <container id>" \
    "<service id>, with the repository and commit of the workflow file that defines the job in" \
    "WORKFLOW_REPOSITORY and WORKFLOW_SHA, or neither. It was given: $*"
  exit 1
}

# revision_variable <variable> <expression> <the other variable>: refuses a variable of the
# workflow revision that is unset while the other is set, as an `env:` that sets only one of the
# two leaves it, or set but empty, as the step's expression gives it where the runner has no such
# value.
revision_variable() {
  if [ -z "${!1+set}" ]; then
    echo "::error::$label: $1 is unset while $3 is set: the read-back step's env: must set $1 to" \
      "\${{ $2 }} beside $3"
    exit 1
  fi
  if [ -z "${!1}" ]; then
    echo "::error::$label: $1 is empty: the \${{ $2 }} the read-back step's env: sets it to evaluated empty"
    exit 1
  fi
}

# refuse <variable> <value> <shape>: a variable of the workflow revision that is not of its shape.
refuse() {
  echo "::error::$label: $1 is '$2', not $3"
  exit 1
}

# list_from <line>: the settings of a line `postgres -c <name>=<value> ...` into the array
# settings, in order, in place of this copy's list; status 1 for a line of any other shape, which
# leaves settings as it was. A name is a Postgres setting's, letters, digits, `_` and `.`, so no
# line can put anything but a setting into a `show`.
list_from() {
  local -a words parsed=()
  local index
  [[ $1 != *$'\n'* ]] || return 1
  read -ra words <<<"$1"
  [ "${#words[@]}" -ge 3 ] && [ "$((${#words[@]} % 2))" -eq 1 ] && [ "${words[0]}" = postgres ] || return 1
  for ((index = 1; index < ${#words[@]}; index += 2)); do
    [ "${words[index]}" = -c ] && [[ ${words[index + 1]} =~ ^[A-Za-z_][A-Za-z0-9_.]*=.+$ ]] || return 1
    parsed+=("${words[index + 1]}")
  done
  settings=("${parsed[@]}")
}

if [ "${1:-}" = --command ]; then
  [ "$#" -eq 1 ] || usage "$@"
  line=postgres
  for setting in "${settings[@]}"; do
    line+=" -c $setting"
  done
  echo "$line"
  exit 0
fi

[ "$#" -eq 2 ] || usage "$@"
id=$1
label=$2
[ -n "$label" ] || usage "$@"
if [ -z "$id" ]; then
  echo "::error::$label: the container id is empty, which is what the runner gives a step for" \
    "a service id the job does not declare"
  exit 1
fi

# The checkout: the git repository this file is in, wherever the step runs it from.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# This file's path in the repository, where each revision holds its copy.
self=.github/scripts/postgres-service-settings.sh
# The workflow revision, from the step's own env: (the header says why not from the arguments).
if [ -z "${WORKFLOW_REPOSITORY+set}" ] && [ -z "${WORKFLOW_SHA+set}" ]; then
  if head=$(git -C "$here" rev-parse HEAD 2>/dev/null); then
    origin="the checked-out commit $head"
  else
    origin="this copy of the script, as git reads no checked-out commit at $here"
  fi
  echo "$label: no workflow revision given, so the settings list of $origin"
else
  revision_variable WORKFLOW_REPOSITORY job.workflow_repository WORKFLOW_SHA
  revision_variable WORKFLOW_SHA job.workflow_sha WORKFLOW_REPOSITORY
  repository=$WORKFLOW_REPOSITORY
  sha=$WORKFLOW_SHA
  [[ $repository =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
    refuse WORKFLOW_REPOSITORY "$repository" "<owner>/<repository>"
  # The shape lets `.` and `..` through as an owner or a name, and the repository is put into the
  # fetch URL below, where such a segment would name another path of the server than a repository.
  owner=${repository%/*}
  name=${repository#*/}
  [[ $owner != . && $owner != .. && $name != . && $name != .. ]] ||
    refuse WORKFLOW_REPOSITORY "$repository" "<owner>/<repository>: a \`.\` or \`..\` segment names no repository, and the value is put into the fetch URL"
  [[ $sha =~ ^[0-9a-f]{40}$ ]] ||
    refuse WORKFLOW_SHA "$sha" "a commit's sha, 40 lowercase hex digits"
  at=$repository@$sha
  if ! head=$(git -C "$here" rev-parse HEAD); then
    echo "::error::$label: git could not read the checked-out commit at $here, which the" \
      "workflow revision $at is compared with"
    exit 1
  fi
  if [ "$sha" = "$head" ]; then
    relation="which is the checked-out commit"
  else
    # The revision's list is the line its own copy of this file prints with --command. The
    # checkout holds the revision where its job fetched the history; where it does not, the one
    # commit is fetched into a scratch repository of the script's own, without its files
    # (--filter=blob:none), and the `git show` below fetches the one file it reads from the same
    # URL. The header says why neither the checkout nor a developer's clone is fetched into.
    #
    # GIT_NO_LAZY_FETCH holds the question to what the checkout's own object store holds: the
    # history step's fetch leaves the files out, which makes the checkout a partial clone, where
    # git fetches any object a read names from the checkout's own origin, so this test would
    # answer true for every commit that origin holds and fetch that commit, with its history,
    # into the checkout. A git that does not know the variable ignores it, and the test then
    # answers through that fetch.
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    from=$here
    if ! GIT_NO_LAZY_FETCH=1 git -C "$here" cat-file -e "$sha^{commit}" 2>/dev/null; then
      url=${GITHUB_SERVER_URL:-https://github.com}/$repository
      from=$scratch
      # No automatic maintenance: a fetch can start it in the background, writing into the
      # repository after the fetch returns, and a write that overlaps the EXIT trap's removal can
      # make the removal fail, which then replaces the run's exit code.
      if ! (git init -q "$scratch" && git -C "$scratch" remote add origin "$url" &&
        git -C "$scratch" config maintenance.auto false &&
        git -C "$scratch" fetch --quiet --depth=1 --no-tags --filter=blob:none origin "$sha"); then
        echo "::error::$label: git could not fetch the workflow revision $at from $url into a" \
          "scratch repository of its own"
        exit 1
      fi
    fi
    copy=$scratch/copy
    if ! git -C "$from" show "$sha:$self" >"$copy"; then
      echo "::error::$label: git could not read $self at the workflow revision $at"
      exit 1
    fi
    status=0
    line=$(bash "$copy" --command </dev/null) || status=$?
    if [ "$status" -ne 0 ]; then
      echo "::error::$label: $self --command at the workflow revision $at exited $status, so it" \
        "gives no settings list"
      exit 1
    fi
    if ! list_from "$line"; then
      # The runner reads each line of a step's output on its own, and ends one at a carriage
      # return too, so each line break of what the copy printed is shown, not written.
      shown=${line//$'\r'/\\r}
      shown=${shown//$'\n'/\\n}
      echo "::error::$label: $self --command at the workflow revision $at printed '$shown', not" \
        "postgres and one or more -c <name>=<value>"
      exit 1
    fi
    relation="beside the checked-out commit $head"
  fi
  echo "$label: the settings list of $at, the workflow revision that defined the service," \
    "$relation"
fi

# One docker exec for every setting: psql prints one line per -c, in order.
shows=()
for want in "${settings[@]}"; do
  shows+=(-c "show ${want%%=*}")
done
shows+=(-c "show shared_memory_size")
if ! values=$(docker exec "$id" psql -U postgres -XAt -v ON_ERROR_STOP=1 "${shows[@]}"); then
  echo "::error::$label: docker exec into $id could not read the server's settings"
  exit 1
fi
mapfile -t read_values <<<"$values"
if [ "${#read_values[@]}" -ne $((${#settings[@]} + 1)) ]; then
  echo "::error::$label: the server in $id answered ${#read_values[@]} lines for" \
    "$((${#settings[@]} + 1)) settings: $values"
  exit 1
fi
if ! shm=$(docker inspect --format '{{.HostConfig.ShmSize}}' "$id"); then
  echo "::error::$label: docker inspect could not read the shared memory size of $id"
  exit 1
fi
if [ -n "${DATA_TMPFS:-}" ] && ! tmpfs=$(docker inspect --format '{{json .HostConfig.Tmpfs}}' "$id"); then
  echo "::error::$label: docker inspect could not read the tmpfs mounts of $id"
  exit 1
fi

failed=0
read_back=
for index in "${!settings[@]}"; do
  want=${settings[$index]}
  setting=${want%%=*}
  value=${read_values[$index]}
  read_back+=" $setting=$value"
  if [ "$value" != "${want#*=}" ]; then
    echo "::error::the Postgres service $label reports $setting=$value, not ${want#*=}"
    failed=1
  fi
done
read_back+=" shm_size=$shm"
if [ "$shm" != "$shm_size" ]; then
  echo "::error::the Postgres service $label has a /dev/shm of $shm bytes, not $shm_size (--shm-size=1g)"
  failed=1
fi
if [ -n "${DATA_TMPFS:-}" ]; then
  if [[ $tmpfs == *"\"$DATA_TMPFS\":"* ]]; then
    read_back+=" data_tmpfs=$DATA_TMPFS"
  else
    echo "::error::the Postgres service $label has no tmpfs at $DATA_TMPFS (--tmpfs $DATA_TMPFS); docker reports $tmpfs"
    failed=1
  fi
fi
echo "$label: $id:$read_back (shared_memory_size=${read_values[${#settings[@]}]})"
exit "$failed"
