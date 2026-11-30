#!/usr/bin/env bash
# Spike INFRA-6532 (B): one historical fault, re-created in a scratch copy of one classify file
# (<dir>/<file>), run through the comparison's seed corpus, then a fuzz run of CI's wall budget
# (120 s, 4 workers) from fresh seeds when the seeds miss it, and through the package's other
# tests. Prints
#   <dir> seed=<caught|missed> fuzz=<caught|missed|-> fuzzsecs=<n|-> existing=<caught|missed>
set -uo pipefail

dir="$1"
file="$2"
PKG="$(git rev-parse --show-toplevel)"/packages/daemon
CLS="$PKG/internal/classify"
MODEL="$CLS/lean/.lake/build/bin/classify-model"
printf '{"Replace":{"%s":"%s"}}\n' "$CLS/$file" "$dir/$file" >"$dir/overlay.json"
(cd "$PKG" && go test -c -fuzz='^FuzzClassifyModel$' -overlay="$dir/overlay.json" -o "$dir/fuzz.bin" ./internal/classify/ >"$dir/build.log" 2>&1) || {
	echo "$(basename "$dir") nocompile"
	exit 0
}
rm -rf "$dir/seedrun" && mkdir -p "$dir/seedrun" && cp -r "$CLS/testdata" "$dir/seedrun/"
(cd "$dir/seedrun" && CLASSIFY_MODEL="$MODEL" GOMAXPROCS=2 timeout 300 "$dir/fuzz.bin" -test.run='^FuzzClassifyModel$' \
	-test.fuzzcachedir="$dir/seedrun/cache" >log 2>&1)
if [ $? -eq 0 ]; then seed=missed; else seed=caught; fi
fuzz=- secs=-
if [ $seed = missed ]; then
	rm -rf "$dir/fuzzrun" && mkdir -p "$dir/fuzzrun" && cp -r "$CLS/testdata" "$dir/fuzzrun/"
	start=$(date +%s)
	(cd "$dir/fuzzrun" && CLASSIFY_MODEL="$MODEL" timeout 900 "$dir/fuzz.bin" -test.run='^FuzzClassifyModel$' \
		-test.fuzz='^FuzzClassifyModel$' -test.fuzztime=120s -test.parallel=4 -test.fuzzcachedir="$dir/fuzzrun/cache" >log 2>&1)
	if [ $? -eq 0 ]; then fuzz=missed; else fuzz=caught; secs=$(($(date +%s) - start)); fi
fi
(cd "$PKG" && go test -c -overlay="$dir/overlay.json" -o "$dir/plain.bin" ./internal/classify/ >>"$dir/build.log" 2>&1)
(cd "$CLS" && GOMAXPROCS=2 timeout 900 "$dir/plain.bin" -test.skip='^(FuzzClassifyModel|TestSpike.*)$' >"$dir/existing.log" 2>&1)
if [ $? -eq 0 ]; then existing=missed; else existing=caught; fi
echo "$(basename "$dir") seed=$seed fuzz=$fuzz fuzzsecs=$secs existing=$existing"
