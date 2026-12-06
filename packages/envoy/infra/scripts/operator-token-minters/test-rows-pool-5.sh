# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-pool-5.sh: the rows of operator-token-minters.test.sh on the
# pool's other clusters: the clusters the auditor was given, the node escape on another cluster of
# the pool that is not GKE Autopilot (GKE Standard, or a fleet member that is no GKE cluster) and the
# kubelet's names it reaches, and another Autopilot cluster's workload allowlists. Sourced by the
# test after its world and helpers; its header says what the fakes model. The rows:
#
#   (cw) --audited-cluster: the pool's GKE clusters all named pass; a cluster of the project, and a
#        GKE member of the fleet in another project, that none names are each a finding naming it,
#        which a copy of the check without the step misses; a named cluster the pool lacks, a refused
#        or incomplete cluster list and a refused fleet listing read UNKNOWN; a cluster named twice
#        is a usage error; without the flag the step does not run;
#   (ne) another cluster of the pool on GKE Standard: a system ServiceAccount with a running pod on
#        a node is reviewed for every right the cluster's review asks: allowed create namespaces,
#        get nodes/proxy (outright, or by a rule a live role limits to one node's name) or
#        impersonate users, it is a finding naming it; the certificate chain's approval alone is
#        none; the same account on Autopilot, with no pod, or with a pod bound to no node, is no
#        finding; its review ending in an evaluation error, a pods' list that holds no pod (or a
#        List of no item), a refused describe, and a refused pods' list there, read UNKNOWN;
#        controls: a copy that asks a node's account only the namespace, ServiceAccount and pod
#        rights misses nodes/proxy, one that skips an evaluation error and one without the census
#        witness each exit 0;
#   (nf) a fleet member that is no GKE cluster, named by --rbac-only-member, is read as not
#        Autopilot: a guarded namespace there reads UNKNOWN and exits 2, and a system ServiceAccount
#        with a pod on its node allowed create namespaces is a finding; controls: a copy whose
#        guarded-namespace arm and node escape skip "" (no GKE cluster) as they skip Autopilot, and
#        one whose node escape alone does, each exit 0;
#   (wa) another Autopilot cluster of the pool holding a guarded namespace: an installed
#        WorkloadAllowlist and a refused list of them read UNKNOWN, create allowlistsynchronizers
#        is a finding, and none installed passes, as on the operator's cluster; control: a copy that
#        reads the allowlists on the operator's cluster alone exits 0;
#   (nk) the kubelet of each node a running pod is bound to, reviewed as system:node:<node> with
#        system:nodes and system:authenticated on another Standard cluster and on a fleet member
#        that is no GKE cluster: system:nodes allowed create namespaces or impersonate users, and
#        system:node:node-1 allowed get nodes/proxy on node-1 by name, are each a finding naming
#        system:node:node-1; on Autopilot it is none; controls: copies whose node escape reviews the
#        system ServiceAccounts alone exit 0.

# --- (cw) The clusters the auditor was given are the pool's GKE clusters. ---
readonly own_cluster="$project/us-central1/operator-cluster"
audited_row() {
  base_world
  local copy
  case "$1" in
    match)
      run --audited-cluster "$own_cluster"
      want_status 0 "the pool's one cluster, named"
      want_line "PASS live: audited clusters: the 1 cluster(s) given are the pool's GKE clusters: $own_cluster" "the pool's one cluster, named"
      ;;
    missing)
      add_cluster other-cluster us-east1
      run --audited-cluster "$own_cluster"
      want_text "FINDING cluster:$project/us-east1/other-cluster: is a GKE cluster of the pool that no --audited-cluster names" \
        "a cluster of the project no --audited-cluster names"
      run --audited-cluster "$own_cluster" --audited-cluster "$project/us-east1/other-cluster"
      ! has_prefix "FINDING cluster:" || fail "a cluster of the project named by --audited-cluster is still a finding"
      want_text "PASS live: audited clusters: the 2 cluster(s) given" "both clusters named"
      ;;
    fleet)
      grade_member
      run --audited-cluster "$own_cluster"
      want_text "FINDING cluster:example-grade/us-east1/grade-cluster: is a GKE cluster of the pool that no --audited-cluster names" \
        "a GKE member of the fleet no --audited-cluster names"
      run --audited-cluster "$own_cluster" --audited-cluster example-grade/us-east1/grade-cluster
      ! has_prefix "FINDING cluster:" || fail "a fleet member named by --audited-cluster is still a finding"
      ;;
    control)
      add_cluster other-cluster us-east1
      copy="$(script_copy audited-clusters-control)"
      plant "$(dirname "$copy")/operator-token-minters/step-audited-clusters.sh" 'if [ "${#AUDITED_CLUSTERS[@]}" -eq 0 ]; then' 'if true; then'
      run_script="$copy" run --audited-cluster "$own_cluster"
      ! has_prefix "FINDING cluster:" || fail "a copy without the step still named the cluster"
      ;;
    extra)
      run --audited-cluster "$own_cluster" --audited-cluster "$project/us-west1/gone-cluster"
      want_status 2 "a named cluster the pool lacks"
      want_text "UNKNOWN live: audited clusters: --audited-cluster $project/us-west1/gone-cluster is not among the pool's GKE clusters" \
        "a named cluster the pool lacks"
      ;;
    refused)
      : >"$world/refuse-clusters"
      run --audited-cluster "$own_cluster"
      want_status 2 "a refused cluster list"
      want_text "UNKNOWN live: audited clusters: the project's cluster list was not read whole" "a refused cluster list"
      ;;
    incomplete)
      : >"$world/missing-zones"
      run --audited-cluster "$own_cluster"
      want_status 2 "an incomplete cluster list"
      want_text "UNKNOWN live: audited clusters: the project's cluster list was not read whole" "an incomplete cluster list"
      ;;
    fleet-refused)
      : >"$world/refuse-fleet"
      run --audited-cluster "$own_cluster"
      want_status 2 "a refused fleet listing"
      want_text "UNKNOWN live: audited clusters: the fleet's memberships were not read whole" "a refused fleet listing"
      ;;
    twice)
      run --audited-cluster "$own_cluster" --audited-cluster "$own_cluster"
      want_status 2 "a cluster named twice"
      want_text "--audited-cluster names each cluster once" "a cluster named twice"
      ;;
    absent)
      run
      ! has_prefix "live: audited clusters" || fail "the step ran with no --audited-cluster"
      ;;
  esac
}
if row cw; then
  each audited_row match missing fleet control extra refused incomplete fleet-refused twice absent
  passed "(cw) each GKE cluster of the pool must be an --audited-cluster: one left out is a finding, which a copy without the step misses; a named cluster the pool lacks, and a pool list not read whole, read UNKNOWN"
fi

# --- (ne) GKE Standard's node escape on another cluster of the pool. ---
readonly ne_cluster="$project/us-east1/other-cluster"
node_pod() {
  jq -n --arg ns "$1" --arg sa "$2" --arg node "$3" --arg phase "$4" \
    '{metadata: {namespace: $ns, name: "\($sa)-pod"}, spec: ({serviceAccountName: $sa} + (if $node != "" then {nodeName: $node} else {} end)), status: {phase: $phase}}'
}
node_escape_row() {
  base_world
  add_cluster other-cluster us-east1
  local pods="$world/clusters/other-cluster/pods.json" copy script="$check" sa
  local node_why=" on cluster $ne_cluster, and it runs a pod on a node of this GKE Standard cluster, where a privileged or hostPath pod reads every token on its node"
  local want="FINDING system:serviceaccount:kube-system:namespace-controller: create namespaces cluster-wide$node_why"
  local proxy="FINDING system:serviceaccount:kube-system:metrics-agent: get nodes/proxy cluster-wide$node_why"
  case "$1" in
    nodes-proxy | nodes-proxy-control | impersonate | named-proxy | approval-alone | eval-error | eval-error-control)
      sa=metrics-agent
      node_pod kube-system "$sa" node-1 Running | jq -s . >"$pods"
      ;;
  esac
  case "$1" in
    standard)
      node_pod kube-system namespace-controller node-1 Running | jq -s . >"$pods"
      run
      want_status 1 "a system ServiceAccount with a pod on a Standard cluster's node"
      want_text "$want" "a system ServiceAccount with a pod on a Standard cluster's node"
      return
      ;;
    nodes-proxy | nodes-proxy-control) subject_grant other-cluster "$(sa_subject kube-system "$sa")" get "" nodes proxy "" "" ;;
    impersonate) subject_grant other-cluster "$(sa_subject kube-system "$sa")" impersonate "" users "" "" "" ;;
    named-proxy) subject_grant other-cluster "$(sa_subject kube-system "$sa")" get "" nodes proxy "" node-1 ;;
    approval-alone) subject_grant other-cluster "$(sa_subject kube-system "$sa")" update certificates.k8s.io certificatesigningrequests approval "" "" ;;
    eval-error | eval-error-control)
      # On the token of a guarded pair by name, which the node review asks and the cluster's own
      # review of its other principals does not, so the error is the node review's alone.
      subject_grant other-cluster "$(sa_subject kube-system "$sa")" create "" serviceaccounts token envoy-operator envoy-operator
      edit "$world/clusters/other-cluster/grants.json" '.[-1] |= (del(.binding) + {error: "authorizer timed out"})'
      ;;
    autopilot)
      node_pod kube-system namespace-controller node-1 Running | jq -s . >"$pods"
      edit "$world/clusters.json" 'map(if .name == "other-cluster" then . + {autopilot: {enabled: true}} else . end)'
      run
      ! has_prefix "$want" || fail "an Autopilot cluster's system ServiceAccount was a node escape finding"
      return
      ;;
    no-pod)
      run
      want_status 0 "a system ServiceAccount with no pod, beside a census of kube-dns"
      ! has_prefix "$want" || fail "a system ServiceAccount with no pod was a node escape finding"
      return
      ;;
    unscheduled)
      node_pod kube-system namespace-controller "" Pending | jq -s . >"$pods"
      run
      ! has_prefix "$want" || fail "a system ServiceAccount whose pod is on no node was a node escape finding"
      return
      ;;
    empty-census | empty-census-control) echo '[]' >"$pods" ;;
    emptylist-census) : >"$world/clusters/other-cluster/emptylist-pods" ;;
    describe-refused)
      node_pod kube-system namespace-controller node-1 Running | jq -s . >"$pods"
      : >"$world/refuse-describe-other-cluster"
      run
      want_status 2 "a refused describe"
      want_text "UNKNOWN live: Workload Identity on $ne_cluster: whether the cluster is GKE Autopilot is unknown" "a refused describe"
      return
      ;;
    pods-refused)
      : >"$world/clusters/other-cluster/refuse-pods"
      run
      want_status 2 "a refused pods' list on a Standard cluster"
      want_text "UNKNOWN live: Workload Identity on $ne_cluster: the cluster is GKE Standard, and the API server refused the pods' list" "a refused pods' list"
      return
      ;;
  esac
  case "$1" in
    nodes-proxy-control)
      copy="$(script_copy node-rights-subset)"
      plant "$(dirname "$copy")/operator-token-minters/node-escape.sh" 'join_rights rights "$5" "$NODE_TOKEN_RIGHTS"' \
        'join_rights rights "$(jq -c '"'"'[.[] | select(.sub == "" and (.resource == "namespaces" or .resource == "serviceaccounts" or .resource == "pods"))]'"'"' <<<"$5")" "$NODE_TOKEN_RIGHTS"'
      script="$copy"
      ;;
    eval-error-control)
      copy="$(script_copy node-error-skipped)"
      plant "$(dirname "$copy")/operator-token-minters/node-escape.sh" '      error) unknown "$cstep" "the review of $principal, which runs a pod' '      error) : "the review of $principal, which runs a pod'
      script="$copy"
      ;;
    empty-census-control)
      copy="$(script_copy no-census-witness)"
      plant "$(dirname "$copy")/operator-token-minters/node-escape.sh" 'if [ "$(jq '"'"'.items | length'"'"' "$WORK/node-pods.json")" -eq 0 ]; then' 'if false; then'
      script="$copy"
      ;;
  esac
  run_script="$script" run
  case "$1" in
    *-control)
      want_status 0 "a copy blind to the node escape ($1)"
      [ "$(count_prefix 'UNKNOWN ')" -eq 0 ] || fail "a copy blind to the node escape ($1) read UNKNOWN"
      ;;
    nodes-proxy)
      want_status 1 "a system ServiceAccount on a node with get nodes/proxy"
      want_line "$proxy" "a system ServiceAccount on a node with get nodes/proxy"
      ;;
    impersonate)
      want_status 1 "a system ServiceAccount on a node that may impersonate users"
      want_line "FINDING system:serviceaccount:kube-system:metrics-agent: impersonate users cluster-wide$node_why" "a system ServiceAccount on a node that may impersonate users"
      ;;
    named-proxy)
      want_status 1 "a system ServiceAccount on a node with get nodes/proxy on one node by name"
      want_text "FINDING system:serviceaccount:kube-system:metrics-agent: get nodes/proxy node-1" "a system ServiceAccount on a node with get nodes/proxy on one node by name"
      want_text "$node_why" "a system ServiceAccount on a node with get nodes/proxy on one node by name"
      ;;
    approval-alone)
      want_status 0 "a system ServiceAccount on a node with the certificate approval alone"
      ! has_prefix "FINDING system:serviceaccount:kube-system:metrics-agent" || fail "the certificate approval alone, on a node's account, was a finding"
      ;;
    eval-error)
      want_status 2 "a node account's review that ended in an evaluation error"
      want_text "UNKNOWN live: Workload Identity on $ne_cluster: the review of system:serviceaccount:kube-system:metrics-agent, which runs a pod on a node of this GKE Standard cluster, for create serviceaccounts/token envoy-operator in envoy-operator ended in an evaluation error, so its refusal proves nothing: authorizer timed out" \
        "a node account's review that ended in an evaluation error"
      ;;
    empty-census | emptylist-census)
      want_status 2 "a Standard cluster's pods' list that holds no pod ($1)"
      want_text "UNKNOWN live: Workload Identity on $ne_cluster: the cluster is GKE Standard, and the API server's list of pods holds no pod, though every GKE cluster runs kube-system's" \
        "a Standard cluster's pods' list that holds no pod ($1)"
      ;;
  esac
}
if row ne; then
  each node_escape_row standard nodes-proxy impersonate named-proxy approval-alone eval-error autopilot no-pod unscheduled \
    empty-census emptylist-census describe-refused pods-refused nodes-proxy-control eval-error-control empty-census-control
  passed "(ne) on another Standard cluster of the pool, a system ServiceAccount with a running pod on a node and any right the cluster's review asks (create namespaces, get nodes/proxy outright or by name, impersonate users) is a finding; the certificate approval alone is none; on Autopilot, with no pod or a pod on no node it is none; an evaluation error, a pods' list of no pod, a refused describe or pods' list reads UNKNOWN; each control copy exits 0"
fi

# --- (nf) A fleet member that is no GKE cluster is read as not Autopilot: the fleet path gives
# read_other_cluster no Autopilot mode, and nothing says such a cluster refuses a privileged or
# hostPath pod, so a guarded namespace there is UNKNOWN and its node escape is reviewed as on GKE
# Standard. Each item names the member with --rbac-only-member, so its own cloud's UNKNOWN does not
# stand beside them. ---
readonly nf_suffix=" on fleet member $project/global/edge"
readonly nf_cluster_of="this cluster, which is no GKE cluster and so not GKE Autopilot"
no_gke_member_row() {
  local copy script="$check"
  base_world
  edge_member
  case "$1" in
    guarded | guarded-control) echo envoy-operator >>"$world/clusters/edge-cluster/namespaces" ;;
    node | node-control) node_pod kube-system namespace-controller node-1 Running | jq -s . >"$world/clusters/edge-cluster/pods.json" ;;
  esac
  case "$1" in
    guarded-control)
      # The arms as they were: "" (no GKE cluster) skipped as Autopilot is, in both places.
      copy="$(script_copy "no-gke-as-autopilot-$1")"
      plant "$(dirname "$copy")/operator-token-minters/step-workload-identity.sh" '    [ "$autopilot" = true ] ||' \
        '    [ "$autopilot" = true ] || [ -z "$autopilot" ] ||'
      plant "$(dirname "$copy")/operator-token-minters/node-escape.sh" '    true) return 0 ;;' '    "" | true) return 0 ;;'
      script="$copy"
      ;;
    node-control)
      copy="$(script_copy "no-gke-node-escape-$1")"
      plant "$(dirname "$copy")/operator-token-minters/node-escape.sh" '    true) return 0 ;;' '    "" | true) return 0 ;;'
      script="$copy"
      ;;
  esac
  run_script="$script" run --rbac-only-member edge
  case "$1" in
    guarded)
      want_status 2 "a guarded namespace on a fleet member that is no GKE cluster"
      want_line "UNKNOWN live: Workload Identity on fleet member edge: the cluster is not GKE Autopilot and holds the guarded namespace envoy-operator, so a privileged or hostPath pod on a node can read the token of envoy-operator/envoy-operator there, a node escape no RBAC review here sees" \
        "a guarded namespace on a fleet member that is no GKE cluster"
      ! has_prefix "PASS live: Workload Identity on fleet member edge: " || fail "a guarded namespace on a fleet member that is no GKE cluster: its step passed"
      ;;
    node)
      want_status 1 "a system ServiceAccount with a pod on a node of a fleet member that is no GKE cluster"
      want_line "FINDING system:serviceaccount:kube-system:namespace-controller: create namespaces cluster-wide$nf_suffix, and it runs a pod on a node of $nf_cluster_of, where a privileged or hostPath pod reads every token on its node" \
        "a system ServiceAccount with a pod on a node of a fleet member that is no GKE cluster"
      ;;
    *-control)
      want_status 0 "a copy reading a fleet member that is no GKE cluster as Autopilot ($1)"
      [ "$(count_prefix 'UNKNOWN ')" -eq 0 ] && [ "$(count_prefix 'FINDING ')" -eq 0 ] ||
        fail "a copy reading a fleet member that is no GKE cluster as Autopilot ($1) printed a FINDING or an UNKNOWN"
      ;;
  esac
}
if row nf; then
  each no_gke_member_row guarded node guarded-control node-control
  passed "(nf) a fleet member that is no GKE cluster, given --rbac-only-member, is read as not Autopilot: a guarded namespace there reads UNKNOWN and exits 2, and a system ServiceAccount with a pod on its node allowed create namespaces is a finding; copies that skip \"\" as they skip Autopilot exit 0"
fi

# --- (wa) Another Autopilot cluster of the pool: the check relies on Autopilot refusing a privileged
# pod there, for a guarded namespace's token and for every system token on its nodes alike, so its
# workload allowlists are read as the operator's cluster's are: an installed WorkloadAllowlist admits
# the privileged workloads it names, and a refused list cannot say none is. The control reads them on
# the operator's cluster alone. ---
readonly wa_step="live: Workload Identity on $project/us-east1/other-cluster"
other_allowlist_row() {
  local copy script="$check" dir="$world/clusters/other-cluster"
  base_world
  add_cluster other-cluster us-east1
  edit "$world/clusters.json" 'map(if .name == "other-cluster" then . + {autopilot: {enabled: true}} else . end)'
  echo envoy-operator >>"$dir/namespaces"
  jq -n '[{spec: {group: "auto.gke.io", scope: "Cluster", names: {plural: "workloadallowlists", kind: "WorkloadAllowlist"}}}]' >"$dir/crds.json"
  case "$1" in
    installed | installed-control) echo '["example-node-agent"]' >"$dir/allowlists.json" ;;
    refused) : >"$dir/refuse-allowlists" ;;
    synchronizer) subject_grant other-cluster "$(sa_subject apps deployer)" create auto.gke.io allowlistsynchronizers "" "" "" ;;
  esac
  if [ "$1" = installed-control ]; then
    copy="$(script_copy "operator-allowlists-$1")"
    plant "$(dirname "$copy")/operator-token-minters/step-workload-identity.sh" \
      '  if [ "$autopilot" = true ]; then admission_power "$KUBE" "$cstep" autopilot; else admission_power "$KUBE" "$cstep"; fi' \
      '  admission_power "$KUBE" "$cstep"'
    script="$copy"
  fi
  run_script="$script" run
  want_line "REVIEWED cluster:$project/us-east1/other-cluster: namespace envoy-operator exists there, so its ServiceAccount envoy-operator/envoy-operator acts as $gsa through the workload pool $project.svc.id.goog; the cluster is reviewed with the operator's cluster's rights" \
    "the guarded namespace on another Autopilot cluster ($1)"
  case "$1" in
    installed)
      want_status 2 "an installed workload allowlist on another Autopilot cluster"
      want_line "UNKNOWN $wa_step: the workload allowlist example-node-agent is installed, so Autopilot admits the privileged workloads it names, which this check does not read" \
        "an installed workload allowlist on another Autopilot cluster"
      ! has_prefix "PASS $wa_step: " || fail "an installed workload allowlist on another Autopilot cluster: its step passed"
      ;;
    refused)
      want_status 2 "a refused list of workload allowlists on another Autopilot cluster"
      want_text "UNKNOWN $wa_step: the API server refused the list of workload allowlists (it needs list on workloadallowlists.auto.gke.io), so whether Autopilot admits a privileged pod here is unknown" \
        "a refused list of workload allowlists on another Autopilot cluster"
      ;;
    synchronizer)
      want_status 1 "apps/deployer may create allowlistsynchronizers on another Autopilot cluster"
      want_line "FINDING system:serviceaccount:apps:deployer: create allowlistsynchronizers.auto.gke.io cluster-wide, which install the workload allowlists Autopilot admits privileged pods by on cluster $project/us-east1/other-cluster" \
        "apps/deployer may create allowlistsynchronizers on another Autopilot cluster"
      ;;
    none)
      want_status 0 "no workload allowlist installed on another Autopilot cluster"
      want_text "PASS $wa_step: " "no workload allowlist installed on another Autopilot cluster"
      ;;
    installed-control)
      want_status 0 "the copy reading the workload allowlists on the operator's cluster alone"
      [ "$(count_prefix 'UNKNOWN ')" -eq 0 ] || fail "the copy reading the workload allowlists on the operator's cluster alone read UNKNOWN"
      ;;
  esac
}
if row wa; then
  each other_allowlist_row installed refused synchronizer none installed-control
  passed "(wa) on another Autopilot cluster holding a guarded namespace, an installed WorkloadAllowlist and a refused list of them read UNKNOWN, and create allowlistsynchronizers is a finding, as on the operator's cluster; none installed passes; a copy reading them on the operator's cluster alone exits 0"
fi

# --- (nk) The kubelet's names are a Kubernetes component's, allowed by name, and the node escape is
# how a principal comes to present them: a privileged or hostPath pod on a node of a cluster that is
# not Autopilot reads the kubelet's credential. So each node a running pod is bound to is reviewed as
# its kubelet, the User system:node:<node> with the groups system:nodes and system:authenticated, and
# each right it holds, outright or by a rule limited by name, is a finding naming the node's User.
# kube-dns runs on node-1 of every cluster make_cluster makes. The control reviews the system
# ServiceAccounts alone, as node_escape did. ---
readonly nk_why=", and it is the kubelet of a node of this GKE Standard cluster, where a privileged or hostPath pod on that node reads the kubelet's credential"
kubelet_row() {
  local copy script="$check" cluster=other-cluster where=" on cluster $ne_cluster" args=()
  base_world
  case "$1" in
    member)
      edge_member
      cluster=edge-cluster where="$nf_suffix" args=(--rbac-only-member edge)
      ;;
    *) add_cluster other-cluster us-east1 ;;
  esac
  case "$1" in
    namespaces | namespaces-control | autopilot | member) subject_grant "$cluster" "$(group_subject system:nodes)" create "" namespaces "" "" "" ;;
    impersonate | impersonate-control) subject_grant "$cluster" "$(group_subject system:nodes)" impersonate "" users "" "" "" ;;
    named-proxy) subject_grant "$cluster" "$(user_subject system:node:node-1)" get "" nodes proxy "" node-1 ;;
  esac
  case "$1" in
    autopilot) edit "$world/clusters.json" 'map(if .name == "other-cluster" then . + {autopilot: {enabled: true}} else . end)' ;;
    *-control)
      copy="$(script_copy "no-kubelet-$1")"
      plant "$(dirname "$copy")/operator-token-minters/node-escape.sh" '    if [ "$what" = node ]; then' '    if [ "$what" = node ]; then continue'
      script="$copy"
      ;;
  esac
  run_script="$script" run ${args[@]+"${args[@]}"}
  case "$1" in
    namespaces)
      want_status 1 "system:nodes allowed create namespaces on a Standard cluster"
      want_line "FINDING user:system:node:node-1: create namespaces cluster-wide$where$nk_why" "system:nodes allowed create namespaces on a Standard cluster"
      ;;
    impersonate)
      want_status 1 "system:nodes allowed impersonate users on a Standard cluster"
      want_line "FINDING user:system:node:node-1: impersonate users cluster-wide$where$nk_why" "system:nodes allowed impersonate users on a Standard cluster"
      ;;
    named-proxy)
      want_status 1 "system:node:node-1 allowed get nodes/proxy on node-1 by name"
      want_text "FINDING user:system:node:node-1: get nodes/proxy node-1" "system:node:node-1 allowed get nodes/proxy on node-1 by name"
      want_text "$where$nk_why" "system:node:node-1 allowed get nodes/proxy on node-1 by name"
      ;;
    member)
      want_status 1 "system:nodes allowed create namespaces on a fleet member that is no GKE cluster"
      want_line "FINDING user:system:node:node-1: create namespaces cluster-wide$where, and it is the kubelet of a node of $nf_cluster_of, where a privileged or hostPath pod on that node reads the kubelet's credential" \
        "system:nodes allowed create namespaces on a fleet member that is no GKE cluster"
      ;;
    autopilot)
      want_status 0 "system:nodes allowed create namespaces on an Autopilot cluster"
      ! has_prefix "FINDING user:system:node:" || fail "an Autopilot cluster's kubelet was a node escape finding"
      ;;
    *-control)
      want_status 0 "a copy that reviews no kubelet ($1)"
      ! has_prefix "FINDING user:system:node:" || fail "a copy that reviews no kubelet ($1) found one"
      ;;
  esac
}
if row nk; then
  each kubelet_row namespaces impersonate named-proxy member autopilot namespaces-control impersonate-control
  passed "(nk) on another Standard cluster of the pool, and on a fleet member that is no GKE cluster, the kubelet of a node a running pod is bound to is reviewed as system:node:<node> with system:nodes and system:authenticated: system:nodes allowed create namespaces or impersonate users, and system:node:node-1 allowed get nodes/proxy on node-1 by name, are each a finding naming system:node:node-1; on Autopilot it is none; copies that review the system ServiceAccounts alone exit 0"
fi
