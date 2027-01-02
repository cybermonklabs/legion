#!/bin/bash
# usage: go.sh <commit> <run regex> <name>
set -u
cd /legion/scratch/tmp/rv2/n17989/probe
B=$(gzip -9c ${4:-rv2_probe_test.go} | base64 -w0)
cat > run-$3.sh <<X
set -u
cd packages/daemon
echo "dsn set: \${LEGION_TEST_PG_DSN:+yes}"
echo $B | base64 -d | gunzip > internal/daemon/rv2_probe_test.go
go test -c -o rv2.test ./internal/daemon/ 2> build.txt; echo "build exit \$?"; grep -v downloading build.txt | head -20
cd internal/daemon; : > ../../out.txt
for r in $2; do ../../rv2.test -test.count=1 -test.v -test.timeout 15m -test.parallel 8 -test.run "\$r" >> ../../out.txt 2>&1; echo "go test exit \$? \$r"; done
cd ../..
grep -E 'RESULT|^ *--- FAIL|panic|undefined|cannot use|build failed|daemon/[a-z_]+\.go:[0-9]+|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' out.txt | cut -c1-1100
X
"$LEGION_REMOTE_TEST" --ref "$1" --cpus 8 --mem 24Gi --shm 4Gi --sh "$(cat run-$3.sh)" > "run-$3.log" 2>&1
echo "exit $?"
L=$(grep -oE '/legion/scratch/tmp/legion-remote-test-[^ ]+\.log' "run-$3.log" | head -1)
echo "log $L"
grep -hE 'RESULT' "$L" "run-$3.log" | sed 's/^.*RESULT //' | sort -u > results-$3.txt
wc -l results-$3.txt
grep -hE -- '--- FAIL|go test exit|dsn set|undefined|cannot use|build failed|panic' "$L" "run-$3.log" | cut -c1-300 | sort | uniq -c | head -30
