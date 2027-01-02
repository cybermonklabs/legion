# neg.sh: the command of #21983 on main 18b283ff09, then the same with the repair of the renumbered file alone
set -uo pipefail
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
cd $LEGION_WORKSPACE; M=packages/envoy/internal/dispatch/store/migrations; B=packages/envoy/internal/dispatch/store/cmd/baseline
old=77da914969b86e07455346ef46d4f9982261bbdb; on=$(git rev-parse 18b283ff09)
m1=$(git commit-tree $(git merge-tree --write-tree $on $old) -p $on -m "the first pull request as a squash merge"); echo "main $m1"
d=$TMPDIR/real/neg; rm -rf $d; bash $TMPDIR/real/setup.sh $m1 $d
git ls-tree --name-only $m1 $M/ | sed 's#.*/##' | grep '\.up\.sql$' | sort > $d/names
awk -F'\t' 'NR==FNR{n[$1]=1;next} ($2 in n) || $1 <= 20261231211518' $d/names $TMPDIR/real/one/rows.tsv > $d/rows.tsv; echo "rows $(wc -l < $d/rows.tsv) of $(grep -vc baseline $d/names) files"
server='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
cd $d/checkout; git switch -q -C trial origin/main; mkdir -p $d/driver
go -C packages/envoy build -o $d/driver/old ./internal/dispatch/store/cmd/baseline || exit 9
git -C $LEGION_WORKSPACE show $(cat $TMPDIR/head):$B/covered.go > $B/covered.go
go -C packages/envoy build -o $d/driver/repaired ./internal/dispatch/store/cmd/baseline || exit 9
git checkout -q .
for w in old repaired; do timeout 900 $d/driver/$w cut --database-url "$server" --recorded production=$d/rows.tsv > $d/$w.out 2>&1; echo "== $w: exit $?"; grep -aE "deleted|replaces|\.up\.sql|comment" $d/$w.out | cut -c1-330 | head -8; git status --porcelain | head -3; done
