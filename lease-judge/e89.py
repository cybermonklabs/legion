D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('!k.either && o.wish.open && !o.wish.goes.IsZero() && !o.claimHeard:','!k.either && o.wish.open && !o.wish.goes.IsZero() && !o.claimHeard && o.waits(native.RoleCallVerbClaim) <= 0:')
i=t.index('	if o.early == "" && !o.ended && o.looks && o.wanted &&')
t=t[:i]+'''	if o.early == "" && !o.ended && o.wanted && last == nativeclient.WordHeld && o.wish.open && o.known.over && o.known.holder == nobodyKnown && o.known.at == o.known.top && !o.known.released && !o.known.either &&
		o.barredUnder != o.rights+1 && o.waits(native.RoleCallVerbClaim) > 0 && time.Since(latest(o.turned, o.rightsAt)) > 10*time.Second {
		o.early = "nobody has the role, the claim waits for a time that the service named, and the host still believes in its hold"
	}
'''+t[i:]
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('	{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S15 the claim for new rights has to wait, and nobody has the role any more", "both architects, 30 December; version 84, rule 8", "held", 90, "claim@100-101 waits 1800", "100 rights, 101 B takes, 102 free", 2400},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
