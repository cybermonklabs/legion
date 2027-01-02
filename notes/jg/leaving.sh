#!/usr/bin/env bash
# usage: leaving.sh; the joined commit with the corrected paragraph on Leaving, pushed to the scratch branch
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE
python3 -I $D/jg/leaving.py || exit 1
for try in 1 2 3; do bash $D/bin/mk.sh $(cat $D/jg/c4) $D/jg/edits2.tsv $D/jg/msg5 $(cat $D/jg/c4) > $D/jg/c5 && [ -s $D/jg/c5 ] && break; sleep 5; done
[ -s $D/jg/c5 ] || { echo "no commit"; exit 1; }
git --git-dir=$G diff $(cat $D/jg/c4) $(cat $D/jg/c5) | cat
git --git-dir=$G -c pack.threads=1 push origin $(cat $D/jg/c5):refs/heads/scratch/INFRA-10507-floor-drops-on-g0102-5 2>&1 | tail -1
cat $D/jg/c5
