import json
import sys
from collections import Counter
from pathlib import Path


def replace(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f'expected exactly one occurrence of {old!r}')
    return text.replace(old, new)


def instrument(arm):
    if arm not in ('trace', 'without'):
        raise ValueError(arm)
    runner = Path('bazel/bun/runner.sh')
    text = runner.read_text()
    anchor = 'if [ -n "${BUN_RUNNER_BEFORE:-}" ]; then\n  (cd "$ws" && bash -euo pipefail -c "$BUN_RUNNER_BEFORE")\nfi'
    text = replace(text, anchor, r'''audit_exec() {
  local phase=$1; shift
  if [[ ${BUILD_AUDIT_ARM:-} != trace ]]; then
    "$@"
    return
  fi
  local scratch="$TEST_TMPDIR/build-audit-$phase.raw" status=0 match=0
  /usr/bin/strace --seccomp-bpf -f -qq -yy -e trace=%file -o "$scratch" -- "$@" || status=$?
  if [[ ! -s "$scratch" ]]; then
    echo "BUILD_AUDIT strace did not record $phase" >&2
    return 1
  fi
  grep -F 'BUILD.bazel' "$scratch" > "$TEST_UNDECLARED_OUTPUTS_DIR/build-audit-$phase.trace" || match=$?
  rm -- "$scratch"
  [[ "$match" -le 1 ]] || return "$match"
  return "$status"
}
if [[ -n ${BUILD_AUDIT_ARM:-} ]]; then
  audit_copy="$ws/packages/dispatch/BUILD.bazel"
  audit_runfile="$TEST_SRCDIR/_main/packages/dispatch/BUILD.bazel"
  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR"
  case $BUILD_AUDIT_ARM in
    without)
      if [[ -e $audit_copy || -L $audit_copy || -e $audit_runfile || -L $audit_runfile ]]; then
        echo "BUILD_AUDIT unexpected BUILD.bazel at $audit_copy or $audit_runfile" >&2
        exit 1
      fi
      printf 'absent\n' > "$TEST_UNDECLARED_OUTPUTS_DIR/build-audit.state"
      ;;
    trace)
      state=absent
      if [[ -f $audit_copy ]]; then state=present; fi
      control="$TEST_TMPDIR/build-audit-control"
      mkdir -p "$control"
      printf 'audit control\n' > "$control/BUILD.bazel"
      printf '{}\n' > "$control/package.json"
      (cd "$control" && audit_exec positive /bin/cat BUILD.bazel >/dev/null)
      grep -Eq 'open(at|at2)?\(' "$TEST_UNDECLARED_OUTPUTS_DIR/build-audit-positive.trace"
      (cd "$control" && audit_exec negative /bin/cat package.json >/dev/null)
      if [[ -s $TEST_UNDECLARED_OUTPUTS_DIR/build-audit-negative.trace ]]; then
        echo 'BUILD_AUDIT unrelated package.json appeared in the BUILD filter' >&2
        exit 1
      fi
      printf '%s,positive-control-read,negative-control-quiet\n' "$state" > "$TEST_UNDECLARED_OUTPUTS_DIR/build-audit.state"
      ;;
    *) exit 2 ;;
  esac
fi
if [ -n "${BUN_RUNNER_BEFORE:-}" ]; then
  (cd "$ws" && audit_exec before bash -euo pipefail -c "$BUN_RUNNER_BEFORE")
fi''')
    text = replace(text, 'XML_OUTPUT_FILE="$report" env --default-signal=TERM,INT,HUP "${command[@]}" || status=$?', 'XML_OUTPUT_FILE="$report" audit_exec runtime env --default-signal=TERM,INT,HUP "${command[@]}" || status=$?')
    text = replace(text, '  env --default-signal=TERM,INT,HUP "${command[@]}" || status=$?', '  audit_exec runtime env --default-signal=TERM,INT,HUP "${command[@]}" || status=$?')
    runner.write_text(text)
    if arm == 'without':
        build = Path('packages/dispatch/BUILD.bazel')
        text = build.read_text()
        text = replace(text, '_LOCAL_LANE_DATA = glob(\n    ["**"],\n    exclude = [', '_LOCAL_LANE_DATA = glob(\n    ["**"],\n    exclude = [\n        "BUILD.bazel",')
        text = replace(text, '    name = "e2e_shared_inputs",\n    srcs = glob(\n        ["**"],\n        exclude = _E2E_UNREAD + [', '    name = "e2e_shared_inputs",\n    srcs = glob(\n        ["**"],\n        exclude = _E2E_UNREAD + [\n            "BUILD.bazel",')
        build.write_text(text)


def collect(targets, events, testlogs, arm):
    expected = targets.read_text().splitlines()
    assert len(expected) == len(set(expected)) == 65
    summaries = {}
    for line in events.open():
        event = json.loads(line)
        label = event.get('id', {}).get('testSummary', {}).get('label')
        if label:
            summaries[label] = event['testSummary']['overallStatus']
    for label in expected:
        package, name = label.removeprefix('//').split(':')
        folder = testlogs/package/name
        states = sorted(folder.glob('**/build-audit.state'))
        traces = sorted(folder.glob('**/build-audit-before.trace')) + sorted(folder.glob('**/build-audit-runtime.trace'))
        text = [p.read_text(errors='replace') for p in traces]
        calls = [line for s in text for line in s.splitlines() if 'BUILD.bazel' in line]
        print(label, summaries.get(label,'MISSING'), [s.read_text().strip() for s in states], len(traces), 'BUILD_FILE_SYSCALLS', len(calls), flush=True)
        for call in calls:
            print(' BUILD_ACCESS', label, call, flush=True)
    print('AUDIT_SUMMARY', arm, 'expected', len(expected), 'summaries', len(summaries), dict(Counter(summaries.values())), flush=True)
    if set(expected) != summaries.keys() or set(summaries.values()) != {'PASSED'}:
        raise SystemExit('not all 65 tests ran and passed')
    for label in expected:
        package, name = label.removeprefix('//').split(':')
        states = list((testlogs/package/name).glob('**/build-audit.state'))
        want = ('absent',) if arm == 'without' else tuple(
            state + ',positive-control-read,negative-control-quiet' for state in ('present', 'absent')
        )
        if not states or any(s.read_text().strip() not in want for s in states):
            raise SystemExit(f'unobserved or wrong staged file state: {label}')


if sys.argv[1] == 'instrument':
    instrument(sys.argv[2])
else:
    collect(*map(Path,sys.argv[2:5]),sys.argv[5])
