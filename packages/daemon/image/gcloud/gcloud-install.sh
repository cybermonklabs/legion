#!/usr/bin/env bash
# gcloud_install's action (gcloud.bzl): writes <layer>, a gzip layer of /opt/google-cloud-sdk
# installed, configured and byte-compiled, and the SDK's LICENSE and its bundled Python's
# LICENSE.txt, which the notices read.
#
# - The SDK is <archive> unpacked whole, so its symlinks, modes and empty directories are the
#   archive's.
# - install.sh lists the channel's components, which it reads from the address of the
#   installation property component_manager/snapshot_url: the action points that at <components>,
#   the listing of this release, and restores it after, so the install reads no network. Any other
#   installation property install.sh leaves changed fails the action, naming the properties before
#   and after it.
# - Two installation properties are set: component_manager/disable_update_check, and
#   core/custom_ca_certs_file at Debian's root bundle, since the CA files the SDK bundles hold roots
#   Debian's does not trust.
# - Bytecode, written with the SDK's bundled Python and unchecked hashes: the layer's times are
#   fixed, which would leave timestamp bytecode stale, and /opt is read-only in a pod, so Python
#   could not write its own at run time. It covers lib/ and platform/bq/ but the trees of Python 2
#   sources and the generated API clients, of which a command imports the one it calls, with compute
#   v1's clients compiled; and every other module of the SDK the action's own gcloud calls import,
#   the bundled Python's standard library and generated_clients/apis/apis_map.py among them, since
#   every gcloud call imports them too. Each file's source path is its path under
#   /opt/google-cloud-sdk. A file of those trees that does not compile fails the action. One process
#   compiles every file: marshal flags an object by its reference count, which follows what the
#   process compiled before, so a parallel compile's bytes depend on which worker took which file.
# - gcloud runs with a configuration directory of the action's own, and does not ask a cloud
#   metadata server for the machine's account, so nothing of the machine reaches the layer.
#
# Usage: gcloud-install.sh <bsdtar> <archive> <components> <layer> <license> <python license>
set -euo pipefail
umask 022

bsdtar=$1 archive=$2 components=$3 layer=$4 license=$5 python_license=$6
work=$(mktemp -d "${TMPDIR:-/tmp}/gcloud-install.XXXXXX")
trap 'rm -rf "$work"' EXIT
# The path Python names each module by, symlinks resolved, which PYTHONPYCACHEPREFIX mirrors.
work=$(cd "$work" && pwd -P)
fail() {
  echo "gcloud_install: $1" >&2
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
listing=$(realpath "$components")

mkdir -p "$work/layer/opt" "$work/home" "$work/imported"
"$bsdtar" -xf "$archive" -C "$work/layer/opt"
root=$work/layer/opt/google-cloud-sdk
[ -x "$root/bin/gcloud" ] || fail "$archive holds no google-cloud-sdk/bin/gcloud"
python=$root/platform/bundledpythonunix/bin/python3
[ -x "$python" ] || fail "$archive holds no bundled Python at google-cloud-sdk/platform/bundledpythonunix/bin/python3"

# run <name> <command>...: the command in the SDK's environment, its standard output in
# $work/<name> and its standard error in $work/<name>.err, both of which a failure prints.
run() {
  local out=$work/$1
  shift
  env -i PATH=/usr/bin:/bin HOME="$work/home" CLOUDSDK_CONFIG="$work/config" \
    CLOUDSDK_CORE_CHECK_GCE_METADATA=false PYTHONHASHSEED=0 PYTHONPYCACHEPREFIX="$work/imported" \
    "$@" > "$out" 2> "$out.err" || {
    cat "$out" "$out.err" >&2
    fail "$* exited nonzero"
  }
}
gcloud=$root/bin/gcloud

run properties.before "$gcloud" config list
run snapshot-url "$gcloud" config get-value component_manager/snapshot_url
run set-listing "$gcloud" config set --installation component_manager/snapshot_url "file://$listing"
run install sh "$root/install.sh" --quiet --usage-reporting false --path-update false --command-completion false
if grep -qxF '(unset)' "$work/snapshot-url.err"; then
  run restore-listing "$gcloud" config unset --installation component_manager/snapshot_url
else
  run restore-listing "$gcloud" config set --installation component_manager/snapshot_url "$(cat "$work/snapshot-url")"
fi
run properties.after "$gcloud" config list
if ! cmp -s "$work/properties.before" "$work/properties.after"; then
  {
    echo "the installation properties before install.sh:"
    cat "$work/properties.before"
    echo "the installation properties after install.sh and the listing's restore:"
    cat "$work/properties.after"
  } >&2
  fail "install.sh changed the installation properties"
fi
run update-check "$gcloud" config set --installation component_manager/disable_update_check true
run ca-certs "$gcloud" config set --installation core/custom_ca_certs_file /etc/ssl/certs/ca-certificates.crt
rm -rf "$root/.install/.backup"

# compile <compileall argument>...: the bytecode compileall is asked for, beside each source, and
# nothing else: PYTHONPYCACHEPREFIX would move it, and PYTHONDONTWRITEBYTECODE keeps the modules
# compileall imports itself from timestamp bytecode.
compile() {
  env -i PATH=/usr/bin:/bin PYTHONHASHSEED=0 PYTHONDONTWRITEBYTECODE=1 \
    "$python" -m compileall -q -j1 --invalidation-mode unchecked-hash "$@" > "$work/compile" 2>&1 || {
    cat "$work/compile" >&2
    fail "compileall $* failed"
  }
}
compile -x '/python2/|/lib/third_party/yaml/|/third_party/gflags/|/generated_clients/' \
  -d /opt/google-cloud-sdk/lib "$root/lib"
compile -x '/python2/|/lib/third_party/yaml/|/third_party/gflags/|/generated_clients/' \
  -d /opt/google-cloud-sdk/platform/bq "$root/platform/bq"
compile -d /opt/google-cloud-sdk/lib/googlecloudsdk/generated_clients/apis/compute/v1 \
  "$root/lib/googlecloudsdk/generated_clients/apis/compute/v1"

# The modules of the SDK the gcloud calls above imported, each the source of a bytecode file
# PYTHONPYCACHEPREFIX mirrored at its source's directory, less those the trees above compiled. The
# Python that names the cache tag writes no bytecode, or its start would leave timestamp bytecode of
# the standard library it imports in the layer.
tag=$(env -i PYTHONDONTWRITEBYTECODE=1 "$python" -c 'import sys; print(sys.implementation.cache_tag)')
[ -d "$work/imported$root" ] || fail "the gcloud calls wrote no bytecode of a module of the SDK"
(cd "$work/imported$root" && find . -name "*.$tag.pyc") | LC_ALL=C sort | while read -r file; do
  source=$root/${file#./}
  source=${source%."$tag".pyc}.py
  compiled=$(dirname "$source")/__pycache__/$(basename "$file")
  [ ! -f "$source" ] || [ -f "$compiled" ] || printf '%s\n' "$source"
done > "$work/imported.list"
[ ! -s "$work/imported.list" ] ||
  compile -s "$work/layer" -p / -i "$work/imported.list"

cp "$root/LICENSE" "$license"
shopt -s nullglob
licenses=("$root"/platform/bundledpythonunix/lib/python3.*/LICENSE.txt)
shopt -u nullglob
[ "${#licenses[@]}" = 1 ] ||
  fail "the bundled Python holds ${#licenses[@]} lib/python3.*/LICENSE.txt files; the notices take one"
cp "${licenses[0]}" "$python_license"

# Every entry root's at one fixed time, in name order, so the layer is a function of its inputs.
chmod 0755 "$work/layer/opt"
find "$work/layer" -mindepth 1 -exec touch -h -d @946684800 {} +
cd "$work/layer"
find ./opt | LC_ALL=C sort > "$work/entries"
"$bsdtar" -cf "$layer" --format=gnutar --uid 0 --gid 0 --uname root --gname root -n -T "$work/entries" \
  --gzip --options 'gzip:!timestamp'
