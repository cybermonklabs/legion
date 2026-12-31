#!/usr/bin/env python3
"""From the tested checkout, set GITHUB_WORKSPACE to the base checkout and run its ci-required.py BASE_SHA TESTED_SHA [required|larger]."""

import json
import os
import re
import runpy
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
    'packages/atefake': 'go1.27.3',
    'packages/envoy/alerts/check': 'go1.27.3',
    'packages/envoy/infra/frontdoor-tailscale/servetest': 'go1.27.4',
}

# Trees of a module at the repository's root whose Go files no vet here reads.
ROOT_WITHOUT_VETS = {
    'bazel',  # //bazel/go:nogo vets its programs where Bazel compiles them
    'packages/envoy-client/test/fixtures',  # packages with planted failures, whose reports are the fixtures
    'packages/pi-legion/scripts/skill-scenarios',  # programs that a scenario builds in a repository it prepares
    'scripts/e2e/lib',  # single-file programs that a live test builds in another tree
}

CHANGELOG_LIST = Path(__file__).absolute().parents[1] / 'changelog-packages'
CHANGELOG_PACKAGES = CHANGELOG_LIST.read_text().split() if CHANGELOG_LIST.is_file() else []
CHANGELOG_ENTRY = re.compile(r'(.+)/\.changes/unreleased/[^/]+\.yaml')
CHANGELOG_TEST = '//:changelog_fragments_test'
GAZELLE_TEST = '//:gazelle_test'

GUIDES = {
    'AGENTS.md', 'CONTRIBUTING.md', 'docs/kubernetes.md', 'docs/testing.md', 'scripts/e2e/README.md',
    'packages/envoy/AGENTS.md', 'packages/envoy/cmd/dispatch/README.md',
}
GUIDE_DIRS = {'docs/kubernetes', 'docs/rollbacks', 'docs/testing', 'docs/site/src/content/docs/dispatch/server'}

DESIGN_ROOTS = ('packages/dispatch/web/src/', 'packages/proof-editor/src/')
DESIGN_CONFIGS = {'.gitignore', '.ignore', 'biome.json', 'biome.jsonc', 'biome.design.jsonc'}

BROKER_DECLARATION_PACKAGES = {
    '', 'bazel/bun', 'bazel/go', 'bazel/nats', 'bazel/patches', 'bazel/postgres', 'bazel/sh', 'bazel/tools',
    'packages/daemon/internal/daemon', 'packages/daemon/internal/fixturegit',
    'packages/daemon/internal/runtime/sandbox', 'packages/dispatch-client', 'packages/envoy/cmd/dispatch',
    'packages/envoy/internal/cipher/api', 'packages/envoy/scripts', 'packages/envoy/testcheckout',
    'plugins/pi-dispatch', 'scripts', 'scripts/e2e/lib',
}

GAZELLE_INPUTS = (
    '.bazelignore', '.bazelrc', 'REPO.bazel', 'WORKSPACE', 'WORKSPACE.bazel', 'go.work',
    *(':(glob)**/' + name for name in (
        '*MODULE.bazel', '*.bzl', 'gazelle*.patch', 'rules_go*.patch', 'default.pgo', 'go.mod', 'go.sum', '*.proto',
        '*.[chsSm]', '*.cc', '*.cpp', '*.cxx', '*.hh', '*.hpp', '*.hxx', '*.mm',
    )),
)

DEMOTION_EXCEPTIONS = set()

DAEMON_LIVE_PROOFS = {
    '//scripts:child_adoption_test',
    '//scripts:composed_workflows_test',
}
# Package label syntax from Bazel's LabelValidator.
BAZEL_PACKAGE_NAME = re.compile(r"""[A-Za-z0-9 !"#$%&'()*+,\-./;<=>?@\[\]^_`{|}~]*""")

DISPATCH = 'packages/envoy/internal/dispatch'
NOTE_CHECK = f'//{DISPATCH}/architecture/notes:notes_front_matter_test'
FENCE = DISPATCH + '/legion/fencemodel'
OUTBOX = DISPATCH + '/outbox'
FENCE_INPUTS = {FENCE, 'tests/models', *(DISPATCH + '/' + name for name in (
    'legion', 'api', 'api/apicode', 'api/core', 'store', 'processes',
))}
PUBLISH_ORDER = {
    'formal_model_publish_order', 'formal_model_publish_order_small', 'formal_model_publish_order_release',
    'formal_model_publish_order_handover', 'formal_model_publish_order_typecheck', 'outbox_publish_order_model_test',
}
# docs/site/cipher_reference.bzl reads the broker's Go sources, all under packages/envoy, and cipher-refgen stops on
# one it cannot describe, such as a setting with no comment. A change there selects the small checks that run it.
BROKER_TREE = 'packages/envoy'
BROKER_PACKAGE = 'docs/site'
BROKER_CHECKS = {'broker_reference_test', 'broker_refusals_test'}
# The selector names these for changes in other packages, so a change that removed or renamed one would drop that
# coverage and still pass. check_demotions refuses that as it refuses a demotion.
BROKER_LABELS = {f'//{BROKER_PACKAGE}:{name}' for name in BROKER_CHECKS}

KNOWN_FAILURES = {
}


def git(*args):
    return subprocess.check_output(['git', *args]).decode('utf-8', 'surrogateescape')


def bazel_package_name(package):
    return not package or BAZEL_PACKAGE_NAME.fullmatch(package) and all(
        part.strip('.') for part in package.split('/')
    )


def bazel_target_name(name):
    parts = name.split('/')
    return not re.search(r'[:\\\x00-\x1f\x7f]', name) and (
        all(part not in ('', '.', '..') for part in parts[:-1]) and parts[-1] not in ('', '..')
    )


def tree_files(commit):
    definitions, paths = {}, {}
    for entry in git('ls-tree', '-rtz', '--full-tree', commit).split('\0')[:-1]:
        metadata, _, path = entry.partition('\t')
        paths[path] = metadata.split()[0]
        directory, _, name = path.rpartition('/')
        if paths[path] != '040000' and (name == 'BUILD.bazel' or name == 'BUILD' and directory not in definitions):
            definitions[directory] = paths[path]
    return definitions, paths


def is_package_build(path, paths):
    if paths.get(path) in (None, '040000'):
        return False
    name = path.rsplit('/', 1)[-1]
    return name == 'BUILD.bazel' or name == 'BUILD' and paths.get(f'{path}.bazel') in (None, '040000')


def is_guide(path, package):
    parent, _, name = path.rpartition('/')
    return (path in GUIDES or name == 'ARCHITECTURE.md' or
            (name.endswith('.md') and (parent in GUIDE_DIRS or
                                       (package == 'scripts' and path.startswith('scripts/e2e/docs/')))))


def is_broker_input(path):
    return path.startswith(('packages/daemon/internal/dispatch/', 'packages/envoy/dispatchwire/report/')) or path in {
        '.bazelversion', 'bazel/sh/deadline.sh', 'bazel/tools/with-tools.sh', 'bazel/nats/nats_server.sh',
        'bazel/postgres/bin/locale', 'bazel/postgres/pg_ready.sh', 'bazel/postgres/pg_server.sh',
        'bazel/postgres/pg_server_in_memory.sh',
        'packages/daemon/internal/daemon/dispatch_broker_live_test.go',
        'packages/daemon/internal/daemon/daemon_credentials.go',
        'packages/daemon/internal/fixturegit/jj_rows.yaml',
        'packages/daemon/internal/runtime/sandbox/testdata/golden/pod-with-dispatch-broker.json',
        'packages/envoy/internal/cipher/api/testdata/unreadable-key-set-answers.json',
        'packages/envoy/internal/cipher/ciphertest/rig.go',
        'packages/envoy/internal/contracts/generated.go',
        'packages/envoy/scripts/lib/exec-env.sh', 'packages/envoy/scripts/lib/nats-host.sh',
        'packages/envoy/scripts/lib/pg-url.sh', 'packages/envoy/scripts/lib/rig-banner.sh',
        'packages/envoy/testcheckout/testcheckout.go', 'packages/pi-envoy/src/dispatch-session.ts',
        'scripts/e2e/dispatch-broker.sh', 'scripts/e2e/dispatch-broker-clients.ts',
        'scripts/e2e/lib/go-tests-passed.sh', 'scripts/e2e/lib/live-daemon-proof.sh',
        'scripts/e2e/lib/loopback-dsn.py', 'scripts/e2e/lib/loopback-dsn.sh', 'scripts/e2e/lib/nats-server.sh',
        'scripts/e2e/lib/run-verdict.sh', 'scripts/e2e/lib/transcript.sh',
    }


def changed_inputs(base, head):
    return classify_changed_inputs(base, head)


def classify_changed_inputs(base, head, *, larger=False):
    if not all(re.fullmatch('[0-9a-f]{40}', revision) for revision in (base, head)):
        sys.exit('Expected two full commit hashes')
    if git('rev-parse', 'HEAD').strip() != head:
        sys.exit('The checkout does not match the tested commit')
    files = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    before, old_paths = tree_files(base)
    after, paths = tree_files(head)
    if larger:
        before = {package: mode for package, mode in before.items() if bazel_package_name(package)}
        after = {package: mode for package, mode in after.items() if bazel_package_name(package)}
    for package in after:
        if package == 'scripts/biome-design' or package.startswith('scripts/biome-design/'):
            sys.exit(f'Design plugins must stay in //scripts, not //{package}')
    packages, build_packages, modules, native = set(), set(), set(), set()
    script_tests = set()
    entries = False
    notes_changed = False
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        if path.rsplit('/', 1)[-1] == 'BUILD' and all(
            tree.get(f'{path}.bazel') in ('100644', '100755') for tree in (old_paths, paths)
        ):
            # The proof graph checks declarations of this source file.
            continue
        entry = CHANGELOG_ENTRY.fullmatch(path)
        modes = {tree[path] for tree in (old_paths, paths) if path in tree}
        if entry and entry[1] in CHANGELOG_PACKAGES and modes <= {'100644', '100755'}:
            entries = True
            continue
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = is_package_build(path, old_paths) or is_package_build(path, paths)
        if larger and boundary and not bazel_package_name(parents[0]):
            continue
        declaration = boundary or path.endswith('.bzl') or path.startswith('bazel/patches/')
        notes_changed |= parents[0] == '.dispatch/architecture' and path.endswith('.md')
        if is_broker_input(path):
            script_tests.add('dispatch_broker_role_test')
        if path.startswith(DESIGN_ROOTS) or path in DESIGN_CONFIGS:
            script_tests.add('check_biome_design')
            if PurePosixPath(path).name in DESIGN_CONFIGS:
                script_tests.add('check_biome_design_test')
        if (path in ('bun.lock', 'scripts/package.json', 'scripts/check-biome-design.sh', 'MODULE.bazel') or
                (path.startswith('scripts/biome-design/') and path.endswith('.grit'))):
            script_tests.add('check_biome_design_test')
        for tree in ([after] if status == 'A' and not boundary else [before, after]):
            package = next((parent for parent in parents if parent in tree), None)
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            if not bazel_package_name(package):
                sys.exit(f'Cannot query package {package!r} safely')
            packages.add(package)
            # A newly added boundary moves only its subtree's old inputs.
            if boundary and (not larger or tree is after or package == parents[0]):
                build_packages.add(package)
            if declaration and (parents[0] if boundary else package) in BROKER_DECLARATION_PACKAGES:
                script_tests.add('broker_role_inputs_test')
            if is_guide(path, package):
                script_tests.add('bun_test_semantic_line_breaks_guides')
        if module := next((parent for parent in parents if parent in VETS), None):
            modules.add(module)
        if path in ('go.mod', 'go.sum') and root_module(paths):
            modules.update(VETS)
            native.update(tree for tree in NATIVE_VETS if tree in paths and f'{tree}/go.mod' not in paths)
        tree = old_paths if status == 'D' else paths
        for parent in parents:
            if parent in NATIVE_VETS or str(PurePosixPath(parent, 'go.mod')) in tree:
                native.add(parent)
                break
    return (packages & before.keys(), packages & after.keys(), modules, native, paths, before, after,
            entries, build_packages, notes_changed, old_paths, script_tests)


def root_module(paths):
    """Whether the Go trees are packages of one module at the repository's root, not modules of a workspace."""
    return 'go.mod' in paths and 'go.work' not in paths


def owners(base, head):
    return changed_inputs(base, head)[:5]


def related_targets(changed, definitions, script_tests):
    targets = {}
    if script_tests:
        targets['scripts'] = script_tests
    if changed & FENCE_INPUTS:
        targets[FENCE] = {'formal_model_dispatch_fence'}
    if changed & {'', 'bazel/tools'}:
        targets['packages/daemon'] = {'worker_omp_pin_test'}
    if 'packages/envoy/natsgrant' in changed:
        targets['packages/envoy/infra/core'] = {'core_test'}
        targets['packages/envoy/infra/gcp'] = {'gcp_test', 'gcp_test_shard_2', 'gcp_test_shard_3', 'gcp_test_shard_4'}
    if 'tests/models' in changed or any(name == OUTBOX or name.startswith(OUTBOX + '/') for name in changed):
        targets[OUTBOX] = PUBLISH_ORDER
    if any(name == BROKER_TREE or name.startswith(BROKER_TREE + '/') for name in changed):
        targets[BROKER_PACKAGE] = BROKER_CHECKS
    for package in targets.keys() & definitions.keys():
        if definitions[package] not in ('100644', '100755'):
            sys.exit(f'No regular BUILD file for related package {package!r}')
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


def has_no_vet(path, paths):
    """Whether a Go file of the module at the repository's root lies in no tree with a vet, a reason to have none, or a
    go.mod of its own."""
    for parent in PurePosixPath(path).parents[:-1]:
        tree = parent.as_posix()
        if (tree in VETS or tree in NATIVE_VETS or tree in ROOT_WITHOUT_VETS or parent.name == 'testdata'
                or f'{tree}/go.mod' in paths):
            return False
    return True


def vet_native_modules(modules, paths, status_pipe):
    for module in sorted(modules):
        directory = Path(module)
        if module in VETS or module == 'packages/daemon/stockgit' or 'testdata' in directory.parts:
            continue
        if module not in NATIVE_VETS:
            prefix = f'{module}/' if module else ''
            files = [path for path in paths if path.startswith(prefix) and path.endswith('.go')]
            if not module and root_module(paths):
                files = [path for path in files if paths[path] != '040000' and has_no_vet(path, paths)]
            if files:
                sys.exit(f'Go module {module!r} needs vet coverage in the base selector first: {files[0]}')
            continue
        manifest = directory / 'go.mod'
        if str(manifest) not in paths and root_module(paths):
            manifest = Path('go.mod')
        for part in (*reversed(directory.parents), directory, manifest, manifest.with_name('go.sum')):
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


def query_word(value):
    for quote in ('"', "'"):
        if quote not in value:
            return f'{quote}{value}{quote}'
    raise ValueError(f'Cannot use both quote characters in a Bazel query word: {value!r}')


def query_target_expression(patterns):
    words, expressions = [], []
    for pattern in patterns:
        package, separator, target = pattern[2:].partition(':')
        if not (pattern.startswith('//') and separator and bazel_package_name(package) and bazel_target_name(target)):
            raise ValueError(f'Invalid Bazel query target pattern: {pattern!r}')
        if '"' not in pattern or "'" not in pattern:
            words.append(query_word(pattern))
            continue
        # The query lexer cannot quote both delimiters in one word.
        if '"' not in package or "'" not in package:
            subtree = f'//{package}:*'
        else:
            directory = next((parent.as_posix() for parent in PurePosixPath(package).parents
                              if parent.parts and ('"' not in str(parent) or "'" not in str(parent))), '')
            subtree = f'//{directory}/...:*' if directory else '//...:*'
        prefix = label_regex((f'//{package}:' if target == '*' else pattern,))
        literal = query_word(f'^{prefix}' if target == '*' else f'^{prefix}$')
        expressions.append(f'filter({literal}, {query_word(subtree)})')
    if words:
        expressions.insert(0, f'set({" ".join(words)})')
    return ' union '.join(expressions)


def query_labels(packages, mode, *, cwd=None, related=(), extra_tests=()):
    changed = packages
    packages = packages | {label[2:].partition(':')[0] for label in related}
    patterns = [*(f'//{package}:*' for package in sorted(packages)), *sorted(extra_tests)]
    if not patterns:
        return set()
    pool = query_target_expression(patterns)
    if mode == 'rules':
        rules = 'kind(".* rule$", $pool)'
    else:
        sizes = '^small$' if mode == 'required' else '^(medium|large|enormous)$'
        rules = f'attr("size", {query_word(sizes)}, kind(".*_test rule$", $pool))'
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
        extra = label in extra_tests
        if (not label.startswith('//') or (package not in packages and not extra)
                or target == '*' or not bazel_target_name(target)):
            sys.exit(f'Unexpected Bazel result: {row!r}')
        if entry['type'] == 'SOURCE_FILE' and target in ('BUILD', 'BUILD.bazel'):
            loaded.add(package)
        elif entry['type'] == 'RULE' and mode == 'rules':
            labels.add(label)
        elif entry['type'] == 'RULE' and rule['ruleClass'].endswith('_test'):
            tags = [attr for attr in rule.get('attribute', []) if attr['name'] == 'tags']
            if (package in changed or label in related or extra) and not any(
                'manual' in attr.get('stringListValue', []) for attr in tags
            ):
                labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    return labels


def base_tests(base, packages, related, extra_tests):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    labels = query_labels(packages, 'required', cwd=workspace, related=related, extra_tests=extra_tests)
    return labels.difference(KNOWN_FAILURES)


def check_demotions(missing, packages):
    affected = {label[2:].partition(':')[0] for label in missing}
    present = query_labels(affected & packages, 'rules')
    for label in sorted(missing - present - BROKER_LABELS):
        print(f'Removed or renamed required test: {label}', file=sys.stderr)
    kept = missing & (present | BROKER_LABELS)
    for label in sorted(kept & DEMOTION_EXCEPTIONS):
        print(f'Approved change to required test: {label}', file=sys.stderr)
    refused = kept - DEMOTION_EXCEPTIONS
    if refused:
        for label in sorted(refused & present):
            print(f'Required test is no longer small and nonmanual: {label}', file=sys.stderr)
        for label in sorted(refused - present):
            print(f'Removed or renamed a required test that the selector names: {label}', file=sys.stderr)
        sys.exit('For an intentional change, first get an exception for the exact label in DEMOTION_EXCEPTIONS '
                 'approved and merged separately on main, or for a label in BROKER_LABELS, merge a selector that '
                 'no longer names it. Or keep a small nonmanual test at that label '
                 'and add larger coverage at another label.')


WORKSPACE_GUARDS = ('//bazel/go:check_go_modules_listed', '//bazel/go:check_go_work_sum')


def workspace_changed(base, head):
    return bool(git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--',
                    'go.work', 'go.work.sum', ':(glob)**/go.mod', ':(glob)**/go.sum',
                    'packages/daemon/docker/worker.Dockerfile'))


def proof_input_label(path, definitions):
    package = next(parent for parent in path.parents if (parent.as_posix() if parent.parts else '') in definitions)
    package_name = package.as_posix() if package.parts else ''
    name = path.relative_to(package).as_posix()
    if not bazel_target_name(name):
        return None
    return f'//{package_name}:{name}'


def affected_live_proofs(base, head, old_definitions, definitions, old_paths, paths, build_packages, package_proofs):
    changes = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    fields = iter(changes.split('\0')[:-1])
    changes = list(zip(fields, fields, strict=True))
    if not changes:
        return set()
    shared_inputs = runpy.run_path(Path(__file__).with_name('ci-selection-inputs.py'))
    try:
        shared = shared_inputs['shared'](base, head, whole_module=True)
        if shared:
            affected = DAEMON_LIVE_PROOFS.copy()
        else:
            launcher = set(shared_inputs['run_under'](head))
            previous_launcher = set(shared_inputs['run_under'](base))
            affected = proofs_with_changed_graph_inputs(
                base, changes, old_definitions, definitions, old_paths, paths, build_packages, launcher,
                previous_launcher,
            )
    except shared_inputs['CONFIG_ERRORS'] as error:
        print(f'Cannot follow shared Bazel inputs: {error}', file=sys.stderr)
        affected = DAEMON_LIVE_PROOFS.copy()
    if affected:
        eligible = package_proofs if package_proofs is not None else query_labels({'scripts'}, 'larger')
        affected &= eligible
    return affected


def graph_input_labels(changes, definitions, paths):
    inputs, loads = set(), set()
    for path, inspect_source in changes:
        candidate = PurePosixPath(path)
        if is_package_build(path, paths):
            continue
        if label := proof_input_label(candidate, definitions):
            if inspect_source:
                inputs.add(label)
            if candidate.suffix in ('.bzl', '.bazel'):
                loads.add(label)
    return inputs, loads


def old_source_prefixes(old_definitions, definitions, old_paths):
    prefixes = set()
    for package in definitions.keys() - old_definitions.keys():
        if old_paths.get(package) != '040000':
            continue
        directory = PurePosixPath(package)
        for parent in directory.parents:
            owner = parent.as_posix() if parent.parts else ''
            if owner in old_definitions:
                # Sources discovered by the old package's globs have labels relative to that package.
                prefixes.add(f'//{owner}:{directory.relative_to(parent).as_posix()}/')
                break
    return prefixes


def proofs_with_changed_graph_inputs(base, changes, old_definitions, definitions, old_paths, paths, build_packages,
                                    launcher, previous_launcher):
    inputs, loads = graph_input_labels(((path, True) for status, path in changes if status != 'D'), definitions, paths)
    old_inputs, old_loads = graph_input_labels(
        ((path, status in ('D', 'T')) for status, path in changes if status != 'A'), old_definitions, old_paths,
    )
    moved = old_source_prefixes(old_definitions, definitions, old_paths)
    packages = build_packages & definitions.keys()
    affected = query_live_proofs(inputs, packages, loads)
    if affected != DAEMON_LIVE_PROOFS and launcher and query_live_proofs(inputs, packages, loads, targets=launcher):
        return DAEMON_LIVE_PROOFS.copy()
    base_packages = build_packages & old_definitions.keys()
    if (old_inputs or base_packages or old_loads or moved) and affected != DAEMON_LIVE_PROOFS:
        if workspace := os.environ.get('GITHUB_WORKSPACE'):
            if git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
                sys.exit('GITHUB_WORKSPACE does not match the comparison base')
            affected |= query_live_proofs(old_inputs, base_packages, old_loads, cwd=workspace, source_prefixes=moved)
            if affected != DAEMON_LIVE_PROOFS and previous_launcher and query_live_proofs(
                old_inputs, base_packages, old_loads, cwd=workspace, targets=previous_launcher, source_prefixes=moved,
            ):
                return DAEMON_LIVE_PROOFS.copy()
        elif old_inputs or old_loads or moved or base_packages - definitions.keys():
            return DAEMON_LIVE_PROOFS.copy()
    return affected


def label_regex(labels):
    # The query lexer treats quotes as delimiters even after a backslash.
    return '|'.join(re.escape(label).replace('"', r'\x22') for label in sorted(labels))


def query_live_proofs(inputs, build_packages, loads, *, cwd=None, targets=DAEMON_LIVE_PROOFS, source_prefixes=()):
    seeds = []
    if inputs:
        sources = query_word(f'^({label_regex(inputs)})$')
        seeds.append(f'filter({sources}, kind("source file", $graph))')
    if source_prefixes:
        sources = query_word(f'^({label_regex(source_prefixes)})')
        seeds.append(f'filter({sources}, kind("source file", $graph))')
    if build_packages:
        prefixes = query_word(f'^({label_regex(f"//{package}:" for package in build_packages)})')
        seeds.append(f'filter({prefixes}, $graph)')
    affected = set()
    if seeds:
        query = (
            f'let proofs = {query_target_expression(sorted(targets))} in '
            'let graph = deps($proofs) in '
            f'$proofs intersect rdeps($graph, {" union ".join(seeds)})'
        )
        affected = proof_bazel_query(query, cwd)
        if affected - targets:
            sys.exit(f'Unexpected Bazel dependency query result: {sorted(affected - targets)}')
    if loads or source_prefixes:
        for proof in sorted(targets - affected):
            loaded = proof_bazel_query(f'loadfiles(deps({query_target_expression((proof,))}))', cwd)
            if loads & loaded or any(label.startswith(prefix) for label in loaded for prefix in source_prefixes):
                affected.add(proof)
    return affected


def proof_bazel_query(query, cwd):
    base_bazel = os.environ.get('LEGION_TARGET_BAZEL') if cwd else None
    rows = subprocess.check_output([
        base_bazel or os.environ.get('BAZEL') or 'bazel', 'query', '--package_path=%workspace%', '--nokeep_going',
        '--order_output=no', '--output=label', query,
    ], cwd=cwd, text=True)
    return set(rows.splitlines())


def gazelle_changed(base, head):
    diff = ('--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    if git('diff', '--name-only', *diff, *GAZELLE_INPUTS):
        return True
    fields = iter(git('diff', '--name-status', *diff).split('\0')[:-1])
    changes = list(zip(fields, fields, strict=True))
    for commit, statuses in ((head, 'AMT'), (base, 'D')):
        changed = [(status, path) for status, path in changes
                   if status in statuses and (path.endswith('.go') or status in 'AD')]
        if not changed:
            continue
        builds, paths = tree_files(commit)
        go = {path.rpartition('/')[0] for path in paths if path.endswith('.go')}
        for status, path in changed:
            parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
            if path.endswith('.go'):
                package = next((parent for parent in parents if parent in builds), '')
                if 'testdata' not in PurePosixPath(path.removeprefix(package + '/' if package else '')).parts[:-1]:
                    return True
            scope = False
            for directory in reversed(parents):
                scope = (scope and directory not in builds) or directory in go
            if scope and status in 'AD':
                return True
    return False


def select(base, head, mode='required'):
    status_pipe = vet_status_pipe()
    (before, packages, modules, native, paths, old_tree, new_tree, entries, build_packages,
     notes_changed, old_paths, script_tests) = classify_changed_inputs(base, head, larger=mode == 'larger')
    build_changed = bool(build_packages)
    related, previous = set(), set()
    gazelle = mode == 'required' and (build_changed or gazelle_changed(base, head))
    extra_tests = {GAZELLE_TEST} if gazelle else set()
    if mode == 'required':
        if notes_changed:
            extra_tests.add(NOTE_CHECK)
        changed = before | packages
        related = related_targets(changed, new_tree, script_tests)
        previous = base_tests(base, before, related_targets(changed, old_tree, script_tests), extra_tests)
    if workspace_changed(base, head):
        extra_tests.update(('//bazel/go:check_go_mod_tidy',) if root_module(paths) else WORKSPACE_GUARDS)
    labels = query_labels(packages, mode, related=related, extra_tests=extra_tests)
    for package in sorted(packages):
        print(f'Changed package: //{package}', file=sys.stderr)
    if mode == 'required':
        check_demotions(previous - labels, new_tree.keys())
        vet_native_modules(native, paths, status_pipe)
        for label in sorted(labels.intersection(KNOWN_FAILURES)):
            print(f'Omitted from required check (fails on main): {label}', file=sys.stderr)
        labels.difference_update(KNOWN_FAILURES)
        for module in sorted(modules):
            print(f'Changed module: //{module}', file=sys.stderr)
            labels.update(f'//{module}:{vet}' for vet in VETS[module])
        if entries:
            print('Changed changelog entries', file=sys.stderr)
            labels.add(CHANGELOG_TEST)
    if mode == 'larger':
        proofs = labels & DAEMON_LIVE_PROOFS
        package_proofs = proofs if 'scripts' in packages else None
        labels = (labels - proofs) | affected_live_proofs(
            base, head, old_tree, new_tree, old_paths, paths, build_packages, package_proofs,
        )
    print(f'{mode.capitalize()}: {len(labels)} targets', file=sys.stderr)
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger')):
        sys.exit(__doc__)
    select(*sys.argv[1:])
