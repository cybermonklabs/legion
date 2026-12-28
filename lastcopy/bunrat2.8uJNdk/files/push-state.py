import os
import sys
from pathlib import Path

root = sys.argv[1]
procs = []
for pid in Path('/proc').iterdir():
    if not pid.name.isdigit():
        continue
    try:
        cwd = os.readlink(pid / 'cwd')
        raw = (pid / 'stat').read_text()
        end = raw.rfind(')')
        fields = raw[end + 2:].split()
        name = raw[raw.find('(') + 1:end]
        if cwd != root or name not in {'git', 'git-remote-http', 'legion', 'sh', 'bash', 'pre-push'}:
            continue
        wchan = (pid / 'wchan').read_text().strip()
        procs.append((int(pid.name), fields[1], name, fields[0], fields[11], fields[12], wchan))
    except (OSError, ValueError, IndexError):
        pass
if not procs:
    print('UNKNOWN: no matching processes were visible in the worktree')
else:
    print('PID PPID NAME STATE USER_TICKS SYS_TICKS WAIT')
    for item in sorted(procs):
        print(*item)
