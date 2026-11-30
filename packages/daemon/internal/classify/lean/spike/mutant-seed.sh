#!/usr/bin/env bash
# Spike INFRA-6532 (B): run one go-mutesting mutant against the comparison's seed corpus alone
# (the corpus as it stands in testdata/), as mutant-one.sh does, and print
#   <mutant> <seed: caught|missed|timeout>
# With a third argument, a fuzz binary is also kept as <work>/<mutant>/fuzz.bin for a later
# fuzz run (mutant-fuzz.sh).
set -uo pipefail

MUT="$1"
WORK="$2"
KEEP="${3:-}"
PKG="$(git rev-parse --show-toplevel)"/packages/daemon
CLS="$PKG/internal/classify"
MODEL="$CLS/lean/.lake/build/bin/classify-model"

name="$(basename "$MUT")"
base="${name%.*}"
dir="$WORK/$name"
rm -rf "$dir"
mkdir -p "$dir"
printf '{"Replace":{"%s":"%s"}}\n' "$CLS/$base" "$MUT" >"$dir/overlay.json"
if ! (cd "$PKG" && go test -c -fuzz='^FuzzClassifyModel$' -overlay="$dir/overlay.json" -o "$dir/fuzz.bin" ./internal/classify/ >"$dir/build.log" 2>&1); then
	echo "$name nocompile"
	exit 0
fi
cp -r "$CLS/testdata" "$dir/testdata"
(cd "$dir" && CLASSIFY_MODEL="$MODEL" GOMAXPROCS=2 timeout 300 ./fuzz.bin -test.run='^FuzzClassifyModel$' \
	-test.fuzzcachedir="$dir/cache" >"$dir/seed.log" 2>&1)
case $? in
0) v=missed ;;
124) v=timeout ;;
*) v=caught ;;
esac
[ -z "$KEEP" ] && rm -f "$dir/fuzz.bin"
echo "$name $v"
