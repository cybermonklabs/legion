# shellcheck shell=bash
# The steps of a GitHub Actions job, run in a shell harness as the runner runs them: the library
# the tool fallback carriers source (.github/ci/jobs/tool-fallback.test.sh and
# tool-fallback-arm.test.sh), each of which runs real composite actions as a job's steps, from the
# root of a copy of its target's files (bazel/sh/harness.sh).
#
#   job_start <job id>
#       The job's own environment: RUNNER_TEMP, an empty directory under $TEST_TMPDIR (or under a
#       directory of mktemp's off Bazel), GITHUB_WORKSPACE the working directory, GITHUB_JOB the
#       job's id, and HOME a directory of the job's own, so two jobs of one harness share nothing a
#       step installed. It registers the job's end with `trap ... EXIT`.
#
#   step [--id <id>] [--continue-on-error] [--timeout <seconds>] [--env <NAME=value>]...
#        -- <command> [<argument>...]
#       One step: the command, in a subshell, with the job's environment, each --env over it, and
#       a GITHUB_ENV, GITHUB_PATH and GITHUB_OUTPUT file of its own. After it, each variable it wrote
#       to GITHUB_ENV is exported for every later step, each directory it wrote to GITHUB_PATH goes
#       first on PATH, and with --id each output it wrote to GITHUB_OUTPUT is what `output <id>
#       <name>` prints and its result is what `outcome <id>` prints, success or failure.
#       --timeout ends the step at that many seconds with timeout(1), which leaves the step a
#       failure, as a step's `timeout-minutes` does on a runner.
#       A step that fails ends the job, as a failed step skips every later one on a runner, but
#       for --continue-on-error, which leaves its outcome `failure` and the job going.
#
#   uses [the options of step] <action directory> [<input>=<value>...]
#       A step that runs that composite action of .github/actions with the Bazel-built
#       ci-composite command (CI_COMPOSITE, the target's rootpath in its copied runfiles).
#
#   output <id> <name>     what the step of that id wrote to GITHUB_OUTPUT under that name
#   outcome <id>           success or failure, the result of the step of that id
#   STEP_LOGS[id]          combined output of the actual step, retained in RUNNER_TEMP
#   STEP_STARTED[id]      UTC start mark of that process
#   STEP_FINISHED[id]     UTC end mark of that process
#   STEP_STATUSES[id]     its actual process status, apart from its Actions outcome
#   now                    the whole number of seconds since the epoch, the mark a carrier takes
#                          before each install with nowhere to go
#
# The job's end, on every exit, success or not: it stops and waits for the carrier's origin and
# fault proxy, using only their recorded PIDs after checking that their current command lines
# still name this job's own proof directory ($RUNNER_TEMP/ci-tools-proof). A live PID whose
# command line names none is read again for up to half a second before the job's end leaves it
# alone, since a server inside its exec shows such a command line for a moment.

declare -gA STEP_OUTPUTS=() STEP_OUTCOMES=() STEP_LOGS=() STEP_STARTED=() STEP_FINISHED=() STEP_STATUSES=()

job_start() {
  local id=$1 base
  base=${TEST_TMPDIR:-}
  [ -n "$base" ] || base=$(mktemp -d)
  RUNNER_TEMP=$(mktemp -d "$base/$id.runner-temp.XXXXXX")
  HOME=$(mktemp -d "$base/$id.home.XXXXXX")
  export RUNNER_TEMP HOME
  export GITHUB_WORKSPACE=$PWD GITHUB_JOB=$id
  STEP_OUTPUTS=() STEP_OUTCOMES=() STEP_LOGS=() STEP_STARTED=() STEP_FINISHED=() STEP_STATUSES=()
  trap job_end EXIT
  echo "::group::job $id: RUNNER_TEMP=$RUNNER_TEMP HOME=$HOME"
}

# A recorded PID may already have exited. Never signal a reused PID belonging to another job.
# A server's command line names no proof-directory path for a moment between its fork and its
# exec, and reads empty, or part old and part new, while an exec runs. So one sample that names
# none is no proof that the PID is another job's: a live PID is read up to ten times, 0.05 s
# apart, before it is refused. A PID with no /proc entry is refused at once, and one that names
# the proof directory is owned at the first read that shows it.
_job_owns_server() {
  local pid=$1 argument samples=10
  [[ $pid =~ ^[0-9]+$ ]] && [ "$pid" -gt 1 ] || return 1
  while [ -r "/proc/$pid/cmdline" ]; do
    while IFS= read -r -d '' argument; do
      [[ $argument != "$RUNNER_TEMP/ci-tools-proof/"* ]] || return 0
    done < "/proc/$pid/cmdline"
    samples=$((samples - 1))
    [ "$samples" -gt 0 ] || return 1
    sleep 0.05
  done
  return 1
}

job_end() {
  local status=${1:-$?} server pid
  local -a owned=()
  for server in origin fault; do
    if [ -r "$RUNNER_TEMP/ci-tools-proof/$server.pid" ]; then
      read -r pid < "$RUNNER_TEMP/ci-tools-proof/$server.pid" || continue
      if _job_owns_server "$pid"; then
        kill "$pid" 2>/dev/null || true
        owned+=("$pid")
      fi
    fi
  done
  for pid in "${owned[@]}"; do
    # A server may have been reparented when the step that started it ended. wait
    # reaps a child we own; otherwise wait for this exact process to disappear.
    wait "$pid" 2>/dev/null || true
    while _job_owns_server "$pid"; do sleep 0.05; done
  done
  echo "::endgroup::"
  exit "$status"
}

# _apply_env <file>: each NAME=value and NAME<<DELIMITER pair of a GITHUB_ENV file, exported.
_apply_env() {
  local file=$1 line name delimiter value
  while IFS= read -r line || [ -n "$line" ]; do
    [ -n "$line" ] || continue
    if [[ $line =~ ^([A-Za-z_][A-Za-z0-9_]*)\<\<(.+)$ ]]; then
      name=${BASH_REMATCH[1]} delimiter=${BASH_REMATCH[2]} value=
      local first=1 ended=
      while IFS= read -r line; do
        if [ "$line" = "$delimiter" ]; then
          ended=1
          break
        fi
        if [ -n "$first" ]; then value=$line first=; else value+=$'\n'$line; fi
      done
      [ -n "$ended" ] || { echo "steps.sh: $file: $name<<$delimiter never ends" >&2; return 1; }
      export "$name=$value"
    elif [[ $line =~ ^([A-Za-z_][A-Za-z0-9_]*)=(.*)$ ]]; then
      export "${BASH_REMATCH[1]}=${BASH_REMATCH[2]}"
    else
      echo "steps.sh: $file: the line '$line' is neither NAME=value nor NAME<<DELIMITER" >&2
      return 1
    fi
  done < "$file"
}

# _apply_outputs <id> <file>: each pair of a GITHUB_OUTPUT file, kept under the step's id.
_apply_outputs() {
  local id=$1 file=$2 line name delimiter value
  while IFS= read -r line || [ -n "$line" ]; do
    [ -n "$line" ] || continue
    if [[ $line =~ ^([A-Za-z0-9_-]+)\<\<(.+)$ ]]; then
      name=${BASH_REMATCH[1]} delimiter=${BASH_REMATCH[2]} value=
      local first=1
      while IFS= read -r line && [ "$line" != "$delimiter" ]; do
        if [ -n "$first" ]; then value=$line first=; else value+=$'\n'$line; fi
      done
      STEP_OUTPUTS[$id/$name]=$value
    elif [[ $line =~ ^([A-Za-z0-9_-]+)=(.*)$ ]]; then
      STEP_OUTPUTS[$id/${BASH_REMATCH[1]}]=${BASH_REMATCH[2]}
    fi
  done < "$file"
}

step() {
  local id="" continue_on_error="" seconds="" status=0 dir line started finished
  local -a envs=() statuses=()
  while [ "$#" -gt 0 ]; do
    case $1 in
      --id) id=$2; shift 2 ;;
      --continue-on-error) continue_on_error=1; shift ;;
      --timeout) seconds=$2; shift 2 ;;
      --env) envs+=("$2"); shift 2 ;;
      --) shift; break ;;
      *) echo "steps.sh: step: unknown option '$1'" >&2; exit 2 ;;
    esac
  done
  [ "$#" -gt 0 ] || { echo "steps.sh: step: no command" >&2; exit 2; }
  dir=$(mktemp -d "$RUNNER_TEMP/step.XXXXXX")
  : > "$dir/env"
  : > "$dir/path"
  : > "$dir/output"
  echo "::group::step${id:+ $id}: $*"
  started=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  (
    export GITHUB_ENV="$dir/env" GITHUB_PATH="$dir/path" GITHUB_OUTPUT="$dir/output"
    [ "${#envs[@]}" -eq 0 ] || export "${envs[@]}"
    if [ -n "$seconds" ]; then
      exec timeout --kill-after=10 "$seconds" "$@"
    fi
    exec "$@"
  ) 2>&1 | tee "$dir/log" && statuses=("${PIPESTATUS[@]}") || statuses=("${PIPESTATUS[@]}")
  status=${statuses[0]}
  [ "${statuses[1]}" -eq 0 ] || { echo "steps.sh: cannot capture $dir/log" >&2; exit 1; }
  finished=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
  echo "::endgroup::"
  _apply_env "$dir/env"
  while IFS= read -r line || [ -n "$line" ]; do
    [ -z "$line" ] || PATH="$line:$PATH"
  done < "$dir/path"
  export PATH
  if [ -n "$id" ]; then
    _apply_outputs "$id" "$dir/output"
    if [ "$status" -eq 0 ]; then STEP_OUTCOMES[$id]=success; else STEP_OUTCOMES[$id]=failure; fi
    STEP_LOGS[$id]="$dir/log"
    STEP_STARTED[$id]=$started
    STEP_FINISHED[$id]=$finished
    STEP_STATUSES[$id]=$status
    printf 'step %s: status=%s started=%s finished=%s log=%s\n' "$id" \
      "${STEP_STATUSES[$id]}" "${STEP_STARTED[$id]}" "${STEP_FINISHED[$id]}" "${STEP_LOGS[$id]}"
  fi
  # Named-step output is test-side evidence. Keep it until the job's owned temp tree goes.
  if [ -z "$id" ]; then rm -rf "$dir"; fi
  if [ "$status" -ne 0 ]; then
    if [ -n "$continue_on_error" ]; then
      echo "step${id:+ $id}: exited $status, and the job goes on (continue-on-error)"
    else
      echo "::error::step${id:+ $id}: $* exited $status, so the job fails here" >&2
      exit 1
    fi
  fi
}

uses() {
  local -a options=()
  while [ "$#" -gt 0 ]; do
    case $1 in
      --id | --timeout | --env) options+=("$1" "$2"); shift 2 ;;
      --continue-on-error) options+=("$1"); shift ;;
      *) break ;;
    esac
  done
  step "${options[@]}" -- "${CI_COMPOSITE:?set CI_COMPOSITE to the built ci-composite command}" "$@"
}

output() {
  [ -n "${STEP_OUTPUTS[$1/$2]+set}" ] || { echo "steps.sh: the step $1 wrote no output $2" >&2; exit 1; }
  printf '%s\n' "${STEP_OUTPUTS[$1/$2]}"
}

outcome() {
  [ -n "${STEP_OUTCOMES[$1]+set}" ] || { echo "steps.sh: no step of id $1 has run" >&2; exit 1; }
  printf '%s\n' "${STEP_OUTCOMES[$1]}"
}

now() { date +%s; }
