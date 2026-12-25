#!/usr/bin/env bash
set -euo pipefail
archive=${1:?pass the Dispatch repository archive}
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# Decode the shipped formats without following their symlinks outside the scan tree.
# The term list is needed only by the scanner, not by archive tools.
if ! env -u PRIVATE_NAME_TERMS python3 - "$archive" "$work" <<'PY'
from pathlib import Path, PurePosixPath
import shutil
import subprocess
import sys
import tarfile
import zipfile

archive, work = map(Path, sys.argv[1:])
work = work.resolve(strict=True)
payload = work / 'payload'

try:
    with (work / 'file-list.txt').open('w', encoding='utf-8', errors='surrogateescape') as listing:
        print(archive.name, file=listing)

        # tarfile reapplies the extraction filter when it restores directory permissions.
        # Check and list archive records once, independently of that stateless filter.
        def listed(tar, destination, *, outer=False):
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
                print(member.name, member.linkname, file=listing)
                yield member

        with subprocess.Popen(['zstd', '-qdc', '--', str(archive)], stdout=subprocess.PIPE) as zstd:
            with tarfile.open(fileobj=zstd.stdout, mode='r|') as tar:
                tar.extractall(payload, members=listed(tar, payload, outer=True), filter='data')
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
                tar.extractall(directory, members=listed(tar, directory), filter='data')
            (payload / member).unlink()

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
                    print(member.filename, file=listing)
                    if member.is_dir():
                        continue
                    target = work / 'go-modules' / str(index) / path
                    target.parent.mkdir(parents=True, exist_ok=True)
                    with contents.open(member) as source, target.open('xb') as output:
                        shutil.copyfileobj(source, output)
            # Keep the ZIP's path visible to the scanner; its contents were expanded above.
            module.write_bytes(b'')
except (OSError, ValueError, RuntimeError, tarfile.TarError, zipfile.BadZipFile):
    sys.exit('Unable to read every Dispatch archive member safely')
PY
then
  exit 2
fi

scan() (
  audit=no
  if [[ $1 == install ]]; then audit=yes; fi
  shift
  cd -- "$1"
  shift
  PRIVATE_NAME_DISPATCH_INSTALL=$audit PRIVATE_NAME_SCAN_ROOT=$PWD "$script_dir/check-private-names.sh" "$@"
)
for entry in source install payload go-modules; do
  (
    cd -- "$work/$entry"
    shopt -s dotglob nullglob
    entries=(*)
    if ((${#entries[@]} == 0)); then exit 2; fi
    scan "$entry" "$PWD" "${entries[@]}"
  )
done
scan list "$work" file-list.txt
