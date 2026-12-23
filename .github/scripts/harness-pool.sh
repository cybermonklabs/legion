#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

dir=${HARNESS_POOL_DIR:-${RUNNER_TEMP:?RUNNER_TEMP or HARNESS_POOL_DIR must name the directory of the pool}/harness-pool}
slots=${HARNESS_POOL_SLOTS:-$(nproc)}
if ! [[ $slots =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::harness-pool: HARNESS_POOL_SLOTS is '$slots', not a positive whole number" >&2
  exit 2
fi
seconds_per_minute=${HARNESS_POOL_SECONDS_PER_MINUTE:-60}
if ! [[ $seconds_per_minute =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::harness-pool: HARNESS_POOL_SECONDS_PER_MINUTE is '$seconds_per_minute', not a positive whole number" >&2
  exit 2
fi
poll=${HARNESS_POOL_POLL:-0.5}
line_times=${HARNESS_POOL_LINE_TIMES:-$(dirname "${BASH_SOURCE[0]}")/harness_line_times.py}

proc_start() {
  local stat fields
  pstart=""
  read -r stat 2> /dev/null < "/proc/$1/stat" || return 1
  read -ra fields <<< "${stat##*) }"
  pstart=${fields[19]:-}
  [[ -n $pstart ]]
}

alive() {
  local pid want
  [[ ! -e $1.exit ]] && read -r pid want < "$1.pid" && proc_start "$pid" && [[ $pstart == "$want" ]]
}

lost_running() {
  [[ -e $1.exit || -e $1.gone ]] && return 1
  mkdir "$1.lost" 2> /dev/null || true
  if [[ -e $1.session ]]; then
    local session
    session=$(< "$1.session")
    pkill -KILL -s "$session" 2> /dev/null || true
    if pgrep -s "$session" > /dev/null; then
      return 0
    fi
  fi
  : > "$1.gone"
  return 1
}

count() {
  local entry other mine=${1:-}
  mine=${mine##*/}
  running=0 draining=0 waiting=0 ahead=0
  for entry in "$dir"/*.name; do
    [[ -e $entry ]] || continue
    other=${entry%.name}
    if ! alive "$other"; then
      if lost_running "$other"; then
        running=$((running + 1))
      fi
      continue
    fi
    if [[ -e $other.ended ]]; then
      draining=$((draining + 1))
    elif [[ -e $other.started ]]; then
      running=$((running + 1))
    else
      waiting=$((waiting + 1))
      if [[ -n $mine ]] && ((10#${other##*/} < 10#$mine)); then
        ahead=$((ahead + 1))
      fi
    fi
  done
}

next_in_line() {
  local turn=$2 id=${1##*/} before
  id=$((10#$id))
  while ((id > 0)); do
    printf -v before '%s/%03d' "$dir" $((id - 1))
    if [[ -e $before.started ]]; then
      return 0
    fi
    if ! alive "$before"; then
      id=$((id - 1))
      continue
    fi
    flock "$before.turn" true {turn}>&- || true
    if [[ ! -e $before.started ]] && alive "$before"; then
      sleep "$poll"
    fi
  done
}

admit() {
  until [[ -e $1.name ]] && count "$1" && ((ahead == 0 && running < slots)); do
    sleep "$poll"
  done
}

start() {
  local minutes=""
  if [[ ${1:-} == --minutes ]]; then
    minutes=${2:-}
    shift 2 || true
    if ! [[ $minutes =~ ^[1-9][0-9]*$ ]]; then
      echo "::error::harness-pool: --minutes is '$minutes', not a positive whole number" >&2
      exit 2
    fi
  fi
  if (($# < 2)); then
    echo "::error::harness-pool: start takes a name and a command" >&2
    exit 2
  fi
  local name=$1
  shift
  mkdir -p "$dir"
  local lock
  exec {lock}> "$dir/.lock"
  flock "$lock"
  local entries=("$dir"/*.name) id
  if [[ -e ${entries[0]} ]]; then
    id=$(printf '%03d' "${#entries[@]}")
  else
    id=000
  fi
  local base="$dir/$id"
  setsid --wait "${BASH_SOURCE[0]}" run "$base" "$minutes" "$@" > "$base.recorder.log" 2>&1 < /dev/null {lock}>&- &
  proc_start "$!" || pstart=gone
  echo "$! $pstart" > "$base.pid"
  printf '%s\n' "$name" > "$base.name"
  exec {lock}>&-
  echo "harness-pool: queued $name ($id)"
}

# shellcheck disable=SC2016 # the harness's first process, not this shell, expands these
publish_then_run='printf "%s\n" "$$" > "$1.session"; if [[ -e $1.lost ]]; then exit 125; fi; shift; exec "$@"'
run() {
  local base=$1 minutes=$2 queued started frac start_ms ended status=0 inner=0 cpu bound stamper turn
  shift 2
  queued=$(date +%s.%N)
  exec {turn}> "$base.turn"
  flock "$turn"
  export GITHUB_STEP_SUMMARY="$base.step-summary" GITHUB_OUTPUT="$base.github-output" \
    GITHUB_ENV="$base.github-env" GITHUB_PATH="$base.github-path" GITHUB_STATE="$base.github-state"
  export PYTHONUNBUFFERED=1
  : > "$base.log"
  next_in_line "$base" "$turn"
  proc_start "$$" || pstart=0
  "$line_times" "$base.log" "$base.lines" "$base.lines.stop" "$base.lines.end" "$$" "$pstart" {turn}>&- &
  stamper=$!
  admit "$base"
  if ! stamper_reading "$base" "$stamper"; then
    kill -KILL "$stamper" 2> /dev/null || true
    wait "$stamper" 2> /dev/null || true
    stamper=""
  fi
  started=$(date +%s.%N)
  echo "$started" > "$base.started"
  exec {turn}>&-
  if [[ -n $minutes ]]; then
    bound=$((minutes * seconds_per_minute))
    echo "$minutes $bound" > "$base.bound"
    frac=${started#*.}
    start_ms=$((${started%.*} * 1000 + 10#${frac:0:3}))
  fi
  (
    if [[ -n $minutes ]]; then
      HARNESS_POOL_DEADLINE_MS=$((start_ms + (bound - 30) * 1000)) \
        env --default-signal=INT,QUIT setsid --wait bash -c "$publish_then_run" harness-pool "$base" \
        timeout --kill-after=30 "$bound" "$@" > "$base.log" 2>&1 < /dev/null || inner=$?
    else
      env --default-signal=INT,QUIT setsid --wait bash -c "$publish_then_run" harness-pool "$base" \
        "$@" > "$base.log" 2>&1 < /dev/null || inner=$?
    fi
    times > "$base.times" || true
    exit "$inner"
  ) || status=$?
  ended=$(date +%s.%N)
  echo "$ended" > "$base.ended" || true
  cpu=$(children_cpu "$base.times" 2> /dev/null || true)
  drain_stamper "$stamper" "$base"
  awk -v q="$queued" -v a="$started" -v b="$ended" -v c="$cpu" \
    'BEGIN { printf "%.1f %s %.1f\n", b - a, (c == "" ? "?" : sprintf("%.1f", c)), a - q }' > "$base.seconds"
  echo "$status" > "$base.exit.tmp"
  mv "$base.exit.tmp" "$base.exit"
}

stamper_reading() {
  local base=$1 pid=$2 tries=0
  until [[ -e $base.lines ]]; do
    if ((tries >= 40)) || ! kill -0 "$pid" 2> /dev/null; then
      return 1
    fi
    sleep 0.05
    tries=$((tries + 1))
  done
}

drain_stamper() {
  local pid=$1 base=$2 tries=0
  [[ -n $pid ]] || return 0
  touch "$base.lines.stop" 2> /dev/null || true
  while ((tries < 600)) && kill -0 "$pid" 2> /dev/null; do
    sleep 0.05
    tries=$((tries + 1))
  done
  kill -KILL "$pid" 2> /dev/null || true
  wait "$pid" 2> /dev/null || true
  if stat -c %s "$base.log" > "$base.logbytes.tmp" 2> /dev/null; then
    mv "$base.logbytes.tmp" "$base.logbytes" 2> /dev/null || true
  else
    rm -f "$base.logbytes.tmp" || true
  fi
}

children_cpu() {
  awk 'NR == 2 { split($1, u, /[ms]/); split($2, s, /[ms]/); printf "%.3f", u[1] * 60 + u[2] + s[1] * 60 + s[2] }' "$1"
}

wait_all() {
  local allow_none="" stopped=""
  while (($# > 0)); do
    case $1 in
      --allow-none) allow_none=1 ;;
      --now) stopped=1 ;;
      *)
        echo "::error::harness-pool: wait takes only --allow-none and --now, not '$1'" >&2
        exit 2
        ;;
    esac
    shift
  done
  local entries=("$dir"/*.name)
  if [[ ! -e ${entries[0]} ]]; then
    { mkdir -p "$dir" && echo 0 > "$dir/judged"; } 2> /dev/null || true
    if [[ -n $allow_none ]]; then
      echo "harness-pool: no harness was queued under $dir, and --allow-none: nothing to judge"
      exit 0
    fi
    echo "::error::harness-pool: no harness was queued under $dir, so there is nothing to judge" >&2
    exit 2
  fi
  echo "${#entries[@]}" > "$dir/judged" 2> /dev/null || true
  trap 'stopped=1' INT
  if [[ -n $stopped ]]; then
    echo "harness-pool: the job was cancelled; judging the ${#entries[@]} harnesses queued as they are now"
  else
    echo "harness-pool: waiting for the harnesses still running of ${#entries[@]} queued"
  fi
  while [[ -z $stopped ]] && count && ((running + draining + waiting > 0)); do
    sleep "$poll" || true
  done
  trap '' INT TERM
  local entry base name status wall cpu waited now ended_at result bound_minutes bound_seconds log_now log_was failed=0 unfinished=0
  now=$(date +%s.%N)
  if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
    printf '| Harness | Wall seconds | CPU seconds | Seconds waiting for a slot | Result |\n| --- | --- | --- | --- | --- |\n' >> "$GITHUB_STEP_SUMMARY"
  fi
  for entry in "${entries[@]}"; do
    base=${entry%.name}
    name=$(< "$entry")
    if [[ -n $stopped ]] && alive "$base"; then
      unfinished=$((unfinished + 1))
      if [[ ! -e $base.started ]]; then
        echo "::error title=$name::was still waiting for a slot when the wait was stopped, and never ran"
        if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
          printf '| %s | - | - | ? | never started |\n' "$name" >> "$GITHUB_STEP_SUMMARY"
        fi
        continue
      fi
      if [[ -e $base.ended ]]; then
        read -r ended_at 2> /dev/null < "$base.ended" || ended_at=""
        wall=$(awk -v a="$(< "$base.started")" -v b="$ended_at" 'BEGIN { if (b == "") print "?"; else printf "%.1f", b - a }')
        echo "::group::$name: ended after $wall s, and its status was not yet written when the wait was stopped; its log"
        cat "$base.log" 2> /dev/null || echo "harness-pool: $name left no log"
        echo "::endgroup::"
        echo "::error title=$name::ended after $wall s, but its recorder had not yet written its status when the wait was stopped; its log is in the group of that name above"
        if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
          printf '| %s | %s | ? | ? | unfinished |\n' "$name" "$wall" >> "$GITHUB_STEP_SUMMARY"
        fi
        continue
      fi
      wall=$(awk -v a="$(< "$base.started")" -v b="$now" 'BEGIN { printf "%.1f", b - a }')
      echo "::group::$name: still running after $wall s when the wait was stopped; its log so far"
      cat "$base.log" 2> /dev/null || echo "harness-pool: $name has no log yet"
      echo "::endgroup::"
      echo "::error title=$name::was still running after $wall s when the wait was stopped; its log so far is in the group of that name above"
      if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
        printf '| %s | %s | ? | ? | unfinished |\n' "$name" "$wall" >> "$GITHUB_STEP_SUMMARY"
      fi
      continue
    fi
    status=$(cat "$base.exit" 2> /dev/null || echo 'none: its recorder ended without writing one')
    lost_running "$base" || true
    if [[ -e $base.logbytes ]]; then
      log_now=$(stat -c %s "$base.log" 2> /dev/null || true)
      log_was=$(cat "$base.logbytes" 2> /dev/null || true)
      if [[ $log_now != "$log_was" ]]; then
        rm -f "$base.logbytes" || true
      fi
    fi
    read -r wall cpu waited 2> /dev/null < "$base.seconds" || { wall='?'; cpu='?'; waited='?'; }
    echo "::group::$name: exit $status, $wall s, $cpu s of CPU, after $waited s waiting for a slot"
    cat "$base.log" 2> /dev/null || echo "harness-pool: $name left no log"
    if [[ -s $base.recorder.log ]]; then
      echo "harness-pool: what the recorder of $name printed:"
      cat "$base.recorder.log"
    fi
    echo "::endgroup::"
    result=pass
    if [[ $status != 0 ]]; then
      failed=$((failed + 1))
      result="fail ($status)"
      bound_minutes="" bound_seconds=""
      if [[ -e $base.bound ]]; then
        read -r bound_minutes bound_seconds < "$base.bound"
      fi
      if [[ ($status == 124 || $status == 137) && -n $bound_seconds ]] &&
        awk -v w="$wall" -v s="$bound_seconds" 'BEGIN { exit !(w >= s) }'; then
        echo "::error title=$name::ran past its bound of $bound_minutes minutes and was stopped (exit $status); its log is in the group of that name above"
      else
        echo "::error title=$name::exited $status after $wall s; its log is in the group of that name above"
      fi
    fi
    if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
      printf '| %s | %s | %s | %s | %s |\n' "$name" "$wall" "$cpu" "$waited" "$result" >> "$GITHUB_STEP_SUMMARY"
    fi
  done
  if [[ -n ${GITHUB_STEP_SUMMARY:-} ]]; then
    for entry in "${entries[@]}"; do
      base=${entry%.name}
      if [[ -s $base.step-summary ]]; then
        printf '\n### %s\n\n' "$(< "$entry")" >> "$GITHUB_STEP_SUMMARY"
        cat "$base.step-summary" >> "$GITHUB_STEP_SUMMARY"
      fi
    done
  fi
  if [[ -n $stopped ]]; then
    echo "harness-pool: ${#entries[@]} harnesses, $failed failed, $unfinished unfinished when the wait was stopped"
    exit 1
  fi
  echo "harness-pool: ${#entries[@]} harnesses, $failed failed"
  ((failed == 0))
}

case ${1:-} in
  start)
    shift
    start "$@"
    ;;
  wait)
    shift
    wait_all "$@"
    ;;
  run)
    shift
    run "$@"
    ;;
  *)
    echo "::error::harness-pool: usage: harness-pool.sh start [--minutes <n>] <name> <command> [<argument>...] | harness-pool.sh wait [--allow-none] [--now]" >&2
    exit 2
    ;;
esac
