set -u
mkdir -p /work/out /work/tmp/driver
export TMPDIR=/work/tmp/driver GOWORK=off
ulimit -n 1000000 2>/dev/null || ulimit -n "$(ulimit -Hn)"
{ echo "files $(ulimit -n)"; nproc; df -h /dev/shm /work/tmp; cat /sys/fs/cgroup/cpu.max /sys/fs/cgroup/memory.max; git rev-parse HEAD; go version; uname -a; bash --version | head -n1; } > /work/out/machine.txt 2>&1
cat /work/out/machine.txt
cat > /work/tmp/observe.sh <<'OBSERVER'
# Usage: observe.sh <directory that will hold record-0> <output>
# One line a second: time before and after the answer (ns), last number and count of the mailbox stream, 1 where somebody
# answers the read service's calls and 0 where NATS says that nobody does, sizes of messages.tsv, returns.tsv, sent.tsv.
dir=$1 out=$2
now() { local t=${EPOCHREALTIME/[.,]/}; echo "${t}000"; }
size() { stat -c %s "$dir/record-0/$1" 2>/dev/null || echo 0; }
servers() { local c; for c in /proc/[0-9]*/cmdline; do tr '\0' '\n' <"$c" 2>/dev/null | sed -n 's/^-servers=//p'; done | head -n1; }
echo "before_ns after_ns last_seq messages listens messages_size returns_size sent_size" >"$out"
while :; do
	url=$(servers); url=${url%%,*}; url=${url#nats://}
	if [ -z "$url" ] || ! exec 3<>"/dev/tcp/${url%:*}/${url##*:}"; then sleep 1; continue; fi 2>/dev/null
	printf 'CONNECT {"verbose":false,"pedantic":false,"headers":true,"no_responders":true,"lang":"sh","version":"0","protocol":1,"name":"observer"}\r\nSUB _INBOX.observer.* 1\r\n' >&3 || continue
	n=0
	while :; do
		n=$((n + 1)) from=$(now) last= count= listens=1
		printf 'PUB envoy.catchup.v1.refuse.session.observer.observer _INBOX.observer.r%s 0\r\n\r\nPUB $JS.API.STREAM.INFO.ENVOY_MAILBOXES _INBOX.observer.s%s 0\r\n\r\n' "$n" "$n" >&3 2>/dev/null || break
		while IFS= read -r -t 5 line <&3; do
			case $line in
			PING*) printf 'PONG\r\n' >&3 ;;
			*'NATS/1.0 503'*) listens=0 ;;
			*'"last_seq":'*)
				last=${line#*\"last_seq\":} last=${last%%[!0-9]*}
				count=${line#*\"state\":\{\"messages\":} count=${count%%[!0-9]*}
				break ;;
			-ERR*) echo "# $line" >>"$out" ;;
			esac
		done
		[ -n "$last" ] || break
		echo "$from $(now) $last $count $listens $(size messages.tsv) $(size returns.tsv) $(size sent.tsv)" >>"$out"
		sleep 1
	done
	exec 3>&-
done
OBSERVER
cd packages/envoy || exit 9
( while :; do echo "$(date +%s%N) $(awk '/usage_usec|throttled_usec|nr_throttled/{printf "%s=%s ",$1,$2}' /sys/fs/cgroup/cpu.stat) mem=$(cat /sys/fs/cgroup/memory.current) load=$(cut -d' ' -f1 /proc/loadavg) io=$(awk '/^(some|full)/{split($5,a,"=");printf "%s:%s ",$1,a[2]}' /sys/fs/cgroup/io.pressure 2>/dev/null)"; sleep 5; done > /work/out/load.txt ) &
watch=$!
go test -c -tags natslive -o /work/tmp/driver.test ./internal/fanout/fanouttest/cmd/driver || exit 8
git status --short | head -3
cd internal/fanout/fanouttest/cmd/driver || exit 9
echo "== trial with 48 sessions"
bash /work/tmp/observe.sh /work/out/small /work/out/small-observed.txt & eye=$!
DRIVER_TEST_OUT=/work/out/small /work/tmp/driver.test -test.count=1 -test.v -test.timeout 5m -test.run '^TestTheRecordHoldsWhatWasSent$' > /work/out/small.log 2>&1
code=$?; kill $eye; tail -n 25 /work/out/small.log | cut -c1-600; cat /work/out/small/record-0/build.txt; awk 'NR==1||$5==0' /work/out/small-observed.txt | head -n 6; wc -l /work/out/small-observed.txt; [ $code = 0 ] || exit $code
echo "== 21,700 sessions, $(date -u +%FT%TZ)"
bash /work/tmp/observe.sh /work/out/big /work/out/big-observed.txt & eye=$!
DRIVER_TEST_SESSIONS=21700 DRIVER_TEST_DRIVERS=1 DRIVER_TEST_READ_SERVICES=3 DRIVER_TEST_START_SECONDS=110 DRIVER_TEST_RETURN_SECONDS=200 DRIVER_TEST_LOOK_SECONDS=900 DRIVER_TEST_OUT=/work/out/big \
  /work/tmp/driver.test -test.count=1 -test.v -test.timeout 100m -test.run '^TestTheRecordHoldsWhatWasSent$' > /work/out/big.log 2>&1
code=$?
echo "== ended $(date -u +%FT%TZ) with $code, memory peak $(cat /sys/fs/cgroup/memory.peak)"
kill $eye
grep -v 'fanout:' /work/out/big.log | tail -n 40 | cut -c1-900
kill $watch
du -sh /work/out; exit $code
