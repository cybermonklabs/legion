D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''				delete(p.o.callFrom, p.c.q.Verb)
''','''				if !p.c.q.At.Before(p.o.callFrom[p.c.q.Verb]) {
					delete(p.o.callFrom, p.c.q.Verb)
				}
''')
r('''	if a.HolderEpoch == 0 {
				o.wish.nobody''','''	if a.HolderEpoch == 0 {
				o.wish.nobody''') if False else None
r('''	still, o.stillAt = a.HolderEpoch, time.Now(); o.ownOverAt.IsZero() {''','''	still, o.stillAt = a.HolderEpoch, time.Now(); o.ownOverAt.IsZero() {''') if False else None
r('''	if o.still, o.stillAt = a.HolderEpoch, time.Now(); o.ownOverAt.IsZero() {''','''	o.stillSeen = time.Now()
	if o.still, o.stillAt = a.HolderEpoch, time.Now(); o.ownOverAt.IsZero() {''')
import re
r(re.search(r'\tcheckBy +time\.Time\n',t)[0],'''	checkBy time.Time
	// stillSeen is when a read last named the session with an epoch that is over: the library releases it and looks again,
	// with the pauses of rule 10.
	stillSeen time.Time
''')
r('''	case !wants && how != flowsOn && mine && !releases:
''','''	case !wants && how != flowsOn && mine && !releases && time.Since(o.claimedAt) < 14*time.Minute:
''')
r('''	case knows:
		return ""
''','''	case knows, how == flowsOn && o.known.over && !o.stillSeen.IsZero() && time.Since(o.stillSeen) < mostPause:
		return ""
''')
r('''func (o *lateOrder) hearsAgain(c *lateCall, was known) {
''','''func (o *lateOrder) hearsAgain(c *lateCall, was known) {
	if a, err := native.DecodeRoleLeaseRead(c.raw); c.q.Verb == native.RoleCallVerbRead && err == nil && lateHolder(a.Holder) == mineKnown && a.HolderEpoch == o.known.top && o.known.isMine() {
		o.checkBy = time.Time{}
	}
''')
# a read that goes again before a claim by force looks anew
r('''		o.lookAt, o.earlyDone = time.Now(), time.Time{}
''','''		o.lookAt, o.earlyDone, o.wish.found = time.Now(), time.Time{}, time.Time{}
''')
open(D+'late_orders_test.go','w').write(t)
p=D+'part_driver_test.go.txt'; s=open(p).read()
a='if p.l.ending.order != 0 && due.at.IsZero() && len(due.await) == 0 {'
assert s.count(a)==1
s=s.replace(a,'if p.l.ending.order != 0 && p.conn != nil && due.at.IsZero() && len(due.await) == 0 {')
open(p,'w').write(s)
