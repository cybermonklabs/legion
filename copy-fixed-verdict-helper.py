#!/usr/bin/env python3
import pathlib
import subprocess
source = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8391-s1-jj')
target = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/resume-fixed-runner/scripts/e2e/lib/go-tests-passed.sh')
if target.exists():
    raise SystemExit('refuse to replace existing helper')
data = subprocess.check_output(['git', 'show', '0b2b8567c70c4258664b1d0abdf8b0af28986489:scripts/e2e/lib/go-tests-passed.sh'], cwd=source)
target.write_bytes(data)
print(f'copied {len(data)} bytes')
