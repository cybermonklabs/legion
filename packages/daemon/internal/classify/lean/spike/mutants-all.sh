#!/usr/bin/env bash
# Spike INFRA-6532 (B): run every go-mutesting mutant of the slice's four files through
# mutant-one.sh, six at a time. Mutants of decisions.go past line 1236 (withoutDeletions' end,
# where the merge-state, conflict and design-gate rules begin) lie outside the slice and are
# listed as out-of-slice without running.
#
# Usage: mutants-all.sh <go-mutesting tmp root> <work dir> <results file>
set -uo pipefail

ROOT="$1"
WORK="$2"
OUT="$3"
HERE="$(cd "$(dirname "$0")" && pwd)"
CLS="$(git rev-parse --show-toplevel)"/packages/daemon/internal/classify
mkdir -p "$WORK"
: >"$OUT"

list="$WORK/mutants.txt"
: >"$list"
for m in "$ROOT"/*/*.go.*; do
	name="$(basename "$m")"
	base="${name%.*}"
	line="$(diff "$CLS/$base" "$m" | head -1 | sed -E 's/^([0-9]+).*/\1/')"
	if [ "$base" = decisions.go ] && [ "$line" -gt 1236 ]; then
		echo "$name $base $line - out-of-slice - -" >>"$OUT"
	else
		echo "$m" >>"$list"
	fi
done
xargs -P 6 -I{} bash "$HERE/mutant-one.sh" {} "$WORK" <"$list" >>"$OUT"
