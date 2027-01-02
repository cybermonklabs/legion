set -eu
cd /legion/scratch/tmp/m21; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=/legion/scratch/tmp/m21/index
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
H=$(cat ../m20/head); S=packages/envoy/internal/dispatch/store
rm -f index; git read-tree $H
git update-index --cacheinfo 100644,$(git hash-object -w new.sql),$S/migrations/20270101050002_refs_forms_owed_takes_waiting_texts.up.sql --cacheinfo 100644,$(git hash-object -w t.new.go),$S/refs_forms_owed_rule_migrations_test.go
T=$(git write-tree); C=$(git commit-tree $T -p $H -F msg); git diff --stat $H $C | cat; echo $C > head; echo "head $C"
