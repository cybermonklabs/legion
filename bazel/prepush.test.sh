#!/usr/bin/env bash
# The real consumer and native verdict reader over committed, isolated Git fixtures.
# Bazel/bootstrap transport stand-ins write the shared plan and real-format native events.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/../.github/scripts/test-lib.sh"
work=$(mktemp -d)
trap 'timeout -k 1 3 rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$work/bin"
consumer_script=$script_dir/prepush.sh
# These controls deliberately make this harness fail. They do not change the checkout.
if [ "${1:-}" = --mutant ] && [ "$#" -eq 2 ]; then
  consumer_script=$work/prepush.sh
  python3 - "$script_dir/prepush.sh" "$consumer_script" "$2" <<'PY'
from pathlib import Path
import sys
source, destination, mutant = sys.argv[1:]
changes = {
    'exit-one-is-failure': ('missing(f"{context}: run exited 1 without a confirmed failed check")', 'failed = True'),
    'incomplete-is-pass': ('missing(f"{context}: run reported incomplete (exit {run_status}); see target reasons above")',
                           'say(f"{context}: planted incomplete-as-pass fault")'),
}
if mutant not in changes:
    sys.exit('unknown mutant: ' + mutant)
old, new = changes[mutant]
text = Path(source).read_text()
assert text.count(old) == 1, 'the planted fault no longer has one insertion point'
Path(destination).write_text(text.replace(old, new))
PY
elif [ "$#" -ne 0 ]; then
  echo 'usage: bazel/prepush.test.sh [--mutant exit-one-is-failure|incomplete-is-pass]' >&2
  exit 2
fi

# Bazel supplies the real CLI as data. A direct bash run builds that one program once,
# unless its caller supplies an already-built binary (also useful to planted-fault runs).
native_reader=${PREPUSH_TEST_BAZEL_CACHE:-$script_dir/../tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache}
if [ ! -x "$native_reader" ]; then
  [ -z "${PREPUSH_TEST_BAZEL_CACHE:-}" ] || { echo "no executable native reader: $native_reader" >&2; exit 1; }
  native_reader=$work/bazel-cache
  go -C "$script_dir/../tools" build -o "$native_reader" ./bazelci/cmd/bazel-cache
fi
native_reader=$(cd "$(dirname "$native_reader")" && printf '%s/%s\n' "$PWD" "$(basename "$native_reader")")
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
if [[ " $* " == *' merge-base '* ]]; then
  case "${PROBE_GIT_MODE:-}" in
    broken-merge-base) exit 128 ;;
    slow-merge-base) exec sleep 20 ;;
  esac
fi
exec "$TEST_REAL_GIT" "$@"
SH
chmod +x "$work/bin/git"

# The stand-in reads only the committed fixture in the worktree Bazel actually uses.
# plan owns quality membership; run owns group commands. The consumer reads neither list.
cat > "$work/bazel" <<'PY'
#!/usr/bin/env python3
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import time
import uuid

PRODUCER = '//tools/bazelci/cmd/lint-inputs'
PLANNER = '//tools/bazelci/cmd/bazel-shards'
args = sys.argv[1:]
index = next(i for i, word in enumerate(args) if word in {'query', 'build', 'run', 'info', 'test'})
command, flags = args[index], args[index + 1:]
mode = Path('case').read_text().strip()
carrier = os.environ.get('LEGION_LINT_INPUTS_DIR')
fact = Path(carrier) / 'schema1-fixture' if carrier else None
with open(os.environ['PROBE_LOG'], 'a') as output:
    output.write(json.dumps({'command': command, 'argv': args, 'cwd': os.getcwd(),
                            'source': Path('source.txt').read_text().strip(), 'carrier': carrier,
                            'tmpdir': os.environ.get('TMPDIR'),
                            'comparison': json.loads(fact.read_text())['comparison'] if fact and fact.is_file() else None,
                            'github_event': os.environ.get('GITHUB_EVENT_NAME'), 'ci': os.environ.get('CI')}) + '\n')
assert args.count('--batch') == 1
assert sum(word.startswith('--output_base=') for word in args) == 1


def value(name, words=flags):
    return words[words.index(name) + 1]


if command == 'run' and PRODUCER in flags:
    assert flags[:3] == ['--config=ci', PRODUCER, '--']
    assert value('--event') == 'local' and value('--head') == subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
    if mode in ('failed-collector', 'missing-producer'):
        sys.exit('fixture: committed-input collection refused')
    out = Path(value('--out'))
    out.mkdir()
    comparison = {'kind': 'none'} if '--no-base' in flags else {'kind': 'base', 'base': value('--base')}
    (out / 'schema1-fixture').write_text(json.dumps({'comparison': comparison}))
    sys.exit(0)
if command == 'run' and PLANNER in flags:
    assert flags[:3] == ['--config=ci', PLANNER, '--']
    verb = flags[3]
    if verb == 'plan' and '--help' in flags:
        print('Usage of bazel-shards plan:', file=sys.stderr)
        if mode != 'no-base-unsupported':
            print('  -no-base\n        plan the empty local event with no base', file=sys.stderr)
        sys.exit(2)
    assert carrier and fact.is_file()
    if verb == 'plan':
        assert '--quality' in flags and value('--event-name') == ''
        assert value('--shards-x64') == value('--shards-arm64') == '1'
        assert value('--configurations') == '.github/ci/configurations.json'
        assert value('--workflow') == '.github/workflows/ci.yaml'
        assert value('--cold-seconds') == '.github/ci/cold-seconds.tsv'
        assert value('--registry-mode') == 'head' and value('--root') == os.getcwd()
        if mode == 'failed-plan':
            print('fixture: required-target query failed', file=sys.stderr)
            sys.exit(8)
        plan = {'head': subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip(),
                'ci_base_sha': '' if '--no-base' in flags else value('--base'), 'registry_mode': 'head',
                'query_seconds': 0, 'shard': [], 'browser': [], 'lint': []}
        path = Path(value('--out'))
        catalog = json.loads(Path(value('--configurations')).read_text())
        marked = False
        for config in catalog['configurations']:
            sets = [entry for entry in config['pattern_sets'] if entry.get('quality') is True]
            marked |= bool(sets)
            if not sets or mode == 'genuine-empty':
                continue
            labels = sorted({label for entry in sets for label in entry['patterns']})
            job = config['job']
            name = 'arm64-1' if job == 'shard' else 'alone' if job == 'browser' else 'lint'
            if not plan[job]:
                plan[job].append({'entry': name, 'architecture': 'arm64', 'runs_on': 'ubuntu-24.04-arm', 'groups': []})
            labels_file = f'plan-labels/{name}/{config["name"]}.txt'
            destination = path.parent / labels_file
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_text(''.join(label + '\n' for label in labels))
            plan[job][0]['groups'].append({'configuration': config['name'], 'command': 'test',
                                         'startup_flags': config.get('startup_flags', []), 'flags': config['flags'],
                                         'labels_file': labels_file, 'count': len(labels)})
        if not marked:
            sys.exit('fixture: no quality-marked pattern set')
        if mode == 'wrong-plan-head':
            plan['head'] = 'not-H'
        if mode == 'conflicting-startup':
            plan['shard'][0]['groups'][0]['startup_flags'] = ['--output_base=/unowned']
        if mode == 'missing-label-file':
            destination.unlink()
        if mode == 'wrong-label-count':
            plan['lint'][0]['groups'][0]['count'] += 1
        path.write_text('{not-json' if mode == 'malformed-plan' else json.dumps(plan))
        sys.exit(0)
    assert verb == 'run'
    plan_path = Path(value('--plan'))
    plan = json.loads(plan_path.read_text())
    entry = next(entry for entry in plan[value('--job')] if entry['entry'] == value('--entry'))
    failed, incomplete = False, []
    for group in entry['groups']:
        kept = Path(value('--keep')) / (group['configuration'] + '-0000')
        kept.mkdir(parents=True, exist_ok=True)
        assert kept.parent.name == 'keep'
        group_args = [*group['startup_flags'], group['command'], '--config=ci', *group['flags'],
                      '--nozip_undeclared_test_outputs', '--build_event_json_file=' + str(kept / 'bep.json'),
                      '--nobuild_event_json_file_path_conversion',
                      '--execution_log_compact_file=' + str(kept / 'execution-log.binpb.zst'),
                      '--target_pattern_file=' + str(plan_path.parent / group['labels_file'])]
        result = subprocess.run([value('--bazel'), *group_args], check=False)
        failed |= result.returncode != 0
        log = kept / 'test.log'
        for line in log.read_text().splitlines() if log.exists() else []:
            if line.startswith('INCOMPLETE:'):
                incomplete.append(line)
                print(line, file=sys.stderr, flush=True)
        for parent in ('--results', '--cache'):
            output = Path(value(parent)) / kept.name
            output.mkdir(parents=True)
            (output / 'fixture').write_text('shared runner collection\n')
    if mode == 'exit-one-no-failure' and value('--job') == 'shard':
        sys.exit(1)
    if mode == 'undocumented-status' and value('--job') == 'shard':
        sys.exit(23)
    if failed:
        sys.exit(1)
    sys.exit(int(Path('incomplete-status').read_text()) if incomplete else 0)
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
assert command == 'test', 'the consumer must not select via a query of its own'
assert '--keep_going' in args and '--config=workflow-quality' in args
assert '--repo_env=LEGION_LINT_INPUTS_DIR' in args and carrier and fact.is_file()
requested = Path(next(word.split('=', 1)[1] for word in flags if word.startswith('--target_pattern_file='))).read_text().split()
assert '//checks:behavior' not in requested, 'the consumer executed product behavior'
assert len(requested) == 1
label = requested[0]
for name in ('profile', 'execution_log_compact_file'):
    Path(next(word.split('=', 1)[1] for word in flags if word.startswith('--' + name + '='))).write_text('native fixture evidence\n')
bep = Path(next(word.split('=', 1)[1] for word in flags if word.startswith('--build_event_json_file=')))
first, later = label == '//checks:quality', label == '//later:quality'
if ((mode == 'missing-bep' and first) or (mode == 'fail-then-incomplete' and later)
        or (mode == 'same-entry-fail-incomplete' and later)
        or (mode == 'same-entry-incomplete-fail' and label == '//lint:quality')):
    bep.unlink(missing_ok=True)
    sys.exit(1)
if mode == 'unreadable-bep' and first:
    bep.write_text('this is not a BEP JSON record\n')
    sys.exit(1)
failed = ((first and mode in ('failed-check', 'failed-build', 'fail-then-incomplete', 'signal-failure',
                              'record-failure', 'no-base-failure', 'fail-prefix-malformed'))
          or (mode == 'same-entry-fail-incomplete' and label == '//lint:quality')
          or (mode == 'same-entry-incomplete-fail' and later))
log = bep.parent / 'test.log'
log.write_text('INCOMPLETE: ' + label + ': fixture missing comparison reason\n'
               if later and mode in ('incomplete-status', 'incomplete-status-nine', 'no-base-failure') else '')
with bep.open('a') as output:
    def event(data):
        output.write(json.dumps(data) + '\n')
        output.flush()
    config = {'id': 'native-config'}
    target = {'label': label, 'configuration': config}
    event({'id': {'started': {}}, 'started': {'uuid': str(uuid.uuid4()), 'command': 'test'}})
    event({'id': {'targetConfigured': {'label': label}}, 'children': [{'targetCompleted': target}],
           'configured': {'targetKind': 'prepush_check_test rule', 'testSize': 'MEDIUM'}})
    if mode == 'signal' and first:
        print('fixture: producer waiting', file=sys.stderr, flush=True)
        signal.pause()
    if not (mode == 'missing-terminal' and first):
        if mode == 'failed-build' and first:
            event({'id': {'targetCompleted': target}, 'completed': {}})
        else:
            result = dict(target, run=1, shard=1, attempt=1)
            verdict = 'FAILED' if failed else 'PASSED'
            event({'id': {'targetCompleted': target}, 'children': [{'testResult': result}, {'testSummary': target}],
                   'completed': {'success': True}})
            event({'id': {'testResult': result}, 'testResult': {'status': verdict,
                   'executionInfo': {'exitCode': 1 if failed else 0},
                   'testActionOutput': [{'name': 'test.log', 'uri': log.as_uri()}]}})
            event({'id': {'testSummary': target}, 'testSummary': {'overallStatus': verdict, 'totalRunCount': 1,
                   'runCount': 1, 'attemptCount': 1, 'shardCount': 1}})
    if mode == 'signal-failure' and first:
        # This barrier comes from the real follower's durable record, never a startup sleep.
        deadline = time.monotonic() + 10
        while not any(path.stat().st_size for path in bep.parents[2].glob('groups/*/native-failures')):
            if time.monotonic() >= deadline:
                sys.exit('native follower did not record the failed check')
            time.sleep(0.01)
        print('fixture: failure recorded', file=sys.stderr, flush=True)
        signal.pause()
    if mode == 'fail-prefix-malformed' and first:
        output.write('{bad suffix\n')
    else:
        event({'id': {'buildFinished': {}}, 'finished': {'exitCode': {'code': 3 if failed else 0,
               'name': 'TESTS_FAILED' if failed else 'SUCCESS'}}, 'lastMessage': True})
sys.exit(3 if failed else 0)
PY
chmod +x "$work/bazel"

# Native parsing, follow, marker and verdict behavior are real. The sole fault here
# redirects its marker to /dev/full, exercising documented follower exit 3.
cat > "$work/native-reader" <<'PY'
#!/usr/bin/env python3
import json
import os
from pathlib import Path
import sys
args = sys.argv[1:]
with open(os.environ['PROBE_LOG'] + '.reader', 'a') as output:
    output.write(json.dumps(args) + '\n')
if Path('case').read_text().strip() == 'record-failure' and '--failure-marker' in args:
    args[args.index('--failure-marker') + 1] = '/dev/full'
os.execv(os.environ['PROBE_NATIVE'], [os.environ['PROBE_NATIVE'], *args])
PY
chmod +x "$work/native-reader"

# repo <case>: all pins, CI definitions, planner metadata and source belong to committed H.
repo() {
  local mode=$1
  root="$work/$mode"
  mkdir -p "$root/.github/actions/setup-bazel" "$root/.github/ci" "$root/.github/workflows" \
    "$root/tools/bazelci/cmd/lint-inputs" "$root/tools/bazelci/cmd/bazel-shards"
  cp "$work/bazel" "$root/stand-in-bazel"
  cp "$work/native-reader" "$root/native-reader"
  printf '%s\n' "$mode" > "$root/case"
  printf 'module(name = "fixture")\n' > "$root/MODULE.bazel"
  printf 'base-source\n' > "$root/source.txt"
  printf 'fixture-bazel-pin\n' > "$root/.bazelversion"
  printf 'fixture pin manifest\n' > "$root/.github/ci-tools.yaml"
  printf 'declared producer fixture\n' > "$root/tools/bazelci/cmd/lint-inputs/BUILD.bazel"
  printf 'fixture cold seconds\n' > "$root/.github/ci/cold-seconds.tsv"
  printf '7\n' > "$root/incomplete-status"
  printf '// Exit codes: 0 done; 1 failed group; 7 incomplete target; 2 usage error.\n' > "$root/tools/bazelci/cmd/bazel-shards/run.go"
  cat > "$root/.github/actions/setup-bazel/bootstrap.sh" <<'SH'
setup_bazel_install() {
  [ "$(cat "$1/case")" != failed-setup ] || return 7
  [ "$(cat "$1/.bazelversion")" = fixture-bazel-pin ] || return 8
  [ "$(cat "$1/.github/ci-tools.yaml")" = 'fixture pin manifest' ] || return 8
  [ "$4" = false ] || return 8
  mkdir -p "$2" "$3"
  cp "$1/stand-in-bazel" "$2/bazel"
  chmod +x "$2/bazel"
  export PATH="$2:$PATH" BAZELISK_HOME="$3" BAZELISK_VERIFY_SHA256=fixture-digest
  printf '%s\n' "$4" >> "$PROBE_SETUP"
}
SH
  cat > "$root/.github/workflows/ci.yaml" <<'YAML'
name: CI
jobs:
  changes:
    steps:
      - name: Plan the required targets
        run: |
          bazel run --config=ci //tools/bazelci/cmd/bazel-shards -- plan \
            --configurations .github/ci/configurations.json
YAML
  cat > "$root/.github/ci/configurations.json" <<'JSON'
{"configurations":[
 {"name":"quality-shard","architecture":"arm64","job":"shard","flags":["--config=workflow-quality","--keep_going","--repo_env=LEGION_LINT_INPUTS_DIR"],"pattern_sets":[
  {"from":"shard/quality","patterns":["//checks:quality"],"quality":true},
  {"from":"shard/behavior","patterns":["//checks:behavior"]}]},
 {"name":"quality-browser","architecture":"arm64","job":"browser","flags":["--config=workflow-quality","--keep_going","--repo_env=LEGION_LINT_INPUTS_DIR"],"pattern_sets":[
  {"from":"browser/quality","patterns":["//browser:quality"],"quality":true}]},
 {"name":"lint","architecture":"arm64","job":"lint","flags":["--config=workflow-quality","--keep_going","--repo_env=LEGION_LINT_INPUTS_DIR"],"pattern_sets":[
  {"from":"lint/steps","patterns":["//lint:quality"],"quality":true}]},
 {"name":"lint-base","architecture":"arm64","job":"lint","flags":["--config=workflow-quality","--keep_going","--repo_env=LEGION_LINT_INPUTS_DIR"],"pattern_sets":[
  {"from":"lint/base-reading-steps","patterns":["//later:quality"],"quality":true}]}]}
JSON
  # Scenario construction changes committed facts, never caller inputs to the consumer.
  case "$mode" in
    planner-missing-step) printf 'jobs: {changes: {steps: []}}\n' > "$root/.github/workflows/ci.yaml" ;;
    planner-missing-tree) timeout -k 1 3 rm -rf -- "$root/tools/bazelci/cmd/bazel-shards" ;;
    incomplete-status-nine)
      printf '9\n' > "$root/incomplete-status"
      printf '// Exit codes: 0 done; 1 failed group; 9 incomplete target; 2 usage error.\n' > "$root/tools/bazelci/cmd/bazel-shards/run.go"
      ;;
  esac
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
    "PROBE_NATIVE=$native_reader" "PROBE_GIT_LOG=$root/git.jsonl" GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=fixture.kept \
    GIT_CONFIG_VALUE_0=kept GIT_TERMINAL_PROMPT=0 "$@" \
    bash "$consumer_script" "$head" "$ref") > "$root/stdout" 2> "$root/stderr" || status=$?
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

printf 'case: H isolation, required-target plan, effective group commands and normal cleanup\n'
repo pass
git_at "$root" worktree add --quiet --detach "$root/live" "$head"
git_at "$root" worktree add --quiet --detach "$root/abandoned" "$head"
timeout -k 1 3 rm -rf -- "$root/abandoned"
mkdir -p "$root/foreign"
git_at "$root/foreign" init -q
printf 'dirty caller\n' > "$root/source.txt"
git_at "$root" add source.txt
printf 'caller-pin\n' > "$root/.bazelversion"
printf 'return 92\n' > "$root/.github/actions/setup-bazel/bootstrap.sh"
printf 'not json\n' > "$root/.github/ci/configurations.json"
printf 'jobs: {}\n' > "$root/.github/workflows/ci.yaml"
run_case base "GIT_DIR=$root/foreign/.git" "GIT_INDEX_FILE=$root/foreign/.git/index" \
  "GIT_WORK_TREE=$root/foreign" "GIT_OBJECT_DIRECTORY=$root/foreign/.git/objects" \
  "GIT_ALTERNATE_OBJECT_DIRECTORIES=$root/foreign/.git/objects" "GIT_COMMON_DIR=$root/foreign/.git" \
  GIT_PREFIX=foreign/ GIT_CONFIG_PARAMETERS=invalid-caller-context \
  GITHUB_EVENT_NAME=pull_request GITHUB_ACTIONS=true CI=true
check 'PASS exits 0 and stdout stays empty' "$(is "$status/$(cat "$root/stdout")" '0/')"
check 'reports H, required-target interface and configuration label counts' \
  "$(is "$(contains "$out" "H=$head")/$(contains "$out" 'interface=required-target')/$(contains "$out" 'quality-shard, 1 labels')" true/true/true)"
check 'only H executes; collection precedes plan and ordered shard/browser/lint runs; one output base' "$(python3 - "$root" <<'PY'
import json
from pathlib import Path
import sys
root = Path(sys.argv[1])
rows = [json.loads(line) for line in (root / 'bazel.jsonl').read_text().splitlines()]
tests = [row for row in rows if row['command'] == 'test']
drivers = [row for row in rows if row['command'] == 'run']
verbs = [row['argv'][row['argv'].index('--') + 1] for row in drivers]
runs = [row['argv'] for row in drivers if row['argv'][row['argv'].index('--') + 1] == 'run']
okay = (len(tests) == 4 and verbs == ['collect', 'plan', 'run', 'run', 'run']
        and [args[args.index('--job') + 1] for args in runs] == ['shard', 'browser', 'lint']
        and all(row['source'] == 'committed-head' and '/worktrees/head' in row['cwd'] for row in rows)
        and all(row['github_event'] is None and row['ci'] is None for row in rows)
        and all(row['carrier'] and row['comparison']['kind'] == 'base' for row in tests)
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
check 'every Bazel call uses its invocation scratch tmp, not the caller TMPDIR' "$(python3 - "$root" "$work/tmp" <<'PY'
import json
from pathlib import Path
import sys
root, caller_tmp = map(Path, sys.argv[1:])
rows = [json.loads(line) for line in (root / 'bazel.jsonl').read_text().splitlines()]
print(str(bool(rows) and all(
    row['tmpdir'] is not None
    and Path(row['tmpdir']) == Path(row['cwd']).parents[1] / 'tmp'
    and Path(row['tmpdir']).parent.parent == root / 'scratch-parent'
    and Path(row['tmpdir']).parent.name.startswith('prepush.')
    and Path(row['tmpdir']) != caller_tmp for row in rows)).lower())
PY
)"
check 'each native verdict reader receives its planned test command' "$(python3 - "$root/bazel.jsonl.reader" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
print(str(len(rows) == 4 and all('--command' in args and args[args.index('--command') + 1] == 'test'
                                for args in rows)).lower())
PY
)"
check 'private worktree and registration are gone; supplied scratch parent survives' \
  "$(is "$(no_owned_registration)/$([ -d "$root/scratch-parent" ] && echo true || echo false)" true/true)"
registrations=$(git_at "$root" worktree list --porcelain)
check 'normal cleanup preserves another live and another abandoned registration' \
  "$(is "$(contains "$registrations" "$root/live")/$(contains "$registrations" "$root/abandoned")" true/true)"
check 'native evidence and the authoritative plan survive private cleanup' \
  "$([ -s "$root/evidence/keep/quality-shard-0000/bep.json" ] && [ -s "$root/evidence/keep/quality-shard-0000/profile.json.gz" ] && [ -s "$root/evidence/keep/quality-shard-0000/execution-log.binpb.zst" ] && [ -s "$root/evidence/plan/plan.json" ] && echo true || echo false)"

for mode in missing-tip orphan; do
  echo "case: $mode stays incomplete while every configuration runs with --no-base"
  repo "$mode"
  ref=not-available
  reason='the default-branch ref is not available locally'
  if [ "$mode" = orphan ]; then
    tree=$(git_at "$root" rev-parse HEAD^{tree})
    ref=$(git_at "$root" commit-tree "$tree" -m orphan)
    reason='H and the default-branch tip have no common ancestor'
  fi
  run_case "$ref"
  check 'no-base status is 3 and the specific missing-base reason is printed' "$(is "$status/$(contains "$out" "$reason")" 3/true)"
  check 'collector and planner use --no-base; all planned checks receive comparison.kind=none' "$(python3 - "$root/bazel.jsonl" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
preparation = [row for row in rows if row['command'] == 'run' and ('collect' in row['argv'] or '--quality' in row['argv'])]
checks = [row for row in rows if row['command'] == 'test']
print(str(len(preparation) == 2 and all('--no-base' in row['argv'] and '--base' not in row['argv'] for row in preparation)
          and len(checks) == 4 and all(row['comparison'] == {'kind': 'none'} for row in checks)).lower())
PY
)"
done

echo 'case: no base retains the base-reading configuration and preserves another check failure'
repo no-base-failure
run_case not-available
check 'known FAIL wins over the missing base and a target incomplete marker' "$(is "$status/$(contains "$out" 'fixture missing comparison reason')" 1/true)"
check 'the base-reading group ran; a native failure was retained' "$(is "$(executed | jq length)/$([ -s "$root/failures" ] && echo true || echo false)" 4/true)"

for mode in failed-check failed-build exit-one-no-failure missing-bep unreadable-bep missing-terminal undocumented-status \
  incomplete-status incomplete-status-nine fail-prefix-malformed genuine-empty failed-setup failed-collector missing-producer \
  failed-plan planner-missing-step planner-missing-tree no-base-unsupported wrong-plan-head missing-label-file wrong-label-count malformed-plan record-failure \
  same-entry-fail-incomplete same-entry-incomplete-fail conflicting-startup; do
  echo "case: $mode"
  repo "$mode"
  ref=base
  [ "$mode" != no-base-unsupported ] || ref=not-available
  run_case "$ref"
  expected=3
  case "$mode" in
    failed-check | failed-build | fail-prefix-malformed | record-failure | same-entry-fail-incomplete | same-entry-incomplete-fail) expected=1 ;;
    genuine-empty) expected=0 ;;
  esac
  check "$mode exits $expected" "$(is "$status" "$expected")"
  case "$mode" in
    failed-check | failed-build | fail-prefix-malformed)
      check 'selected failed test/build evidence supplies FAIL and the marker' \
        "$(is "$(contains "$out" '//checks:quality: FAIL')/$([ -s "$root/failures" ] && echo true || echo false)" true/true)"
      ;;
    same-entry-fail-incomplete | same-entry-incomplete-fail)
      check 'a failed check outranks missing evidence in either group order of one entry' \
        "$(is "$(contains "$out" 'missing or empty native bep.json')/$([ -s "$root/failures" ] && echo true || echo false)" true/true)"
      ;;
    exit-one-no-failure)
      check 'exit 1 alone is incomplete, not a check FAIL' \
        "$(is "$(contains "$out" 'run exited 1 without a confirmed failed check')/$([ -s "$root/failures" ] && echo true || echo false)" true/false)"
      ;;
    missing-bep | unreadable-bep | missing-terminal)
      check 'missing/unreadable native evidence is incomplete, with its native reason' "$(contains "$out" 'INCOMPLETE:')"
      check 'incomplete native evidence creates no FAIL marker' "$([ ! -s "$root/failures" ] && echo true || echo false)"
      ;;
    undocumented-status)
      check 'an undocumented status is not a pass' "$(contains "$out" 'run exited undocumented status 23')"
      ;;
    incomplete-status | incomplete-status-nine)
      check 'the documented incomplete status and target reason survive complete native pass events' \
        "$(is "$(contains "$out" 'run reported incomplete')/$(contains "$out" '//later:quality: fixture missing comparison reason')" true/true)"
      ;;
    genuine-empty)
      check 'a successful empty plan runs no check and explains why' \
        "$(is "$(executed)/$(contains "$out" 'no entries in the successful required-target plan')" '[]/true')"
      ;;
    record-failure)
      check 'real follower exit 3 preserves confirmed FAIL and recovery scratch' \
        "$(is "$(contains "$out" 'could not record it (exit 3)')/$(contains "$out" 'recovery scratch retained')" true/true)"
      ;;
    planner-missing-step | planner-missing-tree)
      check 'a pre-interface H has the required missing-planner reason' "$(contains "$out" 'prepush: INCOMPLETE: H has no required-target planner')"
      check 'no selection fallback or check ran' "$(is "$(executed)" '[]')"
      ;;
    no-base-unsupported)
      check 'H without documented --no-base is incomplete with the exact reason' "$(contains "$out" "H's planner has no no-base mode")"
      check 'the consumer did not invent a base or run any check' "$(is "$(executed)" '[]')"
      ;;
    failed-collector | missing-producer)
      check 'failed collection supplies its reason and never reaches planning' \
        "$(is "$(contains "$out" 'committed-input collection refused')/$(executed)" 'true/[]')"
      ;;
    failed-plan)
      check 'failed planning supplies its reason and executes no check' "$(is "$(contains "$out" 'required-target query failed')/$(executed)" 'true/[]')"
      ;;
    *) check 'failed preparation or metadata never executes checks' "$(is "$(executed)" '[]')" ;;
  esac
done

# Drive stderr live: observe the aggregate marker at the first FAIL, not after completion.
# Signal tests wait on a producer/follower barrier, never an assumed startup duration.
monitored_case() {
  local mode=$1
  mkdir -p "$root/scratch-parent" "$root/probe-bin"
  "${fixture_env[@]}" python3 - "$root" "$consumer_script" "$head" "$mode" "$work/bin:$PATH" "$real_git" "$native_reader" <<'PY'
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
root, script, head, mode, path, real_git, native = sys.argv[1:]
root = Path(root)
env = dict(os.environ, PATH=path, TEST_REAL_GIT=real_git, PREPUSH_CACHE=str(root / 'cache'),
           PREPUSH_SCRATCH_PARENT=str(root / 'scratch-parent'), PREPUSH_FAILURE_MARKER=str(root / 'failures'),
           PREPUSH_EVIDENCE_DIR=str(root / 'evidence'), PROBE_LOG=str(root / 'bazel.jsonl'),
           PROBE_BIN=str(root / 'probe-bin'), PROBE_SETUP=str(root / 'setup.log'), PROBE_NATIVE=native)
process = subprocess.Popen(['bash', script, head, 'base'], cwd=root, env=env,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
lines, sent, before_output = [], False, False
# A stuck consumer fails the harness instead of blocking CI forever.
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

echo 'case: recorded FAIL precedes output and survives a later incomplete entry'
repo fail-then-incomplete
monitored_case fail-then-incomplete
check 'confirmed FAIL wins over the later missing result' "$(is "$status" 1)"
check 'native failure bytes exist at the first printed FAIL' "$(is "$(jq -r .marker_before_fail "$root/observed.json")" true)"
check 'group-local marker and aggregate retain the failed label' \
  "$(is "$(jq -r .label "$root/failures")/$(jq -r .label "$root/evidence/groups/1/native-failures")" '//checks:quality///checks:quality')"

for mode in signal signal-failure; do
  echo "case: $mode cleans owned worktrees and retains recovery evidence"
  repo "$mode"
  git_at "$root" worktree add --quiet --detach "$root/live" "$head"
  git_at "$root" worktree add --quiet --detach "$root/abandoned" "$head"
  timeout -k 1 3 rm -rf -- "$root/abandoned"
  monitored_case "$mode"
  check 'the producer/follower barrier was reached before SIGTERM' "$(is "$(jq -r .signal_sent "$root/observed.json")" true)"
  check 'the owned worktree registration is removed' "$(no_owned_registration)"
  registrations=$(git_at "$root" worktree list --porcelain)
  check 'another live and another abandoned registration survive' \
    "$(is "$(contains "$registrations" "$root/live")/$(contains "$registrations" "$root/abandoned")" true/true)"
  check 'recovery scratch and H identity survive cancellation' "$(python3 - "$root" "$head" <<'PY'
from pathlib import Path
import sys
root = Path(sys.argv[1])
owned = list((root / 'scratch-parent').glob('prepush.*'))
print(str(len(owned) == 1 and (owned[0] / 'head').read_text().strip() == sys.argv[2]
          and (owned[0] / 'retain').is_file()).lower())
PY
)"
  if [ "$mode" = signal-failure ]; then
    check 'a recorded failure still wins on the signal path' "$(is "$status" 1)"
    check 'the unaggregated native failure remains at the recovery path' "$(python3 - "$root" <<'PY'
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
run_case base "PREPUSH_SCRATCH_PARENT=$root/not-created/parent"
check 'allocation failure names that nothing was removed' "$(is "$status/$(contains "$out" 'nothing removed')" 3/true)"
check 'the repository still resolves H and has no consumer registration' "$(is "$(git_at "$root" rev-parse HEAD)/$(no_owned_registration)" "$head/true")"

for mode in broken-merge-base slow-merge-base; do
  echo "case: $mode is preparation incomplete, not a no-base mode"
  repo "$mode"
  run_case base "PROBE_GIT_MODE=$mode"
  check 'a failed/bounded merge-base is incomplete and no check ran' \
    "$(is "$status/$(contains "$out" 'merge-base preparation exited')/$(executed)" '3/true/[]')"
done

echo 'case: unresolved pushed H and usage handling'
repo invalid-head
head=not-a-commit
run_case
check 'an unreadable H is incomplete with its reason' "$(is "$status/$(contains "$out" 'pushed object names no readable commit')" 3/true)"
status=0
bash "$consumer_script" > "$root/usage" 2>&1 || status=$?
check 'wrong arity retains usage status 2' "$(is "$status/$(contains "$(cat "$root/usage")" 'usage: bazel/prepush.sh')" 2/true)"

summary 'bazel/prepush.sh'
