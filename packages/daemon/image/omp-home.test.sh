#!/usr/bin/env bash
# Tests omp-home.sh, omp_home's action (omp_home.bzl), with Oh My Pi stand-ins this test writes,
# each of which does what the pinned omp's two calls do: `plugin link` extracts a native module into
# ~/.omp/natives/<version>/, links the plugin into the profile's plugins/node_modules, writes the
# plugins' lock and a log; `config list` makes the profile's agent/agent.db. The action runs as
# Bazel runs it, each path it is given relative to its working directory.
#
# - The modern variant: the layer holds the profile and the native module under ./home/legion/,
#   each entry 1000:1000 at one fixed time and no entry for /home/legion itself; the link and the
#   lock name the plugin at /opt/omp-plugins; the logs are gone; the CPU output names the model,
#   whether its flags hold avx2, and the module.
# - Planted: a baseline variant, two native modules, a file that names the action's scratch
#   directory, and a plugins install without the CodeGraph plugin each fail the action, naming what
#   they found.
#
# Usage: omp-home.test.sh <bsdtar>, bsdtar as an rlocation path.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1
script=$PWD/packages/daemon/image/omp-home.sh
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/omp-home.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0
mkdir -p "$work/bin" "$work/plugins/node_modules/@bopstack/pi-codegraph" "$work/empty/node_modules"
ln -s "$bsdtar" "$work/bin/bsdtar"
printf '{"name": "@bopstack/pi-codegraph", "version": "1.2.3"}\n' \
  > "$work/plugins/node_modules/@bopstack/pi-codegraph/package.json"
"$bsdtar" -cf "$work/plugins.tar" -C "$work/plugins" node_modules
"$bsdtar" -cf "$work/empty.tar" -C "$work/empty" node_modules

pass() { echo "ok: $1"; }
fail() {
  echo "FAIL: $1"
  failures=$((failures + 1))
}

# omp <name> <variants> [<agent.db text>]: writes $work/<name>.omp, an Oh My Pi stand-in whose link
# extracts one native module of each variant and whose `config list` writes the text into
# agent.db.
omp() {
  cat > "$work/$1.omp" << EOF
#!/bin/sh
set -eu
profile=\$HOME/.omp/profiles/\$OMP_PROFILE
case "\$1 \$2" in
  "plugin link")
    mkdir -p "\$HOME/.omp/natives/1.0.0-0123456789ab" "\$profile/plugins/node_modules/@bopstack" "\$profile/logs"
    for variant in $2; do
      printf 'native\n' > "\$HOME/.omp/natives/1.0.0-0123456789ab/pi_natives.linux-x64-\$variant.node"
    done
    ln -s "\$3" "\$profile/plugins/node_modules/@bopstack/pi-codegraph"
    printf '{"plugins": {"@bopstack/pi-codegraph": {"path": "%s"}}}\n' "\$3" > "\$profile/plugins/omp-plugins.lock.json"
    chmod 0600 "\$profile/plugins/omp-plugins.lock.json"
    printf 'linked\n' > "\$profile/logs/omp.log"
    ;;
  "config list")
    mkdir -p "\$profile/agent"
    chmod 0700 "\$profile/agent"
    printf '%s\n' "${3:-agent}" > "\$profile/agent/agent.db"
    ;;
  *) exit 2 ;;
esac
EOF
  chmod 0755 "$work/$1.omp"
}

# home <name> <plugins tar>: runs the action with $work/<name>.omp, its outputs and log in
# $work/<name>.out, and sets status to its exit.
home() {
  mkdir -p "$work/$1.out" "$work/$1.tmp"
  (cd "$work" && env -i PATH=/usr/bin:/bin TMPDIR="$work/$1.tmp" bash "$script" bin/bsdtar "$1.omp" \
    "$2" "$1.out/layer.tar.gz" "$1.out/cpu") > "$work/$1.out/log" 2>&1
  status=$?
}

omp modern modern
home modern plugins.tar
listing=$("$bsdtar" -tvf "$work/modern.out/layer.tar.gz" 2> /dev/null)
names=$("$bsdtar" -tf "$work/modern.out/layer.tar.gz" 2> /dev/null)
mkdir -p "$work/modern.layer"
"$bsdtar" -xf "$work/modern.out/layer.tar.gz" -C "$work/modern.layer" 2> /dev/null
profile=$work/modern.layer/home/legion/.omp/profiles/legion
name="the modern variant passes"
if [ "$status" = 0 ]; then pass "$name"; else fail "$name: exit $status: $(cat "$work/modern.out/log")"; fi

name="the layer holds the native module, the link, the lock and agent.db under ./home/legion/"
if grep -qx './home/legion/.omp/natives/1.0.0-0123456789ab/pi_natives.linux-x64-modern.node' <<< "$names" &&
  grep -qx './home/legion/.omp/profiles/legion/plugins/node_modules/@bopstack/pi-codegraph' <<< "$names" &&
  grep -qx './home/legion/.omp/profiles/legion/plugins/omp-plugins.lock.json' <<< "$names" &&
  grep -qx './home/legion/.omp/profiles/legion/agent/agent.db' <<< "$names"; then
  pass "$name"
else
  fail "$name: $names"
fi

name="the layer holds no entry for /home/legion itself and none outside it"
if ! grep -qvx '\./home/legion/.*' <<< "$names"; then pass "$name"; else fail "$name: $names"; fi

name="every entry is 1000:1000 at 946684800 (2000-01-01)"
owners=$(
  python3 - "$work/modern.out/layer.tar.gz" << 'EOF'
import sys
import tarfile

with tarfile.open(sys.argv[1]) as t:
    for m in t:
        if (m.uid, m.gid, int(m.mtime)) != (1000, 1000, 946684800):
            print(m.name, m.uid, m.gid, m.mtime)
EOF
)
if [ -z "$owners" ] && [ -n "$names" ]; then pass "$name"; else fail "$name: $owners"; fi

name="the link and the lock name the plugin at /opt/omp-plugins, and the logs are gone"
if [ "$(readlink "$profile/plugins/node_modules/@bopstack/pi-codegraph")" = /opt/omp-plugins/node_modules/@bopstack/pi-codegraph ] &&
  grep -qF '"path": "/opt/omp-plugins/node_modules/@bopstack/pi-codegraph"' "$profile/plugins/omp-plugins.lock.json" &&
  [ ! -e "$profile/logs" ]; then
  pass "$name"
else
  fail "$name: $listing"
fi

name="agent's directory and the lock keep the modes Oh My Pi gave them"
if grep -q '^drwx------ .*\./home/legion/\.omp/profiles/legion/agent/$' <<< "$listing" &&
  grep -q '^-rw------- .*\./home/legion/\.omp/profiles/legion/plugins/omp-plugins\.lock\.json$' <<< "$listing"; then
  pass "$name"
else
  fail "$name: $listing"
fi

name="the CPU output names the model, whether its flags hold avx2, and the module"
model=$(sed -n '/^model name[[:space:]]*:/{s/^model name[[:space:]]*: *//p;q}' /proc/cpuinfo)
if [ "$(sed -n 1p "$work/modern.out/cpu")" = "model name: ${model:-none}" ] &&
  grep -qxE 'avx2: (yes|no)' "$work/modern.out/cpu" &&
  grep -qx 'natives: .omp/natives/1.0.0-0123456789ab/pi_natives.linux-x64-modern.node' "$work/modern.out/cpu"; then
  pass "$name"
else
  fail "$name: $(cat "$work/modern.out/cpu" 2>&1)"
fi

omp baseline baseline
home baseline plugins.tar
name="a baseline native module fails the action, naming it and the processor"
if [ "$status" != 0 ] && grep -q 'pi_natives.linux-x64-baseline.node on a processor of model name' "$work/baseline.out/log" &&
  grep -q 'avx2 \(yes\|no\)' "$work/baseline.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/baseline.out/log")"
fi

omp two "baseline modern"
home two plugins.tar
name="two native modules fail the action, naming both"
if [ "$status" != 0 ] && grep -q 'linux-x64-baseline.node .*linux-x64-modern.node on a processor' "$work/two.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/two.out/log")"
fi

omp scratch modern "\$HOME"
home scratch plugins.tar
name="a file that names the action's scratch directory fails the action, naming it"
if [ "$status" != 0 ] && grep -q "still name the action's scratch directory .*agent/agent.db" "$work/scratch.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/scratch.out/log")"
fi

omp noplugin modern
home noplugin empty.tar
name="a plugins install without the CodeGraph plugin fails the action, naming it"
if [ "$status" != 0 ] && grep -q 'empty.tar holds no node_modules/@bopstack/pi-codegraph/package.json' "$work/noplugin.out/log"; then
  pass "$name"
else
  fail "$name: exit $status: $(cat "$work/noplugin.out/log")"
fi

[ "$failures" = 0 ] || {
  echo "omp-home.test.sh: $failures case(s) failed"
  exit 1
}
echo "omp-home.test.sh: every case passed"
