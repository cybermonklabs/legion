#!/usr/bin/env python3
import argparse
import os
from pathlib import Path
import re
import subprocess
import tempfile

BASE = 'a284c746e1291d489bf8e5fdcd6be17253790366'


def snapshot(args):
    with tempfile.TemporaryDirectory(prefix='driver-snapshot.', dir=args.out.parent) as scratch:
        env = {**os.environ, 'GIT_INDEX_FILE': str(Path(scratch) / 'index')}

        def git(*words, data=None):
            result = subprocess.run(['git', '-C', str(args.repo), *words], input=data,
                                    capture_output=True, env=env)
            if result.returncode:
                raise SystemExit(result.stderr.decode())
            return result.stdout

        git('read-tree', BASE)
        paths = [path for path in sorted((args.source / 'scripts/e2e').rglob('*')) if path.is_file()]
        blobs = git('hash-object', '-w', '--stdin-paths',
                    data=('\n'.join(str(path) for path in paths) + '\n').encode()).decode().splitlines()
        if len(blobs) != len(paths):
            raise SystemExit('REFUSED: not every snapshot input produced a Git blob')
        entries = ''.join(
            f'{"100755" if os.access(path, os.X_OK) else "100644"} {blob}\t{path.relative_to(args.source)}\n'
            for path, blob in zip(paths, blobs)
        )
        git('update-index', '--add', '--index-info', data=entries.encode())
        tree = git('write-tree').decode().strip()
        patch = git('-c', 'diff.noprefix=false', 'diff', '--binary', '--src-prefix=a/',
                    '--dst-prefix=b/', BASE, tree, '--', 'scripts/e2e')
        chunks = re.split(br'(?m)(?=^diff --git )', patch)
        excluded = b'diff --git a/scripts/e2e/controls/host-records/pi.patch b/'
        patch = b''.join(chunk for chunk in chunks if not chunk.startswith(excluded))
        args.out.write_bytes(patch)
        print(f'saved {len(paths)} source paths as tree {tree}; overlay {len(patch)} bytes; candidate pi.patch excluded')


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--repo', type=Path, required=True)
    parser.add_argument('--source', type=Path, required=True)
    parser.add_argument('--out', type=Path, required=True)
    snapshot(parser.parse_args())
