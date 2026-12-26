#!/usr/bin/env bash
set -euo pipefail
root=${1:-.}
bash "$root/.github/scripts/check-ci-workflow-steps.sh" "$root"
PYTHONDONTWRITEBYTECODE=1 python3 - "$root" <<'PY'
import copy
from pathlib import Path
import subprocess
import sys
import tempfile

import yaml

root = Path(sys.argv[1]).resolve()
checker = root / '.github/scripts/check-ci-workflow-steps.sh'
ci = yaml.safe_load((root / '.github/workflows/ci.yaml').read_text())
cache = yaml.safe_load((root / '.github/workflows/main-cache.yaml').read_text())
for name, edit, expected in (
    ('intended cache difference', 'unchanged', 0),
    ('unrelated setup input', 'other', 1),
    ('reversed cache setting', 'reversed', 1),
):
    left, right = copy.deepcopy(ci), copy.deepcopy(cache)
    left_setup = next(step for step in left['jobs']['ci']['steps'] if step.get('uses') == './.github/actions/setup-bazel')
    right_setup = next(step for step in right['jobs']['main-cache']['steps'] if step.get('uses') == './.github/actions/setup-bazel')
    if edit == 'other':
        left_setup['with']['host-go'] = 'false'
    elif edit == 'reversed':
        left_setup['with'].pop('restore-repository-cache')
        right_setup['with']['restore-repository-cache'] = 'false'
    with tempfile.TemporaryDirectory(prefix='workflow-parity-') as scratch:
        directory = Path(scratch) / '.github/workflows'
        directory.mkdir(parents=True)
        (directory / 'ci.yaml').write_text(yaml.safe_dump(left))
        (directory / 'main-cache.yaml').write_text(yaml.safe_dump(right))
        result = subprocess.run(['bash', str(checker), scratch], capture_output=True, text=True)
    if result.returncode != expected:
        raise SystemExit(f'{name}: exit {result.returncode}, want {expected}\n{result.stdout}{result.stderr}')
    if expected and 'setup-bazel' not in result.stdout + result.stderr:
        raise SystemExit(f'{name}: failed outside the setup action comparison\n{result.stdout}{result.stderr}')
    print(f'{name}: expected exit {expected}')
PY
