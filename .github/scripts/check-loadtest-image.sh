#!/usr/bin/env bash
# Start the commands that the loadtest Job uses without reaching a cluster or registry.
set -euo pipefail
image=${1:?usage: check-loadtest-image.sh IMAGE}

run() {
  docker run --rm --pull=never --network none "$image" "$@"
}

help_names() {
  local command=$1 marker=$2 out status=0
  out=$(run "$command" --help 2>&1) || status=$?
  # Older loadtest refs print usage and exit 2. A missing binary or common.sh is not usage.
  if [[ $status != 0 && $status != 2 ]] || ! grep -Fq -- "$marker" <<< "$out"; then
    printf '::error::%s --help did not show %s (exit %s)\n' "$command" "$marker" "$status" >&2
    printf '%s\n' "$out" >&2
    return 1
  fi
  printf '%s --help: PASS\n' "$command"
}

help_names loadgen 'usage: loadgen'
help_names cluster.sh 'cluster.sh up'
help_names campaign-start.sh 'usage: campaign-start.sh'
run kubectl version --client
run jq --version
run psql --version
run git --version
run xz --version
