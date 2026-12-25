#!/bin/bash
# run-d158-tail.sh: after run-d158-all.sh, the harness rows 38, 40, 41, 46 and 48 with main's production
# files in the tree (the runner's -t pattern matched none at a11ae9d1), then the head's files back.
set -u
H=/legion/scratch/tmp/infra9352-tester/hub; P=$H/headd158/packages; REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=d15801bf3c374723883798f7838a9fa13ab2c202; MAIN=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
PROD="pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts pi-envoy/src/role-topics.ts envoy-client/src/transport.ts"
set_code() { for f in $PROD; do git -C "$REPO" show "$1:packages/$f" > "$P/$f"; done; }
at_head() { for f in $PROD; do git -C "$REPO" show "$HEAD:packages/$f" | cmp -s - "$P/$f" || return 1; done; }
R=$H/rd158/harness
at_head || { echo "tree not at head at the start"; exit 1; }
flock /legion/scratch/tmp/infra9352.build.lock bash -c "
  $(declare -f set_code at_head); P=$P; REPO=$REPO; HEAD=$HEAD; PROD='$PROD'
  set_code $MAIN
  cd $P/pi-envoy && timeout 1500 bun test --timeout 50000 --reporter=junit --reporter-outfile=$R/named-rows-main2.xml extensions/role-differential.test.ts -t 'the reviewed order (38|40|41|46|48),' > $R/named-rows-main2.log 2>&1; e=\$?
  set_code $HEAD; at_head || { echo 'tree not back at head'; exit 4; }
  exit \$e"
echo "named-rows-main2 exit=$? $(date -u +%T)"
