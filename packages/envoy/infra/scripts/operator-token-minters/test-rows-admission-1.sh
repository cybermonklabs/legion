# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

admission_gke=(mutatingwebhookconfigurations validatingwebhookconfigurations validatingadmissionpolicies validatingadmissionpolicybindings)
admission_mutating=(mutatingadmissionpolicies mutatingadmissionpolicybindings)
admission_rights_row() {
  local resource verb cluster operator=() other=()
  base_world
  add_cluster other-cluster us-east1
  for resource in "$@"; do
    for verb in create update patch; do
      operator+=("$verb|admissionregistration.k8s.io|$resource|||=$verb $resource.admissionregistration.k8s.io cluster-wide")
    done
    other+=("create|admissionregistration.k8s.io|$resource|||=create $resource.admissionregistration.k8s.io cluster-wide")
  done
  for cluster in operator-cluster other-cluster; do
    printf '%s.admissionregistration.k8s.io\n' "$@" >"$world/clusters/$cluster/admission-resources"
  done
  plant_rights operator-cluster legion "" "${operator[@]}"
  plant_rights other-cluster ci " on cluster $project/us-east1/other-cluster" "${other[@]}"
  run
  want_planted "the admission rights on $*, each given to a ServiceAccount of its own" own
}
if row bf; then
  admission_rights_row "${admission_gke[@]}" "${admission_mutating[@]}"
  passed "(bf) each of the $((4 * (${#admission_gke[@]} + ${#admission_mutating[@]}))) admission rights, given on the operator's cluster or another of the pool where its discovery lists the resource to a ServiceAccount that holds nothing else, is a finding naming it, and no finding of that ServiceAccount names another planted account's right or a right of another verb or resource"
fi

discovery_facts() {
  local dir="$world/clusters/operator-cluster" read="the API server's discovery of admissionregistration.k8s.io could not be read"
  case "$1" in
    missing)
      printf '%s.admissionregistration.k8s.io\n' mutatingwebhookconfigurations validatingadmissionpolicies validatingadmissionpolicybindings \
        >"$dir/admission-resources"
      wants_start "UNKNOWN live: RBAC on operator-cluster: the API server's discovery of admissionregistration.k8s.io lists no validatingwebhookconfigurations.admissionregistration.k8s.io, which every API server serves, so its list is not whole"
      ;;
    refused)
      : >"$dir/refuse-admission-resources"
      wants_start "UNKNOWN live: RBAC on operator-cluster: $read"
      ;;
    refused-other)
      need_cluster other-cluster
      : >"$world/clusters/other-cluster/refuse-admission-resources"
      wants_start "UNKNOWN live: Workload Identity on $project/us-east1/other-cluster: $read"
      ;;
  esac
}
if row bg; then
  shared 2 "a discovery of admissionregistration.k8s.io" discovery_facts missing refused-other
  passed "(bg) a discovery of admissionregistration.k8s.io that lists no validatingwebhookconfigurations, or cannot be read on another cluster, reads UNKNOWN"
fi

if row bg; then
  shared 2 "a discovery of admissionregistration.k8s.io" discovery_facts refused
  passed "(bg) a discovery of admissionregistration.k8s.io that cannot be read on the operator's cluster reads UNKNOWN"
fi
