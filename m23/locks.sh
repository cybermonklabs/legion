set -eu
M=/legion/scratch/tmp/m23; export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git GIT_INDEX_FILE=$M/index2; D=packages/envoy/internal/dispatch/store/testdata
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
J=$(cat $M/head); rm -f $GIT_INDEX_FILE; git read-tree $J
T=$(git rev-parse refs/impl8/train:$D/lock_form_migrations.txt)
n=$(diff <(git cat-file blob $T) <(git show $J:$D/lock_form_migrations.txt) | grep -c '^> 2027010105000[3-9]_' || true); o=$(diff <(git cat-file blob $T) <(git show $J:$D/lock_form_migrations.txt) | grep -c '^[<>]' || true)
[ "$n" = 7 ] && [ "$o" = 7 ] || { echo "the list differs in more than my seven lines: $n $o"; exit 4; }
git update-index --cacheinfo 100644,$T,$D/lock_form_migrations.txt
E=$(git hash-object -w --stdin </dev/null)
for f in $(git show $J:$D/lock_form_migrations.txt | grep '^2027010105000[3-9]_'); do git update-index --add --cacheinfo 100644,$E,$D/lock_form_migrations.d/$f; done
N=$(git write-tree); K=$(git commit-tree $N -p $J -F $M/msg2); [ ${#K} = 40 ]; echo $K > $M/head; git diff --stat $J $K | cat; echo "join $K"
