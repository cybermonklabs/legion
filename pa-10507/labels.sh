#!/bin/bash
# labels.sh <commit> <out> <label...>: runs the labels at commit.
cd /legion/scratch/tmp/pa-10507; c=$1 out=$2; shift 2; a=(); for l in "$@"; do a+=(--bazel "$l"); done
exec "$LEGION_REMOTE_TEST" --ref "$c" --out "/legion/scratch/tmp/pa-10507/$out.log" --tail 40 "${a[@]}" > "$out.out" 2>&1
