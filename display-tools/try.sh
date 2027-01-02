# pushes the small checkout as it stands to a scratch branch and prints the commit
set -eu
cd $TMPDIR/disp/edit
export GIT_INDEX_FILE=$TMPDIR/disp/try.index
cp .git/index $GIT_INDEX_FILE
git add packages
tree=$(git write-tree)
commit=$(git commit-tree $tree -p HEAD -m "scratch: try the display cases (INFRA-8402)" -m "Omp-Session: 01a2d507-4b08-7e65-84d1-bb788f897544
Legion-Role: implementer")
git push -q -f origin $commit:refs/heads/legion/INFRA-8402.display-try
echo $commit
