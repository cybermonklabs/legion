#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/ci-selection-inputs.py"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
git -C "$work" init -q
git -C "$work" config user.email test@example.com
git -C "$work" config user.name test
mkdir -p "$work/.github/workflows"
printf 'module(name = "fixture")\n' > "$work/MODULE.bazel"
for workflow in ci.yaml main-cache.yaml docs-site.yaml; do
  printf 'name: %s\n' "$workflow" > "$work/.github/workflows/$workflow"
done
git -C "$work" add -A
git -C "$work" commit -q -m base
base=$(git -C "$work" rev-parse HEAD)

shared_after() {
  printf 'on: push\n' >> "$work/.github/workflows/$1"
  git -C "$work" commit -q -am "change $1"
  (cd "$work" && python3 -B "$script" shared "$base" HEAD)
  git -C "$work" reset -q --hard "$base"
}

history_targets() {
  printf '%s' "$2" > "$work/selected.txt"
  python3 -B "$script" history-targets "$1" "$work/selected.txt"
}

if [[ "${1:-all}" == all ]]; then
  echo "case: a change to ci.yaml"
  check "names ci.yaml" "$(is "$(shared_after ci.yaml)" .github/workflows/ci.yaml)"

  echo "case: a change to main-cache.yaml"
  check "names main-cache.yaml" "$(is "$(shared_after main-cache.yaml)" .github/workflows/main-cache.yaml)"

  echo "case: a change to a workflow that runs no Bazel test"
  check "names nothing" "$(is "$(shared_after docs-site.yaml)" "")"

  crossing=//packages/envoy/cmd/dispatch-modules:crossing_check
  echo "case: history targets of a merged range"
  check "adds the crossing check to another selection" "$(is "$(history_targets merged-range $'//unrelated:check\n')" "$crossing")"
  check "adds the crossing check to an empty selection" "$(is "$(history_targets merged-range '')" "$crossing")"
  check "adds the crossing check beside a label it prefixes" "$(is "$(history_targets merged-range "$crossing-other"$'\n')" "$crossing")"
  check "adds nothing to a selection that holds it" "$(is "$(history_targets merged-range "$crossing"$'\n')" "")"
  check "adds nothing to a selection that holds it with @" "$(is "$(history_targets merged-range "@$crossing"$'\n')" "")"
  check "adds nothing to a selection that holds it with @@" "$(is "$(history_targets merged-range "@@$crossing"$'\n')" "")"
  check "adds nothing to a selection of every target" "$(is "$(history_targets merged-range $'//...\n')" "")"

  echo "case: history targets of a head run"
  check "adds nothing" "$(is "$(history_targets head $'//unrelated:check\n')" "")"

  echo "case: history targets without a selection file"
  missing=0
  python3 -B "$script" history-targets merged-range "$work/missing.txt" > /dev/null 2>&1 || missing=$?
  check "fails" "$(is "$missing" 1)"

  summary "ci-selection-inputs.py shared and history-targets"
fi

python3 -B - "$script_dir" "$work" <<'PY'
import os
from pathlib import Path
import subprocess
import sys

import yaml

scripts, work = map(Path, sys.argv[1:])
root = scripts.parent.parent
repo = work / 'continuity'
repo.mkdir()


def git(*args):
    return subprocess.check_output(['git', '-C', str(repo), *args], text=True).strip()


def write(path, text):
    target = repo / path
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(text)


git('init', '-q')
git('config', 'user.email', 'test@example.com')
git('config', 'user.name', 'test')
write('MODULE.bazel', 'module(name = "continuity_fixture")\n')
write('.bazelversion', '8.9.0\n')
write('.github/scripts/ci-selection-inputs.py', scripts.joinpath('ci-selection-inputs.py').read_text())
importer = 'packages/envoy/cmd/dispatch/boot.go'
crossings = 'packages/envoy/cmd/dispatch-modules/crossing.txt'
kits = 'packages/envoy/cmd/dispatch-modules/shared-kits.txt'
write(importer, 'package main\nimport _ "github.com/sjawhar/envoy/internal/bus"\n')
write(crossings, 'cmd/dispatch/boot.go internal/bus dispatch-reaches-envoy-through-public-packages rm-cut-rest\n')
write(kits, '')
git('add', '-A')
git('commit', '-qm', 'base')
base = git('rev-parse', 'HEAD')
write(importer, 'package main\n')
write(crossings, '')
git('commit', '-qam', 'remove crossing')
git('restore', '--source', base, '--', importer, crossings)
write('unrelated.txt', 'endpoint edit outside crossing inputs\n')
git('add', '-A')
git('commit', '-qm', 'restore crossing')
head = git('rev-parse', 'HEAD')
assert git('diff', '--name-only', base, head) == 'unrelated.txt'
assert git('rev-list', '--count', f'{base}..{head}') == '2'

bin_dir = work / 'bin'
bin_dir.mkdir()
bazel = bin_dir / 'bazel'
bazel.write_text('#!/bin/sh\nexit 1\n')
bazel.chmod(0o755)
diff = bin_dir / 'bazel-diff'
diff.write_text('''#!/usr/bin/env python3
import os
from pathlib import Path
import sys

if sys.argv[1] == 'generate-hashes':
    Path(sys.argv[-1]).write_text('{}\\n')
elif sys.argv[1] == 'get-impacted-targets':
    Path(sys.argv[sys.argv.index('--output') + 1]).write_text(os.environ['FIXTURE_IMPACTED'])
else:
    sys.exit(1)
''')
diff.chmod(0o755)
crossing_target = '//packages/envoy/cmd/dispatch-modules:crossing_check'
unrelated = '//unrelated:check'
cases = [
    ('merged-range', unrelated + '\n', '', [unrelated, crossing_target]),
    ('merged-range', '', '', [crossing_target]),
    ('merged-range', unrelated + '\n', 'fixture comparison unavailable', ['//...']),
    ('merged-range', '@@' + crossing_target + '\n', '', ['@@' + crossing_target]),
    ('head', unrelated + '\n', '', [unrelated]),
]
for workflow, job in [('ci.yaml', 'ci'), ('main-cache.yaml', 'main-cache')]:
    document = yaml.safe_load(root.joinpath('.github/workflows', workflow).read_text())
    step, = [step for step in document['jobs'][job]['steps']
             if step.get('name') == 'Select affected targets with bazel-diff']
    for index, (mode, impacted, select_all, expected) in enumerate(cases):
        run = work / f'{workflow}-{index}'
        run.mkdir()
        environment = {
            **os.environ,
            'PATH': str(bin_dir) + os.pathsep + os.environ['PATH'],
            'RUNNER_TEMP': str(run),
            'GITHUB_ENV': str(run / 'github-env'),
            'GITHUB_WORKSPACE': str(root),
            'LEGION_BASE_SHA': base,
            'TESTED_SHA': head,
            'REGISTRY_MODE': mode,
            'LEGION_SELECT_ALL': select_all,
            'FIXTURE_IMPACTED': impacted,
        }
        subprocess.run(['bash', '-c', step['run']], cwd=repo, env=environment, check=True)
        selected = run.joinpath('affected-targets.txt').read_text().splitlines()
        assert selected == expected, (workflow, mode, impacted, select_all, selected, expected)
        assert run.joinpath('github-env').read_text().splitlines() == [f'LEGION_SELECTION_COMPLETE={head}']
        print(f'PASS: {workflow} {mode} selects {selected}', flush=True)
    environment['LEGION_BASE_SHA'] = '0' * 40
    run = work / f'{workflow}-invalid-base'
    run.mkdir()
    environment.update(RUNNER_TEMP=str(run), GITHUB_ENV=str(run / 'github-env'))
    result = subprocess.run(['bash', '-c', step['run']], cwd=repo, env=environment, capture_output=True)
    assert result.returncode != 0, workflow
    assert not run.joinpath('github-env').exists(), workflow
    print(f'PASS: {workflow} refuses an unavailable comparison base', flush=True)
legacy = work / 'legacy-base-workspace'
legacy_scripts = legacy / '.github/scripts'
legacy_scripts.mkdir(parents=True)
legacy_helper = legacy_scripts / 'ci-selection-inputs.py'
legacy_helper.write_text('''#!/usr/bin/env python3
import sys
if len(sys.argv) >= 2 and sys.argv[1] in ('shared', 'run-under'):
    sys.exit(0)
sys.exit('Usage:\\n  ci-selection-inputs.py shared BASE HEAD\\n  ci-selection-inputs.py run-under HEAD')
''')
legacy_helper.chmod(0o755)
ci_doc = yaml.safe_load(root.joinpath('.github/workflows/ci.yaml').read_text())
ci_step, = [step for step in ci_doc['jobs']['ci']['steps']
            if step.get('name') == 'Select affected targets with bazel-diff']
run = work / 'ci-head-legacy-base'
run.mkdir()
legacy_env = {
    **os.environ,
    'PATH': str(bin_dir) + os.pathsep + os.environ['PATH'],
    'RUNNER_TEMP': str(run),
    'GITHUB_ENV': str(run / 'github-env'),
    'GITHUB_WORKSPACE': str(legacy),
    'LEGION_BASE_SHA': base,
    'TESTED_SHA': head,
    'REGISTRY_MODE': 'head',
    'LEGION_SELECT_ALL': '',
    'FIXTURE_IMPACTED': unrelated + '\n',
}
subprocess.run(['bash', '-c', ci_step['run']], cwd=repo, env=legacy_env, check=True)
assert run.joinpath('affected-targets.txt').read_text().splitlines() == [unrelated]
assert run.joinpath('github-env').read_text().splitlines() == [f'LEGION_SELECTION_COMPLETE={head}']
print('PASS: ci.yaml head mode skips history-targets on a base workspace lacking it', flush=True)
PY
