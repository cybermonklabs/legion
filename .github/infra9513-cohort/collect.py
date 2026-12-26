#!/usr/bin/env python3
import argparse
import collections
import datetime
import hashlib
import itertools
import json
import os
import re
import shutil
import subprocess
import tempfile
import time
import urllib.parse
import xml.etree.ElementTree as ET
import zipfile
from pathlib import Path

HEAD = 'd5e2aad52dc8512a3ed07f41996f1c7ded3a969f'
REPAIR = 'c16581c08e783b60e8eeb413a46c354c6a9ea19e9b69f5e67df3fd51dbdaebf1'
DIAGNOSTICS = 'b46396ec2e95a4eac56f7a717808d28f42bb9502cb1493fdbadeb57a379a2b5b'
PREFIX = '//packages/envoy/internal/catchup:catchup_natslive_sharded_test'
ORDER = ('cohort380', 'cohort210')
FOCUS = {'cohort380': PREFIX + '_shard_380', 'cohort210': PREFIX + '_shard_210'}
TIMESTAMP_CAVEAT = 'Converter-observed XML intervals select historical rolling candidates only. Their intersections are not lower bounds of historical live-process overlap. Receipt/parsing, queued reports, post-exit draining, max(elapsed,end-start) and lost monotonic data can distort endpoints. Interrupted reports are censored.'


def save(path, value):
    Path(path).write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def read(path):
    try:
        return Path(path).read_text()
    except OSError as error:
        return {'error': str(error)}


def digest(path):
    return hashlib.sha256(Path(path).read_bytes()).hexdigest()


def records(path, errors):
    result = []
    try:
        lines = Path(path).read_text().splitlines()
    except OSError as error:
        errors.append(f'{path}: {error}')
        return result
    for number, line in enumerate(lines, 1):
        try:
            value = json.loads(line)
            if not isinstance(value, dict):
                raise ValueError('record is not an object')
            result.append(value)
        except (ValueError, TypeError) as error:
            errors.append(f'{path}:{number}: {error}')
    return result


def shard_number(label):
    if label == PREFIX:
        return 1
    match = re.fullmatch(re.escape(PREFIX) + r'_shard_([1-9][0-9]*)', label)
    if not match or not 2 <= int(match[1]) <= 679:
        raise ValueError(f'Unexpected public cohort label: {label}')
    return int(match[1])


def packet_inputs(packet):
    packet = Path(packet)
    if (packet / 'head').read_text().strip() != HEAD:
        raise ValueError('Packet head differs from frozen source')
    for name, expected in (('repair.patch', REPAIR), ('diagnostics.patch', DIAGNOSTICS)):
        if digest(packet / name) != expected:
            raise ValueError(f'Frozen patch digest differs: {name}')
    source = json.loads((packet / 'cohort-input.json').read_text())
    contract = json.loads((packet / 'selection-static.json').read_text())
    declared = (packet / 'schedule-declared-tests.txt').read_text().splitlines()
    if source['source_head'] != HEAD or source['source_run'] != 51963056394:
        raise ValueError('Cohort provenance differs from the retained failed run')
    if len(declared) != 1463 or len(set(declared)) != len(declared):
        raise ValueError('Complete retained declaration inventory differs')
    if any(not re.fullmatch(r'(Test|Fuzz|Example)[A-Za-z0-9_]*', name) for name in declared):
        raise ValueError('Declaration inventory has an invalid case name')
    if contract['cohort_order'] != list(ORDER) or contract['shard_count'] != 679 or contract['declared_count'] != len(declared):
        raise ValueError('Selection contract differs from the retained partition')
    cohorts = {}
    for cohort, count in (('cohort380', 48), ('cohort210', 71)):
        item = contract['cohorts'][cohort]
        number = shard_number(FOCUS[cohort])
        if item != {'focus_shard': number, 'neighbor_key': f'overlap_set_{number}', 'neighbor_count': count, 'labels_file': f'{cohort}.txt'}:
            raise ValueError(f'Selection contract differs: {cohort}')
        neighbors = source[item['neighbor_key']]
        expected = [FOCUS[cohort], *neighbors]
        labels = (packet / item['labels_file']).read_text().splitlines()
        if len(neighbors) != count or len(set(expected)) != count + 1 or labels != expected:
            raise ValueError(f'Labels differ from the original temporal union: {cohort}')
        selected = {label: declared[shard_number(label) - 1::679] for label in labels}
        if selected[FOCUS[cohort]] != contract['focused_selected'][str(number)]:
            raise ValueError(f'Focused declaration positions differ: {cohort}')
        cohorts[cohort] = {'focus': FOCUS[cohort], 'labels': labels, 'selected': selected}
    if set(cohorts[ORDER[0]]['labels']) & set(cohorts[ORDER[1]]['labels']):
        raise ValueError('The two registered candidate cohorts are not disjoint')
    return source, declared, cohorts


def selection(packet, output):
    source, declared, cohorts = packet_inputs(packet)
    save(output, {'source_run': source['source_run'], 'source_head': HEAD, 'source_decision': 'dispatch://INFRA-9513/comment/e7625ed5-63aa-423c-abe1-6e602ec0328e', 'timestamp_caveat': 'dispatch://INFRA-9513/comment/8bbed304-bfbd-4c19-932c-5647ee6c1b63', 'timestamp_semantics': TIMESTAMP_CAVEAT, 'input_sha256': digest(Path(packet) / 'cohort-input.json'), 'declared_sha256': digest(Path(packet) / 'schedule-declared-tests.txt'), 'declared_count': len(declared), 'shard_count': 679, 'cohort_order': list(ORDER), 'cohorts': cohorts})


def verify_source(packet, phase):
    packet = Path(packet).resolve()
    packet_inputs(packet)
    if phase not in ('before', 'after'):
        raise ValueError('Source phase must be before or after')
    if subprocess.check_output(['git', 'rev-parse', 'HEAD'], text=True).strip() != HEAD:
        raise ValueError('Checkout is not the frozen source')
    with tempfile.TemporaryDirectory(prefix='infra9513-source-') as temporary:
        environment = dict(os.environ, GIT_INDEX_FILE=str(Path(temporary) / 'index'))
        subprocess.run(['git', 'read-tree', HEAD], env=environment, check=True)
        patches = ['repair.patch'] + (['diagnostics.patch'] if phase == 'after' else [])
        for patch in patches:
            subprocess.run(['git', 'apply', '--cached', str(packet / patch)], env=environment, check=True)
        changed = subprocess.check_output(['git', 'diff', '--no-ext-diff', '--name-only'], env=environment, text=True)
        if changed:
            raise ValueError('Source differs from frozen base plus exact patches:\n' + changed)
    manifest = json.loads((packet / 'source-manifest.json').read_text())
    for path, hashes in manifest['files'].items():
        if digest(path) != hashes[phase + '_sha256']:
            raise ValueError(f'Frozen diagnostic source differs: {path}')
    print('Frozen source matches exact patches: ' + phase)


def envelope(path):
    membership, mountinfo = read('/proc/self/cgroup'), read('/proc/self/mountinfo')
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
                ancestors[str(current)] = {name: read(current / name) for name in ('cpu.max', 'cpu.max.burst', 'cpu.stat', 'cpu.pressure', 'cpuset.cpus.effective', 'cgroup.events', 'memory.max', 'memory.events')}
                if current == Path(mount):
                    break
                current = current.parent
    save(path, {'unix_ns': time.time_ns(), 'monotonic_ns': time.monotonic_ns(), 'host': os.uname().nodename, 'affinity': sorted(os.sched_getaffinity(0)), 'clock_ticks': os.sysconf('SC_CLK_TCK'), 'proc_cgroup': membership, 'mountinfo': mountinfo, 'ancestors': ancestors, 'cpu_pressure': read('/proc/pressure/cpu'), 'loadavg': read('/proc/loadavg'), 'runner_gomaxprocs': os.getenv('GOMAXPROCS'), 'test_net_cgroup': os.getenv('LEGION_TEST_NET_CGROUP'), 'github_run_id': os.getenv('GITHUB_RUN_ID'), 'cpu_scope': 'Visible ancestors only. Missing root or descendant controller files and hidden ancestors are unknown. Ancestor usage includes other processes.'})


def span(events, begin, end):
    starts = [event['unix_ns'] for event in events if event.get('event') == begin and isinstance(event.get('unix_ns'), int)]
    stops = [event['unix_ns'] for event in events if event.get('event') == end and isinstance(event.get('unix_ns'), int)]
    observed = [event['unix_ns'] for event in events if isinstance(event.get('unix_ns'), int)]
    return {'begin_ns': min(starts) if starts else None, 'end_ns': max(stops) if stops else None, 'last_observed_ns': max(observed) if observed else None, 'end_is_last_observation': not bool(stops) and bool(observed), 'missing_begin': not bool(starts), 'missing_end': not bool(stops), 'observed_end_lower_bound_ns': max(stops or observed) if stops or observed else None}


def cpu_delta(events):
    samples = [event for event in events if event.get('event') in ('cpu_first', 'cpu_sample', 'cpu_last')]
    if not samples:
        return {'error': 'No process CPU samples', 'unmeasured_cpu_scope': 'unknown'}
    first, last = samples[0], samples[-1]
    def values(raw):
        if not isinstance(raw, str) or raw.startswith('ERROR:'):
            return {}
        return {parts[0]: int(parts[1]) for line in raw.splitlines() if len(parts := line.split()) == 2 and parts[1].isdigit()}
    def usage_ns(event):
        usage = event.get('rusage', {})
        if not all(key in usage for key in ('Utime', 'Stime')):
            return None
        return sum(usage[key]['Sec'] * 1_000_000_000 + usage[key]['Usec'] * 1000 for key in ('Utime', 'Stime'))
    ancestors, unknown = {}, []
    for path in sorted(set(first.get('ancestors', {})) | set(last.get('ancestors', {}))):
        left, right = first.get('ancestors', {}).get(path, {}), last.get('ancestors', {}).get(path, {})
        before, after = values(left.get('cpu.stat')), values(right.get('cpu.stat'))
        missing = [name for name in ('cpu.max', 'cpu.stat', 'cpu.pressure', 'cpuset.cpus.effective') if any(not isinstance(data.get(name), str) or data[name].startswith('ERROR:') for data in (left, right))]
        if missing:
            unknown.append({'path': path, 'files': missing})
        ancestors[path] = {'first': left, 'last': right, 'cpu_stat_delta': {key: value - before[key] for key, value in after.items() if key in before}, 'unknown_files': missing}
    first_cpu, last_cpu = usage_ns(first), usage_ns(last)
    return {'first_ns': first['unix_ns'], 'last_ns': last['unix_ns'], 'sample_elapsed_ns': last.get('elapsed_ns', 0) - first.get('elapsed_ns', 0), 'process_cpu_ns': last_cpu - first_cpu if first_cpu is not None and last_cpu is not None else None, 'first_rusage': first.get('rusage'), 'last_rusage': last.get('rusage'), 'ancestors': ancestors, 'unknown_visible_cpu_files': unknown, 'unmeasured_cpu_scope': 'Root, hidden ancestor and unsampled descendant CPU scope is unknown. RUSAGE_SELF covers this process only, including its embedded servers. Shared ancestor deltas are not attributable to this process alone.', 'causal_limit': 'Similar CPU time with longer wall time establishes neither CPU wait nor its cause. Preserve phase, rusage and PSI evidence without a sole-cause conclusion.'}


def one_file(outputs, name, errors, required=True):
    found = sorted(outputs.rglob(name))
    if len(found) != 1:
        if required or found:
            errors.append(f'{outputs}: expected one {name}, found {len(found)}')
        return None
    return found[0]


def xml_report(path, expected, passed, errors):
    try:
        root = ET.parse(path).getroot()
    except (OSError, ET.ParseError) as error:
        errors.append(f'{path}: {error}')
        return {'error': str(error)}
    suites = [root] if root.tag == 'testsuite' else list(root.findall('testsuite'))
    names, intervals, cases, failures = [], [], [], []
    for suite in suites:
        name = suite.get('name', '').rsplit('.', 1)[-1]
        names.append(name)
        stamp, seconds = suite.get('timestamp'), suite.get('time')
        interval = {'case': name, 'timestamp': stamp, 'seconds': seconds, 'semantics': 'Converter-observed case interval only, not an OS lifetime or guaranteed live-overlap bound'}
        if stamp is not None and seconds is not None:
            try:
                start = datetime.datetime.fromisoformat(stamp.replace('Z', '+00:00')).timestamp()
                interval.update(begin_unix_seconds=start, reported_end_unix_seconds=start + float(seconds))
            except (ValueError, OverflowError) as error:
                errors.append(f'{path}: invalid suite interval: {error}')
        intervals.append(interval)
        for case in suite.iter('testcase'):
            row = dict(case.attrib)
            row['outcomes'] = [{'kind': child.tag, 'attributes': child.attrib, 'text': child.text} for child in case if child.tag in ('failure', 'error', 'skipped')]
            cases.append(row)
            if row['outcomes']:
                failures.append(row)
    if any(name not in expected for name in names) or names != sorted(names) or len(set(names)) != len(names):
        errors.append(f'{path}: top-level XML names differ from the selected partition: {names!r}')
    if passed and (names != sorted(expected) or failures):
        errors.append(f'{path}: PASSED BEP lacks every selected non-skipped XML case')
    return {'top_level_cases': names, 'missing_selected_cases': [name for name in expected if name not in names], 'converter_observed_intervals': intervals, 'cases': cases, 'nonpassing_cases': failures, 'suite_attributes': [dict(suite.attrib) for suite in suites]}


def copy_reports(logs, target, arm, errors):
    relative = target.removeprefix('//').replace(':', '/')
    source, dest = logs / relative, arm / 'testlogs' / relative
    dest.mkdir(parents=True, exist_ok=True)
    if not source.is_dir():
        errors.append(f'{target}: no local test report directory')
    for name in ('test.log', 'test.xml'):
        if (source / name).is_file():
            shutil.copyfile(source / name, dest / name)
        else:
            errors.append(f'{target}: missing {name}')
    outputs = dest / 'outputs'
    outputs.mkdir(exist_ok=True)
    for name in ('test.outputs', 'test.outputs_manifest'):
        directory = source / name
        if directory.is_dir():
            shutil.copytree(directory, outputs if name == 'test.outputs' else dest / name, dirs_exist_ok=True)
    archive = outputs / 'outputs.zip'
    if archive.is_file():
        with zipfile.ZipFile(archive) as zipped:
            for name in zipped.namelist():
                item = Path(name)
                if item.is_absolute() or '..' in item.parts:
                    raise ValueError(f'Unsafe undeclared output: {name}')
            zipped.extractall(outputs)
    return source, dest, outputs


def collect(logs_file, arm, packet, cohort):
    arm, packet = Path(arm), Path(packet)
    _, declared, cohorts = packet_inputs(packet)
    if cohort not in cohorts:
        raise ValueError(f'Unknown registered cohort: {cohort}')
    selected = cohorts[cohort]['selected']
    labels = cohorts[cohort]['labels']
    logs = Path(Path(logs_file).read_text().strip())
    before = json.loads((arm / 'before.json').read_text())['unix_ns']
    after = json.loads((arm / 'after.json').read_text())['unix_ns']
    errors, failures, observations = [], [], {}
    summaries, results, actions, finished = collections.defaultdict(list), collections.defaultdict(list), {}, []
    bep = records(arm / 'bep.json', errors)
    for event in bep:
        if 'testSummary' in event:
            summaries[event['id']['testSummary']['label']].append({'identity': event['id']['testSummary'], 'summary': event['testSummary']})
        if 'testResult' in event:
            results[event['id']['testResult']['label']].append({'identity': event['id']['testResult'], 'result': event['testResult']})
        if 'buildMetrics' in event:
            actions = event['buildMetrics'].get('actionSummary', {})
        if 'finished' in event:
            finished.append(event['finished'])
    for kind, mapping in (('summary', summaries), ('result', results)):
        if set(mapping) != set(labels):
            errors.append(f'BEP {kind} labels differ: missing={sorted(set(labels) - set(mapping))!r}, unexpected={sorted(set(mapping) - set(labels))!r}')
    for target in labels:
        target_errors = []
        summary_rows, result_rows = summaries[target], results[target]
        if len(summary_rows) != 1 or len(result_rows) != 1:
            target_errors.append(f'Expected one BEP summary and result, found {len(summary_rows)}/{len(result_rows)}')
        summary = summary_rows[0]['summary'] if len(summary_rows) == 1 else {}
        status = summary.get('overallStatus')
        passed = status == 'PASSED'
        if not passed:
            failures.append({'label': target, 'status': status or 'MISSING_SUMMARY'})
        if len(result_rows) == 1:
            identity, result = result_rows[0]['identity'], result_rows[0]['result']
            if tuple(identity.get(key) for key in ('run', 'shard', 'attempt')) != (1, 1, 1):
                target_errors.append(f'Unexpected test attempt identity: {identity!r}')
            if result.get('cachedLocally') or result.get('cachedRemotely'):
                target_errors.append('BEP reports a cached diagnostic attempt')
            if len(summary_rows) == 1 and identity.get('configuration') != summary_rows[0]['identity'].get('configuration'):
                target_errors.append('BEP result and summary configurations differ')
            if result.get('status') != status:
                target_errors.append('BEP result and summary statuses differ')
            if any(int(summary.get(key, 0)) != 1 for key in ('totalRunCount', 'runCount', 'attemptCount')):
                target_errors.append('BEP summary does not report exactly one run and attempt')
        source, dest, outputs = copy_reports(logs, target, arm, target_errors)
        if len(result_rows) == 1:
            artifacts = result_rows[0]['result'].get('testActionOutput', [])
            for artifact in artifacts:
                uri = urllib.parse.urlparse(artifact.get('uri', ''))
                name = artifact.get('name', '')
                if name in ('test.log', 'test.xml') and (uri.scheme != 'file' or Path(urllib.parse.unquote(uri.path)).resolve() != (source / name).resolve()):
                    target_errors.append(f'BEP artifact is not this label report: {artifact!r}')
            if not {'test.log', 'test.xml'} <= {item.get('name') for item in artifacts}:
                target_errors.append('BEP does not identify both test.log and test.xml')
        expected = selected[target]
        selection_lists = {}
        for name, wanted in (('declared-tests.txt', declared), ('shard-tests.txt', expected)):
            file = one_file(outputs, name, target_errors)
            actual = file.read_text().splitlines() if file else []
            selection_lists[name] = actual
            if actual != wanted:
                target_errors.append(f'{name} differs from the retained binary declaration partition')
        public_file = one_file(outputs, 'schedule-public.jsonl', target_errors, required=target == cohorts[cohort]['focus'])
        public = records(public_file, target_errors) if public_file else []
        wrapper_file = one_file(outputs, 'schedule-wrapper.jsonl', target_errors)
        wrapper = records(wrapper_file, target_errors) if wrapper_file else []
        for surface, events in (('public', public), ('wrapper', wrapper)):
            for event in events:
                if not event.get('target', '').endswith(target):
                    target_errors.append(f'{surface} record names another target')
        public_span = span(public, 'public_begin', 'public_end')
        wrapper_span = span(wrapper, 'wrapper_enter', 'wrapper_return')
        inner_span = span(wrapper, 'inner_invoke', 'inner_wait_return')
        if target == cohorts[cohort]['focus'] and public_span['begin_ns'] is None:
            target_errors.append('Focused public-start marker is missing')
        binaries = []
        for file in sorted(outputs.rglob('schedule-go-*.jsonl')):
            events = records(file, target_errors)
            entries = [event for event in events if event.get('event') == 'testmain_enter']
            listing = any(arg.startswith(('-test.list', '--test.list')) for entry in entries for arg in entry.get('args', []))
            bounds = span(events, 'testmain_enter', 'testmain_return')
            if len(entries) != 1:
                target_errors.append(f'{file.name}: expected one TestMain entry')
            for entry in entries:
                if not entry.get('test_target', '').endswith(target):
                    target_errors.append(f'{file.name}: TestMain names another target')
            samples = [event for event in events if event.get('event') in ('cpu_first', 'cpu_sample', 'cpu_last')]
            if not samples:
                target_errors.append(f'{file.name}: no TestMain CPU samples')
            binaries.append({'file': str(file.relative_to(arm)), 'listing': listing, 'classification': 'listing' if listing else 'nonlisting_test_process', 'identity': [{key: entry.get(key) for key in ('pid', 'ppid', 'args', 'test_target', 'go_test_wrap', 'gomaxprocs', 'test_timeout', 'outer_end', 'proc_cgroup', 'mountinfo')} for entry in entries], 'testmain': bounds, 'case_entries': [event for event in events if event.get('event') == 'case_entry'], 'cpu_delta': cpu_delta(events), 'cpu_samples': samples, 'workload': [event for event in events if event.get('event', '').startswith(('collection_', 'head_'))]})
        executing = [binary for binary in binaries if not binary['listing']]
        if not executing:
            target_errors.append('No nonlisting workload TestMain was observed')
        observed_times = [event['unix_ns'] for events in (public, wrapper) for event in events if isinstance(event.get('unix_ns'), int)]
        observed_times += [bound for binary in binaries for bound in (binary['testmain']['begin_ns'], binary['testmain']['last_observed_ns']) if bound is not None]
        if any(stamp < before or stamp > after for stamp in observed_times):
            target_errors.append('Lifecycle records are stale or outside this invocation envelope')
        ledgers = []
        for file in sorted(outputs.glob('casecap/go-*.jsonl')):
            ledger = records(file, target_errors)
            names = [event['case'] for event in ledger if 'case' in event]
            if any(name not in expected for name in names):
                target_errors.append(f'{file.name}: case ledger contains an unselected case')
            if passed and (sorted(names) != sorted(expected) or not ledger or ledger[-1].get('complete') is not True or any(event.get('status') != 'pass' for event in ledger if 'case' in event)):
                target_errors.append(f'{file.name}: PASSED label has an incomplete or nonpassing case ledger')
            ledgers.append({'file': str(file.relative_to(arm)), 'records': ledger})
        if not ledgers:
            target_errors.append('No normal converter case ledger was retained')
        xml = xml_report(dest / 'test.xml', expected, passed, target_errors)
        observations[target] = {'public_marker_required': target == cohorts[cohort]['focus'], 'public_marker_present': public_file is not None, 'public': public_span, 'wrapper': wrapper_span, 'inner_invocation': inner_span, 'expected_cases': expected, 'selected_cases': selection_lists['shard-tests.txt'], 'declared_inventory_matches': selection_lists['declared-tests.txt'] == declared, 'declared_inventory_count': len(selection_lists['declared-tests.txt']), 'binaries': binaries, 'xml': xml, 'case_ledgers': ledgers, 'summary': summary, 'collection_errors': target_errors}
        errors.extend(f'{target}: {error}' for error in target_errors)
    bazel_exit = int((arm / 'bazel-exit.txt').read_text())
    if len(finished) != 1:
        errors.append('BEP does not contain exactly one terminal build-finished event')
    elif bazel_exit == 0 and not finished[0].get('overallSuccess', False):
        errors.append('Bazel exit zero disagrees with BEP build-finished status')
    if bazel_exit == 0 and failures:
        errors.append('Bazel exit zero disagrees with the target results')
    save(arm / 'observations.json', {'cohort': cohort, 'focus': cohorts[cohort]['focus'], 'expected_labels': labels, 'observations': observations, 'bep_summaries': dict(summaries), 'bep_results': dict(results), 'bep_finished': finished, 'action_summary': actions, 'bazel_exit': bazel_exit, 'target_failures': failures, 'collection_errors': errors, 'verdict_limit': 'Bazel and XML outcomes are diagnostic results, not final qualification or a causal conclusion. Historical XML candidate intervals are not live intervals.'})
    print(json.dumps({'cohort': cohort, 'collection_errors': errors, 'target_failures': failures, 'bazel_exit': bazel_exit}))
    return 70 if errors else (1 if failures or bazel_exit != 0 else 0)


def intersect(left, right):
    starts = [interval.get('begin_ns') for interval in (left, right)]
    ends = [interval.get('end_ns') if interval.get('end_ns') is not None else interval.get('observed_end_lower_bound_ns') for interval in (left, right)]
    if any(value is None for value in starts + ends):
        return {'observed_overlap_ns': None, 'reason': 'Missing observation bounds. Non-overlap is unknown.'}
    begin, end = max(starts), min(ends)
    return {'observed_overlap_ns': max(0, end - begin), 'begin_ns': begin if end > begin else None, 'end_ns': end if end > begin else None, 'lower_bound_only': True, 'censored_endpoint': any(interval.get('missing_end', True) for interval in (left, right)), 'meaning': 'A positive intersection of direct same-host process probes proves observed co-liveness. These are not exact OS exec/reap endpoints. Zero does not prove non-overlap.'}


def compare(out, packet):
    out = Path(out)
    _, _, cohorts = packet_inputs(packet)
    result, errors = {}, []
    for cohort in ORDER:
        path = out / cohort / 'observations.json'
        if not path.is_file():
            errors.append(f'{cohort}: observations are missing')
            result[cohort] = {'error': 'Observations are missing'}
            continue
        observed = json.loads(path.read_text())
        nodes = []
        for label in cohorts[cohort]['labels']:
            for binary in observed['observations'].get(label, {}).get('binaries', []):
                if not binary['listing']:
                    nodes.append({'label': label, 'file': binary['file'], 'testmain': binary['testmain']})
        pairs = []
        for left, right in itertools.combinations(nodes, 2):
            if left['label'] != right['label']:
                pairs.append({'left': {'label': left['label'], 'file': left['file']}, 'right': {'label': right['label'], 'file': right['file']}, **intersect(left['testmain'], right['testmain'])})
        focus = cohorts[cohort]['focus']
        neighbors = {label: [pair for pair in pairs if {pair['left']['label'], pair['right']['label']} == {focus, label}] for label in cohorts[cohort]['labels'] if label != focus}
        result[cohort] = {'focus': focus, 'observed_nonlisting_processes': nodes, 'focus_neighbor_process_intersections': neighbors, 'all_cross_label_process_intersections': pairs, 'target_failures': observed['target_failures'], 'collection_errors': observed['collection_errors'], 'bazel_exit': observed['bazel_exit']}
        if observed['collection_errors']:
            errors.append(f'{cohort}: collection errors are retained')
    save(out / 'comparison.json', {'cohorts': result, 'comparison_errors': errors, 'meaning': 'The invocations run sequentially and use disjoint historically selected rolling candidates. There is no forced start barrier. Pairwise overlap uses new TestMain probes only, never BEP attempt_start plus duration or historical XML. Missing/truncated endpoints remain unknown or observed lower bounds. Neither workflow exit nor similar CPU with longer wall determines cause. No automatic repeat or permanent resource/deadline/case change follows.'})
    return 70 if errors else 0


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('command', choices=('verify-source', 'selection', 'envelope', 'collect', 'compare'))
    parser.add_argument('args', nargs='+')
    args = parser.parse_args()
    if args.command == 'verify-source':
        verify_source(*args.args)
        return 0
    if args.command == 'selection':
        selection(*args.args)
        return 0
    if args.command == 'envelope':
        envelope(*args.args)
        return 0
    if args.command == 'collect':
        return collect(*args.args)
    return compare(*args.args)


if __name__ == '__main__':
    raise SystemExit(main())
