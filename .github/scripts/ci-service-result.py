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
RECEIPT_FIELDS = ('repository_id', 'run_id', 'run_attempt', 'job_id', 'pull_request',
                  'base_ref', 'source_sha', 'tested_sha', 'base_sha', 'mode', 'ref')
PATTERNS = '--target_pattern_file=<affected-targets>'
PHASE_FLAGS = {
    'build': {PATTERNS, '--config=ci', '--build_tag_filters=-manual'},
    'test': {PATTERNS, '--config=ci', '--build_tests_only', '--test_tag_filters=-manual',
             '--test_size_filters=small'},
}
JOB_TIMEOUT_MINUTES = {'pr': 100, 'staging': 100, 'main-cache': 100, 'exact-target': 45}
REPORT_UPLOAD_RESERVE = timedelta(minutes=3)
EXACT_FIELDS = ('evidence', 'labels_sha256', 'request_id')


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


def verify_phase(receipt, phase, digest, allowed):
    record = receipt.get(phase)
    if not isinstance(record, dict):
        raise ValueError(f'build service receipt lacks a {phase} record')
    code = record.get('exit_code')
    command = record.get('command')
    if type(code) is not int or code not in allowed:
        raise ValueError(f'build service {phase} exit code did not pass')
    if (not isinstance(command, list) or command[:2] != ['bazel', phase]
            or any(not isinstance(arg, str) for arg in command)):
        raise ValueError(f'build service receipt lacks the {phase} command')
    if record.get('selection_sha256') != digest or PATTERNS not in command:
        raise ValueError(f'build service {phase} did not use the recorded selection')
    if len(command[2:]) != len(PHASE_FLAGS[phase]) or set(command[2:]) != PHASE_FLAGS[phase]:
        raise ValueError(f'build service receipt has unexpected {phase} flags')


def verify_binding(receipt, binding):
    fields = (*RECEIPT_FIELDS, *EXACT_FIELDS) if binding['mode'] == 'exact-target' else RECEIPT_FIELDS
    for field in fields:
        expected = binding[field]
        if type(receipt.get(field)) is not type(expected) or receipt[field] != expected:
            raise ValueError(f'build service receipt has the wrong {field}')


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
    evidence = receipt.get('evidence_sha256')
    if not isinstance(evidence, str) or not DIGEST.fullmatch(evidence):
        raise ValueError('build service receipt lacks a private evidence digest')
    worker_record = receipt.get('worker_record_sha256')
    if not isinstance(worker_record, str) or not DIGEST.fullmatch(worker_record):
        raise ValueError('build service receipt lacks a verified supervisor record digest')
    if receipt.get('failed_targets'):
        raise ValueError('build service marked a result with failed targets as passing')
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
    verify_phase(receipt, 'build', digest, {0})
    verify_phase(receipt, 'test', digest, {0, 4} if small_tests == 0 else {0})
    for field in ('inventory', 'slow_cases', 'workspace_guard'):
        if receipt.get(field) is not True:
            raise ValueError(f'build service did not pass {field}')
    return {
        **{field: receipt[field] for field in RECEIPT_FIELDS},
        'evidence_sha256': evidence,
        'worker_record_sha256': worker_record,
        'selection': {'patterns': patterns, 'small_tests': small_tests, 'sha256': digest},
        **{phase: {key: receipt[phase][key] for key in ('exit_code', 'selection_sha256', 'command')}
           for phase in ('build', 'test')},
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
    if event_name == 'push' and event['ref'] == ref and event['after'] == tested:
        if job == 'ci' and re.fullmatch(r'refs/heads/automation/merge-bot/[^/]+/[0-9]+', ref):
            return {**request, 'mode': 'staging'}
        if job == 'main-cache-service' and ref == 'refs/heads/' + request['base_ref']:
            before = event.get('before')
            if not isinstance(before, str) or not SHA.fullmatch(before) or before == '0' * 40:
                raise ValueError('GitHub did not provide a previous protected main commit')
            return {**request, 'mode': 'main-cache', 'push_before': before}
    if event_name == 'workflow_dispatch' and job == 'exact-target-service' and ref == 'refs/heads/' + request['base_ref']:
        return exact_target_request(request, event['inputs'], exact_request)
    if event_name != 'pull_request' or job != 'ci':
        raise ValueError('the build service does not accept this workflow event')
    pr = event['pull_request']
    number = pr['number']
    if (ref != f'refs/pull/{number}/merge'
            or pr['head']['repo']['id'] != repo or pr['base']['repo']['id'] != repo
            or pr['base']['ref'] != request['base_ref'] or pr['draft']):
        raise ValueError('build service requires an internal GitHub pull request test merge')
    source = pr['head']['sha']
    if not SHA.fullmatch(source) or tested == source:
        raise ValueError('GitHub did not provide distinct test merge and source commits')
    return {**request, 'pull_request': number, 'source_sha': source, 'mode': 'pr'}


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
    return {**request, 'mode': 'exact-target', 'tested_sha': exact['tested_sha'], 'base_sha': base,
            'labels': labels, 'labels_sha256': hashlib.sha256(('\n'.join(labels) + '\n').encode()).hexdigest(),
            'request_id': exact['request_id'], 'evidence': exact['evidence']}


def verified_job(jobs, request):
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
    jobs, _ = fetch(f'{repo_api}/actions/runs/{run}/attempts/{attempt}/jobs?per_page=100')
    if jobs['total_count'] != len(jobs['jobs']):
        raise ValueError('GitHub did not return all jobs of this attempt')
    job = verified_job(jobs['jobs'], binding)
    binding['job_id'] = job['id']
    now = datetime.now(timezone.utc)
    started, cutoff = reporter_cutoff(job, binding['mode'], now)
    deadline = time.monotonic() + (cutoff - now).total_seconds()
    tested, source = binding['tested_sha'], binding['source_sha']
    if binding['mode'] == 'pr':
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise ValueError('The CI job has reached its build service reporting deadline')
        merge, _ = fetch(f'{repo_api}/git/commits/{tested}', timeout=min(15, remaining))
        binding['base_sha'] = verify_parents(merge, tested, source)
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
                if binding['mode'] in ('staging', 'main-cache'):
                    bind_comparison_base(check, binding, repo_api, deadline)
                return check
        time.sleep(max(0, min(30, deadline - time.monotonic())))
    raise ValueError('No terminal build service receipt arrived before the reporter deadline')


def bind_comparison_base(check, binding, repo_api, deadline):
    receipt = json.loads(check['output']['text'])
    base = receipt.get('base_sha')
    if not isinstance(base, str) or not SHA.fullmatch(base) or base == binding['tested_sha'] or base == '0' * 40:
        raise ValueError('the build service returned an invalid comparison base')
    remaining = deadline - time.monotonic()
    if remaining <= 0:
        raise ValueError('The CI job has reached its build service reporting deadline')
    tested = binding['tested_sha']
    comparison, _ = fetch(f'{repo_api}/compare/{base}...{tested}?per_page=1', timeout=min(15, remaining))
    if (time.monotonic() >= deadline or comparison.get('status') != 'ahead'
            or (comparison.get('merge_base_commit') or {}).get('sha') != base):
        raise ValueError('the build service comparison base is outside the tested history')
    binding['base_sha'] = base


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
            labels = details.get('failed_targets')
            if isinstance(labels, list) and len(labels) <= 50 and all(
                isinstance(label, str) and len(label) <= 240 and LABEL.fullmatch(label) for label in labels
            ):
                output['failed_targets'] = labels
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
