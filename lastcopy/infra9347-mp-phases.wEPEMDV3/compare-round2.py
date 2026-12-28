#!/usr/bin/env python3
import hashlib
import importlib.machinery
import pathlib
import subprocess
import sys

reader = importlib.machinery.SourceFileLoader('dispatch_clock', '/work/.tmp/infra9347-multiprocess.M0R8lsJi/check-timings.py').load_module()

EDGE = pathlib.Path('/work/infra9347/phase3/arm-runs/multiprocess-cut')
MAIN = '1ea46dc51e839b846ed66dab3f4fd26d7ca43bd0'
HEAD = '25042bf059d48d1e3a59ed51d8f54b9019a4e9ce'
MAIN_TREE = '66042df68e212c1b6ee42b7cc05dff5c3226ac22'
HEAD_TREE = 'c58ebd29c6bcfc9aff4e09bc82e307992b367014'
PATCH = '1993533f6fa19e1646a7f4014152e64e81e572025313401bc671f3553fdb9f3c'
ARMS = [(MAIN, MAIN_TREE, 'main-1ea46dc5', 'dispatch-mp-main-1ea46dc5')]
ARMS += [(HEAD, HEAD_TREE, f'head-25042bf0-{n}', f'dispatch-mp-25042bf0-{n}') for n in range(1, 4)]
SCHEMA_STAGES = {reader.CASES[4] + '/' + stage for stage in ('notify_held', 'listener_reconnect', 'process_restart')}


def run():
    results, cases, run_ids = [], None, set()
    for commit, tree, folder, content in ARMS:
        arm = EDGE / folder
        receipt = arm / content
        checked = subprocess.run(['sha256sum', '-c', 'SHA256SUMS'], cwd=arm, capture_output=True, text=True)
        if checked.returncode or not checked.stdout:
            print(checked.stdout, checked.stderr, file=sys.stderr)
            raise ValueError(f'{arm}: corrupt or absent archive proof')
        fields = dict(line.split('=', 1) for line in (receipt / 'identity.log').read_text().splitlines() if '=' in line)
        expected = {'commit': commit, 'tree': tree, 'arch': 'x86_64', 'cpu.max': '700000 100000', 'memory.max': '17179869184', 'ci-tools row': 'bazel'}
        if any(fields.get(key) != value for key, value in expected.items()):
            raise ValueError(f'{arm}: source tree or worker limits differ: {fields}')
        if hashlib.sha256((receipt / 'clock.patch').read_bytes()).hexdigest() != PATCH:
            raise ValueError(f'{arm}: clock overlay differs')
        command = (receipt / 'command.txt').read_text().strip().split()
        if command != ['bazel', 'test', '--config=ci', '--nocache_test_results', f'--build_event_json_file=/work/tmp/{content}/bep.json', reader.LABEL]:
            raise ValueError(f'{arm}: unexpected command {command}')
        run_id = (arm / 'run-id').read_text().strip()
        if not run_id or run_id in run_ids:
            raise ValueError(f'{arm}: missing or duplicate run identity')
        run_ids.add(run_id)
        clock, scenarios, count = reader.read_arm(receipt)
        if len(clock) != 71 or count != (147 if commit == MAIN else 150):
            raise ValueError(f'{arm}: unexpected case population {len(clock)} top-level and {count} XML')
        if commit == HEAD:
            if cases is None or scenarios - cases != SCHEMA_STAGES:
                raise ValueError(f'{arm}: missing schema steps or unexpected additions {sorted(scenarios - (cases or set()))}')
            scenarios -= SCHEMA_STAGES
        if cases is not None and cases != scenarios:
            raise ValueError(f'{arm}: missing {sorted(cases - scenarios)}, extra {sorted(scenarios - cases)}')
        cases = scenarios
        results.append(clock)
        print(f'{folder}: {run_id}; {len(clock)} clock rows; {count} XML cases; {len(scenarios)} logical cases; 16 uncached passing shards', file=sys.stderr)
    if len(sys.argv) == 2 and sys.argv[1] == '--all-tsv':
        print('arm\tcase\twall_s\tslot_wait_s\town_s')
        for (_, _, folder, _), clock in zip(ARMS, results, strict=True):
            for name, (wall, wait, own) in sorted(clock.items()):
                print(f'{folder}\t{name}\t{wall:.9f}\t{wait:.9f}\t{own:.9f}')
        return 0
    print('| Case | Main own s | Head 1 own s | Head 2 own s | Head 3 own s |')
    print('| --- | ---: | ---: | ---: | ---: |')
    failed = False
    for name in reader.CASES:
        row = [clock[name][2] for clock in results]
        print(f'| `{name}` | ' + ' | '.join(f'{value:.6f}' for value in row) + ' |')
        if any(value >= 30 for value in row[1:]):
            failed = True
            print(f'FAIL: {name} reached at least 30 own seconds on candidate: {row[1:]}', file=sys.stderr)
    return int(failed)


try:
    sys.exit(run())
except (OSError, ValueError, KeyError, TypeError, reader.ET.ParseError) as error:
    print(f'UNKNOWN: {error}', file=sys.stderr)
    sys.exit(2)
