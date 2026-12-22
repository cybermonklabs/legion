#!/usr/bin/env python3
"""Mask executor settings in Actions logs and remove them from public Bazel reports."""

import base64
import html
import json
import os
from pathlib import Path
import re
import sys
from urllib.parse import urlsplit


def settings():
    endpoint = os.environ.get('BAZEL_REMOTE_EXECUTOR', '')
    image = os.environ.get('BAZEL_REMOTE_IMAGE', '').removeprefix('docker://')
    values = {
        endpoint,
        os.environ.get('BAZEL_REMOTE_IMAGE', ''),
        os.environ.get('BAZEL_REMOTE_AUDIENCE', ''),
        image,
    }
    if endpoint:
        url = urlsplit(endpoint)
        values.update((url.netloc, url.hostname or ''))
    if image:
        name, _, digest = image.partition('@sha256:')
        values.update((name, digest))
    for line in os.environ.get('BAZEL_REMOTE_CA_CERTIFICATE', '').splitlines():
        line = line.strip()
        if line and not line.startswith('-----'):
            values.add(line)
    return values - {''}


def report_redactor(values):
    replacements = dict.fromkeys(values, '***')
    endpoint = os.environ.get('BAZEL_REMOTE_EXECUTOR', '')
    if endpoint:
        # The merge bot reads the cache option as a URL. It never connects to that URL.
        url = urlsplit(endpoint)
        if url.scheme == 'grpcs' and url.hostname:
            replacements[endpoint] = 'grpcs://redacted.invalid'
            replacements[url.netloc] = replacements[url.hostname] = 'redacted.invalid'
    forms = {}
    for value, replacement in replacements.items():
        escaped = json.dumps(value)[1:-1]
        for form in (value, html.escape(value), escaped,
                     escaped.translate({ord(c): f'\\u{ord(c):04x}' for c in "=&<>'"})):
            forms[form.encode()] = replacement.encode()
    pattern = re.compile(b'|'.join(map(re.escape, sorted(forms, key=len, reverse=True))))
    return lambda data: pattern.sub(lambda match: forms[match[0]], data)


def clean_event(line, redact):
    # Bazel may put tool logs in byte fields. Their JSON spelling is base64, not plaintext.
    if b'"executionInfo"' not in line and not (b'"buildToolLogs"' in line and b'"contents"' in line):
        return redact(line)
    try:
        event = json.loads(line)
    except json.JSONDecodeError:
        if not line.endswith(b'\n'):
            return b''  # The build stopped in the middle of the last event.
        raise
    result = event.get('testResult', {}).get('executionInfo', {})
    changed = result.pop('hostname', None) is not None
    for log in event.get('buildToolLogs', {}).get('log', []):
        if 'contents' in log:
            contents = base64.b64decode(log['contents'], validate=True)
            sanitized = redact(contents)
            if sanitized != contents:
                log['contents'] = base64.b64encode(sanitized).decode('ascii')
                changed = True
    if changed:
        line = json.dumps(event, separators=(',', ':')).encode() + b'\n'
    return redact(line)


def main():
    if len(sys.argv) != 2:
        sys.exit('Usage: ci-report-privacy.py --mask | REPORT_DIRECTORY')
    values = settings()
    if sys.argv[1] == '--mask':
        for value in sorted(values):
            escaped = value.replace('%', '%25').replace('\r', '%0D').replace('\n', '%0A')
            print(f'::add-mask::{escaped}')
    elif values:
        redact = report_redactor(values)

        for path in Path(sys.argv[1]).rglob('*'):
            if not path.is_file():
                continue
            temporary = path.with_name(path.name + '.redacted')
            with path.open('rb') as source, temporary.open('xb') as output:
                for line in source:
                    output.write(clean_event(line, redact) if path.name in ('bep.json', 'build.json') else redact(line))
            temporary.replace(path)


if __name__ == '__main__':
    main()
