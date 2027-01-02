#!/usr/bin/env bash
# commitmerge.sh <ours file> <main file> <merge tree file> <edit dir> <message file> <result file>: commits a merge of main and refuses one
# whose tree differs from git's own merge in any file that the edit dir does not hold.
set -euo pipefail
B=/legion/scratch/tmp/bc; cd /legion/workspaces/cybermonklabs/legion/infra-7364; . $B/ident.sh
O=$(cat $B/$1); M=$(cat $B/$2)
T=$($B/ct2.sh tree "$(cat $B/$3)" $B/$4); N=$(git commit-tree "$T" -p "$O" -p "$M" -F $B/$5)
G=$(git -c merge.renames=false merge-tree --write-tree --name-only "$O" "$M" 2>/dev/null | head -1 || true)
git diff-tree -r --no-renames --name-only "$G" "$N" | sort > $B/$6.differs; (cd $B/$4 && find . -type f | sed 's#^\./##' | sort) > $B/$6.edits
if extra=$(comm -23 $B/$6.differs $B/$6.edits) && [[ -n $extra ]]; then echo "REFUSED: files that no edit explains:"; echo "$extra"; exit 1; fi
echo "$N" > $B/$6; echo "$6 $N = $O + $M; differs from git's merge only in:"; cat $B/$6.differs
