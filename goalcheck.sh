set -u
mkdir -p /work/out/live/evidence
/work/bin/rt-npm-cache bun install --frozen-lockfile > /work/out/live/bun.log 2>&1 || { tail -5 /work/out/live/bun.log; exit 9; }
export LEGION_OMP_PATH=${LEGION_TEST_OMP:-$(command -v omp)}
[ -n "${LEGION_TEST_PG_DSN:-}" ] || export LEGION_TEST_PG_DSN="${DISPATCH_TEST_DATABASE_URL:-}"
git config --global --add safe.directory '*'
for sha in $(grep -E 'Pinned(Grants)?Revision +=' packages/daemon/internal/testenvoy/pinned.go | grep -oE '[0-9a-f]{40}'); do
  git fetch -q --depth=1 origin "$sha" && git worktree add -q --detach "$TMPDIR/pin-$sha" "$sha" && git worktree remove --force "$TMPDIR/pin-$sha" && echo "pinned $sha is whole"
done
ghd=$(mktemp -d) && curl -fsSL --retry 3 --max-time 120 -o "$ghd/gh.tar.gz" https://github.com/cli/cli/releases/download/v2.106.0/gh_2.106.0_linux_amd64.tar.gz && echo "a476449fa9625413c54a3734eded62e9e480e49f421ff08e7f3b3879c059a033  $ghd/gh.tar.gz" | sha256sum -c - && tar -xzf "$ghd/gh.tar.gz" -C "$ghd" --no-same-owner gh_2.106.0_linux_amd64/bin/gh || { echo "no native gh"; exit 8; }
export LEGION_E2E_GH_HELP_PATH="$ghd/gh_2.106.0_linux_amd64/bin/gh"; echo "gh help path: $LEGION_E2E_GH_HELP_PATH $("$LEGION_E2E_GH_HELP_PATH" --version | head -1)"
fails=0
while read -r line; do
  [ -n "$line" ] || continue
  name=$(echo "$line" | tr ' /' '__'); started=$SECONDS
  (eval "timeout 2400 $line") < /dev/null > "/work/out/live/$name.log" 2>&1
  s=$?
  echo "RESULT $line exit=$s seconds=$((SECONDS-started))"
  [ $s = 0 ] || { fails=$((fails+1)); grep -nE '_test.go:[0-9]+:|^ *--- (FAIL|PASS)|FAIL|gave up' "/work/out/live/$name.log" | grep -v 'boot stages' | tail -40 | cut -c1-500; }
done <<'L'
bash scripts/e2e/goal-check-live.sh --stage-only
L
cp -r $TMPDIR/legion-e2e-*-evidence.* /work/out/live/evidence/ 2>/dev/null
echo "LIVE failures=$fails"
[ $fails = 0 ]
