#!/bin/bash
# Everything this project claims, checked in one run, on one tree.
#
# The runner stages this directory as tree.tar.gz, the Go module as envoy-src.tar.gz, and the
# package at a later commit as later-package.tar.gz, under the prefix it passes as IN; it reads the
# logs back from OUT. Both are whatever locations the runner uses, and this file names neither.
#
# The order is the order the claims depend on each other:
#
#   the toolchain          Go, Lean and the two generators, each built from a pinned revision
#   translation-check      the lock inputs, the generator identities, the files they write
#   the build              the translated package, then the proofs over it
#   translation-check      again, over what the build consumed
#   translation-controls   the same check against one fault at a time, after it passes unmodified
#   the two axiom gates    every claim is a theorem on propext, Classical.choice and Quot.sound
#
# axiom-equality-control.sh is not here. It builds cedar-spec twice, on two toolchains, and runs
# on its own.
#
# Exit 0 only when every required phase passed and every output it must leave is there. Exit 1
# when one did not; exit 4 or 5 when the run could not start; exit 7 when the evidence could not
# be published. summary.txt names each phase and its exit code, and the logs are published on
# every path out, a failure included.
set -uo pipefail

# No apostrophe in either message: one would open a quote that swallows the next line, and an
# earlier version of this file did exactly that - IN took the next line and the host name with it.
IN=${IN:?the bucket prefix that holds the inputs of this run}
OUT=${OUT:?the bucket prefix for the logs of this run}/$(hostname)
W=/scratch/work
L=$W/logs
P=$W/tree
mkdir -p "$W" "$L" "$P" "$W/bin"
cd "$W" || exit 9

GO_SHA=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
GO_VER=1.27.3
PERENNIAL_REV=24604b5c9a029cf90b704f82d77e6d650a203e43
ELAN_VER=v4.5.0
ELAN_SHA=797beeb1244d07a6887942f85b32b5c03339c5a69adbb24ffa6ca747eb6bd5e4

failures=0
record() { printf '%-28s %s\n' "$1" "$2" >>"$L/summary.txt"; }
failed() { failures=$((failures + 1)); record "$1" "$2"; }

# A phase passes or it is counted. Nothing below reads a phase result and carries on as if it
# passed, which is what an unconditional run does when only the last command decides the exit.
phase() {
  local name=$1 rc
  shift
  "$@" >"$L/$name.txt" 2>&1
  rc=$?
  if [ "$rc" = 0 ]; then record "$name" "rc=0"; else failed "$name" "rc=$rc  <- failed"; fi
  return $rc
}

# An output a phase must leave. A phase that exits 0 and writes nothing is a failure here.
wrote() {
  local what=$1 path=$2
  if [ -s "$path" ]; then record "$what" "present"; else failed "$what" "missing  <- $path"; fi
}

publish() {
  local rc=$?
  record failures "$failures"
  if ! gcloud storage cp -r "$L" "$OUT/" >/dev/null 2>&1; then
    echo "the evidence could not be published to $OUT"
    [ "$rc" = 0 ] && exit 7
  fi
  exit "$rc"
}
trap publish EXIT

gcloud storage cp "$IN/tree.tar.gz" "$W/tree.tar.gz" >"$L/inputs.txt" 2>&1 || { failed inputs "tree.tar.gz missing"; exit 5; }
tar -xzf "$W/tree.tar.gz" -C "$P" || { failed inputs "tree.tar.gz did not unpack"; exit 5; }
record tree-archive "$(sha256sum "$W/tree.tar.gz" | cut -d' ' -f1)"
# The tree by content, three ways. The git tree id is the number a reader compares with
# `git rev-parse COMMIT:PATH` without this run; the listing names every file and its digest.
find "$P" -type f -exec sha256sum {} + | sed "s#$P/##" | sort -k2 >"$L/tree-listing.txt"
record tree-files "$(wc -l <"$L/tree-listing.txt")"
record tree-listing "$(sha256sum "$L/tree-listing.txt" | cut -d' ' -f1)"
record git-tree "$(git -C "$P" init -q && git -C "$P" -c core.excludesFile=/dev/null add -A -f && git -C "$P" write-tree && rm -rf "$P/.git")"

curl -fsSL "https://go.dev/dl/go${GO_VER}.linux-amd64.tar.gz" -o "$W/go.tgz" >"$L/go.txt" 2>&1
[ "$(sha256sum "$W/go.tgz" | cut -d' ' -f1)" = "$GO_SHA" ] || { failed go-digest mismatch; exit 4; }
tar -C "$W" -xzf "$W/go.tgz" && rm -f "$W/go.tgz"

# One environment for every Go call here and in everything it starts, the generators included, so
# the module one tool resolves is the module another tool reads.
export ELAN_HOME=$W/elan
export PATH=$ELAN_HOME/bin:$W/go/bin:$W/bin:$PATH
export LEAN_NUM_THREADS=${JOBS:-8}
export GOTOOLCHAIN=local GOFLAGS= GOWORK=off GOOS=linux GOARCH=amd64 CGO_ENABLED=0
export GOMODCACHE=$W/gomodcache GOPATH=$W/gopath

# A pinned release and its digest, not the installer that master happens to carry today.
curl -fsSL "https://github.com/leanprover/elan/releases/download/${ELAN_VER}/elan-x86_64-unknown-linux-gnu.tar.gz" \
  -o "$W/elan.tgz" >"$L/elan.txt" 2>&1
[ "$(sha256sum "$W/elan.tgz" | cut -d' ' -f1)" = "$ELAN_SHA" ] || { failed elan-digest mismatch; exit 4; }
tar -C "$W/bin" -xzf "$W/elan.tgz" >>"$L/elan.txt" 2>&1
phase elan "$W/bin/elan-init" -y --default-toolchain none --no-modify-path

# Built inside the checkout, so each binary carries vcs.revision and vcs.modified, which
# translation-check.py reads instead of believing a flag.
build_translators() {
  git clone --filter=blob:none --no-checkout https://github.com/mit-pdos/perennial "$W/perennial-src" &&
  git -C "$W/perennial-src" checkout "$PERENNIAL_REV" &&
  ( cd "$W/perennial-src/goose" && go build -o "$W/bin/goose" ./cmd/goose && go build -o "$W/bin/proofgen" ./cmd/proofgen )
}
phase translators build_translators
go version -m "$W/bin/goose" >"$L/goose-stamp.txt" 2>&1

fetch_source() {
  gcloud storage cp "$IN/envoy-src.tar.gz" "$W/envoy-src.tar.gz" &&
  tar -C "$W" -xzf "$W/envoy-src.tar.gz" &&
  ( cd "$W/envoy/packages/envoy" && go mod download all )
}
phase source fetch_source
MOD=$W/envoy/packages/envoy
# Where cedar-go is, asked of the toolchain in the module under the environment above. Nothing
# here searches the cache by name, and translation-check.py asks the same question again.
record cedargo "$(cd "$MOD" && go list -m -f '{{.Dir}} {{.Version}}' github.com/cedar-policy/cedar-go 2>&1)"

phase lake-update bash -c 'cd "$1" && lake update' _ "$P"
phase patch bash "$P/apply-upstream-patch.sh" "$P/.lake/packages/Cedar/cedar-lean"

phase check-generate python3 "$P/translation-check.py" generate --module "$MOD" --work "$W/tc" --install "$P"
GENERATED=$P/.lake/packages/perennial/Perennial/Code/github_com/sjawhar/envoy/internal/cipher/cedarpolicy.lean
wrote installed-translation "$GENERATED"

phase build-code bash -c 'cd "$1" && lake build Perennial.Code.github_com.sjawhar.envoy.internal.cipher.cedarpolicy' _ "$P"
# AxiomCheckBridge.lean imports Statements.Compile, so the gate needs that olean too: a target
# list that stops at the proofs makes the gate fail for a missing module rather than for a claim.
phase build-proofs bash -c 'cd "$1" && lake build CipherProof.Proof.Bridge CipherProof.Proof.Subset CipherProof.Controls.Instances CipherProof.Statements.Compile' _ "$P"
wrote built-proof "$P/.lake/build/lib/lean/CipherProof/Proof/Bridge.olean"

phase check-consumed python3 "$P/translation-check.py" consumed --project "$P"

run_controls() {
  gcloud storage cp "$IN/later-package.tar.gz" "$W/later.tar.gz" &&
  mkdir -p "$W/later" && tar -xzf "$W/later.tar.gz" -C "$W/later" &&
  python3 "$P/translation-controls.py" --module "$MOD" --project "$P" --work "$W/controls" \
    --later "$W/later" --gomodcache "$GOMODCACHE"
}
phase controls run_controls
wrote controls-log "$L/controls.txt"

# Through axioms-gate.sh, not `lake env lean`: the wrapper builds what the checker imports and
# turns an answer that never came into exit 2 instead of a clean exit code.
phase gate-cedar bash "$P/axioms-gate.sh" AxiomCheck.lean
phase gate-go bash "$P/axioms-gate.sh" AxiomCheckBridge.lean

cat "$L/summary.txt"
[ "$failures" = 0 ] || exit 1
exit 0
