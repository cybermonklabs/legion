#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
BEP_DIR=${BEP_DIR:-${RUNNER_TEMP:?}/bazel-bep}
state=$RUNNER_TEMP/ci-build-and-test

ci_bazel_prepare() {
  local deadline_seconds=$1
  ci_bazel_binary=$(type -P bazel)
  mkdir -p "$BEP_DIR" "$state"
  "$script_dir/ci-oom-kills.sh" > "$RUNNER_TEMP/oom-kills-before"
  ci_bazel_started=$SECONDS
  ci_bazel_deadline=$((ci_bazel_started + deadline_seconds))
  ci_bazel_expired='' ci_bazel_outside=''
  # The build service's options when this job may sign in to it, else none (build-service.sh).
  local remote
  remote=$(bash "$script_dir/build-service.sh" sign-in) || return
  ci_bazel_remote=()
  if [[ -n $remote ]]; then mapfile -t ci_bazel_remote <<< "$remote"; fi
}

ci_bazel_said() {
  local said
  said=$(cat)
  if [[ -n $said ]]; then printf '%s\n' "$said" >&2 || :; fi
  [[ $said != *' KILL '* ]]
}

ci_bazel_run() {
  local - command=${ci_bazel_phase:-$1} status=0 remaining=$((ci_bazel_deadline - SECONDS)) grace=5 expired='' judged unwritten=''
  set -o pipefail
  if (( remaining > 0 )); then
    printf '%s\n' "$command" > "$state/command" || return
    : > "$state/$command.timeout" || return
    local -a bazel_locale=() ended=(0 0) argv=("$@")
    if printenv LC_ALL > /dev/null; then bazel_locale=("LC_ALL=$LC_ALL"); fi
    # The build service's options come after every other option, before any `--`, so that the
    # --config=remote among them sets the jobs and the strategies (.bazelrc's build:remote). Without
    # them, the tests run with --jobs=8: tests that start together share this runner's four
    # processors, so they get fewer jobs than a build. build:remote also sets --keep_going, so the
    # caller's own --keep_going or --nokeep_going comes again after them.
    if [[ ${1-} == build || ${1-} == test ]] && [[ -n ${ci_bazel_remote[*]-} ]]; then
      local i private=$RUNNER_TEMP/build-service/raw again=()
      for ((i = 1; i < ${#argv[@]}; i++)); do
        if [[ ${argv[i]} == -- ]]; then break; fi
        case ${argv[i]} in -k | --keep_going | --keep_going=* | --nokeep_going) again+=("${argv[i]}") ;; esac
        # Bazel writes these options into each file it writes for the uploaded $BEP_DIR, so it writes the file
        # into build-service.sh's private directory instead, and build-service.sh publish moves it over redacted.
        case ${argv[i]} in
          "$BEP_DIR"/*) argv[i]=$private/${argv[i]#"$BEP_DIR"/} ;;
          --*="$BEP_DIR"/*) argv[i]=${argv[i]/"=$BEP_DIR/"/"=$private/"} ;;
          *) continue ;;
        esac
        mkdir -p -- "$(dirname -- "${argv[i]#*=}")" || return
      done
      argv=("${argv[@]:0:i}" "${ci_bazel_remote[@]}" "${again[@]}" "${argv[@]:i}")
    fi
    # Only timeout's own messages go through the pipe, so no text that Bazel prints can pass for one. They
    # are read in the C locale, and Bazel keeps the job's.
    # shellcheck disable=SC2016 # the inner bash expands $1, $2 and $$, so $$ is the shell that becomes Bazel
    { LC_ALL=C timeout --verbose --kill-after="${grace}s" "${remaining}s" \
      bash -c 'python3 -I "$1" "$$" "$2" >&3 2>&3 < /dev/null 3>&- & shift 2; exec env -u LC_ALL "$@" 2>&3 3>&-' bash \
      "$script_dir/ci-disk-floor.py" "$command" \
      "${bazel_locale[@]}" "$ci_bazel_binary" "${argv[@]}" 3>&2 2>&1 >&4 4>&- | ci_bazel_said || ended=("${PIPESTATUS[@]}"); } 4>&1 || ended=(1 0)
    status=${ended[0]}
    printf '%s\n' "$status" > "$state/$command.exit" || unwritten=1
    # A stopped client (a timeout, Bazel's 8, a signal) can leave its server still writing the files, so
    # they stay private: snapshot_sizes counts what the server wrote until then, and publish_events runs
    # after it.
    if [[ -n ${ci_bazel_remote[*]-} ]] && (( status != 8 && status != 124 && status < 128 )) &&
      ! bash "$script_dir/build-service.sh" publish "$BEP_DIR"; then
      echo '::error::build-service.sh could not publish every event file. The rest stay private.' >&2 || :
    fi
    # 137 is also the status of a client that something else killed.
    if [[ $status == 124 ]] ||
      { [[ $status == 137 && ${ended[1]} != 0 ]] && (( SECONDS >= ci_bazel_deadline + grace )); }; then
      expired=1
      # When this marker cannot be written, the step still exits 124, and .exit gets 124 (in place of timeout's 137
      # after its KILL, or of a status write that failed) so that record_phase still reads an expiry. The file is read,
      # and one that holds 124 already is not written again, since a write that fails after the truncation would empty
      # it. Only a regular file is read, since a read of a device such as /dev/full would not end. When every write
      # fails, as on a full disk, the record says interrupted, and the step still exits 124.
      if ! : > "$state/$command.expired"; then
        local recorded=''
        if [[ -f "$state/$command.exit" ]]; then read -r recorded 2> /dev/null < "$state/$command.exit" || :; fi
        [[ $recorded == 124 ]] || printf '124\n' > "$state/$command.exit" || :
      fi
    fi
  else
    status=124 expired=1
  fi
  if [[ -n $expired ]]; then ci_bazel_expired=1; fi
  case $status in 3[2346789] | 45) ci_bazel_outside=1 ;; esac
  # A command that the budget gave no time also gets this line, so a budget line follows all of Bazel's in every expiry.
  if [[ -n $expired ]] && { [[ $command != test ]] || (( remaining <= 0 )); }; then
    judged='with no tests judged'
    if [[ -e "$state/test.exit" ]]; then judged='after the tests had ended'; fi
    printf '::error::Bazel build budget expired %s (budget: %s s, elapsed: %s s).\n' \
      "$judged" "$((ci_bazel_deadline - ci_bazel_started))" "$((SECONDS - ci_bazel_started))" >&2 || :
  fi
  if [[ -n $unwritten ]] && (( status == 0 || status == 4 )); then return 1; fi
  return "$status"
}

# ci_bazel_exit ends the step with 124 when the budget ended a Bazel command or left one no time, so that the step's
# exit code says that the budget ran out: Bazel has no exit code 124. When a command ended with one of Bazel's codes for
# a failure outside the build (the infrastructure failures of its ExitCode.java), or the budget did not end, the step
# keeps the status given. It reads what ci_bazel_run noted in this shell, not a file that can be lost.
ci_bazel_exit() {
  if [[ -n $ci_bazel_expired && -z $ci_bazel_outside ]]; then exit 124; fi
  exit "$1"
}

phase_started() { [[ -e "$state/$1.timeout" || -e "$state/$1.exit" ]]; }

# snapshot_sizes saves each event file's size now ("Release report disk reserve"). Bazel can outlive
# "Build and test", and the clean-up after it can make Bazel report false failures, so the record of a
# stopped command counts only the events written before this moment (record_phase's --stopped-at). A
# file that a stopped "Build and test" left unpublished is still in build-service.sh's private
# directory. publish keeps every byte at its offset, so the private file's size bounds the published
# file the same way. A pull request's run takes this script from its base, and a base older than this
# function refuses `sizes`, so the workflow then takes the published files' sizes itself.
snapshot_sizes() {
  local events file
  for events in test-build bep go-work-sum-bep build; do
    file=$RUNNER_TEMP/build-service/raw/$events.json
    if [[ ! -f $file ]]; then file=$BEP_DIR/$events.json; fi
    stat -c %s -- "$file" 2> /dev/null > "$state/$events.size" || :
  done
}

# publish_events publishes what a stopped "Build and test" left in build-service.sh's private
# directory, so that the steps after it read the event files in $BEP_DIR.
publish_events() {
  if ! bash "$script_dir/build-service.sh" publish "$BEP_DIR"; then
    echo '::error::build-service.sh could not publish every event file. The rest stay private.' >&2
  fi
}

# record_phase writes the record of one Bazel command from its event file and its state.
record_phase() {
  local phase=$1 bep=$2 output=$3 producer=$4 run_id=$5 termination=not_started status='' events=$1 command=${1#test-}
  local args=(--producer "$producer" --run-id "$run_id" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  case $phase in
    test) events=bep ;;
    guard) events=go-work-sum-bep command=test ;;
  esac
  # The status counts only in the form that printf writes for an exit status, 0 to 255 with no leading zero, read from a
  # regular file. Any other content, or one that could not be written or read, leaves the command interrupted, or timed
  # out when its marker says so: ci-failed-targets.py refuses an exit code that its termination does not allow.
  local recorded=''
  if [[ -f "$state/$phase.exit" ]]; then recorded=$(cat -- "$state/$phase.exit" 2> /dev/null) || recorded=''; fi
  if [[ $recorded =~ ^(0|[1-9][0-9]?|1[0-9][0-9]|2[0-4][0-9]|25[0-5])$ ]]; then
    status=$recorded
    args+=(--exit-code "$status")
    case $status in
      8 | 12[4-9] | 1[3-9]? | 2??) termination=interrupted ;;
      *) termination=exited ;;
    esac
  elif phase_started "$phase" || [[ -s "$state/command" && $(<"$state/command") == "$phase" ]]; then
    termination=interrupted
  fi
  if [[ -e "$state/$phase.expired" || $status == 124 ]]; then termination=timed_out; fi
  if [[ $termination != not_started ]]; then args+=(--command "$command" --phase "$phase"); fi
  if [[ $termination == timed_out || $termination == interrupted ]] && [[ -s "$state/$events.size" ]]; then
    args+=(--stopped-at "$(<"$state/$events.size")")
  fi
  if [[ -n ${LEGION_BASE_SHA:-} ]]; then args+=(--base-sha "$LEGION_BASE_SHA"); fi
  if [[ $phase == test && -f "$BEP_DIR/test-xml-index.json" ]]; then args+=(--xml-index "$BEP_DIR/test-xml-index.json"); fi
  if [[ $phase == test && -f "$BEP_DIR/ci-failed-targets-test-build.json" ]]; then
    args+=(--earlier "$BEP_DIR/ci-failed-targets-test-build.json")
  fi
  if [[ $phase == test && -f "$BEP_DIR/ci-failed-targets-guard.json" ]]; then
    args+=(--later "$BEP_DIR/ci-failed-targets-guard.json")
  fi
  if [[ -f $output ]]; then args+=(--saved "$output"); fi
  local record_status=0
  python3 "$script_dir/ci-failed-targets.py" "$bep" "$output" --termination "$termination" "${args[@]}" || record_status=$?
  if (( record_status != 0 )); then
    echo "::error::${output##*/} could not be written (exit $record_status)" >&2
  fi
  return "$record_status"
}

record() {
  local build_bep=$BEP_DIR/build.json test_bep=$BEP_DIR/bep.json status=0
  mkdir -p "$BEP_DIR"
  # After a build that let no test start, the one record and the one event file are the build's.
  if ! phase_started test && ! phase_started test-build && [[ -s "$state/command" && $(<"$state/command") == build ]]; then
    if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then mv -- "$build_bep" "$test_bep"; fi
    record_phase build "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@"
    return
  fi
  # A first build that passed has a status of 0 and no event file (ci.yaml removes it). Any other first build that
  # started gets a record: one that failed, ran out of time (its marker comes with 124, 137 or no status), or left a
  # status that could not be written or read.
  local first_build=''
  if [[ -f "$state/test-build.exit" ]]; then
    first_build=$(cat -- "$state/test-build.exit" 2> /dev/null) || first_build=''
  fi
  if [[ -f "$BEP_DIR/test-build.json" ]] || { phase_started test-build && [[ $first_build != 0 ]]; }; then
    record_phase test-build "$BEP_DIR/test-build.json" "$BEP_DIR/ci-failed-targets-test-build.json" "$@" || status=$?
  fi
  if phase_started guard; then
    record_phase guard "$BEP_DIR/go-work-sum-bep.json" "$BEP_DIR/ci-failed-targets-guard.json" "$@" || status=$?
  fi
  record_phase test "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@" || status=$?
  record_phase build "$build_bep" "$BEP_DIR/ci-failed-targets-build.json" "$@" || status=$?
  return "$status"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  case $#:${1-} in
    1:sizes) snapshot_sizes ;;
    1:publish) publish_events ;;
    3:record)
      publish_events
      record "$2" "$3"
      ;;
    *)
      echo 'usage: ci-build-and-test.sh sizes | publish | record <producer> <run-id>' >&2
      exit 2
      ;;
  esac
fi
