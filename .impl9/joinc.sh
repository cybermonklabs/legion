# joinc.sh <other parent>: the joined commit of HEAD and it, from g5mt.out's tree, g5x/ and the renamed migrations; prints it
cd /legion/scratch/tmp/impl9/clone; X=../g5x; T=$(head -1 ../g5mt.out); S=packages/envoy/internal/dispatch; M=$S/store/migrations
export GIT_INDEX_FILE=/legion/scratch/tmp/impl9/g5.index; rm -f $GIT_INDEX_FILE*
git read-tree $T || exit 1
for f in $(cd $X && find . -type f | sed 's#^\./##'); do git update-index --add --cacheinfo 100644,$(git hash-object -w $X/$f),$f || exit 1; done
git rm -q --cached --ignore-unmatch $S/access/session_projects_filled_test.go $S/api/conversations/system_message.go
git ls-files -s $M | grep '/20270102055[123]00_' | while read mode h stage f; do echo "$mode $h $f"; done > ../g5.mig
while read mode h f; do git update-index --force-remove $f; g=$(echo $f | sed 's#/2027010205510\+_#/20270102070100_#; s#/2027010205520\+_#/20270102070200_#; s#/2027010205530\+_#/20270102070300_#'); git update-index --add --cacheinfo $mode,$h,$g; echo "$f -> $g" >&2; done < ../g5.mig
p=$S/github/snippets_private_answer_test.go; git cat-file blob :$p | sed 's/20270102055300_github_answers_ended/20270102070300_github_answers_ended/' > ../snip.go; git update-index --cacheinfo 100644,$(git hash-object -w ../snip.go),$p
t=$(git write-tree) || exit 1
git grep -l '^<<<<<<< \|2027010205[5][123]00' $t -- . >&2
git commit-tree $t -p HEAD -p $1 -F ../g5.msg
