# cut-real.sh: the real cut in the pod, on the head of the pull request's branch, with the rows of 13:20Z and 13:23Z; it commits nothing
set -uo pipefail
d=$TMPDIR/cutco; w=$TMPDIR/real; export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
S='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
[ -e $d ] || { git clone -q --no-tags --shared --no-checkout $LEGION_WORKSPACE $d && git -C $d remote set-url origin https://github.com/cybermonklabs/legion; } || exit 9
cd $d; git fetch -q --no-tags origin '+refs/heads/main:refs/remotes/origin/main' '+refs/heads/legion/INFRA-10598:refs/remotes/origin/legion/INFRA-10598' || exit 9
git switch -q -C legion/INFRA-10598 origin/legion/INFRA-10598 || exit 9
[ -z "$(git status --porcelain)" ] || { echo "the checkout is not clean"; exit 9; }
mkdir -p $TMPDIR/next-baseline-rows && cp $w/reads.txt $TMPDIR/next-baseline-rows/reads.txt
P=$(find $TMPDIR/prodrows -name recorded.tsv); R=$(find $TMPDIR/stagerows -name recorded.tsv)
echo "branch $(git rev-parse HEAD), main $(git rev-parse origin/main)"; date -u +%T
go run ./packages/envoy/internal/dispatch/store/cmd/baseline cut --database-url "$S" --recorded production="$P" --recorded staging="$R" > $w/cut-real.out 2>&1; echo "cut exit $?"; date -u +%T
git status --porcelain; grep -a "^cut: \|needs more\|^[0-9]\. " $w/cut-real.out | cut -c1-500
