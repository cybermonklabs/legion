#!/usr/bin/env bash
set -u
name=$1 ref=$2 tests=$3
log="/legion/scratch/tmp/i8524/job-$name.log"
"$LEGION_REMOTE_TEST" --ref "$ref" --bazel //packages/daemon/internal/daemon:daemon_test_shard_1 --test-arg "-test.run=^($tests)\$" > "$log" 2>&1
echo "$name exit $?"
full=$(grep -oE 'full log: [^ ]+' "$log" | cut -d' ' -f3)
grep -E '^//.* (PASSED|FAILED|TIMEOUT)' "$log" | sort -u
python3 -I - "${full:-$log}" <<'P'
import re,sys
L=[re.sub(r'[\x00-\x08\x0b-\x1f]','',l) for l in open(sys.argv[1],errors='replace').read().split('\n')]
seen=set()
for l in L:
    m=re.match(r'\s*--- (PASS|FAIL): (\S+)',l)
    if m and m.groups() not in seen: seen.add(m.groups()); print(*m.groups())
for l in L:
    if re.search(r'^\s+\S+_test\.go:\d+: (the |a |an )?',l) and 'healthz' not in l and '404 to GET' not in l: print('  ',l.strip()[:420])
P
grep -ohE 'job builds/legion-rt-[a-z0-9]+' "$log" | sort -u
