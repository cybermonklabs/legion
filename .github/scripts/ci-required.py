#!/usr/bin/env python3
"""Run ci-required.py BASE_SHA TESTED_SHA [required|larger|medium] from the tested checkout.

Required mode needs GITHUB_WORKSPACE to point to the comparison base checkout.

ci-required.py graph-key SHA prints the key of SHA's inputs of the Bazel graph of the tests that the selection takes
from a graph (dispatch_graph), and ci-required.py graph-saved SHA prints true when the graph in the file that
LEGION_DISPATCH_GRAPH names has those inputs. ci-required.py graph SHA, with GITHUB_WORKSPACE checked out at SHA, writes
the graph of SHA to that file unless it has them already, for selections whose comparison base has those inputs.
ci-required.py graph-check SHA then fails when that graph does not hold DISPATCH_TEST_INPUTS, GRAPH_FILE_READERS or
GRAPH_GAPS.
"""

import ast
import hashlib
import importlib.util
import json
import os
import re
import runpy
import stat
import subprocess
import sys
import tempfile
import time
from collections import deque
from functools import cache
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

DAEMON_LIVE_PROOFS = {
    '//scripts:child_adoption_test',
    '//scripts:composed_workflows_test',
}

PROOF_NONPACKAGE_FILES = {'README.md', 'AGENTS.md', 'ARCHITECTURE.md', 'STRATEGY.md', 'CONTRIBUTING.md', 'LICENSE'}

DISPATCH = 'packages/envoy/internal/dispatch'
DISPATCH_API = DISPATCH + '/api'
CENSUS = DISPATCH_API + '/tests/issues'
CENSUS_INPUTS = DISPATCH_API + '/testdata/issue_key_census_inputs.txt'
CLIENT = 'packages/daemon/internal/dispatch'
CLIENT_INPUTS = {'packages/contracts', 'packages/envoy/internal/contracts', 'packages/envoy/steprecord'}
CLIENT_INPUT_TREES = ('packages/daemon', 'packages/envoy/dispatchwire')
DISPATCH_WEB = 'packages/dispatch'
# The selector takes the small tests of packages/dispatch, and GRAPH_TESTS, that a change reaches from Bazel's graph of
# the comparison base (dispatch_graph). Each row here names tests that read a tree in that graph. A row that the graph
# does not hold fails .github/workflows/dispatch-graph.yaml on main and makes a selection take each small test of
# packages/dispatch and GRAPH_TESTS (broken_dispatch_rows), so a query that loses readers cannot select fewer tests.
# RELATED_TESTS names them against removal. A row selects nothing.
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
# Tests outside packages/dispatch that the graph also takes. legiond_test checks the modules that legiond links against
# the daemon's go.mod and go.sum, which it reads through //:go_work, and it builds the daemon's packages, so a change in
# any of them must select it.
LEGIOND_TEST = '//packages/daemon/cmd/legiond:legiond_test'
GRAPH_TESTS = {LEGIOND_TEST}
# Files that the graph must show as inputs of these tests, as it must hold each row of DISPATCH_TEST_INPUTS.
GRAPH_FILE_READERS = {'//packages/daemon:go.mod': {LEGIOND_TEST}, '//packages/daemon:go.sum': {LEGIOND_TEST}}
# Narrower rows for files that a repository rule reads, each of which otherwise selects every test of the graph. A key
# is a package and a file of it, as changed_inputs gives it, and a value names the targets of the graph that take what
# the rule reads from the file: a change of the file selects the tests that read one of them.
GRAPH_GAPS = {
    ('packages/envoy/scripts', 'dispatch-build-pins.txt'): {'//packages/envoy/scripts:dispatch_previous_release'},
}
DISPATCH_GRAPH_QUERY = (f'let tests = attr(size, "^small$", kind(".*_test rule$", //{DISPATCH_WEB}:* + '
                        f'set({" ".join(sorted(GRAPH_TESTS))}))) in '
                        'let inputs = deps($tests) in $inputs + buildfiles($inputs)')
GRAPH_KEY_NAMES = frozenset({
    'BUILD', 'BUILD.bazel', 'MODULE.bazel', 'MODULE.bazel.lock', 'REPO.bazel', 'WORKSPACE', 'WORKSPACE.bazel',
    'WORKSPACE.bzlmod', '.bazelrc', '.bazelversion', '.bazelignore', 'go.mod', 'go.sum', 'go.work', 'go.work.sum',
})
GRAPH_KEY_SUFFIXES = ('.bzl', '.scl', '.MODULE.bazel', '.bazelrc')
VET_TAGS_REPOSITORY = 'legion_vet_tags'
VET_TAG_MATRIX = 'bazel/go/vet_tag_matrix.py'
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
MOUNTS_ROUTES = (API, DISPATCH + '/routes', DISPATCH + '/app', DISPATCH + '/platform/routing', ENVOY + '/cmd/dispatch')
DEAD_CODE = ENVOY + '/checks/dead-code'
SUBJECT_ORDER = ENVOY + '/checks/subject-order'
PLUGINS = ('packages/pi-envoy', 'packages/pi-legion')
BUNDLED_BY_PLUGINS = ('packages/contracts', 'packages/envoy-client', 'packages/pi-shared')
SCHEMAS_AT_IMPORT = {'bun_test_schemas_at_import'}
API_DOCUMENT = re.compile(r'packages/contracts/(schemas/dispatch-openapi(-v2|-internal|-test-hooks)?/.+|'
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
    'packages/daemon/cmd/legiond': {'legiond_test'},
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
    (before, after, modules, native, paths, old_tree, new_tree, entries, build_packages,
     notes, documents, _, _, dispatch_inputs, script_tests) = classify_changed_inputs(
         base, head, exclude_docs=exclude_docs)
    return (before, after, modules, native, paths, old_tree, new_tree, entries, bool(build_packages),
            notes, documents, dispatch_inputs, script_tests)


def classify_changed_inputs(base, head, *, proof_mode=False, exclude_docs=False):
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
    script_tests, dispatch_inputs, shadowed_builds = set(), set(), set()
    entries = False
    notes_changed = False
    documents_changed = False
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        if proof_mode and path.rsplit('/', 1)[-1] == 'BUILD' and all(
            tree.get(f'{path}.bazel') in ('100644', '100755') for tree in (old_paths, paths)
        ):
            package = path.rpartition('/')[0]
            shadowed_builds.add(f'//{package}:BUILD')
            continue
        entry = CHANGELOG_ENTRY.fullmatch(path)
        modes = {tree[path] for tree in (old_paths, paths) if path in tree}
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = ((is_package_build(path, old_paths) or is_package_build(path, paths)) if proof_mode else
                    PurePosixPath(path).name in ('BUILD', 'BUILD.bazel'))
        if entry and entry[1] in CHANGELOG_PACKAGES and modes <= {'100644', '100755'}:
            entries = True
            continue
        if (owner := next((parent for parent in parents if parent in before), None)) is not None:
            whole = boundary or status == 'A'
            dispatch_inputs.add((owner, None if whole else path.removeprefix(owner + '/' if owner else '')))
        if boundary and (outer := next((parent for parent in parents if parent in after), None)) is not None:
            dispatch_inputs.add((outer, None))
        declaration = boundary or path.endswith('.bzl') or path.startswith('bazel/patches/')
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
            if package is None and proof_mode:
                continue
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            guide = is_guide(path, package)
            if exclude_docs and (guide or PurePosixPath(path).name == 'README.md' or
                                 (path.startswith('docs/') and path.endswith(('.md', '.mdx')))):
                continue
            packages.add(package)
            # A boundary change moves inputs below it, without changing the parent BUILD.
            if boundary and (not proof_mode or package == parents[0]):
                build_packages.add(package)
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
            entries, build_packages, notes_changed, documents_changed, old_paths, shadowed_builds, dispatch_inputs,
            script_tests)


def documents_rule(commit):
    build = ast.parse(git('show', f'{commit}:packages/contracts/BUILD.bazel'))
    return [ast.dump(call) for call in ast.walk(build) if isinstance(call, ast.Call) and any(
        keyword.arg == 'name' and getattr(keyword.value, 'value', None) == 'api_documents' for keyword in call.keywords)]


def routes_removed(base, head):
    rows = git('diff', '--raw', '--no-abbrev', '--no-renames', '-z', base, head, '--', API_ROUTES).split('\0')[:-1:2]
    files = [row.split()[2:] for row in rows]
    edited = [(old, new) for old, new, status in files if status == 'M']
    texts = blob_texts({blob for pair in edited for blob in pair})
    operations = {blob: json.loads(text).keys() for blob, text in texts.items()}
    return any(status == 'D' for *_, status in files) or any(
        not operations[old] <= operations[new] for old, new in edited)


def root_module(paths):
    """Whether the Go trees are packages of one module at the repository's root, not modules of a workspace."""
    return 'go.mod' in paths and 'go.work' not in paths


def workspace_manifest(paths):
    """The file that names the Go of the native vets."""
    return 'go.mod' if root_module(paths) else 'go.work'


def reads_dispatch_graph(changed, old_tree, dispatch_inputs):
    """Whether a required selection reads the comparison base's graph of the small tests of packages/dispatch: the
    change has an input of the graph and does not already select each package whose tests the graph serves."""
    graphed = {DISPATCH_WEB, *(label[2:].partition(':')[0] for label in GRAPH_TESTS)}
    return DISPATCH_WEB in old_tree and bool(dispatch_inputs) and not graphed <= changed


def owners(base, head):
    """The changed packages, the changed vetted modules, the head's paths, and whether a required selection reads the
    graph of the small tests of packages/dispatch."""
    before, packages, modules, _, paths, old_tree, *_, dispatch_inputs, _ = changed_inputs(base, head)
    return packages, modules, paths, reads_dispatch_graph(before | packages, old_tree, dispatch_inputs)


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
    if any(within(name, tree) for name in changed for tree in MOUNTS_ROUTES):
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


def query_word(value):
    for quote in ('"', "'"):
        if quote not in value:
            return f'{quote}{value}{quote}'
    raise ValueError(f'Cannot use both quote characters in a Bazel query word: {value!r}')


def query_scope(label):
    if not label.startswith('//'):
        return None
    package = label[2:].rpartition(':')[0]
    # A relative pattern lets Bazel distinguish a package directory from label punctuation or a recursive pattern.
    return package if (':' in package or '...' in package.split('/') or ('"' in package and "'" in package)) else None


def scoped_query_targets(patterns):
    groups = {}
    for pattern in patterns:
        groups.setdefault(query_scope(pattern), []).append(pattern)
    for scope, group in groups.items():
        yield query_target_expression(group, scope), scope


def query_target_expression(patterns, scope):
    words, expressions = [], []
    for pattern in patterns:
        package, separator, target = pattern.rpartition(':')
        if not (package.startswith(('//', '@@')) and separator):
            raise ValueError(f'Invalid Bazel query target pattern: {pattern!r}')
        if scope is not None and package != f'//{scope}':
            raise ValueError(f'Bazel query pattern {pattern!r} is outside {scope!r}')
        word = pattern if scope is None else f':{target}'
        if '"' not in word or "'" not in word:
            words.append(query_word(word))
            continue
        # A target name with both delimiters can be matched inside its own package.
        pool = f'{package}:*' if scope is None else ':*'
        literal = query_word(f'^{label_regex((pattern,))}$')
        expressions.append(f'filter({literal}, {query_word(pool)})')
    if words:
        expressions.insert(0, f'set({" ".join(words)})')
    return ' union '.join(expressions)


def query_scope_options(cwd, scope):
    if scope is None:
        return []
    # Let Bazel resolve package-relative query words while its client reads rc files from the workspace root.
    return [f'--client_cwd={Path(cwd or ".").resolve() / scope}']


def names_in(*nodes):
    return [part.id for node in nodes for part in ast.walk(node) if isinstance(part, ast.Name)]


def names_bound(text, uses):
    for statement in ast.parse(text).body:
        if not uses.search(ast.get_source_segment(text, statement)):
            continue
        match statement:
            case ast.FunctionDef():
                yield statement.name
            case ast.Assign():
                yield from names_in(*statement.targets)
            case ast.AugAssign():
                yield from names_in(statement.target)
            case ast.Expr(value=ast.Call(func=ast.Name(id='load'), keywords=aliases)):
                yield from (alias.arg for alias in aliases if uses.search(ast.unparse(alias.value)))
            case _:
                yield from names_in(statement)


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
    packages = ' '.join(f'//{package}:*' for package in sorted(document_packages(commit, definitions)))
    held = ' union '.join(rf'attr({name}, "{API_LABELS}[,\]]", $all)' for name in ('data', 'generated', 'srcs'))
    rows = query_rows(rf'let all = set({packages}) in let held = {held} in attr(size, "^small$", '
                      r'kind(".*_test rule$", $held union same_pkg_direct_rdeps($held))) '
                      r'except attr(tags, "[\[ ]manual[,\]]", $all)')
    if not rows:
        sys.exit('No small test holds the API documents of //packages/contracts, so nothing checks a removed route.')
    return {entry['rule']['name'] for _, entry in rows}


def query_labels(packages, mode, *, cwd=None, related=(), extra_tests=(), all_packages=False):
    changed = packages
    packages = packages | {label[2:].partition(':')[0] for label in related}
    patterns = ['//...:*'] if all_packages else [
        *(f'//{package}:*' for package in sorted(packages)), *sorted(extra_tests),
    ]
    if not patterns:
        return set()
    if mode in ('rules', 'test rules'):
        rules = 'kind(".* rule$", $pool)'
    else:
        sizes = {'required': '^small$', 'larger': '^(medium|large|enormous)$', 'medium': '^medium$'}[mode]
        rules = f'attr("size", {query_word(sizes)}, kind(".*_test rule$", $pool))'
    config, env = (selection_inputs()['test_query_options'](mode, configured=False) if all_packages else
                   (['--config=ci'] if mode == 'larger' else [], None))
    query_flags = ['--lockfile_mode=error'] if mode in ('medium', 'larger') else []
    pools = [(query_target_expression(patterns, None), None)] if all_packages else scoped_query_targets(patterns)
    loaded, labels, skipped = set(), set(), {}
    rows = []
    for pool, scope in pools:
        query = f'let pool = {pool} in {rules} ' + r'union filter(":BUILD(\.bazel)?$", $pool)'
        rows.extend(query_rows(query, cwd=cwd, attrs='tags', config=config, scope=scope, flags=query_flags, env=env))
    for row, entry in rows:
        rule = entry.get('rule')
        label = (rule or entry['sourceFile'])['name']
        package, _, target = label.removeprefix('//').partition(':')
        extra = label in extra_tests
        if not label.startswith('//') or (not all_packages and package not in packages and not extra) or target == '*':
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
            if (all_packages or package in changed or label in related or extra) and 'manual' not in tags:
                blocked = tags & {'requires-userns', 'requires-docker'} if mode == 'medium' else set()
                if blocked:
                    skipped[label] = ', '.join(sorted(blocked))
                else:
                    labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if not all_packages and packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    for label, tags in sorted(skipped.items()):
        print(f'Not run in train pod: {label} ({tags})', file=sys.stderr)
    return labels


def proof_catalog(packages, mode, extra_tests, moved_loads):
    packages = set(packages)
    while True:
        try:
            return query_labels(packages, mode, extra_tests=extra_tests), packages
        except subprocess.CalledProcessError as error:
            if not moved_loads or error.returncode != 7 or not error.stderr:
                raise
            invalid = set()
            for line in error.stderr.splitlines():
                if not line.startswith('ERROR:'):
                    continue
                failure = re.fullmatch(
                    r"ERROR: error loading package '(.*)': (?:at .+?: )*Label '(.*)' is invalid because "
                    r"'(.*)' is a subpackage(?:; .*)?", line,
                )
                if not failure:
                    raise
                package, label, boundary = failure.groups()
                if package not in packages or moved_loads.get(label) != boundary:
                    raise
                if any(label.startswith(f'//{package}:') for label in extra_tests):
                    raise
                invalid.add(package)
            if not invalid:
                raise
            packages -= invalid


def comparison_workspace(base):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    return workspace


def base_tests(base, packages, related, extra_tests, protected):
    labels = query_labels(packages, 'required', cwd=comparison_workspace(base), related=related,
                          extra_tests=extra_tests)
    return labels.difference(set(KNOWN_FAILURES) - NAMED_LABELS) | (labels & protected)


def refuse_missing_extra_tests(missing):
    if missing:
        sys.exit(f'Required test is not a small nonmanual test rule: {" ".join(sorted(missing))}\n'
                 'Keep a small nonmanual test at each label, or first merge a selector that names the new test '
                 'while keeping the old one. Remove the old test in a second merge.')


def query_rows(query, *, cwd=None, attrs='', rule_inputs=False, flags=(), config=(), scope=None, env=None):
    """Bazel's rows for a query, each as its text and its object: from the comparison base's Bazel when cwd is the
    base's checkout, else from the tested checkout's Bazel with Build and test's startup options (head_startup)."""
    bazel = (os.environ.get('LEGION_TARGET_BAZEL') if cwd else None) or os.environ.get('BAZEL') or 'bazel'
    result = subprocess.run([
        bazel, *([] if cwd else head_startup()), 'query', *config, *query_scope_options(cwd, scope),
        '--package_path=%workspace%', '--nokeep_going',
        '--order_output=no', '--output=streamed_jsonproto', f'--proto:output_rule_attrs={attrs}',
        *([] if rule_inputs else ['--noproto:rule_inputs_and_outputs']), *flags, query,
    ], cwd=cwd, env=env, text=True, capture_output=True)
    sys.stderr.write(result.stderr)
    result.check_returncode()
    return [(row, json.loads(row)) for row in result.stdout.splitlines()]


def blob_contents(objects):
    """The content of each blob, in one git cat-file --batch."""
    objects = list(objects)
    out = subprocess.run(['git', 'cat-file', '--batch'], input=''.join(f'{oid}\n' for oid in objects).encode(),
                         stdout=subprocess.PIPE, check=True).stdout
    contents, at = {}, 0
    for oid in objects:
        header = out.index(b'\n', at)
        size = int(out[at:header].split()[2])
        contents[oid] = out[header + 1:header + 1 + size]
        at = header + 2 + size
    return contents


def blob_texts(objects):
    """The text of each blob, in one git cat-file --batch."""
    return {oid: data.decode('utf-8', 'surrogateescape') for oid, data in blob_contents(objects).items()}


def graph_inputs(commit):
    """The mode and object of each path of commit's tree, the key of commit's inputs of the graph, and the files that
    Bazel reads outside the packages of the graph: the module and Bazel files and each file that the module files, a
    module extension or a repository rule name, also by a label relative to the .bzl file's package. Bazel records no
    read of a file that a repository rule only runs or takes as an attribute."""
    entries = {}
    for row in git('ls-tree', '-rz', '--full-tree', commit).split('\0')[:-1]:
        metadata, _, path = row.partition('\t')
        mode, _, oid = metadata.split()
        entries[path] = (mode, oid)
    modules = [path for path in entries if path == 'MODULE.bazel' or path.endswith('.MODULE.bazel')]
    starlark = [path for path in entries if path.endswith('.bzl')]
    texts = blob_texts([entries[path][1] for path in modules + starlark])
    named = set()
    for path in modules + starlark:
        text = texts[entries[path][1]]
        if path in modules or 'module_extension(' in text or 'repository_rule(' in text:
            named.update(f'{package}/{name}'.lstrip('/')
                         for package, name in re.findall(r'"(?:@@|@)?//([^":\s]*):([^"\s]+)"', text))
            named.update(f'{path.rpartition("/")[0]}/{name}'.lstrip('/') for name in re.findall(r'":([^":\s]+)"', text))
        if path in modules:
            named.update(re.findall(r'"([^"\s:@]+)"', text))
    digest, declared = hashlib.sha256(), set()
    for path in sorted(entries):
        mode, oid = entries[path]
        name = path.rpartition('/')[2]
        keyed = (mode in ('120000', '160000') or name in GRAPH_KEY_NAMES or name.endswith(GRAPH_KEY_SUFFIXES)
                 or path in named or path == '.github/scripts/ci-required.py')
        digest.update(f'{mode} {oid if keyed else "-"} {path}\0'.encode('utf-8', 'surrogateescape'))
        if path in named or name in GRAPH_KEY_NAMES - {'BUILD', 'BUILD.bazel'} or name.endswith(('.MODULE.bazel',
                                                                                                  '.bazelrc')):
            declared.add(path)
    return entries, digest.hexdigest(), declared


def repository_reads(workspace, entries):
    """Each file of this repository that a repository rule read while Bazel read the graph, and of them the Go files
    that only VET_TAGS_REPOSITORY read. Bazel records these reads in the marker file of each repository that it
    fetched."""
    bazel = os.environ.get('LEGION_TARGET_BAZEL') or os.environ.get('BAZEL') or 'bazel'
    external = Path(subprocess.check_output([bazel, 'info', 'output_base'], cwd=workspace, text=True).strip(),
                    'external')
    markers = sorted(external.glob('*.marker'))
    if not markers:
        sys.exit(f'Bazel left no repository marker in {external}, so the graph cannot name the files that repository '
                 'rules read')
    reads, whole = set(), set()
    for marker in markers:
        vet_tags = marker.name.removesuffix('.marker').rpartition('+')[2].lstrip('@') == VET_TAGS_REPOSITORY
        for line in marker.read_text(encoding='utf-8', errors='surrogateescape').splitlines():
            if line.startswith('FILE:@@//'):
                path = line.removeprefix('FILE:@@//').rpartition(' ')[0]
                if path in entries:
                    reads.add(path)
                    if not (vet_tags and path.endswith('.go')):
                        whole.add(path)
    return reads, reads - whole


class GoSource:
    """A Go file's name and content, which vet_tag_matrix.py reads as it reads a path."""

    def __init__(self, name, data):
        self.name, self.data = name, data

    def read_bytes(self):
        return self.data

    def __str__(self):
        return self.name


def vet_tag_reader(code):
    """bazel/go/vet_tag_matrix.py, of this content, as a module."""
    with tempfile.TemporaryDirectory() as scratch:
        path = Path(scratch, 'vet_tag_matrix.py')
        path.write_bytes(code)
        spec = importlib.util.spec_from_file_location('vet_tag_matrix', path)
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
    return module


def go_constraint(reader, name, data):
    """The build constraint that vet_tag_matrix.py (reader) reads in a Go file of this name and content."""
    try:
        return repr(reader.constraint(GoSource(name, data)))
    except SystemExit as refused:
        return f'refused: {refused}'


def go_constraints(paths, entries):
    """The build constraint of each Go file of paths, as the tree's bazel/go/vet_tag_matrix.py reads it. A tree without
    that script gives each file's object instead."""
    if not paths or VET_TAG_MATRIX not in entries:
        return {path: entries[path][1] for path in paths}
    objects = {entries[path][1]: path for path in paths}
    contents = blob_contents([entries[VET_TAG_MATRIX][1], *objects])
    reader = vet_tag_reader(contents[entries[VET_TAG_MATRIX][1]])
    constraints = {oid: go_constraint(reader, path, contents[oid]) for oid, path in objects.items()}
    return {path: constraints[entries[path][1]] for path in paths}


def read_digest(reads, constraints, entries):
    """The digest of what repository rules took from the files that they read: the object of each file, and the build
    constraint of each Go file that only VET_TAGS_REPOSITORY read (constraints)."""
    taken = go_constraints(constraints, entries)
    digest = hashlib.sha256()
    for path in sorted(reads):
        digest.update(f'{taken.get(path, entries[path][1])} {path}\0'.encode('utf-8', 'surrogateescape'))
    return digest.hexdigest()


def path_mask(paths, entries):
    mask = ''.join('1' if path in paths else '0' for path in sorted(entries, reverse=True))
    return format(int(mask or '0', 2), 'x')


def mask_paths(mask, entries):
    bits = bin(int(mask, 16))[:1:-1]
    return {path for path, bit in zip(sorted(entries), bits) if bit == '1'}


def pack_reads(reads, constraints, entries):
    """The files that repository rules read, and the Go files of them that only VET_TAGS_REPOSITORY read, as masks over
    the sorted paths of the tree, with the digest of their objects and the digest of what the rules took from them.
    Each commit with the same key has the same paths, and the objects of the reads would be most of the graph's
    size."""
    return {'paths': path_mask(reads, entries), 'constraints': path_mask(constraints, entries),
            'objects': read_digest(reads, set(), entries), 'digest': read_digest(reads, constraints, entries)}


def unpack_reads(packed, entries):
    return mask_paths(packed['paths'], entries), mask_paths(packed['constraints'], entries)


def saved_dispatch_graph(entries, key):
    """The graph in the file that LEGION_DISPATCH_GRAPH names, and the files that repository rules read for it, when
    its inputs are those of the commit whose tree entries and key these are."""
    cache = os.environ.get('LEGION_DISPATCH_GRAPH')
    if not cache or not os.path.isfile(cache):
        return None
    with open(cache) as file:
        graph = json.load(file)
    if graph.get('key') != key:
        print(f'The graph in {cache} has other inputs than the commit', file=sys.stderr)
        return None
    reads, constraints = unpack_reads(graph['reads'], entries)
    if (objects := read_digest(reads, set(), entries)) != graph['reads']['objects']:
        if read_digest(reads, constraints, entries) != graph['reads']['digest']:
            print(f'The graph in {cache} was read where a file that a repository rule read had other content',
                  file=sys.stderr)
            return None
        graph['reads']['objects'] = objects
        with open(cache, 'w') as file:
            json.dump(graph, file)
    return graph, reads


def own_readers(readers):
    """For each target of this repository, the targets of this repository that read it, directly or through targets of
    other repositories."""
    own = {}
    for label, names in readers.items():
        if label.startswith('//'):
            found, seen, queue = set(), set(), list(names)
            while queue:
                reader = queue.pop()
                if reader.startswith('//'):
                    found.add(reader)
                elif reader not in seen:
                    seen.add(reader)
                    queue.extend(readers.get(reader, ()))
            own[label] = found
    return own


def dispatch_graph(base):
    """Bazel's graph of the base's small tests of packages/dispatch and GRAPH_TESTS: for each target of this repository
    in their inputs, the targets that read it, and the .bzl files that their packages load; and the files that
    repository rules read for it. LEGION_DISPATCH_GRAPH names a file that keeps the graph for the next selection on a
    base with the same inputs (graph_inputs)."""
    cache = os.environ.get('LEGION_DISPATCH_GRAPH')
    entries, key, declared = graph_inputs(base)
    if saved := saved_dispatch_graph(entries, key):
        print(f'Read the Bazel graph of {saved[0]["base"]} from {cache}: {base} has the same inputs of the graph',
              file=sys.stderr)
        return saved
    started = time.monotonic()
    workspace = comparison_workspace(base)
    tests, targets, loads, readers = set(), set(), set(), {}
    for _, entry in query_rows(DISPATCH_GRAPH_QUERY, cwd=workspace, rule_inputs=True):
        if entry['type'] == 'RULE':
            rule = entry['rule']
            label = rule['name']
            for name in rule.get('ruleInput', []):
                readers.setdefault(name, set()).add(label)
            if rule['ruleClass'].endswith('_test') and (label.startswith(f'//{DISPATCH_WEB}:') or label in GRAPH_TESTS):
                tests.add(label)
        elif entry['type'] == 'GENERATED_FILE':
            label = entry['generatedFile']['name']
            readers.setdefault(entry['generatedFile']['generatingRule'], set()).add(label)
        elif entry['type'] == 'SOURCE_FILE':
            label = entry['sourceFile']['name']
            if label.endswith(('.bzl', '.scl')):
                loads.add(label)
        else:
            continue
        if label.startswith('//'):
            targets.add(label)
    if not tests:
        sys.exit(f'Bazel named no small test of //{DISPATCH_WEB} in the comparison base')
    if not loads & targets:
        sys.exit('Bazel named no .bzl file that the packages of the graph load in the comparison base')
    reads, constraints = repository_reads(workspace, entries)
    graph = {'key': key, 'base': base, 'reads': pack_reads(reads, constraints, entries),
             'outside': sorted((reads - constraints) | declared),
             'tests': sorted(tests), 'targets': sorted(targets), 'loads': sorted(loads & targets),
             'readers': {name: sorted(labels) for name, labels in sorted(own_readers(readers).items())
                         if name in targets and labels}}
    print(f'Read the Bazel graph of {len(tests)} tests and {len(targets)} targets in '
          f'{time.monotonic() - started:.0f} s', file=sys.stderr)
    if cache:
        os.makedirs(os.path.dirname(os.path.abspath(cache)), exist_ok=True)
        with open(cache, 'w') as file:
            json.dump(graph, file)
    return graph, reads


def graph_readers(graph, starts):
    found, queue = set(starts), list(starts)
    while queue:
        for reader in graph['readers'].get(queue.pop(), ()):
            if reader not in found:
                found.add(reader)
                queue.append(reader)
    return found.intersection(graph['tests'])


def dispatch_readers(graph, inputs):
    """The tests of the graph that read a changed input. An input is a package and a file of it, or a package and None
    where the change can alter each target of the package. A loaded .bzl file, and a file that Bazel reads outside the
    packages of the graph and that GRAPH_GAPS does not name, select each test."""
    outside = set(graph['outside'])
    if any(f'//{package}:{name}' in graph['loads'] or
           ((package, name) not in GRAPH_GAPS and f'{package}/{name}'.lstrip('/') in outside)
           for package, name in inputs if name):
        return set(graph['tests'])
    whole = {package for package, name in inputs if name is None}
    starts = {f'//{package}:{name}' for package, name in inputs if name}
    starts.update(label for label in graph['targets'] if label[2:].partition(':')[0] in whole)
    starts.update(*(GRAPH_GAPS[key] for key in inputs if key in GRAPH_GAPS))
    return graph_readers(graph, starts)


def broken_dispatch_rows(graph, reads):
    """Why the graph, and the files that repository rules read for it, do not hold each row of DISPATCH_TEST_INPUTS,
    GRAPH_FILE_READERS and GRAPH_GAPS, or None when they hold them all."""
    broken = []
    for tree, names in DISPATCH_TEST_INPUTS.items():
        inputs = {label for label in graph['targets'] if within(label[2:].partition(':')[0], tree)}
        if missing := sorted({f'//{DISPATCH_WEB}:{name}' for name in names} - graph_readers(graph, inputs)):
            broken.append(f'Bazel\'s graph shows no input in //{tree} for {missing}, which DISPATCH_TEST_INPUTS says '
                          'read it')
    for name, tests in GRAPH_FILE_READERS.items():
        if missing := sorted(tests - graph_readers(graph, {name})):
            broken.append(f'Bazel\'s graph shows no path from {name} to {missing}, which GRAPH_FILE_READERS says '
                          'read it')
    if missing := sorted(GRAPH_TESTS - set(graph['tests'])):
        broken.append(f'Bazel\'s graph holds no test {missing}, which GRAPH_TESTS names')
    if missing := sorted(set().union(*GRAPH_GAPS.values()) - set(graph['targets'])):
        broken.append(f'Bazel\'s graph holds no target {missing}, which GRAPH_GAPS names')
    if unread := sorted(f'{package}/{name}' for package, name in GRAPH_GAPS if f'{package}/{name}' not in reads):
        broken.append(f'Bazel recorded no read of {unread} by a repository rule, which GRAPH_GAPS says reads it')
    return '; '.join(broken) + ': the graph query or the table is wrong.' if broken else None


def full_hash(commit):
    if not re.fullmatch('[0-9a-f]{40}', commit):
        sys.exit('Expected a full commit hash')
    return commit


def keep_dispatch_graph(base):
    """.github/workflows/dispatch-graph.yaml keeps this graph of each push to main under the key of the commit's inputs
    of the graph, so that a selection on a base with those inputs reads it rather than waiting about two minutes for
    Bazel to load it."""
    if not os.environ.get('LEGION_DISPATCH_GRAPH'):
        sys.exit('LEGION_DISPATCH_GRAPH names no file for the graph')
    return dispatch_graph(full_hash(base))


def saved_graph_serves(commit):
    """Whether the graph in the file that LEGION_DISPATCH_GRAPH names serves commit, so Bazel need not read it."""
    entries, key, _ = graph_inputs(full_hash(commit))
    return saved_dispatch_graph(entries, key) is not None


def check_dispatch_graph(base):
    """Fail where the kept graph does not hold a row. The workflow runs this after it saves the graph, so that each
    selection on base still reads the graph and selects each of its tests."""
    if broken := broken_dispatch_rows(*keep_dispatch_graph(base)):
        sys.exit(broken)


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


def proof_input_package(path, definitions):
    return next((package for parent in path.parents
                 if (package := parent.as_posix() if parent.parts else '') in definitions), None)


def proof_input_label(path, definitions):
    package = proof_input_package(path, definitions)
    if package is None:
        return None
    name = path.relative_to(package).as_posix()
    return f'//{package}:{name}'


def moved_starlark_loads(base, old_definitions, definitions, old_paths, paths, mode):
    added = definitions.keys() - old_definitions.keys()
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not added or not workspace:
        return {}, set()
    moved = {}
    for path in paths.keys() & old_paths.keys():
        if not path.endswith('.bzl') or paths[path] == '040000' or old_paths[path] == '040000':
            continue
        candidate = PurePosixPath(path)
        new_label = proof_input_label(candidate, definitions)
        if new_label is None:
            continue
        package = new_label[2:].partition(':')[0]
        if package in added and (old_label := proof_input_label(candidate, old_definitions)):
            moved[old_label] = package
    if not moved:
        return {}, set()
    if git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    loads, affected = {}, set()
    for proof in sorted(DAEMON_LIVE_PROOFS):
        matched = moved.keys() & query_starlark_loads(proof, mode, workspace)
        if matched:
            loads.update((label, moved[label]) for label in matched)
            affected.add(proof)
    return loads, affected


def proof_nonpackage_input(path, mode):
    return (path in PROOF_NONPACKAGE_FILES or path.startswith('.github/')
            or (path.startswith('docs/') and path.endswith(('.md', '.mdx')))
            or (mode == 'medium' and path == '.bazeliskrc'))


def proof_packages_loaded(base, changes, old_definitions, definitions, cataloged, mode, moved_loads):
    current, previous = set(), set()
    for status, path in changes:
        if proof_nonpackage_input(path, mode):
            continue
        if status == 'A' and '/' not in path:
            return False
        tree = old_definitions if status == 'D' else definitions
        package = proof_input_package(PurePosixPath(path), tree)
        if package is None or tree[package] not in ('100644', '100755'):
            return False
        if status == 'D':
            previous.add(package)
        elif package not in cataloged:
            current.add(package)
    if current:
        _, loaded = proof_catalog(current, mode, (), moved_loads)
        if loaded != current:
            return False
    if previous:
        if not os.environ.get('GITHUB_WORKSPACE'):
            return False
        query_labels(previous, mode, cwd=comparison_workspace(base))
    return True


def affected_live_proofs(base, head, old_definitions, definitions, old_paths, paths, build_packages,
                         mode, catalog_eligible, cataloged, moved):
    changes = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    fields = iter(changes.split('\0')[:-1])
    changes = list(zip(fields, fields, strict=True))
    if not changes:
        return set()
    moved_loads, moved_proofs = moved
    shared_inputs = selection_inputs()
    try:
        shared = shared_inputs['shared'](base, head, proof_mode=mode)
    except shared_inputs['CONFIG_ERRORS'] as error:
        print(f'Cannot follow shared Bazel inputs: {error}', file=sys.stderr)
        affected = DAEMON_LIVE_PROOFS.copy()
    else:
        affected = DAEMON_LIVE_PROOFS.copy()
        if not shared and proof_packages_loaded(base, changes, old_definitions, definitions, cataloged, mode, moved_loads):
            affected = proofs_with_changed_graph_inputs(
                base, changes, old_definitions, definitions, old_paths, paths, build_packages, mode, moved_proofs,
            )
    if affected:
        if catalog_eligible is None:
            catalog_eligible, cataloged = proof_catalog({'scripts'}, mode, (), moved_loads)
            if 'scripts' not in cataloged:
                catalog_eligible = base_moved_proof_eligibility(mode, moved_proofs)
        affected &= catalog_eligible
    return affected


def base_moved_proof_eligibility(mode, moved_proofs):
    # The moved load prevents Bazel from reading the head's proof declarations.
    return query_labels({'scripts'}, mode, cwd=os.environ['GITHUB_WORKSPACE']) & moved_proofs


def shadowed_build_tests(base, sources, already_selected, mode):
    targets = query_labels(set(), mode, all_packages=True) - already_selected - DAEMON_LIVE_PROOFS
    affected = match_configured_inputs(sources, (), (), mode, None, targets)
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if workspace and (pending := targets - affected):
        if git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
            sys.exit('GITHUB_WORKSPACE does not match the comparison base')
        previous = query_labels(set(), mode, cwd=workspace, all_packages=True) & pending
        affected |= match_configured_inputs(sources, (), (), mode, workspace, previous)
    return affected


def graph_input_labels(changes, definitions, paths):
    inputs, loads = set(), set()
    for path, inspect_source in changes:
        candidate = PurePosixPath(path)
        if inspect_source:
            for directory in candidate.parents:
                if paths.get(directory.as_posix()) == '040000' and (label := proof_input_label(directory, definitions)):
                    inputs.add(label)
        if is_package_build(path, paths):
            continue
        if label := proof_input_label(candidate, definitions):
            if inspect_source:
                inputs.add(label)
            if candidate.suffix in ('.bzl', '.bazel'):
                loads.add(label)
    return inputs, loads


def transferred_source_prefixes(source_definitions, other_definitions, source_paths):
    prefixes = set()
    for package in other_definitions.keys() - source_definitions.keys():
        if source_paths.get(package) != '040000':
            continue
        directory = PurePosixPath(package)
        for parent in directory.parents:
            owner = parent.as_posix() if parent.parts else ''
            if owner in source_definitions:
                # Globs give these files labels relative to the package that owns them on this side.
                prefixes.add(f'//{owner}:{directory.relative_to(parent).as_posix()}/')
                break
    return prefixes


def proofs_with_changed_graph_inputs(base, changes, old_definitions, definitions, old_paths, paths, build_packages,
                                    mode, moved_proofs):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    inputs, loads = graph_input_labels(((path, True) for status, path in changes if status != 'D'), definitions, paths)
    old_inputs, old_loads = graph_input_labels(
        ((path, bool(workspace) or status in ('D', 'T')) for status, path in changes if status != 'A'),
        old_definitions, old_paths,
    )
    moved_at_base = transferred_source_prefixes(old_definitions, definitions, old_paths)
    moved_at_head = transferred_source_prefixes(definitions, old_definitions, paths)
    packages = build_packages & definitions.keys()
    affected = set(moved_proofs)
    base_packages = build_packages & old_definitions.keys()
    changed_paths = {path for _, path in changes}
    pending = DAEMON_LIVE_PROOFS - affected
    if pending:
        affected |= query_live_proofs(inputs, packages, loads, mode, targets=pending, source_prefixes=moved_at_head)
    if affected != DAEMON_LIVE_PROOFS:
        # The base already identifies proofs whose load the new package boundary breaks.
        affected |= proofs_with_changed_symlink_inputs(changed_paths, paths, mode, None,
                                                      DAEMON_LIVE_PROOFS - moved_proofs)
        affected |= proofs_with_changed_repository_inputs(changed_paths, paths, old_paths, mode, None,
                                                         DAEMON_LIVE_PROOFS - affected)
    if affected != DAEMON_LIVE_PROOFS:
        if workspace:
            if git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
                sys.exit('GITHUB_WORKSPACE does not match the comparison base')
            affected |= query_live_proofs(old_inputs, base_packages, old_loads, mode, cwd=workspace,
                                          targets=DAEMON_LIVE_PROOFS - affected, source_prefixes=moved_at_base)
            if affected != DAEMON_LIVE_PROOFS:
                affected |= proofs_with_changed_symlink_inputs(changed_paths, old_paths, mode, workspace,
                                                              DAEMON_LIVE_PROOFS)
                affected |= proofs_with_changed_repository_inputs(changed_paths, old_paths, paths, mode, workspace,
                                                                 DAEMON_LIVE_PROOFS - affected)
        elif old_inputs or old_loads or moved_at_base or base_packages - definitions.keys():
            return DAEMON_LIVE_PROOFS.copy()
    return affected


def workspace_symlink_inputs(workspace, path, symlinks):
    pending = deque(path.parts)
    parent = PurePosixPath()
    visited, links = set(), set()
    while pending:
        part = pending.popleft()
        if part == '..':
            if not parent.parts:
                return None
            parent = parent.parent
            continue
        current = parent / part
        name = current.as_posix()
        if name not in symlinks:
            parent = current
            continue
        state = (current, tuple(pending))
        if state in visited or len(visited) == 40:
            return None
        visited.add(state)
        links.add(name)
        target = (workspace / current).readlink()
        if target.is_absolute():
            if not target.is_relative_to(workspace):
                return None
            target = target.relative_to(workspace)
            parent = PurePosixPath()
        pending.extendleft(reversed(target.parts))
    return links | {parent.as_posix()}

@cache
def external_workspace_path(path, external, workspace):
    if path == external or not path.is_relative_to(external):
        return None
    parent = external_workspace_path(path.parent, external, workspace)
    if parent is not None:
        return parent / path.name
    if path.is_symlink():
        target = Path(os.path.normpath(path.parent / path.readlink()))
        if target.is_relative_to(workspace):
            return target.relative_to(workspace)
    return None


def proofs_with_changed_symlink_inputs(changes, paths, mode, cwd, targets):
    symlinks = {path for path, entry_mode in paths.items() if entry_mode == '120000'}
    affected = set()
    external = proof_output_base(cwd) / 'external'
    workspace = Path(cwd or '.').resolve()
    load_symlinks = any(path.endswith(('.bzl', '.scl')) or (workspace / path).is_dir() for path in symlinks)
    for proof in sorted(targets):
        query = f'kind("source file", deps(set({query_word(proof)})))'
        labels = configured_proof_query(query, mode, cwd, None)
        if load_symlinks or any(repo.is_dir() for repo in external.glob('*')):
            labels |= query_starlark_loads(proof, mode, cwd)
        for label in labels:
            package, _, target = label.partition(':')
            if package.startswith('//'):
                path = PurePosixPath(package[2:], target)
                if not any(part.as_posix() in symlinks for part in (path, *path.parents)):
                    continue
            elif package.startswith('@@'):
                repository, _, directory = package[2:].partition('//')
                path = external_workspace_path(external / repository / directory / target, external, workspace)
                if path is None:
                    continue
            else:
                continue
            observed = workspace_symlink_inputs(workspace, path, symlinks)
            if observed is None:
                return DAEMON_LIVE_PROOFS.copy()
            if changes & observed or any(
                paths.get(directory) == '040000' and any(
                    PurePosixPath(change).is_relative_to(directory) for change in changes
                )
                for directory in observed
            ):
                affected.add(proof)
    return affected


def label_regex(labels):
    # The query lexer treats quotes as delimiters even after a backslash.
    return '|'.join(re.escape(label).replace('"', r'\x22') for label in sorted(labels))


def query_live_proofs(inputs, build_packages, loads, mode, *, cwd=None, targets=DAEMON_LIVE_PROOFS, source_prefixes=()):
    build_prefixes = {f'//{package}:' for package in build_packages}
    affected = match_configured_inputs(inputs, build_prefixes, source_prefixes, mode, cwd, targets)
    if affected != targets and (inputs or build_prefixes or loads or source_prefixes):
        roots = local_repository_roots(cwd)
        # A local repository's physical paths appear in the diff under its directory in the main tree.
        external_inputs = repository_labels(inputs, roots)
        external_builds = repository_labels(build_prefixes, roots)
        external_prefixes = repository_labels(source_prefixes, roots)
        affected |= match_configured_inputs(external_inputs, external_builds, external_prefixes,
                                            mode, cwd, targets - affected)
        loads = loads | repository_labels(loads, roots)
        source_prefixes = set(source_prefixes) | external_prefixes
    if loads or source_prefixes:
        for proof in sorted(targets - affected):
            loaded = query_starlark_loads(proof, mode, cwd)
            if loads & loaded or any(label.startswith(prefix) for label in loaded for prefix in source_prefixes):
                affected.add(proof)
    return affected


def match_configured_inputs(inputs, build_prefixes, source_prefixes, mode, cwd, targets):
    seeds = []
    if inputs:
        sources = query_word(f'^({label_regex(inputs)})$')
        seeds.append(f'filter({sources}, kind("source file", $graph))')
    if source_prefixes:
        sources = query_word(f'^({label_regex(source_prefixes)})')
        seeds.append(f'filter({sources}, kind("source file", $graph))')
    if build_prefixes:
        prefixes = query_word(f'^({label_regex(build_prefixes)})')
        seeds.append(f'filter({prefixes}, $graph)')
    affected = set()
    if seeds:
        for proofs, scope in scoped_query_targets(sorted(targets)):
            query = (
                f'let proofs = {proofs} in '
                'let graph = deps($proofs) in '
                f'$proofs intersect rdeps($graph, {" union ".join(seeds)})'
            )
            affected.update(configured_proof_query(query, mode, cwd, scope))
        if affected - targets:
            sys.exit(f'Unexpected Bazel dependency query result: {sorted(affected - targets)}')
    return affected


def repository_labels(labels, roots):
    external = set()
    for label in labels:
        package, _, target = label[2:].partition(':')
        for repo, root, entry in roots:
            if not root or package == root or package.startswith(root + '/'):
                local_package, local_target = package[len(root):].lstrip('/'), target
            elif not package or root.startswith(package + '/'):
                prefix = root[len(package):].lstrip('/') + '/'
                if not target.startswith(prefix):
                    continue
                local_package, local_target = '', target[len(prefix):]
            else:
                continue
            if not entry or (local_package or local_target).split('/', 1)[0] == entry:
                external.add(f'@@{repo}//{local_package}:{local_target}')
    return external


@cache
def proof_output_base(cwd):
    base_bazel = os.environ.get('LEGION_TARGET_BAZEL') if cwd else None
    bazel = base_bazel or os.environ.get('BAZEL') or 'bazel'
    output_base = Path(subprocess.check_output([
        bazel, *([] if cwd else head_startup()), 'info', 'output_base',
    ], cwd=cwd, text=True).strip())
    if not output_base.is_absolute():
        sys.exit(f'Bazel did not report an absolute output base: {str(output_base)!r}')
    return output_base


@cache
def local_repository_roots(cwd):
    workspace = Path(cwd or '.').resolve()
    roots = set()
    for repo in (proof_output_base(cwd) / 'external').glob('*'):
        if repo.is_symlink():
            target = repo.resolve()
            if target.is_relative_to(workspace) and target.is_dir():
                relative = target.relative_to(workspace)
                roots.add((repo.name, relative.as_posix() if relative.parts else '', ''))
        elif repo.is_dir():
            # new_local_repository links each child, with a separately supplied BUILD.bazel.
            for child in repo.iterdir():
                if child.name == 'BUILD.bazel' or not child.is_symlink():
                    continue
                target = repo / child.readlink()
                root = target.parent.resolve()
                if target.name == child.name and root.is_relative_to(workspace):
                    relative = root.relative_to(workspace)
                    roots.add((repo.name, relative.as_posix() if relative.parts else '', child.name))
    return roots


def marker_inputs(lines):
    for line in lines:
        key, separator, _ = line.partition(' ')
        kind, colon, path = key.partition(':')
        if separator and colon and kind in ('FILE', 'DIRENTS', 'DIRTREE', 'REPO'):
            yield kind, re.sub(r'\\(.)', lambda match: {'s': ' ', 'n': '\n'}.get(match[1], match[1]), path)


def changed_workspace_input(kind, path, workspace, external, changes, changed_entries, symlinks):
    repo, separator, relative = path[2:].partition('//') if path.startswith('@@') else ('', '', path)
    if not separator and not Path(relative).is_absolute():
        return False
    anchor = external / repo if repo else workspace
    observed = anchor / relative if separator else Path(relative)
    if observed.is_relative_to(workspace):
        relative_path = observed.relative_to(workspace)
    else:
        relative_path = external_workspace_path(observed, external, workspace)
        if relative_path is None:
            resolved = observed.resolve()
            if not resolved.is_relative_to(workspace):
                return False
            relative_path = resolved.relative_to(workspace)
    paths = workspace_symlink_inputs(workspace, relative_path, symlinks)
    if paths is None:
        return True
    if kind == 'FILE':
        return not paths.isdisjoint(changes)
    if kind == 'DIRENTS':
        return not paths.isdisjoint(changed_entries) or not paths.isdisjoint(changes)
    pending, seen = list(paths), set()
    while pending:
        directory = pending.pop()
        if directory in seen:
            continue
        seen.add(directory)
        if any(PurePosixPath(change).is_relative_to(directory) for change in changes):
            return True
        for link in symlinks:
            if PurePosixPath(link).is_relative_to(directory):
                linked = workspace_symlink_inputs(workspace, PurePosixPath(link), symlinks)
                if linked is None:
                    return True
                pending.extend(linked - seen)
    return False


def locked_extension_inputs(workspace, output_base):
    inputs = {}
    for lockfile in (workspace / 'MODULE.bazel.lock', output_base / 'MODULE.bazel.lock'):
        if lockfile.is_file():
            extensions = json.loads(lockfile.read_text()).get('moduleExtensions', {})
            for extension, factors in extensions.items():
                records = inputs.setdefault(extension.removeprefix('@@') if extension.startswith('@@//') else extension,
                                            set())
                for evaluation in factors.values():
                    records.update(marker_inputs(evaluation.get('recordedInputs', ())))
    return inputs


def repository_skyframe(cwd):
    bazel = (os.environ.get('LEGION_TARGET_BAZEL') if cwd else None) or os.environ.get('BAZEL') or 'bazel'
    kinds = ('BZLMOD_REPO_RULE:', 'SINGLE_EXTENSION_EVAL:', 'BZL_LOAD:')
    data = subprocess.check_output([
        bazel, *([] if cwd else head_startup()), 'dump', '--skyframe=deps',
        '--skykey_filter=^(' + '|'.join(kinds) + ')',
    ], cwd=cwd, text=True, encoding='utf-8', errors='surrogateescape')
    graph, current = {}, None
    for line in data.split('\n'):
        if line.startswith(kinds):
            current = graph.setdefault(line, set())
        elif current is not None and line.startswith('    '):
            current.add(line[4:])
    return graph


def skyframe_file_input(record):
    kind, _, location = record.partition(':')
    if kind == 'BZL_LOAD':
        if label := re.search(r'\{label=(.*), isBuildPrelude=(?:true|false)\}', location):
            package, _, target = label[1].rpartition(':')
            if package.startswith('//'):
                package = '@@' + package
            return 'FILE', package + ('/' if not package.endswith('//') else '') + target
    elif path := re.fullmatch(r'\[([^]]*)\]/\[(.*)\]', location):
        recorded_kind = {'FILE': 'FILE', 'DIRECTORY_LISTING': 'DIRENTS', 'DIRECTORY_TREE_DIGEST': 'DIRTREE'}
        if kind in recorded_kind:
            return recorded_kind[kind], str(Path(path[1], path[2]))
    return None


def skyframe_repo_inputs(graph, root, locked):
    records, seen = set(), set()
    pending = list(graph[root])
    while pending:
        key = pending.pop()
        if key in seen:
            continue
        seen.add(key)
        if key.startswith('SINGLE_EXTENSION:'):
            extension = key.removeprefix('SINGLE_EXTENSION:')
            evaluated = graph.get('SINGLE_EXTENSION_EVAL:' + extension)
            normalized = extension.removeprefix('@@') if extension.startswith('@@//') else extension
            if evaluated is None and normalized not in locked:
                return None
            records.update(locked.get(normalized, ()))
            pending.extend(evaluated or ())
        elif recorded := skyframe_file_input(key):
            records.add(recorded)
        if key.startswith('BZL_LOAD:'):
            if key not in graph:
                return None
            pending.extend(graph[key])
    return records


def repositories_with_changed_inputs(changes, paths, other_paths, cwd, graph, repos):
    workspace = Path(cwd or '.').resolve()
    output_base = proof_output_base(cwd)
    external = output_base / 'external'
    changed_entries = {PurePosixPath(path).parent.as_posix() for path in paths.keys() ^ other_paths.keys()}
    symlinks = {path for path, mode in paths.items() if mode == '120000'}
    recorded, incomplete = {}, set()
    for marker in external.glob('@*.marker'):
        if marker.is_file():
            repo = marker.name[1:-len('.marker')]
            with marker.open(encoding='utf-8', errors='surrogateescape') as lines:
                recorded[repo] = set(marker_inputs(lines))
    for checkout in external.glob('*'):
        if checkout.is_symlink() and checkout.name not in recorded:
            target = checkout.parent / checkout.readlink()
            cache_record = target.with_name(target.name + '.recorded_inputs')
            if cache_record.is_file():
                with cache_record.open(encoding='utf-8', errors='surrogateescape') as lines:
                    recorded[checkout.name] = set(marker_inputs(lines))
            else:
                incomplete.add(checkout.name)
    for build in external.glob('*/BUILD.bazel'):
        if build.is_symlink():
            recorded.setdefault(build.parent.name, set()).add(('FILE', str(build)))
    locked = locked_extension_inputs(workspace, output_base)
    for key in graph:
        if key.startswith('BZLMOD_REPO_RULE:@@'):
            repo = key.removeprefix('BZLMOD_REPO_RULE:@@')
            inputs = skyframe_repo_inputs(graph, key, locked)
            if inputs is None:
                incomplete.add(repo)
            else:
                recorded.setdefault(repo, set()).update(inputs)
    affected, dependencies = set(), {}
    for repo, records in recorded.items():
        for kind, path in records:
            if kind == 'REPO':
                dependencies.setdefault(repo, set()).add(path)
                continue
            if path.startswith('@@'):
                dependency, _, _ = path[2:].partition('//')
            elif Path(path).is_relative_to(external):
                remaining = Path(path).relative_to(external).parts
                dependency = remaining[0] if remaining else ''
            else:
                dependency = ''
            if dependency:
                dependencies.setdefault(repo, set()).add(dependency)
            if changed_workspace_input(kind, path, workspace, external, changes, changed_entries, symlinks):
                affected.add(repo)
    while True:
        added = {repo for repo, inputs in dependencies.items() if repo not in affected and inputs & affected}
        if not added:
            break
        affected.update(added)
    pending, reached = list(repos), set()
    while pending:
        repo = pending.pop()
        if repo not in reached:
            reached.add(repo)
            pending.extend(dependencies.get(repo, ()))
    if missing := incomplete & reached:
        print(f'Incomplete recorded Bazel inputs for {sorted(missing)}', file=sys.stderr)
        return None
    return affected


def proof_server_identity(output_base):
    server = output_base / 'server'
    try:
        identity = tuple((server / name).read_text().strip() for name in ('server.pid.txt', 'server.starttime'))
    except FileNotFoundError:
        return None
    return identity if all(value.isascii() and value.isdecimal() for value in identity) else None


@cache
def configured_proof_snapshot(target, mode, cwd):
    identity = proof_server_identity(proof_output_base(cwd))
    labels = configured_proof_query(f'deps(set({query_word(target)}))', mode, cwd, None)
    if target not in labels:
        sys.exit(f'Bazel did not enumerate the configured proof: {target}')
    return identity, labels


def configured_proof_dependencies(target, mode, cwd):
    return configured_proof_snapshot(target, mode, cwd)[1]


def external_repositories(labels):
    return {repo for label in labels if label.startswith('@')
            and (repo := label.lstrip('@').partition('//')[0])}


def proofs_with_changed_repository_inputs(changes, paths, other_paths, mode, cwd, targets):
    if not targets:
        return set()
    output_base = proof_output_base(cwd)
    external = output_base / 'external'
    for retry in (False, True):
        if retry:
            configured_proof_snapshot.cache_clear()
            query_starlark_loads.cache_clear()
        by_proof, identities = {}, set()
        for proof in sorted(targets):
            identity, labels = configured_proof_snapshot(proof, mode, cwd)
            identities.add(identity)
            repos = external_repositories(labels)
            if repos or external.is_dir():
                repos.update(external_repositories(query_starlark_loads(proof, mode, cwd)))
            by_proof[proof] = repos
        repos = set().union(*by_proof.values())
        if not repos:
            return set()
        graph = repository_skyframe(cwd)
        incomplete = repos - {key.removeprefix('BZLMOD_REPO_RULE:@@') for key, dependencies in graph.items()
                              if key.startswith('BZLMOD_REPO_RULE:@@') and dependencies}
        server = proof_server_identity(output_base)
        if not incomplete and server is not None and identities == {server}:
            changed = repositories_with_changed_inputs(changes, paths, other_paths, cwd, graph, repos)
            if changed is not None:
                return {proof for proof, repositories in by_proof.items() if repositories & changed}
    print(f'Cannot verify the Bazel repository graph for {cwd or "."}; incomplete nodes {sorted(incomplete)}',
          file=sys.stderr)
    return DAEMON_LIVE_PROOFS.copy()


@cache
def query_starlark_loads(target, mode, cwd):
    graph = configured_proof_dependencies(target, mode, cwd)
    packages = {}
    for label in sorted(graph, key=lambda label: ('"' in label and "'" in label, label)):
        packages.setdefault(label.rpartition(':')[0], label)
    loaded = set()
    for pattern, scope in scoped_query_targets(packages.values()):
        loaded.update(proof_bazel_query(f'loadfiles({pattern})', mode, cwd, scope))
    return loaded


def proof_bazel_query(query, mode, cwd, scope):
    base_bazel = os.environ.get('LEGION_TARGET_BAZEL') if cwd else None
    config, env = selection_inputs()['test_query_options'](mode, configured=False)
    with tempfile.NamedTemporaryFile(mode='w', encoding='utf-8') as expression:
        expression.write(query)
        expression.flush()
        rows = subprocess.check_output([
            base_bazel or os.environ.get('BAZEL') or 'bazel', *([] if cwd else head_startup()), 'query', *config,
            *query_scope_options(cwd, scope), '--package_path=%workspace%', '--nokeep_going', '--lockfile_mode=error',
            '--order_output=no', '--consistent_labels', '--output=label', f'--query_file={expression.name}',
        ], cwd=cwd, env=env, text=True)
    return {label[2:] if label.startswith('@@//') else label for label in rows.splitlines()}


@cache
def selection_inputs():
    return runpy.run_path(Path(__file__).with_name('ci-selection-inputs.py'))


def configured_proof_query(query, mode, cwd, scope):
    base_bazel = os.environ.get('LEGION_TARGET_BAZEL') if cwd else None
    bazel = base_bazel or os.environ.get('BAZEL') or 'bazel'
    startup = [] if cwd else head_startup()
    rows = selection_inputs()['configured_test_query'](
        bazel, startup, cwd, mode, *query_scope_options(cwd, scope),
        '--output=starlark', '--starlark:expr=str(target.label)', query,
    )
    return {label[2:] if label.startswith('@@//') else label for label in rows.splitlines()}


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
    proof_mode = mode in ('medium', 'larger')
    (before, packages, modules, native, paths, old_tree, new_tree, entries, build_packages,
     notes_changed, documents_changed, old_paths, shadowed_builds, dispatch_inputs, script_tests) = (
        classify_changed_inputs(base, head, proof_mode=proof_mode, exclude_docs=mode == 'medium'))
    build_changed = bool(build_packages)
    related, previous, guarded, whole, reached = set(), set(), set(), set(), set()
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
        if reads_dispatch_graph(changed, old_tree, dispatch_inputs):
            graph, reads = dispatch_graph(base)
            if broken := broken_dispatch_rows(graph, reads):
                print(f'::error::{broken} So this selects every small test of //{DISPATCH_WEB} and '
                      f'{" ".join(sorted(GRAPH_TESTS))}.', file=sys.stderr)
                whole, reached = {DISPATCH_WEB}, set(GRAPH_TESTS)
            else:
                reached = dispatch_readers(graph, dispatch_inputs)
                print(f'Tests of the Bazel graph that read a changed file: {len(reached)}', file=sys.stderr)
            compared |= reached
        if macros_changed(base, head):
            compared |= labels_in(RELATED_TESTS, old_tree)
            guarded = {label for label in labels_in(RELATED_TESTS, new_tree) - related - reached
                       if label[2:].partition(':')[0] not in packages | whole}
        previous = base_tests(base, before | whole | (order & old_tree.keys()), compared, extra_tests,
                              triggered.keys())
    workspace_tests = ()
    if mode != 'medium' and workspace_changed(base, head):
        workspace_tests = ('//bazel/go:check_go_mod_tidy',) if root_module(paths) else WORKSPACE_GUARDS
    if proof_mode:
        moved_loads, moved_proofs = moved_starlark_loads(base, old_tree, new_tree, old_paths, paths, mode)
        labels, cataloged = proof_catalog(packages, mode, extra_tests.union(workspace_tests), moved_loads)
    else:
        labels = query_labels(packages | whole | (order & new_tree.keys()), mode,
                              related=related | guarded | reached, extra_tests=extra_tests.union(workspace_tests))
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
    if proof_mode:
        proofs = labels & DAEMON_LIVE_PROOFS
        if 'scripts' in cataloged:
            eligible = proofs
        elif 'scripts' in packages:
            eligible = base_moved_proof_eligibility(mode, moved_proofs)
        else:
            eligible = None
        labels = (labels - proofs) | affected_live_proofs(
            base, head, old_tree, new_tree, old_paths, paths, build_packages, mode, eligible, cataloged,
            (moved_loads, moved_proofs),
        )
        if shadowed_builds:
            labels.update(shadowed_build_tests(base, shadowed_builds, labels, mode))
    print(f'{mode.capitalize()}: {len(labels)} targets', file=sys.stderr)
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) == 3 and sys.argv[1] == 'graph':
        keep_dispatch_graph(sys.argv[2])
    elif len(sys.argv) == 3 and sys.argv[1] == 'graph-check':
        check_dispatch_graph(sys.argv[2])
    elif len(sys.argv) == 3 and sys.argv[1] == 'graph-key':
        print(graph_inputs(full_hash(sys.argv[2]))[1])
    elif len(sys.argv) == 3 and sys.argv[1] == 'graph-saved':
        print('true' if saved_graph_serves(sys.argv[2]) else 'false')
    elif len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger', 'medium')):
        sys.exit(__doc__)
    else:
        try:
            select(*sys.argv[1:])
        except (SystemExit, OSError, subprocess.CalledProcessError, ValueError, KeyError, TypeError) as error:
            if sys.argv[3:] != ['medium']:
                raise
            sys.exit(f'UNKNOWN: {error}')
