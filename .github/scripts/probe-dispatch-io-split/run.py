from collections import Counter
import json
import os
from pathlib import Path
import sys
import subprocess
from threading import Event, Thread
import time
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET

here = Path(__file__).parent
root = Path(os.environ['RUNNER_TEMP'])
out = root / 'dispatch-io-split-evidence'
out.mkdir()
package = '//packages/envoy-client:'
counts = {'bun_test_dispatch_config_cli': (28, 139), 'bun_test_dispatch_config_shapes': (23, 121), 'bun_test_dispatch_io': (161, 1023)}

def patch(name, reverse=False):
    subprocess.run(['git', 'apply', *(['--reverse'] if reverse else []), str(here / f'{name}.patch')], check=True)

def run(name, argv):
    stopped = Event()

    def sample():
        with (out / f'{name}.load.jsonl').open('w') as writer:
            while True:
                print(json.dumps({'t': time.time(), 'load': Path('/proc/loadavg').read_text().strip(),
                                  'processes': subprocess.check_output(['ps', '-eo', 'pid,ppid,comm,state,pcpu,time'], text=True)}), file=writer, flush=True)
                if stopped.wait(2):
                    break
            print(json.dumps({'t': time.time(), 'load': Path('/proc/loadavg').read_text().strip()}), file=writer)

    monitor = Thread(target=sample)
    monitor.start()
    try:
        print(name, argv, flush=True)
        with (out / f'{name}.log').open('wb') as output:
            return subprocess.run(argv, check=False, stdout=output, stderr=subprocess.STDOUT, timeout=480).returncode
    finally:
        stopped.set()
        monitor.join()

def test(name, targets, planted=None):
    bep = out / f'{name}.bep'
    argv = ['bazel', f'--output_base={root / "dispatch-io-split-bazel"}', 'test', '--config=ci', '--local_test_jobs=1',
            '--nocache_test_results', f'--build_event_json_file={bep}', *[package+t for t in targets]]
    code = run(name, argv)
    events = [json.loads(line) for line in bep.read_text().splitlines()]
    assert events[-1].get('lastMessage'), name
    attempts = [e for e in events if 'testResult' in e]
    assert len(attempts) == len(targets), (name, len(attempts), targets)
    assert code == (0 if planted is None else 3), (name, code)
    census = Counter()
    seen = set()
    for entry in attempts:
        ident = entry['id']['testResult']
        target = ident['label'].split(':', 1)[1]
        assert target in targets and target not in seen and ident['attempt'] == 1
        seen.add(target)
        result = entry['testResult']
        assert not result.get('cachedLocally') and not result['executionInfo'].get('cachedRemotely')
        expected = 'FAILED' if target == planted else 'PASSED'
        assert result['status'] == expected, (name, target, result['status'], expected)
        uri, = [e['uri'] for e in result['testActionOutput'] if e['name'] == 'test.xml']
        data = Path(unquote(urlparse(uri).path)).read_bytes()
        (out / f'{name}-{target}.xml').write_bytes(data)
        xml = ET.fromstring(data)
        cases = list(xml.iter('testcase'))
        expected_count, expected_assertions = (212, 1283) if name == 'unsplit' else counts[target]
        assert len(cases) == expected_count and not list(xml.iter('skipped')) and not list(xml.iter('error'))
        errors = list(xml.iter('failure'))
        if target == planted:
            assert len(errors) == 1 and 'Expected: 99' in errors[0].get('message', '')
        else:
            assert not errors and int(xml.get('assertions')) == expected_assertions
            census.update(tuple(c.get(k) for k in ('file', 'classname', 'name', 'assertions')) for c in cases)
        print(json.dumps({'run': name, 'target': target, 'status': result['status'],
                          'millis': result['testAttemptDurationMillis'], 'cases': len(cases),
                          'assertions': int(xml.get('assertions')), 'strategy': result['executionInfo']['strategy']}), flush=True)
    return census

sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
assert sha == '84ba49bc38514c1f5cbf4c41c2215da8c777749c'
print(sha, flush=True)
inventory_only = sys.argv[1:] == ['--inventory-only']
assert inventory_only or len(sys.argv) == 1, sys.argv
if not inventory_only:
    before = test('unsplit', ['bun_test_dispatch_io'])
patch('split')
if not inventory_only:
    after = test('split', list(counts))
    assert before == after, (list((before-after).items()), list((after-before).items()))
    (out / 'case-census.json').write_text(json.dumps([(*key, n) for key, n in sorted(after.items())], indent=2) + '\n')
    for target in counts:
        name = f'plant-{target}'
        patch(name)
        try:
            test(name, list(counts), planted=target)
        finally:
            patch(name, reverse=True)

command = ['bash', 'bazel/test-inventory.sh']
patch('plant-inventory')
try:
    planted_code = run('inventory-plant', command)
finally:
    patch('plant-inventory', reverse=True)
planted_log = (out / 'inventory-plant.log').read_text()
message = 'packages/envoy-client/src/__tests__/dispatch-config-cli.test.ts is in no Bazel test target'
diagnostics = [line for line in planted_log.splitlines() if message in line]
planted = {'exit': planted_code, 'diagnostics': diagnostics}
(out / 'inventory-plant.json').write_text(json.dumps(planted) + '\n')
print('inventory plant:', planted, flush=True)
assert planted_code != 0 and len(diagnostics) == 1, planted

clean_code = run('inventory', command)
clean_summary = 'every test file git tracks is in a Bazel test target (12632 files; 10 excluded with a reason)'
clean_log = (out / 'inventory.log').read_text()
clean = {'exit': clean_code, 'coverage': clean_summary in clean_log}
(out / 'inventory.json').write_text(json.dumps(clean) + '\n')
print('clean inventory:', clean, flush=True)
assert clean_code == 0 and clean['coverage'], clean
