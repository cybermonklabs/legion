#!/usr/bin/env python3
"""Measure runner disk pressure without owning the build command."""

from concurrent.futures import ThreadPoolExecutor
import os
from pathlib import Path
import re
import select
import subprocess
import sys

WARN_BYTES = 4 << 30
WARN_INODES_PERCENT = 5
PERIOD = 0.5


def read(path):
    try:
        return path.read_text(errors='replace')
    except OSError:
        return ''


def output_base(temp):
    match = re.fullmatch(r'(/.+)/execroot/[^/]+/bazel-out/.+/testlogs\n?', read(temp / 'testlogs-path'))
    return Path(match[1]) if match else None


def directories(temp, temporary_root=Path('/tmp')):
    yield 'Bazel output base', output_base(temp)
    yield 'Bazel test sandbox', Path('/mnt/legion-bazel-sandbox')
    yield 'Runner work directory', temp.parent
    yield 'Runner home cache', Path.home() / '.cache'
    yield 'Temporary directory', temporary_root
    repository_root = temporary_root / 'legion-bazel'
    yield 'Bazel repository cache root', repository_root
    yield 'Bazel repository cache', repository_root / 'repository-cache'
    yield 'Bazel repository contents cache', repository_root / 'repository-cache/contents'
    for comparison in sorted(temp.glob('bazel-diff.*')):
        yield 'Bazel-diff base worktree', comparison / 'base'
        yield 'Bazel-diff base output base', comparison / 'base-output'
    yield 'Bazel local cache store', temp / 'bazel-remote'


def directory_size(label, path, inodes):
    if path is None:
        return -1, f'{label}: unreadable: no usable Bazel test-log path'
    configured = path
    try:
        path = path.resolve()
    except (OSError, RuntimeError):
        return -1, f'{label} ({configured}): unreadable: cannot resolve the path'
    name = f'{label} ({path})' if path == configured else f'{label} ({configured} → {path})'
    units = 'inodes' if inodes else 'bytes'
    mode = '--inodes' if inodes else '-B1'
    command = ['timeout', '--foreground', '-k', '1s', '4s', 'stdbuf', '-o0', 'du', '-H', '-x', mode,
               '--null', '--max-depth=1', '--', path]
    result = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    total = None
    partial = []
    # GNU du writes a root total at the end of its walk, even after some read errors.
    # On timeout, use only the complete records already emitted for disjoint children.
    for record in result.stdout.split(b'\0')[:-1]:
        size, _, entry_path = record.partition(b'\t')
        if not size.isdigit():
            continue
        if entry_path == os.fsencode(path):
            total = int(size)
        else:
            partial.append(int(size))
    if result.returncode == 0 and total is not None:
        return total, f'{total:,} {units}  {name}'
    if result.returncode == 124:
        reason = 'directory scan timed out'
    elif result.returncode == 137:
        reason = 'directory scan killed (SIGKILL); deadline or out-of-memory not distinguished'
    else:
        reason = 'du could not read the entire directory'
    if total is not None or partial:
        size = total if total is not None else sum(partial)
        return size, f'at least {size:,} {units} (partial)  {name}; {reason}'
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


def count_rows(paths, inodes):
    with ThreadPoolExecutor(max_workers=4) as pool:
        return sorted(pool.map(lambda entry: directory_size(*entry, inodes), paths), reverse=True)


def report(phase, filesystem=Path('/'), pressure='', outcome=''):
    paths = list(directories(Path(os.environ['RUNNER_TEMP'])))
    stat = os.statvfs(filesystem)
    if not pressure and stat.f_files and stat.f_favail * 100 <= stat.f_files * WARN_INODES_PERCENT:
        pressure = 'inodes'
    body = [df('-h', filesystem), df('-i', filesystem)]
    if outcome:
        body.insert(0, outcome)
    byte_rows, inode_rows = (count_rows(paths, inodes) for inodes in (False, True))
    title = f'Runner disk usage {phase}'
    heading = 'Directory totals (largest first; paths can overlap)'
    sample = '\n\n'.join(body + [
        heading + ' — bytes:\n' + '\n'.join(row for _, row in byte_rows),
        heading + ' — inodes:\n' + '\n'.join(row for _, row in inode_rows),
    ])
    rows = inode_rows if pressure == 'inodes' else byte_rows
    largest = [row for size, row in rows if size >= 0][:4] or ['No directory counts could be read.']
    annotation('notice', title, '\n\n'.join(body + ['\n'.join(largest)]))
    try:
        with open(os.environ['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as summary:
            summary.write(f'### {title}\n\n```text\n{sample}\n```\n')
    except OSError:
        print(f'::warning::Could not write the runner disk usage summary {phase}; use its check annotation.', flush=True)


def observe(pid, filesystem=Path('/'), warn_bytes=WARN_BYTES,
            warn_inodes_percent=WARN_INODES_PERCENT, period=PERIOD):
    try:
        fd = os.pidfd_open(pid)
    except ProcessLookupError:
        return  # The build finished before the observer attached.
    try:
        poll = select.poll()
        poll.register(fd, select.POLLIN)
        while not poll.poll(0):
            stat = os.statvfs(filesystem)
            bytes_free = stat.f_bavail * stat.f_frsize
            inodes_free = stat.f_favail
            low_inodes = stat.f_files and inodes_free * 100 <= stat.f_files * warn_inodes_percent
            if bytes_free <= warn_bytes or low_inodes:
                message = f'Runner disk pressure: {bytes_free:,} bytes and {inodes_free:,} inodes available. Build continues.'
                annotation('warning', 'Runner disk pressure', message)
                report('at first disk pressure', filesystem, 'inodes' if low_inodes else 'bytes', message)
                return
            poll.poll(round(period * 1000))
    finally:
        os.close(fd)


if __name__ == '__main__':
    if len(sys.argv) == 3 and sys.argv[1] == 'report':
        report(sys.argv[2])
    elif len(sys.argv) == 3 and sys.argv[1] == 'observe':
        observe(int(sys.argv[2]))
    else:
        sys.exit('usage: ci-disk-guard.py report <phase> | observe <build-pid>')
