# usage: commit2.sh <base> <branch> <proof file>: as commit.sh, with the given text of the proof
cd $TMPDIR/r3/main; D=packages/envoy/cmd/dispatch; C=$TMPDIR/r3/cproof
export GIT_INDEX_FILE=$C/index-$$; git read-tree $1
git update-index --add --cacheinfo 100644,$(git hash-object -w $3),$D/twobuild_thread_follows_leave_proof_test.go
git update-index --add --cacheinfo 100644,$(git hash-object -w $C/BUILD.bazel),$D/BUILD.bazel
c=$(git commit-tree $(git write-tree) -p $1 -m "scratch: the run of legion-envoy-v102.3.0 beside INFRA-10513's migration, not for main")
rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE; git push -q -f origin $c:refs/heads/$2 2>&1 | grep -v "^remote"; echo $c
