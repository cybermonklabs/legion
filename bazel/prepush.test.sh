#!/usr/bin/env bash
# The real consumer and selector over committed, isolated Git fixtures. Bazel, bootstrap
# transport and the built native CLI are stand-ins; no live graph, remote or product test runs.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"
work=$(mktemp -d)
trap 'timeout -k 1 3 rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$work/bin"
real_git=$(command -v git)
# Every fixture command has a directory and no inherited pod Git, auth or session state.
fixture_env=(env -i "PATH=$PATH" "HOME=$work/home" "TMPDIR=$work/tmp" GIT_CONFIG_NOSYSTEM=1
  GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file GIT_TERMINAL_PROMPT=0)
git_at() { "${fixture_env[@]}" timeout -k 1 3 git -C "$1" "${@:2}"; }

# Log only the named context/configuration facts, not the environment or credentials.
cat > "$work/bin/git" <<'SH'
#!/usr/bin/env bash
if [ -n "${PROBE_GIT_LOG:-}" ]; then
  python3 - <<'PY'
import json
import os
keys = ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_OBJECT_DIRECTORY',
        'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'GIT_COMMON_DIR', 'GIT_PREFIX', 'GIT_CONFIG_PARAMETERS',
        'GIT_CONFIG_COUNT', 'GIT_CONFIG_KEY_0', 'GIT_CONFIG_VALUE_0', 'GIT_TERMINAL_PROMPT')
with open(os.environ['PROBE_GIT_LOG'], 'a') as output:
    output.write(json.dumps({key: os.environ.get(key) for key in keys}) + '\n')
PY
fi
exec "$TEST_REAL_GIT" "$@"
SH
chmod +x "$work/bin/git"

# The stand-in reads its behavior and source from the worktree Bazel actually runs in.
# Its query interpreter is limited to the fixtures' exact patterns and query operators.
cat > "$work/bazel" <<'PY'
#!/usr/bin/env python3
import json
import os
from pathlib import Path
import re
import signal
import sys

args = sys.argv[1:]
commands = {'query', 'build', 'run', 'info', 'test'}
index = next(i for i, word in enumerate(args) if word in commands)
command, flags = args[index], args[index + 1:]
mode = Path('case').read_text().strip()
carrier = os.environ.get('LEGION_LINT_INPUTS_DIR')
fact = Path(carrier) / 'schema1-fixture' if carrier else None
with open(os.environ['PROBE_LOG'], 'a') as output:
    output.write(json.dumps({'command': command, 'argv': args, 'cwd': os.getcwd(),
                            'source': Path('source.txt').read_text().strip(),
                            'carrier': carrier,
                            'comparison': json.loads(fact.read_text())['comparison'] if fact and fact.is_file() else None,
                            'reads_base': os.environ.get('READS_BASE'),
                            'precedence': os.environ.get('PRECEDENCE'),
                            'forward': os.environ.get('FORWARDED')}) + '\n')
labels = {'//checks:quality', '//checks:behavior', '//later:quality'}
if command == 'query':
    query_file = next((word.split('=', 1)[1] for word in flags if word.startswith('--query_file=')), None)
    text = Path(query_file).read_text() if query_file else flags[-1]
    if text == '//tools/bazelci/cmd/lint-inputs':
        if mode == 'missing-producer':
            sys.exit(1)
        print('//tools/bazelci/cmd/lint-inputs:lint-inputs')
        sys.exit(0)
    if mode == 'failed-selector':
        sys.exit(7)
    tokens = re.findall(r'"[^"]*"|\(|\)|\+|-|tests|[^\s()+]+', text)
    position = 0
    def atom():
        global position
        token = tokens[position]
        position += 1
        if token == 'tests':
            return atom()
        if token == '(':
            result = expression()
            assert tokens[position] == ')'
            position += 1
            return result
        pattern = token.strip('"')
        if pattern == '//...':
            return set(labels)
        if pattern.endswith('/...'):
            prefix = pattern[:-4]
            return {label for label in labels if label.startswith(prefix + ':') or label.startswith(prefix + '/')}
        return {pattern} & labels
    def expression():
        global position
        result = atom()
        while position < len(tokens) and tokens[position] in ('+', '-'):
            operator = tokens[position]
            position += 1
            other = atom()
            result = result | other if operator == '+' else result - other
        return result
    print('\n'.join(sorted(expression())))
    sys.exit(0)
if command == 'run':
    if mode == 'failed-collector':
        sys.exit(9)
    assert '//tools/bazelci/cmd/lint-inputs' in flags and '--' in flags
    assert '--event' in flags and flags[flags.index('--event') + 1] == 'local'
    out = Path(flags[flags.index('--out') + 1])
    out.mkdir()
    comparison = {'kind': 'none'} if '--no-base' in flags else {'kind': 'base', 'base': flags[flags.index('--base') + 1]}
    (out / 'schema1-fixture').write_text(json.dumps({'comparison': comparison}))
    sys.exit(0)
if command == 'build':
    assert '//tools/bazelci/cmd/bazel-cache' in flags
    destination = Path(os.environ['PROBE_BIN']) / 'tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache'
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_bytes(Path('native-reader').read_bytes())
    destination.chmod(0o700)
    sys.exit(0)
if command == 'info':
    assert flags[-1] == 'bazel-bin'
    print(os.environ['PROBE_BIN'])
    sys.exit(0)
assert command == 'test'
assert args.count('--batch') == 1
assert sum(word.startswith('--output_base=') for word in args) == 1
assert '--keep_going' in args
assert '--repo_env=LEGION_LINT_INPUTS_DIR' in args
assert os.environ.get('LEGION_LINT_INPUTS_DIR')
assert (Path(os.environ['LEGION_LINT_INPUTS_DIR']) / 'schema1-fixture').is_file()
requested = Path(next(word.split('=', 1)[1] for word in flags if word.startswith('--target_pattern_file='))).read_text().splitlines()
assert '//checks:behavior' not in requested, 'the consumer executed product behavior'
assert set(requested) <= {'//checks:quality', '//later:quality'}
for name in ('profile', 'execution_log_compact_file'):
    Path(next(word.split('=', 1)[1] for word in flags if word.startswith('--' + name + '='))).write_text('native fixture evidence\n')
bep = Path(next(word.split('=', 1)[1] for word in flags if word.startswith('--build_event_json_file=')))
later = requested == ['//later:quality']
if mode != 'missing-bep' and not (mode == 'fail-then-incomplete' and later):
    outcome = 'FAIL' if mode in ('fail-then-incomplete', 'signal-failure', 'record-failure', 'no-base-failure') and not later else 'PASS'
    bep.write_text(json.dumps({'labels': requested, 'outcome': outcome, 'pid': os.getpid(), 'mode': mode}) + '\n')
if mode == 'signal':
    print('fixture: producer waiting', file=sys.stderr, flush=True)
    signal.pause()
if mode == 'signal-failure':
    signal.pause()
sys.exit(1 if mode in ('fail-then-incomplete', 'no-base-failure') and not later else 0)
PY
chmod +x "$work/bazel"

# The native CLI stand-in exposes the documented JSON/status/marker protocol. It observes
# its growing fixture BEP, records failures before emitting JSON, and checks control-pipe EOF
# only arrives after the producer is reaped. The real native reader has its own Go tests.
cat > "$work/native-reader" <<'PY'
#!/usr/bin/env python3
import json
import os
from pathlib import Path
import select
import stat
import sys

args = sys.argv[1:]
assert args[0] == 'verdict'
requested = Path(args[args.index('--requested') + 1]).read_text().splitlines()
bep = Path(args[-1])
marker = Path(args[args.index('--failure-marker') + 1]) if '--follow' in args else None
if marker is not None:
    assert stat.S_ISFIFO(os.fstat(0).st_mode), 'follow control stdin is not a pipe'
    assert not marker.exists() or marker.stat().st_size == 0, 'the consumer reused a nonfresh marker'
recorded = False
data = None
while True:
    # As the native follower does: sample the producer's completion before the read, so a final
    # write that lands just before control EOF is read in the same pass, never dropped.
    done = marker is None or bool(select.select([0], [], [], 0.01)[0] and os.read(0, 1) == b'')
    text = bep.read_text() if bep.exists() else ''
    if text:
        data = json.loads(text)
        if data['outcome'] == 'FAIL' and not recorded and marker is not None:
            if data['mode'] == 'record-failure':
                sys.exit(3)
            with marker.open('a') as output:
                output.write(json.dumps({'label': requested[0], 'configuration': 'native-config',
                                         'event': 1, 'reasons': ['native fixture failure']}) + '\n')
                output.flush()
                os.fsync(output.fileno())
            recorded = True
            if data['mode'] == 'signal-failure':
                print('fixture: failure recorded', file=sys.stderr, flush=True)
    if done:
        break
if data:
    try:
        os.kill(data['pid'], 0)
    except ProcessLookupError:
        pass
    else:
        sys.exit('control EOF preceded producer exit/reap')
outcome = data['outcome'] if data else 'INCOMPLETE'
complete = bool(data)
reasons = ['native fixture failure'] if outcome == 'FAIL' else [] if complete else ['missing terminal BEP']
print(json.dumps({'outcome': outcome, 'complete': complete, 'reasons': reasons,
                  'targets': [{'label': label, 'outcome': outcome, 'complete': complete,
                               'reasons': reasons, 'configurations': [
                                   {'configuration': 'native-config', 'outcome': outcome,
                                    'complete': complete, 'reasons': reasons}]} for label in requested]}))
PY
chmod +x "$work/native-reader"

# repo <case>: an isolated committed H. All executable definitions/pins/selection metadata
# the consumer will read are in the fixture; only the entry script is supplied by this checkout.
repo() {
  local mode=$1
  root="$work/$mode"
  mkdir -p "$root/bazel" "$root/.github/scripts" "$root/.github/actions/setup-bazel" \
    "$root/.github/ci" "$root/.github/workflows" "$root/tools/bazelci/cmd/lint-inputs"
  cp "$script_dir/bazel-select.sh" "$script_dir/bazel_patterns.py" "$root/bazel/"
  cp "$script_dir/../.github/scripts/ci-ok-classes.jq" "$script_dir/../.github/scripts/ci_ok_classes.py" \
    "$script_dir/../.github/scripts/ci_router_outputs.py" "$script_dir/../.github/scripts/fetch-depth-if-shallow.sh" "$root/.github/scripts/"
  cp "$work/bazel" "$root/stand-in-bazel"
  cp "$work/native-reader" "$root/native-reader"
  printf '%s\n' "$mode" > "$root/case"
  printf 'module(name = "fixture")\n' > "$root/MODULE.bazel"
  printf 'fixture-bazel-pin\n' > "$root/.bazelversion"
  printf 'fixture pin manifest\n' > "$root/.github/ci-tools.yaml"
  printf 'declared producer fixture\n' > "$root/tools/bazelci/cmd/lint-inputs/BUILD.bazel"
  cat > "$root/.github/actions/setup-bazel/bootstrap.sh" <<'SH'
setup_bazel_install() {
  [ "$(cat "$1/case")" != failed-setup ] || return 7
  [ "$(cat "$1/.bazelversion")" = fixture-bazel-pin ] || return 8
  [ "$(cat "$1/.github/ci-tools.yaml")" = 'fixture pin manifest' ] || return 8
  mkdir -p "$2" "$3"
  cp "$1/stand-in-bazel" "$2/bazel"
  chmod +x "$2/bazel"
  export PATH="$2:$PATH" BAZELISK_HOME="$3" BAZELISK_VERIFY_SHA256=fixture-digest
  printf '%s\n' "$4" >> "$PROBE_SETUP"
}
SH
  cat > "$root/bazel/affected.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
[ "$(cat case)" != failed-affected ] || exit 8
mkdir -p "$BAZEL_AFFECTED_DIR"
: > "$BAZEL_AFFECTED_DIR/bazel-diff.txt"
if [ "$(cat case)" != empty-affected ] && [ "$(cat case)" != genuine-empty ]; then
  printf '//later:quality\n' | tee "$BAZEL_AFFECTED_DIR/bazel-diff.txt"
fi
SH
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
on: [pull_request, merge_group]
jobs:
  changes:
    runs-on: ubuntu-24.04
    outputs:
      text_checks: ${{ steps.select.outputs.text_checks }}
      bazel_units: ${{ steps.select.outputs.bazel_units }}
      selector_failed: ${{ steps.select.outputs.selector_failed }}
      pull_request: ${{ steps.event.outputs.pull_request }}
    steps:
      - id: event
        run: bazel/bazel-select.sh event-fields
      - id: plan
        run: bazel/bazel-select.sh plan
      - id: affected
        run: bazel/affected.sh "$BASE" "$HEAD"
      - id: select
        run: bazel/bazel-select.sh answer
  lint:
    needs: changes
    uses: ./.github/workflows/lint.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
  text-checks:
    needs: changes
    if: needs.changes.outputs.text_checks == 'true'
    uses: ./.github/workflows/later.yaml
    with:
      ci-ok-changes: ${{ toJSON(needs.changes) }}
YAML
  cat > "$root/.github/workflows/lint.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
env:
  PRECEDENCE: workflow
  FORWARDED: workflow-value
jobs:
  lint:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: lint/lint
      BAZEL_TARGETS: //checks/...
      PRECEDENCE: job
    steps:
      - uses: ./.github/actions/setup-bazel
      - uses: ./.github/actions/bazel-test
        env:
          PRECEDENCE: step
          FORWARDED: step-value
        with:
          job: lint
          unit: lint
          changes: ${{ inputs.ci-ok-changes }}
          startup-flags: --host_jvm_args=-Xmx1g
          flags: --config=workflow-quality --test_env=FORWARDED --test_arg=\literal
YAML
  cat > "$root/.github/workflows/later.yaml" <<'YAML'
on:
  workflow_call:
    inputs:
      ci-ok-changes:
        type: string
jobs:
  later:
    runs-on: ubuntu-24.04
    env:
      BAZEL_UNIT: text-checks/text-checks
      BAZEL_TARGETS: //later/...
      READS_BASE: "true"
    steps:
      - uses: ./.github/actions/bazel-test
        with:
          job: text-checks
          unit: text-checks
          changes: ${{ inputs.ci-ok-changes }}
          flags: --config=later
YAML
  cat > "$root/.github/ci/configurations.json" <<'JSON'
{"configurations":[
 {"name":"quality-overlay-not-command-authority","command":"test","flags":["--config=not-workflow"],"pattern_sets":[
  {"from":"lint/lint","patterns":["//checks:quality"],"quality":true},
  {"from":"lint/lint","patterns":["//checks:behavior"],"quality":false},
  {"from":"text-checks/text-checks","patterns":["//later:quality"],"quality":true}]}]}
JSON
  # Scenario construction changes committed CI facts, never a caller override of the consumer.
  python3 - "$root" "$mode" <<'PY'
import json
from pathlib import Path
import sys
root, mode = Path(sys.argv[1]), sys.argv[2]
if mode == 'genuine-empty':
    path = root / '.github/workflows/lint.yaml'
    path.write_text(path.read_text().replace('      - uses: ./.github/actions/bazel-test',
                                           '      - if: false\n        uses: ./.github/actions/bazel-test'))
if mode in ('missing-marks', 'malformed-catalog', 'unmatched-quality'):
    path = root / '.github/ci/configurations.json'
    catalog = json.loads(path.read_text())
    for entry in catalog['configurations'][0]['pattern_sets']:
        entry['quality'] = False if mode == 'missing-marks' else 'yes' if mode == 'malformed-catalog' else entry['quality']
    if mode == 'unmatched-quality':
        catalog['configurations'][0]['pattern_sets'][0]['from'] = 'absent/unit'
    path.write_text(json.dumps(catalog))
if mode == 'missing-catalog':
    (root / '.github/ci/configurations.json').unlink()
if mode == 'unresolved-invocation':
    path = root / '.github/workflows/lint.yaml'
    path.write_text(path.read_text().replace('--config=workflow-quality',
        '--config=workflow-quality --test_filter=${{ steps.filter.outputs.config }}'))
if mode == 'unsupported':
    path = root / '.github/workflows/ci.yaml'
    path.write_text(path.read_text().replace('run: bazel/bazel-select.sh plan', 'run: echo required-interface'))
PY
  git_at "$root" init -q
  git_at "$root" config user.name Fixture
  git_at "$root" config user.email fixture@example.invalid
  git_at "$root" add -A
  git_at "$root" commit -qm base
  git_at "$root" tag base
  printf 'committed-head\n' > "$root/source.txt"
  git_at "$root" add source.txt
  git_at "$root" commit -qm head
  head=$(git_at "$root" rev-parse HEAD)
}

run_case() {
  local ref=${1:-base}
  shift || true
  mkdir -p "$root/scratch-parent" "$root/probe-bin"
  status=0
  (cd "$root" && "${fixture_env[@]}" "PATH=$work/bin:$PATH" "TEST_REAL_GIT=$real_git" \
    "PREPUSH_CACHE=$root/cache" "PREPUSH_SCRATCH_PARENT=$root/scratch-parent" \
    "PREPUSH_FAILURE_MARKER=$root/failures" "PREPUSH_EVIDENCE_DIR=$root/evidence" \
    "PROBE_LOG=$root/bazel.jsonl" "PROBE_BIN=$root/probe-bin" "PROBE_SETUP=$root/setup.log" \
    "PROBE_GIT_LOG=$root/git.jsonl" GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=fixture.kept \
    GIT_CONFIG_VALUE_0=kept GIT_TERMINAL_PROMPT=0 "$@" \
    bash "$script_dir/prepush.sh" "$head" "$ref") > "$root/stdout" 2> "$root/stderr" || status=$?
  out=$(cat "$root/stderr")
}
# Assert consumer-visible execution, not generated source or mock command echoes.
executed() {
  python3 - "$root/bazel.jsonl" <<'PY'
import json
from pathlib import Path
import sys
path = Path(sys.argv[1])
rows = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
print(json.dumps([row['argv'] for row in rows if row['command'] == 'test'], separators=(',', ':')))
PY
}
no_owned_registration() {
  local registrations
  registrations=$(git_at "$root" worktree list --porcelain)
  [[ "$registrations" != *"$root/scratch-parent/"* ]] && echo true || echo false
}

printf 'case: H isolation, mixed quality/behavior, effective argv/env and normal cleanup\n'
repo pass
git_at "$root" worktree add --quiet --detach "$root/live" "$head"
git_at "$root" worktree add --quiet --detach "$root/abandoned" "$head"
timeout -k 1 3 rm -rf -- "$root/abandoned"
mkdir -p "$root/foreign"
git_at "$root/foreign" init -q
printf 'dirty caller\n' > "$root/source.txt"
git_at "$root" add source.txt
printf 'exit 91\n' > "$root/bazel/bazel-select.sh"
printf 'caller-pin\n' > "$root/.bazelversion"
printf 'return 92\n' > "$root/.github/actions/setup-bazel/bootstrap.sh"
printf 'not json\n' > "$root/.github/ci/configurations.json"
run_case base "GIT_DIR=$root/foreign/.git" "GIT_INDEX_FILE=$root/foreign/.git/index" \
  "GIT_WORK_TREE=$root/foreign" "GIT_OBJECT_DIRECTORY=$root/foreign/.git/objects" \
  "GIT_ALTERNATE_OBJECT_DIRECTORIES=$root/foreign/.git/objects" "GIT_COMMON_DIR=$root/foreign/.git" \
  GIT_PREFIX=foreign/ GIT_CONFIG_PARAMETERS=invalid-caller-context \
  GITHUB_EVENT_NAME=pull_request GITHUB_ACTIONS=true CI=true
check 'PASS exits 0 and stdout stays empty' "$(is "$status/$(cat "$root/stdout")" '0/')"
check 'reports the fixed local interface, H and excluded behavior' \
  "$(is "$(contains "$out" "H=$head")/$(contains "$out" 'interface=affected')/$(contains "$out" 'excluded behavior (CI/off-pod): //checks:behavior')" true/true/true)"
check 'only committed source, quality labels and workflow argv/env execute; one collector/build/output base' "$(python3 - "$root" <<'PY'
import json
from pathlib import Path
import sys
root = Path(sys.argv[1])
rows = [json.loads(line) for line in (root / 'bazel.jsonl').read_text().splitlines()]
tests = [row for row in rows if row['command'] == 'test']
first = next((row for row in tests if '--config=workflow-quality' in row['argv']), {})
args = first.get('argv', [])
okay = (len(tests) == 2 and first.get('precedence') == 'step' and first.get('forward') == 'step-value'
        and '--test_arg=\\literal' in args and not any('--config=not-workflow' in row['argv'] for row in tests)
        and all(row['source'] == 'committed-head' and '/worktrees/head' in row['cwd'] for row in rows)
        and sum(row['command'] == 'run' for row in rows) == 1
        and sum(row['command'] == 'build' for row in rows) == 1
        and len({word for row in rows for word in row['argv'] if word.startswith('--output_base=')}) == 1)
git = [json.loads(line) for line in (root / 'git.jsonl').read_text().splitlines()]
context = ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_OBJECT_DIRECTORY',
           'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'GIT_COMMON_DIR', 'GIT_PREFIX', 'GIT_CONFIG_PARAMETERS')
okay &= bool(git) and all(all(row[key] is None for key in context)
                        and row['GIT_CONFIG_COUNT'] == '1' and row['GIT_CONFIG_KEY_0'] == 'fixture.kept'
                        and row['GIT_CONFIG_VALUE_0'] == 'kept' and row['GIT_TERMINAL_PROMPT'] == '0' for row in git)
print(str(okay).lower())
PY
)"
check 'private worktree and registration are gone; supplied scratch parent survives' \
  "$(is "$(no_owned_registration)/$([ -d "$root/scratch-parent" ] && echo true || echo false)" true/true)"
registrations=$(git_at "$root" worktree list --porcelain)
check 'normal cleanup preserves another live and another abandoned registration' \
  "$(is "$(contains "$registrations" "$root/live")/$(contains "$registrations" "$root/abandoned")" true/true)"
check 'native evidence survives private cleanup' \
  "$([ -s "$root/evidence/groups/1/bep.json" ] && [ -s "$root/evidence/groups/1/profile.json" ] && [ -s "$root/evidence/groups/1/execution.log" ] && echo true || echo false)"

for mode in missing-tip orphan; do
  echo "case: $mode stays incomplete while whole-tree quality checks run with --no-base"
  repo "$mode"
  ref=not-available
  if [ "$mode" = orphan ]; then
    tree=$(git_at "$root" rev-parse HEAD^{tree})
    ref=$(git_at "$root" commit-tree "$tree" -m orphan)
  fi
  run_case "$ref"
  check 'no-base status is 3 and no B is fabricated' "$(is "$status/$(contains "$out" 'no B:')" 3/true)"
  check 'the real collector glue uses --no-base and quality work still executes' "$(python3 - "$root/bazel.jsonl" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
collect = [row for row in rows if row['command'] == 'run']
print(str(len(collect) == 1 and '--no-base' in collect[0]['argv'] and '--base' not in collect[0]['argv']
          and any(row['command'] == 'test' for row in rows)).lower())
PY
)"
done

echo 'case: no base still runs the base-reading quality pair and keeps another pair failure'
repo no-base-failure
run_case not-available
check 'known FAIL wins over the explicit missing-base incompleteness' \
  "$(is "$status/$(contains "$out" 'no B:')" 1/true)"
check 'both pairs receive comparison.kind=none; the declared base reader is not excluded' "$(python3 - "$root" <<'PY'
import json
from pathlib import Path
import sys
root = Path(sys.argv[1])
rows = [json.loads(line) for line in (root / 'bazel.jsonl').read_text().splitlines()]
checks = [row for row in rows if row['command'] == 'test']
print(str(len(checks) == 2 and all(row['comparison'] == {'kind': 'none'} for row in checks)
          and any(row['reads_base'] == 'true' and '--config=later' in row['argv'] for row in checks)
          and (root / 'failures').stat().st_size > 0).lower())
PY
)"

for mode in empty-affected genuine-empty missing-marks missing-catalog malformed-catalog unmatched-quality failed-selector \
  failed-affected failed-setup failed-collector missing-producer unsupported unresolved-invocation missing-bep record-failure; do
  echo "case: $mode"
  repo "$mode"
  run_case
  expected=3
  case "$mode" in empty-affected | genuine-empty) expected=0 ;; record-failure) expected=1 ;; esac
  check "$mode exits $expected" "$(is "$status" "$expected")"
  case "$mode" in
    empty-affected)
      check 'always-run quality still executes with no affected label' "$(is "$(executed | jq length)" 1)"
      ;;
    genuine-empty)
      check 'CI-proved empty quality selection executes no check' "$(is "$(executed)" '[]')"
      check 'empty selection is explained' "$(contains "$out" 'no eligible quality labels in the successful CI export')"
      ;;
    unresolved-invocation)
      check 'unresolved quality is named; the later complete group still runs' \
        "$(is "$(contains "$out" 'unresolved execution data')/$(executed | jq length)" true/1)"
      ;;
    missing-bep)
      check 'missing terminal result is not a pass' "$(contains "$out" 'missing terminal BEP')"
      ;;
    record-failure)
      check 'native exit 3 preserves confirmed FAIL and leaves recovery scratch' \
        "$(is "$(contains "$out" 'could not record it (exit 3)')/$(contains "$out" 'recovery scratch retained')" true/true)"
      ;;
    *)
      check 'failed preparation or metadata never executes checks' "$(is "$(executed)" '[]')"
      ;;
  esac
done

# Drive stderr live so the assertion observes the marker at the first FAIL output, not merely
# after process completion. Signals use producer/follower barriers, not a startup sleep.
monitored_case() {
  local mode=$1
  mkdir -p "$root/scratch-parent" "$root/probe-bin"
  "${fixture_env[@]}" python3 - "$root" "$script_dir/prepush.sh" "$head" "$mode" "$work/bin:$PATH" "$real_git" <<'PY'
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
root, script, head, mode, path, real_git = sys.argv[1:]
root = Path(root)
env = dict(os.environ, PATH=path, TEST_REAL_GIT=real_git, PREPUSH_CACHE=str(root / 'cache'),
           PREPUSH_SCRATCH_PARENT=str(root / 'scratch-parent'), PREPUSH_FAILURE_MARKER=str(root / 'failures'),
           PREPUSH_EVIDENCE_DIR=str(root / 'evidence'), PROBE_LOG=str(root / 'bazel.jsonl'),
           PROBE_BIN=str(root / 'probe-bin'), PROBE_SETUP=str(root / 'setup.log'))
process = subprocess.Popen(['bash', script, head, 'base'], cwd=root, env=env,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
lines, sent, before_output = [], False, False
# One overall guard. A stuck consumer fails the harness instead of blocking CI forever.
def deadline(_signum, _frame):
    process.kill()
    raise RuntimeError('consumer did not reach its barrier or finish within 30 seconds')
signal.signal(signal.SIGALRM, deadline)
signal.alarm(30)
for line in process.stderr:
    lines.append(line)
    if '//checks:quality: FAIL' in line:
        before_output = (root / 'failures').is_file() and (root / 'failures').stat().st_size > 0
    barrier = 'fixture: failure recorded' if mode == 'signal-failure' else 'fixture: producer waiting'
    if mode.startswith('signal') and barrier in line and not sent:
        process.send_signal(signal.SIGTERM)
        sent = True
status = process.wait(timeout=5)
signal.alarm(0)
(root / 'stderr').write_text(''.join(lines))
(root / 'stdout').write_text(process.stdout.read())
(root / 'observed.json').write_text(json.dumps({'status': status, 'marker_before_fail': before_output, 'signal_sent': sent}))
PY
  status=$(jq -r .status "$root/observed.json")
  out=$(cat "$root/stderr")
}

echo 'case: a recorded failure precedes output and survives a later incomplete group'
repo fail-then-incomplete
monitored_case fail-then-incomplete
check 'confirmed FAIL wins over the later missing result' "$(is "$status" 1)"
check 'native failure bytes already exist at the first printed FAIL' "$(is "$(jq -r .marker_before_fail "$root/observed.json")" true)"
check 'each group has a fresh native marker and the first failure remains in the aggregate' \
  "$(is "$(jq -r .label "$root/failures")/$(jq -r .label "$root/evidence/groups/1/native-failures")/$(contains "$out" 'missing terminal BEP')" '//checks:quality///checks:quality/true')"

for mode in signal signal-failure; do
  echo "case: $mode cleans only its owned worktree/registration and retains unaggregated recovery evidence"
  repo "$mode"
  git_at "$root" worktree add --quiet --detach "$root/live" "$head"
  git_at "$root" worktree add --quiet --detach "$root/abandoned" "$head"
  timeout -k 1 3 rm -rf -- "$root/abandoned"
  monitored_case "$mode"
  check 'the named producer/follower barrier was reached before SIGTERM' "$(is "$(jq -r .signal_sent "$root/observed.json")" true)"
  check 'the owned worktree registration is removed' "$(no_owned_registration)"
  registrations=$(git_at "$root" worktree list --porcelain)
  check 'another live and another abandoned registration both survive' \
    "$(is "$(contains "$registrations" "$root/live")/$(contains "$registrations" "$root/abandoned")" true/true)"
  check 'recovery scratch and its H identity survive cancellation' "$(python3 - "$root" "$head" <<'PY'
from pathlib import Path
import sys
root = Path(sys.argv[1])
owned = list((root / 'scratch-parent').glob('prepush.*'))
print(str(len(owned) == 1 and (owned[0] / 'head').read_text().strip() == sys.argv[2]
          and (owned[0] / 'keep').is_file()).lower())
PY
)"
  if [ "$mode" = signal-failure ]; then
    check 'a recorded native failure still wins on the signal path' "$(is "$status" 1)"
    check 'the native unaggregated failure remains at the documented recovery path' "$(python3 - "$root" <<'PY'
import json
from pathlib import Path
import sys
paths = list((Path(sys.argv[1]) / 'scratch-parent').glob('prepush.*/groups/*/native-failures'))
print(str(any(path.stat().st_size and json.loads(path.read_text())['label'] == '//checks:quality' for path in paths)).lower())
PY
)"
  else
    check 'a signal without a known failure is incomplete, not FAIL' "$(is "$status" 3)"
  fi
done

echo 'case: failed mktemp has no owned scratch to remove'
repo failed-mktemp
mkdir -p "$root/probe-bin"
run_case base "PREPUSH_SCRATCH_PARENT=$root/not-created/parent"
check 'allocation failure is incomplete and names that nothing was removed' \
  "$(is "$status/$(contains "$out" 'nothing removed')" 3/true)"
check 'the fixture repository still resolves H and has no consumer registration' \
  "$(is "$(git_at "$root" rev-parse HEAD)/$(no_owned_registration)" "$head/true")"

summary 'bazel/prepush.sh'
