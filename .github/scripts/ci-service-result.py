import argparse
import hashlib
import json
import os
import re
import sys
import time
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode
from urllib.request import HTTPRedirectHandler, Request, build_opener


CHECK_NAME = 'legion-build-service'
SHA = re.compile(r'[a-f0-9]{40}')
DIGEST = re.compile(r'[a-f0-9]{64}')
LABEL = re.compile(r'//[A-Za-z0-9_./-]*:[A-Za-z0-9_./+-]+')
MODULE_PATH = re.compile(r'[A-Za-z0-9_.+-]+(?:/[A-Za-z0-9_.+-]+)*')
RECEIPT_FIELDS = ('repository_id', 'run_id', 'run_attempt', 'job_id', 'pull_request',
                  'base_ref', 'source_sha', 'tested_sha', 'base_sha', 'mode', 'ref', 'recipe_sha')
PATTERNS = '--target_pattern_file=<affected-targets>'
SMALL_TEST_FLAGS = {PATTERNS, '--config=ci', '--build_tests_only',
                    '--test_tag_filters=-manual', '--test_size_filters=small'}
SINGLE_RUN_FLAGS = {'--flaky_test_attempts=1', '--runs_per_test=1'}
PHASE_FLAGS = {
    'build': {PATTERNS, '--config=ci', '--build_tag_filters=-manual'},
    'test_build': SMALL_TEST_FLAGS,
    'test': SMALL_TEST_FLAGS,
    'workspace_guard': {'//bazel/go:check_go_work_sum', '--config=ci', '--build_tests_only',
                        '--test_tag_filters=-manual', '--test_timeout=60,300,900,4200'},
}
JOB_TIMEOUT_MINUTES = {'pr': 100, 'staging': 100, 'main-cache': 100, 'exact-target': 45}
REPORT_UPLOAD_RESERVE = timedelta(minutes=3)
EXACT_FIELDS = ('evidence', 'labels_sha256', 'request_id')
MAIN_CACHE_FIELDS = ('push_before', 'select_all')
REQUIRED_WORKFLOW_ID = 397779729
REQUIRED_JOB_FIELDS = ('workflow_id', 'job', 'started_at')


def required_package_ci(binding):
    return binding.get('mode') == 'pr' and binding.get('workflow_id') == REQUIRED_WORKFLOW_ID


def verify_parents(commit, tested, source):
    parents = [parent['sha'] for parent in commit['parents']]
    if commit['sha'] != tested or len(parents) != 2 or parents[1] != source or not SHA.fullmatch(parents[0]):
        raise ValueError('GitHub test merge does not have the expected source and comparison parents')
    return parents[0]


def select_receipt(checks, app_id, source, attempt):
    matches = [check for check in checks if (
        check.get('name') == CHECK_NAME
        and check.get('head_sha') == source
        and check.get('external_id') == attempt
        and (check.get('app') or {}).get('id') == app_id
    )]
    if len(matches) > 1:
        raise ValueError('multiple build service checks match this workflow attempt')
    return matches[0] if matches else None


def verified_failure_labels(record):
    labels = record.get('failed_targets', [])
    if not isinstance(labels, list) or len(labels) > 50 or any(
        not isinstance(label, str) or len(label) > 240 or not LABEL.fullmatch(label) for label in labels
    ):
        raise ValueError('build service receipt has invalid failure labels')
    return labels


def verify_phase(receipt, phase, digest, allowed, *, require_pass=True):
    record = receipt.get('workspace_guard_phase' if phase == 'workspace_guard' else phase)
    if not isinstance(record, dict):
        raise ValueError(f'build service receipt lacks a {phase} record')
    code = record.get('exit_code')
    command = record.get('command')
    if type(code) is not int or code not in allowed:
        raise ValueError(f'build service {phase} exit code did not pass')
    verb = 'build' if phase in ('build', 'test_build') else 'test'
    if (not isinstance(command, list) or command[:2] != ['bazel', verb]
            or any(not isinstance(arg, str) for arg in command)):
        raise ValueError(f'build service receipt lacks the {phase} command')
    if record.get('selection_sha256') != digest or (phase != 'workspace_guard' and PATTERNS not in command):
        raise ValueError(f'build service {phase} did not use the recorded selection')
    expected = PHASE_FLAGS[phase]
    flags = set(command[2:])
    if phase in ('test', 'workspace_guard') and flags & SINGLE_RUN_FLAGS:
        expected = expected | SINGLE_RUN_FLAGS
    if len(command[2:]) != len(expected) or flags != expected:
        raise ValueError(f'build service receipt has unexpected {phase} flags')
    result = {key: record[key] for key in ('exit_code', 'selection_sha256', 'command')}
    labels = verified_failure_labels(record)
    stopped = code == 8 or code >= 124
    if 'stopped_bep_bytes' in record:
        cutoff = record['stopped_bep_bytes']
        if not stopped or type(cutoff) is not int or cutoff < 0:
            raise ValueError(f'build service receipt has an invalid {phase} event cutoff')
        result['stopped_bep_bytes'] = cutoff
    if 'stopped_bep_sha256' in record:
        frozen = record['stopped_bep_sha256']
        if (phase != 'test' or not required_package_ci(receipt) or 'stopped_bep_bytes' not in result
                or not isinstance(frozen, str) or not DIGEST.fullmatch(frozen)):
            raise ValueError('build service receipt has an invalid frozen test stream')
        result['stopped_bep_sha256'] = frozen
    if stopped and labels and not result.get('stopped_bep_bytes'):
        raise ValueError(f'build service receipt has {phase} failure labels without its event cutoff')
    if labels:
        if require_pass:
            raise ValueError(f'build service receipt has failures in {phase}')
        result['failed_targets'] = labels
    return result


def eligible_phase_exits(phase, selection):
    if (phase == 'test' and selection.get('scope') != 'required'
            and type(selection.get('small_tests')) is int and selection['small_tests'] == 0):
        return {0, 4}
    return {0}


def receipt_phases(receipt):
    if required_package_ci(receipt):
        if (receipt.get('workspace_guard_required', False) is not False
                or {'test_build', 'build', 'workspace_guard_phase'} & receipt.keys()):
            raise ValueError('build service receipt has an unexpected required-package phase')
        return ('test',)
    is_pr = receipt['mode'] == 'pr'
    guard = receipt.get('workspace_guard_required', None if is_pr else False)
    if type(guard) is not bool or (not is_pr and guard):
        raise ValueError('build service receipt lacks the expected workspace_guard requirement')
    if not guard and 'workspace_guard_phase' in receipt:
        raise ValueError('build service receipt has an unexpected workspace_guard phase')
    if not is_pr:
        return ('build', 'test')
    return ('test_build', 'test', 'workspace_guard', 'build') if guard else ('test_build', 'test', 'build')


def reported_failure_details(receipt):
    details = {}
    if receipt.get('archive_unavailable') is True:
        details['archive_unavailable'] = True
    else:
        proof = {key: receipt.get(key) for key in ('evidence_sha256', 'worker_record_sha256')}
        if all(isinstance(value, str) and DIGEST.fullmatch(value) for value in proof.values()):
            details.update(proof)
    reported = receipt.get('reported_failure')
    if reported is None:
        return details
    if not isinstance(reported, dict):
        raise ValueError('build service receipt has an invalid worker-reported failure')
    phase, code, reason = (reported.get(key) for key in ('first_failed_phase', 'exit_code', 'stop_reason'))
    labels = verified_failure_labels(reported)
    stopped_failure = reported.get('stopped_test_failure_sha256')
    if 'stopped_test_failure_sha256' in reported and (
            not required_package_ci(receipt) or phase != 'test' or type(code) is not int or code not in (124, 130, 143)
            or not isinstance(stopped_failure, str) or not DIGEST.fullmatch(stopped_failure)
            or (code != 124 and (receipt.get('native_exit') != code or 'stop_reason' in receipt))):
        raise ValueError('build service receipt has an invalid reported stopped test failure')
    if 'native_exit' in receipt:
        native = receipt['native_exit']
        if (not required_package_ci(receipt) or type(native) is not int or not 0 < native <= 255
                or (stopped_failure and native != code)):
            raise ValueError('build service receipt has an invalid native exit')
        details['native_exit'] = native
    if phase == 'module_vet':
        vet = reported.get('module_vet')
        if (not required_package_ci(receipt) or labels or reason is not None
                or {'selection', 'build', 'test_build', 'test', 'workspace_guard_phase'} & receipt.keys()
                or not isinstance(vet, dict) or vet.keys() != {'module', 'stage', 'exit'}):
            raise ValueError('build service receipt has an invalid module vet failure')
        module, stage, status = (vet[key] for key in ('module', 'stage', 'exit'))
        if (not isinstance(module, str) or len(module) > 240 or not MODULE_PATH.fullmatch(module)
                or (module != '.' and any(part in ('.', '..') for part in module.split('/')))
                or stage not in ('list', 'vet') or type(code) is not int or type(status) is not int
                or code != status or not 0 < status <= 255):
            raise ValueError('build service receipt has an invalid module vet failure')
        details['reported_failure'] = {'first_failed_phase': phase, 'exit_code': code, 'module_vet': vet}
        return details
    if 'module_vet' in reported:
        raise ValueError('build service receipt has an unexpected module vet failure')
    phases = PHASE_FLAGS if receipt['mode'] == 'pr' else ('build', 'test')
    if (type(code) is not int or not 0 <= code <= 255 or (code == 0 and not labels)
            or (phase is not None and (not isinstance(phase, str) or phase not in phases))
            or (labels and phase is None)
            or (reason is not None and (reason != 'build-test-deadline' or code != 124 or phase is not None))):
        raise ValueError('build service receipt has an invalid worker-reported failure')
    details['reported_failure'] = {'exit_code': code}
    if phase is not None:
        details['reported_failure']['first_failed_phase'] = phase
    if labels:
        details['reported_failure']['failed_targets'] = labels
    if reason is not None:
        details['reported_failure']['stop_reason'] = reason
    if stopped_failure:
        details['reported_failure']['stopped_test_failure_sha256'] = stopped_failure
        if 'stop_reason' in receipt:
            if receipt['stop_reason'] != 'build-test-deadline':
                raise ValueError('build service receipt has an invalid stopped test reason')
            details['stop_reason'] = receipt['stop_reason']
    return details


def failure_details(receipt):
    if 'infrastructure_failure' in receipt:
        reason = receipt['infrastructure_failure']
        if (not required_package_ci(receipt) or reason not in ('Evicted', 'NodeLost', 'Shutdown')
                or {'archive_unavailable', 'reported_failure', 'first_failed_phase', 'failed_targets',
                    'evidence_sha256', 'worker_record_sha256', 'native_exit'} & receipt.keys()):
            raise ValueError('build service receipt has invalid infrastructure failure evidence')
        return {'infrastructure_failure': reason}
    if receipt.get('archive_unavailable') is True or 'reported_failure' in receipt:
        return reported_failure_details(receipt)
    if 'first_failed_phase' not in receipt:
        if (receipt['mode'] not in ('staging', 'main-cache', 'exact-target')
                or {'build', 'test_build', 'test', 'workspace_guard_phase'}.intersection(receipt)):
            return {}
        labels = verified_failure_labels(receipt)
        return {'failed_targets': labels} if labels else {}
    phase = receipt.get('first_failed_phase')
    phases = receipt_phases(receipt)
    selection = receipt.get('selection')
    if phase not in phases or not isinstance(selection, dict):
        return {}
    digest = selection.get('sha256')
    if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
        return {}
    for earlier in phases[:phases.index(phase)]:
        verify_phase(receipt, earlier, digest, eligible_phase_exits(earlier, selection))
    failed_exits = set(range(1, 256)) - eligible_phase_exits(phase, selection)
    failure = verify_phase(receipt, phase, digest, failed_exits, require_pass=False)
    labels = failure.get('failed_targets', [])
    stopped_failure = receipt.get('stopped_test_failure_sha256')
    native = receipt.get('native_exit')
    deadline_fields = ('timeout_seconds', 'prepare_budget_seconds', 'stop_reason')
    if {'native_exit', 'stopped_test_failure_sha256'} & receipt.keys():
        deadline = (native == 124 and receipt.get('stop_reason') == 'build-test-deadline'
                    and type(receipt.get('timeout_seconds')) is int and receipt['timeout_seconds'] == 3600
                    and type(receipt.get('prepare_budget_seconds')) is int
                    and 0 < receipt['prepare_budget_seconds'] < receipt['timeout_seconds'])
        interrupted = native in (130, 143) and not any(key in receipt for key in deadline_fields)
        if (not required_package_ci(receipt) or phase != 'test' or type(native) is not int
                or not labels or 'stopped_bep_sha256' not in failure
                or not isinstance(stopped_failure, str) or not DIGEST.fullmatch(stopped_failure)
                or not (deadline or interrupted)):
            raise ValueError('build service receipt has an invalid verified stopped test failure')
    if failure['exit_code'] not in (1, 3, 4) and not labels:
        return {}
    if receipt.get('failed_targets', []) != labels:
        raise ValueError('build service failure labels do not belong to its first failed phase')
    evidence = receipt.get('evidence_sha256')
    record = receipt.get('worker_record_sha256')
    if not all(isinstance(value, str) and DIGEST.fullmatch(value) for value in (evidence, record)):
        return {}
    result = {
        'first_failed_phase': phase,
        'first_failed_command': failure['command'],
        'first_failed_exit_code': failure['exit_code'],
        'failed_targets': labels,
        'evidence_sha256': evidence,
        'worker_record_sha256': record,
    }
    if stopped_failure:
        result.update({key: receipt[key] for key in ('native_exit', 'stopped_test_failure_sha256', *deadline_fields)
                       if key in receipt})
    for name in phases:
        key = 'workspace_guard_phase' if name == 'workspace_guard' else name
        if key in receipt:
            try:
                result[key] = verify_phase(receipt, name, digest, range(256), require_pass=False)
            except ValueError:
                pass
    return result


def deadline_details(receipt):
    timeout, preparation = receipt.get('timeout_seconds'), receipt.get('prepare_budget_seconds')
    if (receipt['mode'] == 'exact-target' or type(timeout) is not int or timeout != 3600
            or type(preparation) is not int or preparation != 3590 or receipt.get('stop_reason') != 'build-test-deadline'
            or {'archive_unavailable', 'reported_failure', 'first_failed_phase', 'failed_targets',
                'native_exit', 'stopped_test_failure_sha256', 'infrastructure_failure'} & receipt.keys()):
        raise ValueError('build service receipt does not establish the build and test deadline')
    details = {key: receipt[key] for key in ('timeout_seconds', 'prepare_budget_seconds', 'stop_reason')}
    for key in ('evidence_sha256', 'worker_record_sha256'):
        digest = receipt.get(key)
        if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
            raise ValueError('build service deadline lacks verified archive evidence')
        details[key] = digest
    phases = receipt_phases(receipt)
    keys = {name: 'workspace_guard_phase' if name == 'workspace_guard' else name for name in PHASE_FLAGS}
    if any(key in receipt for name, key in keys.items() if name not in phases):
        raise ValueError('build service deadline has an unexpected phase')
    selection = receipt.get('selection')
    ended = False
    for name in phases:
        key = keys[name]
        if key not in receipt:
            ended = True
            continue
        if ended or not isinstance(selection, dict):
            raise ValueError('build service deadline has a gap in the executed phases')
        if (required_package_ci(receipt)
                and (selection.get('scope') != 'required' or type(selection.get('patterns')) is not int
                     or type(selection.get('small_tests')) is not int or selection['patterns'] <= 0
                     or selection['patterns'] != selection['small_tests'])):
            raise ValueError('build service deadline lacks the explicit required package selection')
        digest = selection.get('sha256')
        if not isinstance(digest, str) or not DIGEST.fullmatch(digest):
            raise ValueError('build service deadline lacks verified target selection')
        passed = eligible_phase_exits(name, selection)
        details[key] = verify_phase(receipt, name, digest, passed | {8} | set(range(124, 256)))
        ended = details[key]['exit_code'] not in passed
    return details


def verify_binding(receipt, binding):
    fields = RECEIPT_FIELDS
    if binding['mode'] == 'exact-target':
        fields += EXACT_FIELDS
    elif binding['mode'] == 'main-cache':
        fields += MAIN_CACHE_FIELDS
    elif required_package_ci(binding):
        fields += REQUIRED_JOB_FIELDS
    for field in fields:
        expected, actual = binding[field], receipt.get(field)
        if field == 'started_at':
            try:
                matches = github_start_identity(actual) == github_start_identity(expected)
            except ValueError:
                matches = False
        else:
            matches = type(actual) is type(expected) and actual == expected
        if not matches:
            raise ValueError(f'build service receipt has the wrong {field}')


def verified_pr_runtime(runtime, docker_required):
    if not isinstance(runtime, dict):
        raise ValueError('build service receipt lacks observed runtime controls')
    digest = runtime.get('sandbox_options_sha256')
    namespace_exit = runtime.get('user_namespace_exit')
    if (runtime.get('bazel_sandbox') != 'linux-sandbox' or not isinstance(digest, str)
            or not DIGEST.fullmatch(digest) or type(namespace_exit) is not int or namespace_exit != 0):
        raise ValueError('build service runtime did not verify Linux sandbox and namespaces')
    result = {'bazel_sandbox': 'linux-sandbox', 'sandbox_options_sha256': digest, 'user_namespace_exit': namespace_exit}
    if docker_required:
        docker = runtime.get('docker')
        observations = ('start', 'isolation', 'stop')
        if not isinstance(docker, dict) or any(docker.get(key) != 'passed' for key in observations):
            raise ValueError('build service runtime did not verify isolated Docker for the selected tests')
        result['docker'] = {key: docker[key] for key in observations}
    return result


def verify_verdict(check, binding):
    if check['status'] != 'completed':
        return None
    conclusion = check.get('conclusion')
    if conclusion != 'success':
        raise ValueError(f'build service reported {conclusion!r} for this workflow attempt')
    receipt = json.loads(check['output']['text'])
    if not isinstance(receipt, dict):
        raise ValueError('build service returned no result object')
    verify_binding(receipt, binding)
    if 'archive_unavailable' in receipt or 'reported_failure' in receipt:
        raise ValueError('build service marked a receipt with an unavailable archive as passing')
    if 'infrastructure_failure' in receipt:
        raise ValueError('build service marked an infrastructure failure as passing')
    if {'timeout_seconds', 'prepare_budget_seconds', 'stop_reason', 'native_exit',
        'stopped_test_failure_sha256'} & receipt.keys():
        raise ValueError('build service marked a deadline receipt as passing')
    evidence = receipt.get('evidence_sha256')
    if not isinstance(evidence, str) or not DIGEST.fullmatch(evidence):
        raise ValueError('build service receipt lacks a private evidence digest')
    worker_record = receipt.get('worker_record_sha256')
    if not isinstance(worker_record, str) or not DIGEST.fullmatch(worker_record):
        raise ValueError('build service receipt lacks a verified supervisor record digest')
    failed_targets = receipt.get('failed_targets', [])
    if not isinstance(failed_targets, list) or failed_targets or 'first_failed_phase' in receipt:
        raise ValueError('build service marked a result with failed targets or a failed phase as passing')
    if binding['mode'] == 'exact-target':
        if receipt.get('exact_targets_verified') is not True:
            raise ValueError('build service did not verify exact-target test coverage')
        return {**{field: receipt[field] for field in (*RECEIPT_FIELDS, *EXACT_FIELDS)},
                'evidence_sha256': evidence, 'worker_record_sha256': worker_record, 'exact_targets_verified': True}
    selection = receipt.get('selection')
    if not isinstance(selection, dict):
        raise ValueError('build service receipt lacks the selected targets')
    patterns, small_tests = selection.get('patterns'), selection.get('small_tests')
    digest = selection.get('sha256')
    if (type(patterns) is not int or patterns < 0 or type(small_tests) is not int or small_tests < 0
            or not isinstance(digest, str) or not DIGEST.fullmatch(digest)):
        raise ValueError('build service receipt has an invalid selection record')
    if required_package_ci(binding):
        receipt_phases(receipt)
        empty = patterns == 0
        if (selection.get('scope') != 'required' or patterns != small_tests
                or receipt.get('observed_labels_sha256') != digest
                or (empty and (digest != hashlib.sha256(b'').hexdigest() or 'test' in receipt))):
            raise ValueError('build service receipt lacks exact required-package coverage')
        docker_tests = selection.get('docker_tests')
        if type(docker_tests) is not int or not 0 <= docker_tests <= small_tests:
            raise ValueError('build service receipt lacks a valid configured Docker test count')
        phases = {} if empty else {'test': verify_phase(receipt, 'test', digest, {0})}
        return {
            **{field: receipt[field] for field in (*RECEIPT_FIELDS, *REQUIRED_JOB_FIELDS)},
            'evidence_sha256': evidence, 'worker_record_sha256': worker_record,
            'selection': {'patterns': patterns, 'small_tests': small_tests, 'sha256': digest,
                          'scope': 'required', 'docker_tests': docker_tests},
            'observed_labels_sha256': digest,
            'runtime': verified_pr_runtime(receipt.get('runtime'), docker_tests > 0),
            **phases,
        }
    phases = receipt_phases(receipt)
    verified_phases = {
        ('workspace_guard_phase' if phase == 'workspace_guard' else phase):
        verify_phase(receipt, phase, digest, eligible_phase_exits(phase, selection))
        for phase in phases
    }
    for field in ('inventory', 'slow_cases', 'workspace_guard'):
        if receipt.get(field) is not True:
            raise ValueError(f'build service did not pass {field}')
    selected = {'patterns': patterns, 'small_tests': small_tests, 'sha256': digest}
    runtime = {}
    if binding['mode'] == 'pr':
        docker_tests = selection.get('docker_tests')
        guard = int(receipt['workspace_guard_required'])
        if type(docker_tests) is not int or not 0 <= docker_tests <= small_tests + guard:
            raise ValueError('build service receipt lacks a valid configured Docker test count')
        selected['docker_tests'] = docker_tests
        runtime['runtime'] = verified_pr_runtime(receipt.get('runtime'), docker_tests > 0)
    return {
        **{field: receipt[field] for field in RECEIPT_FIELDS},
        'evidence_sha256': evidence,
        'worker_record_sha256': worker_record,
        'selection': selected,
        **({field: receipt[field] for field in MAIN_CACHE_FIELDS} if binding['mode'] == 'main-cache' else {}),
        **verified_phases,
        **runtime,
        **({'workspace_guard_required': receipt['workspace_guard_required']}
           if 'workspace_guard_required' in receipt else {}),
        **{field: True for field in ('inventory', 'slow_cases', 'workspace_guard')},
    }


class NoRedirects(HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def fetch(path, etag=None, timeout=15):
    headers = {
        'Accept': 'application/vnd.github+json',
        'Authorization': 'Bearer ' + os.environ['GH_TOKEN'],
        'X-GitHub-Api-Version': '2022-11-28',
    }
    if etag:
        headers['If-None-Match'] = etag
    request = Request('https://api.github.com/' + path, headers=headers)
    try:
        with build_opener(NoRedirects()).open(request, timeout=timeout) as response:
            return json.load(response), response.headers.get('ETag')
    except HTTPError as error:
        if error.code == 304 and etag:
            return None, etag
        raise ValueError(f'GitHub API returned HTTP {error.code}') from error


def github_request(exact_request=None):
    event = json.loads(Path(os.environ['GITHUB_EVENT_PATH']).read_text())
    event_name = os.environ['GITHUB_EVENT_NAME']
    repo = int(os.environ['GITHUB_REPOSITORY_ID'])
    ref, tested, job = (os.environ[key] for key in ('GITHUB_REF', 'GITHUB_SHA', 'GITHUB_JOB'))
    if event['repository']['id'] != repo or not SHA.fullmatch(tested):
        raise ValueError('GitHub did not provide a repository and exact revision')
    request = {
        'repository_id': repo, 'run_id': int(os.environ['GITHUB_RUN_ID']),
        'run_attempt': int(os.environ['GITHUB_RUN_ATTEMPT']), 'job': job,
        'ref': ref, 'pull_request': 0, 'base_ref': event['repository']['default_branch'],
        'source_sha': tested, 'tested_sha': tested,
    }
    if request['run_id'] <= 0 or request['run_attempt'] <= 0:
        raise ValueError('GitHub did not provide a real run and attempt')
    if event_name == 'push' and event['ref'] == ref and event['after'] == tested:
        if job == 'ci' and re.fullmatch(r'refs/heads/automation/merge-bot/[^/]+/[0-9]+', ref):
            return {**request, 'mode': 'staging', 'base_sha': protected_comparison_base(tested)}
        if job == 'main-cache-service' and ref == 'refs/heads/' + request['base_ref']:
            before = event.get('before')
            if not isinstance(before, str) or not SHA.fullmatch(before) or before == '0' * 40:
                raise ValueError('GitHub did not provide a previous protected main commit')
            base = protected_comparison_base(tested)
            select_all = os.environ.get('LEGION_SELECT_ALL')
            if select_all is None or (select_all and base != before):
                raise ValueError('the protected main-cache comparison lacks its selection decision')
            return {**request, 'mode': 'main-cache', 'base_sha': base, 'push_before': before,
                    'select_all': bool(select_all)}
    if event_name == 'workflow_dispatch' and job == 'exact-target-service' and ref == 'refs/heads/' + request['base_ref']:
        return exact_target_request(request, event['inputs'], exact_request)
    if event_name != 'pull_request' or job != 'ci':
        raise ValueError('the build service does not accept this workflow event')
    pr = event['pull_request']
    number = pr['number']
    if (ref != f'refs/pull/{number}/merge'
            or pr['head']['repo']['id'] != repo or pr['base']['repo']['id'] != repo
            or not pr['base']['ref'] or pr['draft']):
        raise ValueError('build service requires an internal GitHub pull request test merge')
    source = pr['head']['sha']
    if not SHA.fullmatch(source) or tested == source:
        raise ValueError('GitHub did not provide distinct test merge and source commits')
    recipe = os.environ.get('LEGION_PROTECTED_RECIPE_SHA', '')
    if not SHA.fullmatch(recipe) or recipe == '0' * 40:
        raise ValueError('the workflow did not record its pinned protected CI recipe')
    return {**request, 'pull_request': number, 'base_ref': pr['base']['ref'], 'source_sha': source,
            'mode': 'pr', 'recipe_sha': recipe}


def protected_comparison_base(tested):
    base = os.environ.get('LEGION_BASE_SHA', '')
    if not SHA.fullmatch(base) or base in (tested, '0' * 40):
        raise ValueError('the workflow did not record its protected comparison base')
    return base


def exact_target_request(request, inputs, path):
    if path is None:
        raise ValueError('the exact-target reporter needs the trusted request')
    exact = json.loads(path.read_text())
    labels, base = exact['labels'], exact.get('base_sha', '')
    if (not labels or labels != inputs['labels'].split() or any(not LABEL.fullmatch(label) for label in labels)
            or len(set(labels)) != len(labels) or exact['workflow_sha'] != request['source_sha']
            or not SHA.fullmatch(exact['tested_sha']) or exact['tested_sha'] != inputs['tested_sha']
            or base != (inputs.get('base_sha') or '') or base and not SHA.fullmatch(base)
            or exact['request_id'] != (inputs.get('request_id') or '')
            or exact['evidence'] != inputs['evidence'] or exact['evidence'] not in ('target-exit', 'go-cases')):
        raise ValueError('the prepared exact-target request differs from the GitHub event')
    provenance = json.loads(path.with_name('cache.json').read_text())
    if (not isinstance(provenance, dict) or provenance.get('tested_sha') != exact['tested_sha']
            or provenance.get('repository_commit') is not True or provenance.get('shared_cache') is not False):
        raise ValueError('the exact-target request lacks its protected repository provenance')
    return {**request, 'mode': 'exact-target', 'tested_sha': exact['tested_sha'], 'base_sha': base,
            'labels': labels, 'labels_sha256': hashlib.sha256(('\n'.join(labels) + '\n').encode()).hexdigest(),
            'request_id': exact['request_id'], 'evidence': exact['evidence']}


def verified_job(jobs, request):
    if any(type(request.get(field)) is not int or request[field] <= 0 for field in ('run_id', 'run_attempt')):
        raise ValueError('GitHub did not provide a real run and attempt for the active ci job')
    matches = [job for job in jobs if (
        job.get('name') == request['job']
        and job.get('run_id') == request['run_id']
        and job.get('run_attempt') == request['run_attempt']
        and job.get('head_sha') in (request['source_sha'], request['tested_sha'])
        and job.get('status') == 'in_progress'
    )]
    if len(matches) != 1 or type(matches[0].get('id')) is not int or matches[0]['id'] <= 0:
        raise ValueError('GitHub did not provide exactly one active ci job at this attempt')
    return matches[0]


def github_time(stamp):
    if not isinstance(stamp, str):
        raise ValueError('GitHub did not provide a timestamp for the CI attempt')
    timestamp = datetime.fromisoformat(stamp)
    if timestamp.utcoffset() != timedelta(0):
        raise ValueError('GitHub returned a timestamp outside UTC')
    return timestamp


def github_start_identity(stamp):
    github_time(stamp)
    match = re.fullmatch(r'(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d{1,9}))?(?:Z|\+00:00)', stamp)
    if match is None:
        raise ValueError('GitHub did not provide an exact UTC start')
    return match[1], (match[2] or '').rstrip('0')


def reporter_cutoff(job, mode, now):
    started = github_time(job.get('started_at'))
    if started > now:
        raise ValueError('GitHub provided a CI job start in the future')
    cutoff = started + timedelta(minutes=JOB_TIMEOUT_MINUTES[mode]) - REPORT_UPLOAD_RESERVE
    if now >= cutoff:
        raise ValueError('The CI job has reached its build service reporting deadline')
    return started, cutoff


def receipt_completed_in_time(check, started, cutoff):
    completed = github_time(check.get('completed_at'))
    if not started <= completed < cutoff:
        raise ValueError('The build service receipt completed outside the CI attempt deadline')


def wait_for_receipt(binding):
    app = int(os.environ['LEGION_BUILD_SERVICE_APP_ID'])
    if app < 1:
        raise ValueError('build service publisher App ID must be configured')
    repo_api = 'repos/' + os.environ['GITHUB_REPOSITORY']
    run, attempt = binding['run_id'], binding['run_attempt']
    if binding['mode'] == 'pr':
        original, _ = fetch(f'{repo_api}/actions/runs/{run}/attempts/{attempt}')
        if (original.get('id') != run or original.get('run_attempt') != attempt
                or original.get('workflow_id') != REQUIRED_WORKFLOW_ID
                or original.get('path') != '.github/workflows/ci.yaml'
                or original.get('event') != 'pull_request' or original.get('status') != 'in_progress'
                or original.get('referenced_workflows')
                or original.get('head_sha') not in (binding['source_sha'], binding['tested_sha'])
                or (original.get('repository') or {}).get('id') != binding['repository_id']
                or (original.get('head_repository') or {}).get('id') != binding['repository_id']):
            raise ValueError('GitHub did not verify the canonical required CI workflow attempt')
        binding['workflow_id'] = REQUIRED_WORKFLOW_ID
    jobs, _ = fetch(f'{repo_api}/actions/runs/{run}/attempts/{attempt}/jobs?per_page=100')
    if jobs['total_count'] != len(jobs['jobs']):
        raise ValueError('GitHub did not return all jobs of this attempt')
    job = verified_job(jobs['jobs'], binding)
    binding['job_id'] = job['id']
    now = datetime.now(timezone.utc)
    started, cutoff = reporter_cutoff(job, binding['mode'], now)
    if required_package_ci(binding):
        binding['started_at'] = job['started_at']
    deadline = time.monotonic() + (cutoff - now).total_seconds()
    tested, source = binding['tested_sha'], binding['source_sha']
    if binding['mode'] == 'pr':
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise ValueError('The CI job has reached its build service reporting deadline')
        merge, _ = fetch(f'{repo_api}/git/commits/{tested}', timeout=min(15, remaining))
        binding['base_sha'] = verify_parents(merge, tested, source)
    recipe = binding.get('recipe_sha') or os.environ.get('LEGION_PROTECTED_RECIPE_SHA', '')
    if not SHA.fullmatch(recipe) or recipe == '0' * 40:
        raise ValueError('The reporter needs an exact protected CI recipe pin')
    workflow = {'pr': 'ci.yaml', 'staging': 'ci.yaml', 'main-cache': 'main-cache.yaml',
                'exact-target': 'test-target.yaml'}[binding['mode']]
    workflow_head = tested if binding['mode'] == 'pr' else source
    workflows = []
    for revision in (recipe, workflow_head):
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise ValueError('The CI job has reached its build service reporting deadline')
        query = urlencode({'ref': revision})
        blob, _ = fetch(f'{repo_api}/contents/.github/workflows/{workflow}?{query}', timeout=min(15, remaining))
        sha = blob.get('sha') if isinstance(blob, dict) and blob.get('type') == 'file' else None
        if not isinstance(sha, str) or not SHA.fullmatch(sha):
            raise ValueError('GitHub did not identify the CI workflow file at the expected revision')
        workflows.append(sha)
    if workflows[0] != workflows[1]:
        raise ValueError('The tested workflow differs from the protected CI recipe')
    binding['recipe_sha'] = recipe
    external_id = f"legion-ci:{run}:{attempt}:{binding['mode']}"
    query = urlencode({'check_name': CHECK_NAME, 'app_id': app, 'filter': 'all', 'per_page': 100})
    path = f'{repo_api}/commits/{source}/check-runs?{query}'
    print(f'Waiting for build service attempt {external_id} on tested revision {tested}.', flush=True)
    etag = None
    while (remaining := deadline - time.monotonic()) > 0:
        payload, etag = fetch(path, etag, timeout=min(15, remaining))
        if payload is not None:
            checks = payload['check_runs']
            if payload['total_count'] != len(checks):
                raise ValueError('GitHub did not return all matching check runs')
            check = select_receipt(checks, app, source, external_id)
            if check is not None and check['status'] == 'completed':
                if time.monotonic() >= deadline:
                    break
                receipt_completed_in_time(check, started, cutoff)
                return check
        time.sleep(max(0, min(30, deadline - time.monotonic())))
    raise ValueError('No terminal build service receipt arrived before the reporter deadline')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('operation', choices=('request', 'wait'))
    parser.add_argument('path', type=Path)
    parser.add_argument('--exact-request', type=Path)
    args = parser.parse_args()
    request = github_request(args.exact_request)
    if args.operation == 'request':
        args.path.parent.mkdir(parents=True, exist_ok=True)
        args.path.write_text(json.dumps(request) + '\n')
        return
    output = {key: value for key, value in request.items() if key != 'labels'}
    output['outcome'] = 'no_verified_result'
    try:
        check = wait_for_receipt(output)
        check_id = check['id']
        if type(check_id) is not int or check_id <= 0:
            raise ValueError('GitHub returned no service Check Run ID')
        output['check_id'] = check_id
        original = json.loads((check.get('output') or {}).get('text') or '{}')
        original = original.get('original_attempt') if isinstance(original, dict) else None
        coordinates = ('run_id', 'run_attempt', 'job_id')
        if isinstance(original, dict) and all(type(original.get(key)) is int and original[key] > 0 for key in coordinates):
            output['original_attempt'] = {key: original[key] for key in coordinates}
            if required_package_ci(output):
                original_start = original.get('started_at')
                if github_time(original_start) > github_time(output['started_at']):
                    raise ValueError('the original required CI job started after this reporting attempt')
                output['original_attempt']['started_at'] = original_start
        receipt = verify_verdict(check, output)
        output.update(outcome='verified_pass', conclusion='success')
        output.update(receipt)
    except ValueError:
        if 'check_id' not in output:
            raise
        output.update(outcome='non_passing_result', conclusion='failure')
        try:
            details = json.loads((check.get('output') or {}).get('text') or '{}')
            if not isinstance(details, dict):
                raise ValueError('build service returned no result object')
            verify_binding(details, output)
            if check.get('conclusion') == 'failure':
                output.update(failure_details(details))
            elif check.get('conclusion') == 'timed_out':
                output.update(deadline_details(details))
        except (TypeError, ValueError):
            pass
        raise
    finally:
        args.path.parent.mkdir(parents=True, exist_ok=True)
        args.path.write_text(json.dumps(output) + '\n')
        print(json.dumps(output, indent=2), flush=True)


if __name__ == '__main__':
    try:
        main()
    except (KeyError, TypeError, ValueError, URLError) as error:
        print(f'Build service CI failed: {error}', file=sys.stderr)
        sys.exit(1)
