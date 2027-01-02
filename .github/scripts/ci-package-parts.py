"""Route mixed pull requests and check their exact test lists against the native selection.

A run whose plan has the build service's secret (LEGION_RUN_BUILD_SERVICE) has no parts: Build and
test sends its actions to the build service, so ci runs every required test itself. Without the
secret, as on a pull request from a fork or from Dependabot, or when the secret is gone and the
repository variable LEGION_PLAN_PULL_REQUESTS is true, the plan divides a large selection among
package-part jobs as below.

A control of the listener compiles and links its own copy of a large test binary, so together they
take a part of their own. The list of required tests gives labels and no rule class, so a name tells
a control there. The plan has no list and no file contents: it sees the patches that controls apply.

The Dispatch command's memory tests each take the whole runner, so they run one after another. In
the plans that MEMORY_PLANS lists, they and the command's results rules tests have a part of their
own, and neither needs the earlier releases that others of its tests build.

The selector also takes the small tests of packages/dispatch that read a changed file in Bazel's
graph of the comparison base, so a change outside that package can select all of them. The plan
has no Bazel and no graph: where the selector reads the graph and the change does not plan the
layout and web parts itself, the plan adds GRAPH_PARTS, which hold only those tests and split them
as layout and web do. The other tests keep the split that the plan gives without these parts.
"""

import json
import os
from pathlib import Path
import re
import runpy
import sys


WEB = 'packages/dispatch'
ENVOY = 'packages/envoy'
INFRA = ENVOY + '/infra'
SCRIPTS = ENVOY + '/scripts'
PROGRAMS = ENVOY + '/cmd'
CLIENT = 'packages/envoy-client'
HOLD = INFRA + '/writerhold'
API = ENVOY + '/internal/dispatch/api'
BUS = ENVOY + '/internal/bus'
TELEMETRY = ENVOY + '/internal/dispatch/telemetry'
CONTROLS = f'//{PROGRAMS}/listener:control_'
CONTROL_PATCHES = PROGRAMS + '/listener/faults/'
MEMORY = tuple(f'//{PROGRAMS}/dispatchd:{name}' for name in ('dispatch_full_margin_memory_', 'dispatch_memory_', 'results_rules_'))
MEMORY_PLANS = [{*names.split(), 'programs', 'other'} for names in
                ('tools', 'vets', 'tools vets', 'layout web vets', 'layout web tools vets')]
LAYOUT_TESTS = ('//packages/dispatch:e2e_layout_shard_', '//packages/dispatch:e2e_multiprocess_dashboard_')
GRAPH_PARTS = ('graph-layout', 'graph-web')
PARTS = {'layout', 'web', 'scripts', 'infra', 'writer', 'client', 'tools', 'plugins', 'programs', 'api', 'events', 'vets', 'dispatch', 'memory', 'controls', 'other', *GRAPH_PARTS}


def inside(package, root):
    return package == root or package.startswith(root + '/')


def api_code(package):
    return inside(package, API) and not any(inside(package, API + tests) for tests in ('/tests', '/apitest'))


def plan(packages):
    def touches(root):
        return any(inside(package, root) for package in packages)

    dispatch = PROGRAMS + '/dispatchd' in packages
    if dispatch and touches(API) or any(api_code(package) for package in packages):
        packages = packages | {API}
    plugins = {'packages/pi-envoy', 'packages/claude-envoy'} <= packages
    if WEB in packages and not touches(ENVOY):
        if plugins and {'', 'scripts', CLIENT} <= packages:
            return ['layout', 'web', 'plugins', 'other']
        if any(not inside(package, WEB) for package in packages):
            return ['layout', 'web', 'other']
        return ['layout', 'other']
    mixed_scripts = 'scripts' in packages and (dispatch or (plugins and {'packages/daemon', ENVOY} <= packages))
    infra_subpackage = any(package.startswith(INFRA + '/') for package in packages)
    mixed_listener = PROGRAMS + '/listener' in packages and (
        CLIENT in packages and (infra_subpackage or plugins) or infra_subpackage and '' not in packages)
    if not (WEB in packages or SCRIPTS in packages or mixed_scripts or mixed_listener or
            (dispatch and ('' in packages or touches(INFRA) or API in packages))):
        if '' in packages and PROGRAMS + '/listener' in packages:
            return ['tools', 'programs', 'other']
        if {'', 'scripts', API} <= packages:
            return ['tools', 'other']
        cipher_daemon = PROGRAMS + '/cipherd' in packages and touches('packages/daemon')
        if (dispatch and not cipher_daemon and PROGRAMS + '/listener' not in packages and
                {ENVOY, ENVOY + '/internal/dispatch/delivery'} <= packages):
            return ['programs', 'vets', 'other']
        if cipher_daemon:
            return ['tools', 'other']
        if {PROGRAMS + '/listener', CLIENT, BUS} <= packages:
            return ['tools', 'other']
        if dispatch and {PROGRAMS + '/listener', ENVOY + '/internal/dispatch/delivery'} <= packages:
            return ['programs', 'api', 'other']
        if dispatch and {PROGRAMS + '/listener', ENVOY + '/loadtest'} <= packages:
            return ['programs', 'vets', 'other']
        if {PROGRAMS + '/listener', BUS, ENVOY + '/internal/dispatch/delivery'} <= packages:
            return ['programs', 'other']
        if {PROGRAMS + '/listener', ENVOY + '/internal/dispatch/accesslog', ENVOY + '/internal/dispatch/auth'} <= packages:
            return ['programs', 'vets', 'other']
        if plugins and {'', 'scripts', CLIENT, BUS} <= packages:
            return ['plugins', 'other']
        if (CLIENT not in packages and not touches(INFRA) and
                {'packages/daemon', 'packages/daemon/internal/daemon', ENVOY} <= packages):
            return ['vets', 'other']
        if {'', 'packages/daemon/internal/daemon', INFRA + '/gcp'} <= packages:
            return ['tools', 'other']
        if ({ENVOY, ENVOY + '/internal/dispatch/docs', API + '/tests/routes'} <= packages and
                packages & {API + '/tests/' + name for name in ('issues', 'issuelists', 'issuestate', 'closes', 'projects')}):
            return ['api', 'vets', 'other']
        if {CLIENT, API, 'packages/pi-legion'} <= packages:
            return ['client', 'vets', 'other']
        if not dispatch and {'packages/contracts', ENVOY + '/internal/dispatch/text', TELEMETRY} <= packages:
            return ['client', 'tools', 'events', 'vets', 'other']
        return []
    parts = []
    if WEB in packages:
        parts.extend(['layout', 'web'])
    if SCRIPTS in packages:
        parts.append('scripts')
    if infra_subpackage:
        parts.append('infra')
    if touches(HOLD) and any(inside(package, INFRA) and not inside(package, HOLD) for package in packages):
        parts.append('writer')
    if CLIENT in packages:
        parts.append('client')
    if '' in packages or 'scripts' in packages or (dispatch and touches('packages/daemon')):
        parts.append('tools')
    if plugins and ('tools' in parts or mixed_listener):
        parts.append('plugins')
    server = dispatch and (API in packages or ('infra' in parts and ENVOY in packages))
    if (server or mixed_listener or (dispatch and {SCRIPTS, BUS} <= packages) or
            ('tools' in parts and touches(PROGRAMS))):
        parts.append('programs')
    three_commands = dispatch and {PROGRAMS + '/cipherd', PROGRAMS + '/listener'} <= packages
    listener_with_scripts = dispatch and PROGRAMS + '/listener' in packages and parts == ['scripts', 'programs']
    if listener_with_scripts or (API in packages and (three_commands or packages.intersection({SCRIPTS, BUS, TELEMETRY}))):
        parts.append('api')
    if server and BUS in packages and TELEMETRY in packages:
        parts.append('events')
    if ENVOY in packages and (server or (plugins and parts == ['layout', 'web', 'client'])):
        parts.append('vets')
    return parts + ['other'] if parts else []


def assign(label, parts, *, separate_listener, listener_on_tools, share_tools):
    package = label[2:].partition(':')[0]
    if 'dispatch' in parts and package == PROGRAMS + '/dispatchd':
        return 'dispatch'
    if listener_on_tools and package == PROGRAMS + '/listener':
        return 'tools'
    if separate_listener and package == PROGRAMS + '/listener':
        return 'api' if 'api' in parts else 'vets'
    if package in {'', 'scripts'} and set(parts) == {
        'layout', 'web', 'scripts', 'infra', 'tools', 'programs', 'api', 'events', 'vets', 'other',
    }:
        return 'vets'
    if 'layout' in parts and label.startswith(LAYOUT_TESTS):
        return 'layout'
    if 'vets' in parts and label.startswith('//packages/envoy:go_vet_'):
        return 'vets'
    if parts == ['vets', 'other'] and label.startswith('//packages/daemon:go_vet_'):
        return 'vets'
    if 'events' in parts and (inside(package, BUS) or inside(package, TELEMETRY)):
        return 'events'
    if 'client' in parts and 'events' in parts and (
            inside(package, ENVOY + '/loadtest') or inside(package, ENVOY + '/internal/dispatch/store')):
        return 'client'
    for name, root in [('web', WEB), ('scripts', SCRIPTS), ('writer', HOLD), ('infra', INFRA),
                       ('client', CLIENT), ('programs', PROGRAMS), ('api', API)]:
        if name in parts and inside(package, root):
            return name
    if not inside(package, ENVOY):
        if 'plugins' in parts and inside(package, 'packages'):
            return 'plugins'
        if share_tools:
            if package in {'packages/design', 'packages/proof-editor'}:
                return 'layout'
            if inside(package, 'scripts'):
                return 'scripts'
            if package == 'tests/models':
                return 'other'
        if 'tools' in parts:
            return 'tools'
    return 'other'


def divide(labels, parts):
    if not set(parts) <= PARTS or len(set(parts)) != len(parts) or 'other' not in parts:
        sys.exit('Expected distinct parts and a part for the remaining tests.')
    if len(set(labels)) != len(labels):
        sys.exit('Duplicate target in the required selection.')
    separate_listener = ('programs' in parts and ('api' in parts or 'vets' in parts) and
                         any(label.startswith(f'//{PROGRAMS}/dispatchd:') for label in labels))
    rest = [name for name in parts if name not in ('memory', 'controls', *GRAPH_PARTS)]
    share_api = (separate_listener and set(rest) == {'tools', 'programs', 'vets', 'other'} and
                 {ENVOY + '/loadtest', ENVOY + '/internal/dispatch/store'} <=
                 {label[2:].partition(':')[0] for label in labels})
    listener_on_tools = (set(rest) == {'tools', 'other'} and
                         {CLIENT, BUS, API} <= {label[2:].partition(':')[0] for label in labels})
    buckets = {name: [] for name in parts}
    share_tools = (set(rest) == {'layout', 'web', 'scripts', 'tools', 'other'} and
                   any(label.startswith('//tests/models:') for label in labels))
    share_root = share_tools and any(label.startswith('//tools/') for label in labels)
    for label in labels:
        match = re.fullmatch(r'//([a-zA-Z0-9_./+-]*):([^\s:*]+)', label)
        if (not match or '...' in match[1] or match[2] in ('all', 'all-targets') or
                any(segment in ('', '.', '..') for segment in match[1].split('/') if match[1])):
            sys.exit(f'Expected an explicit test label, got {label!r}.')
        if GRAPH_PARTS[0] in parts and inside(match[1], WEB):
            part = GRAPH_PARTS[0] if label.startswith(LAYOUT_TESTS) else GRAPH_PARTS[1]
        elif 'controls' in parts and label.startswith(CONTROLS):
            part = 'controls'
        elif 'memory' in parts and label.startswith(MEMORY):
            part = 'memory'
        elif share_root and label.startswith(('//:ci_', '//:release_')):
            part = 'layout'
        elif share_api and inside(match[1], API):
            part = 'programs'
        else:
            part = assign(label, rest, separate_listener=separate_listener, listener_on_tools=listener_on_tools,
                          share_tools=share_tools)
        buckets[part].append(label)
    return buckets


def planned_parts(base, head):
    if os.environ.get('LEGION_RUN_BUILD_SERVICE') == 'true':
        return []
    selector = runpy.run_path(str(Path(__file__).with_name('ci-required.py')))
    packages, modules, paths, graph = selector['owners'](base, head)
    parts = plan(packages | modules)
    if PROGRAMS + '/dispatchd' in packages and set(parts) in MEMORY_PLANS:
        parts = [*parts[:-1], 'memory', 'other']
    if PROGRAMS + '/listener' in packages and any(
            path.startswith(CONTROL_PATCHES) and path.endswith('.patch') for path in paths):
        if not parts and PROGRAMS + '/dispatchd' in packages:
            parts = ['dispatch', 'controls', 'other']
        else:
            parts = [*parts[:-1], 'controls', 'other']
    if graph and WEB not in packages:
        parts = [*parts[:-1], *GRAPH_PARTS, 'other']
    return parts


def receipt(name, labels):
    return {'part': name, 'labels': labels, 'head': os.environ['TESTED_SHA'],
            'base': os.environ['LEGION_BASE_SHA'], 'run': os.environ['GITHUB_RUN_ID'],
            'attempt': os.environ['GITHUB_RUN_ATTEMPT']}


def check(parts, directory):
    expected = {f"ci-report-part-{os.environ['GITHUB_RUN_ATTEMPT']}-{name}": name for name in parts}
    if {path.name for path in directory.iterdir()} != expected.keys():
        sys.exit(f'Expected exactly these test artifacts: {sorted(expected)}')
    for folder, name in expected.items():
        artifact = directory / folder
        labels = parts[name]
        if json.loads((artifact / 'part.json').read_bytes()) != receipt(name, labels):
            sys.exit(f'{name}: different tests, merge, base or run attempt.')
        if labels:
            output = directory.parent / (folder + '.txt')
            output.write_text(''.join(label + '\n' for label in labels))
            print(folder)


def main():
    command, *args = sys.argv[1:]
    if command == 'plan':
        parts = planned_parts(*args)
        if parts:
            print(json.dumps(parts, separators=(',', ':')))
        return
    if command == 'inventory':
        first = (json.loads(os.environ.get('LEGION_PACKAGE_PARTS') or '[]') or [''])[0]
        mode, part = os.environ.get('LEGION_PACKAGE_TESTS'), os.environ.get('LEGION_PACKAGE_PART', '')
        sys.exit(mode != 'required' or part != first)
    selected = Path(os.environ['RUNNER_TEMP']) / 'affected-targets.txt'
    labels = selected.read_text().splitlines()
    planned = planned_parts(os.environ['LEGION_BASE_SHA'], os.environ['TESTED_SHA'])
    if json.loads(os.environ['LEGION_PACKAGE_PARTS']) != planned:
        sys.exit('The planned package parts do not match the tested merge.')
    parts = divide(labels, planned)
    if command == 'take':
        name = os.environ['LEGION_PACKAGE_PART']
        chunk = parts[name]
        selected.write_text(''.join(label + '\n' for label in chunk))
        Path(os.environ['BEP_DIR']).mkdir(exist_ok=True)
        (Path(os.environ['BEP_DIR']) / 'part.json').write_text(json.dumps(receipt(name, chunk)) + '\n')
        print(f'{name}: {len(chunk)} of {len(labels)} required tests')
    elif command == 'check':
        check(parts, selected.parent / 'package-results')
    else:
        sys.exit('Expected plan, inventory, take or check.')


if __name__ == '__main__':
    main()
