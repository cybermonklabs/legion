#!/usr/bin/env bash
# Build the modules that AxiomCheck.lean imports, then run it.
#
# Exit 0: every claim of expected-claims.txt is a theorem on the admitted axioms.
# Exit 1: a claim rests on another axiom. Exit 2: unknown, a failed build included.
set -uo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")" || exit 2
modules=$(sed -n 's/^import \(CipherProof\..*\)$/\1/p' AxiomCheck.lean)
[[ -n $modules ]] || { echo "UNKNOWN: AxiomCheck.lean imports no module of this project" >&2; exit 2; }

# shellcheck disable=SC2086 # one word for each module
lake build $modules || { echo "UNKNOWN: the project did not build" >&2; exit 2; }

out=$(lake env lean AxiomCheck.lean 2>&1)
rc=$?
printf '%s\n' "$out"
case $rc:$out in
  0:*"PASSED: "*) exit 0 ;;
  0:*) echo "UNKNOWN: the check gave no answer" >&2; exit 2 ;;
  *"error: FAILED"*) exit 1 ;;
  *) exit 2 ;;
esac
