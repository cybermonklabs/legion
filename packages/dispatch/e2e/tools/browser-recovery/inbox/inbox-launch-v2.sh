#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
runner=${BROWSER_REMOTE_RUNNER_DIR:?}
private=$(realpath -e -- "${2:?provide the private kubeconfig directory}")
[[ $private = /dev/shm/kube.* && -d $private && ! -L $2 ]]
export KUBECONFIG="$private/config"
manager=$(<"$root/manager")
test -n "$manager"
mode=${1:?supply dry, admit or submit}
case "$mode" in
  dry)
    gcloud container clusters get-credentials "${BROWSER_BUILD_MANAGER_CLUSTER:?}" --location "${BROWSER_BUILD_MANAGER_LOCATION:?}" --project "${BROWSER_BUILD_CLOUD_PROJECT:?}"
    test -n "$(kubectl --context="$manager" get multikueueconfigs -o name)"
    kubectl --context="$manager" -n builds auth can-i create jobs
    options=(--dry-run)
    ;;
  admit)
    kubectl --context="$manager" -n builds create --dry-run=server -f "$root/inbox-v2-dry.job.json" -o json |
      jq -e --arg session "${OMP_SESSION_ID:?}" --arg owner "${BROWSER_BUILD_OWNER:?}" '
        select(.spec.managedBy == "kueue.x-k8s.io/multikueue") |
        select(.metadata.labels.owner == $owner) |
        select(.metadata.labels["theorem.dev/omp-session"] == $session) |
        {managedBy: .spec.managedBy, owner: .metadata.labels.owner, session: .metadata.labels["theorem.dev/omp-session"]}' |
      tee "$root/inbox-v2-admission.json"
    sha256sum "$root/inbox-pilot-v2.sh" >"$root/inbox-v2-admitted-input.sha256"
    exit 0
    ;;
  submit)
    test -s "$root/inbox-v2-admission.json"
    sha256sum -c "$root/inbox-v2-admitted-input.sha256"
    mkdir -- "$root/inbox-v2-submitted.claim"
    options=()
    ;;
  *) exit 2 ;;
esac
kubectl config use-context "$manager"
printf '%s  %s\n' b02a219ebc302f3d38325996e7e5f34dccba6d7a06be63f710a20bbb23065473 "$runner/legion-remote-test.sh" | sha256sum -c -
exec env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$private" PATH="$runner:$PATH" \
  bash "$runner/legion-remote-test.sh" "${options[@]}" \
  --ref 6aad29e32c440c9bcfb50eaf155a82f9d375d913 --namespace builds --class "${BROWSER_BUILD_CLASS:?}" \
  --owner "${BROWSER_BUILD_OWNER:?}" --project "${BROWSER_BUILD_PROJECT_LABEL:?}" --kind browser-selection-a1 --title 'INFRA-8839 three Inbox first loads with in-place fixture' \
  --cpus 32 --mem 128Gi --work-disk 300Gi --deadline 2700 --expect-secs 900 --one-shot \
  --out "$root/inbox-v2-$mode.log" --artifacts /work/browser-inbox-d57 \
  --input "restore.tar.gz=${BROWSER_BUILD_RESTORE_OBJECT:?}#1798397677305144@bec87989f40617835b9a4524caec86d15a1545e33237247445c4e23c06216d22" \
  --input "evidence.tar.gz=${BROWSER_BUILD_EVIDENCE_OBJECT:?}#1798443194070726@01f57fa11088ab9158f9434ac7888f98f4a2e9335e69a2a5a7dcc50c9730253c" \
  --sh "$(< "$root/inbox-pilot-v2.sh")"
