"""Read the selector's saved workload and BEP provenance, separately from live Go timelines.

No Bazel command runs here. The selector's units verb, coverage-list's BEP/configuration
readers and go_legs' native assignments are the producers' own interpretation of the source.
"""

import importlib.util
import io
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tarfile
import tempfile
from urllib.parse import unquote, urlsplit
from collections import Counter


def load_module(path, name):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def source_snapshot(root, head):
    """Export only metadata from the run's immutable Git object, never today's workflow model."""
    paths = ['.github/workflows', '.github/scripts', '.github/actions', '.github/go-legs.yaml',
             '.github/go-legs', '.github/ci-images.yaml', 'bazel', '.bazelrc',
             'packages/daemon/go.mod', 'packages/envoy/go.mod', 'packages/envoy/infra/go.mod',
             'tools/go.mod', 'packages/pi-legion/scripts/skill-scenarios/rig.test.ts',
             'packages/pi-legion/scripts/skill-scenarios/label-texts.sh',
             'packages/envoy/internal/dispatch/legionfacts/plans_test.go']
    done = subprocess.run(['git', '-C', str(root), 'archive', head, '--', *paths], capture_output=True)
    if done.returncode:
        raise ValueError(f'not read: source {head} is unavailable in --repo: ' + done.stderr.decode(errors='replace').strip())
    scratch = os.environ.get('TMPDIR') or '/legion/scratch/tmp'
    holder = tempfile.TemporaryDirectory(prefix='database-cost-source-', dir=scratch)
    try:
        with tarfile.open(fileobj=io.BytesIO(done.stdout)) as archive:
            archive.extractall(holder.name, filter='data')
    except BaseException:
        holder.cleanup()
        raise
    return holder


class Source:
    def __init__(self, repo):
        self.repo = repo
        root = repo.root
        producer = root / '.github/scripts/bazel-go-test-events.py'
        self.producer = load_module(producer, 'database_cost_events_producer') if producer.is_file() else None
        # Each module keeps its own source-bound dependencies after this temporary import path.
        previous_path = list(sys.path)
        previous_patterns = sys.modules.get('bazel_patterns')
        try:
            sys.path[:0] = [str(root / 'bazel'), str(root / '.github/scripts')]
            self.patterns = load_module(root / 'bazel/bazel_patterns.py', 'database_cost_patterns')
            sys.modules['bazel_patterns'] = self.patterns
            self.coverage = load_module(root / 'bazel/coverage-list.py', 'database_cost_coverage')
            self.router = load_module(root / '.github/scripts/ci_router_outputs.py', 'database_cost_router')
            self.legs = load_module(root / '.github/scripts/go_legs.py', 'database_cost_legs')
            try:
                self.units = self.patterns.read_units(cwd=root)
            except self.patterns.UnitsFailed as error:
                raise ValueError(str(error)) from error
            self.checkout = self.coverage.Checkout(root)
        finally:
            sys.path[:] = previous_path
            if previous_patterns is None:
                sys.modules.pop('bazel_patterns', None)
            else:
                sys.modules['bazel_patterns'] = previous_patterns

    def variants(self, plan, name):
        """Resolve the job's concrete name with the existing matrix/expression implementation."""
        matrix = (plan.job.get('strategy') or {}).get('matrix') or {}
        if not isinstance(matrix, dict) or any(not isinstance(value, list) for value in matrix.values()):
            return []
        axes = {key: value for key, value in matrix.items() if key not in ('include', 'exclude')}
        rows = self.router.matrix_rows(axes, matrix.get('include'), matrix.get('exclude'))
        template = plan.job.get('name', plan.job_id)
        result = []
        for row in rows:
            try:
                shown = self.router.interpolate(template, self.router.Evaluator({'matrix': row}))
            except self.router.Refused:
                continue
            if str(shown) == name.split(' / ', 1)[-1]:
                result.append(row)
        return result

    def calls(self, job):
        """Each unit/configuration of this concrete runner, without a second unit/matrix model."""
        variants = self.variants(job.plan, job.name)
        found = []
        for unit, entry in self.units.get(job.suite, {}).items():
            for run in entry['runs']:
                if run['workflow'] != job.plan.workflow or run['job'] != job.plan.job_id:
                    continue
                if variants and not any(all(str(row.get(key)) == str(value) for key, value in run['matrix'].items()) for row in variants):
                    continue
                legs = [row.get('leg', 1) for row in variants] if variants else []
                if not legs:
                    # A dynamic leg is read from its actual jobs-API name, not guessed as leg 1.
                    match = re.search(r'\(leg (\d+)\)$', job.name)
                    legs = [int(match[1])] if match else ([1] if entry['legs'] == 1 else [])
                for leg in legs:
                    for step in run['steps']:
                        found.append({'unit': unit, 'leg': int(leg), 'entry': entry, 'run': run, **step})
        return found

    def native(self, job, users, api):
        """The remaining go_legs calls, decoded by go_legs' own placement functions."""
        expected, gaps = [], []
        for step in job.plan.steps():
            script = str(step.get('run') or '')
            if 'go_legs.py' not in script or api.step_state(job.steps, job.plan.steps(), step) == 'skipped':
                continue
            match = re.search(r'go_legs\.py\s+(\S+)\s+(\S+)\s+', script)
            variants = self.variants(job.plan, job.name)
            if not match or len(variants) != 1 or 'leg' not in variants[0]:
                gaps.append(f'{job.name}: not read: ambiguous native go_legs module/job/leg identity')
                continue
            module, native_job = match.groups()
            try:
                entry = self.legs.module_entry(module, self.repo.root / self.legs.LEGS)
                legs = entry[native_job]
                key = self.legs.leg_key(legs, str(variants[0]['leg']))
                if key is None:
                    raise ValueError('the native assignment has no such leg')
                assigned = [self.legs.item(item)[0] for item in legs[key]]
                # Only R1 coverage is needed here. The producer's same unlisted() rule assigns
                # a cohort member absent from the table to the native plain job's last leg.
                if entry.get(self.legs.UNLISTED) == native_job and key == self.legs.last_leg(legs):
                    population = [os.path.relpath(directory, module) for directory in users.dirs
                                  if self.repo.module(directory) and self.repo.module(directory)[0] == module]
                    assigned += self.legs.unlisted(entry, population)
                if any(package is None for package in assigned):
                    raise ValueError('malformed native package assignment')
                expected.extend(self.repo.import_path(f'{module}/{package}') for package in assigned)
            except (KeyError, LookupError, ValueError) as error:
                gaps.append(f'{job.name}: not read: native expected workload: {error}')
        return expected, gaps


def records(path):
    """Stream JSONL with exact record locations; no truncated or duplicate record is discarded."""
    with path.open(encoding='utf-8') as handle:
        for line, raw in enumerate(handle, 1):
            if not raw.endswith('\n'):
                raise ValueError(f'{path.name} record {line}: truncated JSONL')
            if raw.strip():
                value = json.loads(raw)
                if not isinstance(value, dict):
                    raise ValueError(f'{path.name} record {line}: no JSON object')
                yield value


def bazel_out_suffix(path):
    """Canonical bazel-out/<config>/testlogs/... suffix, invariant across sandboxed and execroot paths."""
    if not isinstance(path, str):
        return None
    if path.startswith('file://'):
        path = unquote(urlsplit(path).path)
    if '/bazel-out/' in path:
        return 'bazel-out/' + path.split('/bazel-out/', 1)[1]
    return path


def result_key(ids):
    return (ids.get('label'), (ids.get('configuration') or {}).get('id'),
            ids.get('run'), ids.get('shard'), ids.get('attempt'))


class Leg:
    def __init__(self, run, job, call, source):
        self.run, self.job, self.call, self.source = run, job, call, source
        self.unit, self.leg = call['unit'], call['leg']
        self.directory = run.into / f'bazel-bep-{job.suite}-{self.unit}-{self.leg}'
        self.label = f'{job.name} / {self.unit} leg {self.leg}'
        self.gaps, self.targets, self.go_targets, self.results = [], None, {}, {}
        self.summaries, self.configurations, self.expected_results = {}, {}, set()
        self.invocation = None
        self.options = []
        self.state = 'not read: no selection'
        self.read()

    def gap(self, reason):
        self.gaps.append(f'{self.label}: not read: {reason}')

    def lines(self, path):
        try:
            lines = [line.strip() for line in path.read_text().splitlines() if line.strip()]
        except OSError:
            return None
        if len(lines) != len(set(lines)):
            self.gap(f'duplicate target/selection records in {path.name}')
        return lines

    def read(self):
        entry = self.call['entry']
        selected = self.run.into / 'bazel-reached' / self.job.suite / f'{self.unit}.{self.leg}.txt'
        selection = self.lines(selected)
        self.targets = self.lines(self.directory / 'targets.txt')
        listed = self.lines(self.directory / 'listed.txt')
        whole = self.lines(self.directory / 'whole.txt')
        if selection is None:
            self.gap(f'missing selection bazel-reached/{self.job.suite}/{selected.name}')
        elif selection[:1] == ['whole']:
            if selection[1:] != entry['patterns']:
                self.gap('whole-unit selection patterns differ from the pinned source/unit identity')
        elif self.targets is not None and selection != self.targets:
            self.gap('saved targets.txt differs from the planned target selection')
        if whole is not None and whole != ['whole', *entry['patterns']]:
            self.gap('whole.txt differs from the pinned source/unit identity')
        if listed is not None and self.targets is not None and listed != self.targets:
            self.gap('listed.txt and targets.txt conflict')
        if not 1 <= self.leg <= entry['legs']:
            self.gap('leg is outside the source unit\'s leg count')
        if self.targets is None:
            self.gap('missing saved targets.txt expansion; expected workload is unknown')
            return
        if any(not label.startswith('//') or ':' not in label for label in self.targets):
            self.gap('saved targets.txt has an unresolved pattern or nonlocal target')
        bep = self.directory / 'bep.json'
        if not self.targets:
            self.state = 'empty leg: saved expansion names no targets'
            if selection is None and whole is None:
                self.gap('empty expansion has no selection or whole-unit provenance')
            return
        self.state = 'build-only' if self.call['command'] == 'build' else 'test'
        if not bep.is_file():
            self.gap('missing BEP upload evidence (bep.json)')
            return
        try:
            self.options, _ = self.source.coverage.read_bep(bep)
            seen = {}
            for event in records(bep):
                ids = event.get('id') or {}
                identity = json.dumps(ids, sort_keys=True)
                if identity in seen:
                    self.gap(('duplicate' if seen[identity] == event else 'conflicting') + f' BEP record {identity}')
                    continue
                seen[identity] = event
                for child in event.get('children') or []:
                    if 'testResult' in child:
                        self.expected_results.add(result_key(child['testResult']))
                if 'started' in ids:
                    self.invocation = (event.get('started') or {}).get('uuid')
                    command = (event.get('started') or {}).get('command')
                    if command != self.call['command']:
                        self.gap('BEP command differs from source unit command')
                if 'configuration' in ids:
                    self.configurations[ids['configuration'].get('id')] = event.get('configuration') or {}
                if 'targetConfigured' in ids:
                    label = ids['targetConfigured'].get('label')
                    if (event.get('configured') or {}).get('targetKind') == 'go_test rule':
                        directory = label[2:].partition(':')[0] if isinstance(label, str) and label.startswith('//') else None
                        package = self.source.repo.import_path(directory) if directory else None
                        self.go_targets[label] = package
                        if not package:
                            self.gap(f'{label}: no nearest go.mod/import path')
                if 'testResult' in ids:
                    self.results[result_key(ids['testResult'])] = event['testResult']
                if 'testSummary' in ids:
                    data = ids['testSummary']
                    self.summaries[data.get('label'), (data.get('configuration') or {}).get('id')] = event['testSummary']
            if not self.invocation:
                self.gap('BEP has no invocation identity')
            for label in self.targets:
                if not any((json.loads(identity).get('targetConfigured') or {}).get('label') == label for identity in seen):
                    self.gap(f'missing planned target metadata/coverage: {label}')
            for key in self.expected_results - self.results.keys():
                self.gap(f'missing planned target result/shard/attempt output: {key}')
            for key in self.results.keys() - self.expected_results:
                self.gap(f'result has no target-completion provenance: {key}')
            self.validate_options()
            self.validate_results()
        except (OSError, ValueError, KeyError, TypeError) as error:
            self.gap(f'invalid BEP evidence: {error}')

    def validate_options(self):
        expected = self.source.checkout.expand(self.call['flags'])
        if self.source.coverage.go_mode(expected) != self.source.coverage.go_mode(self.options):
            self.gap('BEP configuration identity (Go tags/race) differs from the source unit')
        if self.call['command'] != 'test':
            return
        cache = [word for word in self.options if word in ('--cache_test_results', '--nocache_test_results')
                 or word.startswith('--cache_test_results=')]
        if not cache or cache[-1] not in ('--nocache_test_results', '--cache_test_results=no', '--cache_test_results=false'):
            self.gap('BEP does not retain --config=ci no-test-cache behavior')
        for flag in self.call['flags']:
            if '${{' in flag or not flag.startswith('--') or flag.startswith('--config='):
                continue
            key = flag.partition('=')[0]
            # These change the actual test workload, not merely the build's tag/race mode.
            if key in ('--test_filter', '--runs_per_test', '--test_sharding_strategy', '--flaky_test_attempts'):
                observed = [word for word in self.options if word.partition('=')[0] == key]
                if not observed or observed[-1] != flag:
                    self.gap(f'BEP workload configuration differs from the source: {flag}')

    def validate_results(self):
        if self.call['command'] != 'test':
            return
        for label in self.go_targets:
            if label not in self.targets:
                self.gap(f'Go target is not in the saved planned workload: {label}')
                continue
            groups = {(key[0], key[1]) for key in self.results if key[0] == label}
            if not groups:
                self.gap(f'missing planned target result/summary: {label}')
            for group in groups:
                summary = self.summaries.get(group)
                results = [(key, value) for key, value in self.results.items() if key[:2] == group]
                if summary is None:
                    self.gap(f'{group}: missing target summary provenance')
                    continue
                if summary.get('totalRunCount') != len(results):
                    self.gap(f'{group}: incomplete shard/attempt output: summary totalRunCount differs')
                if summary.get('totalNumCached', 0):
                    self.gap(f'{group}: cache-served summary is not a fresh database measurement')
                shards = max(1, summary.get('shardCount', 0))
                runs = max(1, summary.get('runCount', 0))
                for run_number in range(1, runs + 1):
                    for shard in range(1, shards + 1):
                        attempts = sorted(key[4] for key, _ in results if key[2:4] == (run_number, shard) and type(key[4]) is int)
                        if not attempts or attempts != list(range(1, max(attempts) + 1)):
                            self.gap(f'{group}: incomplete shard/attempt output for run {run_number} shard {shard}')
                for key, result in results:
                    if key[1] not in self.configurations or any(type(value) is not int or value < 1 for value in key[2:]):
                        self.gap(f'{key}: missing configuration/run/shard/attempt identity')
                    if cache_served(result, summary):
                        self.gap(f'{key}: cache-served result is not a fresh database measurement')
                    elif not (result.get('executionInfo') or {}).get('strategy'):
                        self.gap(f'{key}: no actual uncached execution provenance')
                    logs = [entry for entry in result.get('testActionOutput') or [] if entry.get('name') == 'test.log']
                    if len(logs) != 1 or not self.output_path(logs[0].get('uri', '')).is_file():
                        self.gap(f'{key}: missing or ambiguous uploaded test.log')

    def output_path(self, uri):
        if '/testlogs/' not in uri:
            return self.directory / '__missing_output__'
        relative = Path(unquote(urlsplit(uri).path).split('/testlogs/', 1)[1])
        if relative.is_absolute() or '..' in relative.parts:
            return self.directory / '__invalid_output__'
        configuration = Path(unquote(urlsplit(uri).path).split('/testlogs/', 1)[0]).name
        if self.source.producer is not None:
            return self.directory / 'testlogs' / configuration / relative
        return self.directory / 'testlogs' / relative

    def row_result(self, row, api):
        target = row.get('target')
        candidates = []
        if row.get('unit') != self.unit or str(row.get('leg')) != str(self.leg):
            return candidates
        for key, result in self.results.items():
            if any(type(value) is not int or value < 1 for value in key[2:]):
                continue
            if key[0] != target:
                continue
            if row.get('run') is not None and str(row['run']) != str(key[2]):
                continue
            xml = bazel_out_suffix(row.get('test_xml'))
            if xml and not any(entry.get('name') == 'test.xml' and
                               bazel_out_suffix(entry.get('uri', '')) == xml
                               for entry in result.get('testActionOutput') or []):
                continue
            shard = row.get('shard')
            if shard is not None and str(key[3] - 1) != str(shard):
                continue
            attempt = row.get('attempt')
            if attempt is not None and str(key[4]) != str(attempt):
                continue
            start = api.parse_time(result.get('testAttemptStart'))
            duration = result.get('testAttemptDurationMillis')
            if start is None:
                try:
                    start = int(result['testAttemptStartMillisEpoch']) / 1000
                except (KeyError, ValueError, TypeError):
                    continue
            try:
                end = start + int(duration) / 1000
            except (ValueError, TypeError):
                continue
            if api.number(row.get('start')) and api.number(row.get('wall_s')) and start - .01 <= row['start'] and row['start'] + row['wall_s'] <= end + .01:
                candidates.append(key)
        return candidates


def cache_served(result, summary):
    """A cached result or summary is not a fresh database measurement."""
    return bool(result.get('cachedLocally') or (result.get('executionInfo') or {}).get('cachedRemotely')
                or summary.get('totalNumCached', 0))


class Evidence:
    def __init__(self, run, api):
        self.run, self.api = run, api
        self.legs, self.gaps, self.rows = [], [], []
        self.source = None
        try:
            self.source = Source(run.repo)
        except (OSError, ValueError, RuntimeError, ImportError) as error:
            self.gaps.append(f'not read: canonical Bazel unit inventory: {error}')
            return
        for job in run.jobs:
            if job.skipped:
                continue
            if not job.plan.resolved:
                if job.ran:
                    run.lacks[job.id].append(f'{job.name}: not read: workflow job identity is unresolved at the run source')
                continue
            calls = self.source.calls(job)
            for call in calls:
                leg = Leg(run, job, call, self.source)
                self.legs.append(leg)
                run.lacks[job.id].extend(leg.gaps)
        try:
            held = {bep.parent.resolve() for _, bep in self.source.coverage.bep_legs(run.into, self.source.units)}
            known = {leg.directory.resolve() for leg in self.legs}
            for path in sorted(held - known):
                self.gaps.append(f'not read: wrong source/unit/runner identity for uploaded {path.name}')
        except self.source.coverage.Failed as error:
            self.gaps.append(f'not read: {error}')

    def untimed(self, leg):
        """Use post-converted files for coverage/results only, never for times or test counts."""
        artifact = leg.job.artifact
        if artifact is None:
            return
        rows = []
        for key, result in leg.results.items():
            if key[0] not in leg.go_targets:
                continue
            logs = [entry.get('uri', '') for entry in result.get('testActionOutput') or [] if entry.get('name') == 'test.log']
            if len(logs) != 1 or '/testlogs/' not in logs[0]:
                continue
            uri = unquote(urlsplit(logs[0]).path)
            relative = Path(uri.split('/testlogs/', 1)[1])
            configuration = Path(uri.split('/testlogs/', 1)[0]).name
            rows.append({'identity': {'label': key[0], 'configuration': {'id': key[1]},
                                      'run': key[2], 'shard': key[3], 'attempt': key[4]},
                         'relative': relative, 'configuration': configuration, 'key': key})
        used = set()
        for row in rows:
            key = row['key']
            if self.source.producer is not None:
                name = self.source.producer.event_filename(row, rows, leg.unit, str(leg.leg))
            else:
                package, target = key[0][2:].split(':', 1)
                name = f'bazel-{leg.unit}-{leg.leg}-{package.replace("/", "-")}-{target}.jsonl'
                if sum(other['identity']['label'] == key[0] for other in rows) > 1:
                    leg.gap(f'{key}: legacy post-conversion collapses configuration/run/shard/attempt identity')
            if name in used:
                leg.gap(f'{key}: duplicate/conflicting untimed event filename {name}')
                continue
            used.add(name)
            terminal = None
            tests = Counter()
            try:
                for event in records(artifact / name):
                    if event.get('Package') != leg.go_targets[key[0]]:
                        leg.gap(f'{key}: untimed event has wrong package identity in {name}')
                    if event.get('Action') in ('pass', 'fail', 'skip'):
                        if event.get('Test'):
                            tests[event['Test'], event['Action']] += 1
                        else:
                            if terminal is not None:
                                leg.gap(f'{key}: duplicate untimed package result in {name}')
                            terminal = event['Action']
                if terminal is None:
                    leg.gap(f'{key}: no terminal coverage/result in {name}')
            except (OSError, ValueError) as error:
                leg.gap(f'{key}: missing/invalid untimed coverage/result {name}: {error}')
                continue
            expected = 'pass' if leg.results[key].get('status') == 'PASSED' else 'fail'
            if terminal != expected:
                leg.gap(f'{key}: untimed result conflicts with BEP status')
            live = [ex for ex in self.run.executions if ex.job is leg.job and ex.bazel and
                    (ex.bazel['target'], ex.bazel['configuration'], ex.bazel['run'], ex.bazel['shard'], ex.bazel['attempt']) == key]
            if len(live) == 1:
                outcomes = Counter({(test, action): count for test, entry in live[0].tests.items()
                                    for action, count in entry['occurrences'].items() if action != 'unfinished' and count})
                if outcomes != tests:
                    leg.gap(f'{key}: live and untimed test coverage/results conflict')

    def load_live(self, job):
        api = self.api
        legs = [leg for leg in self.legs if leg.job is job and leg.call['command'] == 'test']
        if job.artifact is None:
            return
        seen, used = {}, set()
        raw_paths = sorted((job.artifact / 'cpu').glob('*.json'))
        for path in raw_paths:
            try:
                row = json.loads(path.read_bytes())
            except (OSError, ValueError):
                self.run.lacks[job.id].append(f'{job.name}: not read: invalid CPU row {path.name}')
                continue
            if not isinstance(row, dict) or 'target' not in row:
                continue
            identity = row.get('id')
            if identity in seen:
                self.run.lacks[job.id].append(f'{job.name}: not read: duplicate/conflicting CPU row id {identity}')
                continue
            seen[identity] = row
            if not isinstance(identity, str) or path.stem != identity or Path(identity).name != identity:
                self.run.lacks[job.id].append(f'{job.name}: not read: CPU row filename/id identity differs: {path.name}')
                continue
            if row.get('parent') or any(str(arg).startswith('-test.list') for arg in row.get('args') or []):
                continue
            matching = [(leg, key) for leg in legs for key in leg.row_result(row, api)]
            if len(matching) != 1:
                self.run.lacks[job.id].append(f'{job.name}: not read: row {identity} has {len(matching)} matching BEP unit/configuration/run/shard/attempt identities')
                continue
            leg, key = matching[0]
            full_key = (leg.unit, leg.leg, *key)
            if full_key in used:
                leg.gap(f'duplicate/conflicting CPU records for {key}')
                continue
            used.add(full_key)
            package = leg.go_targets.get(row.get('target'))
            directory = row.get('package_dir')
            if not package or directory != row['target'][2:].partition(':')[0] or (row.get('import_path') and row['import_path'] != package):
                leg.gap(f'row {identity}: wrong package/source target identity')
                continue
            summary = leg.summaries.get(key[:2]) or {}
            summary_shards = summary.get('shardCount', 0)
            if summary_shards > 1 and (row.get('shard') is None or row.get('shards') is None):
                leg.gap(f'row {identity}: missing sharded execution identity')
            if row.get('shards') is not None and row['shards'] not in ({summary_shards} if summary_shards else {0, 1}):
                leg.gap(f'row {identity}: shard count differs from BEP summary')
            if row.get('attempt') is None and not row.get('attempt_unread'):
                leg.gap(f'row {identity}: missing attempt identity/reason')
            live = row.get('live')
            expected = f'live/{identity}.jsonl'
            if live != expected or not (job.artifact / expected).is_file():
                leg.gap(f'row {identity}: missing live timed events: {row.get("live_unread") or expected}')
                continue
            executions, problems = api.read_event_file(job, job.artifact / live, live, None, live=True)
            self.run.lacks[job.id].extend(problems)
            if len(executions) != 1 or executions[0].package != package:
                leg.gap(f'row {identity}: live events have no one matching package execution')
                continue
            execution = executions[0]
            execution.row = row
            execution.bazel = {'unit': leg.unit, 'leg': leg.leg, 'target': key[0], 'configuration': key[1],
                               'run': key[2], 'shard': key[3], 'attempt': key[4], 'invocation': leg.invocation}
            result = leg.results[key]
            execution.cached = cache_served(result, summary)
            if not all(api.number(row.get(field)) and row[field] >= 0 for field in ('start', 'wall_s', 'user_s', 'sys_s')) or type(row.get('pid')) is not int:
                leg.gap(f'row {identity}: invalid CPU/pid observation')
            if execution.end is not None and api.number(row.get('start')) and api.number(row.get('wall_s')):
                # test2json emits its initial package start just before the binary's start_ns and
                # flushes its final package pass/fail during capture.finish() right after wait4,
                # all strictly inside the enclosing BEP test attempt window.
                attempt_start = api.parse_time(result.get('testAttemptStart'))
                if attempt_start is None and 'testAttemptStartMillisEpoch' in result:
                    try:
                        attempt_start = int(result['testAttemptStartMillisEpoch']) / 1000
                    except (ValueError, TypeError):
                        attempt_start = None
                try:
                    attempt_end = attempt_start + int(result['testAttemptDurationMillis']) / 1000 if attempt_start is not None else None
                except (KeyError, ValueError, TypeError):
                    attempt_end = None
                lo = min(attempt_start - 0.01, row['start'] - api.EPS) if attempt_start is not None else row['start'] - api.EPS
                hi = max(attempt_end + 0.01, row['start'] + row['wall_s'] + api.EPS) if attempt_end is not None else row['start'] + row['wall_s'] + api.EPS
                if execution.start < lo or execution.end > hi or execution.end < row['start'] - api.EPS or execution.start > row['start'] + row['wall_s'] + api.EPS:
                    leg.gap(f'row {identity}: live events lie outside the binary execution window')
            self.run.executions.append(execution)
        for leg in legs:
            for key in leg.results:
                if key[0] in leg.go_targets and (leg.unit, leg.leg, *key) not in used:
                    leg.gap(f'{key}: missing CPU row and live timed events')
        bound = {row.get('live') for row in seen.values()}
        for path in (job.artifact / 'live').glob('*.jsonl'):
            if path.relative_to(job.artifact).as_posix() not in bound:
                self.run.lacks[job.id].append(f'{job.name}: not read: live event file has no CPU row: {path.name}')
        for leg in legs:
            self.untimed(leg)
            self.run.lacks[job.id].extend(gap for gap in leg.gaps if gap not in self.run.lacks[job.id])

    def job_gaps(self, job, users):
        if self.source is None:
            return self.gaps if job.ran else []
        expected, gaps = self.source.native(job, users, self.api)
        executions = [ex for ex in self.run.executions if ex.job is job and ex.end is not None and ex.case is None]
        for package in expected:
            if package in users.dir_of and not any(ex.package == package for ex in executions):
                gaps.append(f'{job.name}: not read: missing native planned package execution {package}')
        legs = [leg for leg in self.legs if leg.job is job]
        if job.artifact is None and (expected or any(leg.go_targets or leg.targets is None for leg in legs)):
            gaps.append(f'{job.name}: not read: missing go-test-events-{job.id} upload evidence ({job.events_status})')
        if (any(ex.package in users.dir_of for ex in executions) or any(leg.go_targets for leg in legs)) and job.plan.postgres_service():
            for server, value in self.api.service_wal(job):
                if isinstance(value, str):
                    gaps.append(f'{job.name}: {server}: {value}')
        return gaps

    def table(self):
        rows = []
        for leg in self.legs:
            targets = leg.targets if leg.targets else [None]
            for target in targets:
                matching = [(key, value) for key, value in leg.results.items() if key[0] == target]
                if not matching:
                    rows.append([leg.job.name, leg.unit, str(leg.leg), target or leg.state,
                                 leg.go_targets.get(target) or 'not read: no Go target metadata', '', '', '', '', leg.state])
                for key, result in matching:
                    cached = cache_served(result, leg.summaries.get((key[0], key[1])) or {})
                    provenance = 'cache-served: not a fresh measurement' if cached else ('uncached execution' if (result.get('executionInfo') or {}).get('strategy') else 'not read: no execution provenance')
                    rows.append([leg.job.name, leg.unit, str(leg.leg), target, leg.go_targets.get(target) or 'not Go',
                                 str(key[1]), str(key[2]), str(key[3]), str(key[4]), provenance])
        return rows
