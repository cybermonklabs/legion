# shellcheck shell=bash
# shellcheck disable=SC2016,SC2154 # the world, its names and its helpers are the test's; each single-quoted $name is a jq variable, not the shell's
# operator-token-minters/test-rows-pool-5.sh: the rows of operator-token-minters.test.sh on the
# pool's other clusters: the clusters the auditor was given, and GKE Standard's node escape on
# another cluster of the pool. Sourced by the test after its world and helpers; its header says what
# the fakes model. The rows:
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
#        witness each exit 0.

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
      plant "$copy" '. "$LIB/step-audited-clusters.sh"' ':'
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
