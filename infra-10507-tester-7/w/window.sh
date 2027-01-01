set -uo pipefail
root=$PWD; export GOWORK=off; O=/work/tmp/older; mkdir -p $O
pkg=packages/envoy/internal/dispatch/mergewindow
for v in newest:fa347024706fa23994061424d4c4ff2aa4f83e02 production:466738af8418ef7d1be0e881b60fdba6ba3a5255 floor:8651a9fd6b8ba39c8c5bde552dbc90fc5be9337a; do
  n=${v%%:*} sha=${v#*:}
  git fetch --quiet --depth 1 --no-tags https://github.com/cybermonklabs/legion.git $sha || git cat-file -e $sha || exit 70
  mkdir -p $O/$n && git archive $sha packages/contracts packages/envoy | tar -x -C $O/$n || exit 70
  mkdir -p $O/$n/$pkg/journaldriver && cp $root/$pkg/journaldriver/main.go $O/$n/$pkg/journaldriver/main.go
  (cd $O/$n/packages/envoy && go build -tags testhooks -o $O/driver-$n ./internal/dispatch/mergewindow/journaldriver) && echo "BUILT $n $sha" || { echo "NOT BUILT $n"; exit 71; }
done
cd $root/packages/envoy
go test -tags testhooks -c -o $O/proof.test ./internal/dispatch/mergewindow/ || exit 72
cd internal/dispatch/mergewindow
rc=0
run() { echo "=== CASE older=$1 beside=[${PROOF_BESIDE:-}] variant=[$2] want=$3"; PROOF_OLDER=$O/driver-$1 PROOF_VARIANT="$2" $O/proof.test -test.v -test.count=1 -test.timeout 15m -test.run '^TestZZTester' > $O/out 2>&1; got=$?; grep -vE '^=== |level=(INFO|WARN)|(INFO|WARN) dispatch|storetest: |testdb: ' $O/out; if [ "$3" = pass ]; then [ $got = 0 ] || rc=1; else [ $got != 0 ] || { echo "CONTROL PASSED"; rc=1; }; fi; echo "=== END exit $got"; }
run newest "" pass
run production "" pass
PROOF_BESIDE=$O/driver-newest run floor "" pass
run newest "the old rows are deleted in place of moved" fail
exit $rc
