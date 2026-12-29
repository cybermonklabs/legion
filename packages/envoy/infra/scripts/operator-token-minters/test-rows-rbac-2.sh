# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# If this test fails because it is brittle, delete it.

right_facts() {
  local controller="system:serviceaccount:kube-system:generic-garbage-collector" planted
  local via="so it can become $controller, which can create serviceaccounts/token envoy-operator in envoy-operator"
  local other_via="so it can become system:serviceaccount:kube-system:namespace-controller, which can create namespaces cluster-wide"
  local discovered="$world/clusters/operator-cluster/api-resources"
  local -A seed=([pods]="create||pods||kube-system|=create pods" [deployment]="patch|apps|deployments||kube-system|gc-controller=patch deployments.apps gc-controller"
    [exec]="create||pods|exec|kube-system|gc-controller-0=create pods/exec gc-controller-0"
    [ephemeral]="patch||pods|ephemeralcontainers|kube-system|gc-controller-0=patch pods/ephemeralcontainers gc-controller-0")
  case "$1" in
    anonymous)
      need_cluster other-cluster
      subject_grant other-cluster "$(group_subject system:unauthenticated)" create "" namespaces "" "" ""
      wants "FINDING user:system:anonymous: create namespaces cluster-wide on cluster $project/us-east1/other-cluster"
      wants "FINDING group:system:unauthenticated: create namespaces cluster-wide on cluster $project/us-east1/other-cluster"
      ;;
    sandbox-create | sandbox-update)
      grep -qxF sandboxes.agents.x-k8s.io "$discovered" 2>/dev/null || echo sandboxes.agents.x-k8s.io >>"$discovered"
      holds operator-cluster legion "${1#sandbox-}|agents.x-k8s.io|sandboxes||envoy-operator|"
      finds "${1#sandbox-} sandboxes.agents.x-k8s.io in envoy-operator"
      ;;
    workload-create)
      echo workloads.example.k8s.io >>"$discovered"
      holds operator-cluster legion "create|example.k8s.io|workloads||envoy-operator|"
      finds "create workloads.example.k8s.io in envoy-operator"
      ;;
    group)
      holds operator-cluster legion "impersonate||groups|||system:masters"
      finds "impersonate groups system:masters cluster-wide"
      ;;
    user)
      cluster_admin operator-cluster "$(user_subject alice@example.com)"
      holds operator-cluster legion "impersonate||users|||alice@example.com"
      finds "impersonate users alice@example.com cluster-wide"
      ;;
    role)
      planted="planted-$(jq length "$world/clusters/operator-cluster/grants.json")"
      holds operator-cluster legion "get||configmaps||legion|" "escalate|rbac.authorization.k8s.io|clusterroles|||$planted"
      finds "escalate clusterroles.rbac.authorization.k8s.io $planted cluster-wide"
      ;;
    pods | exec | ephemeral)
      grep -q generic-garbage-collector "$world/clusters/operator-cluster/grants.json" ||
        subject_grant operator-cluster "$(sa_subject kube-system generic-garbage-collector)" create "" serviceaccounts token envoy-operator envoy-operator
      holds operator-cluster legion "${seed[$1]%%=*}"
      finds "${seed[$1]#*=} in kube-system, $via"
      ;;
    other-pods)
      holds grade-cluster ci "${seed[pods]%%=*}"
      finds "${seed[pods]#*=} in kube-system, $other_via"
      ;;
    deployment)
      holds edge-cluster apps "${seed[$1]%%=*}"
      finds "${seed[$1]#*=} in kube-system, $other_via"
      ;;
  esac
}
if row aj ak ao ar; then
  shared 1 "a right of its holder's own" right_facts role anonymous sandbox-create sandbox-update workload-create group user pods exec ephemeral other-pods deployment
  passed "(aj) the Group system:unauthenticated bound to create namespaces on another cluster is a finding"
  passed "(ak) create on a custom resource in a guarded namespace is a finding"
  passed "(ak) update on a custom resource, and create on one whose group ends in k8s.io but is not Kubernetes' own, are findings (P3-6)"
  passed "(ao) a ServiceAccount that may impersonate the group system:masters, impersonate a named user bound to cluster-admin, or escalate a named clusterrole bound to it, each by name, exits 1 naming the name"
  passed "(ar) a kube-system ServiceAccount that may mint the operator's token is no finding, but who may create pods in kube-system is one, naming the chain (rv6)"
  passed "(ar) on a fleet member where nothing else is found, who may create pods in kube-system becomes its namespace controller and is a finding"
  passed "(ar) a right limited by name in the seed's namespace (exec or an ephemeral container of one pod, and patch of one Deployment on a fleet member where nothing else is found) is a finding naming the chain (N3)"
fi

if row ak; then
  base_world
  subject_grant operator-cluster "$(sa_subject legion worker)" create coordination.k8s.io leases "" envoy-operator ""
  run
  want_status 0 "legion/worker with create on Kubernetes' own leases in envoy-operator"
  passed "(ak) create on a resource of Kubernetes' own groups is no custom resource"

  base_world
  : >"$world/clusters/operator-cluster/refuse-api-resources"
  run
  want_status 2 "a discovery that cannot be read whole"
  want_text "UNKNOWN live: RBAC on operator-cluster: the API server's discovery of namespaced resources could not be read whole" \
    "a discovery that cannot be read whole"
  passed "(ak) a discovery that cannot be read whole reads UNKNOWN"
fi

if row am; then
  base_world
  mapfile -t args < <(args_without --agent-namespace)
  run_only "${args[@]}" --agent-namespace legion --agent-namespace agent-sessions --agent-namespace 'legion-*-session'
  want_status 2 "a mistyped --agent-namespace beside two that match"
  want_line "UNKNOWN live: RBAC on operator-cluster: --agent-namespace legion-*-session matches no namespace that holds a ServiceAccount, so the agents it was to name are not reviewed as agents" \
    "a mistyped --agent-namespace beside two that match"
  passed "(am) an --agent-namespace pattern that matches nothing is UNKNOWN, naming it"
fi

become_ways=(
  "create|batch|jobs|=create jobs.batch"
  "create|apps|deployments|=create deployments.apps"
  "create||pods|attach=create pods/attach"
  "patch||pods|ephemeralcontainers=patch pods/ephemeralcontainers"
  "patch||pods|=patch pods"
  "create|rbac.authorization.k8s.io|rolebindings|=create rolebindings.rbac.authorization.k8s.io"
  "bind|rbac.authorization.k8s.io|roles|=bind roles.rbac.authorization.k8s.io"
  "escalate|rbac.authorization.k8s.io|roles|=escalate roles.rbac.authorization.k8s.io"
  "create|agents.x-k8s.io|sandboxes|=create sandboxes.agents.x-k8s.io"
)
if row aq; then
  become_shared sandboxes.agents.x-k8s.io "${become_ways[@]}"
  passed "(aq) a ServiceAccount that can become one with a finding by each of ${#become_ways[@]} more namespaced rights is a finding naming the chain"
fi
