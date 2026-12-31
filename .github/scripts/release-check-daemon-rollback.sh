#!/usr/bin/env bash
# The daemon rollback check, with HEAD at the candidate commit. Three uses:
#   release-check-daemon-rollback.sh VERSION CANDIDATE [RESERVED_TAG]
#     Release Packages: checks CANDIDATE against the published release legion-vVERSION, with the
#     replay of that release's database tests.
#   release-check-daemon-rollback.sh --static VERSION CANDIDATE
#     Pull request CI (daemon-rollback.yaml): the same check without PostgreSQL. It lists each index
#     check that only the replay can make, which the replay job then must pass.
#   release-check-daemon-rollback.sh --previous-commit PREVIOUS CANDIDATE
#     Pull request CI: the replay with the commit PREVIOUS, not a published release, as the daemon
#     before CANDIDATE.
set -euo pipefail

mode=release
case ${1:-} in
  --static) mode=static; shift ;;
  --previous-commit) mode=commit; shift ;;
esac
candidate=${2:?candidate commit}
reserved=
if [[ $mode == commit ]]; then
  [[ $# -eq 2 && $1 =~ ^[0-9a-f]{40}$ ]]
  previous_ref=$1
else
  version=${1:?previous published Legion version}
  [[ $version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
  if [[ $mode == release ]]; then
    reserved=${3:-}
    [[ $# -le 3 ]]
  else
    [[ $# -eq 2 ]]
  fi
fi
[[ $candidate =~ ^[0-9a-f]{40}$ ]]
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
if [[ $mode == commit ]]; then
  previous=$(git rev-parse --verify "$previous_ref^{commit}")
  if ! git merge-base --is-ancestor "$previous" "$candidate"; then
    echo "Candidate $candidate does not contain the previous commit $previous." >&2
    exit 1
  fi
else
  if [[ $version == 0.0.0 ]]; then
    echo 'There is no previous published daemon release.'
    exit 0
  fi
  previous_ref=refs/tags/legion-v$version
  previous_object=$(git show-ref --verify --hash -- "$previous_ref")
  previous=$(git rev-parse --verify "$previous_object^{commit}")
  if ! git merge-base --is-ancestor "$previous" "$candidate"; then
    remedy=
    [[ $mode == static || -n $reserved ]] || remedy=' Merge main into its branch, or name a release the commit contains in rollback_target.'
    echo "Image commit $candidate does not contain the published daemon release legion-v$version ($previous).$remedy" >&2
    exit 1
  fi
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
# A release of main (a reserved tag), or a pull request's merge, which becomes main: a record whose
# file the candidate lacks fails it, as it would fail the next release.
if [[ -n $reserved || $mode == static ]]; then
  records+=(--release)
fi
"$scratch/checker" "${records[@]}" "$candidate"

path=':(glob)packages/daemon/internal/store/migrations/*.up.sql'
added=$(git diff --name-only --no-renames --diff-filter=A "$previous" "$candidate" -- "$path")
if [[ -z $added ]]; then
  if [[ $mode == commit ]]; then
    echo "No new daemon migrations between $previous and $candidate. A previous-commit replay requires an added migration." >&2
    exit 1
  fi
  echo "No new daemon migrations between $previous_ref ($previous) and $candidate."
  exit 0
fi

if [[ $mode == static ]]; then
  "$scratch/checker" --static "$previous_ref" "$candidate"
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
