#!/usr/bin/env bash
# usage: corpus.sh; the joined commit without the two recorded lock statements on repo_projects, pushed to the scratch branch
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE
F=packages/envoy/internal/dispatch/store/testdata/classof_sent.tsv.zst; cd $D/jg
sed -e '518d' -e '1043d' cor.a > cor.c; diff cor.a cor.c; grep -c repo_projects cor.c
zstd -q -19 -f cor.c -o x.cor.zst && zstd -dqc x.cor.zst | cmp - cor.c || exit 1
ls -l x.cor.zst | awk '{print $5}'; git --git-dir=$G cat-file -s $(cat c3):$F
printf '%s\t%s\n' $F $D/jg/x.cor.zst > edits4.tsv
cat > msg4 <<'E'
Take the lock statements on repo_projects out of the recorded statements

No server sends them once the table is gone.

Omp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03
Legion-Role: implementer
E
for try in 1 2 3; do bash $D/bin/mk.sh $(cat c3) edits4.tsv msg4 $(cat c3) > c4 && [ -s c4 ] && break; sleep 5; done
[ -s c4 ] || { echo "no commit"; exit 1; }
git --git-dir=$G diff --stat $(cat c1) $(cat c4) | cat
git --git-dir=$G -c pack.threads=1 push origin $(cat c4):refs/heads/scratch/INFRA-10507-floor-drops-on-g0102-5 2>&1 | tail -1
cat c4
