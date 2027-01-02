"""usage: body9.py: final_body8.md -> final_body9.md, the joined version (behind #20947)"""
import re
D='/legion/scratch/tmp/fd/out/'
t=open(D+'final_body8.md').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:80]); t=t.replace(a,b)
r("#17190 and #18300, whose migrations need two of the tables, are on `main` and in this head.","#17190, #18300 and #20947, whose migrations need two of the tables, are on `main` and in this head.")
r("- **Key fills:** none may start between this merge and the moment when every server runs the new build.","- **Key fills:** none may start between this merge and the moment when every server runs the new build. In production, no step of the key fill had begun at 16:14Z on 2027-01-01 (163 steps), and INFRA-10019 starts none while a server of an earlier release runs.")
r("the next start of the new build dropped it.\n","the next start of the new build dropped it. @INDEX\n")
r("This ran on the earlier files with the waits at 500 ms (`7272334550`).","This ran on the earlier files with the waits at 500 ms (`7272334550`). At `eb6c643b` the longest request took 1.73 s with the migrations and 1.03 s without, and at `bbe1ecc8` 2.28 s with them.")
r("- **Migration numbers:** the five files have numbers above `20270101125500_insert_pass` (#18300), which writes `artifacts_row_security_propagate()` with an update of `doc_conditional_edit_queue`.","- **Migration numbers:** the five files have numbers above `20270101125500_insert_pass` (#18300) and `20270101140020_direct_post_stamps` (#20947), which write `artifacts_row_security_propagate()` with an update of `doc_conditional_edit_queue`.")
r("With lower numbers, a new database ran that file after the drop,","With a number below either, a new database runs that file after the drop,")
r("and each change of a document's project failed.","and each change of a document's project fails.")
r("**What a later","**What a later",0)
open(D+'final_body9.md','w').write(t); print(sorted(set(re.findall(r'@[A-Z0-9]+',t))))
