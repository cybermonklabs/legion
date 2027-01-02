#!/usr/bin/env bash
# repair.sh <main ref>: one commit on that main with the two test repairs (doc.e2e.ts, typing-hold.e2e.ts); sets refs/keep/repair2, pushes nothing
set -euo pipefail
W=/legion/scratch/tmp/wr/th; cd /legion/scratch/tmp/et/ws/excerpts; P=$(git rev-parse "$1^{commit}"); E2=packages/dispatch/e2e; mkdir -p $W/out
git show "$P:$E2/doc.e2e.ts" | python3 -I -c '
import sys
s=sys.stdin.read(); a="    spec: \"# Document behind another tab\\n\\nIt stays connected.\\n\",\n"; assert s.count(a)==1
sys.stdout.write(s.replace(a,"    spec: \"It stays connected.\\n\",\n"))' > $W/out/doc.e2e.ts
git show "$P:$E2/typing-hold.e2e.ts" | python3 -I -c '
import sys
s=sys.stdin.read(); i=s.index("async function replyInThePane("); a="  await page.keyboard.type(\"It is \");\n"; j=s.index(a,i)+len(a); assert s[j:].startswith("  return box;\n}\n")
n="""  await expect(
    inboxPane(page)
      .locator("[data-held-foot-send-row]")
      .getByRole("button", { exact: true, name: "Send" })
  ).toBeEnabled();
"""
sys.stdout.write(s[:j]+n+s[j:])' > $W/out/typing-hold.e2e.ts
exec 9>$W/git.lock; flock 9
idx=$(mktemp -u $W/idx.XXXXXX); export GIT_INDEX_FILE=$idx; git read-tree "$P"
for f in doc typing-hold; do git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/out/$f.e2e.ts),$E2/$f.e2e.ts"; done
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$({ cat $W/msg818.txt; printf '\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n'; } | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p "$P")
rm -f "$idx"; unset GIT_INDEX_FILE; git update-ref refs/keep/repair2 "$C"; echo "COMMIT $C on $P"; git diff "$P" "$C" | cat
