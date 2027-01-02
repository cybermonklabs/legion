#!/bin/bash
# usage: PRE=<command run in packages/daemon before the build> go5.sh <commit> <run regexes> <name> <probe file>...   each file goes into internal/daemon as rv2_<n>_test.go
set -u
cd /legion/scratch/tmp/rv2/n17989/probe
commit=$1 tests=$2 name=$3; shift 3
{
echo 'set -u; cd packages/daemon'; echo "${PRE:-true}"; echo 'git diff --stat; git diff | grep -E "^[+-]"'
i=0; for f in "$@"; do i=$((i+1)); echo "echo $(gzip -9c "$f" | base64 -w0) | base64 -d | gunzip > internal/daemon/rv2_${i}_test.go"; done
cat <<X
go test -c -o rv2.test ./internal/daemon/ 2> build.txt; code=\$?; echo "build exit \$code"; grep -v downloading build.txt | head -20
[ \$code = 0 ] || exit 3
cd internal/daemon; : > ../../out.txt
for r in $tests; do ../../rv2.test -test.count=1 -test.v -test.timeout 20m -test.parallel 8 -test.run "\$r" >> ../../out.txt 2>&1; echo "go test exit \$? \$r"; done
cd ../..
grep -E 'RESULT|^ *--- FAIL|panic|_test.go:[0-9]+:' out.txt | cut -c1-1100
X
} > "run-$name.sh"
"$LEGION_REMOTE_TEST" --ref "$commit" --cpus ${CPUS:-8} --mem ${MEM:-24Gi} --shm 4Gi --sh "$(cat "run-$name.sh")" > "run-$name.log" 2>&1
echo "exit $?"
L=$(grep -oE '/legion/scratch/tmp/legion-remote-test-[^ ]+\.log' "run-$name.log" | head -1)
echo "log $L"
grep -hoE 'RESULT [A-Z] .*' "$L" | sed 's/^RESULT //' | sort -u > "r-$name.txt"
wc -l "r-$name.txt"
grep -hE -- '^(build exit|go test exit|internal/daemon/.*_test.go:[0-9]+)|--- FAIL' "$L" | cut -c1-300 | sort | uniq -c | head -30
