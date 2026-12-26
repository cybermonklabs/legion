#!/usr/bin/env python3
"""Measure runner disk pressure without owning the build command."""

from concurrent.futures import ThreadPoolExecutor
import hashlib
import os
from pathlib import Path
import re
import select
import subprocess
import sys
from typing import NamedTuple

WARN_BYTES = 4 << 30
WARN_INODES_PERCENT = 5
PERIOD = 0.5


def read(path):
    try:
        return path.read_text(errors='replace')
    except OSError:
        return ''


def bazel_paths(temp):
    match = re.fullmatch(r'((/.+)/execroot/[^/]+/bazel-out)/.+/testlogs\n?', read(temp / 'testlogs-path'))
    return (Path(match[2]), Path(match[1])) if match else (None, None)


class Scan(NamedTuple):
    label: str
    path: Path | None
    part: str = ''
    context: bool = False


def inventory_base(workspace, user_roots):
    # The checkout is gone by the handoff. Bazel names the default base by the
    # canonical workspace path, and its saved JVM arguments confirm the owner.
    # Check only candidates under the observed output-user roots; do not start
    # a Bazel server or infer a size from an unconfirmed directory.
    try:
        workspace = workspace.resolve()
    except (OSError, RuntimeError):
        return None
    digest = hashlib.md5(os.fsencode(workspace), usedforsecurity=False).hexdigest()
    for parent in sorted(user_roots):
        try:
            base = (parent / digest).resolve()
        except (OSError, RuntimeError):
            continue
        argv = read(base / 'server/cmdline').split('\0')
        if f'--workspace_directory={workspace}' in argv and f'--output_base={base}' in argv:
            return base
    return None


def directories(temp, temporary_root=Path('/tmp')):
    base, outputs = bazel_paths(temp)
    repository = temporary_root / 'legion-bazel'
    setup_go = os.environ.get('CI_SETUP_GOROOT', os.environ.get('GOROOT'))
    goroot = Path(setup_go) if setup_go and Path(setup_go).is_absolute() else None
    setup_base = goroot.parent.parent if goroot and goroot.parent.name == 'external' else None
    yield Scan('Setup Bazel Go SDK (GOROOT)', goroot, context=True)
    yield Scan('Setup Bazel output base (GOROOT owner)', setup_base, context=True)
    user_roots = {path.parent for path in (base, setup_base) if path is not None}
    inventories = sorted(temp.glob('inventory-check.*'))
    if not inventories:
        yield Scan('Inventory checker private output base: no private inventory checkout', None)
    for inventory in inventories:
        workspace = inventory / 'source'
        private = inventory_base(workspace, user_roots)
        yield Scan(f'Inventory checker private output base for {workspace}', private)
    yield Scan('Bazel output base', base, context=True)
    yield Scan('Runner work directory', temp.parent, context=True)
    yield Scan('Runner home cache', Path.home() / '.cache', context=True)
    yield Scan('Temporary directory', temporary_root, context=True)
    yield Scan('Bazel repository cache root', repository, context=True)
    yield Scan('Bazel repository contents cache', repository / 'repository-cache/contents')
    yield Scan('Bazel repository cache excluding contents', repository / 'repository-cache', 'repository')
    yield Scan('Bazel local cache store (proxy)', temp / 'bazel-remote')
    comparisons = sorted(path for path in temp.glob('bazel-diff.*') if (path / 'base').is_dir())
    if not comparisons:
        yield Scan('Bazel-diff base worktree: no comparison checkout', None)
        yield Scan('Bazel-diff base output base: no comparison checkout', None)
    for comparison in comparisons:
        yield Scan('Bazel-diff base worktree', comparison / 'base')
        yield Scan('Bazel-diff base output base', comparison / 'base-output')
    yield Scan('Head external repositories', base / 'external' if base else None)
    yield Scan('Head outputs excluding *.runfiles', outputs, 'outputs')
    yield Scan('Head *.runfiles trees', outputs, 'runfiles')
    yield Scan('Head build sandbox', base / 'sandbox' if base else None)
    yield Scan('Bazel test sandbox', Path('/mnt/legion-bazel-sandbox'))


def directory_size(label, path, inodes, part=''):
    if path is None:
        return -1, f'{label}: unavailable'
    configured = path
    try:
        path = path.resolve()
    except (OSError, RuntimeError):
        return -1, f'{label} ({configured}): unreadable: cannot resolve the path'
    name = f'{label} ({path})' if path == configured else f'{label} ({configured} → {path})'
    units = 'inodes' if inodes else 'bytes'
    mode = '--inodes' if inodes else '-B1'
    limit = ['timeout', '--foreground', '-k', '1s', '4s']
    command = [*limit, 'stdbuf', '-o0', 'du', '-H', '-x', mode, '--null']
    inputs = None
    complete_paths = True
    if part == 'runfiles':
        root_device = device_of(path)
        if root_device is None:
            return -1, f'{name}: runfiles root absent or unreadable'
        found = subprocess.run(
            [*limit, 'stdbuf', '-o0', 'find', path, '-xdev', '-type', 'd', '-name', '*.runfiles', '-prune', '-print0'],
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
        )
        roots = []
        complete_paths = found.returncode == 0
        for entry in found.stdout.split(b'\0')[:-1]:
            mount = device_of(Path(os.fsdecode(entry)))
            if mount == root_device:
                roots.append(entry)
            elif mount is None:
                complete_paths = False
        if not roots:
            return (0, f'0 {units}  {name}') if complete_paths else (-1, f'{name}: runfiles search incomplete')
        inputs = b'\0'.join(roots) + b'\0'
        command += ['--max-depth=0', '--files0-from=-']
    else:
        if part == 'outputs':
            command.append('--exclude=*.runfiles')
        elif part == 'repository':
            command.append(f'--exclude={path / "contents"}')
        command += ['--max-depth=1', '--', path]
    result = subprocess.run(command, input=inputs, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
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
    if part == 'runfiles' and partial:
        total = sum(partial)  # One du invocation deduplicates hardlinks across all runfiles roots.
    if result.returncode == 0 and total is not None and complete_paths:
        return total, f'{total:,} {units}  {name}'
    if result.returncode == 124:
        reason = 'directory scan timed out'
    elif result.returncode == 137:
        reason = 'directory scan killed (SIGKILL); deadline or out-of-memory not distinguished'
    elif not complete_paths:
        reason = 'runfiles search incomplete'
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


def device_of(path):
    try:
        return path.stat().st_dev if path is not None else None
    except OSError:
        return None


def count_rows(paths, inodes, device):
    def measure(scan):
        size, row = directory_size(scan.label, scan.path, inodes, scan.part)
        mount = device_of(scan.path)
        if mount is not None and mount != device:
            row += f' [device {os.major(mount)}:{os.minor(mount)}]'
        return size, row, scan.context, mount == device

    with ThreadPoolExecutor(max_workers=4) as pool:
        return sorted(pool.map(measure, paths), reverse=True)


def report(phase, filesystem=Path('/'), pressure='', outcome=''):
    paths = list(directories(Path(os.environ['RUNNER_TEMP'])))
    stat = os.statvfs(filesystem)
    if not pressure and stat.f_files and stat.f_favail * 100 <= stat.f_files * WARN_INODES_PERCENT:
        pressure = 'inodes'
    body = [df('-h', filesystem), df('-i', filesystem)]
    if outcome:
        body.insert(0, outcome)
    device = filesystem.stat().st_dev
    name = f'{os.major(device)}:{os.minor(device)}'
    byte_rows, inode_rows = (count_rows(paths, inodes, device) for inodes in (False, True))
    title = f'Runner disk usage {phase}'
    body.insert(0, f'Sampled filesystem: {filesystem} (device {name}).')
    sample = list(body)
    for unit, rows in (('bytes', byte_rows), ('inodes', inode_rows)):
        same = [row for _, row, context, matches in rows if not context and matches]
        other = [row for _, row, context, matches in rows if not context and not matches]
        context_rows = [row for _, row, context, _ in rows if context]
        sample.extend([
            f'Same-device attribution — {unit} (disjoint paths; do not add hardlinks across rows):\n'
            + '\n'.join(same or ['No candidate path could be matched to this device.']),
            f'Other-device, absent or unavailable candidates — {unit}:\n' + '\n'.join(other),
            f'Context totals — {unit} (overlap with attribution; do not add):\n' + '\n'.join(context_rows),
        ])
    ranks = inode_rows if pressure == 'inodes' else byte_rows
    largest = [row for size, row, context, matches in ranks if size >= 0 and not context and matches][:4]
    selection = [] if any(scan.label == 'Bazel-diff base worktree' for scan in paths) else [
        'No comparison checkout: this sample cannot size the selector worktree lifetime.'
    ]
    annotation('notice', title, '\n\n'.join(body + selection + (largest or ['No same-device counts could be read.'])))
    try:
        with open(os.environ['GITHUB_STEP_SUMMARY'], 'a', encoding='utf-8') as summary:
            summary.write(f'### {title}\n\n```text\n' + '\n\n'.join(sample + selection) + '\n```\n')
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
