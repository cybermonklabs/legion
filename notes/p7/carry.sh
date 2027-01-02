#!/usr/bin/env bash
# usage: carry.sh; part (7) on #21499's head refs/impl7/rq: the two conflicts, the SQL written again, and the commit in p7/c7
set -uo pipefail
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE; cd $D/p7
R=$(git --git-dir=$G rev-parse refs/impl7/rq); S=packages/envoy/internal/dispatch/store
git --git-dir=$G show $R:$S/sqlfunctions_generated.go | grep -v '"refs_decisions_forms_owe_inserted_comment_block_refs"' > n/gen.go; gofmt -w n/gen.go
python3 -I - <<'E'
import re
D='/legion/scratch/tmp/fd/p7/n/'
s=open(D+'ARCHITECTURE.md').read()
def one(m):
    keep=[l for l in m[1].splitlines(True) if 'refs_grammar_owed' not in l]
    assert len(keep)==1,keep
    return keep[0]+m[2]
s,n=re.subn(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',one,s,flags=re.S); assert n==1
open(D+'arch.md','w').write(s)
E
rm -rf sql.old; cp -r sql sql.old; python3 -I funcs.py $R > rq2.sql; head -1 rq2.sql | cut -c1-600
python3 -I write.py rq2.sql rq2.sql || exit 1
echo "== the SQL against what part (7) had"; diff -r sql.old sql | cut -c1-200 | head -60
{ printf 'packages/envoy/ARCHITECTURE.md\t%s\n' $D/p7/n/arch.md; printf '%s/sqlfunctions_generated.go\t%s\n' $S $D/p7/n/gen.go; for f in sql/*.sql; do printf '%s/migrations/%s\t%s\n' $S $(basename $f) $D/p7/$f; done; } > n/edits.tsv
bash $D/bin/mk.sh $(head -1 mt7.txt) n/edits.tsv msg $R > c7; [ -s c7 ] || { echo "no commit"; exit 1; }
C=$(cat c7); echo "commit $C"
echo "== left names"; git --git-dir=$G grep -n -E '\b(block_grammar_owed|refs_(decisions_forms|decisions_forms_seed|grammar|one_source|one_source_seed|result_forms|store_forms)_owed|refs_one_source_seed_cursor)\b' $C -- packages scripts docs dispatch | sed 's/^[^:]*://' | grep -v '/migrations/\|CHANGELOG\|\.changes/' | cut -c1-200 | head -40
