set -eu; unset GIT_DIR GIT_INDEX_FILE; G=/legion/repos/github.com/cybermonklabs/legion/.git; cd /legion/scratch/tmp/fd; P=packages/envoy/internal/dispatch/store; N=$(cat fin12); T=$(head -1 w2/m/mt.out)
python3 -I - <<'PY'
import re
d='/legion/scratch/tmp/fd/'
s=open(d+'m29/row_security_classes.go').read()
for g in ['doc_conditional_edit_queue','merge_bot_tree_checks','github_read_claims']:
    s,k=re.subn(r'(?m)^\t"%s": .*\n'%g,'',s); assert k==1,(g,k)
open(d+'w2/m/row_security_classes.go','w').write(s)
e=open(d+'m29/row_security_edges.go').read()
e,k=re.subn(r'(?ms)^var treeCheckMembersOf = .*?\n\n','',e); assert k==1,k
open(d+'w2/m/row_security_edges.go','w').write(e)
PY
gofmt -l w2/m/*.go
printf '%s\t%s\n%s\t%s\n' $P/row_security_classes.go w2/m/row_security_classes.go $P/row_security_edges.go w2/m/row_security_edges.go > w2/m/edits.tsv
git --git-dir=$G log -1 --format=%B $(cat w2c) > w2/m/msg
bash bin/mk.sh $T w2/m/edits.tsv w2/m/msg $N > w2c2; cat w2c2
git --git-dir=$G diff --stat $N $(cat w2c2) | tail -40 | cut -c1-130
git --git-dir=$G grep -nE 'treeCheckMembersOf' $(cat w2c2) -- $P | head
echo "main's files that write the function:"; git --git-dir=$G grep -lE 'function (public\.)?artifacts_row_security_propagate\(\)' $(cat w2c2) -- $P/migrations | sed 's/.*migrations.//' | tail -4
