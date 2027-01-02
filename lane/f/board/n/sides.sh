#!/bin/bash
# sides.sh <base> <ours> <main> <out> <path>...: what each side did to each path since base.
R=/legion/scratch/tmp/i10462/jr.git
B=$1 O=$2 M=$3 OUT=$4
shift 4
{
  for p in "$@"; do
    echo "######## $p"
    echo "=== ours"
    git -C $R --no-pager diff --no-color -U2 $B $O -- "$p" | cut -c1-1200
    echo "=== main"
    git -C $R --no-pager diff --no-color -U2 $B $M -- "$p" | cut -c1-1200
  done
  echo "DONE"
} > "$OUT" 2>&1
