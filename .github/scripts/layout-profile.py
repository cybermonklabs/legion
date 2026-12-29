import json
import os
from pathlib import Path
import sys


def main(command):
    cgroups = Path('/sys/fs/cgroup')
    row, = [line for line in Path('/proc/self/cgroup').read_text().splitlines() if line.startswith('0::/')]
    scope = cgroups / row.removeprefix('0::/')
    if os.getuid() == 0 or not scope.name.startswith('run-') or scope.suffix != '.scope' or not os.access(scope, os.W_OK):
        raise SystemExit('expected a temporary delegated scope owned by the unprivileged user')
    if 'cpu' not in (scope / 'cgroup.controllers').read_text().split():
        raise SystemExit('the temporary scope has no delegated CPU controller')
    cpus = sorted(os.sched_getaffinity(0))
    if len(cpus) < 4:
        raise SystemExit(f'scratch profile needs four CPUs, got {cpus}')
    for group in (scope, *scope.parents):
        if not group.is_relative_to(cgroups):
            break
        cpu_max = group / 'cpu.max'
        if cpu_max.is_file():
            quota, period = cpu_max.read_text().split()
            if quota != 'max' and int(quota) < 4 * int(period):
                raise SystemExit(f'scratch profile needs four CPUs, got quota {quota}/{period}')
    driver = scope / 'driver'
    driver.mkdir()
    (driver / 'cgroup.procs').write_text(str(os.getpid()))
    (scope / 'cgroup.subtree_control').write_text('+cpu')
    os.sched_setaffinity(0, cpus[:4])
    print(json.dumps({'allowed_cpus': sorted(os.sched_getaffinity(0)), 'delegated_cpu': True}), flush=True)
    os.execvp(command[0], command)


if __name__ == '__main__':
    if len(sys.argv) < 2:
        raise SystemExit('expected a command to run with four CPUs')
    main(sys.argv[1:])
