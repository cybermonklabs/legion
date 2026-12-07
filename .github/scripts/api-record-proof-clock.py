#!/usr/bin/env python3
"""Temporary clock checks of the API recorder proof, removed with
api-record-proof.yaml. It is no reader: it reads clock fields alone and decides no coverage.

Usage, by the tester from the proof head, over lines taken from the proof run's job logs:
    python3 .github/scripts/api-record-proof-clock.py <rows file>            # check each job
    python3 .github/scripts/api-record-proof-clock.py --controls <rows file> # and its 3 controls
    python3 .github/scripts/api-record-proof-clock.py --self-test            # exact arithmetic

A rows file holds job-log lines; each record is the JSON after the first `api-record: ` or
`api-inline: ` on its line, GitHub's timestamp and any unfinished output before it ignored, and
a line that starts with `{` is a record as it is. Each `proof-clock: ` line, the runner's
clocksource and clock_getres(CLOCK_MONOTONIC) from the proof's clock-source step, is printed
beside the results. For each job it prints its anchor (contract v8's seven fields), the
steps and clients whose rows used it, every row whose UTC field differs from
floor_us(W + (O - M) + m), and, in a job with no anchor, any offset or job start that is not
null. A row the final reader rejects, as the body-forged line is, may show as a discrepancy
here: this script does not read closes.

Controls (--controls): three copies of the anchored job with the most responses, as three faulty
recorders would write them, each of which must fail: every event's UTC field replaced by a
fresh Date.now() reading from Node; a second job_open with a differing anchor; every response
offset recomputed from its response_at. The last is found because W is whole milliseconds, so
an offset made from a microsecond UTC time gives (m + O - M) mod 1000 == 0 at every response,
while an offset read on the monotonic clock is E - O. That test applies to a job with ten or
more responses only.

Supply --recorder-commit <commit> --reader <candidate.py> --reader-version <version> to name
the recorder tree and final reader beside the result. Absent metadata is reported, not inferred.

Exit 0: every job passed (and, with --controls, every control failed); 1: a check failed;
2: no record or unusable input.
"""
import argparse
import calendar
import datetime
import hashlib
import json
import re
import subprocess
import sys
import time

ANCHOR_FIELDS = ('mono_clock', 'offset_origin_mono_ns', 'mono_ns', 'utc_ns', 'utc_source',
                 'utc_resolution_ns', 'sample_gap_ns')
EVENTS = (('request_start', 'request_offset_ns', 'request_started_at'),
          ('response', 'response_offset_ns', 'response_at'))
PREFIXES = ('api-record: ', 'api-inline: ')
INT64 = re.compile(r'^-?(0|[1-9][0-9]*)$')
UTC = re.compile(r'^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)\.(\d{6})Z$')
DETECT_MIN = 10


def int64(value, name):
    if not isinstance(value, str) or not INT64.match(value) or not -(1 << 63) <= int(value) < (1 << 63):
        raise ValueError(f'{name} is not a decimal INT64 string')
    return int(value)


def utc_from_ns(ns):
    """Epoch nanoseconds floored to the microsecond, as a six-digit UTC timestamp."""
    us = ns // 1000
    at = datetime.datetime(1970, 1, 1) + datetime.timedelta(microseconds=us)
    return at.strftime('%Y-%m-%dT%H:%M:%S.') + f'{at.microsecond:06d}Z'


def ns_from_utc(text):
    match = UTC.match(text or '')
    if not match:
        raise ValueError(f'{text!r} is not a six-digit UTC timestamp')
    seconds = calendar.timegm(time.strptime(match[1], '%Y-%m-%dT%H:%M:%S'))
    return (seconds * 1000000 + int(match[2])) * 1000


def anchor_of(summary):
    """The seven-field anchor, its integers read; a ValueError names what is wrong."""
    anchor = (summary or {}).get('clock_anchor') if isinstance(summary, dict) else None
    if anchor is None:
        return None
    if not isinstance(anchor, dict) or set(anchor) != set(ANCHOR_FIELDS):
        raise ValueError('clock_anchor does not hold exactly the seven contract fields')
    if anchor['mono_clock'] != 'CLOCK_MONOTONIC':
        raise ValueError('clock_anchor.mono_clock is not CLOCK_MONOTONIC')
    values = {name: int64(anchor[name], f'clock_anchor.{name}')
              for name in ('offset_origin_mono_ns', 'mono_ns', 'utc_ns', 'utc_resolution_ns', 'sample_gap_ns')}
    if values['utc_resolution_ns'] <= 0 or values['sample_gap_ns'] < 0:
        raise ValueError('clock_anchor resolution is not positive or its sample gap is negative')
    if not isinstance(anchor['utc_source'], str) or not anchor['utc_source']:
        raise ValueError('clock_anchor.utc_source is empty')
    return values


def mapped(anchor, m):
    return utc_from_ns(anchor['utc_ns'] + (anchor['offset_origin_mono_ns'] - anchor['mono_ns']) + m)


def parse(lines):
    rows, evidence = [], []
    for raw in lines:
        text = raw.rstrip('\r\n')
        if 'proof-clock: ' in text:
            evidence.append(text[text.index('proof-clock: '):])
            continue
        at = min((text.find(p) for p in PREFIXES if p in text), default=-1)
        payload = text[at:].split(': ', 1)[1] if at >= 0 else text if text.startswith('{') else None
        if payload is None:
            continue
        try:
            row = json.loads(payload)
        except ValueError:
            continue
        if isinstance(row, dict) and isinstance(row.get('job_instance_id'), str) and isinstance(row.get('kind'), str):
            rows.append(row)
    return rows, evidence


def jobs_of(rows):
    jobs = {}
    for row in rows:
        jobs.setdefault(row['job_instance_id'], []).append(row)
    return jobs


def check_job(rows):
    """Clock problems and clock evidence of one job, never a coverage verdict."""
    problems, notes = [], []
    seen = {}
    for row in rows:
        previous = seen.setdefault(row.get('observation_id'), row)
        if previous != row:
            problems.append(f'{row.get("observation_id")}: two different rows under one id')
    unique = {json.dumps(row, sort_keys=True): row for row in rows}
    opens = [row for row in unique.values() if row['kind'] == 'job_open']
    anchors = []
    for row in opens:
        try:
            anchors.append(anchor_of(row.get('summary')))
        except ValueError as err:
            problems.append(f'job_open {row.get("observation_id")}: {err}')
    distinct = {json.dumps(a, sort_keys=True) for a in anchors}
    if len(opens) != 1:
        problems.append(f'{len(opens)} job_open rows, not one')
    if len(distinct) > 1:
        problems.append(f'{len(distinct)} different anchors: a process sampled its own')
    anchor = anchors[0] if anchors and len(distinct) == 1 else None
    events = [(row, kind, offset, field) for row in seen.values()
              if row['kind'] in ('request_start', 'response') for kind, offset, field in EVENTS]
    users, responses, multiples = {}, 0, 0
    if anchor is None and not distinct - {'null'}:
        notes.append('no anchor: every offset and the job start must be null')
        for row in seen.values():
            if row.get('job_started_at') is not None:
                problems.append(f'{row["observation_id"]}: non-null job_started_at in a job with no anchor')
        for row, _, offset, _ in events:
            if row.get(offset) is not None:
                problems.append(f'{row["observation_id"]}: {offset} {row[offset]} in a job with no anchor')
    elif anchor is not None:
        notes.append('anchor ' + json.dumps(opens[0]['summary']['clock_anchor'], sort_keys=True))
        if anchor['utc_resolution_ns'] != 1000000 or anchor['utc_ns'] % 1000000:
            problems.append('the Date.now anchor is not an integer-millisecond sample with 1000000 ns resolution')
        expected_start = mapped(anchor, 0)
        for row in seen.values():
            if row.get('job_started_at') != expected_start:
                problems.append(f'{row["observation_id"]}: job_started_at {row.get("job_started_at")} '
                                f'is not the anchor origin, {expected_start}')
        for row, kind, offset, field in events:
            if row.get(offset) is None:
                # Contract v8 permits a wall-only event even in an anchored job. Its raw
                # timestamp stays visible, but supplies no direct monotonic mapping to check.
                if row.get(field) is not None:
                    notes.append(f'{row["observation_id"]}: wall-only {field}; no direct {offset}')
                continue
            try:
                m = int64(row[offset], offset)
            except ValueError as err:
                problems.append(f'{row["observation_id"]}: {err}')
                continue
            key = f'{row.get("step_key")} ({row.get("client")})'
            users[key] = users.get(key, 0) + 1
            if row.get(field) != mapped(anchor, m):
                problems.append(f'{row["observation_id"]}: {field} {row.get(field)}, the mapping gives {mapped(anchor, m)}')
            if row['kind'] == kind == 'response':
                responses += 1
                multiples += (m + anchor['offset_origin_mono_ns'] - anchor['mono_ns']) % 1000 == 0
        notes.append('Process ids are not recorded; step/client pairs identify the participating caller paths.')
        notes.append(f'used by {len(users)} step and client pairs: ' +
                     ', '.join(f'{key} x{count} event fields' for key, count in sorted(users.items())))
        if responses >= DETECT_MIN:
            notes.append(f'UTC-made offset test: {multiples} of {responses} responses have (m + O - M) mod 1000 == 0')
            if multiples == responses:
                problems.append('every response offset is a whole microsecond after W: offsets made from UTC times')
        else:
            notes.append(f'UTC-made offset test not applied: {responses} responses, fewer than {DETECT_MIN}')
    return problems, notes, anchor is not None, responses


def report(rows, evidence, out=print):
    failed = False
    revisions = sorted({str(row.get('workflow_revision')) for row in rows})
    out(f'Recorder revision(s) that ran (workflow_revision): {", ".join(revisions)}')
    for line in evidence or ['proof-clock: no clocksource or clock_getres line in the input']:
        out(line)
    for job, job_rows in sorted(jobs_of(rows).items()):
        problems, notes, _, _ = check_job(job_rows)
        first = job_rows[0]
        out(f'\n{job} {first.get("job_key")} {json.dumps(first.get("matrix"), sort_keys=True)}: '
            f'{"FAIL" if problems else "PASS"} ({len(job_rows)} lines)')
        for note in notes:
            out(f'  {note}')
        for problem in problems:
            out(f'  - {problem}')
        failed |= bool(problems)
    return failed


def date_now_samples(count):
    """A separate actual Date.now() read per control event, in one Node process."""
    output = subprocess.check_output([
        'node', '-e', 'console.log(JSON.stringify(Array.from({length:Number(process.argv[1])},'
        '()=>Date.now().toString())))', str(count)], text=True)
    return [int(value) * 1000000 for value in json.loads(output)]


def controls(rows, wall_samples=date_now_samples):
    """Three faulty copies of the anchored job with the most responses; each must fail."""
    candidates = []
    for job, job_rows in jobs_of(rows).items():
        problems, _, anchored, responses = check_job(job_rows)
        if anchored and not problems and responses >= DETECT_MIN:
            candidates.append((responses, job, job_rows))
    if not candidates:
        return None
    _, job, job_rows = max(candidates)
    anchor = anchor_of(next(r for r in job_rows if r['kind'] == 'job_open')['summary'])
    shift = anchor['offset_origin_mono_ns'] - anchor['mono_ns']
    walls = iter(wall_samples(len(job_rows) * 2 + 1))

    def fresh_wall(row):
        row = dict(row)
        for kind, _, field in EVENTS:
            if row['kind'] == kind and row.get(field) is not None:
                row[field] = utc_from_ns(next(walls))
        return row

    def second_anchor():
        open_row = next(r for r in job_rows if r['kind'] == 'job_open')
        other = json.loads(json.dumps(open_row))
        clock = other['summary']['clock_anchor']
        clock['mono_ns'] = str(int(clock['mono_ns']) + 1000)
        clock['utc_ns'] = str(next(walls))
        return job_rows + [other]

    def offsets_from_utc(row):
        row = dict(row)
        if row['kind'] == 'response' and row.get('response_offset_ns') is not None:
            row['response_offset_ns'] = str(ns_from_utc(row['response_at']) - anchor['utc_ns'] - shift)
        return row

    made = {
        'each event UTC field replaced by a fresh Date.now() reading': [fresh_wall(r) for r in job_rows],
        'a second job_open anchor that differs': second_anchor(),
        'each response offset recomputed from its response_at': [offsets_from_utc(r) for r in job_rows],
    }
    return job, {name: check_job(copy)[0] for name, copy in made.items()}


def self_test():
    """Exact integer readings, the negative floor and the three controls on fixed rows."""
    anchor_json = {'mono_clock': 'CLOCK_MONOTONIC', 'offset_origin_mono_ns': '5000000000',
                   'mono_ns': '10000000000', 'utc_ns': '1765000000000000000',
                   'utc_source': 'Date.now() integer milliseconds, times 1000000 to integer nanoseconds',
                   'utc_resolution_ns': '1000000', 'sample_gap_ns': '417'}
    anchor = anchor_of({'clock_anchor': anchor_json})
    checks = [
        mapped(anchor, 5000000123) == '2025-12-06T05:46:40.000000Z',
        mapped(anchor, 5000000987) == '2025-12-06T05:46:40.000000Z',
        mapped(anchor, 5000001000) == '2025-12-06T05:46:40.000001Z',
        utc_from_ns(-1) == '1969-12-31T23:59:59.999999Z',
        utc_from_ns(-1000) == '1969-12-31T23:59:59.999999Z',
        utc_from_ns(-1001) == '1969-12-31T23:59:59.999998Z',
        ns_from_utc('1969-12-31T23:59:59.999999Z') == -1000,
        mapped(anchor, 0) == '2025-12-06T05:46:35.000000Z',
    ]
    base = {'job_instance_id': 'self-test', 'job_key': 'self-test', 'matrix': None, 'workflow_revision': 'self-test',
            'step_key': 'step', 'client': 'node', 'request_offset_ns': None, 'response_offset_ns': None,
            'request_started_at': None, 'response_at': None, 'job_started_at': mapped(anchor, 0)}
    rows = [dict(base, kind='job_open', observation_id='self-test/open', summary={'clock_anchor': anchor_json})]
    for seq in range(1, 13):
        start, answer = 5000000000 + seq * 1000003 + 123, 5000000000 + seq * 1000003 + 987654
        rows.append(dict(base, kind='request_start', observation_id=f'self-test/{seq}/start',
                         request_offset_ns=str(start), request_started_at=mapped(anchor, start)))
        rows.append(dict(rows[-1], kind='response', observation_id=f'self-test/{seq}/response',
                         response_offset_ns=str(answer), response_at=mapped(anchor, answer)))
    problems, _, anchored, responses = check_job(rows)
    checks += [not problems, anchored, responses == 12]
    made = controls(rows, wall_samples=lambda count: [1765000123456000000] * count)
    checks += [made is not None and all(made[1].values())]
    wall_only = json.loads(json.dumps(rows))
    wall_only[-1]['response_offset_ns'] = None
    checks += [not check_job(wall_only)[0]]
    bare = [dict(base, kind='job_open', observation_id='bare/open', job_instance_id='bare', summary=None,
                 job_started_at=None),
            dict(base, kind='request_start', observation_id='bare/1/start', job_instance_id='bare',
                 request_started_at='2026-12-06T10:00:00.000001Z', job_started_at=None)]
    checks += [not check_job(bare)[0]]
    bare[1] = dict(bare[1], request_offset_ns='5')
    checks += [bool(check_job(bare)[0])]
    if not all(checks):
        print(f'self-test FAIL: checks {[i for i, ok in enumerate(checks) if not ok]}')
        return 1
    print(f'self-test PASS: {len(checks)} checks')
    return 0


def main(argv):
    if argv == ['--self-test']:
        return self_test()
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--controls', action='store_true')
    parser.add_argument('--recorder-commit', default='UNKNOWN (not supplied)')
    parser.add_argument('--reader')
    parser.add_argument('--reader-version', default='UNKNOWN (not supplied)')
    parser.add_argument('rows', help='job-log lines or JSONL; - reads stdin')
    args = parser.parse_args(argv)
    with (sys.stdin if args.rows == '-' else open(args.rows, encoding='utf-8', errors='replace')) as handle:
        rows, evidence = parse(handle)
    if not rows:
        print('no api-record or api-inline record in the input', file=sys.stderr)
        return 2
    print(f'Recorder directory commit: {args.recorder_commit}')
    print(f'Reader version: {args.reader_version}')
    if args.reader:
        with open(args.reader, 'rb') as handle:
            sha = hashlib.file_digest(handle, 'sha256').hexdigest()
        print(f'Reader SHA-256: {sha}')
    else:
        print('Reader SHA-256: UNKNOWN (candidate path not supplied)')
    failed = report(rows, evidence)
    if args.controls:
        made = controls(rows)
        if made is None:
            print(f'\nControls: FAIL, no anchored job passed with {DETECT_MIN} or more responses to copy')
            return 1
        job, results = made
        print(f'\nControls, each a faulty copy of {job}, each required to fail:')
        for name, problems in results.items():
            print(f'  {"failed, as required" if problems else "PASSED: the check misses this fault"}: {name}'
                  + (f' ({problems[0]})' if problems else ''))
            failed |= not problems
    return 1 if failed else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
