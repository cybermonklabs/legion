#!/usr/bin/env bash
# join.sh: merge the head with part 5 on today's main; the conflicted files go to mg/
cd /legion/scratch/tmp/impl; M=733065c31449dcdb76e97900e82459fad557b3e7; H=$(git -C w-lossj rev-parse refs/keep/judge-prog-c7)
timeout 200 git -C w-lossj push -q origin $H:refs/heads/legion/INFRA-9351.login-judge-program && echo pushed $H
git -C w-lossj merge-tree --write-tree --name-only --merge-base=630f1f51ca12cdd9093be4304d8a9e879760009e $H $M > judge-prog/merge.out
T=$(sed -n 1p judge-prog/merge.out); cat judge-prog/merge.out; rm -rf judge-prog/mg
for f in $(sed 1d judge-prog/merge.out | sed '/^$/,$d'); do mkdir -p judge-prog/mg/${f%/*}; git -C w-lossj show $T:$f > judge-prog/mg/$f; echo "== $f"; grep -n -A14 '^<<<<<<<' judge-prog/mg/$f | cut -c1-420; done
