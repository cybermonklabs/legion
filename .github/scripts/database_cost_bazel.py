"""Read the selector's saved workload and BEP provenance, separately from live Go timelines.

No Bazel command runs here. The selector's units verb, coverage-list's BEP/configuration
readers and go_legs' native assignments are the producers' own interpretation of the source;
for a pin whose coverage-list predates canonical_go_mode, the reader's own coverage-list reads
the Go mode of its BEP and unit flags (Source.modes).
"""

import ast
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

# The checkout this reader runs from (Source.modes).
READER = Path(__file__).resolve().parents[2]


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
             'tools/go.mod', 'packages/pi-legion/BUILD.bazel', 'packages/pi-legion/package.json',
             'packages/pi-legion/scripts/skill-scenarios/rig.test.ts',
             'packages/pi-legion/scripts/skill-scenarios/label-texts.sh',
             'packages/envoy/internal/dispatch/legionfacts/plans_test.go',
             ':(exclude).github/scripts/testdata', ':(exclude)bazel/testdata']
    done = subprocess.run(['git', '-C', str(root), 'archive', head, '--', *paths], capture_output=True)
    if done.returncode:
        raise ValueError(f'not read: source {head} is unavailable in --repo: ' + done.stderr.decode(errors='replace').strip())
    holder = tempfile.TemporaryDirectory(prefix='database-cost-source-')
    try:
        with tarfile.open(fileobj=io.BytesIO(done.stdout)) as archive:
            # Remember the verified Git archive's format, not a later incomplete extraction.
            holder.pre_k10 = not any(member.name == '.github/scripts/bazel-go-test-events.py'
                                     for member in archive.getmembers())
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
        previous_classes = sys.modules.get('ci_ok_classes')
        try:
            sys.path[:0] = [str(root / 'bazel'), str(root / '.github/scripts')]
            self.patterns = load_module(root / 'bazel/bazel_patterns.py', 'database_cost_patterns')
            sys.modules['bazel_patterns'] = self.patterns
            self.classes = load_module(root / '.github/scripts/ci_ok_classes.py', 'database_cost_classes')
            sys.modules['ci_ok_classes'] = self.classes
            self.coverage = load_module(root / 'bazel/coverage-list.py', 'database_cost_coverage')
            self.router = load_module(root / '.github/scripts/ci_router_outputs.py', 'database_cost_router')
            self.legs = load_module(root / '.github/scripts/go_legs.py', 'database_cost_legs')
            try:
                self.units = self.patterns.read_units(cwd=root)
            except self.patterns.UnitsFailed as error:
                raise ValueError(str(error)) from error
            self.checkout = self.coverage.Checkout(root)
            # The Go mode and BEP readers. A pin's coverage-list from before canonical_go_mode read a
            # canonical command line's tags list (`[memory]`) as one tag named with its brackets, so
            # for such a pin the reader's own decodes the BEP and the pin's expanded unit flags; the
            # pin's .bazelrc and unit flags still say what each leg was to run.
            self.modes = self.coverage
            if not hasattr(self.coverage, 'canonical_go_mode'):
                patterns = load_module(READER / 'bazel/bazel_patterns.py', 'database_cost_reader_patterns')
                sys.modules['bazel_patterns'] = patterns
                self.modes = load_module(READER / 'bazel/coverage-list.py', 'database_cost_reader_modes')
        finally:
            sys.path[:] = previous_path
            if previous_patterns is None:
                sys.modules.pop('bazel_patterns', None)
            else:
                sys.modules['bazel_patterns'] = previous_patterns
            if previous_classes is None:
                sys.modules.pop('ci_ok_classes', None)
            else:
                sys.modules['ci_ok_classes'] = previous_classes

    def variants(self, plan, name):
        """Match the pinned name expression over canonical run shapes and unit leg bounds."""
        matrix = (plan.job.get('strategy') or {}).get('matrix') or {}
        if isinstance(matrix, dict) and all(isinstance(value, list) for value in matrix.values()):
            axes = {key: value for key, value in matrix.items() if key not in ('include', 'exclude')}
            rows = self.router.matrix_rows(axes, matrix.get('include'), matrix.get('exclude'))
        else:
            rows = []
            for entry in self.units.get(plan.suite, {}).values():
                for run in entry['runs']:
                    if run['workflow'] != plan.workflow or run['job'] != plan.job_id:
                        continue
                    unresolved = run['unresolved_matrix']
                    if set(unresolved) - {'leg'}:
                        raise ValueError(f'{name}: unresolved concrete matrix axes: {sorted(unresolved)}')
                    axes = {'leg': list(range(1, entry['legs'] + 1))} if 'leg' in unresolved else {}
                    rows.extend({**run['matrix'], **row} for row in self.router.matrix_rows(axes))
        template = plan.job.get('name', plan.job_id)
        result = []
        for row in rows:
            try:
                shown = self.router.interpolate(template, self.router.Evaluator({'matrix': row}))
            except self.router.Refused as error:
                raise ValueError(f'{name}: unresolved pinned workflow name: {error}') from error
            if str(shown) == name.split(' / ', 1)[-1] and row not in result:
                result.append(row)
        return result

    def calls(self, job):
        """Each unit/configuration of this concrete runner, without a second unit/matrix model.

        Only a unit run with a bazel-test step uploads a BEP artifact, so only such a run needs the
        job's concrete matrix identity: a job with none gives no call and evaluates no name."""
        variants = None
        found = []
        matched = False
        for unit, entry in self.units.get(job.suite, {}).items():
            for run in entry['runs']:
                if run['workflow'] != job.plan.workflow or run['job'] != job.plan.job_id or not run['steps']:
                    continue
                if variants is None:
                    variants = self.variants(job.plan, job.name)
                matching = [row for row in variants
                            if all(str(row.get(key)) == str(value) for key, value in run['matrix'].items())]
                matched = matched or bool(matching)
                for row in matching:
                    for step in run['steps']:
                        call = {**step, 'unit': unit, 'leg': self.leg(job, unit, entry, row, step),
                                'entry': entry, 'run': run}
                        if call not in found:
                            found.append(call)
        if variants is not None and not matched:
            raise ValueError(f'{job.name}: no concrete matrix identity matches the pinned workflow name')
        return found

    def rig_bun_targets(self, leg, file):
        """Read the explicit Bun lanes of the rig's package, not a general BUILD evaluator.

        Only literal lane options and literal srcs or the package's all-test glob are supported.
        The macro must be the reader's canonical macro; its defaults come from that source.
        coverage-list still interprets the manifest command and Bun's path filters."""
        directory = 'packages/pi-legion'
        build = self.repo.text(f'{directory}/BUILD.bazel')
        macro = self.repo.text('bazel/bun/defs.bzl')
        if build is None or any(self.repo.text(path) != (READER / path).read_text()
                                for path in ('bazel/bun/defs.bzl', 'bazel/bun/runner.sh')):
            raise ValueError('missing or unsupported pinned Bun macro/runner source')
        tree = ast.parse(build)
        imports = [node.value for node in tree.body
                   if isinstance(node, ast.Expr) and isinstance(node.value, ast.Call)
                   and isinstance(node.value.func, ast.Name) and node.value.func.id == 'load'
                   and (any(isinstance(arg, ast.Constant) and arg.value == 'bun_test' for arg in node.value.args[1:])
                        or any(item.arg == 'bun_test' for item in node.value.keywords))]
        if (len(imports) != 1 or imports[0].keywords or not imports[0].args
                or ast.literal_eval(imports[0].args[0]) != '//bazel/bun:defs.bzl'
                or any((isinstance(node, ast.Name) and node.id in ('bun_test', 'glob')
                        and isinstance(node.ctx, ast.Store))
                       or (isinstance(node, ast.FunctionDef) and node.name in ('bun_test', 'glob'))
                       for node in ast.walk(tree))):
            raise ValueError('the pinned rig package has no unambiguous canonical bun_test import')
        definition = next(node for node in ast.parse(macro).body
                          if isinstance(node, ast.FunctionDef) and node.name == 'bun_test')
        defaults = dict(zip((arg.arg for arg in definition.args.args[-len(definition.args.defaults):]),
                            definition.args.defaults))
        found = []
        seen = set()
        for node in tree.body:
            if not (isinstance(node, ast.Expr) and isinstance(node.value, ast.Call)
                    and isinstance(node.value.func, ast.Name) and node.value.func.id == 'bun_test'):
                continue
            options = {item.arg: item.value for item in node.value.keywords}
            name = ast.literal_eval(options['name'])
            label = f'//{directory}:{name}'
            if label in seen:
                raise ValueError(f'duplicate pinned Bun lane: {label}')
            seen.add(label)
            if len(options) != len(node.value.keywords):
                raise ValueError(f'{label}: ambiguous pinned Bun lane attributes')
            if label not in (leg.targets or []):
                continue
            if node.value.args or None in options or label not in leg.call['entry']['patterns']:
                raise ValueError(f'{label}: no explicit source-bound Bun lane selection')
            value = lambda key: ast.literal_eval(options.get(key, defaults.get(key)))
            srcs = options['srcs']
            relative = os.path.relpath(file, directory)
            if isinstance(srcs, ast.List):
                declared = relative in ast.literal_eval(srcs)
            elif isinstance(srcs, ast.Call) and isinstance(srcs.func, ast.Name) and srcs.func.id == 'glob':
                excludes = {item.arg: ast.literal_eval(item.value) for item in srcs.keywords}
                if (len(srcs.args) != 1 or ast.literal_eval(srcs.args[0]) != ['**/*.test.ts']
                        or set(excludes) - {'exclude'}
                        or any(re.search(r'[*?\[\]]', item) for item in excludes.get('exclude', []))):
                    raise ValueError(f'{label}: unsupported pinned Bun srcs glob')
                declared = relative.endswith('.test.ts') and relative not in excludes.get('exclude', [])
            else:
                raise ValueError(f'{label}: unsupported pinned Bun srcs declaration')
            workdir = value('directory')
            workdir = directory if workdir is None else workdir or '.'
            script, args = value('script'), value('bun_args')
            command = (['bun', 'run', script] if script else ['bun', 'test']) + args
            words = self.coverage.bun_words(self.checkout, workdir, command)
            if words is None:
                raise ValueError(f'{label}: the pinned manifest command is not a supported Bun test')
            if declared and file in self.coverage.bun_tests(workdir, words, [file]):
                found.append((label, workdir))
        return found

    def leg(self, job, unit, entry, row, step):
        """The leg a call's BEP artifact names: its step's leg, as the units verb evaluated it.

        A leg the verb kept as written, since it reads a runtime-selected axis or input, is
        evaluated under the matrix row the job's name matched, which holds no input. A step with no
        leg, or a units verb that records none, takes the row's leg axis, or 1 for a unit of one leg."""
        given = step.get('leg')
        if given is None:
            leg = row.get('leg')
            if leg is None:
                if entry['legs'] != 1:
                    raise ValueError(f'{job.name}: unresolved leg for unit {unit}')
                return 1
            return int(leg)
        if '${{' in str(given):
            try:
                given = self.router.text_of(self.router.interpolate(given, self.router.Evaluator({'matrix': row})))
            except self.router.Refused as error:
                raise ValueError(f'{job.name}: unresolved leg for unit {unit}: {error}') from error
        try:
            return int(given)
        except ValueError:
            raise ValueError(f'{job.name}: leg {given!r} of unit {unit} is no leg number') from None

    def native(self, job, users, api):
        """The remaining go_legs calls, decoded by go_legs' own placement functions."""
        expected, gaps = [], []
        for step in job.plan.steps():
            script = str(step.get('run') or '')
            if 'go_legs.py' not in script or api.step_state(job.steps, job.plan.steps(), step) == 'skipped':
                continue
            try:
                match = re.search(r'go_legs\.py\s+(\S+)\s+(\S+)\s+', script)
                variants = self.variants(job.plan, job.name)
                if not match or len(variants) != 1 or 'leg' not in variants[0]:
                    gaps.append(f'{job.name}: not read: ambiguous native go_legs module/job/leg identity')
                    continue
                module, native_job = match.groups()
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
                packages = [self.repo.import_path(f'{module}/{package}') for package in assigned]
                if any(package is None for package in packages):
                    raise ValueError('native package assignment has no source import path')
                expected.extend(packages)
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
        self.finished = None
        self.summaries, self.configurations, self.expected_results = {}, {}, set()
        self.results_by_label, self.results_by_group = {}, {}
        self.results_by_execution = {}
        self.producer_rows = None
        self.invocation = None
        self.options = []
        self.state = 'not read: no selection'
        self.read()
        # Later live/CPU gaps do not change which packages the saved selection can run.
        self.selection_gaps = tuple(self.gaps)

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
            self.options, _ = self.source.modes.read_bep(bep)
            seen = {}
            configured_labels = set()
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
                if 'buildFinished' in ids:
                    self.finished = event.get('finished')
                    if not isinstance(self.finished, dict):
                        self.finished = None
                        raise ValueError('BEP buildFinished has no finished object')
                if 'started' in ids:
                    self.invocation = (event.get('started') or {}).get('uuid')
                    command = (event.get('started') or {}).get('command')
                    if command != self.call['command']:
                        self.gap('BEP command differs from source unit command')
                if 'configuration' in ids:
                    self.configurations[ids['configuration'].get('id')] = event.get('configuration') or {}
                if 'targetConfigured' in ids:
                    label = ids['targetConfigured'].get('label')
                    configured_labels.add(label)
                    if (event.get('configured') or {}).get('targetKind') == 'go_test rule':
                        directory = label[2:].partition(':')[0] if isinstance(label, str) and label.startswith('//') else None
                        package = self.source.repo.import_path(directory) if directory else None
                        self.go_targets[label] = package
                        if not package:
                            self.gap(f'{label}: no nearest go.mod/import path')
                if 'testResult' in ids:
                    key = result_key(ids['testResult'])
                    self.results[key] = event['testResult']
                    self.results_by_label.setdefault(key[0], []).append((key, event['testResult']))
                    self.results_by_group.setdefault(key[:2], []).append((key, event['testResult']))
                    self.results_by_execution.setdefault(key[:4], []).append(key)
                if 'testSummary' in ids:
                    data = ids['testSummary']
                    self.summaries[data.get('label'), (data.get('configuration') or {}).get('id')] = event['testSummary']
            if not self.invocation:
                self.gap('BEP has no invocation identity')
            for label in self.targets:
                if label not in configured_labels:
                    self.gap(f'missing planned target metadata/coverage: {label}')
            for key in self.expected_results - self.results.keys():
                self.gap(f'missing planned target result/shard/attempt output: {key}')
            for key in self.results.keys() - self.expected_results:
                self.gap(f'result has no target-completion provenance: {key}')
            self.validate_options()
            self.validate_results()
            if self.source.producer is not None:
                _, self.producer_rows = self.source.producer.results(self.directory)
        except (OSError, ValueError, KeyError, TypeError) as error:
            self.gap(f'invalid BEP evidence: {error}')

    def validate_options(self):
        expected = self.source.checkout.expand(self.call['flags'])
        modes = self.source.modes
        try:
            if modes.go_mode(expected) != modes.canonical_go_mode(self.options):
                self.gap('BEP configuration identity (Go tags/race) differs from the source unit')
        except modes.Failed as error:
            self.gap(f'BEP configuration identity (Go tags/race): {error}')
        if self.call['command'] != 'test':
            return
        # --config=ci reuses test results: each result's own cache provenance (validate_results),
        # not the command line, says whether it is a fresh measurement.
        for flag in self.call['flags']:
            if '${{' in flag or not flag.startswith('--') or flag.startswith('--config='):
                continue
            key = flag.partition('=')[0]
            # These change the actual test workload, not merely the build's tag/race mode.
            if key in ('--test_filter', '--runs_per_test', '--test_sharding_strategy', '--flaky_test_attempts'):
                observed = [word for word in self.options or [] if word.partition('=')[0] == key]
                if not observed or observed[-1] != flag:
                    self.gap(f'BEP workload configuration differs from the source: {flag}')

    def validate_results(self, labels=None):
        if self.call['command'] != 'test':
            return
        for label in self.go_targets if labels is None else labels:
            if label not in self.targets:
                self.gap(f'test target is not in the saved planned workload: {label}')
                continue
            groups = {key[:2] for key, _ in self.results_by_label.get(label, [])}
            if not groups:
                self.gap(f'missing planned target result/summary: {label}')
            for group in groups:
                summary = self.summaries.get(group)
                results = self.results_by_group[group]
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
                        attempts = sorted(key[4] for key in self.results_by_execution.get((*group, run_number, shard), [])
                                          if type(key[4]) is int)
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
        if row.get('unit') != self.unit or str(row.get('leg')) != str(self.leg):
            return []
        producer = self.source.producer
        # The pinned producer may predate these reader seams; every input still comes from its BEP.
        helper = (producer if producer is not None and hasattr(producer, 'row_in_attempt')
                  else api.go_cpu_record.bazel_events)
        finish_us = helper.milliseconds_us((self.finished or {}).get('finishTimeMillis'))
        candidates = []
        for key, result in self.results_by_label.get(row.get('target'), []):
            if (any(not isinstance(value, str) or not value for value in key[:2])
                    or any(type(value) is not int or value < 1 for value in key[2:])):
                continue
            if not helper.valid_attempt_sequence([(other[4], self.results[other])
                                                  for other in self.results_by_execution[key[:4]]]):
                continue
            identity = {'label': key[0], 'configuration': {'id': key[1]},
                        'run': key[2], 'shard': key[3], 'attempt': key[4]}
            later = [other for other in self.results_by_execution[key[:4]] if other[4] > key[4]]
            following = self.results[min(later, key=lambda other: other[4])] if later else None
            try:
                if helper.cpu_identity_matches(row, identity, result) and helper.row_in_attempt(row, result, following, finish_us):
                    candidates.append(key)
            except (ValueError, KeyError, TypeError):
                continue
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
            self.source = run.repo.bazel_source()
        except (OSError, ValueError, RuntimeError, ImportError) as error:
            self.gaps.append(f'not read: canonical Bazel unit inventory: {error}')
            return
        known = set()
        for job in run.jobs:
            if job.skipped:
                continue
            if not job.plan.resolved:
                if job.ran:
                    run.lacks[job.id].append(f'{job.name}: not read: workflow job identity is unresolved at the run source')
                continue
            try:
                calls = self.source.calls(job)
            except ValueError as error:
                run.lacks[job.id].append(f'not read: {error}')
                continue
            known.update((run.into / f"bazel-bep-{job.suite}-{call['unit']}-{call['leg']}").resolve()
                         for call in calls)
            if run.selected is not None and job.name not in run.selected:
                continue
            for call in calls:
                leg = Leg(run, job, call, self.source)
                self.legs.append(leg)
                run.lacks[job.id].extend(leg.gaps)
        try:
            held = {bep.parent.resolve() for _, bep in self.source.coverage.bep_legs(run.into, self.source.units)}
            held.update(path.resolve() for path in run.into.glob('bazel-bep-*') if path.is_dir())
            for path in sorted(held - known):
                self.gaps.append(f'not read: wrong source/unit/runner identity for uploaded {path.name}')
        except self.source.coverage.Failed as error:
            self.gaps.append(f'not read: {error}')

    def bun_report(self, job, file):
        """One fresh source-selected rig result's own XML; never a search of testlogs."""
        try:
            if self.source is None:
                raise ValueError('no canonical Bazel source inventory')
            if job.head_sha != self.run.meta.get('head_sha') or job.run_attempt != self.run.attempt:
                raise ValueError('Bun job source/attempt identity differs from the run')
            applicable = [(leg, label, directory) for leg in self.legs
                          if leg.job is job and leg.call['command'] == 'test'
                          for label, directory in self.source.rig_bun_targets(leg, file)]
            if len(applicable) != 1:
                raise ValueError(f'expected one source-selected rig Bun target, found {len(applicable)}')
            leg, label, directory = applicable[0]
            leg.validate_results([label])
            if leg.gaps:
                raise ValueError('; '.join(dict.fromkeys(leg.gaps)))
            results = leg.results_by_label.get(label, [])
            if len(results) != 1:
                raise ValueError(f'{label}: missing or ambiguous Bun configuration/run/shard/attempt')
            key, result = results[0]
            if key[2:] != (1, 1, 1):
                raise ValueError(f'{key}: no unique single-run unsharded Bun result')
            summary = leg.summaries[key[:2]]
            if (summary.get('overallStatus') != result.get('status')
                    or summary.get('attemptCount', 1) != 1):
                raise ValueError(f'{key}: Bun summary/result identity or status disagrees')
            producer = self.source.producer
            if producer is None:
                raise ValueError(f'{label}: no source-bound test output path reader')
            start = producer.attempt_start_us(result)
            finish = producer.milliseconds_us((leg.finished or {}).get('finishTimeMillis'))
            if (job.work_started is None or job.work_ended is None or start is None or finish is None
                    or start < job.work_started * 1000000 or finish > job.work_ended * 1000000
                    or start >= finish):
                raise ValueError(f'{key}: stale or missing Bun invocation/job execution window')
            outputs = [output for output in result.get('testActionOutput') or []
                       if output.get('name') == 'test.xml']
            if len(outputs) != 1:
                raise ValueError(f'{key}: missing or ambiguous BEP test.xml output')
            configuration, relative = producer.testlogs_path(outputs[0].get('uri', ''))
            target_path = Path(label[2:].replace(':', '/'))
            if (configuration != leg.configurations[key[1]].get('mnemonic')
                    or relative != target_path / 'test.xml'):
                raise ValueError(f'{key}: Bun XML target/configuration path differs from its BEP identity')
            logs = [output for output in result.get('testActionOutput') or [] if output.get('name') == 'test.log']
            if (len(logs) != 1 or producer.testlogs_path(logs[0].get('uri', ''))
                    != (configuration, relative.with_suffix('.log'))):
                raise ValueError(f'{key}: Bun XML/log result paths disagree')
            path = leg.output_path(outputs[0]['uri'])
            if not path.is_file():
                raise ValueError(f'{key}: missing uploaded Bun test.xml')
            return (path, directory, result), []
        except (OSError, ValueError, KeyError, TypeError, AttributeError, SyntaxError, StopIteration) as error:
            return None, [f'{job.name}: not read: Bun report: {error}']

    def untimed(self, leg):
        """Use post-converted files for coverage/results only, never for times or test counts."""
        artifact = leg.job.artifact
        if artifact is None:
            return
        rows = leg.producer_rows
        if rows is None:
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
                             'relative': relative, 'configuration': configuration})
        by_label, live_by_key = {}, {}
        for row in rows:
            by_label.setdefault(row['identity']['label'], []).append(row)
        for execution in self.run.executions:
            if execution.job is leg.job and execution.bazel:
                identity = execution.bazel
                if identity['unit'] == leg.unit and identity['leg'] == leg.leg:
                    key = tuple(identity[field] for field in ('target', 'configuration', 'run', 'shard', 'attempt'))
                    live_by_key.setdefault(key, []).append(execution)
        used = set()
        for row in rows:
            key = result_key(row['identity'])
            if key[0] not in leg.go_targets:
                continue
            # A cache hit's log is an earlier run's, which the action converts to no file; its
            # cache-served gap (validate_results) already names it.
            if cache_served(leg.results[key], {}):
                continue
            if self.source.producer is not None:
                name = self.source.producer.event_filename(row, by_label[key[0]], leg.unit, str(leg.leg))
            else:
                package, target = key[0][2:].split(':', 1)
                name = f'bazel-{leg.unit}-{leg.leg}-{package.replace("/", "-")}-{target}.jsonl'
                if len(by_label[key[0]]) > 1:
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
            live = live_by_key.get(key, [])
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
            gap = api.go_cpu_record.bazel_events.live_window_gap(row, result, execution.start, execution.end, api.EPS)
            if gap:
                leg.gap(f'row {identity}: {gap}')
            self.run.executions.append(execution)
        for leg in legs:
            for key in leg.results:
                # The wrapper does not run on a cache hit; its cache-served gap already names it.
                if (key[0] in leg.go_targets and (leg.unit, leg.leg, *key) not in used
                        and not cache_served(leg.results[key], {})):
                    leg.gap(f'{key}: missing CPU row and live timed events')
        bound = {row.get('live') for row in seen.values()}
        for path in (job.artifact / 'live').glob('*.jsonl'):
            if path.relative_to(job.artifact).as_posix() not in bound:
                self.run.lacks[job.id].append(f'{job.name}: not read: live event file has no CPU row: {path.name}')
        for leg in legs:
            self.untimed(leg)
            self.run.lacks[job.id].extend(gap for gap in leg.gaps if gap not in self.run.lacks[job.id])

    def trial_candidate(self, job, users):
        """The job's evidence applicability: listed, unresolved, candidate, or none.

        Only actual/potential listed executions establish R1 reach. Other test/build work and
        native commands may still be affected through a helper, workflow or service; the cut's
        package/job declaration alone cannot prove those observations irrelevant. Keep that
        uncertainty separate from measured listed-package jobs. No artifact's absence is a
        population claim, and this projection changes no global evidence requirement.
        """
        if self.source is None or not job.plan.resolved:
            return 'unresolved'
        expected, gaps = self.source.native(job, users, self.api)
        if gaps:
            return 'unresolved'
        if any(package in users.dir_of for package in expected):
            return 'listed'
        try:
            calls = self.source.calls(job)
        except ValueError:
            return 'unresolved'
        legs = [leg for leg in self.legs if leg.job is job]
        if len(legs) != len(calls) or any(leg.call not in calls for leg in legs):
            return 'unresolved'
        for leg in legs:
            if leg.targets is None or leg.selection_gaps:
                return 'unresolved'
            if leg.call['command'] != 'test':
                continue
            # Saved listed labels remain potential even with no Go metadata or execution.
            # Conversely, a configured unlisted Go target establishes no R1 membership.
            if (any(label[2:].partition(':')[0] in users.dirs for label in leg.targets)
                    or any(package in users.dir_of for package in leg.go_targets.values())):
                return 'listed'
            if any(package is None for package in leg.go_targets.values()):
                return 'unresolved'
            # Reuse bun_report's source-selected rig lanes and the kept helper's own Go
            # package declaration, not a Bun-only/job-name exception. The actual XML, every
            # package and every batch remain subject to the existing job_evidence refusals.
            if any(label.startswith('//packages/pi-legion:') for label in leg.targets):
                try:
                    rigs = self.source.rig_bun_targets(leg, self.api.RIG_TEST)
                    if rigs and any(package in users.dir_of
                                    for package in self.api.pi_legion_packages(self.source.repo)):
                        return 'listed'
                except (OSError, ValueError, KeyError, TypeError, AttributeError, SyntaxError, StopIteration,
                        self.api.Failure) as error:
                    gap = f'{job.name}: not read: indirect Go rig selection: {error}'
                    if gap not in self.run.lacks[job.id]:
                        self.run.lacks[job.id].append(gap)
                    return 'unresolved'
        # A build label or list command does not prove that no startup/database work could
        # be affected. Retain/refuse any unproved consumer rather than infer cut neutrality.
        if expected or job.plan.has_server() or any(leg.targets for leg in legs):
            return 'candidate'
        if (any(ex.job is job for ex in self.run.executions) or self.run.rows.get(job.id)
                or self.run.spans.get(job.id)):
            return 'candidate'
        if any(isinstance(step.get('run'), str)
               and self.api.step_state(job.steps, job.plan.steps(), step) != 'skipped'
               for step in job.plan.steps()):
            return 'candidate'
        return 'none'

    def job_gaps(self, job, users):
        if self.source is None:
            return self.gaps if job.ran else []
        expected, gaps = self.source.native(job, users, self.api)
        executions = [ex for ex in self.run.executions if ex.job is job and ex.end is not None and ex.case is None]
        for package in expected:
            if package in users.dir_of and not any(ex.package == package for ex in executions):
                gaps.append(f'{job.name}: not read: missing native planned package execution {package}')
        legs = [leg for leg in self.legs if leg.job is job]
        # A job whose every Go target of a listed package is read from its BEP test.xml (the reader's
        # unset_reads, run.test_xml_jobs) lost no evidence its rows need: a target of an unlisted package
        # needs no go test events there.
        if (job.artifact is None and (expected or any(leg.go_targets or leg.targets is None for leg in legs))
                and (expected or job.id not in self.run.test_xml_jobs)):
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
                matching = leg.results_by_label.get(target, [])
                if not matching:
                    rows.append([leg.job.name, leg.unit, str(leg.leg), target or leg.state,
                                 leg.go_targets.get(target) or 'not read: no Go target metadata', '', '', '', '', leg.state])
                for key, result in matching:
                    cached = cache_served(result, leg.summaries.get((key[0], key[1])) or {})
                    provenance = 'cache-served: not a fresh measurement' if cached else ('uncached execution' if (result.get('executionInfo') or {}).get('strategy') else 'not read: no execution provenance')
                    rows.append([leg.job.name, leg.unit, str(leg.leg), target, leg.go_targets.get(target) or 'not Go',
                                 str(key[1]), str(key[2]), str(key[3]), str(key[4]), provenance])
        return rows
