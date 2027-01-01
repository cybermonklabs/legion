#!/usr/bin/env bash
set -euo pipefail
export BEP_DIR="$RUNNER_TEMP/bazel-bep"
bash "$GITHUB_WORKSPACE/.github/scripts/ci-build-and-test.sh" publish || :
# Run after a failure or step timeout as well as after a successful Bazel exit.
if [[ -s "$RUNNER_TEMP/oom-kills-before" ]]; then
  "$GITHUB_WORKSPACE/.github/scripts/ci-oom-kills.sh" "$RUNNER_TEMP/oom-kills-before" > "$BEP_DIR/oom-kills.json"
fi
[[ -f "$BEP_DIR/bep.json" ]] || exit 0
[[ -s "$RUNNER_TEMP/testlogs-path" ]] || exit 0
TESTLOGS=$(<"$RUNNER_TEMP/testlogs-path")
export TESTLOGS
python3 -I - <<'PY'
import hashlib
import json
import os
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
    failed_attempt = label in failed or result.get('status') != 'PASSED'
    root = dest / ('failed-tests' if failed_attempt else 'test-reports')
    run, shard, attempt = (identity.get(key, 1) for key in ('run', 'shard', 'attempt'))
    if not all(isinstance(n, int) and n >= 1 for n in (run, shard, attempt)):
        return
    # Only the first unsharded attempt uses the historical unsuffixed path.
    suffix = Path(f'run-{run}-shard-{shard}-attempt-{attempt}') if (run, shard, attempt) != (1, 1, 1) else Path()
    if report_key(identity) in repeated_keys:
        suffix /= hashlib.sha256(identity.get('configuration', {}).get('id', '').encode()).hexdigest()
    xml = None
    for output in result.get('testActionOutput', []):
        name = output.get('name')
        if name not in reports or (name == 'test.log' and not failed_attempt):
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
                shutil.copyfile(source, report)
                copied = True
        if not copied:
            print(f'::warning::No {name} available for {label} (run {run}, shard {shard}, attempt {attempt})')
            continue
        if name == 'test.xml':
            xml = (uri, report.relative_to(dest).as_posix())
    return xml

# Copy independent XML reports concurrently and keep logs for failed attempts.
with ThreadPoolExecutor(max_workers=12) as workers:
    xml_index = dict(row for row in workers.map(collect, attempts) if row is not None)
(dest / 'test-xml-index.json').write_text(json.dumps(xml_index, sort_keys=True) + '\n')
PY
