D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''			if o.wish.goes.IsZero() {
				o.wish.looked = a.HolderEpoch
			}
			if a.HolderEpoch == 0 {
				o.wish.nobody = time.Now()
			}
			if o.wish.found.IsZero() {
''','''			if !isLast {
				o.wish.mayEnd = true
				return
			}
			if o.wish.goes.IsZero() {
				o.wish.looked = a.HolderEpoch
			}
			if a.HolderEpoch == 0 {
				o.wish.nobody = time.Now()
			}
			if o.wish.found.IsZero() {
''')
r('		if a.Reason == native.RoleClaimRefusalNotAllowed {\n			return\n','		if a.Reason == native.RoleClaimRefusalNotAllowed {\n			o.wish.denied = true\n			return\n')
r('	epoch    uint64\n	tries    int\n','	epoch    uint64\n	tries    int\n	// denied says that the rights did not reach the role since the word: once they do, the wish goes on softly, and a read that\n	// names another holder may end it with that word.\n	denied bool\n')
r('		if w == nativeclient.WordLost && o.wish.open && o.wish.mayEnd && holder == o.known.holder {\n','		if w == nativeclient.WordLost && o.wish.open && (o.wish.mayEnd || o.wish.denied) && holder == o.known.holder {\n')
r('p.o.barredUnder, p.o.wish.byForce, p.o.deniedAt = p.o.rights+1, false, time.Now()\n','p.o.barredUnder, p.o.wish.byForce, p.o.wish.denied, p.o.deniedAt = p.o.rights+1, false, true, time.Now()\n')
r('p.c.q.Verb == native.RoleCallVerbRead && o.known.isMine() && o.known.top > was.top {','p.c.q.Verb == native.RoleCallVerbRead && p.c.serial > o.wish.after && o.known.isMine() && o.known.top > was.top {')
r('''	o.sees("a read names the session with an epoch that was over when it went out")
''','''	o.sees("a read names the session with an epoch that was over when it went out")
	o.owesLoss = false
''')
r('''					o.letsOut, o.releasing = nil, false
''','''					o.letsOut, o.releasing = nil, false
					if !o.claimBy.IsZero() {
						o.claimBy = latest(o.claimBy, time.Now().Add(1500*time.Millisecond))
					}
''')
r('''				p.o.findsStill(p.c, was)
''','''				if p.o.findsStill(p.c, was); p.o.known.isOther() {
					p.o.still = 0
				}
''')
open(D+'late_orders_test.go','w').write(t)
