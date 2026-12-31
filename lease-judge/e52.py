D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('			o.overHeld, o.overHeldAt = a.HolderEpoch, time.Now()\n			o.owesClaim()\n','			o.overHeld, o.overHeldAt = a.HolderEpoch, time.Now()\n			o.owesClaim()\n			o.mayNotCount = !c.wasOver\n')
r('			if o.claimBy = (time.Time{}); !first {\n','			if o.claimBy = (time.Time{}); !first && !o.mayNotCount {\n')
r('	overHeldAt time.Time\n','	overHeldAt time.Time\n	// mayNotCount says that the claim which is owed may count in the row of rule 10 or not.\n	mayNotCount bool\n')
i=t.index('func (o *lateOrder) owesClaim() {\n')+len('func (o *lateOrder) owesClaim() {\n'); t=t[:i]+'	o.mayNotCount = false\n'+t[i:]
open(D+'late_orders_test.go','w').write(t)
