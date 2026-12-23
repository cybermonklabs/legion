# shellcheck shell=bash
# shellcheck disable=SC2034,SC2153,SC2154 # globals set and read across the sourced files, in operator-token-minters.sh's order

system_namespace() { case "$1" in kube-system | gke-* | gmp-*) return 0 ;; *) return 1 ;; esac; }
declare -A KNOWN_NUMBERS=() KNOWN_PROJECTS=()
know_project() {
  local number
  [ -n "$1" ] && [ -z "${KNOWN_PROJECTS[$1]:-}" ] || return 0
  KNOWN_PROJECTS[$1]=1
  number="$(gcloud projects describe "$1" --format=json --quiet 2>/dev/null | jq -r '.projectNumber // ""' 2>/dev/null)" || true
  [ -z "$number" ] || KNOWN_NUMBERS[$number]="$1"
}
service_agent() {
  local named
  AGENT_NOTE=""
  if [[ "$1" =~ ^serviceAccount:service-([0-9]+)@(container-engine-robot|gcp-sa-gkehub|compute-system)\.iam\.gserviceaccount\.com$ ]]; then
    [ -z "${KNOWN_NUMBERS[${BASH_REMATCH[1]}]:-}" ] || return 0
    AGENT_NOTE=" (the service agent of project number ${BASH_REMATCH[1]}, none of the projects this check reads)"
  fi
  for named in ${SERVICE_AGENTS[@]+"${SERVICE_AGENTS[@]}"}; do
    [ "serviceAccount:$named" != "$1" ] || return 0
  done
  return 1
}
account_project() {
  if [[ "$1" =~ @([a-z][a-z0-9-]*)\.iam\.gserviceaccount\.com$ ]]; then ACCOUNT_PROJECT="${BASH_REMATCH[1]}"; else ACCOUNT_PROJECT="$PROJECT"; fi
}
account_project "$GSA"
GSA_PROJECT="$ACCOUNT_PROJECT"
account_project "$BROKER"
BROKER_PROJECT="$ACCOUNT_PROJECT"
WI_MEMBER="serviceAccount:$POOL_PROJECT.svc.id.goog[$NAMESPACE/$KSA]"
BROKER_WI_MEMBER=""
[ -z "$BROKER_WORKLOAD" ] || BROKER_WI_MEMBER="serviceAccount:$POOL_PROJECT.svc.id.goog[$BROKER_WORKLOAD]"
UID_MEMBER_FORM='^principal://iam\.googleapis\.com/projects/([^/]+)/locations/global/workloadIdentityPools/([^/]+)/kubernetes\.serviceaccount\.uid/([^/]+)$'
broker_uid() {
  BROKER_UID_MATCH=none
  [[ "$1" =~ $UID_MEMBER_FORM ]] || return 0
  BROKER_UID_MATCH=no
  [ -n "$BROKER_WORKLOAD" ] && [ "${BASH_REMATCH[2]}" = "$POOL_PROJECT.svc.id.goog" ] || return 0
  [ -z "$BROKER_UID" ] || [ "${BASH_REMATCH[3]}" = "$BROKER_UID" ] || return 0
  [ -z "$POOL_NUMBER" ] || [ "${BASH_REMATCH[1]}" = "$POOL_NUMBER" ] || return 0
  if [ -n "$BROKER_UID" ] && [ -n "$POOL_NUMBER" ]; then
    BROKER_UID_MATCH=yes
  else
    BROKER_UID_MATCH=unread
  fi
}

k8s_subject() {
  local kind="$1" ns="$2" name="$3"
  SUBJECT_OK=false
  case "$kind" in
    ServiceAccount)
      SUBJECT="system:serviceaccount:$ns:$name"
      if system_namespace "$ns"; then SUBJECT_OK=true; fi
      ;;
    Group)
      SUBJECT="group:$name"
      case "$name" in
        system:serviceaccounts | system:serviceaccounts:* | system:authenticated | system:unauthenticated | system:masters) ;;
        *) SUBJECT_OK=true ;;
      esac
      ;;
    User)
      case "$name" in
        system:serviceaccount:*:*)
          SUBJECT="$name"
          ns="${name#system:serviceaccount:}"
          if system_namespace "${ns%%:*}"; then SUBJECT_OK=true; fi
          ;;
        system:anonymous) SUBJECT="user:$name" ;;
        system:*) SUBJECT="user:$name" SUBJECT_OK=true ;;
        *.gserviceaccount.com)
          SUBJECT="serviceAccount:$name"
          if { [ -n "$GSA" ] && [ "$name" = "$GSA" ]; } || service_agent "$SUBJECT"; then SUBJECT_OK=true; fi
          ;;
        *)
          SUBJECT="user:$name"
          if [[ "$name" =~ ^[^@/:[:space:]]+@[^@/:[:space:]]+\.[^@/:[:space:]]+$ ]]; then SUBJECT_OK=true; fi
          ;;
      esac
      ;;
    *) SUBJECT="$kind:$name" ;;
  esac
}
own_group() { case "$1" in system:serviceaccounts | system:serviceaccounts:* | system:authenticated | system:unauthenticated) return 0 ;; *) return 1 ;; esac; }
know_project "$PROJECT"
know_project "$POOL_PROJECT"
