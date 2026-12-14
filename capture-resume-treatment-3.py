#!/usr/bin/env python3
import pathlib
import subprocess
repo = pathlib.Path('/mnt/nvme/sami/worktrees/legion/phase-resume-repeat-jj')
output = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/resume-treatment-3.patch')
if output.exists():
    raise SystemExit('refuse to replace existing patch')
result = subprocess.run(['git', 'diff', '--binary', 'abc7d87cc9895afeb52951022a883f3075caaa26',
                         '9a31f3f8026186d06640407594571eb3179fdc62'], cwd=repo, stdout=subprocess.PIPE, check=True)
if not result.stdout:
    raise SystemExit('UNKNOWN: the treatment patch is empty')
output.write_bytes(result.stdout)
print(f'wrote {len(result.stdout)} bytes to {output}')
