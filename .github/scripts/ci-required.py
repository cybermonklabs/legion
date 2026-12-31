#!/usr/bin/env python3
"""From the tested checkout, set GITHUB_WORKSPACE to the base checkout and run its ci-required.py BASE_SHA TESTED_SHA [required|larger]."""

import ast
import json
import os
import re
import shlex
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
BAZEL_ROOT_CONFIG = {'.bazelrc', '.bazelversion', 'MODULE.bazel', 'REPO.bazel', 'WORKSPACE', 'WORKSPACE.bazel'}
BAZEL_SETUP = '.github/actions/setup-bazel'
BAZELRC_FLAG = re.compile(
    r"""(?<![\w-])(?:"--bazelrc=([^"\n]+)"|'--bazelrc=([^'\n]+)'|"""
    r"""(?:["']--bazelrc["']\s*,\s*|--bazelrc(?:=|\s+))"""
    r"""(?:"([^"\n]+)"|'([^'\n]+)'|([^\s;|&<>"'(),\[\]]+)))"""
)
SANDBOX_RC_CALL = re.compile(r"""(?:\$GITHUB_ACTION_PATH|\$\{GITHUB_ACTION_PATH\})/sandbox-rc\.sh["']?([^\n]*)""")
CI_BAZEL_COMMANDS = ('.github/workflows', '.github/actions', '.github/scripts/ci-steps',
                     '.github/scripts/ci-build-and-test.sh', 'tools/bazel')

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
    packages, build_packages, modules, native = set(), set(), set(), set()
    script_tests = set()
    entries = False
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
            if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
                sys.exit(f'Cannot query package {package!r} safely')
            packages.add(package)
            if boundary:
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


def bazel_workspace_path(value, action_dir=''):
    for prefix in ('%workspace%/', '$GITHUB_WORKSPACE/', '${GITHUB_WORKSPACE}/'):
        if value.startswith(prefix):
            value = value.removeprefix(prefix)
            break
    for prefix in ('$GITHUB_ACTION_PATH/', '${GITHUB_ACTION_PATH}/'):
        if value.startswith(prefix):
            if not action_dir:
                raise ValueError(f'Cannot resolve the action directory in {value!r}')
            value = f'{action_dir}/{value.removeprefix(prefix)}'
            break
    if value.startswith(('/', '~/', '$HOME/', '${HOME}/', '$RUNNER_TEMP/', '${RUNNER_TEMP}/')):
        return None
    path = PurePosixPath(value)
    if not path.parts or '..' in path.parts or any(char in value for char in '$\\\n\r\0'):
        raise ValueError(f'Cannot resolve Bazel configuration path {value!r}')
    return path.as_posix()


def bazel_module_includes(text):
    for statement in ast.parse(text).body:
        if not isinstance(statement, ast.Expr) or not isinstance(statement.value, ast.Call):
            continue
        call = statement.value
        if not isinstance(call.func, ast.Name) or call.func.id != 'include':
            continue
        if len(call.args) != 1 or call.keywords or not isinstance(call.args[0], ast.Constant):
            raise ValueError('A Bazel module include must name a literal label')
        label = call.args[0].value
        if not isinstance(label, str) or not label.startswith('//'):
            raise ValueError(f'Cannot resolve Bazel module include {label!r}')
        package, separator, target = label[2:].partition(':')
        if not separator:
            target = package.rsplit('/', 1)[-1]
        if not target.endswith('.MODULE.bazel') or ':' in target:
            raise ValueError(f'Cannot resolve Bazel module include {label!r}')
        path = bazel_workspace_path(f'{package}/{target}' if package else target)
        if path is None:
            raise ValueError(f'Cannot resolve Bazel module include {label!r}')
        yield path


def bazel_rc_imports(text):
    for line in text.replace('\\\r\n', '').replace('\\\n', '').splitlines():
        if not re.match(r"""^\s*['"]?(?:try-)?import\b""", line):
            continue
        command, *args = shlex.split(line, comments=True)
        count = {'import': 1, 'try-import': 1, 'try-import-if-bazel-version': 2}.get(command)
        if count is None or len(args) != count:
            raise ValueError(f'Cannot resolve Bazel rc import {line!r}')
        if path := bazel_workspace_path(args[-1]):
            yield path


def ci_bazel_rcs(commit, read, tracked):
    yield '.bazelrc'
    action = re.sub(r'(?m)^\s*#.*$', '', read(f'{BAZEL_SETUP}/action.yml'))
    calls = list(SANDBOX_RC_CALL.finditer(action))
    if len(calls) != action.count('sandbox-rc.sh'):
        raise ValueError('Cannot resolve the setup action call to sandbox-rc.sh')
    for call in calls:
        args = shlex.split(call[1], comments=True)
        if args and not args[0].startswith(('>', '|', ')', '&', ';')):
            rc = bazel_workspace_path(args[0], BAZEL_SETUP)
        else:
            default = re.search(r'(?m)^file=\$\{1:-"\$script_dir/([^"\n]+)"\}$', read(f'{BAZEL_SETUP}/sandbox-rc.sh'))
            if not default:
                raise ValueError('Cannot resolve the rc file from sandbox-rc.sh')
            rc = bazel_workspace_path(f'{BAZEL_SETUP}/{default[1]}')
        if rc:
            yield rc
    if not any(path == prefix or path.startswith(prefix + '/') for path in tracked for prefix in CI_BAZEL_COMMANDS):
        return
    try:
        origins = git('grep', '-I', '-l', '-z', '--no-color', '-e', '--bazelrc', commit, '--', *CI_BAZEL_COMMANDS)
    except subprocess.CalledProcessError as error:
        if error.returncode != 1:
            raise
        return
    for origin in origins.split('\0')[:-1]:
        source = origin.partition(':')[2]
        action_dir = next((str(directory) for directory in PurePosixPath(source).parents
                           if str(directory).startswith('.github/actions/')
                           and any(f'{directory}/{name}' in tracked for name in ('action.yml', 'action.yaml'))), '')
        text = re.sub(r'(?m)^\s*#.*$', '', read(source)).replace('\\\n', '')
        flags = list(BAZELRC_FLAG.finditer(text))
        if len(flags) != len(re.findall(r'(?<![\w-])--bazelrc\b', text)):
            raise ValueError(f'Cannot resolve every --bazelrc argument in {source}')
        for flag in flags:
            value = next(word for word in flag.groups() if word is not None)
            if rc := bazel_workspace_path(value, action_dir):
                yield rc


def bazel_config_reaches_change(changed, roots, read, references):
    seen = set()
    for root in roots:
        pending = [root]
        while pending:
            path = pending.pop()
            if path in changed:
                return True
            if path not in seen:
                seen.add(path)
                pending.extend(references(read(path)))
    return False


def global_bazel_config_changed(base, head, changed, old_paths, paths):
    if changed & BAZEL_ROOT_CONFIG:
        return True
    modules = {path for path in changed if path.endswith('.MODULE.bazel')}
    if not changed:
        return False
    try:
        for commit, tracked in ((head, paths), (base, old_paths)):

            def read(path):
                if path not in tracked:
                    return ''
                if tracked[path] not in ('100644', '100755'):
                    raise ValueError(f'Bazel configuration {path!r} is not a regular Git file')
                return git('show', f'{commit}:{path}')

            if modules and bazel_config_reaches_change(modules, ['MODULE.bazel'], read, bazel_module_includes):
                return True
            if bazel_config_reaches_change(changed, ci_bazel_rcs(commit, read, tracked), read, bazel_rc_imports):
                return True
    except (SyntaxError, ValueError, subprocess.CalledProcessError) as error:
        print(f'Cannot follow global Bazel configuration: {error}', file=sys.stderr)
        return True
    return False


def proof_input_label(path, definitions):
    package = next(parent for parent in path.parents if (parent.as_posix() if parent.parts else '') in definitions)
    package_name = package.as_posix() if package.parts else ''
    return f'//{package_name}:{path.relative_to(package).as_posix()}'


def affected_live_proofs(base, head, old_definitions, definitions, build_packages, package_proofs, old_paths, paths):
    changes = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    fields = iter(changes.split('\0')[:-1])
    changes = list(zip(fields, fields, strict=True))
    if global_bazel_config_changed(base, head, {path for _, path in changes}, old_paths, paths):
        affected = DAEMON_LIVE_PROOFS.copy()
    else:
        affected = proofs_with_changed_graph_inputs(base, changes, old_definitions, definitions, build_packages)
    if affected:
        eligible = package_proofs if package_proofs is not None else query_labels({'scripts'}, 'larger')
        affected &= eligible
    return affected


def proofs_with_changed_graph_inputs(base, changes, old_definitions, definitions, build_packages):
    inputs, old_inputs = set(), set()
    loads, old_loads = set(), set()
    for status, path in changes:
        candidate = PurePosixPath(path)
        if candidate.name in ('BUILD', 'BUILD.bazel'):
            continue
        if status not in ('A', 'M', 'D', 'T') or not re.fullmatch(r'[a-zA-Z0-9_./+-]+', path):
            return DAEMON_LIVE_PROOFS.copy()
        if status != 'D':
            inputs.add(proof_input_label(candidate, definitions))
        if status in ('D', 'T'):
            old_inputs.add(proof_input_label(candidate, old_definitions))
        if candidate.suffix in ('.bzl', '.bazel'):
            if status != 'D':
                loads.add(proof_input_label(candidate, definitions))
            if status != 'A':
                old_loads.add(proof_input_label(candidate, old_definitions))
    affected = query_live_proofs(inputs, build_packages & definitions.keys(), loads)
    base_packages = build_packages & old_definitions.keys()
    if (old_inputs or base_packages or old_loads) and affected != DAEMON_LIVE_PROOFS:
        if workspace := os.environ.get('GITHUB_WORKSPACE'):
            if git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
                sys.exit('GITHUB_WORKSPACE does not match the comparison base')
            affected |= query_live_proofs(old_inputs, base_packages, old_loads, cwd=workspace)
        elif old_inputs or old_loads or base_packages - definitions.keys():
            affected = DAEMON_LIVE_PROOFS.copy()
    return affected


def query_live_proofs(inputs, build_packages, loads, *, cwd=None):
    seeds = []
    if inputs:
        sources = '|'.join(re.escape(label) for label in sorted(inputs))
        seeds.append(f'filter("^({sources})$", kind("source file", $graph))')
    if build_packages:
        prefixes = '|'.join(re.escape(f'//{package}:') for package in sorted(build_packages))
        seeds.append(f'filter("^({prefixes})", $graph)')
    affected = set()
    if seeds:
        query = (
            f'let proofs = set({" ".join(sorted(DAEMON_LIVE_PROOFS))}) in let graph = deps($proofs) in '
            f'$proofs intersect rdeps($graph, {" union ".join(seeds)})'
        )
        affected = proof_bazel_query(query, cwd)
        if affected - DAEMON_LIVE_PROOFS:
            sys.exit(f'Unexpected daemon live proof query result: {sorted(affected - DAEMON_LIVE_PROOFS)}')
    if loads:
        for proof in sorted(DAEMON_LIVE_PROOFS - affected):
            if loads & proof_bazel_query(f'loadfiles(deps({proof}))', cwd):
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
     notes_changed, old_paths, script_tests) = changed_inputs(base, head)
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
            base, head, old_tree, new_tree, build_packages, package_proofs, old_paths, paths,
        )
    print(f'{mode.capitalize()}: {len(labels)} targets', file=sys.stderr)
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger')):
        sys.exit(__doc__)
    select(*sys.argv[1:])
