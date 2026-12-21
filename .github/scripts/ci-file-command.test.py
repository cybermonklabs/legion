#!/usr/bin/env python3
"""Run the real step bodies against local tools; parse their files as the Linux runner does."""
import hashlib
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

import yaml

ROOT = Path(__file__).resolve().parents[2]
HELPER = ROOT / '.github/scripts/ci-file-command.sh'
HEX = '0123456789abcdef0123456789abcdef'
DELIM = 'ghadelimiter_' + HEX
FAILURES = []


def check(label, condition, detail=''):
    print(f"{'PASS' if condition else 'FAIL'}: {label}{': ' + detail if detail else ''}", flush=True)
    if not condition:
        FAILURES.append(label)


def env_records(path):
    # actions/runner src/Runner.Worker/FileCommandManager.cs:369,382-445,462-494.
    # On Linux ReadLine ends only at LF; CR stays in the value. Heredocs omit the
    # last value line's LF, not all trailing LFs. Earlier pairs survive a later error.
    text = path.read_bytes().decode('utf-8-sig') if path.exists() else ''
    index = 0
    records = []

    def line():
        nonlocal index
        if index >= len(text):
            return None, None
        start = index
        end = text.find('\n', index)
        if end < 0:
            index = len(text)
            return text[start:], None
        index = end + 1
        return text[start:end], '\n'

    while True:
        row, _ = line()
        if row is None:
            return records, None
        if not row:
            continue
        eq, hd = row.find('='), row.find('<<')
        if eq >= 0 and (hd < 0 or eq < hd):
            name, value = row.split('=', 1)
            form = 'line'
        elif hd >= 0 and (eq < 0 or hd < eq):
            name, delimiter = row.split('<<', 1)
            if not name or not delimiter:
                return records, 'invalid name or delimiter'
            start = end = index
            value_line, newline = line()
            while value_line != delimiter:
                if value_line is None or newline is None:
                    return records, 'missing delimiter or newline'
                end = index - len(newline)
                value_line, newline = line()
            value = text[start:end] if end > start else ''
            form = 'heredoc'
        else:
            return records, 'invalid format'
        # SetEnvFileCommand:169-195,215-218 blocks only NODE_OPTIONS.
        if name.lower() != 'node_options':
            records.append((name, value, form))


def path_records(path):
    # AddPathFileCommand:138-153 uses File.ReadAllLines (.NET StreamReader:
    # LF, CRLF and lone CR), ignores empty lines, and moves duplicates last.
    result = []
    if path.exists():
        for value in re.split(r'\r\n|\r|\n', path.read_bytes().decode('utf-8-sig')):
            if value:
                if value in result:
                    result.remove(value)
                result.append(value)
    return result


def put(path, text, executable=False):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    if executable:
        path.chmod(0o755)


def call(shell, body, directory, env, stdin=None):
    script = directory / 'step.sh'
    put(script, body)
    if shell == 'default':
        command = ['bash', '-e', str(script)]
    elif shell == 'bash':
        command = ['bash', '--noprofile', '--norc', '-e', '-o', 'pipefail', str(script)]
    else:
        command = [shell, '-e', str(script)]
    return subprocess.run(command, cwd=directory, env=env, input=stdin,
                          text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=15)


def entropy_tests(work):
    for shell in ('default', 'dash'):
        directory = work / ('entropy-' + shell)
        directory.mkdir()
        bins = directory / 'bin'
        put(bins / 'od', '#!/bin/sh\nprintf " 01 23 45 67 89 ab cd ef 01 23 45 67 89 ab cd ef\\n"\nexit 7\n', True)
        env_file = directory / 'env'
        env_file.write_bytes(b'')
        env = {'PATH': f'{bins}:/usr/bin:/bin', 'GITHUB_ENV': str(env_file), 'HELPER': str(HELPER)}
        result = call(shell, '. "$HELPER"\nci_file_env VALUE payload', directory, env)
        check(f'{shell} refuses failed entropy with valid output',
              result.returncode != 0 and '/dev/urandom' in result.stderr and not env_file.read_bytes(),
              f'exit={result.returncode}')
        # Control: a record function that pipes od into tr with no pipefail takes tr's success
        # despite od's failure, and writes.
        control = '''. "$HELPER"
_ci_file_env_record() (
    hex=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \\n') || return 1
    delimiter=ghadelimiter_$hex
    printf '%s<<%s\\n%s\\n%s\\n' "$1" "$delimiter" "$2" "$delimiter"
)
ci_file_env VALUE payload
'''
        env_file.write_bytes(b'')
        result = call(shell, control, directory, env)
        check(f'{shell} control without od\'s status writes',
              result.returncode == 0 and env_file.read_bytes() == f'VALUE<<{DELIM}\npayload\n{DELIM}\n'.encode(),
              f'exit={result.returncode}')


def unit_tests(work):
    for shell in ('bash', 'dash'):
        directory = work / ('unit-' + shell)
        directory.mkdir()
        bins = directory / 'bin'
        put(bins / 'od', '#!/bin/sh\nprintf " 01 23 45 67 89 ab cd ef 01 23 45 67 89 ab cd ef\\n"\n', True)
        env = {'PATH': f'{bins}:/usr/bin:/bin', 'GITHUB_ENV': str(directory / 'env'),
               'GITHUB_PATH': str(directory / 'path'), 'HELPER': str(HELPER)}

        def run(body, value='', names=None, input_text=None, source=True):
            for file in ('env', 'path'):
                (directory / file).write_bytes(b'')
            invocation = ('. "$HELPER"\n' if source else '') + body
            return call(shell, invocation, directory,
                        {**env, 'VALUE': value, **(names or {})}, input_text)

        for value in ('plain=% $`\\', 'one\nBASH_ENV=/planted\nlast\n', ''):
            result = run('ci_file_env VALUE "$VALUE"', value)
            expected = f'VALUE<<{DELIM}\n{value}\n{DELIM}\n'.encode()
            check(f'{shell} exact bytes {value!r}', result.returncode == 0 and
                  (directory / 'env').read_bytes() == expected, f'exit={result.returncode}')
            records, error = env_records(directory / 'env')
            check(f'{shell} runner preserves {value!r}', error is None and records == [('VALUE', value, 'heredoc')])
            # Control: a printf in place of the helper writes NAME=value, not the helper's bytes.
            result = run('printf "VALUE=%s\\n" "$VALUE" >> "$GITHUB_ENV"', value, source=False)
            check(f'{shell} exact-byte control {value!r}', result.returncode == 0 and
                  (directory / 'env').read_bytes() != expected, f'exit={result.returncode}')

        bad = [
            ('delimiter', 'ci_file_env VALUE "$VALUE"', f'x\n{DELIM}\nBASH_ENV=/planted\nX<<{DELIM}\nx', {}, 'delimiter'),
            ('LF name', 'ci_file_env "$NAME" x', '', {'NAME': 'X\nBASH_ENV'}, 'name'),
            ('CR name', 'ci_file_env "$NAME" x', '', {'NAME': 'X\rY'}, 'name'),
            ('invalid name', 'ci_file_env "9X" x', '', {}, 'name'),
            ('LF path', 'ci_file_path "$VALUE"', '/safe\n/planted', {}, 'line break'),
            ('CR path', 'ci_file_path "$VALUE"', '/safe\r/planted', {}, 'line break'),
            ('unset env', 'unset GITHUB_ENV; ci_file_env VALUE x', '', {}, 'GITHUB_ENV'),
            ('unset path', 'unset GITHUB_PATH; ci_file_path /safe', '', {}, 'GITHUB_PATH'),
        ]
        for label, body, value, extra, fault in bad:
            result = run(body, value, extra)
            check(f'{shell} refuses {label}', result.returncode != 0 and fault in result.stderr and
                  not (directory / 'env').read_bytes() and not (directory / 'path').read_bytes(),
                  f'exit={result.returncode}')
            # The unvalidated writer accepts each of the same arguments, including
            # the unset file destination replaced by /dev/null.
            control = body.replace('ci_file_env', 'bare_env').replace('ci_file_path', 'bare_path')
            result = run('bare_env() { printf "%s=%s\\n" "$1" "$2" >> "${GITHUB_ENV:-/dev/null}"; }; '
                         'bare_path() { printf "%s\\n" "$1" >> "${GITHUB_PATH:-/dev/null}"; };\n' + control,
                         value, extra, source=False)
            check(f'{shell} refusal control {label}', result.returncode == 0, f'exit={result.returncode}')

        for label, data, good in [
            ('valid lines', 'A=/one\nB=x=y\n', True),
            ('unknown name', 'A=/one\nB=x\nBASH_ENV=/planted\n', False),
            ('duplicate name', 'A=/one\nA=/planted\nB=x\n', False),
            ('missing name', 'A=/one\n', False),
            ('broken value', 'A=/one\n/planted\nB=x\n', False),
        ]:
            result = run('ci_file_env_lines A B', input_text=data)
            records, error = env_records(directory / 'env')
            ok = result.returncode == 0 and error is None and [(n, v) for n, v, _ in records] == [('A', '/one'), ('B', 'x=y')]
            if not good:
                ok = result.returncode != 0 and not (directory / 'env').read_bytes()
            check(f'{shell} {label}', ok, f'exit={result.returncode}')
            result = run('cat >> "$GITHUB_ENV"', input_text=data, source=False)
            check(f'{shell} lines control {label}', result.returncode == 0 and
                  (directory / 'env').read_bytes() == data.encode(), f'exit={result.returncode}')

        result = run('ci_file_path /one; ci_file_path /two')
        check(f'{shell} valid paths', result.returncode == 0 and path_records(directory / 'path') == ['/one', '/two'])
        result = run('PATH=/usr/bin:/bin; ci_file_env VALUE one; ci_file_env VALUE two')
        headers = re.findall(rb'VALUE<<(ghadelimiter_[0-9a-f]{32})\n', (directory / 'env').read_bytes())
        check(f'{shell} fresh random delimiter for each write',
              result.returncode == 0 and len(headers) == 2 and headers[0] != headers[1])


# Each row names one file-command write: its file, its real run step (for a script, the
# subcommand that names it, or none), the write as its function and the first argument of each
# call of it in the step, the value source to plant, and the kind of value it writes.
ROWS = [
    ('actions/install-changie/action.yml', 'Install changie', ('ci_file_path',), 'temp', 'path'),
    ('actions/install-crane/action.yml', 'Install crane', ('ci_file_path',), 'temp', 'path'),
    ('actions/install-elan/action.yml', 'Install elan', ('ci_file_env', 'ELAN_HOME'), 'temp', 'env'),
    ('actions/install-elan/action.yml', 'Install elan', ('ci_file_path',), 'temp', 'path'),
    ('actions/install-gotestsum/action.yml', 'Install gotestsum', ('ci_file_path',), 'temp', 'path'),
    ('actions/install-helm/action.yml', 'Install helm', ('ci_file_path',), 'temp', 'path'),
    ('actions/install-jj/action.yml', "Install the worker image's jj", ('ci_file_path',), 'home', 'path'),
    ('actions/install-model-tools/action.yml', 'Install pinned model tools',
     ('ci_file_env_lines', '"${names[@]}"'), 'temp', 'env'),
    ('actions/install-model-tools/action.yml', 'Install pinned model tools', ('ci_file_path',), 'model-path', 'path'),
    ('actions/install-omp/action.yml', 'Install the pinned Oh My Pi', ('ci_file_env', 'LEGION_TEST_OMP'),
     'temp', 'checksum'),
    ('actions/install-pulumi/action.yml', 'Install the Pulumi CLI', ('ci_file_path',), 'temp', 'path'),
    ('actions/install-strace/action.yml', 'Install or verify the recorder', ('ci_file_env', '"$name"'),
     'strace-env', 'strace'),
    ('actions/install-strace/action.yml', 'Install or verify the recorder', ('ci_file_path',), 'strace-path', 'path'),
    ('actions/install-uv/action.yml', "Install the worker image's uv", ('ci_file_env', 'LEGION_TEST_UV'), 'temp', 'env'),
    ('actions/setup-bazel/action.yml', 'Install bazelisk and the Bazel .bazelversion names',
     ('ci_file_env', 'BAZELISK_HOME', 'BAZELISK_VERIFY_SHA256'), 'temp', 'env'),
    ('actions/setup-bazel/action.yml', 'Install bazelisk and the Bazel .bazelversion names', ('ci_file_path',),
     'temp', 'path'),
    ('actions/setup-bazel/action.yml', "Export the host go's caches and root for Bazel's no-sandbox tests",
     ('ci_file_env', 'GOCACHE', 'GOMODCACHE', 'GOROOT'), 'go', 'env'),
    ('actions/setup-bazel/action.yml', "Allow linux-sandbox's user namespaces",
     ('ci_file_env_lines', 'LEGION_TEST_DOCKER_HOST'), 'docker', 'env'),
    ('actions/setup-bazel/action.yml', 'Record runner and service input identities',
     ('ci_file_env_lines', 'LEGION_RUNNER_TOOLS'), 'runtime', 'env'),
    ('workflows/ci.yaml', "Write the build graph for this leg's tests that read it",
     ('ci_file_env_lines', 'CI_SIZE_GRAPH'), 'graph', 'env'),
    ('workflows/ci.yaml', 'Point the darwin vet at its build cache', ('ci_file_env', 'LEGION_DARWIN_VET_GOCACHE'),
     'temp', 'env'),
    ('workflows/ci.yaml', 'Resolve the earlier Dispatch builds', ('ci_file_env', 'DISPATCH_BUILD_CACHE'), 'temp', 'env'),
    ('workflows/ci.yaml', 'Hand the live tests the docker provider plugin', ('ci_file_env', 'ENVOY_INFRA_DOCKER_PLUGIN'),
     'expression', 'env'),
    ('workflows/dispatch-browser.yaml', 'Declare the browser runtime inputs',
     ('ci_file_env_lines', 'LEGION_SERVICE_IMAGES'), 'runtime', 'env'),
    ('workflows/dispatch-unit-repeat.yaml', 'Start PostgreSQL for the harness rows that need a database',
     ('ci_file_env', 'LEGION_TEST_PG_DSN'), 'fixed', 'fixed'),
    ('workflows/release-envoy-infra.yaml', "Derive the plugin's download URL", ('ci_file_env', 'PLUGIN_DOWNLOAD_URL'),
     'repo', 'env'),
    ('workflows/worker-image.yaml', 'Derive the image repository', ('ci_file_env', 'IMAGE'), 'repo', 'env'),
    ('scripts/ci-tools-proof.sh', 'shorten-ladder', ('ci_file_path',), 'temp', 'path'),
    ('scripts/ci-tools-proof.sh', 'start-fault', ('ci_file_env', '"${line%%=*}"'), 'port', 'env'),
    ('scripts/dispatch-e2e-prepare.sh', None, ('ci_file_env', 'DISPATCH_E2E_PG_IMAGE'), 'fixed', 'fixed'),
]

# A fixed row's value is the literal its source assigns, read from that source.
FIXED_VALUES = {
    'workflows/dispatch-unit-repeat.yaml': r"^\s*LEGION_TEST_PG_DSN='([^']+)'$",
    'scripts/dispatch-e2e-prepare.sh': r'^readonly pg_image=(\S+)$',
}

# The shell call() runs a step's body with, by the step's shell: a body runs with that shell's
# options, not a template's log prelude. A step with no shell runs as the runner runs it.
RUNNER_SHELLS = {
    'bash': 'bash',
    'sh': 'sh',
    'bash -e {0}': 'default',
    'bash --noprofile --norc -e -o pipefail {0}': 'bash',
    'sh -e {0}': 'sh',
}
TEMPLATE_SHELLS = {'t-default': 'default', 't-bash': 'bash', 't-bash-shared': 'bash', 't-sh': 'sh'}


def run_shells():
    """The runner's shells and each template's text in ci-log-templates.txt, mapped to the shell
    call() runs its step with."""
    shells = dict(RUNNER_SHELLS)
    for line in (ROOT / '.github/scripts/ci-log-templates.txt').read_text().splitlines():
        if line and not line.startswith('#'):
            name, text = line.split(' ', 1)
            shells[text] = TEMPLATE_SHELLS[name]
    return shells


RUN_SHELLS = run_shells()


def row_label(file, step, write):
    named = f'.github/{file} "{step}"' if step else f'.github/{file}'
    return f'{named} {" ".join(write)}'


def steps(text):
    document = yaml.safe_load(text) or {}
    result = []
    for job, holder in list((document.get('jobs') or {}).items()) + [('composite', document.get('runs') or {})]:
        if not isinstance(holder, dict):
            continue
        for step in holder.get('steps') or []:
            if 'run' in step:
                configured = (step.get('shell') or (holder.get('defaults') or {}).get('run', {}).get('shell')
                              or (document.get('defaults') or {}).get('run', {}).get('shell'))
                name = step.get('name') or step.get('id')
                if configured is None:
                    mode = 'sh' if holder.get('container') else 'default'
                else:
                    mode = RUN_SHELLS.get(configured)
                result.append((job, name, step['run'], mode, step.get('env') or {}))
    return result


def setup(directory, source, plant_source, naive=False):
    directory.mkdir()
    repo, bins = directory / 'repo', directory / 'bin'
    scripts = repo / '.github/scripts'
    scripts.mkdir(parents=True)
    injected = str(directory / 'planted')
    for folder in ('home', 'temp', 'exec', 'repo/node_modules', 'repo/packages/contracts', 'repo/packages/dispatch', 'repo/docs/site'):
        (directory / folder).mkdir(parents=True, exist_ok=True)
    env = {'PATH': f'{bins}:/usr/bin:/bin', 'HOME': str(directory / 'home'),
           'RUNNER_TEMP': str(directory / 'temp'), 'GITHUB_WORKSPACE': str(repo),
           'GITHUB_ENV': str(directory / 'env'), 'GITHUB_PATH': str(directory / 'path'),
           'GITHUB_OUTPUT': str(directory / 'output'), 'MODEL_TOOLS_JAVA': 'true',
           'CACHE_HIT': 'true', 'EXPORT_GO_ENV': 'true', 'WITH_BAZEL_DIFF': 'false', 'TEST_DOCKER': 'true',
           'STANDIN_PLANT': injected, 'STANDIN_SOURCE': plant_source, 'STANDIN_EXEC': str(directory / 'exec')}
    # LF is legal in filesystem names; installer stdout is a separate boundary.
    if plant_source in ('temp', 'model-path'):
        name = 'QUINT' if plant_source == 'model-path' else 'BASH_ENV'
        env['RUNNER_TEMP'] += '\n' + name + '=' + injected
    if plant_source == 'home':
        env['HOME'] += '\nBASH_ENV=' + injected
    Path(env['RUNNER_TEMP']).mkdir(parents=True, exist_ok=True)
    Path(env['HOME']).mkdir(parents=True, exist_ok=True)
    for name in ('env', 'path', 'output'):
        (directory / name).write_text('')
    shutil.copyfile(ROOT / '.github/scripts/ci-log-guard.sh', scripts / 'ci-log-guard.sh')
    for name in ('ci-log-command.sh', 'ci-log-command'):
        shutil.copy(ROOT / '.github/scripts' / name, scripts / name)
    shutil.copyfile(HELPER, scripts / HELPER.name)
    if naive:
        put(scripts / HELPER.name, 'ci_file_env() { printf "%s=%s\\n" "$1" "$2" >> "$GITHUB_ENV"; }\n'
            'ci_file_path() { printf "%s\\n" "$1" >> "$GITHUB_PATH"; }\n'
            'ci_file_command_read() { cat; }\nci_file_env_lines() { cat >> "$GITHUB_ENV"; }\n')
    tool = '#!/bin/sh\nexit 0\n'
    archive = directory / 'tools.tar.gz'
    payload = directory / 'payload'
    for name in ('crane', 'gotestsum', 'changie', 'linux-amd64/helm', 'pulumi/pulumi', 'omp/bin/omp'):
        put(payload / name, tool, True)
    subprocess.run(['tar', '-czf', str(archive), '-C', str(payload), 'crane', 'gotestsum', 'changie', 'linux-amd64', 'pulumi', 'omp'], check=True)
    env['STANDIN_ARCHIVE'] = str(archive)
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    put(repo / 'packages/daemon/docker/worker.Dockerfile', 'ARG OMP_SHA256=' + digest + '\n')
    put(repo / '.omp-pin', 'github:example/omp@1.0.0\n')
    put(repo / '.bazelversion', '1\n')
    put(scripts / 'ci-tools.sh', '''ci_tools_field() { case "$2" in version) echo 1;; primary) echo https://example.invalid/tools.tar.gz;; esac; }
ci_tools_digest() { printf '%064d\\n' 0; }
ci_tools_fetch() { case "$1" in jj|uv|bazel*) printf '#!/bin/sh\\nexit 0\\n' > "$2";; *) cp "$STANDIN_ARCHIVE" "$2";; esac; }
''')
    put(scripts / 'repo-paths.sh', '#!/bin/sh\necho https://example.invalid/repository\n[ "$STANDIN_SOURCE" != repo ] || printf "BASH_ENV=%s\\n" "$STANDIN_PLANT"\n', True)
    put(scripts / 'ci-graph.sh', '#!/bin/sh\n[ "$1" = --env ] || exit 0\nprintf "CI_SIZE_GRAPH=%s\\nCI_SIZE_TREE_DIGEST=tree\\nCI_SIZE_INPUT_DIGEST=input\\n" "$2"\n[ "$STANDIN_SOURCE" != graph ] || printf "BASH_ENV=%s\\n" "$STANDIN_PLANT"\n', True)
    put(repo / 'packages/envoy/scripts/dispatch-build-prepare.sh', '#!/bin/sh\necho resolved\n', True)
    for name in ('sudo', 'unshare', 'psql', 'bun', 'bunx', 'docker'):
        put(bins / name, tool, True)
    put(bins / 'curl', '#!/bin/sh\nwhile [ "$#" -gt 0 ]; do if [ "$1" = -o ]; then cp "$STANDIN_ARCHIVE" "$2"; exit; fi; shift; done\necho curl-test\n', True)
    put(bins / 'go', '#!/bin/sh\necho /go/cache\n[ "$STANDIN_SOURCE" != go ] || printf "BASH_ENV=%s\\n" "$STANDIN_PLANT"\n', True)
    put(bins / 'bazel', '#!/bin/sh\ncase "$1" in info) echo "$STANDIN_EXEC";; cquery) echo runtime-inputs;; esac\n', True)
    put(directory / 'exec/runtime-inputs', '''#!/bin/sh
if [ "$1" = runner ]; then echo LEGION_RUNNER_TOOLS=v1:sha256:tools; fi
echo LEGION_SERVICE_IMAGES=v1:sha256:images
echo LEGION_SERVICE_SETTINGS=v1:sha256:settings
[ "$STANDIN_SOURCE" != runtime ] || printf 'BASH_ENV=%s\n' "$STANDIN_PLANT"
''', True)
    for file, text in source.items():
        put(repo / '.github' / file, text, file.endswith('.sh'))
    for action in ('install-elan', 'install-model-tools', 'install-strace', 'setup-bazel'):
        action_dir = repo / '.github/actions' / action
        if action == 'install-model-tools':
            install = '''#!/bin/sh
if [ "$1" = --java ]; then shift; fi
printf 'QUINT=%s/quint/quint\nQUINT_VERSION=1\nQUINT_HOME=%s/home\nQUINT_EVALUATOR_VERSION=1\nJAVA_HOME=%s/java\nAPALACHE_VERSION=1\n' "$1" "$1" "$1"
'''
        elif action == 'install-strace':
            install = '''#!/bin/sh
if [ "$1" = --check ]; then shift; fi
printf 'LEGION_PREPUSH_STRACE=%s/bin/strace\nLEGION_PREPUSH_STRACE_SHA256=digest\n' "$1"
if [ "$STANDIN_SOURCE" = strace-env ] || [ "$STANDIN_SOURCE" = strace-path ]; then
    printf 'LEGION_PREPUSH_STRACE=%s/bin/strace\n' "$STANDIN_PLANT"
fi
'''
        else:
            install = tool
        put(action_dir / 'install.sh', install, True)
        for name in ('home-rc.sh', 'sandbox-rc.sh'):
            put(action_dir / name, tool, True)
        put(action_dir / 'test-docker.sh', '#!/bin/sh\necho LEGION_TEST_DOCKER_HOST=unix:///socket\necho LEGION_TEST_NET_CGROUP=/group/tests\n[ "$STANDIN_SOURCE" != docker ] || printf "BASH_ENV=%s\\n" "$STANDIN_PLANT"\n', True)
    put(scripts / 'ci-fault-proxy.py', 'import os,sys\nfrom pathlib import Path\nPath(sys.argv[sys.argv.index("--port-file")+1]).write_text("1234\\nBASH_ENV="+os.environ["STANDIN_PLANT"]+"\\n")\n')
    put(directory / 'selection.json', '{"legs":{"test-x86_64":{"1":{"playwright":false,"dispatch_host":true,"docs_chromium":false}}}}')
    return repo, env, injected


def integration_tests(work):
    for number, (file, step_name, write, via, kind) in enumerate(ROWS, 1):
        label = row_label(file, step_name, write)
        text = (ROOT / '.github' / file).read_text()
        is_yaml = file.endswith(('.yaml', '.yml'))
        step_env = {}
        if is_yaml:
            step = next((s for s in steps(text) if s[1] == step_name), None)
            if not step:
                check(label, False, f'no real step named {step_name}')
                continue
            _, _, body, shell, step_env = step
            source = {}
        else:
            source = {file: text}
            if file == 'scripts/ci-tools-proof.sh':
                # The script runs from tool-fallback.yaml's real command text.
                fallback = (ROOT / '.github/workflows/tool-fallback.yaml').read_text()
                body, shell = next(s for s in steps(fallback) if f'ci-tools-proof.sh {step_name}' in s[2])[2:4]
            else:
                body, shell = f'bash .github/{file} ../selection.json test-x86_64 1', 'bash'
        if shell is None:
            raise AssertionError(f'{label}: its step runs under a shell this test cannot run')
        if '${{' in body:
            raise AssertionError(f'{label}: unexpanded expression in real step')
        if kind == 'fixed':
            value = re.search(FIXED_VALUES[file], text, re.M)
            if not value:
                raise AssertionError(f'{label}: its source assigns no literal value')
            expected = {write[1]: value[1]}
        variants = ('clean', 'head') if kind in ('fixed', 'checksum') else ('clean', 'head', 'helper-removed')
        for variant in variants:
            directory = work / f'{number}-{variant}'
            repo, env, injected = setup(directory, source, 'clean' if variant == 'clean' else via, variant == 'helper-removed')
            if file.startswith('actions/'):
                action = repo / '.github' / file
                action.parent.mkdir(parents=True, exist_ok=True)
                env['GITHUB_ACTION_PATH'] = str(action.parent)
            if via == 'expression':
                expression = '/tarball' if variant == 'clean' else '/tarball\nBASH_ENV=' + injected
                token = '${{ steps.docker-plugin.outputs.tarball }}'
                bindings = {name: expression for name, value in step_env.items() if value == token}
                if not bindings:
                    raise AssertionError(f'{label}: no step env binding for tarball output')
                env.update(bindings)
            result = call(shell, body, repo, env)
            records, error = env_records(directory / 'env')
            values = {name: value for name, value, _ in records}
            paths = path_records(directory / 'path')
            if kind == 'path':
                active = any(injected in path for path in paths)
            elif kind == 'fixed':
                active = False
            else:
                key = 'LEGION_PREPUSH_STRACE' if kind == 'strace' else 'BASH_ENV'
                active = values.get(key, '').startswith(injected)
            if variant == 'clean':
                good = result.returncode == 0 and error is None and bool(records or paths)
                good = good and all(form == 'heredoc' for _, _, form in records)
                detail = f'exit={result.returncode}, env_names={list(values)!r}, paths={paths!r}'
            elif kind == 'fixed':
                good = result.returncode == 0 and error is None and values == expected
                if variant == 'head':
                    good = good and all(form == 'heredoc' for _, _, form in records)
                detail = f'exit={result.returncode}, parsed={values!r}; injection control not applicable: literal value'
            elif kind == 'checksum':
                good = result.returncode != 0 and not active and not records and 'sha256' in result.stderr
                detail = f'exit={result.returncode}, planted={int(active)}; the checksum check refuses before the write'
            else:
                good = not active if variant == 'head' else active
                detail = f'exit={result.returncode}, planted={int(active)}, parser_error={error!r}'
            check(f'{label} {variant}', good, detail)
            if not good:
                print(result.stderr[-2500:], flush=True)


def coverage():
    # Source coverage complements execution: every write in a workflow or action step must be one a
    # row names, so a write the rows do not name fails even in a step a row runs.
    writer = re.compile(r'\b(ci_file_(?:env(?:_lines)?|path))\s+([^\s|;]+)|(?:>>|tee\s+-a).*GITHUB_(?:ENV|PATH)')
    expected = {}
    for file, step, (function, *arguments), _, _ in ROWS:
        if file.endswith(('.yml', '.yaml')):
            key = file, step, function
            expected[key] = expected.get(key, ()) + tuple(arguments)
    observed = {}
    for path in sorted((ROOT / '.github/workflows').glob('*.y*ml')) + sorted((ROOT / '.github/actions').glob('**/action.y*ml')):
        rel = path.relative_to(ROOT / '.github').as_posix()
        text = path.read_text()
        raw_lines = text.splitlines()
        seen = set()
        for _, step, body, _, _ in steps(text):
            # A YAML alias repeats its anchor's step, and the anchor's writes are counted once.
            if (step, body) in seen:
                continue
            seen.add((step, body))
            for line in body.splitlines():
                if line.lstrip().startswith('#'):
                    continue
                match = writer.search(line)
                if not match:
                    continue
                line_no = next(i for i, raw in enumerate(raw_lines, 1) if raw.strip().endswith(line.strip()))
                function, argument = match.groups()
                key = rel, step, function
                arguments = expected.get(key)
                good = arguments is not None and (function == 'ci_file_path' or argument in arguments)
                check(f'coverage .github/{rel}:{line_no}', good)
                observed.setdefault(key, []).append(argument)
    for key, arguments in expected.items():
        count = len(arguments) or 1
        check(f'coverage writer count {key}', len(observed.get(key, [])) == count)


def main():
    with tempfile.TemporaryDirectory(prefix='ci-file-command.', dir=os.environ.get('TEST_TMPDIR')) as temp:
        work = Path(temp)
        entropy_tests(work)
        unit_tests(work)
        integration_tests(work)
    coverage()
    print(f'Results: {len(FAILURES)} failed', flush=True)
    return bool(FAILURES)


if __name__ == '__main__':
    raise SystemExit(main())
