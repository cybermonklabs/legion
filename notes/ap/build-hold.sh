#!/usr/bin/env bash
# build-hold.sh <name> <parent ref>: build.sh's commit with cases3.ts, and a wait in the editor's build before and after it joins the document; pushed to scratch
set -uo pipefail
W=/legion/scratch/tmp/wr/ap; cd /legion/scratch/tmp/et/ws/excerpts || exit 1; P=$(git rev-parse "$2^{commit}"); B=packages/proof-editor/src/progressive-build.ts; L=packages/proof-editor/src/lib.ts
git show "$P:$B" | python3 -I -c '
import sys
s=sys.stdin.read(); a="    } while (built < fragment.length);\n    await endOfTask();\n"; assert s.count(a)==1
sys.stdout.write(s.replace(a,a+"    await new Promise((done) => setTimeout(done, (globalThis as unknown as { apHold?: { beforeJoin?: number } }).apHold?.beforeJoin ?? 0));\n"))' > $W/hold-build.ts || exit 1
git show "$P:$L" | python3 -I -c '
import sys
s=sys.stdin.read(); a="    if (!alive) return handle;\n    await endOfTask();\n"; assert s.count(a)==1
sys.stdout.write(s.replace(a,a+"    await new Promise((done) => setTimeout(done, (globalThis as unknown as { apHold?: { afterJoin?: number } }).apHold?.afterJoin ?? 0));\n"))' > $W/hold-lib.ts || exit 1
exec 9>/legion/scratch/tmp/wr/th/git.lock; flock 9
idx=$(mktemp -u $W/idx.XXXXXX); export GIT_INDEX_FILE=$idx; git read-tree "$P" || exit 1
git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/hold-build.ts),$B" && git update-index --cacheinfo "100644,$(git hash-object -w --no-filters $W/hold-lib.ts),$L" || exit 1
N=$(jj --ignore-working-copy config get user.name) E=$(jj --ignore-working-copy config get user.email)
C=$(printf 'scratch: a wait in the build of the editor, not for merge (INFRA-7364)\n\nOmp-Session: 01a2bfd0-743f-76bf-bdca-14032fa9f6e2\nLegion-Role: implementer\n' | GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$E GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$E git commit-tree "$(git write-tree)" -p "$P") || exit 1
rm -f "$idx"; unset GIT_INDEX_FILE; git update-ref "refs/keep/ap-$1-base" "$C"; git diff --stat "$P" "$C" | cat; flock -u 9; exec 9>&-
exec bash $W/build.sh "$1" "refs/keep/ap-$1-base" cases3.ts
