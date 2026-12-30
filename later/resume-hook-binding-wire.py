#!/usr/bin/env python3
import hashlib
from pathlib import Path
import sys

lib = Path(sys.argv[1])
path = lib / 'host-records-codex-host.ts'
source = path.read_text()
expected = 'fdcc8a814dc81d432e5b6d07aa37f1d28fa82d4e'
blob = hashlib.sha1(f'blob {len(source.encode())}\0'.encode() + source.encode()).hexdigest()
if blob != expected:
    raise SystemExit(f'REFUSED unexpected Codex host helper blob: {blob}')
replacement = Path(__file__).with_name('resume-probe-host-records-codex-host.ts').read_text()
start = replacement.index('  private async trustHooks(version: string): Promise<void> {')
end = replacement.index('\n  async leaveThread', start)
old_start = source.index('  private async trustHooks(): Promise<void> {')
old_end = source.index('\n  async leaveThread', old_start)
source = source[:old_start] + replacement[start:end] + source[old_end:]
for old, new in [
    ('import { randomUUID } from "node:crypto";', 'import { createHash, randomUUID } from "node:crypto";'),
    ('await this.trustHooks();', 'await this.trustHooks(pack.version);'),
    ('  signal: string | null;', '  signal: string | number | null;'),
]:
    if source.count(old) != 1:
        raise SystemExit(f'REFUSED non-unique helper anchor: {old}')
    source = source.replace(old, new)
path.write_text(source)
print('Bound all installed declared hooks, native trust hashes and hook bundle bytes; no host started')
