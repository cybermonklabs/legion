# checkpoint.sh: the tool's tree with this folder, the two files of run/ that it needs and the note beside it, as one tree
. "$(dirname "$0")/names.sh"; cd $W; export GIT_INDEX_FILE=$E/checkpoint.index; rm -f $GIT_INDEX_FILE; git read-tree $(cat $E/tool.tree); to=checkpoint/call-mover
put() { local m=100644; git update-index --add --cacheinfo $m,$(git hash-object -w $1),$to/$2; }
for f in names.sh tool.sh make.sh make-body.sh take.sh green.sh green-body.sh compare.sh compare-body.sh commit.sh checkpoint.sh split.py input.py touched.py only.py requests.py texts.py scripts.py browser-files.cjs pieces.json cut.txt runs.txt helpers.patch all.json browser.json scripts.json; do put $E/$f eight/$f; done
put $E/../run/head.sh run/head.sh; put $E/../run/unpack.py run/unpack.py; for f in go.sh sh.sh; do put $TMPDIR/remote/$f run/$f; done; put $TMPDIR/prefetch.sh run/prefetch.sh; put $TMPDIR/briefs/call-mover-checkpoint.md NOTE.md
echo "checkpoint tree $(git write-tree), parent $(git rev-parse refs/tmp/keep/call-mover-tool)"; git diff --cached --stat refs/tmp/keep/call-mover-tool | tail -1; rm -f $GIT_INDEX_FILE
