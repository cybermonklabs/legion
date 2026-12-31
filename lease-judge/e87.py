D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('if o := p.o; o.wish.open && o.wish.byForce && (o.wish.blind ||','if o := p.o; o.wish.open && p.c.serial > o.wish.after && o.wish.byForce && (o.wish.blind ||')
r('if o := p.o; o.wish.open && o.wish.byForce && !o.wish.goes.IsZero() && o.known.isOther()','if o := p.o; o.wish.open && p.c.serial > o.wish.after && o.wish.byForce && !o.wish.goes.IsZero() && o.known.isOther()')
open(D+'late_orders_test.go','w').write(t)
