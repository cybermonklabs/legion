#!/usr/bin/env bash
# Runs each replay module once, as modelreplay does, and prints how many inputs its trace took.
cd /legion/scratch/tmp/mdelivery-replay-quint.cldsp3 || exit 2
export QUINT_HOME=/legion/scratch/tmp/legion-models-tools/quint-home
quint=/legion/scratch/tmp/legion-models-tools/quint-0.35.0/quint
status=0
while read -r module steps; do
  rm -f "$module.itf.json"
  if ! "$quint" run replay.qnt --main "$module" --backend rust --seed 0x626602 --max-samples 1 --max-steps "$steps" \
    --n-traces 1 --out-itf "$module.itf.json" --verbosity 1 > "$module.log" 2>&1; then
    printf '%s: quint run failed\n' "$module"; cat "$module.log"; status=1; continue
  fi
  states=$(jq '.states | length' "$module.itf.json") || { status=1; continue; }
  taken=$(jq -c '[.states[] | to_entries[] | select(.key | endswith("::last")) | .value.name]' "$module.itf.json")
  broken=$(jq -c '.states[-1] | to_entries[] | select(.key | endswith("::broken")) | .value' "$module.itf.json")
  printf '%s: states=%s want=%s events=%s broken=%s\n' "$module" "$states" "$((steps + 1))" "$taken" "$broken"
  (( states == steps + 1 )) || status=1
done <<'EOF'
replay_role_no_wake 3
replay_role_publish 2
replay_role_wake 4
replay_hook_line 4
replay_status_retry 8
replay_status_bound 7
replay_controller_bound 5
replay_controller_identity 3
replay_leave 1
replay_review 1
replay_check_message 1
EOF
exit "$status"
