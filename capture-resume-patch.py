#!/usr/bin/env python3
import pathlib
import subprocess
repo = pathlib.Path('/mnt/nvme/sami/worktrees/legion/phase-resume-repeat-jj')
output = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/resume-all-red.patch')
if output.exists():
    raise SystemExit('refuse to replace existing control patch')
result = subprocess.run(['git', 'diff', '--binary', 'abc7d87cc9895afeb52951022a883f3075caaa26', 'f54748db4bcfe03ba828f9b59be67f2402c8dc28', '--', 'packages/daemon/internal/daemon/ready_worker_resume_test.go'], cwd=repo, stdout=subprocess.PIPE, check=True)
if not result.stdout:
    raise SystemExit('UNKNOWN: the control patch is empty')
output.write_bytes(result.stdout)
print(f'wrote {len(result.stdout)} bytes to {output}')
