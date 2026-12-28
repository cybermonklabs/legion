#!/usr/bin/env python3
import argparse
import collections
import hashlib
import json
from pathlib import Path
import re
import shlex
import subprocess
import sys
import xml.etree.ElementTree as ET

NANO = 10**9
HEAD = '25042bf059d48d1e3a59ed51d8f54b9019a4e9ce'
TREE = '553729b8037ee14ef5337e8ed2e0be29f3d035d1'
PATCH = '1039b50c076a5f397de9d54e45b1d94e51a9cdeae698803c0d2a74984942362c'
TARGET = '//packages/envoy/cmd/dispatch:dispatch_multiprocess_test'
STALE = 'TestTwoProcessesNeverAdmitAStaleSchemaWrite'
NAMES = {
    STALE,
    'TestAProcessThatResumesBesideAPeerWhoseKeySetItDoesNotShareDoesNotServeBesideIt',
    'TestAPublisherKilledMidBatchAndRestartedPublishesTheIssuesCommentsInOrderWithin10Seconds',
    'TestAReaderSurvivesAnAwarenessFlood',
    'TestASecondReleaseReadsTheProjectWholeAndRecordsItsOwnCommit',
    'TestAWebhookRedeliveryWhoseProcessDiedAfterItsClaimIsRequestedAgain',
    'TestTwoConcurrentRowDeletionsApplyAsAtMain',
}
REF_XML = Path('/work/infra9347/phase3/arm-runs/multiprocess-cut/head-25042bf0-2/dispatch-mp-25042bf0-2/testlogs/packages/envoy/cmd/dispatch/dispatch_multiprocess_test/shard_6_of_16/test.xml')
PHASES = {
    'stale-schema-case', 'stale-schema-fixture', 'notify held', 'notify-listener-recovery',
    'listener reconnect', 'schema-installation-recovery', 'replacement-and-fleet-recovery', 'process restart',
}


def require(condition, reason):
    if not condition:
        raise ValueError(reason)


def json_lines(path):
    return [json.loads(line) for line in path.read_text().splitlines() if line.strip()]


def counter_delta(start, end):
    keys = ('usage_usec', 'nr_periods', 'nr_throttled', 'throttled_usec')
    delta = {key: end[key] - start[key] for key in keys}
    require(all(value >= 0 for value in delta.values()) and delta['usage_usec'] > 0,
            f'invalid or empty cgroup counter delta: {delta}')
    return delta


def proc_stats(path):
    return {key: int(value) for key,value in (line.split() for line in path.read_text().splitlines())}


def span(row):
    return int(row['start_ns']), int(row['end_ns'])


def union(intervals):
    frontier = total = 0
    for start, end in sorted(intervals):
        require(0 < start <= end, f'invalid phase interval: {start}, {end}')
        total += max(0, end - max(start, frontier))
        frontier = max(frontier, end)
    return total / NANO


def samples(log, stale_db, case, boots):
    need = {0: ('whole server', lambda row: True), 1: ('stale case database', lambda row: row['db']==stale_db)}
    waits = {key: collections.Counter() for key in need}
    during_boot = collections.Counter()
    count = 0
    for match in re.finditer(r'mp_phase kind=pg-sample at_ns=(\d+) rows=(\[.*\])$', log, re.M):
        measured, result = int(match[1]), json.loads(match[2])
        if not case[0] <= measured <= case[1]:
            continue
        count += 1
        for row in result:
            if row['backend'] != 'client backend' or row['state'] != 'active':
                continue
            key = (row['wait_type'], row['event']) if row['wait_type'] else ('active', 'no PostgreSQL wait')
            for i, (_, predicate) in need.items():
                if predicate(row):
                    waits[i][key] += row['n']
            if row['db'] == stale_db and any(a <= measured <= b for a,b in boots):
                during_boot[key] += row['n']
    summary = re.findall(r'mp_phase kind=pg-summary samples=(\d+) errors=(\d+)',log)
    require(len(summary)==1 and count > 5, f'missing PostgreSQL observations: samples in case={count}, summary={summary}')
    require(not re.search(r'mp_phase kind=pg-error',log), 'PostgreSQL observer connection failed')
    print(f'PostgreSQL {count} in-case snapshots, {summary[0][1]} sample errors, 200 ms nominal spacing')
    for i, (scope, _) in need.items():
        print(f'  {scope} active-backend sample counts: {dict(waits[i].most_common())}')
    print(f'  stale case database during child boots: {dict(during_boot.most_common())}')
    require(waits[0] and waits[1] and during_boot, 'PostgreSQL observer reached no active clients on a required surface')


def read_arm(root, mode):
    arm = root / mode
    checked = [entry['testResult'] | {'identity': entry['id']['testResult']}
               for entry in json_lines(arm/'bep.json')
               if entry.get('id',{}).get('testResult',{}).get('label','').lstrip('@') == TARGET]
    require(len(checked)==16 and {entry['identity']['shard'] for entry in checked}==set(range(1,17)),
            f'{mode}: incomplete or duplicate shards in Build Event Protocol')
    require(all(not r.get('cachedLocally') and not r.get('executionInfo',{}).get('cachedRemotely')
                and r['status']=='PASSED' and r['identity']['attempt']==r['identity']['run']==1 for r in checked),
            f'{mode}: failed, cached, or retried shard')
    require((arm/'bazel-test.exit').read_text().strip()=='0', f'{mode}: Bazel exited nonzero')
    shard = arm/'shard_6_of_16'
    reports = list((shard/'test.outputs/casecap').glob('go-*.jsonl'))
    require(len(reports)==1, f'{mode}: missing or multiple case reports')
    values = json_lines(reports[0])
    require(len(values)==len(NAMES)+1 and values[-1]=={'complete':True}, f'{mode}: incomplete clock')
    clock = {entry['case']: entry for entry in values[:-1]}
    require(clock.keys()==NAMES and all(v['status']=='pass' and 0 <= v.get('wait',0) <= v['seconds']
            for v in clock.values()), f'{mode}: wrong case population, failed case, or malformed clock')
    xml = ET.parse(shard/'test.xml').getroot()
    require(not list(xml.iter('failure')) and not list(xml.iter('error')) and not list(xml.iter('skipped')),
            f'{mode}: failed or skipped XML rows')
    names = [x.get('name') for x in xml.iter('testcase')]
    reference = {x.get('name') for x in ET.parse(REF_XML).getroot().iter('testcase')}
    require(len(names)==len(set(names))==len(reference)>len(NAMES) and
            set(names)==reference and {n for n in names if '/' not in n}==NAMES,
            f'{mode}: wrong XML case population')
    log = (shard/'test.log').read_text()
    phase = collections.defaultdict(list)
    for line in log.splitlines():
        if 'mp_phase kind=' not in line or 'kind=pg-' in line or 'kind=cpu' in line:
            continue
        fields = shlex.split(line.split('mp_phase kind=',1)[1])
        row = dict(tuple(value.split('=',1)) for value in fields[1:] if '=' in value)
        require(row.get('case'), f'{mode}: phase without a test name')
        if row['case'].partition('/')[0] in NAMES:
            phase[fields[0]].append(row)
    own = {name: row['seconds']-row.get('wait',0) for name,row in clock.items()}
    print(f'\n{mode}: 16 uncached passing shards; seven original shard-6 clocks')
    for name in sorted(own):
        print(f'  {name} wall {clock[name]["seconds"]:.3f}s, wait {clock[name].get("wait",0):.3f}s, own {own[name]:.3f}s')
    body = {row['phase']:span(row) for row in phase['body'] if row['case'].partition('/')[0]==STALE}
    require(body.keys()==PHASES, f'{mode}: missing or added stale body phases: {body.keys()}')
    measured_start, measured_end = body['stale-schema-case']
    shard_periods = {
        r['identity']['shard']: (
            int(r['testAttemptStartMillisEpoch']) * 10**6,
            (int(r['testAttemptStartMillisEpoch']) + int(r['testAttemptDurationMillis'])) * 10**6,
        )
        for r in checked
    }
    shard_start, shard_end = shard_periods.pop(6)
    require(shard_start <= measured_start < measured_end <= shard_end + 10**6,
            f'{mode}: stale interval does not belong to the shard-6 action clock')
    concurrent = [max(0, min(measured_end, end)-max(measured_start, start))
                  for start,end in shard_periods.values()]
    print(f'Other shard action overlap: {sum(concurrent)/NANO:.3f} shard-seconds, '
          f'{sum(concurrent)/(measured_end-measured_start):.2f} on average, '
          f'{sum(value>0 for value in concurrent)}/15 ran during the stale case')
    clone = [r for r in phase['clone'] if r['case']==STALE]
    require(len(clone)==1, f'{mode}: stale database clone was not identified')
    [clone] = clone
    by_pid = {r['pid']:r for r in phase['spawn'] if r['case']==STALE}
    ready = [r for r in phase['ready'] if r['case']==STALE]
    require(len(by_pid)==3 and len(ready)==3 and {r['pid'] for r in ready}==by_pid.keys(),
            f'{mode}: expected three matching starts and readiness records for stale scenario')
    initial = [r for r in phase['child_log'] if r.get('stage')=='prepare-startup' and r.get('arm')]
    require(initial and all(r['arm']==mode for r in initial), f'{mode}: actual child mode missing or mismatched')
    stale_settings = {r['pid']:int(r['gomaxprocs']) for r in initial if r['case']==STALE}
    require(stale_settings.keys()==by_pid.keys() and all(v>0 for v in stale_settings.values()), f'{mode}: child runtime settings missing')
    if mode=='2':
        require(all(int(r['gomaxprocs'])==2 for r in initial), f'{mode}: a measured child did not use two runtime processors')
    print(f'Effective child GOMAXPROCS, selected shard: {dict(collections.Counter(int(r["gomaxprocs"]) for r in initial))}')
    boots = [(int(by_pid[r['pid']]['start_ns']),int(r['end_ns'])) for r in ready]
    stages = collections.defaultdict(list)
    for row in phase['child_log']:
        if row['case']==STALE and 'stage' in row and 'duration_ns' in row:
            stages[row['stage']].append(int(row['duration_ns']) / NANO)
        if row['case']==STALE and 'OpenAPI document' in row.get('msg',''):
            stages['openapi-render'].append(int(row['took_ms']) / 1000)
    templates = re.findall(r"storetest: Open's template \S+ on \S+ made in ([\d.]+)(m?s)",log)
    require(len(templates)==1, f'{mode}: cold migrated template was not measured exactly once: {templates}')
    duration, unit = templates[0]
    template_s = float(duration)/(1000 if unit=='ms' else 1)
    print(f'Template {template_s:.3f}s; clone union {union([span(clone)]):.3f}s; child spawn→ready union {union(boots):.3f}s')
    for name,value in sorted(stages.items(),key=lambda x:sum(x[1]),reverse=True):
        if name in {'open-database','open-server-store','migrate-for-serving','prepare-server','openapi-render','stop-github-loops'}:
            print(f'  child {name}: {len(value)} records, {sum(value):.3f}s summed, {max(value):.3f}s max')
    for name, value in sorted(body.items()):
        print(f'  stale {name}: {union([value]):.3f}s wall')
    cpu = {}
    for match in re.finditer(r'mp_phase kind=cpu phase=(begin|end) at_ns=(\d+) ([^\n]+)$',log,re.M):
        cells = iter(match[3].split(','))
        cpu[match[1]] = {key:int(value) for key,value in zip(cells,cells,strict=True)}
    require(cpu.keys()=={'begin','end'}, f'{mode}: missing stale-case cgroup sampling')
    print(f'CPU control-group delta, stale interval incl. neighboring work: {counter_delta(cpu["begin"],cpu["end"])}')
    print(f'CPU control-group delta, entire Bazel arm: {counter_delta(proc_stats(arm/"cpu.before"),proc_stats(arm/"cpu.after"))}')
    samples(log, clone['database'], body['stale-schema-case'], boots)
    return own, names, union(boots), clock[STALE]['seconds'], set(stale_settings.values())


def main(root):
    result = subprocess.run(['sha256sum','-c','SHA256SUMS'],cwd=root,capture_output=True,text=True)
    require(result.returncode==0 and bool(result.stdout), f'archive manifest failed: {result.stdout}\n{result.stderr}')
    evidence = root/'dispatch-mp-gomax-25042bf0'
    values = dict(line.split('=',1) for line in (evidence/'identity.log').read_text().splitlines() if '=' in line)
    require(all(values.get(key)==expected for key,expected in {
        'commit':HEAD,'tree':TREE,'arch':'x86_64','cpu.max':'700000 100000','memory.max':'17179869184',
    }.items()), f'identity or worker mismatch: {values}')
    require(hashlib.sha256((evidence/'diagnostic.patch').read_bytes()).hexdigest()==PATCH,'diagnostic patch differs')
    require(re.fullmatch('[0-9a-f]{64}  .+\n', (evidence/'stamped-binary.sha256').read_text()) is not None,
            'prebuilt stamped executable not measured')
    default, names, boot0, wall0, defaults = read_arm(evidence,'default')
    trial, compared, boot1, wall1, effective = read_arm(evidence,'2')
    require(set(names)==set(compared), 'the XML scenario names differ')
    print(f'\nPaired stale own delta {trial[STALE]-default[STALE]:+.3f}s; wall {wall1-wall0:+.3f}s; boot union {boot1-boot0:+.3f}s; six peer own total delta {sum(v-default[n] for n,v in trial.items() if n!=STALE):+.3f}s')
    if defaults==effective:
        print('NO MEASURED CUT: the runtime setting did not vary')
        return 1
    if default[STALE]<30:
        print('NO MEASURED CUT: default did not reproduce the slow case')
        return 1
    print('Reader verified the pair; assess materiality and its phase explanation against the preceding counters.')
    return 0


if __name__=='__main__':
    p=argparse.ArgumentParser()
    p.add_argument('root',type=Path)
    try:
        sys.exit(main(p.parse_args().root))
    except (ValueError, KeyError, TypeError, OSError, ET.ParseError) as exc:
        print(f'UNKNOWN or FAIL: {exc}',file=sys.stderr)
        sys.exit(2)
