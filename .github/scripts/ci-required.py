#!/usr/bin/env python3
"""From the tested checkout, set GITHUB_WORKSPACE to the base checkout and run its ci-required.py BASE_SHA TESTED_SHA [required|larger].

ci-required.py affected-larger FILE prints the larger tests among the affected targets that FILE names.
ci-required.py dependants BASE_SHA TESTED_SHA, run the same way, prints the small tests whose graph reaches a changed package."""

import json
import os
import re
import stat
import subprocess
import sys
import tempfile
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

GUIDES = {
    'AGENTS.md', 'CONTRIBUTING.md', 'docs/kubernetes.md', 'docs/testing.md', 'scripts/e2e/README.md',
    'packages/envoy/AGENTS.md', 'packages/envoy/cmd/dispatch/README.md',
}
GUIDE_DIRS = {'docs/kubernetes', 'docs/rollbacks', 'docs/testing', 'docs/site/src/content/docs/dispatch/server'}

GAZELLE_INPUTS = (
    '.bazelignore', '.bazelrc', 'REPO.bazel', 'WORKSPACE', 'WORKSPACE.bazel', 'go.work',
    *(':(glob)**/' + name for name in (
        '*MODULE.bazel', '*.bzl', 'gazelle*.patch', 'default.pgo', 'go.mod', 'go.sum', '*.proto',
        '*.[chsSm]', '*.cc', '*.cpp', '*.cxx', '*.hh', '*.hpp', '*.hxx', '*.mm',
    )),
)

DEMOTION_EXCEPTIONS = set()

DISPATCH = 'packages/envoy/internal/dispatch'
FENCE = DISPATCH + '/legion/fencemodel'
OUTBOX = DISPATCH + '/outbox'
FENCE_INPUTS = {FENCE, 'tests/models', *(DISPATCH + '/' + name for name in (
    'legion', 'api', 'api/apicode', 'api/core', 'store', 'processes',
))}
PUBLISH_ORDER = {
    'formal_model_publish_order', 'formal_model_publish_order_small', 'formal_model_publish_order_release',
    'formal_model_publish_order_handover', 'formal_model_publish_order_typecheck', 'outbox_publish_order_model_test',
}

KNOWN_FAILURES = {
    '//packages/dispatch:e2e_cross_build_previous_store',
    '//packages/envoy-client:bun_test_dispatch',
    '//packages/envoy/internal/dispatch/delivery:delivery_test_shard_13',
    '//scripts:parent_waits_held_boot_test',
    '//scripts:parent_waits_released_and_closed_test',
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


def changed_inputs(base, head):
    if not all(re.fullmatch('[0-9a-f]{40}', revision) for revision in (base, head)):
        sys.exit('Expected two full commit hashes')
    if git('rev-parse', 'HEAD').strip() != head:
        sys.exit('The checkout does not match the tested commit')
    files = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    before, old_paths = tree_files(base)
    after, paths = tree_files(head)
    packages, modules, native = set(), set(), set()
    script_tests = set()
    entries = False
    build_changed = False
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        entry = CHANGELOG_ENTRY.fullmatch(path)
        modes = {tree[path] for tree in (old_paths, paths) if path in tree}
        if entry and entry[1] in CHANGELOG_PACKAGES and modes <= {'100644', '100755'}:
            entries = True
            continue
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = PurePosixPath(path).name in ('BUILD', 'BUILD.bazel')
        build_changed |= boundary
        for tree in ([after] if status == 'A' and not boundary else [before, after]):
            package = next((parent for parent in parents if parent in tree), None)
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
                sys.exit(f'Cannot query package {package!r} safely')
            packages.add(package)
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
            entries, build_changed, script_tests)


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
    if 'tests/models' in changed or any(name == OUTBOX or name.startswith(OUTBOX + '/') for name in changed):
        targets[OUTBOX] = PUBLISH_ORDER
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


def query_labels(packages, mode, *, cwd=None, related=(), extra_test=None, gazelle=False):
    changed = packages
    packages = packages | {label[2:].partition(':')[0] for label in related}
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
            if (package in changed or label in related or extra) and not any(
                'manual' in attr.get('stringListValue', []) for attr in tags
            ):
                labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    return labels


def base_tests(base, packages, related, gazelle):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    return query_labels(packages, 'required', cwd=workspace, related=related, gazelle=gazelle) - KNOWN_FAILURES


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
    (before, packages, modules, native, paths, old_tree, new_tree, entries, build_changed,
     script_tests) = changed_inputs(base, head)
    related, previous = set(), set()
    gazelle = mode == 'required' and (build_changed or gazelle_changed(base, head))
    if mode == 'required':
        changed = before | packages
        related = related_targets(changed, new_tree, script_tests)
        previous = base_tests(base, before, related_targets(changed, old_tree, script_tests), gazelle)
    guard = None
    if workspace_changed(base, head):
        guard = '//bazel/go:check_go_mod_tidy' if root_module(paths) else '//bazel/go:check_go_work_sum'
    labels = query_labels(packages, mode, related=related, extra_test=guard, gazelle=gazelle)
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


SMALL_TESTS = 'attr(size, "^small$", kind(".*_test rule$", {}))'
LARGER_TESTS = 'attr(size, "^(medium|large|enormous)$", kind(".*_test rule$", {}))'
MAIN_REPOSITORY = re.compile(r'^@@?(?=//)')
EXTERNAL_LABEL = re.compile(r'@@?[\w.+~-]+//\S*')


def queryable(label):
    """Whether LABEL is a main-repository target that a query can name as written."""
    package, colon, target = label.removeprefix('//').partition(':')
    return bool(label.startswith('//') and colon and re.fullmatch(r'[a-zA-Z0-9_./+-]*', package)
                and '...' not in package and re.fullmatch(r'[^\s:*"\\]+', target))


def label_set(labels):
    return 'set(' + ' '.join(f'"{label}"' for label in sorted(labels)) + ')'


def package_set(packages):
    return label_set(f'//{package}:*' for package in packages)


def query_tests(query, *, cwd=None, bazel=None, wanted=None):
    """The tests not tagged manual among the main-repository rules that QUERY returns. The query goes
    through --query_file: a set() of thousands of labels is longer than one argument can be (128 KiB).
    A row that is no test rule of the main repository, or with WANTED none of WANTED, fails."""
    with tempfile.TemporaryDirectory() as scratch:
        file = Path(scratch, 'selection.query')
        file.write_text(query + '\n')
        rows = subprocess.check_output([
            bazel or os.environ.get('BAZEL') or 'bazel', 'query', '--package_path=%workspace%', '--nokeep_going',
            '--order_output=no', '--output=streamed_jsonproto', '--proto:output_rule_attrs=tags',
            '--noproto:rule_inputs_and_outputs', f'--query_file={file}',
        ], cwd=cwd, text=True)
    labels = set()
    for row in rows.splitlines():
        entry = json.loads(row)
        rule = entry.get('rule') or {}
        label = MAIN_REPOSITORY.sub('', rule.get('name', ''))
        if (entry.get('type') != 'RULE' or not rule.get('ruleClass', '').endswith('_test')
                or not queryable(label) or (wanted is not None and label not in wanted)):
            sys.exit(f'Unexpected Bazel result: {row!r}')
        tags = [attr for attr in rule.get('attribute', []) if attr['name'] == 'tags']
        if not any('manual' in attr.get('stringListValue', []) for attr in tags):
            labels.add(label)
    return labels


def affected_larger(path):
    """The medium, large and enormous tests not tagged manual among the main repository's targets that
    the file at PATH names: Bazel-diff's affected rules, one a line, or the one line //... for all.
    Another repository's rule is no test of this one, so a well-formed label of one is dropped."""
    lines = Path(path).read_text().splitlines()
    if lines == ['//...']:
        return query_tests(LARGER_TESTS.format('//...'))
    wanted = set()
    for line in lines:
        label = MAIN_REPOSITORY.sub('', line)
        if queryable(label):
            wanted.add(label)
        elif not EXTERNAL_LABEL.fullmatch(line):
            sys.exit(f'Cannot query the affected target {line!r} safely')
    if not wanted:
        return set()
    return query_tests(LARGER_TESTS.format(label_set(wanted)), wanted=wanted)


def required_dependants(base, head):
    """The small tests not tagged manual, less KNOWN_FAILURES, whose own graph reaches a changed package:
    the test rules among the transitive reverse dependencies of every target of each Bazel package that
    owns a changed path. The required selection takes only the changed packages' own tests, so a test in
    another package that depends on them (//packages/claude-envoy:typecheck on //packages/contracts) is
    one of these. For a package that HEAD deletes, the reverse dependencies come from BASE, in
    GITHUB_WORKSPACE, and only those that HEAD still holds as eligible tests count."""
    before, packages, *_, new_tree = changed_inputs(base, head)[:7]
    labels = set()
    if packages:
        labels = query_tests(SMALL_TESTS.format(f'rdeps(//..., {package_set(packages)})'))
    deleted = before - packages
    if deleted:
        workspace = os.environ.get('GITHUB_WORKSPACE')
        if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
            sys.exit('GITHUB_WORKSPACE does not match the comparison base')
        earlier = query_tests(SMALL_TESTS.format(f'rdeps(//..., {package_set(deleted)})'), cwd=workspace,
                              bazel=os.environ.get('LEGION_TARGET_BAZEL'))
        remaining = {label[2:].partition(':')[0] for label in earlier} & new_tree.keys()
        if remaining:
            labels |= earlier & query_tests(SMALL_TESTS.format(package_set(remaining)))
    for label in sorted(labels & KNOWN_FAILURES):
        print(f'Omitted from required check (fails on main): {label}', file=sys.stderr)
    return labels - KNOWN_FAILURES


def print_labels(name, labels):
    print(f'{name}: {len(labels)} targets', file=sys.stderr)
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) == 3 and sys.argv[1] == 'affected-larger':
        print_labels('Affected larger', affected_larger(sys.argv[2]))
    elif len(sys.argv) == 4 and sys.argv[1] == 'dependants':
        print_labels('Dependants', required_dependants(*sys.argv[2:]))
    elif len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger')):
        sys.exit(__doc__)
    else:
        select(*sys.argv[1:])
