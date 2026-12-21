#!/bin/bash
# Build the Goose spike Lake project in a build pod.
# MODE=cold  restores nothing, builds the Perennial closure and the proof files, checkpoints the tree.
# MODE=serve restores the checkpoint, then builds each request $IN/req/<n>.tar.gz in order and
#            writes $OUT/res/<n>.log and <n>.rc, until $IN/stop exists or the deadline.
set -euo pipefail
: "${IN:?Set IN to the Cloud Storage input prefix}"
: "${OUT:?Set OUT to the Cloud Storage output prefix}"
W=/scratch/work
mkdir -p "$W"
cd /scratch
phase() { echo "phase $1 $(date -u +%FT%TZ)"; }
export ELAN_HOME=$W/elan
export PATH=$ELAN_HOME/bin:$PATH
export LEAN_NUM_THREADS=${LEAN_THREADS:-${JOBS:-8}}
echo "MODE=$MODE JOBS=${JOBS:-} LEAN_NUM_THREADS=$LEAN_NUM_THREADS nproc=$(nproc) user=$(id -u)"

phase tools
missing=""
for t in git curl zstd; do command -v "$t" >/dev/null || missing="$missing $t"; done
if [ -n "$missing" ]; then
  apt-get update -qq >/dev/null && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq $missing >/dev/null
fi

restore() {
  phase restore
  if msg=$(gcloud storage cp "$OUT/ckpt.tar.zst" /scratch/ckpt.tar.zst 2>&1); then
    zstd -dc /scratch/ckpt.tar.zst | tar -x -C "$W"
    rm -f /scratch/ckpt.tar.zst
  elif grep -q 'matched no objects\|No URLs matched' <<<"$msg"; then echo "no checkpoint yet"
  else echo "$msg"; echo "cannot read checkpoint; refusing"; exit 3; fi
}

checkpoint() {
  phase checkpoint
  local trc=0
  tar --warning=no-file-changed -C "$W" -cf - . | zstd -T0 -3 -q -o /scratch/ckpt.tar.zst || trc=$?
  ls -la /scratch/ckpt.tar.zst
  gcloud storage cp /scratch/ckpt.tar.zst "$OUT/ckpt.tar.zst"
  rm -f /scratch/ckpt.tar.zst
}

usage() { echo "disk: $(df -h /scratch | tail -1)"; du -sh "$W" 2>/dev/null || true; }

if [ "$MODE" = serve ]; then restore; fi

phase elan
if [ ! -x "$ELAN_HOME/bin/elan" ]; then
  curl -sSfL https://raw.githubusercontent.com/leanprover/elan/master/elan-init.sh -o /scratch/elan-init.sh
  sh /scratch/elan-init.sh -y --default-toolchain none --no-modify-path
fi

phase sources
gcloud storage cp "$IN/src.tar.gz" /scratch/src.tar.gz
tar -xzf /scratch/src.tar.gz -C "$W"
cd "$W/spike"
elan toolchain install "$(cat lean-toolchain)" >/dev/null 2>&1 || true
lake --version
lean --version

if [ "$MODE" = cold ]; then
  phase deps
  rc=0
  lake build Perennial.Proof.slices.Base Cores.Daemon.Table \
    Legion.GeneratedProof.github_com.sjawhar.legion.daemon.internal.core.daemon >"$W/cold-deps.log" 2>&1 || rc=$?
  tail -40 "$W/cold-deps.log"
  echo "deps rc=$rc"
  gcloud storage cp "$W/cold-deps.log" "$OUT/cold-deps.log"
  usage
  if [ "$rc" = 0 ]; then
    phase proofs
    prc=0
    lake build $(cat targets.txt) >"$W/cold-proofs.log" 2>&1 || prc=$?
    cat "$W/cold-proofs.log" | tail -200
    echo "proofs rc=$prc"
    gcloud storage cp "$W/cold-proofs.log" "$OUT/cold-proofs.log"
  fi
  checkpoint
  usage
  phase done
  exit "$rc"
fi

# serve
deadline=$(( $(date +%s) + ${SERVE_SECONDS:-14000} ))
n=1
while [ "$(date +%s)" -lt "$deadline" ]; do
  if gcloud storage ls "$IN/stop" >/dev/null 2>&1; then echo "stop found"; break; fi
  if gcloud storage ls "$OUT/res/$n.rc" >/dev/null 2>&1; then n=$((n + 1)); continue; fi
  if gcloud storage cp "$IN/req/$n.tar.gz" /scratch/req.tar.gz >/dev/null 2>&1; then
    phase "req-$n"
    tar -xzf /scratch/req.tar.gz -C "$W/spike"
    rc=0
    start=$(date +%s)
    timeout 3000 lake build $(cat targets.txt) >"$W/res-$n.log" 2>&1 || rc=$?
    echo "wall_seconds=$(( $(date +%s) - start )) rc=$rc" >>"$W/res-$n.log"
    gcloud storage cp "$W/res-$n.log" "$OUT/res/$n.log" >/dev/null
    echo "$rc" >"$W/res-$n.rc"
    gcloud storage cp "$W/res-$n.rc" "$OUT/res/$n.rc" >/dev/null
    echo "req $n rc=$rc"
    n=$((n + 1))
  else
    sleep 10
  fi
done
phase done
