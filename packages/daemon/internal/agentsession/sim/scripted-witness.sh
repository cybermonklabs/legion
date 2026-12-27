#!/usr/bin/env bash
# Writes the ITF of one scripted run of the agent-session model, for a test that needs a state a
# random walk does not reach.
#
# Usage: scripted-witness.sh <quint> <jq> <model-dir> <run-name> <out.itf.json>
#
# `quint test` emits no `mbt::actionTaken` and no `mbt::nondetPicks`, because a scripted run takes
# the steps its own definition names rather than choosing them. modelreplay's ITF reader requires
# both, so every state gets the marker "scripted" - never an action name - and an empty picks
# record. A test over one of these fixtures reads rows and state, never a step's name; the run's
# definition in the model is what names its steps.
set -euo pipefail

quint=$1
jq=$2
model=$3
run=$4
out=$5

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

(cd "$model" && NO_COLOR=1 "$quint" test agentsession.qnt --main=agentsession \
  --match "^${run}\$" --out-itf="$work/{test}_{seq}.itf.json" --backend=rust --verbosity=2)

trace=$(ls "$work"/*.itf.json)
if [ "$(printf '%s\n' "$trace" | wc -l)" -ne 1 ]; then
  echo "scripted-witness: --match ^${run}\$ produced $(printf '%s\n' "$trace" | wc -l) traces, want 1" >&2
  exit 1
fi

# A run ending in `.fail()` emits a final state with no variables, for the step that was refused.
# It is dropped here and the drop is printed, so a fixture never holds a state the model did not
# enter and a reader is told the run ends on a refusal.
"$jq" -c '.states |= map(select(has("log")) | . + {"mbt::actionTaken": "scripted", "mbt::nondetPicks": {}})' "$trace" > "$out"
printf 'scripted-witness: %s -> %s (%s of %s states; a dropped state is the refused step of a .fail() run)\n' \
  "$run" "$out" "$("$jq" '.states|length' "$out")" "$("$jq" '.states|length' "$trace")"
