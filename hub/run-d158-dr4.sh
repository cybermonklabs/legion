#!/bin/bash
# run-d158-dr4.sh: deep review (4)'s control and its variants (tester-differential-4.test.ts) in hub/headd158
# at #13157's d15801bf, under the build lock, checking the tree's production files are the head's before and
# after the run (run-d158-all.sh swaps them to main's between its own runs). Log in hub/rd158/harness/dr4.*.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub; P=$H/headd158/packages; REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=d15801bf3c374723883798f7838a9fa13ab2c202
PROD="pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts pi-envoy/src/role-topics.ts envoy-client/src/transport.ts"
at_head() { for f in $PROD; do git -C "$REPO" show "$HEAD:packages/$f" | cmp -s - "$P/$f" || return 1; done; }
R=$H/rd158/harness
cp $H/tester-differential-4.test.ts $P/pi-envoy/extensions/
flock /legion/scratch/tmp/infra9352.build.lock bash -c "
  $(declare -f at_head); HEAD=$HEAD; P=$P; REPO=$REPO; PROD='$PROD'
  at_head || { echo 'tree not at head before'; exit 3; }
  cd $P/pi-envoy && timeout 1500 bun test --timeout 50000 --reporter=junit --reporter-outfile=$R/dr4.xml extensions/tester-differential-4.test.ts > $R/dr4.log 2>&1; e=\$?
  at_head || { echo 'tree not at head after'; exit 4; }
  exit \$e"
echo "dr4 exit=$? $(date -u +%T)"
rm -f $P/pi-envoy/extensions/tester-differential-4.test.ts
