# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/node-escape.sh: the node escape on a cluster that is not the operator's and
# not GKE Autopilot. Sourced by operator-token-minters.sh, whose header says what each step checks.
#
# A system namespace's ServiceAccount is no finding on its own (principals.sh, system_namespace): its
# pods are the cluster's own. Nor are the kubelet's names, the User system:node:<node> and the Group
# system:nodes, which k8s_subject allows as a Kubernetes component's. But GKE Autopilot alone refuses
# a privileged or hostPath pod: GKE Standard admits one, and so may a cluster that is no GKE cluster,
# and such a pod reads every token on its node and the node's kubelet credential. So on a cluster
# that is not Autopilot a system ServiceAccount with a pod on a node, and the kubelet of each node a
# running pod is bound to, hold, for whoever can reach that node, every right the cluster's own
# review asks: each one is allowed, outright or limited by name in a live role, is a finding naming
# it, judged as the cluster's other principals are (the certificate signing chain's parts only as a
# whole chain, and a review that ended in an evaluation error UNKNOWN).

# NODE_TOKEN_RIGHTS: create serviceaccounts/token for each guarded pair, asked beside the cluster's
# rights: a token of the node can ask it whether or not the pair's namespace is there yet.
NODE_TOKEN_RIGHTS="$(jq -n -c --args '
  [$ARGS.positional[] | split("/") | {verb: "create", group: "", resource: "serviceaccounts", sub: "token", ns: .[0], name: .[1],
                                      label: "create serviceaccounts/token \(.[1]) in \(.[0])"}
   | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]' "${GUARDED[@]}")"

# autopilot_of NAME LOCATION PROJECT: sets AUTOPILOT_MODE to the GKE cluster's autopilot.enabled,
# `true` or `false`, from `gcloud container clusters describe`, or `unknown:<why>` when the describe
# was refused or answered no cluster.
autopilot_of() {
  AUTOPILOT_MODE=""
  if ! gcloud container clusters describe "$1" --location="$2" --project="$3" --format=json --quiet >"$WORK/autopilot.json" 2>"$WORK/autopilot.err"; then
    AUTOPILOT_MODE="unknown:gcloud container clusters describe $1 --location $2 --project $3 was refused (it needs container.clusters.get): $(first_line "$WORK/autopilot.err")"
  elif ! AUTOPILOT_MODE="$(jq -er 'if type == "object" and (.name | type == "string") then (.autopilot.enabled == true | tostring) else error("no cluster") end' \
    "$WORK/autopilot.json" 2>"$WORK/autopilot.err")"; then
    AUTOPILOT_MODE="unknown:gcloud container clusters describe $1 answered no cluster: $(first_line "$WORK/autopilot.err")"
  fi
}

# node_escape STEP SUFFIX RESOURCE MODE RIGHTS: on the cluster KUBE names, with MODE its
# AUTOPILOT_MODE: an UNKNOWN for an unknown mode, and nothing for GKE Autopilot (`true`), which
# refuses a privileged or hostPath pod. Any other mode is a cluster that may run one: GKE Standard
# (`false`), or "" for one that is no GKE cluster (a fleet member read through the Connect gateway),
# whose own platform decides which pods it admits. There the ServiceAccount of each system namespace
# pod bound to a node and running, and the kubelet of each node a running pod is bound to (the User
# system:node:<node> with the groups system:nodes and system:authenticated, as the API server knows
# a kubelet's client certificate), are reviewed for RIGHTS, the rights the cluster's own review asked
# (read_other_cluster), and NODE_TOKEN_RIGHTS; each right allowed, and each of the rules of the
# cluster's roles that live_named read ($WORK/named.rec) that gives one by name to such an account,
# or to a node's User, system:nodes or system:authenticated for a kubelet, is a finding, its label
# followed by SUFFIX. Every cluster runs kube-system's pods, so a list of the cluster's pods that
# holds none cannot be told from one that saw nothing, and is UNKNOWN; a list that holds pods, none
# of them running on a node, is the clean case.
node_escape() {
  local cstep="$1" suffix="$2" resource="$3" mode="$4" rights principal label verdict error reason _
  local what id detail kind ns name kubelet accounts=0 cluster_is cluster_of every
  local -a kubelet_list=() holders=()
  local -A on_node=() kubelets=()
  case "$mode" in
    true) return 0 ;;
    unknown:*) unknown "$cstep" "whether the cluster is GKE Autopilot is unknown, so whether a privileged pod on its nodes can read a system ServiceAccount's token is unknown: ${mode#unknown:}"; return 0 ;;
    false) cluster_is="the cluster is GKE Standard" cluster_of="this GKE Standard cluster" every="every GKE cluster" ;;
    *) cluster_is="the cluster is no GKE cluster, so not GKE Autopilot" cluster_of="this cluster, which is no GKE cluster and so not GKE Autopilot" every="every Kubernetes cluster" ;;
  esac
  local why=", and it runs a pod on a node of $cluster_of, where a privileged or hostPath pod reads every token on its node"
  local kubelet_why=", and it is the kubelet of a node of $cluster_of, where a privileged or hostPath pod on that node reads the kubelet's credential"
  if ! kubectl --kubeconfig "$KUBE" get pods --all-namespaces -o json >"$WORK/node-pods.json" 2>"$WORK/node-pods.err"; then
    unknown "$cstep" "$cluster_is, and the API server refused the pods' list, so which system ServiceAccounts and kubelets run on its nodes is unknown (it needs list on pods, container.pods.list on GKE): $(first_line "$WORK/node-pods.err")"
    return 0
  fi
  if ! is_list "$WORK/node-pods.json" "$WORK/node-pods.err"; then
    unknown "$cstep" "the API server's list of pods could not be read: $(first_line "$WORK/node-pods.err")"
    return 0
  fi
  if [ "$(jq '.items | length' "$WORK/node-pods.json")" -eq 0 ]; then
    unknown "$cstep" "$cluster_is, and the API server's list of pods holds no pod, though $every runs kube-system's, so it cannot be told from a list that saw nothing and which system ServiceAccounts and kubelets run on its nodes is unknown"
    return 0
  fi
  # The running pods bound to a node: each system namespace's ServiceAccount among them (`account`),
  # then each node (`node`), each once, in sort's order.
  jq -r "$JQ_REC"'[.items[] | select((.spec.nodeName // "") != "" and .status.phase == "Running")] as $on
      | ([$on[] | ["account", .metadata.namespace, (.spec.serviceAccountName // "default")]] | unique | .[] | rec),
        ([$on[] | ["node", .spec.nodeName]] | unique | .[] | rec)' \
    "$WORK/node-pods.json" >"$WORK/node-pods.rec"
  printf '%s\n' "$WITNESS_RECORD" >"$WORK/node-principals.rec"
  while IFS="$US" read -r -u 3 what ns name; do
    if [ "$what" = node ]; then
      kubelet="user:system:node:$ns"
      [ -z "${kubelets[$kubelet]:-}" ] || continue
      kubelets[$kubelet]=1
      kubelet_list+=("$kubelet")
      printf '%s\x1fsystem:node:%s\x1fsystem:nodes,system:authenticated\n' "$kubelet" "$ns" >>"$WORK/node-principals.rec"
      continue
    fi
    system_namespace "$ns" || continue
    accounts=$((accounts + 1))
    on_node["system:serviceaccount:$ns:$name"]=1
    sa_record "$ns" "$name" >>"$WORK/node-principals.rec"
  done 3<"$WORK/node-pods.rec"
  [ "$((accounts + ${#kubelet_list[@]}))" -gt 0 ] || return 0
  join_rights rights "$5" "$NODE_TOKEN_RIGHTS"
  if ! review "$KUBE" "$WORK/node-principals.rec" "$rights"; then
    unknown "$cstep" "$REVIEW_ERROR"
    return 0
  fi
  witness_held || { unknown "$cstep" "$WITNESS_ERROR"; return 0; }
  # Only an allowed or errored review is judged, picked out by one awk as judge_reviews picks them;
  # an awk that stopped part way leaves the reviews after its stop unjudged, which is UNKNOWN.
  if ! awk -F"$US" '$1 != "witness" && ($3 == "allowed" || $3 == "error")' "$WORK/review.rec" >"$WORK/node-judged.rec" 2>"$WORK/node-judged.err"; then
    unknown "$cstep" "the node reviews to judge could not be picked out of the API server's answer, so none is judged: $(first_line "$WORK/node-judged.err")"
    return 0
  fi
  # The system accounts first, their certificate chain judged with their own reason.
  csr_reset
  while IFS="$US" read -r -u 4 principal label verdict error reason _; do
    [ -n "${on_node[$principal]:-}" ] || continue
    case "$verdict" in
      allowed)
        ! csr_part "$principal" "$label" "$reason" || continue
        finding "$principal" "$label$suffix$why" "$label" "$resource" "$label" "$reason"
        ;;
      error) unknown "$cstep" "the review of $principal, which runs a pod on a node of $cluster_of, for $label ended in an evaluation error, so its refusal proves nothing: $error" ;;
    esac
  done 4<"$WORK/node-judged.rec"
  # The same rights limited by name: live_named's read of this cluster's roles, whose subjects it
  # judged as seeds, names each node account's own. A subject named_principal does not judge (a
  # component's, the kubelet's among them) is "", no account's.
  if [ "${ROLES_OK:-false}" = true ]; then
    while IFS="$US" read -r -u 6 what id detail kind ns name _; do
      [ "$what" = grant ] || continue
      named_principal "$kind" "$ns" "$name"
      [ -n "$NAMED_PRINCIPAL" ] && [ -n "${on_node[${NAMED_PRINCIPAL#seed:}]:-}" ] || continue
      ! csr_part "${NAMED_PRINCIPAL#seed:}" "$detail" "RBAC: $id limits it by name" || continue
      finding "${NAMED_PRINCIPAL#seed:}" "$detail$suffix$why" "$detail" "$resource" "$detail" "RBAC: $id limits it by name"
    done 6<"$WORK/named.rec"
  fi
  csr_chains "$suffix$why" "$resource"
  # Then the kubelets, judged the same way, with their own reason and certificate chain.
  while IFS="$US" read -r -u 4 principal label verdict error reason _; do
    [ -n "${kubelets[$principal]:-}" ] || continue
    case "$verdict" in
      allowed)
        ! csr_part "$principal" "$label" "$reason" || continue
        finding "$principal" "$label$suffix$kubelet_why" "$label" "$resource" "$label" "$reason"
        ;;
      error) unknown "$cstep" "the review of $principal, the kubelet of a node of $cluster_of, for $label ended in an evaluation error, so its refusal proves nothing: $error" ;;
    esac
  done 4<"$WORK/node-judged.rec"
  # A rule limited by name reaches a kubelet through its own User or either of its groups.
  if [ "${ROLES_OK:-false}" = true ]; then
    while IFS="$US" read -r -u 6 what id detail kind ns name _; do
      [ "$what" = grant ] || continue
      case "$kind:$name" in
        User:system:node:*) holders=("user:$name") ;;
        Group:system:nodes | Group:system:authenticated) holders=("${kubelet_list[@]}") ;;
        *) continue ;;
      esac
      for kubelet in "${holders[@]}"; do
        [ -n "${kubelets[$kubelet]:-}" ] || continue
        ! csr_part "$kubelet" "$detail" "RBAC: $id limits it by name" || continue
        finding "$kubelet" "$detail$suffix$kubelet_why" "$detail" "$resource" "$detail" "RBAC: $id limits it by name"
      done
    done 6<"$WORK/named.rec"
  fi
  csr_chains "$suffix$kubelet_why" "$resource"
}
