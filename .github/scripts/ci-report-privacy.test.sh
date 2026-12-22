#!/usr/bin/env bash
set -euo pipefail
python3 - "$(dirname "$0")/ci-report-privacy.py" <<'PY'
import base64
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

helper = sys.argv[1]
host = 'executor.hidden.example.invalid'
endpoint = 'grpcs://' + host + ':443'
repository = 'registry.hidden.example.invalid/executor/worker'
image = 'docker://' + repository + '@sha256:' + '8' * 64
ca_line = 'aGVsbG8tZXhlY3V0b3ItY2E='
settings = {}
settings['BAZEL_REMOTE_EXECUTOR'] = endpoint
settings['BAZEL_REMOTE_IMAGE'] = image
settings['BAZEL_REMOTE_AUDIENCE'] = 'https://' + host + '/github-identity'
settings['BAZEL_REMOTE_CA_CERTIFICATE'] = f'-----BEGIN CERTIFICATE-----\n{ca_line}\n-----END CERTIFICATE-----'
settings['BAZEL_REMOTE_INSTANCE'] = 'hermetic-test'

with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    bep = root / 'bep.json'
    text = root / 'test.xml'
    result = {'id': {'testResult': {'label': '//example:proof'}}, 'testResult': {
        'status': 'PASSED', 'cachedLocally': False,
        'executionInfo': {'strategy': 'remote', 'cachedRemotely': False, 'hostname': 'worker-slot-1'},
    }}
    event = {'buildToolLogs': {'log': [{'name': 'tool output', 'contents': base64.b64encode(image.encode()).decode()}]}}
    bep.write_text(''.join(json.dumps(item) + '\n' for item in (
        {'started': {'uuid': '33dc153c-7ed7-42cd-b9f8-92a637b4c23c'}},
        {'structuredCommandLine': {'endpoint': endpoint, 'instance': settings['BAZEL_REMOTE_INSTANCE']}}, result, event,
    )))
    with bep.open('a') as partial:
        partial.write('{"testResult":{"executionInfo":{"hostname":"unfinished')
    text.write_text(f'<testsuite><system-err>{host} {repository} {ca_line}</system-err></testsuite>\n')

    def exposed():
        published = bep.read_text() + text.read_text()
        return {s for s in (host, repository, ca_line) if s in published}

    assert exposed() == {host, repository, ca_line}, 'negative control contains no private values'
    subprocess.run(['python3', helper, str(root)], env={**os.environ, **settings}, check=True)
    assert not exposed(), 'publication contains a private value'
    start, command_line, test, tool_log = map(json.loads, bep.read_text().splitlines())
    assert start['started']['uuid'] == '33dc153c-7ed7-42cd-b9f8-92a637b4c23c'
    assert command_line['structuredCommandLine']['endpoint'] == 'grpcs://redacted.invalid'
    assert command_line['structuredCommandLine']['instance'] == 'hermetic-test'
    assert test['id']['testResult']['label'] == '//example:proof'
    assert test['testResult']['status'] == 'PASSED' and test['testResult']['cachedLocally'] is False
    assert test['testResult']['executionInfo'] == {'strategy': 'remote', 'cachedRemotely': False}
    assert repository.encode() not in base64.b64decode(tool_log['buildToolLogs']['log'][0]['contents'])
    assert text.read_text().startswith('<testsuite><system-err>')
    print('Private configuration removed; test label, result and remote/cache flags preserved.')
PY
