#!/usr/bin/env bash
set -euo pipefail
mode=$1
runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
runfiles=$(cd "$runfiles" && pwd)
archive=$runfiles/$2
sdk=$runfiles/$3
jq=$runfiles/$4
export PATH="${jq%/*}:$PATH"
cd "$runfiles/_main"
source packages/daemon/internal/core/goose/archive-inputs.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/goose.XXXXXX")
trap 'rm -rf "$work"' EXIT
export GOENV=off GOWORK=off GOTOOLCHAIN=local
export GOCACHE="$work/go-cache" GOMODCACHE="$work/go-modules" GOPATH="$work/gopath"
# Select the runfiles SDK even when CI's host-go setup exported another GOROOT.
unset GOROOT
pinned_go=$(jq -er '.inputs.go' "$goose_lock")
[[ $("$sdk" env GOVERSION) == "go$pinned_go" ]] || {
  echo "archive.lock pins Go $pinned_go; republish the tools for the SDK go.work selects" >&2
  exit 1
}

if [[ $mode == update ]]; then
  tar --zstd -xf "$archive" -C "$work" ./tools
  bash "$goose_project/update.sh" "$work/tools/goose" "$work/tools/proofgen" "$sdk"
  exit
fi
[[ $mode == test ]] || exit 2

start=$SECONDS
actual_inputs=$(goose_input_digest)
tar --zstd -xf "$archive" -C "$work"
if [[ $actual_inputs != "$(< "$work/inputs.sha256")" ]]; then
  echo 'Goose archive inputs changed. Dispatch image-publish.yaml with goose-archive=true and pin the rebuilt archives in archive.lock.' >&2
  exit 1
fi
printf 'Goose archive restored in %s s\n' "$((SECONDS - start))"

# Go ignores symlinked source files in some package loads. Copy the declared package
# inputs, not the checkout; a source the Bazel graph misses must not reach translation.
module=$work/daemon
mkdir -p "$module/internal/core"/{daemon,workflow}
cp -L packages/daemon/{go.mod,go.sum} "$module/"
for dir in internal/core internal/core/daemon internal/core/workflow; do
  cp -L "packages/daemon/$dir/"*.go "$module/$dir/"
done
start_phase=$SECONDS
bash "$goose_project/update.sh" "$work/tools/goose" "$work/tools/proofgen" "$sdk" --generate "$module" "$work/generated"
for dir in Code GeneratedProof; do
  if ! diff -r -- "$goose_project/Legion/$dir" "$work/generated/Legion/$dir"; then
    echo 'Goose translation changed. Run bazel run //packages/daemon/internal/core/goose:update.' >&2
    exit 1
  fi
done
printf 'Goose translation matches after %s s\n' "$((SECONDS - start_phase))"

project=$work/project
if [[ -e "$project/.lake/build/lib/lean/Legion" || -e "$project/.lake/build/bin/goosecheck" ]]; then
  echo 'Goose archive must not contain compiled Legion proofs or the proof checker' >&2
  exit 1
fi
cp -RL "$goose_project/Legion" "$project/"
cp -L "$goose_project"/{GooseCheck.lean,functions.tsv,lake-manifest.json,lakefile.toml,lean-toolchain} "$project/"
cp -RL packages/daemon/internal/core/lean/Cores "$work/lean/"
# No git dependency or cache fetch may supply a proof input. Bazel also denies network
# access from this test, so a missing package cannot silently change the proof closure.
export PATH="$work/lean/bin:$PATH" LEAN_NUM_THREADS=4
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=protocol.allow GIT_CONFIG_VALUE_0=never
cd "$project"
lake --offline --no-cache build Legion
lake --offline --no-cache exe goosecheck functions.tsv
printf 'Goose proof gate passed in %s s\n' "$((SECONDS - start))"
