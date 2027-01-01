#!/usr/bin/env python3
"""Name the changed paths that CI's target selection cannot follow through the Bazel graph.

Usage:
  ci-selection-inputs.py shared BASE HEAD
  ci-selection-inputs.py launcher-change HEAD AFFECTED_TARGETS

shared prints each path changed between BASE and HEAD that shapes how every test builds or runs
while no target declares it, so a change to it must select every target: the rc files used by CI,
.bazelversion, .bazelignore, .bazeliskrc on Bazelisk, tools/bazel, WORKSPACE files, REPO.bazel, platform_mappings,
module includes, MODULE.bazel.lock, go.work (the Go SDK version), the workflows that run the tests and the scripts
their steps run in place of a run: block (.github/scripts/ci-steps), and the files their steps read
outside Bazel: the setup-bazel action, the CI tool pins' reader, the platform identity, the isolated
test Docker, the staged change base, the selector helpers and the division of main's selection into
parts. The CI tool pins count where a row that those steps fetch,
or a key beside the row lists, differs: Bazel-diff follows the file itself to every target that
holds it or uses a tool that a repository rule fetches by it.
MODULE.bazel counts where one of its statements changes, and not where only its comments or layout
change (module_statements; a carriage return or another spelling of a literal counts). Bazel-diff
cannot follow a changed statement to every test it reaches: its query does not show which
toolchain a test resolves, and a registered toolchain's implementation can read any repository, so
a new definition of one repository can change a test that names no label of it.
Imports and includes are followed at both commits, so a path that either commit reads counts.

launcher-change prints //... when Bazel-diff already selected the shared test launcher.
It reads the late-bound edge from the configured graph that the tests use.

Each prints one path or label a line, sorted, and nothing when there is none. If configuration
cannot be followed, the mode prints //... to select every target.
"""

import ast
import collections
import os
import re
import shlex
import subprocess
import sys
import tempfile
from contextlib import contextmanager
from functools import cache
from pathlib import Path, PurePosixPath

import yaml

CI_TOOLS = '.github/ci-tools.yaml'
CI_TOOLS_READER = '.github/scripts/ci-tools.sh'
CI_RC_FILES = '.github/actions/setup-bazel/ci-rc-files'
CONFIG_ERRORS = (OSError, subprocess.CalledProcessError, SyntaxError, ValueError, yaml.YAMLError)
SHARED_FILES = {
    '.bazelrc',
    '.bazelversion',
    'tools/bazel',
    '.bazelignore',
    # MODULE.bazel counts where a statement changes (module_statements), its includes whole.
    'MODULE.bazel.lock',
    'REPO.bazel',
    'platform_mappings',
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
            text = read_config(commit, path, optional=(path == 'MODULE.bazel'))
            if text is not None:
                files[path] = text
                pending.extend(module_includes(text))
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


def declared_ci_rcs(commit):
    manifest = read_config(commit, CI_RC_FILES, optional=True)
    if manifest is None:
        # Before the declaration was added, setup used this file by default.
        default = '.github/actions/setup-bazel/sandbox.bazelrc'
        return (default,) if tree_entry(commit, default) else ()
    paths = manifest.splitlines()
    if not paths:
        raise ValueError(f'{CI_RC_FILES} is empty')
    for path in paths:
        workspace_path(path)
    return paths


@contextmanager
def configuration_checkout(commit, scratch):
    current = Path(os.fsdecode(git('rev-parse', '--show-toplevel').removesuffix(b'\n'))).resolve()
    head_bazel = os.environ.get('BAZEL') or 'bazel'
    if git('rev-parse', 'HEAD').decode().strip() == commit:
        # Match Build and test's heap so the configuration probe can reuse its Bazel server.
        signs_in = os.environ.get('LEGION_TESTED_BUILD_SERVICE') == 'true' and all(
            os.environ.get(name) for name in ('ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'))
        yield current, head_bazel, ['--host_jvm_args=-Xmx8g'] if signs_in else []
        return
    base_bazel = os.environ.get('LEGION_TARGET_BAZEL') or head_bazel
    if workspace := os.environ.get('GITHUB_WORKSPACE'):
        if git('-C', workspace, 'rev-parse', 'HEAD').decode().strip() == commit:
            yield Path(workspace).resolve(), base_bazel, []
            return
    checkout = scratch / 'checkout'
    git('worktree', 'add', '--quiet', '--detach', str(checkout), commit)
    try:
        yield checkout, base_bazel, ['--batch', f'--output_base={scratch / "output"}']
    finally:
        git('worktree', 'remove', '--force', str(checkout))


def rc_file_inputs(path):
    """Yield the file and each symlink Bazel traversed to open it."""
    directory = Path(path.anchor)
    remaining = collections.deque(path.parts[1:])
    while remaining:
        part = remaining.popleft()
        if part == '..':
            directory = directory.parent
            continue
        entry = directory / part
        if entry.is_symlink():
            yield entry
            target = entry.readlink()
            parts = target.parts
            if target.is_absolute():
                directory = Path(parts[0])
                parts = parts[1:]
            remaining.extendleft(reversed(parts))
        else:
            directory = entry
    yield directory


def loaded_rc_paths(trace, workspace, ci_rc, sandbox):
    loaded = {workspace / line.split('] Parsing the RcFile ', 1)[1]
              for line in trace.split('\n') if '] Parsing the RcFile ' in line}
    resolved = {path.resolve() for path in loaded if path.is_file()}
    if ci_rc.resolve() not in resolved:
        raise ValueError('Bazel did not report reading the CI rc')
    # Bazel can canonicalize an rc root before it traces the parse. Setup also
    # reads the sandbox file itself when it generates the home rc.
    workspace_rc = workspace / '.bazelrc'
    if workspace_rc.resolve() in resolved:
        loaded.add(workspace_rc)
    loaded.update(workspace / path for path in sandbox)
    paths = set(sandbox)
    for path in loaded:
        if path.is_file():
            paths.update(name.relative_to(workspace).as_posix() for name in rc_file_inputs(path)
                         if name.is_relative_to(workspace))
    return paths


def workspace_configuration_aliases(workspace, bazelisk):
    files = {workspace / path for path in SHARED_FILES}
    if bazelisk:
        files.add(workspace / '.bazeliskrc')
    pending, modules = [workspace / 'MODULE.bazel'], set()
    while pending:
        module = pending.pop()
        if module not in modules and module.is_file():
            modules.add(module)
            pending.extend(workspace / path for path in module_includes(module.read_text(encoding='utf-8')))
    return {
        name.relative_to(workspace).as_posix()
        for path in files | modules if path.is_file()
        for name in rc_file_inputs(path)
        if name != path and name.is_relative_to(workspace)
    }


@cache
def rc_configuration(revision, bazelisk):
    commit = git('rev-parse', '--verify', '--end-of-options', f'{revision}^{{commit}}').decode().strip()
    roots = declared_ci_rcs(commit)
    with tempfile.TemporaryDirectory(prefix='ci-bazel-rc-') as directory:
        scratch = Path(directory).resolve()
        with configuration_checkout(commit, scratch) as (workspace, bazel, startup):
            if generated := os.environ.get('LEGION_CI_BAZELRC'):
                ci_rc = Path(generated).resolve()
            else:
                # Local callers have no CI-generated home rc. Use CI's declared
                # imports and supply the common config that setup provides.
                ci_rc = scratch / 'ci.bazelrc'
                ci_rc.write_text('common:ci --color=no\n' +
                                 ''.join(f'import {shlex.quote(f"%workspace%/{path}")}\n' for path in roots))
            config = ['--config=ci']
            if os.environ.get('LEGION_BUILD_SERVICE') == 'true' and os.environ.get('ACTIONS_ID_TOKEN_REQUEST_URL'):
                config.append('--config=remote')
            env = dict(os.environ, BAZELISK_SKIP_WRAPPER='1')
            # Build and test clears the sign-in inputs before starting Bazel.
            for name in ('BUILD_SERVICE', 'ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'):
                env.pop(name, None)
            result = subprocess.run([
                bazel, '--client_debug', '--nohome_rc', f'--bazelrc={ci_rc}', *startup,
                'test', *config, '--nobuild', '--noanalyze',
                '--bes_backend=',
            ], cwd=workspace, env=env,
                text=True, encoding='utf-8', errors='surrogateescape', capture_output=True)
            # With analysis disabled Bazel parses test options and finishes with
            # this specific failure before it would execute any tests.
            if result.returncode and not (
                result.returncode == 1 and '  code: TEST_WITH_NOANALYZE' in result.stderr.splitlines()
            ):
                errors = ' '.join(line for line in result.stderr.splitlines() if line.startswith('ERROR:'))
                raise ValueError(f'Bazel test configuration failed at {commit} ({result.returncode}): {errors}')
            return (loaded_rc_paths(result.stderr, workspace, ci_rc, roots[:1])
                    | workspace_configuration_aliases(workspace, bazelisk))


def test_query_options(mode, *, configured=True):
    config = ['--config=ci']
    oidc = ('ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN')
    # The remote stanza applies to build and test, and plain query cannot use it.
    # build-service.sh skips only when the secret or OIDC request is missing.
    # A failed sign-in exits before Build and test invokes Bazel.
    if configured and mode != 'medium' and os.environ.get('LEGION_TESTED_BUILD_SERVICE') == 'true' and all(
            os.environ.get(name) for name in oidc):
        config.append('--config=remote')
    names = ('LEGION_BASE_SHA', 'LEGION_BASE_KIND')
    if mode == 'medium':
        names += ('LEGION_BASE_SNAPSHOTS',)
    else:
        names += ('REGISTRY_MODE', 'REGISTRY_BASE_SHA', 'REGISTRY_HEAD_SHA')
    config.extend(f'--repo_env={name}={os.environ[name]}' for name in names if name in os.environ)
    env = os.environ.copy()
    for name in ('BUILD_SERVICE', *oidc):
        env.pop(name, None)
    return config, env


def configured_test_query(bazel, startup, workspace, mode, *arguments):
    config, env = test_query_options(mode)
    return subprocess.check_output([
        bazel, *startup, 'cquery', *config, '--package_path=%workspace%', '--nokeep_going', *arguments,
    ], cwd=workspace, env=env, text=True)


def launcher_change(head, affected_targets):
    affected = {re.sub(r'^@@?(?=//)', '', label) for label in Path(affected_targets).read_text().splitlines()}
    if not affected or '//...' in affected:
        return []
    commit = git('rev-parse', '--verify', '--end-of-options', f'{head}^{{commit}}').decode().strip()
    with tempfile.TemporaryDirectory(prefix='ci-launcher-') as directory:
        with configuration_checkout(commit, Path(directory)) as (workspace, bazel, startup):
            graph = configured_test_query(bazel, startup, workspace, 'larger',
                                          '--output=transitions', '--transitions=lite',
                                          'deps(//:ci_required_guards_test, 1)')
    for line in graph.splitlines():
        edge = re.match(r'\s+:run_under_(?:target|exec)_config#(.+)#\(', line)
        if edge and re.sub(r'^@@?(?=//)', '', edge[1]) in affected:
            return ['//...']
    return []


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


def shared(base, head, *, proof_mode=None):
    paths = changed(base, head)
    if CI_TOOLS in paths:
        # A change to the files that name the rows selects every target by itself, so HEAD's do.
        names = ci_tools_step_rows(head)
        if ci_tools_step_pins(base, names) == ci_tools_step_pins(head, names):
            paths.remove(CI_TOOLS)
    named = SHARED_FILES.copy()
    module = 'MODULE.bazel'
    if proof_mode:
        named.add(module)
    bazelisk = proof_mode != 'medium'
    if bazelisk:
        named.add('.bazeliskrc')
    if not (pending := {path for path in paths if path not in named and not path.startswith(SHARED_DIRECTORIES)}):
        return sorted(paths)
    named |= rc_configuration(base, bazelisk) | rc_configuration(head, bazelisk)
    if any(path == module or path.endswith('.MODULE.bazel') for path in pending):
        before, after = module_files(base), module_files(head)
        if (module in pending and module not in named and module in before and module in after
                and module_statements(before[module]) == module_statements(after[module])):
            paths.remove(module)
        # A module include counts whole: a test that reads one through @registry_head_bazel declares
        # MODULE.bazel alone (tools/moves/registry/BUILD.bazel).
        named |= before.keys() | after.keys()
    return sorted(path for path in paths if path in named or path.startswith(SHARED_DIRECTORIES))


def main():
    modes = {'shared': (shared, 2), 'launcher-change': (launcher_change, 2)}
    if len(sys.argv) < 2 or sys.argv[1] not in modes or len(sys.argv) != 2 + modes[sys.argv[1]][1]:
        sys.exit(__doc__.split('\n\n')[1])
    function, _ = modes[sys.argv[1]]
    try:
        lines = function(*sys.argv[2:])
    except CONFIG_ERRORS as error:
        print(f'Cannot follow shared Bazel inputs: {error}', file=sys.stderr)
        lines = ['//...']
    for line in lines:
        print(line)


if __name__ == '__main__':
    main()
