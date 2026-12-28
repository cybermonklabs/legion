#!/usr/bin/env bash
set -euo pipefail
proof_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
runner=${BROWSER_REMOTE_RUNNER_DIR:?}
expected=b02a219ebc302f3d38325996e7e5f34dccba6d7a06be63f710a20bbb23065473
actual=$(sha256sum "$runner/legion-remote-test.sh")
[[ ${actual%% *} = "$expected" ]]
mode=${1:?supply dry or submit}
case "$mode" in
  dry) options=(--dry-run) ;;
  submit)
    test -s "$proof_dir/admission.json"
    mkdir -- "$proof_dir/submitted.claim"
    options=()
    ;;
  *) exit 2 ;;
esac
exec env -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
  TMPDIR="${BROWSER_BUILD_PRIVATE_DIR:?}" KUBECONFIG="${BROWSER_BUILD_PRIVATE_DIR:?}/config" PATH="$runner:$PATH" \
  bash "$runner/legion-remote-test.sh" "${options[@]}" \
  --ref 30c2a8b6c0f9d0bde3b824f70e1673efc7e5cebf --namespace builds --class "${BROWSER_BUILD_CLASS:?}" \
  --owner "${BROWSER_BUILD_OWNER:?}" --project "${BROWSER_BUILD_PROJECT_LABEL:?}" --kind browser-selection-a1 --title 'INFRA-8839 browser selection post-shard startup treatment' \
  --cpus 32 --mem 128Gi --work-disk 300Gi --deadline 2700 --expect-secs 900 --one-shot \
  --out "$proof_dir/$mode.log" --artifacts /work/browser-selection-d57 \
  --input "proof.tar.gz=${BROWSER_BUILD_PROOF_OBJECT:?}#1798443194070726@01f57fa11088ab9158f9434ac7888f98f4a2e9335e69a2a5a7dcc50c9730253c" \
  --sh "$(< "$proof_dir/pilot.sh")"
