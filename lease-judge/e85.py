D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''		if !w.At.Before(o.wish.since) && lateHolder(w.Holder) == o.named {''','''		if !w.At.Before(o.wish.since) {''')
r('''case !mine && (o.wish.blind || !o.wish.nobody.IsZero() && waited) && lateHolder(a.Holder) != twinKnown:''','''case !mine && (o.wish.blind || !o.wish.nobody.IsZero() && waited) && o.known.isOther():''')
open(D+'late_orders_test.go','w').write(t)
