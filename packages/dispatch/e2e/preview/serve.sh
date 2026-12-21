#!/usr/bin/env bash
# A preview of Dispatch at one commit, with copies of production issues, on the tailnet
# (README.md). Run it from a dev box whose KUBECONFIG names the MultiKueue manager as its current
# context and each build worker as another context (README.md, "What you need").
#
#   serve.sh build <commit> <receipt file>   build the commit once; write the archive's receipt
#   serve.sh serve <receipt file>            serve that build; print PREVIEW-READY job=<job> <address>
#   serve.sh copy <address>                  copy scope.json's issues from production into it, at
#                                            http://127.0.0.1:8766/ through kubectl port-forward
#   serve.sh finish <job>                    delete a preview Job; its pod and node go with it
#
# `serve` needs the client ids of the two Tailscale identities that theorem-labs/agent-infra's root/
# declares for the serving Job, one for each build worker's token issuer: the root apply's outputs
# tailnetClientId-dispatch-preview-serve-dispatch-gke in PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH and
# tailnetClientId-dispatch-preview-serve-central-gke in PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL. A client
# id is not a credential: the pod joins as tag:dispatch-preview with its own ServiceAccount token
# (tailnet-join.sh), and no Tailscale key is minted or put in the Job. Members' devices alone reach
# that tag, on 443, and preview-proxy.ts answers them alone. `copy` reads production with
# `dispatch api`, which carries this session's own credential; no production credential reaches
# the pod.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
die() { echo "serve.sh: $*" >&2; exit 1; }
session=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-${PI_SESSION_ID:-}}}
title=${PREVIEW_TITLE:-Dispatch preview with copied issues (INFRA-6968)}
hostname=${PREVIEW_HOSTNAME:-dispatch-preview-infra-6968}
if [ "${1:-}" != copy ]; then
  : "${KUBECONFIG:?set KUBECONFIG to a kubeconfig whose current context is the MultiKueue manager}"
  manager=$(kubectl config current-context)
fi

# render <template> NAME=value...: the template with each @NAME@ filled; a name left is refused.
render() {
  local template=$1 text pair
  text=$(< "$here/$template")
  shift
  for pair; do text=${text//@${pair%%=*}@/${pair#*=}}; done
  if grep -o '@[A-Z_]*@' <<< "$text"; then die "$template keeps the names above unfilled"; fi
  printf '%s\n' "$text"
}

# create <manifest>: the Job's name, created on the manager after the server's dry run admits it
# as a MultiKueue Job.
create() {
  local managed
  managed=$(kubectl -n builds create --dry-run=server -f "$1" -o jsonpath='{.spec.managedBy}')
  [ "$managed" = kueue.x-k8s.io/multikueue ] || die "the dry run of $1 is not managed by MultiKueue: '$managed'"
  kubectl -n builds create -f "$1" -o jsonpath='{.metadata.name}'
}

# follow <job> <marker>: the Job's pod log, followed on the worker that runs its copy, to the first
# line that starts with <marker>, which it prints last; it fails when the pod ends without one.
# The Job waits on the manager until a worker admits it, so the worker and the pod are polled.
# `kubectl logs -f` ends at once while the container has not started, and again when it ends, so
# it is started again until the marker is read or the pod has ended; each start reads the log from
# its beginning.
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
      # Only NotFound means the pod is gone; any other refused read is asked again.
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
      # Shown as it arrives; tail stops with the follow it reads.
      tail -n +1 -f --pid="$follower" "$log" >&2 &
    fi
    sleep 2
  done
  [ -z "$follower" ] || kill "$follower" 2> /dev/null || true
  grep -m1 "^$marker" "$log"
  rm -f "$log" "$log.err"
}

if [[ ${1:-} == build || ${1:-} == serve ]]; then
  archive_bucket=${PREVIEW_ARCHIVE_BUCKET:-}
  [[ $archive_bucket =~ ^[a-z0-9][a-z0-9._-]*$ ]] ||
    die 'set PREVIEW_ARCHIVE_BUCKET to the build bucket name'
fi

case "${1:-}" in
  build)
    commit=${2:?usage: serve.sh build <commit> <receipt file>}
    receipt=${3:?usage: serve.sh build <commit> <receipt file>}
    [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the commit must be 40 hex characters"
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    manifest=$(mktemp --suffix=.yaml)
    render build-job.yaml COMMIT="$commit" SESSION="$session" TITLE="${title//\'/\'\'}" \
      ARCHIVE_BUCKET="$archive_bucket" \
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
    for var in PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL; do
      [[ ${!var:-} =~ ^[A-Za-z0-9_-]+$ ]] || die "set $var to the root apply's client id of its identity (README.md, \"What you need\")"
    done
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    archive_object=$(jq -er '.object' "$receipt")
    [[ $archive_object == "gs://$archive_bucket/"?* ]] ||
      die 'the receipt object is not in PREVIEW_ARCHIVE_BUCKET'
    manifest=$(mktemp --suffix=.yaml)
    render serve-job.yaml SESSION="$session" TITLE="${title//\'/\'\'}" HOSTNAME="$hostname" \
      COMMIT="$(jq -r .commit "$receipt")" ARCHIVE_BUCKET="$archive_bucket" \
      ARCHIVE_OBJECT="${archive_object//\'/\'\'}" \
      ARCHIVE_GENERATION="$(jq -r .generation "$receipt")" ARCHIVE_SHA256="$(jq -r .sha256 "$receipt")" \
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
