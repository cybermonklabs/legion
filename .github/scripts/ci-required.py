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
import fnmatch
import hashlib
import importlib.util
import json
import os
import re
import stat
import subprocess
import sys
import tempfile
import time
from pathlib import Path, PurePosixPath

VETS = {
    'dispatch': ('go_vet_darwin', 'go_vet_linux'),
    'dispatch/internal': ('go_vet_darwin', 'go_vet_linux'),
    'internal': ('go_vet_darwin', 'go_vet_linux'),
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
TYPECHECK_READERS_FILE = '.github/typecheck-readers.json'
BAZEL_LABEL = re.compile(r'//[a-zA-Z0-9_./+-]*:[^\s:*]+')

GUIDES = {
    'AGENTS.md', 'CONTRIBUTING.md', 'docs/testing.md', 'scripts/e2e/README.md',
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

DEMOTION_EXCEPTIONS = {'//packages/dispatch:lint'}

DISPATCH = 'packages/envoy/internal/dispatch'
# The module that Dispatch's packages move to. The tables here name each of them below DISPATCH, wherever it stands.
DISPATCH_MODULE = 'dispatch/internal'
# Each old folder that packages leave, with the folder that they move to. The tables here name a package by its old
# folder, wherever it stands. A folder below another comes before it.
MOVES = (
    (DISPATCH, DISPATCH_MODULE),
    ('packages/envoy/checks/graph-kinds', 'dispatch/checks/graph-kinds'),
    ('packages/envoy/cmd/dispatch', 'dispatch/cmd/dispatch'),
    ('packages/envoy/cmd/merge-bot-check', 'dispatch/cmd/merge-bot-check'),
    ('packages/envoy/internal', 'internal'),
)
# The trees with a vet that a commit holds only before or after a move: one without a BUILD file has no vet to run.
MOVING_VETS = {'dispatch', DISPATCH_MODULE, 'internal'}
DISPATCH_API = DISPATCH + '/api'
CENSUS = DISPATCH_API + '/tests/issues'
CENSUS_INPUTS = DISPATCH_API + '/testdata/issue_key_census_inputs.txt'
SIGHT_WALK = DISPATCH_API + '/tests/sight'
SIGHT_WALK_PARTS = {f'{world}_walk_{part}_test' for world in ('sight', 'limited') for part in range(1, 17)}
CLIENT = 'packages/daemon/internal/dispatch'
CLIENT_INPUTS = {'packages/contracts', 'packages/envoy/internal/contracts', 'packages/envoy/steprecord'}
CLIENT_INPUT_TREES = ('packages/daemon', 'packages/envoy/dispatchwire')
DISPATCH_WEB = 'packages/dispatch'
# The selector takes the small tests of packages/dispatch, GRAPH_TESTS and DISTANT_TESTS that a change reaches from
# Bazel's graph of the comparison base (dispatch_graph). Each row here names tests that read a tree in that graph. A row
# that the graph does not hold fails .github/workflows/dispatch-graph.yaml on main and makes a selection take each test
# that the graph could hold (broken_dispatch_rows), so a query that loses readers cannot select fewer tests.
# RELATED_TESTS names them against removal. A row selects nothing.
DISPATCH_TEST_INPUTS = {
    'bazel/sh': {'browser_cover_pod_test'},
    'packages/contracts': {
        'e2e_cross_build_roster', 'expert_path_access_test', 'harness_restart_test',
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
        'fake_github_pull_ids_test', 'harness_restart_test',
        'hookless_reset_test', 'listening_addr_test', 'preview_links_seed_test', 'release_smoke_test',
        'run_server_test', 'stub_recordings_test',
    },
    'scripts/e2e/lib': {'harness_restart_test', 'hookless_reset_test'},
}
# Tests outside packages/dispatch that the graph also takes. legiond_test checks the modules that legiond links against
# the daemon's go.mod and go.sum, which it reads through //:go_work, and it builds the daemon's packages, so a change in
# any of them must select it.
LEGIOND_TEST = '//packages/daemon/cmd/legiond:legiond_test'
# A route census walks every route of Dispatch's server and judges what each takes or answers, so a change in any
# package that a route's handler or answer comes from can turn it red, though the change touches no file of the
# census's package. The graph selects each that a change reaches, small or medium: the required job runs both sizes. A
# change must keep each a test that the required job runs (check_graph_tests), and a label that it adds must be one
# (added_graph_tests): this stays a set of label strings, so that the comparison base's selector reads the tested one
# without running it (registered_graph_tests). The parts of api/tests/routes that walk the routes against a database
# follow its parts.bzl, and a new part needs a row here. route_tour_test stays out until it is split: alone, it takes
# longer than any other test of the required job.
ROUTE_CENSUSES = {
    # TestEachTextOfAReadHasATreeOrAReason
    '//packages/envoy/internal/dispatch/api/tests/issues:no_database_test',
    # TestEvery*V2*AnswersAHiddenTargetAsOneThatNobodyHas*
    '//packages/envoy/internal/dispatch/api/tests/sight:hidden_targets_test',
    # TestEachStepIsARowOfOneWalkOverHiddenTargets
    '//packages/envoy/internal/dispatch/api/tests/sight:no_database_test',
    # TestTheServedV2RoutesAreTheListedOnes and 17 more
    '//packages/envoy/internal/dispatch/api/tests/routes:no_database_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_1_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_2_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_3_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_4_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_5_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_6_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_7_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_8_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_9_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_reads_10_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_1_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_2_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_3_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_4_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_5_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_6_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_7_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_8_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_9_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_10_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_11_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_12_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_13_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_14_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_15_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_16_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_17_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:caller_writes_18_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:first_commits_1_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:first_commits_2_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:first_commits_3_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:first_commits_4_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:first_commits_5_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:first_commits_6_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:other_project_walk_1_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:other_project_walk_2_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:other_project_walk_3_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:other_project_walk_4_test',
    # TestEveryReadRowWritesOnlyItsProofAndCachesAndAnswersAsItsWriter
    '//packages/envoy/internal/dispatch/api/tests/routes:read_class_drive_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:route_inventory_1_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:route_inventory_2_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:second_addresses_1_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:second_addresses_2_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:second_addresses_3_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:second_addresses_4_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:second_addresses_5_test',
    '//packages/envoy/internal/dispatch/api/tests/routes:second_addresses_6_test',
}
GRAPH_TESTS = {LEGIOND_TEST, *ROUTE_CENSUSES}
# Small tests that judge what packages other than their own hold, so a change that touches no file of their package can
# turn one red. The graph selects each that a change reaches, with each of its shards. The required job cannot run every
# small test that a change reaches: a package that much of a module imports reaches thousands. Each test here costs that
# job up to a second on a change that reaches it. So a row names one that a change elsewhere has turned red on main and
# that runs for about half a minute at most.
DISTANT_TESTS = {
    '//:release_paths_test',
    '//packages/cipher-client:bun_test',
    '//packages/envoy-client:bun_test_dispatch',
    '//packages/envoy-client:bun_test_newer_subject_delivery',
    '//packages/envoy/cmd/cipherd:cipherd_nats_sets_test',
    '//packages/envoy/cmd/cipherd:cipherd_session_move_back_test',
    '//packages/envoy/cmd/dispatch:results_rules_attempts_test',
    '//packages/envoy/cmd/outbox-oldest-sampler:outbox-oldest-sampler_test',
    '//packages/envoy/envoybus:envoybus_test',
    '//packages/envoy/infra/core:layoutlive_test',
    '//packages/envoy/internal/cipher/oauth:oauth_test',
    '//packages/envoy/internal/dispatch/api/tests/issues:dispatch_cli_test',
    '//packages/envoy/internal/dispatch/legion:legion_contract_test',
    '//packages/envoy/internal/roleservice:roleservice_test',
    '//packages/envoy/internal/storeaudit:storeaudit_test',
    '//packages/envoy/internal/storeaudit:storeaudit_test_webhook_listener',
    '//packages/envoy/internal/topology:topology_test',
    '//packages/envoy/staticcensus:staticcensus_test',
    '//tools/cioptions:cioptions_test',
    '//tools/moves/cmd/legion-carry:legion-carry_test',
}
# Files that the graph must show as inputs of these tests, as it must hold each row of DISPATCH_TEST_INPUTS.
GRAPH_FILE_READERS = {'//packages/daemon:go.mod': {LEGIOND_TEST}, '//packages/daemon:go.sum': {LEGIOND_TEST}}
# Narrower rows for files that a repository rule reads, each of which otherwise selects every test of the graph. A key
# is a package and a file of it, as changed_inputs gives it, and a value names the targets of the graph that take what
# the rule reads from the file: a change of the file selects the tests that read one of them.
GRAPH_GAPS = {
    ('packages/envoy/scripts', 'dispatch-build-pins.txt'): {'//packages/envoy/scripts:dispatch_previous_release'},
}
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
# The larger tests of an API package stand apart from it, in api/tests/<subject>, since they run the whole API, so a
# change of the package alone would select none of them. A row names the test packages of a subject where they are not
# the one of its own name ('' is the root of the API). One that the tested tree lacks is left out.
API_SUBJECT_TESTS = {
    '': ('routes', 'requests'), 'core': ('routes', 'requests'), 'access': ('access', 'sight'),
    'documents': ('documents', 'artifacts'), 'legion': ('legion', 'workflow'),
    'issues': ('issues', 'issuelists', 'issuestate', 'closes', 'projects'),
}
FENCE_INPUTS = {FENCE, 'tests/models', *(DISPATCH + '/' + name for name in (
    'legion', 'api', 'api/apicode', 'api/core', 'api/core/requestkit', 'api/legion', 'api/usecases', 'store', 'processes',
))}
AGENT_SESSION = 'packages/daemon/internal/core/agentsession'
AGENT_SESSION_LEAN = AGENT_SESSION + '/lean'
TASK_GRAPH = 'packages/daemon/internal/core/taskgraph'
TASK_GRAPH_LEAN = TASK_GRAPH + '/lean'
LEAN_TOOLS = 'packages/daemon/internal/core/lean'
# Any package of the daemon can take an advisory lock of a new class.
LOCK_CLASSES = 'packages/daemon/internal/platform/pg/lockorder'
# legion-store-check refuses a migration that it would apply to a store with data when its reviewed.json does not list
# it with the sha256 of its SQL, as store.Migrations gives it, without the lines that begin with --. The migrations
# package holds that SQL, and the store package changes the SQL of one and opens the store that the check reads, so a
# change to either runs the check before the merge.
STORE = 'packages/daemon/internal/store'
STORE_INPUTS = {STORE, STORE + '/migrations'}
STORE_CHECK = 'packages/daemon/cmd/legion-store-check'
BROKER_REFERENCE_SOURCES = 'packages/envoy'
BROKER_REFERENCE_PACKAGE = 'docs/site'
GRANT = 'packages/envoy/natsgrant'
ENVOY = 'packages/envoy'
MOUNTS_ROUTES = (API, DISPATCH + '/routes', DISPATCH + '/app', DISPATCH + '/platform/routing', ENVOY + '/cmd/dispatch')
DEAD_CODE = ENVOY + '/checks/dead-code'
SUBJECT_ORDER = ENVOY + '/checks/subject-order'
ENVOY_CHECKS = {ENVOY + '/checks/graph-kinds', ENVOY + '/checks/marks', SUBJECT_ORDER}
RELEASE_LISTS = {'.github/agent-secrets-client-targets.json', '.github/go-release-targets.json'}
PLUGINS = ('packages/pi-envoy', 'packages/pi-legion')
BUNDLED_BY_PLUGINS = ('packages/contracts', 'packages/envoy-client', 'packages/pi-shared')
SCHEMAS_AT_IMPORT = {'bun_test_schemas_at_import'}
API_DOCUMENT = re.compile(r'packages/contracts/(schemas/dispatch-openapi(-v2|-internal|-test-hooks)?/.+|'
                          r'scripts/(gen-api|openapi-files)\.ts)')
API_TARGETS = ('//packages/contracts:api_documents', '//packages/contracts:api_generated')
API_LABELS = f'({"|".join(API_TARGETS)})'
API_ROUTES = ':(glob)packages/contracts/schemas/dispatch-openapi*/paths/*'
API_DOCUMENT_READERS = {
    ENVOY + '/cmd/dispatch': {'openapi_check', 'openapi_hooks_check'},
    ENVOY + '/cmd/merge-bot-check': {'merge-bot-check_test'},
    'packages/pi-legion': {'bun_test_controller_p0_api_fields'},
    'scripts/search-measure': {'unittest_measure_test'},
}
STATEMENTS = DISPATCH + '/statements'
STATEMENT_TESTS = {
    DISPATCH + '/blockwire': {'blockwire_test'},
    DISPATCH + '/graphstore': {'graphstore_kinds_test'},
    DISPATCH + '/store': {'store_table_classes_test'},
    DISPATCH + '/store/storetest': {'storetest_kinds_test'},
    DISPATCH + '/toolspec': {'toolspec_test'},
}
COMMAND = re.compile(DISPATCH + r'/toolspec/dispatch_tool_.+_generated\.go')
COMMAND_TESTS = {'packages/envoy-client': {'bun_test_dispatch'}}
MIGRATION = re.compile(DISPATCH + '/store/migrations/.+')
MIGRATION_READERS = {ENVOY + '/cmd/dispatch': {'dispatch_previous_schema_test'}, CENSUS: {'source_guards_test'}}
# Each of these reads Go files across the module. pgchannels_test also reads the functions that the migrations leave.
CHANNEL_READERS = {DISPATCH + '/pgchannels': {'pgchannels_test'}}
MODULE_READERS = {
    **CHANNEL_READERS,
    ENVOY + '/internal/lastseqfault/window/faultcases': {'faultcases_test'},
    ENVOY + '/internal/orbitimports': {'orbitimports_test'},
    ENVOY + '/internal/textcheck': {'textcheck_test'},
    ENVOY + '/natslayout/verify': {'verify_test'},
}
# scripts/e2e has no BUILD file of its own, and the type check one package below compiles its files.
E2E_PROGRAM = re.compile(r'scripts/e2e/[^/]+\.ts')
E2E_PROGRAM_READERS = {'scripts/e2e/lib': {'typecheck'}}
# The same package holds the scan that reads all shell scripts of scripts/e2e together.
E2E_SCRIPT = re.compile(r'scripts/e2e/.+\.sh')
E2E_SCRIPT_READERS = {'scripts/e2e/lib': {'bun_test_start_settings_checkout'}}
PATH_READERS = {API_DOCUMENT: API_DOCUMENT_READERS, MIGRATION: MIGRATION_READERS, E2E_PROGRAM: E2E_PROGRAM_READERS,
                E2E_SCRIPT: E2E_SCRIPT_READERS, COMMAND: COMMAND_TESTS}
PATH_READERS[re.compile(ENVOY + r'/.+\.go')] = MODULE_READERS
PATH_READERS[re.compile(MIGRATION.pattern + r'\.sql')] = CHANNEL_READERS
# What the server's operations are declared in, and the versions of the modules that render them.
PATH_READERS[re.compile(ENVOY + r'/(internal/dispatch/)?go\.mod|' + API + r'/.+(?<!_test)\.go')] = {
    ENVOY + '/cmd/dispatch': API_DOCUMENT_READERS[ENVOY + '/cmd/dispatch']}
PMDOC = DISPATCH + '/pmdoc'
BLOCK_SCHEMA = PMDOC + '/schema/blocks.json'
RELEASE_ONE_FRAMES = ENVOY + '/cmd/listener/testdata/release_one_direct_post_frames.json'
REFUSAL_DESCRIPTIONS = ENVOY + '/internal/cipher/oauth/testdata/refusal-descriptions.json'
SERVER_FILES = {
    'packages/envoy-client': {
        'bun_test': {DISPATCH + '/checkinreport/testdata/answers/*',
                     DISPATCH + '/model/testdata/cases/ask-answer-lines.json',
                     ENVOY + '/internal/bus/testdata/private-stream-subjects.json'},
        'bun_test_base_release': {RELEASE_ONE_FRAMES},
        'bun_test_connections': {ENVOY + '/natscred/testdata/refusals.json'},
        'bun_test_device_login': {REFUSAL_DESCRIPTIONS},
        'bun_test_dispatch': {DISPATCH + '/asof/testdata/absent-fields.json', API + '/testdata/status-change/*.json',
                              API + '/testdata/main-answer-shapes/*.shape.json'},
        'bun_test_dispatch_io': {ENVOY + '/internal/cipherclient/testdata/github-actions-token.json'},
    },
    'packages/cipher-client': {
        'bun_test': {
            REFUSAL_DESCRIPTIONS, ENVOY + '/cmd/cipher/testdata/settings-file-keys.json',
            ENVOY + '/internal/cipher/api/testdata/unreadable-key-set-answers.json',
            ENVOY + '/internal/cipher/oauth/testdata/refusal-codes.json',
            *(ENVOY + f'/internal/cipherclient/testdata/{name}.json' for name in (
                'github-actions-token', 'machine-identities', 'renewal', 'wire')),
            *(ENVOY + f'/internal/ciphertoken/testdata/connection-proof-{name}.json' for name in ('go', 'ts'))},
        'bun_test_device_login': {REFUSAL_DESCRIPTIONS},
    },
    'packages/contracts': {
        'bun_test': {
            RELEASE_ONE_FRAMES,
            *(DISPATCH + f'/text/testdata/dispatch-{name}.json' for name in (
                'block-id-encodings', 'code-ranges', 'text-references')),
            ENVOY + '/internal/contracts/dispatch_issue_status.go', PMDOC + '/block_views_generated.go',
            PMDOC + '/testdata/ask-block-scanner.json', PMDOC + '/testdata/block-pointer-values.json'},
        'check_go': {ENVOY + '/**/*generated.go', DISPATCH + '/text/dashboard-pages.json', RELEASE_ONE_FRAMES},
    },
    PMDOC + '/gen': {'check': {BLOCK_SCHEMA, *(PMDOC + '/testdata/' + name for name in (
        'browser-attributes.json', 'corpus/*.md', 'engine-answers.json', 'fixtures.json', 'plan-with-pull-request.json',
        'plan-with-pull-request.md', 'splices.json', 'task-form-live-main.json', 'task-form-live.json',
        'task-form-near.json', 'task-form-near/*.md', 'task-form-paste.json', 'typed-fence-lines.json'))}},
    'packages/proof-editor': {
        'bun_test_hard_break_before_html': {BLOCK_SCHEMA, PMDOC + '/testdata/hard-break-before-html-grid.json'},
        'bun_test_live_tables': {BLOCK_SCHEMA},
        'bun_test_long_markdown': {BLOCK_SCHEMA},
        'bun_test_markdown': {BLOCK_SCHEMA, PMDOC + '/testdata/fixtures.json',
                              PMDOC + '/testdata/plan-with-pull-request.json'},
        'bun_test_markdown_parsers': {BLOCK_SCHEMA, PMDOC + '/testdata/typed-block-parity.json'},
        'bun_test_markdown_paste': {BLOCK_SCHEMA, *(PMDOC + f'/testdata/{name}.json' for name in (
            'fixtures', 'task-form-live', 'task-form-near', 'task-form-paste'))},
    },
    'packages/pi-legion': {'bun_test_controller_p0_api_fields': {BLOCK_SCHEMA}},
}
for package, tests in SERVER_FILES.items():
    for test, files in tests.items():
        for file in files:
            PATH_READERS.setdefault(re.compile(fnmatch.translate(file)), {}).setdefault(package, set()).add(test)
SERVER_FILE_PACKAGES = (
    'packages/cipher-client', 'packages/contracts', 'packages/envoy-client', 'packages/proof-editor',
    *(ENVOY + '/' + name for name in (
        'cmd/cipher', 'cmd/listener', 'internal/bus', 'internal/cipher/api', 'internal/cipher/oauth',
        'internal/cipherclient', 'internal/ciphertoken', 'internal/contracts', 'internal/contracts/keyshape',
        'internal/prtext', 'launcherwire', 'listenerwire', 'listenerwire/native', 'natscred', 'rolecaller')),
    *(DISPATCH + '/' + name for name in (
        'api', 'api/apitest', 'asof', 'checkinreport', 'legion', 'model', 'pmdoc', 'pmdoc/gen', 'refs', 'rolesend',
        'text', 'toolspec', 'webcaps')),
)
PATH_READERS[re.compile(rf'({"|".join(SERVER_FILE_PACKAGES)})/BUILD\.bazel')] = {'': {'ci_selector_server_files_test'}}
REMOVED_ROUTE_READERS = {ENVOY + '/cmd/dispatch': {'dispatch_checkout_builds_test'}}
MUTANTS = tuple(f':(glob){tree}/**/testdata/mutants/*.patch' for tree in (ENVOY, DISPATCH_MODULE))
# A pattern, so that the BUILD file alone holds the number of parts.
MUTANT_READERS = {ENVOY + '/scripts': {'airlock_mutants_apply*_test'}}
FAULTS = tuple(f':(glob){tree}/**/faults/*.patch' for tree in (ENVOY, DISPATCH_MODULE))
PATCH_HEADER = r'^(diff --git|---|\+\+\+) '
RELATED_TESTS = {
    'scripts': {'broker_role_inputs_test', 'bun_test_semantic_line_breaks_guides', 'check_biome_design',
                'check_biome_design_test', 'dispatch_broker_role_test', 'proof_selection_test',
                'typecheck_readers_test'},
    FENCE: {'formal_model_dispatch_fence'},
    SERVED_ROUTES: {'no_database_test'},
    AGENT_SESSION_LEAN: {'modules_test', 'step_agentsession_fixed_seed_test', 'step_agentsession_test'},
    TASK_GRAPH_LEAN: {'modules_test', 'step_taskgraph_test'},
    LOCK_CLASSES: {'lockorder_test'},
    'packages/daemon': {'worker_omp_pin_test'},
    'packages/daemon/cmd/legiond': {'legiond_test'},
    'packages/envoy/infra/core': {'core_test'},
    'packages/envoy/infra/gcp': {'gcp_test'},
    CENSUS: {'issue_key_census_test'},
    SIGHT_WALK: SIGHT_WALK_PARTS,
    DEAD_CODE: {'deadcode_test', 'unused_test'},
    **STATEMENT_TESTS,
    **dict.fromkeys(PLUGINS, SCHEMAS_AT_IMPORT),
    **REMOVED_ROUTE_READERS,
    BROKER_REFERENCE_PACKAGE: {'broker_reference_test', 'broker_refusals_test'},
    CLIENT: {'api_document_test'},
    STORE_CHECK: {'legion-store-check_test'},
    DISPATCH_WEB: set().union(*DISPATCH_TEST_INPUTS.values()),
    'packages/envoy-client': COMMAND_TESTS['packages/envoy-client'],
}
for readers in PATH_READERS.values():
    for package, names in readers.items():
        RELATED_TESTS[package] = RELATED_TESTS.get(package, set()) | names


def within(package, tree):
    return package == tree or package.startswith(tree + '/')


def table_name(path):
    """The path by which the tables here name a file or a package: for one that moved, that below its old folder."""
    return next((old + path.removeprefix(new) for old, new in MOVES if within(path, new)), path)


def places(path):
    """Each path at which a tree can hold this file or package."""
    name = table_name(path)
    return (name, *[new + name.removeprefix(old) for old, new in MOVES if within(name, old)][:1])


def place(path, tree):
    """The path at which tree holds this file or package, or path itself where tree does not hold it."""
    return next((name for name in (path, *places(path)) if name in tree), path)


def label_at(label, tree):
    package, _, target = label[2:].partition(':')
    return f'//{place(package, tree)}:{target}'


def label_places(label):
    package, _, target = label[2:].partition(':')
    return {f'//{path}:{target}' for path in places(package)}


NAMED_LABELS = {label for package, names in (*RELATED_TESTS.items(), *MUTANT_READERS.items())
                for name in names for label in label_places(f'//{package}:{name}')}
NAMED_LABELS.update(*(label_places(label) for label in DISTANT_TESTS))

ALWAYS_REQUIRED = {
    '//packages/envoy:edited_migrations',
    '//packages/envoy:squawk_migrations',
    '//scripts:check_biome_tree_daemon',
    '//scripts:check_biome_tree_dispatch_server',
    '//scripts:check_biome_tree_dispatch_web',
    '//scripts:check_biome_tree_envoy',
    '//scripts:check_biome_tree_rest',
}
BUILD_SERVICE_REQUIRED = {'//docs/site:typecheck', '//docs/site:build'}
GO_MOD_TIDY = '//bazel/go:check_go_mod_tidy'
GO_WORK_SUM = '//bazel/go:check_go_work_sum'
WORKSPACE_GUARDS = ('//bazel/go:check_go_modules_listed', '//bazel/go:check_go_pins', GO_WORK_SUM)

KNOWN_FAILURES = {
}


def git(*args):
    return subprocess.check_output(['git', *args]).decode('utf-8', 'surrogateescape')


SELECTOR = '.github/scripts/ci-required.py'


def assignment_nodes(module, name):
    return [node for node in module.body
            if (isinstance(node, ast.Assign) and
                any(isinstance(target, ast.Name) and target.id == name for target in node.targets)) or
            (isinstance(node, ast.AnnAssign) and node.value is not None and
             isinstance(node.target, ast.Name) and node.target.id == name)]


def known_failure_nodes(module):
    return assignment_nodes(module, 'KNOWN_FAILURES')


def assigned_labels(module, name):
    """The labels that a selector's syntax tree assigns to name last, read without running the selector."""
    nodes = assignment_nodes(module, name)
    if not nodes:
        return set()
    try:
        labels = ast.literal_eval(nodes[-1].value)
    except (TypeError, ValueError):
        labels = None
    if not (labels == {} or (isinstance(labels, set) and all(isinstance(label, str) for label in labels))):
        sys.exit(f'{name} in {SELECTOR} must be a set of label strings: the selector reads it without '
                 'running the file.')
    return set(labels)


def listed_failures(module):
    """The KNOWN_FAILURES that a selector's syntax tree assigns last, read without running the selector."""
    return assigned_labels(module, 'KNOWN_FAILURES')


def selector_module(commit):
    if not git('ls-tree', commit, '--', SELECTOR):
        return None
    try:
        return ast.parse(subprocess.check_output(['git', 'show', f'{commit}:{SELECTOR}']))
    except SyntaxError:
        sys.exit(f'{SELECTOR} at {commit} does not parse.')


GRAPH_REGISTRY = ('LEGIOND_TEST', 'ROUTE_CENSUSES', 'GRAPH_TESTS')
MUTATORS = {'add', 'update', 'discard', 'remove', 'pop', 'clear', 'intersection_update', 'difference_update',
            'symmetric_difference_update'}


def registered_graph_tests(module):
    """The labels of GRAPH_TESTS in a selector's syntax tree, read without running the selector. GRAPH_TESTS must be
    {LEGIOND_TEST, *ROUTE_CENSUSES}, each assigned once as a literal and changed by no other statement, so that these
    labels are the ones that its graph query names."""
    if not assignment_nodes(module, 'GRAPH_TESTS'):
        return set()
    changed = [node for node in ast.walk(module)
               if isinstance(node, ast.AugAssign) and isinstance(node.target, ast.Name) and node.target.id in
               GRAPH_REGISTRY or isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute) and
               node.func.attr in MUTATORS and isinstance(node.func.value, ast.Name) and
               node.func.value.id in GRAPH_REGISTRY]
    shape = ast.dump(ast.parse('{LEGIOND_TEST, *ROUTE_CENSUSES}', mode='eval').body)
    nodes = {name: assignment_nodes(module, name) for name in GRAPH_REGISTRY}
    legiond = nodes['LEGIOND_TEST'][0].value if len(nodes['LEGIOND_TEST']) == 1 else None
    legiond = legiond.value if isinstance(legiond, ast.Constant) else None
    if (changed or any(len(assigned) != 1 for assigned in nodes.values()) or not isinstance(legiond, str)
            or ast.dump(nodes['GRAPH_TESTS'][0].value) != shape):
        sys.exit(f'GRAPH_TESTS in {SELECTOR} must be {{LEGIOND_TEST, *ROUTE_CENSUSES}}, each assigned once as a literal '
                 'and changed by no other statement: the selector of the comparison base reads them without running '
                 'the file, to check each label that the change adds.')
    return {legiond} | assigned_labels(module, 'ROUTE_CENSUSES')


def added_graph_tests(base, head):
    """The labels that the tested selector adds to GRAPH_TESTS. The comparison base's selector runs the selection, so
    it reads them without running the tested one, and the selection checks each (check_graph_tests) before a later
    base's graph query names it."""
    if not git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', base, head, '--', SELECTOR):
        return set()
    module = selector_module(head)
    return set() if module is None else registered_graph_tests(module) - GRAPH_TESTS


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
        'bazel/postgres/pg_server_in_memory.sh', 'bazel/sh/command-result.sh',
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
        'packages/envoy/scripts/serve-dispatch.sh',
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


def is_typecheck_readers_input(path):
    """Whether `path` can change which type checks compile a tree's files, as //scripts:typecheck_readers_test lists
    them: a TypeScript or JavaScript file, a JSON or JSONC file such as a tsconfig, a package manifest or the list, the
    lockfile, a BUILD file, or a Starlark file."""
    name = path.rpartition('/')[2]
    return (name.endswith(('.ts', '.tsx', '.mts', '.cts', '.js', '.jsx', '.mjs', '.cjs', '.json', '.jsonc', '.bzl'))
            or name in ('BUILD', 'BUILD.bazel') or path == 'bun.lock')


def checked_comparison(base, head):
    if not all(re.fullmatch('[0-9a-f]{40}', revision) for revision in (base, head)):
        sys.exit('Expected two full commit hashes')
    if git('cat-file', '-t', base).strip() != 'commit':
        sys.exit('The comparison base is not a commit')
    if git('rev-parse', 'HEAD').strip() != head:
        sys.exit('The checkout does not match the tested commit')


def changed_file_statuses(base, head):
    files = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    fields = iter(files.split('\0')[:-1])
    return zip(fields, fields, strict=True)


def changed_inputs(base, head, *, exclude_docs=False):
    checked_comparison(base, head)
    before, old_paths = tree_files(base)
    after, paths = tree_files(head)
    for package in after:
        if package == 'scripts/biome-design' or package.startswith('scripts/biome-design/'):
            sys.exit(f'Design plugins must stay in //scripts, not //{package}')
    packages, modules, native = set(), set(), set()
    script_tests, dispatch_inputs = set(), set()
    entries = False
    build_changed = False
    notes_changed = False
    path_patterns = set()
    touched = []
    for status, path in changed_file_statuses(base, head):
        entry = CHANGELOG_ENTRY.fullmatch(path)
        modes = {tree[path] for tree in (old_paths, paths) if path in tree}
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = PurePosixPath(path).name in ('BUILD', 'BUILD.bazel')
        if entry and entry[1] in CHANGELOG_PACKAGES and modes <= {'100644', '100755'}:
            entries = True
            continue
        if (owner := next((parent for parent in parents if parent in before), None)) is not None:
            whole = boundary or status == 'A'
            dispatch_inputs.add((owner, None if whole else path.removeprefix(owner + '/' if owner else '')))
        if boundary and (outer := next((parent for parent in parents if parent in after), None)) is not None:
            dispatch_inputs.add((outer, None))
        declaration = boundary or path.endswith('.bzl') or path.startswith('bazel/patches/')
        build_changed |= boundary
        notes_changed |= parents[0] == '.dispatch/architecture' and path.endswith('.md')
        path_patterns.update(pattern for pattern in PATH_READERS if pattern.fullmatch(table_name(path)))
        if path == 'packages/contracts/BUILD.bazel' and status == 'M' and documents_rule(base) != documents_rule(head):
            path_patterns.add(API_DOCUMENT)
        if is_broker_input(path):
            script_tests.add('dispatch_broker_role_test')
        if is_proof_selection_input(path):
            script_tests.add('proof_selection_test')
        if old_paths.get(TYPECHECK_READERS_FILE) in ('100644', '100755') and is_typecheck_readers_input(path):
            script_tests.add('typecheck_readers_test')
        if path.startswith(DESIGN_ROOTS) or path in DESIGN_CONFIGS:
            script_tests.add('check_biome_design')
            if PurePosixPath(path).name in DESIGN_CONFIGS:
                script_tests.add('check_biome_design_test')
        if (path in ('bun.lock', 'scripts/package.json', 'scripts/check-biome-design.sh', 'MODULE.bazel') or
                (path.startswith('scripts/biome-design/') and path.endswith('.grit'))):
            script_tests.add('check_biome_design_test')
        path_owners = []
        for tree in ([after] if status == 'A' and not boundary else [before, after]):
            package = next((parent for parent in parents if parent in tree), None)
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
                sys.exit(f'Cannot query package {package!r} safely')
            path_owners.append(package)
            guide = is_guide(path, package)
            if exclude_docs and (guide or PurePosixPath(path).name == 'README.md' or
                                 (path.startswith('docs/') and path.endswith(('.md', '.mdx')))):
                continue
            packages.add(package)
            if declaration and (parents[0] if boundary else package) in BROKER_DECLARATION_PACKAGES:
                script_tests.add('broker_role_inputs_test')
            if guide:
                script_tests.add('bun_test_semantic_line_breaks_guides')
        touched.append((status, path, path_owners))
        if path in RELEASE_LISTS:
            packages.add(SUBJECT_ORDER)
        if module := next((parent for parent in parents if parent in VETS), None):
            modules.add(module)
            if module == ENVOY or module in MOVING_VETS:  # each imports packages of the others
                modules.update({ENVOY} | MOVING_VETS)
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
    modules -= MOVING_VETS - after.keys()
    return (packages & before.keys(), packages & after.keys(), modules, native, paths, before, after,
            entries, build_changed, notes_changed, path_patterns, dispatch_inputs, script_tests, touched)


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
    graphed = {DISPATCH_WEB, *(table_name(label_package(label)) for label in GRAPH_TESTS | DISTANT_TESTS)}
    return (DISPATCH_WEB in old_tree and bool(dispatch_inputs) and
            not graphed <= {table_name(package) for package in changed})


def owners(base, head):
    """The changed packages, the changed vetted modules, the head's paths, and whether a required selection reads the
    graph of the small tests of packages/dispatch."""
    before, packages, modules, _, paths, old_tree, *_, dispatch_inputs, _, _ = changed_inputs(base, head)
    return packages, modules, paths, reads_dispatch_graph(before | packages, old_tree, dispatch_inputs)


def changes_envoy_module(changed):
    return any(within(name, ENVOY) and not within(name, ENVOY + '/infra') for name in changed)


def dead_code_targets(changed):
    if not changes_envoy_module(changed):
        return {}
    server = any(within(name, tree) for name in changed for tree in (ENVOY + '/cmd/dispatch', ENVOY + '/dispatchops', DISPATCH))
    return {DEAD_CODE: RELATED_TESTS[DEAD_CODE] if server else {'deadcode_test'}}


def census_inputs(base):
    packages = set()
    for entry in git('ls-tree', '--full-tree', '-z', base, '--', *places(CENSUS_INPUTS)).split('\0')[:-1]:
        metadata, _, path = entry.partition('\t')
        if metadata.split()[0] not in ('100644', '100755'):
            sys.exit(f'Expected a regular file at {path}')
        lines = git('show', f'{base}:{path}').splitlines()
        packages |= {table_name(line.strip()) for line in lines if line.strip() and not line.startswith('#')}
    return packages


def changes_api(changed):
    return any(within(name, DISPATCH_API) and not name.startswith(DISPATCH_API + '/tests/') for name in changed)


def census_wanted(changed, census):
    return bool(changed & (census | {CENSUS})) or changes_api(changed)


def related_targets(changed, definitions, script_tests, census):
    changed = changed - {SUBJECT_ORDER}
    targets = dead_code_targets(changed)
    if script_tests:
        targets['scripts'] = script_tests
    if any(name == source or name.startswith(source + '/') for name in changed for source in BUNDLED_BY_PLUGINS):
        targets.update(dict.fromkeys(PLUGINS, SCHEMAS_AT_IMPORT))
    if changed & FENCE_INPUTS:
        targets[FENCE] = RELATED_TESTS[FENCE]
    if any(within(name, tree) for name in changed for tree in MOUNTS_ROUTES):
        targets[SERVED_ROUTES] = RELATED_TESTS[SERVED_ROUTES]
    for core, lean in ((AGENT_SESSION, AGENT_SESSION_LEAN), (TASK_GRAPH, TASK_GRAPH_LEAN)):
        if any(within(name, core) or within(name, LEAN_TOOLS) for name in changed):
            targets[lean] = RELATED_TESTS[lean]
    if 'tests/models' in changed or any(within(name, 'packages/daemon') for name in changed):
        targets[LOCK_CLASSES] = RELATED_TESTS[LOCK_CLASSES]
    if changed & {'', 'bazel/tools'}:
        targets['packages/daemon'] = RELATED_TESTS['packages/daemon']
    if any(within(name, STATEMENTS) for name in changed):
        targets.update(STATEMENT_TESTS)
    if GRANT in changed:
        for package in ('packages/envoy/infra/core', 'packages/envoy/infra/gcp'):
            targets[package] = RELATED_TESTS[package]
    if census:
        targets[CENSUS] = {'issue_key_census_test'}
    if changes_api(changed):
        targets[SIGHT_WALK] = RELATED_TESTS[SIGHT_WALK]
    if any(name == BROKER_REFERENCE_SOURCES or name.startswith(BROKER_REFERENCE_SOURCES + '/') for name in changed):
        targets[BROKER_REFERENCE_PACKAGE] = RELATED_TESTS[BROKER_REFERENCE_PACKAGE]
    if changed & CLIENT_INPUTS or any(
            name == tree or name.startswith(tree + '/') for name in changed for tree in CLIENT_INPUT_TREES):
        targets[CLIENT] = RELATED_TESTS[CLIENT]
    if changed & STORE_INPUTS:
        targets[STORE_CHECK] = RELATED_TESTS[STORE_CHECK]
    return labels_in(targets, definitions)


def typecheck_list(revision, which):
    """For each package, the type checks of other packages that compile its files, as the list of revision holds them,
    or None where revision has no list."""
    entry = git('ls-tree', '--full-tree', '-z', revision, '--', TYPECHECK_READERS_FILE)
    if not entry:
        return None
    if entry.split()[0] not in ('100644', '100755'):
        sys.exit(f'Expected a regular file at {TYPECHECK_READERS_FILE} of {which}')
    try:
        listed = json.loads(git('show', f'{revision}:{TYPECHECK_READERS_FILE}'))
    except json.JSONDecodeError as error:
        sys.exit(f'{TYPECHECK_READERS_FILE} of {which} is not JSON: {error}')
    if not isinstance(listed, dict) or not all(isinstance(labels, list) for labels in listed.values()):
        sys.exit(f'{TYPECHECK_READERS_FILE} of {which} is not an object of lists')
    for package, labels in listed.items():
        if bad := [label for label in labels if not isinstance(label, str) or not BAZEL_LABEL.fullmatch(label)
                   or '...' in label.partition(':')[0]]:
            sys.exit(f'{TYPECHECK_READERS_FILE} of {which} names no Bazel label for {package!r}: {bad!r}')
    return {package: set(labels) for package, labels in listed.items()}


def typecheck_lists(base, head):
    """The base's list of the type checks that compile each package's files, that list with each label that the list of
    the tested commit adds, and the list of the tested commit, which is the base's where the tested commit has none."""
    listed = typecheck_list(base, 'the comparison base')
    if listed is None:
        return {}, {}, {}
    tested = typecheck_list(head, 'the tested commit')
    if tested is None:
        return listed, listed, listed
    return listed, {package: listed.get(package, set()) | tested.get(package, set())
                    for package in listed.keys() | tested.keys()}, tested


def typecheck_readers(lists, changed, definitions):
    """The type checks that compile the files of a changed package, in packages that definitions holds. Each mode's
    query keeps those of its sizes."""
    return {label for package, labels in lists.items() if package in changed
            for label in labels if label[2:].partition(':')[0] in definitions}


def labels_in(targets, definitions):
    if unnamed := sorted({f'//{package}:{name}' for package, names in targets.items() for name in names} - NAMED_LABELS):
        sys.exit(f'RELATED_TESTS does not name the related tests {unnamed}: name them, so that the selector '
                 'guards them.')
    held = {package: path for package in targets if (path := place(package, definitions)) in definitions}
    for path in held.values():
        if definitions[path] not in ('100644', '100755'):
            sys.exit(f'No regular BUILD file for related package {path!r}')
    return {f'//{path}:{target}' for package, path in held.items() for target in targets[package]}


def path_targets(path_patterns, definitions):
    return set().union(*(labels_in(PATH_READERS[pattern], definitions) for pattern in path_patterns))


def api_subject_tests(changed, definitions):
    """The packages in definitions that hold the larger tests of the changed packages of Dispatch's API."""
    subjects = {name.removeprefix(API).lstrip('/').partition('/')[0] for name in changed if within(name, API)}
    return {place(f'{API}/tests/{tests}', definitions) for subject in subjects
            for tests in API_SUBJECT_TESTS.get(subject, (subject,))} & definitions.keys()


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
        vetted = tree in VETS and (tree not in MOVING_VETS or f'{tree}/BUILD.bazel' in paths)
        if (vetted or tree in NATIVE_VETS or tree in ROOT_WITHOUT_VETS or parent.name == 'testdata'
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


def build_files_naming(pattern, commit):
    grep = subprocess.run(['git', 'grep', '-lzwE', pattern, commit, '--', '*BUILD', '*BUILD.bazel', '*.bzl'],
                          stdout=subprocess.PIPE)
    if grep.returncode not in (0, 1):
        grep.check_returncode()
    return grep.stdout.decode('utf-8', 'surrogateescape').split('\0')[:-1]


def document_packages(commit, definitions):
    names, known = {API_LABELS}, set()
    while names != known:
        known = set(names)
        uses = '|'.join(sorted(names))
        files = build_files_naming(uses, commit)
        for file in files:
            if file.endswith('.bzl'):
                names.update(names_bound(git('show', file), re.compile(rf'(?<!\w)({uses})(?!\w)')))
    parents = ([parent.as_posix() if parent.parts else '' for parent in PurePosixPath(file.partition(':')[2]).parents]
               for file in files)
    return {next(parent for parent in above if parent in definitions) for above in parents}


def route_tests(commit, definitions):
    if unnamed := [target for target in API_TARGETS if not build_files_naming(f'{target}"', commit)]:
        sys.exit(f'No BUILD or .bzl file names {" or ".join(unnamed)}, so the tests that check a removed route are not '
                 'found through it. First merge a selector whose API_TARGETS holds the name that it has now.')
    packages = ' '.join(f'//{package}:*' for package in sorted(document_packages(commit, definitions)))
    held = ' union '.join(rf'attr({name}, "{API_LABELS}[,\]]", $all)' for name in ('data', 'generated', 'srcs'))
    rows = query_rows(rf'let all = set({packages}) in let held = {held} in attr(size, "^small$", '
                      r'kind(".*_test rule$", $held union same_pkg_direct_rdeps($held))) '
                      r'except attr(tags, "[\[ ]manual[,\]]", $all)')
    if not rows:
        sys.exit('No small test holds the API documents of //packages/contracts, so nothing checks a removed route.')
    return {entry['rule']['name'] for _, entry in rows}


def public_test(label):
    """The label of the test that label is a shard of, or label itself, so a selection that takes the test takes
    each of its shards, <name>_shard_<n> (bazel/go/defs.bzl)."""
    return re.sub(r'_shard_[1-9][0-9]*$', '', label)


def named_by(names, label):
    """Whether names, labels and label patterns, take label or the test that label is a shard of."""
    return (label in names or public_test(label) in names
            or any(fnmatch.fnmatchcase(label, name) for name in names if '*' in name))


# The selector asks for these tests, or looks for them in the graph, by this label alone.
EXACT_TESTS = {GAZELLE_TEST, CHANGELOG_TEST, *label_places(NOTE_CHECK), GO_MOD_TIDY, *WORKSPACE_GUARDS,
               *(name for label in GRAPH_TESTS for name in label_places(label)), *ALWAYS_REQUIRED,
               *BUILD_SERVICE_REQUIRED,
               *(f'//{module}:{vet}' for module, vets in VETS.items() for vet in vets),
               *(f'//{DISPATCH_WEB}:{name}' for names in DISPATCH_TEST_INPUTS.values() for name in names)}


def other_name(label):
    """The second of the two names that the first part of a split test can have, <name> and <name>_shard_1."""
    return label.removesuffix('_shard_1') if label.endswith('_shard_1') else f'{label}_shard_1'


def head_name(label, base_tests, head_tests):
    """The label in the head of the test that the base or the selector calls label. Its two names are one test, unless
    a tree has a test at both."""
    other = other_name(label)
    moved = label not in head_tests and other in head_tests and not {label, other} <= base_tests
    return other if moved and label not in EXACT_TESTS else label


def rule_tags(rule):
    return {tag for attr in rule.get('attribute', []) if attr['name'] == 'tags'
            for tag in attr.get('stringListValue', [])}


def query_labels(packages, mode, *, cwd=None, related=(), extra_tests=(), dependents=frozenset()):
    """The tests of mode's sizes that the selection takes from packages, related and extra_tests, or each rule, test rule
    or nonmanual test of them in mode 'rules', 'test rules' or 'nonmanual tests'. Dependents are packages that depend on
    the change (dependent_packages): of their tests it takes each non-manual one that it does not take already, except
    one tagged exclusive-if-local, which runs alone without remote execution, and whose label it prints after
    'Runs alone, so left out:'."""
    changed = packages
    packages = packages | dependents | {label[2:].partition(':')[0] for label in related}
    patterns = [f'//{package}:*' for package in sorted(packages)]
    patterns.extend(sorted(extra_tests))
    if not patterns:
        return set()
    pool = f'set({" ".join(patterns)})'
    if mode in ('rules', 'test rules', 'nonmanual tests'):
        rules = 'kind(".* rule$", $pool)'
    else:
        sizes = {'required': '^small$', 'required medium': '^medium$', 'larger': '^(medium|large|enormous)$',
                 'medium': '^medium$'}[mode]
        rules = f'attr(size, "{sizes}", kind(".*_test rule$", $pool))'
    query = f'let pool = {pool} in {rules} ' + r'union filter(":BUILD(\.bazel)?$", $pool)'
    query_flags = ['--lockfile_mode=error'] if mode == 'medium' else []
    loaded, labels, skipped, alone = set(), set(), {}, set()
    for row, entry in query_rows(query, cwd=cwd, attrs='tags', flags=query_flags):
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
        elif entry['type'] == 'RULE' and mode in ('test rules', 'nonmanual tests'):
            if rule['ruleClass'].endswith('_test') and (mode == 'test rules' or 'manual' not in rule_tags(rule)):
                labels.add(label)
        elif entry['type'] == 'RULE' and rule['ruleClass'].endswith('_test'):
            tags = rule_tags(rule)
            wanted = package in changed or named_by(related, label) or extra
            dependent = not wanted and package in dependents and 'manual' not in tags
            if dependent and 'exclusive-if-local' in tags:
                alone.add(label)
            elif (wanted or dependent) and 'manual' not in tags:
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
    for label in sorted(alone):
        print(f'Runs alone, so left out: {label}', file=sys.stderr)
    return labels


def comparison_workspace(base):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    return workspace


def base_tests(base, packages, related, extra_tests, protected, listed):
    labels = query_labels(packages, 'required', cwd=comparison_workspace(base), related=related,
                          extra_tests=extra_tests)
    return labels.difference(set(KNOWN_FAILURES) - NAMED_LABELS - listed) | (labels & protected)


def refuse_missing_extra_tests(missing):
    if missing:
        sys.exit(f'Required test is not a small nonmanual test rule: {" ".join(sorted(missing))}\n'
                 'Keep a small nonmanual test at each label, or first merge a selector that names the new test '
                 'while keeping the old one. Remove the old test in a second merge.')


def query_rows(query, *, cwd=None, attrs='', rule_inputs=False, flags=()):
    """Bazel's rows for a query, each as its text and its object: from the comparison base's Bazel when cwd is the
    base's checkout, else from the tested checkout's Bazel with Build and test's startup options (head_startup)."""
    bazel = (os.environ.get('LEGION_TARGET_BAZEL') if cwd else None) or os.environ.get('BAZEL') or 'bazel'
    rows = subprocess.check_output([
        bazel, *([] if cwd else head_startup()), 'query', '--package_path=%workspace%', '--nokeep_going',
        '--order_output=no', '--output=streamed_jsonproto', f'--proto:output_rule_attrs={attrs}',
        *([] if rule_inputs else ['--noproto:rule_inputs_and_outputs']), *flags, query,
    ], cwd=cwd, text=True)
    return [(row, json.loads(row)) for row in rows.splitlines()]


BUILD_FILES = ('BUILD', 'BUILD.bazel')
FILE_MODES = ('100644', '100755', '120000')
# Bazel's graph of the tested checkout for dependent_packages: each rule with its inputs, and the BUILD file of each
# package, so that a package without a rule still shows that Bazel read it.
DEPENDENTS_QUERY = r'//... union filter(":BUILD(\.bazel)?$", //...:*)'
RULE_LABEL = re.compile(r'//((?:[^/\s:]+/)*[^/\s:]+|):([^\s:]+)')


def path_parents(path):
    return [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]


def nearest_package(path, packages):
    """The package of packages that holds path, the nearest directory above it with a BUILD file, or None."""
    return next((parent for parent in path_parents(path) if parent in packages), None)


def file_label(package, path):
    return f'//{package}:{path.removeprefix(package + "/") if package else path}'


def glob_matches(pattern, path):
    """Whether a directory matches a pattern of ignore_directories, which Bazel reads as glob() does: ** stands for any
    number of directories, and * and ? for part of one name."""
    def match(parts, names):
        if not parts:
            return not names
        if parts[0] == '**':
            return any(match(parts[1:], names[skip:]) for skip in range(len(names) + 1))
        return bool(names) and fnmatch.fnmatchcase(names[0], parts[0]) and match(parts[1:], names[1:])
    return match(pattern.split('/'), path.split('/'))


def bazel_ignores(head, paths):
    """Whether //... leaves out a directory of the tested tree: it or a directory above it matches a pattern of
    ignore_directories in REPO.bazel, or is one that a .bazelignore at the root names."""
    patterns, names = [], set()
    for file in ('REPO.bazel', '.bazelignore'):
        if file in paths and paths[file] not in ('100644', '100755'):
            sys.exit(f'Expected a regular {file}, which says which packages //... leaves out')
    if 'REPO.bazel' in paths:
        try:
            calls = [call for call in ast.walk(ast.parse(git('show', f'{head}:REPO.bazel'))) if
                     isinstance(call, ast.Call) and getattr(call.func, 'id', None) == 'ignore_directories']
            found = [ast.literal_eval(call.args[0]) if len(call.args) == 1 and not call.keywords else None
                     for call in calls]
        except (SyntaxError, ValueError, TypeError):
            found = [None]
        if not all(isinstance(value, list) and all(isinstance(item, str) for item in value) for value in found):
            sys.exit('ignore_directories in REPO.bazel must take one list of strings, so that the selector knows which '
                     'packages //... leaves out')
        patterns = [pattern for value in found for pattern in value]
    if '.bazelignore' in paths:
        lines = (line.strip() for line in git('show', f'{head}:.bazelignore').splitlines())
        names = {line.removeprefix('./').strip('/') for line in lines if line and not line.startswith('#')}

    def ignored(directory):
        above = [name for name in (directory, *path_parents(directory)) if name]
        return any(name in names or any(glob_matches(pattern, name) for pattern in patterns) for name in above)
    return ignored


def graph_rules(rows, query):
    """The package and the inputs of each rule among Bazel's rows for query, and the packages whose BUILD file the rows
    hold. A rule that is not a //package:target label, or inputs that are not a list of labels, fail the selection."""
    rules, built = {}, set()
    for row, entry in rows:
        if entry['type'] == 'RULE':
            name, inputs = entry['rule'].get('name'), entry['rule'].get('ruleInput', [])
            label = RULE_LABEL.fullmatch(name) if isinstance(name, str) else None
            if not label:
                sys.exit(f'Bazel gave a rule that is not a //package:target label for {query}: {row!r}')
            if not isinstance(inputs, list) or not all(isinstance(item, str) for item in inputs):
                sys.exit(f'Bazel gave rule inputs that are not a list of labels for {query}: {row!r}')
            rules[name] = (label[1], frozenset(inputs))
        elif entry['type'] == 'SOURCE_FILE':
            name = entry['sourceFile']['name']
            package, _, target = name.removeprefix('//').partition(':')
            if name.startswith('//') and target in BUILD_FILES:
                built.add(package)
    return rules, built


def dependent_packages(packages, touched, base, head):
    """The packages other than packages that depend on the change by one step of Bazel's rule inputs, for Full CI's
    larger selection. touched holds each changed path with its status and its packages, the base's then the head's.

    A rule changes when its package is seeded, it reads a changed file label, or it still reads a label in a removed
    package. A changed BUILD file seeds its package where it still exists and the BUILD file's label. A deleted file
    seeds its old label and seeds its package where the same package owns its path in both trees. Other changed files
    seed their labels at the head.

    A new package is seeded. Where a package appears or goes, a file that moves to a different owner seeds its label
    there if it survives. If its old package also survives, Bazel's query of that package at the comparison base
    finds the rules that used to read that file and marks those rules as changed.

    A package depends on the change when one of its rules has changed or reads a changed rule. The walk follows rule
    inputs alone: a load() of a .bzl file adds no package, and a rule that names only an output of a changed rule is not
    found. The selection fails where the graph has no rule, no rule inputs, or no BUILD file of a package of the tested
    tree that //... covers."""
    before, old_paths = tree_files(base)
    after, paths = tree_files(head)
    seeded, files, lost = set(), set(), set()
    for status, path, path_owners in touched:
        directory, _, name = path.rpartition('/')
        if name in BUILD_FILES and directory in after:
            seeded.add(directory)
            files.add(file_label(directory, path))
        elif status == 'D':
            files.add(file_label(path_owners[0], path))
            if path_owners[0] == path_owners[-1]:
                seeded.add(path_owners[0])
        else:
            files.add(file_label(path_owners[-1], path))
    removed = before.keys() - after.keys()
    moved = after.keys() ^ before.keys()
    for path in paths.keys() & old_paths.keys() if moved else ():
        if paths[path] in FILE_MODES and old_paths[path] in FILE_MODES and moved.intersection(path_parents(path)):
            old, new = nearest_package(path, before), nearest_package(path, after)
            if old != new and new is not None:
                files.add(file_label(new, path))
            if old != new and old in after:
                lost.add(file_label(old, path))
    if not (seeded or files or lost or removed):
        return set()
    rules, built = graph_rules(query_rows(DEPENDENTS_QUERY, rule_inputs=True), DEPENDENTS_QUERY)
    if not rules:
        sys.exit(f'Bazel gave no rule for {DEPENDENTS_QUERY}, so no package could depend on the change')
    if not any(inputs for _, inputs in rules.values()):
        sys.exit(f'Bazel gave no rule inputs for {DEPENDENTS_QUERY}, so no package could depend on the change')
    ignored = bazel_ignores(head, paths)
    if missing := sorted(package for package, mode in after.items()
                         if mode in ('100644', '100755') and package not in built and not ignored(package)):
        sys.exit(f'Bazel did not enumerate packages of the tested tree for {DEPENDENTS_QUERY}: {missing}')
    readers = set()
    if lost:
        query = f'set({" ".join(sorted({f"//{label_package(label)}:*" for label in lost}))})'
        old_rules, _ = graph_rules(query_rows(query, cwd=comparison_workspace(base), rule_inputs=True), query)
        readers = {name for name, (_, inputs) in old_rules.items() if inputs & lost}
    changed = {name for name, (package, inputs) in rules.items()
               if (package in seeded or name in readers or inputs & files or
                   (removed and any(label.startswith('//') and label_package(label) in removed for label in inputs)))}
    return {package for name, (package, inputs) in rules.items() if name in changed or inputs & changed} - packages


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


def tree_entries(commit):
    """The mode and object of each path of commit's tree."""
    entries = {}
    for row in git('ls-tree', '-rz', '--full-tree', commit).split('\0')[:-1]:
        metadata, _, path = row.partition('\t')
        mode, _, oid = metadata.split()
        entries[path] = (mode, oid)
    return entries


def graph_inputs(commit):
    """The mode and object of each path of commit's tree, the key of commit's inputs of the graph, and the files that
    Bazel reads outside the packages of the graph: the module and Bazel files and each file that the module files, a
    module extension or a repository rule name, also by a label relative to the .bzl file's package. Bazel records no
    read of a file that a repository rule only runs or takes as an attribute."""
    entries = tree_entries(commit)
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


def repository_name(label):
    """The name that MODULE.bazel gives the repository of a label or a canonical repository name."""
    return label.partition('//')[0].rpartition('+')[2].lstrip('@')


def repository_reads(workspace, entries):
    """Each file of this repository that a repository rule read while Bazel read the graph; of them the Go files that
    only VET_TAGS_REPOSITORY read, and the files that a rule read which listed no directory of this repository; and the
    repositories whose rule listed one. Bazel records these reads in the marker file of each repository that it
    fetched."""
    bazel = os.environ.get('LEGION_TARGET_BAZEL') or os.environ.get('BAZEL') or 'bazel'
    external = Path(subprocess.check_output([bazel, 'info', 'output_base'], cwd=workspace, text=True).strip(),
                    'external')
    reads, whole, fixed, listing = set(), set(), set(), set()
    for marker in external.glob('*.marker'):
        name = repository_name(marker.name.removesuffix('.marker'))
        lines = marker.read_text(encoding='utf-8', errors='surrogateescape').splitlines()
        files = {line.removeprefix('FILE:@@//').rpartition(' ')[0] for line in lines if line.startswith('FILE:@@//')}
        files &= entries.keys()
        reads |= files
        whole.update(path for path in files if not (name == VET_TAGS_REPOSITORY and path.endswith('.go')))
        if any(line.startswith(('DIRENTS:@@//', 'DIRTREE:@@//')) for line in lines):
            listing.add(name)
        else:
            fixed |= files
    return reads, reads - whole, fixed, listing


def loading_packages(repositories, entries):
    """The packages whose BUILD file loads a file of one of these repositories, directly or through other .bzl files.
    A load statement takes only a literal label of a .bzl or .scl file, so each such string of a file counts as a load
    of it, in either form of quotes."""
    builds = {path.rpartition('/')[0]: path for path in entries if path.rpartition('/')[2] in ('BUILD', 'BUILD.bazel')}
    files = [*builds.values(), *(path for path in entries if path.endswith(('.bzl', '.scl')))]
    texts = blob_texts([entries[path][1] for path in files])
    loaders, found = {}, set()
    for path in files:
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        own = next((parent for parent in parents if parent in builds), '')
        for label in re.findall(r'''["']([^"'\s]+\.(?:bzl|scl))["']''', texts[entries[path][1]]):
            if repository_name(label) in repositories:
                found.add(path)
            package, _, name = label.rpartition(':')
            loaders.setdefault(f'{package[2:] if package else own}/{name}'.lstrip('/'), set()).add(path)
    queue = list(found)
    while queue:
        for path in loaders.get(queue.pop(), set()) - found:
            found.add(path)
            queue.append(path)
    return {package for package, path in builds.items() if path in found}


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


def kept_graph(cache):
    """The graph that write_graph wrote to this file. None where the file is missing, or does not hold all of it: a
    graph without one of its edges would leave out a test."""
    if not cache or not os.path.isfile(cache):
        return None
    digest, _, text = Path(cache).read_bytes().partition(b'\n')
    if hashlib.sha256(text).hexdigest().encode() != digest:
        print(f'The graph in {cache} is damaged, or another ci-required.py wrote it', file=sys.stderr)
        return None
    return json.loads(text)


def write_graph(cache, graph):
    text = json.dumps(graph).encode()
    Path(cache).write_bytes(hashlib.sha256(text).hexdigest().encode() + b'\n' + text)


def saved_dispatch_graph(graph, entries, key):
    """The kept graph, and the files that repository rules read for it, when its inputs are those of the commit whose
    tree entries and key these are."""
    cache = os.environ.get('LEGION_DISPATCH_GRAPH')
    if not graph:
        return None
    if graph['key'] != key:
        print(f'The graph in {cache} has other inputs than the commit', file=sys.stderr)
        return None
    reads, constraints = unpack_reads(graph['reads'], entries)
    if (objects := read_digest(reads, set(), entries)) != graph['reads']['objects']:
        if read_digest(reads, constraints, entries) != graph['reads']['digest']:
            print(f'The graph in {cache} was read where a file that a repository rule read had other content',
                  file=sys.stderr)
            return None
        graph['reads']['objects'] = objects
        write_graph(cache, graph)
    return graph, reads


def own_readers(readers):
    """For each target of this repository, the targets of this repository that read it, directly or through targets of
    other repositories; and for each target of another repository that a target of this repository reads, the targets
    of this repository that it reads, directly or through targets of other repositories."""
    own = {}
    outer = {label: set() for label, names in readers.items()
             if not label.startswith('//') and any(name.startswith('//') for name in names)}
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
            for name in seen & outer.keys():
                outer[name].add(label)
    return own, outer


def graph_targets(query, workspace):
    """Of the targets that a query of the comparison base names: what each reads, the class and the size of each rule,
    and the source files."""
    inputs, rules, files = {}, {}, set()
    for _, entry in query_rows(query, cwd=workspace, attrs='size', rule_inputs=True):
        if entry['type'] == 'RULE':
            rule = entry['rule']
            inputs[rule['name']] = rule.get('ruleInput', [])
            size = next((attr.get('stringValue') for attr in rule.get('attribute', []) if attr['name'] == 'size'), None)
            rules[rule['name']] = (rule['ruleClass'], size)
        elif entry['type'] == 'GENERATED_FILE':
            inputs[entry['generatedFile']['name']] = [entry['generatedFile']['generatingRule']]
        elif entry['type'] == 'SOURCE_FILE':
            inputs[entry['sourceFile']['name']] = []
            files.add(entry['sourceFile']['name'])
    return inputs, rules, files


def graph_test(label, rule_class):
    return rule_class.endswith('_test') and (label.startswith(f'//{DISPATCH_WEB}:')
                                             or bool(label_places(label) & GRAPH_TESTS)
                                             or bool(label_places(public_test(label)) & DISTANT_TESTS))


def label_package(label):
    return label[2:].partition(':')[0]


def updated_graph(graph, base, entries, declared):
    """The base's graph, made from the kept graph of another commit of main, and the files that repository rules read
    for it. A target, or what it reads, can differ only in a package whose BUILD file or list of files differs, or
    whose BUILD file loads what a repository rule makes of the tree's directories (graph['listed']). So Bazel reads
    these packages of the graph, and each package that they bring into it, and no other. None where Bazel's answer
    lacks one of these packages or a target that a rule reads there, and where a file differs that can change any
    package: the selector, a symbolic link, a submodule, a .bzl file that the graph loads, or a file that Bazel reads
    outside the packages (graph['fixed']), except for the rules whose packages it reads again."""
    old = tree_entries(graph['base'])
    changed = {path for path in entries.keys() | old.keys() if entries.get(path) != old.get(path)}
    loaded = {label[2:].replace(':', '/').lstrip('/') for label in graph['loads']}
    links = {path for tree in (old, entries) for path in changed & tree.keys() if tree[path][0] in ('120000', '160000')}
    if SELECTOR in changed or graph['listed'] is None or links or changed & (loaded | declared | set(graph['fixed'])):
        return None
    workspace = comparison_workspace(base)
    started = time.monotonic()
    builds = ('BUILD', 'BUILD.bazel')
    trees = [{path.rpartition('/')[0] for path in tree if path.rpartition('/')[2] in builds} for tree in (old, entries)]
    stale = set(graph['listed'])
    for path in changed:
        if old.get(path, ('',))[0] != entries.get(path, ('',))[0] or path.rpartition('/')[2] in builds:
            parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
            stale.update(next((parent for parent in parents if parent in tree), '') for tree in trees)
    kept = {label for label in graph['targets'] if label_package(label) not in stale}
    tests = kept.intersection(graph['tests'])
    inputs, loads, read = {}, set(graph['loads']), set()
    for label, names in graph['readers'].items():
        for name in kept.intersection(names):
            inputs.setdefault(name, set()).add(label)
    unread = {label_package(label) for label in graph['tests']} & stale
    while True:
        if unread:
            pool = ' '.join(f'//{package}:*' for package in sorted(unread))
            added, rules, files = graph_targets(f'let pool = set({pool}) in $pool + buildfiles($pool)', workspace)
            if unread - {label_package(label) for label in files if label.rpartition(':')[2] in builds}:
                return None
            inputs.update((label, names) for label, names in added.items() if label_package(label) in unread)
            tests.update(label for label, (kind, size) in rules.items()
                         if graph_test(label, kind) and (size == 'small' or label_places(label) & GRAPH_TESTS))
            loads.update(label for label in files if label.startswith('//') and label.endswith(('.bzl', '.scl')))
            read |= unread
        found, queue, unread, readers = set(tests), list(tests), set(), {}
        while queue:
            reader = queue.pop()
            for name in inputs.get(reader, ()):
                if not name.startswith('//') and name not in graph['outer']:
                    return None
                for label in [name] if name.startswith('//') else graph['outer'][name]:
                    readers.setdefault(label, set()).add(reader)
                    if label not in found:
                        found.add(label)
                        queue.append(label)
                        if label not in kept and label not in inputs:
                            if label_package(label) in read:
                                return None
                            unread.add(label_package(label))
        if not unread:
            break
    reads, _ = unpack_reads(graph['reads'], old)
    outside = set(graph['outside'])
    if read:
        # These packages can load from a repository that the other commit's graph does not hold.
        new_reads, constraints, _, _ = repository_reads(workspace, entries)
        reads |= new_reads
        outside |= new_reads - constraints
    print(f'Read the Bazel graph of {base} from that of {graph["base"]} and {len(read)} packages in '
          f'{time.monotonic() - started:.0f} s', file=sys.stderr)
    # A repository rule can read a file that is new since the other commit, which that commit's reads do not show.
    outside = (entries.keys() & outside) | declared | (entries.keys() - old.keys())
    return {**graph, 'base': base, 'outside': sorted(outside), 'tests': sorted(tests),
            'targets': sorted(found | kept | loads), 'loads': sorted(loads),
            'readers': {label: sorted(names) for label, names in sorted(readers.items())}}, reads & entries.keys()


def dispatch_graph_query(entries):
    """Bazel's query of the graph of a commit whose tree has these entries. Bazel fails a query that names a target or a
    package that the tree lacks, so it names neither: it takes the tests of GRAPH_TESTS and DISTANT_TESTS by name from
    those of their packages that the tree holds. The graph then leaves out such a test. Without one of GRAPH_TESTS, each
    selection takes every test of the graph (broken_dispatch_rows)."""
    def named(labels, shards=''):
        packages = sorted({path for label in labels for path in places(label_package(label))
                           if any(f'{path}/{name}'.lstrip('/') in entries for name in ('BUILD', 'BUILD.bazel'))})
        names = '|'.join(re.escape(name) for label in sorted(labels) for name in sorted(label_places(label)))
        pool = ' '.join(f'//{package}:*' for package in packages)
        return f'filter("^({names}){shards}$", set({pool}))' if packages else ''
    distant, graphed = named(DISTANT_TESTS, '(_shard_[1-9][0-9]*)?'), named(GRAPH_TESTS)
    small = f'//{DISPATCH_WEB}:*' + (f' + {distant}' if distant else '')
    graphed = f' + kind(".*_test rule$", {graphed})' if graphed else ''
    return (f'let tests = attr(size, "^small$", kind(".*_test rule$", {small})){graphed} in '
            'let inputs = deps($tests) in $inputs + buildfiles($inputs)')


def dispatch_graph(base, update=False):
    """Bazel's graph of the base's small tests of packages/dispatch, GRAPH_TESTS and DISTANT_TESTS: for each target of
    this repository in their inputs, the targets that read it, and the .bzl files that their packages load; and the
    files that repository rules read for it. LEGION_DISPATCH_GRAPH names a file that keeps the graph for the next
    selection on a base with the same inputs (graph_inputs). With update, a kept graph of another commit also serves,
    after Bazel has read the packages in which the two commits can differ (updated_graph)."""
    cache = os.environ.get('LEGION_DISPATCH_GRAPH')
    entries, key, declared = graph_inputs(base)
    kept = kept_graph(cache)
    if saved := saved_dispatch_graph(kept, entries, key):
        print(f'Read the Bazel graph of {saved[0]["base"]} from {cache}: {base} has the same inputs of the graph',
              file=sys.stderr)
        return saved
    if update and kept:
        try:
            if updated := updated_graph(kept, base, entries, declared):
                return updated
        except subprocess.CalledProcessError as error:
            print(f'Could not make the Bazel graph of {base} from that of {kept["base"]}: {error}', file=sys.stderr)
    started = time.monotonic()
    workspace = comparison_workspace(base)
    inputs, rules, files = graph_targets(dispatch_graph_query(entries), workspace)
    readers = {}
    for label, names in inputs.items():
        for name in names:
            readers.setdefault(name, set()).add(label)
    tests = {label for label, (kind, _) in rules.items() if graph_test(label, kind)}
    targets = {label for label in inputs if label.startswith('//')}
    loads = {label for label in files if label.endswith(('.bzl', '.scl'))}
    if not tests:
        sys.exit(f'Bazel named no small test of //{DISPATCH_WEB} in the comparison base')
    if not loads & targets:
        sys.exit('Bazel named no .bzl file that the packages of the graph load in the comparison base')
    reads, constraints, fixed, listing = repository_reads(workspace, entries)
    if not reads:
        sys.exit('Bazel recorded no file that a repository rule read, so the graph cannot name these files')
    # A target that reads one of such a repository can read others when the directories differ: then no update serves.
    listed = (None if any(repository_name(label) in listing for label in readers)
              else sorted(loading_packages(listing, entries) & {label_package(label) for label in targets}))
    readers, outer = own_readers(readers)
    graph = {'key': key, 'base': base, 'reads': pack_reads(reads, constraints, entries),
             'outside': sorted((reads - constraints) | declared),
             'tests': sorted(tests), 'targets': sorted(targets), 'loads': sorted(loads & targets),
             'readers': {name: sorted(labels) for name, labels in sorted(readers.items())
                         if name in targets and labels},
             # What updated_graph needs: the targets of this repository that each target of another repository reads,
             # where this repository reads it, the packages that load what a rule makes of the tree's directories, and
             # the files that the other rules read.
             'outer': {name: sorted(labels) for name, labels in sorted(outer.items())},
             'listed': listed, 'fixed': sorted(fixed)}
    print(f'Read the Bazel graph of {len(tests)} tests and {len(targets)} targets in '
          f'{time.monotonic() - started:.0f} s', file=sys.stderr)
    if cache:
        os.makedirs(os.path.dirname(os.path.abspath(cache)), exist_ok=True)
        write_graph(cache, graph)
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
        inputs = {label for label in graph['targets'] if within(table_name(label_package(label)), tree)}
        if missing := sorted({f'//{DISPATCH_WEB}:{name}' for name in names} - graph_readers(graph, inputs)):
            broken.append(f'Bazel\'s graph shows no input in //{tree} for {missing}, which DISPATCH_TEST_INPUTS says '
                          'read it')
    for name, tests in GRAPH_FILE_READERS.items():
        if missing := sorted(tests - graph_readers(graph, {name})):
            broken.append(f'Bazel\'s graph shows no path from {name} to {missing}, which GRAPH_FILE_READERS says '
                          'read it')
    if missing := sorted(GRAPH_TESTS - {name for test in graph['tests'] for name in label_places(test)}):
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
    return saved_dispatch_graph(kept_graph(os.environ.get('LEGION_DISPATCH_GRAPH')), entries, key) is not None


def check_dispatch_graph(base):
    """Fail where the kept graph does not hold a row. The workflow runs this after it saves the graph, so that each
    selection on base still reads the graph and selects each of its tests."""
    graph, reads = keep_dispatch_graph(base)
    if broken := broken_dispatch_rows(graph, reads):
        sys.exit(broken)
    if missing := sorted(DISTANT_TESTS - {name for test in graph['tests'] for name in label_places(public_test(test))}):
        sys.exit(f'Bazel\'s graph holds no small test {missing}, which DISTANT_TESTS names, so no change selects it: '
                 'correct the row, or remove it.')


def check_demotions(missing, base_tests, packages, protected, listed):
    """Refuse the change where a required test of the base, a key of missing, is still a rule of the head by the name
    that missing gives it, or where the selector or listed, the labels of the tested commit's list of type checks,
    names it."""
    refuse_missing_extra_tests(missing.keys() & protected)
    present = query_labels({label_package(name) for name in missing.values()} & packages, 'rules')
    named = {head_name(label, base_tests, base_tests) for label in NAMED_LABELS}
    listed = {head_name(label, base_tests, base_tests) for label in listed}
    refused = False
    for label, name in sorted(missing.items()):
        if name not in present and label not in named | listed:
            message = 'Removed or renamed required test'
        elif label in DEMOTION_EXCEPTIONS:
            message = 'Approved change to required test'
        else:
            refused = True
            message = ('Required test is no longer small and nonmanual' if name in present else
                       'Removed or renamed a required test that the selector names' if label in named else
                       f'Removed or renamed a required test that {TYPECHECK_READERS_FILE} names')
        print(f'{message}: {label}' + (f', now {name}' if name != label else ''), file=sys.stderr)
    if refused:
        sys.exit('For an intentional change, first get an exception for the exact label in DEMOTION_EXCEPTIONS '
                 'approved and merged separately on main, or for a label that RELATED_TESTS or DISTANT_TESTS names, '
                 f'merge a selector that no longer names it; for a label of {TYPECHECK_READERS_FILE}, remove its '
                 'bun_script_test and run bun scripts/typecheck-readers.ts --write. Or keep a small nonmanual test at '
                 'that label and add larger coverage at another label.')


def check_listed(listed, packages):
    """Refuse the change where the tested commit's list of type checks names a label that is no nonmanual test rule of
    the merge, of any size."""
    listed = listed - DEMOTION_EXCEPTIONS
    runnable = query_labels({label[2:].partition(':')[0] for label in listed} & packages, 'nonmanual tests')
    gone = sorted(listed - runnable)
    for label in gone:
        print(f'{TYPECHECK_READERS_FILE} names a type check that is no nonmanual test rule: {label}', file=sys.stderr)
    if gone:
        sys.exit('A manual or removed type check runs in no selection. For an intentional change, first get an '
                 'exception for the exact label in DEMOTION_EXCEPTIONS approved and merged separately on main, or '
                 'remove its bun_script_test and run bun scripts/typecheck-readers.ts --write.')


def check_kept(omitted, packages):
    present = query_labels({label[2:].partition(':')[0] for label in omitted} & packages, 'test rules')
    gone = sorted(omitted - present)
    for label in gone:
        print(f'No test rule in the merge for a check that every pull request runs: {label}', file=sys.stderr)
    if gone:
        sys.exit('KNOWN_FAILURES omits that check from each run, so no run would show that it is gone or no longer '
                 'a test. For an intentional change, first merge a selector that no longer adds it to every pull '
                 'request.')


def among(labels, tree):
    """Each of labels that tree holds, by the label at which tree holds it, with the label that was asked. Without a
    tree, each of labels by itself."""
    if tree is None:
        return {label: label for label in labels}
    return {label_at(label, tree): label for label in labels if place(label_package(label), tree) in tree}


def required_tests_among(labels, tree=None, cwd=None):
    """Which of labels are small or medium nonmanual tests of the tested checkout, or of the checkout in cwd, wherever
    tree holds them."""
    held = among(labels, tree)
    found = (query_labels(set(), 'required', cwd=cwd, related=set(held)) |
             query_labels(set(), 'required medium', cwd=cwd, related=set(held)))
    return {held.get(label, label) for label in found}


def test_rules_among(labels, tree=None, cwd=None):
    """Which of labels are test rules of any size and tags, of the tested checkout or of the checkout in cwd, wherever
    tree holds them."""
    held = among(labels, tree)
    return {held[label] for label in query_labels(set(), 'test rules', cwd=cwd, related=set(held)) if label in held}


def check_graph_tests(unselected, tree, added, base, old_tree=None):
    """Refuse the change where a test of GRAPH_TESTS that it adds, or that it could change, is no small or medium
    nonmanual test of the head. The graph takes each by name, of any size and tags, so without it each selection on the
    next base would take every test of the graph, and the required job would not run an ineligible one. Of the base's
    own tests, it refuses what the change does: removing a test rule that the base holds, or making one that the base
    runs ineligible. Each tree holds such a test at one of its places."""
    ineligible = unselected - required_tests_among(unselected, tree)
    refused = ineligible & added
    if before := ineligible - added:
        workspace, kept = comparison_workspace(base), test_rules_among(before, tree)
        refused |= ((test_rules_among(before, old_tree, cwd=workspace) - kept) |
                    (required_tests_among(before, old_tree, cwd=workspace) & kept))
    if refused:
        sys.exit(f'GRAPH_TESTS names {", ".join(sorted(refused))}, which is no small or medium nonmanual test of the '
                 'head. Keep each such a test, or first merge a selector that no longer names it.')


def workspace_changed(base, head):
    return bool(git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--',
                    'go.work', 'go.work.sum', ':(glob)**/go.mod', ':(glob)**/go.sum',
                    ':(glob)**/*Dockerfile'))


def macros_changed(base, head):
    return bool(git('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--',
                    ':(glob)**/*.bzl', ':(glob)**/*.scl'))


def outside_imports(source):
    """The import paths of a Go file that are not the standard library's: the first element of each holds a dot."""
    declarations = re.findall(r'^import\b(\s*\(.*?^\)|.*?$)', source, re.MULTILINE | re.DOTALL)
    return set(re.findall(r'"([^"/\s]*\.[^"\s]*)"', '\n'.join(declarations)))


def go_imports_changed(base, head):
    """Whether a Go file is added or removed, or imports other packages from outside the standard library. go mod tidy
    reads those imports, so such a change can leave a go.mod or go.sum untidy without changing a module file."""
    fields = iter(git('diff', '--raw', '--no-abbrev', '--no-renames', '--ignore-submodules=none', '-z', base, head,
                      '--', ':(glob)**/*.go').split('\0')[:-1])
    edits = []
    for change, _ in zip(fields, fields, strict=True):
        _, _, old, new, status = change.split()
        if status != 'M':
            return True
        edits.append((old, new))
    sources = blob_texts({oid for edit in edits for oid in edit})
    return any(outside_imports(sources[old]) != outside_imports(sources[new]) for old, new in edits)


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


def mutants_changed(base, head, paths):
    """Whether a changed path is a mutant patch of airlock-mutants.sh, a file that one names, or the last of a directory
    that the header of one names. Where no patch changed, the base has the patches of the head. A patch whose files
    cannot be read counts as one that names a changed file."""
    diff = ('diff', '--name-only', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    if git(*diff, *MUTANTS):
        return True
    changed = set(git(*diff, ENVOY, DISPATCH_MODULE).split('\0')[:-1])
    if not changed:
        return False
    files = {file for _, file in patched_files(head, MUTANTS)}
    if None in files:
        return True
    lines = grep_patches(head, '^# package: ', MUTANTS, '-h')
    directories = [os.path.normpath(f'{ENVOY}/{name}') for name in re.findall(r'(?m)^# package: (\.\S+)/', lines)]
    removed = {parent.as_posix() for path in changed for parent in PurePosixPath(path).parents} - paths.keys()
    return not (changed.isdisjoint(files) and removed.isdisjoint(directories))


def patched_files(head, patches):
    """Each patch with each file that its header lines name, or with None where it has no such line or the line cannot be
    read. Where a patch changes only the mode or the name of a file, its `diff --git` line alone names the file."""
    unnamed = grep_patches(head, PATCH_HEADER, patches, '-zL').split('\0')[:-1]
    named = [(patch.removeprefix(head + ':'), None) for patch in unnamed]
    for row in grep_patches(head, PATCH_HEADER, patches, '-z').split('\n')[:-1]:
        patch, line = row.removeprefix(head + ':').split('\0', 1)
        if line.startswith('diff --git '):
            files = re.fullmatch(r'diff --git [^/\s"]*/([^\s"]+) [^/\s"]*/([^\s"]+)', line)
            named += [(patch, file) for file in (files.groups() if files else (None,))]
        else:
            named.append((patch, line.partition('/')[2].partition('\t')[0]))
    return named


def grep_patches(head, pattern, patches, options):
    """What git grep prints for the pattern in the patches."""
    grep = subprocess.run(['git', 'grep', options, '-aE', pattern, head, '--', *patches], stdout=subprocess.PIPE)
    if grep.returncode not in (0, 1):
        sys.exit(f'git grep of the patches {" ".join(patches)} failed (exit {grep.returncode})')
    return grep.stdout.decode('utf-8', 'surrogateescape')


def fault_controls(base, head):
    """The control of each patch under a package's faults directory that names a changed file. The package's
    control_run_inventory_test holds each patch to a control, and the control has the name of its patch."""
    controls = {}
    changed_paths = {path for _, path in changed_file_statuses(base, head)}
    named = patched_files(head, FAULTS) if changed_paths else []
    if unread := sorted({patch for patch, file in named if file is None}):
        sys.exit(f'Cannot read which files these patches change: {", ".join(unread)}')
    for patch, file in named:
        if file in changed_paths:
            path = PurePosixPath(patch)
            controls.setdefault(path.parents[1].as_posix(), set()).add('control_' + path.stem.replace('-', '_'))
    return {f'//{package}:{name}' for package, names in controls.items()
            if 'control_run_inventory_test(' in git('show', f'{head}:{package}/BUILD.bazel') for name in names}


def select(base, head, mode='required'):
    status_pipe = vet_status_pipe() if mode != 'medium' else None
    (before, packages, modules, native, paths, old_tree, new_tree, entries, build_changed,
     notes_changed, path_patterns, dispatch_inputs, script_tests, touched) = changed_inputs(
         base, head, exclude_docs=mode == 'medium')
    related, previous, guarded, kept, whole, reached = set(), set(), set(), set(), set(), set()
    watched, added = set(), set()
    changed = {table_name(package) for package in before | packages}
    listed, lists, tested = typecheck_lists(base, head)
    readers = typecheck_readers(lists, before | packages, new_tree)
    order = ENVOY_CHECKS if mode == 'required' and changes_envoy_module(changed) else set()
    extra_tests, dependents = set(), set()
    if mode == 'larger':
        whole = api_subject_tests(changed, new_tree)
        dependents = dependent_packages(packages | whole, touched, base, head) - whole
    if mode == 'required':
        triggered = {GAZELLE_TEST: build_changed or gazelle_changed(base, head), NOTE_CHECK: notes_changed}
        extra_tests = {label_at(label, new_tree) for label, selected in triggered.items() if selected}
        protected = {label_at(label, old_tree) for label in triggered}
        census = census_wanted(changed, census_inputs(base))
        removed = REMOVED_ROUTE_READERS if routes_removed(base, head) else {}
        mutants = MUTANT_READERS if mutants_changed(base, head, paths) else {}
        compared = (related_targets(changed, old_tree, script_tests, census) | path_targets(path_patterns, old_tree) |
                    labels_in(removed, old_tree) | labels_in(mutants, old_tree))
        graphed = {label for label in GRAPH_TESTS if place(label_package(label), old_tree) in old_tree}
        gone = sorted(label for label in compared | graphed
                      if place(label_package(label), new_tree) not in new_tree
                      and label not in DEMOTION_EXCEPTIONS)
        if gone:
            sys.exit(f'The change removes the package of {", ".join(gone)}')
        if census and place(CENSUS, new_tree) not in new_tree:
            sys.exit(f'No BUILD file for test package {CENSUS!r}')
        related = (related_targets(changed, new_tree, script_tests, census) | path_targets(path_patterns, new_tree) |
                   labels_in(removed, new_tree) | labels_in(mutants, new_tree))
        related |= fault_controls(base, head)
        if reads_dispatch_graph(changed, old_tree, dispatch_inputs):
            graph, reads = dispatch_graph(base, update=True)
            if broken := broken_dispatch_rows(graph, reads):
                print(f'::error::{broken} So this selects every small test of //{DISPATCH_WEB} and '
                      f'{" ".join(sorted(GRAPH_TESTS | DISTANT_TESTS))}.', file=sys.stderr)
                whole, reached = {DISPATCH_WEB}, {label_at(label, old_tree) for label in GRAPH_TESTS}
                reached |= among(DISTANT_TESTS, old_tree).keys()
            else:
                reached = dispatch_readers(graph, dispatch_inputs)
                print(f'Tests of the Bazel graph that read a changed file: {len(reached)}', file=sys.stderr)
            compared |= reached
        elif DISPATCH_WEB in old_tree and dispatch_inputs:
            # The change selects each package of the graph's tests, so the graph adds no small test, and each test of
            # GRAPH_TESTS of a larger size still runs.
            reached = set(GRAPH_TESTS)
        # A test that the head deleted with its package runs nowhere, and each other where the head holds it.
        reached = {label_at(label, new_tree) for label in reached
                   if place(label_package(label), new_tree) in new_tree}
        macros = macros_changed(base, head)
        # Without a test of GRAPH_TESTS, each selection takes every test of the graph. So a change that could remove or
        # rename one of the base's, tag it manual or make it large, and each label that the change adds to
        # ROUTE_CENSUSES, must keep it or make it a test that the required job runs (check_graph_tests).
        watched = graphed if macros else {label for label in graphed if table_name(label_package(label)) in changed}
        added = added_graph_tests(base, head)
        watched |= added
        if macros:
            compared |= labels_in(RELATED_TESTS, old_tree) | typecheck_readers(lists, lists.keys(), old_tree)
            kept = labels_in(RELATED_TESTS, new_tree) | typecheck_readers(lists, lists.keys(), new_tree)
        ordered = {place(name, old_tree) for name in order} & old_tree.keys()
        previous = base_tests(base, before | whole | ordered, compared,
                              {label_at(label, old_tree) for label, selected in triggered.items() if selected},
                              protected, set().union(*listed.values()))
    workspace_tests = ()
    if mode != 'medium' and go_imports_changed(base, head):
        workspace_tests = (GO_MOD_TIDY if root_module(paths) else GO_WORK_SUM,)
    if mode != 'medium' and workspace_changed(base, head):
        workspace_tests = (GO_MOD_TIDY,) if root_module(paths) else WORKSPACE_GUARDS
    pool = packages | whole | {place(name, new_tree) for name in order} & new_tree.keys()
    chosen = related | reached | readers
    others = chosen | extra_tests.union(workspace_tests)
    guarded = {label for label in kept if not named_by(others, label) and label[2:].partition(':')[0] not in pool}
    labels = query_labels(pool, mode, related=chosen | guarded, extra_tests=extra_tests.union(workspace_tests),
                          dependents=dependents)
    # The small query above leaves out a medium test of GRAPH_TESTS, which the required job also runs (ci.yaml's
    # test_sizes): take each that the graph reached, and its shards, as that query takes a related test.
    if mode == 'required' and (larger := {label for label in reached if label_places(label) & GRAPH_TESTS} - labels):
        labels |= query_labels(set(), 'required medium', related=larger)
    if unselected := {label for label in watched if label_at(label, new_tree) not in labels}:
        check_graph_tests(unselected, new_tree, added, base, old_tree)
    for package in sorted(packages):
        print(f'Changed package: //{package}', file=sys.stderr)
    for package in sorted(dependents):
        print(f'Depends on the change: //{package}', file=sys.stderr)
    if mode == 'required':
        refuse_missing_extra_tests(extra_tests - labels)
        missing = (previous - labels) | {name for name in related - labels if not fnmatch.filter(labels, name)}
        moved = {label: label_at(label, new_tree) for label in missing}
        tests_before = query_labels({label_package(label) for label in missing} & old_tree.keys(), 'test rules',
                                    cwd=comparison_workspace(base))
        tests = query_labels({label_package(label) for label in moved.values()} & new_tree.keys(), 'test rules')
        names = {label: head_name(name, {label_at(test, new_tree) for test in tests_before}, tests)
                 for label, name in moved.items()}
        missing = {label for label in missing if names[label] not in labels}
        check_demotions({label: names[label] for label in missing & previous}, tests_before, new_tree.keys(),
                        protected, set().union(*tested.values()))
        if tested and (build_changed or tested != listed or macros_changed(base, head)):
            check_listed(set().union(*tested.values()), new_tree.keys())
        unlisted = (missing & related) - DEMOTION_EXCEPTIONS
        if unlisted:
            sys.exit(f'Bazel lists no small nonmanual test at {", ".join(sorted(unlisted))}')
        shards = {label for label in labels if public_test(label) in guarded and not named_by(others, label)}
        labels.difference_update(guarded, shards)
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
