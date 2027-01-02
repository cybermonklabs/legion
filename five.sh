set -u
mkdir -p /work/out/live/evidence
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
[ -n "${LEGION_TEST_PG_DSN:-}" ] || export LEGION_TEST_PG_DSN="${DISPATCH_TEST_DATABASE_URL:-}"
git config --global --add safe.directory '*'
for sha in $(grep -E 'Pinned(Grants)?Revision +=' packages/daemon/internal/testenvoy/pinned.go | grep -oE '[0-9a-f]{40}'); do
  git fetch -q --depth=1 origin "$sha" && git worktree add -q --detach "$TMPDIR/pin-$sha" "$sha" && git worktree remove --force "$TMPDIR/pin-$sha" && echo "pinned $sha is whole"
done
fails=0
while read -r line; do
  [ -n "$line" ] || continue
  name=$(echo "$line" | tr ' /' '__'); started=$SECONDS
  (eval "timeout 2400 $line") < /dev/null > "/work/out/live/$name.log" 2>&1
  s=$?
  echo "RESULT $line exit=$s seconds=$((SECONDS-started))"
  [ $s = 0 ] || { fails=$((fails+1)); grep -nE '_test.go:[0-9]+:|^ *--- (FAIL|PASS)|FAIL|gave up' "/work/out/live/$name.log" | grep -v 'boot stages' | tail -40 | cut -c1-500; }
done <<'L'
bash scripts/e2e/first-message-receipt.sh
bash scripts/e2e/first-message-phase.sh
bash scripts/e2e/first-message-scope.sh
bash scripts/e2e/goal-check-live.sh --stage-only
bash scripts/e2e/left-session-claims.sh
L
cp -r $TMPDIR/legion-e2e-*-evidence.* /work/out/live/evidence/ 2>/dev/null
echo "LIVE failures=$fails"
[ $fails = 0 ]
