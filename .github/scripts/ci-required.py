#!/usr/bin/env python3
"""From the tested checkout, set GITHUB_WORKSPACE to the base checkout and run its ci-required.py BASE_SHA TESTED_SHA [required|larger]."""

import ast
import json
import os
import posixpath
import re
import stat
import subprocess
import sys
from pathlib import Path, PurePosixPath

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
    '//packages/daemon/internal/core/workflow:workflow_test',
    '//packages/dispatch:e2e_cross_build_previous_store',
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
    '//scripts/e2e/lib:bun_test_start_settings_checkout',
}


def git(*args):
    return subprocess.check_output(['git', *args]).decode('utf-8', 'surrogateescape')


def repository_file(commit, paths, path):
    if path not in paths:
        return ''
    if paths[path] not in ('100644', '100755'):
        sys.exit(f'Expected a regular {path} in {commit}')
    return git('show', f'{commit}:{path}')


def repo_ignore_patterns(text):
    calls = [node for node in ast.walk(ast.parse(text, filename='REPO.bazel'))
             if isinstance(node, ast.Call) and isinstance(node.func, ast.Name)
             and node.func.id == 'ignore_directories']
    if not calls:
        return []
    if len(calls) != 1 or len(calls[0].args) != 1 or calls[0].keywords:
        sys.exit('Expected one literal ignore_directories list in REPO.bazel')
    try:
        patterns = ast.literal_eval(calls[0].args[0])
    except (ValueError, SyntaxError):
        sys.exit('Expected one literal ignore_directories list in REPO.bazel')
    if not isinstance(patterns, list) or not all(isinstance(pattern, str) for pattern in patterns):
        sys.exit('Expected a list of directory patterns in REPO.bazel')
    return patterns


def bazel_directory_segment(pattern):
    match = re.escape(pattern.replace('(', '').replace(')', '')).replace(r'\?', '.')
    return re.compile(match if pattern.startswith('.') else r'(?!\.)' + match)


def ignored_directories(commit, paths):
    """Read literal prefixes and the recursive basename patterns used in this workspace."""
    prefixes, repo_prefixes, basenames = set(), [], []
    bazelignore = repository_file(commit, paths, '.bazelignore')
    for line in bazelignore.replace('\r\n', '\n').replace('\r', '\n').split('\n'):
        if line and not line.startswith('#'):
            if line.startswith('/') or '\0' in line:
                sys.exit(f'Invalid directory in .bazelignore: {line!r}')
            prefixes.add(PurePosixPath(posixpath.normpath(line)))
    repo = repository_file(commit, paths, 'REPO.bazel')
    for pattern in repo_ignore_patterns(repo):
        basename = pattern.removeprefix('**/')
        if basename != pattern and basename and not re.search('[/*]', basename):
            basenames.append(bazel_directory_segment(basename))
        elif not any(symbol in pattern for symbol in '*?[') and not any(
            part in ('', '.', '..') for part in pattern.split('/')
        ):
            repo_prefixes.append(tuple(bazel_directory_segment(part) for part in pattern.split('/')))
        else:
            sys.exit(f'Unsupported ignore_directories pattern in REPO.bazel: {pattern!r}')

    def ignored(directory):
        parts = directory.parts
        return (any(parent in prefixes for parent in (directory, *directory.parents))
                or any(len(prefix) <= len(parts) and all(
                    segment.fullmatch(part) for segment, part in zip(prefix, parts)
                ) for prefix in repo_prefixes)
                or any(pattern.fullmatch(part) for pattern in basenames for part in parts))

    return ignored


def tree_files(commit):
    definitions, paths = {}, {}
    for entry in git('ls-tree', '-rtz', '--full-tree', commit).split('\0')[:-1]:
        metadata, _, path = entry.partition('\t')
        paths[path] = metadata.split()[0]
        directory, _, name = path.rpartition('/')
        if name in ('BUILD', 'BUILD.bazel') and paths[path] != '040000':
            definitions[directory] = paths[path]
    ignored = ignored_directories(commit, paths)
    definitions = {directory: mode for directory, mode in definitions.items()
                   if not ignored(PurePosixPath(directory))}
    return definitions, paths, ignored


def changed_inputs(base, head):
    if not all(re.fullmatch('[0-9a-f]{40}', revision) for revision in (base, head)):
        sys.exit('Expected two full commit hashes')
    if git('rev-parse', 'HEAD').strip() != head:
        sys.exit('The checkout does not match the tested commit')
    files = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    before, old_paths, old_ignored = tree_files(base)
    after, paths, new_ignored = tree_files(head)
    packages, modules, native = set(), set(), set()
    entries = False
    build_changed = False
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        changed = PurePosixPath(path)
        boundary = changed.name in ('BUILD', 'BUILD.bazel')
        revisions = [(after, new_ignored)] if status == 'A' and not boundary else [
            (before, old_ignored), (after, new_ignored),
        ]
        package_trees = [tree for tree, ignored in revisions if not ignored(changed.parent)]
        if not package_trees:
            continue
        entry = CHANGELOG_ENTRY.fullmatch(path)
        modes = {tree[path] for tree in (old_paths, paths) if path in tree}
        if entry and entry[1] in CHANGELOG_PACKAGES and modes <= {'100644', '100755'}:
            entries = True
            continue
        parents = [parent.as_posix() if parent.parts else '' for parent in changed.parents]
        build_changed |= boundary
        for tree in package_trees:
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
    return packages & before.keys(), packages & after.keys(), modules, native, paths, before, after, entries, build_changed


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


def query_labels(packages, mode, *, cwd=None, models=(), extra_test=None, gazelle=False):
    changed = packages
    packages = packages | {label[2:].partition(':')[0] for label in models}
    patterns = [f'//{package}:*' for package in sorted(packages)]
    if extra_test is not None:
        patterns.append(extra_test)
    if not patterns and not gazelle:
        return set()
    pool = f'set({" ".join(patterns)})'
    gazelle_rule = 'workspace_gazelle_test'
    if gazelle:
        pool += f' union kind("^{gazelle_rule} rule$", //:*)'
    if mode == 'rules':
        rules = 'kind(".* rule$", $pool)'
    else:
        sizes = '^small$' if mode == 'required' else '^(medium|large|enormous)$'
        rules = f'attr(size, "{sizes}", kind(".*_test rule$", $pool))'
    query = f'let pool = {pool} in {rules} ' + r'union filter(":BUILD(\.bazel)?$", $pool)'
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
        extra = label == extra_test or (
            gazelle and package == '' and rule is not None and rule['ruleClass'] == gazelle_rule
        )
        if (not label.startswith('//') or (package not in packages and not extra)
                or not re.fullmatch(r'[^\s:*]+', target)):
            sys.exit(f'Unexpected Bazel result: {row!r}')
        if entry['type'] == 'SOURCE_FILE' and target in ('BUILD', 'BUILD.bazel'):
            loaded.add(package)
        elif entry['type'] == 'RULE' and mode == 'rules':
            labels.add(label)
        elif entry['type'] == 'RULE' and rule['ruleClass'].endswith('_test'):
            tags = [attr for attr in rule.get('attribute', []) if attr['name'] == 'tags']
            if (package in changed or label in models or extra) and not any(
                'manual' in attr.get('stringListValue', []) for attr in tags
            ):
                labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    return labels


def base_tests(base, packages, models, gazelle):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    return query_labels(packages, 'required', cwd=workspace, models=models, gazelle=gazelle) - KNOWN_FAILURES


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
    before, packages, modules, native, paths, old_tree, new_tree, entries, build_changed = changed_inputs(base, head)
    models, previous = set(), set()
    gazelle = mode == 'required' and build_changed
    if mode == 'required':
        changed = before | packages
        models = model_targets(changed, new_tree)
        previous = base_tests(base, before, model_targets(changed, old_tree), gazelle)
    guard = '//bazel/go:check_go_work_sum' if workspace_changed(base, head) else None
    labels = query_labels(packages, mode, models=models, extra_test=guard, gazelle=gazelle)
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
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger')):
        sys.exit(__doc__)
    select(*sys.argv[1:])
