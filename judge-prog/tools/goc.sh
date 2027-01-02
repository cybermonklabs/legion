cd /legion/scratch/tmp/impl/judge-prog; G="git -C ../w-lossj"
one() { l=$(mktemp); (cd $3 && find . -type f | sed 's#^\./##') >$l; (cd .. && bash commit2.sh $1 $2 judge-prog/$3 judge-prog/msg/$4 $l | tail -2); rm $l; $G rev-parse refs/keep/$1; }
bash tools/assemble.sh >/dev/null
one judge-prog-c1 832678b1ff78231d8a29876ea18b29f0de29f5d6 c1 1.txt
one judge-prog-c2 $($G rev-parse refs/keep/judge-prog-c1) c2 c2.txt
one judge-prog-c3 $($G rev-parse refs/keep/judge-prog-c2) c3 c3.txt
c=$($G rev-parse refs/keep/judge-prog-c3); $G -c pack.threads=1 push -q origin $c:refs/heads/legion/INFRA-9351.login-judge-program 2>&1 | grep -v ^remote; echo "pushed ${PIPESTATUS[0]} $c"; date -u
E=//packages/envoy; C=$E/internal/cipher
TITLE="the program behind the frame" bash tools/run.sh c3 $c $E:go_vet_linux $E:go_vet_darwin //:gazelle_test $E/cmd/envoy-login:envoy-login_test $E/internal/envoylogin:envoylogin_test $C/config:config_test $C/settingsfields:settingsfields_test $C/sessionpath:sessionpath_test $C/sessionlist:sessionlist_test $C/natslogin:natslogin_test $C/natscallout:natscallout_test_shard_1
