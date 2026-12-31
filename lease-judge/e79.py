D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''		if !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && lateHolder(a.Holder) != mineKnown && lateHolder(a.Holder) != twinKnown && o.known.holder''','''		overtaken := !won && isLast && lateHolder(a.Holder) == twinKnown && c.knew < o.known.top
		if !won && isLast && a.Reason == native.RoleClaimRefusalHeldByOther && lateHolder(a.Holder) != mineKnown && (lateHolder(a.Holder) != twinKnown || overtaken) && o.known.holder''')
r('''isLast && lateHolder(a.Holder) != twinKnown && lateHolder(a.Holder) != mineKnown {
			o.wish.open''','''isLast && (lateHolder(a.Holder) != twinKnown || overtaken && o.known.isOther()) && lateHolder(a.Holder) != mineKnown {
			o.wish.open''')
open(D+'late_orders_test.go','w').write(t)
