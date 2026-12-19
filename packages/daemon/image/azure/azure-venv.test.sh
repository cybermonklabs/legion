#!/usr/bin/env bash
# Tests azure-venv.sh, azure_venv's action (azure.bzl), with the uv the image pins, over wheels and a
# hashed lock this test writes: azure-cli's wheel, which ships `az` as a `#!python` script with its
# licence, and one more. The CPython it installs on is a tree whose python runs this machine's
# python3, of whose version the test names the tree. The action runs as Bazel runs it, each path it
# is given, and each path its lists name, relative to its working directory.
#
# - The layer: every entry is root's with one fixed time under ./opt/azure-cli/; env/bin/az is uv's
#   relocatable script; pyvenv.cfg's home and env/bin/python name the CPython at
#   /opt/azure-cli/python/cpython-<version>-linux-x86_64-gnu, beside its minor version's link;
#   bin/az is the wrapper, mode 0755; the CPython's files lose group and other write.
# - Bytecode: each module of the wheels has unchecked-hash bytecode whose source path is under
#   /opt/azure-cli/env.
# - The two licence outputs are azure-cli's wheel's LICENSE.txt and the CPython's.
# - No file or symlink of the layer holds the action's scratch path; planted, an installer that
#   leaves a file holding the path it installed into fails the action, naming the file.
# - A wheel whose bytes are not the ones the lock hashes fails the action.
# - Wheels whose files have another modification time give a byte-equal layer, and every file a
#   RECORD of the layer names is in it.
#
# Usage: azure-venv.test.sh <bsdtar> <uv>, each as an rlocation path.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1 uv=$TEST_SRCDIR/$2
script=$PWD/packages/daemon/image/azure/azure-venv.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/azure-venv.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0
python=$(command -v python3) || { echo "FAIL: no python3 on PATH"; exit 1; }
version=$("$python" -c 'import platform; print(platform.python_version())')
minor=${version%.*}
tag=$("$python" -c 'import sys; print(sys.implementation.cache_tag)')
cpython=cpython-$version-linux-x86_64-gnu

pass() { echo "ok: $1"; }
fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
}

# The wheels and the lock that hashes them.
mkdir -p "$work/wheels"
"$python" - "$work/wheels" <<'EOF'
import base64
import hashlib
import os
import sys
import zipfile


def wheel(directory, name, version, files):
    dist = "%s-%s" % (name, version)
    files = dict(files)
    files[dist + ".dist-info/METADATA"] = "Metadata-Version: 2.1\nName: %s\nVersion: %s\n" % (name, version)
    files[dist + ".dist-info/WHEEL"] = "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: py3-none-any\n"
    record = []
    for path, text in files.items():
        digest = base64.urlsafe_b64encode(hashlib.sha256(text.encode()).digest()).rstrip(b"=").decode()
        record.append("%s,sha256=%s,%d" % (path, digest, len(text.encode())))
    record.append(dist + ".dist-info/RECORD,,")
    files[dist + ".dist-info/RECORD"] = "\n".join(record) + "\n"
    with zipfile.ZipFile(os.path.join(directory, dist + "-py3-none-any.whl"), "w") as out:
        for path, text in files.items():
            info = zipfile.ZipInfo(path, (2020, 1, 1, 0, 0, 0))
            info.external_attr = (0o755 if "/scripts/" in path else 0o644) << 16
            out.writestr(info, text)


wheel(sys.argv[1], "azure_cli", "1.0", {
    "azure/__init__.py": "",
    "azure/cli/__init__.py": "def main():\n    print('az ran')\n",
    "azure_cli-1.0.data/scripts/az": "#!python\nfrom azure.cli import main\nmain()\n",
    "azure_cli-1.0.dist-info/licenses/LICENSE.txt": "azure-cli licence\n",
})
wheel(sys.argv[1], "knack", "1.0", {"knack/__init__.py": "NAME = 'knack'\n"})
EOF
for name in azure_cli knack; do
  file=$work/wheels/$name-1.0-py3-none-any.whl
  printf '%s==1.0 \\\n    --hash=sha256:%s\n' "${name//_/-}" "$(sha256sum "$file" | cut -d' ' -f1)"
done > "$work/requirements.txt"
(cd "$work" && printf '%s\n' wheels/*.whl) > "$work/wheels.list"
mkdir -p "$work/bin"
ln -s "$bsdtar" "$work/bin/bsdtar"
ln -s "$uv" "$work/bin/uv"

# The CPython tree: its python, which runs this machine's python3, and its licence, each with the
# group write a python-build-standalone archive gives its files.
mkdir -p "$work/cpython/bin" "$work/cpython/lib/python$minor"
printf '#!/bin/sh\nexec %s "$@"\n' "$python" > "$work/cpython/bin/python$minor"
printf 'CPython licence\n' > "$work/cpython/lib/python$minor/LICENSE.txt"
chmod 0775 "$work/cpython/bin/python$minor"
chmod 0664 "$work/cpython/lib/python$minor/LICENSE.txt"
printf '%s\t%s\n' "cpython/bin/python$minor" "bin/python$minor" \
  "cpython/lib/python$minor/LICENSE.txt" "lib/python$minor/LICENSE.txt" > "$work/runtime.tsv"
printf '#!/bin/sh\nexec /opt/azure-cli/env/bin/az "$@"\n' > "$work/az"

# venv <case> [<uv>]: runs the action in $work with that uv, its outputs under $work/<case>.out/
# and its scratch under $work/<case>.tmp/, and unpacks the layer into $work/<case>.layer/.
venv() {
  local out=$work/$1.out
  mkdir -p "$out" "$work/$1.tmp" "$work/$1.layer"
  status=0
  (cd "$work" && env -i PATH=/usr/bin:/bin TMPDIR="$work/$1.tmp" bash "$script" bin/bsdtar "${2:-bin/uv}" \
    "$version" runtime.tsv requirements.txt wheels.list az "$1.out/layer.tar.gz" "$1.out/LICENSE.txt" \
    "$1.out/python-LICENSE.txt") > "$out/log" 2>&1 || status=$?
  [ "$status" != 0 ] || "$bsdtar" -xf "$out/layer.tar.gz" -C "$work/$1.layer"
}

# mode <file>: its octal mode.
mode() { stat -c %a "$1"; }

venv plain
opt=$work/plain.layer/opt/azure-cli
name="azure-cli's wheels install into a venv"
if [ "$status" = 0 ]; then pass "$name"; else fail "$name: exit $status: $(cat "$work/plain.out/log")"; fi

name="every entry of the layer is root's, with one fixed time, under ./opt/azure-cli/"
"$bsdtar" -cf - --format=mtree --options '!all,!use-set,uid,gid,uname,gname,time' \
  @"$work/plain.out/layer.tar.gz" > "$work/plain.mtree" 2>&1
odd=$(awk 'NR > 1 && !($1 == "./opt" || $1 ~ /^\.\/opt\/azure-cli(\/|$)/) { print; next }
  NR > 1 { for (i = 2; i <= NF; i++) if ($i ~ /^(uid|gid)=/ && $i !~ /=0$/ || $i ~ /^(uname|gname)=/ && $i !~ /=root$/ || $i ~ /^time=/ && $i != "time=946684800.0") { print; next } }' \
  "$work/plain.mtree")
if [ -d "$opt" ] && [ -z "$odd" ]; then pass "$name"; else fail "$name: $odd"; fi

name="env/bin/az is uv's relocatable script, which runs env/bin/python beside it"
first=$(sed -n 1p "$opt/env/bin/az" 2>&1)
second=$(sed -n 2p "$opt/env/bin/az" 2>&1)
if [ "$first" = '#!/bin/sh' ] && [[ $second == *'realpath -- "$0"'*"'python'"* ]]; then
  pass "$name"
else
  fail "$name: $first / $second"
fi

name="pyvenv.cfg's home is the CPython's bin under /opt/azure-cli, and the venv is relocatable"
if grep -qxF "home = /opt/azure-cli/python/$cpython/bin" "$opt/env/pyvenv.cfg" &&
  grep -qxF 'relocatable = true' "$opt/env/pyvenv.cfg" && [ "$(grep -c '^home' "$opt/env/pyvenv.cfg")" = 1 ]; then
  pass "$name"
else
  fail "$name: $(cat "$opt/env/pyvenv.cfg" 2>&1)"
fi

name="env/bin/python is the CPython's python under /opt/azure-cli, and python3 links to it"
if [ "$(readlink "$opt/env/bin/python")" = "/opt/azure-cli/python/$cpython/bin/python$minor" ] &&
  [ "$(readlink "$opt/env/bin/python3")" = python ]; then
  pass "$name"
else
  fail "$name: $(ls -l "$opt/env/bin" 2>&1)"
fi

name="the CPython's minor version links to its tree"
if [ "$(readlink "$opt/python/cpython-$minor-linux-x86_64-gnu")" = "$cpython" ]; then pass "$name"; else fail "$name"; fi

name="bin/az is the wrapper, mode 0755, and the CPython's files lose group and other write"
if cmp -s "$work/az" "$opt/bin/az" && [ "$(mode "$opt/bin/az")" = 755 ] &&
  [ "$(mode "$opt/python/$cpython/bin/python$minor")" = 755 ] &&
  [ "$(mode "$opt/python/$cpython/lib/python$minor/LICENSE.txt")" = 644 ]; then
  pass "$name"
else
  fail "$name: $(ls -l "$opt/bin/az" "$opt/python/$cpython/bin/python$minor" "$opt/python/$cpython/lib/python$minor/LICENSE.txt" 2>&1)"
fi

site=env/lib/python$minor/site-packages
for module in azure/cli/__init__ knack/__init__; do
  name="$module has unchecked-hash bytecode of its /opt/azure-cli path"
  file=$opt/$site/$(dirname "$module")/__pycache__/$(basename "$module").$tag.pyc
  got=$([ -f "$file" ] && "$python" -c 'import marshal, sys
data = open(sys.argv[1], "rb").read()
print(int.from_bytes(data[4:8], "little"), marshal.loads(data[16:]).co_filename)' "$file")
  if [ "$got" = "1 /opt/azure-cli/$site/$module.py" ]; then pass "$name"; else fail "$name: '$got'"; fi
done

name="the licence outputs are azure-cli's wheel's LICENSE.txt and the CPython's"
if [ "$(cat "$work/plain.out/LICENSE.txt" 2>&1)" = 'azure-cli licence' ] &&
  [ "$(cat "$work/plain.out/python-LICENSE.txt" 2>&1)" = 'CPython licence' ]; then
  pass "$name"
else
  fail "$name"
fi

name="no file or symlink of the layer holds the action's scratch path"
held=$(grep -rlF "$work/plain.tmp" "$work/plain.layer"; find "$work/plain.layer" -type l -lname "*$work/plain.tmp*")
if [ -d "$opt" ] && [ -z "$held" ]; then pass "$name"; else fail "$name: $held"; fi

touch -d @981173106 "$work"/wheels/*.whl
venv retimed
name="wheels whose files have another modification time give a byte-equal layer"
if [ "$status" = 0 ] && cmp -s "$work/plain.out/layer.tar.gz" "$work/retimed.out/layer.tar.gz"; then
  pass "$name"
else
  fail "$name: exit $status: $(diff -rq --no-dereference "$work/plain.layer" "$work/retimed.layer" 2>&1 | head -5)"
fi

name="every file a RECORD of the layer names is in the layer"
missing=$("$python" - "$opt/env/lib/python$minor/site-packages" <<'EOF'
import csv
import glob
import os
import sys

site = sys.argv[1]
for record in glob.glob(os.path.join(site, "*.dist-info", "RECORD")):
    for row in csv.reader(open(record)):
        if row and not os.path.lexists(os.path.normpath(os.path.join(site, row[0]))):
            print(row[0])
EOF
)
if [ -n "$(ls "$opt"/env/lib/python"$minor"/site-packages/*.dist-info/RECORD 2>/dev/null)" ] && [ -z "$missing" ]; then
  pass "$name"
else
  fail "$name: $missing"
fi

# An installer that leaves the path it installed into in a file of the venv.
cat > "$work/uv-planted" <<EOF
#!/bin/sh
"$uv" "\$@" || exit
[ "\$1" = pip ] || exit 0
while [ "\$#" -gt 0 ]; do
  [ "\$1" = --python ] && printf '%s\n' "\$2" > "\$(dirname "\$2")/../planted"
  shift
done
EOF
chmod 0755 "$work/uv-planted"
venv planted uv-planted
name="planted: a file of the layer holding the action's scratch path fails the action, naming it"
if [ "$status" != 0 ] && grep -q 'env/planted' "$work/planted.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/planted.out/log")"
fi

cp "$work/wheels/knack-1.0-py3-none-any.whl" "$work/knack.whl"
printf 'tampered' >> "$work/wheels/knack-1.0-py3-none-any.whl"
venv tampered
cp "$work/knack.whl" "$work/wheels/knack-1.0-py3-none-any.whl"
name="a wheel whose bytes are not the ones the lock hashes fails the action"
if [ "$status" != 0 ] && grep -q knack "$work/tampered.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/tampered.out/log")"
fi

[ "$failures" = 0 ] || { echo "azure-venv.test.sh: $failures case(s) failed"; exit 1; }
echo "azure-venv.test.sh: every case passed"
