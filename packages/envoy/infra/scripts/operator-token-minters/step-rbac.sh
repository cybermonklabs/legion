# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
step="live: RBAC on $cluster_name"
RBAC_OK=false
# shellcheck disable=SC2016 # jq programs, whose $p, $ns and $ARGS are jq's
sa_secrets_jq='.items[] | select(("\(.metadata.namespace)/\(.metadata.name)") as $p | any($ARGS.positional[]; . == $p))
    | .metadata.namespace as $ns | (.secrets // [])[] | [$ns, .name] | @tsv'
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
elif { jq -r -s --arg r "cluster:$CLUSTER" "$PART_JQ$JQ_REC$LIST_JQ"'
    list_merged(
      part('"$sa_secrets_jq"'), part('"$sa_rec_jq"'), part('"$UID_MAP_JQ"')
    )' "$WORK/serviceaccounts.json" --args "${GUARDED[@]}" >"$WORK/sa-parts.out"; } 2>"$WORK/serviceaccounts.err" || sa_st=$?
  [ "$sa_st" -ne "$MERGED_OK" ] && ! is_list "$WORK/serviceaccounts.json" "$WORK/serviceaccounts.err"; then
  unknown "$step" "the API server's list of ServiceAccounts could not be read: $(first_line "$WORK/serviceaccounts.err")"
else
  [ "$sa_st" -ne "$MERGED_OK" ] || mapfile -t SA_PARTS <"$WORK/sa-parts.out"
  mark
  rights="$RIGHTS_DB_GUARD"
  custom_rights "$KUBE" plain || unknown "$step" "$CUSTOM_ERROR"
  admission_rights "$KUBE" || unknown "$step" "$ADMISSION_ERROR"
  admission_power "$KUBE" "$step" operator
  join_rights rights "$rights" "$CUSTOM_RIGHTS" "$ADMISSION_RIGHTS" "$POWER_RIGHTS"
  : >"$WORK/token-secrets.tsv"
  if part_at SA_PARTS 0; then
    part_lines SA_PARTS >>"$WORK/token-secrets.tsv"
  else
    jq -r "$sa_secrets_jq" "$WORK/serviceaccounts.json" --args "${GUARDED[@]}" >>"$WORK/token-secrets.tsv"
  fi
  declare -A guarded_namespaces=()
  for guarded_ns in "${GUARDED[@]%%/*}"; do [ -z "$guarded_ns" ] || guarded_namespaces[$guarded_ns]=1; done
  sort_keys guarded_namespaces
  while IFS= read -r -u 3 guarded_ns && [ -n "$guarded_ns" ]; do
    if ! kubectl --kubeconfig "$KUBE" get secrets -n "$guarded_ns" --field-selector type=kubernetes.io/service-account-token \
      --server-print=true >"$WORK/token-secret-rows.txt" 2>"$WORK/token-secrets.err"; then
      unknown "$step" "the API server refused the list of token Secrets in $guarded_ns (it needs list on secrets there, container.secrets.list on GKE), so a token Secret no ServiceAccount lists is not asked by name: $(first_line "$WORK/token-secrets.err")"
    elif [ -s "$WORK/token-secret-rows.txt" ] &&
      ! awk 'NR == 1 { exit !(NF == 4 && $1 == "NAME" && $2 == "TYPE" && $3 == "DATA" && $4 == "AGE") }' "$WORK/token-secret-rows.txt"; then
      unknown "$step" "the API server's list of token Secrets in $guarded_ns came without the Table's columns NAME TYPE DATA AGE, so it was not the Table form: a server that cannot make the Table sends the Secrets whole, data included, which kubectl read though it printed none"
    elif ! awk 'NR > 1 { print $1 }' "$WORK/token-secret-rows.txt" >"$WORK/token-secret-names.txt" ||
      grep -qvE '^([a-z0-9]([-.a-z0-9]*[a-z0-9])?)?$' "$WORK/token-secret-names.txt"; then
      unknown "$step" "the API server's list of token Secrets in $guarded_ns holds a row whose first column is no Kubernetes name"
    else
      while IFS= read -r secret_name; do
        [ -z "$secret_name" ] || printf '%s\t%s\n' "$guarded_ns" "$secret_name" >>"$WORK/token-secrets.tsv"
      done <"$WORK/token-secret-names.txt"
    fi
  done 3<<<"$SORTED_KEYS"
  jq -R -s -c '[[split("\n")[] | select(length > 0) | split("\t") | {ns: .[0], n: .[1]}] | unique[]
      | {verb: "get", group: "", resource: "secrets", sub: "", ns: .ns, name: .n, label: "get secrets \(.n) in \(.ns)"}
      | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]' "$WORK/token-secrets.tsv" >"$WORK/token-rights.json"
  IFS= read -r token_rights <"$WORK/token-rights.json" || true
  fence_live "$KUBE" "$step"
  if part_at SA_PARTS 1; then
    part_lines SA_PARTS >"$WORK/serviceaccounts.rec"
  else
    jq -r "$JQ_REC$sa_rec_jq" "$WORK/serviceaccounts.json" >"$WORK/serviceaccounts.rec"
  fi
  if part_at SA_PARTS 2; then
    part_lines SA_PARTS >>"$WORK/uids.tsv"
  else
    uid_map "$WORK/serviceaccounts.json" "cluster:$CLUSTER"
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
    if [ -n "$bound" ]; then
      k8s_subject User "" "$bound"
      [ "$SUBJECT_OK" = true ] || seen_accounts[$bound]=1
    fi
  done 3<"$WORK/serviceaccounts.rec"
  [ "$agents" -gt 0 ] ||
    unknown "$step" "the cluster lists no ServiceAccount in the agent namespaces (${AGENT_NAMESPACES[*]}), so no agent's principal is among those reviewed"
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
  groups_verdict "$step" "${GROUPS_CONFIG["$PROJECT/$OPERATOR_LOCATION/$CLUSTER"]:-unknown:the cluster list gave no authenticatorGroupsConfig}"
  settings_verdict "$step" "${CLUSTER_SETTINGS["$PROJECT/$OPERATOR_LOCATION/$CLUSTER"]:-}"
  [ "${AUTOPILOT["$PROJECT/$OPERATOR_LOCATION/$CLUSTER"]:-}" = true ] ||
    unknown "$step" "the cluster is GKE Standard, not Autopilot, so a privileged or hostPath pod on the operator's node can read the kubelet's credentials and the operator's ServiceAccount token there, a node escape no RBAC review here sees"
  masters_bindings "$step" "" "cluster:$CLUSTER"
  binding_rights || unknown "$step" "$BINDING_ERROR"
  join_rights rights "$rights" "$token_rights" ${FENCE_CREDITED:+"$FENCE_WRITE_RIGHTS"} "$BINDING_RIGHTS"
  [ "$accounts" -gt 0 ] ||
    unknown "$step" "the cluster lists no ServiceAccount outside its system namespaces, though every cluster has default/default, so its list cannot be read as whole"
  if [ "$((accounts + ${#seen_accounts[@]} + BOUND))" -eq 0 ]; then
    unknown "$step" "the cluster lists no ServiceAccount outside its system namespaces and no binding subject, so there is no principal to review"
  elif ! review "$KUBE" "$WORK/principals.rec" "$rights" "$FENCE_CREDITED"; then
    unknown "$step" "$REVIEW_ERROR"
  elif judge_reviews "$step" "" "cluster:$CLUSTER"; then
    RBAC_OK=true
    live_named "$KUBE" "$step" "" "cluster:$CLUSTER" "$rights" "$FENCE_CREDITED"
    csr_chains "" "cluster:$CLUSTER"
    follow_becomes "$KUBE" "$step" "" "cluster:$CLUSTER" "$FENCE_CREDITED"
    remember_cluster "$KUBE" "$step" "" "cluster:$CLUSTER" "$FENCE_CREDITED"
    if unchanged; then
      credits=$((${#CREDITS[@]} - MARK_C)) credits_text=""
      [ "$credits" -eq 0 ] || credits_text=" but $credits grants whose use on the broker's pods its pod fence refuses"
      pass "$step" "$((accounts + ${#seen_accounts[@]} + GROUPS_ADDED + BOUND + 1)) principals ($accounts ServiceAccounts outside the system namespaces, $agents of them in the agent namespaces, ${#seen_accounts[@]} Google service accounts, $GROUPS_ADDED of Kubernetes' own groups, $BOUND binding subjects, and anyone unauthenticated), $(jq length <<<"$rights") rights each reviewed, and every rule of the cluster's roles that limits one of them by name read: none allowed$credits_text"
    fi
  fi
fi
fence_settle
