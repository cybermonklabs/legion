#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
die() { echo "serve.sh: $*" >&2; exit 1; }
session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
title=${PREVIEW_TITLE:-Dispatch preview}
hostname=${PREVIEW_HOSTNAME:-dispatch-preview}
mode=${1:-}
profile=()
case "$mode" in
  build | serve)
    profile=(PREVIEW_NAMESPACE PREVIEW_MANAGED_BY PREVIEW_OWNER PREVIEW_PROJECT
      PREVIEW_SESSION_LABEL PREVIEW_SESSION_TITLE_ANNOTATION PREVIEW_COMMIT_ANNOTATION
      PREVIEW_KIND_LABEL PREVIEW_SIZE_ANNOTATION)
    if [ "$mode" = build ]; then
      profile+=(PREVIEW_BUILD_JOB_PREFIX)
    else
      profile+=(PREVIEW_SERVE_JOB_PREFIX PREVIEW_TAILSCALE_TAG)
    fi
    ;;
  finish) profile=(PREVIEW_NAMESPACE PREVIEW_FINISH_JOB_PREFIX) ;;
esac
deployment=()
for var in "${profile[@]}"; do
  value=${!var:-}
  [ -n "$value" ] || die "set $var in the preview deployment profile"
  deployment+=("$var=$value")
done
if ((${#profile[@]})); then
  : "${KUBECONFIG:?set KUBECONFIG to a kubeconfig whose current context is the MultiKueue manager}"
fi
if [[ $mode == build || $mode == serve ]]; then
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
  local managed
  managed=$(kubectl -n "$PREVIEW_NAMESPACE" create --dry-run=server -f "$1" -o jsonpath='{.spec.managedBy}')
  [ "$managed" = "$PREVIEW_MANAGED_BY" ] ||
    die "the dry run of $1 returned spec.managedBy '$managed', expected '$PREVIEW_MANAGED_BY'"
  kubectl -n "$PREVIEW_NAMESPACE" create -f "$1" -o jsonpath='{.metadata.name}'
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
    manifest=$(mktemp --suffix=.yaml)
    trap 'rm -f "$manifest"' EXIT
    render build-job.yaml "${deployment[@]}" COMMIT="$commit" SESSION="$session" TITLE="$title" PREVIEW_BUCKET="$PREVIEW_BUCKET" \
      ARCHIVE_PREFIX="${archive_prefix//\$/\$\$}" > "$manifest"
    job=$(create "$manifest")
    echo "PREVIEW-CREATED job=$job" >&2
    line=$(follow "$job" 'PREVIEW-BUILT ')
    printf '%s\n' "${line#PREVIEW-BUILT }" > "$receipt"
    echo "PREVIEW-BUILT job=$job receipt=$receipt $(< "$receipt")"
    kubectl -n "$PREVIEW_NAMESPACE" delete job "$job" > /dev/null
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
    manifest=$(mktemp --suffix=.yaml)
    trap 'rm -f "$manifest"' EXIT
    render serve-job.yaml "${deployment[@]}" SESSION="$session" TITLE="$title" HOSTNAME="$hostname" \
      COMMIT="$commit" PREVIEW_BUCKET="$PREVIEW_BUCKET" ARCHIVE_OBJECT="${object//\$/\$\$}" \
      ARCHIVE_GENERATION="$generation" ARCHIVE_SHA256="$sha256" PREVIEW_TAILSCALE_CLIENT_IDS="${clients//\$/\$\$}" \
      PREVIEW_SERVICE_ACCOUNT="$PREVIEW_SERVICE_ACCOUNT" PREVIEW_TAILNET_TOKEN_AUDIENCE="$PREVIEW_TAILNET_TOKEN_AUDIENCE" > "$manifest"
    job=$(create "$manifest")
    echo "PREVIEW-CREATED job=$job" >&2
    line=$(follow "$job" 'PREVIEW-OPEN ')
    echo "PREVIEW-READY job=$job ${line#PREVIEW-OPEN }"
    ;;
  copy)
    address=${2:?usage: serve.sh copy <address> <scope file>}
    scope=${3:?usage: serve.sh copy <address> <scope file>}
    [ -f "$scope" ] && [ -r "$scope" ] || die "cannot read copy scope: $scope"
    exec bun "$here/preview-copy.ts" --scope "$scope" --preview "$address"
    ;;
  finish)
    job=${2:?usage: serve.sh finish <job>}
    [[ $job == "$PREVIEW_FINISH_JOB_PREFIX"* ]] || die "$job is no preview Job"
    kubectl -n "$PREVIEW_NAMESPACE" delete job -- "$job"
    ;;
  *) die "usage: serve.sh build <commit> <receipt file> | serve <receipt file> | copy <address> <scope file> | finish <job>" ;;
esac
