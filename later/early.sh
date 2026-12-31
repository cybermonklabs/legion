#!/usr/bin/env bash
# early.sh <run>:<line>... : downloads ended jobs of runs that still go and prints their verdicts
for x in "$@"; do r=${x%%:*}; n=${x#*:}; D=tester/cfinal/early-$r/$n; [ -d "$D" ] || { mkdir -p "$D"; gh run download "$r" -R cybermonklabs/legion -n "tester-$n" -D "$D" 2>&1 | tail -1; }
for f in $(find "$D" -name verdicts.jsonl | sort); do echo "== $n"; jq -r '[.case,.name,.verdict,(.reason//"")]|join(" | ")' "$f" | grep -v '^    at .*\(node_modules\|native:\)' | cut -c1-${CUT:-900} | head -${LINES_MAX:-14}; done; done
