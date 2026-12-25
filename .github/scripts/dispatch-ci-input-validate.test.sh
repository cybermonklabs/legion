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

def tar_bytes(entries, directories=(), links=()):
    buf = BytesIO()
    with tarfile.open(fileobj=buf, mode='w') as tar:
        for name in directories:
            member = tarfile.TarInfo(name)
            member.type = tarfile.DIRTYPE
            member.mode = 0o755
            tar.addfile(member)
        for name, target in links:
            member = tarfile.TarInfo(name)
            member.type = tarfile.SYMTYPE
            member.linkname = target
            tar.addfile(member)
        for name, data in entries:
            member = tarfile.TarInfo(name)
            member.size = len(data)
            tar.addfile(member, BytesIO(data))
    return buf.getvalue()

source = tar_bytes([('docs/README.md', b'public source\n')],
                   ('docs', 'docs') if mode == 'duplicate-directory' else ('docs',))
if mode == 'duplicate':
    source = tar_bytes([('README.md', b'first\n'), ('./README.md', b'second\n')])
install = tar_bytes([('node_modules/library/index.js', b'public install\n')],
                    ('node_modules', 'node_modules/library'))
module = BytesIO()
with zipfile.ZipFile(module, 'w', compression=zipfile.ZIP_DEFLATED) as z:
    name = '../escaped' if mode == 'escape' else 'example.org/library@v0.0.1/README.md'
    z.writestr(name, b'public module\n')
entries = [('source.tar', source), ('node_modules.tar', install)]
dirs = ['goproxy', 'goproxy/example.org', 'goproxy/example.org/library', 'goproxy/example.org/library/@v']
if mode == 'missing-install':
    entries.pop()
if mode == 'missing-proxy':
    dirs = []
elif mode != 'empty-proxy':
    entries.append(('goproxy/example.org/library/@v/v0.0.1.zip', module.getvalue()))
outer = tar_bytes(entries, dirs, [('goproxy/link', '../source.tar')] if mode == 'outer-link' else [])
(root / 'fixture.tar').write_bytes(outer)
PY
  zstd -qf "$work/fixture.tar" -o "$work/fixture.tar.zst"
}

inventory_fixture() {
  python3 - "$work" "$root/.github/scripts/dispatch-ci-input-inventory.py" <<'PY'
from pathlib import Path
import subprocess
import sys

work, inventory = map(Path, sys.argv[1:])
assets = work / 'assets'
assets.mkdir()
command = [sys.executable, str(inventory)]
rows = subprocess.check_output([*command, 'rows'], text=True).splitlines()
assert len(rows) == 10
for row in rows:
    name, commit, variant = row.split('\t')
    for platform in ('linux-amd64', 'linux-arm64'):
        (assets / f'{name}-{commit}-{platform}-{variant}.tar.zst').write_bytes(b'fixture')
verify = [*command, 'verify', str(assets)]
assert len(subprocess.check_output(verify, text=True).splitlines()) == 20
asset = next(assets.glob('*-linux-arm64-*.tar.zst'))
base = asset.name.split('-')[0]
asset.rename(assets / asset.name.replace(base, 'dispatch_unexpected_source', 1))
assert len(list(assets.iterdir())) == 20
result = subprocess.run(verify, capture_output=True, text=True)
assert result.returncode == 1 and 'inventory does not match' in result.stderr, result
print('inventory: exact set accepted; different set of twenty refused')
PY
}

if (($# == 0)); then
  set -- escape duplicate duplicate-directory missing-install missing-proxy empty-proxy outer-link clean inventory
fi
for mode; do
  if [[ $mode == inventory ]]; then
    inventory_fixture
    continue
  fi
  fixture "$mode"
  status=0
  bash "$root/.github/scripts/dispatch-ci-input-validate.sh" "$work/fixture.tar.zst" \
    > "$work/validation.log" 2>&1 || status=$?
  case $mode in
    clean) [[ $status == 0 ]] ;;
    escape | duplicate | duplicate-directory | missing-install | missing-proxy | empty-proxy | outer-link) [[ $status == 2 ]] ;;
  esac || { cat "$work/validation.log" >&2; printf '%s: unexpected validation exit %s\n' "$mode" "$status" >&2; exit 1; }
  printf '%s: validation exit %s\n' "$mode" "$status"
done
