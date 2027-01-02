#!/usr/bin/env bash
set -euo pipefail
archive=$(realpath -e -- "${1:?pass the Dispatch repository archive}")
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

if ! python3 - "$archive" "$work" <<'PY'
from pathlib import Path, PurePosixPath
import shutil
import subprocess
import sys
import tarfile
import zipfile

archive, work = map(Path, sys.argv[1:])
work = work.resolve(strict=True)
payload = work / 'payload'

def checked_members(tar, destination, *, outer=False):
    seen = set()
    for member in tar:
        name = PurePosixPath(member.name)
        target = destination / name
        if name in seen or name.is_absolute() or '..' in name.parts or target.resolve() != target:
            raise ValueError('ambiguous archive member')
        if outer and (
            not (member.isfile() or member.isdir())
            or name.parts[:1] not in {('source.tar',), ('node_modules.tar',), ('goproxy',)}
        ):
            raise ValueError('unexpected asset member')
        seen.add(name)
        yield member


try:
    with subprocess.Popen(['zstd', '-qdc', '--', str(archive)], stdout=subprocess.PIPE) as zstd:
        with tarfile.open(fileobj=zstd.stdout, mode='r|') as tar:
            tar.extractall(payload, members=checked_members(tar, payload, outer=True), filter='data')
        # tarfile stops at the end of the archive. Consume padding and check zstd's status.
        while zstd.stdout.read(65536):
            pass
        if zstd.wait() != 0:
            raise ValueError('archive decompression failed')
    if {p.name for p in payload.iterdir()} != {'source.tar', 'node_modules.tar', 'goproxy'}:
        raise ValueError('asset lacks required outputs')

    for member, destination in [('source.tar', 'source'), ('node_modules.tar', 'install')]:
        directory = work / destination
        with tarfile.open(payload / member, 'r:') as tar:
            tar.extractall(directory, members=checked_members(tar, directory), filter='data')
    # The source tree must hold an entry, and the install archive at least one member.
    if not any((work / 'source').iterdir()):
        raise ValueError('empty source archive')
    if not (work / 'install').is_dir():
        raise ValueError('empty install archive')

    proxy = payload / 'goproxy'
    modules = sorted(proxy.rglob('*.zip'))
    if not modules:
        raise ValueError('Go module proxy has no ZIP archives')
    for index, module in enumerate(modules):
        with zipfile.ZipFile(module) as contents:
            for member in contents.infolist():
                path = PurePosixPath(member.filename)
                if not path.parts or path.is_absolute() or '..' in path.parts:
                    raise ValueError('invalid Go module path')
                if member.is_dir():
                    continue
                target = work / 'go-modules' / str(index) / path
                target.parent.mkdir(parents=True, exist_ok=True)
                with contents.open(member) as source, target.open('xb') as output:
                    shutil.copyfileobj(source, output)
    if not (work / 'go-modules').is_dir():
        raise ValueError('Go module proxy ZIPs contain no files')
except (OSError, ValueError, RuntimeError, tarfile.TarError, zipfile.BadZipFile):
    sys.exit('Unable to read every Dispatch archive member safely')
PY
then
  exit 2
fi
