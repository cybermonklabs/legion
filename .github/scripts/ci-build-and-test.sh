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
  if [[ ${LEGION_PACKAGE_TESTS:-} == required && -z ${LEGION_PACKAGE_PARTS:-} ]]; then
    local selected="$RUNNER_TEMP/affected-targets.txt"
    if [[ ! -f "$selected" ]]; then
      ci_bazel_report_not_run "$selected" "$BEP_DIR/bep.json"
    elif [[ "${LEGION_SELECTION_COMPLETE:-}" != "$TESTED_SHA" ]]; then
      ci_bazel_report_not_run --unknown "$selected" 'selection did not complete for the tested commit'
    elif [[ ! -s "$selected" ]]; then
      ci_bazel_report_not_run "$selected" "$BEP_DIR/bep.json"
    fi
  fi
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
    local -a bazel_locale=() ended=(0 0)
    if printenv LC_ALL > /dev/null; then bazel_locale=("LC_ALL=$LC_ALL"); fi
    # Only timeout's own messages go through the pipe, so no text that Bazel prints can pass for one. They
    # are read in the C locale, and Bazel keeps the job's.
    { LC_ALL=C timeout --verbose --kill-after="${grace}s" "${remaining}s" \
      bash -c 'exec env -u LC_ALL "$@" 2>&3 3>&-' bash \
      "${bazel_locale[@]}" "$ci_bazel_binary" "$@" 3>&2 2>&1 >&4 4>&- | ci_bazel_said || ended=("${PIPESTATUS[@]}"); } 4>&1 || ended=(1 0)
    status=${ended[0]}
    printf '%s\n' "$status" > "$state/$command.exit" || unwritten=1
    # 137 is also the status of a client that something else killed.
    if [[ $status == 124 ]] ||
      { [[ $status == 137 && ${ended[1]} != 0 ]] && (( SECONDS >= ci_bazel_deadline + grace )); }; then
      expired=1
      : > "$state/$command.expired" || return
    fi
  else
    status=124 expired=1
  fi
  if [[ -n $expired && $command != test ]]; then
    judged='with no tests judged'
    if [[ -e "$state/test.exit" ]]; then judged='after the tests had ended'; fi
    printf '::error::Bazel build budget expired %s (budget: %s s, elapsed: %s s).\n' \
      "$judged" "$((ci_bazel_deadline - ci_bazel_started))" "$((SECONDS - ci_bazel_started))" >&2 || :
  fi
  if [[ $command == test && ${LEGION_PACKAGE_TESTS:-} == required ]]; then
    ci_bazel_report_not_run "$RUNNER_TEMP/affected-targets.txt" "$BEP_DIR/bep.json"
  fi
  if [[ -n $unwritten ]] && (( status == 0 || status == 4 )); then return 1; fi
  return "$status"
}

ci_bazel_report_not_run() {
  python3 -I - "$@" <<'PY' || echo '::warning::The labels not run report could not be written.' || :
import json
import os
from pathlib import Path
import re
import sys

def read_results(path):
    results = set()
    started = finished = last = verified = False
    attempt = os.environ.get('GITHUB_RUN_ATTEMPT')
    part_prefix = f'bazel-bep-part-{attempt}-'
    receipt = None
    if path.parent.name.startswith(part_prefix):
        part = path.parent.name.removeprefix(part_prefix)
        receipt = f"{os.environ['GITHUB_RUN_ID']}:{attempt}:{part}"
    with path.open(encoding='utf-8') as events:
        for line in events:
            event = json.loads(line)
            (kind, identity), = event['id'].items()
            if last or not isinstance(identity, dict):
                raise ValueError('invalid Bazel test event')
            last = event.get('lastMessage') is True
            if kind == 'started':
                if started or event['started']['command'] != 'test':
                    raise ValueError('expected one Bazel test start')
                started = True
            elif kind == 'buildMetadata' and receipt is not None:
                metadata = event['buildMetadata']['metadata']
                if (verified or metadata.get('COMMIT_SHA') != os.environ['TESTED_SHA']
                        or metadata.get('LEGION_PACKAGE_RECEIPT') != receipt):
                    raise ValueError('test events are for a different commit, job or attempt')
                verified = True
            elif kind == 'buildFinished':
                if not started or finished or not event['finished']['exitCode']['name']:
                    raise ValueError('invalid Bazel test finish')
                finished = True
            elif kind == 'testSummary' and 'aborted' not in event:
                label = identity['label']
                if not started or not isinstance(label, str) or not label:
                    raise ValueError('invalid Bazel test summary')
                if event['testSummary'].get('overallStatus') in ('PASSED', 'FAILED', 'FLAKY', 'TIMEOUT'):
                    results.add(label[2:] if label.startswith('@@//') else label)
    if not (started and finished and last):
        raise ValueError('incomplete Bazel test event stream')
    if receipt is not None and not verified:
        raise ValueError('missing package test metadata')
    return results


def unknown(path, error):
    reason = error.strerror if isinstance(error, OSError) else str(error)
    name = f'{path.parent.name}/{path.name}' if path.parent.name.startswith('bazel-bep-part-') else path.name
    return f'UNKNOWN labels not run (cannot read {name}: {reason})'


def report(paths):
    not_run = set()
    for selection, bep in zip(paths[::2], paths[1::2], strict=True):
        try:
            labels = set(selection.read_text(encoding='utf-8').splitlines())
            if not labels:
                raise ValueError('empty selection')
            if any(not re.fullmatch(r'//[^\s:*]*:[^\s:*]+', label) for label in labels):
                raise ValueError('expected one explicit label per line')
        except (OSError, ValueError) as error:
            return unknown(selection, error)
        try:
            not_run.update(labels - read_results(bep))
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
            return unknown(bep, error)
    if not_run:
        print('not run')
        for label in sorted(not_run):
            print(f'  {label}')
    return f'{len(not_run)} labels not run'


if sys.argv[1] == '--unknown':
    line = unknown(Path(sys.argv[2]), sys.argv[3])
else:
    line = report(list(map(Path, sys.argv[1:])))

print(line)
if summary := os.environ.get('GITHUB_STEP_SUMMARY'):
    with Path(summary).open('a', encoding='utf-8') as output:
        print(line, file=output)
PY
}

ci_bazel_report_package_parts() {
  local selected="$RUNNER_TEMP/affected-targets.txt" results="$RUNNER_TEMP/package-results" checked folder
  local -a inputs=()
  if [[ ! -s "$selected" ]]; then
    ci_bazel_report_not_run "$selected" "$BEP_DIR/bep.json"
  elif [[ "${LEGION_SELECTION_COMPLETE:-}" != "${TESTED_SHA:-}" ]]; then
    ci_bazel_report_not_run --unknown "$selected" 'selection did not complete for the tested commit'
  elif ! checked=$(python3 -I "$script_dir/ci-package-parts.py" check) || [[ -z "$checked" ]]; then
    ci_bazel_report_not_run --unknown "$results" 'could not verify the test parts against affected-targets.txt'
  else
    while IFS= read -r folder; do
      inputs+=("$RUNNER_TEMP/$folder.txt" "$results/$folder/bep.json")
    done <<< "$checked"
    ci_bazel_report_not_run "${inputs[@]}"
  fi
}

phase_started() { [[ -e "$state/$1.timeout" || -e "$state/$1.exit" ]]; }

# record_phase writes the record of one Bazel command from its event file and its state.
record_phase() {
  local phase=$1 bep=$2 output=$3 producer=$4 run_id=$5 termination=not_started status='' events=$1 command=${1#test-}
  local args=(--producer "$producer" --run-id "$run_id" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  case $phase in
    test) events=bep ;;
    guard) events=go-work-sum-bep command=test ;;
  esac
  if [[ -s "$state/$phase.exit" ]]; then
    status=$(<"$state/$phase.exit")
    args+=(--exit-code "$status")
    case $status in
      8 | 12[4-9] | 1[3-9]? | 2??) termination=interrupted ;;
      *) termination=exited ;;
    esac
  elif phase_started "$phase" || [[ -s "$state/command" && $(<"$state/command") == "$phase" ]]; then
    termination=interrupted
  fi
  if [[ -e "$state/$phase.expired" ]]; then termination=timed_out; fi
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
  if [[ ${GITHUB_JOB:-} == ci && ${LEGION_PACKAGE_TESTS:-} == required && -n ${LEGION_PACKAGE_PARTS:-} ]]; then
    ci_bazel_report_package_parts
  fi
  # After a build that let no test start, the one record and the one event file are the build's.
  if ! phase_started test && ! phase_started test-build && [[ -s "$state/command" && $(<"$state/command") == build ]]; then
    if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then mv -- "$build_bep" "$test_bep"; fi
    record_phase build "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@"
    return
  fi
  if [[ -f "$BEP_DIR/test-build.json" || $(cat "$state/test-build.exit" 2> /dev/null || echo 0) != 0 ]]; then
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
  if [[ $# == 3 && $1 == record ]]; then
    record "$2" "$3"
  else
    echo 'usage: ci-build-and-test.sh record <producer> <run-id>' >&2
    exit 2
  fi
fi
