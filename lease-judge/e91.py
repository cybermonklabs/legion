D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('o.known.at == o.known.top && !o.known.released && !o.known.either &&\n','o.known.at == o.known.top && o.known.top > o.heldTop && !o.known.released && !o.known.either &&\n')
r('				o.saidHeld = time.Now()\n','				o.saidHeld, o.heldTop = time.Now(), o.known.top\n')
r('''	saysFree, claimWaitsAt time.Time
''','''	saysFree, claimWaitsAt time.Time
	// heldTop is the highest epoch known when the host last heard held.
	heldTop uint64
''')
open(D+'late_orders_test.go','w').write(t)
