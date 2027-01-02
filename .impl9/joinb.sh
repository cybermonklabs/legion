# joinb.sh <group or main ref> <migration prefix of 11 digits, as 20270102090> ; the joined commit of HEAD (or $H) and the ref, solved by m10.py; prints it, writes g5b.head
set -eu
cd /legion/scratch/tmp/impl9/clone; R=$1; N=$2; H=${H:-c3083a1fe36a31533b39bfe4076b1e65e91bec80}; S=packages/envoy/internal/dispatch; M=$S/store/migrations
git merge-tree --write-tree --name-only $R $H > ../g5bmt.out || true; T=$(head -1 ../g5bmt.out); sed -n '2,/^$/p' ../g5bmt.out
rm -rf ../g5bx; python3 -I ../m10.py $T ../g5bx; gofmt -l ../g5bx
export GIT_INDEX_FILE=/legion/scratch/tmp/impl9/g5b.index; rm -f $GIT_INDEX_FILE*; git read-tree $T
(cd ../g5bx; find . -type f | sed 's#^\./##') > ../g5b.list
(cd ../g5bx; git --git-dir=../clone/.git hash-object -w --stdin-paths < ../g5b.list) | paste - ../g5b.list | while IFS="$(printf '\t')" read h p; do printf '100644 %s\t%s\n' $h "$p"; done | git update-index --add --index-info
git ls-files -s $M | grep '/20270102055[123]00_' > ../g5b.mig
while read m h s p; do printf '0 0000000000000000000000000000000000000000\t%s\n100644 %s\t%s\n' "$p" "$h" "$(echo $p | sed "s#/20270102055\([123]\)00_#/$N\100_#")"; done < ../g5b.mig > ../g5b.newmig; git update-index --add --index-info < ../g5b.newmig; cut -f2 ../g5b.newmig
p=$S/github/snippets_private_answer_test.go; git cat-file blob :$p | sed "s/20270102055300_github_answers_ended/${N}300_github_answers_ended/" > ../snip.go; git update-index --cacheinfo 100644,$(git hash-object -w ../snip.go),$p
t=$(git write-tree); git diff --name-only $T $t > ../g5b.touched
if git grep -n '^<<<<<<< \|^>>>>>>> ' $t -- $(sed -n '2,/^$/p' ../g5bmt.out | sed '/^$/d'); then echo "markers left"; exit 1; fi
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
git commit-tree $t -p $H -p $(git rev-parse $R) -m "${MSG:-Merge the train group g0102-5b}" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer" | tee ../g5b.head
