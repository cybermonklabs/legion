#!/usr/bin/env bash
# Exercise both cache steps with the real manifest and planted pin changes.
set -euo pipefail
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
cd "$repo"

python3 - <<'PY'
import copy
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

import yaml

repo = Path.cwd()
workflow = yaml.safe_load((repo / '.github/workflows/ci-caches.yaml').read_text())
steps = workflow['jobs']['elan']['steps']
lookup = next(step for step in steps if step.get('id') == 'elan-cache')
assert lookup['with'].get('lookup-only') is True
assert 'restore-keys' not in lookup['with']
ci = yaml.safe_load((repo / '.github/workflows/ci.yaml').read_text())
assert any(step.get('uses') == './.github/actions/restore-elan'
           for step in ci['jobs']['test-arm64']['steps'])
action = yaml.safe_load((repo / '.github/actions/restore-elan/action.yml').read_text())
restore_steps = action['runs']['steps']
restore = next(step for step in restore_steps if step.get('uses', '').startswith('actions/cache/restore@'))
assert 'restore-keys' not in restore['with']
manifest = yaml.safe_load((repo / '.github/ci-tools.yaml').read_text())
toolchain = 'packages/envoy/internal/cipher/proxyrules/lean/lean-toolchain'

with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)
    for name in ('.github/scripts/ci-tools.sh', '.github/actions/install-elan/cache-key.sh', toolchain):
        source = repo / name
        if source.exists():
            destination = root / name
            destination.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source, destination)
    bin_dir = root / 'bin'
    bin_dir.mkdir()
    uname = bin_dir / 'uname'
    uname.write_text('#!/bin/sh\nprintf "%s\\n" "$TEST_UNAME"\n')
    uname.chmod(0o755)
    manifest_path = root / '.github/ci-tools.yaml'
    output = root / 'github-output'

    def key(arch, changed_row=None, field=None, value=None, *, action=False):
        data = copy.deepcopy(manifest)
        if changed_row:
            next(row for row in data['tools'] if row['name'] == changed_row)[field] = value
        manifest_path.write_text(yaml.safe_dump(data))
        output.write_text('')
        env = dict(os.environ, PATH=f"{bin_dir}:{os.environ['PATH']}",
                   TEST_UNAME={'ARM64': 'aarch64', 'X64': 'x86_64'}[arch],
                   GITHUB_OUTPUT=str(output))
        selected_steps = restore_steps if action else steps
        pin = next((step for step in selected_steps if step.get('id') == 'elan-pin'), None)
        if pin:
            subprocess.run(['bash', '-e', '-o', 'pipefail', '-c', pin['run']], cwd=root,
                           env=env, check=True)
        outputs = dict(line.split('=', 1) for line in output.read_text().splitlines())

        def expression(match):
            expr = match.group(1).strip()
            if expr == 'runner.os':
                return 'Linux'
            if expr == 'runner.arch':
                return arch
            if expr == 'steps.elan-pin.outputs.pin':
                return outputs['pin']
            if expr == f"hashFiles('{toolchain}')":
                return hashlib.sha256(hashlib.sha256((root / toolchain).read_bytes()).digest()).hexdigest()
            raise AssertionError(f'unsupported key expression: {expr}')

        template = (restore if action else lookup)['with']['key']
        return re.sub(r'\$\{\{\s*(.*?)\s*\}\}', expression, template)

    for arch, row in [('ARM64', 'elan-aarch64'), ('X64', 'elan')]:
        original = key(arch)
        version = key(arch, row, 'version', '99.99.99')
        digest = key(arch, row, 'digest', '0' * 64)
        unrelated = key(arch, 'quint', 'version', '99.99.99')
        print(f'{arch} baseline:  {original}')
        print(f'{arch} version:   {version}')
        print(f'{arch} checksum:  {digest}')
        print(f'{arch} unrelated: {unrelated}')
        assert version != original, f'{arch}: changing the elan version did not change the key'
        assert digest != original, f'{arch}: changing the elan checksum did not change the key'
        assert unrelated == original, f'{arch}: an unrelated row changed the key'
        assert key(arch, action=True) == original, f'{arch}: restore and fill keys differ'
        assert key(arch, row, 'digest', '0' * 64, action=True) == digest, \
            f'{arch}: restore and fill keys differ after an elan checksum change'
        toolchain_file = root / toolchain
        toolchain_bytes = toolchain_file.read_bytes()
        toolchain_file.write_bytes(toolchain_bytes + b'changed\n')
        changed_toolchain = key(arch)
        toolchain_file.write_bytes(toolchain_bytes)
        assert changed_toolchain != original, f'{arch}: changing the Lean pin did not change the key'
        assert not version.startswith(original) and not original.startswith(version)
        assert not digest.startswith(original) and not original.startswith(digest)
print('cache key controls passed')
PY
