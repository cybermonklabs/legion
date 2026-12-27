#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 3 ]]; then
    echo 'usage: generate.sh CORE_CHECKOUT SCRATCH_DIRECTORY PG_SOCKET_DIRECTORY' >&2
    exit 2
fi
core=$(realpath "$1")
scratch=$(realpath "$2")
here=$(dirname "$(realpath "$0")")
expected=fffd77e4e4c20b44e6f7d715b3272ecc4a9890ca
actual=$(git -C "$core" rev-parse HEAD)
if [[ $actual != "$expected" ]]; then
    printf 'expected the core merge %s, got %s\n' "$expected" "$actual" >&2
    exit 2
fi
if [[ -n $(git -C "$core" status --porcelain --untracked-files=no) ]]; then
    echo 'the core fixture must be built from an unmodified checkout' >&2
    exit 2
fi
mkdir -p "$scratch/bin"
(
    cd "$core"
    env GOFLAGS=-p=2 /work/infra-9156/tools/heavy.sh go build -o "$scratch/bin/" \
        ./packages/daemon/cmd/legion-harness ./packages/daemon/cmd/legion-toolwrap \
        ./packages/daemon/internal/agentsession/e2e/mockmodel
)
python3 "$here/generate.py" "$scratch" "$3" "$here"
