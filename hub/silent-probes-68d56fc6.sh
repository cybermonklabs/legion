set -u
JS=$(mktemp -d -p "/legion/scratch/tmp"); nats-server -a 127.0.0.1 -p 47432 -js -sd "$JS" > /legion/scratch/tmp/infra9352-tester/hub/real-68d56fc6-silent/nats.log 2>&1 & NATS=$!
sleep 1
cp /legion/scratch/tmp/infra9352-tester/hub/tester-real-switch.ts /legion/scratch/tmp/infra9352-tester/hub/head13157/packages/pi-envoy/test/
probe() { local pass=$1 label=$2 port=$3; shift 3; local hd; hd=$(mktemp -d -p "/legion/scratch/tmp"); (cd /legion/scratch/tmp/infra9352-tester/hub/head13157/packages/pi-envoy/test && env -i PATH="$PATH" TMPDIR="/legion/scratch/tmp" HOME="$hd" ENVOY_CONFIG_FILE="$hd/envoy.json" ENVOY_URL="http://127.0.0.1:$port" ENVOY_NATS_URL=nats://127.0.0.1:47432 PROBE_PORT="$port" "$@" timeout 120 bun --preload ../scripts/role-takeover/host-stub.ts tester-real-switch.ts) > /legion/scratch/tmp/infra9352-tester/hub/real-68d56fc6-silent/$pass/$label.out 2>&1; echo "$pass $label exit=$?" >> /legion/scratch/tmp/infra9352-tester/hub/real-68d56fc6-silent/results.txt; rm -rf "$hd"; }
for pass in head main; do
  rev=68d56fc6589c8c2900e5e3a496b15f902fe76ec3; [ $pass = main ] && rev=d1915a4eb8458c1b1530c965b74af921f317b907
  for f in pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts pi-envoy/src/role-topics.ts pi-envoy/src/subject-fates.ts envoy-client/src/relay-registration.ts envoy-client/src/consumer-delivery.ts; do git -C /legion/workspaces/cybermonklabs/legion/infra-9352 cat-file -e "$rev:packages/$f" 2>/dev/null && git -C /legion/workspaces/cybermonklabs/legion/infra-9352 show "$rev:packages/$f" > /legion/scratch/tmp/infra9352-tester/hub/head13157/packages/$f; done
  pids=()
  probe $pass unheld 49515 MODE=unheld ENVOY_ROLE_TOPICS='{"legion-controller":["notifications.team.tester-role-t"]}' & pids+=($!)
  probe $pass unheld-silent 49516 MODE=unheld RETURN=silent ENVOY_ROLE_TOPICS='{"legion-controller":["notifications.team.tester-role-t"]}' & pids+=($!)
  wait "${pids[@]}"
done
for f in pi-envoy/extensions/envoy.ts pi-envoy/src/registration-state.ts pi-envoy/src/role-topics.ts pi-envoy/src/subject-fates.ts envoy-client/src/relay-registration.ts envoy-client/src/consumer-delivery.ts; do git -C /legion/workspaces/cybermonklabs/legion/infra-9352 show "68d56fc6589c8c2900e5e3a496b15f902fe76ec3:packages/$f" > /legion/scratch/tmp/infra9352-tester/hub/head13157/packages/$f; done
rm -f /legion/scratch/tmp/infra9352-tester/hub/head13157/packages/pi-envoy/test/tester-real-switch.ts
kill $NATS; rm -rf "$JS"
