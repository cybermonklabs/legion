#!/usr/bin/env python3
"""From the tested checkout, set GITHUB_WORKSPACE to the base checkout and run its ci-required.py BASE_SHA TESTED_SHA [required|larger]."""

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

DEMOTION_EXCEPTIONS = set()

KNOWN_FAILURES = {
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
    '//packages/dispatch:stub_recordings_test',
    '//packages/envoy-client:bun_test_dispatch',
    '//packages/envoy/checks/subject-order:subject_order_test',
    '//packages/envoy/checks/subject-order:subject_order_testhooks_test',
    '//packages/envoy/internal/dispatch/delivery:delivery_alone_test',
    '//packages/envoy/internal/dispatch/delivery:delivery_test_shard_13',
    '//packages/envoy/internal/dispatch/deliveryrank/integration:integration_test',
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


# These runners start a test in a copy that holds only its declared files, unless its environment sets
# READONLY_RUNFILES. Without the copy, a test can follow a link of its runfiles to the checkout and
# read a file that it does not declare.
COPYING_RUNNERS = ('bazel/bun:runner.sh', 'bazel/sh:harness.sh', 'bazel/sh:python-unittest.sh')
READONLY_RUNFILES = 'LEGION_HARNESS_READONLY_RUNFILES'
# A test with one of these tags runs in the checkout, or its result does not follow from its declared
# files alone.
UNSEALED = r'[\[ ](external|local|no-cache|no-remote|no-remote-cache|no-remote-exec|no-sandbox|requires-network)[,\]]'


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
    packages, modules, whole, read = set(), set(), set(), {}
    fields = iter(files.split('\0')[:-1])
    for status, path in zip(fields, fields, strict=True):
        parents = [parent.as_posix() if parent.parts else '' for parent in PurePosixPath(path).parents]
        boundary = PurePosixPath(path).name in ('BUILD', 'BUILD.bazel')
        former, package = (next((parent for parent in parents if parent in tree), None) for tree in (before, after))
        if boundary or path.endswith(('.go', '.bzl')):
            whole.update((former, package))
        else:
            read[f'//{package}:{path[len(package) + 1 if package else 0:]}'] = package
        for tree in ([after] if status == 'A' and not boundary else [before, after]):
            package = next((parent for parent in parents if parent in tree), None)
            if package is None or tree[package] not in ('100644', '100755'):
                sys.exit(f'No regular BUILD file owns {path!r}')
            if not re.fullmatch(r'[a-zA-Z0-9_./+-]*', package) or '...' in package:
                sys.exit(f'Cannot query package {package!r} safely')
            packages.add(package)
        if module := next((parent for parent in parents if parent in VETS), None):
            modules.add(module)
    return packages & before.keys(), packages & after.keys(), modules, whole, read


def query_labels(packages, mode, *, cwd=None):
    if not packages:
        return set()
    patterns = ' '.join(f'//{package}:*' for package in sorted(packages))
    if mode == 'rules':
        rules = 'kind(".* rule$", $pool)'
    else:
        sizes = '^small$' if mode == 'required' else '^(medium|large|enormous)$'
        rules = f'attr(size, "{sizes}", kind(".*_test rule$", $pool))'
    query = f'let pool = set({patterns}) in {rules} ' + r'union filter(":BUILD(\.bazel)?$", $pool)'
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
        if not label.startswith('//') or package not in packages or not re.fullmatch(r'[^\s:*]+', target):
            sys.exit(f'Unexpected Bazel result: {row!r}')
        if entry['type'] == 'SOURCE_FILE' and target in ('BUILD', 'BUILD.bazel'):
            loaded.add(package)
        elif entry['type'] == 'RULE' and mode == 'rules':
            labels.add(label)
        elif entry['type'] == 'RULE' and rule['ruleClass'].endswith('_test'):
            tags = [attr for attr in rule.get('attribute', []) if attr['name'] == 'tags']
            if not any('manual' in attr.get('stringListValue', []) for attr in tags):
                labels.add(label)
        else:
            sys.exit(f'Unexpected Bazel target: {row!r}')
    if packages != loaded:
        sys.exit(f'Bazel did not enumerate packages: {sorted(packages - loaded)}')
    return labels


def bazel_labels(query):
    return set(subprocess.check_output([
        os.environ.get('BAZEL') or 'bazel', 'query', '--package_path=%workspace%', '--nokeep_going',
        '--order_output=no', '--output=label', query], text=True).splitlines())


def read_while_loading(label):
    """A repository rule or a module file that names label reads it, and no test has an edge to it."""
    found = subprocess.run(['git', 'grep', '-qF', '-e', f'{label}"', 'HEAD', '--',
                            '*MODULE.bazel', '*.bzl', '*.bazelrc'], check=False).returncode
    if found not in (0, 1):
        sys.exit(f'Cannot search the module files for {label}')
    return found == 0


def runner_packages(head):
    runners = subprocess.check_output([
        sys.executable, '-I', PurePosixPath(__file__).with_name('ci-selection-inputs.py'), 'run-under', head], text=True)
    return {label.lstrip('@').removeprefix('//').partition(':')[0] for label in runners.splitlines()}


def readers(head, labels, whole, read):
    """The tests of labels that can see a changed file: every test of a package in whole, or of one
    that holds a changed file the graph does not follow, and elsewhere each test whose closure holds
    a changed file or that can read past its declared files."""
    runners = runner_packages(head)
    whole = whole | (set(read.values()) if '...' in runners else runners & set(read.values()))
    asked = {label: package for label, package in read.items() if package not in whole}
    known = bazel_labels('kind("source file", set(%s))' % ' '.join(
        f'//{package}:*' for package in sorted(set(asked.values())))) if asked else set()
    whole = whole | {package for label, package in asked.items()
                     if label not in known or not re.fullmatch(r'[\w./:@=~+-]+', label) or read_while_loading(label)}
    kept = {label for label in labels if label[2:].partition(':')[0] in whole}
    files = [label for label, package in sorted(asked.items()) if package not in whole]
    rest = labels - kept
    if rest:
        runners = ' '.join(f'//{label}' for label in COPYING_RUNNERS if os.path.exists(label.replace(':', '/')))
        sealed = (f'rdeps($tests, set({runners})) except attr(env, "{READONLY_RUNFILES}", $tests)'
                  f' except attr(tags, "{UNSEALED}", $tests) except attr(local, 1, $tests)') if runners else 'set()'
        kept |= bazel_labels(f'let tests = set({" ".join(sorted(rest))}) in ($tests except ({sealed}))'
                             + (f' union ($tests intersect rdeps($tests, set({" ".join(files)})))' if files else ''))
    for label in sorted(labels - kept):
        print(f'Reads no changed file: {label}', file=sys.stderr)
    return kept


def base_tests(base, packages):
    workspace = os.environ.get('GITHUB_WORKSPACE')
    if not workspace or git('-C', workspace, 'rev-parse', 'HEAD').strip() != base:
        sys.exit('GITHUB_WORKSPACE does not match the comparison base')
    return query_labels(packages, 'required', cwd=workspace) - KNOWN_FAILURES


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


def select(base, head, mode='required'):
    before, packages, modules, whole, read = owners(base, head)
    previous = base_tests(base, before) if mode == 'required' else set()
    labels = query_labels(packages, mode)
    for package in sorted(packages):
        print(f'Changed package: //{package}', file=sys.stderr)
    if mode == 'required':
        check_demotions(previous - labels, packages)
        for label in sorted(labels & KNOWN_FAILURES):
            print(f'Omitted from required check (fails on main): {label}', file=sys.stderr)
        labels = readers(head, labels - KNOWN_FAILURES, whole, read)
        for module in sorted(modules):
            print(f'Changed module: //{module}', file=sys.stderr)
            labels.update(f'//{module}:{vet}' for vet in VETS[module])
    print(f'{mode.capitalize()}: {len(labels)} targets', file=sys.stderr)
    for label in sorted(labels):
        print(label)


if __name__ == '__main__':
    if len(sys.argv) != 3 and not (len(sys.argv) == 4 and sys.argv[3] in ('required', 'larger')):
        sys.exit(__doc__)
    select(*sys.argv[1:])
