#!/usr/bin/env python3
"""Hold a CI re-run red when it has an earlier test failure on the same inputs.

Each test job writes its recorded failures and tested merge to its log. A
re-run of all jobs can test a merge with a newer main, so a failure on a
different merge counts only if that test's inputs stayed the same. GitHub
can reuse an earlier job's log under a new job ID.
"""

import argparse
import json
import os
import re
import runpy
import subprocess
import sys
import urllib.error
import urllib.request
from pathlib import Path
from typing import NamedTuple

MARK = 'ci-rerun-failures/v2'
RECORD = 'ci-failed-targets.json'
SHA = re.compile(r'[0-9a-f]{40}')
STAMP = re.compile(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z ')
TESTS_STEP = 'Build and test'
PART_JOB = re.compile(r'package-part(?: \(([a-zA-Z0-9_-]+)\))?')
TEST_FAILURES = ('FAILED', 'TIMEOUT', 'FLAKY')
PAGE = 100
MAX_JOBS = 2000
MAX_LOG_BYTES = 512 << 20
REDIRECTS = {301, 302, 303, 307, 308}


class Unreadable(Exception):
    pass


class GitHubClient:
    def __init__(self, api_url, token, repository='', api_open=None, plain_open=None):
        self.api_url = api_url.rstrip('/')
        self.token = token
        self.repository = repository

        class NoRedirect(urllib.request.HTTPRedirectHandler):
            def redirect_request(self, *args, **kwargs):
                return None

        self.api_open = api_open or urllib.request.build_opener(NoRedirect).open
        self.plain_open = plain_open or urllib.request.urlopen

    def request(self, path):
        request = urllib.request.Request(f'{self.api_url}/{path}', headers={
            'Accept': 'application/vnd.github+json', 'User-Agent': 'legion-ci-rerun-failures',
            'X-GitHub-Api-Version': '2022-11-28'})
        request.add_unredirected_header('Authorization', f'Bearer {self.token}')
        try:
            with self.api_open(request, timeout=60) as response:
                return response.read(MAX_LOG_BYTES)
        except urllib.error.HTTPError as error:
            location = error.headers.get('Location') if error.headers else None
            if error.code not in REDIRECTS or not location:
                raise
        # The log store takes its own signed address, and must not get the repository token.
        plain = urllib.request.Request(location, headers={'User-Agent': 'legion-ci-rerun-failures'})
        plain.add_header('Authorization', f'Bearer {self.token}')
        with self.plain_open(plain, timeout=300) as response:
            return response.read(MAX_LOG_BYTES)

    def json(self, path):
        return json.loads(self.request(path))

    def log(self, job):
        return self.request(f'repos/{self.repository}/actions/jobs/{job}/logs')


def marker(fields):
    return f'{MARK} {json.dumps(fields, sort_keys=True, separators=(",", ":"))}'


def valid_sha(value):
    return isinstance(value, str) and SHA.fullmatch(value) is not None


def record_attempt(run_id, repository, run):
    prefix = f'{repository}/{run}/'
    if not isinstance(run_id, str) or not run_id.startswith(prefix):
        return None
    attempt, _, job = run_id[len(prefix):].partition('/')
    if not re.fullmatch(r'[1-9][0-9]{0,8}', attempt) or not re.fullmatch(r'[a-zA-Z0-9_-]+', job):
        return None
    return int(attempt)


def read_record(path):
    record = json.loads(path.read_text(encoding='utf-8'))
    if (not isinstance(record, dict) or type(record.get('version')) is not int or
            record['version'] != 1 or record.get('producer') != 'github-actions'):
        raise Unreadable('invalid version or producer in ci-failed-targets.json')
    return record


def rows(record, key):
    value = record.get(key)
    if not isinstance(value, list) or any(not isinstance(row, dict) for row in value):
        raise Unreadable(f'invalid {key} in ci-failed-targets.json')
    return value


def failed_tests(record):
    failed = {}
    for row in rows(record, 'test_summaries') + rows(record, 'test_attempts') + [
        row for row in rows(record, 'failed_targets') if row.get('kind') == 'test_failure'
    ]:
        label, status = row.get('label'), row.get('status')
        if not isinstance(label, str) or not isinstance(status, str):
            raise Unreadable('invalid test result in ci-failed-targets.json')
        if status in TEST_FAILURES:
            failed.setdefault(label, status)
    return failed


def record_problem(record, failed):
    command, termination = record.get('command'), record.get('termination')
    if command is None and termination == 'not_started':
        return None
    if command not in ('build', 'test'):
        return 'ci-failed-targets.json has no valid command'
    if record.get('events_read') is not True:
        return 'the Bazel command started but no events could be read'
    if termination != 'exited' or record.get('event_file') != 'complete':
        return 'the Bazel command did not leave a complete report'
    if command == 'test' and record.get('exit_code') == 3 and not failed:
        return 'Bazel reported a test failure without a failed test result'
    return None


def mark(record_id, directory, head, base, out):
    failed, error = {}, None
    try:
        record = read_record(directory / RECORD)
        if (not valid_sha(head) or not valid_sha(base) or record.get('run_id') != record_id or
                record.get('head_sha') != head or record.get('base_sha') != base):
            raise Unreadable('ci-failed-targets.json does not match this job, tested merge and base')
        failed = failed_tests(record)
        error = record_problem(record, failed)
    except (OSError, ValueError, Unreadable) as problem:
        error = f'cannot read ci-failed-targets.json ({type(problem).__name__})'
        if isinstance(problem, Unreadable):
            error = str(problem)
    identity = {'run_id': record_id, 'head': head, 'base': base}
    for label, status in sorted(failed.items()):
        print(marker(dict(identity, kind='test', label=label, status=status)), file=out)
    print(marker(dict(identity, kind='end', tests=len(failed), error=error)), file=out)
    if error:
        print(f'::warning::UNKNOWN: {error}', file=out)
    return 0


def markers(text):
    """The marker objects in a job log, and the count of marker lines that do not parse."""
    found, malformed = [], 0
    for line in text.splitlines():
        line = line.lstrip('\ufeff').rstrip('\r')
        stamp = STAMP.match(line)
        if stamp:
            line = line[stamp.end():]
        if not line.startswith(MARK + ' '):
            continue
        try:
            fields = json.loads(line[len(MARK) + 1:])
        except ValueError:
            malformed += 1
            continue
        if not isinstance(fields, dict) or not isinstance(fields.get('run_id'), str):
            malformed += 1
            continue
        found.append(fields)
    return found, malformed


class JobRecord(NamedTuple):
    run_id: str
    attempt: int
    head: str
    base: str
    failed: dict
    error: str | None


def job_failures(text, repository, run, earlier):
    found, malformed = markers(text)
    if malformed:
        raise Unreadable(f'{malformed} marker lines do not parse')
    prefix = f'{repository}/{run}/'
    found = [fields for fields in found if fields['run_id'].startswith(prefix)]
    ends = [fields for fields in found if fields.get('kind') == 'end']
    if len(ends) != 1:
        raise Unreadable(f'{len(ends)} end lines, expected one')
    end = ends[0]
    run_id, head, base = end.get('run_id'), end.get('head'), end.get('base')
    recorded_attempt = record_attempt(run_id, repository, run)
    if not recorded_attempt or recorded_attempt > earlier or not valid_sha(head) or not valid_sha(base):
        raise Unreadable('the log does not identify a tested merge of this or an earlier attempt')
    count, error = end.get('tests'), end.get('error')
    if type(count) is not int or count != len(found) - 1 or 'error' not in end or (
        error is not None and not isinstance(error, str)
    ):
        raise Unreadable('the end marker does not match the test lines or report state')
    failed = {}
    for fields in found:
        if fields is end:
            continue
        label, status = fields.get('label'), fields.get('status')
        if (fields.get('kind') != 'test' or (fields.get('run_id'), fields.get('head'), fields.get('base')) !=
                (run_id, head, base) or not isinstance(label, str) or status not in TEST_FAILURES or label in failed):
            raise Unreadable('a test marker does not match its end marker or repeats a test')
        failed[label] = status
    return JobRecord(run_id, recorded_attempt, head, base, failed, error)


def list_jobs(client, repository, run, attempt):
    jobs, total = [], None
    for page in range(1, MAX_JOBS // PAGE + 2):
        answer = client.json(f'repos/{repository}/actions/runs/{run}/attempts/{attempt}/jobs?per_page={PAGE}&page={page}')
        total = answer.get('total_count') if isinstance(answer, dict) else None
        rows = answer.get('jobs') if isinstance(answer, dict) else None
        if type(total) is not int or not 0 < total <= MAX_JOBS or not isinstance(rows, list):
            raise Unreadable(f'the job listing of attempt {attempt} has no usable count or list')
        jobs += rows
        if len(jobs) >= total or not rows:
            break
    if len(jobs) != total:
        raise Unreadable(f'the job listing of attempt {attempt} gave {len(jobs)} of {total} jobs')
    return jobs


def testing_step(job):
    if job.get('conclusion') == 'skipped':
        return None
    steps = job.get('steps')
    if not isinstance(steps, list):
        steps = []
    matching = [step for step in steps if isinstance(step, dict) and step.get('name') == TESTS_STEP]
    if len(matching) == 1:
        conclusion = matching[0].get('conclusion')
        if conclusion == 'skipped':
            return None
        if not isinstance(conclusion, str) or not conclusion:
            raise Unreadable('Build and test has no conclusion')
        return conclusion
    name = job.get('name')
    short_name = name.rsplit(' / ', 1)[-1] if isinstance(name, str) else ''
    if matching or short_name == 'ci' or PART_JOB.fullmatch(short_name):
        raise Unreadable('the job does not have exactly one Build and test step')
    return None


def matches_job(record, name):
    if not isinstance(name, str):
        return False
    name = name.rsplit(' / ', 1)[-1]
    suffix = record.run_id.rsplit('/', 1)[-1]
    if name == 'ci':
        return suffix in ('ci', 'ci-larger')
    part = PART_JOB.fullmatch(name)
    return part is not None and part[1] is not None and suffix == f'package-part-part-{record.attempt}-{part[1]}'


def statuses_now(directories, repository, run, attempt, head):
    now = {}
    for directory in map(Path, directories):
        for path in [directory / RECORD, *directory.glob(f'*/{RECORD}')]:
            try:
                record = read_record(path)
                if record_attempt(record.get('run_id'), repository, run) != attempt or record.get('head_sha') != head:
                    continue
                for row in rows(record, 'test_summaries'):
                    if isinstance(row.get('label'), str) and isinstance(row.get('status'), str):
                        now.setdefault(row['label'], row['status'])
                now.update(failed_tests(record))
            except (OSError, ValueError, Unreadable):
                continue
    return now


def prior_results(repository, run, attempt, client):
    unknown = {earlier: [] for earlier in range(1, attempt)}
    results = {}
    logs = {}
    reused = {earlier: set() for earlier in unknown}
    for earlier in unknown:
        try:
            listed = list_jobs(client, repository, run, earlier)
        except (Unreadable, OSError, ValueError) as error:
            unknown[earlier].append(f'listing: {error}')
            continue
        for job in listed:
            if not isinstance(job, dict) or type(job.get('id')) is not int or job['id'] < 1:
                unknown[earlier].append('job listing contains no usable job ID')
                continue
            job_id = job['id']
            label = f'job {job.get("name")!r} ({job_id})'
            try:
                if testing_step(job) is None:
                    continue
                if job_id not in logs:
                    try:
                        logs[job_id] = job_failures(client.log(job_id).decode('utf-8', 'replace'),
                                                    repository, run, attempt - 1)
                    except (Unreadable, OSError, ValueError) as error:
                        logs[job_id] = str(error)
                record = logs[job_id]
                if isinstance(record, str):
                    raise Unreadable(record)
                if record.attempt > earlier:
                    raise Unreadable('the log belongs to a later attempt')
                if not matches_job(record, job.get('name')):
                    raise Unreadable('the log belongs to a different job')
                # A kept job can have a new ID. Its log identifies the original execution.
                if record.run_id in results and results[record.run_id] != record:
                    raise Unreadable('two logs for one execution disagree')
                results[record.run_id] = record
                if record.attempt < earlier:
                    reused[earlier].add(record.run_id)
            except (Unreadable, OSError, ValueError) as error:
                unknown[earlier].append(f'{label}: {error}')
    return results, unknown, reused


def compare_failures(records, head, compare):
    labels_by_merge = {}
    for record in records:
        if record.head != head and record.failed:
            labels_by_merge.setdefault((record.head, record.base), set()).update(record.failed)
    changed = {}
    for (previous, base), labels in labels_by_merge.items():
        try:
            changed[previous, base] = compare(previous, base, labels) if compare else {}
        except (OSError, ValueError, subprocess.SubprocessError):
            changed[previous, base] = {}
    return changed


def judge(repository, run, attempt, history, current, out, *, head, compare):
    if not valid_sha(head):
        print('::error::UNKNOWN: this job did not identify its tested merge.', file=out)
        return 1
    results, unknown, reused = history
    changed = compare_failures(results.values(), head, compare)
    now = statuses_now(current, repository, run, attempt, head)
    failed = False
    for earlier, errors in unknown.items():
        records = [record for record in results.values() if record.attempt == earlier]
        reported = set()
        for record in records:
            if record.error is not None:
                errors.append(f'{record.run_id}: {record.error}')
            for name, status in sorted(record.failed.items()):
                if (name, record.head) in reported:
                    continue
                reported.add((name, record.head))
                if record.head != head:
                    result = changed[record.head, record.base].get(name)
                    if result is True:
                        print(f'{name} failed in attempt {earlier} ({status}). Its inputs changed in {head}.', file=out)
                        continue
                    if result is not False:
                        errors.append(f'{name} failed ({status}); cannot compare its inputs in {record.head} and {head}')
                        continue
                failed = True
                current_status = now.get(name)
                if current_status == 'PASSED':
                    later = f'passes in attempt {attempt}'
                elif current_status:
                    later = f'fails in attempt {attempt} ({current_status})'
                else:
                    later = f'has no result in attempt {attempt}'
                print(f'::error::{name} failed in attempt {earlier} of this run ({status}) and {later}.', file=out)
        if errors:
            print(f'::error::UNKNOWN: cannot judge all test results of attempt {earlier} of run {run}: {"; ".join(errors)}.',
                  file=out)
        elif not reported:
            if records:
                count = len(records)
                print(f'Attempt {earlier} recorded no failed test ({count} job log{"" if count == 1 else "s"} read).', file=out)
            elif reused[earlier]:
                print(f'Attempt {earlier} reused {len(reused[earlier])} earlier job logs.', file=out)
            else:
                print(f'No Build and test step ran in attempt {earlier}.', file=out)
    if failed:
        print('Fix the recorded test failures before re-running with the same test inputs.', file=out)
    if any(unknown.values()):
        print('To replace unreadable earlier results, start a new run by pushing a commit or reopening the pull request.',
              file=out)
    return 1 if failed or any(unknown.values()) else 0


def write_history(path, repository, run, attempt, client):
    results, unknown, reused = prior_results(repository, run, attempt, client)
    report = dict(repository=repository, run=run, attempt=attempt,
                  results=[record._asdict() for record in results.values()], unknown=unknown,
                  reused={number: sorted(ids) for number, ids in reused.items()})
    path.write_text(json.dumps(report), encoding='utf-8')


def read_history(path, repository, run, attempt):
    report = json.loads(path.read_text(encoding='utf-8'))
    if (report['repository'], report['run'], report['attempt']) != (repository, run, attempt):
        raise Unreadable('job logs came from a different run or attempt')
    records = [JobRecord(**record) for record in report['results']]
    unknown = {earlier: report['unknown'][str(earlier)] for earlier in range(1, attempt)}
    reused = {earlier: report['reused'][str(earlier)] for earlier in unknown}
    return {record.run_id: record for record in records}, unknown, reused


def main(argv=None, out=sys.stdout):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest='command', required=True)
    marking = commands.add_parser('mark', help="print this job's failed tests into its log")
    marking.add_argument('--record-id', required=True, help='the run_id that this job writes into its records')
    marking.add_argument('--records', required=True, type=Path, help="this job's records directory")
    marking.add_argument('--tested-sha', required=True)
    marking.add_argument('--base-sha', required=True)
    reader = commands.add_parser('read', help='read earlier job logs without running Bazel')
    reader.add_argument('--api-url', default='https://api.github.com')
    judging = commands.add_parser('judge', help='fail on tests that failed in an earlier attempt')
    for command in (reader, judging):
        command.add_argument('--repository', required=True)
        command.add_argument('--run-id', required=True, type=int)
        command.add_argument('--attempt', required=True, type=int)
        command.add_argument('--report', required=True, type=Path)
    judging.add_argument('--current', action='append', default=[], help="directory of this attempt's records")
    judging.add_argument('--tested-sha', required=True)
    judging.add_argument('--pr-head', required=True)
    judging.add_argument('--tested-worktree', required=True, type=Path)
    args = parser.parse_args(argv)
    if args.command == 'mark':
        return mark(args.record_id, args.records, args.tested_sha, args.base_sha, out)
    if args.attempt < 2:
        print('This is the first attempt of the run; no earlier attempt to read.', file=out)
        return 0
    if args.command == 'read':
        token = os.environ.get('GITHUB_TOKEN')
        if not token:
            print('::error::UNKNOWN: GITHUB_TOKEN is not set, so no earlier attempt can be read.', file=out)
            return 1
        write_history(args.report, args.repository, args.run_id, args.attempt,
                      GitHubClient(args.api_url, token, args.repository))
        return 0
    try:
        history = read_history(args.report, args.repository, args.run_id, args.attempt)
    except (OSError, Unreadable, ValueError, TypeError, KeyError):
        print('::error::UNKNOWN: this attempt has no readable report of earlier jobs.', file=out)
        return 1
    inputs = None

    def compare(previous, base, labels):
        nonlocal inputs
        if inputs is None:
            inputs = runpy.run_path(str(Path(__file__).with_name('ci-rerun-inputs.py')))['Inputs'](
                args.tested_worktree, args.tested_sha, args.pr_head)
        return inputs.changed(previous, base, labels)

    return judge(args.repository, args.run_id, args.attempt, history, args.current, out,
                 head=args.tested_sha, compare=compare)


if __name__ == '__main__':
    sys.exit(main())
