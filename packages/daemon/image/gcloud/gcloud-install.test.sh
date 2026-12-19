#!/usr/bin/env bash
# Tests gcloud-install.sh, gcloud_install's action (gcloud.bzl), over SDK archives this test writes
# in the layout of the Google Cloud SDK's: a gcloud that keeps its installation properties in the
# SDK's `properties` file and imports a module of lib/googlecloudsdk/generated_clients on every
# call, an install.sh that fails unless the components listing it reads is the file:// one the
# action points it at, and a bundled Python that is this machine's python3 and imports a module of
# its own tree, sitecustomize, at every start, as the SDK's imports its standard library. The
# action runs as Bazel runs it, each path it is given relative to its working directory.
#
# - The installed layer: every entry is root's with one fixed time under ./opt/google-cloud-sdk/,
#   the archive's symlink and empty directory are kept, the installation properties hold the two
#   the action sets and no listing address, and no file holds the action's scratch path.
# - Bytecode: each module of lib/ and platform/bq/ but the excluded trees, compute v1's clients,
#   the excluded module every gcloud call imports and the module the bundled Python imports at
#   every start have unchecked-hash bytecode whose source path is under /opt/google-cloud-sdk; an
#   excluded module no call imports has none, the Python 2 source of an excluded tree is not
#   compiled, and the layer holds no other kind of bytecode.
# - The two licence outputs are the SDK's LICENSE and its bundled Python's LICENSE.txt.
# - An SDK whose properties name a listing address of their own gets that address back.
# - Planted: an install.sh that also changes an installation property fails the action, naming the
#   property; a module outside the excluded trees that does not compile fails it too.
#
# Usage: gcloud-install.test.sh <bsdtar>, bsdtar as an rlocation path.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1
script=$PWD/packages/daemon/image/gcloud/gcloud-install.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/gcloud-install.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0
python=$(command -v python3) || { echo "FAIL: no python3 on PATH"; exit 1; }
tag=$("$python" -c 'import sys; print(sys.implementation.cache_tag)')
printf 'listing\n' > "$work/components.json"
mkdir -p "$work/bin"
ln -s "$bsdtar" "$work/bin/bsdtar"

pass() { echo "ok: $1"; }
fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
}

# sdk <name> <install.sh body> [<properties>]: writes $work/<name>.tar.gz, an archive of
# google-cloud-sdk/ whose install.sh runs the body after it checks its listing and arguments.
sdk() {
  local root=$work/$1/google-cloud-sdk
  mkdir -p "$root/bin" "$root/.install/.download" "$root/lib/googlecloudsdk/core" \
    "$root/lib/googlecloudsdk/generated_clients/apis/compute/v1" \
    "$root/lib/googlecloudsdk/generated_clients/apis/storage/v1" "$root/lib/third_party/yaml" \
    "$root/platform/bq/third_party/gflags" "$root/platform/bundledpythonunix/bin" \
    "$root/platform/bundledpythonunix/lib/python3.99"
  printf 'SDK licence\n' > "$root/LICENSE"
  printf 'bundled Python licence\n' > "$root/platform/bundledpythonunix/lib/python3.99/LICENSE.txt"
  printf 'STARTED = True\n' > "$root/platform/bundledpythonunix/lib/python3.99/sitecustomize.py"
  cat > "$root/platform/bundledpythonunix/bin/python3" <<EOF
#!/bin/sh
PYTHONPATH=\$(cd "\$(dirname "\$0")/../lib/python3.99" && pwd -P)
export PYTHONPATH
exec $python "\$@"
EOF
  chmod 0755 "$root/platform/bundledpythonunix/bin/python3"
  ln -s python3 "$root/platform/bundledpythonunix/bin/python"
  printf '%s' "${3:-$'[core]\ndisable_usage_reporting = True\n'}" > "$root/properties"
  cat > "$root/bin/gcloud" <<'EOF'
#!/bin/sh
root=$(cd "$(dirname "$0")/.." && pwd)
exec "$root/platform/bundledpythonunix/bin/python3" "$root/lib/gcloud.py" "$@"
EOF
  chmod 0755 "$root/bin/gcloud"
  cat > "$root/lib/gcloud.py" <<'EOF'
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from googlecloudsdk.core import config  # noqa: E402
from googlecloudsdk.generated_clients.apis import apis_map  # noqa: E402,F401

config.main(sys.argv[1:])
EOF
  cat > "$root/lib/googlecloudsdk/core/config.py" <<'EOF'
import configparser
import os
import sys

PROPERTIES = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..", "properties")


def load():
    parser = configparser.ConfigParser()
    parser.read(PROPERTIES)
    return parser


def save(parser):
    with open(PROPERTIES, "w") as out:
        parser.write(out)


def main(argv):
    parser = load()
    if argv[:2] == ["config", "list"]:
        for section in sorted(parser.sections()):
            if parser[section]:
                print("[%s]" % section)
                for key in sorted(parser[section]):
                    print("%s = %s" % (key, parser[section][key]))
        print("Your active configuration is: [default]", file=sys.stderr)
        return
    section, key = argv[-2 if argv[1] == "set" else -1].split("/")
    if argv[:2] == ["config", "get-value"]:
        if parser.has_option(section, key):
            print(parser[section][key])
        else:
            print("(unset)", file=sys.stderr)
    elif argv[:3] == ["config", "set", "--installation"]:
        if not parser.has_section(section):
            parser.add_section(section)
        parser[section][key] = argv[4]
        save(parser)
    elif argv[:3] == ["config", "unset", "--installation"]:
        parser.remove_option(section, key)
        save(parser)
    else:
        sys.exit("gcloud: no such command: %s" % argv)
EOF
  : > "$root/lib/googlecloudsdk/__init__.py"
  : > "$root/lib/googlecloudsdk/core/__init__.py"
  : > "$root/lib/googlecloudsdk/generated_clients/__init__.py"
  : > "$root/lib/googlecloudsdk/generated_clients/apis/__init__.py"
  printf 'MAP = {"compute": "v1"}\n' > "$root/lib/googlecloudsdk/generated_clients/apis/apis_map.py"
  printf 'CLIENT = "compute"\n' > "$root/lib/googlecloudsdk/generated_clients/apis/compute/v1/compute_v1_client.py"
  printf 'CLIENT = "storage"\n' > "$root/lib/googlecloudsdk/generated_clients/apis/storage/v1/storage_v1_client.py"
  printf 'print "Python 2"\n' > "$root/lib/third_party/yaml/constructor.py"
  printf 'print "Python 2"\n' > "$root/platform/bq/third_party/gflags/flags.py"
  printf 'COMMAND = "bq"\n' > "$root/platform/bq/bq.py"
  {
    echo '#!/bin/sh'
    echo 'root=$(dirname "$0")'
    echo '[ "$*" = "--quiet --usage-reporting false --path-update false --command-completion false" ] || { echo "install.sh: arguments $*" >&2; exit 1; }'
    echo 'url=$("$root/bin/gcloud" config get-value component_manager/snapshot_url 2>/dev/null)'
    echo 'case $url in file://*) ;; *) echo "install.sh: would fetch the listing at $url" >&2; exit 1 ;; esac'
    echo '[ "$(cat "${url#file://}")" = listing ] || { echo "install.sh: $url is not the listing" >&2; exit 1; }'
    printf '%s\n' "$2"
  } > "$root/install.sh"
  chmod 0755 "$root/install.sh"
  "$bsdtar" -czf "$work/$1.tar.gz" -C "$work/$1" google-cloud-sdk
}

# install <name>: runs the action in $work over <name>.tar.gz, its outputs under $work/<name>.out/,
# its scratch under $work/<name>.tmp/, and unpacks the layer into $work/<name>.layer/.
install() {
  local out=$work/$1.out
  mkdir -p "$out" "$work/$1.tmp" "$work/$1.layer"
  status=0
  (cd "$work" && env -i PATH=/usr/bin:/bin TMPDIR="$work/$1.tmp" bash "$script" bin/bsdtar "$1.tar.gz" \
    components.json "$1.out/layer.tar.gz" "$1.out/LICENSE" "$1.out/python-LICENSE.txt") \
    > "$out/log" 2>&1 || status=$?
  [ "$status" != 0 ] || "$bsdtar" -xf "$out/layer.tar.gz" -C "$work/$1.layer"
}

# pyc <file>: `<flags> <source path>` of a bytecode file this machine's Python wrote.
pyc() {
  "$python" - "$1" <<'EOF'
import marshal
import sys

data = open(sys.argv[1], "rb").read()
print(int.from_bytes(data[4:8], "little"), marshal.loads(data[16:]).co_filename)
EOF
}

sdk plain ''
install plain
sdk_root=$work/plain.layer/opt/google-cloud-sdk
name="an SDK whose install.sh keeps the installation properties installs"
if [ "$status" = 0 ]; then pass "$name"; else fail "$name: exit $status: $(cat "$work/plain.out/log")"; fi

name="every entry of the layer is root's, with one fixed time, under ./opt/google-cloud-sdk/"
"$bsdtar" -cf - --format=mtree --options '!all,!use-set,type,uid,gid,uname,gname,time' \
  @"$work/plain.out/layer.tar.gz" > "$work/plain.mtree"
odd=$(awk 'NR > 1 && !($1 == "./opt" || $1 ~ /^\.\/opt\/google-cloud-sdk(\/|$)/) { print; next }
  NR > 1 { for (i = 2; i <= NF; i++) if ($i ~ /^(uid|gid)=/ && $i !~ /=0$/ || $i ~ /^(uname|gname)=/ && $i !~ /=root$/ || $i ~ /^time=/ && $i != "time=946684800.0") { print; next } }' \
  "$work/plain.mtree")
if [ -s "$work/plain.mtree" ] && [ -z "$odd" ]; then pass "$name"; else fail "$name: $odd"; fi

name="the archive's symlink and empty directory are kept"
link=$(readlink "$sdk_root/platform/bundledpythonunix/bin/python")
if [ "$link" = python3 ] && [ -d "$sdk_root/.install/.download" ]; then pass "$name"; else fail "$name: link '$link'"; fi

name="the installation properties hold the two the action sets and no listing address"
if grep -qxF 'disable_update_check = true' "$sdk_root/properties" &&
  grep -qxF 'custom_ca_certs_file = /etc/ssl/certs/ca-certificates.crt' "$sdk_root/properties" &&
  grep -qxF 'disable_usage_reporting = True' "$sdk_root/properties" &&
  ! grep -q snapshot_url "$sdk_root/properties"; then
  pass "$name"
else
  fail "$name: $(cat "$sdk_root/properties")"
fi

name="no file of the layer holds the action's scratch path"
held=$(grep -rlF -e "$work/plain.tmp" -e "$(cd "$work/plain.tmp" && pwd -P)" "$work/plain.layer")
if [ -f "$sdk_root/properties" ] && [ -z "$held" ]; then pass "$name"; else fail "$name: $held"; fi

for module in lib/gcloud lib/googlecloudsdk/core/config platform/bq/bq \
  lib/googlecloudsdk/generated_clients/apis/compute/v1/compute_v1_client \
  lib/googlecloudsdk/generated_clients/apis/apis_map lib/googlecloudsdk/generated_clients/__init__ \
  platform/bundledpythonunix/lib/python3.99/sitecustomize; do
  name="$module has unchecked-hash bytecode of its /opt/google-cloud-sdk path"
  file=$sdk_root/$(dirname "$module")/__pycache__/$(basename "$module").$tag.pyc
  got=$([ -f "$file" ] && pyc "$file")
  if [ "$got" = "1 /opt/google-cloud-sdk/$module.py" ]; then pass "$name"; else fail "$name: '$got'"; fi
done

for module in lib/googlecloudsdk/generated_clients/apis/storage/v1/storage_v1_client \
  lib/third_party/yaml/constructor platform/bq/third_party/gflags/flags; do
  name="$module, excluded and imported by no call, has no bytecode"
  found=$(find "$sdk_root/$(dirname "$module")" -name "$(basename "$module").*.pyc" 2>&1)
  if [ -f "$sdk_root/$module.py" ] && [ -z "$found" ]; then pass "$name"; else fail "$name: $found"; fi
done

name="every bytecode file of the layer is unchecked-hash"
other=$(find "$work/plain.layer" -name '*.pyc' | while read -r file; do
  got=$(pyc "$file")
  [ "${got%% *}" = 1 ] || printf '%s: %s\n' "$file" "$got"
done)
if [ -n "$(find "$work/plain.layer" -name '*.pyc')" ] && [ -z "$other" ]; then pass "$name"; else fail "$name: $other"; fi

name="the licence outputs are the SDK's LICENSE and its bundled Python's LICENSE.txt"
if [ "$(cat "$work/plain.out/LICENSE")" = 'SDK licence' ] &&
  [ "$(cat "$work/plain.out/python-LICENSE.txt")" = 'bundled Python licence' ]; then
  pass "$name"
else
  fail "$name"
fi

sdk listed '' $'[core]\ndisable_usage_reporting = True\n\n[component_manager]\nsnapshot_url = https://example.invalid/components.json\n'
install listed
name="an SDK whose properties name a listing address gets it back after install.sh"
if [ "$status" = 0 ] &&
  grep -qxF 'snapshot_url = https://example.invalid/components.json' "$work/listed.layer/opt/google-cloud-sdk/properties"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/listed.out/log")"
fi

sdk changed '"$root/bin/gcloud" config set --installation core/disable_usage_reporting False'
install changed
name="an install.sh that changes an installation property fails the action, naming it"
if [ "$status" != 0 ] && grep -q 'installation properties' "$work/changed.out/log" &&
  grep -q 'disable_usage_reporting = False' "$work/changed.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/changed.out/log")"
fi

sdk broken ''
printf 'print "Python 2"\n' > "$work/broken/google-cloud-sdk/lib/googlecloudsdk/core/broken.py"
"$bsdtar" -czf "$work/broken.tar.gz" -C "$work/broken" google-cloud-sdk
install broken
name="a module outside the excluded trees that does not compile fails the action, naming it"
if [ "$status" != 0 ] && grep -q 'broken.py' "$work/broken.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/broken.out/log")"
fi

[ "$failures" = 0 ] || { echo "gcloud-install.test.sh: $failures case(s) failed"; exit 1; }
echo "gcloud-install.test.sh: every case passed"
