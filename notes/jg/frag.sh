#!/usr/bin/env bash
# usage: frag.sh; the joined commit with the corrected changelog fragment, pushed to the scratch branch
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE
python3 -I $D/jg/frag.py || exit 1
for try in 1 2 3; do bash $D/bin/mk.sh $(cat $D/jg/c2) $D/jg/edits3.tsv $D/jg/msg3 $(cat $D/jg/c2) > $D/jg/c3 && [ -s $D/jg/c3 ] && break; sleep 5; done
[ -s $D/jg/c3 ] || { echo "no commit"; exit 1; }
git --git-dir=$G diff --stat $(cat $D/jg/c1) $(cat $D/jg/c3) | cat
git --git-dir=$G -c pack.threads=1 push origin $(cat $D/jg/c3):refs/heads/scratch/INFRA-10507-floor-drops-on-g0102-5 2>&1 | tail -1
cat $D/jg/c3
