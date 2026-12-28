import argparse
import collections
import io
import json
import re
import tarfile
import zipfile
from pathlib import Path


BASE = 'e2e_full_shard_1001'
MATCH = {
    'e2e_spec_activity', 'e2e_spec_ask_card_rewrite_instructions',
    'e2e_spec_editor_flush_part_1', 'e2e_spec_editor_flush_part_2',
    'e2e_spec_editor_flush_part_3', 'e2e_spec_reference_picker_part_1',
    'e2e_spec_reference_picker_part_2',
}
FOCUS = {'e2e_spec_focus_after_landing_part_1', 'e2e_spec_focus_after_landing_part_2'}
PASS_LINE = re.compile(r'^\s*[✓✔]\s+\d+\s+\[([^\]]+)\] › e2e/(.+?):\d+:\d+ › (.+) \([\d.]+[ms]+\)$')


def only(items, description):
    if len(items) != 1:
        raise ValueError(f'UNKNOWN {description}: expected one, got {len(items)}')
    return items[0]


def read_archive(path):
    with tarfile.open(path) as archive:
        files = {}
        for member in archive:
            if member.isfile():
                name = member.name.removeprefix('mainwatch/').removeprefix('browser-selection-d57/')
                if name in files:
                    raise ValueError(f'duplicate archive member: {name}')
                files[name] = archive.extractfile(member).read()
        return files


def json_lines(data):
    return [json.loads(line) for line in data.splitlines()]


def require_same(expected, actual, description):
    if not expected or not actual:
        raise ValueError(f'UNKNOWN {description}: empty expected or observed population')
    if expected != actual:
        raise ValueError(f'{description}: missing {list((expected - actual).elements())!r}, extra {list((actual - expected).elements())!r}')


def test_ids(project, entries, path=()):
    for entry in entries:
        title = entry.get('title')
        titles = (*path, title) if title else path
        if 'testId' in entry:
            yield entry['testId'], (project, *titles)
        else:
            yield from test_ids(project, entry.get('entries', []), titles)


def terminal_rows(blob):
    with zipfile.ZipFile(io.BytesIO(blob)) as archive:
        events = json_lines(archive.read('report.jsonl'))
    project_ids = {}
    begun = {}
    ended = {}
    for event in events:
        method = event['method']
        params = event.get('params', {})
        if method == 'onProject':
            project = params['project']
            project_ids.update(test_ids(project['name'], project['suites']))
        elif method == 'onTestBegin':
            result = params['result']
            if result['retry'] != 0 or result['id'] in begun:
                raise ValueError('Unexpected retry or duplicate begin event')
            begun[result['id']] = params['testId']
        elif method == 'onTestEnd':
            result = params['result']
            if result['status'] != 'passed' or result['id'] in ended:
                raise ValueError('Unexpected failing, skipped or duplicate terminal status')
            ended[result['id']] = params['test']['testId']
    only([event for event in events if event['method'] == 'onEnd'], 'terminal report end')
    if not begun or begun != ended:
        raise ValueError('UNKNOWN native report: incomplete terminal events')
    return collections.Counter(project_ids[test_id] for test_id in ended.values())


def read_arm(files, arm, labels):
    results = {}
    for event in json_lines(files[f'{arm}/bep.json']):
        result = event.get('testResult')
        if result is None:
            continue
        label = event['id']['testResult']['label'].removeprefix('//packages/dispatch:')
        if label not in labels:
            continue
        if label in results or result.get('cachedLocally') or result['executionInfo'].get('cachedRemotely'):
            raise ValueError(f'{arm} {label}: duplicate or cached result')
        results[label] = result['status']
    require_same(collections.Counter(labels), collections.Counter(results.keys()), f'{arm} target list')
    selected = {}
    placed = collections.Counter()
    terminal = collections.Counter()
    per_target = {}
    for label, status in sorted(results.items()):
        folder = f'{arm}/testlogs/packages/dispatch/{label}/'
        outputs = {name: data for name, data in files.items() if name.startswith(folder + 'test.outputs/')}
        seen = {}
        for kind in ('selection', 'ran'):
            lists = [data for name, data in outputs.items() if name.endswith(f'.{kind}.jsonl')]
            seen[kind] = collections.Counter(tuple(row) for row in json_lines(only(lists, f'{label} {kind}'))) if lists else collections.Counter()
        for spec in sorted({row[1] for row in seen['selection']}):
            same_spec = collections.Counter({row: n for row, n in seen['selection'].items() if row[1] == spec})
            require_same(selected.setdefault(spec, same_spec), same_spec, f'{label}: repeated selection for {spec}')
        blobs = [data for name, data in outputs.items() if '/blob-report/' in name and name.endswith('.zip')]
        done = collections.Counter()
        if status == 'PASSED':
            done = terminal_rows(only(blobs, f'{label} terminal blob'))
            require_same(seen['ran'], done, f'{label} placement against terminal rows')
        else:
            if status != 'TIMEOUT' or blobs:
                raise ValueError(f'{label}: unexpected {status} or terminal blob')
        stdout_names = collections.defaultdict(list)
        for row in seen['ran']:
            stdout_names[row[0], row[1], ' › '.join(row[2:])].append(row)
        passed_stdout = collections.Counter()
        for line in files[folder + 'test.log'].decode().splitlines():
            passed = PASS_LINE.match(line)
            if passed:
                passed_stdout[only(stdout_names[passed.groups()], f'{label} stdout case {passed.groups()}')] += 1
        if passed_stdout - seen['ran']:
            raise ValueError(f'{label}: excess row in stdout')
        placed.update(seen['ran'])
        terminal.update(done)
        per_target[label] = (status, seen['ran'], done, passed_stdout)
    expected = sum(selected.values(), collections.Counter())
    if not expected or placed - expected or terminal - placed:
        raise ValueError(f'{arm}: missing or inconsistent report population')
    return expected, placed, terminal, per_target


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('first', type=Path)
    parser.add_argument('second', type=Path)
    parser.add_argument('--withhold-terminal', action='store_true')
    parser.add_argument('--prior-focus', type=Path)
    parser.add_argument('--require-complete', action='store_true')
    args = parser.parse_args()
    first = read_archive(args.first)
    second = read_archive(args.second)
    if args.withhold_terminal:
        omitted = only([name for name in second if '/e2e_spec_activity/test.outputs/' in name and '/blob-report/' in name and name.endswith('.zip')], 'negative-control member')
        del second[omitted]
    expected, base_placed, base_terminal, _ = read_arm(first, 'base', {BASE})
    selected, placed, terminal, matched = read_arm(second, 'match', MATCH)
    require_same(expected, base_terminal, 'base terminal')
    require_same(expected, base_placed, 'base placement')
    require_same(expected, selected, 'base versus per-spec selection')
    print(f'GROUP 1001\tselected={selected.total()}\tplaced={placed.total()}\tterminal={terminal.total()}')
    focus_expected, focus_placed, focus_terminal, focus = read_arm(second, 'recovered', FOCUS)
    if args.prior_focus:
        prior_focus, _, _, _ = read_arm(read_archive(args.prior_focus), 'recovered', FOCUS)
        require_same(prior_focus, focus_expected, 'prior versus treatment focus selection')
    print(f'FOCUS (separate population)\tselected={focus_expected.total()}\tplaced={focus_placed.total()}\tterminal={focus_terminal.total()}')
    print('target\treceipt\tproject\tspec\ttitle')
    for label, (status, target_placed, _, passed_stdout) in sorted((matched | focus).items()):
        if status != 'TIMEOUT':
            continue
        for row in sorted(target_placed.elements()):
            receipt = 'stdout pass only' if passed_stdout[row] else 'placed; no pass line'
            print(label, receipt, row[0], row[1], ' › '.join(row[2:]), sep='\t')
    for row in sorted((selected - placed).elements()):
        print('unassigned in receipts', 'missing placement and terminal report', row[0], row[1], ' › '.join(row[2:]), sep='\t')
    if args.require_complete:
        require_same(expected, terminal, 'group 1001 terminal coverage')
        require_same(focus_expected, focus_terminal, 'focus terminal coverage')


if __name__ == '__main__':
    main()
