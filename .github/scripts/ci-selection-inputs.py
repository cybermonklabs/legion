#!/usr/bin/env python3
"""Name the changed paths that CI's target selection cannot follow through the Bazel graph.

Usage:
  ci-selection-inputs.py shared BASE HEAD
  ci-selection-inputs.py run-under HEAD
  ci-selection-inputs.py history-targets REGISTRY_MODE SELECTED

shared prints each path changed between BASE and HEAD that shapes how every test builds or runs
while no target declares it, so a change to it must select every target: any *.bazelrc and the
files .bazelrc imports, .bazelversion, tools/bazel, WORKSPACE files, REPO.bazel, MODULE.bazel,
MODULE.bazel.lock and module includes (toolchain registration can change the compiler without
changing a target's hash), go.work (the Go SDK version), the workflows that run the tests and
the files their steps read outside Bazel: the setup-bazel action, the CI tool pins and their reader,
the platform identity, the isolated test Docker, the staged change base and the selector helpers.
Imports and includes are followed at both commits, so a path that either commit reads counts.

run-under prints the label of each program HEAD's .bazelrc (and the files it imports) runs tests
under with --run_under. Every test runs under it and no test's graph edge reaches it, so the
selector selects every target when Bazel-diff finds one of these rules affected: its sources, its
BUILD file and the Starlark it loads all reach its hash.

history-targets prints the crossing check's label when REGISTRY_MODE is merged-range and the
selection in the file SELECTED holds neither it nor //..., read as Bazel-diff writes it: with or
without the leading @ or @@ of the main repository. A merged-range run reads the staged history of
the whole range, so endpoints with equal hashes can still retire and restore a crossing identity.

Each prints one path or label a line, sorted, and nothing when there is none. If configuration
cannot be followed, the mode prints //... to select every target.
"""

import ast
import shlex
import subprocess
import sys
from pathlib import PurePosixPath

SHARED_FILES = {
    '.bazelrc',
    '.bazelversion',
    'tools/bazel',
    'MODULE.bazel',
    'MODULE.bazel.lock',
    'REPO.bazel',
    'WORKSPACE',
    'WORKSPACE.bazel',
    'WORKSPACE.bzlmod',
    'go.work',
    '.github/workflows/ci.yaml',
    '.github/workflows/main-cache.yaml',
    '.github/ci-tools.yaml',
    '.github/scripts/ci-build-and-test.sh',
    '.github/scripts/ci-selection-inputs.py',
    '.github/scripts/ci-tools.sh',
    'bazel/sh/platform-identity.sh',
    'bazel/tools/test-docker.sh',
    'bazel/stage-change-base.py',
}
SHARED_DIRECTORIES = ('.github/actions/setup-bazel/',)
HISTORY_TARGET = '//packages/envoy/cmd/dispatch-modules:crossing_check'


def git(*args):
    return subprocess.check_output(['git', *args])


def changed(base, head):
    out = git('diff', '--name-only', '-z', '--no-renames', '--ignore-submodules=none', base, head, '--')
    return [path.decode('utf-8', 'surrogateescape') for path in out.split(b'\0') if path]


def tree_entry(commit, path):
    out = git('--literal-pathspecs', 'ls-tree', '-tz', '--full-tree', commit, '--', path)
    name = path.encode('utf-8')
    for entry in out.split(b'\0'):
        metadata, _, entry_name = entry.partition(b'\t')
        if entry_name == name:
            mode, _, oid = metadata.split()
            return mode, oid.decode('ascii')
    return None


def read_config(commit, path, *, optional=False):
    entry = tree_entry(commit, path)
    if entry is None:
        if optional:
            # Git does not descend through a symlink or submodule, but Bazel can read through it.
            for parent in PurePosixPath(path).parents:
                if parent == PurePosixPath('.'):
                    break
                entry = tree_entry(commit, str(parent))
                if entry is not None:
                    if entry[0] != b'040000':
                        raise ValueError(f'{parent} is not a Git directory')
                    break
            return None
        raise ValueError(f'{path} does not exist at {commit}')
    mode, oid = entry
    if mode not in (b'100644', b'100755'):
        raise ValueError(f'{path} is not a regular Git file')
    return git('cat-file', 'blob', oid).decode('utf-8')


def workspace_path(path):
    if any(char in path for char in '\\\0\r\n') or any(
        part in ('', '.', '..') for part in path.split('/')
    ):
        raise ValueError(f'cannot resolve workspace path {path!r}')
    return path


def label_parts(label):
    if not label.startswith('//'):
        raise ValueError(f'not a main-repository label: {label!r}')
    package, separator, name = label[2:].partition(':')
    if not separator:
        name = package.rsplit('/', 1)[-1]
    if ':' in name or not name:
        raise ValueError(f'cannot resolve label {label!r}')
    workspace_path(f'{package}/{name}' if package else name)
    return package, name


def module_includes(text):
    """Return paths named by direct, literal MODULE.bazel include() calls."""
    module = ast.parse(text)
    calls = set()
    paths = []
    for statement in module.body:
        if not isinstance(statement, ast.Expr) or not isinstance(statement.value, ast.Call):
            continue
        call = statement.value
        if not isinstance(call.func, ast.Name) or call.func.id != 'include':
            continue
        if len(call.args) != 1 or call.keywords:
            raise ValueError('include() must have one literal label')
        arg = call.args[0]
        if not isinstance(arg, ast.Constant) or not isinstance(arg.value, str):
            raise ValueError('include() must have one literal label')
        if ast.get_source_segment(text, arg) not in (f"'{arg.value}'", f'"{arg.value}"'):
            raise ValueError('include() uses an unsupported string literal')
        package, name = label_parts(arg.value)
        if not name.endswith('.MODULE.bazel'):
            raise ValueError(f'not a module include: {arg.value!r}')
        paths.append(f'{package}/{name}' if package else name)
        calls.add(call.func)
    if any(isinstance(node, ast.Name) and node.id == 'include' and node not in calls
           for node in ast.walk(module)):
        raise ValueError('include is used outside a direct module include')
    return paths


def module_files(commit):
    """MODULE.bazel and its transitive includes."""
    seen, pending = set(), ['MODULE.bazel']
    while pending:
        path = pending.pop()
        if path not in seen:
            seen.add(path)
            pending.extend(module_includes(read_config(commit, path)))
    return seen


def rc_lines(text):
    # Bazel 8.9 removes backslash-newline pairs before it looks for quotes or comments.
    if '\0' in text:
        raise ValueError('NUL in Bazel rc')
    for line in text.replace('\\\r\n', '').replace('\\\n', '').split('\n'):
        chars = iter(line.strip(' \t\r\v\f'))
        words, word, quote = [], [], None
        for char in chars:
            if char == '\\':
                char = next(chars, None)
                if char is None:
                    raise ValueError('dangling escape in Bazel rc')
                word.append(char)
            elif quote:
                if char == quote:
                    quote = None
                else:
                    word.append(char)
            elif char == '#':
                break
            elif char in "'\"":
                quote = char
            elif char in ' \t\r':
                if word:
                    words.append(''.join(word))
                    word.clear()
            else:
                word.append(char)
        if quote:
            raise ValueError('unterminated quote in Bazel rc')
        if word:
            words.append(''.join(word))
        if words:
            yield words


def rc_imports(text):
    """Yield workspace paths and whether the import can be absent."""
    for command, *args in rc_lines(text):
        if command == 'try-import-if-bazel-version' and len(args) == 2:
            _, target = args
        elif command in ('import', 'try-import') and len(args) == 1:
            target, = args
        elif command.startswith(('import', 'try-import')):
            raise ValueError(f'unsupported Bazel rc import: {command} {args!r}')
        else:
            continue
        if not target.startswith('%workspace%/'):
            raise ValueError(f'not a workspace rc import: {target!r}')
        yield workspace_path(target.removeprefix('%workspace%/')), command != 'import'


def rc_files(commit):
    """Read the workspace rc and its transitive imports."""
    files, pending = {}, [('.bazelrc', True)]
    while pending:
        path, optional = pending.pop()
        if path in files:
            if files[path] is None and not optional:
                raise ValueError(f'{path} does not exist at {commit}')
            continue
        text = files[path] = read_config(commit, path, optional=optional)
        if text is not None:
            pending.extend(rc_imports(text))
    return files


def rc_run_under(text):
    """Yield the main-repository label from each --run_under command in an rc."""
    for _, *args in rc_lines(text):
        flags = iter(args)
        for flag in flags:
            name, separator, value = flag.partition('=')
            if name != '--run_under':
                continue
            # RunUnderConverter tokenizes the flag value a second time, with shell quoting.
            shell = shlex.shlex(value if separator else next(flags, ''), posix=True)
            shell.whitespace = ' \t'
            shell.whitespace_split = True
            shell.commenters = ''
            command, *_ = list(shell) or ('',)
            if command.startswith(('@//', '@@//')):
                command = command.lstrip('@')
            package, target = label_parts(command)
            yield f'//{package}:{target}'


def run_under(head):
    """The labels of the programs HEAD's .bazelrc and its imports name with --run_under."""
    return sorted({label for text in rc_files(head).values() if text is not None
                   for label in rc_run_under(text)})


def shared(base, head):
    paths = changed(base, head)
    named = (SHARED_FILES | module_files(base) | module_files(head)
             | rc_files(base).keys() | rc_files(head).keys())
    return sorted(
        path for path in paths
        if path in named or path.endswith('.bazelrc') or path.startswith(SHARED_DIRECTORIES)
    )


def history_targets(mode, selected):
    if mode != 'merged-range':
        return []
    with open(selected, encoding='utf-8') as file:
        labels = {line.removeprefix('@').removeprefix('@') for line in file.read().splitlines()}
    return [] if labels & {'//...', HISTORY_TARGET} else [HISTORY_TARGET]


def main():
    modes = {'shared': (shared, 2), 'run-under': (run_under, 1), 'history-targets': (history_targets, 2)}
    if len(sys.argv) < 2 or sys.argv[1] not in modes or len(sys.argv) != 2 + modes[sys.argv[1]][1]:
        sys.exit(__doc__.split('\n\n')[1])
    function, _ = modes[sys.argv[1]]
    try:
        lines = function(*sys.argv[2:])
    except (SyntaxError, ValueError) as error:
        print(f'Cannot follow shared Bazel inputs: {error}', file=sys.stderr)
        lines = ['//...']
    for line in lines:
        print(line)


if __name__ == '__main__':
    main()
