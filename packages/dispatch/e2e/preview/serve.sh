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
# `serve` needs TAILSCALE_API_KEY: it mints a one-use, pre-authorized, ephemeral key for the
# pod's node, tagged tag:ghost-wispr, and revokes it once the node has joined. Members' devices,
# dev boxes, routed pods and the call pools' subnet reach that tag on 443; preview-proxy.ts answers
# members' own devices alone, and a tag of the preview's own needs agent-infra's root/. `copy` reads
# production with `dispatch api`, which carries this session's own credential; no production
# credential reaches the pod.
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
# line that starts with <marker>, which it prints last; it fails when the log ends without one.
# The Job waits on the manager until a worker admits it, so the worker and the pod are polled.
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
  kubectl --context "$ctx" -n builds logs -f "pod/$pod" --pod-running-timeout=30m | tee "$log" >&2 &
  local follower=$!
  until grep -q "^$marker" "$log"; do
    kill -0 "$follower" 2> /dev/null || { grep -q "^$marker" "$log" && break; die "$job's log ended with no $marker line"; }
    sleep 2
  done
  grep -m1 "^$marker" "$log"
  kill "$follower" 2> /dev/null || true
  rm -f "$log"
}

case "${1:-}" in
  build)
    commit=${2:?usage: serve.sh build <commit> <receipt file>}
    receipt=${3:?usage: serve.sh build <commit> <receipt file>}
    [[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the commit must be 40 hex characters"
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    manifest=$(mktemp --suffix=.yaml)
    render build-job.yaml COMMIT="$commit" SESSION="$session" TITLE="${title//\'/\'\'}" \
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
    : "${TAILSCALE_API_KEY:?serve mints the node key with TAILSCALE_API_KEY}"
    [ -n "$session" ] || die "set OMP_SESSION_ID to the session that owns the Job"
    key=$(jq -n '{capabilities: {devices: {create: {reusable: false, ephemeral: true, preauthorized: true,
        tags: ["tag:ghost-wispr"]}}}, expirySeconds: 3600, description: "Dispatch preview INFRA 6968"}' |
      curl -fsS -u "$TAILSCALE_API_KEY:" -H 'Content-Type: application/json' --data-binary @- \
        https://api.tailscale.com/api/v2/tailnet/-/keys)
    key_id=$(jq -r .id <<< "$key")
    revoke() { curl -fsS -u "$TAILSCALE_API_KEY:" -X DELETE "https://api.tailscale.com/api/v2/tailnet/-/keys/$key_id" > /dev/null || true; }
    trap revoke EXIT
    manifest=$(mktemp --suffix=.yaml)
    chmod 600 "$manifest"
    render serve-job.yaml SESSION="$session" TITLE="${title//\'/\'\'}" HOSTNAME="$hostname" \
      COMMIT="$(jq -r .commit "$receipt")" ARCHIVE_OBJECT="$(jq -r .object "$receipt")" \
      ARCHIVE_GENERATION="$(jq -r .generation "$receipt")" ARCHIVE_SHA256="$(jq -r .sha256 "$receipt")" \
      AUTHKEY="$(jq -r .key <<< "$key")" > "$manifest"
    unset key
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
