set -euo pipefail
R=/legion/workspaces/cybermonklabs/legion/infra-8402
parent=$1 message=$2; shift 2
export GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/engine-probe/index.XXXX")
git -C "$R" read-tree "$parent"
for dir in "$@"; do
  [ ! -f "$dir.delete" ] || xargs -a "$dir.delete" git -C "$R" update-index --force-remove --
  (cd "$dir" && find . -type f -printf '%P\n') | while read -r path; do
    mode=100644; [ ! -x "$dir/$path" ] || mode=100755
    git -C "$R" update-index --add --cacheinfo "$mode,$(git -C "$R" hash-object -w "$dir/$path"),$path"
  done
done
git -C "$R" commit-tree "$(git -C "$R" write-tree)" -p "$parent" -m "$message"
rm -f "$GIT_INDEX_FILE"
