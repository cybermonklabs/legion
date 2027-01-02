set -euo pipefail
C=$1; out=$2; repo=$LEGION_WORKSPACE; M=packages/envoy/internal/dispatch/store/migrations
name=$(git -C "$repo" ls-tree --name-only $C $M/ | grep '_baseline.up.sql' | sort | tail -1)
export GIT_INDEX_FILE=$(mktemp -u)
git -C "$repo" read-tree $C
blob=$( { git -C "$repo" show "$C:$name"; echo 'delete from public.comments;'; } | git -C "$repo" hash-object -w --stdin)
git -C "$repo" update-index --cacheinfo 100644,$blob,"$name"
D=$(git -C "$repo" commit-tree $(git -C "$repo" write-tree) -p $C -m "control: the new baseline deletes the comments")
unset GIT_INDEX_FILE
git -C "$repo" push -q -f "$(git -C $LEGION_WORKSPACE remote get-url origin)" $D:refs/heads/scratch-infra-10598-control 2>&1 | grep -v '^remote' || true
echo "control $D of $name"
"$LEGION_REMOTE_TEST" --ref $D --bazel //packages/envoy/internal/dispatch/api/tests/issues:source_guards_test --out $out.log > $out.out 2>&1 || echo "exit $?"
grep -a -- '--- FAIL' $out.log | sort -u | cut -c1-200 | sed -n 1,20p; grep -a "$(basename $name)" $out.log | grep -a delete | sort -u | cut -c1-400 | sed -n 1,5p
