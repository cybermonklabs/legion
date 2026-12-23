#!/usr/bin/env bash
# Compares one control run's parity records against the frozen base's recording of the same rows.
# Usage (in packages/dispatch): bash ../../.controls/pcompare.sh <run output dir>
# The base recording is the tester's c-thread base run of record at the frozen base 87ff2ea9 (run
# 20261219T103428Z-87ff2ea90a9c-2e92), its out/results staged as base.tar.gz and extracted at
# /work/tmp/base-rec by s1b-pre.sh.
# Playwright names each test's output directory from its file and title, which the frozen base's
# e2e tree shares with the head's, so the base's directory of the same name holds the same row.
# Prints the compare's lines; exits with its code, 2 for a candidate directory with no base one,
# 3 for a run that wrote no parity record.
set -u
O=${1:?run output dir}
B=/work/tmp/base-rec
S=$O.base
rm -rf "$S"; mkdir -p "$S"
n=0
for f in "$O"/*/parity.json; do
  [ -e "$f" ] || continue
  d=$(basename "$(dirname "$f")")
  if [ ! -f "$B/$d/parity.json" ]; then echo "PCOMPARE: base has no $d"; exit 2; fi
  mkdir -p "$S/$d" && cp "$B/$d/parity.json" "$S/$d/"
  n=$((n + 1))
done
[ $n -gt 0 ] || { echo "PCOMPARE: no candidate parity record under $O"; exit 3; }
echo "PCOMPARE: $n rows: $(ls "$S" | tr '\n' ' ')"
bun e2e/acceptance/inbox-thread-parity-compare.ts "$S" "$O" 2>&1
