#!/usr/bin/env bash
# usage: revert.sh <joined or merged commit> <the same tree without our change>; writes the commit that takes #20221 back to rv/r1
set -euo pipefail
unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; W=$1; B=$2; cd $D/rv
M=packages/envoy/internal/dispatch/store/migrations; C=packages/envoy/.changes/unreleased
: > edits.tsv
for v in 20270101142001 20270101142003 20270101142004 20270101142006; do
  p=$(git --git-dir=$G ls-tree --name-only $W $M/ | grep "/${v}_")
  n=$(basename "$p"); s=$(git --git-dir=$G show "$W:$p" | sha256sum | cut -c1-64)
  printf -- '-- replaces: %s sha256:%s\n-- Taken back before it ran in production. A database that ran the first text keeps what it did.\nselect 1;\n' "$n" "$s" > "x.$n"
  printf '%s\t%s\n' "$p" "$D/rv/x.$n" >> edits.tsv
done
o=$(git --git-dir=$G ls-tree --name-only $W $C/ | grep INFRA-10507-unused-tables)
git --git-dir=$G show "$W:$o" > x.old.yaml; printf '%s\t%s\n' "$o" "$D/rv/x.old.yaml" >> edits.tsv
printf '%s\t%s\n' "$C/INFRA-10507-unused-tables-taken-back-Fixed-20270102-120000.yaml" "$D/rv/new.yaml" >> edits.tsv
bash $D/bin/mk.sh $B edits.tsv msg $W > r1; cat r1
git --git-dir=$G diff --no-renames --name-status $B $(cat r1); echo "== against the change"; git --git-dir=$G diff --no-renames --shortstat $W $(cat r1)
