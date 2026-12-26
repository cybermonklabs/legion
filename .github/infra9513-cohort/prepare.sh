#!/usr/bin/env bash
set -uo pipefail
root=${1:?usage: prepare.sh CHECKOUT INPUT_DIRECTORY}
packet=${2:?usage: prepare.sh CHECKOUT INPUT_DIRECTORY}
packet=$(realpath "$packet") || exit $?
cd "$root" || exit $?
[[ $(git rev-parse HEAD) == d5e2aad52dc8512a3ed07f41996f1c7ded3a969f ]] || { printf 'Checkout is not the frozen base\n' >&2; exit 65; }
(cd "$packet" && sha256sum --check SHA256SUMS) || exit $?
python3 "$packet/collect.py" verify-source "$packet" before || exit $?
git apply --check "$packet/diagnostics.patch" && git apply "$packet/diagnostics.patch" || exit $?
python3 "$packet/collect.py" verify-source "$packet" after || exit $?
