#!/usr/bin/env python3
import pathlib
import subprocess
repo = pathlib.Path('/mnt/nvme/sami/worktrees/legion/phase-resume-repeat-jj')
output = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/resume-treatment-1.patch')
if output.exists():
    raise SystemExit('refuse to replace existing patch')
result = subprocess.run(['git', 'diff', '--binary', 'abc7d87cc9895afeb52951022a883f3075caaa26', 'e413e7d4af73100a1aea38dcb0c59efd8f5ea2da'], cwd=repo, stdout=subprocess.PIPE, check=True)
if not result.stdout:
    raise SystemExit('UNKNOWN: the treatment patch is empty')
output.write_bytes(result.stdout)
print(f'wrote {len(result.stdout)} bytes to {output}')
