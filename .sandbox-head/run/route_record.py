#!/usr/bin/env python3
import argparse
import hashlib
import json
import os
from pathlib import Path
import signal
import shutil
import subprocess
import sys
import time

from payload import ARMS, LABELS, manifest, require

CHECKOUT = '7408977e74e13f28dd4d0a91dcbd344fe0127979'
TREES = {'E': '9d2e324df49d5ed45cd7bbdacc2a657bd454aade'}
PATCHES = {}
SANDBOX = '/mnt/legion-bazel-sandbox'
OUTER_SECONDS = 7200
BRANCH = 'scratch/infra-7828-sandbox-head/7408977e'
WORKFLOW = '.github/workflows/sandbox-head.yaml'
PAYLOAD_PATH = '.sandbox-head/run'
EXPECTED_INPUTS = {'source-identity.json', 'payload.py', 'declaration_reference.py',
                   'proof.sh', 'route_record.py', 'preflight.py'}
RETAINED_INPUTS = EXPECTED_INPUTS | {'local-request.json', 'local-input-pins.json', 'workflow.prepared.yaml'}

SERVICES = {'E': ['//bazel/postgres:server']}
FILTERS = {'E': None}
ARM_STAGES = {'E': ('reset', 'tree', 'tree-identity', 'source-contract', 'declarations', 'validate-route')}


def matches(path, pin):
    return (path.is_file() and path.stat().st_size == pin['bytes'] and
            hashlib.sha256(path.read_bytes()).hexdigest() == pin['sha256'])


def source_identity(payload):
    identity = json.loads((payload / 'source-identity.json').read_text())
    require(identity['checkout'] == CHECKOUT and identity['trees'] == TREES and identity['patches'] == PATCHES,
            'source checkout, an arm tree or a patch identity changed')
    require(identity['branch'] == BRANCH and identity['workflow_path'] == WORKFLOW and
            identity['payload_path'] == PAYLOAD_PATH and 'authority' not in identity, 'source route identity changed or private authority included')
    for name, pin in PATCHES.items():
        require(matches(payload / name, pin), 'patch bytes differ: ' + name)
    return identity


def validate(request, payload):
    require(request['runnable'] is True and request['executable'] is True and request['execution_authorized'] is True,
            'execution authorization differs from the requested use')
    require('authority' not in request, 'execution contract changed or private authority included')
    require(request['checkout'] == CHECKOUT and request['trees'] == TREES and
            request['patches'] == PATCHES, 'subject identities changed')
    require(request['uninstrumented'] is True and request['labels'] == LABELS and request['arms'] == ARMS, 'instrumentation or selection changed')
    source_identity(payload)
    route = request['route']
    require(route['runner'] == 'ubuntu-24.04' and route['outer_seconds'] == OUTER_SECONDS and
            route['driver_seconds'] == 6000 and route['grace_seconds'] == 120, 'runner or outer ceiling changed')
    require(route['bazel_limits'] == ['--jobs=64', '--local_resources=memory=HOST_RAM*0.5'] and
            route['gomaxprocs_override'] is None and route['local_test_jobs'] is None and
            route['host_jvm_args'] == ['-Xmx4g'], 'concurrent resource configuration changed')
    require(route['memory_fit'] == 'UNMEASURED' and route['disk_fit'] == 'UNMEASURED', 'unmeasured fit claimed')
    require(route['transport'] == {'event': 'push', 'branch': BRANCH, 'workflow_path': WORKFLOW,
                                   'payload_path': PAYLOAD_PATH, 'attempts': 1}, 'exact push route changed')
    require(route['cache'] == {'mode': 'none', 'restore_repository_cache': False,
                              'require_remote_cache': False, 'r2_inputs': []}, 'no-credential cache route changed')
    require(route['preflight'] == {'command': 'build', 'config': 'ci', 'labels': LABELS,
                                  'ordinary_validations': True, 'executable_identity_required': True,
                                  'invokes_test_executable': False}, 'compile preflight changed')
    require(route['sandbox'] == {'strategy': 'linux-sandbox', 'base': SANDBOX, 'filesystem': 'tmpfs',
                                 'distinct_from_dev_shm': True}, 'native sandbox policy changed')
    contract = request['subject_contract']
    require(contract == {'size': 'small', 'public_action_timeout_seconds': 60, 'explicit_deadline': None,
                         'testwait_margin_seconds': 30, 'parallelism': 8, 'services': SERVICES,
                         'filter': FILTERS, 'attempts': 1, 'runs_per_test': 1, 'cache_test_results': False}, 'subject contract changed')
    require(set(request['inputs']) == EXPECTED_INPUTS, 'payload input set changed')
    for name, pin in request['inputs'].items():
        require(pin['object'] is None and pin['generation'] is None, 'storage identity present: ' + name)
        require(matches(payload / name, pin), 'payload bytes differ: ' + name)
    require(request['workflow']['path'] == 'workflow.prepared.yaml' and
            matches(payload / 'workflow.prepared.yaml', request['workflow']), 'workflow bytes differ')


def verify(payload, runtime):
    data = (payload / 'local-request.json').read_bytes()
    pins = json.loads((payload / 'local-input-pins.json').read_text())
    require(pins['runnable'] is True and pins['execution_authorized'] is True, 'pins authorization differs')
    require(pins['branch'] == BRANCH, 'execution pin context changed')
    require(hashlib.sha256(data).hexdigest() == pins['request_sha256'], 'request bytes differ')
    request = json.loads(data)
    require(pins['inputs'] == request['inputs'] and pins['workflow'] == request['workflow'], 'pins differ from request')
    validate(request, payload)
    if runtime:
        require(os.environ.get('GITHUB_EVENT_NAME') == 'push' and
                os.environ.get('GITHUB_REF') == 'refs/heads/' + BRANCH and
                os.environ.get('GITHUB_RUN_ATTEMPT') == '1', 'only the first exact scratch push is authorized')
        active = payload.parents[1] / WORKFLOW
        require(matches(active, request['workflow']), 'active transport workflow differs from the pinned workflow')


def retain_inputs(payload, destination):
    destination.mkdir(parents=True, exist_ok=True)
    errors = []
    for name in sorted(RETAINED_INPUTS):
        try:
            shutil.copy2(payload / name, destination / name)
        except OSError as exc:
            errors.append(name + ': ' + str(exc))
    return errors


def check_identity(path, expected, kind):
    require(path.read_text().strip() == expected, kind + ' identity differs')
    print(kind + ': ' + expected)


def cache_state(output, phase):
    runner = Path(os.environ['RUNNER_TEMP'])
    files = [runner / 'bazel-remote.log', runner / 'bazel-remote.pid', runner / 'bazel-bep/cache-access.jsonl']
    credentials = [name for name in ('LEGION_CACHE_R2_ENDPOINT', 'LEGION_CACHE_R2_BUCKET',
                                    'LEGION_CACHE_R2_ACCESS_KEY_ID', 'LEGION_CACHE_R2_SECRET_ACCESS_KEY') if os.environ.get(name)]
    configured = []
    for path in (Path.home() / '.bazelrc', Path(os.environ['GITHUB_WORKSPACE']) / '.bazelrc'):
        if path.is_file():
            for line in path.read_text().splitlines():
                option = line.split('#', 1)[0]
                if any('--' + name + '=' in option and option.split('--' + name + '=', 1)[1].strip()
                       for name in ('remote_cache', 'remote_executor', 'disk_cache')):
                    configured.append(str(path))
    present = [str(path) for path in files if path.exists()]
    disabled = not (present or credentials or configured)
    row = {'phase': phase, 'state': 'disabled' if disabled else 'unexpected_cache_state',
           'remote_artifacts_present': present, 'credential_variable_names_present': credentials,
           'cache_configuration_files': configured, 'access_capture_present': files[-1].exists(),
           'cache_hits_or_performance_claim': False}
    output.mkdir(parents=True, exist_ok=True)
    (output / ('cache-state-' + phase + '.json')).write_text(json.dumps(row, indent=2) + '\n')
    print(json.dumps(row, indent=2))
    require(disabled, 'the execution route requires actually disabled remote/shared caches')


def stage_exit(output, stage):
    path = output / (stage + '.exit')
    try:
        return int(path.read_text().strip()) if path.is_file() else None
    except (ValueError, OSError):
        return 'invalid'


def locations():
    return [os.environ['GITHUB_WORKSPACE'], os.environ['RUNNER_TEMP'], '/tmp', '/dev/shm', SANDBOX]


def snapshot(output, label):
    row = {'label': label, 'utc_ns': time.time_ns(), 'monotonic_ns': time.monotonic_ns(), 'files': {}, 'filesystems': {}}
    for name in ('/proc/meminfo', '/proc/pressure/memory', '/proc/vmstat', '/sys/fs/cgroup/memory.current',
                 '/sys/fs/cgroup/memory.peak', '/sys/fs/cgroup/memory.max', '/sys/fs/cgroup/memory.events'):
        try:
            row['files'][name] = Path(name).read_text()
        except OSError as exc:
            row['files'][name] = {'unavailable': str(exc)}
    for name in locations():
        try:
            stat = os.statvfs(name)
            row['filesystems'][name] = {'device': os.stat(name).st_dev, 'total_bytes': stat.f_blocks * stat.f_frsize,
                                       'available_bytes': stat.f_bavail * stat.f_frsize, 'available_inodes': stat.f_favail}
        except OSError as exc:
            row['filesystems'][name] = {'unavailable': str(exc)}
    with (output / 'resource-snapshots.jsonl').open('a') as stream:
        stream.write(json.dumps(row) + '\n')
    return row


def capacity(output):
    output.mkdir(parents=True, exist_ok=True)
    row = snapshot(output, 'before-driver')
    for name, state in row['filesystems'].items():
        require(state.get('available_bytes', 0) > 0, 'planned filesystem is absent or full: ' + name)


def record(output, argv, timeout_seconds, sample_seconds=15, grace_seconds=120):
    require(0 < timeout_seconds <= OUTER_SECONDS, 'driver limit exceeds the outer ceiling')
    require(bool(argv), 'driver command is empty')
    output.mkdir(parents=True, exist_ok=True)
    row = {'argv': argv, 'timeout_seconds': timeout_seconds, 'timed_out': False,
           'started_utc_ns': time.time_ns(), 'telemetry_errors': []}
    target = output / 'driver-record.json'
    target.write_text(json.dumps(dict(row, state='running', exit_code=None), indent=2) + '\n')
    deadline = time.monotonic() + timeout_seconds
    with (output / 'driver.stdout').open('wb') as stdout, (output / 'driver.stderr').open('wb') as stderr:
        process = subprocess.Popen(argv, stdout=stdout, stderr=stderr, start_new_session=True)
        while True:
            remaining = deadline - time.monotonic()
            try:
                code = process.wait(timeout=max(0, min(sample_seconds, remaining)))
                break
            except subprocess.TimeoutExpired:
                try:
                    snapshot(output, 'during-driver')
                except OSError as exc:
                    row['telemetry_errors'].append(str(exc))
                    print('Resource snapshot failed: ' + str(exc), file=sys.stderr, flush=True)
            if time.monotonic() >= deadline:
                row['timed_out'] = True
                os.killpg(process.pid, signal.SIGTERM)
                try:
                    process.wait(timeout=grace_seconds)
                except subprocess.TimeoutExpired:
                    os.killpg(process.pid, signal.SIGKILL)
                    process.wait()
                code = 124
                break
    row.update(state='finished', exit_code=code, raw_returncode=process.returncode, finished_utc_ns=time.time_ns())
    target.write_text(json.dumps(row, indent=2) + '\n')
    return code


def arm_status(output, arm):
    root = output / arm
    preflight = {stage: stage_exit(root, stage) for stage in ARM_STAGES[arm]}
    native = stage_exit(root, 'test')
    started = (root / 'test.command').is_file()
    row = {'native_test_started': started, 'native_test_exit': native,
           'native_state': 'not_started' if not started else 'unknown' if native is None else 'zero' if native == 0 else 'nonzero',
           'observation_exit': stage_exit(root, 'observation'), 'preflight': preflight,
           'gaps': [{stage: code} for stage, code in preflight.items() if code != 0], 'nonzero': [],
           'wrapper_case_cap_required_failures': []}
    if native is not None and native != 0:
        row['nonzero'].append({'native_command_exit': native})
    try:
        evidence = json.loads((root / 'retained-evidence.json').read_text())
        require(isinstance(evidence, dict), 'retained evidence is not an object')
        for key in ('missing_result_labels', 'identity_errors', 'partial_bep', 'unexpected_strategies', 'collection_errors', 'selection_errors'):
            if evidence[key]:
                row['gaps'].append({key: evidence[key]})
        row['coverage'] = evidence['coverage']
        if len(evidence['results']) != len(ARMS[arm]):
            row['gaps'].append({'result_count': len(evidence['results'])})
        for result in evidence['results']:
            name = result['destination']
            gaps = {key: result[key] for key in ('missing_artifacts', 'archive_errors', 'cached') if result[key]}
            if result['native_outputs']['errors']:
                gaps['native_outputs'] = result['native_outputs']['errors']
            if gaps:
                row['gaps'].append({name: gaps})
            if result['raw_status'] != 'PASSED' or result['native_exit_code'] not in (None, 0):
                row['nonzero'].append({name: {'status': result['raw_status'], 'action_exit': result['native_exit_code']}})
            if result['native_outputs']['failures']:
                row['wrapper_case_cap_required_failures'].append({name: result['native_outputs']['failures']})
        row['gaps'].extend(evidence['test_bep']['errors'])
        row['nonzero'].extend(evidence['test_bep']['failures'])
        if evidence['capture_complete'] is not True:
            row['gaps'].append('capture is incomplete')
        if native is None or native != evidence['command_exit']:
            row['gaps'].append('raw native exit is missing or differs from retained evidence')
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as exc:
        row['gaps'].append('retained evidence: ' + str(exc))
    if row['observation_exit'] != 0:
        row['gaps'].append({'retention_exit': row['observation_exit']})
    row['collection'] = 'partial' if row['gaps'] else 'complete'
    row['success'] = native == 0 and not any(row[key] for key in ('gaps', 'nonzero', 'wrapper_case_cap_required_failures'))
    return row


def evidence_status(output, driver_outcome):
    stages = ('verify-run', 'retain-inputs', 'source-head', 'head-identity', 'source-clean', 'untracked', 'untracked-gate',
              'source-declarations', 'cache-state', 'build', 'build-gate', 'executable-files', 'execution-root',
              'executable-identity', 'testlogs-root', 'final-source-clean', 'final-source-tree', 'final-tree-identity',
              'final-source-head', 'final-head-identity', 'cache-state-final', 'shutdown')
    preflight = {stage: stage_exit(output, stage) for stage in stages}
    row = {'collection': 'missing', 'driver_exit': None, 'driver_outcome': driver_outcome, 'preflight': preflight,
           'gaps': [], 'transport_errors': [], 'stage_nonzero': [], 'product_pass_claim': False,
           'arms': {arm: arm_status(output, arm) for arm in TREES}}
    try:
        row['driver_script_exit'] = int((output / 'exit').read_text().strip())
    except (OSError, ValueError) as exc:
        row['driver_script_exit'] = None
        row['gaps'].append('driver script exit: ' + str(exc))
    row['gaps'].extend({stage: code} for stage, code in preflight.items() if code != 0)
    row['gaps'].extend({arm: value['gaps']} for arm, value in row['arms'].items() if value['gaps'])
    try:
        statuses = (output / 'statuses.tsv').read_text().splitlines()
        for line in statuses:
            stage, code = line.split('\t')
            code = int(code)
            if code:
                row['stage_nonzero'].append({'stage': stage, 'exit': code})
    except (OSError, ValueError) as exc:
        row['gaps'].append('stage statuses: ' + str(exc))
    for name in ('driver-record.json', 'build-gate.json', 'executable-identity.json', 
                 'cache-state-before.json', 'cache-state-after.json'):
        try:
            value = json.loads((output / name).read_text())
            require(isinstance(value, dict), name + ' is not an object')
            row[name] = value
            if name == 'driver-record.json':
                row['driver_exit'] = value.get('exit_code')
                if value.get('state') != 'finished' or value.get('exit_code') is None or value.get('timed_out') is not False:
                    row['transport_errors'].append(value)
                if value.get('telemetry_errors'):
                    row['gaps'].append({'capacity_recording': value['telemetry_errors']})
            elif name.startswith('cache-state-'):
                if value.get('state') != 'disabled':
                    row['gaps'].append(name + ' does not confirm disabled cache')
            elif value.get('success') is not True:
                row['gaps'].append(name + ' did not succeed')
        except (OSError, ValueError) as exc:
            row['gaps'].append(name + ': ' + str(exc))
    if row['driver_exit'] != row['driver_script_exit'] or row['driver_exit'] is None:
        row['transport_errors'].append({'driver_exit': row['driver_exit'], 'script_exit': row['driver_script_exit']})
    if (driver_outcome == 'success') != (row['driver_exit'] == 0) or driver_outcome not in ('success', 'failure'):
        row['transport_errors'].append({'driver_outcome': driver_outcome, 'driver_exit': row['driver_exit']})
    row['collection'] = 'partial' if row['gaps'] else 'complete'
    row['success'] = all(value['success'] for value in row['arms'].values()) and not any(row[key] for key in ('gaps', 'transport_errors', 'stage_nonzero'))
    return row


def finalize(output, driver_outcome):
    output.mkdir(parents=True, exist_ok=True)
    payload = Path(__file__).resolve().parent
    errors = retain_inputs(payload, output / 'prepared')
    try:
        snapshot(output, 'after-driver')
    except (OSError, KeyError) as exc:
        errors.append('capacity snapshot: ' + str(exc))
    logs = output / 'testlogs-root.stdout'
    started = [arm for arm in TREES if (output / arm / 'test.command').is_file()]
    for arm in started:
        root = output / arm
        if (root / 'retained-evidence.json').exists():
            continue
        if arm != started[-1]:
            errors.append('arm ' + arm + ' kept no parsed evidence, and a later arm has since run: its logs are in ' + arm + '/testlogs-raw')
            continue
        try:
            code = stage_exit(root, 'test')
            command = [sys.executable, str(payload / 'payload.py'), 'retain', str(root),
                       logs.read_text().strip() if logs.is_file() and logs.read_text().strip() else '-',
                       str(code) if type(code) is int else 'unknown', arm]
            with (root / 'late-retain.stdout').open('wb') as stdout, (root / 'late-retain.stderr').open('wb') as stderr:
                result = subprocess.run(command, stdout=stdout, stderr=stderr)
            (root / 'late-retain.exit').write_text(str(result.returncode) + '\n')
            (root / 'observation.exit').write_text(str(result.returncode) + '\n')
            if result.returncode:
                errors.append('arm ' + arm + ' late retention exit ' + str(result.returncode))
        except OSError as exc:
            errors.append('arm ' + arm + ' late retention: ' + str(exc))
    row = evidence_status(output, driver_outcome)
    row['finalization_errors'] = errors
    if errors:
        row['success'] = False
        row['collection'] = 'partial'
    target = output / 'collection-status.json'
    target.write_text(json.dumps(row, indent=2) + '\n')
    try:
        manifest(output)
    except OSError as exc:
        errors.append('manifest: ' + str(exc))
        row['success'] = False
        row['collection'] = 'partial'
        target.write_text(json.dumps(row, indent=2) + '\n')
    print(json.dumps(row, indent=2))
    return 0 if row['success'] else 2


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest='command', required=True)
    for name in ('verify-payload', 'verify-run'):
        commands.add_parser(name).add_argument('payload', type=Path)
    tree = commands.add_parser('check-tree')
    tree.add_argument('arm', choices=tuple(TREES))
    tree.add_argument('record', type=Path)
    commands.add_parser('check-head').add_argument('record', type=Path)
    keep = commands.add_parser('retain-inputs')
    keep.add_argument('payload', type=Path)
    keep.add_argument('destination', type=Path)
    commands.add_parser('capacity').add_argument('output', type=Path)
    cache = commands.add_parser('cache-state')
    cache.add_argument('output', type=Path)
    cache.add_argument('phase', choices=('before', 'after'))
    run = commands.add_parser('run')
    run.add_argument('output', type=Path)
    run.add_argument('timeout_seconds', type=int)
    run.add_argument('argv', nargs='+')
    end = commands.add_parser('finalize')
    end.add_argument('output', type=Path)
    end.add_argument('driver_outcome')
    args = parser.parse_args()
    if args.command in ('verify-payload', 'verify-run'):
        verify(args.payload.resolve(), args.command == 'verify-run')
        print(args.command + ': request, workflow and payload bytes match')
    elif args.command in ('check-tree', 'check-head'):
        check_identity(args.record, TREES[args.arm] if args.command == 'check-tree' else CHECKOUT, args.command)
    elif args.command == 'retain-inputs':
        errors = retain_inputs(args.payload, args.destination)
        require(not errors, '; '.join(errors))
    elif args.command == 'capacity':
        capacity(args.output)
    elif args.command == 'cache-state':
        cache_state(args.output, args.phase)
    elif args.command == 'run':
        raise SystemExit(record(args.output, args.argv, args.timeout_seconds))
    else:
        raise SystemExit(finalize(args.output, args.driver_outcome))


if __name__ == '__main__':
    main()
