# run.sh <head> <group commit>: cut on main with the group landed, then run the group's files over the baseline
set -uo pipefail
head=$1; group=$2; w=$TMPDIR/group; d=$TMPDIR/cutco; cd $d || exit 9
export PATH=/usr/lib/postgresql/18/bin:$PATH GOMAXPROCS=3
S='postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable'
M=packages/envoy/internal/dispatch/store/migrations; B=packages/envoy/internal/dispatch/store/cmd/baseline
id="-c user.name=trial -c user.email=trial@example.com"
git merge --abort 2>/dev/null; git reset -q --hard; git clean -fdq
git fetch -q --no-tags $LEGION_WORKSPACE +refs/remotes/origin/main:refs/trial/main || exit 9
git fetch -q --no-tags $LEGION_WORKSPACE $head $group || exit 9
main=$(git rev-parse refs/trial/main)
git switch -q --detach $main && git $id merge -q -X ours -m group $group > $w/merge1 2>&1 || { git diff --name-only --diff-filter=U | xargs -d '\n' git rm -q -f --; git $id commit -q -m group; echo "deleted by the group, changed on main, and taken as deleted: $(grep -c CONFLICT $w/merge1)"; }
landed=$(git $id commit-tree HEAD^{tree} -p $main -m "the group lands")
git switch -q -C grouptrial $head && git $id merge -q -X theirs -m "merge main with the group" $landed > $w/merge2 2>&1 || { git diff --name-only --diff-filter=U; echo "the merge of the head conflicts"; exit 9; }
echo "main $(git rev-parse --short=12 $main), with the group $(git rev-parse --short=12 $landed), branch $(git rev-parse --short=12 HEAD) of head $(git rev-parse --short=12 $head)"
git diff --name-only --diff-filter=A $main $landed -- $M | grep 'up.sql$' | xargs -n1 basename | sort > $w/files
echo "$(wc -l < $w/files) migrations of the group that main lacks; conflict marks in Go or SQL: $(git grep -l '^<<<<<<< ' -- '*.go' '*.sql' | wc -l)"
rm -rf $w/origin.git; git init -q --bare $w/origin.git; echo $d/.git/objects > $w/origin.git/objects/info/alternates; cat $d/.git/objects/info/alternates >> $w/origin.git/objects/info/alternates 2>/dev/null
git -C $w/origin.git update-ref refs/heads/main $landed; git -C $w/origin.git symbolic-ref HEAD refs/heads/main
git for-each-ref --format='create %(refname) %(objectname)' 'refs/tags/legion-envoy-v*' | git -C $w/origin.git update-ref --stdin
url=$(git remote get-url origin); trap 'git -C '$d' remote set-url origin '$url EXIT; git remote set-url origin $w/origin.git
go -C packages/envoy build -o $w/baseline ./internal/dispatch/store/cmd/baseline || exit 9
date -u +%T
$w/baseline cut --database-url "$S" --recorded production=$(find $TMPDIR/prodrows -name recorded.tsv) --recorded staging=$(find $TMPDIR/stagerows -name recorded.tsv) > $w/cut.out 2>&1; echo "cut exit $?"; date -u +%T
grep -a "^cut: \(main is\|the source\|it adds\|[0-9]* files of main\)\|FAILED\|^cut: this run stopped" $w/cut.out | cut -c1-900
new=$(ls $M/*_baseline.up.sql | sort | tail -1); git status --porcelain
rm -rf $w/without; mkdir -p $w/without/migrations; cp $M/* $w/without/migrations/; while read -r f; do rm -f $w/without/migrations/$f $w/without/migrations/${f%.up.sql}.down.sql; done < $w/files
cp $w/zz_group_test.go $B/
ZZ_SERVER="$S" ZZ_WITHOUT=$w/without ZZ_GROUP="$(tr '\n' ' ' < $w/files)" go -C packages/envoy test -tags testhooks -count=1 -v ./internal/dispatch/store/cmd/baseline -run '^TestZZTheGroupOverTheBaseline$' > $w/group.out 2>&1; echo "the group's files over the baseline: exit $?"
grep -a "@@\|^--- \|FAIL\|^ok" $w/group.out | cut -c1-600
body() { sed -n '/^SET LOCAL check_function_bodies/,$p' $1; }
echo "below the header: this baseline $(body $new | sha256sum | cut -c1-64), the one of the head alone $(body $TMPDIR/both1.baseline.sql | sha256sum | cut -c1-64)"
cp $new $w/group.baseline.sql; rm $B/zz_group_test.go; date -u +%T
