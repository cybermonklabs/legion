#!/usr/bin/env bash
# The settings every CI Postgres service starts with, and their read-back from the running server.
# This file is the source every service's `command:` line is held to.
#
#   .github/scripts/postgres-service-settings.sh --command
#   .github/scripts/postgres-service-settings.sh <container id> <service id>
#
# --command prints the server's command line, the value each Postgres service's `command:` in
# .github/workflows must carry. .github/scripts/check-workflow-files.sh (rule 7) runs this form and
# refuses a Postgres service whose `command:` is any other line; it refuses the lines that differ
# and writes none of them, so a change to a setting edits this file and each Postgres service's
# `command:` with it (22 services in 16 files at this writing; the check names each one it
# refuses). The second form reads the container's own command line from docker (its .Config.Cmd,
# the words the runner gave `docker create` after the image), reads back from the server each
# setting that command line asks for with `-c`, and fails unless each is what it asks for. The
# job definition and the checkout can come from two refs (ci-results-push.yaml calls main's
# ci-results.yaml on the pushed commit), so the command line the runner ran is the only source
# that names what the server was asked for. Rule 7 holds each workflow's `command:` to this
# script's `settings` at that workflow's own revision, so the container's command line is the
# settings list of the revision that defined the service: the read-back checks a service
# definition and its expected settings from one revision, also in a run whose job comes from
# main (ci-results.yaml@main) and whose checkout is a branch's commit. Every job with a Postgres
# service runs it in its step "Read the service's settings back", and check-workflow-files.sh
# refuses a job with no such step for each of its Postgres services.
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
# connections with nothing that names the cause. So the read-back compares the value the server
# reports for each `-c <name>=<value>` of the container's command line with that value as
# written, which a command line therefore writes as `show` reports it, and it refuses a container
# whose command line is not `postgres` with at least one `-c <name>=<value>`: the image's default
# command, `postgres` alone, is what a service runs whose `command:` the runner did not pass. A
# setting the server refuses never reaches this script: postgres exits, and the job fails in
# "Initialize containers".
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
#   max_connections = 1010. The Dispatch lanes need testlimits.ServerConnections plus the
#     superuser reserve of 3 (1004 + 3 = 1007 at this writing), which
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
#   backtrace_functions = ResourceOwnerEnlarge, log_error_verbosity = verbose. On 2026-11-25 the
#     server of CI job 139182217230 crashed with `PANIC:  ERRORDATA_STACK_SIZE exceeded` after
#     `ResourceOwnerEnlarge called after release started`, while a backend aborted a cancelled
#     statement, and a second fault in that backend, which the log did not name, raised the crash.
#     With these two, a recurrence logs the backtrace of the call that raised that error, and the
#     SQLSTATE and the source file, line and function of each message. backtrace_functions takes
#     a backtrace only when a function it names raises an error; any other message costs one
#     comparison of its function's name with that name. dispatch://INFRA-7577 carries that
#     crash's cause.
#
# The read-back also holds the container's /dev/shm to 1 GiB, the service's `--shm-size=1g`.
# Docker gives a container 64 MiB, and Postgres keeps its dynamic shared memory there (parallel
# query workers' segments, dynamic_shared_memory_type = posix), so a segment that does not fit
# fails its query with "could not resize shared memory segment" rather than slowing it.
# --shm-size is a `docker create` option, not a server setting, so the read-back asks docker.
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
# What it prints: one line, `<service id>: <container id>: fsync=off ... shm_size=1073741824
# (shared_memory_size=<n>MB)`, each setting of the container's command line in its order and the
# container's /dev/shm, the values as the server and docker reported them, and before it an
# ::error:: for each one that differs, naming the service, the setting, what it read and what the
# command line (for shm_size, --shm-size=1g) asks for. It reads all of them before it exits 1, so
# one red step names every setting that is off. Where the command line's settings are not this
# script's `settings`, a ::notice:: before them names both lists: a workflow from another ref ran
# this checkout's script, which is no failure. A command line that is not postgres with `-c`
# settings ends it at once with an ::error:: naming the service and that command line, and so
# does a read that docker cannot make, with an ::error:: naming the service and the container.
#
# Run from anywhere: it reads nothing of the checkout. Its test is
# .github/scripts/postgres-service-settings.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

# The server's command line, setting by setting, as `show` reports each one.
settings=(fsync=off full_page_writes=off synchronous_commit=off max_connections=1010 max_prepared_transactions=10 backtrace_functions=ResourceOwnerEnlarge log_error_verbosity=verbose)
# The service's --shm-size=1g, as docker inspect reports HostConfig.ShmSize.
shm_size=1073741824

usage() {
  echo "::error::postgres-service-settings.sh takes --command, or two arguments, the service's" \
    "container id and its service id: .github/scripts/postgres-service-settings.sh <container id>" \
    "<service id>. It was given: $*"
  exit 1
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

# One docker inspect for the container's /dev/shm and its command line: the size on the first
# line, then each word of .Config.Cmd, the words the runner gave `docker create` after the image,
# on a line of its own.
if ! inspected=$(docker inspect --format '{{println .HostConfig.ShmSize}}{{range .Config.Cmd}}{{println .}}{{end}}' "$id"); then
  echo "::error::$label: docker inspect could not read the command line and the shared memory size of $id"
  exit 1
fi
mapfile -t words <<<"$inspected"
shm=${words[0]}
words=("${words[@]:1}")
command_line=${words[*]}

# The settings to read back: each -c <name>=<value> of that command line, in order. Any other
# word after postgres sets nothing this reads.
command_settings=()
well_formed=true
[ "${words[0]:-}" = postgres ] || well_formed=false
for ((index = 1; index < ${#words[@]}; index++)); do
  [ "${words[index]}" = -c ] || continue
  index=$((index + 1))
  if [[ ${words[index]:-} = ?*=* ]]; then
    command_settings+=("${words[index]}")
  else
    well_formed=false
  fi
done
if [ "$well_formed" = false ] || [ "${#command_settings[@]}" -eq 0 ]; then
  echo "::error::the Postgres service $label runs '$command_line', not postgres and a" \
    "-c <name>=<value> for each of its settings: a service the runner gave no command: runs the" \
    "image's default, postgres alone, on the server's defaults"
  exit 1
fi
if [ "${command_settings[*]}" != "${settings[*]}" ]; then
  echo "::notice::the Postgres service $label was started with ${command_settings[*]}, and this" \
    "checkout's postgres-service-settings.sh sets ${settings[*]}: a workflow from another ref than" \
    "this checkout ran this step, such as main's ci-results.yaml, which a branch's push run calls," \
    "so the read-back holds the server to the settings it was started with. That is no failure:" \
    "rule 7 of check-workflow-files.sh holds each workflow of a checkout to this script's line"
fi

# One docker exec for every setting: psql prints one line per -c, in order.
shows=()
for want in "${command_settings[@]}"; do
  shows+=(-c "show ${want%%=*}")
done
shows+=(-c "show shared_memory_size")
if ! values=$(docker exec "$id" psql -U postgres -XAt -v ON_ERROR_STOP=1 "${shows[@]}"); then
  echo "::error::$label: docker exec into $id could not read the server's settings"
  exit 1
fi
mapfile -t read_values <<<"$values"
if [ "${#read_values[@]}" -ne $((${#command_settings[@]} + 1)) ]; then
  echo "::error::$label: the server in $id answered ${#read_values[@]} lines for" \
    "$((${#command_settings[@]} + 1)) settings: $values"
  exit 1
fi

failed=0
read_back=
for index in "${!command_settings[@]}"; do
  want=${command_settings[$index]}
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
echo "$label: $id:$read_back (shared_memory_size=${read_values[${#command_settings[@]}]})"
exit "$failed"
