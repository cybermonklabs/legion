"""usage: body8.py: final_body6.md -> final_body8.md, with the facts of the head bbe1ecc8"""
D='/legion/scratch/tmp/fd/out/'
t=open(D+'final_body6.md').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:80]); t=t.replace(a,b)
r("the released servers v88.0.0 (the newest release) and v79.0.0 (the new floor)","the released servers v93.1.0 (the newest release) and v79.0.0 (the new floor)")
r("- **Rollout:** a normal rolling deploy, from v79.0.0 or later.","- **Rollout:** a normal rolling deploy. This change needs v79.0.0 or later on every serving process. `main` already asks for more: since #20660, every serving process must hold #19560, which v82.0.0 is the first release to hold, and the documents keep that note.")
r("`droppedTables`, and the first also in the function list of `20261231060000_one_plan`, because the tests render those merged migrations again and compare them word for word (no server query reads either list)","`droppedTables` (`row_security_migrations.go`), and the first also in the function list of `20261231060000_one_plan` and in `row_security_edit_queue.go`, because the tests render those migrations and compare them word for word (since #20123 none of these files is in the production build)")
open(D+'final_body8.md','w').write(t); print('ok'); import re; print(sorted(set(re.findall(r'@[A-Z0-9]+',t))))
