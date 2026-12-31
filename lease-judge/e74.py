D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('(o.wish.mayEnd || o.wish.denied) && holder == o.known.holder {','(o.wish.mayEnd || o.wish.denied) && o.known.isOther() && holder == o.known.holder {')
r('''					o.letsOut, o.releasing = nil, false
''','''					o.letsOut, o.releasing, o.movedAt = nil, false, time.Now()
''')
r('	if len(all) < 2 || !o.claimHeard || o.twinRow < 1 ||','	if len(all) < 2 || !o.claimHeard || o.twinRow < 1 || !o.callFrom[native.RoleCallVerbClaim].IsZero() ||')
r('	case !waits && !releases && !o.releasing && o.unheard():\n','	case !waits && !releases && !o.releasing && o.waits(native.RoleCallVerbClaim) <= 0 && o.unheard():\n')
open(D+'late_orders_test.go','w').write(t)
