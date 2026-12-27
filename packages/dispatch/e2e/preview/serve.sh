#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
die() { echo "serve.sh: $*" >&2; exit 1; }
readonly job_marker_key=legion.cybermonklabs.github.io/dispatch-preview
readonly token_pattern='[0-9a-f]{64}'
readonly dns_label='[a-z0-9]([-a-z0-9]*[a-z0-9])?'
readonly job_name_pattern="^$dns_label(\.$dns_label)*$"
readonly uid_pattern='[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}'
session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
title=${PREVIEW_TITLE:-Dispatch preview}
hostname=${PREVIEW_HOSTNAME:-dispatch-preview}
mode=${1:-}
profile=()
case "$mode" in
  build | serve)
    profile=(PREVIEW_NAMESPACE PREVIEW_MANAGED_BY PREVIEW_OWNER PREVIEW_PROJECT
      PREVIEW_SESSION_LABEL PREVIEW_SESSION_TITLE_ANNOTATION PREVIEW_COMMIT_ANNOTATION
      PREVIEW_KIND_LABEL PREVIEW_SIZE_ANNOTATION PREVIEW_COMPUTE_LABEL PREVIEW_STORAGE_CLASS)
    if [ "$mode" = build ]; then
      profile+=(PREVIEW_BUILD_JOB_PREFIX PREVIEW_BUILD_CLASS PREVIEW_BUILD_RUNTIME)
    else
      profile+=(PREVIEW_SERVE_JOB_PREFIX PREVIEW_TAILSCALE_TAG PREVIEW_SERVE_CLASS)
    fi
    ;;
  finish) profile=(PREVIEW_NAMESPACE PREVIEW_FINISH_JOB_PREFIX) ;;
esac
deployment=("JOB_MARKER_KEY=$job_marker_key")
for var in "${profile[@]}"; do
  value=${!var:-}
  [ -n "$value" ] || die "set $var in the preview deployment profile"
  deployment+=("$var=$value")
done
if ((${#profile[@]})); then
  [[ ${#PREVIEW_NAMESPACE} -le 63 && $PREVIEW_NAMESPACE =~ ^$dns_label$ ]] ||
    die "PREVIEW_NAMESPACE must be a Kubernetes namespace name"
  : "${KUBECONFIG:?set KUBECONFIG to a kubeconfig whose current context is the MultiKueue manager}"
fi
if [[ $mode == build || $mode == serve ]]; then
  [[ $PREVIEW_SESSION_TITLE_ANNOTATION != "$job_marker_key" && $PREVIEW_COMMIT_ANNOTATION != "$job_marker_key" ]] ||
    die "$job_marker_key is reserved for preview Job ownership"
  manager=$(kubectl config current-context)
fi

render() {
  local template=$1 text pair marker key pattern="'@([A-Z_]+)@'"
  local -A values=()
  text=$(< "$here/$template")
  shift
  for pair; do values[${pair%%=*}]=${pair#*=}; done
  while [[ $text =~ $pattern ]]; do
    marker=${BASH_REMATCH[0]}
    key=${BASH_REMATCH[1]}
    [[ ${values[$key]+set} ]] || die "$template keeps $marker unfilled"
    printf '%s' "${text%%"$marker"*}"
    jq -nj --arg value "${values[$key]}" '$value | @json'
    text=${text#*"$marker"}
  done
  printf '%s\n' "$text"
}

require_bucket() {
  [[ ${PREVIEW_BUCKET:-} =~ ^[a-z0-9][a-z0-9._-]+[a-z0-9]$ ]] ||
    die "set PREVIEW_BUCKET to a Google Cloud Storage bucket name"
}

create() {
  local manifest=$1 managed
  managed=$(kubectl --context "$manager" -n "$PREVIEW_NAMESPACE" create --dry-run=server -f "$manifest" -o jsonpath='{.spec.managedBy}')
  [ "$managed" = "$PREVIEW_MANAGED_BY" ] ||
    die "the dry run of $manifest returned spec.managedBy '$managed', expected '$PREVIEW_MANAGED_BY'"
  kubectl --context "$manager" -n "$PREVIEW_NAMESPACE" create -f "$manifest" -o json
}

validate_job_name() {
  [[ ${#1} -le 253 && $1 =~ $job_name_pattern ]] || die "expected a Kubernetes Job name"
}

prepare_preview_state() {
  local state_root=${XDG_STATE_HOME:-${HOME:?}/.local/state} directory permissions
  preview_state=$state_root/legion/dispatch-preview
  [[ $state_root == /* ]] || die "the preview ownership state path must be absolute"
  for directory in "$state_root" "$state_root/legion" "$preview_state"; do
    if [[ $mode != finish && ! -e $directory && ! -L $directory ]]; then
      (umask 077; mkdir -p -- "$directory") || die "cannot create preview ownership state"
    fi
    [[ -d $directory && ! -L $directory && -O $directory ]] ||
      die "preview ownership state needs an account-owned directory: $directory"
    permissions=$(stat -c '%a' -- "$directory")
    (( (8#$permissions & 022) == 0 )) ||
      die "preview ownership state must not be writable by other accounts: $directory"
  done
  [[ $permissions == 700 ]] || die "preview ownership state requires mode 0700: $preview_state"
}

preview_job_identity() {
  jq -ers --arg namespace "$PREVIEW_NAMESPACE" --arg marker "$job_marker_key" \
    --arg uid "$uid_pattern" --arg token "$token_pattern" '
      select(length == 1) | .[0]
      | select(.apiVersion == "batch/v1" and .kind == "Job") | .metadata
      | select(.namespace == $namespace)
      | [.name, .uid, .annotations[$marker]]
      | select(all(.[]; type == "string"))
      | select((.[0] | test("\\A[a-z0-9][-a-z0-9.]*\\z"))
          and (.[1] | test("\\A" + $uid + "\\z"))
          and (.[2] | test("\\A" + $token + "\\z")))
      | @tsv
    ' 2>/dev/null
}

record_preview_job() (
  local temp
  umask 077
  temp=$(mktemp -- "$preview_state/.ownership.XXXXXXXXXX") || return
  trap 'rm -f -- "$temp"' EXIT
  jq -Rsce --arg name "$job" --arg namespace "$PREVIEW_NAMESPACE" --arg context "$manager" --arg uid "$uid" \
    --arg run_id "$run_id" \
    '{name: $name, namespace: $namespace, context: $context, uid: $uid, run_id: $run_id, token: rtrimstr("\n")}' \
    <<< "$job_token" > "$temp" || return
  ln -T -- "$temp" "$preview_state/$run_id.json"
)

mint_preview_value() {
  local value
  value=$(od -v -An -N32 -tx1 /dev/urandom | tr -d '[:space:]') || die "could not generate preview $1"
  [[ $value =~ ^$token_pattern$ ]] || die "could not generate preview $1"
  printf '%s\n' "$value"
}

prepare_preview_job() {
  prepare_preview_state
  run_id=$(mint_preview_value "run ID")
  job_token=$(mint_preview_value "ownership token")
  [[ $run_id != "$job_token" ]] || die "preview run ID must differ from its ownership token"
  deployment+=("JOB_MARKER_VALUE=$job_token")
}

create_preview_job() {
  local created identity token
  created=$(create "$1")
  identity=$(preview_job_identity <<< "$created") || die "creation did not return a preview Job name, UID and ownership token"
  IFS=$'\t' read -r job uid token <<< "$identity"
  validate_job_name "$job"
  [[ $token == "$job_token" ]] || die "$job did not retain its preview ownership token"
  record_preview_job || die "could not record ownership of $job"
}

delete_preview_job() {
  local job=$1 run_id=$2 created_uid=${3:-} record identity name uid ownership options
  record=$(kubectl --context "$manager" -n "$PREVIEW_NAMESPACE" get job -o json -- "$job")
  identity=$(preview_job_identity <<< "$record") || die "cannot verify preview Job ownership and UID for $job"
  IFS=$'\t' read -r name uid _ <<< "$identity"
  [[ $name == "$job" ]] || die "the ownership lookup did not return Job $job"
  [[ -z $created_uid || $uid == "$created_uid" ]] || die "$job no longer has the Job UID returned by create"
  # This account-scoped check prevents selection of a Job the account did not record as a preview.
  # Another run's ID can finish its preview. Kubernetes delete permission allows direct deletion.
  # Caller isolation requires authenticated identities at the manager or a service that holds the delete credential.
  ownership=$preview_state/$run_id.json
  [[ -f $ownership && ! -L $ownership && -O $ownership && $(stat -c '%a' -- "$ownership") == 600 ]] ||
    die "no private preview ownership record for $job"
  jq -es --slurpfile saved "$ownership" --arg context "$manager" --arg marker "$job_marker_key" \
    --arg run_id "$run_id" '
    .[0].metadata as $job
    | $saved == [{name: $job.name, namespace: $job.namespace, context: $context, uid: $job.uid,
                  run_id: $run_id, token: $job.annotations[$marker]}]
  ' <<< "$record" > /dev/null 2>&1 || die "preview ownership record does not match $job"
  options=$(jq -nce --arg uid "$uid" \
    '{apiVersion: "v1", kind: "DeleteOptions", propagationPolicy: "Background", preconditions: {uid: $uid}}') ||
    die "could not construct UID-preconditioned deletion for $job"
  kubectl --context "$manager" delete --raw "/apis/batch/v1/namespaces/$PREVIEW_NAMESPACE/jobs/$job" -f - <<< "$options" || return
  rm -f -- "$ownership"
}

follow() {
  local job=$1 marker=$2 ctx='' pod='' log
  log=$(mktemp)
  while [ -z "$ctx" ]; do
    for candidate in $(kubectl config get-contexts -o name); do
      [ "$candidate" = "$manager" ] && continue
      if kubectl --context "$candidate" -n "$PREVIEW_NAMESPACE" get job "$job" > /dev/null 2>&1; then ctx=$candidate; fi
    done
    [ -n "$ctx" ] || sleep 10
  done
  while [ -z "$pod" ]; do
    pod=$(kubectl --context "$ctx" -n "$PREVIEW_NAMESPACE" get pods -l "batch.kubernetes.io/job-name=$job" \
      --sort-by=.metadata.creationTimestamp -o jsonpath='{.items[-1:].metadata.name}')
    [ -n "$pod" ] || sleep 5
  done
  echo "PREVIEW-POD job=$job pod=$pod context=$ctx" >&2
  local follower='' phase
  until grep -q "^$marker" "$log"; do
    if [ -z "$follower" ] || ! kill -0 "$follower" 2> /dev/null; then
      grep -q "^$marker" "$log" && break
      if ! phase=$(kubectl --context "$ctx" -n "$PREVIEW_NAMESPACE" get pod "$pod" -o jsonpath='{.status.phase}' 2> "$log.err"); then
        if grep -q NotFound "$log.err"; then phase=Gone; else phase=Unread; fi
      fi
      case $phase in
        Succeeded | Failed | Gone) die "$job's pod ended ($phase) with no $marker line" ;;
        Unread)
          sleep 2
          continue
          ;;
      esac
      kubectl --context "$ctx" -n "$PREVIEW_NAMESPACE" logs -f "pod/$pod" > "$log" 2>&1 &
      follower=$!
      tail -n +1 -f --pid="$follower" "$log" >&2 &
    fi
    sleep 2
  done
  [ -z "$follower" ] || kill "$follower" 2> /dev/null || true
  grep -m1 "^$marker" "$log"
  rm -f "$log" "$log.err"
}

case "$mode" in
  build)
    commit=${2:?usage: serve.sh build <commit> <receipt file>}
    receipt=${3:?usage: serve.sh build <commit> <receipt file>}
    [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the commit must be 40 hex characters"
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    require_bucket
    : "${PREVIEW_ARCHIVE_PREFIX:?set PREVIEW_ARCHIVE_PREFIX to the object prefix in PREVIEW_BUCKET}"
    archive_prefix="$PREVIEW_ARCHIVE_PREFIX/$commit/$(date -u +%Y%m%dT%H%M%SZ)"
    prepare_preview_job
    manifest=$(mktemp --suffix=.yaml)
    trap 'rm -f "$manifest"' EXIT
    render build-job.yaml "${deployment[@]}" COMMIT="$commit" SESSION="$session" TITLE="$title" PREVIEW_BUCKET="$PREVIEW_BUCKET" \
      ARCHIVE_PREFIX="${archive_prefix//\$/\$\$}" > "$manifest"
    create_preview_job "$manifest"
    echo "PREVIEW-CREATED job=$job run-id=$run_id" >&2
    line=$(follow "$job" 'PREVIEW-BUILT ')
    printf '%s\n' "${line#PREVIEW-BUILT }" > "$receipt"
    echo "PREVIEW-BUILT job=$job receipt=$receipt $(< "$receipt")"
    delete_preview_job "$job" "$run_id" "$uid" > /dev/null
    ;;
  serve)
    receipt=${2:?usage: serve.sh serve <receipt file>}
    require_bucket
    archive=$(jq -ces 'select(length == 1) | .[0] | objects' "$receipt") || die "expected one JSON object in the receipt"
    bucket_uri="gs://$PREVIEW_BUCKET/"
    object=$(jq -er '.object | strings' <<< "$archive") || die "the receipt has no archive object"
    [[ $object == "$bucket_uri"?* ]] || die "the archive object must be in PREVIEW_BUCKET ($PREVIEW_BUCKET)"
    commit=$(jq -er '.commit | strings' <<< "$archive") || die "the receipt has no commit"
    [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the receipt commit must be 40 hex characters"
    generation=$(jq -er '.generation | strings' <<< "$archive") || die "the receipt has no archive generation"
    [[ $generation =~ ^[1-9][0-9]*$ ]] || die "the receipt archive generation must be a positive integer"
    sha256=$(jq -er '.sha256 | strings' <<< "$archive") || die "the receipt has no SHA-256 checksum"
    [[ $sha256 =~ ^[0-9a-fA-F]{64}$ ]] || die "the receipt SHA-256 checksum must be 64 hex characters"
    # shellcheck source=packages/dispatch/e2e/preview/tailnet-join.sh
    . "$here/tailnet-join.sh"
    clients=$(preview_tailscale_clients 2> /dev/null) ||
      die "set PREVIEW_TAILSCALE_CLIENT_IDS to a JSON map of issuers to client IDs"
    : "${PREVIEW_SERVICE_ACCOUNT:?set PREVIEW_SERVICE_ACCOUNT to the Kubernetes service account for the serving Job}"
    : "${PREVIEW_TAILNET_TOKEN_AUDIENCE:?set PREVIEW_TAILNET_TOKEN_AUDIENCE to the audience trusted by the Tailscale workload identity}"
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    prepare_preview_job
    manifest=$(mktemp --suffix=.yaml)
    trap 'rm -f "$manifest"' EXIT
    render serve-job.yaml "${deployment[@]}" SESSION="$session" TITLE="$title" HOSTNAME="$hostname" \
      COMMIT="$commit" PREVIEW_BUCKET="$PREVIEW_BUCKET" ARCHIVE_OBJECT="${object//\$/\$\$}" \
      ARCHIVE_GENERATION="$generation" ARCHIVE_SHA256="$sha256" PREVIEW_TAILSCALE_CLIENT_IDS="${clients//\$/\$\$}" \
      PREVIEW_SERVICE_ACCOUNT="$PREVIEW_SERVICE_ACCOUNT" PREVIEW_TAILNET_TOKEN_AUDIENCE="$PREVIEW_TAILNET_TOKEN_AUDIENCE" > "$manifest"
    create_preview_job "$manifest"
    echo "PREVIEW-CREATED job=$job run-id=$run_id" >&2
    line=$(follow "$job" 'PREVIEW-OPEN ')
    echo "PREVIEW-READY job=$job ${line#PREVIEW-OPEN } run-id=$run_id"
    ;;
  copy)
    address=${2:?usage: serve.sh copy <address> <scope file>}
    scope=${3:?usage: serve.sh copy <address> <scope file>}
    [ -f "$scope" ] && [ -r "$scope" ] || die "cannot read copy scope: $scope"
    exec bun "$here/preview-copy.ts" --scope "$scope" --preview "$address"
    ;;
  finish)
    job=${2:?usage: serve.sh finish <job> <run-id>}
    run_id=${3:?usage: serve.sh finish <job> <run-id>}
    [[ $run_id =~ ^$token_pattern$ ]] || die "expected a 64-character preview run ID from the launch"
    validate_job_name "$job"
    [[ ${#PREVIEW_FINISH_JOB_PREFIX} -le 253 && $PREVIEW_FINISH_JOB_PREFIX =~ ^($dns_label\.)*([a-z0-9][-a-z0-9]*)?$ ]] ||
      die "PREVIEW_FINISH_JOB_PREFIX must be a Kubernetes Job name prefix"
    [[ $job == "$PREVIEW_FINISH_JOB_PREFIX"* ]] || die "$job is no preview Job"
    prepare_preview_state
    manager=$(kubectl config current-context)
    delete_preview_job "$job" "$run_id" > /dev/null
    echo "job.batch/$job deletion requested"
    ;;
  *) die "usage: serve.sh build <commit> <receipt file> | serve <receipt file> | copy <address> <scope file> | finish <job> <run-id>" ;;
esac
