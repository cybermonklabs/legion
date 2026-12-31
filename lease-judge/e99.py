D='/legion/scratch/tmp/t9024/plan360/endings/late/'
t=open(D+'late_orders_test.go').read()
def r(a,b,n=1):
    global t
    assert t.count(a)==n,(t.count(a),a[:140]); t=t.replace(a,b)
r('''					p.o.barredUnder, p.o.wish.byForce, p.o.wish.denied, p.o.deniedAt = p.o.rights+1, false, true, time.Now()
''','''					if o := p.o; o.wanted && !o.ended && !o.wish.open && (o.lastWord(0) == nativeclient.WordHeld || o.lastWord(0) == nativeclient.WordPending) {
						o.sees("the service refuses the rights of a role that the host has, and a soft wish stands")
						o.wish, o.movedAt = wish{open: true, since: time.Now(), after: o.sent, first: o.count[native.RoleCallVerbClaim] + 1}, time.Now()
					}
					p.o.barredUnder, p.o.wish.byForce, p.o.wish.denied, p.o.deniedAt = p.o.rights+1, false, true, time.Now()
''')
r('''	case w == nativeclient.WordPending && k.holder != twinKnown:
''','''	case w == nativeclient.WordLost && holder == nobodyKnown && o.wish.open && o.wish.denied && !o.wish.told:
		return "the host hears lost without a name after the service has refused the rights, and the soft wish stands"
	case w == nativeclient.WordPending && k.holder != twinKnown:
''')
r('''	o.againHeard = time.Now()
	if !o.wanted {
''','''	if o.againHeard.Before(o.claimWent) || o.claimWent.IsZero() {
		o.againHeard = time.Now()
	}
	if !o.wanted {
''')
r('''		return x != c && x.q.Verb == native.RoleCallVerbClaim && time.Since(x.q.At) < 5*time.Second
	}) {
''','''		return x != c && x.q.Verb == native.RoleCallVerbClaim && time.Since(x.q.At) < 5*time.Second
	}) {
		if o.known.over && !was.over && (o.known.holder == againKnown || c.q.Verb == native.RoleCallVerbRead && o.known.holder == nobodyKnown) && o.againHeard.Before(o.claimWent) {
			o.againHeard = time.Now()
		}
''')
r('''	superAt, againHeard time.Time''','''	superAt, againHeard, claimWent time.Time''')
r('''		o.repeats, o.claimHeard = !o.claimHeard''','''		o.claimWent = time.Now()
		o.repeats, o.claimHeard = !o.claimHeard''')
r('''				if o.wish.byForce = false; o.known.holder == "" {
''','''				if o.wish.byForce = false; o.known.holder == "" && o.still != a.HolderEpoch {
''')
open(D+'late_orders_test.go','w').write(t)
s=open(D+'late_scripts_test.go').read()
i=s.index('\t{"N8 a claim that cannot be sent')
s=s[:i]+'''	{"S30 rights that do not reach a role that the host has", "version 84, section 2, third draft", "held", 90, "", "100 narrow, 1000 full again", 1300},
	{"S31 as S30, and nobody has the role any more", "version 84, rule 8, third draft", "held", 90, "", "99 B takes, 99.5 free, 100 narrow, 1000 full again", 1300},
'''+s[i:]
open(D+'late_scripts_test.go','w').write(s)
