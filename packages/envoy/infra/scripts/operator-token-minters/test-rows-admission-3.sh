# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

add_crd() {
  local file="$world/clusters/$1/crds.json"
  [ -e "$file" ] || echo '[]' >"$file"
  edit "$file" '. + [{spec: {group: $group, scope: $scope, names: {plural: $plural, kind: $kind}}}]' \
    --arg group "$2" --arg scope "$3" --arg plural "$4" --arg kind "$5"
}
# add_param_policy adds the item's own admission policy, whose binding names its parameter by PARAM_REF.
add_param_policy() {
  local dir="$world/clusters/operator-cluster"
  printf '%s.admissionregistration.k8s.io\n' mutatingadmissionpolicies mutatingadmissionpolicybindings mutatingwebhookconfigurations \
    validatingadmissionpolicies validatingadmissionpolicybindings validatingwebhookconfigurations >"$dir/admission-resources"
  jq -n '{"/api/v1": {resources: [{name: "configmaps", kind: "ConfigMap", namespaced: true}]}}' >"$dir/raw.json"
  [ -e "$dir/admission-policies.json" ] || echo '[]' >"$dir/admission-policies.json"
  edit "$dir/admission-policies.json" '. + [
    {kind: "MutatingAdmissionPolicy", metadata: {name: $item}, spec: {paramKind: {apiVersion: $api, kind: $kind}}},
    {kind: "MutatingAdmissionPolicyBinding", metadata: {name: "\($item)-binding"}, spec: {policyName: $item, paramRef: $ref}}]' \
    --arg item "$item" --arg api "$1" --arg kind "$2" --argjson ref "$3"
}
admission_facts() {
  local parameter="a parameter of the admission policy MutatingAdmissionPolicy $item"
  case "$1" in
    kyverno)
      add_crd operator-cluster kyverno.io Cluster clusterpolicies ClusterPolicy
      holds operator-cluster legion "create|kyverno.io|clusterpolicies|||"
      finds "create clusterpolicies.kyverno.io cluster-wide, a policy engine's resource"
      ;;
    kyverno-mutating)
      add_crd operator-cluster policies.kyverno.io Cluster mutatingpolicies MutatingPolicy
      holds operator-cluster legion "create|policies.kyverno.io|mutatingpolicies|||"
      finds "create mutatingpolicies.policies.kyverno.io cluster-wide, a policy engine's resource"
      ;;
    kubewarden)
      add_crd operator-cluster policies.kubewarden.io Cluster clusteradmissionpolicies ClusterAdmissionPolicy
      holds operator-cluster legion "create|policies.kubewarden.io|clusteradmissionpolicies|||"
      finds "create clusteradmissionpolicies.policies.kubewarden.io cluster-wide, a policy engine's resource"
      ;;
    synchronizer)
      add_crd operator-cluster auto.gke.io Cluster workloadallowlists WorkloadAllowlist
      holds operator-cluster legion "create|auto.gke.io|allowlistsynchronizers|||"
      finds "create allowlistsynchronizers.auto.gke.io cluster-wide, which install the workload allowlists Autopilot admits privileged pods by"
      ;;
    by-name)
      add_param_policy v1 ConfigMap '{"name": "by-name-params", "namespace": "hooks"}'
      holds operator-cluster legion "update||configmaps||hooks|by-name-params"
      finds "update configmaps by-name-params in hooks, $parameter"
      ;;
    no-namespace)
      add_param_policy v1 ConfigMap '{"name": "no-namespace-params"}'
      holds operator-cluster legion "update||configmaps||envoy-operator|no-namespace-params"
      finds "update configmaps no-namespace-params in envoy-operator, $parameter"
      ;;
    selector)
      add_param_policy v1 ConfigMap '{"namespace": "selected", "selector": {"matchLabels": {"app": "sidecar"}}}'
      holds operator-cluster legion "update||configmaps||selected|"
      finds "update configmaps in selected, $parameter"
      ;;
    unresolved)
      add_param_policy example.com/v1 Widget '{"name": "unresolved-params", "namespace": "hooks"}'
      wants "UNKNOWN live: RBAC on operator-cluster: the parameter kind Widget (example.com/v1) of the admission policy MutatingAdmissionPolicy unresolved is not resolved by the API server's discovery, so who may write its parameters is not reviewed"
      ;;
    installed)
      add_crd operator-cluster auto.gke.io Cluster workloadallowlists WorkloadAllowlist
      echo '["example-node-agent"]' >"$world/clusters/operator-cluster/allowlists.json"
      wants "UNKNOWN live: RBAC on operator-cluster: the workload allowlist example-node-agent is installed, so Autopilot admits the privileged workloads it names, which this check does not read"
      ;;
    refused-allowlists)
      add_crd operator-cluster auto.gke.io Cluster workloadallowlists WorkloadAllowlist
      : >"$world/clusters/operator-cluster/refuse-allowlists"
      wants_start "UNKNOWN live: RBAC on operator-cluster: the API server refused the list of workload allowlists"
      ;;
    backup)
      add_crd operator-cluster gkebackup.gke.io Namespaced protectedapplications ProtectedApplication
      wants "UNKNOWN live: RBAC on operator-cluster: Backup for GKE is installed (the gkebackup.gke.io API), so a restore can recreate a backup's workloads and RBAC here, chosen in Google Cloud by a holder of its restore rights, which this check does not read"
      ;;
    backup-other)
      need_cluster other-cluster
      add_crd other-cluster gkebackup.gke.io Namespaced protectedapplications ProtectedApplication
      wants "UNKNOWN live: Workload Identity on $project/us-east1/other-cluster: Backup for GKE is installed (the gkebackup.gke.io API), so a restore can recreate a backup's workloads and RBAC here, chosen in Google Cloud by a holder of its restore rights, which this check does not read"
      ;;
  esac
}
if row cf cg ci; then
  shared 1 "a right over what admits a pod" admission_facts kyverno kyverno-mutating kubewarden synchronizer by-name no-namespace selector
  passed "(cf) a holder of create on Kyverno's ClusterPolicy or MutatingPolicy (rv15), or Kubewarden's ClusterAdmissionPolicy, exits 1"
  passed "(cg) a holder of update on an admission policy's parameter, by the binding's name, in a guarded namespace when the binding names none, or unnamed for a selector, exits 1"
  passed "(ci) a holder of create on allowlistsynchronizers exits 1"
fi

if row cg ci cm; then
  shared 2 "an admission this check cannot read" admission_facts unresolved installed backup-other
  passed "(cg) an admission policy's unresolved parameter kind reads UNKNOWN"
  passed "(ci) an installed workload allowlist reads UNKNOWN"
  passed "(cm) Backup for GKE installed on another cluster reads UNKNOWN"
fi

if row cf; then
  base_world
  add_crd operator-cluster kyverno.io Cluster clusterpolicies ClusterPolicy
  run
  want_status 0 "Kyverno's ClusterPolicy with no holder"
  passed "(cf) Kyverno's ClusterPolicy with no holder exits 0"

  base_world
  add_crd operator-cluster kyverno.io Cluster clusterpolicies ClusterPolicy
  : >"$world/clusters/operator-cluster/refuse-crds"
  run
  want_status 2 "a refused list of CRDs"
  want_text "UNKNOWN live: RBAC on operator-cluster: the API server refused the list of custom resource definitions" "a refused list of CRDs"
  passed "(cf) a refused list of CRDs reads UNKNOWN"
fi

if row ci cm; then
  shared 2 "a refused list of workload allowlists, or Backup for GKE" admission_facts refused-allowlists backup
  passed "(ci) a refused list of workload allowlists reads UNKNOWN"
  passed "(cm) Backup for GKE installed on the operator's cluster reads UNKNOWN"
fi
