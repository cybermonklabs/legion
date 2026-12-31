# final.py: the file for the repository: without my PLAYS switch and without comments.
D='/legion/scratch/tmp/t9024/plan360/endings/late/'; t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:80]); t=t.replace(a,b)
r('	if n := os.Getenv("PLAYS"); n != "" {\n		fmt.Sscan(n, &plays)\n	}\n',''); r('	"os"\n','')
t='\n'.join(l for l in t.split('\n') if not l.lstrip().startswith('//'))
open(D+'final_late_orders_test.go','w').write(t); print(len(t.split('\n')),'lines')
