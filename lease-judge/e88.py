D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('o.waits(native.RoleCallVerbRead) <= 0 && since(latest(o.lookAt, o.wish.since)) > 2*o.beats+15*time.Second {','o.waits(native.RoleCallVerbRead) <= 0 && time.Since(latest(latest(latest(o.lookAt, o.wish.since), latest(o.dialed, o.rightsAt)), o.mostAt[native.RoleCallVerbRead])) > 2*o.beats+15*time.Second {')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
a='	if runs(s.until); o.early != "" {\n'; assert s.count(a)==1
s=s.replace(a,'	runs(s.until)\n	if o.with(o.judgesDue); o.early != "" {\n')
open(D+'late_scripts_test.go','w').write(s)
