#!/usr/bin/env bash
# keep.sh <T>: commits the files named below to scratch/infra-9590-implementer-2, which shares no history with main.
set -eu
T=$1; B=scratch/infra-9590-implementer-2
cd "$T/signin"
export GIT_INDEX_FILE=$T/keep.index GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
rm -f "$GIT_INDEX_FILE"
for pair in twokit/live-stress.sh twokit/live-stress-in.sh twokit/faults11.py twokit/make-faults11.py twokit/cases2.sh twokit/msg-last.txt twokit/gap-body.md twokit/fill-gap-body.py twokit/cases.sh twokit/faults.sh msgs/tester.md msgs/reviewer.md msgs/architect.md twokit/keep.sh twokit/gap-head twokit/cases4-head twokit/cases5-head twokit/faults10.py kit/faults-apply.py kit/signin-faults.py kit/vets.json newerkit/remote.py newerkit/body2.md newerkit/faults5.txt signinkit/body.md signinkit/operate-note.md signinkit/mutants.py signinkit/labels.txt signinkit/body-last.md signinkit/body-final.md signinkit/cluster.sh twokit/body-final.md twokit/commit-putoff.txt twokit/follow-labels.txt twokit/commit-holes.txt twokit/all-labels.txt signinkit/red-body-final.md signinkit/stress2.sh signinkit/main.txt twokit/body.md twokit/faults.py twokit/labels.txt signinkit/layout_program_probe.go signinkit/layout_program_new.go signinkit/join_log.py settingskit/programs.go settingskit/programs_test.go settingskit/operate-rows.md settingskit/fragment.yaml settingskit/architecture.md settingskit/resolve.py settingskit/natslogin.py settingskit/body.md signinkit/body-c7.md signinkit/labels-c7.txt twokit/body-c4.md twokit/msg4.txt twokit/review2.py twokit/review2b.py twokit/review2c.py twokit/review2d.py settingskit/join.py settingskit/rest.py settingskit/form.py settingskit/labels.txt keep.sh twokit/faults5.py twokit/body-c4-final.md twokit/next-change.patch settingskit/body-draft.md settingskit/fault-names twokit/gap-found.py twokit/gap-texts.py twokit/gap-says.py twokit/gap-order.py twokit/gap-order2.py twokit/gap-body.md twokit/gap-before-exact.patch twokit/before-order.patch twokit/wait-body.md twokit/wait-stress.sh twokit/faults.sh twokit/faults7.py twokit/faults8.py twokit/make-faults8.py twokit/cases.sh twokit/gap-limit-head twokit/gap-exact-head twokit/wait-head3 twokit/zz_kill_live_test.go twokit/zz_speed_live_test.go twokit/guide-both.py twokit/wait-head4 twokit/gap1-head twokit/gap2-head twokit/cases-head twokit/make-faults9.py twokit/faults9.py twokit/gap3-head twokit/cases3-head twokit/fill-gap-body.py settingskit/resolve-join.py; do
  git update-index --add --cacheinfo "100644,$(git hash-object -w "$T/$pair"),$pair"
done
tree=$(git write-tree); unset GIT_INDEX_FILE
old=$(git ls-remote origin "refs/heads/$B" | cut -f1)
new=$(git commit-tree "$tree" ${old:+-p "$old"} -m "chore: notes and scripts of INFRA-9590's implementer-2" -m "Legion-Role: implementer
Omp-Session: 01a2afd6-344d-70c1-98d7-9dd0e9d7af92")
git push -q origin "$new:refs/heads/$B"
git ls-remote origin "refs/heads/$B"
