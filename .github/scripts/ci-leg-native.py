#!/usr/bin/env python3
"""Own the local ordinary invocation's producer and native verdict follower."""

import json
import os
from pathlib import Path
import signal
import subprocess
import sys

reader, requested, directory, *argv = sys.argv[1:]
directory = Path(directory)
producer = follower = None
interrupted = failed = cleanup_failed = False
status = 3


class Stopped(Exception):
    pass


def stop(_number, _frame):
    global interrupted
    interrupted = True
    raise Stopped()


def terminate(process):
    global cleanup_failed
    if process is None:
        return
    try:
        try:
            os.killpg(process.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
        try:
            process.wait(timeout=1)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            process.wait(timeout=1)
    except (OSError, subprocess.TimeoutExpired) as error:
        cleanup_failed = True
        print(f'ci-leg: INCOMPLETE: owned process cleanup failed: {error}', file=sys.stderr)


for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(signum, stop)

try:
    directory.mkdir(parents=True, exist_ok=True)
    bep = directory / 'bep.json'
    marker = directory / 'native-failures'
    verdict = directory / 'verdict.json'
    marker.unlink(missing_ok=True)
    bep.write_bytes(b'')
    (directory / 'argv.json').write_text(json.dumps(argv) + '\n')
    with verdict.open('wb') as output:
        follower = subprocess.Popen([reader, 'verdict', '--follow', '--failure-marker', str(marker),
                                     '--command', 'test', '--requested', requested, str(bep)],
                                    stdin=subprocess.PIPE, stdout=output, start_new_session=True)
        try:
            producer = subprocess.Popen(argv, stdin=subprocess.DEVNULL, start_new_session=True)
            native_status = producer.wait()
            (directory / 'status').write_text(str(native_status) + '\n')
        finally:
            for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
                signal.signal(signum, signal.SIG_IGN)
            terminate(producer)
            follower.stdin.close()
            try:
                follow_status = follower.wait(timeout=2)
            except subprocess.TimeoutExpired:
                terminate(follower)
                follow_status = follower.returncode
        if follow_status == 3:
            failed = True
            print('ci-leg: FAIL: native failure could not be recorded by the follower', file=sys.stderr)
            (directory / 'unrecorded-failure').touch()
        if marker.is_file() and marker.stat().st_size:
            failed = True
        if follow_status != 0:
            raise ValueError(f'native follower exited {follow_status}')
        report = json.loads(verdict.read_text())
        wanted = Path(requested).read_text().splitlines()
        targets = report['targets']
        failed = failed or report['outcome'] == 'FAIL' or any(target['outcome'] == 'FAIL' for target in targets)
        if sorted(target['label'] for target in targets) != sorted(wanted):
            raise ValueError('the native verdict does not account for the validated part')
        for target in targets:
            print(f"ci-leg: {target['label']}: {target['outcome']}; complete={target['complete']}; reasons={target['reasons']}",
                  file=sys.stderr)
        complete = (report['outcome'] == 'PASS' and report['complete'] is True and
                    all(target['outcome'] == 'PASS' and target['complete'] is True for target in targets))
        status = 0 if complete and native_status == 0 else 3
except Stopped:
    print('ci-leg: INCOMPLETE: ordinary invocation interrupted', file=sys.stderr)
except Exception as error:
    print(f'ci-leg: INCOMPLETE: {error}', file=sys.stderr)
finally:
    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(signum, signal.SIG_IGN)
    terminate(producer)
    if follower is not None:
        if not follower.stdin.closed:
            follower.stdin.close()
        try:
            follow_status = follower.wait(timeout=2)
        except subprocess.TimeoutExpired:
            terminate(follower)
            follow_status = follower.returncode
        failed = failed or follow_status == 3
    try:
        marker = directory / 'native-failures'
        failed = failed or marker.is_file() and marker.stat().st_size > 0
        verdict = directory / 'verdict.json'
        if verdict.is_file() and verdict.stat().st_size:
            report = json.loads(verdict.read_text())
            failed = failed or report.get('outcome') == 'FAIL'
    except (OSError, ValueError):
        pass
sys.exit(1 if failed else 3 if interrupted or cleanup_failed else status)
