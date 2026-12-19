#!/usr/bin/env bash
# azure_venv's action (azure.bzl): writes <layer>, a gzip layer of /opt/azure-cli, azure-cli in a
# virtual environment on a CPython of its own, and the LICENSE.txt of azure-cli's wheel and of the
# CPython, which the notices read.
#
# - python/cpython-<version>-linux-x86_64-gnu/ is the CPython, the files <runtime> lists, each at
#   its path in the CPython's tree, with python/cpython-<major>.<minor>-linux-x86_64-gnu linked to
#   it, as uv installs a CPython.
# - env/ is a virtual environment on it, which uv makes relocatable, so its scripts run the python
#   beside them and name no path, and into which uv installs, offline, every wheel of <wheels> the
#   hashed lock <requirements> names, wheels alone, each held to its hash, with no dependency the
#   lock does not name. LINUX's images copy /opt/azure-cli whole, onto other distributions, so the
#   environment runs on its own CPython and not on the image's python3.
# - pyvenv.cfg's home and env/bin/python then name the CPython at its place in the image.
# - Bytecode of site-packages, with unchecked hashes: the layer's times are fixed, which would leave
#   timestamp bytecode stale, and /opt is read-only in a pod, so Python could not write its own at
#   run time. Each file's source path is its path under /opt/azure-cli. A file that does not compile
#   fails the action. One process compiles every file: marshal flags an object by its reference
#   count, which follows what the process compiled before, so a parallel compile's bytes depend on
#   which worker took which file.
# - bin/az is <wrapper>, mode 0755; the tree is readable by every user and writable by root alone.
# - A file or symlink of the layer that holds the action's scratch path fails the action, naming
#   it: the layer runs at /opt/azure-cli alone.
#
# Usage: azure-venv.sh <bsdtar> <uv> <version> <runtime> <requirements> <wheels> <wrapper> <layer>
#   <license> <python license>: <version> the CPython's, <runtime> `<file>\t<path in the CPython's
#   tree>` lines, <wheels> one wheel a line.
set -euo pipefail
umask 022

bsdtar=$1 uv=$2 version=$3 runtime=$4 requirements=$5 wheels=$6 wrapper=$7 layer=$8 license=$9
python_license=${10}
work=$(mktemp -d "${TMPDIR:-/tmp}/azure-venv.XXXXXX")
trap 'rm -rf "$work"' EXIT
work=$(cd "$work" && pwd -P)
fail() {
  echo "azure_venv: $1" >&2
  exit 1
}
absolute() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "$PWD/$1" ;;
  esac
}
bsdtar=$(absolute "$bsdtar")
layer=$(absolute "$layer")
uv=$(absolute "$uv")
requirements=$(absolute "$requirements")

# run <name> <command>...: the command with its output in $work/<name>, which a failure prints.
run() {
  local log=$work/$1
  shift
  env -i PATH=/usr/bin:/bin HOME="$work/home" UV_CACHE_DIR="$work/uv-cache" PYTHONHASHSEED=0 \
    "$@" > "$log" 2>&1 || {
    cat "$log" >&2
    fail "$* exited nonzero"
  }
}

minor=${version%.*}
cpython=cpython-$version-linux-x86_64-gnu
opt=$work/layer/opt/azure-cli
mkdir -p "$opt/python/$cpython" "$opt/bin" "$work/home" "$work/wheels"
while IFS=$'\t' read -r file path; do
  mkdir -p "$(dirname "$opt/python/$cpython/$path")"
  cp -L --preserve=mode "$file" "$opt/python/$cpython/$path"
done < "$runtime"
ln -s "$cpython" "$opt/python/cpython-$minor-linux-x86_64-gnu"
python=$opt/python/$cpython/bin/python$minor
[ -x "$python" ] || fail "$runtime lists no bin/python$minor"

while read -r wheel; do
  [ ! -e "$work/wheels/$(basename "$wheel")" ] || fail "two wheels are named $(basename "$wheel")"
  ln -s "$(realpath "$wheel")" "$work/wheels/$(basename "$wheel")"
done < "$wheels"

run venv "$uv" venv --no-config --offline --relocatable --python "$python" "$opt/env"
run install "$uv" pip install --no-config --offline --no-index --find-links "$work/wheels" \
  --python "$opt/env/bin/python" --require-hashes --only-binary :all: --no-deps --no-cache \
  -r "$requirements"
site=env/lib/python$minor/site-packages
# Each dist-info's uv_cache.json holds the change time of the wheel's file, which uv alone reads, to
# tell whether to install it again; it goes, with its RECORD line, or the layer would name when the
# wheels were fetched.
for record in "$opt/$site"/*.dist-info/RECORD; do
  sed -i '/\.dist-info\/uv_cache\.json,/d' "$record"
done
rm -f "$opt/$site"/*.dist-info/uv_cache.json
# compileall writes the bytecode it is asked for alone: PYTHONDONTWRITEBYTECODE keeps the modules
# it imports itself, of the CPython's library, from timestamp bytecode.
run compile env PYTHONDONTWRITEBYTECODE=1 "$python" -m compileall -q -j1 \
  --invalidation-mode unchecked-hash -d "/opt/azure-cli/$site" "$opt/$site"

grep -c '^home = ' "$opt/env/pyvenv.cfg" | grep -qx 1 || fail "env/pyvenv.cfg holds no one home line"
sed -i "s|^home = .*|home = /opt/azure-cli/python/$cpython/bin|" "$opt/env/pyvenv.cfg"
for link in "$opt"/env/bin/python*; do
  [ ! -L "$link" ] || case $(readlink "$link") in
    /*) ln -sfn "/opt/azure-cli/python/$cpython/bin/python$minor" "$link" ;;
  esac
done
install -m 0755 "$wrapper" "$opt/bin/az"

shopt -s nullglob
licenses=("$opt/$site"/azure_cli-*.dist-info/licenses/LICENSE.txt)
shopt -u nullglob
[ "${#licenses[@]}" = 1 ] || fail "the environment holds ${#licenses[@]} azure_cli-*.dist-info/licenses/LICENSE.txt files; the notices take one"
cp "${licenses[0]}" "$license"
cp "$opt/python/$cpython/lib/python$minor/LICENSE.txt" "$python_license"

chmod -R a+rX,go-w "$opt"
held=$(cd "$work/layer" && { grep -rlF "$work" . || true; find . -type l -lname "*$work*"; })
[ -z "$held" ] || fail "these files of the layer hold the action's scratch path $work: $held"

# Every entry root's at one fixed time, in name order, so the layer is a function of its inputs.
chmod 0755 "$work/layer/opt"
find "$work/layer" -mindepth 1 -exec touch -h -d @946684800 {} +
cd "$work/layer"
find ./opt | LC_ALL=C sort > "$work/entries"
"$bsdtar" -cf "$layer" --format=gnutar --uid 0 --gid 0 --uname root --gname root -n -T "$work/entries" \
  --gzip --options 'gzip:!timestamp'
