#!/usr/bin/env python3
"""Copy #8807's runner at one pushed commit into a private directory bound to the clone."""
import pathlib
import subprocess

ref = '80b9807cbb7daccfea1d3d43bdfacf53050a3d56'
repo = pathlib.Path('/mnt/nvme/sami/worktrees/legion/phase-resume-repeat-jj')
root = pathlib.Path('/mnt/nvme/sami/worktrees/legion/INFRA-8378-size/resume-runner-80b9807')
root.mkdir(exist_ok=False)
(root / '.git').write_text(f'gitdir: {repo}/.git\n')
for name in ('scripts/e2e/daemon-go-job.sh', 'scripts/e2e/daemon-go-job.yaml',
             'scripts/e2e/lib/daemon-go-job-run.sh', 'scripts/e2e/lib/report-port.sh'):
    data = subprocess.check_output(['git', 'show', f'{ref}:{name}'], cwd=repo)
    target = root / name
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_bytes(data)
    print(name, len(data))
