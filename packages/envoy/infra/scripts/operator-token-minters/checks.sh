# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order
# operator-token-minters/checks.sh: the IAM checks, how a holder is judged, and the roles' permissions.
# Sourced by operator-token-minters.sh, whose header says what each step checks.
# --- The IAM checks: each a step, a resource, the permissions asked and a witness. ---

# CHECK_RESIDUAL, for a check of the minters of a Google service account whose credited grant reaches
# the broker's pod fence's residual (step-live-iam.sh): the account and that grant, which each
# holder's ALLOWANCE names in place of a finding (live_iam).
declare -A CHECK_STEP=() CHECK_RESOURCE=() CHECK_PERMS=() CHECK_WITNESS=() CHECK_MISSING=() CHECK_RESIDUAL=()
CHECKS=(gke dm gsa broker sql dbsecret state signing fleet renders)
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
# Who could have written the renders the code steps read: a holder of a permission that writes an
# object, rewrites its metadata, or changes the bucket's policy or access model (uniform access off
# lets an ACL grant a write Policy Analyzer does not list), or a managed folder's policy.
# --renders-admin holds them all by design and is the witness; each --render-writer is allowed only
# under its own object's condition; and the Google service agents of --renders-project, which act
# for their product in that project alone (its Cloud Run agent holds roles/run.serviceAgent there,
# which carries four of the permissions), are allowed for this check alone, each printed with its
# role. RENDERS_PROJECT_NUMBER starts empty here; step-code-iam.sh reads it from --renders-project.
RENDERS_BUCKET_NAME="${RENDERS_BUCKET#gs://}" RENDERS_PROJECT_NUMBER=""
declare -A RENDER_OBJECT=() RENDERS_AGENT_PRINTED=()
for writer in ${RENDER_WRITERS[@]+"${RENDER_WRITERS[@]}"}; do RENDER_OBJECT["serviceAccount:${writer%%=*}"]="${writer#*=}"; done
CHECK_STEP[renders]="live: render writers of ${RENDERS_BUCKET:-the renders bucket}"
CHECK_RESOURCE[renders]="//storage.googleapis.com/projects/_/buckets/$RENDERS_BUCKET_NAME"
CHECK_PERMS[renders]="${RENDER_PERMISSIONS[*]}"
CHECK_WITNESS[renders]="serviceAccount:$RENDERS_ADMIN"
if [ -z "$RENDERS_BUCKET" ]; then
  CHECK_MISSING[renders]="no --renders-bucket: who could have written the renders and previews the code steps read is not read"
elif [ -z "$RENDERS_ADMIN" ]; then
  CHECK_MISSING[renders]="no --renders-admin: the bucket's applier, which the analysis must list, is not named"
elif [ "${#RENDER_WRITERS[@]}" -eq 0 ]; then
  CHECK_MISSING[renders]="no --render-writer: the renders' writers are not named"
elif [ -z "$RENDERS_PROJECT" ]; then
  CHECK_MISSING[renders]="no --renders-project: the bucket's project, whose own service agents hold its permissions, is not named"
fi
if [ -z "$PROJECT" ]; then
  for check in "${CHECKS[@]}"; do CHECK_MISSING[$check]="no --project: the project that runs the operator's cluster is not named"; done
fi
[ -n "$BROKER" ] || CHECK_MISSING[broker]=skip
# With no render or preview given there is nothing whose writers to read.
[ "$((${#RBAC_RENDERS[@]} + ${#SECRET_RENDERS[@]} + ${#IAM_PREVIEWS[@]}))" -gt 0 ] || CHECK_MISSING[renders]=skip

# iam_verdict CHECK MEMBER ROLE ATTACHED HOW [CONDITION]: sets VERDICT to ok (allowed), finding, or
# unknown (on the broker check, a member by UID that may be the broker's ServiceAccount, which the
# run cannot tell: broker_uid_verdict), with NOTE beside a finding, and for unknown the end of its
# line (uid_note). Each caller branches on all three, so unknown is never allowed. ATTACHED is the
# resource the binding is made on; HOW is `expanded` for a group the analysis lists the members of,
# `code` for a member a preview declares or empty; CONDITION is the binding's condition expression,
# empty for none. A `user:` member, a person, is judged as every other holder is: nobody holds the
# operator identity standing, a person included (INFRA-840's R16,
# dispatch://INFRA-840/spec#b-r-operator-minters), so no case below allows one. A `group:` member is
# a finding as the group, whatever its members: the group is the standing path, since whoever is
# added to it holds what it holds with no grant and no second person, so a group with no member
# today, or with accepted members alone, is as much a finding as any other. An expanded group's
# members are judged too, each on its own record (analysis.jq), so a person inside it is a finding
# by name beside the group's. On every other check than the broker's a member by UID, the broker's
# too, is judged as any member is, as the broker's name member is.
iam_verdict() {
  local check="$1" member="$2" role="$3" attached="$4" how="$5" condition="${6:-}" object
  VERDICT=finding NOTE=""
  case "$member" in
    group:*)
      case "$how" in
        expanded) NOTE=" (a group: whoever is added to it holds this, so it is a finding whatever its members; each member is judged too)" ;;
        code) NOTE=" (a group: whoever is added to it holds this, so it is a finding whatever its members)" ;;
        *) NOTE=" (a group the analysis lists no member of: an empty group, or one whose members it could not read; a finding either way)" ;;
      esac
      return
      ;;
  esac
  if service_agent "$member"; then VERDICT=ok; return; fi
  NOTE="$AGENT_NOTE"
  case "$check" in
    gsa)
      # The operator's own Workload Identity member is the account being itself. The broker's
      # roles/iam.serviceAccountTokenCreator here, by which it mints the secret ENVOY_OPERATOR's
      # token, as its account or as its Workload Identity principal (broker_principal), is no
      # exception: the broker is a job that can mint with no second person approving that use at
      # that time, and no automated job holds the operator identity (INFRA-840's R16). It is an open
      # route until R16's grant door exists (INFRA-840's check c-operator-grant-door, plan task
      # t-e-55), and the finding says so.
      if [ "$member" = "$WI_MEMBER" ]; then VERDICT=ok; return; fi
      if { { [ -n "$BROKER" ] && [ "$member" = "serviceAccount:$BROKER" ]; } || broker_principal "$member"; } &&
        [ "$role" = roles/iam.serviceAccountTokenCreator ] && [[ "$attached" == */serviceAccounts/"$GSA" ]]; then
        NOTE="$NOTE, the secrets broker's minting grant: it mints the operator's token with no second person approving each use, an open route until INFRA-840's grant door exists"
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
    renders)
      if [ "$member" = "serviceAccount:$RENDERS_ADMIN" ]; then
        VERDICT=ok
      elif [ -n "$RENDERS_PROJECT_NUMBER" ] &&
        [[ "$member" =~ ^serviceAccount:service-$RENDERS_PROJECT_NUMBER@(gcp-sa-[a-z0-9-]+|serverless-robot-prod|compute-system|container-engine-robot|dataflow-service-producer-prod)\.iam\.gserviceaccount\.com$ ]]; then
        VERDICT=ok
        if [ -z "${RENDERS_AGENT_PRINTED["$member $role $attached"]:-}" ]; then
          RENDERS_AGENT_PRINTED["$member $role $attached"]=1
          echo "ACCEPTED $member: $role, granted at $attached, a Google service agent of the renders bucket's project $RENDERS_PROJECT (number $RENDERS_PROJECT_NUMBER), accepted by ${CHECK_STEP[renders]} alone"
        fi
      elif [ -n "${RENDER_OBJECT[$member]:-}" ]; then
        object="projects/_/buckets/$RENDERS_BUCKET_NAME/objects/${RENDER_OBJECT[$member]}"
        if [ "$condition" = "resource.name == \"$object\"" ] || [ "$condition" = "resource.name == '$object'" ]; then
          VERDICT=ok
        else
          NOTE="$NOTE, a render writer whose binding is not held to writes ${RENDER_OBJECT[$member]} only by the condition resource.name == \"$object\"${condition:+ (its condition: $condition)}"
        fi
      fi
      ;;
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
# broker_principal MEMBER: whether MEMBER is a Workload Identity principal of the broker's
# ServiceAccount (--broker-workload): its member by name, serviceAccount:<pool>.svc.id.goog[<ns>/
# <name>] (BROKER_WI_MEMBER); the same principal in its subject form,
# principal://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>.svc.id.goog/subject/ns/<ns>/sa/<name>,
# of the pool, its number the pool project's where the run read it (the pool's name already names
# the project); or its member by UID, once the run read both the UID and the number (broker_uid's
# yes).
broker_principal() {
  [ -n "$BROKER_WORKLOAD" ] || return 1
  [ "$1" != "$BROKER_WI_MEMBER" ] || return 0
  if [[ "$1" =~ ^principal://iam\.googleapis\.com/projects/([^/]+)/locations/global/workloadIdentityPools/([^/]+)/subject/ns/([^/]+)/sa/([^/]+)$ ]]; then
    [ "${BASH_REMATCH[2]}" = "$POOL_PROJECT.svc.id.goog" ] && [ "${BASH_REMATCH[3]}/${BASH_REMATCH[4]}" = "$BROKER_WORKLOAD" ] &&
      { [ -z "$POOL_NUMBER" ] || [ "${BASH_REMATCH[1]}" = "$POOL_NUMBER" ]; }
    return
  fi
  broker_uid "$1"
  [ "$BROKER_UID_MATCH" = yes ]
}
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
    role_refused "$1"
  else
    role_perms_parse "$1"
    return
  fi
  printf '%s' "$ROLE_ERROR" >"$ROLE_FILE.error"
  return 1
}
# role_perms_batch ROLE...: describes each unread ROLE in order with `gcloud iam roles describe`,
# parses their answers in one jq into each role's ROLE_FILE, and falls back to role_perms_parse for
# any role that jq cannot answer exactly, so role_perms finds each file or .error already written.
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
# role_listed PERMISSION: whether the role file ROLE_FILE (role_file, role_perms) lists PERMISSION.
# Each role file is read into ROLE_LISTED once, every line of it, a last one no line break ends too,
# so a preview's many bindings of one role start no process. Its callers run it as a condition,
# where errexit is off, so a file it cannot read stops the run here, first printing an UNKNOWN
# naming the role's file (exit 2, which on_exit reads as UNKNOWN too), never reading as a role
# that lists nothing. The cache holds a file as it was when first read,
# which is right because each role file is written before it is first read: role_perms writes one
# only where none exists, and step-code-iam.sh writes every custom role of the previews before its
# first role_granted.
declare -A ROLE_READ=() ROLE_LISTED=()
role_listed() {
  local permission
  if [ -z "${ROLE_READ[$ROLE_FILE]:-}" ]; then
    { while IFS= read -r permission || [ -n "$permission" ]; do ROLE_LISTED["$ROLE_FILE $permission"]=1; done <"$ROLE_FILE"; } || {
      unknown run "the permissions file of role ${ROLE_FILE##*/} (role_perms) could not be read, so whether it lists a permission is unread"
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
# role_refused ROLE: sets ROLE_ERROR to why `gcloud iam roles describe ROLE` was refused, the first
# line of its stderr ($WORK/role.err), for role_perms and role_perms_batch alike.
role_refused() { ROLE_ERROR="gcloud iam roles describe $1 was refused (it needs iam.roles.get for a custom role): $(first_line "$WORK/role.err")"; }
