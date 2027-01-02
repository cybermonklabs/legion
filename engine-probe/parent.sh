set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402; cd "$R"
base=$1 M=$(git rev-parse "$2")
tree=$(git merge-tree --write-tree "$base" "$M" | sed -n 1p)
export GIT_INDEX_FILE=$TMPDIR/engine-probe/index.parent; rm -f "$GIT_INDEX_FILE"
git read-tree "$base"
git ls-files -z packages/proof-editor | git update-index -z --force-remove --stdin
git read-tree --prefix=packages/proof-editor/ "$tree:packages/proof-editor"
git commit-tree "$(git write-tree)" -p "$base" -m "scratch: the editor's code of infra-10564/measure at ${M:0:12}"
