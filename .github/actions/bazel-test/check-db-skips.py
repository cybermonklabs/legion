#!/usr/bin/env python3
"""Reject missing PostgreSQL skips in the selected check-state test results."""
import json
from pathlib import Path
import subprocess
import sys
from urllib.parse import unquote, urlparse

# The start of testdb.SkipMessage, the text a daemon test skips with when no PostgreSQL is named.
MARKER = 'LEGION_TEST_PG_DSN is unset'


def check(out: Path) -> None:
    targets = set((out / 'targets.txt').read_text().splitlines())
    if not targets:
        raise ValueError('no check-state targets were selected')
    latest = {}
    with (out / 'bep.json').open() as bep:
        for line in bep:
            event = json.loads(line)
            result_id = event.get('id', {}).get('testResult')
            if not result_id or result_id.get('label') not in targets:
                continue
            key = (result_id['label'], result_id.get('run', 1), result_id.get('shard', 0))
            attempt = result_id.get('attempt', 1)
            if key not in latest or attempt > latest[key][0]:
                latest[key] = (attempt, event['testResult'])
    missing = targets - {key[0] for key in latest}
    if missing:
        raise ValueError(f'no test result for {sorted(missing)}')
    for (label, run, shard), (_, result) in latest.items():
        if result.get('status') != 'PASSED':
            raise ValueError(f'{label} run {run} shard {shard}: result is not PASSED')
        logs = [item['uri'] for item in result.get('testActionOutput', []) if item.get('name') == 'test.log']
        if len(logs) != 1:
            raise ValueError(f'{label} run {run} shard {shard}: expected one test.log')
        uri = urlparse(logs[0])
        if uri.scheme != 'file' or uri.netloc not in ('', 'localhost'):
            raise ValueError(f'{label}: unsupported test.log URI {logs[0]}')
        log = Path(unquote(uri.path)).read_bytes()
        converted = subprocess.run(['go', 'tool', 'test2json'], input=log, capture_output=True, check=True)
        output = {}
        finished = set()
        for line in converted.stdout.splitlines():
            event = json.loads(line)
            test = event.get('Test')
            if not test:
                continue
            if event['Action'] == 'output':
                output[test] = output.get(test, '') + event.get('Output', '')
            elif event['Action'] in ('pass', 'fail', 'skip'):
                finished.add(test)
                if event['Action'] == 'skip' and MARKER in output.get(test, ''):
                    raise ValueError(f'{label}: {test} skipped because LEGION_TEST_PG_DSN is unset')
        if not finished:
            raise ValueError(f'{label} run {run} shard {shard}: no individual test results in test.log')


if __name__ == '__main__':
    try:
        check(Path(sys.argv[1]))
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as exc:
        print(f'::error::bazel-test: check-state database skip evidence: {exc}', file=sys.stderr)
        sys.exit(1)
