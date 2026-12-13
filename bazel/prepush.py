#!/usr/bin/env python3
"""Run H's shared CI components in the launcher's private worktree."""

import fcntl
import hashlib
import json
import os
from pathlib import Path
import shlex
import shutil
import signal
import subprocess
import sys

scratch, head, default_ref = sys.argv[1:]
scratch = Path(scratch)
workspace = scratch / 'worktrees/head'
cache = marker = evidence = None
active, runners, aggregated, aggregated_files = set(), set(), set(), set()
failed = incomplete = interrupted = recovery_needed = False
INPUTS = {'CI', 'CI_BASE_SHA', 'CI_COMPARISON_KIND', 'CI_TOOLS_MANIFEST', 'LEGION_BASE_SHA',
          'BASE', 'HEAD', 'NO_BASE_REASON', 'MIGRATION_BASE', 'DAEMON_API_CONTRACT_BASE',
          'BAZEL', 'BAZEL_DIFF', 'BAZELISK_HOME', 'BAZELISK_VERIFY_SHA256',
          'BUILD_WORKSPACE_DIRECTORY', 'BUILD_WORKING_DIRECTORY', 'LEGION_TEST_RUNTIME_ID',
          'LEGION_RUNNER_TOOLS', 'LEGION_SERVICE_IMAGES', 'LEGION_SERVICE_SETTINGS',
          'PREPUSH_BAZEL', 'PREPUSH_BAZEL_RC', 'PREPUSH_OUTPUT_BASE', 'PREPUSH_CACHE',
          'PREPUSH_EVIDENCE_DIR', 'LEGION_RUN_FUZZ_ITERS', 'LEGION_KEPT_PROPERTY_RUNS'}
env = {name: value for name, value in os.environ.items()
       if not name.startswith(('GITHUB_', 'ACTIONS_', 'RUNNER_', 'CI_LEG_', 'CI_LOCAL_')) and name not in INPUTS}
env.update(TMPDIR=str(scratch / 'tmp'), CI_TOOLS_MANIFEST=str(workspace / '.github/ci-tools.yaml'))


def say(text):
    print(f'prepush: {text}', file=sys.stderr, flush=True)


def missing(why):
    global incomplete
    incomplete = True
    say(f'INCOMPLETE: {why}')


def retain():
    try:
        (scratch / 'retain').touch()
    except OSError:
        pass


class Stopped(Exception):
    pass


def stop(_number, _frame):
    global interrupted
    interrupted = True
    retain()
    raise Stopped()


for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
    signal.signal(signum, stop)


def start(argv, output=None, runner=False, environment=None):
    process = subprocess.Popen([str(word) for word in argv], cwd=workspace, env=environment or env,
                               stdin=subprocess.DEVNULL, stdout=output or sys.stderr, stderr=sys.stderr,
                               start_new_session=True)
    active.add(process)
    if runner:
        runners.add(process)
    return process


def finish(process):
    global failed, recovery_needed
    status = process.wait()
    owned_runner = process in runners
    active.discard(process)
    runners.discard(process)
    if owned_runner and status == 1:
        failed = True
        try:
            recorded = any(path.is_file() and path.stat().st_size
                           for path in (scratch / 'groups').rglob('native-failures') if path not in aggregated)
        except OSError:
            recorded = False
        recovery_needed = recovery_needed or not recorded
    return status


def run(argv, output=None, environment=None):
    return finish(start(argv, output, environment=environment))


def end_children():
    for process in active:
        try:
            if process in runners:
                process.send_signal(signal.SIGTERM)
            else:
                os.killpg(process.pid, signal.SIGTERM)
        except ProcessLookupError:
            pass
    for process in list(active):
        if process in runners:
            finish(process)
            continue
        try:
            process.wait(timeout=1)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
        finish(process)


def aggregate():
    global failed
    if marker is None:
        return
    for path in sorted((scratch / 'groups').rglob('native-failures')):
        if path in aggregated or not path.is_file():
            continue
        info = path.stat()
        identity = (info.st_dev, info.st_ino)
        if identity in aggregated_files:
            aggregated.add(path)
            continue
        data = path.read_bytes()
        if data:
            failed = True
            with marker.open('ab', buffering=0) as target:
                if target.write(data) != len(data):
                    raise OSError('short native failure-marker append')
                os.fsync(target.fileno())
        aggregated.add(path)
        aggregated_files.add(identity)


def preserve_selection():
    source, target = scratch / 'select', evidence / 'select'
    if source.exists() and not target.exists():
        shutil.copytree(source, target)
    if not (evidence / 'head').exists():
        shutil.copy2(scratch / 'head', evidence / 'head')


def preserve_group(directory):
    groups = evidence / 'groups'
    groups.mkdir(exist_ok=True)
    target = groups / directory.name
    if not target.exists():
        temporary = groups / f'.{directory.name}.tmp'
        shutil.copytree(directory, temporary)
        os.rename(temporary, target)


def bootstrap():
    pins = b'\0'.join((workspace / path).read_bytes() for path in ('.bazelversion', '.github/ci-tools.yaml'))
    tool_root = cache / 'tools' / hashlib.sha256(pins).hexdigest() / f'{sys.platform}-{os.uname().machine}'
    exported = scratch / 'bootstrap-env'
    shell = '''source "$1" || exit 1
setup_bazel_install "$2" "$3" "$4" true true || exit $?
printf '%s\\0' "$PATH" "$BAZELISK_HOME" "$BAZELISK_VERIFY_SHA256" > "$5"
'''
    status = run(['bash', '-c', shell, 'prepush-bootstrap', workspace / '.github/actions/setup-bazel/bootstrap.sh',
                  workspace, tool_root / 'bin', tool_root / 'bazelisk', exported])
    if status:
        raise ValueError(f'Bazel preparation failed: setup_bazel_install exited {status}')
    values = exported.read_bytes().split(b'\0')
    if len(values) != 4 or values[-1]:
        raise ValueError('setup_bazel_install left no PATH, BAZELISK_HOME and BAZELISK_VERIFY_SHA256')
    env.update(zip(('PATH', 'BAZELISK_HOME', 'BAZELISK_VERIFY_SHA256'), map(os.fsdecode, values[:3])))
    env['BAZEL_DIFF'] = str(tool_root / 'bin/bazel-diff')
    return tool_root


def bazel_wrapper(tool_root):
    chmod = shutil.which('chmod')
    if chmod is None:
        raise ValueError('chmod is unavailable for the owned disk-cache reset')
    rc = scratch / 'cache.bazelrc'
    rc.write_text(''.join(f'common --{name}={shlex.quote(str(cache / directory))}\n'
                         for name, directory in (('disk_cache', 'disk-cache'), ('repository_cache', 'repository-cache'))))
    wrapper = scratch / 'bounded/bazel'
    wrapper.write_text('''#!/usr/bin/env python3
import os
from pathlib import Path
import shutil
import subprocess
import sys
''' + f'cache = Path({str(cache)!r})\nchmod = {os.path.abspath(chmod)!r}\n' + '''
args = sys.argv[1:]
commands = {'query', 'cquery', 'aquery', 'build', 'test', 'run', 'info', 'clean', 'mod', 'version', 'shutdown'}
index = next((i for i, word in enumerate(args) if word in commands), None)
if index is None:
    sys.exit('prepush: unsupported Bazel command plumbing')
startup = args[:index]
extra = ['--nosystem_rc', '--nohome_rc', '--bazelrc=' + os.environ['PREPUSH_BAZEL_RC']]
if '--batch' not in startup:
    extra.append('--batch')
if not any(word == '--output_base' or word.startswith('--output_base=') for word in startup):
    extra.append('--output_base=' + os.environ['PREPUSH_OUTPUT_BASE'])
bounded = os.path.realpath(os.path.dirname(__file__))
os.environ['PATH'] = os.pathsep.join(entry for entry in os.environ['PATH'].split(os.pathsep)
                                    if os.path.realpath(entry) != bounded)
owned = Path(__file__).resolve().parent.parent
if (owned / 'runtime-cache-ready').exists():
    binding = cache / 'runner-inputs'
    try:
        if cache.is_symlink():
            raise ValueError('the owned cache root must not be a symlink')
        try:
            previous = binding.read_text()
        except (OSError, UnicodeError):
            previous = None
        binding.unlink(missing_ok=True)
        if any(path.is_symlink() for path in (cache / 'disk-cache', cache / 'output-base')):
            raise ValueError('the owned result stores must not be symlinks')
        done = subprocess.run([owned / 'helpers/runtime-inputs', 'runner'], stdin=subprocess.DEVNULL,
                              stdout=subprocess.PIPE, text=True, check=True)
        lines = done.stdout.splitlines()
        values = dict(line.split('=', 1) for line in lines)
        names = ('LEGION_RUNNER_TOOLS', 'LEGION_SERVICE_IMAGES', 'LEGION_SERVICE_SETTINGS')
        if len(lines) != len(names) or set(values) != set(names) or not all(values.values()):
            raise ValueError('the runner input identity is incomplete')
        identity = values['LEGION_RUNNER_TOOLS'] + '\\n'
        if identity != previous:
            subprocess.run([os.environ['PREPUSH_BAZEL'], *extra, *startup, 'clean', '--expunge'],
                           stdin=subprocess.DEVNULL, check=True)
            disk_cache = cache / 'disk-cache'
            if disk_cache.exists():
                subprocess.run([chmod, '-R', 'u+w', disk_cache], stdin=subprocess.DEVNULL, check=True)
                shutil.rmtree(disk_cache)
        binding.write_text(identity)
    except Exception as error:
        print(f'prepush: INCOMPLETE: runner cache identity: {error}', file=sys.stderr, flush=True)
        sys.exit(70)
os.execv(os.environ['PREPUSH_BAZEL'], [os.environ['PREPUSH_BAZEL'], *extra, *args])
''')
    wrapper.chmod(0o700)
    env.update(BAZEL=str(wrapper), PREPUSH_BAZEL=str(tool_root / 'bin/bazel'), PREPUSH_BAZEL_RC=str(rc),
               PREPUSH_OUTPUT_BASE=str(cache / 'output-base'))
    env['PATH'] = str(wrapper.parent) + os.pathsep + env['PATH']


def stage_helpers(names):
    helpers = scratch / 'helpers'
    helpers.mkdir(exist_ok=True)
    if run([env['BAZEL'], 'build', '--config=ci', '--@rules_go//go/config:pure',
            *(f'//tools/bazelci/cmd/{name}' for name in names)]):
        raise ValueError('preparing H\'s helpers failed: bazel build')
    output = scratch / 'helper-path'
    with output.open('wb') as handle:
        if run([env['BAZEL'], 'info', '--config=ci', 'execution_root'], handle):
            raise ValueError('preparing H\'s helpers failed: bazel info')
    execution_root = Path(output.read_text().strip())
    for name in names:
        with output.open('wb') as handle:
            if run([env['BAZEL'], 'cquery', '--config=ci', '--@rules_go//go/config:pure',
                    '--output=files', f'//tools/bazelci/cmd/{name}'], handle):
                raise ValueError(f'preparing H\'s {name} failed: bazel cquery')
        source = execution_root / output.read_text().strip()
        if not source.is_file() or not os.access(source, os.X_OK):
            raise ValueError(f'preparing H\'s {name} failed: no executable at {source}')
        shutil.copy2(source, helpers / name)
    return helpers


def main():
    global cache, marker, evidence, runner_temp_lock
    cache = Path(os.environ.get('PREPUSH_CACHE') or (Path(os.environ.get('XDG_CACHE_HOME') or
                 str(Path.home() / '.cache')) / 'legion-prepush')).absolute()
    if cache.is_symlink():
        raise ValueError('the owned cache root must not be a symlink')
    marker = Path(os.environ.get('PREPUSH_FAILURE_MARKER') or scratch / 'native-failures').absolute()
    evidence = Path(os.environ.get('PREPUSH_EVIDENCE_DIR') or cache / 'evidence' / head / scratch.name).absolute()
    cache.mkdir(parents=True, exist_ok=True)
    runner_temp_lock = (cache / 'runner-temp.lock').open('a')
    try:
        fcntl.flock(runner_temp_lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        say(f'waiting for {cache / "runner-temp.lock"}, which another run of this cache holds')
        fcntl.flock(runner_temp_lock, fcntl.LOCK_EX)
    if any(path.is_symlink() for path in (cache / 'disk-cache', cache / 'output-base')):
        (cache / 'runner-inputs').unlink(missing_ok=True)
        raise ValueError('the owned result stores must not be symlinks')
    runner_temp = cache / 'runner-temp'
    if runner_temp.is_symlink():
        raise ValueError('the owned runner temporary directory must not be a symlink')
    if runner_temp.exists():
        shutil.rmtree(runner_temp)
    runner_temp.mkdir()
    env.update(RUNNER_TEMP=str(runner_temp), PREPUSH_CACHE=str(cache), CI_LEG_CONTEXT='local',
               CI_LOCAL_RUN_ID=scratch.name, CI_LOCAL_HEAD_SHA=head,
               CI_LOCAL_OUTPUT_BASE=str(cache / 'output-base'))
    evidence.mkdir(parents=True, exist_ok=False)
    select_dir = scratch / 'select'
    select_dir.mkdir()
    base_environment = select_dir / 'base.env'
    with (select_dir / 'base.txt').open('wb') as handle:
        status = run(['bash', workspace / '.github/scripts/edited-migrations-base.sh', '--local',
                      head, default_ref, base_environment], handle)
    if status not in (0, 3):
        raise ValueError(f'H\'s base writer failed (exit {status})')
    base = (select_dir / 'base.txt').read_text().strip()
    values = dict(line.split('=', 1) for line in base_environment.read_text().splitlines())
    if set(values) - {'LEGION_BASE_SHA', 'CI_COMPARISON_KIND'}:
        raise ValueError('the base writer exported an unsupported field')
    env.update(values)
    if status == 3:
        missing('no comparison base; the local route checks the incomparable impacted answer')
    elif values.get('LEGION_BASE_SHA') != base:
        raise ValueError('the base writer\'s output and exported base differ')
    tool_root = bootstrap()
    bazel_wrapper(tool_root)
    helpers = stage_helpers(('ci-executed',))
    execution = select_dir / 'execution.json'
    with execution.open('wb') as handle:
        if run([helpers / 'ci-executed', '--workspace', workspace], handle):
            raise ValueError('H\'s shared CI execution-input reader failed')
    impacted = select_dir / 'impacted.txt'
    if base:
        if run(['bash', workspace / '.github/scripts/ci-targets/impacted.sh', base, impacted],
               environment={**env, 'TMPDIR': str(scratch / 'worktrees')}):
            raise ValueError('H\'s impacted-set producer failed')
    else:
        impacted.write_text('//...\n')
    selection = runner_temp / 'ci-targets'
    selection.mkdir()
    shutil.copy2(select_dir / 'base.txt', selection / 'base.txt')
    chooser = ['python3', workspace / '.github/scripts/ci-targets/targets.py', 'select', '--route', 'local',
               '--execution', execution, '--impacted', impacted, '--out', selection]
    if base:
        chooser += ['--base', base]
    if run(chooser):
        raise ValueError('H\'s shared local selection did not complete')
    for path in selection.iterdir():
        if path.is_dir():
            shutil.copytree(path, select_dir / path.name)
        elif path.name != 'base.txt':
            shutil.copy2(path, select_dir / path.name)
    manifest = json.loads((selection / 'selection.json').read_text())
    entries = manifest.get('legs')
    if not isinstance(entries, dict) or not entries or not all(isinstance(legs, dict) and legs for legs in entries.values()):
        raise ValueError('the shared selection holds no leg entries')
    expected_parts = {f'{job}-{leg}.txt' for job, legs in entries.items() for leg in legs}
    if expected_parts != {path.name for path in (selection / 'parts').iterdir()}:
        raise ValueError('the selection manifest and part files name different legs')
    preserve_selection()
    native_helpers_staged = False
    number = 0
    for job, legs in manifest['legs'].items():
        for leg, entry in legs.items():
            if not entry['labels']:
                empty_directory = runner_temp / 'empty-parts' / f'{job}-{leg}'
                current = {**env, 'CI_LOCAL_LEG_DIR': str(empty_directory)}
                if run(['bash', workspace / '.github/scripts/ci-leg.sh', 'validate', job, leg], environment=current):
                    missing(f'{job} leg {leg}: empty selection validation failed')
                else:
                    shutil.copytree(empty_directory, evidence / 'empty-parts' / f'{job}-{leg}')
                continue
            number += 1
            directory = scratch / 'groups' / str(number)
            directory.mkdir()
            current = {**env, 'CI_LOCAL_LEG_DIR': str(directory)}
            command = ['bash', workspace / '.github/scripts/ci-leg.sh']
            say(f'group {number}: {job} leg {leg}: {len(entry["labels"])} target(s)')
            if run([*command, 'validate', job, leg], environment=current):
                missing(f'group {number}: selection validation failed')
                preserve_group(directory)
                continue
            if not native_helpers_staged:
                helpers = stage_helpers(('bazel-cache', 'runtime-inputs'))
                (scratch / 'runtime-cache-ready').touch()
                native_helpers_staged = True
            current['CI_LOCAL_VERDICT_READER'] = str(helpers / 'bazel-cache')
            ready = True
            for step in ('prepare', 'service'):
                if run([*command, step, job, leg], environment=current):
                    missing(f'group {number}: {step} did not complete; selected checks not run')
                    ready = False
                    break
            if ready:
                status = finish(start([*command, 'ordinary', job, leg], runner=True, environment=current))
                aggregate()
                try:
                    report = json.loads((directory / 'ordinary/verdict.json').read_text())
                    for target in report['targets']:
                        say(f"{target['label']}: {target['outcome']}; complete={target['complete']}; reasons={target['reasons']}")
                except (OSError, ValueError, KeyError, TypeError):
                    pass
                if status not in (0, 1):
                    missing(f'group {number}: ordinary execution ended incomplete (exit {status})')
                say(f'group {number}: {"FAIL" if status == 1 else "PASS" if status == 0 else "INCOMPLETE"}')
            preserve_group(directory)
    if number == 0:
        say('no quality-tagged test of the shared selection runs on this commit')
    # Only the final timing authorization can enable this command in source.
    graph_entry = workspace / '.github/scripts/graph-checks.sh'
    if graph_entry.is_file():
        missing('.github/scripts/graph-checks.sh: not run; the shared 215-second timing gate is not authorized')


try:
    main()
except Stopped:
    missing('interrupted; no new check verdict issued')
except Exception as error:
    missing(f'{type(error).__name__}: {error}')
finally:
    for signum in (signal.SIGTERM, signal.SIGINT, signal.SIGHUP):
        signal.signal(signum, signal.SIG_IGN)
    end_children()
    try:
        aggregate()
        if not interrupted and not recovery_needed:
            (scratch / 'aggregation-complete').touch()
    except OSError as error:
        retain()
        missing(f'native failure aggregation failed: {error}')
    if evidence is not None:
        try:
            evidence.mkdir(parents=True, exist_ok=True)
            preserve_selection()
            for directory in sorted((scratch / 'groups').iterdir()):
                if directory.is_dir():
                    preserve_group(directory)
        except OSError as error:
            retain()
            missing(f'native evidence could not be retained: {error}; left {scratch}')
        say(f'native evidence: {evidence}')
if failed or not interrupted:
    say('FAIL' if failed else 'INCOMPLETE' if incomplete else 'PASS')
sys.exit(1 if failed else 3 if incomplete or interrupted else 0)
