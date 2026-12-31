import re
D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
i=t.index("// hearsTwin counts for K2's waits."); j=t.index('func (o *lateOrder) spokeNow() bool {',i)
t=t[:i]+'''// hearsTwin counts K2's waits: a claim that went for a pending role after its wait has had one, if it is refused in the name of
// the other process, or if the role is pending again within a minute. A new wish of the host begins them anew.
func (o *lateOrder) hearsTwin(c *lateCall, was known) {
	isTwin, wasTwin := o.known.holder == twinKnown && !o.known.either, was.holder == twinKnown && !was.either
	a, err := native.DecodeRoleClaimAnswer(c.raw)
	switch {
	case isTwin && !wasTwin && !o.twinLast.IsZero() && time.Since(o.twinLast) < time.Minute:
		if o.twinAsked > 0 {
			o.twinRow, o.twinAsked = o.twinRow+1, 0
		}
	case isTwin && !wasTwin:
		o.twinRow, o.twinAsked = 0, 0
	case !isTwin && wasTwin:
		o.twinLast = time.Now()
	case isTwin && c.q.Verb == native.RoleCallVerbClaim && c.number == o.twinAsked && err == nil && a.Result == native.RoleClaimResultRefused && lateHolder(a.Holder) == twinKnown:
		o.twinRow, o.twinAsked = o.twinRow+1, 0
	}
}

'''+t[j:]
r('				p.o.hearsTwin(p.c, isLast, was)\n','				p.o.hearsTwin(p.c, was)\n')
r('!o.claimHeard || o.twinRow < 2 ||','!o.claimHeard || o.twinRow < 1 ||')
r('time.Since(before) < pauses[min(o.twinRow, len(pauses)-1)]*98/100','time.Since(before) < pauses[min(o.twinRow+1, len(pauses)-1)]*98/100')
r('	o.twinRow, o.twinLast = 0, time.Time{}\n','	o.twinRow, o.twinAsked, o.twinLast = 0, 0, time.Time{}\n')
t,n=re.subn(r'\ttwinRow +int\n','\ttwinRow, twinAsked int\n',t); assert n==1
i=t.index('	// twinRow counts for how long another process'); j=t.index('	twinRow, twinAsked int\n',i)
t=t[:i]+'''	// twinRow counts the waits of K2 that a pending role has had, twinAsked is the claim after the last one, and twinLast is
	// when the role was last pending.
'''+t[j:]
r('			p.o.claimHeard = p.o.claimHeard || p.c.q.Verb == native.RoleCallVerbClaim\n','			p.o.claimHeard = p.o.claimHeard || p.c.q.Verb == native.RoleCallVerbClaim && namedWait(p.c.raw) == 0\n')
r('		o.repeats, o.claimHeard = !o.claimHeard && o.count[q.Verb] > 1, false\n','''		if o.known.holder == twinKnown && !o.known.either && !first && o.claimHeard {
			o.twinAsked = o.count[q.Verb]
		}
		o.repeats, o.claimHeard = !o.claimHeard && o.count[q.Verb] > 1, false
''')
open(D+'late_orders_test.go','w').write(t)
