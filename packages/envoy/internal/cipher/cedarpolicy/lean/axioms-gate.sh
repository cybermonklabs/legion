#!/usr/bin/env bash
# Build the modules a checker imports, then run it.
#
#   bash axioms-gate.sh AxiomCheck.lean         the claims about Cedar
#   bash axioms-gate.sh AxiomCheckBridge.lean   the claims about the shipped Go
#
# Exit 0: every claim of the checker's list is a theorem on the admitted axioms. Exit 1: a claim
# rests on another axiom. Exit 2: unknown - a failed build, a missing name, or an answer that
# never came. A checker that exits 0 without saying PASSED is unknown, not a pass.
set -uo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")" || exit 2
checker=${1:-AxiomCheck.lean}
[[ -f $checker ]] || { echo "UNKNOWN: there is no checker at $checker" >&2; exit 2; }
modules=$(sed -n 's/^import \(CipherProof\..*\)$/\1/p' "$checker")
[[ -n $modules ]] || { echo "UNKNOWN: $checker imports no module of this project" >&2; exit 2; }

# shellcheck disable=SC2086 # one word for each module
lake build $modules || { echo "UNKNOWN: the project did not build" >&2; exit 2; }

out=$(lake env lean "$checker" 2>&1)
rc=$?
printf '%s\n' "$out"
case $rc:$out in
  0:*"PASSED: "*) exit 0 ;;
  0:*) echo "UNKNOWN: the check gave no answer" >&2; exit 2 ;;
  *"error: FAILED"*) exit 1 ;;
  *) exit 2 ;;
esac
