import collections
import json
from pathlib import Path
import shutil
import sys
import xml.etree.ElementTree as ET
import zipfile

logs, arm, packet = map(Path, sys.argv[1:])
labels = (arm / 'labels.txt').read_text().splitlines()
expected = json.loads((packet / 'compiled-declarations.json').read_text())
errors, failures, summaries, results = [], [], {}, {}
for line in (arm / 'bep.json').read_text().splitlines():
    try:
        event = json.loads(line)
    except json.JSONDecodeError as error:
        errors.append(str(error))
        continue
    for kind, target in (('testSummary', summaries), ('testResult', results)):
        if kind in event:
            label = event['id'][kind]['label']
            target.setdefault(label, []).append({'id': event['id'][kind], 'value': event[kind]})
for kind, values in (('summary', summaries), ('result', results)):
    if set(values) != set(labels):
        errors.append(f'{kind} labels differ from the selected set')
rows = []
for label in labels:
    package, name = label.removeprefix('//').split(':')
    source = logs / package / name
    dest = arm / 'reports' / package / name
    dest.mkdir(parents=True, exist_ok=True)
    for file in ('test.log', 'test.xml'):
        if not (source / file).is_file():
            errors.append(f'{label}: missing {file}')
        else:
            shutil.copyfile(source / file, dest / file)
    outputs = dest / 'outputs'
    if (source / 'test.outputs').is_dir():
        shutil.copytree(source / 'test.outputs', outputs, dirs_exist_ok=True)
    elif (source / 'outputs').is_dir():
        shutil.copytree(source / 'outputs', outputs, dirs_exist_ok=True)
    archive = source / 'test.outputs' / 'outputs.zip'
    if archive.is_file():
        with zipfile.ZipFile(archive) as zipped:
            for member in zipped.infolist():
                target = (outputs / member.filename).resolve()
                if not target.is_relative_to(outputs.resolve()):
                    raise ValueError('Archive member escapes report outputs')
            zipped.extractall(outputs)
    summary_rows, result_rows = summaries.get(label, []), results.get(label, [])
    if len(summary_rows) != 1 or len(result_rows) != 1:
        errors.append(f'{label}: expected exactly one summary and execution result')
    summary = summary_rows[0]['value'] if len(summary_rows) == 1 else {}
    status = summary.get('overallStatus', 'MISSING')
    if status != 'PASSED':
        failures.append(label)
    if len(result_rows) == 1:
        result = result_rows[0]
        if tuple(result['id'].get(key) for key in ('run', 'shard', 'attempt')) != (1, 1, 1):
            errors.append(f'{label}: unexpected execution identity')
        if result['value'].get('cachedLocally') or result['value'].get('cachedRemotely'):
            errors.append(f'{label}: cached execution')
        if result['value'].get('status') != status:
            errors.append(f'{label}: result and summary disagree')
    shard = name.rsplit('_', 1)[-1]
    declaration = expected[shard]
    declared = declaration['declared']
    wanted = declaration['selected']
    lists = list(outputs.rglob('shard-tests.txt')) if outputs.exists() else []
    if len(lists) != 1 or lists[0].read_text().splitlines() != declared:
        errors.append(f'{label}: compiled shard declaration mismatch')
    xml_names, xml_bad = [], []
    xml = dest / 'test.xml'
    if xml.is_file():
        tree = ET.parse(xml)
        for suite in tree.getroot().iter('testsuite'):
            for case in suite.findall('testcase'):
                case_name = case.get('name', '')
                if '/' not in case_name:
                    xml_names.append(case_name)
                if any(case.find(kind) is not None for kind in ('failure', 'error', 'skipped')):
                    xml_bad.append(case_name)
    if collections.Counter(xml_names) != collections.Counter(wanted):
        errors.append(f'{label}: XML selected cases mismatch')
    ledgers = []
    for file in sorted(outputs.glob('casecap/go-*.jsonl')) if outputs.exists() else []:
        ledger = [json.loads(line) for line in file.read_text().splitlines() if line.strip()]
        ledger_names = [row['case'] for row in ledger if 'case' in row]
        ledgers.append({'file': str(file.relative_to(dest)), 'records': ledger})
        if status == 'PASSED' and (collections.Counter(ledger_names) != collections.Counter(wanted) or not ledger or ledger[-1].get('complete') is not True or any(row.get('status') != 'pass' for row in ledger if 'case' in row)):
            errors.append(f'{label}: incomplete or nonpassing case ledger')
    if status == 'PASSED' and (xml_bad or not ledgers):
        errors.append(f'{label}: nonpassing XML or missing ledger')
    if arm.name == 'workload':
        diagnostic_files = list(outputs.rglob('workload-cost-head.jsonl'))
        profiles = list(outputs.rglob('workload-cost-head.cpu.pprof'))
        if len(diagnostic_files) != 1 or len(profiles) != 1 or profiles[0].stat().st_size == 0:
            errors.append(f'{label}: missing bounded read-cost or CPU-profile output')
        else:
            observations = [json.loads(line) for line in diagnostic_files[0].read_text().splitlines() if line.strip()]
            cleanup = [row for row in observations if row.get('phase') == 'cleanup']
            if not observations or observations[0].get('phase') != 'ready' or len(observations) > 16:
                errors.append(f'{label}: unexpected diagnostic snapshot bounds')
            if len(cleanup) != 1 or cleanup[0].get('completed_changes') != 2000 or cleanup[0].get('complete_cycles') != 1000 or cleanup[0].get('profile_state') != 'stopped':
                errors.append(f'{label}: missing complete workload/profile final observation')
            if any(len(row.get('reads', [])) != 12 for row in observations):
                errors.append(f'{label}: read aggregate buckets changed')
            if 'HEAD_COST_' in (dest / 'test.log').read_text():
                errors.append(f'{label}: diagnostic reported an output or profile error')
    rows.append({'label': label, 'status': status, 'expected_cases': wanted, 'xml_cases': xml_names, 'nonpassing_xml_cases': xml_bad, 'ledgers': ledgers})
report = {'labels': labels, 'results': rows, 'failures': failures, 'errors': errors, 'limit': 'Only these complete public wrappers. Workload instrumentation measures cost, not final qualification.'}
(arm / 'reconciliation.json').write_text(json.dumps(report, indent=2) + '\n')
print(json.dumps({'labels': len(labels), 'failures': failures, 'errors': errors}), flush=True)
sys.exit(70 if errors else (1 if failures else 0))
