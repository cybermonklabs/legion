# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

principal_user="principal://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ci/subject/runner"
subject_facts() {
  local planted pods="create pods in envoy-operator" at=" on cluster $project/us-east1/other-cluster"
  case "$1" in
    member)
      need_cluster edge-cluster
      cluster_admin edge-cluster "$(user_subject deployer-bot)"
      wants "FINDING user:deployer-bot: create namespaces cluster-wide on fleet member $project/global/edge"
      owns "FINDING user:deployer-bot: "
      ;;
    principal)
      subject_grant operator-cluster "$(user_subject "$principal_user")" create "" pods "" envoy-operator ""
      wants "FINDING user:$principal_user: $pods"
      ;;
    serviceaccounts)
      subject_grant operator-cluster "$(group_subject system:serviceaccounts)" create "" pods "" envoy-operator ""
      wants "FINDING group:system:serviceaccounts: $pods"
      owns "FINDING group:system:serviceaccounts: "
      owns "FINDING system:serviceaccount:"
      ;;
    masters)
      planted="planted-$(jq length "$world/clusters/operator-cluster/grants.json")"
      subject_grant operator-cluster "$(group_subject system:masters)" get "" configmaps "" legion ""
      wants "FINDING group:system:masters: bound by RoleBinding legion/$planted to ClusterRole $planted, so every holder of a system:masters certificate takes it"
      ;;
    namespace | authenticated)
      local group=system:serviceaccounts:apps
      [ "$1" = namespace ] || group=system:authenticated
      need_cluster other-cluster
      subject_grant other-cluster "$(group_subject "$group")" create "" pods "" envoy-operator ""
      wants "FINDING group:$group: $pods, guarding envoy-operator/envoy-operator$at"
      wants "FINDING system:serviceaccount:apps:deployer: $pods, guarding envoy-operator/envoy-operator$at"
      [ "$1" = namespace ] || wants "FINDING system:serviceaccount:default:default: $pods, guarding envoy-operator/envoy-operator$at"
      ;;
    code)
      edit "$world/render.json" '.items += [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding",
        metadata: {name: "bot", namespace: "envoy-operator"},
        roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "cluster-admin"},
        subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "User", name: "deployer-bot"}]}]'
      wants "FINDING user:deployer-bot: create serviceaccounts/token envoy-operator in envoy-operator, declared by RoleBinding envoy-operator/bot"
      owns "FINDING user:deployer-bot: "
      ;;
    masters-code)
      edit "$world/render.json" '.items += [{apiVersion: "rbac.authorization.k8s.io/v1", kind: "RoleBinding",
        metadata: {name: "masters", namespace: "envoy-operator"},
        roleRef: {apiGroup: "rbac.authorization.k8s.io", kind: "ClusterRole", name: "cluster-admin"},
        subjects: [{apiGroup: "rbac.authorization.k8s.io", kind: "Group", name: "system:masters"}]}]'
      wants "FINDING group:system:masters: create serviceaccounts/token envoy-operator in envoy-operator, declared by RoleBinding envoy-operator/masters"
      owns "FINDING group:system:masters: "
      ;;
    live-refused)
      refuse_live
      wants_start "UNKNOWN live: RBAC on operator-cluster: the API server refused the review"
      owns "UNKNOWN live: "
      ;;
  esac
}
if row aw ax; then
  shared 1 "a User that is no email, or a group of Kubernetes' own" subject_facts masters member serviceaccounts
  passed "(aw) a User that is no email (deployer-bot on a non-GKE fleet member) is reviewed and exits 1 naming it"
  passed "(ax) system:serviceaccounts and a non-bootstrap live binding of system:masters each exit 1"
fi

if row aw ax; then
  shared 1 "a subject that a render binds" subject_facts live-refused code masters-code
  passed "(aw) a render's User that is no email is reviewed and exits 1 naming it"
  passed "(ax) a render's system:masters binding exits 1"
fi

if row aw ax; then
  shared 1 "a principal:// name, or a namespace's group" subject_facts principal namespace
  passed "(aw) a User whose name is a principal:// name is reviewed and exits 1 naming it"
  passed "(ax) system:serviceaccounts:apps exits 1"
fi

if row ax; then
  shared 1 "the group system:authenticated" subject_facts authenticated
  passed "(ax) system:authenticated exits 1"
fi

group_facts() {
  local security_group="gke-security-groups@$1.example.com"
  local on="Google Groups for RBAC is on (security group $security_group), so a Group subject gives its Google group's members its rights, which this check neither lists nor judges (Group subjects bound now:"
  local enable='{enabled: true, securityGroup: $g}'
  case "$1" in
    member)
      need_cluster edge-cluster
      cluster_admin edge-cluster "$(group_subject ci-deployers)"
      wants "UNKNOWN live: Workload Identity on fleet member edge: it takes its users and groups from its own authenticator, not Google, so the Group subjects bound here (ci-deployers) name members this check cannot list"
      ;;
    google-on)
      need_cluster other-cluster
      edit "$world/clusters.json" 'map(if .name == "other-cluster" then . + {authenticatorGroupsConfig: '"$enable"'} else . end)' --arg g "$security_group"
      cluster_admin other-cluster "$(group_subject devs@example.com)"
      wants "UNKNOWN live: Workload Identity on $project/us-east1/other-cluster: $on devs@example.com)"
      ;;
    google-on-member)
      need_cluster grade-cluster
      edit "$world/fleet.json" '.memberships |= map(if .id == "grade" then . + {groups: '"$enable"'} else . end)' --arg g "$security_group"
      cluster_admin grade-cluster "$(group_subject devs@example.com)"
      wants "UNKNOWN $grade_step: $on devs@example.com)"
      ;;
    google-on-operator)
      edit "$world/clusters.json" 'map(if .name == "operator-cluster" then . + {authenticatorGroupsConfig: '"$enable"'} else . end)' --arg g "$security_group"
      wants "UNKNOWN live: RBAC on operator-cluster: $on none)"
      ;;
    describe-refused)
      need_cluster grade-cluster
      : >"$world/refuse-describe-grade-cluster"
      cluster_admin grade-cluster "$(group_subject devs@example.com)"
      wants_start "UNKNOWN $grade_step: whether Google Groups for RBAC is on is unknown (gcloud container clusters describe grade-cluster was refused (it needs container.clusters.get)"
      owns "UNKNOWN $grade_step: "
      ;;
  esac
}
if row ay; then
  shared 2 "another Group" group_facts member google-on google-on-member google-on-operator
  passed "(ay) a Group other than Kubernetes' own reads UNKNOWN on a non-GKE member, where Google Groups for RBAC is on, and on the operator's cluster with it on"
fi

if row ay; then
  shared 2 "another Group" group_facts describe-refused
  passed "(ay) a Group other than Kubernetes' own reads UNKNOWN where whether Google Groups for RBAC is on is unknown"
fi
