#!/usr/bin/env bash
# Wait on the browser builds from the consumer's own runner, without a job-level needs edge.
#
# wait-in-place.sh --caller <job> --producer binaries --artifact <job>-binaries \
#   --producer dashboard --artifact <job>-dashboard [--tools "gh yq"]
#
# Reuses the browser wait's conditional-request schedule: discover jobs within 29 s, prime each
# running producer's ETag, then poll on a 10 s grid with a 5 s request cap. A failed or cancelled
# producer fails by name, including cancellation from outside the run. There is no replacement
# classifier or upstream-cancellation state.
#
# A successful producer must have exactly one unexpired artifact of its name created_at >= its
# started_at. Carried successful producers retain their earlier start; a rerun's new start rejects
# stale artifacts. Poll artifact visibility until 58 s after max(entry, latest producer end), and
# end any lookup still in flight at that deadline.
# Every consumer needs both builds, so a skipped producer fails rather than returning no output.
# Ready writes <producer>_artifact_id to GITHUB_OUTPUT; every download uses that exact id.
#
# STEP_TIMEOUT_MINUTES bounds the wait. Its last poll starts 10 s before the limit, leaving
# 5 s for the request and time to reap all request process groups. WAIT_CHECK_RUN_ID identifies
# this consumer's outer prefix (for example approval /). --tools checks mounted gh/yq before
# any request. The deterministic harness supplies date, sleep and timeout on PATH.
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# esc <text>: the text as an ::error:: line's message carries it (GitHub's escapes), in esc_out.
esc() {
  local text=${1//%/%25}
  text=${text//$'\r'/%0D}
  esc_out=${text//$'\n'/%0A}
}

# refuse <message>: fails the step with one ::error:: line.
refuse() {
  esc "$1"
  printf '::error::%s\n' "$esc_out"
  exit 1
}

usage='usage: wait-in-place.sh --caller <job> --producer <id> --artifact <name> [--producer <id> --artifact <name>] [--tools "<tool>..."]'
caller='' tools=gh
keys=() artifacts=()
while [ "$#" -gt 0 ]; do
  case $1 in
    --caller | --producer | --artifact | --tools)
      [ "$#" -ge 2 ] || refuse "wait-in-place.sh: $1 needs a value; $usage"
      case $1 in
        --caller) caller=$2 ;;
        --producer) keys+=("$2") ;;
        --artifact) artifacts+=("$2") ;;
        --tools) tools=$2 ;;
      esac
      shift 2
      ;;
    *) refuse "wait-in-place.sh: unknown argument '$1'; $usage" ;;
  esac
done

[ -n "$caller" ] && [ "${#keys[@]}" -gt 0 ] || refuse "wait-in-place.sh: $usage"
[ "${#keys[@]}" -eq "${#artifacts[@]}" ] || refuse "wait-in-place.sh: each --producer needs its --artifact; $usage"
for var in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_OUTPUT STEP_TIMEOUT_MINUTES; do
  [ -n "${!var:-}" ] || refuse "wait-in-place.sh needs $var, which is not set"
done
[[ $STEP_TIMEOUT_MINUTES =~ ^[1-9][0-9]*$ ]] || refuse "wait-in-place.sh: STEP_TIMEOUT_MINUTES is '$STEP_TIMEOUT_MINUTES', not a number of minutes"

# Each tool's version, before the first request; a tool that does not run fails the step by name.
read -ra tool_list <<< "$tools"
broken=()
for tool in "${tool_list[@]}"; do
  status=0
  "$tool" --version || status=$?
  [ "$status" -eq 0 ] || broken+=("$tool")
done
if [ "${#broken[@]}" -gt 0 ]; then
  for tool in "${broken[@]}"; do
    esc "$tool does not run in this job: '$tool --version' failed, so the wait makes no request (a tool the container mounts from a runner path that does not exist is an empty directory)"
    printf '::error::%s\n' "$esc_out"
  done
  exit 1
fi


now_ms() { date +%s%3N; }
# rel <ms>: a time as seconds from entry, for the log.
rel() {
  local d=$(($1 - entry)) sign=''
  if ((d < 0)); then sign=- d=$((-d)); fi
  if ((d % 1000 == 0)); then
    rel_out=$sign$((d / 1000))
  else
    printf -v rel_out '%s%d.%03d' "$sign" $((d / 1000)) $((d % 1000))
    rel_out=${rel_out%0}
    rel_out=${rel_out%0}
  fi
}
# secs <ms>: the time in seconds, to the millisecond, in secs_out.
secs() { printf -v secs_out '%d.%03d' $(($1 / 1000)) $(($1 % 1000)); }
say() { printf 'wait-in-place: %s\n' "$1"; }

entry=$(now_ms)
now=$entry
grid=10000
limit=$((entry + STEP_TIMEOUT_MINUTES * 60000 - 10000)) # L
bound=$((limit + 5000))                                 # W
first_deadline=$((entry + 29000))
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/wait-in-place.XXXXXX") || refuse "wait-in-place.sh: could not make its scratch directory"

# ---------------------------------------------------------------------------------------------
# The producers, by index. States: unknown, unlisted, priming, running, lookup, ready, failed.
p_key=() p_art=() p_enc=() p_name=() p_state=() p_id=() p_S=() p_last_ok=() p_refusal=()
p_next=() p_read=() p_end=() p_started=() p_art_id=()
p_lk_anchor=() p_lk_due=() p_lk_last=() p_lk_n=() p_lk_note=()
n_prod=${#keys[@]}
for ((i = 0; i < n_prod; i++)); do
  p_key[i]=${keys[i]}
  p_art[i]=${artifacts[i]}
  p_enc[i]=$(jq -rn --arg s "${artifacts[i]}" '$s | @uri')
  p_name[i]="$caller / ${keys[i]}"
  p_state[i]=unknown p_id[i]='' p_S[i]='' p_last_ok[i]='' p_refusal[i]='' p_next[i]='' p_read[i]=''
  p_end[i]='' p_started[i]='' p_art_id[i]=''
  p_lk_anchor[i]='' p_lk_due[i]='' p_lk_last[i]='' p_lk_n[i]=0 p_lk_note[i]=''
done

# The calls in flight, by the pid that leads each one's process group.
declare -A rq_kind=() rq_prod=() rq_start=() rq_seq=() rq_cap=() rq_disc=() rq_page=()
seq=0 last_pid=''
# The discoveries (list reads of the run's jobs), by number; d_pstart and d_out by "<d>.<page>".
declare -A d_first=() d_start=() d_R=() d_total=() d_done=() d_dead=() d_pstart=() d_out=()
disc=0 first_done='' first_retry='' rd_covered=''
tick_next=$((entry + grid))
timer_pid='' timer_at=''
quiet=1
failures=()
all_ended='' T0='' a_last='' a_end=''

# ---------------------------------------------------------------------------------------------
# Calls and their process groups.

# spawn <kind> <cap ms> <command>...: one bounded request in its own process group.
spawn() {
  local kind=$1 cap=$2
  shift 2
  seq=$((seq + 1))
  secs "$cap"
  timeout --kill-after=1 "$secs_out" "$@" > "$work/$seq.out" 2> "$work/$seq.err" &
  last_pid=$!
  rq_kind[$last_pid]=$kind rq_start[$last_pid]=$now rq_seq[$last_pid]=$seq rq_cap[$last_pid]=$cap
}

# live_members <pgid>...: succeeds while a process of one of these groups is alive and no zombie.
live_members() {
  local f line rest state pgrp g
  for f in /proc/[0-9]*/stat; do
    { read -r line < "$f"; } 2> /dev/null || continue
    rest=${line##*) }
    state=${rest%% *}
    rest=${rest#* }
    rest=${rest#* }
    pgrp=${rest%% *}
    case $state in Z | X) continue ;; esac
    for g; do
      [ "$pgrp" != "$g" ] || return 0
    done
  done
  return 1
}

# clear_groups <pgid>...: sends KILL to each group until no live process is left in any, within
# the second the wait keeps for it (counted on the clock, and by turns where the clock stands). A
# group that kill -0 finds empty (a zombie counts as a member) needs neither the clock nor a scan
# of /proc: once a call's leader is reaped, its group is most often empty.
clear_groups() {
  local turns=0 started g held=()
  for g; do
    if kill -0 -- "-$g" 2> /dev/null; then held+=("$g"); fi
  done
  [ "${#held[@]}" -gt 0 ] || return 0
  set -- "${held[@]}"
  started=$(now_ms)
  while live_members "$@"; do
    for g; do
      kill -KILL -- "-$g" 2> /dev/null
    done
    turns=$((turns + 1))
    ((turns < 2000)) || break
    if ((turns % 50 == 0)) && (($(now_ms) - started >= 1000)); then
      break
    fi
  done
}

forget() { # forget <pid>: the call is no longer in flight
  unset "rq_kind[$1]" "rq_prod[$1]" "rq_start[$1]" "rq_seq[$1]" "rq_cap[$1]" "rq_disc[$1]" "rq_page[$1]"
}

# end_calls <pid>...: ends these calls: KILL to each group, its leader reaped, then no process
# left in any of the groups.
end_calls() {
  local pid
  [ "$#" -gt 0 ] || return 0
  for pid; do
    kill -KILL -- "-$pid" "$pid" 2> /dev/null
  done
  for pid; do
    wait "$pid" 2> /dev/null
    forget "$pid"
  done
  clear_groups "$@"
}

stop_timer() {
  [ -n "$timer_pid" ] || return 0
  kill -KILL "$timer_pid" 2> /dev/null
  wait "$timer_pid" 2> /dev/null
  timer_pid='' timer_at=''
}

# cleanup_all: every call ended and the timer stopped, before the wait returns.
cleanup_all() {
  local pids=() pid
  stop_timer
  for pid in "${!rq_kind[@]}"; do
    pids+=("$pid")
  done
  # A call whose pid a signal kept from the tables is still one of this shell's jobs.
  while read -r pid; do
    [ -n "$pid" ] && [ -z "${rq_kind[$pid]:-}" ] && pids+=("$pid")
  done < <(jobs -p)
  end_calls "${pids[@]}"
}

finish_fail() {
  local message
  cleanup_all
  for message in "${failures[@]}"; do
    esc "$message"
    printf '::error::%s\n' "$esc_out"
  done
  exit 1
}


finish_ok() {
  local i ids=''
  cleanup_all
  for ((i = 0; i < n_prod; i++)); do
    ids+="${p_key[i]}_artifact_id=${p_art_id[i]}"$'\n'
  done
  # One write, so the ::error:: below reaches the log rather than the file that refused it.
  printf '%s' "$ids" >> "$GITHUB_OUTPUT" ||
    refuse "wait-in-place.sh: could not write artifact ids to $GITHUB_OUTPUT"
  rel "$now"
  say "every producer is ready at +$rel_out s"
  exit 0
}

on_signal() { # on_signal <name> <number>
  local names
  trap '' TERM INT HUP
  now=$(now_ms) || now=$entry
  cleanup_all
  rel "$now"
  printf -v names '%s, ' "${p_name[@]}"
  esc "the wait for ${names%, } was stopped by SIG$1 at +$rel_out s, before it decided"
  printf '::error::%s\n' "$esc_out"
  exit $((128 + $2))
}
trap 'on_signal TERM 15' TERM
trap 'on_signal INT 2' INT
trap 'on_signal HUP 1' HUP
trap 'rm -rf "$work"' EXIT

# ---------------------------------------------------------------------------------------------
# Decisions about producers.

fail_prod() { # fail_prod <i> <message>
  case ${p_state[$1]} in failed | ready) return 0 ;; esac
  p_state[$1]=failed
  failures+=("$2")
}

# grid_after <ms>: the first grid time after it.
grid_after() {
  grid_out=$((entry + ($1 - entry) / grid * grid + grid))
  if (($1 < entry)); then grid_out=$entry; fi
}

# Status, conclusion, completion epoch in milliseconds, and producer start timestamp.
# shellcheck disable=SC2016 # jq's variables
record_jq='
  def word: if . == null or . == "" then "-" else tostring end;
  def ms: if . == null or . == "" then "-" else (sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601 * 1000 | floor | tostring) end;
  [(.status | word), (.conclusion | word), (.completed_at | ms), (.started_at | word)] | @tsv'

all_done() { # succeeds when no producer is still to be seen ending
  local i
  for ((i = 0; i < n_prod; i++)); do
    case ${p_state[i]} in unknown | unlisted | priming | running) return 1 ;; esac
  done
}

# ended: once every producer has ended, the artifact lookups' window counts from the last end.
ended() {
  local i e
  [ -z "$all_ended" ] || return 0
  all_done || return 0
  all_ended=1 T0=$entry
  for ((i = 0; i < n_prod; i++)); do
    e=${p_end[i]}
    [ -z "$e" ] || ((e <= T0)) || T0=$e
  done
  a_last=$((T0 + 55000))
  ((a_last <= bound - 2000)) || a_last=$((bound - 2000))
  a_end=$((T0 + 58000))
  ((a_end <= bound)) || a_end=$bound
  for ((i = 0; i < n_prod; i++)); do
    [ "${p_state[i]}" = lookup ] || continue
    if [ -z "${p_lk_last[i]}" ]; then p_lk_due[i]=$now; else next_lookup "$i" "${p_lk_last[i]}"; fi
  done
}

# next_lookup <i> <after ms>: the next lookup of producer i after that time, or none, in p_lk_due.
next_lookup() {
  local i=$1 after=$2 anchor due=''
  anchor=${p_lk_anchor[i]}
  [ -z "$all_ended" ] || anchor=$T0
  if ((after < anchor)); then
    due=$anchor
  else
    due=$((anchor + (after - anchor) / 10000 * 10000 + 10000))
  fi
  if [ -n "$all_ended" ]; then
    ((due <= T0 + 50000)) || due=''
    if ((a_last > after)) && { [ -z "$due" ] || ((a_last < due)); }; then due=$a_last; fi
    [ -z "$due" ] || ((due < a_end)) || due=''
  else
    ((due < bound)) || due=''
  fi
  p_lk_due[i]=$due
}

# Every non-success producer conclusion fails closed.
ended_other() {
  local i=$1 when=''
  [ -z "${p_end[i]}" ] || when=" at $(date -u -d "@$((p_end[i] / 1000))" +%Y-%m-%dT%H:%M:%SZ)"
  fail_prod "$i" "${p_name[i]} ended $2$when; its required output is unavailable"
}

# judge <i> <record file>: what the record of producer i says.
judge() {
  local i=$1 line status conclusion cms started
  if ! line=$(jq -r "$record_jq" "$2" 2> /dev/null) || [ -z "$line" ]; then
    fail_prod "$i" "${p_name[i]}: its record could not be read ($(head -c 200 "$2" | tr '\n' ' '))"
    return 0
  fi
  IFS=$'\t' read -r status conclusion cms started <<< "$line"
  [ "$cms" = - ] || p_end[i]=$cms
  [ "$status" = completed ] || return 0
  case $conclusion in
    skipped)
      fail_prod "$i" "${p_name[i]} was skipped, but this consumer needs its artifact ${p_art[i]}"
      ;;
    success)
      if [ "$started" = - ]; then
        fail_prod "$i" "${p_name[i]} succeeded without started_at, so artifact provenance is unknown"
        return 0
      fi
      p_state[i]=lookup p_started[i]=$started p_lk_due[i]=$now
      p_lk_anchor[i]=$entry
      [ -z "${p_end[i]}" ] || ((p_end[i] <= entry)) || p_lk_anchor[i]=${p_end[i]}
      rel "$now"
      say "${p_name[i]} succeeded (started_at $started); looking its artifact ${p_art[i]} up at +$rel_out s"
      ;;
    *) ended_other "$i" "$conclusion" ;;
  esac
}

# ---------------------------------------------------------------------------------------------
# The calls.

# get <kind> <cap ms> <route>: one GET of the REST route as a call, by gh-read.sh's
# gh_read_conditional: a single curl request that follows no redirect, sends If-None-Match where
# a 200 of the route left an ETag (GitHub spends no rate-limit budget on its 304), and prints the
# route's body. gh_read_conditional is a shell function, so a child shell runs it. The call's cap
# alone bounds it: gh_read_conditional reads no GH_READ_DEADLINE.
get() {
  # shellcheck disable=SC2016 # the child shell's arguments
  spawn "$1" "$2" bash -c '. "$1" && gh_read_conditional "$2" "$3"' _ \
    "$script_dir/gh-read.sh" "$work/etag" "$3"
}

start_page() { # start_page <discovery> <page>
  local d=$1 k=$2 lim cap
  lim=${d_R[$d]}
  ((lim <= bound)) || lim=$bound
  cap=$((lim - now))
  if ((cap <= 0)); then
    discovery_cut "$d"
    return 0
  fi
  get page "$cap" "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?filter=latest&per_page=30&page=$k"
  rq_disc[$last_pid]=$d rq_page[$last_pid]=$k
  d_pstart["$d.$k"]=$now d_out["$d.$k"]=$work/$seq.out
}

start_discovery() { # start_discovery <first|re> <deadline ms>
  disc=$((disc + 1))
  d_first[$disc]='' d_start[$disc]=$now d_R[$disc]=$2 d_total[$disc]=0 d_done[$disc]=0 d_dead[$disc]=''
  [ "$1" != first ] || d_first[$disc]=1
  start_page "$disc" 1
}

discovery_calls() { # discovery_calls <d>: the pids of its pages still out, in calls_out
  local pid
  calls_out=()
  for pid in "${!rq_disc[@]}"; do
    [ "${rq_disc[$pid]}" != "$1" ] || calls_out+=("$pid")
  done
}

# discovery_cut <d>: a page of the discovery reached its deadline unanswered.
discovery_cut() {
  local d=$1 i started
  d_dead[$d]=1
  discovery_calls "$d"
  end_calls "${calls_out[@]}"
  rel "${d_start[$d]}"
  started=$rel_out
  rel "$now"
  if [ -n "${d_first[$d]}" ]; then
    for ((i = 0; i < n_prod; i++)); do
      fail_prod "$i" "${p_name[i]} could not be read: the run's jobs list, read from +$started s, did not answer by +$rel_out s, so no producer's state is known within 30 s of the wait's start"
    done
    return 0
  fi
  for ((i = 0; i < n_prod; i++)); do
    [ "${p_state[i]}" = unlisted ] || continue
    if ((d_R[$d] <= bound)); then
      fail_prod "$i" "${p_name[i]} is not listed in this run's jobs, and the re-discovery started at +$started s did not answer by +$rel_out s, so the wait cannot see its end within 30 s of it"
    else
      fail_prod "$i" "${p_name[i]} is not listed in this run's jobs by the end of the wait, +$rel_out s"
    fi
  done
}

start_priming() { # start_priming <i>
  local i=$1 lim cap
  rel "${p_S[i]}"
  if ((now > limit)); then
    fail_prod "$i" "${p_name[i]} was first listed running by the jobs list read at +$rel_out s, after the wait limit"
    return 0
  fi
  lim=$((p_S[i] + 29000))
  ((lim <= bound)) || lim=$bound
  cap=$((lim - now))
  ((cap <= 5000)) || cap=5000
  if ((cap <= 0)); then
    fail_prod "$i" "${p_name[i]} was listed running by the jobs list read at +$rel_out s, and no read of it can answer within 29 s of that read, so the wait cannot see its end within 30 s of it"
    return 0
  fi
  p_state[i]=priming
  read_job "$i" prime "$cap"
}

read_job() { # read_job <i> <prime|poll> <cap ms>
  get "$2" "$3" "repos/$GITHUB_REPOSITORY/actions/jobs/${p_id[$1]}"
  rq_prod[$last_pid]=$1
  p_read[$1]=$last_pid
}

start_poll() {
  local i=$1 cap=$((bound - now))
  ((cap <= 5000)) || cap=5000
  ((cap > 0)) || return 0
  read_job "$i" poll "$cap"
}

start_lookup() {
  local i=$1 lim=$bound cap
  [ -z "$all_ended" ] || lim=$a_end
  cap=$((lim - now))
  p_lk_last[i]=$now
  next_lookup "$i" "$now"
  ((cap > 0)) || return 0
  get lookup "$cap" "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/artifacts?name=${p_enc[i]}&per_page=100"
  rq_prod[$last_pid]=$i
  p_lk_n[i]=$((p_lk_n[i] + 1))
}


# ---------------------------------------------------------------------------------------------
# The answers.

# refusal <seq> <status> <cap ms>: what a call that failed did, in refusal_out.
refusal() {
  local line=''
  if [ "$2" -eq 124 ] || [ "$2" -eq 137 ]; then
    secs "$3"
    refusal_out="no answer within its $secs_out s bound"
    return 0
  fi
  [ ! -s "$work/$1.err" ] || line=$(grep -v '^[[:space:]]*$' "$work/$1.err" | tail -n 1 | head -c 400)
  refusal_out="exit $2${line:+: $line}"
}


on_read() { # on_read <i> <prime|poll> <seq> <status> <start> <cap>
  local i=$1 kind=$2 n=$3 st=$4 start=$5 cap=$6 first
  p_read[i]=''
  case ${p_state[i]} in priming | running) ;; *) return 0 ;; esac
  if [ "$st" -eq 0 ] && jq -e 'type == "object" and (.id | type) == "number"' "$work/$n.out" > /dev/null 2>&1; then
    [ -n "${p_last_ok[i]}" ] && ((p_last_ok[i] >= start)) || p_last_ok[i]=$start
    p_refusal[i]=''
    cp -f "$work/$n.out" "$work/rec.$i.json"
    p_state[i]=running
    judge "$i" "$work/rec.$i.json"
  else
    [ "$st" -ne 0 ] || st=1
    refusal "$n" "$st" "$cap"
    rel "$start"
    p_refusal[i]="the read started at +$rel_out s got $refusal_out"
    p_state[i]=running
    if [ "$kind" = prime ] && ((now >= p_S[i] + 29000)); then
      rel "${p_S[i]}"
      fail_prod "$i" "${p_name[i]} was listed running by the jobs list read at +$rel_out s, and no read of it answered within 29 s of that read (${p_refusal[i]}), so the wait cannot see its end within 30 s of it"
    fi
  fi
  [ "${p_state[i]}" = running ] || return 0
  grid_after "$start"
  first=$grid_out
  if [ "$kind" = prime ] && ((now > first)); then
    first=$now
  fi
  p_next[i]=$first
}

on_lookup() { # on_lookup <i> <seq> <status> <start> <cap>
  local i=$1 n=$2 st=$3 start=$4 cap=$5 line count ids created pid others=()
  p_lk_n[i]=$((p_lk_n[i] - 1))
  [ "${p_state[i]}" = lookup ] || return 0
  rel "$start"
  if [ "$st" -ne 0 ]; then
    refusal "$n" "$st" "$cap"
    p_lk_note[i]="the lookup started at +$rel_out s got $refusal_out"
    return 0
  fi
  # shellcheck disable=SC2016 # jq's variables
  if ! line=$(jq -r --arg name "${p_art[i]}" --arg since "${p_started[i]}" '
      [.artifacts[] | select(.name == $name)] as $all
      | [$all[] | select(.expired == false and .created_at >= $since)] as $ok
      | [($ok | length | tostring), ($ok | map(.id | tostring) | join(" ") | if . == "" then "-" else . end),
         (if ($ok | length) == 1 then $ok[0].created_at else "-" end)]
      | @tsv' "$work/$n.out" 2> /dev/null) || [ -z "$line" ]; then
    p_lk_note[i]="the lookup started at +$rel_out s answered no artifact list"
    return 0
  fi
  IFS=$'\t' read -r count ids created <<< "$line"
  if [ "$count" -eq 0 ]; then
    p_lk_note[i]="the lookup started at +$rel_out s listed none"
    return 0
  fi
  if [ "$count" -gt 1 ]; then
    fail_prod "$i" "${p_name[i]} succeeded, and $count artifacts ${p_art[i]} that have not expired were created after its start (${p_started[i]}): ids $ids; the wait takes none of them"
    return 0
  fi
  p_art_id[i]=$ids
  p_state[i]=ready
  echo "selected artifact ${p_art[i]} id=$ids created_at=$created for producer ${p_name[i]} started_at=${p_started[i]}"
  for pid in "${!rq_prod[@]}"; do
    [ "${rq_kind[$pid]}" = lookup ] && [ "${rq_prod[$pid]}" = "$i" ] && others+=("$pid")
  done
  end_calls "${others[@]}"
  p_lk_n[i]=0
}


# outer_prefix <index file>: the prefix of this run's job names before this job's caller, in
# outer_out (`approval / ` where another workflow calls ci.yaml).
outer_prefix() {
  local name='' tails i prefixes=()
  outer_out=''
  if [[ ${WAIT_CHECK_RUN_ID:-} =~ ^[0-9]+$ ]]; then
    name=$(jq -r --argjson id "$WAIT_CHECK_RUN_ID" 'map(select(.id == $id)) | first | .name // ""' "$1")
  fi
  if [ -n "$name" ]; then
    # shellcheck disable=SC2016 # jq's variables
    outer_out=$(jq -rn --arg n "$name" '$n | split(" / ") | .[:-2] | map(. + " / ") | join("")')
    return 0
  fi
  # This job is not listed by its id: the one prefix its producers' names share.
  # shellcheck disable=SC2016 # jq's variables
  tails=$(jq -nc --arg c "$caller" '$ARGS.positional | map($c + " / " + .)' --args "${keys[@]}")
  # shellcheck disable=SC2016 # jq's variables
  mapfile -t prefixes < <(jq -r --argjson tails "$tails" '
    [.[].name as $n | $tails[] as $t | select($n | endswith($t)) | $n[: ($n | length) - ($t | length)]
     | select(. == "" or endswith(" / "))] | unique[]' "$1")
  if [ "${#prefixes[@]}" -gt 1 ]; then
    for ((i = 0; i < n_prod; i++)); do
      fail_prod "$i" "${p_name[i]}: this job (WAIT_CHECK_RUN_ID '${WAIT_CHECK_RUN_ID:-}') is not in the run's jobs list, and its producers are listed under several callers (${prefixes[*]}), so the wait cannot tell which are this job's"
    done
    return 0
  fi
  outer_out=${prefixes[0]:-}
}

# on_discovery <d>: every page of a discovery answered.
on_discovery() {
  local d=$1
  local k list=$work/list.$d.json index=$work/index.$d.json files=() i names line count page id R
  for ((k = 1; k <= d_total[$d]; k++)); do
    files+=("${d_out[$d.$k]}")
  done
  # The jobs, every one whole, in page order and each id once; and beside them, each job's page.
  # shellcheck disable=SC2016 # jq's variables
  if ! jq -cs 'reduce (.[].jobs[]) as $j ({seen: {}, jobs: []};
        if .seen[$j.id | tostring] then . else .seen[$j.id | tostring] = true | .jobs += [$j] end) | .jobs' \
    "${files[@]}" > "$list" 2> /dev/null ||
    ! jq -cs '[to_entries[] | (.key + 1) as $page | .value.jobs[] | {id, name, page: $page}] | unique_by(.id)' \
      "${files[@]}" > "$index" 2> /dev/null; then
    rel "${d_start[$d]}"
    say "the run's jobs list read from +$rel_out s could not be read as JSON"
    [ -z "${d_first[$d]}" ] || first_retry=1
    return 0
  fi
  if [ -n "${d_first[$d]}" ]; then
    first_done=1 first_retry=''
    outer_prefix "$index"
    [ "${#failures[@]}" -eq 0 ] || return 0
    for ((i = 0; i < n_prod; i++)); do
      p_name[i]="$outer_out${p_name[i]}"
    done
  fi
  for ((i = 0; i < n_prod; i++)); do
    case ${p_state[i]} in unknown | unlisted) ;; *) continue ;; esac
    # shellcheck disable=SC2016 # jq's variables
    names=$(jq -nc --arg a "${p_name[i]}" '[$a]')
    # shellcheck disable=SC2016 # jq's variables
    line=$(jq -r --argjson names "$names" '[.[] | select(.name as $n | $names | index($n))]
      | [length, (first.id // "-"), (first.page // "-")] | map(tostring) | @tsv' "$index") || line=$'0\t-\t-'
    IFS=$'\t' read -r count id page <<< "$line"
    if [ "$count" -eq 0 ]; then
      p_state[i]=unlisted
      continue
    fi
    if [ "$count" -gt 1 ]; then
      fail_prod "$i" "${p_name[i]}: $count jobs of this run hold its name, so the wait cannot tell which is its producer"
      continue
    fi
    p_id[i]=$id p_S[i]=${d_pstart[$d.$page]} p_last_ok[i]=${d_pstart[$d.$page]}
    jq -c --argjson id "$id" 'map(select(.id == $id)) | first' "$list" > "$work/rec.$i.json"
    rel "${p_S[i]}"
    say "${p_name[i]} is job $id, listed $(jq -r '.status + (if .conclusion then " " + .conclusion else "" end)' "$work/rec.$i.json") by the list read at +$rel_out s"
    p_state[i]=running
    judge "$i" "$work/rec.$i.json"
    [ "${p_state[i]}" != running ] || start_priming "$i"
  done
  # A first discovery that answered after the first grid time did not know at that time that it
  # had to list again: a re-discovery starts at once, and the grid holds after it.
  if [ -n "${d_first[$d]}" ]; then
    grid_after "$now"
    ((tick_next >= grid_out)) || tick_next=$grid_out
    if ((now >= entry + grid)) && ((now <= limit)) && any_unlisted; then
      R=$((now + 19000))
      ((R <= first_deadline)) || R=$first_deadline
      start_discovery re "$R"
      rd_covered=$now
    fi
  fi
  # Nothing reads the discovery's pages, list or index after this. complete, which runs on_page,
  # runs `ended` once it returns.
  rm -f "$list" "$index" "${files[@]}"
}

any_unlisted() {
  local i
  for ((i = 0; i < n_prod; i++)); do
    [ "${p_state[i]}" != unlisted ] || return 0
  done
  return 1
}

on_page() { # on_page <d> <page> <seq> <status> <cap>
  local d=$1 k=$2 n=$3 st=$4 cap=$5 total pages
  [ -z "${d_dead[$d]}" ] || return 0
  if [ "$st" -eq 0 ] && total=$(jq -er '.total_count | numbers' "$work/$n.out" 2> /dev/null); then
    d_done[$d]=$((d_done[$d] + 1))
    if [ "$k" -eq 1 ]; then
      pages=$(((total + 29) / 30))
      ((pages >= 1)) || pages=1
      d_total[$d]=$pages
      if [ -z "${d_first[$d]}" ] && ((pages > 1)) && ((now > limit)); then
        # No list read starts after the wait limit.
        d_dead[$d]=1
        return 0
      fi
      for ((k = 2; k <= pages; k++)); do
        start_page "$d" "$k"
        [ -z "${d_dead[$d]}" ] || return 0
      done
    fi
    ((d_done[$d] < d_total[$d])) || on_discovery "$d"
    return 0
  fi
  [ "$st" -ne 0 ] || st=1
  if [ "$st" -eq 124 ] || [ "$st" -eq 137 ]; then
    discovery_cut "$d"
    return 0
  fi
  # A refused page: this discovery is lost; the next grid time lists again.
  d_dead[$d]=1
  discovery_calls "$d"
  end_calls "${calls_out[@]}"
  refusal "$n" "$st" "$cap"
  rel "${d_start[$d]}"
  say "the run's jobs list read from +$rel_out s was refused ($refusal_out)"
  [ -z "${d_first[$d]}" ] || first_retry=1
}

# complete <pid> <status>: a call ended.
complete() {
  local pid=$1 st=$2 kind i n start cap d k
  kind=${rq_kind[$pid]} i=${rq_prod[$pid]:-} n=${rq_seq[$pid]} start=${rq_start[$pid]} cap=${rq_cap[$pid]}
  d=${rq_disc[$pid]:-} k=${rq_page[$pid]:-}
  forget "$pid"
  clear_groups "$pid"
  case $kind in
    page) on_page "$d" "$k" "$n" "$st" "$cap" ;;
    prime | poll) on_read "$i" "$kind" "$n" "$st" "$start" "$cap" ;;
    lookup) on_lookup "$i" "$n" "$st" "$start" "$cap" ;;
  esac
  # Nothing reads the call's stderr any more, nor its stdout but a list page's, which its
  # discovery reads once every page answered and then removes.
  [ "$kind" = page ] || rm -f "$work/$n.out"
  rm -f "$work/$n.err"
  ended
}

# reap: every call that ended, whether or not `wait -n` reported it (a call a signal ended
# while the shell ran something else leaves the job table unreported).
reap() {
  local pid st
  for pid in "${!rq_kind[@]}"; do
    [ -n "${rq_kind[$pid]:-}" ] || continue
    if ! kill -0 "$pid" 2> /dev/null; then
      st=0
      wait "$pid" 2> /dev/null || st=$?
      complete "$pid" "$st"
    fi
  done
}

# ---------------------------------------------------------------------------------------------
# What is due, and the decision.

reading() { # reading <i>: succeeds while a read of producer i is out
  [ -n "${p_read[$1]}" ]
}

due() {
  local T i pid calls=()
  # A lookup begun before the last producer ended had only the step's bound.
  # End it at the shared artifact deadline too, before decide names the missing artifact.
  if [ -n "$all_ended" ] && ((now >= a_end)); then
    for pid in "${!rq_kind[@]}"; do
      [ "${rq_kind[$pid]}" != lookup ] || calls+=("$pid")
    done
    end_calls "${calls[@]}"
    for ((i = 0; i < n_prod; i++)); do
      [ "${p_state[i]}" != lookup ] || { p_lk_n[i]=0; p_lk_due[i]=''; }
    done
  fi
  while ((tick_next <= now)); do
    T=$tick_next
    tick_next=$((tick_next + grid))
    ((T <= limit)) || continue
    if [ -z "$first_done" ]; then
      # A refused first discovery lists again on the grid, within its 29 s.
      if [ -n "$first_retry" ] && ((T < first_deadline)); then
        first_retry=''
        start_discovery first "$first_deadline"
      fi
      continue
    fi
    for ((i = 0; i < n_prod; i++)); do
      if [ "${p_state[i]}" != running ] || reading "$i"; then continue; fi
      if ((T - p_last_ok[i] >= 20000)); then
        rel "${p_last_ok[i]}"
        fail_prod "$i" "${p_name[i]} has not been read since the read started at +$rel_out s, 20 s or more ago: ${p_refusal[i]:-no read of it answered}"
      fi
    done
    if any_unlisted && [ "$T" != "$rd_covered" ]; then
      start_discovery re "$((T + 19000))"
    fi
  done
  for ((i = 0; i < n_prod; i++)); do
    if [ "${p_state[i]}" = running ] && ! reading "$i" && [ -n "${p_next[i]}" ] &&
      ((p_next[i] <= now)) && ((p_next[i] <= limit)); then
      p_next[i]=''
      start_poll "$i"
    fi
    while [ "${p_state[i]}" = lookup ] && [ -n "${p_lk_due[i]}" ] && ((p_lk_due[i] <= now)); do
      start_lookup "$i"
    done
  done
}

# decide: ends the wait once its outcome is known.
decide() {
  local i open=''
  [ "${#failures[@]}" -eq 0 ] || finish_fail
  for ((i = 0; i < n_prod; i++)); do
    [ "${p_state[i]}" = ready ] || open=1
  done
  [ -n "$open" ] || finish_ok
  # A producer that nothing in flight or due can still decide fails.
  rel "$now"
  for ((i = 0; i < n_prod; i++)); do
    case ${p_state[i]} in
      unknown)
        if [ -z "$first_done" ] && [ "${#rq_kind[@]}" -eq 0 ] &&
          { [ -z "$first_retry" ] || ((tick_next >= first_deadline)) || ((tick_next > limit)); }; then
          fail_prod "$i" "${p_name[i]} could not be read: the run's jobs list was not read by +29 s of the wait's start"
        fi
        ;;
      unlisted)
        if ! in_flight page && ((tick_next > limit)); then
          fail_prod "$i" "${p_name[i]} is not listed in this run's jobs after $(((now - entry) / 1000)) s, the wait limit (STEP_TIMEOUT_MINUTES=$STEP_TIMEOUT_MINUTES, less 10 s)"
        fi
        ;;
      running)
        if ! reading "$i" && { [ -z "${p_next[i]}" ] || ((p_next[i] > limit)); }; then
          fail_prod "$i" "${p_name[i]} has not ended after $(((now - entry) / 1000)) s, the wait limit (STEP_TIMEOUT_MINUTES=$STEP_TIMEOUT_MINUTES, less 10 s)${p_refusal[i]:+; the last refused read: ${p_refusal[i]}}"
        fi
        ;;
      lookup)
        if ((p_lk_n[i] <= 0)) && [ -z "${p_lk_due[i]}" ]; then
          fail_prod "$i" "${p_name[i]} succeeded (started_at ${p_started[i]}), and no artifact ${p_art[i]} that has not expired and was created after its start was listed by +$rel_out s${p_lk_note[i]:+; ${p_lk_note[i]}}"
        fi
        ;;
    esac
  done
  if ((now >= bound)); then
    for ((i = 0; i < n_prod; i++)); do
      case ${p_state[i]} in ready | failed) ;; *)
        fail_prod "$i" "${p_name[i]} is not ready by +$rel_out s, the end of the wait" ;;
      esac
    done
  fi
  [ "${#failures[@]}" -eq 0 ] || finish_fail
}

# pick <ms>: an earlier wake time, in wake_out.
pick() {
  [ -n "$1" ] || return 0
  [ -z "$wake_out" ] || (($1 < wake_out)) || return 0
  wake_out=$1
}

# wake: the next time something is due, in wake_out (empty for none).
wake() {
  local i
  wake_out=''
  if ((tick_next <= limit)); then
    if [ -n "$first_retry" ] || any_unlisted; then pick "$tick_next"; fi
    for ((i = 0; i < n_prod; i++)); do
      [ "${p_state[i]}" != running ] || pick "$tick_next"
    done
  fi
  for ((i = 0; i < n_prod; i++)); do
    if [ "${p_state[i]}" = running ] && ! reading "$i" && [ -n "${p_next[i]}" ] && ((p_next[i] <= limit)); then
      pick "${p_next[i]}"
    fi
    [ "${p_state[i]}" != lookup ] || pick "${p_lk_due[i]}"
  done
  if [ -n "$all_ended" ] && ((now < a_end)) && in_flight lookup; then pick "$a_end"; fi
}

in_flight() { # in_flight <kind>: succeeds while a call of that kind is out
  local kind
  for kind in "${rq_kind[@]}"; do
    [ "$kind" != "$1" ] || return 0
  done
  return 1
}

# block: waits for a call to end or for the next due time. Until the wait first has nothing in
# flight or a producer to poll, it sets no timer: a job that enters after its producers ended
# decides at its first reads.
block() {
  local pid='' st i
  if [ -n "$quiet" ]; then
    if [ "${#rq_kind[@]}" -eq 0 ] || [ -n "$first_retry" ]; then quiet=''; fi
    for ((i = 0; i < n_prod; i++)); do
      case ${p_state[i]} in unlisted | priming | running) quiet='' ;; esac
    done
  fi
  if [ -z "$quiet" ]; then
    wake
    if [ -n "$wake_out" ]; then
      ((wake_out > now)) || return 0
      if [ -n "$timer_pid" ] && ((timer_at > wake_out)); then stop_timer; fi
      if [ -z "$timer_pid" ]; then
        secs $((wake_out - now))
        sleep "$secs_out" &
        timer_pid=$! timer_at=$wake_out
      fi
    fi
  fi
  { wait -n -p pid; } 2> /dev/null
  st=$?
  if [ -z "$pid" ]; then
    # A timer a signal ended while the shell ran something else is not reported either.
    if [ -n "$timer_pid" ] && ! kill -0 "$timer_pid" 2> /dev/null; then
      wait "$timer_pid" 2> /dev/null
      timer_pid='' timer_at=''
    fi
    if [ "${#rq_kind[@]}" -eq 0 ] && [ -z "$timer_pid" ]; then
      for ((i = 0; i < n_prod; i++)); do
        fail_prod "$i" "${p_name[i]} is not ready, and the wait has nothing left to wait for"
      done
    fi
    return 0
  fi
  if [ "$pid" = "$timer_pid" ]; then
    timer_pid='' timer_at=''
    return 0
  fi
  if [ -n "${rq_kind[$pid]:-}" ]; then
    now=$(now_ms)
    complete "$pid" "$st"
  fi
}

start_discovery first "$first_deadline"
while :; do
  now=$(now_ms)
  reap
  due
  decide
  block
done
