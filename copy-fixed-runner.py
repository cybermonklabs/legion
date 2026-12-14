#!/usr/bin/env python3
import pathlib
import subprocess

source = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8391-s1-jj')
root = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/resume-fixed-runner')
root.mkdir(exist_ok=False)
(root / '.git').write_text('gitdir: /mnt/nvme/sami/worktrees/legion/phase-resume-repeat-jj/.git\n')
ref = '0b2b8567c70c4258664b1d0abdf8b0af28986489'
for name in ('scripts/e2e/daemon-go-job.sh', 'scripts/e2e/daemon-go-job.yaml', 'scripts/e2e/lib/daemon-go-job-run.sh', 'scripts/e2e/lib/report-port.sh'):
    data = subprocess.check_output(['git', 'show', ref + ':' + name], cwd=source)
    target = root / name
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_bytes(data)
    print(name, len(data))
