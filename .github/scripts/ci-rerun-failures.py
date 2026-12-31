#!/usr/bin/env python3
"""Fail a re-run of a CI job when an earlier attempt of the same run recorded a failed test.

All attempts of one run test one tree. A test that failed in an earlier attempt and passes now is
flaky, so a re-run must not turn the check green.

`mark` runs in every attempt of every job that tests. It prints this job's failed tests from its
ci-failed-targets records into the job log: one marker line per failed test, then one end line
with the count of tests and of records it read. Job logs stay readable after "Re-run all jobs",
which deletes the artifacts of the earlier attempts.

`judge` runs in the ci job of attempt 2 and later. It lists the jobs of each earlier attempt, reads
the log of each job whose Build and test step ran, and fails on every test those markers name.
A job log that cannot be read, or that does not hold exactly one end line whose count matches its
test lines, is UNKNOWN and fails: a test that prints marker lines can make the check red, never green.
"""

import argparse
import json
import os
import re
import sys
import urllib.error
import urllib.request
from pathlib import Path

MARK = 'ci-rerun-failures/v1'
RECORD = re.compile(r'ci-failed-targets(?:-[a-z-]+)?\.json')
STAMP = re.compile(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z ')
TESTS_STEP = 'Build and test'
TEST_FAILURES = {'FAILED', 'TIMEOUT'}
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
            'Accept': 'application/vnd.github+json', 'Authorization': f'Bearer {self.token}',
            'User-Agent': 'legion-ci-rerun-failures', 'X-GitHub-Api-Version': '2022-11-28'})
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


def record_attempt(record, repository, run):
    run_id = record.get('run_id') if isinstance(record, dict) else None
    prefix = f'{repository}/{run}/'
    if not isinstance(run_id, str) or not run_id.startswith(prefix):
        return None
    attempt = run_id[len(prefix):].partition('/')[0]
    return int(attempt) if attempt.isdigit() else None


def records_in(directories):
    """(path, record) of each readable ci-failed-targets record in the directories and their folders."""
    found = []
    for directory in map(Path, directories):
        for path in sorted([*directory.glob('ci-failed-targets*.json'), *directory.glob('*/ci-failed-targets*.json')]):
            if not RECORD.fullmatch(path.name):
                continue
            try:
                found.append((path, json.loads(path.read_text(encoding='utf-8'))))
            except (OSError, ValueError):
                continue
    return found


def failed_tests(records):
    failed = {}
    for record in records:
        for row in record.get('failed_targets') or []:
            if (isinstance(row, dict) and row.get('kind') == 'test_failure' and row.get('status') in TEST_FAILURES
                    and isinstance(row.get('label'), str)):
                failed.setdefault(row['label'], row['status'])
    return failed


def mark(record_id, directories, out):
    if not record_id or any(character.isspace() for character in record_id):
        print(f'::error::{record_id!r} is no record id this step can mark.', file=out)
        return 1
    records = [record for _, record in records_in(directories)
               if isinstance(record, dict) and record.get('run_id') == record_id]
    failed = failed_tests(records)
    for label, status in sorted(failed.items()):
        print(marker({'kind': 'test', 'run_id': record_id, 'label': label, 'status': status}), file=out)
    print(marker({'kind': 'end', 'run_id': record_id, 'tests': len(failed), 'records': len(records)}), file=out)
    if not records:
        print(f'::warning::No ci-failed-targets record of {record_id} was found, so a later attempt of this run '
              'reads this job as UNKNOWN.', file=out)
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


def job_failures(text, prefix):
    """{label: status} that one job's log marks for the record ids under prefix; Unreadable if the
    log does not hold exactly one end line whose count matches its test lines."""
    found, malformed = markers(text)
    if malformed:
        raise Unreadable(f'{malformed} marker line{"" if malformed == 1 else "s"} that do not parse')
    own = [fields for fields in found if fields['run_id'].startswith(prefix)]
    ends = [fields for fields in own if fields.get('kind') == 'end']
    tests = [fields for fields in own if fields.get('kind') == 'test']
    if len(own) != len(ends) + len(tests):
        raise Unreadable('a marker line of an unknown kind')
    if len(ends) != 1:
        raise Unreadable(f'{len(ends)} end lines for {prefix}, not 1')
    count, read = ends[0].get('tests'), ends[0].get('records')
    if type(count) is not int or type(read) is not int:
        raise Unreadable('an end line without its counts')
    if read < 1:
        raise Unreadable('the job read no ci-failed-targets record')
    failed = {}
    for fields in tests:
        label, status = fields.get('label'), fields.get('status')
        if not isinstance(label, str) or status not in TEST_FAILURES or label in failed:
            raise Unreadable(f'a test line it cannot use: {fields}')
        failed[label] = status
    if len(failed) != count:
        raise Unreadable(f'{len(failed)} test lines where the end line counts {count}')
    return failed


def list_jobs(client, repository, run, attempt):
    jobs, total = [], None
    for page in range(1, MAX_JOBS // PAGE + 2):
        answer = client.json(f'repos/{repository}/actions/runs/{run}/attempts/{attempt}/jobs?per_page={PAGE}&page={page}')
        total = answer.get('total_count') if isinstance(answer, dict) else None
        rows = answer.get('jobs') if isinstance(answer, dict) else None
        if type(total) is not int or not isinstance(rows, list) or total > MAX_JOBS:
            raise Unreadable(f'the job listing of attempt {attempt} has no usable count or list')
        jobs += rows
        if len(jobs) >= total or not rows:
            break
    if len(jobs) != total:
        raise Unreadable(f'the job listing of attempt {attempt} gave {len(jobs)} of {total} jobs')
    return jobs


def tests_ran(job):
    return any(isinstance(step, dict) and step.get('name') == TESTS_STEP and step.get('conclusion') not in (None, 'skipped')
               for step in job.get('steps') or [])


def statuses_now(records):
    now = {}
    for record in records:
        for row in record.get('test_summaries') or []:
            if isinstance(row, dict) and isinstance(row.get('label'), str):
                now.setdefault(row['label'], row.get('status'))
        for row in record.get('failed_targets') or []:
            if isinstance(row, dict) and row.get('kind') == 'test_failure' and isinstance(row.get('label'), str):
                now[row['label']] = row.get('status')
    return now


def judge(repository, run, attempt, client, current, out):
    unknown = {earlier: [] for earlier in range(1, attempt)}
    failures = {earlier: {} for earlier in range(1, attempt)}
    read = {earlier: 0 for earlier in range(1, attempt)}
    jobs = {}
    for earlier in range(1, attempt):
        try:
            listed = list_jobs(client, repository, run, earlier)
        except (Unreadable, urllib.error.URLError, OSError, ValueError) as error:
            unknown[earlier].append(f'listing: {error}')
            continue
        for job in listed:
            if isinstance(job, dict) and job.get('id') is not None:
                # A re-run of failed jobs lists the jobs it did not run again under the new attempt.
                jobs.setdefault(job['id'], (earlier, job))
    for job_id, (listed_in, job) in sorted(jobs.items(), key=lambda item: str(item[0])):
        if not tests_ran(job):
            continue
        ran_in = job.get('run_attempt')
        label = f'job {job.get("name")!r} ({job_id})'
        if type(ran_in) is not int or ran_in not in unknown:
            unknown[listed_in].append(f'{label}: no earlier attempt number')
            continue
        try:
            text = client.log(job_id).decode('utf-8', 'replace')
            failed = job_failures(text, f'{repository}/{run}/{ran_in}/')
        except (Unreadable, urllib.error.URLError, OSError, ValueError) as error:
            unknown[ran_in].append(f'{label}: {error}')
            continue
        read[ran_in] += 1
        for name, status in failed.items():
            failures[ran_in].setdefault(name, status)
    now = statuses_now([record for _, record in records_in(current)
                        if record_attempt(record, repository, run) == attempt])
    failed = False
    for earlier in range(1, attempt):
        if unknown[earlier]:
            failed = True
            print(f'::error::UNKNOWN: attempt {earlier} of run {run} left no record of its failed tests that this '
                  f'step could read ({"; ".join(unknown[earlier])}). Without it this step cannot tell whether a test '
                  'failed in that attempt.', file=out)
        for name, status in sorted(failures[earlier].items()):
            failed = True
            result = now.get(name)
            if result == 'PASSED':
                later = f'passes in attempt {attempt}'
            elif result:
                later = f'fails in attempt {attempt} ({result})'
            else:
                later = f'has no result in attempt {attempt}'
            print(f'::error::{name} failed in attempt {earlier} of this run ({status}) and {later}.', file=out)
        if not unknown[earlier] and not failures[earlier]:
            count = read[earlier]
            print(f'Attempt {earlier} recorded no failed test ({count} job log{"" if count == 1 else "s"} read).', file=out)
    if failed:
        print('A test that fails and then passes on the same tree is flaky. A re-run of this run cannot pass '
              'while an earlier attempt recorded a failed test: fix the test at its cause and push.', file=out)
    return 1 if failed else 0


def main(argv=None, client=None, out=sys.stdout):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest='command', required=True)
    marking = commands.add_parser('mark', help="print this job's failed tests into its log")
    marking.add_argument('--record-id', required=True, help='the run_id that this job writes into its records')
    marking.add_argument('--records', action='append', required=True, help="directory of this job's records")
    judging = commands.add_parser('judge', help='fail on tests that failed in an earlier attempt')
    judging.add_argument('--repository', required=True)
    judging.add_argument('--run-id', required=True, type=int)
    judging.add_argument('--attempt', required=True, type=int)
    judging.add_argument('--current', action='append', default=[], help="directory of this attempt's records")
    judging.add_argument('--api-url', default='https://api.github.com')
    args = parser.parse_args(argv)
    if args.command == 'mark':
        return mark(args.record_id, args.records, out)
    if args.attempt < 2:
        print('This is the first attempt of the run; no earlier attempt to read.', file=out)
        return 0
    if client is None:
        token = os.environ.get('GITHUB_TOKEN')
        if not token:
            print('::error::UNKNOWN: GITHUB_TOKEN is not set, so no earlier attempt can be read.', file=out)
            return 1
        client = GitHubClient(args.api_url, token, args.repository)
    return judge(args.repository, args.run_id, args.attempt, client, args.current, out)


if __name__ == '__main__':
    sys.exit(main())
