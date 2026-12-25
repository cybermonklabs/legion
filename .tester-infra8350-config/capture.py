#!/usr/bin/env python3
import contextlib
import datetime
import json
import os
from pathlib import Path
import selectors
import signal
import subprocess
import sys
import threading
import time


def atomic_json(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + '.' + str(os.getpid()) + '.tmp')
    with temporary.open('w') as output:
        json.dump(value, output, indent=2)
        output.write('\n')
        output.flush()
        os.fsync(output.fileno())
    temporary.replace(path)


def diagnostic(value):
    data = ('CAPTURE ' + json.dumps(value, sort_keys=True) + '\n').encode()
    write_all(2, data)


def write_all(fd, data):
    view = memoryview(data)
    while view:
        size = os.write(fd, view)
        view = view[size:]


class Termination(BaseException):
    def __init__(self, signum, record=None):
        self.signum = signum
        self.record = record
        super().__init__(signal.Signals(signum).name)


def terminate(signum):
    if signum not in (signal.SIGKILL, signal.SIGSTOP):
        signal.signal(signum, signal.SIG_DFL)
    os.kill(os.getpid(), signum)
    raise SystemExit(128 + signum)


def execute(stem, argv, cwd=None, env=None, layer='command', forward_stdout=1, **metadata):
    stem = Path(stem)
    stem.parent.mkdir(parents=True, exist_ok=True)
    argv = list(map(str, argv))
    started = time.time()
    monotonic = time.monotonic()
    record = dict(metadata, layer=layer, argv=argv, command=argv, cwd=str(Path(cwd or os.getcwd()).resolve()),
                  started_at=datetime.datetime.fromtimestamp(started, datetime.timezone.utc).isoformat(),
                  started_unix=started, state='started', exit=None, child_exit=None, child_status_observed=False,
                  outer_signal=None, stdout=str(stem) + '.stdout', stderr=str(stem) + '.stderr')
    atomic_json(str(stem) + '.start.json', record)
    atomic_json(str(stem) + '.json', record)
    diagnostic(record)
    with open(str(stem) + '.stdout', 'wb', buffering=0) as out, open(str(stem) + '.stderr', 'wb', buffering=0) as err:
        try:
            child = subprocess.Popen(argv, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0)
        except OSError as error:
            atomic_json(str(stem) + '.spawn-error.json', dict(record, error=str(error)))
            raise
        selector = selectors.DefaultSelector()
        selector.register(child.stdout, selectors.EVENT_READ, (out, forward_stdout))
        selector.register(child.stderr, selectors.EVENT_READ, (err, 2))
        def interrupted(signum, frame):
            raise Termination(signum)
        handlers = {signum: signal.getsignal(signum) for signum in (signal.SIGINT, signal.SIGTERM)}
        for signum in handlers:
            signal.signal(signum, interrupted)
        try:
            while selector.get_map():
                for key, _ in selector.select():
                    chunk = os.read(key.fileobj.fileno(), 65536)
                    if not chunk:
                        selector.unregister(key.fileobj)
                        key.fileobj.close()
                        continue
                    output, fd = key.data
                    output.write(chunk)
                    write_all(fd, chunk)
            code = child.wait()
            os.fsync(out.fileno())
            os.fsync(err.fileno())
        except Termination as error:
            for signum in handlers:
                signal.signal(signum, signal.SIG_IGN)
            code = child.poll()
            record.update(state='interrupted', origin='outer', outer_signal=error.signum,
                          exit=code, child_exit=code, child_status_observed=code is not None,
                          seconds=round(time.monotonic() - monotonic, 3),
                          stdout_bytes=out.tell(), stderr_bytes=err.tell())
            os.fsync(out.fileno())
            os.fsync(err.fileno())
            atomic_json(str(stem) + '.interrupted.json', record)
            atomic_json(str(stem) + '.json', record)
            diagnostic(record)
            if code is None:
                try:
                    child.send_signal(error.signum)
                except ProcessLookupError:
                    pass
            error.record = record
            raise
        finally:
            selector.close()
            for signum, handler in handlers.items():
                signal.signal(signum, handler)
        record.update(exit=code, child_exit=code, child_status_observed=True,
                      seconds=round(time.monotonic() - monotonic, 3),
                      stdout_bytes=out.tell(), stderr_bytes=err.tell())
    if code < 0:
        record.update(state='interrupted', origin='child', signal=-code)
        atomic_json(str(stem) + '.interrupted.json', record)
        atomic_json(str(stem) + '.json', record)
        diagnostic(record)
        raise Termination(-code, record)
    record.update(state='completed', completed_at=datetime.datetime.now(datetime.timezone.utc).isoformat())
    atomic_json(str(stem) + '.complete.json', record)
    atomic_json(str(stem) + '.json', record)
    diagnostic(record)
    return record


def read_resource(path):
    try:
        return {'status': 'available', 'raw': Path(path).read_text()}
    except OSError as error:
        return {'status': 'unsupported-or-unavailable', 'error': str(error)}


def cgroup_resources():
    memberships = read_resource('/proc/self/cgroup')
    mounts = read_resource('/proc/self/mountinfo')
    result = {'membership': memberships, 'mountinfo': mounts, 'v1': [], 'v2': []}
    if memberships['status'] != 'available' or mounts['status'] != 'available':
        result['status'] = 'unsupported-or-unavailable'
        return result
    groups = []
    for line in memberships['raw'].splitlines():
        _, controllers, group = line.split(':', 2)
        groups.append((controllers.split(',') if controllers else [], group))
    for line in mounts['raw'].splitlines():
        left, right = line.split(' - ', 1)
        fields, options = left.split(), right.split()
        if options[0] not in ('cgroup', 'cgroup2'):
            continue
        version = 'v2' if options[0] == 'cgroup2' else 'v1'
        root, mount = fields[3:5]
        for controllers, group in groups:
            if version == 'v2' and controllers:
                continue
            if version == 'v1' and not set(controllers).intersection(options[2].split(',')):
                continue
            if group == root:
                relative = ''
            elif root != '/' and group.startswith(root.rstrip('/') + '/'):
                relative = group[len(root):].lstrip('/')
            else:
                relative = group.lstrip('/')
            directory = Path(mount) / relative
            names = ['cpu.max', 'cpu.stat', 'memory.max', 'memory.current', 'memory.peak', 'memory.events', 'memory.swap.current'] if version == 'v2' else [
                'cpu.cfs_quota_us', 'cpu.cfs_period_us', 'cpu.stat', 'cpuacct.usage', 'memory.limit_in_bytes',
                'memory.usage_in_bytes', 'memory.max_usage_in_bytes', 'memory.failcnt', 'memory.oom_control']
            files = {name: read_resource(directory / name) for name in names}
            result[version].append({'directory': str(directory), 'controllers': controllers, 'files': files})
    result['status'] = 'available' if result['v1'] or result['v2'] else 'unsupported-or-unavailable'
    for version in ('v1', 'v2'):
        result[version + '_status'] = 'available' if result[version] else 'unsupported-or-unavailable'
    return result


def diagnostic_command(argv, stem):
    stem = Path(stem)
    try:
        with open(str(stem) + '.stdout', 'wb') as stdout, open(str(stem) + '.stderr', 'wb') as stderr:
            child = subprocess.run(argv, stdout=stdout, stderr=stderr)
        return {'argv': argv, 'exit': child.returncode,
                'stdout': Path(str(stem) + '.stdout').read_text(errors='replace'),
                'stderr': Path(str(stem) + '.stderr').read_text(errors='replace')}
    except OSError as error:
        return {'argv': argv, 'status': 'unsupported-or-unavailable', 'error': str(error)}


class Diagnostics(contextlib.AbstractContextManager):
    def __init__(self, directory, interval=10):
        self.directory = Path(directory)
        self.interval = interval
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self.sample, daemon=True)

    def __enter__(self):
        self.directory.mkdir(parents=True, exist_ok=True)
        self.thread.start()
        return self

    def sample(self):
        number = 0
        with (self.directory / 'samples.jsonl').open('a') as output:
            while not self.stop.is_set():
                number += 1
                directory = self.directory / (str(time.time_ns()) + '-' + str(number))
                directory.mkdir()
                row = {'time': time.time(), 'meminfo': read_resource('/proc/meminfo'),
                       'loadavg': read_resource('/proc/loadavg'), 'cgroups': cgroup_resources(),
                       'ps': diagnostic_command(['ps', '-e', '-o', 'pid,ppid,etimes,pcpu,rss,stat,args', '--forest'], directory / 'ps'),
                       'df': diagnostic_command(['df', '-P', '-B1', str(self.directory), '/'], directory / 'df')}
                for name in ('meminfo', 'loadavg'):
                    (directory / (name + '.raw')).write_text(row[name].get('raw', row[name].get('error', '')))
                atomic_json(directory / 'cgroups.json', row['cgroups'])
                output.write(json.dumps(row) + '\n')
                output.flush()
                memory = {line.split(':')[0]: line.split(':', 1)[1].strip() for line in row['meminfo'].get('raw', '').splitlines() if ':' in line}
                processes = [line.split(None, 6) for line in row['ps'].get('stdout', '').splitlines()[1:]]
                largest = sorted((fields for fields in processes if len(fields) == 7 and fields[4].isdigit()),
                                 key=lambda fields: int(fields[4]), reverse=True)[:5]
                unavailable = {version: sorted({name for group in row['cgroups'][version] for name, value in group['files'].items()
                                                if value['status'] != 'available'}) for version in ('v1', 'v2')}
                diagnostic({'host_sample': number, 'time': row['time'], 'MemAvailable': memory.get('MemAvailable', 'unsupported'),
                            'SwapFree': memory.get('SwapFree', 'unsupported'), 'loadavg': row['loadavg'].get('raw', 'unsupported').strip(),
                            'cgroup_v1': row['cgroups'].get('v1_status', 'unsupported-or-unavailable'),
                            'cgroup_v2': row['cgroups'].get('v2_status', 'unsupported-or-unavailable'),
                            'ps_exit': row['ps'].get('exit'), 'df': row['df'].get('stdout', row['df'].get('error', '')).strip(),
                            'largest_rss_processes': [{'pid': fields[0], 'ppid': fields[1], 'rss_kib': fields[4], 'command': fields[6]} for fields in largest],
                            'unsupported_cgroup_files': unavailable,
                            'raw_directory': str(directory)})
                self.stop.wait(self.interval)

    def __exit__(self, *error):
        self.stop.set()
        self.thread.join()
