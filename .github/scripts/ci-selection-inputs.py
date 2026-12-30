#!/usr/bin/env python3
"""Name the changed paths that CI's target selection cannot follow through the Bazel graph.

Usage:
  ci-selection-inputs.py shared BASE HEAD
  ci-selection-inputs.py build-inputs BASE HEAD
  ci-selection-inputs.py run-under HEAD

shared prints each path changed between BASE and HEAD that shapes how every test builds or runs
while no target declares it, so a change to it must select every target: any *.bazelrc and the
files .bazelrc imports, .bazelversion, tools/bazel, WORKSPACE files, REPO.bazel, module includes,
MODULE.bazel.lock, go.work (the Go SDK version), the workflows that run the tests and
the files their steps read outside Bazel: the setup-bazel action, the CI tool pins' reader, the
platform identity, the isolated test Docker, the staged change base, the selector helpers and the
division of main's selection into parts. The CI tool pins count where a row that those steps fetch,
or a key beside the row lists, differs: Bazel-diff follows the file itself to every target that
holds it or uses a tool that a repository rule fetches by it.
MODULE.bazel counts where a statement changes that Bazel-diff cannot follow (module_shared):
toolchain registration can change the compiler without changing a target's hash, and a module
dependency or override changes the rules themselves. A statement that only defines or imports
repositories that targets name by label does not count: Bazel-diff hashes each repository's
definition into a node that every target naming the repository depends on.
Imports and includes are followed at both commits, so a path that either commit reads counts.

build-inputs prints each path changed between BASE and HEAD that the build of other packages
reads, so Bazel-diff can find it affecting tests that no changed package holds: each path that
shared prints, each Starlark file (Bazel-diff hashes the Starlark that a BUILD file loads into
each of its targets), each file under bazel/ (the rules, toolchains, test runners and services
that other packages' targets load or name), MODULE.bazel, and each go.mod, go.sum and
go.work.sum (the module files that go_deps and //:go_work read for the Go targets of every
package). A selection of larger tests by package adds the larger tests of every affected target
(ci-affected-targets.sh, then ci-required.py affected-larger) when this prints a path.

run-under prints the label of each program HEAD's .bazelrc (and the files it imports) runs tests
under with --run_under. Every test runs under it and no test's graph edge reaches it, so the
selector selects every target when Bazel-diff finds one of these rules affected: its sources, its
BUILD file and the Starlark it loads all reach its hash.

Each prints one path or label a line, sorted, and nothing when there is none. If configuration
cannot be followed, the mode prints //... to select every target.
"""

import ast
import collections
import re
import shlex
import subprocess
import sys
from pathlib import PurePosixPath

import yaml

CI_TOOLS = '.github/ci-tools.yaml'
CI_TOOLS_READER = '.github/scripts/ci-tools.sh'
SHARED_FILES = {
    '.bazelrc',
    '.bazelversion',
    'tools/bazel',
    # MODULE.bazel counts by the statements that change (module_shared), its includes whole.
    'MODULE.bazel.lock',
    'REPO.bazel',
    'WORKSPACE',
    'WORKSPACE.bazel',
    'WORKSPACE.bzlmod',
    'go.work',
    '.github/workflows/ci.yaml',
    '.github/workflows/ci-full.yaml',
    '.github/workflows/main-cache.yaml',
    CI_TOOLS,
    '.github/scripts/build-service.sh',
    '.github/scripts/ci-build-and-test.sh',
    '.github/scripts/ci-disk-floor.py',
    '.github/scripts/ci-affected-targets.sh',
    '.github/scripts/ci-selection-inputs.py',
    CI_TOOLS_READER,
    '.github/scripts/main-cache-parts.py',
    'bazel/sh/platform-identity.sh',
    'bazel/tools/test-docker.sh',
    'bazel/stage-change-base.py',
}
SHARED_DIRECTORIES = ('.github/actions/setup-bazel/',)
# Beside the shared paths, what the build of other packages reads (build-inputs): Starlark, the
# bazel/ tree, the root MODULE.bazel and the Go module files at any depth.
BUILD_INPUT_SUFFIXES = ('.bzl',)
BUILD_INPUT_DIRECTORIES = ('bazel/',)
BUILD_INPUT_FILES = {'MODULE.bazel'}
BUILD_INPUT_NAMES = {'go.mod', 'go.sum', 'go.work.sum'}
# Statements of MODULE.bazel and its includes that a change selects every target by: the module,
# its dependencies and their overrides, toolchain and platform registration, and includes.
MODULE_SHARED_CALLS = {
    'module', 'bazel_dep', 'include', 'register_toolchains', 'register_execution_platforms',
    'single_version_override', 'multiple_version_override', 'archive_override', 'git_override',
    'local_path_override',
}
# Extensions of other modules whose repositories targets reach only by label, with the tags that
# only define those repositories. Another module can register toolchains from its own extension's
# repositories, which no query reaches, so a tag of another module's extension counts only here.
LABEL_ONLY_EXTENSION_TAGS = {
    ('@gazelle//:extensions.bzl', 'go_deps'): {
        'archive_override', 'config', 'from_file', 'gazelle_default_attributes', 'gazelle_override',
        'module', 'module_override',
    },
    ('@rules_oci//oci:extensions.bzl', 'oci'): {'pull'},
}
# The rc options whose main-repository labels can make a toolchain of any repository.
RC_TOOLCHAIN_OPTIONS = ('--extra_toolchains', '--extra_execution_platforms')
REPOSITORY_LABEL = re.compile(r'@@?([\w.+~-]+)//')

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


def literal(node):
    return node.value if isinstance(node, ast.Constant) and isinstance(node.value, str) else None


def call_names(call):
    """The value of each name argument of a call, None for one that is not a literal string."""
    return {literal(keyword.value) for keyword in call.keywords if keyword.arg == 'name'}


def module_records(files):
    """Describe each statement of the module files as (key, kind, binding, tag, names).

    kind is 'shared' for MODULE_SHARED_CALLS, 'rule' for the call of a use_repo_rule binding, 'tag'
    for a tag of a use_extension binding, 'use_repo', 'binding' for the assignment of either
    binding, and None for any other statement. binding is ('rule' or 'extension', .bzl label, name)
    for the binding the statement assigns or uses, and tag the tag's name. names holds the
    repositories the statement defines or imports, or None where a name is not literal. key holds
    the statement without its position, with its file and binding, so a statement counts as changed
    where the binding it uses does.
    """
    records = []
    for path, text in files.items():
        bindings = {}
        for statement in ast.parse(text).body:
            kind, binding, tag, names = None, None, None, set()
            call = statement.value if isinstance(statement, (ast.Expr, ast.Assign)) else None
            func = call.func if isinstance(call, ast.Call) else None
            if (isinstance(statement, ast.Assign) and isinstance(func, ast.Name)
                    and func.id in ('use_extension', 'use_repo_rule')
                    and len(statement.targets) == 1 and isinstance(statement.targets[0], ast.Name)):
                args = [literal(arg) for arg in call.args]
                if len(args) == 2 and None not in args:
                    kind = 'binding'
                    binding = ('rule' if func.id == 'use_repo_rule' else 'extension', *args)
                bindings[statement.targets[0].id] = binding
            elif isinstance(statement, ast.Expr) and isinstance(func, ast.Name):
                binding = bindings.get(func.id)
                if func.id in MODULE_SHARED_CALLS:
                    kind, binding = 'shared', None
                elif func.id == 'use_repo' and call.args and isinstance(call.args[0], ast.Name):
                    kind, binding = 'use_repo', bindings.get(call.args[0].id)
                    names = ({literal(arg) for arg in call.args[1:]}
                             | {keyword.arg for keyword in call.keywords}
                             | {literal(keyword.value) for keyword in call.keywords})
                elif binding is not None and binding[0] == 'rule':
                    kind = 'rule'
                    names = call_names(call)
                    names = names if len(names) == 1 else {None}
                else:
                    binding = None
            elif (isinstance(statement, ast.Expr) and isinstance(func, ast.Attribute)
                    and isinstance(func.value, ast.Name)):
                binding = bindings.get(func.value.id)
                if binding is not None and binding[0] == 'extension':
                    kind, tag = 'tag', func.attr
                    names = call_names(call)
                else:
                    binding = None
            names = None if None in names else names
            records.append(((path, binding, ast.dump(statement)), kind, binding, tag, names))
    return records


def registered_repositories(module_sides, rc_sides):
    """The repositories that the module files or the rc files of either commit can make a toolchain
    or platform of, or None where a main-repository label could make one of any repository."""
    names = set()
    for files in module_sides:
        for text in files.values():
            for statement in ast.parse(text).body:
                call = statement.value if isinstance(statement, ast.Expr) else None
                func = call.func if isinstance(call, ast.Call) else None
                if not (isinstance(func, ast.Name)
                        and func.id in ('register_toolchains', 'register_execution_platforms')):
                    continue
                for arg in call.args:
                    match = REPOSITORY_LABEL.match(literal(arg) or '')
                    if not match:
                        return None
                    names.add(match.group(1))
    for files in rc_sides:
        for text in files.values():
            for words in rc_lines(text or ''):
                for word, following in zip(words, words[1:] + ['']):
                    names |= set(REPOSITORY_LABEL.findall(word))
                    option, separator, value = word.partition('=')
                    if option in RC_TOOLCHAIN_OPTIONS:
                        for label in (value if separator else following).split(','):
                            if not REPOSITORY_LABEL.match(label):
                                return None
    return names


def module_shared(base_files, head_files, rc_sides):
    """Whether a statement of the module files changed between the commits that Bazel-diff cannot
    follow.

    Bazel-diff hashes each repository's definition, as `bazel mod show_repo` prints it, into a node
    that every target naming the repository by label depends on. So it follows a statement that
    only defines or imports repositories: the call of a repository rule, a tag of this module's own
    extension or one LABEL_ONLY_EXTENSION_TAGS names, and their use_repo and bindings. No query
    shows which toolchain a target resolves, so each of these counts where a toolchain or platform
    can be made of a repository it names, as do MODULE_SHARED_CALLS (in order: the first
    registered toolchain that matches wins) and every other statement.
    """
    sides = module_records(base_files), module_records(head_files)
    shared_calls = [[key for key, kind, *_ in side if kind == 'shared'] for side in sides]
    if shared_calls[0] != shared_calls[1]:
        return True
    registered = registered_repositories((base_files, head_files), rc_sides)
    if registered is None:
        return True
    counts = [collections.Counter(key for key, *_ in side) for side in sides]
    changed_keys = (counts[0] - counts[1]) | (counts[1] - counts[0])
    imports = collections.defaultdict(set)
    for side in sides:
        for _, kind, binding, _, names in side:
            if kind == 'use_repo':
                imports[binding] |= {None} if names is None else names
    for side in sides:
        for key, kind, binding, tag, names in side:
            if key not in changed_keys:
                continue
            if kind not in ('rule', 'tag', 'use_repo', 'binding') or binding is None:
                return True
            if binding[0] == 'extension':
                tags = LABEL_ONLY_EXTENSION_TAGS.get(binding[1:])
                if not binding[1].startswith(('//', '@//', '@@//')) and (
                        tags is None or kind == 'tag' and tag not in tags):
                    return True
                if names is not None:
                    names = names | imports[binding]
            if names is None or None in names or names & registered:
                return True
    return False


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


def shared(base, head):
    paths = changed(base, head)
    if CI_TOOLS in paths:
        # A change to the files that name the rows selects every target by itself, so HEAD's do.
        names = ci_tools_step_rows(head)
        if ci_tools_step_pins(base, names) == ci_tools_step_pins(head, names):
            paths.remove(CI_TOOLS)
    rcs = rc_files(base), rc_files(head)
    modules = module_files(base), module_files(head)
    # A module include counts whole: a test that reads one through @registry_head_bazel declares
    # MODULE.bazel alone (tools/moves/registry/BUILD.bazel).
    named = (SHARED_FILES | rcs[0].keys() | rcs[1].keys()
             | modules[0].keys() - {'MODULE.bazel'} | modules[1].keys() - {'MODULE.bazel'})
    if 'MODULE.bazel' in paths and module_shared(*modules, rcs):
        named.add('MODULE.bazel')
    return sorted(
        path for path in paths
        if path in named or path.endswith('.bazelrc') or path.startswith(SHARED_DIRECTORIES)
    )


def build_inputs(base, head):
    paths = set(shared(base, head))
    paths.update(
        path for path in changed(base, head)
        if path.endswith(BUILD_INPUT_SUFFIXES) or path.startswith(BUILD_INPUT_DIRECTORIES)
        or path in BUILD_INPUT_FILES or PurePosixPath(path).name in BUILD_INPUT_NAMES
    )
    return sorted(paths)


def main():
    modes = {'shared': (shared, 2), 'build-inputs': (build_inputs, 2), 'run-under': (run_under, 1)}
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
