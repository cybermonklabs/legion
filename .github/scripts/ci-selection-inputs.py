#!/usr/bin/env python3
"""Name the changed paths that CI's target selection cannot follow through the Bazel graph.

Usage:
  ci-selection-inputs.py shared BASE HEAD
  ci-selection-inputs.py run-under HEAD
  ci-selection-inputs.py undeclared BASE HEAD

shared prints each path changed between BASE and HEAD that shapes how every test builds or runs
while no target declares it, so a change to it must select every target: any *.bazelrc and the
files .bazelrc imports, .bazelversion, tools/bazel, MODULE.bazel, MODULE.bazel.lock and every file
a MODULE.bazel include() names (a toolchain registration can change the compiler without changing
a target's hash), go.work (the Go SDK version), the workflow that runs the tests and the files its
steps read outside Bazel: the setup-bazel action, the CI tool pins and their reader, the platform
identity, the isolated test Docker and the staged change base. Imports and includes are followed
at both commits, so a path that either commit reads counts.

run-under prints the label of each program HEAD's .bazelrc (and the files it imports) runs tests
under with --run_under. Every test runs under it and no test's graph edge reaches it, so the
selector selects every target when Bazel-diff finds one of these rules affected: its sources, its
BUILD file and the Starlark it loads all reach its hash.

undeclared prints each path changed between BASE and HEAD that no target of HEAD's graph
declares: a path no `bazel query` resolves to a source file target, and every path HEAD deleted.
BUILD files and .bzl files are left out: ci-build-file-reach.py follows them to their rules. A
sandboxed test reads its declared inputs alone, so only a test that runs outside the sandbox
(no-sandbox or local) can read such a path; the selector adds those tests when this prints any.

Each prints one path or label a line, sorted, and nothing when there is none.
"""

import re
import subprocess
import sys
from pathlib import PurePosixPath
from tempfile import NamedTemporaryFile

SHARED_FILES = {
    '.bazelrc',
    '.bazelversion',
    'tools/bazel',
    'MODULE.bazel',
    'MODULE.bazel.lock',
    'go.work',
    '.github/workflows/ci.yaml',
    '.github/ci-tools.yaml',
    '.github/scripts/ci-tools.sh',
    'bazel/sh/platform-identity.sh',
    'bazel/tools/test-docker.sh',
    'bazel/stage-change-base.py',
}
SHARED_DIRECTORIES = ('.github/actions/setup-bazel/',)
INCLUDE = re.compile(r'^\s*include\(\s*"([^"]+)"\s*\)', re.MULTILINE)
IMPORT = re.compile(r'^\s*(?:try-)?import\s+(\S+)\s*$', re.MULTILINE)
RUN_UNDER = re.compile(r'--run_under[= ](\S+)')
# A path whose label bazel query takes inside a double-quoted word; any other path is undeclared.
LABEL_PATH = re.compile(r'^[A-Za-z0-9!%@^_#$&\'()*\-+,;<=>?\[\]{|}~/.]+$')


def git(*args):
    return subprocess.check_output(['git', *args])


def changed(base, head):
    out = git('diff', '--name-only', '-z', '--no-renames', base, head)
    return [path.decode('utf-8', 'surrogateescape') for path in out.split(b'\0') if path]


def show(commit, path):
    result = subprocess.run(['git', 'show', f'{commit}:{path}'], capture_output=True)
    return result.stdout.decode('utf-8', 'replace') if result.returncode == 0 else None


def label_path(label):
    """The repository path of a main-repository file label //pkg:file, or None."""
    if not label.startswith('//') or ':' not in label:
        return None
    package, name = label[2:].split(':', 1)
    return f'{package}/{name}' if package else name


def module_files(commit):
    """MODULE.bazel and each file its include() calls name, followed through included files."""
    seen, pending = set(), ['MODULE.bazel']
    while pending:
        path = pending.pop()
        if path in seen:
            continue
        seen.add(path)
        text = show(commit, path)
        for label in INCLUDE.findall(text or ''):
            included = label_path(label)
            if included:
                pending.append(included)
    return seen


def rc_files(commit):
    """.bazelrc and each %workspace% file its import and try-import lines name, followed."""
    seen, pending = set(), ['.bazelrc']
    while pending:
        path = pending.pop()
        if path in seen:
            continue
        seen.add(path)
        text = show(commit, path)
        for target in IMPORT.findall(text or ''):
            if target.startswith('%workspace%/'):
                pending.append(target[len('%workspace%/'):])
    return seen


def run_under(head):
    """The labels of the programs HEAD's .bazelrc and its imports name with --run_under."""
    labels = set()
    for path in rc_files(head):
        for value in RUN_UNDER.findall(show(head, path) or ''):
            value = value.strip('\'"')
            if value.startswith('//'):
                labels.add(value)
    return sorted(labels)


def shared(base, head):
    named = SHARED_FILES | module_files(base) | module_files(head) | rc_files(base) | rc_files(head)
    return sorted(
        path for path in changed(base, head)
        if path in named or path.endswith('.bazelrc') or path.startswith(SHARED_DIRECTORIES)
    )


def files(head):
    out = git('ls-tree', '-r', '-z', '--name-only', head)
    return {entry.decode('utf-8', 'surrogateescape') for entry in out.split(b'\0') if entry}


def label_of(path, package_dirs):
    parent = PurePosixPath(path).parent
    for directory in [parent, *parent.parents]:
        package = '' if str(directory) == '.' else str(directory)
        if package in package_dirs:
            name = path[len(package) + 1:] if package else path
            return f'//{package}:{name}'
    return None


def undeclared(base, head):
    present = files(head)
    package_dirs = {
        '' if str(PurePosixPath(path).parent) == '.' else str(PurePosixPath(path).parent)
        for path in present if PurePosixPath(path).name in ('BUILD', 'BUILD.bazel')
    }
    unknown, labels = set(), {}
    for path in changed(base, head):
        # BUILD files and Starlark reach their rules through ci-build-file-reach.py.
        if PurePosixPath(path).name in ('BUILD', 'BUILD.bazel') or path.endswith('.bzl'):
            continue
        label = label_of(path, package_dirs) if path in present and LABEL_PATH.match(path) else None
        if label is None:
            unknown.add(path)
        else:
            labels[label] = path
    if labels:
        with NamedTemporaryFile(mode='w', prefix='ci-selection-inputs-') as query_file:
            query_file.write('set(' + ' '.join(f'"{label}"' for label in labels) + ')\n')
            query_file.flush()
            result = subprocess.run(
                ['bazel', 'query', '--config=ci', '--keep_going', '--order_output=no', '--output=label',
                 f'--query_file={query_file.name}'],
                stdout=subprocess.PIPE, text=True,
            )
        if result.returncode not in (0, 3):
            # A query that did not run leaves every path unaccounted for.
            unknown.update(labels.values())
        else:
            resolved = set(result.stdout.split())
            unknown.update(path for label, path in labels.items() if label not in resolved)
    return sorted(unknown)


def main():
    modes = {'shared': (shared, 2), 'run-under': (run_under, 1), 'undeclared': (undeclared, 2)}
    if len(sys.argv) < 2 or sys.argv[1] not in modes or len(sys.argv) != 2 + modes[sys.argv[1]][1]:
        sys.exit(__doc__.split('\n\n')[1])
    function, _ = modes[sys.argv[1]]
    for line in function(*sys.argv[2:]):
        print(line)


if __name__ == '__main__':
    main()
