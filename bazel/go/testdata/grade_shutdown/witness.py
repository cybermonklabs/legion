import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import signal
import subprocess
import time
from urllib.parse import unquote, urlsplit
import uuid


ROOT = Path('/work/runner-temp/task50-native')
OUTPUT_BASE = Path('/work/rt-bazel-output')
BEP = Path('/work/out/ordinary/bep.json')
ORIGINAL_EXIT = Path('/work/rt-bazel/test.rc')
FAILURE = '//bazel/go/testdata/grade_shutdown:failure'
ASSERTION = 'TASK50_FIRST_FAILURE: planted assertion after a real Docker operation'


def emit(name, **fields):
    event = {'event': name, 'ns': time.monotonic_ns(), **fields}
    line = json.dumps(event, sort_keys=True)
    with (ROOT / 'writer.jsonl').open('a') as output:
        output.write(line + '\n')
        output.flush()
        os.fsync(output.fileno())
    print(json.dumps({**event, 'durable_after_ns': time.monotonic_ns()}, sort_keys=True), flush=True)


def complete_json(path, size):
    if not path.is_file():
        return []
    with path.open('rb') as stream:
        data = stream.read(size + 1)
    if len(data) > size:
        raise ValueError(f'{path} exceeded the fixture limit')
    return [json.loads(line) for line in data.splitlines(keepends=True) if line.endswith(b'\n')]


def stat(proc):
    fields = (proc / 'stat').read_text().rsplit(') ', 1)[1].split()
    return fields[0], fields[19]


def test_failure():
    invocation = None
    for row in complete_json(BEP, 8 * 1024 * 1024):
        if 'started' in row:
            invocation = row
        identity = row.get('id', {}).get('testResult', {})
        if identity.get('label') != FAILURE:
            continue
        result = row['testResult']
        info = result.get('executionInfo', {})
        if (invocation is None or identity.get('attempt') != 1 or result.get('status') != 'FAILED'
                or info.get('strategy') != 'linux-sandbox' or result.get('cachedLocally')
                or info.get('cachedRemotely')):
            raise RuntimeError('the planted failure lacks an uncached sandbox attempt')
        return invocation, row
    return None


def writer(mode):
    cgroup = os.environ['LEGION_TEST_NET_CGROUP']
    if cgroup != '/init/legion-test-net/tests' or '/sandbox/linux-sandbox/' not in os.getcwd():
        raise RuntimeError('the writer requires the native Grade linux-sandbox and its test cgroup')
    (Path('/sys/fs/cgroup' + cgroup) / 'cgroup.procs').write_text(str(os.getpid()) + '\n')
    if Path('/proc/self/cgroup').read_text().strip() != '0::' + cgroup:
        raise RuntimeError('the writer did not join the isolated Docker test scope')
    host = os.environ['LEGION_TEST_DOCKER_HOST']
    if host != 'unix:///work/docker-temp/legion-test-docker/docker.sock':
        raise RuntimeError('unexpected native Grade Docker socket')
    volume = 'task50-' + uuid.uuid4().hex
    deadline = time.monotonic_ns() + 80_000_000_000
    emit('identity', pid=os.getpid(), start=stat(Path('/proc/self'))[1], cgroup=cgroup,
         cwd=os.getcwd(), volume=volume, socket=host, deadline_ns=deadline)
    interrupted = False

    def cancel(signum, _):
        nonlocal interrupted
        interrupted = signum == signal.SIGINT

    signal.signal(signal.SIGINT, cancel)

    def docker(*command):
        done = subprocess.run(['/usr/local/bin/docker', '--host', host, *command], capture_output=True,
                              text=True, check=True, timeout=3)
        if done.stdout.strip() != volume:
            raise RuntimeError(f'Docker {command[1]} did not acknowledge the owned volume')
        emit('docker_ack', operation=command[1], volume=volume)

    docker('volume', 'create', volume)
    try:
        while time.monotonic_ns() < deadline:
            docker('volume', 'inspect', '--format', '{{.Name}}', volume)
            if mode == 'normal':
                break
            if mode == 'workload' and test_failure():
                os.kill(os.getpid(), signal.SIGINT)
                emit('workload_signal', signal='SIGINT')
                break
            time.sleep(.20)
        else:
            if mode == 'workload':
                raise RuntimeError('the concurrent failed test did not report a Bazel result')
            raise RuntimeError('the external TERM intervention did not arrive within the fixture window')
    finally:
        docker('volume', 'rm', volume)
        emit('durable_last_write', volume=volume)
    return 130 if interrupted else 0


def failure():
    deadline = time.monotonic() + 40
    while time.monotonic() < deadline:
        if any(row.get('operation') == 'inspect' for row in complete_json(ROOT / 'writer.jsonl', 1_000_000)):
            if '/sandbox/linux-sandbox/' not in os.getcwd():
                raise RuntimeError('the first failure did not run in linux-sandbox')
            print(ASSERTION, flush=True)
            return 19
        time.sleep(.05)
    raise RuntimeError('the sibling writer never acknowledged a Docker operation')


def snapshot():
    failed = test_failure()
    if failed is None or ORIGINAL_EXIT.exists():
        raise RuntimeError('need a failed attempt with the original command exit still pending')
    started_event, failure_event = failed
    started, attempt, result = started_event['started'], failure_event['id']['testResult'], failure_event['testResult']
    uri, = (urlsplit(entry['uri']) for entry in result['testActionOutput'] if entry['name'] == 'test.log')
    path = Path(unquote(uri.path)).resolve(strict=True)
    if (uri.scheme != 'file' or uri.netloc or uri.fragment or uri.query
            or not path.is_relative_to(OUTPUT_BASE / 'execroot')
            or path.parts[-3:] != ('grade_shutdown', 'failure', 'test.log')):
        raise RuntimeError('the original failed test log is outside the expected output base')
    with path.open('rb') as stream:
        data = stream.read(131073)
    if len(data) > 131072 or ASSERTION.encode() not in data:
        raise RuntimeError('the bounded original log did not contain the planted assertion')
    events = complete_json(ROOT / 'writer.jsonl', 1_000_000)
    identity, = (row for row in events if row['event'] == 'identity')
    # The next complete record establishes that the previous one passed fsync.
    recent = [row for row in events[:-1] if row.get('operation') == 'inspect'][-2:]
    if (len(recent) != 2 or not recent[0]['ns'] < recent[1]['ns']
            or not 0 <= time.monotonic_ns() - recent[1]['ns'] <= 2_000_000_000
            or any(row['event'] == 'durable_last_write' for row in events)):
        raise RuntimeError('no fresh, advancing Docker heartbeat from the live writer')
    cgroup = '/init/legion-test-net/tests'
    if identity['cgroup'] != cgroup:
        raise RuntimeError('the writer did not report the protected test cgroup')
    witnessed = []
    for pid in (Path('/sys/fs/cgroup' + cgroup) / 'cgroup.procs').read_text().split():
        proc = Path('/proc') / pid
        try:
            status = (proc / 'status').read_text().splitlines()
            mapping, = (row.split()[1:] for row in status if row.startswith('NSpid:'))
            uids, = (row.split()[1:] for row in status if row.startswith('Uid:'))
            state, ticks = stat(proc)
            if mapping[-1] != str(identity['pid']) or ticks != identity['start'] or state == 'Z':
                continue
            arguments = (proc / 'cmdline').read_bytes().rstrip(b'\0').split(b'\0')
            cwd = os.readlink(proc / 'cwd')
        except (FileNotFoundError, ProcessLookupError):
            continue
        if (uids == ['1000'] * 4 and cwd == identity['cwd'] and len(arguments) == 4
                and arguments[0] == b'/usr/bin/python3' and arguments[1].endswith(b'/grade_shutdown/witness.py')
                and arguments[2:] == [b'writer', b'--mode=external']):
            witnessed.append({'pid': int(pid), 'uid': int(uids[0]), 'cwd': cwd,
                              'argv': [os.fsdecode(arg) for arg in arguments]})
    server = int(started['serverPid'])
    argv = (Path('/proc') / str(server) / 'cmdline').read_bytes().split(b'\0')
    if len(witnessed) != 1 or os.fsencode(f'--output_base={OUTPUT_BASE}') not in argv or ORIGINAL_EXIT.exists():
        raise RuntimeError('could not bind the original live server and writer before the test exit')
    sampled = time.monotonic_ns()
    if identity['deadline_ns'] - sampled < 18_000_000_000:
        raise RuntimeError('the writer hold window cannot cover the external cancellation')
    payload = {'failure': attempt, 'invocation': started['uuid'], 'server_pid': server,
               'server_start': stat(Path('/proc') / str(server))[1], 'output_base': str(OUTPUT_BASE),
               'writer': identity, 'writer_process': witnessed[0], 'heartbeats': recent,
               'strategy': result['executionInfo']['strategy'], 'test_status': result['status'],
               'bep_started': started_event, 'bep_failure': failure_event,
               'sample_ns': sampled,
               'original_exit': None, 'log_sha256': hashlib.sha256(data).hexdigest(),
               'log_base64': base64.b64encode(data).decode('ascii')}
    print(json.dumps(payload, sort_keys=True))
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('role', choices=('writer', 'failure', 'snapshot'))
    parser.add_argument('--mode', choices=('normal', 'workload', 'external'), default='normal')
    args = parser.parse_args()
    if args.role == 'snapshot':
        return snapshot()
    ROOT.mkdir(mode=0o700, exist_ok=True)
    return failure() if args.role == 'failure' else writer(args.mode)


if __name__ == '__main__':
    raise SystemExit(main())
