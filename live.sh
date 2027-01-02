set -u
mkdir -p /work/out/live
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
echo "TMPDIR=${TMPDIR:-} $(stat -c %U:%a ${TMPDIR:-/tmp})"
for t in tmux jj psql nats-server gh git python3 bun go jq curl omp sudo; do printf '%s=%s ' $t "$(command -v $t)"; done; echo
env | grep -E 'PG|POSTGRES|TEST_OMP|DATABASE_URL' | sed -E 's#://([^:@/]+):[^@]*@#://\1:***@#'
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
[ -n "${LEGION_TEST_PG_DSN:-}" ] || export LEGION_TEST_PG_DSN="${DISPATCH_TEST_DATABASE_URL:-}"
git config --global --add safe.directory '*'
fails=0
while read -r line; do
  [ -n "$line" ] || continue
  name=$(echo "$line" | tr ' /' '__')
  started=$SECONDS
  (eval "timeout 1500 $line") < /dev/null > "/work/out/live/$name.log" 2>&1
  s=$?
  echo "RESULT $line exit=$s seconds=$((SECONDS-started))"
  [ $s = 0 ] || { fails=$((fails+1)); tail -45 "/work/out/live/$name.log" | cut -c1-400; }
done <<'L'
bash scripts/e2e/check-states.sh
bash scripts/e2e/goal-context-reader.sh
bash scripts/e2e/goal-context-recovery.sh
bash scripts/e2e/handoff-records.sh
bash scripts/e2e/left-session-claims.sh
bash scripts/e2e/first-message-receipt.sh
bash scripts/e2e/first-message-phase.sh
bash scripts/e2e/first-message-scope.sh
bash scripts/e2e/goal-check-live.sh --stage-only
bash scripts/e2e/role-holders-real-sessions.sh
L
echo "LIVE failures=$fails"
[ $fails = 0 ]
