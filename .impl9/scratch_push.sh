# usage: scratch_push.sh <step script or -> [stop] ; puts HEAD and the files of .impl9 on the scratch branch, as a child of its last head
set -eu
cd $TMPDIR/impl9/clone
I=$TMPDIR/impl9; B=scratch/INFRA-10507-implementer-9
export GIT_INDEX_FILE=$I/scratch.index; rm -f $GIT_INDEX_FILE
git read-tree ${H:-HEAD}
put() { git update-index --add --cacheinfo "$1,$(git hash-object -w "$2"),.impl9/$3"; }
[ "$1" = - ] || put 100644 "$I/$1" step.sh
[ "${2:-}" = stop ] && put 100644 /dev/null stop
ls -d $(for f in m11.py m11.paths joinc.sh tc_cmd.sh hunks.py fixpins.sh v2c.lab queue4.sh m10.py joinb.sh vet_cmd.sh told.sh w2_f3.sql w2g5.py w2g5.sh w2lkf.sh queue2.sh inf3_cmd.sh q_cmd.sh m1x.lab m2x.lab m3x.lab m4x.lab m5x.lab m6x.lab have.lab plan78.md state_note.md labels.py follow.sh uw_notes_final.md w1.py w3.py w2_step.sh commit2.sh step_two.sh tests.txt stream.py step_full.sh step_test.sh uw_body.md getpatch.sh loopwait.sh commit.sh ed.py fastmerge.sh scratch_push.sh gen_job.sh loop_job.sh step_build.sh idx_body_final.md notes-next.md gone.txt q1.sql m1.py m2.py step_query.sh m3.py m4.py pat2.txt pr_draft.md pat.txt removed.txt start.sh start1.sh startall.sh starttwo.sh two_cmd.sh w2_cmd.sh split.py m6.py m7.py k1.lab k2.lab k3.lab k4.lab k5.lab k6.lab k7.lab save.sh poll.sh own.py inf_cmd.sh w2commit.sh j1x.lab j2x.lab m8.py joinc.sh childc.sh queue.sh m9.py both.py inf2_cmd.sh names_cmd.sh j3x.lab j4x.lab j5x.lab j6x.lab g5.msg; do echo "$I/$f"; done) $I/two/*.py $I/two/*.sh 2>/dev/null > $I/put.list || true
git hash-object -w --stdin-paths < $I/put.list | paste - $I/put.list | while IFS="$(printf '\t')" read h p; do printf '100644 %s\t.impl9/%s\n' "$h" "${p#$I/}"; done | git update-index --add --index-info
T=$(git write-tree); rm -f $GIT_INDEX_FILE; unset GIT_INDEX_FILE
P=$(cat $I/scratch.head)
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
C=$(git commit-tree $T -p $(git rev-parse ${H:-HEAD}) -p $P -m "scratch: the work and the drivers of unused-writes" -m "Omp-Session: 01a2d44f-e458-78f8-a9c4-a94457b8a542
Legion-Role: implementer")
git push origin $C:refs/heads/$B 2>&1 | tail -4
echo $C > $I/scratch.head
echo pushed $C
