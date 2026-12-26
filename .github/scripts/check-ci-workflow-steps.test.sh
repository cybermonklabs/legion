#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir/check-ci-workflow-steps.sh" "$work" <<'PY'
import copy
import subprocess
import sys
from pathlib import Path

import yaml

checker = sys.argv[1]
root = Path(sys.argv[2])
workflows = root / '.github/workflows'
workflows.mkdir(parents=True)
setup = {
    'uses': './.github/actions/setup-bazel',
    'with': {'bazel-diff': 'true', 'host-go': 'true'},
}
ci_setup = copy.deepcopy(setup)
ci_setup['with']['restore-repository-cache'] = 'false'


def check(name, ci_step, cache_step, expected):
    for filename, job, step in (
        ('ci.yaml', 'ci', ci_step),
        ('main-cache.yaml', 'main-cache', cache_step),
    ):
        steps = [
            {'name': 'Find the comparison base', 'run': ':'},
            step,
            {'name': 'Run tests', 'run': 'bazel test //fixture:test'},
        ]
        if job == 'main-cache':
            steps.append({'name': 'Save Bazel repository cache on main', 'run': ':'})
        document = {'jobs': {job: {'timeout-minutes': 1, 'steps': steps}}}
        (workflows / filename).write_text(yaml.safe_dump(document))
    result = subprocess.run(['bash', checker, str(root)], capture_output=True, text=True)
    if result.returncode != expected:
        sys.exit(f'FAIL: {name}: exit {result.returncode}\n{result.stdout}{result.stderr}')
    print(f'PASS: {name}')


check('CI disables restore and main-cache uses its default', ci_setup, setup, 0)
check('reversed cache policy is rejected', setup, ci_setup, 1)
check('both jobs disabling restore is rejected', ci_setup, ci_setup, 1)
check('both jobs using the default is rejected', setup, setup, 1)

for name, side, value in (
    ('CI enabling restore is rejected', 'ci', 'true'),
    ('unquoted CI false is rejected', 'ci', False),
    ('main-cache explicitly enabling restore is rejected', 'cache', 'true'),
):
    ci_step, cache_step = copy.deepcopy(ci_setup), copy.deepcopy(setup)
    step = ci_step if side == 'ci' else cache_step
    step['with']['restore-repository-cache'] = value
    check(name, ci_step, cache_step, 1)

cache_step = copy.deepcopy(setup)
cache_step['with']['host-go'] = 'false'
check('another setup input difference is rejected', ci_setup, cache_step, 1)

cache_step = copy.deepcopy(setup)
cache_step['if'] = 'always()'
check('another setup field difference is rejected', ci_setup, cache_step, 1)

cache_step = copy.deepcopy(setup)
cache_step['uses'] = './.github/actions/another-action'
check('a different action is rejected', ci_setup, cache_step, 1)

for side in ('ci', 'cache'):
    ci_step, cache_step = copy.deepcopy(ci_setup), copy.deepcopy(setup)
    step = ci_step if side == 'ci' else cache_step
    step['with'] = []
    check(f'malformed {side} setup inputs are rejected', ci_step, cache_step, 1)

print('PASS: check-ci-workflow-steps.sh cache policy fixtures')
PY
