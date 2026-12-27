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


def check(name, ci_step, cache_step, expected, *, ci_timeout=1, cache_timeout=1):
    for filename, job, step, timeout in (
        ('ci.yaml', 'ci', ci_step, ci_timeout),
        ('main-cache.yaml', 'main-cache', cache_step, cache_timeout),
    ):
        steps = [
            {'name': 'Find the comparison base', 'run': ':'},
            step,
            {'name': 'Run tests', 'run': 'bazel test //fixture:test'},
        ]
        if job == 'main-cache':
            steps.append({'name': 'Save Bazel repository cache on main', 'run': ':'})
        document = {'jobs': {job: {'timeout-minutes': timeout, 'steps': steps}}}
        (workflows / filename).write_text(yaml.safe_dump(document))
    result = subprocess.run(['bash', checker, str(root)], capture_output=True, text=True)
    if result.returncode != expected:
        sys.exit(f'FAIL: {name}: exit {result.returncode}\n{result.stdout}{result.stderr}')
    print(f'PASS: {name}')


check('CI disables restore and main-cache uses its default', ci_setup, setup, 0)
check('reversed cache policy is rejected', setup, ci_setup, 1)
check('both jobs disabling restore match', ci_setup, ci_setup, 0)
check('both jobs using the default match', setup, setup, 0)
cache_enabled = copy.deepcopy(setup)
cache_enabled['with']['restore-repository-cache'] = 'true'
check('both jobs enabling restore match', cache_enabled, cache_enabled, 0)
check('different explicit cache settings are rejected', ci_setup, cache_enabled, 1)
ci_boolean = copy.deepcopy(setup)
ci_boolean['with']['restore-repository-cache'] = False
check('an unquoted CI false does not permit a cache skip', ci_boolean, setup, 1)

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

check('a job timeout difference is rejected', ci_setup, setup, 1, cache_timeout=2)
shared_step = {'name': 'Shared preparation', 'run': ':'}
check('equal steps without a setup action match', shared_step, shared_step, 0)

docker = {'name': 'Start isolated test Docker', 'run': 'settings=fixture\n'}
ci_docker = copy.deepcopy(docker)
ci_docker['run'] = (
    'settings=fixture\n'
    '# with-tools.sh moves each requires-docker test into this cgroup to close its network,\n'
    '# and linux-sandbox mounts /sys read-only, so the test may write this one directory.\n'
    """net=$(sed -n 's/^LEGION_TEST_NET_CGROUP=//p' <<< "$settings")\n"""
    'echo "build --sandbox_writable_path=/sys/fs/cgroup'
    '${net:?test-docker.sh named no LEGION_TEST_NET_CGROUP}" >> "$HOME/.bazelrc"\n'
)
check('the CI Docker writable mount is permitted', ci_docker, docker, 0)
ci_docker['if'] = 'always()'
check('the Docker exception permits no other field difference', ci_docker, docker, 1)

print('PASS: check-ci-workflow-steps.sh cache policy fixtures')
PY
