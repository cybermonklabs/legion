#!/usr/bin/env bash
# main14.sh: part 14 on the main of refs/keep/p14-main, with its red twin; pushes wip-part14-main and -main-red
cd /legion/scratch/tmp/impl/login-answer/p14; g() { git -C /legion/scratch/tmp/impl/w-lossj "$@"; }; M=$(g rev-parse refs/keep/p14-main); rm -rf m mred; mkdir m
python3 -I tomain.py "$M" m || exit 1
bash commit14.sh login-part14-main "$M" "$M" msg.txt m; cp -r m mred; (cd mred && patch -s -p1 -i packages/envoy/internal/cipher/natscallout/testdata/mutants/nats-login-one-room-for-both.patch) || exit 1
bash commit14.sh login-part14-main-red refs/keep/login-part14-main refs/keep/login-part14-main msg-red.txt mred
g push -q -f origin refs/keep/login-part14-main:refs/heads/legion/INFRA-9351.wip-part14-main refs/keep/login-part14-main-red:refs/heads/legion/INFRA-9351.wip-part14-main-red; echo "push $?"; date -u +%H:%M:%SZ
