#!/usr/bin/env bash
set -euo pipefail
verdict='' why='' scratch='' container=''
finish() {
  local status=$?
  # A failure below must not replace the status: under set -e a failed rm or printf would exit with its own status.
  set +e
  if ((status != 0)) && [[ -z $verdict ]]; then
    why=${why:-"it stopped with exit status $status at: $BASH_COMMAND"}
    printf 'Daemon rollback check gave no verdict: %s\n' "$why"
    local note=${why//%/%25}
    note=${note//$'\r'/%0D}
    note=${note//$'\n'/%0A}
    printf '::error::Daemon rollback check gave no verdict: %s\n' "$note"
  fi
  if [[ -n $container ]]; then docker rm -f "$container" >/dev/null || true; fi
  if [[ -n $scratch ]]; then rm -rf -- "$scratch"; fi
  exit "$status"
}
trap finish EXIT
trap 'why="line $LINENO stopped with exit status $?: $BASH_COMMAND"' ERR
stop() {
  why=$1
  exit 1
}

version=${1:?previous published Legion version}
candidate=${2:?candidate commit}
reserved=${3:-}
[[ $# -le 3 && $candidate =~ ^[0-9a-f]{40}$ ]]
[[ $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)

if [[ $(git rev-parse HEAD) != "$candidate" ]]; then
  stop 'The daemon rollback check did not receive the selected image commit.'
fi
if [[ -n $reserved ]]; then
  [[ $reserved =~ ^legion-v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
  tag_object=$(git show-ref --verify --hash -- "refs/tags/$reserved")
  if [[ $(git rev-parse --verify "$tag_object^{commit}") != "$candidate" ]]; then
    stop "Reserved daemon tag $reserved is not at $candidate."
  fi
fi
if [[ $version == 0.0.0 ]]; then
  echo 'There is no previous published daemon release.'
  exit 0
fi
previous_ref=refs/tags/legion-v$version
previous_object=$(git show-ref --verify --hash -- "$previous_ref")
previous=$(git rev-parse --verify "$previous_object^{commit}")
if ! git merge-base --is-ancestor "$previous" "$candidate"; then
  remedy=
  [[ -n $reserved ]] || remedy=' Merge main into its branch, or name a release the commit contains in rollback_target.'
  stop "Image commit $candidate does not contain the published daemon release legion-v$version ($previous).$remedy"
fi

scratch=$(mktemp -d)
CGO_ENABLED=1 go -C "$root" build -o "$scratch/checker" ./packages/daemon/cmd/migration-rollback-check
records=(--records)
if [[ -n $reserved ]]; then
  records+=(--release)
fi
verdict=records
"$scratch/checker" "${records[@]}" "$previous_ref" "$candidate"
verdict=

path=':(glob)packages/daemon/internal/store/migrations/*.up.sql'
added=$(git diff --name-only --no-renames --diff-filter=A "$previous" "$candidate" -- "$path")
if [[ -z $added ]]; then
  echo "No new daemon migrations between $previous_ref ($previous) and $candidate."
  exit 0
fi

if [[ -z ${LEGION_TEST_PG_DSN:-} ]]; then
  image=$(awk '
    /name = "ci_pgvector_textsearch"/ { selected = 1 }
    selected && /digest =/ { split($0, a, "\""); digest = a[2] }
    selected && /image =/ { split($0, a, "\""); image = a[2] }
    selected && /^\)/ { if (digest && image) print image "@" digest; exit }
  ' "$root/bazel/images/images.MODULE.bazel")
  [[ $image =~ ^ghcr\.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64}$ ]]
  container=$(docker run --rm --detach --shm-size=1g --publish 127.0.0.1::5432 \
    --tmpfs /var/lib/postgresql:rw,size=4g --env POSTGRES_INITDB_ARGS=--no-sync \
    --env POSTGRES_USER=legion --env POSTGRES_PASSWORD=legion --env POSTGRES_DB=legion \
    "$image" -c pg_textsearch.compress_segments=off -c max_connections=1039 -c max_prepared_transactions=10 \
    -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_wal_size=128MB)
  timeout 60 bash -c 'until docker exec "$1" pg_isready --quiet --host 127.0.0.1 --username legion; do sleep 1; done' bash "$container"
  address=$(docker port "$container" 5432/tcp)
  [[ $address =~ ^127\.0\.0\.1:[0-9]+$ ]]
  LEGION_TEST_PG_DSN="postgres://legion:legion@$address/legion?sslmode=disable"
fi
verdict=replay
LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" "$scratch/checker" --replay "$previous_ref" "$candidate"
