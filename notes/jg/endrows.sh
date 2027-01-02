#!/usr/bin/env bash
# usage: endrows.sh; the joined commit whose key fill ends the rows of dropped tables too, in jg/c7
D=/legion/scratch/tmp/fd; unset GIT_DIR GIT_INDEX_FILE
for try in 1 2 3; do bash $D/bin/mk.sh $(cat $D/jg/c6) $D/jg/edits7.tsv $D/jg/msg7 $(cat $D/jg/c6) > $D/jg/c7 && [ -s $D/jg/c7 ] && break; sleep 5; done
[ -s $D/jg/c7 ] || { echo "no commit"; exit 1; }
git --git-dir=/legion/repos/github.com/cybermonklabs/legion/.git diff --stat $(cat $D/jg/c6) $(cat $D/jg/c7) | cat; cat $D/jg/c7
