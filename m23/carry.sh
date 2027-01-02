# carry.sh <train ref name> [commit]: carries the join a1d7fbf432 (on g0102-5) onto the group at that ref; "commit" also makes the commit and writes m23/head5b
set -eu
M=/legion/scratch/tmp/m23; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git; P=packages/envoy/internal/dispatch
OLD=fd4236351981e694da252e1e976a4db68b198e3f; JOIN=a1d7fbf43219a26d9c8ae9158e52194119dfe361; PR=ccb40e6b5f840b0f5f3b4702974c1af66ce301e6
git fetch -q origin "+refs/train/check/$1:refs/impl8/g5b"; R=$(git rev-parse refs/impl8/g5b); echo "group $1 = $R ($(git log -1 --format=%cI $R))"
echo "old group is an ancestor: $(git merge-base --is-ancestor $OLD $R && echo yes || echo no)"
git merge-tree --write-tree --merge-base=$OLD $JOIN $R > $M/mt5b && echo "no conflict" || { grep '^CONFLICT' $M/mt5b | cut -c1-160; [ -z "$(grep '^CONFLICT' $M/mt5b | grep -vE 'store/(pool_leases|sqlfunctions_generated)\.go$')" ] || { echo "another file conflicts: stop"; exit 3; }; }
T=$(sed -n 1p $M/mt5b); C=$M/c5b; rm -rf $C; mkdir -p $C/base $C/ours $C/mt $C/out
for f in pool_leases.go sqlfunctions_generated.go; do git show $OLD:$P/store/$f > $C/base/$f; git show $JOIN:$P/store/$f > $C/ours/$f; git show $T:$P/store/$f > $C/mt/$f; done
python3 -I $M/carry.py $C; gofmt -l $C/out
export GIT_INDEX_FILE=$M/index5b; rm -f $GIT_INDEX_FILE; git read-tree $T
for f in pool_leases.go sqlfunctions_generated.go; do git update-index --cacheinfo 100644,$(git hash-object -w $C/out/$f),$P/store/$f; done
S=$P/store/migrations; A=20270101050000_refs_forms_owed_rule; B=20270101045900_refs_forms_owed_rule
[ -z "$(git ls-files "$S/20270101045900*")" ] || { echo "the new number is taken"; exit 6; }
git show $T:$S/$A.up.sql | sed "1s/$A/$B/" > $C/out/rule.sql; git show $T:$P/store/migration_locks_test.go | sed "s/\"$A\"/\"$B\"/" > $C/out/locks.go
[ "$(grep -c "$B" $C/out/rule.sql)" = 1 ] && [ "$(grep -c "$B" $C/out/locks.go)" = 1 ] && ! grep -q "$A" $C/out/rule.sql $C/out/locks.go || { echo "the rename did not take"; exit 6; }
for f in packages/envoy/cmd/dispatch-seed/seed_test.go $P/docs/window_membership_repair_test.go; do
  git show $R:$f | grep -q 20270101050000 && { echo "$f names the group's number"; exit 6; }
  git show $T:$f | sed 's/20270101050000/20270101045900/' > $C/out/t.go; [ "$(grep -c 20270101045900 $C/out/t.go)" = 1 ] && ! grep -q 20270101050000 $C/out/t.go || { echo "$f: the rename did not take"; exit 6; }
  git update-index --cacheinfo 100644,$(git hash-object -w $C/out/t.go),$f
done
git update-index --force-remove $S/$A.up.sql
git update-index --add --cacheinfo 100644,$(git hash-object -w $C/out/rule.sql),$S/$B.up.sql
git update-index --cacheinfo 100644,$(git hash-object -w $C/out/locks.go),$P/store/migration_locks_test.go
T=$(git write-tree); unset GIT_INDEX_FILE; echo "tree $T"
echo "== old group to new group: $(git diff --shortstat $OLD $R)"
git diff --name-status $OLD $R -- $P/store/migrations $P/store/testdata $P/refs $P/docs $P/store/pool_leases.go $P/store/migrations_written_once_test.go | sed "s#$P/##g" | head -40
echo "== files that my join and the new group both change"
comm -12 <(git diff --name-only $OLD $JOIN | sort) <(git diff --name-only $OLD $R | sort)
D=$(git ls-tree -r --name-only $T $P/store/migrations | sed 's#.*/##' | grep '\.up\.sql$' | cut -d_ -f1 | sort | uniq -d); echo "== numbers used twice: ${D:-none}"; [ -z "$D" ] || exit 7
rm -rf $M/train; mkdir $M/train; git diff --name-only --diff-filter=AM ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424 $R -- $P/store/migrations > $M/train.list; git archive $R $(cat $M/train.list) | tar -x -C $M/train --strip-components=6; echo "migrations of the group: $(ls $M/train | wc -l)"
python3 -I $M/clash2.py | cut -c1-900 | grep -v '^my queues\|^mine write'
if [ "${2:-}" = commit ]; then
  export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
  K=$(git commit-tree $T -p $PR -p $R -F $M/msg5b); [ ${#K} = 40 ]; echo $K > $M/head5b; echo "join $K"
fi
