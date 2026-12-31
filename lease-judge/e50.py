D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
r('''	case c.q.Verb == native.RoleCallVerbClaim:
		if a, _ := native.DecodeRoleClaimAnswer(c.raw); a.Result == native.RoleClaimResultRefused''','''	case c.q.Verb == native.RoleCallVerbClaim:
		a, _ := native.DecodeRoleClaimAnswer(c.raw)
		if a.Result == native.RoleClaimResultHeld && was.over && a.HolderEpoch <= was.top && !o.known.isMine() && !o.known.isOther() && o.known.holder != twinKnown {
			o.owesClaim()
		}
		if a.Result == native.RoleClaimResultRefused''')
open(D+'late_orders_test.go','w').write(t)
