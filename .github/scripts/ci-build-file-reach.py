#!/usr/bin/env python3
"""Print the affected rules reached through BUILD files and Starlark loads."""

import subprocess
import sys
from tempfile import NamedTemporaryFile


def main():
    base, head = sys.argv[1:]
    changed = subprocess.check_output([
        'git', 'diff', '--name-only', '-z', '--no-renames', base, head, '--',
        ':(glob)**/BUILD', ':(glob)**/BUILD.bazel', ':(glob)**/*.bzl',
    ])
    if not changed:
        return
    paths = changed[:-1].split(b'\0')
    if any(not path.isascii() or any(byte in path for byte in (b'"', b'\\', b'\r', b'\n')) for path in paths):
        # A filename we cannot quote in a query must not hide affected rules.
        print('//...')
        return
    arguments = ', '.join(f'"{path.decode("ascii")}"' for path in paths)
    query = f'filter("^//", kind(".* rule", allrdeps(siblings(rbuildfiles({arguments})))))'
    with NamedTemporaryFile(mode='w', prefix='bazel-build-file-reach-') as query_file:
        query_file.write(query + '\n')
        query_file.flush()
        subprocess.run([
            'bazel', 'query', '--config=ci', '--universe_scope=//...', '--order_output=no',
            '--output=label', f'--query_file={query_file.name}',
        ], check=True)


if __name__ == '__main__':
    main()
