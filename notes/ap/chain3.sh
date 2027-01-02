#!/usr/bin/env bash
# the build held open on main as soon as one of ap-new and ap-old has ended; the closer record at #17019's head once both have
cd /legion/scratch/tmp; L=wr/log; r() { git -C et/ws/excerpts rev-parse "refs/keep/ap-$1"; }; ended() { grep -qa 'JOB EXIT' $L/$1.log; }
bash wr/ap/build-hold.sh hold refs/keep/main-0830 > $L/ap-hold.log 2>&1 || exit 1
until ended ap-new || ended ap-old; do sleep 5; done
setsid nohup bash wr/dh/job.sh "$(r hold)" 1026 >> $L/ap-hold.log 2>&1 < /dev/null &
until ended ap-new && ended ap-old; do sleep 5; done
git -C et/ws/excerpts ls-remote origin refs/heads/scratch/infra-7364-approval-caret-head | grep -q "$(r head)" || bash et/bin/push-scratch.sh "$(r head):scratch/infra-7364-approval-caret-head" >> $L/ap-head.log 2>&1
exec bash wr/dh/job.sh "$(r head)" 1026 >> $L/ap-head.log 2>&1
