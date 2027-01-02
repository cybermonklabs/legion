set -u; unset GIT_DIR GIT_INDEX_FILE; export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m
G=/legion/repos/github.com/cybermonklabs/legion/.git; D=/legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; cd $D; B=$(cat $1); mkdir -p w3
git --git-dir=$G log -1 --format=%B $(cat w2c3) > w3.msg
echo "lines that the deletions added to the list:"; git --git-dir=$G diff $(cat fin12) $(cat w2c3) -- $P/testdata/lock_form_migrations.txt | grep '^[-+]' | grep -v '^[-+][-+]' | tee w3/lines
out=$(git --git-dir=$G merge-tree --write-tree --name-only --merge-base=$(cat fin12) $B $(cat w2c3)); echo "$out" | grep CONFLICT
git --git-dir=$G show $B:$P/testdata/lock_form_migrations.txt > w3/list; : > w3/empty
{ printf '%s\t%s\n' $P/testdata/lock_form_migrations.txt w3/list; sed 's/^+//' w3/lines | while read -r n; do printf '%s\t%s\n' $P/testdata/lock_form_migrations.d/$n w3/empty; done; } > w3/edits.tsv; cat w3/edits.tsv
bash bin/mk.sh $(echo "$out" | head -1) w3/edits.tsv w3.msg $B > w2c4.new; W=$(cat w2c4.new); [ ${#W} = 40 ] || exit 1
git --git-dir=$G grep -nE '^(<<<<<<<|>>>>>>>) ' $W -- packages/envoy docs | head -3; echo "w2c4 $W"; git --git-dir=$G diff --stat $B $W | cat; mv w2c4.new w2c4
git --git-dir=$G ls-tree --name-only $W $P/migrations/ | grep -oE '/20270[0-9]{9}' | sort -u | tail -5
echo "== newer files that write the function"; git --git-dir=$G diff --name-only --diff-filter=A $(cat main29) $(cat main31) -- $P/migrations | while read -r f; do git --git-dir=$G show $W:$f 2>/dev/null | grep -qiE 'function (public\.)?artifacts_row_security_propagate|doc_conditional_edit_queue' && echo "$f"; done; echo done
