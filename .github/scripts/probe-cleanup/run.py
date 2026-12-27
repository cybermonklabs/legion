"""Compare cleanup on one hosted runner without publishing test results to a cache."""
import json
import os
from pathlib import Path
import subprocess
from threading import Event, Thread
import time
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET


here = Path(__file__).parent
runner_temp = Path(os.environ['RUNNER_TEMP'])
out = runner_temp / 'cleanup-comparison'
out.mkdir()
label = '//packages/envoy-client:bun_test_dispatch_io'
base = ['bazel', f'--output_base={runner_temp / "cleanup-bazel"}', 'test', '--config=ci', '--local_test_jobs=1', '--nocache_test_results']


def apply(name, reverse=False):
    subprocess.run(['git', 'apply', *(['--reverse'] if reverse else []), str(here / f'{name}.patch')], check=True)


def run(name):
    bep = out / f'{name}.bep'
    stopped = Event()

    def sample():
        with (out / f'{name}.load.jsonl').open('w') as log:
            while True:
                print(json.dumps({'time': time.time(), 'loadavg': Path('/proc/loadavg').read_text().strip(),
                                  'processes': subprocess.check_output(['ps', '-eo', 'pid,ppid,comm,state,pcpu,time'], text=True)}), file=log, flush=True)
                if stopped.wait(2):
                    break
            print(json.dumps({'time': time.time(), 'loadavg': Path('/proc/loadavg').read_text().strip()}), file=log)

    thread = Thread(target=sample)
    thread.start()
    try:
        with (out / f'{name}.log').open('wb') as log:
            code = subprocess.run([*base, f'--build_event_json_file={bep}', label], stdout=log, stderr=subprocess.STDOUT, timeout=270).returncode
    finally:
        stopped.set()
        thread.join()
    event, = [e['testResult'] for e in map(json.loads, bep.read_text().splitlines()) if e.get('id', {}).get('testResult', {}).get('label') == label]
    status = event['status']
    print(json.dumps({'arm': name, 'code': code, 'start': event['testAttemptStart'],
                      'ms': event['testAttemptDurationMillis'], 'status': status,
                      'strategy': event['executionInfo']['strategy']}), flush=True)
    assert not event.get('cachedLocally') and not event['executionInfo'].get('cachedRemotely')
    if status != 'PASSED':
        return None
    assert code == 0
    xml_uri, = [entry['uri'] for entry in event['testActionOutput'] if entry['name'] == 'test.xml']
    xml = Path(unquote(urlparse(xml_uri).path)).read_bytes()
    (out / f'{name}.xml').write_bytes(xml)
    root = ET.fromstring(xml)
    assert root.get('tests') == '161' and root.get('assertions') == '1023'
    assert all(root.find(f'.//{k}') is None for k in ('failure', 'error', 'skipped'))
    return sorted(tuple(r.get(key) for key in ('file', 'classname', 'name', 'assertions')) for r in root.iter('testcase'))


print(subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip(), os.uname(), flush=True)
apply('split')
apply('fast')
population = None
failed = []
worker = Path("packages/test-fixtures/src/remove-trees-client.ts")
arms = ['stock', 'rm', 'persistent']
for i in range(3):
    for arm in arms[i:] + arms[:i]:
        if arm != 'stock':
            apply(arm)
            if arm == 'persistent':
                assert worker.is_file(), 'persistent arm omits the removal worker source'
        try:
            result = run(f'{i+1}-{arm}')
            if result is None:
                failed.append(f'{i+1}-{arm}')
            else:
                if population is None:
                    population = result
                assert population == result, f'{arm}: changed case or assertion population'
        finally:
            if arm != 'stock':
                apply(arm, reverse=True)
assert population is not None, 'no arm reported an intact population'
assert not failed, f'no passing population for these arms: {failed}'
