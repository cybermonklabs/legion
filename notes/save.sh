# save.sh: keep drafts and scripts on the scratch branch scratch-infra-10598-notes
set -e
cd "$LEGION_WORKSPACE"; export GIT_INDEX_FILE=$TMPDIR/notes.index; rm -f $GIT_INDEX_FILE; git read-tree --empty
for f in answers.md pr-body.md t13.sh save.sh real/*.sh real/*.py real/*.txt off/*.sh control/*; do :; done
(cd $TMPDIR && ls answers.md answers.out.md pr-body.md pr-body.r1.md round1.md t.sh commit.sh head t13.sh save.sh real/*.sh real/*.py real/*.txt off/*.sh control/* group/*.sh group/*.go ways/*.go) | while read f; do b=$(git hash-object -w $TMPDIR/$f); git update-index --add --cacheinfo 100644,$b,notes/$f; done
t=$(git write-tree); c=$(git commit-tree $t -m 'notes of INFRA-10598'); unset GIT_INDEX_FILE
git push -q -f origin $c:refs/heads/scratch-infra-10598-notes 2>&1 | grep -v '^remote' || true; echo saved $c
