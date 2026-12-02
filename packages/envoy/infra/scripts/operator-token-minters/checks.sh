# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/checks.sh: the IAM checks, how a holder is judged, and the roles' permissions.
# Sourced by operator-token-minters.sh, whose header says what each step checks.
# --- The IAM checks: each a step, a resource, the permissions asked and a witness. ---

# CHECK_RESIDUAL, for a check of the minters of a Google service account whose credited grant reaches
# the broker's pod fence's residual (step-live-iam.sh): the account and that grant, which each
# holder's ALLOWANCE names in place of a finding (live_iam).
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
# Deployment Manager acts as the project's Google APIs service agent, which holds roles/editor there,
# whoever asks it to (DEPLOYMENT_MANAGER_PERMISSIONS, rights.sh).
CHECK_STEP[dm]="live: Deployment Manager on $project_name"
CHECK_RESOURCE[dm]="$PROJECT_RES"
CHECK_PERMS[dm]="${DEPLOYMENT_MANAGER_PERMISSIONS[*]}"
# The names steps print: a flag's value, or what it would name. A default holding an apostrophe
# cannot be written as ${NAME:-...} inside double quotes, where bash reads the apostrophe as a quote.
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
# The pool project's own IAM writers, when it is not --project's, whose are the GKE IAM step's.
[ -z "$POOL_PROJECT" ] || [ "$POOL_PROJECT" = "$PROJECT" ] || CHECK_PERMS[fleet]+=" resourcemanager.projects.setIamPolicy"
if [ -z "$PROJECT" ]; then
  for check in "${CHECKS[@]}"; do CHECK_MISSING[$check]="no --project: the project that runs the operator's cluster is not named"; done
fi
[ -n "$BROKER" ] || CHECK_MISSING[broker]=skip

# iam_verdict CHECK MEMBER ROLE ATTACHED HOW: sets VERDICT to ok (allowed), skip (a group judged by
# its members), finding, or unknown (on the broker check, a member by UID that may be the broker's
# ServiceAccount, which the run cannot tell: broker_uid_verdict), with NOTE beside a finding, and
# for unknown the end of its line (uid_note). Each caller branches on all four, so unknown is never
# allowed.
# ATTACHED is the resource the binding is made on; HOW is `expanded` for a group the analysis lists
# the members of, `code` for a member a preview declares (its group, if any, is the live steps' to
# expand) or empty. On every other check a member by UID, the broker's too, is judged as any member
# is, as the broker's name member is.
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
# broker_uid_verdict MEMBER: whether MEMBER is the broker's member by UID (broker_uid): sets VERDICT
# to ok when it is, or to unknown with NOTE (uid_note) when that cannot be told; returns 1, setting
# neither, when MEMBER is no member by UID or names another object. The broker check's verdict
# (iam_verdict) and a chain's link from a member by UID to --broker-account (live_iam) both ask it.
broker_uid_verdict() {
  broker_uid "$1"
  case "$BROKER_UID_MATCH" in
    yes) VERDICT=ok ;;
    unread) VERDICT=unknown; uid_note "$1" ;;
    *) return 1 ;;
  esac
}
# uid_note MEMBER: sets NOTE to the end of the UNKNOWN line of a holder MEMBER that broker_uid read
# as unread, after the finding's sentence: whether MEMBER names the broker's ServiceAccount by its
# UID cannot be told, and why (BROKER_UID_UNREAD, broker-uid.sh). The member and the right are in
# the line, so two such holders never fold into one UNKNOWN.
uid_note() { NOTE=", and whether $1 names the broker's ServiceAccount $BROKER_WORKLOAD by its UID cannot be told: $BROKER_UID_UNREAD"; }
# held CHECK PERMISSIONS_CSV: sets HELD_TEXT to the check's permissions among PERMISSIONS, in the
# check's order, and HELD_LIST to the same separated by $US, for the report; where the answer names
# none of them, each holds every permission the check asks about. The shell sets them, so a
# finding's text starts no process.
held() {
  local permission
  HELD_TEXT="" HELD_LIST=""
  for permission in ${CHECK_PERMS[$1]}; do
    case ",$2," in *",$permission,"*) HELD_TEXT="${HELD_TEXT:+$HELD_TEXT, }$permission" HELD_LIST="${HELD_LIST:+$HELD_LIST$US}$permission" ;; esac
  done
  [ -n "$HELD_TEXT" ] || HELD_TEXT="a permission of ${CHECK_PERMS[$1]// /, }"
  [ -n "$HELD_LIST" ] || HELD_LIST="${CHECK_PERMS[$1]// /$US}"
}

# --- Roles. ---

# role_file ROLE: sets ROLE_FILE to the file under $WORK/roles that lists the role's permissions,
# named by the role with each character outside A-Za-z0-9._- made _. role_perms and the previews'
# custom roles (step-code-iam.sh) name it so. The shell makes the name: a run asks for a role's
# file about a hundred times, and a process for each would cost more than the describes do.
role_file() { ROLE_FILE="$WORK/roles/${1//[^A-Za-z0-9._-]/_}"; }
# role_perms_parse ROLE: parses $WORK/role.json into ROLE_FILE (role_file), setting ROLE_ERROR
# and writing $ROLE_FILE.error on failure.
role_perms_parse() {
  if ! jq -r '[.includedPermissions[]?] | unique[]' "$WORK/role.json" >"$ROLE_FILE" 2>"$WORK/role.err"; then
    ROLE_ERROR="gcloud iam roles describe $1 answered no JSON role: $(first_line "$WORK/role.err")"
    rm -f "$ROLE_FILE"
    printf '%s' "$ROLE_ERROR" >"$ROLE_FILE.error"
    return 1
  fi
}
# role_perms ROLE: sets ROLE_FILE (role_file) to a file listing the role's permissions, from the
# previews' custom roles, role_perms_batch or `gcloud iam roles describe`, once a run; returns 1
# with ROLE_ERROR.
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
    ROLE_ERROR="gcloud iam roles describe $1 was refused (it needs iam.roles.get for a custom role): $(first_line "$WORK/role.err")"
  else
    role_perms_parse "$1"
    return
  fi
  printf '%s' "$ROLE_ERROR" >"$ROLE_FILE.error"
  return 1
}
# role_perms_batch ROLE...: describes each unread ROLE in order with `gcloud iam roles describe`,
# parses their answers in one jq into each role's ROLE_FILE, and falls back to role_perms_parse for
# any role the fold cannot answer exactly, so role_perms finds each file or .error already written.
role_perms_batch() {
  have gcloud || return 0
  local role json err_line i idx=0 plen=0 count batch_st=0
  local -a ok_roles=() ok_files=() raw_args=() parts=()
  local -A batch_seen=()
  for role in "$@"; do
    [ -z "${batch_seen[$role]:-}" ] || continue
    batch_seen[$role]=1
    role_file "$role"
    [ ! -e "$ROLE_FILE.error" ] && [ ! -e "$ROLE_FILE" ] || continue
    json="$WORK/role-batch-${#ok_roles[@]}.json"
    if ! gcloud iam roles describe "$role" --format=json --quiet >"$json" 2>"$WORK/role.err"; then
      err_line="$(first_line "$WORK/role.err" || true)"
      printf '%s' "gcloud iam roles describe $role was refused (it needs iam.roles.get for a custom role): $err_line" >"$ROLE_FILE.error"
      continue
    fi
    raw_args+=(--rawfile "r${#ok_roles[@]}" "$json")
    ok_roles+=("$role")
    ok_files+=("$json")
  done
  [ "${#ok_roles[@]}" -gt 0 ] || return 0
  # shellcheck disable=SC2016 # $n and $ARGS are jq variables
  { jq -r -n --argjson n "${#ok_roles[@]}" "${raw_args[@]}" '
      (range($n) | $ARGS.named["r\(.)"]
        | try (fromjson | [[.includedPermissions[]?] | unique[]]
            | if all(.[]; type == "string" and (index("\n") | not) and (index("\u0000") | not)) then
                (length | tostring), .[]
              else "-" end) catch "-"),
      ("" | halt_error('"$MERGED_OK"'))' >"$WORK/role-batch.out"; } 2>/dev/null || batch_st=$?
  if [ "$batch_st" -eq "$MERGED_OK" ]; then
    mapfile -t parts <"$WORK/role-batch.out"
    plen="${#parts[@]}"
  fi
  for ((i = 0; i < ${#ok_roles[@]}; i++)); do
    role="${ok_roles[i]}"
    role_file "$role"
    if [ "$batch_st" -eq "$MERGED_OK" ] && ((idx < plen)); then
      count="${parts[idx]}"
      if [[ "$count" =~ ^[0-9]+$ ]] && ((idx + 1 + count <= plen)); then
        if ((count == 0)); then
          : >"$ROLE_FILE"
        else
          printf '%s\n' "${parts[@]:idx+1:count}" >"$ROLE_FILE"
        fi
        idx=$((idx + 1 + count))
        continue
      fi
      idx=$((idx + 1))
    fi
    cp "${ok_files[i]}" "$WORK/role.json"
    role_perms_parse "$role" || true
  done
}
# role_listed PERMISSION: whether the role file ROLE_FILE (role_file, role_perms) lists PERMISSION.
# Each role file is read into ROLE_LISTED once, every line of it, a last one no line break ends too,
# so a preview's many bindings of one role start no process. Its callers run it as a condition,
# where errexit is off, so a file it cannot read stops the run here (exit 2, which on_exit reads as
# UNKNOWN), never as a role that lists nothing. The cache holds a file as it was when first read,
# which is right because each role file is written before it is first read: role_perms writes one
# only where none exists, and step-code-iam.sh writes every custom role of the previews before its
# first role_granted.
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
# role_granted CHECK: sets GRANTED to those of CHECK's permissions (CHECK_PERMS, in that order) that
# the role file ROLE_FILE lists (role_listed), comma-separated, or "" for none.
role_granted() {
  local permission
  GRANTED=""
  for permission in ${CHECK_PERMS[$1]}; do
    ! role_listed "$permission" || GRANTED="${GRANTED:+$GRANTED,}$permission"
  done
}
