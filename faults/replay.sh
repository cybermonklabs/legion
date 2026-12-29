#!/usr/bin/env bash
clone=${1:?clone of the repository}
head=${2:?commit to replay}
manifest=${3:?manifest of faults}
here=$(cd "$(dirname "$0")" && pwd)
tree=$(mktemp -d "${REPLAY_DIR:-/legion/scratch/tmp}/replay.XXXXXX")
git -C "$clone" archive "$head" packages/envoy-client packages/contracts bazel/bun package.json | tar -x -C "$tree"
[ "${PIPESTATUS[0]}" -eq 0 ] || exit 1
deps=$clone/packages/envoy-client/node_modules
mine=$tree/packages/envoy-client/node_modules
mkdir "$mine"
for entry in "$deps"/* "$deps"/.bin; do
  name=$(basename "$entry")
  case $name in
    @*)
      mkdir "$mine/$name"
      for child in "$entry"/*; do
        ln -s "$(realpath "$child")" "$mine/$name/$(basename "$child")"
      done
      ;;
    *) ln -s "$(realpath "$entry")" "$mine/$name" ;;
  esac
done
ln -sfn "$tree/packages/contracts" "$mine/@legion/contracts"
ln -s "$(realpath "$clone/packages/contracts/node_modules")" "$tree/packages/contracts/node_modules"
ln -s "$(realpath "$clone/node_modules")" "$tree/node_modules"
echo "tree: $tree at $head"
python3 "$here/run.py" "$tree" "$manifest" "${@:4}"
status=$?
bash "$here/check-tree.sh" "$clone" "$head" "$tree" || status=1
exit $status
