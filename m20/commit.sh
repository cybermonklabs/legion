set -eu
cd /legion/scratch/tmp/m20; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=/legion/scratch/tmp/m20/index
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
H=$(cat ../m18/head); F=packages/envoy/cmd/dispatch/twobuild_reference_queue_test.go
rm -f index; git read-tree $H; git update-index --cacheinfo 100644,$(git hash-object -w t.go),$F; T=$(git write-tree)
C=$(git commit-tree $T -p $H -F msg); git diff --stat $H $C; echo $C > head; echo "head $C"
git push origin $C:refs/heads/scratch/INFRA-10507-ref-queues-merge 2>&1 | grep -v '^remote' | tail -1
