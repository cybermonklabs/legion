# shellcheck shell=bash
# shellcheck disable=SC2016,SC2034,SC2154 # the world, its names, its helpers and the output and status a run sets are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

fence_variant() {
  local copy program="$2"
  copy="$(script_copy "fence-$1")"
  shift 2
  jq "$program" "$@" "$(dirname "$fence_check")/operator-token-minters/broker-fence.json" >"$(dirname "$copy")/operator-token-minters/broker-fence.json"
  printf '%s' "$copy"
}
readonly fence_widen='if .kind == "ValidatingAdmissionPolicyBinding" and (.name // .metadata.name) == $b
  then .spec.matchResources.namespaceSelector.matchExpressions[0].values = ["dispatch", "dispatch-canary"] else . end'
binding_spec_row() {
  local variant
  variant="$(fence_variant "binding-$1" ".objects |= map($fence_widen)" --arg b "$1")"
  fence_world
  fence_edit both "$fence_widen" --arg b "$1"
  run_script="$variant" fence_run
  want_status 0 "the binding $1 widened in the contract and on the cluster alike"
  want_fence_credits "the binding $1 widened in the contract and on the cluster alike"
  fence_world
  run_script="$variant" fence_run
  want_status 1 "the binding $1 widened in the contract alone"
  want_fence_findings "the binding $1 widened in the contract alone"
  want_text "in the renders, the ValidatingAdmissionPolicyBinding $1 differs from the reviewed fence in matchResources" \
    "the binding $1 widened in the contract alone"
}
if matrix fs; then
  each binding_spec_row broker-pod-connect broker-pod-update broker-pod-create broker-workload-create broker-workload-update
  passed "(fs) each binding spec broker-fence.json holds decides: one widened to dispatch-canary in the contract and on the cluster is credited, and in the contract alone credits nothing"
fi
