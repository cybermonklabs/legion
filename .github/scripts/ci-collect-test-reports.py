import hashlib
import json
import os
import re
import shutil
from pathlib import Path
from concurrent.futures import ThreadPoolExecutor
from urllib.parse import unquote, urlsplit

dest = Path(os.environ['BEP_DIR'])
outputs = Path(os.environ['TESTLOGS']).resolve().parents[1]
reports = {'test.log', 'test.xml'}

def report_key(identity):
    return (identity['label'], *(identity.get(key, 1) for key in ('run', 'shard', 'attempt')))

failed = set()
attempts = []
report_keys = set()
repeated_keys = set()
retried = set()
with (dest / 'bep.json').open() as events:
    for line in events:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            if line.endswith('\n'):
                raise
            print('::warning::Bazel stopped before it wrote the last build event.')
            break
        summary = event.get('testSummary')
        if summary and summary.get('overallStatus') != 'PASSED':
            failed.add(event['id']['testSummary']['label'])
        result = event.get('testResult')
        if result:
            identity = event['id']['testResult']
            key = report_key(identity)
            if key in report_keys:
                repeated_keys.add(key)
            report_keys.add(key)
            if isinstance(key[-1], int) and key[-1] > 1:
                retried.add(key[:-1])
            attempts.append((identity, result))

def collect(entry):
    identity, result = entry
    label = identity['label']
    package, sep, target = label.removeprefix('//').partition(':')
    relative = Path(package) / target
    if (not label.startswith('//') or not sep or not target
        or relative.is_absolute() or '..' in relative.parts):
        return
    logs = ('testlogs', *relative.parts)
    passed = result.get('status') == 'PASSED'
    root = dest / ('failed-tests' if label in failed or not passed else 'test-reports')
    run, shard, attempt = (identity.get(key, 1) for key in ('run', 'shard', 'attempt'))
    if not all(isinstance(n, int) and n >= 1 for n in (run, shard, attempt)):
        return
    # A first attempt also needs an explicit path when a retry has one.
    key = report_key(identity)
    suffix = Path(f'run-{run}-shard-{shard}-attempt-{attempt}') if (run, shard, attempt) != (1, 1, 1) or key[:-1] in retried else Path()
    if key in repeated_keys:
        suffix /= hashlib.sha256(identity.get('configuration', {}).get('id', '').encode()).hexdigest()
    xml = None
    for output in result.get('testActionOutput', []):
        name = output.get('name')
        rig_report = isinstance(name, str) and re.fullmatch(r'test\.outputs/casecap/go-[0-9]+\.jsonl', name)
        if name not in reports and not rig_report:
            continue
        uri = output.get('uri', '')
        report = root / relative / suffix / name
        parsed = urlsplit(uri)
        copied = False
        if parsed.scheme == 'file' and not parsed.netloc:
            source = Path(unquote(parsed.path)).resolve()
            # A test that sets its own build options has its logs in another configuration's folder.
            if source.is_relative_to(outputs) and source.relative_to(outputs).parts[1:len(logs) + 1] == logs and source.is_file():
                report.parent.mkdir(parents=True, exist_ok=True)
                if name == 'test.log' and passed:
                    with source.open('rb') as log:
                        timing = b''.join(line for line in log if line.startswith(
                            (b'\x16=== RUN   ', b'\x16=== PAUSE ', b'\x16=== CONT  ')))
                    if timing:
                        report.write_bytes(timing)
                else:
                    shutil.copyfile(source, report)
                copied = True
        if not copied:
            print(f'::warning::No {name} available for {label} (run {run}, shard {shard}, attempt {attempt})')
            continue
        if name == 'test.xml':
            xml = (uri, report.relative_to(dest).as_posix())
    return xml

# Pair each report with the log evidence for the same attempt.
with ThreadPoolExecutor(max_workers=12) as workers:
    xml_index = dict(row for row in workers.map(collect, attempts) if row is not None)
(dest / 'test-xml-index.json').write_text(json.dumps(xml_index, sort_keys=True) + '\n')
