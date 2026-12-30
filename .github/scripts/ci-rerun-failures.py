#!/usr/bin/env python3
"""Fail a re-run of a CI job when an earlier attempt of the same run recorded a failed test.

All attempts of one run test one tree. A test that failed in an earlier attempt and passes now is
flaky, so a re-run must not turn the check green. Every earlier attempt must have left a record that
this script can read; without one it cannot tell, and it fails with UNKNOWN.
"""

import argparse
import io
import json
import os
import re
import sys
import urllib.error
import urllib.request
import zipfile
from pathlib import Path

RECORD = re.compile(r'ci-failed-targets(?:-[a-z-]+)?\.json')
PART = re.compile(r'bazel-bep-part-(\d+)-.+')
TEST_FAILURES = {'FAILED', 'TIMEOUT'}
PAGE = 100
MAX_ARTIFACTS = 2000
MAX_RECORD_BYTES = 64 << 20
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
                return response.read()
        except urllib.error.HTTPError as error:
            location = error.headers.get('Location') if error.headers else None
            if error.code not in REDIRECTS or not location:
                raise
        # The artifact store takes its own signed address, and must not get the repository token.
        plain = urllib.request.Request(location, headers={'User-Agent': 'legion-ci-rerun-failures'})
        with self.plain_open(plain, timeout=300) as response:
            return response.read()

    def json(self, path):
        return json.loads(self.request(path))

    def download(self, artifact):
        return self.request(f'repos/{self.repository}/actions/artifacts/{artifact}/zip')


def list_artifacts(client, repository, run):
    artifacts, total = [], None
    for page in range(1, MAX_ARTIFACTS // PAGE + 2):
        answer = client.json(f'repos/{repository}/actions/runs/{run}/artifacts?per_page={PAGE}&page={page}')
        total = answer.get('total_count')
        rows = answer.get('artifacts')
        if type(total) is not int or not isinstance(rows, list) or total > MAX_ARTIFACTS:
            raise Unreadable(f'the artifact listing of run {run} has no usable count or list')
        artifacts += rows
        if len(artifacts) >= total or not rows:
            break
    if len(artifacts) != total:
        raise Unreadable(f'the artifact listing of run {run} gave {len(artifacts)} of {total} artifacts')
    return artifacts


def record_attempt(record, repository, run):
    run_id = record.get('run_id') if isinstance(record, dict) else None
    prefix = f'{repository}/{run}/'
    if not isinstance(run_id, str) or not run_id.startswith(prefix):
        return None
    attempt = run_id[len(prefix):].partition('/')[0]
    return int(attempt) if attempt.isdigit() else None


def read_records(data):
    """The ci-failed-targets records at the top of one artifact archive."""
    try:
        archive = zipfile.ZipFile(io.BytesIO(data))
        records = []
        for member in archive.infolist():
            if RECORD.fullmatch(member.filename) and member.file_size <= MAX_RECORD_BYTES:
                records.append((member.filename, json.loads(archive.read(member))))
        return records
    except (zipfile.BadZipFile, ValueError, OSError) as error:
        raise Unreadable(f'cannot read the archive: {error}') from error


def local_records(directories, repository, run, attempt):
    found = []
    for directory in map(Path, directories):
        for path in sorted([*directory.glob('ci-failed-targets*.json'), *directory.glob('*/ci-failed-targets*.json')]):
            if not RECORD.fullmatch(path.name):
                continue
            try:
                record = json.loads(path.read_text(encoding='utf-8'))
            except (OSError, ValueError):
                continue
            if record_attempt(record, repository, run) == attempt:
                found.append(record)
    return found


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


def judge(repository, run, attempt, artifact_name, client, current, out):
    unknown = {}
    records = {earlier: [] for earlier in range(1, attempt)}
    try:
        artifacts = list_artifacts(client, repository, run)
    except (Unreadable, urllib.error.URLError, OSError, ValueError) as error:
        artifacts = []
        for earlier in records:
            unknown.setdefault(earlier, []).append(f'listing: {error}')
    for artifact in artifacts:
        name = artifact.get('name')
        part = PART.fullmatch(name or '')
        if part:
            if int(part[1]) >= attempt:
                continue
            expected = int(part[1])
        elif name == artifact_name:
            expected = None
        else:
            continue
        label = f'artifact {name} ({artifact.get("id")})'
        try:
            if artifact.get('expired'):
                raise Unreadable('expired')
            found = read_records(client.download(artifact['id']))
        except (Unreadable, urllib.error.URLError, OSError, KeyError) as error:
            for earlier in ([expected] if expected else records):
                unknown.setdefault(earlier, []).append(f'{label}: {error}')
            continue
        for member, record in found:
            earlier = record_attempt(record, repository, run)
            if earlier in records and (expected is None or expected == earlier):
                records[earlier].append((f'{label} {member}', record))
    now = statuses_now(local_records(current, repository, run, attempt))
    failed = False
    for earlier, read in records.items():
        if not read:
            failed = True
            reasons = '; '.join(unknown.get(earlier, [])) or 'no artifact of this run holds one'
            print(f'::error::UNKNOWN: attempt {earlier} of run {run} left no record that this step could read. '
                  f'Without it this step cannot tell whether a test failed in that attempt ({reasons}).', file=out)
            continue
        tests, builds = {}, set()
        for _, record in read:
            for row in record.get('failed_targets') or []:
                if not isinstance(row, dict) or not isinstance(row.get('label'), str):
                    continue
                if row.get('kind') == 'test_failure' and row.get('status') in TEST_FAILURES:
                    tests.setdefault(row['label'], row['status'])
                elif row.get('kind') == 'build_failure':
                    builds.add(row['label'])
        for label in sorted(builds - tests.keys()):
            print(f'::warning::{label} failed to build in attempt {earlier} of this run; this step judges tests only.', file=out)
        for label, status in sorted(tests.items()):
            failed = True
            current_status = now.get(label)
            if current_status == 'PASSED':
                later = f'passes in attempt {attempt}'
            elif current_status:
                later = f'fails in attempt {attempt} ({current_status})'
            else:
                later = f'has no result in attempt {attempt}'
            print(f'::error::{label} failed in attempt {earlier} of this run ({status}) and {later}.', file=out)
        if not tests:
            count = len(read)
            print(f'Attempt {earlier} recorded no failed test ({count} record{"" if count == 1 else "s"} read).', file=out)
    if failed:
        print('A test that fails and then passes on the same tree is flaky. A re-run of this run cannot pass '
              'while an earlier attempt recorded a failed test: fix the test at its cause and push.', file=out)
    return 1 if failed else 0


def main(argv=None, client=None, out=sys.stdout):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repository', required=True)
    parser.add_argument('--run-id', required=True, type=int)
    parser.add_argument('--attempt', required=True, type=int)
    parser.add_argument('--artifact', required=True, help='name of the artifact that this job uploads')
    parser.add_argument('--current', action='append', default=[], help='directory of this attempt\'s records')
    parser.add_argument('--api-url', default='https://api.github.com')
    args = parser.parse_args(argv)
    if args.attempt < 2:
        print('This is the first attempt of the run; no earlier attempt to read.', file=out)
        return 0
    if client is None:
        token = os.environ.get('GITHUB_TOKEN')
        if not token:
            print('::error::UNKNOWN: GITHUB_TOKEN is not set, so no earlier attempt can be read.', file=out)
            return 1
        client = GitHubClient(args.api_url, token, args.repository)
    return judge(args.repository, args.run_id, args.attempt, args.artifact, client, args.current, out)


if __name__ == '__main__':
    sys.exit(main())
