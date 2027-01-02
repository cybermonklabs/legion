# rehearse-both.sh <head> <name>: in the pod, merge <head> with the newest main in $TMPDIR/cutco and cut with the rows of both databases
set -uo pipefail
head=$1; name=$2; d=$TMPDIR/cutco; cd $d || exit 9
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
git merge --abort 2>/dev/null; git reset -q --hard; git clean -fdq
git fetch -q --no-tags origin '+refs/heads/main:refs/remotes/origin/main' || exit 9
git switch -q -C rehearsal $head || exit 9
git merge-base --is-ancestor origin/main HEAD || git -c user.name=trial -c user.email=trial@example.com merge -q -m "merge main" origin/main > $TMPDIR/$name.merge 2>&1 || { echo "the merge conflicts"; cat $TMPDIR/$name.merge; exit 9; }
echo "branch $(git rev-parse --short=12 HEAD) of head $(git rev-parse --short=12 $head), main $(git rev-parse --short=12 origin/main)"
go -C packages/envoy build -o $TMPDIR/baseline-$name ./internal/dispatch/store/cmd/baseline || exit 9
P=$(find $TMPDIR/prodrows -name recorded.tsv); S=$(find $TMPDIR/stagerows -name recorded.tsv)
date -u +%T
$TMPDIR/baseline-$name cut --database-url 'postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable' --recorded production="$P" --recorded staging="$S" > $TMPDIR/$name.out 2>&1; echo "cut exit $?"; date -u +%T
git status --porcelain
grep -a "^cut: \(main is\|the databases\|the source\|the files\|it adds\|[0-9]* files of main\|this run\)\|FAILED\|rounds a time\|for the reviewer of a cut\.\|needs more\|^[0-9]\. " $TMPDIR/$name.out | cut -c1-700
