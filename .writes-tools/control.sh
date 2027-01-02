set -euo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-10574.writes
H=$(jj -R "$W" log -r 'exactly(bookmarks(exact:"legion/INFRA-10574-writes-scratch-2"),1)' --no-graph -T commit_id)
test "$(jj -R "$W" log -r @ --no-graph -T empty)" = true
for c in ${1:-unread freshkey}; do
  jj -R "$W" abandon "bookmarks(exact:\"legion/INFRA-10574-writes-control-$c\")" >/dev/null 2>&1 || true
  jj -R "$W" new "$H" -m "Control: $c, never to merge" >/dev/null 2>&1
  python3 -I - "$W/packages/dispatch/web/src/features" "$c" <<'PY'
import sys
root,c=sys.argv[1:]
def r(p,a,b):
    s=open(f"{root}/{p}").read(); assert s.count(a)==1,(p,a,s.count(a)); open(f"{root}/{p}","w").write(s.replace(a,b))
if c=="unread":
    r("writes/took-effect.ts",": standsInThread(request, key).catch(() => false);",": standsInThread(request, key).then(() => false, () => false);")
    r("conversation-tree/tree-line-store.ts",'    return holds(edit);\n','    return false;\n')
    r("conversation-tree/tree-line-store.ts",'    if (isFree) return false;\n','    if (isFree || row !== undefined) return false;\n')
    r("conversation-tree/tree-line-store.ts",'      const isThere = rowHolds(row, { negative, text: line.text });\n','      const isThere = false;\n')
else:
    r("../api/client.ts","{ [IDEMPOTENCY_KEY_HEADER]: key }","{ [IDEMPOTENCY_KEY_HEADER]: crypto.randomUUID() }")
PY
  jj -R "$W" bookmark set "legion/INFRA-10574-writes-control-$c" -r @ --allow-backwards >/dev/null 2>&1
  jj -R "$W" git push --bookmark "legion/INFRA-10574-writes-control-$c" 2>&1 | tail -1
  echo "$c $(jj -R "$W" log -r @ --no-graph -T commit_id)"
  jj -R "$W" --no-pager diff -r @ --git | grep -E '^[+-]'
done
jj -R "$W" new "$H" >/dev/null 2>&1
jj -R "$W" log -r '@|@-' --no-graph -T 'commit_id.short() ++ " " ++ empty ++ " " ++ description.first_line() ++ "\n"'
