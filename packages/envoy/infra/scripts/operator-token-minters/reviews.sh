# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
REVIEW_WORKERS="${REVIEW_WORKERS:-10}"
review_workers() {
  local seats
  WORKERS=1
  [[ "$REVIEW_WORKERS" =~ ^[1-9][0-9]{0,3}$ ]] || {
    REVIEW_ERROR="REVIEW_WORKERS is not a whole number from 1 to 9999, so the reviews were not asked"
    return 1
  }
  seats="$(kubectl --kubeconfig "$1" get --raw /metrics 2>/dev/null |
    awk '$1 == "apiserver_flowcontrol_nominal_limit_seats{priority_level=\"global-default\"}" { print $2; exit }')" || true
  [[ "$seats" =~ ^[1-9][0-9]{0,5}$ ]] || return 0
  WORKERS=$((seats < REVIEW_WORKERS ? seats : REVIEW_WORKERS))
}
review() {
  local chunks chunk refused="" pids=() principals=0 line
  REVIEW_ERROR=""
  principals_json "$2" >"$WORK/review-principals.json"
  printf '%s' "$3" >"$WORK/review-rights.json"
  review_workers "$1" || return 1
  while ((principals < WORKERS)) && { IFS= read -r line || [ -n "$line" ]; }; do
    [ -z "$line" ] || principals=$((principals + 1))
  done <"$2"
  chunks=$((principals < WORKERS ? principals : WORKERS))
  [ "$chunks" -ge 1 ] || chunks=1
  rm -f "$WORK"/review-in-*.json "$WORK"/review-out-*.json "$WORK"/review-err-*
  for ((chunk = 0; chunk < chunks; chunk++)); do
    if ! jq -n -c --slurpfile principals "$WORK/review-principals.json" --slurpfile rights "$WORK/review-rights.json" \
      --argjson chunk "$chunk" --argjson chunks "$chunks" -L "$LIB" \
      -f "$LIB/review-request.jq" >"$WORK/review-in-$chunk.json" 2>"$WORK/review.err"; then
      REVIEW_ERROR="this script could not build the reviews: $(first_line "$WORK/review.err")"
      return 1
    fi
  done
  for ((chunk = 0; chunk < chunks; chunk++)); do
    kubectl --kubeconfig "$1" create -f - -o json <"$WORK/review-in-$chunk.json" \
      >"$WORK/review-out-$chunk.json" 2>"$WORK/review-err-$chunk" &
    pids[chunk]=$!
  done
  for ((chunk = 0; chunk < chunks; chunk++)); do
    wait "${pids[chunk]}" || [ -n "$refused" ] || refused=$chunk
  done
  if [ -n "$refused" ]; then
    REVIEW_ERROR="the API server refused the review (it needs create on subjectaccessreviews, container.subjectAccessReviews.create on GKE): $(first_line "$WORK/review-err-$refused")"
    return 1
  fi
  : >"$WORK/review.json"
  for ((chunk = 0; chunk < chunks; chunk++)); do cat "$WORK/review-out-$chunk.json" >>"$WORK/review.json"; done
  if ! jq -r -s --slurpfile principals "$WORK/review-principals.json" --slurpfile rights "$WORK/review-rights.json" \
    --argjson fence "${4:-null}" -L "$LIB" -f "$LIB/review-answer.jq" "$WORK/review.json" >"$WORK/review.rec" 2>"$WORK/review.err"; then
    REVIEW_ERROR="the API server's answer to the reviews could not be read: $(first_line "$WORK/review.err")"
    return 1
  fi
  local what answered asked documents
  IFS="$US" read -r what answered asked documents <"$WORK/review.rec" || true
  if [ "$what" = short ]; then
    REVIEW_ERROR="the API server answered $answered of the $asked reviews asked, in $documents documents"
    return 1
  fi
}
witness_held() {
  WITNESS_ERROR=""
  awk -F"$US" '$1 == "witness" { n++; if ($3 != "allowed") refused = 1 } END { exit !(n > 0 && !refused) }' "$WORK/review.rec" && return 0
  WITNESS_ERROR="the witness review, the cluster-admin binding's group system:masters, was not allowed, so a refusal from this API server proves nothing"
  return 1
}
principals_json() {
  jq -R -s -c '[split("\n")[] | select(length > 0) | split("\u001f")
    | {principal: .[0], user: .[1], groups: (.[2] | split(",") | map(select(length > 0)))}]' "$1"
}
WITNESS_RECORD=$'witness\x1f\x1fsystem:masters'
ANONYMOUS_RECORD=$'user:system:anonymous\x1fsystem:anonymous\x1fsystem:unauthenticated'
sa_record() {
  printf '%ssystem:serviceaccount:%s:%s\x1fsystem:serviceaccount:%s:%s\x1fsystem:serviceaccounts,system:serviceaccounts:%s,system:authenticated\n' \
    "${3:-}" "$1" "$2" "$1" "$2" "$1"
}
declare -A FOUND_SAS=()
keep_least() {
  local -n least_of="$1"
  local LC_ALL=C
  [ -n "${least_of[$2]+set}" ] && [[ ! "$3" < "${least_of[$2]}" ]] || least_of[$2]="$3"
}
sa_key() {
  SA_KEY=""
  [[ "${1#seed:}" =~ ^system:serviceaccount:([^:]+):([^:]+)$ ]] || return 1
  SA_KEY="${BASH_REMATCH[1]}:${BASH_REMATCH[2]}"
}
declare -A RESIDUAL_SAS=()
keep_sa() {
  sa_key "$2" || return 0
  if [ "$1" = found ]; then
    unset "RESIDUAL_SAS[$SA_KEY]"
    keep_least FOUND_SAS "$SA_KEY" "$3"
  elif [ -z "${FOUND_SAS[$SA_KEY]:-}" ]; then
    keep_least RESIDUAL_SAS "$SA_KEY" "$3"
  fi
}
found_sa() { keep_sa found "$1" "$2"; }
residual_sa() { keep_sa residual "$1" "$2"; }
declare -A CSR_CREATE_OF=() CSR_APPROVAL_OF=() CSR_SIGNERS_OF=() CSR_WHY_OF=()
csr_reset() { CSR_CREATE_OF=() CSR_APPROVAL_OF=() CSR_SIGNERS_OF=() CSR_WHY_OF=(); }
csr_part() {
  local label="$2" names
  case "$label" in
    "$CSR_CREATE") CSR_CREATE_OF[$1]=1 ;;
    *" certificatesigningrequests/approval.certificates.k8s.io "*)
      names="${label#* certificatesigningrequests/approval.certificates.k8s.io }"
      if [ "$names" = cluster-wide ]; then names=""; else names=" ${names% cluster-wide}"; fi
      CSR_APPROVAL_OF[$1]="${CSR_APPROVAL_OF[$1]:+${CSR_APPROVAL_OF[$1]}$'\n'}${label%% *} certificatesigningrequests/approval$names"
      keep_least CSR_WHY_OF "$1" "$3"
      ;;
    "$CSR_ANY_SIGNER") CSR_SIGNERS_OF[$1]="of any name" ;;
    "$CSR_SIGNER_PREFIX"*)
      names="${label#"$CSR_SIGNER_PREFIX"}" names="${names% cluster-wide}"
      [ "${CSR_SIGNERS_OF[$1]:-}" = "of any name" ] || CSR_SIGNERS_OF[$1]="${CSR_SIGNERS_OF[$1]:+${CSR_SIGNERS_OF[$1]}$'\n'}$names"
      ;;
    *) return 1 ;;
  esac
}
sorted_join() {
  local joined="" line
  while IFS= read -r line; do joined="${joined:+$joined$1}$line"; done < <(printf '%s\n' "$2" | LC_ALL=C sort -u)
  printf '%s' "$joined"
}
csr_chains() {
  local principal chain
  sort_keys CSR_APPROVAL_OF
  while IFS= read -r -u 3 principal && [ -n "$principal" ]; do
    [ -n "${CSR_SIGNERS_OF[$principal]:-}" ] || continue
    chain="${CSR_CREATE_OF[$principal]:+create certificatesigningrequests, }$(sorted_join ', ' "${CSR_APPROVAL_OF[$principal]}") and approve signers $(sorted_join ' and ' "${CSR_SIGNERS_OF[$principal]}") cluster-wide, so it can have the cluster sign it a client certificate for a user, group or node it names"
    found_sa "$principal" "$chain"
    [[ "$principal" == seed:* ]] || finding "$principal" "$chain$1" "$chain" "$2" "$chain" "${CSR_WHY_OF[$principal]:-}"
  done 3<<<"$SORTED_KEYS"
  csr_reset
}
judge_grant() {
  if [ -n "$6" ]; then
    [ "$7" != residual ] || residual_sa "$1" "$2"
    [[ "$1" == seed:* ]] || credit "$1" "$2$3" "$4" "$5" "$6" "$7"
    return 0
  fi
  found_sa "$1" "$2"
  [[ "$1" == seed:* ]] || finding "$1" "$2$3" "$2" "$4" "$2" "$5"
}
chain_residual() {
  local target
  local -n followed_as="$3"
  [ -z "$1" ] && [ -n "$2" ] || return 1
  for target in $2; do
    [ "${followed_as[$target]:-}" = residual ] || return 1
  done
}
judge_chain() {
  if chain_residual "$6" "$8" "$9"; then
    residual_sa "$1" "$2"
    [[ "$1" == seed:* ]] || residual_allowance "$1" "$2$3" "$4" "$5"
  else
    judge_grant "$1" "$2" "$3" "$4" "$5" "$6" "$7"
  fi
}
judge_reviews() {
  local principal label verdict error reason policy residual status=0
  FOUND_SAS=() RESIDUAL_SAS=()
  csr_reset
  awk -F"$US" '$1 != "witness" && ($3 == "allowed" || $3 == "error")' "$WORK/review.rec" \
    >"$WORK/review-judged.rec" 2>"$WORK/review-judged.err" || status=$?
  if [ "$status" -ne 0 ]; then
    unknown "$1" "the reviews to judge could not be picked out of the API server's answer (awk exited $status), so none is judged$([ ! -s "$WORK/review-judged.err" ] || printf ': %s' "$(first_line "$WORK/review-judged.err")")"
    return 1
  fi
  while IFS="$US" read -r -u 4 principal label verdict error reason policy residual; do
    case "$verdict" in
      allowed)
        ! csr_part "$principal" "$label" "$reason" || continue
        judge_grant "$principal" "$label" "$2" "$3" "$reason" "$policy" "$residual"
        ;;
      error) unknown "$1" "the review of $principal for $label ended in an evaluation error, so its refusal proves nothing: $error" ;;
    esac
  done 4<"$WORK/review-judged.rec"
  witness_held || { unknown "$1" "$WITNESS_ERROR"; return 1; }
}
named_principal() {
  local ns="$2" name="$3"
  NAMED_PRINCIPAL=""
  case "$1:$name" in
    ServiceAccount:*) ;;
    User:system:serviceaccount:*:*)
      name="${name#system:serviceaccount:}"
      ns="${name%%:*}" name="${name#*:}"
      ;;
    *) ns="" ;;
  esac
  if [ -n "$ns" ] && system_namespace "$ns"; then
    NAMED_PRINCIPAL="seed:system:serviceaccount:$ns:$name"
    return 0
  fi
  k8s_subject "$1" "$2" "$3"
  [ "$SUBJECT_OK" = true ] || NAMED_PRINCIPAL="$SUBJECT"
}
follow_becomes() {
  local kube="$1" step="$2" suffix="$3" resource="$4" fence="${5:-}" round sa rights label targets principal verdict error reason who why
  local what id detail kind ns name policy residual
  local -A followed=() targets_of=() targets_why=()
  for ((round = 0; round < 5; round++)); do
    : >"$WORK/become.tsv"
    sort_keys FOUND_SAS
    while IFS= read -r sa && [ -n "$sa" ]; do
      [ "${followed[$sa]:-}" != found ] || continue
      followed[$sa]=found
      printf '%s\t%s\t%s\n' "${sa%%:*}" "${sa#*:}" "${FOUND_SAS[$sa]}" >>"$WORK/become.tsv"
    done <<<"$SORTED_KEYS"
    sort_keys RESIDUAL_SAS
    while IFS= read -r sa && [ -n "$sa" ]; do
      [ -z "${followed[$sa]:-}" ] || continue
      followed[$sa]=residual
      printf '%s\t%s\t%s\n' "${sa%%:*}" "${sa#*:}" "${RESIDUAL_SAS[$sa]}" >>"$WORK/become.tsv"
    done <<<"$SORTED_KEYS"
    [ -s "$WORK/become.tsv" ] || return 0
    rights="$(jq -R -s -c -L "$LIB" --argjson table "$TABLE_JSON" --rawfile names "$WORK/api-resources" -f "$LIB/become-rights.jq" "$WORK/become.tsv")"
    targets_of=() targets_why=()
    if { jq -r '(.[] | [.label, .why, (.targets | join(" "))] | @tsv), "DONE"' <<<"$rights" >"$WORK/become-tables.tsv"; } 2>/dev/null &&
      [ -s "$WORK/become-tables.tsv" ]; then
      while IFS=$'\t' read -r label why targets; do
        [ "$label" != DONE ] || break
        targets_of[$label]="$targets"
        targets_why[$why]="$targets"
      done <"$WORK/become-tables.tsv"
    else
      while IFS=$'\t' read -r label targets; do targets_of[$label]="$targets"; done < <(jq -r '.[] | [.label, (.targets | join(" "))] | @tsv' <<<"$rights")
      while IFS=$'\t' read -r why targets; do targets_why[$why]="$targets"; done < <(jq -r '.[] | [.why, (.targets | join(" "))] | @tsv' <<<"$rights")
    fi
    if ! review "$kube" "$WORK/principals.rec" "$rights" "$fence"; then
      unknown "$step" "$REVIEW_ERROR"
      return 0
    fi
    while IFS="$US" read -r -u 4 principal label verdict error reason policy residual; do
      [ "$principal" != witness ] || continue
      case "$verdict" in
        allowed)
          who="${principal#seed:}"
          who="${who#system:serviceaccount:}"
          [ "${targets_of[$label]:-}" != "$who" ] || continue
          judge_chain "$principal" "$label" "$suffix" "$resource" "$reason" "$policy" "$residual" "${targets_of[$label]:-}" followed
          ;;
        error) unknown "$step" "the review of $principal for $label ended in an evaluation error, so its refusal proves nothing: $error" ;;
      esac
    done 4<"$WORK/review.rec"
    witness_held || { unknown "$step" "$WITNESS_ERROR"; return 0; }
    [ "${ROLES_OK:-false}" = true ] || continue
    if ! named_grants "$rights" "$WORK/become-named.rec" "$fence"; then
      unknown "$step" "the live roles could not be read for who can become a found ServiceAccount by a right limited by name: $(first_line "$WORK/become-named.rec.err")"
      continue
    fi
    while IFS="$US" read -r -u 6 what id detail kind ns name policy residual; do
      [ "$what" = grant ] || continue
      named_principal "$kind" "$ns" "$name"
      [ -n "$NAMED_PRINCIPAL" ] || continue
      targets=""
      for why in "${!targets_why[@]}"; do
        [[ "$detail" != *", $why" ]] || { targets="${targets_why[$why]}"; break; }
      done
      who="${NAMED_PRINCIPAL#seed:}"
      [ "$targets" != "${who#system:serviceaccount:}" ] || continue
      judge_chain "$NAMED_PRINCIPAL" "$detail" "$suffix" "$resource" "RBAC: $id limits it by name" "$policy" "$residual" "$targets" followed
    done 6<"$WORK/become-named.rec"
  done
  for sa in ${FOUND_SAS[@]+"${!FOUND_SAS[@]}"}; do
    [ "${followed[$sa]:-}" = found ] ||
      unknown "$step" "who can become a ServiceAccount with a finding is followed 5 steps; system:serviceaccount:$sa, found in the fifth, is not followed further"
  done
  for sa in ${RESIDUAL_SAS[@]+"${!RESIDUAL_SAS[@]}"}; do
    [ -n "${followed[$sa]:-}" ] ||
      unknown "$step" "who can become a ServiceAccount that reaches the broker's pod fence's residual is followed 5 steps; system:serviceaccount:$sa, found in the fifth, is not followed further"
  done
}
REMEMBERED=()
remember_cluster() {
  local n="${#REMEMBERED[@]}" file kept=("$WORK/principals.rec")
  mkdir "$WORK/remembered-$n"
  for file in api-resources bindings.json roles.json; do
    if [ -e "$WORK/$file" ]; then kept+=("$WORK/$file"); else : >"$WORK/remembered-$n/$file"; fi
  done
  cp "${kept[@]}" "$WORK/remembered-$n/"
  REMEMBERED+=("$1$US$2$US$3$US$4$US${ROLES_OK:-false}$US${5:-}")
}
: >"$WORK/uids.tsv"
# shellcheck disable=SC2016 # a jq program, whose $r is jq's
UID_MAP_JQ='.items[] | .metadata | select((.uid | type) == "string" and .uid != "")
    | [.uid, $r, (.namespace // ""), (.name // "")] | @tsv'
uid_map() {
  jq -r --arg r "$2" "$UID_MAP_JQ" "$1" >>"$WORK/uids.tsv"
}
follow_members() {
  local n kube step suffix resource fence member label
  for ((n = 0; n < ${#REMEMBERED[@]}; n++)); do
    IFS="$US" read -r kube step suffix resource ROLES_OK fence <<<"${REMEMBERED[$n]}"
    cp "$WORK/remembered-$n/"{principals.rec,api-resources,bindings.json,roles.json} "$WORK/"
    FOUND_SAS=() RESIDUAL_SAS=()
    while IFS=$'\t' read -r member label; do found_sa "system:serviceaccount:$member" "$label"; done < <(member_keys "$1" "$resource")
    while IFS=$'\t' read -r member label; do residual_sa "system:serviceaccount:$member" "$label"; done < <(member_keys "$2" "$resource")
    follow_becomes "$kube" "$step" "$suffix" "$resource" "$fence"
  done
}
member_keys() {
  jq -r --arg r "$2" 'to_entries[] | (.key | split("|")) as $k
    | if ($k | length) == 1 then [$k[0], .value] elif $k[0] == $r then [$k[1], .value] else empty end | @tsv' <<<"$1"
}
custom_rights() {
  local built
  CUSTOM_ERROR=""
  if ! kubectl --kubeconfig "$1" api-resources --namespaced=true --verbs=create -o name >"$WORK/api-resources" 2>"$WORK/api-resources.err"; then
    CUSTOM_ERROR="the API server's discovery of namespaced resources could not be read whole, so create, update and patch of a custom resource it leaves out are not reviewed: $(first_line "$WORK/api-resources.err")"
  fi
  CUSTOM_RIGHTS='[]'
  if jq -R -s -c -L "$LIB" --rawfile names "$WORK/api-resources" --arg style "$2" -f "$LIB/custom-rights.jq" \
    <<<"$GUARDED_LINES" >"$WORK/custom-rights.json" 2>"$WORK/custom-rights.err" && read_rights "$WORK/custom-rights.json" built; then
    CUSTOM_RIGHTS="$built"
  else
    CUSTOM_ERROR="${CUSTOM_ERROR:+$CUSTOM_ERROR; and }the rights on the custom resources could not be built, so none is reviewed: $(first_line "$WORK/custom-rights.err")"
  fi
  [ -z "$CUSTOM_ERROR" ]
}
admission_rights() {
  local missing="" resource built line always
  local -A listed=()
  ADMISSION_ERROR=""
  if ! kubectl --kubeconfig "$1" api-resources --api-group=admissionregistration.k8s.io -o name >"$WORK/admission-resources" 2>"$WORK/admission-resources.err"; then
    ADMISSION_ERROR="the API server's discovery of admissionregistration.k8s.io could not be read, so a webhook or admission policy it serves beside the two webhook configurations is not reviewed: $(first_line "$WORK/admission-resources.err")"
  else
    while IFS= read -r line || [ -n "$line" ]; do
      [ -z "$line" ] || listed[$line]=1
    done <"$WORK/admission-resources"
    for resource in "${ADMISSION_ALWAYS[@]}"; do
      [ -n "${listed[$resource.admissionregistration.k8s.io]:-}" ] || missing="${missing:+$missing, }$resource.admissionregistration.k8s.io"
    done
    [ -z "$missing" ] ||
      ADMISSION_ERROR="the API server's discovery of admissionregistration.k8s.io lists no $missing, which every API server serves, so its list is not whole"
  fi
  ADMISSION_RIGHTS='[]'
  printf -v always '%s.admissionregistration.k8s.io\n' "${ADMISSION_ALWAYS[@]}"
  if jq -n -c --rawfile discovery "$WORK/admission-resources" --arg always "$always" '$discovery + $always
    | [split("\n")[] | select(endswith(".admissionregistration.k8s.io")) | rtrimstr(".admissionregistration.k8s.io")] | unique
    | [.[] as $res | ("create", "update", "patch")
       | {verb: ., group: "admissionregistration.k8s.io", resource: $res, sub: "", ns: "", name: "",
          label: "\(.) \($res).admissionregistration.k8s.io cluster-wide"}
       | . + {key: ([.verb, .group, .resource, .sub, .ns, .name] | join("|"))}]' >"$WORK/admission-rights.json" 2>"$WORK/admission-rights.err" && read_rights "$WORK/admission-rights.json" built; then
    ADMISSION_RIGHTS="$built"
  else
    ADMISSION_ERROR="${ADMISSION_ERROR:+$ADMISSION_ERROR; and }the rights on the admission resources could not be built, so none is reviewed: $(first_line "$WORK/admission-rights.err")"
  fi
  [ -z "$ADMISSION_ERROR" ]
}
named_grants() {
  printf '[]' >"$WORK/no-rights.json"
  printf '%s' "$1" >"$2.rights.json"
  jq -r -n --slurpfile rights "$WORK/no-rights.json" --slurpfile named_rights "$2.rights.json" --argjson live true \
    --argjson fence "${3:-null}" -L "$LIB" -f "$LIB/code-rbac.jq" "$WORK/bindings.json" "$WORK/roles.json" >"$2" 2>"$2.err"
}
live_named() {
  local what id detail kind ns name policy residual witnesses merged_st=0 witnesses_jq
  ROLES_OK=false
  [ "$BINDINGS_OK" = true ] || return 0
  if ! kubectl --kubeconfig "$1" get roles,clusterroles --all-namespaces -o json >"$WORK/roles.json" 2>"$WORK/roles.err"; then
    unknown "$2" "the API server refused the roles' list (it needs list on roles and clusterroles, container.roles.list and container.clusterRoles.list on GKE), so a right a role limits by name is not read: $(first_line "$WORK/roles.err")"
    return 0
  fi
  witnesses_jq='[(try any(.items[]; .kind == "ClusterRole" and .metadata.name == "cluster-admin"
      and .metadata.labels["kubernetes.io/bootstrapping"] == "rbac-defaults") catch false),
    (try any(.items[]; .kind == "Role" and .metadata.namespace == "kube-system" and .metadata.name == "extension-apiserver-authentication-reader"
      and .metadata.labels["kubernetes.io/bootstrapping"] == "rbac-defaults") catch false)] | map(tostring) | join(" ")'
  { jq -r -s "$LIST_JQ"'list_merged('"$witnesses_jq"$'\n'')' \
    "$WORK/roles.json" >"$WORK/witnesses"; } 2>"$WORK/named.rec.err" || merged_st=$?
  if [ "$merged_st" -eq "$MERGED_OK" ]; then
    IFS= read -r witnesses <"$WORK/witnesses" || witnesses=""
  else
    if ! is_list "$WORK/roles.json" "$WORK/named.rec.err"; then
      unknown "$2" "the API server's list of roles could not be read, so a right a role limits by name is not read: $(first_line "$WORK/named.rec.err")"
      return 0
    fi
    jq -r "$witnesses_jq" "$WORK/roles.json" >"$WORK/witnesses" 2>/dev/null &&
      IFS= read -r witnesses <"$WORK/witnesses" || witnesses=""
  fi
  if [ "${witnesses% *}" != true ]; then
    unknown "$2" "the API server's list of roles holds no bootstrap ClusterRole cluster-admin (labelled kubernetes.io/bootstrapping=rbac-defaults), which every cluster has, so it is not whole and a right a role limits by name is not read"
    return 0
  fi
  if [ "${witnesses#* }" != true ]; then
    unknown "$2" "the API server's list of roles holds no bootstrap Role kube-system/extension-apiserver-authentication-reader (labelled kubernetes.io/bootstrapping=rbac-defaults), which every cluster has, so its Roles are not whole and a right a Role limits by name is not read"
    return 0
  fi
  if ! named_grants "$5" "$WORK/named.rec" "${6:-}"; then
    unknown "$2" "the API server's list of roles could not be read, so a right a role limits by name is not read: $(first_line "$WORK/named.rec.err")"
    return 0
  fi
  ROLES_OK=true
  while IFS="$US" read -r -u 6 what id detail kind ns name policy residual; do
    [ "$what" = grant ] || continue
    named_principal "$kind" "$ns" "$name"
    [ -n "$NAMED_PRINCIPAL" ] || continue
    [[ "$NAMED_PRINCIPAL" == seed:* ]] || ! csr_part "$NAMED_PRINCIPAL" "$detail" "RBAC: $id limits it by name" || continue
    judge_grant "$NAMED_PRINCIPAL" "$detail" "$3" "$4" "RBAC: $id limits it by name" "$policy" "$residual"
  done 6<"$WORK/named.rec"
}
bound_subjects() {
  local kind ns name label admin_witness="" reader_witness="" merged_st=0 bound_jq
  local admin_test='any(.items[]?; .kind == "ClusterRoleBinding" and .metadata.name == "cluster-admin" and .roleRef.kind == "ClusterRole"
      and .roleRef.name == "cluster-admin" and (.metadata.labels // {})["kubernetes.io/bootstrapping"] == "rbac-defaults")'
  local reader_test='any(.items[]?; .kind == "RoleBinding" and .metadata.namespace == "kube-system"
      and .metadata.name == "system::extension-apiserver-authentication-reader"
      and (.metadata.labels // {})["kubernetes.io/bootstrapping"] == "rbac-defaults")'
  local -A held=()
  BOUND=0 BOUND_ERROR="" BINDINGS_OK=false
  if ! kubectl --kubeconfig "$1" get clusterrolebindings,rolebindings --all-namespaces -o json >"$WORK/bindings.json" 2>"$WORK/bindings.err"; then
    BOUND_ERROR="the API server refused the bindings' list (it needs list on clusterrolebindings and rolebindings, container.clusterRoleBindings.list and container.roleBindings.list on GKE): $(first_line "$WORK/bindings.err")"
    return 1
  fi
  # shellcheck disable=SC2016 # a jq program, whose $bns is jq's
  bound_jq="$JQ_REC"'
      ([(try '"$admin_test"' catch false), (try '"$reader_test"' catch false)] | rec),
      ([.items[] | (.metadata.namespace // "") as $bns | .subjects[]?
      | select(.kind == "User" or .kind == "Group" or .kind == "ServiceAccount")
      | [.kind, (if .kind == "ServiceAccount" then (.namespace // $bns) else "" end), .name]] | unique[] | rec)'
  { jq -r -s "$LIST_JQ"'list_merged('"$bound_jq"$'\n'')' \
    "$WORK/bindings.json" >"$WORK/bindings.rec"; } 2>"$WORK/bindings.err" || merged_st=$?
  if [ "$merged_st" -ne "$MERGED_OK" ] && { ! is_list "$WORK/bindings.json" "$WORK/bindings.err" ||
    ! jq -r "$bound_jq" "$WORK/bindings.json" >"$WORK/bindings.rec" 2>"$WORK/bindings.err"; }; then
    BOUND_ERROR="the API server's list of bindings could not be read: $(first_line "$WORK/bindings.err")"
    return 1
  fi
  BINDINGS_OK=true
  while IFS="$US" read -r label _; do held[$label]=1; done <"$WORK/principals.rec"
  {
    IFS="$US" read -r -u 7 admin_witness reader_witness || true
    while IFS="$US" read -r -u 7 kind ns name; do
      if [ "$kind" = Group ]; then
        own_group "$name" || continue
        [ -z "${held[group:$name]:-}" ] || continue
        held[group:$name]=1
        printf 'group:%s\x1f\x1f%s\n' "$name" "$name" >>"$WORK/principals.rec"
        BOUND=$((BOUND + 1))
        continue
      fi
      if [ "$kind" = ServiceAccount ]; then
        [ -z "${held[system:serviceaccount:$ns:$name]:-}" ] && [ -z "${held[seed:system:serviceaccount:$ns:$name]:-}" ] || continue
        held[system:serviceaccount:$ns:$name]=1
        if system_namespace "$ns"; then sa_record "$ns" "$name" seed:; else sa_record "$ns" "$name"; fi >>"$WORK/principals.rec"
        BOUND=$((BOUND + 1))
        continue
      fi
      k8s_subject "$kind" "" "$name"
      [ "$SUBJECT_OK" != true ] || continue
      case "$SUBJECT" in system:serviceaccount:*) continue ;; esac
      [ -z "${held[$SUBJECT]:-}" ] || continue
      held[$SUBJECT]=1
      if [ "$name" = system:anonymous ]; then
        printf '%s\x1f%s\x1fsystem:unauthenticated\n' "$SUBJECT" "$name" >>"$WORK/principals.rec"
      else
        printf '%s\x1f%s\x1fsystem:authenticated\n' "$SUBJECT" "$name" >>"$WORK/principals.rec"
      fi
      BOUND=$((BOUND + 1))
    done
  } 7<"$WORK/bindings.rec"
  if [ "$admin_witness" != true ]; then
    jq -e "$admin_test" "$WORK/bindings.json" >/dev/null || true
    BOUND_ERROR="the bindings' list holds no bootstrap cluster-admin ClusterRoleBinding, which every cluster has, so it is not the cluster's whole list"
    return 1
  fi
  if [ "$reader_witness" != true ]; then
    jq -e "$reader_test" "$WORK/bindings.json" >/dev/null || true
    BOUND_ERROR="the bindings' list holds no bootstrap RoleBinding kube-system/system::extension-apiserver-authentication-reader (labelled kubernetes.io/bootstrapping=rbac-defaults), which every cluster has, so its RoleBindings are not whole and a right given in a namespace outside the guarded ones is not read"
    return 1
  fi
}
namespace_groups() {
  local group
  GROUPS_ADDED=0
  awk -F"$US" '{ have[$1] = 1 }
      match($1, /^system:serviceaccount:[^:]*:/) { want["system:serviceaccounts:" substr($1, 23, RLENGTH - 23)] = 1 }
      END {
        want["system:authenticated"] = 1; want["system:serviceaccounts"] = 1
        for (group in want) if (!(("group:" group) in have)) print group
      }' "$WORK/principals.rec" | sort -u >"$WORK/namespace-groups" || true
  while IFS= read -r group; do
    printf 'group:%s\x1f\x1f%s\n' "$group" "$group" >>"$WORK/principals.rec"
    GROUPS_ADDED=$((GROUPS_ADDED + 1))
  done <"$WORK/namespace-groups"
}
masters_bindings() {
  local id role
  [ "$BINDINGS_OK" = true ] || return 0
  while IFS="$US" read -r -u 7 id role; do
    finding "group:system:masters" "bound by $id to $role$2, so every holder of a system:masters certificate takes it" \
      "$role" "$3" "" "$id"
  done 7< <(jq -r "$JQ_REC"'.items[]?
      | select(any(.subjects[]?; .kind == "Group" and .name == "system:masters"))
      | select((.kind == "ClusterRoleBinding" and .metadata.name == "cluster-admin" and .roleRef.kind == "ClusterRole"
                and .roleRef.name == "cluster-admin" and (.metadata.labels // {})["kubernetes.io/bootstrapping"] == "rbac-defaults") | not)
      | [(if .kind == "RoleBinding" then "RoleBinding \(.metadata.namespace)/\(.metadata.name)" else "ClusterRoleBinding \(.metadata.name)" end),
         "\(.roleRef.kind) \(.roleRef.name)"] | rec' "$WORK/bindings.json")
}
groups_verdict() {
  local step="$1" mode="$2" groups="" users=""
  if [ "$BINDINGS_OK" = true ]; then
    groups="$(jq -r '[.items[]?.subjects[]? | select(.kind == "Group" and ((.name | startswith("system:")) | not)) | .name] | unique | join(", ")' \
      "$WORK/bindings.json")"
    users="$(jq -r '[.items[]?.subjects[]? | select(.kind == "User" and (.name | test("^[^@/:\\s]+@[^@/:\\s]+\\.[^@/:\\s]+$"))
      and ((.name | endswith(".gserviceaccount.com")) | not)) | .name] | unique | join(", ")' "$WORK/bindings.json")"
  fi
  case "$mode" in
    off) ;;
    on:*)
      unknown "$step" "Google Groups for RBAC is on (security group ${mode#on:}), so a Group subject gives its Google group's members its rights, which this check neither lists nor judges (Group subjects bound now: ${groups:-none})"
      ;;
    own)
      [ -z "$groups" ] ||
        unknown "$step" "it takes its users and groups from its own authenticator, not Google, so the Group subjects bound here ($groups) name members this check cannot list"
      [ -z "$users" ] ||
        unknown "$step" "it takes its users from its own authenticator, not Google, so the User subjects bound here that look like emails ($users) are not known to be people"
      ;;
    unknown:*)
      [ -z "$groups" ] ||
        unknown "$step" "whether Google Groups for RBAC is on is unknown (${mode#unknown:}), so the Group subjects bound here ($groups) cannot be judged"
      ;;
  esac
}
settings_verdict() {
  case "$2" in
    unread:*)
      unknown "$1" "whether legacy ABAC or the identity service for GKE is on is unknown (${2#unread:}), so who the cluster authorizes outside RBAC cannot be read"
      return
      ;;
  esac
  case ",$2," in *,abac,*)
    unknown "$1" "legacy ABAC is on, so the cluster authorizes requests by its ABAC policies beside RBAC, which no review here sees" ;;
  esac
  case ",$2," in *,identity,*)
    unknown "$1" "the identity service for GKE is on, so the cluster takes users and groups from an outside identity provider, whose members this check cannot list" ;;
  esac
}
binding_rights() {
  local built
  BINDING_RIGHTS='[]' BINDING_ERROR=""
  [ "$BINDINGS_OK" = true ] || return 0
  if jq -n -c -L "$LIB" -f "$LIB/binding-rights.jq" "$WORK/bindings.json" >"$WORK/binding-rights.json" 2>"$WORK/binding-rights.err" && read_rights "$WORK/binding-rights.json" built; then
    BINDING_RIGHTS="$built"
  else
    BINDING_ERROR="the rights of the namespaces that hold a RoleBinding could not be built, so none is reviewed or read from the cluster's roles: $(first_line "$WORK/binding-rights.err")"
    return 1
  fi
}
IS_LIST_JQ='length == 1 and (.[0] | type) == "object" and (.[0].items | type) == "array"'
MERGED_OK=99
LIST_JQ='def list_merged(f): if '"$IS_LIST_JQ"' then .[0] | f, ("" | halt_error('"$MERGED_OK"')) else empty end;'
PART_JQ='def part(f): try ([f] | (length | tostring), .[]) catch "-";'
part_at() {
  local -n parts_of="$1"
  local part=0 i=0 n="${#parts_of[@]}" count
  while ((i < n)); do
    count="${parts_of[i]}"
    if [ "$part" -eq "$2" ]; then
      [[ "$count" =~ ^[0-9]+$ ]] && ((i + 1 + count <= n)) || return 1
      PART_AT=$((i + 1)) PART_N="$count"
      return 0
    fi
    if [[ "$count" =~ ^[0-9]+$ ]]; then i=$((i + 1 + count)); else i=$((i + 1)); fi
    part=$((part + 1))
  done
  return 1
}
part_lines() {
  local -n lines_of="$1"
  ((PART_N == 0)) || printf '%s\n' "${lines_of[@]:PART_AT:PART_N}"
}
is_list() {
  jq -e -s "$IS_LIST_JQ" "$1" >/dev/null 2>"$2" && return 0
  shape_error "$1" "$2" "one object with a list of items"
}
is_object() {
  jq -e -s 'length == 1 and (.[0] | type) == "object"' "$1" >/dev/null 2>"$2" && return 0
  shape_error "$1" "$2" "one object"
}
shape_error() {
  [ -s "$2" ] && return 1
  if grep -q '[^[:space:]]' "$1" 2>/dev/null; then echo "the answer is JSON, but not $3" >"$2"; else echo "the answer was empty" >"$2"; fi
  return 1
}
with_rights() {
  local rights="$WORK/with-rights.$BASHPID.rights" more="$WORK/with-rights.$BASHPID.more" status=0
  printf '%s' "$1" >"$rights"
  printf '%s' "$2" >"$more"
  jq -n -c -L "$LIB" --slurpfile rights "$rights" --slurpfile more "$more" 'include "rec";
    if is_one_array($rights) and is_one_array($more) then
      $rights[0] + $more[0] | once_by_key
    else "" | halt_error(10) end' 2>"$rights.err" || status=$?
  case "$status" in
    0) return 0 ;;
    2 | 10)
      echo "with_rights takes two JSON arrays, and was given: $(printf '%.60s' "$1"), $(printf '%.60s' "$2")" >&2
      return 1
      ;;
    *)
      printf '%s\n' "$(<"$rights.err")" >&2
      return "$status"
      ;;
  esac
}
