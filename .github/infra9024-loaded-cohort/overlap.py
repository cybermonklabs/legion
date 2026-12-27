import collections
import datetime as dt
import math
from pathlib import Path
import re
import subprocess
import xml.etree.ElementTree as ET


CASE = 'TestCollectionReclaimsAThousandFollowCyclesAndStagedRegistrations'


def varint(data, index):
    value = 0
    for shift in range(0, 70, 7):
        if index >= len(data):
            raise ValueError('truncated execution-log varint')
        byte = data[index]
        index += 1
        value |= (byte & 127) << shift
        if byte < 128:
            return value, index
    raise ValueError('oversized execution-log varint')


def fields(data):
    index = 0
    while index < len(data):
        tag, index = varint(data, index)
        wire = tag & 7
        if wire == 0:
            value, index = varint(data, index)
        elif wire in (1, 2, 5):
            if wire == 2:
                size, index = varint(data, index)
            else:
                size = 8 if wire == 1 else 4
            value = data[index:index + size]
            if len(value) != size:
                raise ValueError('truncated execution-log field')
            index += size
        else:
            raise ValueError(f'unsupported execution-log wire type {wire}')
        yield tag >> 3, value


def seconds(data):
    values = dict(fields(data))
    return values.get(1, 0) + values.get(2, 0) / 1e9


def actions(path):
    """Read TestRunner starts taken after resource admission and execution wall times."""
    result = subprocess.run(['zstd', '-dc', str(Path(path))], stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=True)
    data, index, rows = result.stdout, 0, []
    while index < len(data):
        size, index = varint(data, index)
        entry = data[index:index + size]
        if len(entry) != size:
            raise ValueError('truncated execution-log entry')
        index += size
        for number, value in fields(entry):
            if number != 7:
                continue
            spawn = {}
            arguments = []
            for key, item in fields(value):
                spawn.setdefault(key, item)
                if key == 1:
                    arguments.append(item)
            if spawn.get(8, b'').decode() != 'TestRunner':
                continue
            if any(b'generate-xml' in arg for arg in arguments):
                continue
            metrics = dict(fields(spawn[18]))
            start, wall = seconds(metrics[20]), seconds(metrics[8])
            if not math.isfinite(start) or not math.isfinite(wall) or start <= 0 or wall <= 0:
                raise ValueError('execution-log test time is invalid')
            rows.append(dict(label=spawn[7].decode(), start=start, wall=wall, end=start + wall,
                             exit_code=spawn.get(9, 0), runner=spawn.get(11, b'').decode()))
    return rows


def beside(rows, target, start=None, end=None):
    """Count running peers over a measured interval inside the target's action."""
    matches = [row for row in rows if row['label'] == target]
    if len(matches) != 1:
        raise ValueError('execution log has no unique part action')
    part = matches[0]
    start = part['start'] if start is None else start
    end = part['end'] if end is None else end
    if start > end or start < part['start'] - 0.001 or end > part['end'] + 0.001:
        raise ValueError('phase interval falls outside the part action')
    peers = [row for row in rows if row is not part and row['start'] < end and row['end'] > start]
    cuts = sorted({start, end, *(point for row in peers for point in (row['start'], row['end']) if start < point < end)})
    spans = collections.defaultdict(float)
    for left, right in zip(cuts, cuts[1:]):
        count = sum(row['start'] <= left and row['end'] >= right for row in peers)
        spans[count] += right - left
    return dict(start=start, end=end, duration=end - start,
                seconds_with_n_shards={str(count): value for count, value in sorted(spans.items())},
                seconds_with_at_least_three=sum(value for count, value in spans.items() if count >= 3))


def duration(text):
    matches = re.findall(r'([0-9]+(?:\.[0-9]+)?)(ns|us|µs|ms|s|m|h)', text)
    if not matches or ''.join(number + unit for number, unit in matches) != text:
        raise ValueError('invalid collection phase duration')
    factors = dict(ns=1e-9, us=1e-6, µs=1e-6, ms=1e-3, s=1, m=60, h=3600)
    return sum(float(number) * factors[unit] for number, unit in matches)


def phases(rows, target, log_path, xml_path):
    """Bound phase placement from action bounds, log clocks and phase durations."""
    action = next(row for row in rows if row['label'] == target)
    text = Path(log_path).read_text()
    phase_rows = []
    total = 0.0
    for match in re.finditer(r'^.*collection workload phase=(\S+) elapsed=(\S+).*$', text, re.M):
        elapsed = duration(match[2])
        phase_rows.append(dict(name=match[1], offset=total, elapsed=elapsed, position=match.start(), line=match[0]))
        total += elapsed
    if not phase_rows or phase_rows[0]['name'] != 'startup':
        raise ValueError('collection phase placement is unknown: startup marker is missing')
    lower, upper = action['start'], action['end'] - total
    anchors = []
    try:
        xml = ET.parse(xml_path).getroot()
        stamps = [suite.get('timestamp') for suite in xml.iter('testsuite') if suite.get('timestamp') and
                  any(case.get('name') == CASE for case in suite.iter('testcase'))]
        if len(stamps) == 1:
            stamp = dt.datetime.fromisoformat(stamps[0].replace('Z', '+00:00')).timestamp()
            anchors.append(dict(kind='Go XML run-event receipt timestamp', time=stamp, resolution_seconds=0.001,
                                bounds_phase_start=False, basis='The converter timestamps receipt of the RUN line, not the phase clock.'))
    except (OSError, ET.ParseError, ValueError):
        pass
    for match in re.finditer(r'^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d) ', text, re.M):
        stamp = dt.datetime.strptime(match[1], '%Y/%m/%d %H:%M:%S').replace(tzinfo=dt.timezone.utc).timestamp()
        before = [row for row in phase_rows if row['position'] < match.start()]
        after = [row for row in phase_rows if row['position'] > match.start()]
        previous = before[-1]['offset'] + before[-1]['elapsed'] if before else 0
        following = after[0]['offset'] + after[0]['elapsed'] if after else action['wall']
        lower, upper = max(lower, stamp - following), min(upper, stamp + 1 - previous)
        anchors.append(dict(kind='log UTC second bucket between phase markers', time=stamp, resolution_seconds=1))
    if upper < lower:
        raise ValueError('collection log clock conflicts with execution action clock')
    output = {}
    for row in phase_rows:
        left, right = upper + row['offset'], lower + row['offset'] + row['elapsed']
        if right < left:
            output[row['name']] = dict(placement='unknown', duration=row['elapsed'], truncated=False, reason='alignment uncertainty exceeds phase duration')
        else:
            widest = beside(rows, target, lower + row['offset'], upper + row['offset'] + row['elapsed'])
            output[row['name']] = dict(beside(rows, target, left, right), placement='bounded',
                                      seconds_with_at_least_three_at_most=widest['seconds_with_at_least_three'],
                                      reported_duration=row['elapsed'], truncated=False,
                                      uncertainty_seconds=upper - lower)
    worker = next((row for row in phase_rows if row['name'] == 'workers'), None)
    if worker is None:
        ended = re.search(r'^(?:\x16)?--- (?:PASS|FAIL): ' + CASE + r' \(', text, re.M)
        if ended:
            output['workers'] = dict(placement='unknown', truncated=True, reason='case ended before a worker phase could be identified')
            return dict(phase_intervals=output, raw_phase_lines=[row['line'] for row in phase_rows],
                        alignment=dict(case_start_lower=lower, case_start_upper=upper, uncertainty_seconds=upper - lower,
                                       anchors=anchors, basis='case-start clock and accumulated phase durations'))
        startup = phase_rows[0]
        begun = lower + startup['elapsed']
        completed = [duration(value) for value in re.findall(r'collection workload worker .*? elapsed=(\S+)', text)]
        supported = max((begun + elapsed for elapsed in completed), default=begun)
        for match in re.finditer(r'^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d) ', text, re.M):
            if match.start() > startup['position']:
                supported = max(supported, dt.datetime.strptime(match[1], '%Y/%m/%d %H:%M:%S').replace(tzinfo=dt.timezone.utc).timestamp())
        alarm = re.search(r'^panic: test timed out after [^\n]*\n\s*running tests:\n(?:[^\n]*\n)*?\s*' + CASE + r' \(([^)]+)\)', text, re.M)
        if alarm:
            supported = max(supported, lower + duration(alarm[1]) - 0.5)
        start, end = upper + startup['elapsed'], min(supported, action['end'])
        common = dict(truncated=True, possible_seconds_to_action_end=beside(rows, target, begun, action['end'])['seconds_with_at_least_three'],
                      bounds='The phase has no end record. Exposure is a lower bound up to the last retained evidence that workers still ran. possible_seconds_to_action_end is an upper bound and decides nothing.')
        if end > start:
            output['workers'] = dict(beside(rows, target, start, end), **common, placement='bounded', reported_duration=None,
                                     uncertainty_seconds=upper - lower)
        else:
            output['workers'] = dict(common, placement='unknown', reason='no retained evidence from inside the worker phase')
    return dict(phase_intervals=output, raw_phase_lines=[row['line'] for row in phase_rows],
                alignment=dict(case_start_lower=lower, case_start_upper=upper, uncertainty_seconds=upper - lower,
                               anchors=anchors, basis='Phase durations accumulated from startup, reconciled with UTC log buckets against post-admission action bounds. XML records converter receipt only and does not narrow phase placement. Gaps and clock resolution are excluded from the conservative overlap interval.'))


def observe(path, targets, part, log_path, xml_path):
    rows = actions(path)
    if collections.Counter(row['label'] for row in rows) != collections.Counter(targets):
        raise ValueError('execution log has missing, duplicate or unexpected test actions')
    result = dict(actions=rows, whole_action=beside(rows, part), loaded=None, classification='unknown',
                  rule='Demonstrated load is at least 20 worker-phase seconds with at least three selected peer shard actions. Twenty seconds is an engineering judgment chosen before execution, not a measured margin or deadline. Truncated measurements are lower bounds; unknown is never zero.')
    try:
        result.update(phases(rows, part, log_path, xml_path))
    except (ValueError, OSError) as error:
        result['reason'] = str(error)
        return result
    worker = result['phase_intervals']['workers']
    result.update(truncated=worker['truncated'], exposure_is_lower_bound=True)
    if worker['placement'] == 'unknown':
        result['reason'] = worker['reason']
        return result
    exposure = worker['seconds_with_at_least_three']
    demonstrated = exposure >= 20
    below = not worker['truncated'] and worker['seconds_with_at_least_three_at_most'] < 20
    result.update(worker_seconds_with_at_least_three=exposure, worker_duration=worker.get('reported_duration'),
                  worker_seconds_with_at_least_three_at_most=worker.get('seconds_with_at_least_three_at_most'),
                  loaded=True if demonstrated else False if below else None,
                  classification='demonstrated' if demonstrated else 'below_threshold' if below else 'unknown')
    return result
