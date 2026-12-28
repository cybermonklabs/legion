#!/usr/bin/env bash
# job.sh: what the cluster runs. It builds the API tests of the older commit, of the third one if there is one, and of this checkout,
# each with the measured requests laid over it, and hands them to drive.py. EIGHT_SAVES_BASE names the older commit and
# EIGHT_SAVES_THEIRS the third one.
set -uo pipefail
root=$(git rev-parse --show-toplevel) || exit 1
pack=$root/.measure/eight-saves
base=${EIGHT_SAVES_BASE:?names the older commit}
theirs=${EIGHT_SAVES_THEIRS:-}
work=$(mktemp -d "${TMPDIR:-/tmp}/eight-saves.XXXXXX") || exit 1
drive=
finish() {
  [ -z "$drive" ] || { kill "$drive" 2>/dev/null; wait "$drive" 2>/dev/null; }
  for side in base theirs; do git -C "$root" worktree remove --force "$work/$side" 2>/dev/null; done
  rm -rf -- "$work/data" "$work/pg" "$work/base" "$work/theirs"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

[ "$EUID" -ne 0 ] || { echo "NOT MEASURED server: initdb refuses root"; exit 1; }
# --depth would make a full clone shallow for all its worktrees.
depth=; [ "$(git -C "$root" rev-parse --is-shallow-repository)" != true ] || depth=--depth=1
checkout() { # <folder> <commit>
  git -C "$root" cat-file -e "$2^{commit}" 2>/dev/null || git -C "$root" fetch -q $depth origin "$2" || { echo "NOT MEASURED $2 cannot be fetched"; exit 1; }
  git -C "$root" worktree add -q --detach "$work/$1" "$2" || { echo "NOT MEASURED $2 cannot be checked out"; exit 1; }
}
if [ -f "${RT_INPUTS:-}/postgres.tar.gz" ]; then
  tar -xzf "$RT_INPUTS/postgres.tar.gz" -C "$work" || { echo "NOT MEASURED server: its package cannot be unpacked"; exit 1; }
  export PG_BIN=$work/pg/usr/lib/postgresql/18/bin PG_LIBRARIES=$work/pg/lib PG_LOCALES=$work/pg/locale
fi
python3 "$pack/drive.py" "$work" server || exit 1
checkout base "$base"
[ -z "$theirs" ] || checkout theirs "$theirs"
echo "SIDES older $base third ${theirs:-none} newer $(git -C "$root" rev-parse HEAD) CPUS $(nproc) DISK $(df -h --output=source,avail "$work" | tail -n 1)"

export GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB}
for side in base ${theirs:+theirs} ours; do
  tree=$root; [ "$side" = ours ] || tree=$work/$side
  store=$tree/packages/envoy/internal/dispatch/store
  laid=$(printf '"%s":"%s"' "$tree/packages/envoy/internal/dispatch/api/eight_saves_test.go" "$pack/eight_saves_test.go")
  # In step 1 a request runs as the owner of the tables, as it does in production until the policies are turned on.
  if grep -qs 'buildStep' "$store"/*.go; then
    sed -E 's/^const buildStep = "[0-9]+"$/const buildStep = "1"/' "$store/viewer.go" >"$work/$side.viewer.go"
    [ "$(grep -c '^const buildStep = "1"$' "$work/$side.viewer.go")" = 1 ] || { echo "NOT MEASURED the $side side: its buildStep is not where this script sets it to 1"; exit 1; }
    laid+=$(printf ',"%s":"%s"' "$store/viewer.go" "$work/$side.viewer.go")
    echo "STEP $side is built with buildStep 1, its tree has $(sed -nE 's/^const buildStep = "([0-9]+)"$/\1/p' "$store/viewer.go")"
  fi
  printf '{"Replace":{%s}}\n' "$laid" >"$work/$side.json"
  go -C "$tree/packages/envoy" test -c -vet=off -overlay "$work/$side.json" -o "$work/$side.test" ./internal/dispatch/api || { echo "NOT MEASURED the $side side did not compile"; exit 1; }
  echo "BUILT $side after ${SECONDS}s"
done
[ -z "$theirs" ] || export EIGHT_SAVES_THEIRS_TREE=$work/theirs
EIGHT_SAVES_BASE_TREE=$work/base EIGHT_SAVES_OURS_TREE=$root python3 "$pack/drive.py" "$work" &
drive=$!
wait "$drive"
status=$?
drive=
exit "$status"
