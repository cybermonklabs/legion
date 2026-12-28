import json
import sys
from collections import Counter
from pathlib import Path

ROOT = Path('/work/.tmp/cap-stack.X6LKC1GY')
RUNS = Path('/work/infra9347/phase3/arm-runs/cap-stack-slot-wait-union')
LABEL = '//packages/envoy/cmd/dispatch:dispatch_multiprocess_test'


def read(name):
    rows = [json.loads(line) for line in (ROOT / f'replay-{name}.jsonl').read_text().splitlines()]
    keys = {(row['path'], row['original']['case']): row for row in rows}
    if len(rows) != 213 or len(keys) != 213 or len({p for p, _ in keys}) != 48:
        raise SystemExit(f'UNKNOWN: {name} has {len(rows)} rows, {len(keys)} distinct cases')
    if set(Counter(p.split('/')[0] for p, _ in keys).values()) != {71}:
        raise SystemExit(f'UNKNOWN: {name} has a trial with a count other than 71')
    return keys


def compare(base, variant):
    if base.keys() != variant.keys():
        raise SystemExit('UNKNOWN: case sets differ')
    changes = []
    for key, a in base.items():
        b = variant[key]
        if any(a[field] != b[field] for field in ('original', 'frames', 'wait_frames')):
            raise SystemExit(f'UNKNOWN: replay used different input: {key}')
        if a['blocked_frames'] != b['blocked_frames']:
            changes.append(key)
    return changes


def shard_seconds(trial, shard):
    path = RUNS / trial / f'cap-stack-{trial}-evidence' / 'bep.json'
    matches = []
    for line in path.read_text().splitlines():
        event = json.loads(line)
        key = event.get('id', {}).get('testResult', {})
        if key.get('label') == LABEL and key.get('shard') == shard:
            matches.append(int(event['testResult']['testAttemptDurationMillis']) / 1000)
    if len(matches) != 1 or matches[0] <= 0:
        raise SystemExit(f'UNKNOWN: {trial} shard {shard} duration: {matches}')
    return matches[0]


union, control = read('union'), read('control')
old_wait = [key for key, row in union.items() if row['original'].get('wait', 0) > 0]
if len(old_wait) != 43 or any(not union[key]['blocked_frames'] for key in old_wait):
    raise SystemExit(f'UNKNOWN: reproduced {len(old_wait)} positive recorded waits, expected 43')
control_changes = compare(union, control)
if not control_changes:
    raise SystemExit('UNKNOWN: replay did not detect disabling parent-edge credit')
print(f'Control: disabling parent edges changes the selected wait intervals in {len(control_changes)} of 213 cases')
if sys.argv[1:] == ['control']:
    sys.exit()

narrow = read('narrow')
changes = compare(union, narrow)
print(f'Observed: 213 cases in 48 shards; {len(old_wait)} positive recorded waits; {len(changes)} cases with changed wait-eligibility intervals')
if not changes:
    print('Exact on these traces: 0 changed charges and 0 new crossings of 60 s. The interval geometry is unchanged; only eligibility was varied.')
    sys.exit()
print(f'Exact: {213 - len(changes)} case charges unchanged. Actual charged seconds for the other {len(changes)} cases are UNKNOWN: the logs retain event order, not arrival timestamps.')
at_risk = 0
for key in changes:
    path, case = key
    row = union[key]['original']
    trial = path.split('/')[0]
    shard = int(Path(path).parent.name.split('_')[1])
    limit = shard_seconds(trial, shard)
    if row['seconds'] - row.get('wait', 0) <= 60 < limit:
        at_risk += 1
    print(f'{trial} shard {shard} {case}: old charge {row["seconds"] - row.get("wait", 0):.6f}s, shard upper limit {limit:.3f}s')
if not at_risk:
    print('0 cases can cross 60 s only under the narrowed rule: every changed case originally at or below 60 s ran in a shard that finished within 60 s.')
else:
    print(f'UNKNOWN: {at_risk} changed cases have an original charge at or below 60 s and a shard upper limit above 60 s.')
