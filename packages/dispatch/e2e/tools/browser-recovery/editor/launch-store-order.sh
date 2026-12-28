#!/usr/bin/env bash
set -euo pipefail
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
runner=${BROWSER_REMOTE_RUNNER_DIR:?}
private=$(realpath -e -- "${2:?provide the private kubeconfig directory}")
[[ $private = /dev/shm/kube.* && -d $private && ! -L $2 ]]
export KUBECONFIG="$private/config"
mode=${1:?supply prepare, dry, admit, or submit}
case "$mode" in
  prepare)
    project=${BROWSER_BUILD_CLOUD_PROJECT:?}
    gcloud container clusters list --project "$project" --format='value(name,location)' >"$root/clusters.tsv"
    test -s "$root/clusters.tsv"
    manager=
    while read -r cluster location; do
      gcloud container clusters get-credentials "$cluster" --location "$location" --project "$project" || continue
      context=$(kubectl config current-context)
      if configs=$(kubectl --context="$context" --request-timeout=10s get multikueueconfigs -o name) && [[ -n $configs ]]; then
        [[ -z $manager ]] || { echo 'Found multiple MultiKueue managers' >&2; exit 1; }
        manager=$context
      fi
    done <"$root/clusters.tsv"
    test -n "$manager"
    kubectl --context="$manager" -n builds auth can-i create jobs
    printf '%s\n' "$manager" >"$root/manager"
    exit 0
    ;;
  dry) options=(--dry-run) ;;
  admit)
    manager=$(<"$root/manager")
    kubectl --context="$manager" -n builds create --dry-run=server -f "$root/store-order-dry.job.json" -o json |
      jq -e --arg session "${OMP_SESSION_ID:?}" --arg owner "${BROWSER_BUILD_OWNER:?}" '
        select(.spec.managedBy == "kueue.x-k8s.io/multikueue") |
        select(.metadata.labels.owner == $owner) |
        select(.metadata.labels["theorem.dev/omp-session"] == $session) |
        {managedBy: .spec.managedBy, owner: .metadata.labels.owner, session: .metadata.labels["theorem.dev/omp-session"]}' |
      tee "$root/store-order-admission.json"
    sha256sum "$root/pilot-store-order.sh" >"$root/store-order-admitted-input.sha256"
    exit 0
    ;;
  submit)
    test -s "$root/store-order-admission.json"
    sha256sum -c "$root/store-order-admitted-input.sha256"
    mkdir -- "$root/store-order-submitted.claim"
    options=()
    ;;
  *) exit 2 ;;
esac
manager=$(<"$root/manager")
test -n "$manager"
kubectl config use-context "$manager"
printf '%s  %s\n' b02a219ebc302f3d38325996e7e5f34dccba6d7a06be63f710a20bbb23065473 "$runner/legion-remote-test.sh" | sha256sum -c -
exec env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="$private" PATH="$runner:$PATH" \
  bash "$runner/legion-remote-test.sh" "${options[@]}" \
  --ref 30c2a8b6c0f9d0bde3b824f70e1673efc7e5cebf --namespace builds --class "${BROWSER_BUILD_CLASS:?}" \
  --owner "${BROWSER_BUILD_OWNER:?}" --project "${BROWSER_BUILD_PROJECT_LABEL:?}" --kind browser-selection-a1 --title 'INFRA-8839 editor hold after ordered SeaweedFS startup' \
  --cpus 32 --mem 128Gi --work-disk 300Gi --deadline 2700 --expect-secs 900 --one-shot \
  --out "$root/store-order-$mode.log" --artifacts /work/browser-phase-d57 \
  --input "proof.tar.gz=${BROWSER_BUILD_PROOF_OBJECT:?}#1798443194070726@01f57fa11088ab9158f9434ac7888f98f4a2e9335e69a2a5a7dcc50c9730253c" \
  --sh "$(< "$root/pilot-store-order.sh")"
