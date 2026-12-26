#!/usr/bin/env bash
# Read a Lake build log and decide whether every claim of this project rests only on the three
# axioms Lean's logic admits.
#
# `sorryAx` is the one this exists for. Lean puts it in the term of a theorem whose goals are open,
# and the build still prints that theorem's axiom line, so a readout can look like a result while
# the proof has a hole in it. An example counts as a claim: a concrete instance with an open goal
# carries `sorryAx` exactly as a theorem does.
#
# Exit 0: every readout lists only propext, Classical.choice and Quot.sound.
# Exit 1: a readout lists something else. Exit 2: unknown — no readout, or the build failed.
set -uo pipefail

[[ $# == 1 ]] || { echo "usage: axioms-gate.sh BUILD_LOG" >&2; exit 2; }
log=$1
[[ -f $log ]] || { echo "UNKNOWN: no build log at $log" >&2; exit 2; }

readouts=$(grep -c "depends on axioms\|does not depend on any axioms" "$log")
[[ $readouts -gt 0 ]] || { echo "UNKNOWN: $log holds no axiom readout" >&2; exit 2; }

# A readout of a theorem whose module failed to build is not evidence about that theorem.
if grep -q '^error: build failed' "$log"; then
  echo "UNKNOWN: the build failed, so its readouts are of a partial environment" >&2
  exit 2
fi

bad=$(grep "depends on axioms" "$log" |
  grep -v "depends on axioms: \[propext, Classical.choice, Quot.sound\]$" |
  grep -v "depends on axioms: \[propext, Classical.choice\]$" |
  grep -v "depends on axioms: \[propext\]$")

if [[ -n $bad ]]; then
  echo "a claim rests on an axiom this project does not admit:" >&2
  printf '%s\n' "$bad" >&2
  exit 1
fi

echo "$readouts readouts, each only propext, Classical.choice and Quot.sound"
