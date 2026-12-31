D='/legion/scratch/tmp/t9024/plan360/endings/late/'
import re
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:120]); t=t.replace(a,b)
# point 12 settled: the later question counts
i=t.index('		case k.at == 0 && k.isOther() && !k.refusal.IsZero()'); j=t.index('		default:\n			k.names(c, a.HolderEpoch, lateHolder(a.Holder))',i)
t=t[:i]+t[j:]
r('		before, both := *k, false\n','		before := *k\n')
r(' && a.HolderEpoch != k.top || both\n',' && a.HolderEpoch != k.top\n')
# (d) the refusal of an earlier try is taken as superseded
r('''				k.over, k.holder, k.by, k.within = true, "", "an earlier try of a "+c.q.Verb, 5*time.Second
''','''				k.over, k.holder, k.by, k.within, k.superseded = true, "", "an earlier try of a "+c.q.Verb, 5*time.Second, true
''')
# (a) when looks are due
r('o.looks && o.wanted && o.waits(native.RoleCallVerbRead) <= 0 &&','o.looks && o.wanted && (o.wish.open || last == nativeclient.WordHeld || last == nativeclient.WordPending || time.Since(o.claimedAt) < 12*time.Minute-2*o.beats) && o.waits(native.RoleCallVerbRead) <= 0 &&')
# (b) what counts for the pauses
r('''		o.judgesClaim(q)
		o.checkBy = time.Time{}
''','''		first := o.wish.open && o.wish.goes.IsZero()
		o.judgesClaim(q)
		o.checkBy = time.Time{}
		if !first {
			o.counted = append(o.counted, time.Now())
		}
''')
r('''		if o.movedAt, o.claimedAt = time.Now(), time.Now(); !o.claimBy.IsZero() {
			o.claimBy, o.againAt, o.again = time.Time{}, time.Now(), o.again+1
		}
''','''		if o.movedAt, o.claimedAt = time.Now(), time.Now(); !o.claimBy.IsZero() {
			if o.claimBy = (time.Time{}); !first {
				o.againAt, o.again = time.Now(), o.again+1
			}
		}
''')
r('	for _, at := range o.callsAt[native.RoleCallVerbClaim] {\n','	for _, at := range o.counted {\n')
r('time.Since(o.againHeard) < shortest && o.wish.served &&','time.Since(o.againHeard) < shortest && !(o.wish.open && o.wish.goes.IsZero()) &&')
r('	twins                    bool\n','	twins                    bool\n	counted                  []time.Time\n')
# (e) a call keeps its place until one of its tries has a definite answer
r('''	serial   int
}''','''	serial   int
	// settled says that another try of the same call has had its answer.
	settled bool
}''')
r('		if onHolder(x.q.Verb) && x.conn == conn &&','		if onHolder(x.q.Verb) && !x.settled && x.conn == conn &&')
r('''			if wait := namedWait(p.c.raw); wait > 0 {
				p.o.sees(''','''			if a, err := native.DecodeRoleClaimAnswer(p.c.raw); namedWait(p.c.raw) == 0 && (p.c.q.Verb != native.RoleCallVerbClaim || err == nil && a.Result == native.RoleClaimResultHeld) {
				for _, x := range p.o.open {
					x.settled = x.settled || x.q.Verb == p.c.q.Verb
				}
			}
			if wait := namedWait(p.c.raw); wait > 0 {
				p.o.sees(''')
open(D+'late_orders_test.go','w').write(t)
