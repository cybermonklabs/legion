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
    directory = here.parent / 'probe-cleanup' if name == 'rm' else here
    subprocess.run(['git', 'apply', *(['--reverse'] if reverse else []), str(directory / f'{name}.patch')], check=True)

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

def test(name, targets, planted=None, *, allow_timeout=False):
    bep = out / f'{name}.bep'
    argv = ['bazel', f'--output_base={root / "dispatch-io-split-bazel"}', 'test', '--config=ci', '--local_test_jobs=1',
            '--nocache_test_results', f'--build_event_json_file={bep}', *[package+t for t in targets]]
    code = run(name, argv)
    events = [json.loads(line) for line in bep.read_text().splitlines()]
    assert events[-1].get('lastMessage'), name
    attempts = [e for e in events if 'testResult' in e]
    assert len(attempts) == len(targets), (name, len(attempts), targets)
    timed_out = any(row['testResult']['status'] == 'TIMEOUT' for row in attempts)
    assert code == (3 if planted is not None or timed_out else 0), (name, code)
    assert not timed_out or allow_timeout, name
    census = Counter()
    seen = set()
    for entry in attempts:
        ident = entry['id']['testResult']
        target = ident['label'].split(':', 1)[1]
        assert target in targets and target not in seen and ident['attempt'] == 1
        seen.add(target)
        result = entry['testResult']
        assert not result.get('cachedLocally') and not result['executionInfo'].get('cachedRemotely')
        if result['status'] == 'TIMEOUT' and allow_timeout:
            print(json.dumps({'run': name, 'target': target, 'status': 'TIMEOUT',
                              'millis': result['testAttemptDurationMillis'], 'cases': None,
                              'assertions': None, 'strategy': result['executionInfo']['strategy']}), flush=True)
            continue
        expected = 'FAILED' if target == planted else 'PASSED'
        assert result['status'] == expected, (name, target, result['status'], expected)
        uri, = [e['uri'] for e in result['testActionOutput'] if e['name'] == 'test.xml']
        data = Path(unquote(urlparse(uri).path)).read_bytes()
        (out / f'{name}-{target}.xml').write_bytes(data)
        xml = ET.fromstring(data)
        cases = list(xml.iter('testcase'))
        expected_count, expected_assertions = (212, 1283) if name.endswith('unsplit') else counts[target]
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
    return None if timed_out else census

def retime(mode):
    targets = list(counts)
    reference = None
    if mode == '--retime-cleanup':
        patch('split')
    for i in range(1, 4):
        if mode == '--retime-split':
            base = test(f'{i}-unsplit', ['bun_test_dispatch_io'], allow_timeout=True)
            change = 'split'
        else:
            base = test(f'{i}-stock', targets, allow_timeout=True)
            change = 'rm'
        patch(change)
        try:
            candidate = test(f'{i}-{change}', targets, allow_timeout=True)
        finally:
            patch(change, reverse=True)
        for result in (base, candidate):
            if result is None:
                continue
            if reference is None:
                reference = result
            assert result == reference, (i, list((reference-result).items()), list((result-reference).items()))
    assert reference is not None, 'no completed arm supplied a case multiset'
    print('all completed arms preserved the same complete case and assertion multiset; compare timeouts separately', flush=True)

sha = subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip()
print(sha, flush=True)
if sys.argv[1:] in (['--retime-split'], ['--retime-cleanup']):
    assert sha == os.environ['LEGION_BASE_SHA'] and sha != '84ba49bc38514c1f5cbf4c41c2215da8c777749c'
    subprocess.run(['git', 'merge-base', '--is-ancestor', os.environ['SEAWEEDFS_MERGE_SHA'], sha], check=True)
    retime(sys.argv[1])
    sys.exit(0)
assert sha == '84ba49bc38514c1f5cbf4c41c2215da8c777749c'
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

def inventory_control(nested):
    command = ['bash', 'bazel/test-inventory.sh']
    moved = nested / 'dispatch-config-cli.test.ts'
    original = nested.parent / moved.name
    marker = nested / 'BUILD.bazel'
    original_bytes = original.read_bytes()
    holder_probe = here / 'holders.py'
    patch('plant-inventory')
    try:
        assert run('two-holders-removed', [sys.executable, str(holder_probe), str(original)]) == 0
        prior = json.loads((out / 'two-holders-removed.log').read_text().splitlines()[-1])
        print('holders after the two-declaration plant:', prior, flush=True)
        nested.mkdir()
        try:
            marker.write_text('# Scratch package for the test inventory control.\n')
            subprocess.run(['git', 'mv', '--', str(original), str(moved)], check=True)
            try:
                assert not original.exists() and moved.read_bytes() == original_bytes
                graph = root / 'inventory-plant.rules.jsonl'
                assert run('nested-holders', [sys.executable, str(holder_probe), str(moved), str(graph)]) == 0
                actual = json.loads((out / 'nested-holders.log').read_text().splitlines()[-1])
                print('holders inside the scratch package:', actual, flush=True)
                assert not any(row['counts_for_inventory'] for row in actual['direct_claims']), actual
                planted_code = run('inventory-plant', [*command, '--rules', str(graph)])
            finally:
                subprocess.run(['git', 'mv', '--', str(moved), str(original)], check=True)
        finally:
            marker.unlink()
    finally:
        patch('plant-inventory', reverse=True)
    planted_log = (out / 'inventory-plant.log').read_text()
    message = f'{moved} is in no Bazel test target'
    diagnostics = [line for line in planted_log.splitlines() if message in line]
    planted = {'exit': planted_code, 'diagnostics': diagnostics}
    (out / 'inventory-plant.json').write_text(json.dumps(planted) + '\n')
    print('inventory plant:', planted, flush=True)
    assert planted_code != 0 and len(diagnostics) == 1, planted

    assert original.read_bytes() == original_bytes and not any(nested.iterdir())
    subprocess.run(['git', 'diff', '--cached', '--exit-code'], check=True)
    clean_code = run('inventory', command)
    clean_summary = 'every test file git tracks is in a Bazel test target (12632 files; 10 excluded with a reason)'
    clean_log = (out / 'inventory.log').read_text()
    clean = {'exit': clean_code, 'coverage': clean_summary in clean_log}
    (out / 'inventory.json').write_text(json.dumps(clean) + '\n')
    print('clean inventory:', clean, flush=True)
    assert clean_code == 0 and clean['coverage'], clean
    assert run('inventory-expunge', ['bazel', 'clean', '--expunge']) == 0


nested = Path('packages/envoy-client/src/__tests__/inventory-control')
assert not nested.exists()
try:
    inventory_control(nested)
finally:
    if nested.exists():
        nested.rmdir()
    patch('split', reverse=True)
    status = subprocess.check_output(['git', 'status', '--porcelain'], text=True)
    (out / 'restored-status.txt').write_text(status)
    print('git status --porcelain after restoring all scratch changes:', repr(status), flush=True)
    assert status == '', status
