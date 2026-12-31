#!/usr/bin/env bash
set -euo pipefail

# release-check-daemon-rollback.sh <previous> <candidate> [<reserved tag>]
# <previous> is the previous published Legion version, such as 1.2.3 (its tag legion-v1.2.3), or the
# 40-character commit of an earlier daemon image, such as the image a rollback returns to, in either
# case.
previous_release=${1:?previous published Legion version or commit}
candidate=${2:?candidate commit}
reserved=${3:-}
[[ $# -le 3 && $candidate =~ ^[0-9a-f]{40}$ ]]
if [[ $previous_release =~ ^[0-9a-fA-F]{40}$ ]]; then
  previous_release=${previous_release,,}
elif [[ ! $previous_release =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "The previous daemon release $previous_release is neither a version such as 1.2.3 nor a 40-character commit." >&2
  exit 1
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)

if [[ $(git rev-parse HEAD) != "$candidate" ]]; then
  echo 'The daemon rollback check did not receive the selected image commit.' >&2
  exit 1
fi
if [[ -n $reserved ]]; then
  [[ $reserved =~ ^legion-v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
  tag_object=$(git show-ref --verify --hash -- "refs/tags/$reserved")
  if [[ $(git rev-parse --verify "$tag_object^{commit}") != "$candidate" ]]; then
    echo "Reserved daemon tag $reserved is not at $candidate." >&2
    exit 1
  fi
fi
if [[ $previous_release == 0.0.0 ]]; then
  echo 'There is no previous published daemon release.'
  exit 0
fi
if [[ $previous_release =~ ^[0-9a-f]{40}$ ]]; then
  previous_ref=$previous_release
  if ! previous=$(git rev-parse --verify --quiet --end-of-options "$previous_release^{commit}"); then
    echo "The previous daemon release $previous_release is not a commit of this checkout." >&2
    exit 1
  fi
else
  previous_ref=refs/tags/legion-v$previous_release
  previous_object=$(git show-ref --verify --hash -- "$previous_ref")
  previous=$(git rev-parse --verify "$previous_object^{commit}")
fi
if ! git merge-base --is-ancestor "$previous" "$candidate"; then
  if [[ $previous_release =~ ^[0-9a-f]{40}$ ]]; then
    echo "Image commit $candidate does not contain the previous daemon release $previous_release." >&2
  else
    remedy=
    [[ -n $reserved ]] || remedy=' Merge main into its branch, or name a release the commit contains in rollback_target.'
    echo "Image commit $candidate does not contain the published daemon release legion-v$previous_release ($previous).$remedy" >&2
  fi
  exit 1
fi

scratch=$(mktemp -d)
container=
cleanup() {
  if [[ -n $container ]]; then docker rm -f "$container" >/dev/null; fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
CGO_ENABLED=1 go -C "$root" build -o "$scratch/checker" ./packages/daemon/cmd/migration-rollback-check
records=(--records)
if [[ -n $reserved ]]; then
  records+=(--release)
fi
"$scratch/checker" "${records[@]}" "$candidate"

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
LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" "$scratch/checker" --replay "$previous_ref" "$candidate"
