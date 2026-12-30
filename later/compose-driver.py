#!/usr/bin/env python3
import argparse
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

BASE = 'a284c746e1291d489bf8e5fdcd6be17253790366'
SCRIPTS = 'scripts/e2e/'
ENTRY = 'scripts/e2e/host-records-relay.ts'
PROOF_PATCH = 'scripts/e2e/controls/host-records/pi.patch'
LOOSE = {'codex-new-pod.sh', 'codex-container.Dockerfile', 'main-claude-compatibility.sh'}
TRAILERS = '\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'


def run(repo, *args, data=None, env=None, required=True):
    result = subprocess.run(['git', '-C', str(repo), *args], input=data,
                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=env)
    if required and result.returncode:
        raise SystemExit(result.stderr.decode() or result.stdout.decode())
    return result


def text(repo, *args, **kwargs):
    return run(repo, *args, **kwargs).stdout.decode().strip()


def is_fixture(path):
    name = path.rsplit('/', 1)[-1]
    return path != PROOF_PATCH and (
        name.startswith(('host-records', 'pi-old-pod-')) or '/host-records' in path or name in LOOSE)


def compose(args):
    repo = args.repo.resolve()
    product = text(repo, 'rev-parse', '--verify', f'{args.product}^{{commit}}')
    patch = args.patch.resolve().read_bytes()
    with tempfile.TemporaryDirectory(prefix='driver-index.', dir=args.dest.parent) as temporary:
        env = {**os.environ, 'GIT_INDEX_FILE': str(Path(temporary) / 'index')}
        run(repo, 'read-tree', BASE, env=env)
        run(repo, 'apply', '--cached', '--whitespace=nowarn', '-', data=patch, env=env)
        paths = text(repo, 'diff', '--cached', '--name-only', BASE, env=env).splitlines()
        if not paths or any(not name.startswith(SCRIPTS) for name in paths):
            raise SystemExit('REFUSED: the driver overlay is empty or changes a path outside scripts/e2e')
        overlay_tree = text(repo, 'write-tree', env=env)
        base = BASE
        carries_driver = run(repo, 'cat-file', '-e', f'{product}:{ENTRY}', required=False).returncode == 0
        if not carries_driver:
            base = text(repo, 'merge-base', product, BASE)
            entries = [
                entry for entry in text(repo, 'ls-tree', '-r', '--full-tree', overlay_tree, SCRIPTS).splitlines()
                if is_fixture(entry.split('\t', 1)[1])
            ]
            if not entries:
                raise SystemExit('REFUSED: the driver overlay holds no fixture path')
            run(repo, 'read-tree', base, env=env)
            run(repo, 'update-index', '--add', '--index-info', data=('\n'.join(entries) + '\n').encode(), env=env)
            overlay_tree = text(repo, 'write-tree', env=env)
        overlay = text(repo, 'commit-tree', overlay_tree, '-p', base, '-m',
                       'scratch: compose the qualified driver overlay' + TRAILERS)
    result = run(repo, 'merge-tree', '--write-tree', f'--merge-base={base}',
                 product, overlay, required=False)
    evidence = {
        'base': base,
        'productCarriesDriver': carries_driver,
        'product': product,
        'overlay': overlay,
        'patchSha256': hashlib.sha256(patch).hexdigest(),
        'mergeExit': result.returncode,
        'mergeOutput': result.stdout.decode(),
        'mergeError': result.stderr.decode(),
    }
    args.dest.mkdir(parents=True, exist_ok=True)
    (args.dest / 'driver-composition.json').write_text(json.dumps(evidence, indent=2) + '\n')
    if result.returncode:
        raise SystemExit('REFUSED: the driver overlay conflicts with the product; see driver-composition.json')
    tree = result.stdout.decode().splitlines()[0]
    changed = text(repo, 'diff', '--name-only', product, tree).splitlines()
    if any(not name.startswith(SCRIPTS) for name in changed):
        raise SystemExit('REFUSED: composition changed product files outside scripts/e2e')
    archive = run(repo, 'archive', tree, 'scripts/e2e').stdout
    with tarfile.open(fileobj=io.BytesIO(archive)) as source:
        source.extractall(args.dest, filter='data')
    print(f'composed {len(changed)} driver paths onto product {product}; no frozen driver copied')


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--repo', type=Path, required=True)
    parser.add_argument('--product', required=True)
    parser.add_argument('--patch', type=Path, required=True)
    parser.add_argument('--dest', type=Path, required=True)
    compose(parser.parse_args())
