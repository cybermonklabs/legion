cd /legion/workspaces/cybermonklabs/legion/infra-8402; unset GIT_INDEX_FILE
g() { for i in 1 2 3 4 5; do "$@"; local x=$?; [ $x -lt 128 ] && return $x; sleep 2; done; return 137; }
g git fetch -q origin refs/heads/main:refs/remotes/origin/main refs/pull/23404/head:refs/scratch/tables refs/heads/infra-8402/many-lines:refs/scratch/lines 2>/dev/null
T=$(git rev-parse refs/scratch/tables); L=$(git rev-parse refs/scratch/lines); M=$(git rev-parse origin/main); echo "main $M tables $T lines $L"
for pair in "$T $L tables-first" "$L $T lines-first"; do set -- $pair
  tree=$(g git merge-tree --write-tree origin/main $1 | sed -n 1p); landed=$(git commit-tree "$tree" -p origin/main -m first) && { g git merge-tree --write-tree --name-only "$landed" $2 > $TMPDIR/engine-probe/pair.txt; echo "$3: exit $? "; sed -n 2,9p $TMPDIR/engine-probe/pair.txt | cut -c1-140; }; done
git update-ref -d refs/scratch/tables; git update-ref -d refs/scratch/lines
