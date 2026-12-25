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
host_shape = b'layout' b'.internal' b'.algorithm\n'
proper_shape = b'A ' b'Tra' b'jectory field\n'
protocol_field = b'SSH_' b'AGENT' b'C_EXTENSION\n'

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

source = tar_bytes([('docs/README.md', canary if mode == 'source' else b'public source\n')],
                   ('docs', 'docs') if mode == 'duplicate-directory' else ('docs',))
if mode == 'source-heuristics':
    source = tar_bytes([('docs/README.md', host_shape)])
if mode == 'source-heuristic-path':
    source = tar_bytes([('docs/layout' '.internal' '.algorithm', b'public source\n')])
if mode == 'source-binary':
    source = tar_bytes([('bun.lock', b'\0' + canary)])
if mode == 'duplicate':
    source = tar_bytes([('README.md', canary), ('./README.md', b'public source\n')])
install = tar_bytes([('node_modules/library/index.js', canary if mode == 'install' else b'public install\n')],
                    ('node_modules', 'node_modules/library'))
if mode == 'dependency-heuristics':
    install = tar_bytes([('node_modules/library/options.js', host_shape + proper_shape + protocol_field)])
if mode == 'dependency-repo-name':
    install = tar_bytes([('node_modules/library/test.bin', b'\0 agent' b'-c \0')])
if mode == 'dependency-company-name':
    install = tar_bytes([('node_modules/library/bun.lock', b'\0 Tra' b'jectory Labs \0')])
module = BytesIO()
with zipfile.ZipFile(module, 'w', compression=zipfile.ZIP_DEFLATED) as z:
    content = {
        'module': canary,
        'dependency-heuristics': host_shape + proper_shape + protocol_field,
        'module-binary': b'\0' + canary,
    }.get(mode, b'public module\n')
    z.writestr('../devbox' if mode == 'escape' else 'example.org/library@v0.0.1/README.md', content)
    if mode == 'module-metadata':
        z.comment = canary
    if mode == 'path':
        z.writestr('example.org/library@v0.0.1/ci archive scanner fixture phrase', b'pinned path\n')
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
assert len(rows) == 11
for row in rows:
    name, commit, variant = row.split('\t')
    for platform in ('linux-amd64', 'linux-arm64'):
        (assets / f'{name}-{commit}-{platform}-{variant}.tar.zst').write_bytes(b'fixture')
verify = [*command, 'verify', str(assets)]
assert len(subprocess.check_output(verify, text=True).splitlines()) == 22
asset = next(assets.glob('*-linux-arm64-*.tar.zst'))
base = asset.name.split('-')[0]
asset.rename(assets / asset.name.replace(base, 'dispatch_unexpected_source', 1))
assert len(list(assets.iterdir())) == 22
result = subprocess.run(verify, capture_output=True, text=True)
assert result.returncode == 1 and 'inventory does not match' in result.stderr, result
print('inventory: exact set accepted; different set of twenty-two refused')
PY
}

if (($# == 0)); then
  set -- source source-binary source-heuristics source-heuristic-path install module module-binary module-metadata path \
    dependency-heuristics dependency-repo-name dependency-company-name \
    escape duplicate duplicate-directory missing-install missing-proxy empty-proxy outer-link clean inventory
fi
for mode; do
  if [[ $mode == inventory ]]; then
    inventory_fixture
    continue
  fi
  fixture "$mode"
  status=0
  env PRIVATE_NAME_PUBLIC_ONLY=no PRIVATE_NAME_TERMS='ci archive scanner fixture phrase' \
    bash "$root/.github/scripts/dispatch-ci-input-scan.sh" "$work/fixture.tar.zst" \
    > "$work/scanner.log" 2>&1 || status=$?
  case $mode in
    clean | dependency-heuristics) [[ $status == 0 ]] ;;
    escape | duplicate | duplicate-directory | missing-install | missing-proxy | empty-proxy | outer-link) [[ $status == 2 ]] ;;
    source-heuristics | source-heuristic-path) [[ $status == 1 ]] && grep -q 'names a private internal host' "$work/scanner.log" ;;
    dependency-repo-name) [[ $status == 1 ]] && grep -q 'names the private deployment repository' "$work/scanner.log" ;;
    dependency-company-name) [[ $status == 1 ]] && grep -q 'names the company' "$work/scanner.log" ;;
    *) [[ $status == 1 ]] && grep -q 'term of the deployment' "$work/scanner.log" ;;
  esac || { cat "$work/scanner.log" >&2; printf '%s: unexpected scan exit %s\n' "$mode" "$status" >&2; exit 1; }
  printf '%s: scan exit %s\n' "$mode" "$status"
done
