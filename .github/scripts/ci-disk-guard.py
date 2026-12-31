#!/usr/bin/env python3
"""Measure runner disk pressure without owning the build command."""

from datetime import datetime, timezone
import hashlib
import itertools
import json
import os
from pathlib import Path
import re
import resource
import select
import stat
import subprocess
import sys
import tempfile
import time
from typing import NamedTuple

WARN_BYTES = 4 << 30
WARN_INODES_PERCENT = 5
PERIOD = 0.5

CAPTURE_BYTES = 64 << 10
MEMORY_BYTES = 128 << 20
COMMAND_SECONDS = 4
SAMPLE_SECONDS = 12
ROOT_LIMIT = 32
SLOT_BYTES = 1024
# Reservation, pressure, plan, then label/bytes/inodes per root.
SLOT_COUNT = 3 + 3 * ROOT_LIMIT
SPOOL_BYTES = SLOT_COUNT * SLOT_BYTES
FILE_FLAGS = os.O_NONBLOCK | os.O_NOFOLLOW


def read(path):
    try:
        with os.fdopen(os.open(path, os.O_RDONLY | FILE_FLAGS), 'rb') as stream:
            if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
                return ''
            data = stream.read(CAPTURE_BYTES + 1)
        return data.decode(errors='replace') if len(data) <= CAPTURE_BYTES else ''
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


def env_path(value):
    return Path(value) if value and len(value) <= 4096 and Path(value).is_absolute() else None


def scratches(temp):
    try:
        with os.scandir(temp) as entries:
            names = [entry.name for entry in itertools.islice(entries, 257)]
    except OSError:
        return [], True
    return sorted(names[:256]), len(names) > 256


def directories(temp, temporary_root=Path('/tmp')):
    base, outputs = bazel_paths(temp)
    repository = temporary_root / 'legion-bazel'
    live = env_path(os.environ.get('GOROOT'))
    setup = env_path(os.environ.get('CI_SETUP_GOROOT', os.environ.get('GOROOT')))
    setup_base = setup.parent.parent if setup and setup.parent.name == 'external' else None
    yield Scan('Setup Bazel Go SDK (GOROOT)', setup, context=True)
    if live != setup:
        yield Scan('Live Go SDK (GOROOT)', live, context=True)
    yield Scan('Setup Bazel output base (GOROOT owner)', setup_base, context=True)
    user_roots = {path.parent for path in (base, setup_base) if path is not None}
    names, discovery_incomplete = scratches(temp)
    if discovery_incomplete:
        yield Scan('Scratch discovery incomplete (unreadable or entry cap)', None)
    inventories = [temp / name for name in names if name.startswith('inventory-check.')]
    if not inventories:
        yield Scan('Inventory checker private output base: no private inventory checkout', None)
    for inventory in inventories:
        workspace = inventory / 'source'
        private = inventory_base(workspace, user_roots)
        yield Scan(f'Inventory checker private output base for {workspace}', private)
        # Beside Build and test, inventory-bazel (ci.yaml) gives each Bazel server its output base here.
        own = inventory / 'output-bases'
        if own.is_dir():
            yield Scan(f'Inventory checker own output bases in {own}', own)
    yield Scan('Bazel output base', base, context=True)
    yield Scan('Runner work directory', temp.parent, context=True)
    yield Scan('Runner home cache', Path.home() / '.cache', context=True)
    yield Scan('Temporary directory', temporary_root, context=True)
    yield Scan('Bazel repository cache root', repository, context=True)
    yield Scan('Bazel repository contents cache', repository / 'repository-cache/contents')
    yield Scan('Bazel repository cache excluding contents', repository / 'repository-cache', 'repository')
    yield Scan('Bazel local cache store (proxy)', temp / 'bazel-remote')
    comparisons = [temp / name for name in names
                   if name.startswith('bazel-diff.') and (temp / name / 'base').is_dir()]
    if not comparisons:
        yield Scan('Bazel-diff base worktree: no comparison checkout', None)
        yield Scan('Bazel-diff base output base: no comparison checkout', None)
    for comparison in comparisons:
        yield Scan('Bazel-diff base worktree', comparison / 'base')
        yield Scan('Bazel-diff base output base', comparison / 'base-output')
    yield Scan('Head external repositories', base / 'external' if base else None)
    yield Scan('Head outputs excluding *.runfiles', outputs, 'outputs')
    yield Scan('Head *.runfiles trees', outputs, 'runfiles')
    yield Scan('Head build and test sandbox', base / 'sandbox' if base else None)


def plan(temp):
    scans = list(itertools.islice(directories(temp), ROOT_LIMIT + 1))
    omitted = len(scans) > ROOT_LIMIT
    scans = scans[:ROOT_LIMIT]
    ranked = []
    for scan in scans:
        if not scan.context and scan.path is not None:
            try:
                ranked.append(scan.path.resolve())
            except (OSError, RuntimeError):
                pass
    for variable in ('GOCACHE', 'GOMODCACHE'):
        path = env_path(os.environ.get(variable))
        overlap = False
        if path:
            try:
                resolved = path.resolve()
                overlap = any(resolved.is_relative_to(root) or root.is_relative_to(resolved) for root in ranked)
                if not overlap:
                    ranked.append(resolved)
            except (OSError, RuntimeError):
                path = None
        scans.append(Scan(f'Live Go cache ({variable})', path, context=overlap))
    # Prefer attributable consumers to parent context totals within the wall budget.
    scans.sort(key=lambda scan: scan.context)
    return scans[:ROOT_LIMIT], omitted or len(scans) > ROOT_LIMIT


def capture(argv, deadline, inputs=None):
    """Bound both the bytes buffered and the time spent waiting for one helper."""
    if time.monotonic() >= deadline or (inputs is not None and len(inputs) > CAPTURE_BYTES):
        return b'', False
    source = None
    try:
        if inputs is not None:
            source = os.fdopen(os.memfd_create('ci-disk-roots'), 'w+b')
            source.write(inputs)
            source.seek(0)
        process = subprocess.Popen(argv, stdin=source if source else subprocess.DEVNULL,
                                   stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    except OSError:
        return b'', False
    finally:
        if source:
            source.close()
    buffer = bytearray()
    try:
        poll = select.poll()
        poll.register(process.stdout, select.POLLIN)
        while time.monotonic() < deadline:
            if not poll.poll(max(1, round((deadline - time.monotonic()) * 1000))):
                break
            chunk = os.read(process.stdout.fileno(), min(8192, CAPTURE_BYTES + 1 - len(buffer)))
            if not chunk:
                try:
                    return bytes(buffer), process.wait(timeout=max(0, deadline - time.monotonic())) == 0
                except subprocess.TimeoutExpired:
                    break
            buffer.extend(chunk)
            if len(buffer) > CAPTURE_BYTES:
                del buffer[CAPTURE_BYTES:]
                break
        return bytes(buffer), False
    finally:
        process.stdout.close()
        if process.poll() is None:
            process.kill()
            try:
                process.wait(timeout=.1)
            except subprocess.TimeoutExpired:
                # A filesystem can hold an uninterruptible read. The step's
                # existing lifetime watcher also signals this private group.
                pass


def directory_size(label, path, inodes, part='', deadline=None):
    if deadline is None:
        deadline = time.monotonic() + COMMAND_SECONDS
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
    command = ['/usr/bin/stdbuf', '-o0', '/usr/bin/du', '-H', '-x', mode, '--null']
    inputs = None
    complete_paths = True
    if part == 'runfiles':
        root_device = device_of(path)
        if root_device is None:
            return -1, f'{name}: runfiles root absent or unreadable'
        found, complete_paths = capture(
            ['/usr/bin/stdbuf', '-o0', '/usr/bin/find', path, '-xdev', '-type', 'd', '-name', '*.runfiles',
             '-prune', '-print0'],
            min(deadline, time.monotonic() + COMMAND_SECONDS),
        )
        roots = []
        for entry in found.split(b'\0')[:-1]:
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
    output, complete = capture(command, min(deadline, time.monotonic() + COMMAND_SECONDS), inputs)
    total = None
    partial = []
    # GNU du writes a root total at the end of its walk, even after some read errors.
    # On timeout, use only the complete records already emitted for disjoint children.
    for record in output.split(b'\0')[:-1]:
        size, _, entry_path = record.partition(b'\t')
        if not size.isdigit():
            continue
        if entry_path == os.fsencode(path):
            total = int(size)
        else:
            partial.append(int(size))
    if part == 'runfiles' and partial:
        total = sum(partial)  # One du invocation deduplicates hardlinks across all runfiles roots.
    if complete and total is not None and complete_paths:
        return total, f'{total:,} {units}  {name}'
    reason = 'runfiles search incomplete' if not complete_paths else 'read or scan limit reached'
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


def df(flag, filesystem, deadline):
    result, complete = capture(['/usr/bin/df', flag, '--', filesystem],
                               min(deadline, time.monotonic() + COMMAND_SECONDS))
    return result.decode(errors='replace').rstrip() if complete else f'df {flag}: unavailable'


def annotation(level, title, message):
    escaped = message.replace('%', '%25').replace('\r', '%0D').replace('\n', '%0A')
    print(f'::{level} title={title}::{escaped}', flush=True)


def device_of(path):
    try:
        return path.stat().st_dev if path is not None else None
    except OSError:
        return None


def literal(text):
    return ''.join(char if char.isprintable() else repr(char)[1:-1] for char in text)


def measure(scan, inodes, device, deadline):
    if time.monotonic() >= deadline:
        return [-1, f'{scan.label}: not measured (sample deadline)', scan.context, False]
    size, row = directory_size(scan.label, scan.path, inodes, scan.part, deadline)
    mount = device_of(scan.path)
    if mount is not None and mount != device:
        row += f' [device {os.major(mount)}:{os.minor(mount)}]'
    return [size, literal(row), scan.context, mount == device]


def attempt():
    parts = tuple(os.environ.get(key, '') for key in
                  ('GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT', 'GITHUB_JOB', 'RUNNER_TRACKING_ID'))
    if not all(parts[:3]) or any(len(part) > 128 for part in parts):
        raise ValueError('runner attempt identity unavailable')
    return hashlib.sha256(os.fsencode('\0'.join(parts))).hexdigest()


def spool_path():
    return Path(os.environ['RUNNER_TEMP']) / f'ci-disk-sample-{attempt()}'


def encode_slot(record):
    fields = record if isinstance(record, list) else [record]
    if len(fields) > 4 or any(
        not (isinstance(field, str) and len(field) <= SLOT_BYTES or type(field) is bool
             or type(field) is int and -(1 << 80) < field < 1 << 80) for field in fields
    ):
        return None
    data = json.dumps(record, ensure_ascii=True, separators=(',', ':')).encode() + b'\n'
    return data if len(data) <= SLOT_BYTES else None


def write_slot(fd, index, record, *, timing=()):
    if not 0 <= index < SLOT_COUNT:
        return False
    # Prefer a timed row, but never discard a count because its timing did not fit.
    timed = [record[0], f'{timing[0]} {timing[1]}\n{record[1]}', *record[2:]] if timing else None
    data = (encode_slot(timed) if timed else None) or encode_slot(record)
    if data is None:
        return False
    try:
        return os.pwrite(fd, data, index * SLOT_BYTES) == len(data)
    except OSError:
        return False


def read_slot(fd, index):
    if not 0 <= index < SLOT_COUNT:
        return None
    try:
        data = os.pread(fd, SLOT_BYTES, index * SLOT_BYTES)
        line, newline, padding = data.partition(b'\n')
        if newline and not any(padding):
            return json.loads(line)
    except (OSError, ValueError, RecursionError):
        pass
    return None


def reserve():
    try:
        path = spool_path()
        path.unlink(missing_ok=True)
        with tempfile.NamedTemporaryFile(dir=path.parent, prefix='ci-disk-reserve.', delete=False) as staged:
            try:
                os.posix_fallocate(staged.fileno(), 0, SPOOL_BYTES)
                if os.fstat(staged.fileno()).st_blocks * 512 < SPOOL_BYTES:
                    return False
                if not write_slot(staged.fileno(), 0, [1, attempt()]):
                    return False
                os.replace(staged.name, path)
            finally:
                Path(staged.name).unlink(missing_ok=True)
        return True
    except (OSError, ValueError):
        return False


def open_spool(flags):
    try:
        fd = os.open(spool_path(), flags | FILE_FLAGS)
    except (OSError, ValueError):
        return None
    info = os.fstat(fd)
    if (stat.S_ISREG(info.st_mode) and info.st_uid == os.getuid() and info.st_size == SPOOL_BYTES
            and info.st_blocks * 512 >= SPOOL_BYTES and read_slot(fd, 0) == [1, attempt()]):
        return fd
    os.close(fd)
    return None


def counts(filesystem):
    statvfs = os.statvfs(filesystem)
    return statvfs, statvfs.f_bavail * statvfs.f_frsize, statvfs.f_favail


def utc(timestamp):
    return datetime.fromtimestamp(timestamp // 1_000_000_000, timezone.utc).replace(
        microsecond=timestamp % 1_000_000_000 // 1000).isoformat(timespec='milliseconds')


def sample_pressure(fd, pressure, inodes_first):
    # Write the pressure reading before metadata discovery or directory walks.
    if not write_slot(fd, 1, pressure):
        return
    deadline = time.monotonic() + SAMPLE_SECONDS
    temp = Path(os.environ['RUNNER_TEMP'])
    scans, capped = plan(temp)
    if not write_slot(fd, 2, [len(scans), capped]):
        return
    for index, scan in enumerate(scans):
        slot = 3 + 3 * index
        label = scan.label if scan.path is None else f'{scan.label} ({scan.path})'
        if not write_slot(fd, slot, literal(label)):
            if not write_slot(fd, slot, f'Candidate {index + 1}: path exceeded the record cap'):
                return
    for index, scan in enumerate(scans):
        for inodes in (inodes_first, not inodes_first):
            if time.monotonic() >= deadline:
                return  # Unwritten metric slots remain explicitly unknown on replay.
            started = time.time_ns()
            row = measure(scan, inodes, pressure[2], deadline)
            slot = 4 + 3 * index + inodes
            if not write_slot(fd, slot, row, timing=(started, time.time_ns())):
                if not write_slot(fd, slot, [-1, 'Measurement unavailable (record cap)', scan.context, False]):
                    return


def valid_row(row):
    return (isinstance(row, list) and len(row) == 4 and type(row[0]) is int and -1 <= row[0] < 1 << 80
            and isinstance(row[1], str) and type(row[2]) is bool and type(row[3]) is bool)


def build_exit_time():
    marker = Path(os.environ['RUNNER_TEMP']) / 'ci-build-and-test' / 'build.exit'
    try:
        with os.fdopen(os.open(marker, os.O_RDONLY | FILE_FLAGS), 'rb') as source:
            info = os.fstat(source.fileno())
            if stat.S_ISREG(info.st_mode) and source.read(3) == b'0\n':
                return info.st_mtime_ns
    except OSError:
        pass
    return None


def format_pressure_row(row, build_exit):
    stamp, _, detail = row.partition('\n')
    timing = re.fullmatch(r'([0-9]{1,19}) ([0-9]{1,19})', stamp) if detail else None
    if timing is None or any(int(value) >= 1 << 63 for value in timing.groups()):
        return literal(row) + ' [scan time unavailable]'
    started, ended = map(int, timing.groups())
    if build_exit is None or ended < started:
        phase = 'build boundary unavailable'
    elif started <= build_exit <= ended:
        phase = 'scan spans the successful build exit marker'
    elif build_exit < started:
        phase = 'after the successful build exit marker'
    else:
        phase = 'before the successful build exit marker'
    return f'{literal(detail)} [{utc(started)} to {utc(ended)}; {phase}]'


def rows_text(rows):
    output = []
    for inodes, unit in enumerate(('bytes', 'inodes')):
        axis = rows[inodes]
        ranked = sorted((size, row) for size, row, context, matches in axis
                        if size >= 0 and not context and matches)
        output.append(f'Largest same-device users — {unit} (paths may share hardlinks):')
        for _, row in reversed(ranked[-4:]):
            output.append(row if len(row) <= 280 else row[:279] + '…')
        if not ranked:
            output.append('No same-device count was captured.')
    output.append(f'Unmeasured byte/inode rows: {sum(size < 0 for axis in rows for size, *_ in axis)}')
    for inodes, unit in enumerate(('bytes', 'inodes')):
        output.append(f'All {unit} readings (context or other devices are not ranked):')
        output.extend(f'{"context: " if context else ""}{row}' for _, row, context, _ in rows[inodes])
    return '\n'.join(output)


def replay():
    fd = open_spool(os.O_RDONLY)
    if fd is None:
        return ''
    with os.fdopen(fd, 'rb'):
        pressure = read_slot(fd, 1)
        if (not isinstance(pressure, list) or len(pressure) != 4
                or any(type(value) is not int or not 0 <= value < 1 << 64 for value in pressure[:3])
                or not (type(pressure[3]) is bool or
                        type(pressure[3]) is int and 0 <= pressure[3] < 1 << 63)):
            return ''
        bytes_free, inodes_free, device, observed = pressure
        timestamp = 'timestamp unavailable' if type(observed) is bool else utc(observed)
        try:
            location = f'{os.major(device)}:{os.minor(device)}'
        except (ValueError, OverflowError):
            return ''
        header = (f'Runner disk pressure: {bytes_free:,} bytes and {inodes_free:,} inodes available '
                  f'on / (device {location}). Sample: {timestamp}. The observer did not stop the build.')
        plan_record = read_slot(fd, 2)
        if (not isinstance(plan_record, list) or len(plan_record) != 2 or type(plan_record[0]) is not int
                or not 0 <= plan_record[0] <= ROOT_LIMIT or type(plan_record[1]) is not bool):
            return header + '\nDirectory discovery not captured.'
        build_exit = build_exit_time()
        rows = [[], []]
        for index in range(plan_record[0]):
            label = read_slot(fd, 3 + 3 * index)
            identified = isinstance(label, str)
            if not identified:
                label = f'Candidate {index + 1}: identity not measured'
            for inodes in (0, 1):
                row = read_slot(fd, 4 + 3 * index + inodes)
                if identified and valid_row(row):
                    row[1] = format_pressure_row(row[1], build_exit)
                else:
                    row = [-1, literal(label) + ': not measured', False, False]
                rows[inodes].append(row)
        gap = '\nSome roots were omitted (candidate cap).' if plan_record[1] else ''
        return (header + gap + '\nDirectory walks followed this reading and may span the build and test commands.\n'
                + rows_text(rows))


def publish(title, sample):
    # This is only called in the best-effort diagnostic steps, never in Build.
    saved = False
    try:
        fd = os.open(os.environ['GITHUB_STEP_SUMMARY'], os.O_WRONLY | os.O_APPEND | FILE_FLAGS)
        with os.fdopen(fd, 'a', encoding='utf-8') as summary:
            if stat.S_ISREG(os.fstat(summary.fileno()).st_mode):
                summary.write(f'### {title}\n\n' + '\n'.join('    ' + line for line in sample.splitlines()) + '\n\n')
                summary.flush()
                saved = True
    except (OSError, KeyError):
        pass
    # Both rankings and the gap count precede the detailed table.
    preview = sample.partition('\nAll bytes readings (context or other devices are not ranked):')[0]
    preview = preview.encode()[:4096].decode(errors='ignore').rstrip()
    if not saved:
        preview = 'Job summary write failed.\n' + preview
    annotation('notice' if saved else 'warning', title, preview)


def report(phase, filesystem=Path('/'), *, free_space=None):
    deadline = time.monotonic() + SAMPLE_SECONDS
    body = ([df('-h', filesystem, deadline), df('-i', filesystem, deadline)]
            if free_space is None else [free_space.rstrip()])
    device = filesystem.stat().st_dev
    body.insert(0, f'Sampled filesystem: {filesystem} (device {os.major(device)}:{os.minor(device)}).')
    paths, capped = plan(Path(os.environ['RUNNER_TEMP']))
    rows = [[], []]
    for scan in paths:
        for inodes in (False, True):
            rows[inodes].append(measure(scan, inodes, device, deadline))
    if capped:
        body.append('Some roots were omitted (candidate cap).')
    publish(f'Runner disk usage {phase}', '\n\n'.join(body + [rows_text(rows)]))


def observe(pid, filesystem=Path('/'), warn_bytes=WARN_BYTES,
            warn_inodes_percent=WARN_INODES_PERCENT, period=PERIOD):
    spool = open_spool(os.O_RDWR)
    if spool is None:
        return
    with os.fdopen(spool, 'rb+'):
        try:
            fd = os.pidfd_open(pid)
        except ProcessLookupError:
            return
        try:
            poll = select.poll()
            poll.register(fd, select.POLLIN)
            while not poll.poll(0):
                vfs, bytes_free, inodes_free = counts(filesystem)
                low_inodes = bool(vfs.f_files and inodes_free * 100 <= vfs.f_files * warn_inodes_percent)
                if bytes_free <= warn_bytes or low_inodes:
                    sample_pressure(spool,
                                    [bytes_free, inodes_free, filesystem.stat().st_dev, time.time_ns()],
                                    low_inodes)
                    return
                poll.poll(round(period * 1000))
        finally:
            os.close(fd)


def limit_memory():
    soft, hard = resource.getrlimit(resource.RLIMIT_AS)
    if soft == resource.RLIM_INFINITY or soft > MEMORY_BYTES:
        resource.setrlimit(resource.RLIMIT_AS, (MEMORY_BYTES, hard))


if __name__ == '__main__':
    limit_memory()
    if sys.argv[1:] == ['reserve']:
        sys.exit(0 if reserve() else 1)
    elif len(sys.argv) == 3 and sys.argv[1] == 'before':
        report('selector handoff (before build)', free_space=sys.argv[2])
    elif sys.argv[1:] == ['after']:
        pressure = replay()
        if not pressure:
            pressure = ('No valid in-build pressure sample is available. '
                        'This does not show that the runner stayed above the warning thresholds.')
        publish('Runner disk pressure during build', pressure)
        report('after build')
    elif len(sys.argv) == 3 and sys.argv[1] == 'observe':
        observe(int(sys.argv[2]))
    else:
        sys.exit('usage: ci-disk-guard.py reserve | before <free-space-sample> | after | observe <build-pid>')
