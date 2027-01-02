#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C NO_COLOR=1 FORCE_COLOR=0
quint=$1
jq=$2
model=$3
archive=$4
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/random" "$scratch/lease" "$scratch/toolwrap" "$scratch/reconcile"
# The replay drives the harness through the gateway, the driver, the executor, lease expiry and
# the faults; it has no step for the stop, reaper, launch-ticket or model-attempt actions the
# model's full `step` also takes. So the sample walks the model's own `replayStep` (ImplA1, in the
# model since 83871bfca2c4): those components only, seven progress to one fault. This is the
# replay's population, a subset of the model's states, and no substitute for the model's own
# verification of its full step.
traces=200 steps=60
bounds=(--n-traces=$traces --max-samples=$traces --max-steps=$steps)
sample() {
    local n=${3:-$traces}
    "$quint" run "$model" --main=agentsession --step=replayStep --n-traces="$n" --max-samples="$n" --max-steps=$steps \
        --seed="$1" --mbt --out-itf="$2/trace_{seq}.itf.json" --n-threads=1 --backend=rust --verbosity=0
}
sample 0x1234 "$scratch/random"
sample 0x51a7 "$scratch/lease"
# In an ascending search from 0xA33, seed 0xA34 is the first 200-trace pool
# that reaches both toolwrapDie and toolwrapGateClosed.
sample 0xA34 "$scratch/toolwrap"
# The original three pools miss the retry after the executor loses a reconciliation request.
sample 0x9156 "$scratch/reconcile" 800
printf '%s --main=agentsession --step=replayStep %s --seed=0x1234\n' "$model" "${bounds[*]}" > "$scratch/random/options.txt"
witness() {
    local action=$1 pool=$2
    if ! "$jq" -cen --arg action "$action" '
        reduce inputs as $trace (null;
            ($trace.states | map(.["mbt::actionTaken"]) | index($action)) as $at |
            if $at != null and (. == null or (.states | length) > $at + 1) then
                $trace | .states |= .[:($at + 1)]
            else . end
        ) | select(. != null)
    ' "$scratch/$pool"/trace_*.itf.json > "$scratch/random/witness_$action.itf.json"; then
        printf 'No fixed replay witness reaches %s (pool %s)\n' "$action" "$pool" >&2
        exit 1
    fi
}
witness exRunCrash lease
witness resendReconcile reconcile
witness toolwrapDie toolwrap
witness toolwrapGateClosed toolwrap
"$jq" -cen '
    reduce inputs as $trace (null;
        $trace.states as $s |
        ([range(1; $s|length) as $i |
            select($s[$i]["mbt::actionTaken"] == "settleLostRun") |
            $s[$i]["mbt::nondetPicks"].c.value as $call |
            $s[$i]["agentsession::P::leaseEpoch"] as $epoch |
            range($i + 1; $s|length) as $j |
            select($s[$j]["mbt::actionTaken"] == "exRun" or $s[$j]["mbt::actionTaken"] == "exRunOpensOnly") |
            $s[$j]["mbt::nondetPicks"].cmd.value as $cmd |
            select($cmd.call == $call and $cmd.epoch == $epoch and
                $s[$j-1]["agentsession::P::leaseLive"] and
                $s[$j-1]["agentsession::P::leaseEpoch"] == $epoch and
                ($s[$j-1]["agentsession::P::cancelledTurns"]["#set"] | length) == 0) |
            $j] | min) as $at |
        if $at != null and (. == null or (.states | length) > $at + 1) then
            $trace | .states |= .[:($at + 1)]
        else . end
    ) | select(. != null)
' "$scratch/random"/trace_*.itf.json > "$scratch/random/witness_settleLostRun.itf.json" ||
    { printf 'No fixed replay witness reaches a late Run under the live lease\n' >&2; exit 1; }
(
    cd "$scratch/random"
    tar --mtime=@0 --owner=0 --group=0 --numeric-owner -cf "$archive" options.txt trace_*.itf.json witness_*.itf.json
)
