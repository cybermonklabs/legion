#!/usr/bin/env bash
# treecheck.sh <kit dir> <scratch dir> <side> <head> <base>: makes one tree with that kit's own functions, the compiler replaced by a line that names what it would build, and gives the hash of all files that differ from the merge.
set -u; K=$1 X=$2 side=$3 head=$4 B=$5; H=/legion/scratch/tmp/t7377/h3; mkdir -p $X/bins $X/bin
printf '#!/bin/sh\necho "BUILDS $*" | sed "s#%s#X#g"\n' $X > $X/bin/go; chmod +x $X/bin/go; PATH=$X/bin:$PATH; cd $H/../next/repo
L=$K KIT=$K URL=. A=packages/envoy/internal/dispatch/api D=./internal/dispatch N=Rp PINS="Rp a b ref=c" P=yes TS=par
SH=af8d418221db93536f8ed7c9804bb2458d246f70; SHP=c291de1737b279c2d9dee8a654ade4b1a9441cdc; TX=c7d1438e43b7223a48113b9496ed814ba536524f
take() { awk -v n="$2" 'index($0, n "() {") == 1 {on = 1} on {print} on && /^}|; }( *#.*)?$/ && !/<</ {exit}' $1; }
for f in later place generates tabled notable; do take $K/cycle.sh $f; done > $X/f.sh; awk '/^tree\(\) \{/ {on=1} on {print} on && /NAMED TREE/ {exit}' $K/cycle.sh >> $X/f.sh
take $H/full-5/kit/pre5.sh mc >> $X/f.sh; take $H/full-5/kit/pre5.sh fix_build >> $X/f.sh; awk '/^overlay\(\) \{/ {on=1} on {print} on && /^}/ {exit}' $H/full-5/kit/stage-prod.sh >> $X/f.sh
sed -i "s#/work/tmp#$X#g" $X/f.sh; . $X/f.sh; tree $side $head; echo "ends $?"
cd $X/$side && git add -A && git diff --cached --name-status | sed 's/^/  /' | head -30; echo "content $(git write-tree)"; cd - > /dev/null; git worktree remove --force $X/$side; git worktree prune
