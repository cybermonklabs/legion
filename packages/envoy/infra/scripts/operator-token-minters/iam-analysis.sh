# shellcheck shell=bash
# shellcheck disable=SC2004,SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order; CHECK_* are associative (checks.sh declares them), which this file alone cannot show

scope_of() {
  SCOPE_OF="$ANALYSIS_SCOPE" SCOPE_OF_ERROR=""
  if [ -z "$SCOPE_OF" ] && [ -n "$1" ]; then
    if ! have gcloud; then
      SCOPE_OF_ERROR="gcloud is not on PATH"
    elif ! gcloud projects get-ancestors "$1" --format=json --quiet >"$WORK/ancestors.json" 2>"$WORK/ancestors.err"; then
      SCOPE_OF_ERROR="gcloud projects get-ancestors $1 was refused (it needs resourcemanager.projects.get), so the analysis scope is unknown: $(first_line "$WORK/ancestors.err")"
    else
      SCOPE_OF="$(jq -r 'last | if .type == "organization" then "organizations/\(.id)" elif .type == "folder" then "folders/\(.id)" elif .type == "project" then "projects/\(.id)" else "" end' \
        "$WORK/ancestors.json" 2>/dev/null || true)"
      [ -n "$SCOPE_OF" ] || SCOPE_OF_ERROR="gcloud projects get-ancestors $1 answered no ancestor"
    fi
  fi
  case "$SCOPE_OF" in
    organizations/*) SCOPE_OF_FLAG="--organization=${SCOPE_OF#organizations/}" ;;
    folders/*) SCOPE_OF_FLAG="--folder=${SCOPE_OF#folders/}" ;;
    *) SCOPE_OF_FLAG="--project=${SCOPE_OF#projects/}" ;;
  esac
}
scope_of "$PROJECT"
SCOPE="$SCOPE_OF" SCOPE_FLAG="$SCOPE_OF_FLAG" SCOPE_ERROR="$SCOPE_OF_ERROR"
declare -A CHECK_SCOPE=() CHECK_SCOPE_FLAG=() CHECK_SCOPE_ERROR=()
if [ -n "$POOL_PROJECT" ] && [ "$POOL_PROJECT" != "$PROJECT" ]; then
  scope_of "$POOL_PROJECT"
  CHECK_SCOPE[fleet]="$SCOPE_OF" CHECK_SCOPE_FLAG[fleet]="$SCOPE_OF_FLAG" CHECK_SCOPE_ERROR[fleet]="$SCOPE_OF_ERROR"
fi

analyze() {
  ANALYZE_ERROR=""
  local answer="${ANALYSIS_ANSWER[$5]-}" answer_part="${ANALYSIS_PART[$5]-}" refused="" first reason
  if [ -n "$answer" ]; then
    unset 'ANALYSIS_ANSWER[$5]' 'ANALYSIS_PART[$5]'
    [ -n "$answer_part" ] || refused="$answer.err"
  elif ! gcloud asset analyze-iam-policy "$3" --full-resource-name="$1" --permissions="$2" \
    --expand-groups --output-group-edges --expand-roles --analyze-service-account-impersonation \
    --show-response --format=json --quiet >"$WORK/analysis.json" 2>"$WORK/analysis.err"; then
    refused="$WORK/analysis.err"
  fi
  if [ -n "$refused" ]; then
    ANALYZE_ERROR="Policy Analyzer refused the analysis (it needs cloudasset.assets.analyzeIamPolicy on $4): $(first_line "$refused")"
    return 1
  fi
  if [ -n "$answer" ] && part_at ANALYSIS_PARTS "$answer_part"; then
    part_lines ANALYSIS_PARTS >"$WORK/analysis.rec"
  else
    [ -z "$answer" ] || cp "$answer.json" "$WORK/analysis.json"
    if ! jq -r --arg wi "$WI_MEMBER" --arg gsa "$GSA" --arg bwi "$BROKER_WI_MEMBER" --arg broker "$BROKER" --arg uid_form "$UID_MEMBER_FORM" \
      -L "$LIB" -f "$LIB/analysis.jq" \
      "$WORK/analysis.json" >"$WORK/analysis.rec" 2>"$WORK/analysis.err"; then
      ANALYZE_ERROR="the analysis is not the JSON Policy Analyzer answers: $(first_line "$WORK/analysis.err")"
      return 1
    fi
  fi
  IFS="$US" read -r first reason <"$WORK/analysis.rec" || true
  if [ "$first" = error ]; then
    ANALYZE_ERROR="$reason"
    return 1
  fi
}
declare -A ANALYSIS_ANSWER=() ANALYSIS_PART=()
ANALYSIS_PARTS=()
IFS= read -r -d '' ANALYSIS_JQ <"$LIB/analysis.jq" || true
ANALYSIS_JQ="${ANALYSIS_JQ//include \"rec\";/}"
analyze_batch() {
  local check n=0 answered=0 batch_st=0
  local -a raw_args=()
  ANALYSIS_ANSWER=() ANALYSIS_PART=() ANALYSIS_PARTS=()
  for check in "$@"; do
    live_iam_unread "$check"
    [ -z "$LIVE_IAM_UNREAD" ] || continue
    ANALYSIS_ANSWER[$check]="$WORK/analysis-$n"
    if gcloud asset analyze-iam-policy "${CHECK_SCOPE_FLAG[$check]-$SCOPE_FLAG}" --full-resource-name="${CHECK_RESOURCE[$check]}" \
      --permissions="${CHECK_PERMS[$check]// /,}" --expand-groups --output-group-edges --expand-roles --analyze-service-account-impersonation \
      --show-response --format=json --quiet >"$WORK/analysis-$n.json" 2>"$WORK/analysis-$n.err"; then
      ANALYSIS_PART[$check]="$answered"
      raw_args+=(--rawfile "a$answered" "$WORK/analysis-$n.json")
      answered=$((answered + 1))
    fi
    n=$((n + 1))
  done
  [ "$answered" -gt 0 ] || return 0
  # shellcheck disable=SC2016 # a jq program, whose $n and $ARGS are jq's
  { jq -r -n -L "$LIB" --arg wi "$WI_MEMBER" --arg gsa "$GSA" --arg bwi "$BROKER_WI_MEMBER" --arg broker "$BROKER" --arg uid_form "$UID_MEMBER_FORM" \
      --argjson n "$answered" "${raw_args[@]}" 'include "rec"; '"$PART_JQ"'
      def analysis: '"$ANALYSIS_JQ"$'\n'';
      (range($n) | $ARGS.named["a\(.)"]
        | part(fromjson | analysis | if type == "string" and (index("\n") | not) and (index("\u0000") | not) then . else error end)),
      ("" | halt_error('"$MERGED_OK"'))' >"$WORK/analysis-parts.out"; } 2>/dev/null || batch_st=$?
  [ "$batch_st" -ne "$MERGED_OK" ] || mapfile -t ANALYSIS_PARTS <"$WORK/analysis-parts.out"
}
LIVE_IAM_QUEUING="" LIVE_IAM_QUEUE=() LIVE_IAM_NOTES=()
live_iam_queue() { LIVE_IAM_QUEUING=1 LIVE_IAM_QUEUE=() LIVE_IAM_NOTES=(); }
live_iam_flush() {
  local queued
  LIVE_IAM_QUEUING=""
  analyze_batch ${LIVE_IAM_QUEUE[@]+"${LIVE_IAM_QUEUE[@]}"}
  for queued in "${!LIVE_IAM_QUEUE[@]}"; do
    live_iam "${LIVE_IAM_QUEUE[queued]}" "${LIVE_IAM_NOTES[queued]}"
  done
  LIVE_IAM_QUEUE=() LIVE_IAM_NOTES=()
}

live_iam_unread() {
  local scope_error="${CHECK_SCOPE_ERROR[$1]-$SCOPE_ERROR}"
  LIVE_IAM_UNREAD=""
  if [ -n "${CHECK_MISSING[$1]:-}" ]; then
    LIVE_IAM_UNREAD="${CHECK_MISSING[$1]}"
  elif [ -n "$scope_error" ]; then
    LIVE_IAM_UNREAD="$scope_error"
  elif ! have gcloud; then
    LIVE_IAM_UNREAD="gcloud is not on PATH"
  elif [ "$1" = signing ] && [ -z "$PROJECT_NUMBER" ]; then
    LIVE_IAM_UNREAD="the project number, which the key's resource name holds, is unknown: $PROJECT_NUMBER_ERROR"
  fi
}

live_iam() {
  if [ -n "$LIVE_IAM_QUEUING" ]; then
    LIVE_IAM_QUEUE+=("$1") LIVE_IAM_NOTES+=("${2-}")
    return
  fi
  local check="$1" step="${CHECK_STEP[$1]}" resource="${CHECK_RESOURCE[$1]}" witness_member="${CHECK_WITNESS[$1]:-}"
  local holders what identity role attached perms how designed hattached text chains=0 allowances beside
  live_iam_unread "$check"
  if [ -n "$LIVE_IAM_UNREAD" ]; then
    unknown "$step" "$LIVE_IAM_UNREAD"
    return
  fi
  local scope="${CHECK_SCOPE[$check]-$SCOPE}" scope_flag="${CHECK_SCOPE_FLAG[$check]-$SCOPE_FLAG}"
  if ! analyze "$resource" "${CHECK_PERMS[$check]// /,}" "$scope_flag" "$scope" "$check"; then
    unknown "$step" "$ANALYZE_ERROR"
    return
  fi
  if [ ! -s "$WORK/analysis.rec" ]; then
    unknown "$step" "the analysis lists no holder of ${CHECK_PERMS[$check]// /, } on $resource, though its project's owners hold them, so it saw nothing"
    return
  fi
  mark
  if [ "$check" = dbsecret ] && [ "$RBAC_OK" != true ]; then
    unknown "$step" "the RBAC step's principals' reviews for get on it could not be made (live: RBAC)"
  fi
  local witness_listed=0 right
  local -A listed=()
  holders=0
  while IFS="$US" read -r what identity _; do
    [ "$what" = row ] || continue
    [ -n "${listed["h$identity"]:-}" ] || { listed["h$identity"]=1; holders=$((holders + 1)); }
    case "$US$witness_member$US" in *"$US$identity$US"*) witness_listed=1 ;; esac
  done <"$WORK/analysis.rec"
  if [ -n "$witness_member" ] && [ "$witness_listed" != 1 ]; then
    case "$witness_member" in
      *"$US"*) unknown "$step" "the analysis lists neither ${witness_member%%"$US"*} nor ${witness_member#*"$US"}, one of which holds a permission on it by design, so it cannot be read as complete" ;;
      *) unknown "$step" "the analysis does not list $witness_member, which holds a permission on it by design, so it cannot be read as complete" ;;
    esac
  fi
  while IFS="$US" read -r -u 3 what identity role attached perms how designed _ hattached _ text; do
    if [ "$what" = chain ]; then
      chains=$((chains + 1))
      [ "$designed" != designed ] || continue
      if [ "$designed" != broker-uid ] || ! broker_uid_verdict "$identity"; then
        iam_verdict "$check" "$identity" "$role" "$attached" "$how"
      fi
      right="on $resource: $text, granted at $hattached"
    else
      iam_verdict "$check" "$identity" "$role" "$attached" "$how"
      right="on $resource through $role, granted at $attached"
    fi
    case "$VERDICT" in
      ok | skip) ;;
      finding)
        held "$check" "$perms"
        iam_holder "$check" "$identity" "$HELD_TEXT $right$NOTE" "$role" "$resource" "$HELD_LIST" "$attached"
        ;;
      unknown)
        held "$check" "$perms"
        unknown "$step" "$HELD_TEXT $right$NOTE"
        ;;
    esac
  done 3<"$WORK/analysis.rec"
  if unchanged; then
    allowances=$((${#RESIDUALS[@]} - MARK_A)) beside=""
    [ "$allowances" -eq 0 ] || beside=", beside $allowances that reach the broker's pod fence's residual through the account, each an ALLOWANCE"
    pass "$step" "$holders holders listed, each a person, a group judged by its members, Google's service agent or the one allowed by name, and $chains impersonation chains, each from such a principal or by design${2:+; $2}$beside"
  fi
}
iam_holder() {
  if [ -n "${CHECK_RESIDUAL[$1]:-}" ]; then
    residual_allowance "$2" "$3, so it can act as ${CHECK_RESIDUAL[$1]}" "$5" "$7"
  else
    finding "$2" "$3" "$4" "$5" "$6" "$7"
  fi
}

declare -A MEMBER_IAM_DONE=()
member_project_iam() {
  local check="gke:$1"
  [ -z "${MEMBER_IAM_DONE[$1]:-}" ] || return 0
  MEMBER_IAM_DONE[$1]=1
  know_project "$1"
  CHECK_STEP[$check]="live: GKE IAM on project $1, of a fleet member"
  CHECK_RESOURCE[$check]="//cloudresourcemanager.googleapis.com/projects/$1"
  CHECK_PERMS[$check]="${MEMBER_PERMISSIONS[*]}"
  scope_of "$1"
  CHECK_SCOPE[$check]="$SCOPE_OF" CHECK_SCOPE_FLAG[$check]="$SCOPE_OF_FLAG" CHECK_SCOPE_ERROR[$check]="$SCOPE_OF_ERROR"
  live_iam "$check"
}
