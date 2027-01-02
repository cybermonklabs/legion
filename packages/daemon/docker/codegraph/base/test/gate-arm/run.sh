#!/bin/bash
# Runs the c-r8 gate arm (INFRA-6812 S-F) in any Legion worker pod and attaches its whole output to a Dispatch issue.
#
# usage: bash run.sh LEGION_COMMIT LAYER_COMMIT DISPATCH_ISSUE
#
# As a non-root user, in a mktemp -d directory, it fetches from raw.githubusercontent.com:
#   - the cgcow layer sources (build.sh, cgcow.c, preload.cjs, vendor headers) at LAYER_COMMIT;
#   - codegraph-base (base/ without its tests), the CodeGraph pin (package.json) and gate-arm/gate.mjs at LEGION_COMMIT.
# It builds the production layer and the DROP_BLOCK fault build, stages a private copy of the pod's /opt/codegraph
# with that layer and codegraph-base in libexec (where the image's launcher and codegraph-base find them), and runs
# gate.mjs with a clean environment: the gate clones only the public repository sjawhar/pi-codegraph and sends no
# credential. It prints pod facts, the gate's lines and GATE_EXIT, then runs
# `dispatch artifact --issue DISPATCH_ISSUE` with the whole output. It removes its work directories when done.
set -u

die() {
  echo "run.sh: $*" >&2
  exit 2
}

[ $# -eq 3 ] || die "usage: bash run.sh LEGION_COMMIT LAYER_COMMIT DISPATCH_ISSUE"
legion=$1
layer=$2
issue=$3
[[ $legion =~ ^[0-9a-f]{40}$ ]] || die "LEGION_COMMIT must be a full commit id"
[[ $layer =~ ^[0-9a-f]{40}$ ]] || die "LAYER_COMMIT must be a full commit id"
[[ $issue =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || die "DISPATCH_ISSUE must be a Dispatch key such as INFRA-6812"
[ "$(id -u)" -ne 0 ] || die "run as a non-root user"
command -v dispatch > /dev/null || die "dispatch CLI not found"

stamp=$(date -u +%Y%m%dT%H%M%SZ)
name="c-r8-gate-arm-$(hostname)-$stamp.txt"
log="$PWD/$name"
work=$(mktemp -d)
otherfs=""
cleanup() {
  rm -rf -- "$work"
  if [ -n "$otherfs" ]; then rm -rf -- "$otherfs"; fi
}
trap cleanup EXIT

RAW=https://raw.githubusercontent.com/cybermonklabs/legion
P=packages/daemon/docker/codegraph
LAYER_FILES="cgcow/build.sh cgcow/cgcow.c cgcow/preload.cjs cgcow/vendor/sqlite3.h cgcow/vendor/sqlite3ext.h"
BASE_FILES="base/codegraph-base base/codegraph-base.mjs base/config.json base/intercept base/trigger.mjs
base/lib/build.mjs base/lib/check.mjs base/lib/config.mjs base/lib/count.mjs base/lib/cow.mjs base/lib/crc32c.mjs
base/lib/deadline.mjs base/lib/digest.mjs base/lib/engine.mjs base/lib/errors.mjs base/lib/file-backend.mjs base/lib/gc.mjs base/lib/gcs.mjs
base/lib/holds.mjs base/lib/identity.mjs base/lib/intercept.mjs base/lib/model.mjs base/lib/origin.mjs
base/lib/podstore.mjs base/lib/pointer.mjs base/lib/prepare.mjs base/lib/reader.mjs base/lib/reason.mjs
base/lib/store.mjs base/lib/testhooks.mjs
base/test/gate-arm/gate.mjs package.json"

fetch() {
  local commit=$1 file=$2
  mkdir -p "$work/src/$(dirname "$file")"
  curl -fsS --retry 3 --max-time 60 -o "$work/src/$file" "$RAW/$commit/$P/$file" ||
    {
      echo "FETCH_FAILED $file at $commit"
      return 1
    }
}

# The first free directory on a filesystem other than the work directory's, for base_ref path.
pick_otherfs() {
  local dev cand
  dev=$(stat -c %d "$work")
  for cand in /dev/shm /tmp /var/tmp "$HOME"; do
    [ -d "$cand" ] && [ -w "$cand" ] || continue
    [ "$(stat -c %d "$cand")" != "$dev" ] || continue
    otherfs=$(mktemp -d -p "$cand" gate-otherfs.XXXXXX) || continue
    return 0
  done
  return 1
}

body() {
  echo "RUN start $(date -u +%FT%TZ); legion $legion; layer $layer; issue $issue"
  echo "POD hostname $(hostname); uid $(id -u); uname $(uname -srvm)"
  local v
  for v in NODE_NAME K8S_NODE_NAME KUBERNETES_NODE_NAME AGENT_SESSION_POD_NAME POD_NAME; do
    if [ -n "${!v:-}" ]; then echo "POD $v ${!v}"; fi
  done
  # gVisor's kernel log starts with its own banner ("[    0.000000] Starting gVisor..."). Print only a label: a kernel
  # log line can name another workload's paths (PRCReview at 23523518).
  echo "POD runtime: $(dmesg 2> /dev/null | awk '/^\[ *[0-9.]+\] Starting gVisor/ { f = 1; exit } END { print (f ? "gvisor" : "no gVisor banner") }')"
  echo "POD cgroup memory.max $(cat /sys/fs/cgroup/memory.max 2> /dev/null || echo unknown); cpu.max $(cat /sys/fs/cgroup/cpu.max 2> /dev/null || echo unknown)"
  echo "POD gcc: $(gcc --version 2> /dev/null | head -1 || echo none)"
  echo "POD git: $(git --version 2> /dev/null || echo none)"
  echo "POD sqlite3 CLI: $(sqlite3 --version 2> /dev/null | cut -d' ' -f1 || echo none)"

  local f
  for f in $LAYER_FILES; do fetch "$layer" "$f" || return 1; done
  for f in $BASE_FILES; do fetch "$legion" "$f" || return 1; done
  echo "FETCHED sources (sha256):"
  (cd "$work/src" && sha256sum $LAYER_FILES $BASE_FILES)

  sh "$work/src/cgcow/build.sh" "$work/prod" || {
    echo "BUILD_FAILED production layer"
    return 1
  }
  sh "$work/src/cgcow/build.sh" "$work/fault" -DCGCOW_FAULT_DROP_BLOCK || {
    echo "BUILD_FAILED DROP_BLOCK fault build"
    return 1
  }
  echo "BUILT layers (sha256):"
  (cd "$work" && sha256sum prod/cgcow.so prod/preload.cjs fault/cgcow.so fault/preload.cjs)

  # A private copy of the pod's CodeGraph bundle. A worker image built with codegraph-base has CodeGraph's own
  # launcher in libexec and the pod's launcher in bin; an older one has CodeGraph's launcher in bin.
  [ -d /opt/codegraph ] || {
    echo "UNKNOWN: this pod has no /opt/codegraph"
    return 1
  }
  local stage="$work/opt-codegraph"
  mkdir -p "$stage"
  cp -RP --preserve=mode,timestamps /opt/codegraph/. "$stage/" || return 1
  chmod -R u+w "$stage"
  if [ -x "$stage/libexec/codegraph" ]; then
    echo "STAGE layout: image launcher in bin, CodeGraph's launcher in libexec"
  elif [ -x "$stage/bin/codegraph" ]; then
    echo "STAGE layout: CodeGraph's launcher in bin; moved to libexec as the image does"
    mkdir -p "$stage/libexec"
    mv "$stage/bin/codegraph" "$stage/libexec/codegraph"
  else
    echo "UNKNOWN: /opt/codegraph holds no CodeGraph launcher"
    return 1
  fi
  rm -rf "$stage/libexec/cgcow" "$stage/libexec/codegraph-base"
  install -d -m 0755 "$stage/libexec/cgcow" "$stage/libexec/codegraph-base/lib"
  install -m 0444 "$work/prod/cgcow.so" "$work/prod/preload.cjs" "$stage/libexec/cgcow/"
  install -m 0555 "$work/src/base/codegraph-base" "$work/src/base/intercept" "$stage/libexec/codegraph-base/"
  install -m 0444 "$work/src/base/codegraph-base.mjs" "$work/src/base/trigger.mjs" "$work/src/base/config.json" \
    "$stage/libexec/codegraph-base/"
  install -m 0444 "$work/src/base/lib/"*.mjs "$stage/libexec/codegraph-base/lib/"
  chmod 0755 "$work/fault"

  local node="$stage/node" pin got
  pin=$(sed -n 's|^ *"@colbymchenry/codegraph": "\([^"]*\)".*|\1|p' "$work/src/package.json")
  got=$("$stage/libexec/codegraph" --version 2> /dev/null)
  echo "STAGE CodeGraph $got (pin $pin); node $("$node" --version) at $(readlink -f "$node"); node sqlite $("$node" -p process.versions.sqlite)"
  [ -n "$pin" ] && [ "$got" = "$pin" ] || {
    echo "UNKNOWN: the pod's CodeGraph $got is not the pinned $pin"
    return 1
  }

  pick_otherfs || {
    echo "UNKNOWN: no writable directory on a filesystem other than $work"
    return 1
  }
  mkdir -p "$work/gate" "$work/home" "$work/tmp"
  echo "FS work $work: $(stat -f -c '%T, %a of %b blocks of %S bytes free' "$work"); device $(stat -c %d "$work")"
  echo "FS otherfs $otherfs: $(stat -f -c '%T, %a of %b blocks of %S bytes free' "$otherfs"); device $(stat -c %d "$otherfs")"
  echo "FS /opt/codegraph: $(stat -f -c '%T' /opt/codegraph)"

  # prepare keeps 4 GiB free on the store and worktree volumes; a smaller volume gets a smaller reserve.
  local free_work free_other min reserve=""
  free_work=$(($(stat -f -c '%a' "$work") * $(stat -f -c '%S' "$work")))
  free_other=$(($(stat -f -c '%a' "$otherfs") * $(stat -f -c '%S' "$otherfs")))
  min=$((free_work < free_other ? free_work : free_other))
  if [ "$min" -lt $((5 << 30)) ]; then
    reserve=$((min / 4 < 268435456 ? min / 4 : 268435456))
    echo "RESERVE GATE_RESERVE_BYTES=$reserve (least free space $min bytes)"
  else
    echo "RESERVE default (least free space $min bytes)"
  fi

  echo "GATE_SCRIPT sha256 $(sha256sum "$work/src/base/test/gate-arm/gate.mjs" | cut -d' ' -f1)"
  env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" LANG=C.UTF-8 GIT_TERMINAL_PROMPT=0 \
    GATE_TOOL="$stage/libexec/codegraph-base" GATE_ENGINE="$stage" GATE_CLI="$stage/libexec/codegraph" \
    GATE_LAYER="$stage/libexec/cgcow" GATE_FAULT="$work/fault" GATE_SCRATCH="$work/gate" GATE_OTHERFS="$otherfs" \
    ${reserve:+GATE_RESERVE_BYTES=$reserve} \
    "$node" --disable-warning=ExperimentalWarning "$work/src/base/test/gate-arm/gate.mjs"
}

body > "$log" 2>&1
rc=$?
echo "GATE_EXIT $rc" >> "$log"
echo "RUN end $(date -u +%FT%TZ)" >> "$log"
cat "$log"
dispatch artifact --issue "$issue" --name "$name" --path "$log"
echo "ARTIFACT_EXIT $? $name"
exit "$rc"
