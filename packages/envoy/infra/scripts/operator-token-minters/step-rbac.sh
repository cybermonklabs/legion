# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/step-rbac.sh: the step "live: RBAC" on the operator's cluster. Sourced by
# operator-token-minters.sh, whose header says what each step checks.
# --- live: RBAC on the operator's cluster ---
# Every ServiceAccount outside the system namespaces is a principal, as on every other cluster of
# the pool: a CI runner's ServiceAccount in a namespace no agent uses can still run a pod as the
# operator. The agent namespaces name the groups also reviewed alone, and must hold a ServiceAccount.
step="live: RBAC on $cluster_name"
RBAC_OK=false
# The cluster's label in every finding, credit and residual here, and in its UID map:
# <project>/<location>/<name>, as every other cluster of the pool is labelled
# (step-workload-identity.sh, operator_res in output.sh). The location is --location, which live:
# clusters requires to be the project's list's own for this name, or the list's when --location is
# not given; so one name in two locations is two labels.
op_res="$(operator_res)"
# The ServiceAccounts' list is read three times below (the guarded pairs' token Secrets, each
# account's record, and uid_map's UID map), each read its own program's text. One jq holds the list
# to is_list and prints the three as PART_JQ's parts (SA_PARTS); when it did not run whole, is_list
# runs alone, and so does each read whose part failed, at its place, each printing its own error.
# shellcheck disable=SC2016 # jq programs, whose $p, $ns and $ARGS are jq's
sa_secrets_jq='.items[] | select(("\(.metadata.namespace)/\(.metadata.name)") as $p | any($ARGS.positional[]; . == $p))
    | .metadata.namespace as $ns | .secrets | .[]? | .name? | select(type == "string" and length > 0) | [$ns, .] | @tsv'
sa_rec_jq='.items[] | [.metadata.namespace, .metadata.name, (.metadata.annotations["iam.gke.io/gcp-service-account"] // "")] | rec'
SA_PARTS=() sa_st=0
if [ "$OPERATOR_FOUND" != true ]; then
  unknown "$step" "the operator's cluster could not be found (live: clusters)"
elif [ "${#AGENT_NAMESPACES[@]}" -eq 0 ]; then
  unknown "$step" "no --agent-namespace: the namespaces whose ServiceAccounts agents run as are not named"
elif ! kube_for "$CLUSTER" "$OPERATOR_LOCATION" "$PROJECT"; then
  unknown "$step" "$KUBE_ERROR"
elif ! kubectl --kubeconfig "$KUBE" get serviceaccounts --all-namespaces -o json >"$WORK/serviceaccounts.json" 2>"$WORK/serviceaccounts.err"; then
  unknown "$step" "the API server refused the ServiceAccounts' list (it needs list on serviceaccounts, container.serviceAccounts.list on GKE): $(first_line "$WORK/serviceaccounts.err")"
elif { jq -r -s --arg r "$op_res" "$PART_JQ$JQ_REC$LIST_JQ"'
    list_merged(
      part('"$sa_secrets_jq"'), part('"$sa_rec_jq"'), part('"$UID_MAP_JQ"')
    )' "$WORK/serviceaccounts.json" --args "${GUARDED[@]}" >"$WORK/sa-parts.out"; } 2>"$WORK/serviceaccounts.err" || sa_st=$?
  [ "$sa_st" -ne "$MERGED_OK" ] && ! is_list "$WORK/serviceaccounts.json" "$WORK/serviceaccounts.err"; then
  unknown "$step" "the API server's list of ServiceAccounts could not be read: $(first_line "$WORK/serviceaccounts.err")"
else
  [ "$sa_st" -ne "$MERGED_OK" ] || mapfile -t SA_PARTS <"$WORK/sa-parts.out"
  mark
  # Every guarded pair's rights and the other clusters' guard rights, each right once: where both
  # list one, the full list's label stays (RIGHTS_DB_GUARD, which the startup jq of broker-fence.sh
  # joins from the check's own values, so no join here can refuse it); and the custom resources' and
  # the admission resources' rights, from this cluster's discovery. The discovery's rights are joined
  # once, after admission_power: custom_rights and admission_rights hold theirs to one array, so of
  # the three only POWER_RIGHTS can be refused, and nothing before that join reads rights.
  rights="$RIGHTS_DB_GUARD"
  custom_rights "$KUBE" plain || unknown "$step" "$CUSTOM_ERROR"
  admission_rights "$KUBE" || unknown "$step" "$ADMISSION_ERROR"
  # Admission power outside the admission objects: webhook backends, policy engines' resources and
  # admission policies' parameters (admission-backends.sh), and the workload allowlists of Autopilot,
  # which the operator's cluster must be.
  admission_power "$KUBE" "$step" autopilot
  join_rights rights "$rights" "$CUSTOM_RIGHTS" "$ADMISSION_RIGHTS" "$POWER_RIGHTS"
  # Each guarded pair's token Secret, by name (a review that names no Secret is refused for a get
  # limited to the name): each the Secret renders declare (SECRET_RIGHTS, code: Secrets), and each a
  # guarded pair's ServiceAccount lists in its `secrets` in the list just read, so the cluster's own
  # word on which Secrets hold its token is read beside the renders'; neither reads a Secret. The
  # broker's pod fence holds those in its namespace as the broker's (broker-fence.sh). jq writes
  # TOKEN_RIGHTS's one line to a file the shell reads, so no subshell starts.
  if part_at SA_PARTS 0; then
    part_lines SA_PARTS >"$WORK/token-secrets.tsv"
  else
    jq -r "$sa_secrets_jq" "$WORK/serviceaccounts.json" --args "${GUARDED[@]}" >"$WORK/token-secrets.tsv"
  fi
  printf '%s' "$SECRET_RIGHTS" >"$WORK/secret-rights.json"
  jq -R -s -c -L "$LIB" --slurpfile declared "$WORK/secret-rights.json" 'include "rec";
    [$declared[0][], ([split("\n")[] | select(length > 0) | split("\t") | {ns: .[0], n: .[1]}] | unique[]
      | {verb: "get", group: "", resource: "secrets", sub: "", ns: .ns, name: .n, label: "get secrets \(.n) in \(.ns)"}
      | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))})] | once_by_key' \
    "$WORK/token-secrets.tsv" >"$WORK/token-rights.json"
  IFS= read -r TOKEN_RIGHTS <"$WORK/token-rights.json" || true
  # The broker's pod fence (broker-fence.sh), read once the admission discovery, the webhooks'
  # backends and the guarded pairs' token Secrets (TOKEN_RIGHTS) are: while it is credited
  # (FENCE_CREDITED), this cluster's reviews judge what it refuses as credits, and who can delete it
  # is asked beside who can write it (FENCE_WRITE_RIGHTS, joined with the token Secrets' rights and
  # the binding rights below).
  fence_live "$KUBE" "$step"
  if part_at SA_PARTS 1; then
    part_lines SA_PARTS >"$WORK/serviceaccounts.rec"
  else
    jq -r "$JQ_REC$sa_rec_jq" "$WORK/serviceaccounts.json" >"$WORK/serviceaccounts.rec"
  fi
  # The cluster's ServiceAccounts by UID, for a member by UID that the minters' follow meets.
  if part_at SA_PARTS 2; then
    part_lines SA_PARTS >>"$WORK/uids.tsv"
  else
    uid_map "$WORK/serviceaccounts.json" "$op_res"
  fi
  printf '%s\n%s\n' "$WITNESS_RECORD" "$ANONYMOUS_RECORD" >"$WORK/principals.rec"
  declare -A seen_accounts=() pattern_matched=()
  accounts=0 agents=0
  while IFS="$US" read -r -u 3 ns name bound; do
    if system_namespace "$ns"; then
      sa_record "$ns" "$name" seed: >>"$WORK/principals.rec"
      continue
    fi
    accounts=$((accounts + 1))
    sa_record "$ns" "$name" >>"$WORK/principals.rec"
    is_agent=false
    for pattern in "${AGENT_NAMESPACES[@]}"; do
      # shellcheck disable=SC2053 # the pattern is a glob on purpose: legion-*-sessions
      if [[ "$ns" == $pattern ]]; then
        is_agent=true
        pattern_matched[$pattern]=1
      fi
    done
    [ "$is_agent" != true ] || agents=$((agents + 1))
    # The Google service account a ServiceAccount is bound to acts as a User of its email; the
    # operator's own is allowed, as k8s_subject says.
    if [ -n "$bound" ]; then
      k8s_subject User "" "$bound"
      [ "$SUBJECT_OK" = true ] || seen_accounts[$bound]=1
    fi
  done 3<"$WORK/serviceaccounts.rec"
  [ "$agents" -gt 0 ] ||
    unknown "$step" "the cluster lists no ServiceAccount in the agent namespaces (${AGENT_NAMESPACES[*]}), so no agent's principal is among those reviewed"
  # Each pattern alone: a mistyped one (legion-*-session) drops its namespaces while the others match.
  for pattern in "${AGENT_NAMESPACES[@]}"; do
    [ -n "${pattern_matched[$pattern]:-}" ] ||
      unknown "$step" "--agent-namespace $pattern matches no namespace that holds a ServiceAccount, so the agents it was to name are not reviewed as agents"
  done
  sort_keys seen_accounts
  while IFS= read -r bound && [ -n "$bound" ]; do
    printf 'serviceAccount:%s\x1f%s\x1fsystem:authenticated\n' "$bound" "$bound" >>"$WORK/principals.rec"
  done <<<"$SORTED_KEYS"
  bound_subjects "$KUBE" || unknown "$step" "$BOUND_ERROR"
  namespace_groups
  # Groups that are not Kubernetes' own, judged by where this cluster takes its groups from, and
  # every binding of system:masters but the bootstrap one.
  groups_verdict "$step" "${GROUPS_CONFIG["$PROJECT/$OPERATOR_LOCATION/$CLUSTER"]:-unknown:the cluster list gave no authenticatorGroupsConfig}"
  settings_verdict "$step" "${CLUSTER_SETTINGS["$PROJECT/$OPERATOR_LOCATION/$CLUSTER"]:-}"
  # GKE Standard runs a privileged or hostPath pod, which Autopilot refuses: such a pod on the
  # operator's node reads the kubelet's credentials and every ServiceAccount token on the node, the
  # operator's included, by a path no review here sees.
  [ "${AUTOPILOT["$PROJECT/$OPERATOR_LOCATION/$CLUSTER"]:-}" = true ] ||
    unknown "$step" "the cluster is GKE Standard, not Autopilot, so a privileged or hostPath pod on the operator's node can read the kubelet's credentials and the operator's ServiceAccount token there, a node escape no RBAC review here sees"
  masters_bindings "$step" "" "$op_res"
  # A right a role limits to a resource by name never answers a review that names nothing, so
  # those are read rather than reviewed: live_named below reads the cluster's own Roles and
  # ClusterRoles for each rule whose resourceNames limit one of the rights reviewed, and names the
  # subject the binding gives it. So each right is asked without a name, in each namespace where
  # it matters: the guarded namespaces and cluster-wide (RIGHTS_TABLE and the rights joined above),
  # and, for the writes of a binding or a role, each namespace that holds a RoleBinding
  # (binding_rights), where binding a role grants what it holds there, that namespace's Secrets
  # among them. The review finds a grant of any authorizer that names no resource, and GKE's IAM
  # authorizer grants a verb on a resource, never on one resource's name.
  binding_rights || unknown "$step" "$BINDING_ERROR"
  join_rights rights "$rights" "$TOKEN_RIGHTS" ${FENCE_CREDITED:+"$FENCE_WRITE_RIGHTS"} "$BINDING_RIGHTS"
  # Every cluster has default/default, so a list that holds no ServiceAccount outside the system
  # namespaces is not the cluster's whole list.
  [ "$accounts" -gt 0 ] ||
    unknown "$step" "the cluster lists no ServiceAccount outside its system namespaces, though every cluster has default/default, so its list cannot be read as whole"
  if [ "$((accounts + ${#seen_accounts[@]} + BOUND))" -eq 0 ]; then
    unknown "$step" "the cluster lists no ServiceAccount outside its system namespaces and no binding subject, so there is no principal to review"
  elif ! review "$KUBE" "$WORK/principals.rec" "$rights" "$FENCE_CREDITED"; then
    unknown "$step" "$REVIEW_ERROR"
  elif judge_reviews "$step" "" "$op_res"; then
    RBAC_OK=true
    live_named "$KUBE" "$step" "" "$op_res" "$rights" "$FENCE_CREDITED"
    csr_chains "" "$op_res"
    follow_becomes "$KUBE" "$step" "" "$op_res" "$FENCE_CREDITED"
    remember_cluster "$KUBE" "$step" "" "$op_res" "$FENCE_CREDITED"
    if unchanged; then
      credits=$((${#CREDITS[@]} - MARK_C)) credits_text=""
      [ "$credits" -eq 0 ] || credits_text=" but $credits grants whose use on the broker's pods its pod fence refuses"
      pass "$step" "$((accounts + ${#seen_accounts[@]} + GROUPS_ADDED + BOUND + 1)) principals ($accounts ServiceAccounts outside the system namespaces, $agents of them in the agent namespaces, ${#seen_accounts[@]} Google service accounts, $GROUPS_ADDED of Kubernetes' own groups, $BOUND binding subjects, and anyone unauthenticated), $(jq length <<<"$rights") rights each reviewed, and every rule of the cluster's roles that limits one of them by name read: none allowed$credits_text"
    fi
  fi
fi
# The code step's grants the declared fence refuses, now that the cluster's fence was read or not.
fence_settle
