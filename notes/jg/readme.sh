#!/usr/bin/env bash
# usage: readme.sh; the joined commit with the corrected condition in store/README.md, pushed to the scratch branch
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE
printf 'packages/envoy/internal/dispatch/store/README.md\t%s\n' $D/jg/x.README.md > $D/jg/edits2.tsv
for try in 1 2 3; do bash $D/bin/mk.sh $(cat $D/jg/c1) $D/jg/edits2.tsv $D/jg/msg2 $(cat $D/jg/c1) > $D/jg/c2 && [ -s $D/jg/c2 ] && break; sleep 5; done
[ -s $D/jg/c2 ] || { echo "no commit"; exit 1; }
git --git-dir=$G diff $(cat $D/jg/c1) $(cat $D/jg/c2) | cat
git --git-dir=$G -c pack.threads=1 push origin $(cat $D/jg/c2):refs/heads/scratch/INFRA-10507-floor-drops-on-g0102-5 2>&1 | tail -1
cat $D/jg/c2
