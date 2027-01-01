#!/usr/bin/env python3
"""Run ci-required.py BASE_SHA TESTED_SHA [required|larger|medium] from the tested checkout.

Required mode needs GITHUB_WORKSPACE to point to the comparison base checkout.
"""

import ast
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
    # Its image builds it with the toolchain of the pinned Tailscale release, which refuses a later go line.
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
DISPATCH_WEB = 'packages/dispatch'
DISPATCH_TEST_INPUTS = {
    'bazel/sh': {'browser_cover_pod_test'},
    'packages/contracts': {
        'e2e_cross_build_roster', 'expert_path_access_test', 'fake_broker_pane_sessions_test', 'harness_restart_test',
        'heavy_bodies_digests_test', 'hookless_reset_test', 'local_instance_support_test', 'preview_copy_test',
        'preview_first_word_timing_test', 'preview_links_seed_test', 'referenced_by_reading_test',
        'stub_recordings_test',
    },
    DISPATCH + '/githubapi': {'stub_recordings_test'},
    DISPATCH + '/pmdoc': {'preview_links_seed_test', 'referenced_by_reading_test'},
    DISPATCH + '/pmdoc/heavybodies': {'heavy_bodies_digests_test'},
    DISPATCH + '/refs': {'preview_links_seed_test', 'referenced_by_reading_test'},
    'packages/design': {'route_budget_test'},
    'packages/envoy/scripts': {'pg_url_test', 'release_smoke_test'},
    'packages/test-fixtures': {
        'fake_broker_pane_sessions_test', 'fake_github_pull_ids_test', 'harness_restart_test',
        'hookless_reset_test', 'listening_addr_test', 'preview_links_seed_test', 'release_smoke_test',
        'run_server_test', 'stub_recordings_test',
    },
    'scripts/e2e/lib': {'harness_restart_test', 'hookless_reset_test'},
}
NOTE_CHECK = f'//{DISPATCH}/architecture/notes:notes_front_matter_test'
FENCE = DISPATCH + '/legion/fencemodel'
API = DISPATCH + '/api'
SERVED_ROUTES = API + '/tests/routes'
FENCE_INPUTS = {FENCE, 'tests/models', *(DISPATCH + '/' + name for name in (
    'legion', 'api', 'api/apicode', 'api/core', 'api/core/requestkit', 'api/legion', 'api/usecases', 'store', 'processes',
))}
AGENT_SESSION = 'packages/daemon/internal/core/agentsession'
AGENT_SESSION_LEAN = AGENT_SESSION + '/lean'
BROKER_REFERENCE_SOURCES = 'packages/envoy'
BROKER_REFERENCE_PACKAGE = 'docs/site'
GRANT = 'packages/envoy/natsgrant'
ENVOY = 'packages/envoy'
DEAD_CODE = ENVOY + '/checks/dead-code'
SUBJECT_ORDER = ENVOY + '/checks/subject-order'
PLUGINS = ('packages/pi-envoy', 'packages/pi-legion')
BUNDLED_BY_PLUGINS = ('packages/contracts', 'packages/envoy-client', 'packages/pi-shared')
SCHEMAS_AT_IMPORT = {'bun_test_schemas_at_import'}
API_DOCUMENT = re.compile(r'packages/contracts/(schemas/dispatch-openapi(-v2|-test-hooks)?/.+|'
                          r'scripts/(gen-api|openapi-files)\.ts)')
API_LABELS = '//packages/contracts:api_(documents|generated)'
API_ROUTES = ':(glob)packages/contracts/schemas/dispatch-openapi*/paths/*'
API_DOCUMENT_READERS = {
    ENVOY + '/cmd/dispatch': {'openapi_check', 'openapi_hooks_check'},
    ENVOY + '/cmd/merge-bot-check': {'merge-bot-check_test'},
    'packages/pi-legion': {'bun_test_controller_p0_api_fields'},
    'scripts/search-measure': {'unittest_measure_test'},
}
REMOVED_ROUTE_READERS = {ENVOY + '/cmd/dispatch': {'dispatch_checkout_builds_test'}}
RELATED_TESTS = {
    'scripts': {'broker_role_inputs_test', 'bun_test_semantic_line_breaks_guides', 'check_biome_design',
                'check_biome_design_test', 'dispatch_broker_role_test', 'proof_selection_test'},
    FENCE: {'formal_model_dispatch_fence'},
    SERVED_ROUTES: {'no_database_test'},
    AGENT_SESSION_LEAN: {'step_agentsession_fixed_seed_test', 'step_agentsession_test'},
    'packages/daemon': {'worker_omp_pin_test'},
    'packages/envoy/infra/core': {'core_test'},
    'packages/envoy/infra/gcp': {'gcp_test', 'gcp_test_shard_2', 'gcp_test_shard_3', 'gcp_test_shard_4'},
    CENSUS: {'issue_key_census_test'},
    DEAD_CODE: {'deadcode_test', 'unused_test'},
    **API_DOCUMENT_READERS,
    **{plugin: SCHEMAS_AT_IMPORT | API_DOCUMENT_READERS.get(plugin, set()) for plugin in PLUGINS},
    **{package: names | API_DOCUMENT_READERS[package] for package, names in REMOVED_ROUTE_READERS.items()},
    BROKER_REFERENCE_PACKAGE: {'broker_reference_test', 'broker_refusals_test'},
    CLIENT: {'api_document_test'},
    DISPATCH_WEB: set().union(*DISPATCH_TEST_INPUTS.values()),
}
NAMED_LABELS = {f'//{package}:{name}' for package, names in RELATED_TESTS.items() for name in names}

ALWAYS_REQUIRED = {'//packages/envoy:edited_migrations', '//packages/envoy:squawk_migrations'}
BUILD_SERVICE_REQUIRED = {'//docs/site:typecheck', '//docs/site:build'}

KNOWN_FAILURES = {
    '//packages/envoy/cmd/dispatch:dispatch_event_wakes_load_test',
}


def git(*args):
    return subprocess.check_output(['git', *args]).decode('utf-8', 'surrogateescape')


SELECTOR = '.github/scripts/ci-required.py'


def known_failure_nodes(module):
    return [node for node in module.body
            if (isinstance(node, ast.Assign) and
                any(isinstance(target, ast.Name) and target.id == 'KNOWN_FAILURES' for target in node.targets)) or
            (isinstance(node, ast.AnnAssign) and node.value is not None and
             isinstance(node.target, ast.Name) and node.target.id == 'KNOWN_FAILURES')]


def listed_failures(module):
    """The KNOWN_FAILURES that a selector's syntax tree assigns last, read without running the selector."""
    nodes = known_failure_nodes(module)
    if not nodes:
        return set()
    try:
        labels = ast.literal_eval(nodes[-1].value)
    except (TypeError, ValueError):
        labels = None
    if not (labels == {} or (isinstance(labels, set) and all(isinstance(label, str) for label in labels))):
        sys.exit(f'KNOWN_FAILURES in {SELECTOR} must be a set of label strings: the selector reads it without '
                 'running the file.')
    return set(labels)


def selector_module(commit):
    if not git('ls-tree', commit, '--', SELECTOR):
        return None
    try:
        return ast.parse(subprocess.check_output(['git', 'show', f'{commit}:{SELECTOR}']))
    except SyntaxError:
        sys.exit(f'{SELECTOR} at {commit} does not parse.')


def quarantined(base, head):
    """KNOWN_FAILURES of the tested merge when the change only adds to that list, else nothing."""
    changed = git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    if changed != SELECTOR + '\0':
        return set()
    old, new = selector_module(base), selector_module(head)
    if old is None or new is None:
        return set()
    nodes = known_failure_nodes(old) + known_failure_nodes(new)
    values = [node.value for node in nodes]
    for node in nodes:
        node.value = ast.Constant(None)
    if ast.dump(old) != ast.dump(new):
        return set()
    for node, value in zip(nodes, values):
        node.value = value
    listed = listed_failures(new)
    return listed if listed_failures(old) <= listed else set()


def build_service():
    return os.environ.get('LEGION_BUILD_SERVICE') == 'true' and bool(os.environ.get('ACTIONS_ID_TOKEN_REQUEST_URL'))


def head_startup():
    """Build and test's Bazel startup options, for a query in the tested checkout.

    Build and test signs in to the build service when it has the BUILD_SERVICE secret (LEGION_TESTED_BUILD_SERVICE,
    the same switch) and the job may request an OIDC token, and then ci-build-and-test.sh gives its Bazel server an
    8 GiB heap. A query here starts that checkout's server first, so with the same option Bazel keeps that server for
    the tests instead of restarting it. The plan's switch (build_service) decides the selection, not this.
    """
    signs_in = os.environ.get('LEGION_TESTED_BUILD_SERVICE') == 'true' and all(
        os.environ.get(name) for name in ('ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'))
    return ['--host_jvm_args=-Xmx8g'] if signs_in else []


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


def changed_inputs(base, head, *, exclude_docs=False):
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
    documents_changed = False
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
        documents_changed |= API_DOCUMENT.fullmatch(path) is not None or (
            path == 'packages/contracts/BUILD.bazel' and status == 'M' and documents_rule(base) != documents_rule(head))
        if is_broker_input(path):
            script_tests.add('dispatch_broker_role_test')
        if is_proof_selection_input(path):
            script_tests.add('proof_selection_test')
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
            guide = is_guide(path, package)
            if exclude_docs and (guide or PurePosixPath(path).name == 'README.md' or
                                 (path.startswith('docs/') and path.endswith(('.md', '.mdx')))):
                continue
            packages.add(package)
            if declaration and (parents[0] if boundary else package) in BROKER_DECLARATION_PACKAGES:
                script_tests.add('broker_role_inputs_test')
            if guide:
                script_tests.add('bun_test_semantic_line_breaks_guides')
        if module := next((parent for parent in parents if parent in VETS), None):
            modules.add(module)
        if path in ('go.mod', 'go.sum') and root_module(paths):
            modules.update(VETS)
            native.update(tree for tree in NATIVE_VETS if tree in paths and f'{tree}/go.mod' not in paths)
        if path == workspace_manifest(paths):
            native.update(tree for tree, go in NATIVE_VETS.items() if go is None and f'{tree}/go.mod' in paths)
        tree = old_paths if status == 'D' else paths
        for parent in parents:
            if parent in NATIVE_VETS or str(PurePosixPath(parent, 'go.mod')) in tree:
                native.add(parent)
                break
    return (packages & before.keys(), packages & after.keys(), modules, native, paths, before, after,
            entries, build_changed, notes_changed, documents_changed, script_tests)


def documents_rule(commit):
    build = ast.parse(git('show', f'{commit}:packages/contracts/BUILD.bazel'))
    return [ast.dump(call) for call in ast.walk(build) if isinstance(call, ast.Call) and any(
        keyword.arg == 'name' and getattr(keyword.value, 'value', None) == 'api_documents' for keyword in call.keywords)]


def operations(commit, path):
    return json.loads(git('show', f'{commit}:{path}')).keys()


def routes_removed(base, head):
    fields = iter(git('diff', '--name-status', '--no-renames', '-z', base, head, '--', API_ROUTES).split('\0')[:-1])
    return any(status == 'D' or status == 'M' and not operations(base, path) <= operations(head, path)
               for status, path in zip(fields, fields, strict=True))


def root_module(paths):
    """Whether the Go trees are packages of one module at the repository's root, not modules of a workspace."""
    return 'go.mod' in paths and 'go.work' not in paths


def workspace_manifest(paths):
    """The file that names the Go of the native vets."""
    return 'go.mod' if root_module(paths) else 'go.work'


def owners(base, head):
    return changed_inputs(base, head)[:5]


def within(package, tree):
    return package == tree or package.startswith(tree + '/')


def changes_envoy_module(changed):
    return any(within(name, ENVOY) and not within(name, ENVOY + '/infra') for name in changed)


def dead_code_targets(changed):
    if not changes_envoy_module(changed):
        return {}
    server = any(within(name, tree) for name in changed for tree in (ENVOY + '/cmd/dispatch', DISPATCH))
    return {DEAD_CODE: RELATED_TESTS[DEAD_CODE] if server else {'deadcode_test'}}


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
        targets.update(dict.fromkeys(PLUGINS, SCHEMAS_AT_IMPORT))
    if changed & FENCE_INPUTS:
        targets[FENCE] = RELATED_TESTS[FENCE]
    if any(within(name, tree) for name in changed for tree in (API, DISPATCH + '/routes')):
        targets[SERVED_ROUTES] = RELATED_TESTS[SERVED_ROUTES]
    if any(within(name, AGENT_SESSION) for name in changed):
        targets[AGENT_SESSION_LEAN] = RELATED_TESTS[AGENT_SESSION_LEAN]
    if changed & {'', 'bazel/tools'}:
        targets['packages/daemon'] = RELATED_TESTS['packages/daemon']
    if GRANT in changed:
        for package in ('packages/envoy/infra/core', 'packages/envoy/infra/gcp'):
            targets[package] = RELATED_TESTS[package]
    if census:
        targets[CENSUS] = RELATED_TESTS[CENSUS]
    if any(name == BROKER_REFERENCE_SOURCES or name.startswith(BROKER_REFERENCE_SOURCES + '/') for name in changed):
        targets[BROKER_REFERENCE_PACKAGE] = RELATED_TESTS[BROKER_REFERENCE_PACKAGE]
    if changed & CLIENT_INPUTS or any(
            name == tree or name.startswith(tree + '/') for name in changed for tree in CLIENT_INPUT_TREES):
        targets[CLIENT] = RELATED_TESTS[CLIENT]
    if dispatch_tests := {name for tree, names in DISPATCH_TEST_INPUTS.items()
                          if any(within(package, tree) for package in changed) for name in names}:
        targets[DISPATCH_WEB] = dispatch_tests
    return labels_in(targets, definitions)


def labels_in(targets, definitions):
    if unnamed := sorted({f'//{package}:{name}' for package, names in targets.items() for name in names} - NAMED_LABELS):
        sys.exit(f'RELATED_TESTS does not name the related tests {unnamed}: name them, so that the selector '
                 'guards them.')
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


def is_go_file(path, mode):
    return path.endswith('.go') and mode not in ('040000', '160000')


def workspace_go(paths):
    """The Go that the workspace names, or the one module at the repository's root: its toolchain line, else its go line."""
    manifest = workspace_manifest(paths)
    if paths.get(manifest) not in ('100644', '100755'):
        sys.exit(f'Expected a regular tracked {manifest}, which names the Go of the native vets')
    text = Path(manifest).read_bytes().decode()  # Go ends a line at a newline alone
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
            files = [path for path, mode in paths.items() if path.startswith(prefix) and is_go_file(path, mode)]
            if not module and root_module(paths):
                files = [path for path in files if has_no_vet(path, paths)]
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


def bazel_query(query, *flags, cwd=None):
    base_bazel = os.environ.get('LEGION_TARGET_BAZEL') if cwd else None
    return subprocess.check_output([
        base_bazel or os.environ.get('BAZEL') or 'bazel', *([] if cwd else head_startup()), 'query',
        '--package_path=%workspace%', '--nokeep_going', '--order_output=no', *flags, query,
    ], cwd=cwd, text=True)


def names_bound(text, uses):
    for statement in ast.parse(text).body:
        if not uses.search(ast.get_source_segment(text, statement)):
            continue
        if isinstance(statement, ast.FunctionDef):
            yield statement.name
        elif isinstance(statement, ast.Assign):
            yield from (node.id for target in statement.targets for node in ast.walk(target)
                        if isinstance(node, ast.Name))
        elif isinstance(statement, ast.Expr) and isinstance(statement.value, ast.Call):
            yield from (word.arg for word in statement.value.keywords if uses.search(ast.unparse(word.value)))


def document_packages(commit, definitions):
    names, known = {API_LABELS}, set()
    while names != known:
        known = set(names)
        uses = '|'.join(sorted(names))
        files = git('grep', '-lzwE', uses, commit, '--', '*BUILD', '*BUILD.bazel', '*.bzl').split('\0')[:-1]
        for file in files:
            if file.endswith('.bzl'):
                names.update(names_bound(git('show', file), re.compile(rf'(?<!\w)({uses})(?!\w)')))
    parents = ([parent.as_posix() if parent.parts else '' for parent in PurePosixPath(file.partition(':')[2]).parents]
               for file in files)
    return {next(parent for parent in above if parent in definitions) for above in parents}


def route_tests(commit, definitions):
    # Bazel needs a minute or more to load all of //..., so the query reads only these packages.
    packages = ' '.join(f'//{package}:*' for package in sorted(document_packages(commit, definitions)))
    held = ' union '.join(rf'attr({name}, "{API_LABELS}[,\]]", $all)' for name in ('data', 'generated', 'srcs'))
    labels = bazel_query(rf'let all = set({packages}) in let held = {held} in attr(size, "^small$", '
                         r'kind(".*_test rule$", $held union same_pkg_direct_rdeps($held))) '
                         r'except attr(tags, "[\[ ]manual[,\]]", $all)', '--output=label').split()
    if not labels:
        sys.exit('No small test holds the API documents of //packages/contracts, so nothing checks a removed route.')
    return set(labels)


def query_labels(packages, mode, *, cwd=None, related=(), extra_tests=()):
    changed = packages
    packages = packages | {label[2:].partition(':')[0] for label in related}
    patterns = [f'//{package}:*' for package in sorted(packages)]
    patterns.extend(sorted(extra_tests))
    if not patterns:
        return set()
    pool = f'set({" ".join(patterns)})'
    if mode in ('rules', 'test rules'):
        rules = 'kind(".* rule$", $pool)'
    else:
        sizes = {'required': '^small$', 'larger': '^(medium|large|enormous)$', 'medium': '^medium$'}[mode]
        rules = f'attr(size, "{sizes}", kind(".*_test rule$", $pool))'
    query = f'let pool = {pool} in {rules} ' + r'union filter(":BUILD(\.bazel)?$", $pool)'
    query_flags = ['--lockfile_mode=error'] if mode == 'medium' else []
    rows = bazel_query(query, '--output=streamed_jsonproto', '--proto:output_rule_attrs=tags',
                       '--noproto:rule_inputs_and_outputs', *query_flags, cwd=cwd)
    loaded, labels, skipped = set(), set(), {}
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
        elif entry['type'] == 'RULE' and mode == 'test rules':
            if rule['ruleClass'].endswith('_test'):
                labels.add(label)
        elif entry['type'] == 'RULE' and rule['ruleClass'].endswith('_test'):
            tags = {tag for attr in rule.get('attribute', []) if attr['name'] == 'tags'
                    for tag in attr.get('stringListValue', [])}
            if (package in changed or label in related or extra) and 'manual' not in tags:
                blocked = tags & {'requires-userns', 'requires-docker'} if mode == 'medium' else set()
                if blocked:
                    skipped[label] = ', '.join(sorted(blocked))
                else:
                    labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    for label, tags in sorted(skipped.items()):
        print(f'Not run in train pod: {label} ({tags})', file=sys.stderr)
    return labels


def base_tests(base, packages, related, extra_tests, protected):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    labels = query_labels(packages, 'required', cwd=workspace, related=related, extra_tests=extra_tests)
    return labels.difference(set(KNOWN_FAILURES) - NAMED_LABELS) | (labels & protected)


def refuse_missing_extra_tests(missing):
    if missing:
        sys.exit(f'Required test is not a small nonmanual test rule: {" ".join(sorted(missing))}\n'
                 'Keep a small nonmanual test at each label, or first merge a selector that names the new test '
                 'while keeping the old one. Remove the old test in a second merge.')


def check_demotions(missing, packages, protected):
    refuse_missing_extra_tests(missing & protected)
    affected = {label[2:].partition(':')[0] for label in missing}
    present = query_labels(affected & packages, 'rules')
    refused = False
    for label in sorted(missing):
        if label not in present and label not in NAMED_LABELS:
            message = 'Removed or renamed required test'
        elif label in DEMOTION_EXCEPTIONS:
            message = 'Approved change to required test'
        else:
            refused = True
            message = ('Required test is no longer small and nonmanual' if label in present else
                       'Removed or renamed a required test that the selector names')
        print(f'{message}: {label}', file=sys.stderr)
    if refused:
        sys.exit('For an intentional change, first get an exception for the exact label in DEMOTION_EXCEPTIONS '
                 'approved and merged separately on main, or for a label that RELATED_TESTS names, merge a selector '
                 'that no longer names it. Or keep a small nonmanual test at that label '
                 'and add larger coverage at another label.')


def check_kept(omitted, packages):
    present = query_labels({label[2:].partition(':')[0] for label in omitted} & packages, 'test rules')
    gone = sorted(omitted - present)
    for label in gone:
        print(f'No test rule in the merge for a check that every pull request runs: {label}', file=sys.stderr)
    if gone:
        sys.exit('KNOWN_FAILURES omits that check from each run, so no run would show that it is gone or no longer '
                 'a test. For an intentional change, first merge a selector that no longer adds it to every pull '
                 'request.')


WORKSPACE_GUARDS = ('//bazel/go:check_go_modules_listed', '//bazel/go:check_go_pins', '//bazel/go:check_go_work_sum')


def workspace_changed(base, head):
    return bool(git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--',
                    'go.work', 'go.work.sum', ':(glob)**/go.mod', ':(glob)**/go.sum',
                    ':(glob)**/*Dockerfile'))


def macros_changed(base, head):
    return bool(git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--',
                    ':(glob)**/*.bzl'))


def gazelle_changed(base, head):
    diff = ('--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    if git('diff', '--name-only', *diff, *GAZELLE_INPUTS):
        return True
    fields = iter(git('diff', '--name-status', *diff).split('\0')[:-1])
    changes = list(zip(fields, fields, strict=True))
    for commit, statuses in ((head, 'AMT'), (base, 'DT')):
        changed = [(status, path) for status, path in changes
                   if status in statuses and (path.endswith('.go') or status in 'AD')]
        if not changed:
            continue
        builds, paths = tree_files(commit)
        go = {path.rpartition('/')[0] for path, mode in paths.items() if is_go_file(path, mode)}
        for status, path in changed:
            parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
            if is_go_file(path, paths[path]):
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
    status_pipe = vet_status_pipe() if mode != 'medium' else None
    (before, packages, modules, native, paths, old_tree, new_tree, entries, build_changed,
     notes_changed, documents_changed, script_tests) = changed_inputs(base, head, exclude_docs=mode == 'medium')
    related, previous, guarded = set(), set(), set()
    order = {SUBJECT_ORDER} if mode == 'required' and changes_envoy_module(before | packages) else set()
    extra_tests = set()
    if mode == 'required':
        triggered = {GAZELLE_TEST: build_changed or gazelle_changed(base, head), NOTE_CHECK: notes_changed}
        extra_tests = {label for label, selected in triggered.items() if selected}
        changed = before | packages
        census = census_wanted(changed, census_inputs(base))
        readers = API_DOCUMENT_READERS if documents_changed else {}
        removed = REMOVED_ROUTE_READERS if routes_removed(base, head) else {}
        compared = (related_targets(changed, old_tree, script_tests, census) | labels_in(readers, old_tree) |
                    labels_in(removed, old_tree))
        gone = sorted(label for label in compared
                      if label[2:].partition(':')[0] not in new_tree and label not in DEMOTION_EXCEPTIONS)
        if gone:
            sys.exit(f'The change removes the package of {", ".join(gone)}')
        if census and CENSUS not in new_tree:
            sys.exit(f'No BUILD file for test package {CENSUS!r}')
        related = (related_targets(changed, new_tree, script_tests, census) | labels_in(readers, new_tree) |
                   labels_in(removed, new_tree))
        if macros_changed(base, head):
            compared |= labels_in(RELATED_TESTS, old_tree)
            guarded = {label for label in labels_in(RELATED_TESTS, new_tree) - related
                       if label[2:].partition(':')[0] not in packages}
        previous = base_tests(base, before | (order & old_tree.keys()), compared, extra_tests, triggered.keys())
    workspace_tests = ()
    if mode != 'medium' and workspace_changed(base, head):
        workspace_tests = ('//bazel/go:check_go_mod_tidy',) if root_module(paths) else WORKSPACE_GUARDS
    labels = query_labels(packages | (order & new_tree.keys()), mode, related=related | guarded,
                          extra_tests=extra_tests.union(workspace_tests))
    for package in sorted(packages):
        print(f'Changed package: //{package}', file=sys.stderr)
    if mode == 'required':
        refuse_missing_extra_tests(extra_tests - labels)
        check_demotions(previous - labels, new_tree.keys(), triggered.keys())
        unlisted = related - labels - DEMOTION_EXCEPTIONS
        if unlisted:
            sys.exit(f'Bazel lists no small nonmanual test at {", ".join(sorted(unlisted))}')
        labels.difference_update(guarded)
        if removed:
            labels.update(route_tests(head, new_tree))
        vet_native_modules(native, paths, status_pipe)
        required = ALWAYS_REQUIRED | (BUILD_SERVICE_REQUIRED if build_service() else set())
        check_kept((ALWAYS_REQUIRED | BUILD_SERVICE_REQUIRED).intersection(KNOWN_FAILURES), new_tree.keys())
        listed = required.intersection(quarantined(base, head)).difference(KNOWN_FAILURES)
        labels.update(required)
        for label in sorted(labels.intersection(KNOWN_FAILURES)):
            print(f'Omitted from required check (fails on main): {label}', file=sys.stderr)
        for label in sorted(listed):
            print(f'Omitted from required check (this change only adds it to KNOWN_FAILURES): {label}', file=sys.stderr)
        labels.difference_update(KNOWN_FAILURES, listed)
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
    if len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger', 'medium')):
        sys.exit(__doc__)
    try:
        select(*sys.argv[1:])
    except (SystemExit, OSError, subprocess.CalledProcessError, ValueError, KeyError, TypeError) as error:
        if sys.argv[3:] != ['medium']:
            raise
        sys.exit(f'UNKNOWN: {error}')
