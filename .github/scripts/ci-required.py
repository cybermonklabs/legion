#!/usr/bin/env python3
"""From the tested checkout, set GITHUB_WORKSPACE to the base checkout and run its ci-required.py BASE_SHA TESTED_SHA [required|larger]."""

import json
import os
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

# None is the Go that the tested commit's go.work names. A version written here is the comparison base's, so no pull
# request could raise it together with the go line of a module.
NATIVE_VETS = {
    'tools': None,
    'scripts/nats-census': None,
    'scripts/red-at-base': None,
    'packages/atefake': None,
    'packages/envoy/alerts/check': None,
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
    'packages/contracts', 'packages/daemon/internal/daemon', 'packages/daemon/internal/fixturegit',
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

DISPATCH = 'packages/envoy/internal/dispatch'
DISPATCH_API = DISPATCH + '/api'
CENSUS = DISPATCH_API + '/tests/issues'
CENSUS_INPUTS = DISPATCH_API + '/testdata/issue_key_census_inputs.txt'
CLIENT = 'packages/daemon/internal/dispatch'
CLIENT_INPUTS = {'packages/contracts', 'packages/envoy/internal/contracts', 'packages/envoy/steprecord'}
CLIENT_INPUT_TREES = ('packages/daemon', 'packages/envoy/dispatchwire')
NOTE_CHECK = f'//{DISPATCH}/architecture/notes:notes_front_matter_test'
FENCE = DISPATCH + '/legion/fencemodel'
GUIDE_TEST = 'bun_test_semantic_line_breaks_guides'
DESIGN_TEST = 'check_biome_design'
DESIGN_RULES_TEST = 'check_biome_design_test'
FENCE_TEST = 'formal_model_dispatch_fence'
CENSUS_TEST = 'issue_key_census_test'
GRANT = 'packages/envoy/natsgrant'
GRANT_RENDERS = {
    'packages/envoy/infra/core': {'core_test'},
    'packages/envoy/infra/gcp': {'gcp_test', 'gcp_test_shard_2', 'gcp_test_shard_3', 'gcp_test_shard_4'},
}
PIN = 'packages/daemon'
PIN_TEST = 'worker_omp_pin_test'
PIN_INPUTS = {'', 'bazel/tools'}
RELATED_TESTS = {*(f'//scripts:{name}' for name in (GUIDE_TEST, DESIGN_TEST, DESIGN_RULES_TEST)),
                 f'//{FENCE}:{FENCE_TEST}', f'//{CENSUS}:{CENSUS_TEST}', f'//{PIN}:{PIN_TEST}',
                 *(f'//{package}:{name}' for package, names in GRANT_RENDERS.items() for name in names)}
FENCE_INPUTS = {FENCE, 'tests/models', *(DISPATCH + '/' + name for name in (
    'legion', 'api', 'api/apicode', 'api/core', 'store', 'processes',
))}
# docs/site/cipher_reference.bzl reads the broker's Go sources, all under packages/envoy, and cipher-refgen stops on
# one it cannot describe, such as a setting with no comment. A change there selects the small checks that run it.
BROKER_TREE = 'packages/envoy'
BROKER_PACKAGE = 'docs/site'
BROKER_CHECKS = {'broker_reference_test', 'broker_refusals_test'}
# The selector names these for changes in other packages, so a change that removed or renamed one would drop that
# coverage and still pass. check_demotions refuses that as it refuses a demotion.
BROKER_LABELS = {f'//{BROKER_PACKAGE}:{name}' for name in BROKER_CHECKS}

PLUGINS = ('packages/pi-envoy', 'packages/pi-legion')
BUNDLED_BY_PLUGINS = ('packages/contracts', 'packages/envoy-client', 'packages/pi-shared')

KNOWN_FAILURES = {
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


def is_guide(path, package):
    parent, _, name = path.rpartition('/')
    return (path in GUIDES or name == 'ARCHITECTURE.md' or
            (name.endswith('.md') and (parent in GUIDE_DIRS or
                                       (package == 'scripts' and path.startswith('scripts/e2e/docs/')))))


def is_broker_input(path):
    return path.startswith(('packages/daemon/internal/dispatch/', 'packages/envoy/dispatchbody/',
                            'packages/envoy/dispatchwire/')) or path in {
        '.bazelversion', 'bazel/sh/deadline.sh', 'bazel/tools/with-tools.sh', 'bazel/nats/nats_server.sh',
        'bazel/postgres/bin/locale', 'bazel/postgres/pg_ready.sh', 'bazel/postgres/pg_server.sh',
        'bazel/postgres/pg_server_in_memory.sh',
        'packages/contracts/fixtures/envoy-native/role-service.json',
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


PROOF_SELECTION_PACKAGES = {
    'packages/daemon/internal/daemon', 'packages/daemon/internal/runtime/sandbox',
    'packages/daemon/internal/runtime/tmux', 'packages/envoy/cmd/dispatch', 'scripts/e2e/lib',
}


def is_proof_selection_input(path):
    """Whether `path` holds a live test or a selection that //scripts:proof_selection_test reads."""
    parent, _, name = path.rpartition('/')
    return parent in PROOF_SELECTION_PACKAGES and (name.endswith(('.bzl', '_test.go')) or (
        parent != 'scripts/e2e/lib' and (name == 'BUILD.bazel' or name.endswith('.sh'))))


def changed_inputs(base, head):
    if not all(re.fullmatch('[0-9a-f]{40}', revision) for revision in (base, head)):
        sys.exit('Expected two full commit hashes')
    if git('rev-parse', 'HEAD').strip() != head:
        sys.exit('The checkout does not match the tested commit')
    files = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    before, old_paths = tree_files(base)
    after, paths = tree_files(head)
    for package in after:
        if package == 'scripts/biome-design' or package.startswith('scripts/biome-design/'):
            sys.exit(f'Design plugins must stay in //scripts, not //{package}')
    packages, modules, native = set(), set(), set()
    script_tests = set()
    entries = False
    build_changed = False
    notes_changed = False
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        entry = CHANGELOG_ENTRY.fullmatch(path)
        modes = {tree[path] for tree in (old_paths, paths) if path in tree}
        if entry and entry[1] in CHANGELOG_PACKAGES and modes <= {'100644', '100755'}:
            entries = True
            continue
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = PurePosixPath(path).name in ('BUILD', 'BUILD.bazel')
        declaration = boundary or path.endswith('.bzl') or path.startswith('bazel/patches/')
        build_changed |= boundary
        notes_changed |= parents[0] == '.dispatch/architecture' and path.endswith('.md')
        if is_broker_input(path):
            script_tests.add('dispatch_broker_role_test')
        if is_proof_selection_input(path):
            script_tests.add('proof_selection_test')
        if path.startswith(DESIGN_ROOTS) or path in DESIGN_CONFIGS:
            script_tests.add(DESIGN_TEST)
            if PurePosixPath(path).name in DESIGN_CONFIGS:
                script_tests.add(DESIGN_RULES_TEST)
        if (path in ('bun.lock', 'scripts/package.json', 'scripts/check-biome-design.sh', 'MODULE.bazel') or
                (path.startswith('scripts/biome-design/') and path.endswith('.grit'))):
            script_tests.add(DESIGN_RULES_TEST)
        for tree in ([after] if status == 'A' and not boundary else [before, after]):
            package = next((parent for parent in parents if parent in tree), None)
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
                sys.exit(f'Cannot query package {package!r} safely')
            packages.add(package)
            if declaration and (parents[0] if boundary else package) in BROKER_DECLARATION_PACKAGES:
                script_tests.add('broker_role_inputs_test')
            if is_guide(path, package):
                script_tests.add(GUIDE_TEST)
        if module := next((parent for parent in parents if parent in VETS), None):
            modules.add(module)
        if path in ('go.mod', 'go.sum') and root_module(paths):
            modules.update(VETS)
            native.update(tree for tree in NATIVE_VETS if tree in paths and f'{tree}/go.mod' not in paths)
        if path == 'go.work':
            native.update(tree for tree, go in NATIVE_VETS.items() if go is None and f'{tree}/go.mod' in paths)
        tree = old_paths if status == 'D' else paths
        for parent in parents:
            if parent in NATIVE_VETS or str(PurePosixPath(parent, 'go.mod')) in tree:
                native.add(parent)
                break
    return (packages & before.keys(), packages & after.keys(), modules, native, paths, before, after,
            entries, build_changed, notes_changed, script_tests)


def root_module(paths):
    """Whether the Go trees are packages of one module at the repository's root, not modules of a workspace."""
    return 'go.mod' in paths and 'go.work' not in paths


def owners(base, head):
    return changed_inputs(base, head)[:5]


ENVOY = 'packages/envoy'
DEAD_CODE = ENVOY + '/checks/dead-code'
SUBJECT_ORDER = ENVOY + '/checks/subject-order'


def within(package, tree):
    return package == tree or package.startswith(tree + '/')


def changes_envoy_module(changed):
    return any(within(name, ENVOY) and not within(name, ENVOY + '/infra') for name in changed)


def dead_code_targets(changed):
    if not changes_envoy_module(changed):
        return {}
    server = any(within(name, tree) for name in changed for tree in (ENVOY + '/cmd/dispatch', DISPATCH))
    return {DEAD_CODE: {'deadcode_test', 'unused_test'} if server else {'deadcode_test'}}


def census_inputs(base):
    entry = git('ls-tree', '--full-tree', '-z', base, '--', CENSUS_INPUTS)
    if not entry:
        return set()
    if entry.split()[0] not in ('100644', '100755'):
        sys.exit(f'Expected a regular file at {CENSUS_INPUTS}')
    lines = git('show', f'{base}:{CENSUS_INPUTS}').splitlines()
    return {line.strip() for line in lines if line.strip() and not line.startswith('#')}


def census_wanted(changed, census):
    return bool(changed & census) or any(
        name == CENSUS or name == DISPATCH_API
        or (name.startswith(DISPATCH_API + '/') and not name.startswith(DISPATCH_API + '/tests/'))
        for name in changed)


def related_targets(changed, definitions, script_tests, census):
    targets = dead_code_targets(changed)
    if script_tests:
        targets['scripts'] = script_tests
    if any(name == source or name.startswith(source + '/') for name in changed for source in BUNDLED_BY_PLUGINS):
        targets.update({plugin: {'bun_test_schemas_at_import'} for plugin in PLUGINS})
    if changed & FENCE_INPUTS:
        targets[FENCE] = {FENCE_TEST}
    if changed & PIN_INPUTS:
        targets[PIN] = {PIN_TEST}
    if GRANT in changed:
        targets.update(GRANT_RENDERS)
    if census:
        targets[CENSUS] = {CENSUS_TEST}
    if any(name == BROKER_TREE or name.startswith(BROKER_TREE + '/') for name in changed):
        targets[BROKER_PACKAGE] = BROKER_CHECKS
    if changed & CLIENT_INPUTS or any(
            name == tree or name.startswith(tree + '/') for name in changed for tree in CLIENT_INPUT_TREES):
        targets[CLIENT] = {'api_document_test'}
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


def workspace_go(paths):
    """The Go that the workspace names, or the one module at the repository's root: its toolchain line, else its go line."""
    manifest = 'go.mod' if root_module(paths) else 'go.work'
    if paths.get(manifest) not in ('100644', '100755'):
        sys.exit(f'Expected a regular tracked {manifest}, which names the Go of the native vets')
    text = Path(manifest).read_text()
    line = re.search(r'^toolchain go(.*)$', text, re.MULTILINE) or re.search(r'^go (.*)$', text, re.MULTILINE)
    version = line[1].strip() if line else ''
    if not re.fullmatch(r'[0-9]+\.[0-9]+\.[0-9]+', version):
        sys.exit(f'{manifest} must name the Go of the native vets with a patch number, not {version!r}')
    return f'go{version}'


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
        toolchain = NATIVE_VETS[module] or workspace_go(paths)
        env = dict(os.environ, GOWORK='off', GOENV='off', GOTOOLCHAIN=toolchain)
        for action in ('list', 'vet'):
            command = ['go', action, '-mod=readonly', './...']
            print(f'{module} ({toolchain}): {" ".join(command)}', file=sys.stderr)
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


def query_labels(packages, mode, *, cwd=None, related=(), extra_tests=()):
    changed = packages
    packages = packages | {label[2:].partition(':')[0] for label in related}
    patterns = [f'//{package}:*' for package in sorted(packages)]
    patterns.extend(sorted(extra_tests))
    if not patterns:
        return set()
    pool = f'set({" ".join(patterns)})'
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
        extra = label in extra_tests
        if (not label.startswith('//') or (package not in packages and not extra)
                or not re.fullmatch(r'[^\s:*]+', target)):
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
        go = {path.rpartition('/')[0] for path, mode in paths.items() if path.endswith('.go') and mode != '040000'}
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
    (before, packages, modules, native, paths, old_tree, new_tree, entries, build_changed,
     notes_changed, script_tests) = changed_inputs(base, head)
    related, previous = set(), set()
    order = {SUBJECT_ORDER} if mode == 'required' and changes_envoy_module(before | packages) else set()
    gazelle = mode == 'required' and (build_changed or gazelle_changed(base, head))
    extra_tests = {GAZELLE_TEST} if gazelle else set()
    if mode == 'required':
        if notes_changed:
            extra_tests.add(NOTE_CHECK)
        changed = before | packages
        census = census_wanted(changed, census_inputs(base))
        old_related = related_targets(changed, old_tree, script_tests, census)
        gone = sorted(label for label in old_related if label[2:].partition(':')[0] not in new_tree)
        if gone:
            sys.exit(f'The change removes the package of {", ".join(gone)}')
        if census and CENSUS not in new_tree:
            sys.exit(f'No BUILD file for test package {CENSUS!r}')
        related = related_targets(changed, new_tree, script_tests, census)
        previous = base_tests(base, before | (order & old_tree.keys()), old_related, extra_tests)
    if workspace_changed(base, head):
        extra_tests.update(('//bazel/go:check_go_mod_tidy',) if root_module(paths) else WORKSPACE_GUARDS)
    labels = query_labels(packages | (order & new_tree.keys()), mode, related=related, extra_tests=extra_tests)
    for package in sorted(packages):
        print(f'Changed package: //{package}', file=sys.stderr)
    if mode == 'required':
        check_demotions(previous - labels, new_tree.keys())
        unselected = extra_tests.intersection({GAZELLE_TEST, NOTE_CHECK}) - labels
        if unselected:
            sys.exit(f'Required test is not a small nonmanual test rule: {" ".join(sorted(unselected))}')
        unlisted = (related | (previous & RELATED_TESTS)) - labels - DEMOTION_EXCEPTIONS
        if unlisted:
            sys.exit(f'Bazel lists no small nonmanual test at {", ".join(sorted(unlisted))}')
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
    print(f'{mode.capitalize()}: {len(labels)} targets', file=sys.stderr)
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger')):
        sys.exit(__doc__)
    select(*sys.argv[1:])
