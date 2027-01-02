p='/legion/scratch/tmp/fd/out/'; t=open(p+'final_body3.md').read()
def sub(a,b):
    global t
    assert t.count(a)==1,(t.count(a),a[:60]); t=t.replace(a,b)
sub(' #19958 moves `table_classes.txt`, and the lines of the dropped tables have to go there too.','')
sub('- **Names that stay:** merged migrations and the tests of those migrations;','- **Names that stay:** merged migrations and the tests of those migrations; `doc_conditional_edit_queue` and `project_role_holder_marks` in `droppedTables`, and the first also in the function list of `20261231060000_one_plan`, because the tests render those merged migrations again and compare them word for word (no server query reads either list); `testdata/standing_tables.txt`, which never changes;')
sub('`98832c7492` is the head.','`@HEAD10` is the head.')
sub('pull request head 98832c74921b98103e8a0cbec4f389550bd513fe.','pull request head @HEAD40.')
t=t.replace('| `98832c7492` |','| `@HEAD10` |').replace('| `e548a4e707` |','| @FROM |')
sub('scratch/infra-10507-floor-drops-proof-merge-2','@PROOFBRANCH')
a=t.index('`e548a4e707` is the base merge with #17190.'); b=t.index('- **A test that this change made fail:**'); t=t[:a]+'@MERGES\n\n'+t[b:]
open(p+'final_body4.md','w').write(t)
import re; print(sorted(set(re.findall(r'@[A-Z]+\d*',t)))); print([l for l in t.splitlines() if '98832' in l or 'e548a' in l])
