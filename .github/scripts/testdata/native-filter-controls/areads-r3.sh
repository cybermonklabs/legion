#!/usr/bin/env bash
# a-reads' controls at a head: each copy of the head, checked alone with check-ci-filters.sh.
# Usage: areads-r3.sh <head sha> <out dir> <repository>
H=$1; o=$2; R=$3
mkdir -p "$o"
cd -- "$R" || exit 1
w=$(mktemp -d "$TMPDIR/areads-wt.XXXXXX")
git worktree add -q --detach "$w/t" "$H" || exit 1
export GOFLAGS=-p=1
f=packages/daemon/internal/prompts/roles_test.go
old=$(mktemp "$TMPDIR/areads-old.XXXXXX")
git show c458711cf8:$f > "$old"
run() { # <label>
  local s=$(date +%s)
  (cd "$w/t" && env -u GOROOT GOTOOLCHAIN=local .github/scripts/check-ci-filters.sh) > "$o/$1.log" 2>&1
  local c=$?
  echo "$1 exit=$c $(( $(date +%s)-s ))s | $(grep -E 'CI filter problem|every ci.yaml filter' "$o/$1.log" | tail -1 | cut -c1-200)"
  grep -E '::error' "$o/$1.log" | head -3 | cut -c1-500
  (cd "$w/t" && git checkout -q -- . && git clean -q -fd -- .github packages/daemon/internal/prompts)
}
# 1. the head's one //ci:reads line taken out
(cd "$w/t" && grep -v '^//ci:reads ' $f > $f.new && mv $f.new $f); run head-line
# 2-4. c458711cf8's roles_test.go, each of its three lines taken out alone
mapfile -t L < <(grep -n '^//ci:reads ' "$old" | cut -d: -f1)
echo "c458711cf8 lines: ${L[*]}"
i=0
for n in "${L[@]}"; do
  i=$((i+1))
  (cd "$w/t" && sed "${n}d" "$old" > $f); echo "copy $i drops: $(sed -n "${n}p" "$old" | cut -c1-120)"; run old-line-$i
done
# 5. tool-fallback-arm.py deleted
(cd "$w/t" && rm .github/ci-gates/tool-fallback-arm.py); run gate-deleted
# with c458711cf8's file whole: the check must pass, so the three copies test their own line
(cd "$w/t" && cp "$old" $f); run old-whole
rm -f "$old"
git worktree remove --force "$w/t" && rmdir "$w"
echo "done $(date -u +%FT%TZ)"
