#!/usr/bin/env python3
"""From the tested checkout, set GITHUB_WORKSPACE to the base checkout and run its ci-required.py BASE_SHA TESTED_SHA [required|larger]."""

import json
import os
import re
import runpy
import signal
import stat
import subprocess
import sys
import tempfile
from contextlib import chdir
from pathlib import Path, PurePosixPath

sys.dont_write_bytecode = True

VETS = {
    'packages/daemon': ('go_vet_darwin', 'go_vet_e2e'),
    'packages/envoy': ('go_vet_darwin', 'go_vet_linux'),
    'packages/envoy/infra': ('go_vet_darwin', 'go_vet_live'),
}

NATIVE_VETS = {
    'tools': 'go1.27.3',
    'scripts/nats-census': 'go1.27.3',
    'scripts/red-at-base': 'go1.27.3',
    'packages/envoy/alerts/check': 'go1.27.3',
    'packages/envoy/infra/frontdoor-tailscale/servetest': 'go1.27.4',
}

CHANGELOG_LIST = Path(__file__).absolute().parents[1] / 'changelog-packages'
CHANGELOG_PACKAGES = CHANGELOG_LIST.read_text().split() if CHANGELOG_LIST.is_file() else []
CHANGELOG_ENTRY = re.compile(r'(.+)/\.changes/unreleased/[^/]+\.yaml')
CHANGELOG_TEST = '//:changelog_fragments_test'

DEMOTION_EXCEPTIONS = set()

DISPATCH = 'packages/envoy/internal/dispatch'
FENCE = DISPATCH + '/legion/fencemodel'
OUTBOX = DISPATCH + '/outbox'
FENCE_INPUTS = {FENCE, 'tests/models', *(DISPATCH + '/' + name for name in (
    'legion', 'api', 'api/apicode', 'store', 'processes',
))}
PUBLISH_ORDER = {
    'formal_model_publish_order', 'formal_model_publish_order_small', 'formal_model_publish_order_release',
    'formal_model_publish_order_handover', 'formal_model_publish_order_typecheck', 'outbox_publish_order_model_test',
}

KNOWN_FAILURES = {
    '//packages/claude-envoy:bun_test',
    '//packages/claude-envoy:bun_test_codex_working_copy',
    '//packages/daemon/cmd/legion:codex_child_shell_test',
    '//packages/daemon/internal/core/workflow:workflow_test',
    '//packages/daemon/internal/runtime/sandbox:sandbox_retained_role_init_test',
    '//packages/dispatch:e2e_cross_build_previous_store',
    '//packages/dispatch:stub_recordings_test',
    '//packages/envoy-client:bun_test_dispatch',
    '//packages/envoy/internal/dispatch/delivery:delivery_test_shard_13',
    '//packages/envoy/internal/dispatch/workflowstore:control_composed_workflows_live_manager',
    '//packages/pi-legion:bun_test_controller_p0_api_fields',
    '//scripts:bun_test_e2e_guide_links',
    '//scripts:parent_waits_held_boot_listing_test',
    '//scripts:parent_waits_held_boot_test',
    '//scripts:parent_waits_held_retry_test',
    '//scripts:parent_waits_released_and_closed_test',
    '//scripts:parent_waits_reopen_before_close_echo_test',
    '//scripts:parent_waits_restart_caught_up_listing_test',
    '//scripts:parent_waits_restart_histories_test',
    '//scripts:parent_waits_restart_late_testing_echo_test',
    '//scripts:parent_waits_retry_echo_test',
    '//scripts:parent_waits_retry_person_test',
    '//scripts:parent_waits_testing_echoes_test',
    '//scripts:sub_architect_test',
    '//scripts:verification_results_attribution_test',
    '//scripts:verification_results_bases_test',
    '//scripts:verification_results_quoted_evidence_test',
    '//scripts/e2e/lib:bun_test_start_settings_checkout',
    '//scripts/e2e/lib:typecheck',
}


def git(*args):
    return subprocess.check_output(['git', *args]).decode('utf-8', 'surrogateescape')


def tree_files(commit):
    definitions, paths = {}, {}
    for entry in git('ls-tree', '-rtz', '--full-tree', commit).split('\0')[:-1]:
        metadata, _, path = entry.partition('\t')
        paths[path] = metadata.split()[0]
        directory, _, name = path.rpartition('/')
        if name in ('BUILD', 'BUILD.bazel') and paths[path] != '040000':
            definitions[directory] = paths[path]
    return definitions, paths


def changed_inputs(base, head):
    if not all(re.fullmatch('[0-9a-f]{40}', revision) for revision in (base, head)):
        sys.exit('Expected two full commit hashes')
    if git('rev-parse', 'HEAD').strip() != head:
        sys.exit('The checkout does not match the tested commit')
    files = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    before, old_paths = tree_files(base)
    after, paths = tree_files(head)
    packages, modules, native = set(), set(), set()
    entries = False
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        entry = CHANGELOG_ENTRY.fullmatch(path)
        modes = {tree[path] for tree in (old_paths, paths) if path in tree}
        if entry and entry[1] in CHANGELOG_PACKAGES and modes <= {'100644', '100755'}:
            entries = True
            continue
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = PurePosixPath(path).name in ('BUILD', 'BUILD.bazel')
        for tree in ([after] if status == 'A' and not boundary else [before, after]):
            package = next((parent for parent in parents if parent in tree), None)
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
                sys.exit(f'Cannot query package {package!r} safely')
            packages.add(package)
        if module := next((parent for parent in parents if parent in VETS), None):
            modules.add(module)
        tree = old_paths if status == 'D' else paths
        for parent in parents:
            if parent in NATIVE_VETS or str(PurePosixPath(parent, 'go.mod')) in tree:
                native.add(parent)
                break
    return packages & before.keys(), packages & after.keys(), modules, native, paths, before, after, entries


def owners(base, head):
    return changed_inputs(base, head)[:5]


def model_targets(changed, definitions):
    targets = {}
    if changed & FENCE_INPUTS:
        targets[FENCE] = {'formal_model_dispatch_fence'}
    if 'tests/models' in changed or any(name == OUTBOX or name.startswith(OUTBOX + '/') for name in changed):
        targets[OUTBOX] = PUBLISH_ORDER
    for package in targets.keys() & definitions.keys():
        if definitions[package] not in ('100644', '100755'):
            sys.exit(f'No regular BUILD file for model package {package!r}')
    return {f'//{package}:{target}' for package in targets.keys() & definitions.keys() for target in targets[package]}


def vet_status_pipe():
    value = os.environ.pop('LEGION_VET_STATUS_FD', None)
    if value is None:
        return None
    descriptor = int(value)
    if descriptor < 3 or not stat.S_ISFIFO(os.fstat(descriptor).st_mode):
        sys.exit('LEGION_VET_STATUS_FD must name a separate pipe')
    os.set_inheritable(descriptor, False)
    return descriptor


def vet_native_modules(modules, paths, status_pipe):
    for module in sorted(modules):
        directory = Path(module)
        if module in VETS or module == 'packages/daemon/stockgit' or 'testdata' in directory.parts:
            continue
        if module not in NATIVE_VETS:
            prefix = f'{module}/' if module else ''
            if any(path.startswith(prefix) and path.endswith('.go') for path in paths):
                sys.exit(f'Go module {module!r} needs vet coverage in the base selector first')
            continue
        manifest = directory / 'go.mod'
        for part in (*reversed(manifest.parents), manifest, directory / 'go.sum'):
            if part.is_symlink():
                sys.exit(f'Symlink in native vet path: {part}')
        if module not in paths:
            print(f'Removed Go module: {module}', file=sys.stderr)
            continue
        if paths.get(str(manifest)) not in ('100644', '100755') or not manifest.is_file():
            sys.exit(f'Expected a regular tracked {manifest} for native vet')
        env = dict(os.environ, GOWORK='off', GOENV='off', GOTOOLCHAIN=NATIVE_VETS[module])
        for action in ('list', 'vet'):
            command = ['go', action, '-mod=readonly', './...']
            print(f'{module} ({NATIVE_VETS[module]}): {" ".join(command)}', file=sys.stderr)
            result = subprocess.run(command, cwd=module, env=env, stdout=subprocess.PIPE)
            sys.stderr.buffer.write(result.stdout)
            if result.returncode:
                if status_pipe is not None and result.returncode > 0:
                    failure = {'module': module or '.', 'stage': action, 'exit': result.returncode}
                    try:
                        os.write(status_pipe, (json.dumps(failure) + '\n').encode())
                    except OSError as error:
                        print(f'Cannot report the failed Go check: {error}', file=sys.stderr)
                sys.exit(f'go {action} failed in {module} (exit {result.returncode})')
            if action == 'list' and not result.stdout.strip():
                sys.exit(f'go list found no packages in {module}')


def query_labels(packages, mode, *, cwd=None, models=(), extra_test=None, loads=()):
    changed = packages
    packages = packages | set(loads) | {label[2:].partition(':')[0] for label in models}
    patterns = [f'//{package}:*' for package in sorted(packages)]
    if extra_test is not None:
        patterns.append(extra_test)
    if not patterns:
        return set()
    if mode == 'rules':
        rules = 'kind(".* rule$", $pool)'
    else:
        sizes = '^small$' if mode == 'required' else '^(medium|large|enormous)$'
        rules = f'attr(size, "{sizes}", kind(".*_test rule$", $pool))'
    query = f'let pool = set({" ".join(patterns)}) in {rules} ' + r'union filter(":BUILD(\.bazel)?$", $pool)'
    base_bazel = os.environ.get('LEGION_TARGET_BAZEL') if cwd else None
    rows = subprocess.check_output([
        base_bazel or os.environ.get('BAZEL') or 'bazel', 'query', '--package_path=%workspace%', '--nokeep_going',
        '--order_output=no', '--output=streamed_jsonproto', '--proto:output_rule_attrs=tags',
        '--noproto:rule_inputs_and_outputs', query,
    ], cwd=cwd, text=True)
    loaded, labels = set(), set()
    for row in rows.splitlines():
        entry = json.loads(row)
        rule = entry.get('rule')
        label = (rule or entry['sourceFile'])['name']
        package, _, target = label.removeprefix('//').partition(':')
        if (not label.startswith('//') or (package not in packages and label != extra_test)
                or not re.fullmatch(r'[^\s:*]+', target)):
            sys.exit(f'Unexpected Bazel result: {row!r}')
        if entry['type'] == 'SOURCE_FILE' and target in ('BUILD', 'BUILD.bazel'):
            loaded.add(package)
        elif entry['type'] == 'RULE' and mode == 'rules':
            labels.add(label)
        elif entry['type'] == 'RULE' and rule['ruleClass'].endswith('_test'):
            tags = [attr for attr in rule.get('attribute', []) if attr['name'] == 'tags']
            if (package in changed or label in models or label == extra_test) and not any(
                'manual' in attr.get('stringListValue', []) for attr in tags
            ):
                labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    return labels


def base_loaders(base, head, workspace):
    paths = git('diff', '--name-status', '--no-renames', '-z', base, head, '--', ':(glob)**/*.bzl')
    if not paths:
        return set()
    fields = iter(paths.split('\0')[:-1])
    changes = {path: status for status, path in zip(fields, fields, strict=True)}
    touched = runpy.run_path(str(Path(workspace) / 'bazel/bazel_patterns.py'))['touched_packages']
    with chdir(workspace):
        loaders = {pkg.as_posix() if pkg.parts else '' for pkg in touched(changes)}
    for package in loaders:
        if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
            sys.exit(f'Cannot query package {package!r} safely')
    return loaders


def base_tests(base, head, packages, models):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    loads = base_loaders(base, head, workspace) if os.environ.get('LEGION_REQUIRED_RECOVERY_FILE') else set()
    previous = query_labels(packages, 'required', cwd=workspace, models=models, loads=loads)
    return previous - KNOWN_FAILURES, loads


def required_graph_tests(graph, labels):
    return {label for label in graph.tests() if label in labels
            and graph.values(label, 'size') == ('small',)
            and 'manual' not in graph.values(label, 'tags')}


def recover_required_tests(base, head, packages, models, failure):
    workspace = Path(os.environ['GITHUB_WORKSPACE'])
    marker = os.environ.get('LEGION_REQUIRED_RECOVERY_FILE')
    if not marker or failure.returncode != 7:
        raise failure
    if git('rev-parse', 'HEAD', f'{head}^1').splitlines() != [head, base]:
        raise failure

    sys.path.insert(0, str(workspace / 'bazel'))
    from size_ratchet import base_graph
    from bazel_patterns import RuleGraph

    def interrupted(signum, _frame):
        raise SystemExit(128 + signum)

    handler = signal.signal(signal.SIGTERM, interrupted)
    head_bazel = os.environ.get('BAZEL')
    try:
        os.environ['BAZEL'] = os.environ.get('LEGION_TARGET_BAZEL') or head_bazel or 'bazel'
        with tempfile.TemporaryDirectory(prefix='required-base-') as scratch:
            previous_graph = base_graph(base, Path(scratch))
    finally:
        if head_bazel is None:
            os.environ.pop('BAZEL', None)
        else:
            os.environ['BAZEL'] = head_bazel
        signal.signal(signal.SIGTERM, handler)
    if not previous_graph.unloaded:
        raise failure

    candidate_graph = RuleGraph.load()
    previous = required_graph_tests(previous_graph, {
        label for label in previous_graph.rules
        if label[2:].partition(':')[0] in packages or label in models
    })
    affected = set()
    for graph in (previous_graph, candidate_graph):
        roots = {label for label in graph.dependencies.keys() | graph.dependents.keys()
                 if label.partition(':')[0] in previous_graph.unloaded}
        affected.update(graph.closure(roots, graph.dependents))
    print(f"Recovered required selection at {base}: {', '.join(sorted(previous_graph.unloaded))}",
          file=sys.stderr)
    return previous - KNOWN_FAILURES, required_graph_tests(candidate_graph, affected), Path(marker)


def check_demotions(missing, packages):
    affected = {label[2:].partition(':')[0] for label in missing}
    present = query_labels(affected & packages, 'rules')
    for label in sorted(missing - present):
        print(f'Removed or renamed required test: {label}', file=sys.stderr)
    for label in sorted(missing & present & DEMOTION_EXCEPTIONS):
        print(f'Approved change to required test: {label}', file=sys.stderr)
    demoted = (missing & present) - DEMOTION_EXCEPTIONS
    if demoted:
        for label in sorted(demoted):
            print(f'Required test is no longer small and nonmanual: {label}', file=sys.stderr)
        sys.exit('For an intentional change, first get an exception for the exact label in DEMOTION_EXCEPTIONS '
                 'approved and merged separately on main. Or keep a small nonmanual test at that label '
                 'and add larger coverage at another label.')


def workspace_changed(base, head):
    return bool(git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--',
                    'go.work', 'go.work.sum', ':(glob)**/go.mod', ':(glob)**/go.sum',
                    'packages/daemon/docker/worker.Dockerfile'))


def select(base, head, mode='required'):
    status_pipe = vet_status_pipe()
    before, packages, modules, native, paths, old_tree, new_tree, entries = changed_inputs(base, head)
    models, previous = set(), set()
    restored = set()
    loads = set()
    recovery_marker = None
    if mode == 'required':
        changed = before | packages
        models = model_targets(changed, new_tree)
        old_models = model_targets(changed, old_tree)
        try:
            previous, loads = base_tests(base, head, before, old_models)
        except subprocess.CalledProcessError as failure:
            previous, restored, recovery_marker = recover_required_tests(base, head, before, old_models, failure)
    guard = '//bazel/go:check_go_work_sum' if workspace_changed(base, head) else None
    labels = query_labels(packages, mode, models=models, extra_test=guard, loads=loads & new_tree.keys()) | restored
    for package in sorted(packages):
        print(f'Changed package: //{package}', file=sys.stderr)
    if mode == 'required':
        check_demotions(previous - labels, new_tree.keys())
        vet_native_modules(native, paths, status_pipe)
        for label in sorted(labels & KNOWN_FAILURES):
            print(f'Omitted from required check (fails on main): {label}', file=sys.stderr)
        labels -= KNOWN_FAILURES
        for module in sorted(modules):
            print(f'Changed module: //{module}', file=sys.stderr)
            labels.update(f'//{module}:{vet}' for vet in VETS[module])
        if entries:
            print('Changed changelog entries', file=sys.stderr)
            labels.add(CHANGELOG_TEST)
    print(f'{mode.capitalize()}: {len(labels)} targets', file=sys.stderr)
    if recovery_marker is not None:
        with recovery_marker.open('x') as output:
            output.write(f'{base} {head}\n')
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger')):
        sys.exit(__doc__)
    select(*sys.argv[1:])
