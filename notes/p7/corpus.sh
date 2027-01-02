#!/usr/bin/env bash
# usage: corpus.sh <commit>; p7/n/x.sent.zst: the recorded statements of the commit without those that name a queue of part (7)
set -euo pipefail
D=/legion/scratch/tmp/fd/p7; G=/legion/repos/github.com/cybermonklabs/legion/.git; unset GIT_DIR GIT_INDEX_FILE; cd $D/n
git --git-dir=$G show "$1:packages/envoy/internal/dispatch/store/testdata/classof_sent.tsv.zst" > sent.zst
zstd -dqf sent.zst -o sent.tsv
python3 -I $D/corpus.py sent.tsv sent.out.tsv block_grammar_owed refs_grammar_owed refs_decisions_forms_owed refs_decisions_forms_seed_owed refs_one_source_owed refs_one_source_seed_owed refs_result_forms_owed refs_store_forms_owed refs_one_source_seed_cursor
diff sent.tsv sent.out.tsv | grep -c '^>' || true
zstd -q -19 -f sent.out.tsv -o x.sent.zst; zstd -dqc x.sent.zst | cmp - sent.out.tsv; stat -c '%s bytes, before:' x.sent.zst; stat -c %s sent.zst
