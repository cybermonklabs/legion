# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order

declare -A CHECK_STEP=() CHECK_RESOURCE=() CHECK_PERMS=() CHECK_WITNESS=() CHECK_MISSING=() CHECK_RESIDUAL=()
CHECKS=(gke dm gsa broker sql dbsecret state signing fleet)
PROJECT_RES="//cloudresourcemanager.googleapis.com/projects/$PROJECT"
BUCKET=""
if [ -n "$BROKER_STATE" ]; then
  BUCKET="${BROKER_STATE#gs://}"
  BUCKET="${BUCKET%%/*}"
fi
project_name="the operator's project"
[ -z "$PROJECT" ] || project_name="project $PROJECT"
CHECK_STEP[gke]="live: GKE IAM on $project_name"
CHECK_RESOURCE[gke]="$PROJECT_RES"
CHECK_PERMS[gke]="${CONTAINER_PERMISSIONS[*]} resourcemanager.projects.setIamPolicy iam.roles.update"
CHECK_STEP[dm]="live: Deployment Manager on $project_name"
CHECK_RESOURCE[dm]="$PROJECT_RES"
CHECK_PERMS[dm]="${DEPLOYMENT_MANAGER_PERMISSIONS[*]}"
operator_account="the operator's Google service account" sql_name="the broker's instance"
db_name="of the broker's database login" cluster_name="the operator's cluster"
[ -z "$GSA" ] || operator_account="$GSA"
[ -z "$SQL_INSTANCE" ] || sql_name="$SQL_INSTANCE"
[ -z "$DB_SECRET" ] || db_name="$DB_SECRET"
[ -z "$CLUSTER" ] || cluster_name="$CLUSTER"
CHECK_STEP[gsa]="live: minters of $operator_account"
CHECK_RESOURCE[gsa]="//iam.googleapis.com/projects/$GSA_PROJECT/serviceAccounts/$GSA"
CHECK_PERMS[gsa]="${GSA_PERMISSIONS[*]} iam.serviceAccounts.setIamPolicy"
CHECK_WITNESS[gsa]="$WI_MEMBER"
[ -n "$GSA" ] || CHECK_MISSING[gsa]="no --gsa: the operator's Google service account is not named"
CHECK_STEP[broker]="live: minters of the broker account $BROKER"
CHECK_RESOURCE[broker]="//iam.googleapis.com/projects/$BROKER_PROJECT/serviceAccounts/$BROKER"
CHECK_PERMS[broker]="${GSA_PERMISSIONS[*]} iam.serviceAccounts.setIamPolicy"
CHECK_WITNESS[broker]="$BROKER_WI_MEMBER"
[ -n "$BROKER_WORKLOAD" ] || CHECK_MISSING[broker]="no --broker-workload: the broker account's Workload Identity member cannot be told from another's"
CHECK_STEP[sql]="live: hold writers: Cloud SQL users of $sql_name"
CHECK_RESOURCE[sql]="//sqladmin.googleapis.com/projects/$PROJECT/instances/$SQL_INSTANCE"
CHECK_PERMS[sql]="${SQL_PERMISSIONS[*]}"
[ -n "$SQL_INSTANCE" ] || CHECK_MISSING[sql]="no --sql-instance: the broker database's instance is not named"
CHECK_STEP[dbsecret]="live: hold writers: Secret $db_name"
CHECK_RESOURCE[dbsecret]="$PROJECT_RES"
CHECK_PERMS[dbsecret]="container.secrets.get"
[ -n "$DB_SECRET" ] || CHECK_MISSING[dbsecret]="no --db-secret: the Secret of the broker's database login is not named"
state_name="the broker program's state"
[ -z "$BUCKET" ] || state_name="the broker program's state in gs://$BUCKET"
CHECK_STEP[state]="live: hold writers: $state_name"
CHECK_RESOURCE[state]="//storage.googleapis.com/projects/_/buckets/$BUCKET"
CHECK_PERMS[state]="storage.objects.get"
[ -n "$BUCKET" ] || CHECK_MISSING[state]="no --broker-state: where the broker program's state is kept is not named"
CHECK_STEP[signing]="live: hold writers: the signing key ${SIGNING_SECRET:-of the writer hold}"
CHECK_PERMS[signing]="secretmanager.versions.access secretmanager.secrets.setIamPolicy"
CHECK_WITNESS[signing]="serviceAccount:$GSA"
if [ -z "$SIGNING_SECRET" ]; then
  CHECK_MISSING[signing]="no --signing-secret: the writer hold's signing key is not named"
elif [ -z "$GSA" ]; then
  CHECK_MISSING[signing]="no --gsa: the signing key's one reader, the operator's Google service account, is not named"
fi
CHECK_STEP[fleet]="live: who can register a cluster to, or write namespaces and RBAC on, the fleet of project ${POOL_PROJECT:-?}"
CHECK_RESOURCE[fleet]="//cloudresourcemanager.googleapis.com/projects/$POOL_PROJECT"
CHECK_PERMS[fleet]="${FLEET_PERMISSIONS[*]}"
[ -z "$POOL_PROJECT" ] || [ "$POOL_PROJECT" = "$PROJECT" ] || CHECK_PERMS[fleet]+=" resourcemanager.projects.setIamPolicy"
if [ -z "$PROJECT" ]; then
  for check in "${CHECKS[@]}"; do CHECK_MISSING[$check]="no --project: the project that runs the operator's cluster is not named"; done
fi
[ -n "$BROKER" ] || CHECK_MISSING[broker]=skip

iam_verdict() {
  local check="$1" member="$2" role="$3" attached="$4" how="$5"
  VERDICT=finding NOTE=""
  case "$member" in
    user:*) VERDICT=ok; return ;;
    group:*)
      if [ "$how" = expanded ] || [ "$how" = code ]; then VERDICT=skip; else NOTE=" (a group whose members the analysis does not list)"; fi
      return
      ;;
  esac
  if service_agent "$member"; then VERDICT=ok; return; fi
  NOTE="$AGENT_NOTE"
  case "$check" in
    gsa)
      if [ "$member" = "$WI_MEMBER" ]; then VERDICT=ok; return; fi
      if [ -n "$BROKER" ] && [ "$member" = "serviceAccount:$BROKER" ] && [ "$role" = roles/iam.serviceAccountTokenCreator ] &&
        [[ "$attached" == */serviceAccounts/"$GSA" ]]; then
        VERDICT=ok
      fi
      ;;
    broker)
      if [ -n "$BROKER_WI_MEMBER" ] && [ "$member" = "$BROKER_WI_MEMBER" ]; then
        VERDICT=ok
      else
        broker_uid_verdict "$member" || true
      fi
      ;;
    signing) if [ "$member" = "serviceAccount:$GSA" ]; then VERDICT=ok; fi ;;
    dm) NOTE="$NOTE, by which Deployment Manager creates a deployment's resources as the project's Google APIs service agent, which holds roles/editor there" ;;
  esac
}
broker_uid_verdict() {
  broker_uid "$1"
  case "$BROKER_UID_MATCH" in
    yes) VERDICT=ok ;;
    unread) VERDICT=unknown; uid_note "$1" ;;
    *) return 1 ;;
  esac
}
uid_note() { NOTE=", and whether $1 names the broker's ServiceAccount $BROKER_WORKLOAD by its UID cannot be told: $BROKER_UID_UNREAD"; }
held() {
  local permission
  HELD_TEXT="" HELD_LIST=""
  for permission in ${CHECK_PERMS[$1]}; do
    case ",$2," in *",$permission,"*) HELD_TEXT="${HELD_TEXT:+$HELD_TEXT, }$permission" HELD_LIST="${HELD_LIST:+$HELD_LIST$US}$permission" ;; esac
  done
  [ -n "$HELD_TEXT" ] || HELD_TEXT="a permission of ${CHECK_PERMS[$1]// /, }"
  [ -n "$HELD_LIST" ] || HELD_LIST="${CHECK_PERMS[$1]// /$US}"
}


role_file() { ROLE_FILE="$WORK/roles/${1//[^A-Za-z0-9._-]/_}"; }
role_perms_parse() {
  if ! jq -r '[.includedPermissions[]?] | unique[]' "$WORK/role.json" >"$ROLE_FILE" 2>"$WORK/role.err"; then
    ROLE_ERROR="gcloud iam roles describe $1 answered no JSON role: $(first_line "$WORK/role.err")"
    rm -f "$ROLE_FILE"
    printf '%s' "$ROLE_ERROR" >"$ROLE_FILE.error"
    return 1
  fi
}
role_perms() {
  role_file "$1"
  ROLE_ERROR=""
  if [ -e "$ROLE_FILE.error" ]; then
    ROLE_ERROR="$(<"$ROLE_FILE.error")"
    return 1
  fi
  [ ! -e "$ROLE_FILE" ] || return 0
  if ! have gcloud; then
    ROLE_ERROR="gcloud is not on PATH, so the role $1 cannot be described"
  elif ! gcloud iam roles describe "$1" --format=json --quiet >"$WORK/role.json" 2>"$WORK/role.err"; then
    role_refused "$1"
  else
    role_perms_parse "$1"
    return
  fi
  printf '%s' "$ROLE_ERROR" >"$ROLE_FILE.error"
  return 1
}
role_perms_batch() {
  have gcloud || return 0
  local role json i batch_st=0
  local -a ok_roles=() ok_files=() raw_args=() parts=()
  local -A batch_seen=()
  for role in "$@"; do
    [ -z "${batch_seen[$role]:-}" ] || continue
    batch_seen[$role]=1
    role_file "$role"
    [ ! -e "$ROLE_FILE.error" ] && [ ! -e "$ROLE_FILE" ] || continue
    json="$WORK/role-batch-${#ok_roles[@]}.json"
    if ! gcloud iam roles describe "$role" --format=json --quiet >"$json" 2>"$WORK/role.err"; then
      role_refused "$role" || true
      printf '%s' "$ROLE_ERROR" >"$ROLE_FILE.error"
      continue
    fi
    raw_args+=(--rawfile "r${#ok_roles[@]}" "$json")
    ok_roles+=("$role")
    ok_files+=("$json")
  done
  [ "${#ok_roles[@]}" -gt 0 ] || return 0
  # shellcheck disable=SC2016 # $n and $ARGS are jq variables
  { jq -r -n --argjson n "${#ok_roles[@]}" "${raw_args[@]}" "$PART_JQ"'
      (range($n) | $ARGS.named["r\(.)"]
        | part(fromjson | [.includedPermissions[]?] | unique[]
            | if type == "string" and (index("\n") | not) and (index("\u0000") | not) then . else error("-") end)),
      ("" | halt_error('"$MERGED_OK"'))' >"$WORK/role-batch.out"; } 2>/dev/null || batch_st=$?
  [ "$batch_st" -ne "$MERGED_OK" ] || mapfile -t parts <"$WORK/role-batch.out"
  for ((i = 0; i < ${#ok_roles[@]}; i++)); do
    role="${ok_roles[i]}"
    role_file "$role"
    if part_at parts "$i"; then
      part_lines parts >"$ROLE_FILE"
    else
      cp "${ok_files[i]}" "$WORK/role.json"
      role_perms_parse "$role" || true
    fi
  done
}
declare -A ROLE_READ=() ROLE_LISTED=()
role_listed() {
  local permission
  if [ -z "${ROLE_READ[$ROLE_FILE]:-}" ]; then
    { while IFS= read -r permission || [ -n "$permission" ]; do ROLE_LISTED["$ROLE_FILE $permission"]=1; done <"$ROLE_FILE"; } || {
      echo "operator-token-minters: the role file $ROLE_FILE could not be read" >&2
      exit 2
    }
    ROLE_READ[$ROLE_FILE]=1
  fi
  [ -n "${ROLE_LISTED["$ROLE_FILE $1"]:-}" ]
}
role_granted() {
  local permission
  GRANTED=""
  for permission in ${CHECK_PERMS[$1]}; do
    ! role_listed "$permission" || GRANTED="${GRANTED:+$GRANTED,}$permission"
  done
}
role_refused() { ROLE_ERROR="gcloud iam roles describe $1 was refused (it needs iam.roles.get for a custom role): $(first_line "$WORK/role.err")"; }
