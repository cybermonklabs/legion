#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

fixture() {
  python3 - "$work" "$1" <<'PY'
from io import BytesIO
from pathlib import Path
import sys
import tarfile
import zipfile

root, mode = Path(sys.argv[1]), sys.argv[2]
canary = b'ci archive scanner fixture phrase\n'

def tar_bytes(entries, directories=()):
    buf = BytesIO()
    with tarfile.open(fileobj=buf, mode='w') as tar:
        for name in directories:
            member = tarfile.TarInfo(name)
            member.type = tarfile.DIRTYPE
            member.mode = 0o755
            tar.addfile(member)
        for name, data in entries:
            member = tarfile.TarInfo(name)
            member.size = len(data)
            tar.addfile(member, BytesIO(data))
    return buf.getvalue()

source = tar_bytes([('docs/README.md', canary if mode == 'source' else b'public source\n')],
                   ('docs', 'docs') if mode == 'duplicate-directory' else ('docs',))
if mode == 'duplicate':
    source = tar_bytes([('README.md', canary), ('./README.md', b'public source\n')])
install = tar_bytes([('node_modules/library/index.js', canary if mode == 'install' else b'public install\n')],
                    ('node_modules', 'node_modules/library'))
module = BytesIO()
with zipfile.ZipFile(module, 'w') as z:
    z.writestr('../devbox' if mode == 'escape' else 'example.org/library@v0.0.1/README.md',
               canary if mode == 'module' else b'public module\n')
    if mode == 'path':
        z.writestr('example.org/library@v0.0.1/ci archive scanner fixture phrase', b'pinned path\n')
outer = tar_bytes([('source.tar', source), ('node_modules.tar', install),
                   ('goproxy/example.org/library/@v/v0.0.1.zip', module.getvalue())],
                  ('goproxy', 'goproxy/example.org', 'goproxy/example.org/library', 'goproxy/example.org/library/@v'))
(root / 'fixture.tar').write_bytes(outer)
PY
  zstd -qf "$work/fixture.tar" -o "$work/fixture.tar.zst"
}

if (($# == 0)); then set -- source install module path escape duplicate duplicate-directory clean; fi
for mode; do
  fixture "$mode"
  status=0
  env PRIVATE_NAME_PUBLIC_ONLY=no PRIVATE_NAME_TERMS='ci archive scanner fixture phrase' \
    bash "$root/.github/scripts/dispatch-ci-input-scan.sh" "$work/fixture.tar.zst" \
    > "$work/scanner.log" 2>&1 || status=$?
  case $mode in
    clean) [[ $status == 0 ]] ;;
    escape | duplicate | duplicate-directory) [[ $status == 2 ]] ;;
    *) [[ $status == 1 ]] && grep -q 'term of the deployment' "$work/scanner.log" ;;
  esac || { cat "$work/scanner.log" >&2; printf '%s: unexpected scan exit %s\n' "$mode" "$status" >&2; exit 1; }
  printf '%s: scan exit %s\n' "$mode" "$status"
done
