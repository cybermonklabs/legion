# tool.sh: the tool with an input that leaves no file, and the newest comparison, as a tree on its branch
. "$(dirname "$0")/names.sh"; cd $W; base=261a73d574665dc63864fec71bd8ee04c1bd84ec
export GIT_INDEX_FILE=$E/tool.index; rm -f $GIT_INDEX_FILE; git read-tree refs/tmp/keep/call-mover-tool
git update-index --cacheinfo 100644,$(git hash-object -w $E/all.json),packages/envoy/routecalls.json
for f in compare.py recorder.go.txt same-requests.sh; do m=100644; [ -x tools/routecalls/$f ] && m=100755; git update-index --cacheinfo $m,$(git hash-object -w tools/routecalls/$f),tools/routecalls/$f; done; t=$(git write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
echo $t > $E/tool.tree; git diff --binary $base $t > $E/tool.patch; echo "tool: tree $t, patch $(wc -c < $E/tool.patch) bytes"
