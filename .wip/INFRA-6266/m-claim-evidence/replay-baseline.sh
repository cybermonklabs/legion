#!/usr/bin/env bash
# Evidence only. The caller owns publication; this script makes no commit or push.
root=${1:?usage: bash replay-baseline.sh WORKSPACE [OUTPUT_DIRECTORY]}
: "${TMPDIR:?set TMPDIR to the issue scratch volume}"
evidence=$(dirname "$(realpath "$0")")
out=${2:-"$evidence/v4"}
mkdir -p "$out" || exit 1
d=$(mktemp -d "$TMPDIR/claim-at-5dd96109.XXXXXX") || exit 1
cd "$root" || exit 1
(set -o pipefail; git archive 5dd96109c02aa298ac93eeeeada36be58cadc953 | tar -x -C "$d") || exit 1
cp -a --parents tools/go.mod tools/go.sum tools/go.work tools/models tests/models packages/envoy/modelreplay .github/ci-tools.yaml packages/daemon/internal/supervise/claimmodel "$d/" || exit 1
cp "$evidence/claim_model_replay_test.go" "$d/packages/daemon/internal/supervise/claim_model_replay_test.go" || exit 1
cp "$evidence/replay.qnt" "$d/packages/daemon/internal/supervise/claimmodel/replay.qnt" || exit 1
printf 'baseline tree: %s\n' "$d"
export MODELS_TOOLS_DIR="${MODELS_TOOLS_DIR:-$TMPDIR/legion-models-tools}"
export PATH="$MODELS_TOOLS_DIR/quint-0.35.0:$PATH"
export QUINT_HOME="$MODELS_TOOLS_DIR/quint-home"
export LEGION_TEST_MODEL_TRACE_CACHE="$out/trace-cache"
export GOCACHE="${CLAIM_GOCACHE:-$TMPDIR/m-claim-go-build}"
export GOMODCACHE="${CLAIM_GOMODCACHE:-$TMPDIR/m-claim-go-mod}"
export GOWORK="$d/go.work"
cd "$d" || exit 1
GOMEMLIMIT=2GiB GOGC=35 GOMAXPROCS=1 GOFLAGS=-p=1 go -C packages/daemon test -trimpath -count=1 -v -run '^TestClaimModelAgreesWithTheCode$' ./internal/supervise 2>&1 | tee "$out/baseline-replay.log"
status=${PIPESTATUS[0]}
printf 'go test exit status: %s\n' "$status" | tee -a "$out/baseline-replay.log"
exit "$status"
