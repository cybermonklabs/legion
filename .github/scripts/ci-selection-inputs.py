#!/usr/bin/env python3
"""Name the changed paths that CI's target selection cannot follow through the Bazel graph.

Usage:
  ci-selection-inputs.py shared BASE HEAD
  ci-selection-inputs.py run-under HEAD

shared prints each path changed between BASE and HEAD that shapes how every test builds or runs
while no target declares it, so a change to it must select every target: any *.bazelrc and the
files .bazelrc imports, .bazelversion, tools/bazel, WORKSPACE files, REPO.bazel, module includes,
MODULE.bazel.lock, the root go.mod (the Go SDK version), the workflows that run the tests and the scripts
their steps run in place of a run: block (.github/scripts/ci-steps), and the files their steps read
outside Bazel: the setup-bazel action, the CI tool pins' reader, the platform identity, the isolated
test Docker, the staged change base, the selector helpers and the division of main's selection into
parts. The CI tool pins count where a row that those steps fetch,
or a key beside the row lists, differs: Bazel-diff follows the file itself to every target that
holds it or uses a tool that a repository rule fetches by it. The root go.mod counts where its go or
toolchain line differs: Bazel-diff follows the modules it requires to the targets that use them.
MODULE.bazel counts where one of its statements changes, and not where only its comments or layout
change (module_statements; a carriage return or another spelling of a literal counts). Bazel-diff
cannot follow a changed statement to every test it reaches: its query does not show which
toolchain a test resolves, and a registered toolchain's implementation can read any repository, so
a new definition of one repository can change a test that names no label of it.
Imports and includes are followed at both commits, so a path that either commit reads counts.

run-under prints the label of each program HEAD's .bazelrc (and the files it imports) runs tests
under with --run_under. Every test runs under it and no test's graph edge reaches it, so the
selector selects every target when Bazel-diff finds one of these rules affected: its sources, its
BUILD file and the Starlark it loads all reach its hash.

Each prints one path or label a line, sorted, and nothing when there is none. If configuration
cannot be followed, the mode prints //... to select every target.
"""

import ast
import re
import shlex
import subprocess
import sys
from pathlib import PurePosixPath

import yaml

CI_TOOLS = '.github/ci-tools.yaml'
CI_TOOLS_READER = '.github/scripts/ci-tools.sh'
GO_MOD = 'go.mod'
SHARED_FILES = {
    '.bazelrc',
    '.bazelversion',
    'tools/bazel',
    # MODULE.bazel counts where a statement changes (module_statements), its includes whole.
    'MODULE.bazel.lock',
    'REPO.bazel',
    'WORKSPACE',
    'WORKSPACE.bazel',
    'WORKSPACE.bzlmod',
    GO_MOD,
    '.github/workflows/ci.yaml',
    '.github/workflows/ci-full.yaml',
    '.github/workflows/main-cache.yaml',
    CI_TOOLS,
    '.github/scripts/build-service.sh',
    '.github/scripts/ci-build-and-test.sh',
    '.github/scripts/ci-disk-floor.py',
    '.github/scripts/ci-selection-inputs.py',
    CI_TOOLS_READER,
    '.github/scripts/main-cache-parts.py',
    '.github/scripts/main-cache-base.sh',
    '.github/scripts/ci-larger-parts.py',
    'bazel/sh/platform-identity.sh',
    'bazel/tools/test-docker.sh',
    'bazel/stage-change-base.py',
}
SHARED_DIRECTORIES = ('.github/actions/setup-bazel/', '.github/scripts/ci-steps/')

# In a shell script: a call of CI_TOOLS_READER, and a whole word that is a literal or one variable.
CI_TOOLS_CALL = re.compile(r'\bci_tools_\w+[ \t]*')
WORD_END = r'(?=[\s;&|<>)`]|$)'
LITERAL = re.compile(r"""(["']?)([\w.-]+)\1""" + WORD_END)
VARIABLE = re.compile(r'("?)\$(\{)?(\w+)(?(2)\})\1' + WORD_END)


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
    """MODULE.bazel and its transitive includes, each path with its text."""
    files, pending = {}, ['MODULE.bazel']
    while pending:
        path = pending.pop()
        if path not in files:
            files[path] = read_config(commit, path)
            pending.extend(module_includes(files[path]))
    return files


def module_statements(text):
    """The statements of a module file without its comments and layout, for a comparison.

    Python's parser reads some text differently from Bazel's, so these count as a change too: a
    carriage return anywhere (it ends a comment for Python and not for Bazel, and Python drops it
    from a string), and another spelling of a literal (Python decodes an escape such as \\303 to a
    code point, where Bazel takes a byte).
    """
    if '\r' in text:
        return [text]
    module = ast.parse(text)
    try:
        statements = [ast.dump(module)]
    except RecursionError:
        # The module wrapper can exhaust Python's stack before a statement does.
        statements = [ast.dump(statement) for statement in module.body]
    return statements + [ast.get_source_segment(text, node) for node in ast.walk(module)
                         if isinstance(node, ast.Constant)]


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


def shell_scripts(path, text):
    """The shell scripts in a file, and the variables that a workflow or action sets for them."""
    suffix = PurePosixPath(path).suffix
    if suffix in ('', '.sh'):
        return [text], set()
    scripts, environment = [], set()
    nodes = [yaml.safe_load(text)] if suffix in ('.yaml', '.yml') else []
    for node in nodes:
        if isinstance(node, list):
            nodes.extend(node)
        elif isinstance(node, dict):
            nodes.extend(node.values())
            environment.update(node.get('env') or ())
            if isinstance(node.get('run'), str):
                scripts.append(node['run'])
    return scripts, environment


def assigned_literals(script, variable):
    """The literals that a script assigns to a variable; none if it can also hold another value."""
    literals = set()
    script = re.sub(rf'\$(?:{variable}\b|\{{{variable}\}})', '', script)
    # A loop, `read` and `${name:=word}` also set a variable, so any other mention counts as one.
    for mention in re.finditer(rf'\b{variable}\b(=?)', script):
        literal = LITERAL.match(script, mention.end())
        if not mention[1] or not literal:
            return set()
        literals.add(literal[2])
    return literals


def ci_tools_step_rows(commit):
    """The names of the rows that the job's own steps give CI_TOOLS_READER."""
    names = set()
    paths = git('ls-tree', '-r', '--name-only', commit, '--', *SHARED_FILES, *SHARED_DIRECTORIES)
    for path in paths.decode().splitlines():
        if path == CI_TOOLS_READER:
            continue
        scripts, environment = shell_scripts(path, read_config(commit, path))
        for script in scripts:
            script = re.sub(r'^\s*#.*', '', script, flags=re.MULTILINE)
            for call in CI_TOOLS_CALL.finditer(script):
                literal = LITERAL.match(script, call.end())
                variable = VARIABLE.match(script, call.end())
                if literal:
                    named = {literal[2]}
                elif variable and variable[3] not in environment:
                    named = assigned_literals(script, variable[3])
                else:
                    named = set()
                if not named:
                    line = script[call.start():].partition('\n')[0]
                    raise ValueError(f'{path} has a call whose row this script cannot find: {line}')
                names |= named
    if not names:
        raise ValueError(f'no shared file has a call of {CI_TOOLS_READER}')
    return names


def ci_tools_step_pins(commit, names):
    """What CI_TOOLS says to the job's own steps: the named rows and the keys beside the row lists."""
    manifest = yaml.safe_load(read_config(commit, CI_TOOLS))
    if not isinstance(manifest, dict):
        raise ValueError(f'{CI_TOOLS} is no mapping at {commit}')
    tools, unread = (manifest.pop(section, None) for section in ('tools', 'no_second_source'))
    for rows in (tools, unread):
        if not isinstance(rows, list) or not all(isinstance(row, dict) for row in rows):
            raise ValueError(f'{CI_TOOLS} holds a section that is no list of rows at {commit}')
    named = [row.get('name') for row in tools]
    if not all(isinstance(name, str) for name in named) or len(set(named)) != len(named):
        raise ValueError(f'{CI_TOOLS} holds a tool without a name of its own at {commit}')
    if not names <= set(named):
        missing = ', '.join(sorted(names - set(named)))
        raise ValueError(f'{CI_TOOLS} holds no tool {missing} at {commit}, and a step names it')
    # The steps read a value as text, and 2, 2.0 and True differ there though 2 == 2.0.
    return repr((manifest, [row for row in tools if row['name'] in names]))


def go_versions(commit):
    """The words of the root go.mod's go and toolchain lines, or None for a commit without one."""
    text = read_config(commit, GO_MOD, optional=True)
    if text is None:
        return None
    lines = [line.partition('//')[0].split() for line in text.splitlines()]
    return [words for words in lines if words and words[0] in ('go', 'toolchain')]


def shared(base, head):
    paths = changed(base, head)
    if GO_MOD in paths and go_versions(base) == go_versions(head):
        paths.remove(GO_MOD)
    if CI_TOOLS in paths:
        # A change to the files that name the rows selects every target by itself, so HEAD's do.
        names = ci_tools_step_rows(head)
        if ci_tools_step_pins(base, names) == ci_tools_step_pins(head, names):
            paths.remove(CI_TOOLS)
    before, after = module_files(base), module_files(head)
    named = SHARED_FILES | rc_files(base).keys() | rc_files(head).keys()
    if ('MODULE.bazel' in paths and 'MODULE.bazel' not in named
            and module_statements(before['MODULE.bazel']) == module_statements(after['MODULE.bazel'])):
        paths.remove('MODULE.bazel')
    # A module include counts whole: a test that reads one through @registry_head_bazel declares
    # MODULE.bazel alone (tools/moves/registry/BUILD.bazel).
    named |= before.keys() | after.keys()
    return sorted(
        path for path in paths
        if path in named or path.endswith('.bazelrc') or path.startswith(SHARED_DIRECTORIES)
    )


def main():
    modes = {'shared': (shared, 2), 'run-under': (run_under, 1)}
    if len(sys.argv) < 2 or sys.argv[1] not in modes or len(sys.argv) != 2 + modes[sys.argv[1]][1]:
        sys.exit(__doc__.split('\n\n')[1])
    function, _ = modes[sys.argv[1]]
    try:
        lines = function(*sys.argv[2:])
    except (SyntaxError, ValueError, yaml.YAMLError) as error:
        print(f'Cannot follow shared Bazel inputs: {error}', file=sys.stderr)
        lines = ['//...']
    for line in lines:
        print(line)


if __name__ == '__main__':
    main()
