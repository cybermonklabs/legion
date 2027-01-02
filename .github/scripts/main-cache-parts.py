#!/usr/bin/env python3
"""Divide main-cache.yaml's one selection of targets among the machines that build it.

Usage: main-cache-parts.py divide|build-parts SELECTION DIRECTORY

SELECTION holds one target label a line, or the one line //... for every target. The script writes
DIRECTORY/<part>.txt for each part that has a target and prints those parts as a JSON list, which
is the workflow's matrix. A target belongs to the part that names the deepest directory above its
package. Dispatch layout tests run on layout and multiprocess targets on events, apart from web.
Expand the browser suite e2e_all first so web does not repeat tests assigned to other parts.
The agent-session tests share a job with their control inventory. The launcher's shards, which the build
service cannot run, take the processors of their job's own runner, so they run there too, apart from the
daemon's other tests.
The listener's controls run apart from its other targets, since each compiles and links its own copy
of a large test binary. A selection gives labels and no rule class, so the name tells a control.
The runner-bound tests of .github/scripts/ci-larger-parts.py, the shards that one runner cannot finish,
go to the parts runner-bound-1 to runner-bound-K, dealt as its hosted_parts() deals them. Each job
tests every size of test. build-parts, for disk-cache.yaml,
which builds the parts one after another on one machine and runs no test, puts them all in
runner-bound-1 instead, so that it builds each of their test binaries once.
A target below no named directory belongs to `rest`, so a new package needs no edit here.
It fails, and prints no list, unless the files hold each selected target exactly once.

For //... the targets are //<package>:all for each package that the checkout tracks. Bazel reads
that as one target where a package has a target of the name `all`, so a BUILD file that declares
one with `name`, `exports_files` or `outs` is refused. One that a macro makes is not seen. Bazel
lists the non-manual rules of the web, scripts and listener packages, and of each package of a
runner-bound test, to separate their targets even on a full selection.
"""

import json
import os
import re
import runpy
import subprocess
import sys
from collections import Counter
from pathlib import Path

LARGER = runpy.run_path(str(Path(__file__).with_name('ci-larger-parts.py')))
BOUND = 'runner-bound'

REST = 'rest'
PARTS = {
    'daemon': ('packages/daemon',),
    'sessions': ('packages/daemon/internal/agentsession', 'packages/daemon/internal/launcher',
                 'packages/daemon/internal/runtime'),
    'envoy': ('packages/envoy',),
    'libraries': ('packages/envoy/internal',),
    'scenarios': ('packages/envoy/scripts', 'packages/envoy/loadtest'),
    # The Dispatch packages reached the 3,590 s step limit with 14 tests without a verdict (main
    # 52725167490). So the API and store packages get a runner of their own.
    'api': ('dispatch/internal/api', 'dispatch/internal/store', 'packages/envoy/internal/dispatch/api',
            'packages/envoy/internal/dispatch/store'),
    'dispatch': ('dispatch', 'packages/envoy/internal/dispatch'),
    # A runner's Build and test step has 3,590 s. Together, the commands took 3,016 s to build and
    # left 70 tests without a verdict (main 52712848618), and the server and its telemetry tests
    # left 4 (52703791904). Keep the listener, event jobs and telemetry apart from the server.
    # Main run 52899878578 left 16 tests on clients and 18 on web without a verdict. Telemetry
    # now takes claude-envoy from clients, and events takes the multiprocess suites from web.
    'programs': ('packages/envoy/cmd',),
    'listener': ('packages/envoy/cmd/listener',),
    'events': ('packages/envoy/cmd/event-jobs',),
    'server': ('packages/envoy/cmd/dispatch',),
    'telemetry': ('dispatch/internal/telemetry', 'packages/envoy/internal/dispatch/telemetry', 'packages/claude-envoy'),
    'infra': ('packages/envoy/infra', 'tools/moves/cmd/legion-carry'),
    'clients': ('docs/site', 'packages', 'scripts'),
    'layout': ('packages/design', 'packages/envoy-client', 'packages/pi-envoy', 'packages/proof-editor'),
    'web': ('packages/dispatch',),
}
ALL = r'\bname\s*=\s*[\'"]all[\'"]|\b(?:exports_files\s*\(|outs\s*=)\s*\[[^\]]*[\'"]all[\'"]'
LABEL = re.compile(r'(?:@@?[^/]*)?//([^:]*):[^:]+')
WEB = '//packages/dispatch:'
SCRIPTS = '//scripts:'
LISTENER = '//packages/envoy/cmd/listener:'
# The packages of the runner-bound tests, whose shards a full selection must name one by one.
BOUND_PACKAGES = tuple(sorted({test.partition(':')[0] + ':' for test in LARGER['RUNNER_BOUND']}))
EXPANDED = (WEB, SCRIPTS, LISTENER, *BOUND_PACKAGES)


def part_of(label):
    local = re.sub(r'^@@?//', '//', label)
    if local == SCRIPTS + 'e2e_control_runs':
        return 'sessions'
    if local.startswith(WEB) and re.fullmatch(r'e2e_layout(_shard_[0-9]+)?', local[len(WEB):]):
        return 'layout'
    if local == WEB + 'e2e_multiprocess' or local.startswith(WEB + 'e2e_multiprocess_'):
        return 'events'
    if local.startswith(LISTENER + 'control_'):
        return 'controls'
    package = local.removeprefix('//').partition(':')[0]
    owners = {
        directory: part
        for part, directories in PARTS.items()
        for directory in directories
        if f'{package}/'.startswith(f'{directory}/')
    }
    return owners[max(owners, key=len)] if owners else REST


def package_rules(prefix):
    rows = subprocess.check_output([
        os.environ.get('BAZEL') or 'bazel', 'query', '--package_path=%workspace%', '--nokeep_going',
        '--order_output=no', '--output=streamed_jsonproto', '--proto:output_rule_attrs=tags',
        '--noproto:rule_inputs_and_outputs', prefix + 'all',
    ], text=True)
    labels = set()
    for row in rows.splitlines():
        rule = json.loads(row)['rule']
        label = rule['name']
        if not label.startswith(prefix) or not re.fullmatch(r'[^\s:*]+', label[len(prefix):]) or label == prefix + 'all':
            sys.exit(f'::error::Unexpected rule for {prefix}all: {label!r}')
        tags = [attr for attr in rule.get('attribute', []) if attr['name'] == 'tags']
        if not any('manual' in attr.get('stringListValue', []) for attr in tags):
            labels.add(label)
    if not labels:
        sys.exit(f'::error::Bazel returned no non-manual rules for {prefix}all')
    return labels


def targets(selection):
    lines = selection.read_text().split()
    if lines == ['//...']:
        tracked = subprocess.check_output(
            ['git', 'ls-files', '-z', '--', ':(glob)**/BUILD.bazel', ':(glob)**/BUILD'], text=True
        ).split('\0')[:-1]
        lines = [f'//{path.rpartition("/")[0]}:all' for path in tracked]
    packages = {match[1] for line in lines if (match := re.fullmatch(r'(?:@@?)?//([^:]*):all', line))}
    builds = [Path(package, name) for package in sorted(packages) for name in ('BUILD.bazel', 'BUILD')]
    if named := [str(path) for path in builds if path.is_file() and re.search(ALL, path.read_text())]:
        sys.exit(f'::error::{named}: a target named all hides the rest of its package from //<package>:all')
    selected = set()
    for line in lines:
        if not LABEL.fullmatch(line):
            sys.exit(f'::error::{selection}: {line!r} is no target label')
        local = re.sub(r'^@@?//', '//', line)
        selected.add(local if local.startswith(EXPANDED) else line)
    for prefix in EXPANDED:
        if prefix + 'all' in selected:
            selected.remove(prefix + 'all')
            rules = package_rules(prefix)
            shards = {f'{test}_shard_1' for test in LARGER['RUNNER_BOUND'] if test.startswith(prefix)}
            if missing := sorted(shards - rules):
                sys.exit(f'::error::{prefix}all has no {missing}: correct RUNNER_BOUND in .github/scripts/ci-larger-parts.py')
            selected.update(rules)
    suite = WEB + 'e2e_all'
    if suite in selected:
        tests = subprocess.check_output([
            os.environ.get('BAZEL') or 'bazel', 'query', '--package_path=%workspace%', '--nokeep_going',
            '--strict_test_suite', '--order_output=no', '--output=label', f'tests({suite})',
        ], text=True).splitlines()
        if not tests:
            sys.exit(f'::error::Bazel returned no tests for {suite}')
        selected.remove(suite)
        for label in tests:
            if not label.startswith(WEB) or not re.fullmatch(r'[^\s:*]+', label[len(WEB):]) or label in (suite, WEB + 'all'):
                sys.exit(f'::error::Unexpected test for {suite}: {label!r}')
            selected.add(label)
    return sorted(selected)


def check(selected, directory):
    held = Counter(line for file in directory.glob('*.txt') for line in file.read_text().split())
    problems = [f'{label} is in {held[label]} parts, not 1' for label in selected if held[label] != 1]
    problems += [f'{label} is in a part and not selected' for label in held.keys() - set(selected)]
    if problems:
        sys.exit('\n'.join(f'::error::{directory}: {problem}' for problem in sorted(problems)))


def divide(selection, directory, split_bound=True):
    parts = {}
    selected = targets(selection)
    bound = {label for label in selected if LARGER['bound_test'](label)}
    for label in selected:
        if label not in bound:
            parts.setdefault(part_of(label), []).append(label)
    bound_parts = LARGER['hosted_parts'](bound) if split_bound else [sorted(bound)] if bound else []
    for number, labels in enumerate(bound_parts, 1):
        parts[f'{BOUND}-{number}'] = labels
    directory.mkdir()
    for part, labels in (parts or {REST: []}).items():
        (directory / f'{part}.txt').write_text(''.join(f'{label}\n' for label in labels))
        print(f'{part}: {len(labels)} target patterns', file=sys.stderr)
    check(selected, directory)
    print(json.dumps(sorted(file.stem for file in directory.glob('*.txt'))))


if __name__ == '__main__':
    if len(sys.argv) != 4 or sys.argv[1] not in ('divide', 'build-parts'):
        sys.exit(__doc__)
    divide(Path(sys.argv[2]), Path(sys.argv[3]), split_bound=sys.argv[1] == 'divide')
