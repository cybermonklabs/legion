D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	at := time.Since(o.twinAt)
	due := pauses''','''	if !o.claimHeard && time.Since(before) >= shortest {
		return false
	}
	at := time.Since(o.twinAt)
	due := pauses''')
r('''case byForce && o.wish.looked != 0 && o.wish.epoch == 0 && !o.known.either &&''','''case byForce && o.wish.looked != 0 && o.wish.epoch == 0 && !o.known.either && !(o.known.isOther() && o.known.top > o.wish.looked) &&''')
open(D+'late_orders_test.go','w').write(t)
