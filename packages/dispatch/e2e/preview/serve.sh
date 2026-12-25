#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
die() { echo "serve.sh: $*" >&2; exit 1; }
session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
title=${PREVIEW_TITLE:-Dispatch preview with copied issues}
if [ "${1:-}" != copy ]; then
  : "${KUBECONFIG:?set KUBECONFIG to a kubeconfig whose current context is the MultiKueue manager}"
  manager=$(kubectl config current-context)
fi

render() {
  local template=$1 text pair slot key marker="[']@[A-Z][A-Z0-9_]*@[']"
  local -A values=()
  text=$(< "$here/$template")
  shift
  for pair; do
    values["${pair%%=*}"]=$(jq -nc --arg value "${pair#*=}" '$value')
  done
  while [[ $text =~ $marker ]]; do
    slot=${BASH_REMATCH[0]}
    key=${slot:2:-2}
    [[ ${values[$key]+set} ]] || die "$template has no value for $key"
    printf '%s%s' "${text%%"$slot"*}" "${values[$key]}"
    text=${text#*"$slot"}
  done
  printf '%s\n' "$text"
}

require_archive_bucket() {
  [[ ${PREVIEW_ARCHIVE_BUCKET:-} =~ ^[a-z0-9][a-z0-9._-]*[a-z0-9]$ ]] ||
    die "set PREVIEW_ARCHIVE_BUCKET to the bucket name without gs:// or a path"
}

read_receipt() {
  local fields
  fields=$(jq -ers '
    select(length == 1) | .[0]
    | select(.commit | strings | test("^[0-9a-f]{40}\\z"))
    | select(.object | strings | test("^gs://[a-z0-9._-]+/[A-Za-z0-9._/-]+\\z"))
    | select(.generation | strings | test("^[1-9][0-9]*\\z"))
    | select(.sha256 | strings | test("^[0-9a-f]{64}\\z"))
    | [.commit, .object, .generation, .sha256] | @tsv
  ' "$1") || die "invalid build receipt: $1"
  IFS=$'\t' read -r commit archive_object generation sha256 <<< "$fields"
  [[ $archive_object == "gs://$PREVIEW_ARCHIVE_BUCKET/"?* ]] ||
    die "the receipt's object is not in PREVIEW_ARCHIVE_BUCKET"
}

create() {
  local managed
  managed=$(kubectl -n builds create --dry-run=server -f "$1" -o jsonpath='{.spec.managedBy}')
  [ "$managed" = kueue.x-k8s.io/multikueue ] || die "the dry run of $1 is not managed by MultiKueue: '$managed'"
  kubectl -n builds create -f "$1" -o jsonpath='{.metadata.name}'
}

follow() {
  local job=$1 marker=$2 ctx='' pod='' log
  log=$(mktemp)
  while [ -z "$ctx" ]; do
    for candidate in $(kubectl config get-contexts -o name); do
      [ "$candidate" = "$manager" ] && continue
      if kubectl --context "$candidate" -n builds get job "$job" > /dev/null 2>&1; then ctx=$candidate; fi
    done
    [ -n "$ctx" ] || sleep 10
  done
  while [ -z "$pod" ]; do
    pod=$(kubectl --context "$ctx" -n builds get pods -l "batch.kubernetes.io/job-name=$job" \
      --sort-by=.metadata.creationTimestamp -o jsonpath='{.items[-1:].metadata.name}')
    [ -n "$pod" ] || sleep 5
  done
  echo "PREVIEW-POD job=$job pod=$pod context=$ctx" >&2
  local follower='' phase
  until grep -q "^$marker" "$log"; do
    if [ -z "$follower" ] || ! kill -0 "$follower" 2> /dev/null; then
      grep -q "^$marker" "$log" && break
      if ! phase=$(kubectl --context "$ctx" -n builds get pod "$pod" -o jsonpath='{.status.phase}' 2> "$log.err"); then
        if grep -q NotFound "$log.err"; then phase=Gone; else phase=Unread; fi
      fi
      case $phase in
        Succeeded | Failed | Gone) die "$job's pod ended ($phase) with no $marker line" ;;
        Unread)
          sleep 2
          continue
          ;;
      esac
      kubectl --context "$ctx" -n builds logs -f "pod/$pod" > "$log" 2>&1 &
      follower=$!
      tail -n +1 -f --pid="$follower" "$log" >&2 &
    fi
    sleep 2
  done
  [ -z "$follower" ] || kill "$follower" 2> /dev/null || true
  grep -m1 "^$marker" "$log"
  rm -f "$log" "$log.err"
}

case "${1:-}" in
  build)
    commit=${2:?usage: serve.sh build <commit> <receipt file>}
    receipt=${3:?usage: serve.sh build <commit> <receipt file>}
    [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the commit must be 40 hex characters"
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    require_archive_bucket
    manifest=$(mktemp --suffix=.yaml)
    render build-job.yaml COMMIT="$commit" SESSION="$session" TITLE="$title" \
      ARCHIVE_BUCKET="$PREVIEW_ARCHIVE_BUCKET" \
      ARCHIVE_PREFIX="out/infra/dispatch-preview/$commit/$(date -u +%Y%m%dT%H%M%SZ)" > "$manifest"
    job=$(create "$manifest")
    echo "PREVIEW-CREATED job=$job" >&2
    line=$(follow "$job" 'PREVIEW-BUILT ')
    printf '%s\n' "${line#PREVIEW-BUILT }" > "$receipt"
    echo "PREVIEW-BUILT job=$job receipt=$receipt $(< "$receipt")"
    kubectl -n builds delete job "$job" > /dev/null
    ;;
  serve)
    receipt=${2:?usage: serve.sh serve <receipt file>}
    require_archive_bucket
    : "${PREVIEW_HOSTNAME:?set PREVIEW_HOSTNAME to the Tailscale node name for this preview}" \
      "${PREVIEW_SERVICE_ACCOUNT:?set PREVIEW_SERVICE_ACCOUNT to the admitted Kubernetes ServiceAccount name}" \
      "${PREVIEW_TAILSCALE_AUDIENCE:?set PREVIEW_TAILSCALE_AUDIENCE to the configured token audience}"
    for var in PREVIEW_DISPATCH_ISSUER PREVIEW_CENTRAL_ISSUER; do
      [[ ${!var:-} == https://?* ]] || die "set $var to the exact issuer URL configured for its worker's identity"
    done
    [[ $PREVIEW_DISPATCH_ISSUER != "$PREVIEW_CENTRAL_ISSUER" ]] || die "the two worker issuer URLs must differ"
    for var in PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL; do
      [[ ${!var:-} =~ ^[A-Za-z0-9_-]+$ ]] || die "set $var to the client ID configured for its worker's identity"
    done
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    read_receipt "$receipt"
    manifest=$(mktemp --suffix=.yaml)
    render serve-job.yaml SESSION="$session" TITLE="$title" HOSTNAME="$PREVIEW_HOSTNAME" \
      ARCHIVE_BUCKET="$PREVIEW_ARCHIVE_BUCKET" \
      COMMIT="$commit" ARCHIVE_OBJECT="$archive_object" ARCHIVE_GENERATION="$generation" ARCHIVE_SHA256="$sha256" \
      SERVICE_ACCOUNT="$PREVIEW_SERVICE_ACCOUNT" AUDIENCE="$PREVIEW_TAILSCALE_AUDIENCE" \
      DISPATCH_ISSUER="$PREVIEW_DISPATCH_ISSUER" CENTRAL_ISSUER="$PREVIEW_CENTRAL_ISSUER" \
      CLIENT_ID_DISPATCH="$PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH" \
      CLIENT_ID_CENTRAL="$PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL" > "$manifest"
    job=$(create "$manifest")
    rm -f "$manifest"
    echo "PREVIEW-CREATED job=$job" >&2
    line=$(follow "$job" 'PREVIEW-OPEN ')
    echo "PREVIEW-READY job=$job ${line#PREVIEW-OPEN }"
    ;;
  copy)
    address=${2:?usage: serve.sh copy <address>}
    exec bun "$here/preview-copy.ts" --scope "$here/scope.json" --preview "$address"
    ;;
  finish)
    job=${2:?usage: serve.sh finish <job>}
    [[ $job == dispatch-preview-* ]] || die "$job is no preview Job"
    kubectl -n builds delete job "$job"
    ;;
  *) die "usage: serve.sh build <commit> <receipt file> | serve <receipt file> | copy <address> | finish <job>" ;;
esac
