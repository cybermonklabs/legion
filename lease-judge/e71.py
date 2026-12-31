D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''	default:
		k.both = false
		k.holder, k.at, k.asked''','''	default:
		k.both = false
		if epoch == 0 && holder == k.holder {
			epoch = k.at
		}
		k.holder, k.at, k.asked''')
r('''			if k.ends(c, nobodyKnown); c.wasOver && c.knew == k.top && k.over && c.q.Epoch <= k.top && k.holder != mineKnown && c.went > k.asked {
''','''			asked := k.asked
			if k.by == native.RoleCallVerbClaim && k.at == 0 && k.refusal != 0 {
				asked = k.refusal
			}
			if k.ends(c, nobodyKnown); c.wasOver && c.knew == k.top && k.over && c.q.Epoch <= k.top && k.holder != mineKnown && c.went > asked {
''')
open(D+'late_orders_test.go','w').write(t)
