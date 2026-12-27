#!/usr/bin/env python3
import argparse
import hashlib
import json
import math
from pathlib import Path
import re
import shutil
from urllib.parse import unquote, urlparse
import xml.etree.ElementTree as ET
import zipfile

from declaration_reference import ARMS, LABELS, MOVED, POSTGRES, require, validate_route

REQUIRED_FILES = ['test.log', 'test.xml', 'inner.log', 'declared-tests.txt', 'shard-tests.txt', 'casecap/*.jsonl']


def load_jsonl(path):
    rows, errors = [], []
    if not path.is_file():
        return rows, [str(path) + ': missing']
    try:
        raw_lines = path.read_bytes().split(b'\n')
        if raw_lines and raw_lines[-1] == b'':
            raw_lines.pop()
    except OSError as exc:
        return rows, [str(path) + ': ' + str(exc)]
    for number, raw in enumerate(raw_lines, 1):
        try:
            row = json.loads(raw.decode('utf-8'))
            require(isinstance(row, dict), 'record is not an object')
            rows.append(row)
        except (ValueError, UnicodeError) as exc:
            errors.append(f'{path}:{number}: {exc}')
    if not raw_lines:
        errors.append(str(path) + ': empty')
    return rows, errors


def copy_tree(source, destination, hardlink=False):
    errors = []
    try:
        if source.is_dir():
            copier = (lambda source, target: (Path(target).hardlink_to(source), target)[1]) if hardlink else shutil.copy2
            shutil.copytree(source, destination, copy_function=copier, dirs_exist_ok=True)
    except (OSError, shutil.Error) as exc:
        errors.append(str(source) + ': ' + str(exc))
    return errors


def extract_outputs(root):
    errors = []
    for archive in root.rglob('outputs.zip'):
        try:
            with zipfile.ZipFile(archive) as zipped:
                for item in zipped.infolist():
                    name = Path(item.filename)
                    require(not name.is_absolute() and '..' not in name.parts, 'unsafe ZIP member: ' + item.filename)
                    if not item.is_dir():
                        path = archive.parent / 'expanded' / name
                        path.parent.mkdir(parents=True, exist_ok=True)
                        path.write_bytes(zipped.read(item))
        except (OSError, ValueError, zipfile.BadZipFile) as exc:
            errors.append(str(archive) + ': ' + str(exc))
    return errors


def required_files(label):
    return [name for name in REQUIRED_FILES if label != POSTGRES or name in ('test.log', 'test.xml', 'casecap/*.jsonl')]


def native_outputs(destination, label, required, action_status, moved=()):
    errors, failures = [], []
    row = {'errors': errors, 'failures': failures, 'inventories': {}, 'xml_cases': None, 'case_records': None,
           'wrapper_diagnostics': [], 'required_cases': None, 'casecap_completion_footer': False}
    files = [path for path in destination.rglob('*') if path.is_file()]

    def one(name):
        paths = [path for path in files if path.name == name]
        require(len(paths) == 1 and paths[0].stat().st_size > 0, 'missing, empty or ambiguous ' + name)
        return paths[0]

    for name in ('declared-tests.txt', 'shard-tests.txt') if label != POSTGRES else ():
        try:
            names = one(name).read_text().splitlines()
            require(names and len(names) == len(set(names)) and all(re.fullmatch(r'(?:Test|Fuzz|Example)\w*', name) for name in names),
                    'invalid test inventory: ' + name)
            row['inventories'][name] = names
        except (OSError, ValueError, UnicodeError) as exc:
            errors.append(str(exc))
    declared = row['inventories'].get('declared-tests.txt')
    shard = row['inventories'].get('shard-tests.txt')
    if declared is not None and shard is not None and not set(shard) <= set(declared):
        errors.append('shard inventory names tests absent from the declared inventory')
    expected = set(MOVED) if label == POSTGRES else None if shard is None else set(shard) - set(moved)
    try:
        root = ET.parse(one('test.xml')).getroot()
        require(root.tag == 'testsuites', 'XML is not the native testsuites report')
        cases = []
        seen = set()
        for case in root.iter('testcase'):
            name = case.get('name')
            require(isinstance(name, str) and bool(name) and name not in seen, 'unnamed or duplicate XML testcase')
            seen.add(name)
            status = next((tag for tag in ('failure', 'error', 'skipped') if case.find(tag) is not None), 'passed')
            cases.append({'name': name, 'status': status, 'time': case.get('time')})
            if status in ('failure', 'error'):
                failures.append({'xml_case': name, 'status': status})
        require(bool(cases), 'XML contains no cases')
        row['xml_cases'] = cases
        if expected is not None:
            require({case['name'] for case in cases if '/' not in case['name']} == expected, 'XML top-level cases differ from the tests this target runs')
        if required is not None and declared is not None and shard is not None:
            require(all(name.split('/', 1)[0] in declared for name in required), 'required cases absent from declared inventory')
            selected = [name for name in required if name.split('/', 1)[0] in shard]
            passing = {case['name'] for case in cases if case['status'] == 'passed'}
            row['required_cases'] = {'selected': selected, 'missing_or_not_passing': sorted(set(selected) - passing)}
            if set(selected) - passing:
                failures.append({'required_case_failure': sorted(set(selected) - passing)})
    except (OSError, ValueError, UnicodeError, ET.ParseError) as exc:
        errors.append('XML/inventory: ' + str(exc))
    paths = [path for path in files if path.match('casecap/*.jsonl')]
    if len(paths) != 1:
        errors.append('expected one native case-cap record stream; found ' + str(len(paths)))
    cap_rows = []
    for path in paths:
        records, partial = load_jsonl(path)
        errors.extend(partial)
        footer = bool(records) and records[-1] == {'complete': True}
        row['casecap_completion_footer'] = footer
        seen = set()
        for record in records[:-1] if footer else records:
            try:
                require(set(record) <= {'case', 'status', 'seconds', 'wait'} and {'case', 'status', 'seconds'} <= set(record), 'malformed case-cap record')
                name, seconds, wait = record['case'], record['seconds'], record.get('wait', 0)
                require(isinstance(name, str) and re.fullmatch(r'(?:Test|Fuzz|Example)\w*', name) and name not in seen, 'invalid or duplicate case-cap name')
                require(record['status'] in ('pass', 'fail', 'skip'), 'invalid case-cap status')
                require(all(type(value) in (int, float) and math.isfinite(value) and value >= 0 for value in (seconds, wait)) and wait <= seconds,
                        'invalid case-cap duration')
                seen.add(name)
                cap_rows.append(record)
                if record['status'] == 'fail':
                    failures.append({'case_record': name, 'status': 'fail'})
            except (ValueError, TypeError, KeyError) as exc:
                errors.append(str(path) + ': ' + str(exc))
        if expected is not None and seen != expected:
            errors.append(str(path) + ': case-cap records differ from the tests this target runs')
        if action_status == 'PASSED' and not footer:
            errors.append(str(path) + ': passing action has no case-cap completion footer')
    if paths:
        row['case_records'] = cap_rows
    try:
        text = one('test.log').read_text(errors='replace')
        patterns = ('wrapper.sh: case cap:', 'case cap instrumentation:', 'wrapper.sh: the inner passed, and its check',
                    'required assertions were skipped or failed:', 'missing passing assertions:', 'missing completion footer')
        row['wrapper_diagnostics'] = [line for line in text.splitlines() if any(word in line for word in patterns) or re.search(r'took .*; cap [0-9]', line)]
        if row['wrapper_diagnostics']:
            failures.append({'wrapper_case_cap_or_required_case': row['wrapper_diagnostics']})
    except (OSError, ValueError) as exc:
        errors.append(str(exc))
    return row


def test_bep(records, command_exit, labels):
    errors, failures = [], []
    starts = [row['started'] for row in records if 'started' in row]
    if len(starts) != 1 or not isinstance(starts[0], dict) or starts[0].get('command') != 'test':
        errors.append('test BEP has no unique started test command')
    if not records or records[-1].get('lastMessage') is not True:
        errors.append('test BEP has no terminal lastMessage')
    if any('aborted' in row for row in records):
        errors.append('test BEP contains aborted evidence')
    finished = [row['finished'] for row in records if 'finished' in row]
    if len(finished) != 1 or not isinstance(finished[0], dict):
        errors.append('test BEP has no unique finished event')
    else:
        code = finished[0].get('exitCode', {})
        if not isinstance(code, dict) or type(code.get('code', 0)) is not int or not code.get('name'):
            errors.append('test BEP has malformed terminal exit')
        elif code.get('code', 0) != command_exit:
            errors.append('terminal BEP exit differs from raw native command exit')
        elif code.get('code', 0) != 0 or code['name'] != 'SUCCESS' or finished[0].get('overallSuccess') is not True:
            failures.append({'terminal_exit': code})
    completions, summaries = [], []
    for row in records:
        identity = row.get('id', {})
        if not isinstance(identity, dict):
            errors.append('malformed BEP id')
            continue
        complete = identity.get('targetCompleted')
        if isinstance(complete, dict) and not complete.get('aspect'):
            completions.append(complete.get('label'))
            completed = row.get('completed')
            if not isinstance(completed, dict):
                errors.append('partial target completion')
            elif completed.get('success') is not True:
                failures.append({'target_completion': complete})
        summary = identity.get('testSummary')
        if complete is not None and not isinstance(complete, dict):
            errors.append('malformed target completion identity')
        if summary is not None:
            value = row.get('testSummary')
            if not isinstance(summary, dict) or not isinstance(value, dict):
                errors.append('partial testSummary')
                continue
            summaries.append({'identity': summary, 'summary': value})
            if value.get('overallStatus') != 'PASSED':
                failures.append({'test_summary': summary, 'status': value.get('overallStatus', 'UNKNOWN')})
            if any(value.get(key) != 1 for key in ('totalRunCount', 'runCount', 'attemptCount')):
                errors.append('test summary does not confirm one run and one attempt')
    for names, kind in ((completions, 'target completions'), ([row['identity'].get('label') for row in summaries], 'test summaries')):
        if len(names) != len(labels) or not all(isinstance(name, str) for name in names) or set(names) != set(labels):
            errors.append('test BEP ' + kind + ' differ from the public labels of this arm')
    return {'errors': errors, 'failures': failures, 'summaries': summaries, 'finished': finished,
            'aborted': [row for row in records if 'aborted' in row]}


def retain(output, testlogs, command_exit, arm):
    labels, moved = ARMS[arm], MOVED if arm == 'F' else ()
    output.mkdir(parents=True, exist_ok=True)
    records, partial = load_jsonl(output / 'bep.json')
    results, identity_errors, collection_errors, seen = [], [], [], set()
    required = None
    try:
        declaration = json.loads((output / 'memory-guard-kill-retry.json').read_text())
        required = declaration[LABELS[0]]
        require(isinstance(required, list) and required and all(isinstance(name, str) and name for name in required), 'invalid required-case source declaration')
    except (OSError, ValueError, KeyError, TypeError) as exc:
        collection_errors.append('required-case source declaration: ' + str(exc))
        required = None
    for label in labels:
        relative = label[2:].replace(':', '/')
        if testlogs is not None:
            collection_errors.extend(copy_tree(testlogs / relative, output / 'partial-unattributed' / relative))
    label_counts = {label: sum(isinstance(row.get('id'), dict) and isinstance(row['id'].get('testResult'), dict) and row['id']['testResult'].get('label') == label for row in records) for label in labels}
    for record in records:
        identifier = record.get('id', {})
        if not isinstance(identifier, dict):
            identity_errors.append({'identity': identifier, 'reason': 'malformed BEP id'})
            continue
        identity = identifier.get('testResult')
        if identity is None:
            continue
        try:
            require(isinstance(record.get('testResult'), dict), 'incomplete BEP result')
            require(isinstance(identity, dict) and identity.get('label') in labels, 'unexpected result label')
            config = identity['configuration']['id']
            require(isinstance(config, str) and re.fullmatch(r'[A-Za-z0-9_.-]+', config), 'invalid configuration')
            for field in ('run', 'shard', 'attempt'):
                require(type(identity[field]) is int and identity[field] >= 0, 'invalid ' + field)
            action_key = (identity['label'], config, identity['run'], identity['shard'], identity['attempt'])
            require(action_key not in seen, 'duplicate action identity; existing retained bytes left intact')
            seen.add(action_key)
        except (ValueError, TypeError, KeyError, AttributeError) as exc:
            identity_errors.append({'identity': identity, 'reason': str(exc)})
            continue
        key = identity['label'][2:].replace(':', '/') + f"/configuration-{config}/run-{identity['run']}/shard-{identity['shard']}/attempt-{identity['attempt']}"
        destination = output / 'actions' / key
        destination.mkdir(parents=True, exist_ok=True)
        (destination / 'identity.json').write_text(json.dumps(identity, indent=2) + '\n')
        raw = record['testResult']
        (destination / 'result.json').write_text(json.dumps(raw, indent=2) + '\n')
        fallback = output / 'partial-unattributed' / identity['label'][2:].replace(':', '/')
        errors = []
        if label_counts[identity['label']] == 1 and fallback.is_dir():
            errors.extend(copy_tree(fallback, destination / 'testlogs', hardlink=True))
        outputs = raw.get('testActionOutput', [])
        if not isinstance(outputs, list):
            errors.append('malformed testActionOutput')
            outputs = []
        for item in outputs:
            if not isinstance(item, dict) or not isinstance(item.get('name'), str) or not isinstance(item.get('uri'), str):
                errors.append('malformed BEP output reference')
                continue
            parsed, name = urlparse(item['uri']), Path(item['name'])
            if name.is_absolute() or '..' in name.parts or not name.parts:
                errors.append('unsafe or empty BEP output name: ' + str(name))
                continue
            if parsed.scheme != 'file':
                errors.append('nonlocal output retained as URI only: ' + item['uri'])
                continue
            source = Path(unquote(parsed.path))
            if source.is_file():
                if (destination / 'testlogs' / name).is_file():
                    continue
                target = destination / 'bep-outputs' / name
                try:
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copy2(source, target)
                except OSError as exc:
                    errors.append(str(source) + ': ' + str(exc))
            else:
                errors.append('missing output: ' + str(source))
        errors.extend(extract_outputs(destination))
        try:
            files = [path for path in destination.rglob('*') if path.is_file()]
            missing = [pattern for pattern in required_files(identity['label']) if not any((path.match(pattern) or path.name == pattern) and path.stat().st_size for path in files)]
            native = native_outputs(destination, identity['label'], required, raw.get('status', 'UNKNOWN'), moved)
        except (OSError, ValueError, TypeError, KeyError) as exc:
            errors.append(str(destination) + ': ' + str(exc))
            missing = list(REQUIRED_FILES)
            native = {'errors': [str(exc)], 'failures': [], 'inventories': {}, 'xml_cases': None,
                      'case_records': None, 'required_cases': None, 'wrapper_diagnostics': [], 'casecap_completion_footer': False}
        execution = raw.get('executionInfo', {})
        if not isinstance(execution, dict):
            errors.append('malformed executionInfo')
            execution = {}
        results.append({'identity': identity, 'destination': str(destination.relative_to(output)),
                        'raw_status': raw.get('status', 'UNKNOWN'), 'command_exit': command_exit,
                        'cached': bool(raw.get('cachedLocally') or execution.get('cachedRemotely')),
                        'strategy': execution.get('strategy'), 'native_exit_code': execution.get('exitCode'),
                        'timing': {name: raw[name] for name in ('testAttemptStart', 'testAttemptStartMillisEpoch', 'testAttemptDuration', 'testAttemptDurationMillis') if name in raw},
                        'missing_artifacts': missing, 'archive_errors': errors, 'native_outputs': native})
    missing_labels = [label for label in labels if not any(row['identity']['label'] == label for row in results)]
    unexpected = [row['identity'] for row in results if row['strategy'] != 'linux-sandbox']
    bep = test_bep(records, command_exit, labels)
    selection_errors, coverage = [], None
    if len(results) != len(labels) or any(count != 1 for count in label_counts.values()):
        selection_errors.append('not exactly one action result per public label')
    if any(row['identity']['run'] != 1 or row['identity']['attempt'] != 1 for row in results):
        selection_errors.append('an action is not run 1, attempt 1')
    inventories = [row['native_outputs']['inventories'] for row in results if row['identity']['label'] != POSTGRES]
    if len(inventories) == 4 and all('declared-tests.txt' in value and 'shard-tests.txt' in value for value in inventories):
        declarations = [value['declared-tests.txt'] for value in inventories]
        selected = [name for value in inventories for name in value['shard-tests.txt']]
        if any(value != declarations[0] for value in declarations[1:]) or len(selected) != len(set(selected)) or set(selected) != set(declarations[0]):
            selection_errors.append('the actual four shard inventories do not partition one shared declared inventory')
        ran = [row['case'] for result in results for row in result['native_outputs']['case_records'] or []]
        skipped = sorted(row['case'] for result in results for row in result['native_outputs']['case_records'] or [] if row['status'] == 'skip')
        coverage = {'declared': len(declarations[0]), 'reported': len(ran), 'skipped_themselves': skipped, 'twice': sorted({name for name in ran if ran.count(name) > 1}), 'never': sorted(set(declarations[0]) - set(ran))}
        if len(ran) != len(set(ran)) or set(ran) != set(declarations[0]):
            selection_errors.append('the targets did not run each declared test exactly once')
    complete = command_exit is not None and not (partial or identity_errors or missing_labels or unexpected or collection_errors or bep['errors'] or selection_errors) and all(not row['missing_artifacts'] and not row['archive_errors'] and not row['cached'] and not row['native_outputs']['errors'] for row in results)
    summary = {'command_exit': command_exit, 'raw_nonzero_preserved': command_exit is not None and command_exit != 0,
               'raw_command_exit_missing': command_exit is None, 'results': results, 'partial_bep': partial,
               'identity_errors': identity_errors, 'missing_result_labels': missing_labels, 'unexpected_strategies': unexpected,
               'collection_errors': collection_errors, 'selection_errors': selection_errors, 'test_bep': bep,
               'coverage': coverage, 'capture_complete': complete, 'product_pass_claim': False,
               'partial_destination': 'partial-unattributed/<public-label-path>; no fabricated action identity'}
    (output / 'retained-evidence.json').write_text(json.dumps(summary, indent=2) + '\n')
    return summary


def manifest(output):
    rows = []
    for path in sorted(output.rglob('*')):
        if path.is_file() and path.name != 'SHA256SUMS':
            with path.open('rb') as stream:
                digest = hashlib.file_digest(stream, 'sha256').hexdigest()
            rows.append(digest + '  ' + str(path.relative_to(output)))
    (output / 'SHA256SUMS').write_text('\n'.join(rows) + '\n')


def main():
    parser = argparse.ArgumentParser()
    commands = parser.add_subparsers(dest='command', required=True)
    keep = commands.add_parser('retain')
    keep.add_argument('output', type=Path)
    keep.add_argument('testlogs', type=lambda value: None if value == '-' else Path(value))
    keep.add_argument('command_exit', type=lambda value: None if value == 'unknown' else int(value))
    keep.add_argument('arm', choices=tuple(ARMS))
    commands.add_parser('manifest').add_argument('output', type=Path)
    route = commands.add_parser('validate-route')
    route.add_argument('declarations', type=Path)
    route.add_argument('arm', choices=tuple(ARMS))
    args = parser.parse_args()
    if args.command == 'validate-route':
        records, partial = load_jsonl(args.declarations)
        require(not partial, 'incomplete declaration records')
        print(json.dumps(validate_route(records, args.arm), indent=2))
    elif args.command == 'retain':
        summary = retain(args.output, args.testlogs, args.command_exit, args.arm)
        print(json.dumps(summary, indent=2))
        raise SystemExit(0 if summary['capture_complete'] else 2)
    else:
        manifest(args.output)


if __name__ == '__main__':
    main()
