set -u
mkdir -p /work/out /work/tmp/driver
export TMPDIR=/work/tmp/driver GOWORK=off
ulimit -n 1000000 2>/dev/null || ulimit -n "$(ulimit -Hn)"
{ echo "files $(ulimit -n)"; nproc; df -h /dev/shm /work/tmp; cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max; git rev-parse HEAD; go version; uname -a; } > /work/out/machine.txt 2>&1
cat /work/out/machine.txt
cd packages/envoy || exit 9
( while :; do echo "$(date +%s%N) $(awk '/usage_usec|throttled_usec|nr_throttled/{printf "%s=%s ",$1,$2}' /sys/fs/cgroup/cpu.stat) mem=$(cat /sys/fs/cgroup/memory.current) load=$(cut -d' ' -f1 /proc/loadavg)"; sleep 5; done > /work/out/load.txt ) &
watch=$!
go test -c -tags natslive -o /work/tmp/driver.test ./internal/fanout/fanouttest/cmd/driver || exit 8
cd internal/fanout/fanouttest/cmd/driver || exit 9
echo "== trial with 48 sessions"
DRIVER_TEST_OUT=/work/out/small /work/tmp/driver.test -test.count=1 -test.v -test.timeout 5m -test.run '^TestTheRecordHoldsWhatWasSent$' > /work/out/small.log 2>&1
code=$?; tail -n 25 /work/out/small.log | cut -c1-600; [ $code = 0 ] || exit $code
echo "== 21,700 sessions, $(date -u +%FT%TZ)"
DRIVER_TEST_SESSIONS=21700 DRIVER_TEST_DRIVERS=1 DRIVER_TEST_READ_SERVICES=3 DRIVER_TEST_START_SECONDS=440 DRIVER_TEST_RETURN_SECONDS=200 DRIVER_TEST_LOOK_SECONDS=300 DRIVER_TEST_OUT=/work/out/big \
  /work/tmp/driver.test -test.count=1 -test.v -test.timeout 100m -test.run '^TestTheRecordHoldsWhatWasSent$' > /work/out/big.log 2>&1
code=$?
echo "== ended $(date -u +%FT%TZ) with $code, memory peak $(cat /sys/fs/cgroup/memory.peak)"
tail -n 40 /work/out/big.log | cut -c1-900
kill $watch
du -sh /work/out; exit $code
