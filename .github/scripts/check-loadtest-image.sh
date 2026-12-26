#!/usr/bin/env bash
# Check the loadtest image as the run's Job uses it: loadgen and cluster.sh answer their help on
# stdout (so the static binary loads and cluster.sh sources /usr/local/common.sh), and kubectl, jq
# and psql (the recall check's psql reference) run.
set -euo pipefail
image=${1:?usage: check-loadtest-image.sh IMAGE}
help_names() {
  local out
  out=$(docker run --rm "$image" "$1" --help) || {
    echo "::error::$1 --help exited $?, expected 0"
    exit 1
  }
  grep -q -- "$2" <<<"$out" || {
    echo "::error::$1 --help does not print '$2'"
    exit 1
  }
}
help_names loadgen 'usage: loadgen'
help_names cluster.sh 'cluster.sh run-job'
docker run --rm "$image" kubectl version --client
docker run --rm "$image" jq --version
docker run --rm "$image" psql --version
