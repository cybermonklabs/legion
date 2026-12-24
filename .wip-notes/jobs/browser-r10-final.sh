set -uo pipefail
mkdir -p /work/tmp/controls
cat > /work/tmp/controls/page-no-project-rule.patch <<'CONTROL_EOF'
--- a/packages/envoy/internal/dispatch/refs/graph.go
+++ b/packages/envoy/internal/dispatch/refs/graph.go
@@ -724,7 +724,7 @@
 	}
 	bind := binder(&args)
 	if query.viewer != nil {
-		sql.WriteString(" and " + sourceReadable("e.other_kind", "e.other_id", seen, readerArgument(bind, *query.viewer)))
+		sql.WriteString(" and " + sourceReadable("e.other_kind", "e.other_id", seen, nil))
 	}
 	if len(query.onlyEdges) > 0 {
 		kinds, fromKinds, fromIDs, named := make([]string, len(query.onlyEdges)), make([]string, len(query.onlyEdges)),
CONTROL_EOF
cat > /work/tmp/controls/count-no-project-rule.patch <<'CONTROL_EOF'
--- a/packages/envoy/internal/dispatch/refs/referenced_by.go
+++ b/packages/envoy/internal/dispatch/refs/referenced_by.go
@@ -238,7 +238,7 @@
 		return "", nil, err
 	}
 	bind := binder(&args)
-	viewer := readerArgument(bind, query.Viewer)
+	viewer := readerArgument(bind, model.Viewer{All: true})
 	counted := query.counted()
 	statement := `select count(*) from (` + rows + `) as e where ` + counted.condition(bind, seen, viewer)
 	if slices.Contains(counted.sourceKinds, BlockNodeKind) {
CONTROL_EOF
ROOT=$PWD; OUT=/work/evidence; mkdir -p "$OUT"
failures=0
echo "TESTED HEAD $(git rev-parse HEAD)"
echo "MERGE BASE TREE $(git -C "$RT_SECOND_ROOT" rev-parse HEAD)"
git diff --quiet HEAD || { echo "DIRTY TREE"; exit 3; }
initdb_path=$(command -v initdb || find /usr/lib/postgresql -path '*/bin/initdb' -print -quit)
export DISPATCH_E2E_PG_BIN=${initdb_path%/*}
summary() { grep -E '^\s+[0-9]+ (passed|failed|skipped|flaky|did not run)\b' "$1"; }
run() {
  local name=$1; shift
  "$@" > "$OUT/$name.log" 2>&1; local rc=$?
  echo "$name EXIT $rc"; summary "$OUT/$name.log"
  return $rc
}
(cd "$RT_SECOND_ROOT" && bun install --frozen-lockfile && cd packages/dispatch && bun run build:contracts && bun run build:web) > "$OUT/base-build.log" 2>&1
echo "BASE-BUILD-EXIT $?"
bun install --frozen-lockfile > "$OUT/head-install.log" 2>&1; echo "HEAD-INSTALL-EXIT $?"
cd "$ROOT/packages/dispatch"
(bun run build:contracts && bun run build:web) > "$OUT/head-build.log" 2>&1; echo "HEAD-BUILD-EXIT $?"
run first-page bun run e2e -- e2e/referenced-by-pages.e2e.ts --project=chromium --project=iphone -g 'first page' --reporter=list --retries=0 || failures=$((failures+1))
grep -E 'REFERENCED-BY-CLOCKS|REFERENCED-BY-COUNT-TIME' "$OUT/first-page.log" | head -20
export DISPATCH_E2E_MAIN_WEB_DIST="$RT_SECOND_ROOT/packages/dispatch/web/dist"
run same bun run e2e -- --config=e2e/main-bundle.config.ts e2e/referenced-by-as-main.main-bundle.ts --project=chromium --project=iphone -g 'as at main' --reporter=list --retries=0 || failures=$((failures+1))
for name in page-no-project-rule count-no-project-rule; do
  echo "=== CONTROL $name"
  git -C "$ROOT" apply "/work/tmp/controls/$name.patch" || { echo "CONTROL $name: PATCH DID NOT APPLY"; failures=$((failures+1)); continue; }
  git -C "$ROOT" diff --stat | cat
  run "ctl-$name" bun run e2e -- --config=e2e/main-bundle.config.ts e2e/referenced-by-as-main.main-bundle.ts --project=chromium -g 'leaves out a private project' --reporter=list --retries=0
  c=$?
  grep -nE '^\s+Error: ' -A4 "$OUT/ctl-$name.log" | head -12
  if grep -qE 'build failed|cannot use|undefined:' "$OUT/ctl-$name.log"; then echo "CONTROL $name DID NOT BUILD"; failures=$((failures+1));
  elif [ $c -eq 0 ]; then echo "CONTROL $name DID NOT FAIL"; failures=$((failures+1)); fi
  git -C "$ROOT" checkout -q -- . && git -C "$ROOT" diff --quiet HEAD && echo "CONTROL $name REVERTED"
done
unset DISPATCH_E2E_MAIN_WEB_DIST
echo "=== c-list-today-fails-on-main, merge-base half"
for f in packages/dispatch/e2e/referenced-by-pages.e2e.ts packages/dispatch/e2e/referenced-by-seed.ts packages/dispatch/e2e/act-clocks.ts packages/dispatch/web/src/features/refs/referenced-by-keys.ts; do
  mkdir -p "$(dirname "$RT_SECOND_ROOT/$f")"; cp "$ROOT/$f" "$RT_SECOND_ROOT/$f"
done
git -C "$RT_SECOND_ROOT" status --short
cd "$RT_SECOND_ROOT/packages/dispatch"
run today-base bun run e2e -- e2e/referenced-by-pages.e2e.ts --project=chromium --project=iphone -g "today's header opens Referenced by on its first page" --reporter=list --retries=0
t=$?
grep -nE '^\s+Error: ' -A2 "$OUT/today-base.log" | head -12
grep -qE 'Cannot find module|Could not resolve|SyntaxError' "$OUT/today-base.log" && { echo "TODAY-BASE SETUP FAILURE"; failures=$((failures+1)); }
[ $t -ne 0 ] || { echo "TODAY-BASE DID NOT FAIL"; failures=$((failures+1)); }
echo "FAILURES $failures"
[ "$failures" -eq 0 ]
