#!/usr/bin/env bash
# Spike INFRA-6532 (B): run one go-mutesting mutant of the classify package.
#
# Usage: mutant-one.sh <mutant file, e.g. .../decisions.go.123> <work dir>
#
# The mutant replaces its file through `go test -overlay`, so the checkout is never written. The
# test binary runs in a private directory holding a fresh copy of testdata/, with a private fuzz
# cache. It prints one line:
#   <mutant> <file> <line> <func> <build> <seed> <existing>
# build: ok|nocompile; seed and existing: caught|missed|timeout (the comparison's seed corpus, and
# the package's other tests, `go test ./internal/classify/` less the spike's own).
set -uo pipefail

MUT="$1"
WORK="$2"
PKG="$(git rev-parse --show-toplevel)"/packages/daemon
CLS="$PKG/internal/classify"
MODEL="$CLS/lean/.lake/build/bin/classify-model"

name="$(basename "$MUT")"
base="${name%.*}"
dir="$WORK/$name"
rm -rf "$dir"
mkdir -p "$dir"

line="$(diff "$CLS/$base" "$MUT" | head -1 | sed -E 's/^([0-9]+).*/\1/')"
func="$(awk -v l="$line" '
	/^func / { name=$0; sub(/^func (\([^)]*\) )?/, "", name); sub(/[(\[].*/, "", name); start=NR }
	/^}/ { if (start && l >= start && l <= NR) { print name; found=1; exit } start=0 }
	END { if (!found) print "<toplevel>" }' "$CLS/$base")"

printf '{"Replace":{"%s":"%s"}}\n' "$CLS/$base" "$MUT" >"$dir/overlay.json"
if ! (cd "$PKG" && go test -c -overlay="$dir/overlay.json" -o "$dir/test.bin" ./internal/classify/ >"$dir/build.log" 2>&1); then
	echo "$name $base $line $func nocompile - -"
	exit 0
fi
cp -r "$CLS/testdata" "$dir/testdata"

verdict() {
	case "$1" in
	0) echo missed ;;
	124) echo timeout ;;
	*) echo caught ;;
	esac
}

(cd "$dir" && CLASSIFY_MODEL="$MODEL" GOMAXPROCS=2 timeout 300 ./test.bin -test.run='^FuzzClassifyModel$' \
	-test.fuzzcachedir="$dir/cache" >"$dir/seed.log" 2>&1)
seed="$(verdict $?)"
(cd "$dir" && GOMAXPROCS=2 timeout 900 ./test.bin -test.skip='^(FuzzClassifyModel|TestSpike.*)$' >"$dir/existing.log" 2>&1)
existing="$(verdict $?)"
rm -f "$dir/test.bin"
echo "$name $base $line $func ok $seed $existing"
