"""usage: edit.py <commit>; the four tables leave the key fill: classes, backfills.md, the fragment and the edit list"""
import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; D='/legion/scratch/tmp/fd/jg/lv/'; C=sys.argv[1]
S='packages/envoy/internal/dispatch/store/'; M='20270103090000_unused_tables_leave_the_key_fill'
def show(p): return subprocess.run(['git','--git-dir='+G,'show',C+':'+p],capture_output=True,text=True,check=True).stdout
rows=[]
def out(p,text):
    n=D+'x.'+p.split('/')[-1]; open(n,'w').write(text); rows.append((p,n))
s=show(S+'row_security_classes.go')
for t in ('event_write_ids','comment_fallback_copies','doc_conditional_edit_queue','embedding_window_states'):
    s,n=re.subn(r'^(\t"%s":\s+\{.*)\},$'%t,r'\1, Leaving: "%s"},'%M,s,flags=re.M); assert n==1,(t,n)
out(S+'row_security_classes.go',s)
b='docs/site/src/content/docs/dispatch/server/backfills.md'; s=show(b)
old="The migration that makes `check_ins` and the one that ends the step of `project_role_holder_marks` record theirs,"
assert s.count(old)==1
s=s.replace(old,"The migration that makes `check_ins` and the ones with which tables leave the key fill record theirs,")
out(b,s)
out('packages/envoy/.changes/unreleased/INFRA-10507-leave-key-fill-Changed-20270103-090000.yaml',"""kind: Changed
body: |-
  The key fill no longer walks the tables `comment_fallback_copies`, `doc_conditional_edit_queue`, `embedding_window_states` and `event_write_ids`. An issue, a document, a comment or an ask that changes its project or its readers no longer passes them on to the rows of these tables. This version neither reads nor writes the four tables, and a later version deletes them.
time: 2027-01-03T09:00:00Z
custom:
  Issue: INFRA-10507
""")
open(D+'edits.tsv','w').write(''.join(f'{p}\t{n}\n' for p,n in rows))
