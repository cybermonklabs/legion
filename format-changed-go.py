#!/usr/bin/env python3
import os
import pathlib
import subprocess
import sys

root = pathlib.Path(sys.argv[1]).resolve(strict=True)
raw = subprocess.check_output(['git', 'status', '--porcelain=v1', '-z', '--untracked-files=all'], cwd=root)
paths = []
for entry in filter(None, raw.split(b'\0')):
    status, path = entry[:2].decode(), os.fsdecode(entry[3:])
    if any(letter in status for letter in 'RCU'):
        raise SystemExit(f'unsupported status {status}: {path}')
    if path.endswith('.go') and 'D' not in status:
        paths.append(path)
if not paths:
    raise SystemExit('no changed Go files')
print(f'formatting {len(paths)} changed Go files', flush=True)
subprocess.run(['gofmt', '-w', *paths], cwd=root, check=True)
