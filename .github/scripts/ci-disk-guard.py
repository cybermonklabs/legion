#!/usr/bin/env python3
"""Stop CI writers while the runner still has room to send a disk sample."""

import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import time

CGROUP_ROOT = Path('/sys/fs/cgroup')
MIN_BYTES = 4 << 30
MIN_INODES_PERCENT = 5
PERIOD = 0.5
DISK_PRESSURE_EXIT = 75


def read(path):
    try:
        return path.read_text(errors='replace')
    except OSError:
        return ''


def output_base(temp):
    match = re.fullmatch(r'(/.+)/execroot/[^/]+/bazel-out/.+/testlogs\n?', read(temp / 'testlogs-path'))
    return Path(match[1]) if match else None


def directories(temp):
    yield 'Bazel output base', output_base(temp)
    yield 'Bazel test sandbox', Path('/mnt/legion-bazel-sandbox')
    yield 'Runner work directory', temp.parent
    yield 'Runner home cache', Path.home() / '.cache'
    for comparison in sorted(temp.glob('bazel-diff.*')):
        yield 'Bazel-diff base worktree', comparison / 'base'
        yield 'Bazel-diff base output base', comparison / 'base-output'
    yield 'Bazel local cache store', temp / 'bazel-remote'


def directory_size(label, path):
    if path is None:
        return -1, f'{label}: unreadable: no usable Bazel test-log path'
    command = ['timeout', '-k', '1s', '4s', 'stdbuf', '-o0', 'du', '-H', '-x', '-B1',
               '--null', '--max-depth=1', '--', path]
    if label == 'Runner work directory':
        command[:0] = ['sudo', '-n']  # The isolated Docker daemon owns some of this tree.
    result = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    total = None
    partial = []
    # GNU du writes a root total at the end of its walk, even after some read errors.
    # On timeout, use only the complete records already emitted for disjoint children.
    for record in result.stdout.split(b'\0')[:-1]:
        size, _, name = record.partition(b'\t')
        if not size.isdigit():
            continue
        if name == os.fsencode(path):
            total = int(size)
        else:
            partial.append(int(size))
    name = f'{label} ({path})'
    if result.returncode == 0 and total is not None:
        return total, f'{total:,} bytes  {name}'
    if result.returncode == 124:
        reason = 'directory scan timed out'
    elif result.returncode == 137:
        reason = 'directory scan killed (SIGKILL); deadline or out-of-memory not distinguished'
    else:
        reason = 'du could not read the entire directory'
    if total is not None or partial:
        size = total if total is not None else sum(partial)
        return size, f'at least {size:,} bytes (partial)  {name}; {reason}'
    try:
        path.stat()
    except FileNotFoundError:
        return -1, f'{name}: absent'
    except OSError:
        pass
    return -1, f'{name}: unreadable: {reason}; no size available'


def df(flag, filesystem):
    result = subprocess.run(['df', flag, '--', filesystem], text=True, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    return result.stdout.rstrip() if result.returncode == 0 else f'df {flag}: unavailable'


def annotation(level, title, message):
    escaped = message.replace('%', '%25').replace('\r', '%0D').replace('\n', '%0A')
    print(f'::{level} title={title}::{escaped}', flush=True)


def report(phase, filesystem=Path('/'), pressure=None, stopped=True):
    temp = Path(os.environ['RUNNER_TEMP'])
    blocks, inodes = df('-h', filesystem), df('-i', filesystem)
    rows = sorted((directory_size(label, path) for label, path in directories(temp)), reverse=True)
    title = f'Runner disk usage {phase}'
    body = [blocks, inodes]
    if pressure:
        free_bytes, free_inodes = pressure
        action = 'the build was stopped' if stopped else 'not all build writers could be confirmed stopped'
        body.insert(0, f'Runner disk nearly full; {action} at {free_bytes:,} bytes and {free_inodes:,} inodes available.')
    elif inodes.split()[-3:-2] == ['0']:
        body.append('The filesystem has no free inodes.')
    sample = '\n\n'.join(body + [
        'Directory sizes (largest first; paths can overlap):\n' + '\n'.join(row for _, row in rows)
    ])
    largest = [row for size, row in rows if size >= 0][:4]
    if not largest:
        largest = ['No directory size could be read.']
    annotation('error' if pressure else 'notice', title, '\n\n'.join(body + ['\n'.join(largest)]))
    try:
        with open(os.environ['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as summary:
            summary.write(f'### {title}\n\n```text\n{sample}\n```\n')
    except OSError:
        print(f'::warning::Could not write the runner disk usage summary {phase}; use its check annotation.', flush=True)


def cgroup_of(pid):
    unified = read(Path(f'/proc/{pid}/cgroup')).removeprefix('0::').strip()
    if not unified.startswith('/'):
        raise OSError(f'cannot read the cgroup of process {pid}')
    return CGROUP_ROOT / unified.lstrip('/')


def as_root(*command, data=None, check=True):
    return subprocess.run(['sudo', '-n', *command], input=data, text=True, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL, check=check)


def cgroup_write(path, value, *, check=True):
    as_root('tee', '--', path, data=f'{value}\n', check=check)


def process_tree(pid):
    yield pid
    for task in Path(f'/proc/{pid}/task').glob('*'):
        for child in read(task / 'children').split():
            yield from process_tree(int(child))


def owned_writer(pid, argument, stamp=None):
    proc = Path(f'/proc/{pid}')
    try:
        if proc.stat().st_uid != os.getuid() or os.fsencode(argument) not in (proc / 'cmdline').read_bytes().split(b'\0'):
            return False
        return stamp is None or read(proc / 'stat').rpartition(') ')[2].split()[19] == stamp
    except (OSError, IndexError):
        return False


def existing_writers(temp):
    base = output_base(temp)
    pid = read(base / 'server/server.pid.txt').strip() if base else ''
    stamp = read(base / 'server/server.starttime').strip() if base else ''
    if pid.isdigit() and stamp.isdigit() and owned_writer(pid, f'--output_base={base}', stamp):
        yield from process_tree(int(pid))
    cache = read(temp / 'bazel-remote.pid').split()
    if len(cache) == 2 and cache[0].isdigit() and owned_writer(cache[0], f'--dir={temp / "bazel-remote"}', cache[1]):
        yield int(cache[0])


def wait_empty(group):
    deadline = time.monotonic() + 2
    while 'populated 1' in read(group / 'cgroup.events'):
        if time.monotonic() >= deadline:
            return False
        time.sleep(0.02)
    return True


def writer_groups(group, parent, temp):
    yield group
    if os.environ.get('LEGION_TEST_DOCKER_HOST') == f'unix://{temp}/legion-test-docker/docker.sock':
        # These are job-owned and outside the build group's tree. Test processes move
        # there to receive Docker's network restrictions.
        for path in (parent / 'legion-test-net', CGROUP_ROOT / 'legion-test-containers'):
            if (path / 'cgroup.kill').exists():
                yield path


def arm_killer(groups):
    # Open the controls while there is room for sudo to start. On pressure, a
    # single pipe write tells the waiting helper to stop every writer group.
    script = '''
        fds=()
        for path; do
            exec {fd}>"$path"
            fds+=("$fd")
        done
        printf 'ready\\n'
        if IFS= read -r request && [[ "$request" == stop ]]; then
            status=0
            for fd in "${fds[@]}"; do
                printf '1\\n' >&"$fd" || status=1
            done
            exit "$status"
        fi
    '''
    return subprocess.Popen(
        ['sudo', '-n', 'bash', '-euc', script, 'disk-guard-kill', *(group / 'cgroup.kill' for group in groups)],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE,
    )


def start_build(command, group):
    # Stop the new shell before it can launch anything. Attach it before resuming
    # so even a detached child inherits the group, and there is no late join
    # racing the guard's cgroup.kill.
    build = subprocess.Popen(['bash', '-c', 'kill -STOP "$$"; exec "$@"', 'enter-build-cgroup', *command])
    _, status = os.waitpid(build.pid, os.WUNTRACED)
    if not os.WIFSTOPPED(status):
        build.returncode = os.waitstatus_to_exitcode(status)
        return build
    try:
        cgroup_write(group / 'cgroup.procs', build.pid)
    except subprocess.CalledProcessError:
        build.kill()
        build.wait()
        raise
    build.send_signal(signal.SIGCONT)
    return build


def monitor(command, filesystem=Path('/'), min_bytes=MIN_BYTES, min_inodes=None, period=PERIOD):
    temp = Path(os.environ['RUNNER_TEMP'])
    parent = cgroup_of(os.getpid())
    group = parent / f'legion-ci-build-{os.getpid()}'
    as_root('mkdir', '--', group)
    killer = None
    try:
        # Bazel's server may have been started by target selection or `bazel info`.
        # Entering the build shell alone would leave that daemon outside supervision.
        for pid in set(existing_writers(temp)):
            location = read(Path(f'/proc/{pid}/cgroup')).removeprefix('0::').strip()
            if location.startswith('/') and CGROUP_ROOT / location.lstrip('/') == parent:
                cgroup_write(group / 'cgroup.procs', pid)
        groups = list(writer_groups(group, parent, temp))
        killer = arm_killer(groups)
        if killer.stdout.readline() != b'ready\n':
            raise OSError('cannot arm the CI disk guard')
        build = None
        while build is None or build.poll() is None:
            stat = os.statvfs(filesystem)
            available = stat.f_bavail * stat.f_frsize, stat.f_favail
            inode_floor = min_inodes if min_inodes is not None else stat.f_files * MIN_INODES_PERCENT // 100
            if available[0] <= min_bytes or (stat.f_files and available[1] <= inode_floor):
                if build is not None and build.poll() is not None:
                    break
                killer.communicate(b'stop\n')
                stopped = killer.returncode == 0 and all(wait_empty(path) for path in groups)
                if build is not None and stopped:
                    build.wait()
                report('under disk pressure', filesystem, pressure=available, stopped=stopped)
                return DISK_PRESSURE_EXIT
            if build is None:
                build = start_build(command, group)
            try:
                build.wait(timeout=period)
            except subprocess.TimeoutExpired:
                pass
        status = build.returncode
        return status if status >= 0 else 128 - status
    finally:
        if killer is not None:
            killer.stdin.close()
            killer.wait()
            killer.stdout.close()
        # Preserve the live Bazel/cache servers for the normal report and cache drain.
        for pid in read(group / 'cgroup.procs').split():
            cgroup_write(parent / 'cgroup.procs', pid, check=False)
        as_root('rmdir', '--', group, check=False)


if __name__ == '__main__':
    if sys.argv[1] == 'report':
        report(sys.argv[2])
    elif sys.argv[1] == 'run':
        sys.exit(monitor(sys.argv[2:]))
    else:
        sys.exit('usage: ci-disk-guard.py report <phase> | run <command> [args...]')
