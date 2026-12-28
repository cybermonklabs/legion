import subprocess
from pathlib import Path

log = subprocess.check_output(['/work/infra9347/bin/ghx', 'api', 'repos/cybermonklabs/legion/actions/jobs/159789086176/logs', '--allow-escape-sequences'])
assert len(log) > 1000, 'job log missing'
path = Path(__file__).parent / 'main-a1e28d8-ci.log'
path.write_bytes(log)
print(path, len(log), 'bytes')
