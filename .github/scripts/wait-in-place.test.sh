#!/usr/bin/env bash
# Tests for .github/scripts/wait-in-place.sh, the step that holds a browser leg of
# dispatch-browser.yaml, tool-fallback or tool-fallback-arm on its own runner until its producers
# (binaries and dashboard, or the tool-copy step of ci-images) are ready, and fails it by name, or
# ends it with the marker of a producer cancelled from outside, within 30 seconds of a producer's
# end. Each row of the plan's state table is a function below; each case of a row runs the real
# wait-in-place.sh against a stand-in GitHub on a fake clock and reads what it did.
#
#   .github/scripts/wait-in-place.test.sh [script | s47 [<first p> <last p>] | workflows [<job id>...] | report | all | selftest]
#
# Groups:
#   script     the self-test of the fake clock and the stand-in GitHub, then every row that runs
#              wait-in-place.sh itself but S47: S1-S3, S4 (1), S5-S29, the timing half of S30,
#              S32 (1), S33-S36, S38-S40, S41 (a), S42, S44 and S46. A row whose script is missing
#              fails naming it.
#   s47        row S47, the sweep of 2,046 cases; with <first p> <last p>, the cases whose first
#              list read answers after p seconds for p from <first p> to <last p> (0 to 10), one
#              case at a time. CI's test step queues the sweep as four such slices beside the
#              other groups: as one harness of two clocks, this harness used 1,790 s of CPU, most
#              of it the sweep's, and held the test job for 29 of its 30 minutes (run
#              47600684306); as seven entries the job took 22.5 minutes (run 47621621646), where
#              the script group, queued after the slices, waited 530 s for a slot. So the step
#              queues script first: it is the one group that runs its rows one after another.
#   workflows  the inventory of the seven waiting jobs and the rows that run their workflow steps
#              (S4 (2)-(5), the guard half of S30, the --tools half of S35, S43, S45, and the
#              producers file); with job ids, those jobs' cases alone.
#   report     the rows that run the real classifier and reporter (S10 (b), S11 (b), S31, S37,
#              S40 (a)-(c) on the real classifier, S41 (b)).
#   all        script, the whole of s47, workflows and report, one after another.
#   selftest   only the clock, HTTP and process-group harness checks; no production prerequisite.
# Each group records failures without preventing the next group from running.
#
# Run it with the real gh first on PATH (in a pod, PATH="/usr/local/bin:$PATH"); it needs gh,
# curl, jq, python3, setsid, pkill and GNU coreutils, and the workflows and report groups need yq
# and python3's yaml module as well, and the report group git.
#
# The case
# --------
# Each case starts its own stand-in GitHub and fake clock, .github/scripts/wait-in-place-stand-in.py
# (its header says what it serves and how its clock advances), from a scenario the row writes:
# the run's jobs and how each changes over fake time, its artifacts, annotations and logs, and
# rules that delay, refuse or hold a request. A launcher then runs wait-in-place.sh as a step runs
# it, in a session of its own under a stand-in Runner.Worker (bash under that name, as
# gh-read.test.sh does), from the repository's root (where .github/workflows/ci.yaml is), with
# only this environment:
#   GITHUB_REPOSITORY=cybermonklabs/legion, GITHUB_RUN_ID (the scenario's run), GITHUB_RUN_ATTEMPT,
#   GITHUB_SERVER_URL=http://github.localhost, GITHUB_API_URL=http://api.github.localhost,
#   GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_OUTPUT and the runner's other files (in the case's
#   directory), GITHUB_ACTIONS=true, RUNNER_TEMP, TMPDIR, HOME, LANG;
#   GH_TOKEN, GH_HOST=github.localhost, GH_CONFIG_DIR, HTTP_PROXY and http_proxy (the stand-in),
#   with NO_PROXY and no_proxy empty, so gh and curl reach the stand-in as GitHub, and gh's quiet
#   settings GH_NO_UPDATE_NOTIFIER, GH_PROMPT_DISABLED, GH_TELEMETRY=false, DO_NOT_TRACK, NO_COLOR;
#   STEP_TIMEOUT_MINUTES (35 for shard and alone, 31 for multiprocess, 50 for a fallback, as the
#   plan sets them, or a row's shorter one), JOB_TIMEOUT_MINUTES, WAIT_CHECK_RUN_ID (the consumer
#   job's id in the list), WAIT_MERGE_GROUP_WORK, and in fallback mode
#   WAIT_IN_PLACE_PRODUCERS=ci-images;
#   CI_OK_REPLACE_SCRIPT, the plan's seam for the classifier: the classifier stand-in below, or
#   testdata/wait-in-place/classify-fault.sh in S19;
#   PATH, with the fake clock's date, sleep and timeout first (S35's own tools before them, and
#   bin-real in their place where a case runs the real timeout, below);
#   WAIT_TEST_CLOCK, WAIT_TEST_CASE (the case's directory) and WAIT_TEST_STAND_IN, which only the
#   harness's own commands read, and PYTHONDONTWRITEBYTECODE=1;
#   and what a row adds for its own commands: WAIT_TEST_PIDS where bin-real runs,
#   WAIT_TEST_LONG_CURL and WAIT_TEST_WAIT (S41 (a)), CLASSIFY_FAULT and CLASSIFY_FAULT_LOG (S19),
#   BUGGY (S29), and the environment of the real reporter and classifier in the report rows.
# WAIT_POLL_SECONDS, the plan's other seam, stays unset: the rows hold the wait to its 10-second
# grid.
#
# The fake clock, and what wait-in-place.sh keeps for it
# -------------------------------------------------------
# The rows assert exact fake times (an exit at +24 s, a poll at +10 s, a call killed at +29 s) and
# a 35-minute wait runs in seconds. The clock (in the stand-in) jumps from one timer to the next
# only once every process of the case waits in the kernel, so a fake second costs no real one,
# and concurrent calls each wait for their own timer: their fake times overlap rather than add up.
# The wait keeps four rules, all of which hold for it on a runner too; it needs no seam of its own
# for the clock, since a runner's date, sleep and timeout are also found on PATH:
#   1. It reads the time only by running `date` from PATH (`date +%s`, `date +%s.%N`, any format;
#      `date -d <time>` converts a time and is not the clock). Never bash's EPOCHSECONDS,
#      EPOCHREALTIME, SECONDS or printf '%(...)T', which read the real clock.
#   2. It lets time pass only by running `sleep` from PATH (whole or fractional seconds, in the
#      foreground or in the background beside `wait`/`wait -n`); never `read -t` or another wait
#      on the real clock.
#   3. It bounds each call by running `timeout` from PATH. The harness's timeout takes GNU's
#      options (-k/--kill-after, -s/--signal, -f/--foreground, -p/--preserve-status, -v) and
#      runs the real timeout around itself, so the call is in a process group of its own as GNU
#      makes it and a signal sent to that group, or to the timeout, reaches the call as it would;
#      it counts its duration in fake seconds: at the cap's fake time it sends the signal to the
#      command and its group (to the command alone under --foreground) and exits 124, and after
#      the kill-after it sends KILL (to the group: the caller then sees 137, as GNU's own KILL
#      gives). A duration of 0 never expires, as GNU's does not. A timer that fires holds the
#      clock until its owner acknowledges it: the timeout registers its kill-after or says DONE
#      once it has signalled, and a sleep closes its connection by exiting (the stand-in's header,
#      "Why the last two conditions").
#   4. Each process of the wait waits in the kernel only for the clock, a request to the stand-in,
#      a child or a pipe: GitHub is reached only through gh and curl, by HTTP through the
#      stand-in. A process that waited on anything else (a real sleep by its absolute path, a
#      socket of its own) would let the clock jump past it.
# The stand-in answers each request from the scenario as it stands at the request's start and
# sends the answer at start + the request's cost, so a call's cost against its cap decides
# whether it answers or is killed, at the cap's fake time. S41 (a), S41 (b) and the self-test of a
# leaked held request run the real timeout, curl and gh instead (each found with `command -v`,
# behind wrappers that log their pids: the bin-real directory), with the clock's date and sleep.
# The stand-in holds a request open there, which runs the clock in real time until its connection
# closes; in S41 (a) that is the poll at the wait limit, so the real timeout's real seconds decide it.
#
# What a case reads once the wait returns: its exit status; the fake second it returned at (the
# launcher reads the clock before anything else can move it); what it wrote to GITHUB_OUTPUT; its
# ::error:: lines (stdout and stderr); the stand-in's request log (each request's start, headers,
# answer and its end or close, in fake seconds); the clock's log (each sleep and cap); the
# classifier's calls; and every process of its session still alive at the instant it returned.
#
# The classifier stand-in
# -----------------------
# Until the real .github/scripts/ci-ok-replace.sh lands, CI_OK_REPLACE_SCRIPT is a stand-in that
# keeps its call: `classify <jobs file> <producer job name>`. It refuses (exit 2, naming each
# fault on stderr) a call whose jobs file is not one JSON array of job objects each with its
# steps, made from a directory without .github/workflows/ci.yaml, or without GH_TOKEN,
# GITHUB_REPOSITORY, GITHUB_RUN_ID or GITHUB_SERVER_URL; else, after the row's scripted delay on the
# fake clock, prints `<producer job name>\t<class>` with the row's scripted class and exits 0. It
# logs each call: its time, arguments, environment and a copy of the jobs file.
#
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
wait_script=$script_dir/wait-in-place.sh
stand_in=$script_dir/wait-in-place-stand-in.py
fixtures=$script_dir/testdata/wait-in-place
go_cpu=$script_dir/testdata/go-cpu
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

for tool in gh curl jq python3 setsid pkill timeout date sleep; do
  if ! command -v "$tool" > /dev/null; then
    echo "wait-in-place.test.sh needs $tool on PATH" >&2
    exit 1
  fi
done
real_gh=$(command -v gh)
real_curl=$(command -v curl)
real_timeout=$(command -v timeout)
real_date=$(command -v date)
real_bash=$(command -v bash)
real_sleep=$(command -v sleep)
base_path=$PATH

# Second 0 of the fake clock: the wait's entry in every case, 2026-12-05T10:00:00Z, which the
# fixtures moved onto the fake clock count from (testdata/wait-in-place/README.md).
ENTRY=1796464800

# The jobs and artifacts the rows read, from the fixtures.
RUN_BROWSER=47131170834
ID_BIN=144345983672
ID_DASH=144345983966
ID_SHARD=144351028927
ID_MP=144351028998
ART_BIN=15739200974
ART_DASH=15738791194
RUN_FALLBACK=47226227529
ID_CHANGES=144684063005
ID_CI=144511170803
ID_CISKIP=144691449969
ID_TF=144691453475
ID_TFA=144691452523
FILL="Fill the copy of every tool asset the package does not hold"
COPY="Copy every image the package does not hold"
REPORT_STEP="Report ci-ok when this job decides a merge-group run"
BUILD_STEP="Build the binaries the browser suite runs"
SHA_BASE=1111111111111111111111111111111111111111
SHA_HEAD=2222222222222222222222222222222222222222
QUEUE_REF=refs/heads/gh-readonly-queue/main/pr-1-$SHA_HEAD

# ---------------------------------------------------------------------------------------------
# The work directory, the clock's commands, the launcher and the classifier stand-in. A case run
# by S47's xargs reuses its row's (WAIT_TEST_WORK).

if [ -n "${WAIT_TEST_WORK:-}" ]; then
  work=$WAIT_TEST_WORK
  owns_work=''
else
  work=$(mktemp -d)
  owns_work=1
fi
stand_in_pids=()
cleanup() {
  local pid
  for pid in "${stand_in_pids[@]}"; do
    kill "$pid" 2> /dev/null || true
  done
  [ -z "$owns_work" ] || rm -rf "$work"
}
trap cleanup EXIT

make_commands() {
  mkdir -p "$work/bin" "$work/bin-fake" "$work/bin-real" "$work/cases" "$work/home" "$work/gh-config"
  ln -sf "$real_bash" "$work/bin/Runner.Worker"

  # date: the clock's time for a read of the time; any other use (-d, -r, -f, -s) is the real
  # date's. The now file is `<fake epoch> <real epoch> <rate>` (wait-in-place-stand-in.py).
  {
    printf '#!/usr/bin/env bash\nreal_date=%q\n' "$real_date"
    cat << 'SH'
for arg; do
  case $arg in -d* | --date* | -r* | --reference* | -f* | --file* | -s* | --set*) exec "$real_date" "$@" ;; esac
done
read -r base rbase rate < "$WAIT_TEST_CLOCK/now"
now=$base
if [ "$rate" = 1 ]; then
  now=$(awk -v b="$base" -v r="$rbase" -v n="$("$real_date" +%s.%N)" 'BEGIN { printf "%.6f", b + n - r }')
fi
if [ "$#" -eq 1 ] && [ "$1" = +%s ]; then
  printf '%s\n' "${now%%.*}"
  exit 0
fi
exec "$real_date" -d "@$now" "$@"
SH
  } > "$work/bin-fake/date"

  # sleep: one timer of the clock's, the arguments summed as GNU sleep sums them.
  cat > "$work/bin-fake/sleep" << 'SH'
#!/usr/bin/env bash
exec 3<> "/dev/tcp/127.0.0.1/$(< "$WAIT_TEST_CLOCK/clock-port")" || exit 125
printf 'SLEEP %s\n' "$*" >&3
IFS= read -r reply <&3 || exit 125
case $reply in OK*) ;; *) echo "sleep: ${reply#ERR }" >&2; exit 1 ;; esac
IFS= read -r _ <&3 || exit 125
SH

  # timeout: GNU's options; the duration counted on the clock (see the header, rule 3).
  {
    printf '#!/usr/bin/env bash\nreal_timeout=%q\n' "$real_timeout"
    cat << 'SH'
self=$0

# inner <foreground> <kill-after> <signal> <preserve> <verbose> <duration> <command>...: runs the
# command, as a child in this process's group, until it ends or the clock fires the cap.
inner() {
  local fg=$1 kill_after=$2 sig=$3 preserve=$4 verbose=$5 duration=$6
  shift 6
  exec 3<> "/dev/tcp/127.0.0.1/$(< "$WAIT_TEST_CLOCK/clock-port")" || exit 125
  printf 'CAP %s\n' "$duration" >&3
  local reply
  IFS= read -r reply <&3 || exit 125
  case $reply in OK*) ;; *) echo "timeout: invalid time interval '$duration'" >&2; exit 125 ;; esac
  local in child status handled=0 timed_out=0 killed=0 watcher
  exec {in}<&0
  "$@" <&"$in" 3>&- {in}<&- &
  child=$!
  exec {in}<&-
  fired=0
  trap 'fired=$((fired + 1))' USR1
  if [ "$fg" = 1 ]; then
    trap 'kill -TERM "$child" 2> /dev/null' TERM
    trap 'kill -INT "$child" 2> /dev/null' INT
    trap 'kill -HUP "$child" 2> /dev/null' HUP
  fi
  watch() {
    (
      while IFS= read -r line <&3; do
        case $line in FIRED*) kill -USR1 "$$" 2> /dev/null || exit 0 ;; esac
      done
    ) &
    watcher=$!
  }
  # The clock holds its time from a FIRED until this connection acknowledges it, so each fired
  # timer ends in the KILLAFTER registration, in DONE or in this process's exit. The watcher is
  # reaped first, so the reply to DONE reaches this shell and not a dying watcher.
  stop_watch() {
    kill -KILL "$watcher" 2> /dev/null
    # wait reaps the watcher, or gives its status where bash already reaped it; a pid test could
    # meet another process that took the number.
    wait "$watcher" 2> /dev/null || :
  }
  acknowledge() {
    printf 'DONE\n' >&3
    # The reply must be read: an unread byte in this socket holds the clock (the stand-in's
    # in-flight hold). A signal this shell traps (TERM under --foreground) cuts read short with a
    # status above 128, so read again; EOF ends it.
    local read_status
    while :; do
      read_status=0
      IFS= read -r _ <&3 || read_status=$?
      [ "$read_status" -gt 128 ] || break
    done
  }
  watch
  while :; do
    status=0
    wait "$child" || status=$?
    if [ "$fired" -gt "$handled" ]; then
      handled=$((handled + 1))
      stop_watch
      if [ "$handled" = 1 ]; then
        timed_out=1
        [ -z "$verbose" ] || echo "timeout: sending signal $sig to command '$1'" >&2
        if [ "$fg" = 1 ]; then
          kill -s "$sig" "$child" 2> /dev/null
        else
          trap '' "$sig"
          kill -s "$sig" "$child" 2> /dev/null
          kill -s "$sig" 0 2> /dev/null
        fi
        if [ -n "$kill_after" ]; then
          printf 'KILLAFTER %s\n' "$kill_after" >&3
          watch
        else
          acknowledge
        fi
      else
        [ -z "$verbose" ] || echo "timeout: sending signal KILL to command '$1'" >&2
        if [ "$fg" = 1 ]; then
          kill -KILL "$child" 2> /dev/null
          killed=1
          acknowledge
        else
          kill -KILL 0
        fi
      fi
      continue
    fi
    if [ "$status" -ne 127 ] && kill -0 "$child" 2> /dev/null; then
      continue
    fi
    break
  done
  kill -KILL "$watcher" 2> /dev/null
  # GNU's timeout under --foreground exits 137 once its kill-after killed the command (coreutils
  # 9.7, measured), and 124 for a command its first signal ended.
  if [ "$killed" = 1 ]; then
    exit 137
  fi
  if [ "$timed_out" = 1 ] && [ -z "$preserve" ]; then
    exit 124
  fi
  exit "$status"
}

if [ "${1:-}" = --wait-in-place-inner ]; then
  shift
  inner "$@"
fi
fg='' kill_after='' sig=TERM preserve='' verbose=''
while [ "$#" -gt 0 ]; do
  case $1 in
    -f | --foreground) fg=1 ;;
    -p | --preserve-status) preserve=1 ;;
    -v | --verbose) verbose=1 ;;
    -k | --kill-after) kill_after=$2; shift ;;
    -k*) kill_after=${1#-k} ;;
    --kill-after=*) kill_after=${1#*=} ;;
    -s | --signal) sig=$2; shift ;;
    -s*) sig=${1#-s} ;;
    --signal=*) sig=${1#*=} ;;
    --) shift; break ;;
    -*) echo "timeout: unrecognized option '$1'" >&2; exit 125 ;;
    *) break ;;
  esac
  shift
done
if [ "$#" -lt 2 ]; then
  echo "timeout: missing operand" >&2
  exit 125
fi
duration=$1
shift
sig=${sig#SIG}
if [ -n "$fg" ]; then
  exec "$self" --wait-in-place-inner 1 "$kill_after" "$sig" "$preserve" "$verbose" "$duration" "$@"
fi
# The real timeout, with a duration that never expires, makes the process group and passes on a
# signal sent to it as GNU's does; the cap is the inner one's, on the fake clock.
exec "$real_timeout" ${kill_after:+--kill-after="$kill_after"} 0 \
  "$self" --wait-in-place-inner 0 "$kill_after" "$sig" "$preserve" "$verbose" "$duration" "$@"
SH
  } > "$work/bin-fake/timeout"

  # bin-real (S41 (a), S41 (b) and the self-test of a leaked held request): the clock's date and
  # sleep, the real timeout from PATH, and curl and gh behind wrappers that log
  # `<pid> <command and arguments>` to WAIT_TEST_PIDS and exec the real one. WAIT_TEST_LONG_CURL
  # makes the curl wrapper set curl's own --max-time to 600 s, and add it where the command line
  # has none.
  cp "$work/bin-fake/date" "$work/bin-fake/sleep" "$work/bin-real/"
  {
    # Expand these in the generated wrapper, not while writing it.
    # shellcheck disable=SC2016
    printf '#!/usr/bin/env bash\nprintf "%%s curl %%s\\n" "$$" "$*" >> "$WAIT_TEST_PIDS"\n'
    cat << 'SH'
if [ -n "${WAIT_TEST_LONG_CURL:-}" ]; then
  args=() bounded=''
  while [ "$#" -gt 0 ]; do
    case $1 in
      --max-time | -m) args+=("$1" 600); bounded=1; shift 2 ;;
      --max-time=*) args+=(--max-time=600); bounded=1; shift ;;
      *) args+=("$1"); shift ;;
    esac
  done
  [ -n "$bounded" ] || args=(--max-time 600 "${args[@]}")
  set -- "${args[@]}"
fi
SH
    printf 'exec %q "$@"\n' "$real_curl"
  } > "$work/bin-real/curl"
  # shellcheck disable=SC2016
  printf '#!/usr/bin/env bash\nprintf "%%s gh %%s\\n" "$$" "$*" >> "$WAIT_TEST_PIDS"\nexec %q "$@"\n' \
    "$real_gh" > "$work/bin-real/gh"

  # The step parent snapshots request states/descriptors in-process as soon as wait returns.
  cat > "$work/launcher" << 'SH'
#!/usr/bin/env bash
exec python3 "$WAIT_TEST_STAND_IN" --launch "$@"
SH

  # The classifier stand-in (see the header).
  cat > "$work/classify-stand-in.sh" << 'SH'
#!/usr/bin/env bash
# The stand-in for .github/scripts/ci-ok-replace.sh classify <jobs file> <producer job name>.
set -uo pipefail
case_dir=${WAIT_TEST_CASE:?}
start=$(date +%s.%N)
problems=()
if [ "$#" -ne 3 ] || [ "$1" != classify ]; then
  problems+=("its arguments are not: classify <jobs file> <producer job name>")
fi
jobs=${2:-}
name=${3:-}
copy=$case_dir/classify-jobs-$$.json
cp -- "$jobs" "$copy" 2> /dev/null || { problems+=("no jobs file at '$jobs'"); : > "$copy"; }
if ! jq -e 'type == "array" and length > 0 and all(.[]; type == "object" and (.id | type) == "number" and (.name | type) == "string" and (.steps | type) == "array")' "$copy" > /dev/null 2>&1; then
  problems+=("the jobs file is not one JSON array of job objects, each with its steps")
fi
[ -f .github/workflows/ci.yaml ] || problems+=(".github/workflows/ci.yaml is not in its working directory, $PWD")
for var in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_SERVER_URL; do
  [ -n "${!var:-}" ] || problems+=("$var is not set")
done
answer=$(awk -F '\t' -v n="$name" '$1 == n { print $2 "\t" $3; exit }' "$case_dir/classify")
[ -n "$answer" ] || problems+=("the row scripted no class for '$name'")
printf '%s\n' "${problems[@]}" | jq -R . | jq -sc --arg t "$start" --arg name "$name" --arg copy "$copy" \
  --arg cwd "$PWD" --arg pid "$$" \
  '{event: "call", t: ($t | tonumber), pid: $pid, name: $name, jobs: $copy, cwd: $cwd,
    problems: map(select(. != "")), env: $ENV | with_entries(select(.key | test("^(GH_TOKEN|GITHUB_REPOSITORY|GITHUB_RUN_ID|GITHUB_SERVER_URL|GH_READ_DEADLINE|CI_OK_REPLACE_STATE)$")))}' \
  >> "$case_dir/classify.log"
if [ "${#problems[@]}" -gt 0 ]; then
  printf 'ci-ok-replace.sh classify (the stand-in): %s\n' "${problems[@]}" >&2
  exit 2
fi
delay=${answer%%$'\t'*}
class=${answer#*$'\t'}
if [ "$delay" != 0 ]; then
  exec 3<> "/dev/tcp/127.0.0.1/$(< "$WAIT_TEST_CLOCK/clock-port")" || exit 125
  printf 'ANSWER %s\n' "$delay" >&3
  IFS= read -r _ <&3
  IFS= read -r _ <&3 || exit 125
  # Closing is the acknowledgement of the FIRED; no child below inherits the connection.
  exec 3>&-
fi
printf '%s\t%s\n' "$name" "$class"
jq -nc --arg t "$(date +%s.%N)" --arg pid "$$" --arg class "$class" '{event: "answer", t: ($t | tonumber), pid: $pid, class: $class}' >> "$case_dir/classify.log"
SH

  # An observer, not a classifier: retain the exact call and jobs, then exec the real script.
  {
    printf '#!/usr/bin/env bash\nreal_classifier=%q\n' "$script_dir/ci-ok-replace.sh"
    cat << 'SH'
copy=$WAIT_TEST_CASE/classify-jobs-$$.json
cp -- "$2" "$copy" || exit 2
jq -nc --arg t "$(date +%s.%N)" --arg name "$3" --arg copy "$copy" \
  --arg cwd "$PWD" --arg pid "$$" \
  '{event:"call", t:($t|tonumber), pid:$pid, name:$name, jobs:$copy, cwd:$cwd, env:$ENV}' \
  >> "$WAIT_TEST_CASE/classify.log"
exec "$real_classifier" "$@"
SH
  } > "$work/classify-real.sh"
  chmod +x "$work/classify-real.sh"

  chmod +x "$work/bin-fake/"* "$work/bin-real/"* "$work/launcher" "$work/classify-stand-in.sh"
}

# ---------------------------------------------------------------------------------------------
# A case: new_case sets it up, scen and cls write its scenario and its classifier's answers,
# run_case runs it and reads its results.

under_test=$wait_script
under_test_env=()
probe=''
probe_failed=0

new_case() { # new_case <name>
  c_name=$1
  case_dir=$(mktemp -d "$work/cases/case.XXXXXX")
  mkdir -p "$case_dir/tmp" "$case_dir/runner-temp"
  : > "$case_dir/scenario"
  : > "$case_dir/requests"
  : > "$case_dir/classify"
  : > "$case_dir/classify.log"
  c_event=pull_request c_ref=refs/pull/1/merge c_flag='' c_minutes=35 c_job_minutes=75
  c_consumer='' c_producers='' c_args=() c_caller=dispatch-browser
  c_wait=$under_test c_env=("${under_test_env[@]}") c_bin=$work/bin-fake c_path_prefix=''
  c_classifier=$work/classify-stand-in.sh c_run=1 c_cwd=$repo_root
  c_real_limit=900
  scen "entry $ENTRY" "repo cybermonklabs/legion"
}

scen() { printf '%s\n' "$@" >> "$case_dir/scenario"; }
cls() { printf '%s\t%s\t%s\n' "$1" "$2" "$3" >> "$case_dir/classify"; } # cls <name> <delay> <class>

# The run's event: pr (default), mg, wd <ref> <merge-group-work>, or on_event <name>.
pr() { c_event=pull_request c_ref=refs/pull/1/merge c_flag=''; }
mg() { c_event=merge_group c_ref=$QUEUE_REF c_flag=''; }
wd() { c_event=workflow_dispatch c_ref=$1 c_flag=$2; }

start_stand_in() {
  python3 "$stand_in" "$case_dir" 2> "$case_dir/stand-in.err" &
  stand_in_pid=$!
  stand_in_pids+=("$stand_in_pid")
  local _
  for _ in $(seq 200); do
    if [ -s "$case_dir/http-port" ] && [ -s "$case_dir/clock-port" ]; then
      return 0
    fi
    kill -0 "$stand_in_pid" 2> /dev/null || break
    sleep 0.05
  done
  echo "the stand-in GitHub of '$c_name' wrote no port:" >&2
  cat "$case_dir/stand-in.err" >&2
  return 1
}

run_case() {
  st=none xt=none
  if ! start_stand_in; then
    expect "the stand-in GitHub started" false
    return 0
  fi
  local port
  port=$(< "$case_dir/http-port")
  # No merge group base, head or ref: the wait steps bind none, so every case runs the wait and the
  # classifier's classify mode without them, as a runner does.
  local -a env=(
    HOME="$work/home" LANG=C.UTF-8 PATH="${c_path_prefix:+$c_path_prefix:}$c_bin:$base_path"
    TMPDIR="$case_dir/tmp" RUNNER_TEMP="$case_dir/runner-temp" GITHUB_ACTIONS=true
    GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_RUN_ID="$c_run" GITHUB_RUN_ATTEMPT=1
    GITHUB_SERVER_URL=http://github.localhost GITHUB_API_URL=http://api.github.localhost
    GITHUB_EVENT_NAME="$c_event" GITHUB_REF="$c_ref" GITHUB_OUTPUT="$case_dir/output"
    GITHUB_STEP_SUMMARY="$case_dir/step-summary" GITHUB_ENV="$case_dir/github-env"
    GITHUB_PATH="$case_dir/github-path" GITHUB_STATE="$case_dir/github-state"
    GH_TOKEN=test-token GH_HOST=github.localhost GH_CONFIG_DIR="$work/gh-config"
    GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_TELEMETRY=false DO_NOT_TRACK=1 NO_COLOR=1
    HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy=
    STEP_TIMEOUT_MINUTES="$c_minutes" JOB_TIMEOUT_MINUTES="$c_job_minutes"
    WAIT_CHECK_RUN_ID="$c_consumer" WAIT_MERGE_GROUP_WORK="$c_flag"
    CI_OK_REPLACE_SCRIPT="$c_classifier" WAIT_TEST_CLOCK="$case_dir" WAIT_TEST_CASE="$case_dir"
    WAIT_TEST_STAND_IN="$stand_in" PYTHONDONTWRITEBYTECODE=1
  )
  [ -z "$c_producers" ] || env+=(WAIT_IN_PLACE_PRODUCERS="$c_producers")
  env+=("${c_env[@]}")
  : > "$case_dir/output"
  local started=$SECONDS
  (cd "$c_cwd" && "$real_timeout" -k 5 "$c_real_limit" env -i "${env[@]}" setsid --wait "$work/bin/Runner.Worker" \
    -c '"$@"; exit $?' worker "$work/launcher" "$case_dir" "$c_wait" "${c_args[@]}") || true
  c_real_seconds=$((SECONDS - started))
  if [ -s "$case_dir/sid" ]; then
    pkill -KILL -s "$(< "$case_dir/sid")" 2> /dev/null || true
  fi
  kill "$stand_in_pid" 2> /dev/null || true
  wait "$stand_in_pid" 2> /dev/null || true
  unset 'stand_in_pids[-1]'
  [ ! -s "$case_dir/status" ] || st=$(< "$case_dir/status")
  [ ! -s "$case_dir/exit-at" ] || xt=$(rel "$(< "$case_dir/exit-at")")
  cat "$case_dir/stdout" "$case_dir/stderr" > "$case_dir/all" 2> /dev/null || true
  errors=$(grep '^::error' "$case_dir/all" || true)
  jq -s 'group_by(.seq) | map(reduce .[] as $e ({}; if $e.event == "start" then . + ($e | del(.event))
           elif $e.event == "end" then . + {status: $e.status, end: $e.t, etag: $e.etag}
           elif $e.event == "closed" then . + {closed: $e.t} else . end)) | sort_by(.seq)' \
    "$case_dir/requests" > "$case_dir/reqs.json" 2> /dev/null || rm -f "$case_dir/reqs.json"
  if [ "$st" = none ] && [ -z "$probe" ]; then
    echo "  ($c_name: the launcher recorded no exit status; stand-in: $(tail -n 3 "$case_dir/stand-in.err" 2> /dev/null))"
  fi
}

# ---------------------------------------------------------------------------------------------
# What a case reads.

is_le() { awk -v a="$1" -v b="$2" 'BEGIN { exit !(a != "none" && a + 0 <= b + 0.0005) }'; }
is_eq() { awk -v a="$1" -v b="$2" 'BEGIN { d = a - b; if (d < 0) d = -d; exit !(a != "none" && d < 0.0005) }'; }
tf() { if "$@" > /dev/null; then echo true; else echo false; fi; }

# rq <jq filter>: the filter over the case's requests, one record each, by its start's order
# (`error` when the filter fails, which no expected value is).
rq() { jq -c "$1" "$case_dir/reqs.json" 2> /dev/null || echo error; }
# job_reads <job id>: the requests for that job's record.
job_reads() { rq "[.[] | select(.route == \"job\" and .job == $1)]"; }
# outv <key>: what the wait last wrote for <key> to GITHUB_OUTPUT (key=value or key<<delimiter).
outv() {
  awk -v want="$1" '
    inh { if ($0 == delim) { inh = 0; if (k == want) { found = 1; val = acc } } else { acc = (n++ ? acc "\n" : "") $0 } next }
    { p = index($0, "<<"); e = index($0, "=")
      if (p > 0 && (e == 0 || p < e)) { k = substr($0, 1, p - 1); delim = substr($0, p + 2); inh = 1; acc = ""; n = 0; next }
      if (e > 0) { k = substr($0, 1, e - 1); if (k == want) { found = 1; val = substr($0, e + 1) } } }
    END { if (found) { print val; exit 0 } exit 1 }' "$case_dir/output"
}
has_out() { outv "$1" > /dev/null; }
classify_calls() { jq -s '[.[] | select(.event == "call")] | length' "$case_dir/classify.log"; }
sleeps() { # sleeps: how many sleeps the case's processes asked the clock for
  if [ -s "$case_dir/clock-log" ]; then
    jq -s '[.[] | select(.event == "set" and (.what | startswith("sleep")))] | length' "$case_dir/clock-log"
  else
    echo 0
  fi
}
survivors() { grep -c . "$case_dir/survivors" 2> /dev/null || true; }
escaped() { local text=${1//%/%25}; text=${text//$'\r'/%0D}; printf '%s' "${text//$'\n'/%0A}"; }

expect() { # expect <description> <true|false>: a check of this case, or under probe a count
  if [ -n "$probe" ]; then
    [ "$2" = true ] || probe_failed=$((probe_failed + 1))
  else
    check "$c_name: $1" "$2"
  fi
}
expect_status() { expect "exits $1 (got $st)" "$(is "$st" "$1")"; }
expect_exit_by() { expect "returns by fake second +$1 (returned at +$xt)" "$(tf is_le "$xt" "$1")"; }
expect_exit_at() { expect "returns at fake second +$1 (returned at +$xt)" "$(tf is_eq "$xt" "$1")"; }
expect_output() { expect "writes $1=$2 (wrote '$(outv "$1" || echo '<none>')')" "$(is "$(outv "$1" || echo '<none>')" "$2")"; }
expect_no_output() { expect "writes no $1" "$(tf not has_out "$1")"; }
not() { ! "$@"; }
expect_no_errors() { expect "prints no ::error:: line (printed: ${errors:-none})" "$(is "$errors" '')"; }
expect_classify_calls() { expect "calls the classifier $1 times (called it $(classify_calls))" "$(is "$(classify_calls)" "$1")"; }
expect_no_survivors() { expect "leaves no process of its session alive when it returns ($(tr '\n' ';' < "$case_dir/survivors"))" "$(is "$(survivors)" 0)"; }

# expect_marker <producer job name>: ended with the marker of a producer cancelled from outside.
expect_marker() {
  local marker
  marker="::error::cancelled from outside, upstream: $(escaped "$1")"
  expect_status 1
  expect "writes upstream=$1 (wrote '$(outv upstream || echo '<none>')')" "$(is "$(outv upstream || echo '<none>')" "$1")"
  expect "prints the marker as its sole ::error:: line (printed: ${errors:-none})" "$(is "$errors" "$marker")"
  expect "prints nothing after the marker (its last line: $(tail -n 1 "$case_dir/stdout"))" \
    "$(is "$(tail -n 1 "$case_dir/stdout")" "$marker")"
}
# expect_failure <producer job name> [<regex the same ::error:: line matches>]: failed naming the
# producer, with no marker and no upstream.
expect_failure() {
  local named
  named=$(grep -F -- "$1" <<< "$errors" | grep -E -- "${2:-.}" || true)
  expect_status 1
  expect "an ::error:: line names $1${2:+ and matches /$2/} (printed: ${errors:-none})" "$(tf test -n "$named")"
  expect "writes no upstream" "$(tf not has_out upstream)"
  expect "prints no marker" "$(tf not grep -q 'cancelled from outside' <<< "$errors")"
}
expect_reads() { # expect_reads <job id> <jq filter over its reads> <expected> <what>
  local got
  got=$(job_reads "$1" | jq -c "$2" 2> /dev/null || echo error)
  expect "$4 (got $got)" "$(is "$got" "$3")"
}
# The conditional reads of a job each carry the ETag gh_read_conditional keeps for it: the one its
# last 200 before it carried, or the one a 304 after that 200 carried (gh-read.sh keeps a 304's
# ETag, GitHub's strong form of the same hash).
# These are jq variables, not shell variables.
# shellcheck disable=SC2016
inm_chain='. as $r | [range(1; length) as $i | ($r[:$i] | map(select(.status == 200 or .status == 304)) | last | .etag) as $want | $r[$i].inm == $want and $want != null] | all'

# ---------------------------------------------------------------------------------------------
# The runs the rows build on.

# browser_run <shard|multiprocess> [<caller>]: run 47131170834's jobs with the consumer running
# and both producers running since -40. The run's other jobs stay as GitHub listed them, the
# skipped dispatch-browser-pr lane among them, but for a caller of that name, which runs here.
browser_run() {
  local consumer=$1 caller=${2:-dispatch-browser}
  c_caller=$caller c_run=$RUN_BROWSER
  scen "run $RUN_BROWSER"
  scen "filler jobs-47131170834-browser.json exclude='^(dispatch-browser / (binaries|dashboard|shard \\(1\\)|multiprocess)|$caller)\$'"
  case $consumer in
    shard)
      c_consumer=$ID_SHARD c_minutes=35 c_job_minutes=75
      scen "job consumer $ID_SHARD '$caller / shard (1)' fixture=jobs-47131170834-browser.json@$ID_SHARD"
      c_args=(--caller "$caller" --producer binaries --artifact "$caller-binaries" --producer dashboard --artifact "$caller-dashboard")
      ;;
    multiprocess)
      c_consumer=$ID_MP c_minutes=31 c_job_minutes=53
      scen "job consumer $ID_MP '$caller / multiprocess' fixture=jobs-47131170834-browser.json@$ID_MP"
      c_args=(--caller "$caller" --producer dashboard --artifact "$caller-dashboard")
      ;;
  esac
  scen "set consumer -100000 status=in_progress conclusion=null started_at=-30 completed_at=null"
  scen "job binaries $ID_BIN '$caller / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "set binaries -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
  scen "job dashboard $ID_DASH '$caller / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
  scen "set dashboard -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
}
# ends <key> <T> <conclusion>: the job completes with that conclusion at T (`>T`: seen only by a
# request that starts after T).
ends() { scen "set $1 $2 status=completed conclusion=$3 completed_at=${2#>}"; }
fails_step() { scen "step binaries $1 '$BUILD_STEP' status=completed conclusion=failure completed_at=${1#>}"; }
# ready <key>: the producer succeeded at -50, its artifact created at -52.
ready() {
  local art=$ART_BIN
  [ "$1" = binaries ] || art=$ART_DASH
  scen "set $1 -100000 status=completed conclusion=success started_at=-110 completed_at=-50"
  scen "artifact $art $c_caller-$1 -52 fixture=artifacts-47131170834-browser.json"
}
# fallback_run <tool-fallback|tool-fallback-arm> [skipped]: run 47226227529's jobs; ci-images /
# ci-images running since -60 with its fill step running, or (skipped) the skipped ci-images and a
# skipped approval / ci-images.
fallback_run() {
  local consumer=$1
  c_run=$RUN_FALLBACK c_producers=ci-images c_minutes=50 c_args=(--step "$FILL")
  scen "run $RUN_FALLBACK"
  scen "job changes $ID_CHANGES changes fixture=jobs-47226227529-skipped-ci-images.json@$ID_CHANGES"
  if [ "${2:-}" = skipped ]; then
    scen "job ciskip $ID_CISKIP ci-images fixture=jobs-47226227529-skipped-ci-images.json@$ID_CISKIP"
    scen "job apskip 144691449970 'approval / ci-images' fixture=jobs-47226227529-skipped-ci-images.json@$ID_CISKIP"
  else
    scen "job ci $ID_CI 'ci-images / ci-images' fixture=job-ci-images-in-progress-fill-success.json start=-60"
    scen "step ci -100000 '$FILL' status=in_progress conclusion=null completed_at=null"
    scen "step ci -100000 '$REPORT_STEP' status=pending conclusion=null started_at=null completed_at=null"
  fi
  scen "job tf $ID_TF 'tool-fallback / tool-fallback' fixture=jobs-47226227529-skipped-ci-images.json@$ID_TF"
  scen "job tfa $ID_TFA 'tool-fallback-arm / tool-fallback-arm' fixture=jobs-47226227529-skipped-ci-images.json@$ID_TFA"
  local key=tf
  c_consumer=$ID_TF c_job_minutes=72
  if [ "$consumer" = tool-fallback-arm ]; then
    key=tfa c_consumer=$ID_TFA c_job_minutes=95
  fi
  scen "set $key -100000 status=in_progress conclusion=null started_at=-30 completed_at=null"
}
fill_ends() { # fill_ends <T> <conclusion>: the fill step ends; the step after it starts
  scen "step ci $1 '$FILL' status=completed conclusion=$2 completed_at=$1"
  scen "step ci $1 '$REPORT_STEP' status=in_progress started_at=$1"
}

# row <id> <function>: a row of the script group. Without wait-in-place.sh it fails, naming it.
row() {
  echo "row $1"
  if [ ! -f "$wait_script" ]; then
    check "$1: .github/scripts/wait-in-place.sh is missing, so no case of this row runs" false
    return 0
  fi
  "$2"
}

# ---------------------------------------------------------------------------------------------
# The self-test: the clock and the stand-in GitHub, with no wait. Each case runs a small script in
# the wait's place, in the case's session, with the case's PATH.

selftest_script() { # selftest_script <body>: writes the script the case runs in the wait's place
  printf '#!/usr/bin/env bash\nset -u\n%s\n' "$1" > "$case_dir/driver"
  chmod +x "$case_dir/driver"
  c_wait=$case_dir/driver
}
api() { printf 'repos/cybermonklabs/legion/actions/jobs/%s' "$1"; }
selftest_jobs() {
  scen "run $RUN_BROWSER"
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "job dashboard $ID_DASH 'dispatch-browser / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
}
line() { sed -n "${2}p" "$case_dir/$1"; }
rel() { awk -v t="$1" -v e="$ENTRY" 'BEGIN { printf "%.3f", t - e }'; }
# at_utc <seconds from entry>: that fake time as GitHub writes a time, to the second.
at_utc() { "$real_date" -u -d "@$((ENTRY + $1))" +%Y-%m-%dT%H:%M:%SZ; }
# socket_queues_reported: whether this kernel's /proc/net/tcp shows the bytes a loopback socket has
# not read yet, which the clock's in-flight hold reads (Linux does; gVisor shows every queue 0).
socket_queues_reported() {
  python3 - << 'PY'
import socket
import sys
import time

listener = socket.socket()
listener.bind(("127.0.0.1", 0))
listener.listen(1)
port = "%04X" % listener.getsockname()[1]
client = socket.create_connection(("127.0.0.1", listener.getsockname()[1]))
server, _ = listener.accept()
server.sendall(b"unread\n")
deadline = time.time() + 0.5
while time.time() < deadline:
    try:
        with open("/proc/net/tcp") as handle:
            lines = handle.read().splitlines()[1:]
    except OSError:
        sys.exit(1)
    for line in lines:
        fields = line.split()
        if fields[2].endswith(":" + port) and int(fields[4].split(":")[1], 16) > 0:
            sys.exit(0)
    time.sleep(0.01)
sys.exit(1)
PY
}

selftest() {
  echo "self-test: the fake clock and the stand-in GitHub"

  new_case "self-test: a fake sleep"
  selftest_script 'date +%s.%N; sleep 10; date +%s.%N; sleep 0.25; date +%s.%N'
  run_case
  expect "the script ran (status $st)" "$(is "$st" 0)"
  expect "sleep 10 moves the clock exactly 10 s ($(line stdout 1) to $(line stdout 2))" \
    "$(tf is_eq "$(rel "$(line stdout 2)")" 10)"
  expect "sleep 0.25 moves it 0.25 s ($(line stdout 3))" "$(tf is_eq "$(rel "$(line stdout 3)")" 10.25)"
  expect "and no real second passes for them (took $c_real_seconds s)" "$(tf test "$c_real_seconds" -le 5)"

  # A command name need not be UTF-8. Both scans read processes outside the case's session.
  # Keep the launch separate from the sleep: a dead clock would hide the launcher's own scan.
  new_case "self-test: the launcher reads a non-UTF-8 name outside its session"
  local named_pid named_sid ready=$case_dir/name-ready _
  python3 - "$ready" << 'PY' &
import ctypes
import os
import sys
import time

name = b"\xffbad\xfe"
assert ctypes.CDLL(None).prctl(15, ctypes.c_char_p(name), 0, 0, 0) == 0
with open(f"/proc/{os.getpid()}/stat", "rb") as handle:
    assert b"(" + name + b")" in handle.read()
with open(sys.argv[1], "w") as handle:
    handle.write(str(os.getsid(0)))
time.sleep(600)
PY
  named_pid=$!
  stand_in_pids+=("$named_pid") # The exit trap must also kill this child if the harness stops early.
  for _ in $(seq 200); do
    [ ! -s "$ready" ] || break
    kill -0 "$named_pid" 2> /dev/null || break
    "$real_sleep" 0.05
  done
  expect "the child has a non-UTF-8 name in proc stat" "$(tf test -s "$ready")"
  named_sid=$(cat "$ready" 2> /dev/null || echo none)
  selftest_script 'exit 7'
  run_case
  expect "the child is outside the case's session" "$(tf test "$named_sid" != "$(< "$case_dir/sid")")"
  expect_status 7

  new_case "self-test: the clock reads a non-UTF-8 name outside its session"
  # A dead clock stalls both the sleep and the launcher's STOP reply. Bound that in real time.
  c_real_limit=30
  selftest_script 'sleep 5; date +%s.%N'
  run_case
  expect_status 0
  expect "sleep 5 returns at fake second +5 (at $(line stdout 1))" "$(tf is_eq "$(rel "$(line stdout 1)")" 5)"
  expect "the clock prints no traceback" "$(tf test ! -s "$case_dir/stand-in.err")"
  expect "the named child stayed alive through both scans" "$(tf kill -0 "$named_pid")"
  kill "$named_pid" 2> /dev/null || true
  wait "$named_pid" 2> /dev/null || true
  unset 'stand_in_pids[-1]'

  new_case "self-test: a charged answer"
  selftest_jobs
  scen "rule job job=binaries cost=3"
  selftest_script "gh api $(api "$ID_BIN") --jq .id; date +%s.%N"
  run_case
  expect "gh gets the job's record (printed $(line stdout 1))" "$(is "$(line stdout 1)" "$ID_BIN")"
  expect "after its 3 s cost (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 3)"
  local logged
  expect_reads "$ID_BIN" 'map([.t, .end, .status])' '[[0,3,200]]' "the stand-in logged its start at 0 and its answer at 3"

  new_case "self-test: two overlapping calls"
  selftest_jobs
  scen "rule job job=binaries cost=4" "rule job job=dashboard cost=6"
  selftest_script "gh api $(api "$ID_BIN") --jq .id > \"\$WAIT_TEST_CASE/a\" & gh api $(api "$ID_DASH") --jq .id > \"\$WAIT_TEST_CASE/b\" & wait; date +%s.%N"
  run_case
  expect "both answer ($(cat "$case_dir/a" "$case_dir/b" | tr '\n' ' '))" \
    "$(is "$(cat "$case_dir/a" "$case_dir/b" | tr '\n' ' ')" "$ID_BIN $ID_DASH ")"
  expect "their costs overlap: both are done at 6, not 10 (at $(rel "$(line stdout 1)"))" \
    "$(tf is_eq "$(rel "$(line stdout 1)")" 6)"
  logged=$(rq 'sort_by(.job) | map([.job, .t, .end])')
  expect "each was answered at its own cost (logged $logged)" "$(is "$logged" "[[$ID_BIN,0,4],[$ID_DASH,0,6]]")"

  new_case "self-test: a cap ends a slow answer at the cap's fake time"
  selftest_jobs
  scen "rule job job=binaries cost=11"
  selftest_script "timeout --kill-after=1 5 gh api $(api "$ID_BIN"); echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout exits 124 ($(line stdout 1))" "$(is "$(line stdout 1)" "status 124")"
  expect "at the cap's 5 s, not the answer's 11 (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 5)"
  expect_reads "$ID_BIN" 'map([.t, .closed, .status])' '[[0,5,null]]' "the stand-in saw the request closed at 5, unanswered"
  expect "and the call's process group is gone" "$(is "$(survivors)" 0)"

  new_case "self-test: a command that ignores the signal is killed after the kill-after"
  selftest_script "timeout --kill-after=2 5 bash -c 'trap \"\" TERM; sleep 60'; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout's caller sees 137 ($(line stdout 1))" "$(is "$(line stdout 1)" "status 137")"
  expect "at the cap plus the kill-after, 7 s (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 7)"

  # The acknowledgement holds below make a fired timer stop the clock until its owner acts on it.
  # Each driver acknowledges late on purpose, after a real sleep in which every process of the case
  # sleeps, so a clock that jumped on quiescence alone would pass the timer's consequence to the
  # later timer that is pending beside it (CI job 145814129712 lost a kill-after to a sleep so).
  new_case "self-test: a fired cap holds the clock until its owner registers the kill-after, however late"
  selftest_script "
exec 3<> \"/dev/tcp/127.0.0.1/\$(< \"\$WAIT_TEST_CLOCK/clock-port\")\"
sleep 60 &
later=\$!
printf 'CAP 5\n' >&3
IFS= read -r _ <&3
IFS= read -r fired <&3
echo \"\$fired\"
$real_sleep 0.5
printf 'KILLAFTER 2\n' >&3
IFS= read -r _ <&3
IFS= read -r _ <&3
date +%s.%N
kill -0 \"\$later\" && echo later-pending
kill \"\$later\"
wait \"\$later\" 2> /dev/null
exit 0"
  run_case
  expect "the cap fired ($(line stdout 1))" "$(contains "$(line stdout 1)" '^FIRED ')"
  expect "the kill-after registered half a real second late still fires at 5 + 2 = 7 (at $(rel "$(line stdout 2)"))" \
    "$(tf is_eq "$(rel "$(line stdout 2)")" 7)"
  expect "and the sleep 60 beside it has not fired" "$(is "$(line stdout 3)" later-pending)"

  local verb
  for verb in SLEEP ANSWER; do
    new_case "self-test: a fired $verb holds the clock until its connection closes, however late"
    selftest_script "
exec 3<> \"/dev/tcp/127.0.0.1/\$(< \"\$WAIT_TEST_CLOCK/clock-port\")\"
sleep 10 &
later=\$!
printf '$verb 3\n' >&3
IFS= read -r _ <&3
IFS= read -r _ <&3
$real_sleep 0.5
date +%s.%N
kill -0 \"\$later\" && echo later-pending
exec 3>&-
wait \"\$later\"
date +%s.%N"
    run_case
    expect "the clock stays at the fired timer's 3 s while it is not acknowledged (at $(rel "$(line stdout 1)"))" \
      "$(tf is_eq "$(rel "$(line stdout 1)")" 3)"
    expect "and the sleep 10 beside it has not fired" "$(is "$(line stdout 2)" later-pending)"
    expect "the close lets the clock go on to 10 (at $(rel "$(line stdout 3)"))" "$(tf is_eq "$(rel "$(line stdout 3)")" 10)"
  done

  new_case "self-test: a cap with no kill-after says DONE, and the command's own sleep then ends it"
  selftest_script "timeout 5 bash -c 'trap \"\" TERM; sleep 8'; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout exits 124 ($(line stdout 1))" "$(is "$(line stdout 1)" "status 124")"
  expect "when the sleep that ignored the signal ends, 8 s (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 8)"

  new_case "self-test: --foreground kills the command after the kill-after and says DONE"
  selftest_script "timeout --foreground --kill-after=2 5 bash -c 'trap \"\" TERM; exec sleep 60'; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "timeout exits 137, as GNU's does under --foreground ($(line stdout 1))" "$(is "$(line stdout 1)" "status 137")"
  expect "at the cap plus the kill-after, 7 s (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 7)"

  # The in-flight hold reads the kernel's socket queues; gVisor reports none (and delivers loopback
  # bytes at once), so the row runs where the kernel reports them and fails a runner that does not.
  if socket_queues_reported; then
    echo "  kernel probe: /proc/net/tcp reports loopback socket queues"
    new_case "self-test: a reply that waits unread in its socket holds the clock"
    selftest_script "
exec 3<> \"/dev/tcp/127.0.0.1/\$(< \"\$WAIT_TEST_CLOCK/clock-port\")\"
printf 'SLEEP 30\n' >&3
sleep 5 &
later=\$!
until grep -qF '\"what\":\"sleep 5\"' \"\$WAIT_TEST_CASE/clock-log\" 2> /dev/null; do $real_sleep 0.01; done
$real_sleep 0.5
IFS= read -r _ <&3
date +%s.%N
exec 3>&-
wait \"\$later\"
date +%s.%N"
    run_case
    expect "the clock stays at 0 while the reply to SLEEP 30 waits unread (at $(rel "$(line stdout 1)"))" \
      "$(tf is_eq "$(rel "$(line stdout 1)")" 0)"
    expect "and goes on to the sleep 5 once it is read (at $(rel "$(line stdout 2)"))" "$(tf is_eq "$(rel "$(line stdout 2)")" 5)"
  elif [ -n "${GITHUB_ACTIONS:-}" ]; then
    echo "  kernel probe: /proc/net/tcp reports no loopback socket queues"
    check "self-test: the runner's kernel reports loopback socket queues, which the clock reads for bytes in flight" false
  else
    echo "  kernel probe: /proc/net/tcp reports no loopback socket queues; the unread-reply self-test does not run here"
  fi

  new_case "self-test: a 304 replays nothing and names the ETag GitHub named"
  selftest_jobs
  selftest_script "
curl -sS -D \"\$WAIT_TEST_CASE/h1\" -o \"\$WAIT_TEST_CASE/b1\" \"\$GITHUB_API_URL/$(api "$ID_BIN")\"
etag=\$(tr -d '\\r' < \"\$WAIT_TEST_CASE/h1\" | awk -F ': ' 'tolower(\$1) == \"etag\" { print \$2 }')
curl -sS -D \"\$WAIT_TEST_CASE/h2\" -o \"\$WAIT_TEST_CASE/b2\" -H \"If-None-Match: \$etag\" \"\$GITHUB_API_URL/$(api "$ID_BIN")\"
curl -sS -D \"\$WAIT_TEST_CASE/h3\" -o \"\$WAIT_TEST_CASE/b3\" -H 'If-None-Match: W/\"stale\"' \"\$GITHUB_API_URL/$(api "$ID_BIN")\"
gh api -i -H \"If-None-Match: \$etag\" $(api "$ID_BIN") > \"\$WAIT_TEST_CASE/gh304\" 2>&1; echo \"gh \$?\""
  run_case
  local captured weak strong
  captured=$(grep -E '^(HTTP|Etag)' "$fixtures/headers-144345983672-200-and-304.txt" | sed -E 's/"[0-9a-f]{64}"/"<hash>"/' | tr '\n' '|' || true)
  weak=$(tr -d '\r' < "$case_dir/h1" | grep -iE '^(HTTP|etag)' | sed -E 's/^HTTP\/1\.[01]/HTTP\/2.0/; s/^etag/Etag/I; s/"[0-9a-f]{64}"/"<hash>"/' | tr '\n' '|' || true)
  strong=$(tr -d '\r' < "$case_dir/h2" | grep -iE '^(HTTP|etag)' | sed -E 's/^HTTP\/1\.[01]/HTTP\/2.0/; s/^etag/Etag/I; s/"[0-9a-f]{64}"/"<hash>"/' | tr '\n' '|' || true)
  expect "a 200 with a weak ETag, then a 304 with the strong ETag of the same hash, as GitHub answered (headers-144345983672-200-and-304.txt: $captured)" \
    "$(is "$weak$strong" "$captured")"
  expect "the 200 holds the record and the 304 no body" \
    "$(is "$(jq -r .id "$case_dir/b1")|$(cat "$case_dir/b2" 2> /dev/null | wc -c)" "$ID_BIN|0")"
  expect "the ETag of the 304 is the 200's hash" \
    "$(is "$(tr -d '\r' < "$case_dir/h2" | awk -F ': ' 'tolower($1) == "etag" { print $2 }')" \
      "$(tr -d '\r' < "$case_dir/h1" | awk -F ': ' 'tolower($1) == "etag" { print substr($2, 3) }')")"
  expect "a stale ETag gets the 200 again" "$(is "$(head -n 1 "$case_dir/h3" | tr -d '\r')" "HTTP/1.0 200 OK")"
  expect "gh reads the 304 as GitHub's: 'gh: HTTP 304' and status 1" \
    "$(is "$(grep -c '^gh: HTTP 304$' "$case_dir/gh304")|$(line stdout 1)" "1|gh 1")"

  new_case "self-test: a held connection runs the clock in real time until it closes"
  selftest_jobs
  scen "rule job job=binaries cost=hold"
  selftest_script "$real_timeout 2 $real_curl -sS \"\$GITHUB_API_URL/$(api "$ID_BIN")\"; echo \"status \$?\"; date +%s.%N"
  run_case
  expect "the real timeout ends the held request ($(line stdout 1))" "$(is "$(line stdout 1)" "status 124")"
  expect "about 2 real seconds on, on the clock too (at $(rel "$(line stdout 2)"))" \
    "$(tf awk -v t="$(rel "$(line stdout 2)")" 'BEGIN { exit !(t >= 1.9 && t <= 4) }')"
  expect "and the stand-in saw it closed, with no answer" "$(is "$(rq 'map(.status != null)')" '[false]')"

  new_case "self-test: a leaked held request is captured before cleanup"
  selftest_jobs
  scen "rule job job=binaries cost=hold"
  c_bin=$work/bin-real c_env+=(WAIT_TEST_PIDS="$case_dir/pids")
  : > "$case_dir/pids"
  selftest_script "
curl -sS \"\$GITHUB_API_URL/$(api "$ID_BIN")\" &
while ! grep -q '\"event\":\"start\"' \"\$WAIT_TEST_CASE/requests\"; do sleep 0.01; done
exit 0"
  run_case
  expect "the immediate snapshot catches a running curl that holds a socket ($(cat "$case_dir/request-snapshot.json"))" \
    "$(tf jq -e 'any(.command | startswith("curl")) and any(.state != null and .state != "Z" and (.sockets | length > 0))' \
      "$case_dir/request-snapshot.json")"

  new_case "self-test: explicit REST responses record request bodies"
  printf '{"workflow_run_id":12345}\n' > "$case_dir/response.json"
  scen "response POST /repos/cybermonklabs/legion/actions/workflows/ci.yaml/dispatches $case_dir/response.json"
  selftest_script 'gh api --method POST "repos/cybermonklabs/legion/actions/workflows/ci.yaml/dispatches" -f ref=main -f "inputs[job]=ci-images"'
  run_case
  expect_status 0
  expect "the real gh sends the dispatch inputs and reads the run id" \
    "$(is "$(rq '[.[] | select(.method == "POST") | .request_body.inputs.job]')|$(jq -r .workflow_run_id "$case_dir/stdout")" '["ci-images"]|12345')"
}

# ---------------------------------------------------------------------------------------------
# The rows of the script group. Each case is a function, so S29 can run it again against a wait
# that misses one case.

# S1: both producers run at entry; ETag priming and conditional polls.
case_S1() {
  new_case "S1 (shard, pull_request: binaries succeeds at +20, dashboard at +40)"
  browser_run shard
  ends binaries 20 success
  ends dashboard 40 success
  scen "artifact 15739000001 dispatch-browser-binaries -300"
  scen "artifact $ART_BIN dispatch-browser-binaries 18 fixture=artifacts-47131170834-browser.json"
  scen "artifact $ART_DASH dispatch-browser-dashboard 38 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_by 100
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect_no_output upstream
  expect_no_errors
  local id
  for id in "$ID_BIN" "$ID_DASH"; do
    expect_reads "$id" '.[0] | [.t, .inm, .status, (.etag // "" | startswith("W/\""))]' '[0,null,200,true]' \
      "primes job $id's ETag at entry: one 200 with a weak ETag, no If-None-Match"
    expect_reads "$id" "$inm_chain" true "every later read of job $id sends the ETag kept from its last 200, or from a 304 after it"
  done
  expect_reads "$ID_BIN" '.[1:] | map([.t, .status])' '[[10,304],[20,200]]' \
    "polls binaries at +10 (304) and +20 (200, success), then never again"
  expect_reads "$ID_DASH" '.[1:] | map([.t, .status])' '[[10,304],[20,304],[30,304],[40,200]]' \
    "polls dashboard every 10 s from +10 until its 200 at +40"
  expect "reads no /rate_limit" "$(is "$(rq '[.[] | select(.route == "rate_limit")] | length')" 0)"
  expect "sends an Authorization header with every request" "$(is "$(rq 'length > 0 and all(.auth)')" true)"
}
row_S1() { case_S1; }

row_S2() {
  new_case "S2 (multiprocess: dashboard succeeds at +20, binaries runs on)"
  browser_run multiprocess
  ends dashboard 20 success
  scen "artifact $ART_DASH dispatch-browser-dashboard 18 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_by 80
  expect_output dashboard_artifact_id "$ART_DASH"
  expect_no_output binaries_artifact_id
  expect_reads "$ID_BIN" length 0 "never reads binaries"
}

# S3: attempt 2 enters after attempt 1's producers ended, which the list carries.
case_S3() {
  new_case "S3 (shard, attempt 2: carried producers ended 120 s before entry)"
  browser_run shard
  local key id
  for key in binaries dashboard; do
    id=$ID_BIN
    [ "$key" = binaries ] || id=$ID_DASH
    scen "job $key $((id + 7000000)) 'dispatch-browser / $key' fixture=jobs-42468236584-attempt6-carried.json@128737742824 end=-120"
    scen "set $key -100000 created_at=-30 run_attempt=2 status=completed conclusion=success"
  done
  scen "artifact $ART_BIN dispatch-browser-binaries -130 fixture=artifacts-47131170834-browser.json"
  scen "artifact $ART_DASH dispatch-browser-dashboard -125 fixture=artifacts-47131170834-browser.json"
  scen "set consumer -100000 run_attempt=2 created_at=-30"
  run_case
  expect_status 0
  expect_exit_by 60
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect "polls no producer" "$(is "$(rq '[.[] | select(.route == "job")] | length')" 0)"
  expect "sleeps no second ($(sleeps) sleeps)" "$(is "$(sleeps)" 0)"
}
row_S3() { case_S3; }

# S4 (1): attempt 3, its artifact a lower id than attempt 2's (run 45306887784). Its times moved
# so that 02:14:50Z is entry.
s4_run() {
  browser_run shard dispatch-browser-pr
  scen "set binaries -100000 run_attempt=3 status=completed conclusion=success started_at=-203 completed_at=-8"
  scen "set dashboard -100000 run_attempt=3 status=completed conclusion=success started_at=-200 completed_at=-6"
}
case_S4() {
  new_case "S4 (1) (shard, attempt 3: its artifact holds a lower id than attempt 2's)"
  s4_run
  local id at
  for id in 14883160012:-677 14882677836:-11 14880784069:-1612; do
    at=${id#*:}
    scen "artifact ${id%:*} dispatch-browser-pr-binaries $at fixture=artifacts-45306887784-lower-id-newer.json"
  done
  for id in 14882786456:-674 14882642873:-10 14881607650:-1610; do
    at=${id#*:}
    scen "artifact ${id%:*} dispatch-browser-pr-dashboard $at fixture=artifacts-45306887784-lower-id-newer.json"
  done
  run_case
  expect_status 0
  expect_output binaries_artifact_id 14882677836
  expect_output binaries_first_read script
  expect_output dashboard_artifact_id 14882642873
  expect_output dashboard_first_read script
}
row_S4() {
  case_S4
  new_case "S4 (1), companion (attempt 3's artifact the highest id of its name)"
  s4_run
  scen "artifact 14882600000 dispatch-browser-pr-binaries -677"
  scen "artifact 14882677836 dispatch-browser-pr-binaries -11 fixture=artifacts-45306887784-lower-id-newer.json"
  scen "artifact 14882600001 dispatch-browser-pr-dashboard -674"
  scen "artifact 14882642873 dispatch-browser-pr-dashboard -10 fixture=artifacts-45306887784-lower-id-newer.json"
  run_case
  expect_status 0
  expect_output binaries_artifact_id 14882677836
  expect_output binaries_first_read action
  expect_output dashboard_first_read action
  new_case "S4 (1), companion (an expired artifact of the name holds a higher id)"
  s4_run
  scen "artifact 14890000000 dispatch-browser-pr-binaries -900 expired=true"
  scen "artifact 14882677836 dispatch-browser-pr-binaries -11 fixture=artifacts-45306887784-lower-id-newer.json"
  scen "artifact 14882642873 dispatch-browser-pr-dashboard -10 fixture=artifacts-45306887784-lower-id-newer.json"
  run_case
  expect_status 0
  expect_output binaries_artifact_id 14882677836
  expect_output binaries_first_read script
  expect_output dashboard_first_read action
}

row_S5() {
  new_case "S5 (shard: binaries carried from attempt 1, dashboard run again in attempt 2)"
  browser_run shard
  scen "set binaries -100000 run_attempt=2 created_at=-60 status=completed conclusion=success started_at=-600 completed_at=-500"
  scen "set dashboard -100000 run_attempt=2 created_at=-60 started_at=-50"
  ends dashboard 20 success
  scen "artifact $ART_BIN dispatch-browser-binaries -510 fixture=artifacts-47131170834-browser.json"
  scen "artifact 15738791100 dispatch-browser-dashboard -520"
  scen "artifact $ART_DASH dispatch-browser-dashboard 18 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_by 80
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
}

row_S6() {
  new_case "S6 (shard of dispatch-browser-pr, beside dispatch-references and approval / dispatch-browser)"
  browser_run shard dispatch-browser-pr
  ready binaries
  ends dashboard 20 success
  scen "artifact $ART_DASH dispatch-browser-pr-dashboard 18 fixture=artifacts-47131170834-browser.json"
  scen "job rbin 144345990001 'dispatch-references / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "set rbin -100000 status=completed conclusion=failure started_at=-100 completed_at=-50"
  scen "job rdash 144345990002 'dispatch-references / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
  scen "set rdash -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
  ends rdash 5 cancelled
  scen "job abin 144345990003 'approval / dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN"
  scen "set abin -100000 status=completed conclusion=failure started_at=-100 completed_at=-45"
  scen "job adash 144345990004 'approval / dispatch-browser / dashboard' fixture=jobs-47131170834-browser.json@$ID_DASH"
  scen "set adash -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
  scen "artifact 15800000001 dispatch-references-binaries -30" "artifact 15800000002 dispatch-references-dashboard 2"
  scen "artifact 15800000003 dispatch-browser-binaries -20" "artifact 15800000004 dispatch-browser-dashboard 10"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect_no_errors
  expect "reads no job of another caller" \
    "$(is "$(rq '[.[] | select(.route == "job" and (.job | tostring | startswith("14434599")))] | length')" 0)"

  new_case "S6 (the consumer is nested under approval / dispatch-browser)"
  browser_run shard
  ready binaries
  ready dashboard
  scen "set consumer -100000 name='approval / dispatch-browser / shard (1)'"
  scen "set binaries -100000 name='approval / dispatch-browser / binaries'"
  scen "set dashboard -100000 name='approval / dispatch-browser / dashboard'"
  scen "job sibling $((ID_BIN + 900000)) 'dispatch-browser / binaries'"
  scen "set sibling -100000 status=completed conclusion=failure completed_at=-20"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"
  expect_no_errors
}

row_S7() {
  new_case "S7 (a) (shard: binaries succeeds at +20; its artifact listed from +30, a stale one before)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact 15739000001 dispatch-browser-binaries -100"
  scen "artifact $ART_BIN dispatch-browser-binaries 19 visible=30 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_at 30
  expect_output binaries_artifact_id "$ART_BIN"

  new_case "S7 (b) (shard: binaries succeeds at +20; every artifact list answers after 12 s)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact $ART_BIN dispatch-browser-binaries 18 fixture=artifacts-47131170834-browser.json"
  scen "rule artifacts cost=12"
  run_case
  expect_status 0
  expect_exit_at 32
  expect_output binaries_artifact_id "$ART_BIN"
  expect "ends the lookup still in flight (the one started at +30 closed unanswered)" \
    "$(is "$(rq '[.[] | select(.route == "artifacts" and .t == 30) | [.status, .closed]]')" '[[null,32]]')"
  expect_no_survivors

  new_case "S7 (c) (shard: binaries succeeds at +10, its artifact listed from +70; dashboard at +90, its from +91)"
  browser_run shard
  ends binaries 10 success
  ends dashboard 90 success
  scen "artifact $ART_BIN dispatch-browser-binaries 8 visible=70 fixture=artifacts-47131170834-browser.json"
  scen "artifact $ART_DASH dispatch-browser-dashboard 88 visible=91 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_by 100
  expect_output binaries_artifact_id "$ART_BIN"
  expect_output dashboard_artifact_id "$ART_DASH"

  new_case "S7 (d) (shard: binaries, the last producer, succeeds at +20; its artifact listed from +71)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact $ART_BIN dispatch-browser-binaries 18 visible=71 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_exit_at 75
  expect_output binaries_artifact_id "$ART_BIN"
  expect "makes its final lookup at +75" \
    "$(is "$(rq '[.[] | select(.route == "artifacts" and .t == 75)] | length')" 1)"
}

row_S8() {
  new_case "S8 (a) (shard: binaries succeeds at +20; no artifact of it but a stale and an expired one)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact 15739000001 dispatch-browser-binaries -100"
  scen "artifact 15739000002 dispatch-browser-binaries 18 expired=true"
  run_case
  expect_failure "dispatch-browser / binaries" 'artifact'
  expect_exit_by 80
  expect_no_output binaries_artifact_id

  new_case "S8 (b) (shard: binaries succeeds at +20; two of its artifacts created after its start)"
  browser_run shard
  ready dashboard
  ends binaries 20 success
  scen "artifact 15739000003 dispatch-browser-binaries 15" "artifact 15739000004 dispatch-browser-binaries 18"
  run_case
  expect_failure "dispatch-browser / binaries" '15739000003.*15739000004|15739000004.*15739000003'
  expect_exit_by 80
  expect_no_output binaries_artifact_id
}

case_S9() { # case_S9 <pr|mg>
  new_case "S9 (shard, $1: binaries fails at +20 while dashboard runs)"
  "$1"
  browser_run shard
  ends binaries 20 failure
  fails_step 20
  cls "dispatch-browser / binaries" 0 failure
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 50
  if [ "$1" = mg ]; then expect_classify_calls 1; else expect_classify_calls 0; fi
}
row_S9() { case_S9 pr; case_S9 mg; }

row_S10() {
  new_case "S10 (a) (shard, merge_group: binaries cancelled by its own 10-minute limit, F-d)"
  mg
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=job-144727509829-own-limit.json"
  scen "set binaries -100000 status=in_progress conclusion=null completed_at=null"
  ends binaries 600 cancelled
  scen "annotations binaries annotations-144727509829.json" "log binaries log-144727509829.txt"
  cls "dispatch-browser / binaries" 0 failure
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 630
  expect_classify_calls 1
}

# expect_jobs_file <producer id>: the jobs file the classifier got is the run's list, every job
# whole with its steps, as the first list read served it, the ended producer's record the last one
# the stand-in served for it, and another polled job's either way.
expect_jobs_file() {
  local copy list last polled
  copy=$(jq -rs '[.[] | select(.event == "call")] | first | .jobs' "$case_dir/classify.log" 2> /dev/null || true)
  list=$(rq '[.[] | select(.route == "list" and .status == 200)] | first | .seq')
  last=$(rq "[.[] | select(.route == \"job\" and .job == $1 and .status == 200)] | last | .seq")
  polled=$(rq '[.[] | select(.route == "job" and .status == 200) | .job] | unique')
  local ok=false
  if [ -f "$copy" ] && [ -f "$case_dir/bodies/$list.json" ] && [ -f "$case_dir/bodies/$last.json" ] &&
    jq -e --slurpfile list "$case_dir/bodies/$list.json" --slurpfile last "$case_dir/bodies/$last.json" \
      --argjson id "$1" --argjson polled "$polled" \
      '(map(.id) == ($list[0].jobs | map(.id))) and
       (map(select(.id == $id)) == [$last[0]]) and
       ([.[] | select(.id != $id)] | all(. as $job | ($list[0].jobs | any(. == $job)) or ($polled | any(. == $job.id))))' \
      "$copy" > /dev/null 2>&1; then
    ok=true
  fi
  expect "hands the classifier the run's whole list, the producer's record the last one GitHub served" "$ok"
}

case_S11() {
  new_case "S11 (a) (shard, merge_group: binaries cancelled from outside at +20, F-a)"
  mg
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=job-144773559520-cancelled-outside.json"
  scen "set binaries -100000 status=in_progress conclusion=null completed_at=null"
  ends binaries 20 cancelled
  scen "annotations binaries annotations-144773559520.json" "log binaries log-144773559520.txt"
  cls "dispatch-browser / binaries" 2 outside
  run_case
  expect_marker "dispatch-browser / binaries"
  expect_exit_by 50
  expect_classify_calls 1
  local call
  call=$(jq -sc '[.[] | select(.event == "call")] | first' "$case_dir/classify.log" 2> /dev/null || echo null)
  expect "the classifier's own checks pass ($(jq -c .problems <<< "$call"))" "$(is "$(jq -c .problems <<< "$call")" '[]')"
  expect "classifies dispatch-browser / binaries" "$(is "$(jq -r .name <<< "$call")" "dispatch-browser / binaries")"
  expect "from the checkout's root" "$(is "$(jq -r .cwd <<< "$call")" "$repo_root")"
  expect "with the run's environment and no CI_OK_REPLACE_STATE ($(jq -c .env <<< "$call"))" \
    "$(is "$(jq -cS '.env | del(.GH_READ_DEADLINE)' <<< "$call")" \
      "$(jq -ncS --arg run "$RUN_BROWSER" \
        '{GH_TOKEN: "test-token", GITHUB_REPOSITORY: "cybermonklabs/legion", GITHUB_RUN_ID: $run,
          GITHUB_SERVER_URL: "http://github.localhost"}')")"
  expect "with GH_READ_DEADLINE at the decision deadline, +49" \
    "$(is "$(jq -r '.env.GH_READ_DEADLINE // ""' <<< "$call")" "$((ENTRY + 49))")"
  expect_jobs_file "$ID_BIN"
}
row_S11() { case_S11; }

row_S12() {
  local which fixture annotations log
  for which in a b; do
    if [ "$which" = a ]; then
      fixture=job-143030674554-lost-runner.json annotations=annotations-143030674554.json log=log-143030674554.txt
    else
      fixture=job-140956701409-lost-comm.json annotations=annotations-140956701409.json log=404
    fi
    new_case "S12 ($which) (shard, merge_group: binaries ends failure at +20, $fixture)"
    mg
    browser_run shard
    ready dashboard
    scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=$fixture end=20"
    scen "set binaries -100000 status=in_progress conclusion=null completed_at=null"
    ends binaries 20 failure
    scen "annotations binaries $annotations" "log binaries $log"
    cls "dispatch-browser / binaries" 2 outside
    run_case
    expect_marker "dispatch-browser / binaries"
    expect_exit_by 50
    expect_classify_calls 1
    expect "the classifier's own checks pass" "$(is "$(jq -sc '[.[] | select(.event == "call")] | first | .problems' "$case_dir/classify.log")" '[]')"
  done
}

row_S13() {
  new_case "S13 (shard, merge_group: binaries fails at +10, dashboard cancelled from outside at +10)"
  mg
  browser_run shard
  ends binaries 10 failure
  fails_step 10
  ends dashboard 10 cancelled
  cls "dispatch-browser / binaries" 3 failure
  cls "dispatch-browser / dashboard" 1 outside
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 40
}

case_S14() {
  new_case "S14 (shard, validated replacement run: binaries cancelled from outside at +20)"
  wd "$QUEUE_REF" true
  browser_run shard
  ready dashboard
  ends binaries 20 cancelled
  cls "dispatch-browser / binaries" 2 outside
  run_case
  expect_marker "dispatch-browser / binaries"
  expect_exit_by 50
  expect_classify_calls 1
}
row_S14() { case_S14; }

# cancel_not_eligible <name> <event setter...>: binaries cancelled at +20 on a run that may not
# carry the marker.
cancel_not_eligible() {
  local name=$1
  shift
  new_case "$name"
  "$@"
  browser_run shard
  ready dashboard
  ends binaries 20 cancelled
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 50
  expect_classify_calls 0
}
case_S15() { cancel_not_eligible "S15 (shard, workflow_dispatch of refs/heads/feature: binaries cancelled at +20)" wd refs/heads/feature true; }
case_S16() { cancel_not_eligible "S16 (shard, workflow_dispatch of the queue with no validated replaces-run: binaries cancelled at +20)" wd "$QUEUE_REF" ''; }
row_S15() { case_S15; }
row_S16() { case_S16; }
on_event() { c_event=$1 c_ref=refs/heads/main c_flag=''; }
row_S17() {
  cancel_not_eligible "S17 (shard, pull_request: binaries cancelled at +20)" pr
  cancel_not_eligible "S17 (shard, pull_request_review: binaries cancelled at +20)" on_event pull_request_review
  cancel_not_eligible "S17 (shard, schedule: binaries cancelled at +20)" on_event schedule
}

case_S18() { # case_S18 <a|b|c>
  local which=$1
  new_case "S18 ($which) (shard: binaries ended 120 s before entry)"
  case $which in a | c) mg ;; b) pr ;; esac
  browser_run shard
  ready dashboard
  case $which in
    a)
      ends binaries -120 cancelled
      cls "dispatch-browser / binaries" 2 outside
      ;;
    b) ends binaries -120 cancelled ;;
    c)
      ends binaries -120 failure
      fails_step -120
      cls "dispatch-browser / binaries" 0 failure
      ;;
  esac
  run_case
  if [ "$which" = a ]; then
    expect_marker "dispatch-browser / binaries"
  else
    expect_failure "dispatch-browser / binaries"
  fi
  expect_exit_by 30
  expect "polls no producer" "$(is "$(rq '[.[] | select(.route == "job")] | length')" 0)"
}
row_S18() { case_S18 a; case_S18 b; case_S18 c; }

row_S19() {
  local fault
  for fault in exit hang wrong-name unknown-class two-lines; do
    new_case "S19 (shard, merge_group: binaries cancelled at +20; the classifier: $fault)"
    mg
    browser_run shard
    ready dashboard
    ends binaries 20 cancelled
    c_classifier=$fixtures/classify-fault.sh
    c_env+=(CLASSIFY_FAULT="$fault" CLASSIFY_FAULT_LOG="$case_dir/fault.log")
    run_case
    expect_failure "dispatch-browser / binaries" '[Cc]lassif'
    expect_exit_by 50
    expect "called the classifier ($(grep -c . "$case_dir/fault.log" 2> /dev/null || true) times)" \
      "$(tf test -s "$case_dir/fault.log")"
  done
  new_case "S19 (an unreadable classifier path)"
  mg
  browser_run shard
  ready dashboard
  ends binaries 20 cancelled
  c_classifier=$case_dir/absent-classifier
  run_case
  expect_failure "dispatch-browser / binaries" '[Cc]lassif'
  expect_exit_by 50

  new_case "S19 (a cancelled producer unexpectedly classified success)"
  mg
  browser_run shard
  ready dashboard
  ends binaries 20 cancelled
  cls "dispatch-browser / binaries" 0 success
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 50
}

# GO_CPU_OTHERS: the go-cpu jobs of run 46040397906 that no row's run holds by name.
GO_CPU_OTHERS="exclude='^(dispatch-browser|ci-images|tool-fallback|changes)'"
# s20_pages: 20 jobs of run 46040397906 ahead of browser_run's 19, so the list takes two pages of
# 30, the producers on the second.
s20_pages() {
  scen "filler $go_cpu/jobs-46040397906-p1.json count=20 $GO_CPU_OTHERS"
}
row_S20() {
  new_case "S20 (a) (shard, pull_request: binaries listed from the +10 tick)"
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=10"
  scen "set binaries -100000 status=in_progress conclusion=null started_at=-40 completed_at=null"
  ends binaries 20 success
  scen "artifact $ART_BIN dispatch-browser-binaries 18 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"

  new_case "S20 (b) (shard, pull_request, a 2-minute wait: binaries never listed)"
  browser_run shard
  ready dashboard
  c_minutes=2 c_job_minutes=42
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=never"
  run_case
  expect_failure "dispatch-browser / binaries" 'unlisted|not listed'
  expect "returns between the wait limit +110 and +117 (returned at +$xt)" \
    "$(tf awk -v t="$xt" 'BEGIN { exit !(t != "none" && t >= 110 && t <= 117) }')"

  new_case "S20 (c) (shard, merge_group: binaries unlisted, cancelled from outside at +2; slow re-discoveries)"
  mg
  s20_pages
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=2"
  scen "set binaries -100000 status=completed conclusion=cancelled completed_at=2"
  scen "rule list from=10 page=1 cost=11" "rule list from=10 cost=1"
  cls "dispatch-browser / binaries" 2 outside
  run_case
  expect_marker "dispatch-browser / binaries"
  expect_exit_at 24
  expect "ends the re-discovery started at +20 (its page 1 closed unanswered at +24)" \
    "$(is "$(rq '[.[] | select(.route == "list" and .t == 20 and .page == 1) | [.status, .closed]]')" '[[null,24]]')"
  expect_no_survivors

  local which
  for which in d e; do
    new_case "S20 ($which) (shard, merge_group: binaries unlisted; re-discoveries that stall)"
    mg
    s20_pages
    browser_run shard
    ready dashboard
    if [ "$which" = d ]; then
      scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=2"
      scen "set binaries -100000 status=completed conclusion=cancelled completed_at=2"
      scen "rule list from=10 page=1 cost=never"
    else
      scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=18"
      scen "set binaries -100000 status=completed conclusion=cancelled completed_at=18"
      scen "rule list from=10 until=11 page=1 cost=never" "rule list from=20 cost=11"
    fi
    cls "dispatch-browser / binaries" 2 outside
    run_case
    expect_failure "dispatch-browser / binaries" 'unlisted|not listed'
    expect "returns between +29 and +30 (returned at +$xt)" \
      "$(tf awk -v t="$xt" 'BEGIN { exit !(t != "none" && t >= 29 && t <= 30.0005) }')"
    expect "kills the re-discovery started at +10 at +29" \
      "$(is "$(rq '[.[] | select(.route == "list" and .t == 10 and .page == 1) | .closed]')" '[29]')"
    expect_no_survivors
  done

  new_case "S20 (f) (shard, pull_request: the first discovery answers at +11 without binaries, which failed at +2)"
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=2"
  scen "set binaries -100000 status=completed conclusion=failure completed_at=2"
  scen "rule list until=1 cost=11" "rule list cost=13"
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 32
  expect "starts its first re-discovery at +11, when the first discovery answered" \
    "$(is "$(rq '[.[] | select(.route == "list") | .t] | .[1]')" 11)"

  new_case "S20 (g) (shard, pull_request: the first discovery answers at +20 without binaries, which failed at +2)"
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=2"
  scen "set binaries -100000 status=completed conclusion=failure completed_at=2"
  scen "rule list until=1 cost=20" "rule list cost=13"
  run_case
  expect_failure "dispatch-browser / binaries" 'unlisted|not listed'
  expect "returns between +29 and +30 (returned at +$xt)" \
    "$(tf awk -v t="$xt" 'BEGIN { exit !(t != "none" && t >= 29 && t <= 30.0005) }')"
  expect "starts one re-discovery at +20 and kills it at +29" \
    "$(is "$(rq '[.[] | select(.route == "list" and .t > 0) | [.t, .closed]]')" '[[20,29]]')"
  expect_no_survivors

  new_case "S20 (h) (shard, pull_request: binaries listed from +18 and read by the re-discovery started at +20)"
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=18"
  scen "set binaries -100000 status=in_progress conclusion=null started_at=15 completed_at=null"
  ends binaries 40 success
  scen "artifact $ART_BIN dispatch-browser-binaries 38 fixture=artifacts-47131170834-browser.json"
  scen "rule list until=1 cost=5" "rule list from=10 until=11 cost=12" "rule list from=20 cost=11"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"
  expect "lets the re-discovery started at +20 answer at +31" \
    "$(is "$(rq '[.[] | select(.route == "list" and .t == 20) | [.end, .closed]]')" '[[31,null]]')"
}

row_S21() {
  local mode
  for mode in shard fallback; do
    new_case "S21 (a) ($mode, a 2-minute wait: the producer is ready 20 s before the limit +110)"
    if [ "$mode" = shard ]; then
      browser_run shard
      ready dashboard
      ends binaries 90 success
      scen "artifact $ART_BIN dispatch-browser-binaries 88 fixture=artifacts-47131170834-browser.json"
    else
      fallback_run tool-fallback
      fill_ends 90 success
    fi
    c_minutes=2 c_job_minutes=42
    run_case
    expect_status 0
    [ "$mode" = fallback ] || expect_output binaries_artifact_id "$ART_BIN"
    local id=$ID_BIN
    [ "$mode" = shard ] || id=$ID_CI
    expect_reads "$id" '.[0] | [.inm, .status]' '[null,200]' "S21 (e): reads the producer first with no If-None-Match"
    expect_reads "$id" '.[1:] | all(.t == (.t / 10 | floor) * 10 and .inm != null)' true \
      "S21 (e): every later read starts on the 10-second grid with If-None-Match"
    # shellcheck disable=SC2016
    expect_reads "$id" '[.[1:] | map(.t) | . as $t | range(1; length) | $t[.] - $t[. - 1] >= 10] | all' true \
      "S21 (e): no two of them less than 10 s apart"

    new_case "S21 (b) ($mode, a 2-minute wait: the producer runs past the limit +110)"
    if [ "$mode" = shard ]; then
      browser_run shard
      ready dashboard
    else
      fallback_run tool-fallback
    fi
    c_minutes=2 c_job_minutes=42
    run_case
    local name="dispatch-browser / binaries"
    [ "$mode" = shard ] || name="ci-images / ci-images"
    expect_failure "$name" '[0-9]+ ?(s|sec|seconds|min|minutes)\b'
    expect_exit_by 117
    expect_reads "$id" 'map(.t) | max' 110 "its last read of the producer is the poll at the limit +110"
  done

  new_case "S21 (c) (shard, a 35-minute wait: binaries succeeds at +2085; every read answers in 0.2 s)"
  browser_run shard
  ready dashboard
  ends binaries 2085 success
  scen "artifact $ART_BIN dispatch-browser-binaries 2084 fixture=artifacts-47131170834-browser.json"
  scen "rule list cost=0.2" "rule job cost=0.2" "rule artifacts cost=0.2"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"
  expect "returns before W, +2095 (returned at +$xt)" "$(tf awk -v t="$xt" 'BEGIN { exit !(t != "none" && t < 2095) }')"
  expect_reads "$ID_BIN" '[.[] | select(.t == 2090) | .status]' '[200]' "polls binaries at the limit +2090 and reads its success"
  expect "looks its artifact up once after that poll" \
    "$(is "$(rq '[.[] | select(.route == "artifacts" and .t >= 2090)] | length')" 1)"
  expect_reads "$ID_BIN" '.[0] | [.t, .inm]' '[0.2,null]' "S21 (e): primes binaries once at discovery, with no If-None-Match"
  expect_reads "$ID_BIN" '.[1:] | all(.t == (.t / 10 | floor) * 10 and .inm != null)' true \
    "S21 (e): every later read of binaries starts on the 10-second grid with If-None-Match"
  # shellcheck disable=SC2016
  expect_reads "$ID_BIN" '[.[1:] | map(.t) | . as $t | range(1; length) | $t[.] - $t[. - 1] >= 10] | all' true \
    "S21 (e): no two of them less than 10 s apart"

  new_case "S21 (d) (shard, a 2-minute wait: binaries succeeds at +111, after the limit)"
  browser_run shard
  ready dashboard
  c_minutes=2 c_job_minutes=42
  ends binaries 111 success
  scen "artifact $ART_BIN dispatch-browser-binaries 110.5 fixture=artifacts-47131170834-browser.json"
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 117
  expect_reads "$ID_BIN" 'map(.t) | max' 110 "reads binaries last at the limit +110"

  new_case "S21 (f) (shard, a 2-minute wait: binaries succeeded at +105, the poll at the limit answers 502)"
  browser_run shard
  ready dashboard
  c_minutes=2 c_job_minutes=42
  ends binaries 105 success
  scen "artifact $ART_BIN dispatch-browser-binaries 104 fixture=artifacts-47131170834-browser.json"
  scen "rule job job=binaries from=110 until=111 status=502"
  run_case
  expect_failure "dispatch-browser / binaries" '502'
  expect_exit_by 117
}

case_S22() { # case_S22 <tool-fallback|tool-fallback-arm> <pr|mg>
  new_case "S22 ($1, $2: ci-images skipped, run 47226227529)"
  "$2"
  fallback_run "$1" skipped
  run_case
  expect_status 0
  expect_exit_by 60
  expect_no_output upstream
  expect "polls no job" "$(is "$(rq '[.[] | select(.route == "job")] | length')" 0)"
  expect_classify_calls 0
}
row_S22() {
  case_S22 tool-fallback pr
  case_S22 tool-fallback mg
  case_S22 tool-fallback-arm pr
  case_S22 tool-fallback-arm mg
  new_case "S22 (nested approval / tool-fallback: only its own skipped ci-images is selected)"
  fallback_run tool-fallback skipped
  scen "set tf -100000 name='approval / tool-fallback / tool-fallback'"
  scen "set ciskip -100000 conclusion=failure"
  run_case
  expect_status 0
  expect_classify_calls 0
  expect "polls no job" "$(is "$(rq '[.[] | select(.route == "job")] | length')" 0)"
}

row_S23() {
  new_case "S23 (tool-fallback, pull_request: the fill step succeeds at +20 while ci-images runs)"
  fallback_run tool-fallback
  fill_ends 20 success
  run_case
  expect_status 0
  expect_exit_by 80
  expect_no_errors
}

row_S24() {
  local event conclusion
  for event in pr:failure mg:cancelled pr:cancelled mg:failure; do
    conclusion=${event#*:}
    new_case "S24 (tool-fallback, ${event%:*}: ci-images ended $conclusion after its fill step succeeded)"
    "${event%:*}"
    fallback_run tool-fallback
    fill_ends -100 success
    scen "step ci -100 '$REPORT_STEP' status=completed conclusion=failure completed_at=-90"
    ends ci -90 "$conclusion"
    cls "ci-images / ci-images" 0 outside
    run_case
    expect_status 0
    expect_exit_by 60
    expect_classify_calls 0
  done
}

row_S25() {
  new_case "S25 (a) (tool-fallback, pull_request: '$COPY' fails at +15 while ci-images runs)"
  fallback_run tool-fallback
  scen "step ci -100000 '$COPY' status=in_progress conclusion=null completed_at=null"
  scen "step ci 15 '$COPY' status=completed conclusion=failure completed_at=15"
  run_case
  expect_failure "ci-images / ci-images" "$COPY"
  expect_exit_by 45
  expect_classify_calls 0

  new_case "S25 (b) (tool-fallback, pull_request: the fill step fails at +15 while ci-images runs)"
  fallback_run tool-fallback
  scen "step ci 15 '$FILL' status=completed conclusion=failure completed_at=15"
  run_case
  expect_failure "ci-images / ci-images" "$FILL"
  expect_exit_by 45
  expect_classify_calls 0

  local event how conclusion
  for event in pr:skipped:success mg:absent:success pr:absent:success mg:skipped:success \
    pr:skipped:failure pr:absent:cancelled pr:absent:failure pr:skipped:cancelled; do
    how=${event#*:} conclusion=${how#*:} how=${how%:*}
    new_case "S25 ($([ "$conclusion" = success ] && echo c || echo d)) (tool-fallback, ${event%%:*}: ci-images ended $conclusion, its fill step $how)"
    "${event%%:*}"
    fallback_run tool-fallback
    if [ "$how" = skipped ]; then
      scen "step ci -100000 '$FILL' status=completed conclusion=skipped completed_at=-30"
    else
      scen "step ci -100000 '$FILL' remove=true"
    fi
    ends ci -30 "$conclusion"
    cls "ci-images / ci-images" 0 failure
    run_case
    if [ "$conclusion" = success ]; then
      expect_failure "ci-images / ci-images" "$FILL"
    else
      expect_failure "ci-images / ci-images" "$conclusion"
    fi
    expect_exit_by 30
    expect_classify_calls 0
  done
}

row_S26() {
  new_case "S26 (tool-fallback, merge_group: ci-images cancelled from outside at +20 before its fill step)"
  mg
  fallback_run tool-fallback
  scen "step ci 20 '$FILL' status=completed conclusion=cancelled completed_at=20"
  ends ci 20 cancelled
  cls "ci-images / ci-images" 2 outside
  run_case
  expect_marker "ci-images / ci-images"
  expect_exit_by 50
  expect_classify_calls 1

  new_case "S26 (tool-fallback, validated replacement run: ci-images loses its runner at +20 before its fill step)"
  wd "$QUEUE_REF" true
  fallback_run tool-fallback
  scen "step ci 20 '$FILL' status=completed conclusion=cancelled completed_at=20"
  ends ci 20 failure
  cls "ci-images / ci-images" 2 outside
  run_case
  expect_marker "ci-images / ci-images"
  expect_exit_by 50
}

row_S27() {
  new_case "S27 (tool-fallback, merge_group: ci-images cancelled by its own limit at +20 before its fill step)"
  mg
  fallback_run tool-fallback
  scen "step ci 20 '$FILL' status=completed conclusion=cancelled completed_at=20"
  ends ci 20 cancelled
  cls "ci-images / ci-images" 0 failure
  run_case
  expect_failure "ci-images / ci-images"
  expect_exit_by 50
}

row_S28() {
  new_case "S28 (merge_group: outside, the marker is the one ::error:: line)"
  mg
  browser_run shard
  ready dashboard
  ends binaries 20 cancelled
  cls "dispatch-browser / binaries" 0 outside
  run_case
  expect_marker "dispatch-browser / binaries"

  new_case "S28 (merge_group: outside, a producer name holding %)"
  mg
  browser_run shard 'lane-100%'
  ready dashboard
  ends binaries 20 cancelled
  cls "lane-100% / binaries" 0 outside
  run_case
  expect_marker "lane-100% / binaries"
  expect "escapes % in the marker" \
    "$(is "$errors" "::error::cancelled from outside, upstream: lane-100%25 / binaries")"

  new_case "S28 (merge_group: a genuine failure writes no upstream)"
  mg
  browser_run shard
  ready dashboard
  ends binaries 20 failure
  fails_step 20
  cls "dispatch-browser / binaries" 0 failure
  run_case
  expect_failure "dispatch-browser / binaries"
  expect "GITHUB_OUTPUT holds no upstream line at all" "$(tf not grep -q '^upstream' "$case_dir/output")"
}

# ---------------------------------------------------------------------------------------------
# S29: verification.md's eight negative controls. Each runs its row's case again against a wait
# that misses one case (the buggy wait below, BUGGY naming the miss), and requires the case to
# pass against wait-in-place.sh and against the buggy wait with BUGGY=none, which misses nothing,
# and to fail against the buggy wait with its miss: so that miss alone fails it.

make_buggy_wait() {
  cat > "$work/buggy-wait.sh" << 'SH'
#!/usr/bin/env bash
# A wait that misses one case (S29 of wait-in-place.test.sh). BUGGY names the miss:
#   none            misses nothing: the plain wait that each mode below changes
#   skipped-fails   fails on any producer that did not succeed, a skipped one too
#   cancel-fails    fails on any cancelled producer: it never asks the classifier
#   mg-only         gives the marker on merge_group alone, never on a validated replacement run
#   any-dispatch    gives the marker on any workflow_dispatch
#   ended-outside   takes any ended producer, on a run that may carry it, for a cancel from outside
#   highest-id      takes the highest id of the artifact's name once the producer succeeded
#   attempt-rerun   tells a carried producer from a re-run one by its run_attempt
#   bound-from-end  times its bounds from the producer's end, not from its own entry
# It is otherwise a plain wait: one list read, a poll of each producer in turn every 10 s.
set -uo pipefail
bug=${BUGGY:?}
caller='' step='' producers=() artifacts=()
while [ "$#" -gt 0 ]; do
  case $1 in
    --caller) caller=$2; shift 2 ;;
    --producer) producers+=("$2"); shift 2 ;;
    --artifact) artifacts+=("$2"); shift 2 ;;
    --step) step=$2; shift 2 ;;
    --tools) shift 2 ;;
    *) shift ;;
  esac
done
repo=$GITHUB_REPOSITORY run=$GITHUB_RUN_ID
fail() { echo "::error::$1"; exit 1; }
now() { date +%s; }
entry=$(now)
limit=$((entry + STEP_TIMEOUT_MINUTES * 60 - 10))
list=$(gh api "repos/$repo/actions/runs/$run/jobs?filter=latest&per_page=100" --jq '[.jobs[]]') || fail "could not list the run's jobs"
jobs_file=$RUNNER_TEMP/jobs.json
printf '%s' "$list" > "$jobs_file"
eligible=false
case $bug in
  mg-only) [ "$GITHUB_EVENT_NAME" != merge_group ] || eligible=true ;;
  any-dispatch) case $GITHUB_EVENT_NAME in merge_group | workflow_dispatch) eligible=true ;; esac ;;
  *)
    if [ "$GITHUB_EVENT_NAME" = merge_group ] || { [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] &&
      [[ $GITHUB_REF == refs/heads/gh-readonly-queue/* ]] && [ "${WAIT_MERGE_GROUP_WORK:-}" = true ]; }; then
      eligible=true
    fi
    ;;
esac
names=()
if [ -n "$step" ]; then
  for p in $WAIT_IN_PLACE_PRODUCERS; do names+=("$p / $p"); done
else
  for p in "${producers[@]}"; do names+=("$caller / $p"); done
fi
for i in "${!names[@]}"; do
  name=${names[$i]}
  rec=$(jq -c --arg n "$name" --arg s "${name% / *}" 'map(select(.name == $n or (.name == $s and .conclusion == "skipped"))) | first' <<< "$list")
  [ "$rec" != null ] || fail "$name is not listed"
  id=$(jq -r .id <<< "$rec")
  filled() { [ -n "$step" ] && [ "$(jq -r --arg s "$step" '[.steps[] | select(.name == $s) | .conclusion] | first' <<< "$rec")" = success ]; }
  while [ "$(jq -r .status <<< "$rec")" != completed ] && ! filled; do
    [ "$(now)" -lt "$limit" ] || fail "$name has not ended"
    sleep 10
    rec=$(gh api "repos/$repo/actions/jobs/$id") || continue
  done
  conclusion=$(jq -r .conclusion <<< "$rec")
  ! filled || conclusion=success
  ended=$(date -d "$(jq -r '.completed_at // empty' <<< "$rec")" +%s 2> /dev/null || now)
  if [ "$bug" = bound-from-end ] && [ $(($(now) - ended)) -gt 29 ]; then
    fail "$name ended $(($(now) - ended)) s ago, past this wait's bound"
  fi
  case $conclusion in
    success)
      [ -z "$step" ] || continue
      started=$(jq -r .started_at <<< "$rec")
      if [ "$bug" = attempt-rerun ] && [ "$(jq -r .run_attempt <<< "$rec")" -gt 1 ]; then
        started=$(jq -r .created_at <<< "$rec")
      fi
      arts=$(gh api "repos/$repo/actions/runs/$run/artifacts?name=${artifacts[$i]}&per_page=100" --jq '[.artifacts[]]')
      if [ "$bug" = highest-id ]; then
        pick=$(jq -c 'max_by(.id)' <<< "$arts")
      else
        pick=$(jq -c --arg s "$started" '[.[] | select(.expired == false and .created_at > $s)] | if length == 1 then .[0] else null end' <<< "$arts")
      fi
      [ "$pick" != null ] || fail "$name: no one artifact ${artifacts[$i]} created after $started"
      art=$(jq -r .id <<< "$pick")
      top=$(jq -r 'max_by(.id) | .id' <<< "$arts")
      p=${name##* / }
      echo "${p}_artifact_id=$art" >> "$GITHUB_OUTPUT"
      if [ "$art" = "$top" ]; then echo "${p}_first_read=action"; else echo "${p}_first_read=script"; fi >> "$GITHUB_OUTPUT"
      ;;
    skipped)
      [ "$bug" != skipped-fails ] || fail "$name did not succeed: skipped"
      [ -n "$step" ] || echo "${name##* / }_artifact_id=" >> "$GITHUB_OUTPUT"
      ;;
    *)
      [ "$bug" != cancel-fails ] || fail "$name ended $conclusion"
      if [ "$eligible" = true ]; then
        if [ "$bug" = ended-outside ]; then
          class=outside
        else
          answer=$(timeout --kill-after=1 25 "$CI_OK_REPLACE_SCRIPT" classify "$jobs_file" "$name")
          class=${answer#*$'\t'}
        fi
        if [ "$class" = outside ]; then
          echo "upstream=$name" >> "$GITHUB_OUTPUT"
          echo "::error::cancelled from outside, upstream: $name"
          exit 1
        fi
      fi
      fail "$name ended $conclusion"
      ;;
  esac
done
exit 0
SH
  chmod +x "$work/buggy-wait.sh"
}

# control <n> <bug> <what the wait misses> <case function> [<argument>...]
control() {
  local n=$1 bug=$2 what=$3
  shift 3
  local passed plain failed
  probe=1 probe_failed=0
  under_test=$wait_script under_test_env=()
  "$@"
  passed=$probe_failed
  probe_failed=0
  under_test=$work/buggy-wait.sh under_test_env=(BUGGY=none)
  "$@"
  plain=$probe_failed
  probe_failed=0
  under_test_env=(BUGGY="$bug")
  "$@"
  failed=$probe_failed
  probe='' under_test=$wait_script under_test_env=()
  check "S29 ($n): $* passes against wait-in-place.sh ($passed of its checks failed) and against the buggy wait that misses nothing ($plain failed), and fails against a wait that $what ($failed failed)" \
    "$(tf test "$passed" -eq 0 -a "$plain" -eq 0 -a "$failed" -gt 0)"
}
row_S29() {
  make_buggy_wait
  control 1 skipped-fails "fails on any producer that did not succeed" case_S22 tool-fallback mg
  control 2 cancel-fails "fails on any cancelled producer" case_S18 a
  control 3 mg-only "gives the marker on merge_group alone" case_S14
  control 4 any-dispatch "gives the marker on any workflow_dispatch" case_S15
  control 4 any-dispatch "gives the marker on any workflow_dispatch" case_S16
  control 5 ended-outside "treats any ended producer as an upstream cancel" case_S9 mg
  control 6 highest-id "takes the highest id of the artifact's name once the producer succeeded" case_S4
  control 7 attempt-rerun "tells a carried producer from a re-run one by its run_attempt" case_S3
  control 8 bound-from-end "times its bounds from the producer's end" case_S3
  control 8 bound-from-end "times its bounds from the producer's end" case_S18 a
}

# S30, the timing half: the worst end, just after a poll's start, read at the poll's cap.
row_S30() {
  local which
  for which in a b c d; do
    new_case "S30 ($which) (shard: binaries ends at +10.1, just after the +10 poll; the +20 poll answers at its 5 s cap)"
    if [ "$which" = d ]; then pr; else mg; fi
    browser_run shard
    ready dashboard
    scen "set binaries >10 status=completed conclusion=$([ "$which" = b ] && echo cancelled || echo failure) completed_at=10"
    [ "$which" = b ] || fails_step '>10'
    scen "rule job job=binaries from=20 until=21 cost=5"
    case $which in
      a) cls "dispatch-browser / binaries" 0 failure ;;
      b) cls "dispatch-browser / binaries" 13 outside ;;
      c) cls "dispatch-browser / binaries" infinity failure ;;
    esac
    run_case
    if [ "$which" = b ]; then
      expect_marker "dispatch-browser / binaries"
    else
      expect_failure "dispatch-browser / binaries"
    fi
    expect_exit_by 40.1
  done

  new_case "S30 (e) (shard, merge_group: round 42's timeline)"
  mg
  browser_run shard
  ready dashboard
  ends binaries 2 cancelled
  scen "rule job job=binaries call=1 cost=1" "rule job job=binaries call=2 cost=4"
  cls "dispatch-browser / binaries" 10 outside
  run_case
  expect_marker "dispatch-browser / binaries"
  expect_exit_by 32
  expect_reads "$ID_BIN" 'map(.t) | .[:2]' '[0,10]' "polls binaries first at +10, not +20"
}

row_S32() {
  local event
  for event in pr mg; do
    new_case "S32 (1) (a) (shard, $event: binaries skipped, dashboard succeeds at +20)"
    "$event"
    browser_run shard
    scen "set binaries -100000 status=completed conclusion=skipped steps=[] completed_at=-40"
    ends dashboard 20 success
    scen "artifact $ART_DASH dispatch-browser-dashboard 18 fixture=artifacts-47131170834-browser.json"
    run_case
    expect_status 0
    expect_output binaries_artifact_id ''
    expect_no_output binaries_first_read
    expect_output dashboard_artifact_id "$ART_DASH"
    expect "looks up no binaries artifact" \
      "$(is "$(rq '[.[] | select(.route == "artifacts" and .name == "dispatch-browser-binaries")] | length')" 0)"
    expect_classify_calls 0
  done
  new_case "S32 (1) (b) (multiprocess: dashboard skipped)"
  browser_run multiprocess
  scen "set dashboard -100000 status=completed conclusion=skipped steps=[] completed_at=-40"
  run_case
  expect_status 0
  expect_output dashboard_artifact_id ''
  expect_no_output dashboard_first_read
  expect "looks up no artifact" "$(is "$(rq '[.[] | select(.route == "artifacts")] | length')" 0)"
  expect_classify_calls 0
}

row_S33() {
  local spec which page1 rest delay at
  # <case>:<page 1 cost>:<other pages' cost>:<classifier delay>:<expected return or "by">
  for spec in a:9.5:9.5:2:21 b:9.5:9.5:7:26 c:7.5:7.5:11:26 c2:9.5:9.5:9:28 d:9.5:9.5:12:by e:30:9.5:2:by f:11:1:2:14; do
    IFS=: read -r which page1 rest delay at <<< "$spec"
    new_case "S33 ($which) (shard, merge_group, a run of 111 jobs: binaries cancelled from outside 120 s before entry)"
    mg
    scen "filler $go_cpu/jobs-46040397906-p1.json $GO_CPU_OTHERS" "filler $go_cpu/jobs-46040397906-p2.json count=7 $GO_CPU_OTHERS"
    browser_run shard
    ready dashboard
    ends binaries -120 cancelled
    scen "rule list page=1 cost=$page1" "rule list cost=$rest"
    cls "dispatch-browser / binaries" "$delay" outside
    run_case
    [ "$which" = e ] ||
      expect "reads the run's 111 jobs on 4 pages" \
        "$(is "$(rq '[.[] | select(.route == "list" and .status == 200) | .page] | unique')|$(jq .total_count "$case_dir/bodies/$(rq '[.[] | select(.route == "list" and .status == 200)] | first | .seq').json" 2> /dev/null)" '[1,2,3,4]|111')"
    case $which in
      d)
        expect_failure "dispatch-browser / binaries"
        expect_exit_by 30
        ;;
      e)
        expect_failure "dispatch-browser / binaries"
        expect_failure "dispatch-browser / dashboard"
        expect_exit_by 30
        ;;
      *)
        expect_marker "dispatch-browser / binaries"
        expect_exit_at "$at"
        ;;
    esac
  done
}

row_S34() {
  new_case "S34 (a) (shard, pull_request: binaries fails at +5; every poll answers 403, rate-limited)"
  browser_run shard
  ready dashboard
  ends binaries 5 failure
  scen "rule job job=binaries from=1 status=403 ratelimit"
  run_case
  expect_failure "dispatch-browser / binaries" '403|rate'
  expect_exit_by 35
  expect "reads no /rate_limit" "$(is "$(rq '[.[] | select(.route == "rate_limit")] | length')" 0)"
  expect "sleeps for no reset (its longest sleep $(jq -s '[.[] | select(.event == "set" and (.what | startswith("sleep"))) | .seconds] | max // 0' "$case_dir/clock-log") s)" \
    "$(tf jq -se '[.[] | select(.event == "set" and (.what | startswith("sleep"))) | .seconds] | all(. <= 10)' "$case_dir/clock-log")"
  expect_reads "$ID_BIN" 'all((.end // .closed // 1e9) - .t <= 5)' true "every poll returns within its 5 s cap"

  new_case "S34 (b) (shard, merge_group: binaries fails at +5; every poll times out)"
  mg
  browser_run shard
  ready dashboard
  ends binaries 5 failure
  scen "rule job job=binaries from=1 cost=never"
  cls "dispatch-browser / binaries" 0 failure
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 35
  expect "reads no /rate_limit" "$(is "$(rq '[.[] | select(.route == "rate_limit")] | length')" 0)"
  expect_reads "$ID_BIN" 'all((.end // .closed // 1e9) - .t <= 5)' true "every poll returns within its 5 s cap"

  local event
  for event in pr mg; do
    new_case "S34 (c) (shard, $event: binaries fails at +5; the +10 poll is refused, the +20 one answers)"
    "$event"
    browser_run shard
    ready dashboard
    ends binaries 5 failure
    fails_step 5
    scen "rule job job=binaries from=10 until=11 status=502"
    cls "dispatch-browser / binaries" 0 failure
    run_case
    expect_failure "dispatch-browser / binaries"
    expect_exit_by 35
  done
}

row_S35() {
  local tool
  for tool in gh yq; do
    new_case "S35 ($([ "$tool" = gh ] && echo a || echo b)) (shard, --tools \"gh yq\": $tool does not run)"
    browser_run shard
    ready dashboard
    ready binaries
    c_args+=(--tools "gh yq")
    mkdir -p "$case_dir/tools"
    printf '#!/bin/sh\necho "bash: /usr/local/bin/%s: Is a directory" >&2\nexit 126\n' "$tool" > "$case_dir/tools/$tool"
    chmod +x "$case_dir/tools/$tool"
    c_path_prefix=$case_dir/tools
    run_case
    expect_status 1
    expect "an ::error:: line names $tool (printed: ${errors:-none})" "$(tf grep -qw -- "$tool" <<< "$errors")"
    expect "makes no API request" "$(is "$(rq 'length')" 0)"
    expect_no_output upstream
    if [ "$tool" = gh ]; then
      expect "prints the version of yq, which runs" "$(tf grep -q 'yq .*version' "$case_dir/all")"
    else
      expect "prints the version of gh, which runs" "$(tf grep -q '^gh version' "$case_dir/all")"
    fi
  done

  local mode
  for mode in multiprocess fallback; do
    new_case "S35 (c) ($mode, the default --tools: no yq on PATH)"
    if [ "$mode" = multiprocess ]; then
      browser_run multiprocess
      ready dashboard
    else
      fallback_run tool-fallback
      fill_ends -10 success
    fi
    mkdir -p "$case_dir/tools"
    printf '#!/bin/sh\necho "$*" >> %q\necho "yq: not found" >&2\nexit 127\n' "$case_dir/yq-calls" > "$case_dir/tools/yq"
    chmod +x "$case_dir/tools/yq"
    c_path_prefix=$case_dir/tools
    run_case
    expect_status 0
    expect "never runs yq" "$(tf test ! -s "$case_dir/yq-calls")"
  done

  new_case "S35 (d) (shard, --tools \"gh yq\": both run)"
  browser_run shard
  ready dashboard
  ready binaries
  c_args+=(--tools "gh yq")
  run_case
  expect_status 0
  expect "prints gh --version and yq --version" \
    "$(is "$(tf grep -q '^gh version' "$case_dir/all")$(tf grep -q 'yq .*version' "$case_dir/all")" truetrue)"
  expect "makes at least one request" "$(tf test "$(rq 'length')" -gt 0)"
}

row_S36() {
  new_case "S36 (a) (shard, merge_group, 35 minutes: binaries cancelled at W - 10; the classifier would answer at W + 8)"
  mg
  browser_run shard
  ready dashboard
  ends binaries 2085 cancelled
  cls "dispatch-browser / binaries" 13 outside
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 2096
  expect_classify_calls 1
  expect "kills the classifier unanswered" "$(is "$(jq -s '[.[] | select(.event == "answer")] | length' "$case_dir/classify.log")" 0)"

  new_case "S36 (b) (shard, pull_request, 35 minutes: binaries succeeds at W - 12; every lookup of its artifact hangs)"
  browser_run shard
  ready dashboard
  ends binaries 2083 success
  scen "artifact $ART_BIN dispatch-browser-binaries 2082 fixture=artifacts-47131170834-browser.json"
  scen "rule artifacts name=dispatch-browser-binaries cost=never"
  run_case
  expect_failure "dispatch-browser / binaries" '[Aa]rtifact'
  expect_exit_by 2096
  expect "kills every lookup at W" \
    "$(is "$(rq '[.[] | select(.route == "artifacts" and .name == "dispatch-browser-binaries")] | length > 0 and all(.closed == 2095)')" true)"
  expect_no_survivors

  new_case "S36 (c) (shard, pull_request, 35 minutes: binaries succeeds at W - 12; its lookup answers after 4 s)"
  browser_run shard
  ready dashboard
  ends binaries 2083 success
  scen "artifact $ART_BIN dispatch-browser-binaries 2082 fixture=artifacts-47131170834-browser.json"
  scen "rule artifacts name=dispatch-browser-binaries cost=4"
  run_case
  expect_status 0
  expect_output binaries_artifact_id "$ART_BIN"
  expect_exit_at 2094

  new_case "S36 (d) (shard, pull_request, 35 minutes: binaries never listed; a re-discovery page hangs from W - 7)"
  s20_pages
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=jobs-47131170834-browser.json@$ID_BIN listed=never"
  scen "rule list from=2080 until=2081 page=1 cost=8" "rule list from=2088 cost=never"
  run_case
  expect_failure "dispatch-browser / binaries" 'unlisted|not listed'
  expect_exit_by 2096
  expect_no_survivors
}

row_S38() {
  local mode event conclusion name
  for mode in fallback shard; do for event in pr mg; do for conclusion in action_required neutral stale unknown_terminal; do
    new_case "S38 ($mode, $event: the producer ends $conclusion at +20)"
    "$event"
    if [ "$mode" = fallback ]; then
      fallback_run tool-fallback
      scen "step ci -100000 '$FILL' remove=true"
      ends ci 20 "$conclusion"
      name="ci-images / ci-images"
    else
      browser_run shard
      ready dashboard
      ends binaries 20 "$conclusion"
      name="dispatch-browser / binaries"
    fi
    cls "$name" 0 failure
    run_case
    expect_failure "$name" "$conclusion"
    expect_exit_by 50
    if [ "$event" = mg ]; then expect_classify_calls 1; else expect_classify_calls 0; fi
  done; done; done
}

row_S39() {
  local spec event step class
  for spec in "mg:$FILL:failure" "mg:$COPY:outside" "pr:$FILL:failure"; do
    IFS=: read -r event step class <<< "$spec"
    new_case "S39 (tool-fallback, $event: ci-images ended failure, '$step' failed; the classifier: $class)"
    "$event"
    fallback_run tool-fallback
    scen "step ci -100000 '$step' status=completed conclusion=failure completed_at=-40"
    ends ci -30 failure
    cls "ci-images / ci-images" 0 "$class"
    run_case
    if [ "$class" = outside ]; then
      expect_marker "ci-images / ci-images"
    else
      expect_failure "ci-images / ci-images" "$step"
    fi
    expect_exit_by 30
    if [ "$event" = mg ]; then expect_classify_calls 1; else expect_classify_calls 0; fi
  done
}

row_S40() {
  local spec class
  for spec in mg:outside valid:outside mg:failure; do
    class=${spec#*:}
    new_case "S40 (tool-fallback, ${spec%:*}: the fill step fails at +8 while ci-images runs; the job ends at +18; the classifier: $class)"
    if [ "${spec%:*}" = mg ]; then mg; else wd "$QUEUE_REF" true; fi
    fallback_run tool-fallback
    scen "step ci 8 '$FILL' status=completed conclusion=failure completed_at=8"
    ends ci 18 failure
    cls "ci-images / ci-images" 0 "$class"
    run_case
    if [ "$class" = outside ]; then
      expect_marker "ci-images / ci-images"
    else
      expect_failure "ci-images / ci-images" "$FILL"
    fi
    expect_exit_by 48
    expect_classify_calls 1
    expect "calls the classifier after the +20 poll, not at +10" \
      "$(tf jq -se '[.[] | select(.event == "call")] | first | .t - '"$ENTRY"' >= 20' "$case_dir/classify.log")"
    # shellcheck disable=SC2016
    expect "hands it the completed ci-images / ci-images" \
      "$(tf jq -e --argjson id "$ID_CI" 'map(select(.id == $id)) | first | .status == "completed" and .conclusion == "failure"' \
        "$(jq -rs '[.[] | select(.event == "call")] | first | .jobs' "$case_dir/classify.log")")"
  done
}

# S41 (a): the real timeout, curl and gh; the poll at the limit held open.
s41_run() { # s41_run <name> <wait> [long-curl]
  new_case "$1"
  c_wait=$2
  browser_run shard
  ready dashboard
  scen "rule job job=binaries from=2090 cost=hold"
  c_bin=$work/bin-real
  c_env+=(WAIT_TEST_PIDS="$case_dir/pids")
  [ -z "${3:-}" ] || c_env+=(WAIT_TEST_LONG_CURL=1)
  : > "$case_dir/pids"
  run_case
}
row_S41() {
  s41_run "S41 (a) (shard, pull_request, 35 minutes, the real timeout, curl and gh: the poll at the limit held open)" "$wait_script"
  local held
  held=$(rq "[.[] | select(.route == \"job\" and .job == $ID_BIN and .t >= 2090)] | first")
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 2097
  expect "the held poll ends within 6 real seconds ($(jq -c '[.t, .closed]' <<< "$held"))" \
    "$(tf jq -e '.closed != null and .closed - .t <= 6' <<< "$held")"
  expect "the pid log holds the curl of that poll" "$(tf grep -q "curl .*actions/jobs/$ID_BIN" "$case_dir/pids")"
  expect_request_cleanup

  s41_run "S41 (a) (the same, curl given its own --max-time of 600 s)" "$wait_script" long
  expect_failure "dispatch-browser / binaries"
  expect "the pid log holds the curl of the held poll" "$(tf grep -q "curl .*actions/jobs/$ID_BIN" "$case_dir/pids")"
  expect_request_cleanup

  local controls=$work/foreground
  mkdir -p "$controls"
  # Keep the copy beside links to its real dependencies: script_dir must still resolve them.
  local dependency copy=$controls/wait-in-place.sh
  for dependency in "$script_dir/"*; do
    [ "$dependency" = "$wait_script" ] || ln -sf "$dependency" "$controls/${dependency##*/}"
  done
  sed 's/timeout --kill-after=1 /timeout --foreground --kill-after=1 /g' "$wait_script" > "$copy"
  chmod +x "$copy"
  if cmp -s "$copy" "$wait_script"; then
    check "S41 (a): a copy whose poll timeout carries --foreground can be made (no 'timeout --kill-after=1 ' in wait-in-place.sh)" false
    return 0
  fi
  s41_run "S41 (a) (control: a copy whose timeouts carry --foreground, curl given --max-time 600)" "$copy" long
  expect "the survivor check catches the curl --foreground leaves alive ($(tr '\n' ';' < "$case_dir/pids-alive"))" \
    "$(tf grep -q '^[0-9]* curl ' "$case_dir/pids-alive")"

  new_case "S41 (a) (TERM: the real wait cleans every request group before returning)"
  browser_run shard
  ready dashboard
  scen "rule job job=binaries call=1 cost=hold"
  c_bin=$work/bin-real
  c_env+=(WAIT_TEST_PIDS="$case_dir/pids" WAIT_TEST_WAIT="$wait_script" WAIT_TEST_LONG_CURL=1)
  : > "$case_dir/pids"
  # Variables expand in the generated driver.
  # shellcheck disable=SC2016
  selftest_script '
"$WAIT_TEST_WAIT" "$@" &
wait_pid=$!
while ! grep -q "\"route\":\"job\"" "$WAIT_TEST_CASE/requests"; do sleep 0.01; done
kill -TERM "$wait_pid"
status=0
wait "$wait_pid" || status=$?
exit "$status"'
  run_case
  expect "TERM does not turn the wait into success" "$(tf test "$st" != 0 -a "$st" != none)"
  expect "the interrupted request is a recorded curl" "$(tf grep -q "curl .*actions/jobs/$ID_BIN" "$case_dir/pids")"
  expect_request_cleanup
}

row_S42() {
  new_case "S42 (shard, pull_request: binaries queued at entry, starts at +30, succeeds at +90)"
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=job-145228695667-queued.json"
  scen "set binaries -100000 created_at=-10 started_at=-10"
  scen "set binaries 30 status=in_progress started_at=30 runner_name='GitHub Actions 1000001' runner_id=1000001"
  scen "step binaries 30 'Set up job' status=completed conclusion=success started_at=30 completed_at=31"
  scen "step binaries 30 '$BUILD_STEP' status=in_progress started_at=31"
  scen "step binaries 90 '$BUILD_STEP' status=completed conclusion=success completed_at=89"
  ends binaries 90 success
  scen "artifact 15739000010 dispatch-browser-binaries 10" "artifact 15739000080 dispatch-browser-binaries 80"
  run_case
  expect_status 0
  expect_output binaries_artifact_id 15739000080
}

row_S44() {
  local spec which event
  for spec in a:pr a:mg b:pr b:mg c:mg d:pr; do
    IFS=: read -r which event <<< "$spec"
    new_case "S44 ($which) (shard, $event: the priming read of binaries is refused)"
    "$event"
    browser_run shard
    ready dashboard
    scen "artifact $ART_BIN dispatch-browser-binaries 2 fixture=artifacts-47131170834-browser.json"
    case $which in
      a | d) ends binaries 25 success ;;
      c) ends binaries 3 success ;;
    esac
    if [ "$which" = d ]; then
      scen "rule job job=binaries call=1 cost=never"
    else
      scen "rule job job=binaries call=1 status=502"
    fi
    [ "$which" != b ] || scen "rule job job=binaries call=2 status=502"
    cls "dispatch-browser / binaries" 0 failure
    run_case
    case $which in
      a | d)
        expect_status 0
        expect_output binaries_artifact_id "$ART_BIN"
        expect_reads "$ID_BIN" '.[1:] | map([.t, (.inm != null), .status])' '[[10,false,200],[20,true,304],[30,true,200]]' \
          "reads at +10 with no If-None-Match (200), then with it at +20 (304) and +30 (200)"
        expect_reads "$ID_BIN" "map(select(.status == 200 or .status == 304)) | $inm_chain" true "each read with If-None-Match sends the ETag kept from the last 200, or from a 304 after it"
        expect "reads no /rate_limit" "$(is "$(rq '[.[] | select(.route == "rate_limit")] | length')" 0)"
        [ "$which" = a ] || expect_no_survivors
        ;;
      b)
        expect_failure "dispatch-browser / binaries" '502'
        expect_exit_by 20
        expect_reads "$ID_BIN" 'length' 2 "reads binaries twice, no third time"
        ;;
      c)
        expect_status 0
        expect_output binaries_artifact_id "$ART_BIN"
        expect_reads "$ID_BIN" '.[1] | [.t, .inm, .status]' '[10,null,200]' "reads at +10 with no If-None-Match and gets the success"
        ;;
    esac
  done
}

row_S46() {
  local spec which event
  for spec in a:pr a:mg b:pr b:mg; do
    IFS=: read -r which event <<< "$spec"
    new_case "S46 ($which) (shard, $event: the first page answers at +28; binaries failed at +1)"
    "$event"
    browser_run shard
    ready dashboard
    ends binaries 1 failure
    fails_step 1
    scen "rule list call=1 cost=28"
    if [ "$which" = a ]; then
      scen "rule job job=binaries call=1 cost=4"
    else
      scen "rule job job=binaries call=1 cost=0.5"
    fi
    cls "dispatch-browser / binaries" 0 failure
    run_case
    expect_failure "dispatch-browser / binaries"
    if [ "$which" = a ]; then
      expect_exit_by 30
      expect_reads "$ID_BIN" 'map([.t, .closed])' '[[28,29]]' "bounds the priming read by +29 and kills it there"
      expect_no_survivors
    else
      expect_exit_by 31
    fi
  done
}

# S47: the read-spacing sweep, p (the first list read's answer), d (the priming read's) and e
# (binaries' end, seen only by a read that starts after it), each case on a clock of its own.
s47_case() { # s47_case <p> <d> <e>: prints `PASS p d e` or `FAIL p d e: <checks>`
  local p=$1 d=$2 e=$3
  if [ ! -f "$wait_script" ]; then
    echo "FAIL $p $d $e: .github/scripts/wait-in-place.sh is missing; behavior not measured"
    return 0
  fi
  make_commands_once
  probe=1
  local why=()
  new_case "S47 p=$p d=$d e=$e"
  mg
  browser_run shard
  ready dashboard
  scen "set binaries >$e status=completed conclusion=cancelled completed_at=$e"
  scen "rule list call=1 cost=$p" "rule job job=binaries call=1 cost=$d"
  cls "dispatch-browser / binaries" 14 outside
  run_case
  local reads
  reads=$(jq -c --argjson e "$e" --argjson id "$ID_BIN" \
    '[first(.[] | select(.route == "list"))] + [.[] | select(.route == "job" and .job == $id)] | map(.t)
     | (map(. > $e) | index(true)) as $shown | if $shown == null then null else .[:$shown + 1] end' \
    "$case_dir/reqs.json" 2> /dev/null || echo null)
  jq -e '. != null and ([range(1; length) as $i | .[$i] - .[$i - 1] <= 10] | all)' <<< "$reads" > /dev/null ||
    why+=("reads of binaries at $reads, not each within 10 s of the one before it until one shows the end")
  [ "$(outv upstream || true)" = "dispatch-browser / binaries" ] || why+=("no upstream")
  [ "$errors" = "::error::cancelled from outside, upstream: dispatch-browser / binaries" ] || why+=("errors: ${errors:-none}")
  [ "$st" = 1 ] || why+=("status $st")
  is_le "$xt" "$((e + 30))" || why+=("returned at +$xt, past +$((e + 30))")
  jq -se --argjson last "$((ENTRY + e + 15))" '[.[] | select(.event == "call")] | length > 0 and (first | .t <= $last + 0.0005)' \
    "$case_dir/classify.log" > /dev/null || why+=("classified later than +$((e + 15)), less than 14 s before the deadline")
  if [ "${#why[@]}" -eq 0 ]; then
    echo "PASS $p $d $e"
  else
    local IFS=';'
    echo "FAIL $p $d $e: ${why[*]}"
  fi
  rm -rf "$case_dir"
}
make_commands_once() { [ -x "$work/launcher" ] || make_commands; }
# row_S47 <first p> <last p> <workers>: the cases of p from <first p> to <last p>, <workers> at a
# time, each on a clock of its own.
row_S47() {
  local first=$1 last=$2 workers=$3 started=$SECONDS results=$work/s47-results p d e
  local want=$(((last - first + 1) * 6 * 31))
  for ((p = first; p <= last; p++)); do for d in {0..5}; do for e in {0..30}; do echo "$p $d $e"; done; done; done |
    WAIT_TEST_WORK=$work xargs -P "$workers" -n 3 "$0" --s47-case > "$results"
  local count failed
  count=$(grep -c . "$results" || true)
  failed=$(grep -c '^FAIL' "$results" || true)
  echo "  S47 (p $first to $last): $count cases, $failed failed, in $((SECONDS - started)) real seconds"
  grep '^FAIL' "$results" | sed 's/^/    /' || true
  check "S47 (p $first to $last): each of the $want cases keeps the read spacing and ends with the marker within 30 s ($count ran, $failed failed)" \
    "$(tf test "$count" -eq "$want" -a "$failed" -eq 0)"
}
# run_s47_group [<first p> <last p>]: S47 over that range, one case at a time, as one harness of
# CI's pool takes one slot; with no range, the whole sweep, two at a time (never more than two
# clocks beside the pooled tests of a local run).
run_s47_group() {
  local workers
  if [ "$#" -eq 2 ] && [[ $1 =~ ^([0-9]|10)$ && $2 =~ ^([0-9]|10)$ ]] && (($1 <= $2)); then
    workers=1
  elif [ "$#" -eq 0 ]; then
    set -- 0 10
    workers=$(nproc)
    ((workers <= 2)) || workers=2
  else
    echo "usage: wait-in-place.test.sh s47 [<first p> <last p>], each 0 to 10, first <= last" >&2
    exit 2
  fi
  echo "row S47"
  row_S47 "$1" "$2" "$workers"
}

# ---------------------------------------------------------------------------------------------
# The groups.

run_script_group() {
  selftest
  local id
  for id in S1 S2 S3 S4 S5 S6 S7 S8 S9 S10 S11 S12 S13 S14 S15 S16 S17 S18 S19 S20 S21 S22 S23 S24 \
    S25 S26 S27 S28 S29 S30 S32 S33 S34 S35 S36 S38 S39 S40 S41 S42 S44 S46; do
    row "$id" "row_$id"
  done
}
run_workflows_group() {
  echo "group workflows${*:+ ($*)}"
  local status=0
  python3 "$script_dir/wait-in-place-workflow.test.py" --self-test || status=$?
  check "workflows: evaluator, zip/placement and binding self-tests (helper exit $status)" "$(is "$status" 0)"
  status=0
  python3 "$script_dir/wait-in-place-workflow.test.py" "$repo_root" "$@" || status=$?
  check "workflows${*:+ ($*)}: inventory and real step-execution cases (helper exit $status)" "$(is "$status" 0)"
}
# ---------------------------------------------------------------------------------------------
# The report group. These are integrations with the real classifier/reporter, never the
# scripted classifier. Each prerequisite is checked per row, keeping the test-first run red.

report_row() {
  local name=$1 function=$2 required missing=''
  shift 2
  for required in "$wait_script" "$script_dir/ci-ok-replace.sh" "$@"; do
    if [ ! -f "$required" ]; then
      check "$name: required ${required#"$repo_root/"} is missing" false
      missing=1
    fi
  done
  [ -z "$missing" ] || return 0
  "$function"
}

real_classifier() { c_classifier=$work/classify-real.sh; }

report_cancel_setup() { # report_cancel_setup <shard|fallback> <mg|valid>
  case $2 in mg) mg ;; valid) wd "$QUEUE_REF" true ;; esac
  if [ "$1" = shard ]; then
    browser_run shard
    ready dashboard
    scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=job-144773559520-cancelled-outside.json"
    scen "set binaries -100000 status=in_progress conclusion=null completed_at=null"
    ends binaries 20 cancelled
    scen "annotations binaries annotations-144773559520.json" "log binaries log-144773559520.txt"
  else
    fallback_run tool-fallback
    scen "job ci $ID_CI 'ci-images / ci-images' fixture=job-144773559520-cancelled-outside.json"
    scen "set ci -100000 status=in_progress conclusion=null completed_at=null"
    ends ci 20 cancelled
    scen "annotations ci annotations-144773559520.json" "log ci log-144773559520.txt"
  fi
  real_classifier
}

report_S10() {
  new_case "S10 (b) (real classifier: own-limit cancellation)"
  mg
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=job-144727509829-own-limit.json"
  scen "set binaries -100000 status=in_progress conclusion=null completed_at=null"
  ends binaries 600 cancelled
  scen "annotations binaries annotations-144727509829.json" "log binaries log-144727509829.txt"
  real_classifier
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 630
  expect_classify_calls 1
  expect "the real classifier reads the own-limit evidence" \
    "$(tf test "$(rq '[.[] | select(.route == "annotations")] | length')" -gt 0)"
}

report_S11() {
  new_case "S11 (b) (real classifier: outside cancellation)"
  report_cancel_setup shard mg
  run_case
  expect_marker "dispatch-browser / binaries"
  expect_exit_by 50
  expect_classify_calls 1
  expect_jobs_file "$ID_BIN"
  expect "the real classifier reads annotations and the captured log" \
    "$(is "$(rq '[any(.route == "annotations"), any(.route == "logs"), any(.route == "logblob")]')" '[true,true,true]')"
}

expect_request_cleanup() {
  expect "every recorded request PID is absent or Z and holds no socket at return ($(cat "$case_dir/pids-alive"))" \
    "$(tf jq -e 'length > 0 and all((.state == null or .state == "Z") and (.sockets | length == 0))' \
      "$case_dir/request-snapshot.json")"
}

# report_tree <source case dir> <mode> <variant> <check>: copies .github into the case's tree, where
# the stand-in builds the completed consumer from the source case's real wait; the consumer's name
# in consumer, or consumer empty and <check> failed where the stand-in cannot build it.
report_tree() {
  tree=$case_dir/tree consumer=''
  mkdir -p "$tree"
  cp -a "$repo_root/.github" "$tree/.github"
  if ! consumer=$(python3 "$stand_in" --report-consumer "$tree" "$case_dir" "$1" "$2" "$3" 2> "$case_dir/fixture.err"); then
    expect "$4 ($(cat "$case_dir/fixture.err"))" false
    consumer=''
  fi
}

report_S31() {
  local mode event variant source consumer tree
  for mode in shard fallback; do
    for event in mg valid; do
      new_case "S31 ($mode, $event: capture the real wait's marker)"
      report_cancel_setup "$mode" "$event"
      run_case
      if [ "$mode" = shard ]; then expect_marker "dispatch-browser / binaries"; else expect_marker "ci-images / ci-images"; fi
      source=$case_dir
      for variant in positive annotation step no-exit intervening-group log-404 unnamed producer-word producer-map; do
        [ "$variant" != producer-map ] || [ "$mode" = fallback ] || continue
        new_case "S31 ($mode, $event, $variant: real classifier attributes the emitted marker by log order)"
        case $event in mg) mg ;; valid) wd "$QUEUE_REF" true ;; esac
        if [ "$mode" = shard ]; then c_run=$RUN_BROWSER; else c_run=$RUN_FALLBACK; fi
        scen "run $c_run"
        report_tree "$source" "$mode" "$variant" "can construct the completed consumer from this branch's wait step"
        [ -n "$consumer" ] || continue
        c_cwd=$tree c_wait=$script_dir/ci-ok-replace.sh
        c_env+=(CI_OK_WORKFLOW="$tree/.github/workflows/ci.yaml")
        c_args=(classify "$case_dir/jobs.json" "$consumer")
        run_case
        expect_status 0
        local class=failure
        [ "$variant" != positive ] || class=outside
        expect "classes the consumer $class (got $(cat "$case_dir/stdout"))" \
          "$(is "$(cat "$case_dir/stdout")" "$consumer"$'\t'"$class")"
      done
    done
  done
}

# Common REST answers the real reporter uses; no verdict is supplied by the stand-in.
report_rest() {
  local jobs=$1
  jq -n --arg sha "$SHA_BASE" '{object:{sha:$sha}}' > "$case_dir/tip.json"
  scen "response GET /repos/cybermonklabs/legion/git/ref/heads/main $case_dir/tip.json"
  jq --arg sha "$SHA_HEAD" --arg run "$c_run" \
    '{total_count:length,check_runs:map({id:.id,name:.name,
       url:("http://api.github.localhost/repos/cybermonklabs/legion/check-runs/"+(.id|tostring)),
       details_url:("http://github.localhost/cybermonklabs/legion/actions/runs/"+$run+"/job/"+(.id|tostring))})}' \
    "$jobs" > "$case_dir/check-runs.json"
  scen "response GET /repos/cybermonklabs/legion/commits/$SHA_HEAD/check-runs $case_dir/check-runs.json"
  printf '{"id":1,"html_url":"http://github.localhost/check/1"}\n' > "$case_dir/posted.json"
  scen "response POST /repos/cybermonklabs/legion/check-runs $case_dir/posted.json status=201"
}

report_S37_reporter() {
  new_case "S37 (a) (capture the real upstream output)"
  report_cancel_setup shard mg
  run_case
  expect_marker "dispatch-browser / binaries"
  local source=$case_dir upstream consumer tree control
  upstream=$(outv upstream || true)
  for control in upstream genuine; do
    new_case "S37 ($control: real ci-ok-report.sh)"
    mg
    c_run=$RUN_BROWSER
    scen "run $c_run"
    report_tree "$source" shard positive "the consumer fixture uses the workflow's real wait step"
    [ -n "$consumer" ] || continue
    report_rest "$case_dir/jobs.json"
    # The reporter runs while its own job and report step are still in progress; classify's
    # completed-consumer fixture above instead describes the final record.
    jq --arg consumer "$consumer" --arg report "$REPORT_STEP" \
      'map(if .name == $consumer then .status = "in_progress" | .conclusion = null | .completed_at = null
        | .steps |= map(if .name == $report then .status = "in_progress" | .conclusion = null | .completed_at = null else . end)
        else . end)' "$case_dir/jobs.json" > "$case_dir/reporting-jobs.json"
    mv "$case_dir/reporting-jobs.json" "$case_dir/jobs.json"
    if [ "$control" = genuine ]; then
      # A genuine wait failure has no upstream marker, not merely an empty upstream input.
      printf '[{"annotation_level":"failure","message":"Process completed with exit code 1."}]\n' \
        > "$case_dir/consumer-annotations.json"
      printf '%s ##[error]Process completed with exit code 1.\n' "$(at_utc 22)" > "$case_dir/consumer-log"
      scen "set $ID_BIN -100000 conclusion=failure"
    else
      c_env+=(UPSTREAM="$upstream")
    fi
    c_cwd=$tree c_wait=$script_dir/ci-ok-report.sh c_args=()
    c_env+=(CI_OK_WORKFLOW="$tree/.github/workflows/ci.yaml")
    c_env+=(JOB=dispatch-browser JOB_STATUS=failure EVENT=merge_group BASE_REF=refs/heads/main
      BASE_SHA="$SHA_BASE" HEAD_SHA="$SHA_HEAD"
      RUNNER_NAME="$(jq -r --arg name "$consumer" '.[] | select(.name == $name) | .runner_name' "$case_dir/jobs.json")"
      CHANGES='{"result":"success","outputs":{"dispatch_browser":"true"}}')
    run_case
    expect_status 0
    if [ "$control" = upstream ]; then
      expect "posts no failing check on accepted upstream" "$(is "$(rq '[.[] | select(.method == "POST")] | length')" 0)"
      expect "reads the real producer evidence before suppressing the post" \
        "$(tf test "$(rq '[.[] | select(.route == "logs" and .job == '"$ID_BIN"')] | length')" -gt 0)"
    else
      expect "with no upstream posts exactly one failing ci-ok check" \
        "$(is "$(rq '[.[] | select(.method == "POST" and (.path | endswith("/check-runs")))] | map([.request_body.name,.request_body.conclusion])')" \
          '[["ci-ok","failure"]]')"
    fi
  done
}

report_S40() {
  local event variant class message stamp
  message='The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.'
  for event in mg valid; do
    for variant in shutdown genuine later-shutdown; do
      new_case "S40 ($event, $variant: real classifier reads the failed fill step's log segment)"
      if [ "$event" = mg ]; then mg; else wd "$QUEUE_REF" true; fi
      fallback_run tool-fallback
      scen "step ci -100000 '$FILL' started_at=5"
      scen "step ci 8 '$FILL' status=completed conclusion=failure completed_at=8"
      ends ci 18 failure
      # No report ran after the runner stopped inside the fill step. A pending report with unknown
      # times would not prove which step emitted the shutdown lines.
      scen "step ci 18 '$REPORT_STEP' status=completed conclusion=skipped started_at=null completed_at=null"
      if [ "$variant" = genuine ]; then
        jq -n '[{annotation_level:"failure",message:"Process completed with exit code 1."}]' > "$case_dir/annotations.json"
      else
        jq -n --arg message "$message" \
          '[{annotation_level:"failure",message:$message},{annotation_level:"failure",message:"Process completed with exit code 143."}]' \
          > "$case_dir/annotations.json"
      fi
      stamp=$("$real_date" -u -d "@$((ENTRY + 8))" +%Y-%m-%dT%H:%M:%S)
      {
        printf '%s ##[group]Run fill-tools\n' "$(at_utc 5)"
        if [ "$variant" = shutdown ]; then
          printf '%s.1000000Z ##[error]%s\n%s.2000000Z ##[error]Process completed with exit code 143.\n' "$stamp" "$message" "$stamp"
        else
          printf '%s.2000000Z ##[error]Process completed with exit code 1.\n' "$stamp"
        fi
        if [ "$variant" = later-shutdown ]; then
          printf '%s ##[group]Run cleanup\n' "$(at_utc 12)"
          printf '%s ##[error]%s\n%s ##[error]Process completed with exit code 143.\n' "$(at_utc 17)" "$message" "$(at_utc 17)"
          scen "step ci 18 '$REPORT_STEP' status=completed conclusion=cancelled started_at=12 completed_at=18"
        fi
      } > "$case_dir/log.txt"
      scen "annotations ci $case_dir/annotations.json" "log ci $case_dir/log.txt"
      real_classifier
      run_case
      class=failure
      [ "$variant" != shutdown ] || class=outside
      if [ "$class" = outside ]; then expect_marker "ci-images / ci-images"; else expect_failure "ci-images / ci-images" "$FILL"; fi
      expect_exit_by 48
      expect_classify_calls 1
      expect "does not classify while the producer still runs" \
        "$(tf jq -se 'all(.t >= '"$((ENTRY + 20))"')' "$case_dir/classify.log")"
      expect_jobs_file "$ID_CI"
      local read_log=true
      # A genuine exit-1 annotation supplies no candidate lost-runner form, so the classifier
      # rejects it from annotations alone. Shutdown candidates must also read the log.
      [ "$variant" != genuine ] || read_log=false
      expect "reads annotations, and reads a log exactly when they name a candidate lost-runner form" \
        "$(is "$(rq '[any(.route == "annotations"),any(.route == "logs")]')" "[true,$read_log]")"
    done
  done
}

report_S41() {
  new_case "S41 (b) (real classifier: staggered nested held-open rate_limit)"
  mg
  browser_run shard
  ready dashboard
  scen "job binaries $ID_BIN 'dispatch-browser / binaries' fixture=job-144773559520-cancelled-outside.json end=2089"
  scen "set binaries -100000 status=in_progress conclusion=null completed_at=null"
  ends binaries 2089 cancelled
  scen "annotations binaries annotations-144773559520.json" "log binaries log-144773559520.txt"
  scen "rule annotations cost=0.4 status=403 ratelimit" "rule rate_limit cost=hold"
  real_classifier
  c_bin=$work/bin-real
  c_env+=(WAIT_TEST_PIDS="$case_dir/pids")
  : > "$case_dir/pids"
  run_case
  expect_failure "dispatch-browser / binaries"
  expect_exit_by 2096
  expect "the staggered annotation read was made" \
    "$(tf jq -e '[.[] | select(.route == "annotations")] | length > 0 and all(.end - .t >= 0.399)' "$case_dir/reqs.json")"
  expect "the nested rate_limit request actually reached the held-open socket" \
    "$(is "$(rq '[.[] | select(.route == "rate_limit")] | length')" 1)"
  expect "the PID log covers annotations and rate_limit" \
    "$(is "$(tf grep -q '/annotations' "$case_dir/pids")$(tf grep -q 'rate_limit' "$case_dir/pids")" truetrue)"
  expect_request_cleanup
}

report_S37_verdict() {
  new_case "S37 (c) (real verdict: the branch's producer map makes both successful fallbacks owed)"
  mg
  fallback_run tool-fallback
  local tree=$case_dir/tree origin=$case_dir/cybermonklabs/legion.git head replacement=90000000001
  head=$(git -C "$repo_root" rev-parse HEAD)
  mkdir -p "$tree"
  cp -a "$repo_root/.github" "$tree/.github"
  # No synthetic production tree: only workflow_dispatch inputs absent before the selector
  # integration may be added, and a parsed before/after comparison holds every other field.
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 - "$tree" << 'PY'
import copy
import json
import pathlib
import subprocess
import yaml
from workflow_paths import UniqueKeyLoader
import sys
root = pathlib.Path(sys.argv[1])
path = root / ".github/workflows/ci.yaml"
before = yaml.load(path.read_text(), Loader=UniqueKeyLoader)
after = copy.deepcopy(before)
events = after.get("on", after.get(True))
dispatch = events.setdefault("workflow_dispatch", {})
inputs = dispatch.setdefault("inputs", {})
added = []
edits = []
for name, kind, default in (("replaces-run", "string", ""), ("job", "string", ""), ("attempt", "string", "1")):
    if name not in inputs:
        inputs[name] = {"type": kind, "default": default}
        added.append(name)
        edits.append(f'.on.workflow_dispatch.inputs.{json.dumps(name)} = {json.dumps(inputs[name])}')
if added:
    expression = " | ".join(edits)
    print("S37 (c): scratch router edit: yq -i " + expression)
    subprocess.run(["yq", "-i", expression, str(path)], check=True)
after = yaml.load(path.read_text(), Loader=UniqueKeyLoader)
roundtrip = copy.deepcopy(after)
events = roundtrip.get("on", roundtrip.get(True))
for name in added:
    del events["workflow_dispatch"]["inputs"][name]
assert roundtrip == before, "the scratch edit changed more than the absent input declarations"
PY
  # Real git, no network: retain this checkout's objects and give the scratch origin its queue ref.
  mkdir -p "${origin%/*}"
  git clone -q --bare --shared "$repo_root" "$origin"
  git --git-dir="$origin" update-ref "$QUEUE_REF" "$head"
  git init -q "$tree"
  git -C "$tree" remote add origin "$origin"
  scen "set changes -100000 status=completed conclusion=success started_at=-60 completed_at=-40"
  scen "job ci $ID_CI 'ci-images / ci-images' fixture=job-143030674554-lost-runner.json end=-20"
  scen "step ci -100000 '$FILL' status=completed conclusion=success started_at=-35 completed_at=-30"
  scen "annotations ci annotations-143030674554.json" "log ci log-143030674554.txt"
  scen "set tf -100000 status=completed conclusion=success started_at=-19 completed_at=-10"
  scen "set tfa -100000 status=completed conclusion=success started_at=-19 completed_at=-10"
  python3 - "$case_dir" "$SHA_BASE" << 'PY'
import json
import pathlib
import sys
import zipfile
case = pathlib.Path(sys.argv[1])
with zipfile.ZipFile(case / "changes-outputs.zip", "w") as archive:
    archive.writestr("changes-outputs.json", json.dumps({"ci_images": "true", "tool_fallback": "true", "base": sys.argv[2]}))
PY
  scen "artifact 15739000999 changes-outputs -45 zip=$case_dir/changes-outputs.zip"
  jq -n --argjson id "$replacement" \
    '{workflow_run_id:$id,run_url:("http://api.github.localhost/repos/cybermonklabs/legion/actions/runs/"+($id|tostring)),
      html_url:("http://github.localhost/cybermonklabs/legion/actions/runs/"+($id|tostring))}' > "$case_dir/dispatch.json"
  jq -n --argjson id "$replacement" --arg sha "$head" --arg ref "${QUEUE_REF#refs/heads/}" \
    '{id:$id,status:"in_progress",conclusion:null,run_attempt:1,event:"workflow_dispatch",
      head_sha:$sha,head_branch:$ref,actor:{login:"github-actions[bot]"},
      path:".github/workflows/ci.yaml",created_at:"2026-12-05T10:00:00Z"}' > "$case_dir/replacement.json"
  jq '.status="completed" | .conclusion="success"' "$case_dir/replacement.json" > "$case_dir/completed.json"
  jq -n --argjson run "$replacement" \
    '{total_count:4,jobs:([["changes",144684063005],["ci-images / ci-images",144511170803],
      ["tool-fallback / tool-fallback",144691453475],["tool-fallback-arm / tool-fallback-arm",144691452523]]
      | map({name:.[0],id:.[1],run_id:$run,run_attempt:1,status:"completed",conclusion:"success",
        started_at:"2026-12-05T10:00:00Z",completed_at:"2026-12-05T10:00:01Z",steps:[]}))}' \
    > "$case_dir/replacement-jobs.json"
  scen "response POST /repos/cybermonklabs/legion/actions/workflows/ci.yaml/dispatches $case_dir/dispatch.json"
  scen "response GET /repos/cybermonklabs/legion/actions/runs/$replacement $case_dir/replacement.json"
  scen "response GET /repos/cybermonklabs/legion/actions/runs/$replacement/attempts/1 $case_dir/replacement.json"
  scen "response GET /repos/cybermonklabs/legion/actions/runs/$replacement/attempts/1/jobs $case_dir/replacement-jobs.json"
  # Variables expand in the generated driver.
  # shellcheck disable=SC2016
  selftest_script '
gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?filter=latest&per_page=30" --jq ".jobs[]" | jq -s . > "$WAIT_TEST_CASE/jobs.json"
for call in 1 2 3; do
  status=0
  "$REAL_CLASSIFIER" verdict "$WAIT_TEST_CASE/jobs.json" > "$WAIT_TEST_CASE/verdict-$call.out" 2> "$WAIT_TEST_CASE/verdict-$call.err" || status=$?
  echo "$status" > "$WAIT_TEST_CASE/verdict-$call.status"
  jq -s "[.[] | select(.event == \"start\" and .method == \"POST\")] | length" "$WAIT_TEST_CASE/requests" > "$WAIT_TEST_CASE/posts-$call"
  if [ "$call" = 1 ]; then export MERGE_GROUP_WORK_UPLOAD=success; fi
  if [ "$call" = 2 ]; then cp "$WAIT_TEST_CASE/completed.json" "$WAIT_TEST_CASE/replacement.json"; fi
done'
  c_cwd=$tree c_args=()
  c_env+=(CI_OK_REPLACE_STATE="$case_dir/replace-state" MERGE_GROUP_WORK_UPLOAD=
    CI_OK_WORKFLOW="$tree/.github/workflows/ci.yaml" GITHUB_SERVER_URL="file://$case_dir"
    REAL_CLASSIFIER="$script_dir/ci-ok-replace.sh" BASE_SHA="$SHA_BASE" HEAD_SHA="$head" HEAD_REF="$QUEUE_REF")
  run_case
  expect_status 0
  local call kind expected actual
  for call in 1 2 3; do
    expect "verdict process $call succeeds ($(cat "$case_dir/verdict-$call.err"))" \
      "$(is "$(cat "$case_dir/verdict-$call.status")" 0)"
    case $call in 1) kind=upload ;; 2) kind=replacing ;; 3) kind=replaced ;; esac
    actual=$(awk -F '\t' -v k="$kind" '$2 == k { print $1 }' "$case_dir/verdict-$call.out" | sort)
    expected=$(printf '%s\n' "ci-images / ci-images" "tool-fallback / tool-fallback" "tool-fallback-arm / tool-fallback-arm" | sort)
    expect "call $call prints $kind lines for exactly the three owed jobs (got $(cat "$case_dir/verdict-$call.out"))" \
      "$(is "$actual" "$expected")"
  done
  expect "no dispatch before upload, one on the next call, none on the completed read" \
    "$(is "$(tr '\n' ' ' < "$case_dir/posts-1")$(tr '\n' ' ' < "$case_dir/posts-2")$(tr '\n' ' ' < "$case_dir/posts-3")" '0 1 1 ')"
  expect "call 2 dispatches ci-images once, with the recorded group and attempt 1" \
    "$(is "$(rq '[.[] | select(.method == "POST")] | map([.request_body.inputs.job,.request_body.inputs["replaces-run"],(.request_body.inputs.attempt|tostring),.request_body.return_run_details])')" \
      "[[\"ci-images\",\"$c_run\",\"1\",true]]")"
  expect "all three final lines are replaced success from the same replacement run" \
    "$(is "$(awk -F '\t' -v id="$replacement" '$2 == "replaced" && $3 == "success" && $4 == id { n++ } END { print n+0 }' "$case_dir/verdict-3.out")" 3)"
}

run_report_group() {
  echo "group report"
  report_row 'S10 (b)' report_S10
  report_row 'S11 (b)' report_S11
  report_row S31 report_S31
  report_row 'S37 (a)-(b)' report_S37_reporter "$script_dir/ci-ok-report.sh"
  report_row 'S37 (c)' report_S37_verdict "$repo_root/.github/wait-in-place-producers.yaml"
  report_row 'S40 real classifier' report_S40
  report_row 'S41 (b)' report_S41
}

# W1-W4 use this harness's clock, HTTP rig and real-classifier observer.
# shellcheck source=.github/scripts/wait-in-place-replacement-cases.sh
source "$script_dir/wait-in-place-replacement-cases.sh"

if [ "${1:-}" = --s47-case ]; then
  shift
  s47_case "$@"
  exit 0
fi
make_commands
group=${1:-all}
case $group in
  selftest) selftest ;;
  script) run_script_group ;;
  s47)
    shift
    run_s47_group "$@"
    ;;
  workflows)
    shift
    run_workflows_group "$@"
    ;;
  report) run_report_group ;;
  replacement-callers) run_replacement_callers ;;
  all)
    # Subshells keep a failed command under errexit from aborting the later groups.
    local_status=0
    "$0" script || local_status=1
    "$0" s47 || local_status=1
    "$0" workflows || local_status=1
    "$0" report || local_status=1
    exit "$local_status"
    ;;
  *)
    echo "usage: wait-in-place.test.sh [script | s47 [<first p> <last p>] | workflows [<job id>...] | report | all | selftest]" >&2
    exit 2
    ;;
esac
summary "wait-in-place.sh, group $group"
