#!/usr/bin/env python3
import argparse
import hashlib
import json
import os
import shutil
import time
import zipfile
from pathlib import Path

TARGETS = ['//packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_210', '//packages/envoy/internal/catchup:catchup_natslive_sharded_test_shard_380']


def save(path, value):
    Path(path).write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def read(path):
    try:
        return Path(path).read_text()
    except OSError as error:
        return {'error': str(error)}


def records(path):
    result = []
    for line in Path(path).read_text().splitlines():
        try:
            result.append(json.loads(line))
        except json.JSONDecodeError:
            result.append({'error': 'incomplete JSON record', 'raw': line})
    return result


def envelope(path):
    membership = read('/proc/self/cgroup')
    mountinfo = read('/proc/self/mountinfo')
    ancestors = {}
    if isinstance(membership, str) and isinstance(mountinfo, str):
        member = next((line[3:] for line in membership.splitlines() if line.startswith('0::')), None)
        for line in mountinfo.splitlines():
            before, separator, after = line.partition(' - ')
            fields = before.split()
            if not separator or not after.startswith('cgroup2 ') or len(fields) < 5 or member is None:
                continue
            root, mount = fields[3:5]
            try:
                relative = Path(member).relative_to(root)
            except ValueError:
                continue
            current = Path(mount) / relative
            while True:
                ancestors[str(current)] = {name: read(current / name) for name in ('cpu.max', 'cpu.stat', 'cpu.pressure', 'cpuset.cpus.effective', 'memory.max', 'memory.events')}
                if current == Path(mount):
                    break
                current = current.parent
    save(path, {'unix_ns': time.time_ns(), 'monotonic_ns': time.monotonic_ns(), 'host': os.uname().nodename, 'affinity': sorted(os.sched_getaffinity(0)), 'clock_ticks': os.sysconf('SC_CLK_TCK'), 'proc_cgroup': membership, 'mountinfo': mountinfo, 'ancestors': ancestors, 'cpu_pressure': read('/proc/pressure/cpu'), 'loadavg': read('/proc/loadavg'), 'runner_gomaxprocs': os.getenv('GOMAXPROCS'), 'test_net_cgroup': os.getenv('LEGION_TEST_NET_CGROUP'), 'github_run_id': os.getenv('GITHUB_RUN_ID')})


def span(events, begin, end):
    starts = [event['unix_ns'] for event in events if event.get('event') == begin]
    stops = [event['unix_ns'] for event in events if event.get('event') == end]
    return {'begin_ns': min(starts) if starts else None, 'end_ns': max(stops) if stops else None}


def cpu_delta(events):
    samples = [event for event in events if event.get('event') in ('cpu_first', 'cpu_sample', 'cpu_last')]
    if not samples:
        return {'error': 'no process CPU samples'}
    first, last = samples[0], samples[-1]
    def values(raw):
        result = {}
        for line in raw.splitlines():
            fields = line.split()
            if len(fields) == 2 and fields[1].isdigit():
                result[fields[0]] = int(fields[1])
        return result
    ancestors = {}
    for path, data in last.get('ancestors', {}).items():
        before = values(first.get('ancestors', {}).get(path, {}).get('cpu.stat', ''))
        after = values(data.get('cpu.stat', ''))
        ancestors[path] = {'cpu_max': data.get('cpu.max'), 'cpu_stat_delta': {key: value - before[key] for key, value in after.items() if key in before}, 'first_cpu_pressure': first.get('ancestors', {}).get(path, {}).get('cpu.pressure'), 'last_cpu_pressure': data.get('cpu.pressure')}
    return {'first_ns': first['unix_ns'], 'last_ns': last['unix_ns'], 'ancestors': ancestors, 'first_rusage': first.get('rusage'), 'last_rusage': last.get('rusage')}


def collect(logs_file, arm, static_file):
    arm = Path(arm)
    logs = Path(Path(logs_file).read_text().strip())
    selected = json.loads(Path(static_file).read_text())['selected']
    before = json.loads((arm / 'before.json').read_text())['unix_ns']
    summaries, results = {}, []
    errors, observations, actions = [], {}, {}
    for event in records(arm / 'bep.json'):
        if 'testSummary' in event:
            summaries[event['id']['testSummary']['label']] = event['testSummary']
        if 'testResult' in event:
            results.append({'identity': event['id']['testResult'], 'result': event['testResult']})
        if 'buildMetrics' in event:
            actions = event['buildMetrics'].get('actionSummary', {})
    for target in TARGETS:
        relative = target.removeprefix('//').replace(':', '/')
        source = logs / relative
        dest = arm / 'testlogs' / relative
        dest.mkdir(parents=True, exist_ok=True)
        if not source.exists():
            errors.append(f'{target}: no local test report directory')
            continue
        for name in ('test.log', 'test.xml'):
            if (source / name).is_file():
                shutil.copyfile(source / name, dest / name)
        outputs = dest / 'outputs'
        outputs.mkdir(exist_ok=True)
        directory = source / 'test.outputs'
        if directory.is_dir():
            for item in directory.rglob('*'):
                if item.is_file():
                    copy = outputs / item.relative_to(directory)
                    copy.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(item, copy)
        archive = outputs / 'outputs.zip'
        if archive.is_file():
            with zipfile.ZipFile(archive) as zipped:
                for name in zipped.namelist():
                    item = Path(name)
                    if item.is_absolute() or '..' in item.parts:
                        raise ValueError(f'unsafe undeclared output: {name}')
                zipped.extractall(outputs)
        found = list(outputs.rglob('schedule-public.jsonl'))
        public = records(found[0]) if len(found) == 1 else []
        public_span = span(public, 'public_begin', 'public_end')
        if public_span['begin_ns'] is None or public_span['begin_ns'] < before:
            errors.append(f'{target}: absent or stale real public-start record')
        wrapper_files = list(outputs.rglob('schedule-wrapper.jsonl'))
        wrapper = records(wrapper_files[0]) if len(wrapper_files) == 1 else []
        lists = list(outputs.rglob('shard-tests.txt'))
        actual = lists[0].read_text().splitlines() if len(lists) == 1 else []
        expected = [case['case'] for case in selected[target.rsplit('_', 1)[1]]]
        if actual != expected:
            errors.append(f'{target}: wrapper selected list differs: actual={actual!r}, static={expected!r}')
        binaries = []
        for file in outputs.rglob('schedule-go-*.jsonl'):
            events = records(file)
            entries = [event for event in events if event.get('event') == 'case_entry']
            listing = any(arg.startswith(('-test.list', '--test.list')) for event in events if event.get('event') == 'testmain_enter' for arg in event.get('args', []))
            bounds = span(events, 'testmain_enter', 'testmain_return')
            if bounds['end_ns'] is None and events:
                bounds['end_ns'] = max(event['unix_ns'] for event in events if 'unix_ns' in event)
                bounds['end_is_last_observation'] = True
            binaries.append({'file': str(file.relative_to(arm)), 'listing': listing, 'testmain': bounds, 'case_entries': entries, 'cpu_delta': cpu_delta(events), 'workload': [event for event in events if event.get('event', '').startswith(('collection_', 'head_'))]})
        executing = [binary for binary in binaries if not binary['listing']]
        if len(executing) != 1:
            errors.append(f'{target}: expected one workload TestMain, found {len(executing)}')
        observations[target] = {'public': public_span, 'wrapper': span(wrapper, 'wrapper_enter', 'wrapper_return'), 'inner_invocation': span(wrapper, 'inner_invoke', 'inner_wait_return'), 'selected_cases': actual, 'binaries': binaries, 'summary': summaries.get(target)}
        if target not in summaries:
            errors.append(f'{target}: BEP has no terminal summary')
    if set(summaries) != set(TARGETS):
        errors.append('BEP summary labels differ from the two registered targets')
    save(arm / 'observations.json', {'observations': observations, 'bep_results': results, 'action_summary': actions, 'collection_errors': errors})
    print(json.dumps({'arm': str(arm), 'collection_errors': errors}))
    return 70 if errors else 0


def compare(out):
    out = Path(out)
    arms = {}
    for jobs in (1, 2):
        path = out / f'jobs-{jobs}' / 'observations.json'
        if not path.is_file():
            arms[str(jobs)] = {'error': 'missing observations'}
            continue
        observations = json.loads(path.read_text())
        overlaps = {}
        for surface in ('public', 'wrapper', 'inner_invocation', 'testmain_observed'):
            intervals = []
            for target in TARGETS:
                observation = observations['observations'].get(target, {})
                if surface == 'testmain_observed':
                    executing = [binary for binary in observation.get('binaries', []) if not binary['listing']]
                    interval = executing[0]['testmain'] if len(executing) == 1 else {}
                else:
                    interval = observation.get(surface, {})
                intervals.append(interval)
            if all(interval.get('begin_ns') is not None and interval.get('end_ns') is not None for interval in intervals):
                overlaps[surface] = {'overlap_ns': max(0, min(interval['end_ns'] for interval in intervals) - max(interval['begin_ns'] for interval in intervals)), 'intervals': intervals}
            else:
                overlaps[surface] = {'overlap_ns': None, 'reason': 'at least one lifecycle endpoint missing; do not infer non-overlap', 'intervals': intervals}
        arms[str(jobs)] = {'overlaps': overlaps, 'collection_errors': observations['collection_errors']}
    save(out / 'comparison.json', {'arms': arms, 'meaning': 'Observed lifecycle intersections only, not exact OS exec-to-reap durations. TestMain intervals are inside actual Go-process lifetimes. An end_is_last_observation interval proves liveness through that sample only, so its overlap is a lower bound; zero does not prove non-overlap. Inner invocation brackets the normal converter and its test child; no BEP interval is used. Missing endpoints remain unknown.'})
    return 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('command', choices=['verify-source', 'envelope', 'collect', 'compare'])
    parser.add_argument('args', nargs='+')
    args = parser.parse_args()
    if args.command == 'verify-source':
        manifest, phase = args.args
        if phase not in ('before', 'after'):
            parser.error('source phase must be before or after')
        for path, hashes in json.loads(Path(manifest).read_text())['files'].items():
            actual = hashlib.sha256(Path(path).read_bytes()).hexdigest()
            if actual != hashes[phase + '_sha256']:
                raise ValueError(f'frozen source mismatch: {path}: {actual}')
        print('Frozen diagnostic source hashes match: ' + phase)
        return 0
    if args.command == 'envelope':
        envelope(*args.args)
        return 0
    if args.command == 'collect':
        return collect(*args.args)
    return compare(*args.args)


if __name__ == '__main__':
    raise SystemExit(main())
