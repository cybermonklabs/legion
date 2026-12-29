#!/usr/bin/env python3
"""From the tested checkout, run the base's ci-required.py BASE_SHA TESTED_SHA."""

import json
import os
import re
import subprocess
import sys
from pathlib import PurePosixPath

VETS = {
    'packages/daemon': ('go_vet_darwin', 'go_vet_e2e'),
    'packages/envoy': ('code_rules_vet', 'go_vet_darwin', 'go_vet_linux'),
    'packages/envoy/infra': ('go_vet_darwin', 'go_vet_live'),
}

KNOWN_FAILURES = {
    '//bazel/go:check_go_work_sum',
    '//packages/claude-envoy:bun_test',
    '//packages/claude-envoy:bun_test_codex_working_copy',
    '//packages/contracts:check_go',
    '//packages/daemon/cmd/legion:codex_child_shell_test',
    '//packages/daemon/internal/core/workflow:workflow_test',
    '//packages/daemon/internal/intake:intake_source_walk_test',
    '//packages/daemon/internal/runtime/sandbox:sandbox_retained_role_init_test',
    '//packages/daemon/internal/runtime/sandbox:sandbox_test',
    '//packages/daemon/internal/runtime/sandbox:sandbox_test_shard_2',
    '//packages/dispatch:e2e_cross_build_previous_store',
    '//packages/dispatch:e2e_full_shard_1077',
    '//packages/dispatch:stub_recordings_test',
    '//packages/envoy-client:bun_test_dispatch',
    '//packages/envoy/checks/subject-order:subject_order_test',
    '//packages/envoy/checks/subject-order:subject_order_testhooks_test',
    '//packages/envoy/cmd/dispatch:dispatch_merge_bot_runtime_test',
    '//packages/envoy/cmd/dispatch:dispatch_multiprocess_test',
    '//packages/envoy/cmd/dispatch:dispatch_test_shard_9',
    '//packages/envoy/internal/dispatch/api:api_alone_test',
    '//packages/envoy/internal/dispatch/delivery:delivery_alone_test',
    '//packages/envoy/internal/dispatch/delivery:delivery_test_shard_13',
    '//packages/envoy/internal/dispatch/deliveryrank/integration:integration_test',
    '//packages/envoy/internal/dispatch/prclose:prclose_test',
    '//packages/envoy/internal/dispatch/workflowstore:control_composed_workflows_live_manager',
    '//packages/pi-legion:bun_test_controller_p0_api_fields',
    '//packages/pi-legion:bun_test_controller_p0_texts',
    '//scripts:bun_test_e2e_guide_links',
    '//scripts:delivery_rank_admission_test',
    '//scripts:delivery_rank_cross_project_test',
    '//scripts:dispatch_broker_role_test',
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


def build_files(commit):
    definitions = {}
    for entry in git('ls-tree', '-rz', '--full-tree', commit).split('\0'):
        metadata, _, path = entry.partition('\t')
        directory, _, name = path.rpartition('/')
        if name in ('BUILD', 'BUILD.bazel'):
            definitions[directory] = metadata.split()[0]
    return definitions


def owners(base, head):
    if not all(re.fullmatch('[0-9a-f]{40}', revision) for revision in (base, head)):
        sys.exit('Expected two full commit hashes')
    if git('rev-parse', 'HEAD').strip() != head:
        sys.exit('The checkout does not match the tested commit')
    files = git('diff', '--name-status', '--no-renames', '--ignore-submodules=none', '-z', base, head, '--')
    before, after = build_files(base), build_files(head)
    packages, modules = set(), set()
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = PurePosixPath(path).name in ('BUILD', 'BUILD.bazel')
        for tree in ([after] if status == 'A' and not boundary else [before, after]):
            package = next((parent for parent in parents if parent in tree), None)
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
                sys.exit(f'Cannot query package {package!r} safely')
            if package in after:
                packages.add(package)
        if module := next((parent for parent in parents if parent in VETS), None):
            modules.add(module)
    return packages, modules


def tests(packages):
    if not packages:
        return set()
    patterns = ' '.join(f'//{package}:*' for package in sorted(packages))
    query = (
        f'let pool = set({patterns}) in '
        'kind(".*_test rule$", $pool) '
        r'union filter(":BUILD(\.bazel)?$", $pool)'
    )
    rows = subprocess.check_output([
        os.environ.get('BAZEL') or 'bazel', 'query', '--package_path=%workspace%', '--nokeep_going',
        '--order_output=no', '--output=streamed_jsonproto', '--proto:output_rule_attrs=tags',
        '--noproto:rule_inputs_and_outputs', query,
    ], text=True)
    loaded, labels = set(), set()
    for row in rows.splitlines():
        entry = json.loads(row)
        rule = entry.get('rule')
        label = (rule or entry['sourceFile'])['name']
        package, _, target = label.removeprefix('//').partition(':')
        if not label.startswith('//') or package not in packages or not re.fullmatch(r'[^\s:*]+', target):
            sys.exit(f'Unexpected Bazel result: {row!r}')
        if entry['type'] == 'SOURCE_FILE' and target in ('BUILD', 'BUILD.bazel'):
            loaded.add(package)
        elif entry['type'] == 'RULE' and rule['ruleClass'].endswith('_test'):
            tags = [attr for attr in rule.get('attribute', []) if attr['name'] == 'tags']
            if not any('manual' in attr.get('stringListValue', []) for attr in tags):
                labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    return labels


def select(base, head):
    packages, modules = owners(base, head)
    labels = tests(packages)
    for package in sorted(packages):
        print(f'Changed package: //{package}', file=sys.stderr)
    for label in sorted(labels & KNOWN_FAILURES):
        print(f'Omitted from required check (fails on main): {label}', file=sys.stderr)
    labels -= KNOWN_FAILURES
    for module in sorted(modules):
        print(f'Changed module: //{module}', file=sys.stderr)
        labels.update(f'//{module}:{vet}' for vet in VETS[module])
    print(f'Required: {len(labels)} targets', file=sys.stderr)
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    select(*sys.argv[1:])
