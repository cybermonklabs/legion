import re,os
d='/legion/scratch/tmp/fd/w2/n/'; src='/legion/scratch/tmp/fd/w2/'
def sub(path,pairs):
    p=d+path; s=open(p).read()
    for a,b in pairs:
        assert s.count(a)==1,(path,s.count(a),a[:90]); s=s.replace(a,b)
    open(p,'w').write(s)
q='doc_conditional_edit_queue'
# registry
s=open(d+'row_security_classes.go').read()
st=s.index('var treeCheckMembersOf = '); en=s.index('\n\n',st)+2; s=s[:st]+s[en:]
s,n=re.subn(r'\t"merge_bot_tree_checks": .*\n','',s); assert n==1
s,n=re.subn(r'\t"github_read_claims": .*\n','',s); assert n==1
open(d+'row_security_classes.go','w').write(s)
sub('row_security_content.go',[('\t"github_read_claims", "github_reader_proofs"','\t"github_reader_proofs"')])
sub('row_security_relationships.go',[(' "merge_bot_tree_checks",','')])
s=open(d+'table_statements.txt').read()
for t in ('merge_bot_tree_checks','github_read_claims'):
    s,n=re.subn(r'(?m)^'+t+r' .*\n','',s); assert n==1,t
assert q not in s; open(d+'table_statements.txt','w').write(s)
# generator
sub('row_security_migrations.go',[
 ('names := append(slices.Clone(contentRelations), "answer_agreements")','names := append(slices.Clone(contentRelations), "answer_agreements", "'+q+'")'),
 ('var droppedTables = RowSecurityList{\n','var droppedTables = RowSecurityList{\n\t"github_read_claims":        {Class: RowSecurityServer, Holds: "a repository", Surface: "content", Activated: true},\n')])
sub('row_security_agreements.go',[
 ('\tclasses := cloneRowSecurityClasses(source)\n','\tclasses := withEditQueue(source)\n'),
 ('(stamp, asks, artifacts string, err error) {\n\tclasses := contentNewestRegistry()\n','(stamp, asks, artifacts string, err error) {\n\tclasses := withEditQueue(contentNewestRegistry())\n')])
sub('row_security_one_plan.go',[('\treturn function == "answer_agreements_row_security_stamp()"\n','\treturn function == "answer_agreements_row_security_stamp()" || function == "'+q+'_row_security_stamp()"\n')])
open(d+'row_security_edit_queue.go','w').write('''//go:build testhooks

package store

import "strings"

func withEditQueue(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	stamp := classes["agreements"]
	queue := RowSecurityTable{Class: RowSecurityOwned, Parents: from{documentOf("artifact_id")}, Surface: "content", Activated: true}
	queue.onePlan, queue.primaryKeyRead = stamp.onePlan, stamp.primaryKeyRead
	classes["doc_conditional_edit_queue"] = queue
	return classes
}

const editQueueKeysEndHead = `-- 20270103090000_key_fill_leaves_edit_queue.up.sql
--
-- No document passes its keys on to doc_conditional_edit_queue any more, and the key fill walks it no more. 20270103090001
-- drops the table. This file comes first, because it does not lock it.
--
-- The row of key_fills stays, as ended: a server of the release before adds a missing one again at each start, and the fill
-- would then never count as done. It gets both times, because the fill of that release passes over a step at once only
-- where the row has both.
insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('doc_conditional_edit_queue', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);
`

// RowSecurityEditQueueKeysEndSQL renders the function that passes a document's keys on, without doc_conditional_edit_queue.
func RowSecurityEditQueueKeysEndSQL() (string, error) {
	classes := contentNewestRegistry()
	artifacts, err := classes.propagateSQL("artifacts", activePropagationTables(classes))
	if err != nil {
		return "", err
	}
	function, _, _ := strings.Cut(artifacts, "create or replace trigger ")
	return editQueueKeysEndHead + function, nil
}
''')
m=src+'mig/'; os.makedirs(m,exist_ok=True)
