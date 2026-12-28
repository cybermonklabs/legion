#!/usr/bin/env python3
import argparse
from collections import Counter, defaultdict
from datetime import datetime, timezone
import json
from pathlib import Path
import shlex
import sys

TARGETS = {
    3: ('TestAPageUpdateOutsideTheSchemaHasNoEffectOnEitherProcess', 22, 22, 16, 'page-group'),
    5: ('TestAProcessWhoseKeySetALivePeerDoesNotShareRefusesToStart', 5, 3, 2, 'key-set-refusal'),
    6: ('TestTwoProcessesNeverAdmitAStaleSchemaWrite', 3, 3, 1, 'stale-schema-write'),
    8: ('TestAStagedKeyRotationAcrossThreeAppliesKeepsPeopleSignedIn', 8, 8, 6, 'staged-key-rotation'),
    9: ('TestTwoProcessesAnnounceTheirBuildOnce', 5, 5, 3, 'fleet-announcement'),
}
NANO = 10**9
EPOCH = datetime(1970, 1, 1, tzinfo=timezone.utc)


def records(lines):
    for line in lines:
        if 'mp_phase kind=' not in line:
            continue
        fields = shlex.split(line.split('mp_phase kind=', 1)[1])
        yield dict([('kind', fields[0])] + [tuple(text.split('=', 1)) for text in fields[1:] if '=' in text])


def interval(row):
    return int(row['start_ns']), int(row['end_ns'])


def unions(spans):
    frontier = total = 0
    for start, end in sorted(spans):
        if not 0 < start <= end:
            raise ValueError(f'invalid measured interval {(start, end)}')
        total += max(0, end - max(start, frontier))
        frontier = max(end, frontier)
    return total / NANO


def timestamp_ns(value):
    delta = datetime.fromisoformat(value) - EPOCH
    return (delta.days * 86400 + delta.seconds) * NANO + delta.microseconds * 1000


def read_arm(root):
    base = root / 'testlogs/packages/envoy/cmd/dispatch/dispatch_multiprocess_test'
    for shard, (case, starts, ready_count, terms, stage) in TARGETS.items():
        path = base / f'shard_{shard}_of_16'
        clocks = [json.loads(line) for p in (path / 'test.outputs/casecap').glob('go-*.jsonl')
                  for line in p.read_text().splitlines()]
        entries = [row for row in clocks if row.get('case') == case]
        if len(entries) != 1 or not clocks[-1].get('complete'):
            raise ValueError(f'{path}: incomplete case clock')
        [clock] = entries
        rows = [row for row in records((path / 'test.log').read_text().splitlines())
                if row.get('case', '').partition('/')[0] == case]
        by_kind = defaultdict(list)
        for row in rows:
            by_kind[row['kind']].append(row)
        actual = tuple(len(by_kind[kind]) for kind in ('spawn', 'ready', 'exit'))
        receipt_terms = [row for row in by_kind['signal'] if row['signal'] in ('term','refused-boot-term')]
        if actual != (starts, ready_count, starts) or len(receipt_terms) != terms:
            raise ValueError(f'{path}: incomplete lifecycle: spawn/ready/exit {actual}, orderly signals {len(receipt_terms)}')
        body = [interval(row) for row in by_kind['body'] if row['phase'] == stage]
        clones = [interval(row) for row in by_kind['clone']]
        if not body or not clones:
            raise ValueError(f'{path}: absent body span or database clone')
        by_pid = defaultdict(lambda: defaultdict(list))
        for row in rows:
            if 'pid' in row:
                by_pid[int(row['pid'])][row['kind']].append(row)
        boots, readiness, stops, cleanup = [], [], [], []
        stage_costs = defaultdict(list)
        launch_setup = []
        print(f'\nShard {shard}: {case}')
        print(f'wall={clock["seconds"]:.3f}s slot-wait={clock.get("wait",0):.3f}s own={clock["seconds"]-clock.get("wait",0):.3f}s')
        for pid, phases in sorted(by_pid.items()):
            [spawn], [exit_row] = phases['spawn'], phases['exit']
            child_names = Counter(row.get('stage') for row in phases['child_log'] if 'stage' in row)
            if not child_names:
                raise ValueError(f'{path}: no phase lines from child {pid}')
            born, exited = int(spawn['start_ns']), int(exit_row['end_ns'])
            setup = int(spawn['setup_ns'])
            launch_setup.append((born-setup,born))
            listens = [timestamp_ns(row['time']) for row in phases['child_log'] if 'since_start_ms' in row]
            refusals = [timestamp_ns(row['time']) for row in phases['child_log']
                        if 'refuses this one' in row.get('msg','')]
            if listens:
                boot_end = min(listens)
                label = 'listen'
            elif refusals:
                boot_end = min(refusals)
                label = 'refuse'
            else:
                raise ValueError(f'{path}: no listening or refusal line from child {pid}')
            boots.append((born, max(born,boot_end)))
            for row in phases['ready']:
                readiness.append((max(born, boot_end),int(row['end_ns'])))
            print(f'  pid={pid:<7} {label:6s} {(boot_end-born)/NANO:6.3f}s setup={setup/NANO:.3f}s child CPU lifetime={(int(exit_row["user_ms"])+int(exit_row["sys_ms"]))/1000:.3f}s')
            if phases['signal']:
                signal = min(phases['signal'], key=lambda row: int(row['at_ns']))
                signalled = int(signal['at_ns'])
                if signalled <= exited:
                    (cleanup if signal['signal']=='cleanup-kill' else stops).append((signalled,exited))
                    print(f'    {signal["signal"]}: {(exited-signalled)/NANO:.3f}s')
            for row in phases['child_log']:
                if 'stage' in row and 'duration_ns' in row:
                    stage_costs[row['stage']].append(int(row['duration_ns']) / NANO)
                if 'took_ms' in row and 'OpenAPI document' in row.get('msg',''):
                    stage_costs['openapi-render'].append(int(row['took_ms'])/1000)
        if len(by_pid) != starts:
            raise ValueError(f'{path}: duplicate or missing process IDs')
        print(f'phase wall unions (overlap; do not add): clone={unions(clones):.3f}s child setup={unions(launch_setup):.3f}s boot={unions(boots):.3f}s listen-to-health-observed={unions(readiness):.3f}s stop={unions(stops):.3f}s cleanup-kill={unions(cleanup):.3f}s scenario={unions(body):.3f}s')
        for name, values in sorted(stage_costs.items(), key=lambda item: max(item[1]), reverse=True):
            print(f'  child stage {name:29s} n={len(values)} max {max(values):.3f}s sum {sum(values):.3f}s')


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('root', type=Path)
    try:
        read_arm(parser.parse_args().root)
    except (OSError, ValueError, KeyError, TypeError) as exc:
        print(f'UNKNOWN: {exc}', file=sys.stderr)
        sys.exit(2)
