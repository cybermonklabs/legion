#!/usr/bin/env bash
# usage: run4.sh <commit> <log name> <label>...; runs the labels in one remote run and prints the verdicts.
# At a commit that holds #20989, a split test's plain name becomes all its numbered parts: the runner takes no test_suite.
set -uo pipefail
[ "$2" = w2 ] && [ -s /legion/scratch/tmp/fd/pr15 ] && bash /legion/scratch/tmp/fd/z15.sh
unset GIT_DIR GIT_INDEX_FILE
C=$1; N=$2; shift 2
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git
cd /legion/workspaces/cybermonklabs/legion/infra-10507
args=()
split=; git --git-dir=$G merge-base --is-ancestor 619f35e89b5f "$C" 2>/dev/null && split=1
for l in "$@"; do
  n=
  if [ -n "$split" ]; then p=${l#//}; n=$(git --git-dir=$G show "$C:${p%%:*}/BUILD.bazel" | awk -v t="${l##*:}" '/^[a-z_]+\(/{w=0} $1=="name"{x=$3; gsub(/[",]/,"",x); w=(x==t)} w && $1=="shards"{gsub(/,/,"",$3); print $3; exit}'); fi
  if [ -n "$n" ]; then for i in $(seq 1 "$n"); do args+=(--bazel "${l}_shard_$i"); done; else args+=(--bazel "$l"); fi
done
if [ -n "${DRY:-}" ]; then printf '%s\n' "${args[@]}" | grep -v -- --bazel; exit 0; fi
"$LEGION_REMOTE_TEST" --ref "$C" --out "$D/$N.log" "${args[@]}" > "$D/$N.out" 2>&1; echo "$N exit $?" | tee -a "$D/$N.out"
grep -a 'run record receipt' "$D/$N.out" | tail -1 | cut -c1-240
grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)' "$D/$N.log" | sed 's/  */ /g' | sort -u
grep -aE -- '--- FAIL: |; cap [0-9]+ s' "$D/$N.log" | tr -d '\026' | cut -c1-200 | head -12
