# shellcheck shell=bash
# shellcheck disable=SC2004,SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order; CHECK_* are associative (checks.sh declares them), which this file alone cannot show
# operator-token-minters/iam-analysis.sh: Policy Analyzer's scope, its analysis, and how a live IAM
# check judges its holders and their impersonators. Sourced by operator-token-minters.sh, whose
# header says what each step checks.
# --- The live IAM checks. ---

# scope_of PROJECT: the analysis scope for a resource of PROJECT, --analysis-scope, else the
# project's top ancestor, so a grant made on its folder or its organization is seen. Sets
# SCOPE_OF ("organizations/N", ...), SCOPE_OF_FLAG (the flag analyze passes) and SCOPE_OF_ERROR.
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
# A check's own scope, for a resource outside --project: CHECK_SCOPE, CHECK_SCOPE_FLAG and
# CHECK_SCOPE_ERROR, keyed by the check; a check with none uses the project's.
declare -A CHECK_SCOPE=() CHECK_SCOPE_FLAG=() CHECK_SCOPE_ERROR=()
if [ -n "$POOL_PROJECT" ] && [ "$POOL_PROJECT" != "$PROJECT" ]; then
  scope_of "$POOL_PROJECT"
  CHECK_SCOPE[fleet]="$SCOPE_OF" CHECK_SCOPE_FLAG[fleet]="$SCOPE_OF_FLAG" CHECK_SCOPE_ERROR[fleet]="$SCOPE_OF_ERROR"
fi

# analyze RESOURCE PERMISSIONS_CSV SCOPE_FLAG SCOPE CHECK: Policy Analyzer's holders of any of the
# permissions on the resource, with service account impersonation: a principal that can mint a
# holder's token, sign as it, or act as it holds what the holder holds. Written as records to
# $WORK/analysis.rec: a `row` per binding and identity (identity, role, the resource the binding is
# made on, the permissions it grants, comma-separated, `expanded` for a group whose members the
# analysis lists, and the binding's condition expression), and a `chain` per impersonator of a
# service account holder, through any number
# of service accounts (the outermost impersonator, its role and where that is granted, the holder's
# permissions, `expanded`, `designed` for a link the design makes or `broker-uid` for a member by UID
# impersonating --broker-account, the holder's role and where it is granted, the holder, and the
# chain written out). Returns 1 with ANALYZE_ERROR, also for an impersonation analysis not fully
# explored or naming no service account: an impersonator it did not list would read as none.
#
# The designed links are a Workload Identity member acting as the account it is bound to (the
# operator's member as --gsa, the broker's as --broker-account): the account being itself, whose
# outermost principal is that account, already judged, so it is no finding. A member by UID acting
# as --broker-account is designed when it is the broker's member by UID, which live_iam asks
# broker_uid_verdict. The broker minting --gsa's token is no designed link: it is a path to the
# operator identity that no second person approves at the time, so a chain through it is judged as
# any other (INFRA-840's R16).
# A refused analysis names what Google requires for it (Policy Analyzer's "Required permissions",
# read 2026-11-26): cloudasset.assets.analyzeIamPolicy, cloudasset.assets.searchAllResources and
# cloudasset.assets.searchAllIamPolicies on the scope, iam.roles.get for a custom role
# (--expand-roles), and Workspace's groups.read to expand a group (--expand-groups); then Google's
# own first line. The page's serviceusage.services.use is the gcloud path's on a quota project, and
# the auditor runs with none (its entrypoint refuses one), so the message does not send a reader to
# grant it.
#
# Where analyze_batch already made CHECK's call, analyze reads its answer from there, once: a refusal
# as its own call's would read, else the records the batch's jq gave as that answer's part, or, where
# that part failed or the jq did not end whole, analysis.jq run alone on the answer copied to
# $WORK/analysis.json, printing its own error.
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
    ANALYZE_ERROR="Policy Analyzer refused the analysis (it needs cloudasset.assets.analyzeIamPolicy, cloudasset.assets.searchAllResources and cloudasset.assets.searchAllIamPolicies on $4, iam.roles.get for a custom role, and Google Workspace's groups.read to expand a group): $(first_line "$refused")"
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
  # The first record, read by the shell: an error record is `error` and its reason.
  IFS="$US" read -r first reason <"$WORK/analysis.rec" || true
  if [ "$first" = error ]; then
    ANALYZE_ERROR="$reason"
    return 1
  fi
}
# analyze_batch CHECK...: the Policy Analyzer calls of a step's live_iam checks (live_iam_flush),
# made first, in order, for each CHECK whose live_iam reaches analyze (live_iam_unread names no
# reason it stops before), each answer and its stderr in files of its own; then one jq reads every
# answer gcloud gave with analysis.jq, inside try, and prints each answer's records as a part
# (PART_JQ, ANALYSIS_PARTS), so each live_iam's analyze finds its call made and its records read.
# live_iam's judging starts no gcloud and changes nothing a later call asks, so the calls run in the
# order one check at a time would make them. A record holding a line break or a NUL, which a part's
# line cannot carry, fails its answer's part, and analyze runs analysis.jq alone on that answer,
# printing its own error.
declare -A ANALYSIS_ANSWER=() ANALYSIS_PART=()
ANALYSIS_PARTS=()
# ANALYSIS_JQ: analysis.jq's text less its include line, which analyze_batch's jq holds as a function
# beside its own include of rec; read once, with no process.
IFS= read -r -d '' ANALYSIS_JQ <"$LIB/analysis.jq" || true
ANALYSIS_JQ="${ANALYSIS_JQ//include \"rec\";/}"
analyze_batch() {
  local check n=0 answered=0 batch_st=0
  local -a raw_args=()
  ANALYSIS_ANSWER=() ANALYSIS_PART=() ANALYSIS_PARTS=()
  for check in "$@"; do
    # A check live_iam stops before analyze makes no call.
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
# live_iam_queue, then live_iam lines, then live_iam_flush: a step's run of live_iam checks, each
# still named once, on a line of its own. After live_iam_queue, live_iam only queues its CHECK and
# PASS_NOTE; live_iam_flush makes the queued checks' calls first (analyze_batch) and then runs
# live_iam on each, in the order queued. A check's line taken out takes its call out with it, as in
# the copy of the check without its Deployment Manager line that row (dm) runs.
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

# live_iam_unread CHECK: sets LIVE_IAM_UNREAD to why live_iam stops before analyze for CHECK, the
# first of its CHECK_MISSING, its scope's error, gcloud not on PATH and, for signing, the project
# number not read; else "". live_iam prints it as the check's UNKNOWN, and analyze_batch makes no
# call for it.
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

# live_iam CHECK [PASS_NOTE]: the check's analysis, each holder judged (iam_verdict): a finding, or,
# for a check of CHECK_RESIDUAL, an ALLOWANCE naming the holder's chain to the account and the
# fence's residual (iam_holder).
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
  # The holders, each once, and whether the witness is among them, in one read of the records by the
  # shell before the verdicts (never `cut | grep -q` under pipefail, where grep stops at its first
  # match and a long answer's next write fails the pipeline with SIGPIPE, reading a witness that is
  # there as one that is not). The witness is one member or, for the broker check once its member by
  # UID is read (broker-uid.sh), the name member and that one joined by $US, either of them listed
  # being the witness; no line prints the separator. A holder's key is prefixed, since an empty one
  # is no array subscript.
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
  # A chain record's holder role and holder are in its written-out chain, the sentence's part; a row
  # record's seventh field, read here as designed, is its binding's condition. Each holder's verdict
  # is one of the three iam_verdict sets, and only a finding reaches iam_holder.
  while IFS="$US" read -r -u 3 what identity role attached perms how designed _ hattached _ text; do
    if [ "$what" = chain ]; then
      # The outermost impersonator, judged as a holder of what the holder holds; a designed link's
      # principal is the account it acts as, already judged. A member by UID acting as
      # --broker-account (broker-uid) is designed when it is the broker's member by UID, UNKNOWN
      # when that cannot be told (broker_uid_verdict), and else judged as any impersonator is.
      chains=$((chains + 1))
      [ "$designed" != designed ] || continue
      if [ "$designed" != broker-uid ] || ! broker_uid_verdict "$identity"; then
        iam_verdict "$check" "$identity" "$role" "$attached" "$how"
      fi
      right="on $resource: $text, granted at $hattached"
    else
      iam_verdict "$check" "$identity" "$role" "$attached" "$how" "$designed"
      right="on $resource through $role, granted at $attached"
    fi
    case "$VERDICT" in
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
    pass "$step" "$holders holders listed, each Google's service agent or the one allowed by name, none of them a person or a group, and $chains impersonation chains, each from such a principal or by design${2:+; $2}$beside"
  fi
}
# iam_holder CHECK IDENTITY RIGHT ROLE RESOURCE PERMISSIONS ATTACHED: a holder iam_verdict judged a
# finding: for a check of CHECK_RESIDUAL, whose account's grant reaches the broker's pod fence's
# residual and no more, an ALLOWANCE naming RIGHT, the chain to the account and the residual
# (residual_allowance, broker-fence.sh); else a finding.
iam_holder() {
  if [ -n "${CHECK_RESIDUAL[$1]:-}" ]; then
    residual_allowance "$2" "$3, so it can act as ${CHECK_RESIDUAL[$1]}" "$5" "$7"
  else
    finding "$2" "$3" "$4" "$5" "$6" "$7"
  fi
}

# member_project_iam PROJECT: the step "live: GKE IAM on project PROJECT, of a fleet member", once per
# project. GKE authorizes IAM beside RBAC on a member in a project other than --project, so a holder
# there of a guard right's container.* permission (a guarded namespace, ServiceAccount or pod, or an
# escalation right by which it grants itself one) has it on that member as its RBAC would, and a
# holder of the IAM writers there grants itself any of them (MEMBER_PERMISSIONS). The Workload
# Identity step runs it before reading that project's clusters.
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
