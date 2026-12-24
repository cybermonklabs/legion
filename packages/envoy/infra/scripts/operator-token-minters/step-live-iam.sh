# shellcheck shell=bash
# shellcheck disable=SC2004,SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order; CHECK_* are associative (checks.sh declares them), which this file alone cannot show
sort_keys OTHER_PROJECTS
while IFS= read -r -u 8 other && [ -n "$other" ]; do
  member_project_iam "$other"
done 8<<<"$SORTED_KEYS"

account_minters() {
  account_project "$2"
  CHECK_STEP[$1]="$3"
  CHECK_RESOURCE[$1]="//iam.googleapis.com/projects/$ACCOUNT_PROJECT/serviceAccounts/$2"
  CHECK_PERMS[$1]="${GSA_PERMISSIONS[*]} iam.serviceAccounts.setIamPolicy"
  [ -z "${4:-}" ] || CHECK_RESIDUAL[$1]="$4"
  scope_of "$ACCOUNT_PROJECT"
  CHECK_SCOPE[$1]="$SCOPE_OF" CHECK_SCOPE_FLAG[$1]="$SCOPE_OF_FLAG" CHECK_SCOPE_ERROR[$1]="$SCOPE_OF_ERROR"
  live_iam "$1"
}
pool_member() {
  local uid
  POOL_MEMBERS=() POOL_UNREAD=""
  [[ "$2" == //iam.googleapis.com/projects/*/serviceAccounts/* ]] || return 1
  POOL_ACCOUNT="${2##*/}"
  if [[ "$1" =~ ^serviceAccount:([^[]+)\.svc\.id\.goog\[([^/]+)/([^]]+)\]$ ]]; then
    [ "${BASH_REMATCH[1]}" = "$POOL_PROJECT" ] || return 1
    POOL_MEMBERS=("${BASH_REMATCH[2]}:${BASH_REMATCH[3]}")
    return 0
  fi
  [[ "$1" =~ $UID_MEMBER_FORM ]] && [ "${BASH_REMATCH[2]}" = "$POOL_PROJECT.svc.id.goog" ] || return 1
  if [ -z "$POOL_NUMBER" ]; then
    POOL_UNREAD="$POOL_NUMBER_ERROR"
    return 0
  fi
  [ "${BASH_REMATCH[1]}" = "$POOL_NUMBER" ] || return 1
  uid="${BASH_REMATCH[3]}"
  mapfile -t POOL_MEMBERS < <(POOL_UID="$uid" awk -F'\t' '($1 "") == (ENVIRON["POOL_UID"] "") { print $2 "|" $3 ":" $4 }' "$WORK/uids.tsv")
  [ "${#POOL_MEMBERS[@]}" -gt 0 ] || POOL_UNREAD="no ServiceAccount that the run listed on the clusters of the pool holds UID $uid"
}
pool_unknown() {
  unknown "${CHECK_STEP[$1]}" "$2 can act as $POOL_ACCOUNT through Workload Identity, and who can become the ServiceAccount it names is not followed: $POOL_UNREAD"
}
cluster_account() {
  case "$1:$2" in serviceAccount:*:cluster:* | serviceAccount:*:membership:*) ;; *) return 1 ;; esac
  CLUSTER_ACCOUNT="${1#serviceAccount:}"
}
declare -A FOUND_CHECKED=() RESIDUAL_CHECKED=() MEMBER_FOLLOWED=() accounts=()
while :; do
  new=false accounts=()
  for entry in ${FINDINGS[@]+"${FINDINGS[@]}"}; do
    tab_read "$entry"; principal="${TAB_FIELDS[0]-}" resource="${TAB_FIELDS[3]-}"
    cluster_account "$principal" "$resource" || continue
    [ -n "${FOUND_CHECKED[$CLUSTER_ACCOUNT]:-}" ] || accounts[$CLUSTER_ACCOUNT]=1
  done
  sort_keys accounts
  while IFS= read -r -u 8 email && [ -n "$email" ]; do
    FOUND_CHECKED[$email]=1 new=true
    account_minters "rbac-account:$email" "$email" "live: minters of $email, which an RBAC finding names"
  done 8<<<"$SORTED_KEYS"
  members='{}'
  for entry in ${FINDINGS[@]+"${FINDINGS[@]}"}; do
    tab_read "$entry"; principal="${TAB_FIELDS[0]-}" resource="${TAB_FIELDS[3]-}"
    pool_member "$principal" "$resource" || continue
    [ -n "${FOUND_CHECKED[$POOL_ACCOUNT]:-}" ] || continue
    [ -z "$POOL_UNREAD" ] || pool_unknown "rbac-account:$POOL_ACCOUNT" "$principal"
    for key in ${POOL_MEMBERS[@]+"${POOL_MEMBERS[@]}"}; do
      [ "${MEMBER_FOLLOWED[$key]:-}" != found ] || continue
      MEMBER_FOLLOWED[$key]=found
      members="$(jq -c --arg k "$key" --arg v "act as $POOL_ACCOUNT through Workload Identity" '. + {($k): $v}' <<<"$members")"
    done
  done
  if [ "$members" != '{}' ]; then
    follow_members "$members" '{}'
    new=true
  fi
  [ "$new" = false ] || continue
  accounts=()
  for entry in ${RESIDUALS[@]+"${RESIDUALS[@]}"}; do
    tab_read "$entry"; principal="${TAB_FIELDS[0]-}" right="${TAB_FIELDS[1]-}" resource="${TAB_FIELDS[2]-}"
    cluster_account "$principal" "$resource" || continue
    [ -z "${FOUND_CHECKED[$CLUSTER_ACCOUNT]:-}" ] && [ -z "${RESIDUAL_CHECKED[$CLUSTER_ACCOUNT]:-}" ] || continue
    keep_least accounts "$CLUSTER_ACCOUNT" "$right"
  done
  sort_keys accounts
  while IFS= read -r -u 8 email && [ -n "$email" ]; do
    RESIDUAL_CHECKED[$email]="${accounts[$email]}" new=true
    account_minters "residual-account:$email" "$email" "live: minters of $email, whose credited grant reaches the broker's pod fence's residual" \
      "serviceAccount:$email, which can ${accounts[$email]}"
  done 8<<<"$SORTED_KEYS"
  members='{}'
  for entry in ${RESIDUALS[@]+"${RESIDUALS[@]}"}; do
    tab_read "$entry"; principal="${TAB_FIELDS[0]-}" resource="${TAB_FIELDS[2]-}"
    pool_member "$principal" "$resource" || continue
    [ -n "${RESIDUAL_CHECKED[$POOL_ACCOUNT]:-}" ] && [ -z "${FOUND_CHECKED[$POOL_ACCOUNT]:-}" ] || continue
    [ -z "$POOL_UNREAD" ] || pool_unknown "residual-account:$POOL_ACCOUNT" "$principal"
    for key in ${POOL_MEMBERS[@]+"${POOL_MEMBERS[@]}"}; do
      [ -z "${MEMBER_FOLLOWED[$key]:-}" ] || continue
      MEMBER_FOLLOWED[$key]=residual
      members="$(jq -c --arg k "$key" --arg v "act as $POOL_ACCOUNT (which can ${RESIDUAL_CHECKED[$POOL_ACCOUNT]}) through Workload Identity" \
        '. + {($k): $v}' <<<"$members")"
    done
  done
  if [ "$members" != '{}' ]; then
    follow_members '{}' "$members"
    new=true
  fi
  [ "$new" = true ] || break
done

ancestor_projects=("$PROJECT")
[ -z "$POOL_PROJECT" ] || [ "$POOL_PROJECT" = "$PROJECT" ] || ancestor_projects+=("$POOL_PROJECT")
sort_keys OTHER_PROJECTS
while IFS= read -r other && [ -n "$other" ]; do
  [ "$other" = "$POOL_PROJECT" ] || ancestor_projects+=("$other")
done <<<"$SORTED_KEYS"
declare -A ANCESTORS_SEEN=()
for anc_project in "${ancestor_projects[@]}"; do
  step="live: who can set IAM on the ancestors of project ${anc_project:-?}"
  if [ -z "$anc_project" ]; then
    unknown "$step" "no --project: the project that runs the operator's cluster is not named"
    continue
  elif ! have gcloud; then
    unknown "$step" "gcloud is not on PATH"
    continue
  elif ! gcloud projects get-ancestors "$anc_project" --format=json --quiet >"$WORK/ancestors.json" 2>"$WORK/ancestors.err"; then
    unknown "$step" "gcloud projects get-ancestors $anc_project was refused (it needs resourcemanager.projects.get): $(first_line "$WORK/ancestors.err")"
    continue
  elif ! jq -r '.[] | select(.type == "folder" or .type == "organization") | "\(.type)s/\(.id)"' "$WORK/ancestors.json" \
    >"$WORK/ancestors.list" 2>"$WORK/ancestors.err"; then
    unknown "$step" "gcloud projects get-ancestors $anc_project answered no JSON list: $(first_line "$WORK/ancestors.err")"
    continue
  elif ! jq -e --arg p "$anc_project" 'any(.[]; .type == "project" and .id == $p)' "$WORK/ancestors.json" >/dev/null 2>&1; then
    unknown "$step" "gcloud projects get-ancestors $anc_project answered no ancestor holding the project itself, though a real answer always does, so it saw nothing"
    continue
  elif [ ! -s "$WORK/ancestors.list" ]; then
    pass "$step" "the project has no folder or organization above it"
    continue
  fi
  while IFS= read -r -u 8 anc; do
    [ -z "${ANCESTORS_SEEN[$anc]:-}" ] || continue
    ANCESTORS_SEEN[$anc]=1
    check="ancestor:$anc"
    CHECK_STEP[$check]="live: who can set IAM on $anc"
    CHECK_RESOURCE[$check]="//cloudresourcemanager.googleapis.com/$anc"
    case "$anc" in
      folders/*) CHECK_PERMS[$check]="resourcemanager.folders.setIamPolicy" ;;
      *) CHECK_PERMS[$check]="resourcemanager.organizations.setIamPolicy iam.roles.update" ;;
    esac
    scope_of "$anc_project"
    CHECK_SCOPE[$check]="$SCOPE_OF" CHECK_SCOPE_FLAG[$check]="$SCOPE_OF_FLAG" CHECK_SCOPE_ERROR[$check]="$SCOPE_OF_ERROR"
    live_iam "$check"
  done 8<"$WORK/ancestors.list"
done

live_iam_queue

live_iam fleet

live_iam sql
live_iam dbsecret "the RBAC step's principals' get on it is in that step"
live_iam state
live_iam signing
live_iam_flush
