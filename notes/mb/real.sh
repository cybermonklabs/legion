#!/usr/bin/env bash
# usage: real.sh; fetches main and writes the merge commit of #20221 to mb/r1 with the tested change of the join, pushes nothing
set -uo pipefail; unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd/mb; R=/legion/repos/github.com/cybermonklabs/legion/.git; G="git --git-dir=$R -c gc.auto=0 -c core.deltaBaseCacheLimit=8m"
B=eb50b83d0658ab4ff7e150cf9b9b9e0560fe5882; J=ed1379684a4c20c3f5e916f4dc684222f7fc1c73; S=packages/envoy/internal/dispatch/store
H=$(timeout 60 git --git-dir=$R ls-remote origin refs/heads/legion/INFRA-10507.floor-drops | cut -f1); echo "head $H"
[ "$H" = d6c56eef3aaf2b85935287fc4b08e96505b4cd03 ] || { echo "the branch moved: stop"; exit 1; }
timeout 200 $G fetch --no-tags --no-write-fetch-head origin +refs/heads/main:refs/impl7/main5 2>&1 | tail -1
M=$($G rev-parse refs/impl7/main5); echo "main $M"
for n in 23076 22573; do echo "$n on main: $($G log --format='%h %s' refs/impl7/main4..$M | grep -a "(#$n)" || echo NO)"; done
t=$(timeout 100 $G merge-tree --write-tree --name-only --merge-base=$B $M $J); e=$?; T=$(head -1 <<<"$t")
[ $e = 0 ] || { echo "clash:"; sed -n '2,30p' <<<"$t"; exit 1; }
printf 'merge: main into the drop of seven unused tables (INFRA-10507)\n\nThe change is the one of the tested join ed1379684a on the commits of main.\n\nOmp-Session: 01a2cf7b-d505-7337-86ce-ffa575002d03\nLegion-Role: implementer\n' > $D/real.msg
C=$(bash /legion/scratch/tmp/fd/bin/mk.sh $T - $D/real.msg $H $M); echo $C > $D/r1; echo "merge $C"
timeout 50 $G diff -U0 $M $C | grep -a '^[-+]' > $D/d.real; echo "lines $(grep -vc '^rc' $D/d.join) tested, $(wc -l < $D/d.real) here"; diff <(grep -v '^rc' $D/d.join) $D/d.real | cut -c1-200 | head -20
echo "numbers used twice:"; $G ls-tree --name-only $C $S/migrations/ | grep -a 'up.sql$' | sed 's#.*/##;s/_.*//' | sort | uniq -d
echo "newer than mine on main:"; $G diff --name-status refs/impl7/main4 $M -- $S/migrations | head
echo "push with: git --git-dir=$R push origin $C:refs/heads/legion/INFRA-10507.floor-drops"
