# blocks.sh <head>: count the blocks of a cold migration with the trial's baseline: head and main alone, and with the group
set -uo pipefail
head=$1; w=$TMPDIR/group; d=$TMPDIR/cutco; cd $d || exit 9
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
S='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
E=packages/envoy/internal/dispatch/store; M=$E/migrations; new=20270102135514_baseline.up.sql
count() {
  cp $w/group.baseline.sql $M/$new
  sed -i "s/^  \"baseline\": .*/  \"baseline\": \"$new\",/" $E/cmd/coldmigration/calibration/calibration.json
  echo "== $1: $(ls $M/*.up.sql | wc -l) files at $(git rev-parse --short=12 HEAD)"
  for i in 1 2; do go -C packages/envoy run ./internal/dispatch/store/cmd/coldmigration --database-url "$S" 2>&1; done
  git checkout -q -- $E/cmd/coldmigration/calibration/calibration.json; rm -f $M/$new
}
git reset -q --hard; git clean -fdq
git switch -q grouptrial || exit 9
count "with the group"
main=$(git rev-parse refs/trial/main)
t=$(git merge-tree --write-tree $head $main) || { echo "the head conflicts with main"; exit 9; }
c=$(git -c user.name=trial -c user.email=trial@example.com commit-tree $t -p $head -p $main -m "the head and main")
git switch -q --detach $c || exit 9
count "the head and main alone"
git checkout -q --detach $main || exit 9
echo "== main as it is"; go -C packages/envoy run ./internal/dispatch/store/cmd/coldmigration --database-url "$S" 2>&1
