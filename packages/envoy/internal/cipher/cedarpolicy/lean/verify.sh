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
PERENNIAL_GO_SHA=9849f4e04ee35303714e34fbc3ac8ab44ea3e448a95aa182f91e3b9b79c710ec
PERENNIAL_GO_VER=1.26.11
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

# A step that must not pass. A control that comes back as the run wanted is evidence; a control
# that passes where it must fail says the instrument cannot see the fault it is there to catch.
must_fail() {
  local name=$1 want=$2 rc
  shift 2
  "$@" >"$L/$name.txt" 2>&1
  rc=$?
  if [ "$rc" = "$want" ]; then record "$name" "rc=$rc, as it must"; else failed "$name" "rc=$rc, wanted $want  <- the instrument did not fire"; fi
}

# The tree by content: a listing of every file with its digest, and the git tree id a reader
# compares with `git rev-parse COMMIT:PATH` without this run. Every step is checked, because each
# one fails quietly: find writes nothing for an empty directory, a pipeline reports the last
# command, and an unchecked `write-tree` puts a blank in a line that reads like a measurement.
# The index and the object store are this run's own, outside the tree, so no repository config
# travels with the inputs and nothing here deletes a .git it did not make.
tree_identity() {
  local from=$1 listing=$2 idfile=$3 store=$W/tree-index.git id
  rm -rf "$store" "$idfile" || return 1
  [ -d "$from" ] || return 1
  find "$from" -type f -exec sha256sum {} + | sed "s#$from/##" | sort -k2 >"$listing" || return 1
  [ -s "$listing" ] || { echo "nothing was enumerated under $from"; return 1; }
  env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null git init -q --bare "$store" || return 1
  ( cd "$from" && env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_INDEX_FILE="$store/index" \
      git --git-dir="$store" --work-tree="$from" -c core.excludesFile=/dev/null add -A -f -- . ) || return 1
  id=$(env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null GIT_INDEX_FILE="$store/index" \
      git --git-dir="$store" --work-tree="$from" write-tree) || return 1
  [[ $id =~ ^[0-9a-f]{40}$ ]] || { echo "write-tree gave [$id], which is not a tree id"; return 1; }
  printf '%s\n' "$id" >"$idfile" || return 1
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
phase tree-identity tree_identity "$P" "$L/tree-listing.txt" "$W/tree-id.txt"
wrote tree-listing "$L/tree-listing.txt"
wrote tree-id "$W/tree-id.txt"
record tree-files "$(wc -l <"$L/tree-listing.txt" 2>/dev/null || echo unknown)"
record git-tree "$(cat "$W/tree-id.txt" 2>/dev/null || echo unknown)"
# The same instrument over a directory with nothing in it, which must fail rather than report a
# clean empty tree: that is the reading the checked steps above exist to prevent.
mkdir -p "$W/empty-tree"
must_fail tree-identity-control 1 tree_identity "$W/empty-tree" "$W/control-listing.txt" "$W/control-id.txt"

curl -fsSL "https://go.dev/dl/go${GO_VER}.linux-amd64.tar.gz" -o "$W/go.tgz" >"$L/go.txt" 2>&1
[ "$(sha256sum "$W/go.tgz" | cut -d' ' -f1)" = "$GO_SHA" ] || { failed go-digest mismatch; exit 4; }
tar -C "$W" -xzf "$W/go.tgz" && rm -f "$W/go.tgz"
# Perennial generates its library modules with this older Go. The checker generates with it what the lock
# says is Perennial's own, before it generates the same packages with the Go above.
curl -fsSL "https://go.dev/dl/go${PERENNIAL_GO_VER}.linux-amd64.tar.gz" -o "$W/go.tgz" >>"$L/go.txt" 2>&1
[ "$(sha256sum "$W/go.tgz" | cut -d' ' -f1)" = "$PERENNIAL_GO_SHA" ] || { failed perennial-go-digest mismatch; exit 4; }
mkdir -p "$W/perennial-go" "$W/bin-perennial" && tar -C "$W/perennial-go" -xzf "$W/go.tgz" && rm -f "$W/go.tgz"
PERENNIAL_TOOLS=$W/perennial-go/go/bin:$W/bin-perennial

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
  ( cd "$W/perennial-src/goose" && go build -o "$W/bin/goose" ./cmd/goose && go build -o "$W/bin/proofgen" ./cmd/proofgen &&
    PATH="$PERENNIAL_TOOLS:$PATH" go build -o "$W/bin-perennial/goose" ./cmd/goose &&
    PATH="$PERENNIAL_TOOLS:$PATH" go build -o "$W/bin-perennial/proofgen" ./cmd/proofgen )
}
phase translators build_translators
go version -m "$W/bin/goose" >"$L/goose-stamp.txt" 2>&1

# cedar-go needs modules that ours does not. They are downloaded from a copy of its go.mod: in its own
# directory, as root, that rewrites go.sum, and the directory is then not the one its checksum names.
fetch_source() {
  gcloud storage cp "$IN/envoy-src.tar.gz" "$W/envoy-src.tar.gz" &&
  tar -C "$W" -xzf "$W/envoy-src.tar.gz" &&
  ( cd "$W/envoy/packages/envoy" && go mod download all ) &&
  mkdir -p "$W/cedargo-deps" &&
  cp "$(cd "$W/envoy/packages/envoy" && go list -m -f '{{.Dir}}' github.com/cedar-policy/cedar-go)"/go.{mod,sum} "$W/cedargo-deps/" &&
  chmod u+w "$W"/cedargo-deps/* &&
  ( cd "$W/cedargo-deps" && go mod download all )
}
phase source fetch_source
MOD=$W/envoy/packages/envoy
# Where cedar-go is, asked of the toolchain in the module under the environment above. Nothing
# here searches the cache by name, and translation-check.py asks the same question again.
record cedargo "$(cd "$MOD" && go list -m -f '{{.Dir}} {{.Version}}' github.com/cedar-policy/cedar-go 2>&1)"

phase lake-update bash -c 'cd "$1" && lake update' _ "$P"
phase patch bash "$P/apply-upstream-patch.sh" "$P/.lake/packages/Cedar/cedar-lean"

phase perennial-patch env PATH="$PERENNIAL_TOOLS:$PATH" python3 "$P/translation-check.py" patch \
  --perennial "$W/perennial-src" --work "$W/tp" --install "$P" --new-tools "$PATH"
phase check-generate python3 "$P/translation-check.py" generate --module "$MOD" --perennial "$W/perennial-src" \
  --work "$W/tc" --install "$P"
GENERATED=$P/.lake/packages/perennial/Perennial/Code/github_com/sjawhar/envoy/internal/cipher/cedarpolicy.lean
wrote installed-translation "$GENERATED"

phase build-code bash -c 'cd "$1" && lake build Perennial.Code.github_com.sjawhar.envoy.«internal».cipher.cedarpolicy \
  Perennial.Proof.time.Link Perennial.Proof.fmt.LinkGo127' _ "$P"
# The gates build what they import. These are built first so that the check of what the build read
# comes after everything it could have read. The files named InCompile, InAddBounds and InNames fail
# unless the code that the proofs are about stands in the translated function, and Assumed fails if one
# of its theorems asks for more than is written there and Lean cannot fill it.
phase build-proofs bash -c 'cd "$1" && lake build CipherProof.Proof.Subset CipherProof.Controls.Instances \
  CipherProof.Statements.Compile CipherProof.Proof.RowViews CipherProof.Proof.Contents CipherProof.Proof.Small \
  CipherProof.Proof.Scoped CipherProof.Proof.Init CipherProof.Proof.Keys CipherProof.Proof.ErrorfRows \
  CipherProof.Proof.Initialised CipherProof.Proof.RowSteps CipherProof.Proof.CompileRefuses CipherProof.Proof.ErrorfPolicy \
  CipherProof.Proof.PolicyRow CipherProof.Proof.PolicyDuplicate CipherProof.Proof.PolicyRowEnds CipherProof.Proof.PolicyLoop \
  CipherProof.Proof.SortGroups CipherProof.Proof.NodeTests CipherProof.Proof.CompileRetains CipherProof.Proof.PolicyMemory CipherProof.Controls.PremisesTogether \
  CipherProof.Proof.Covers CipherProof.Proof.AddBoundsLoops CipherProof.Proof.AddBounds \
  CipherProof.Controls.ProfileRow CipherProof.Controls.SliceRange CipherProof.Controls.ViewBodyInCompile \
  CipherProof.Controls.CredentialBodyInCompile CipherProof.Controls.ProfileBodyInCompile \
  CipherProof.Controls.PolicyBodyInCompile CipherProof.Controls.AddBoundsBodyInAddBounds \
  CipherProof.Proof.Fixed CipherProof.Controls.FixedInNames CipherProof.Proof.Visit CipherProof.Controls.VisitInNames CipherProof.Proof.Names \
  CipherProof.Proof.NewNode CipherProof.Proof.DischargeNode CipherProof.Proof.Discharge \
  CipherProof.Controls.Assumed CipherProof.Controls.Decide' _ "$P"
wrote built-proof "$P/.lake/build/lib/lean/CipherProof/Proof/RowViews.olean"

phase check-consumed python3 "$P/translation-check.py" consumed --project "$P" --module "$MOD"

run_controls() {
  gcloud storage cp "$IN/later-package.tar.gz" "$W/later.tar.gz" &&
  mkdir -p "$W/later" && tar -xzf "$W/later.tar.gz" -C "$W/later" &&
  python3 "$P/translation-controls.py" --module "$MOD" --project "$P" --work "$W/controls" \
    --later "$W/later" --gomodcache "$GOMODCACHE" --perennial "$W/perennial-src" --perennial-tools "$PERENNIAL_TOOLS"
}
phase controls run_controls
wrote controls-log "$L/controls.txt"

# Through axioms-gate.sh, not `lake env lean`: the wrapper builds what the checker imports and
# turns an answer that never came into exit 2 instead of a clean exit code. Each gate reads its
# own committed list; the second argument is the control entry point and is never used below for
# the authoritative run.
#
# The controls come first, because a gate that has never failed may be sound or may be unable to
# fail, and reading it cannot tell which. There are two
# ways its input can be wrong: a list that is not there, and a list naming something the
# environment does not hold. Both must answer unknown, whatever either environment happens to
# carry, which is why neither control uses the other half's list.
printf 'CipherProof.ThisNameIsNotInAnyEnvironment\n' >"$W/control-claims.txt"
must_fail gate-cedar-control-no-list 2 bash "$P/axioms-gate.sh" AxiomCheck.lean "$W/there-is-no-list.txt"
must_fail gate-go-control-no-list 2 bash "$P/axioms-gate.sh" AxiomCheckBridge.lean "$W/there-is-no-list.txt"
must_fail gate-cedar-control-absent-name 2 bash "$P/axioms-gate.sh" AxiomCheck.lean "$W/control-claims.txt"
must_fail gate-go-control-absent-name 2 bash "$P/axioms-gate.sh" AxiomCheckBridge.lean "$W/control-claims.txt"
# And a gate that answers unknown to everything would pass all four. So it is also given two claims to
# refuse: one on an axiom that is not admitted, and one on a hole, as proofgen leaves in the instances.
sed 's/^open Lean$/axiom CipherControl.planted : True\
theorem CipherControl.restsOnAnAxiom : True := CipherControl.planted\
theorem CipherControl.restsOnAHole : True := sorry\
\
open Lean/' "$P/AxiomCheckBridge.lean" >"$P/AxiomCheckPlanted.lean"
printf 'CipherControl.restsOnAnAxiom\n' >"$W/axiom-claims.txt"
printf 'CipherControl.restsOnAHole\n' >"$W/hole-claims.txt"
must_fail gate-go-control-axiom 1 bash "$P/axioms-gate.sh" AxiomCheckPlanted.lean "$W/axiom-claims.txt"
must_fail gate-go-control-hole 1 bash "$P/axioms-gate.sh" AxiomCheckPlanted.lean "$W/hole-claims.txt"
phase gate-cedar bash "$P/axioms-gate.sh" AxiomCheck.lean
phase gate-go bash "$P/axioms-gate.sh" AxiomCheckBridge.lean

cat "$L/summary.txt"
[ "$failures" = 0 ] || exit 1
exit 0
