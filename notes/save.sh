#!/usr/bin/env bash
# usage: save.sh; pushes this role's scripts, drafts and the names of its commits to scratch/INFRA-10507-implementer-7
set -eu; unset GIT_DIR GIT_INDEX_FILE; D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; cd $D
{ echo "Commits of implementer-7 (INFRA-10507). Each name is a file in the scratch directory."; for c in main29 main31 fin12 fin14 fin15 lkc4 lkc5 lfc3 w2c2 w2c3 w2c4 w2c5 main32 fin16 fin17 fin18 l6c l6d l6e l6k2.c w2c6 w2c7 w2c8 p7c0 fin19 l6f main34 fed_floor fed_prod fed_main jn1 jn2 pr15 pr18 pr19 pr20 main33; do [ -s $c ] && echo "$c $(cat $c)"; done; } > STATE.txt
I=$(mktemp -d $D/idx.XXXX); export GIT_INDEX_FILE=$I/index
find STATE.txt ./*.sh ./*.py bin w2 w2/k m29 m30 m31 m32 m33 m34 w7 l6 l6k zk p7 p7/sql w6 w3 lf lg ans fb j j/w out -maxdepth 1 -type f \( -name '*.sh' -o -name '*.py' -o -name 'STATE.txt' -o -name '*.tsv' -o -name 'body_13.md' -o -name 'lk_body4.md' -o -name 'lf_body.md' -o -name 'w2_comment.md' -o -name 'r-*.txt' -o -name 'an_*.md' -o -name "NOTES.md" -o -name "*.up.sql" -o -name 'f.go' -o -name 'fill.go' -o -name 'floor.go' -o -name 'msg' -o -name 'zz_*.go' -o -name '*.tsv' -o -name 'fed*.md' \) -size -100k > "$I/list" || true
find rv sf jg jg/lv jg/lv/e lk mb -maxdepth 1 -type f ! -name '*.log*' ! -name '*.out' ! -name '*.sum' ! -name '*.zst' ! -name '*.json' -size -100k >> "$I/list"
sed 's|^\./||' "$I/list" | sort -u > "$I/paths"
git --git-dir=$G hash-object -w --no-filters --stdin-paths < "$I/paths" > "$I/ids"
[ "$(wc -l < "$I/ids")" = "$(wc -l < "$I/paths")" ]
paste "$I/ids" "$I/paths" | awk -F'\t' '{printf "100644 %s\tnotes/%s\n",$1,$2}' | git --git-dir=$G update-index --add --index-info
T=$(git --git-dir=$G write-tree); rm -rf "$I"; unset GIT_INDEX_FILE
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
C=$(git --git-dir=$G commit-tree "$T" -m "scratch: notes and scripts of implementer-7 (INFRA-10507)")
git --git-dir=$G ls-tree -r --name-only $C | wc -l
git --git-dir=$G push --force origin $C:refs/heads/scratch/INFRA-10507-implementer-7 2>&1 | tail -1
