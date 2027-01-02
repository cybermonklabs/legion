#!/usr/bin/env bash
# usage: queue16.sh; waits until the joined run is placed, then runs the older fills beside the deletions again (queue14.sh)
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE
for try in 1 2 3; do
  bash $D/bin/mk.sh $(head -1 $D/j/mt) $D/j/w/edits2.tsv $D/j/w/msg $(git --git-dir=$G rev-parse refs/impl7/main) $(git --git-dir=$G rev-parse refs/impl7/w2) > $D/jn5 && [ -s $D/jn5 ] && break; sleep 5
done
[ -s $D/jn5 ] || { echo "no commit"; exit 1; }
cp $D/jn5 $D/jn1; cat $D/jn1
for _ in $(seq 1 360); do grep -aqE 'runs the test|job ended|exit [0-9]' $D/jgr.out 2>/dev/null && break; sleep 5; done
exec bash $D/queue14.sh
