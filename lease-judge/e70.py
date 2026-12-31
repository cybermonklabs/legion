D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('o.wanted && !o.wish.open && o.lastWord(o.saidBefore) == nativeclient.WordHeld\n','o.wanted && !o.wish.open && o.lastSaid.kind == nativeclient.WordHeld\n')
r('''	case c.q.Verb == native.RoleCallVerbRead && (o.wish.byForce || o.wish.asks):
''','''	case c.q.Verb == native.RoleCallVerbRead && !o.wish.byForce && !o.wish.asks:
		a, err := native.DecodeRoleLeaseRead(c.raw)
		if err == nil && a.Holder != nil && lateHolder(a.Holder) == mineKnown && o.known.isMine() && a.HolderEpoch == o.known.top {
			o.sees("a read after the host's soft claim names the session itself")
			o.wish.open, o.wish.held = false, true
		}
	case c.q.Verb == native.RoleCallVerbRead && (o.wish.byForce || o.wish.asks):
''')
r('''		if o.lets, o.releasing = q.Epoch, true; q.Epoch == o.still {
			o.still = 0
''','''		o.earlyDone = time.Time{}
		if o.lets, o.releasing = q.Epoch, true; q.Epoch == o.still {
			o.still, o.stillOut = 0, o.count[q.Verb]
''')
r('''				if o.letsOut = slices.DeleteFunc(slices.Clone(o.letsOut), func(n int) bool { return n == p.c.number }); namedWait(p.c.raw) == 0 {
''','''				if p.c.number >= o.stillOut {
					o.stillOut = 0
				} else if namedWait(p.c.raw) == 0 && o.earlyDone.IsZero() {
					o.sees("the answer to a release from before the epoch was back comes, and the later release has none")
					o.earlyDone = time.Now()
				}
				if o.letsOut = slices.DeleteFunc(slices.Clone(o.letsOut), func(n int) bool { return n == p.c.number }); namedWait(p.c.raw) == 0 {
''')
r('	mayNotCount bool\n','''	mayNotCount bool
	// stillOut is the number of the last release of an epoch that has come back, while it has no answer. earlyDone is when an older
	// release was answered meanwhile: that says nothing of the later one, unless a look follows at the next heartbeat (rule 8).
	stillOut  int
	earlyDone time.Time
''')
r('''	switch {
	case o.early != "" || o.ended || !o.wanted && o.still == 0 || o.releasing:
''','''	if o.early == "" && !o.ended && o.looks && !o.earlyDone.IsZero() && o.waits(native.RoleCallVerbRead) <= 0 && o.waits(native.RoleCallVerbRelease) <= 0 && since(o.earlyDone) > o.beats+15*time.Second {
		o.early = "an older release is answered, the one for the epoch that came back is not, and no look follows"
	}
	switch {
	case o.early != "" || o.ended || !o.wanted && o.still == 0 || o.releasing:
''')
r('''		o.lookAt = time.Now()
	}
	if q.Verb''','''		o.lookAt, o.earlyDone = time.Now(), time.Time{}
	}
	if q.Verb''')
open(D+'late_orders_test.go','w').write(t)
