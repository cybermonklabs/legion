#!/usr/bin/env bash
# Generate the replay archive outside the test deadline. Keep the 200 random traces
# intact and add the shortest prefix from each pinned sample that reaches its witness.
set -euo pipefail
export LC_ALL=C NO_COLOR=1 FORCE_COLOR=0
quint=$1
jq=$2
model=$3
archive=$4
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
mkdir "$scratch/random" "$scratch/lease" "$scratch/toolwrap"
bounds=(--main=agentsession --n-traces=200 --max-samples=200 --max-steps=60)
sample() {
    "$quint" run "$model" "${bounds[@]}" --seed="$1" --mbt \
        --out-itf="$2/trace_{seq}.itf.json" --n-threads=1 --backend=rust --verbosity=0
}
sample 0x1234 "$scratch/random"
sample 0x51a7 "$scratch/lease"
sample 0xA33 "$scratch/toolwrap"
printf '%s %s --seed=0x1234\n' "$model" "${bounds[*]}" > "$scratch/random/options.txt"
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
witness resendReconcile lease
witness toolwrapDie toolwrap
witness toolwrapGateClosed toolwrap
# Require the late delivery itself, not just the settlement at the start of the race.
"$jq" -cen '
    reduce inputs as $trace (null;
        $trace.states as $s |
        ([range(1; $s|length) as $i |
            select($s[$i]["mbt::actionTaken"] == "settleLostRun") |
            $s[$i]["mbt::nondetPicks"].c.value as $call |
            $s[$i]["agentsession::P::leaseEpoch"] as $epoch |
            range($i + 1; $s|length) as $j |
            select($s[$j]["mbt::actionTaken"] == "exRun") |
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
