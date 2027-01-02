set -eu
cd /legion/scratch/tmp/m18
G=/legion/repos/github.com/cybermonklabs/legion/.git; export GIT_DIR=$G GIT_INDEX_FILE=/legion/scratch/tmp/m18/index
rm -f "$GIT_INDEX_FILE"
git read-tree "$(cat tree)"
{ cat deleted; echo packages/envoy/internal/dispatch/refs/refs_one_source_moved_test.go; } | git update-index --force-remove --stdin
(cd s && find . -type f | sed 's#^\./##') | sort > solved
while read -r f; do
  mode=$(git ls-tree "$(cat tree)" -- "$f" | cut -d' ' -f1); [ -n "$mode" ]
  printf '%s %s\t%s\n' "$mode" "$(git hash-object -w "s/$f")" "$f"
done < solved | git update-index --index-info
git write-tree > newtree
cat newtree
