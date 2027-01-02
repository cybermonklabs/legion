set -u
cd packages/envoy; go mod download >/dev/null 2>&1
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${TEST_POSTGRES_URL:-}}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
go build ./... > /tmp/b 2>&1; echo "D build exit $?"; grep -v "^go: " /tmp/b | head -40 | sed 's/^/D   /'
for t in testhooks "" twobuild "testhooks multiprocess"; do
  go vet -tags "$t" ./... > /tmp/v 2>&1; c=$?
  echo "D vet [$t] exit $c"; grep -v "^go: \|^#" /tmp/v | cut -c1-260 | head -60 | sed 's/^/D   /'
done
t() { n=$1; shift; go test -tags testhooks -timeout 40m -v "$@" > /tmp/t 2>&1; c=$?; echo "D test $n exit $c pass=$(grep -cE '^--- PASS' /tmp/t) fail=$(grep -cE '^--- FAIL' /tmp/t) skip=$(grep -cE '^--- SKIP' /tmp/t)"; grep -E '^(FAIL|panic)|^ *--- FAIL' /tmp/t | cut -c1-240 | head -40 | sed 's/^/D   /'; if [ $c != 0 ]; then grep -E '_test.go:[0-9]+:' /tmp/t | grep -v "cloned from\|=== " | cut -c1-330 | head -70 | sed 's/^/D     /'; fi; }
A=./internal/dispatch/api/tests; D=./internal/dispatch
t advisorystore $D/store/advisorystore/
t pgchannels $D/pgchannels/
t store $D/store/
t storetest $D/store/storetest/
t moved $A/checks/ -run 'MovedMerge'
t conversations $A/conversations/ -run 'LiveSocket|LegionView|Resume'
t hub $A/delivery/
t workflow $A/workflow/ -run 'PlanBinding|Binding'
t issues $A/issues/ -run 'Projection|SQL'
t refs $D/refs/
t delivery $D/delivery/
t mirror $D/mergebot/mergebotstore/
