#!/usr/bin/env bash
# usage: carry8.sh; part (7) on #21499's head refs/impl7/rq_new: the three scripts solved by solve8.py, the SQL written again, the commit in p7/c8
set -uo pipefail
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE; cd $D/p7
R=$(git --git-dir=$G rev-parse refs/impl7/rq_new); S=packages/envoy/internal/dispatch/store; T=$(sed -n 1p mt7.new)
rm -rf sql.old; cp -r sql sql.old; python3 -I funcs.py $R > rq3.sql; echo "functions: $(wc -l < rq2.sql) lines before, $(wc -l < rq3.sql) now"; diff rq2.sql rq3.sql | cut -c1-200 | sed -n 1,40p
python3 -I write.py rq3.sql rq3.sql || exit 1
echo "== the SQL against what part (7) had"; diff -r sql.old sql | cut -c1-220 | sed -n 1,60p
{ for f in card-questions.sh card_questions.py card_questions_launcher_test.py; do printf 'packages/envoy/scripts/%s\t%s\n' $f $D/p7/k/s/$f; done; for f in sql/*.sql; do printf '%s/migrations/%s\t%s\n' $S $(basename $f) $D/p7/$f; done; } > n/edits8.tsv
bash $D/bin/mk.sh $T n/edits8.tsv msg $R > c8; [ -s c8 ] || { echo "no commit"; exit 1; }
C=$(cat c8); echo "commit $C"; git --git-dir=$G diff --stat=120 $R $C | sed -n '$p'
git --git-dir=$G ls-tree $C packages/envoy/scripts/card-questions.sh packages/envoy/scripts/card_questions.py
git --git-dir=$G ls-tree $R packages/envoy/scripts/card-questions.sh packages/envoy/scripts/card_questions.py
echo "== left names"; timeout 50 git --git-dir=$G grep -n -E '\b(block_grammar_owed|refs_(decisions_forms|decisions_forms_seed|grammar|one_source|one_source_seed|result_forms|store_forms)_owed|refs_one_source_seed_cursor)\b' $C -- . ':!*/migrations/*' ':!*/CHANGELOG.md' ':!*.zst' | cut -d: -f2- | cut -d: -f1 | sort | uniq -c
echo "== migrations of main since the old head that name a queue"; timeout 50 git --git-dir=$G diff --name-only --diff-filter=A refs/impl7/rq $R -- $S/migrations | while read f; do git --git-dir=$G grep -lE '\b(block_grammar_owed|refs_(decisions_forms|decisions_forms_seed|grammar|one_source|one_source_seed|result_forms|store_forms)_owed|refs_one_source_seed_cursor)\b' $R -- $f; done
